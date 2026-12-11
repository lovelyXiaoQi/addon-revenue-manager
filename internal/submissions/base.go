package submissions

import (
	"bytes"
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"path"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"

	"arris/internal/apperr"
	"arris/internal/db"
)

// 更新类的提交（kind = update）在网易上的现状（"快照"，表 submission_bases）：
//
//   - 建草稿之后由后台去读这件作品的详情（BaseSource，经账号管理器的读操作那条路：GET items/categories/{段}/{作品ID}），不在
//     用户的请求里等网易——账号可能正被一大批拉取占着。状态 pending → ready / failed（带原因和时刻）。失败了由提交人要求重读
//     （RefreshBase，只在草稿、已退回时）；ready 之后也可以要求重读，只换快照，不动已经填的资料。
//   - 读网易有预算（评审 M2）：每个网易账号每 BaseBudgetWindow 最多读 BaseReadsPerAccount 次，超了的留 pending 下一轮再读；
//     要求重读按人 BaseRefreshPerUser 一次、按提交 BaseRefreshEvery 一次（两个都要过）；还没读到过的提交，同一个上架项
//     BaseReuseWithin 里别的提交读到过的快照直接复用（撤销后重建、别人建的同一上架项的更新都算），不再读网易。
//   - 后台按账号分开读（评审 L5）：各账号各读各的，一个账号读失败或超时之后这一轮跳过它剩下的；超时的留 pending 自动再读
//     （照样受预算管），连续 BaseTimeoutsToFail 次超时才记 failed。
//   - 存：详情的原文（≤ MaxBaseBytes，超了算失败）、从里面取出、规整过、截过的资料（form：预填和对照用，截过的键记在
//     extra.truncated；discount 里平台活动的段不进 form，记在 extra.activity_discounts 只读显示）、对照用的别的几样（extra：
//     图位、视频、资源包、网易的版本号和状态）、正文里出现过的网易图片地址
//     （info_images）、读到的时刻。原文随文件清理一起清空（提交结束满 14 天，或者提交人撤销自己的当场清），对照用的留着。
//   - 这份快照只用来预填、对照和核对"更新不能改的"。往网易传（2.4）的时候会重新读最新的详情、在它上面合并（更新是整份
//     往返），不用这一份；审批时不重读、不因为快照旧了而拒；批准的 content_digest 不含快照。更新类的提交要读到过
//     现状才能提交审批（Blockers 的 base_unread）。
//   - 预填（prefillTx）：读到了、并且提交能改时做一次（评审 L2：第一次读到时提交已经提交审批了的，撤回或被退回到能改时再补），
//     把 prefillKeys 从现状映射进资料，只填建草稿以来用户还没动过的键——和建草稿时的资料（seed）比：值一样（都没有也算一样）
//     就是没动过。之后"至少改了点什么"的基准（initial_form_digest）换成"建草稿时的资料 + 现状里的这些键"的摘要（只算平台认识
//     的键，见 changeDigest）：原样提交一份没改的更新仍然被 no_change 挡住。预填算一次改动（revision 加 1），审计记成系统做的
//     uploads.form_prefilled。
//   - 重读现状（b78，r10 M3）：预填时记下每个键"预填所依据的现状"（submission_bases.prefilled）。资料里的值和它一样就是用户
//     没改过；重读到新的现状时（提交能改的时候），没改过的键跟着新现状走（值换成新的、依据也换成新的，仍然算没改过），改过的
//     保留、依据不动。"改了哪些键"（更新只查改过的、发往网易时只合进改过的、预览的 drifted）一律和这份依据比（basisForm），不
//     和最近一次读到的现状比——否则重读之后，没动过的旧值会被当成改动、盖掉网页上新改的值。审计同预填（uploads.form_prefilled，
//     detail.refresh 为真）。
//   - 资料的 info 里只认这份提交的现状正文里出现过的网易图片地址（AllowedMediaURL 的、逐字相同；重读过的取历次的并集），
//     别的外部地址照旧去掉。

// BaseSource 读网易上一件作品的详情原文（accounts.Manager.ReadItemDetail 实现）。
type BaseSource interface {
	ReadItemDetail(ctx context.Context, accountID int64, platform, itemID string) (json.RawMessage, error)
}

// 现状的状态（base.status）。
const (
	BasePending = "pending" // 要读：还没读过、要求了重读（之前读到的快照照旧给出）
	BaseReady   = "ready"   // 最近一次读成功
	BaseFailed  = "failed"  // 最近一次读失败（error 是原因）
)

const (
	// MaxBaseBytes：详情原文最大多少（同 netease.MaxItemDetailBytes）。
	MaxBaseBytes = 1 << 20
	// BaseRefreshEvery：同一份提交要求重读最多多久一次（建草稿也算一次要求）。
	BaseRefreshEvery = 30 * time.Second
	// BaseRefreshPerUser：一个人要求重读（不论哪一份）最多多久一次（评审 M2：10 份草稿轮流重读也被挡住）。
	BaseRefreshPerUser = 30 * time.Second
	// BaseReadsPerAccount、BaseBudgetWindow：每个网易账号每 BaseBudgetWindow 最多读几次现状（评审 M2：不让读现状吃掉账号的
	// 请求额度、引来风控）。超了的留 pending 下一轮再读。
	BaseReadsPerAccount = 6
	BaseBudgetWindow    = time.Minute
	// BaseReuseWithin：同一个上架项这么久之内别的提交读到过的快照，还没读到过的提交直接复用。
	BaseReuseWithin = 5 * time.Minute
	// BaseReadTimeout：后台读一件最多等多久（包括等账号的锁：账号正被一批拉取占着时会排队）。
	BaseReadTimeout = 2 * time.Minute
	// BaseTimeoutsToFail：连续读超时几次才记 failed（之前留 pending 自动再读）。
	BaseTimeoutsToFail = 3
	// baseBatch：后台一轮最多看几件（剩下的下一轮）。
	baseBatch = 100
	// 现状里各样东西的上限（对照用的，超了的不要；资料的几个键截过的记在 extra.truncated，评审 L1）。
	maxBaseImages     = 64
	maxBasePackages   = 16
	maxBaseTags       = MaxTags * 2
	maxBaseLabels     = MaxLabels * 2
	maxBaseTitleRunes = 200
	maxBaseTagRunes   = MaxTagRunes * 2
	maxInfoImageURLs  = 100
	maxMediaURLLength = 2048
	maxBaseErrorRunes = 300
)

// MediaHosts 是网易文件服务器上能直接给前端显示的图片、视频所在的主机（白名单，集中放这一处；内容安全策略的 img-src、
// media-src 也照它加，见 internal/api 的 security.go）。真机（2026-12-09）的宣传图、视频、视频封面、正文插图都在这里；资源包在
// x19.gph.netease.com（下载地址，不给）。
var MediaHosts = []string{"x19.fp.ps.netease.com"}

// AllowedMediaURL：u 是 https、主机在 MediaHosts 里（不带端口、用户名）的地址。写法要规整：不能有空白、控制字符、反斜杠，
// 开头逐字是 "https://"。
func AllowedMediaURL(u string) bool {
	if len(u) > maxMediaURLLength || !strings.HasPrefix(u, "https://") || strings.ContainsAny(u, "\\ \t\r\n") || hasControl(u) {
		return false
	}
	p, err := url.Parse(u)
	if err != nil || p.Scheme != "https" || p.User != nil || p.Opaque != "" || p.Port() != "" {
		return false
	}
	for _, h := range MediaHosts {
		if p.Host == h {
			return true
		}
	}
	return false
}

// prefillKeys 是预填、对照的键（update_summary、review_note 是这一次更新的，不预填）。
var prefillKeys = []string{FieldItemName, FieldInfo, FieldPriType, FieldSubType, FieldModSecondType, FieldModVersion, FieldLabels,
	FieldTags, FieldPriceType, FieldPrice, FieldPriceRank, FieldDiscount, FieldIsOriginal,
	FieldSyncPC, FieldPCItemName, FieldPCSubType, FieldPCTags, FieldPCBrief, FieldPCInfo, FieldDLCType, FieldDLCMaster, FieldPrerequisites}

// BaseImage 是现状里的一个宣传图图位（channel 的一项）。
type BaseImage struct {
	Slot    int     `json:"slot" doc:"图位编号（channel_id）"`
	URL     *string `json:"url" doc:"图的地址：只给主机在白名单里的，别的为 null"`
	Version int     `json:"version" doc:"图位规格的版本"`
}

// BaseVideo 是现状里的视频（video_info_list 的第一项）。
type BaseVideo struct {
	URL   *string `json:"url" doc:"视频的地址：只给主机在白名单里的，别的为 null"`
	Cover *string `json:"cover" doc:"封面的地址：同上"`
	Size  int64   `json:"size" doc:"字节"`
}

// BasePackage 是现状里的一个资源包（res 的一项）。地址不给。
type BasePackage struct {
	Name string `json:"name" doc:"文件名（res_name）"`
	Size int64  `json:"size" doc:"字节（res_info.res_size）"`
	MD5  string `json:"md5" doc:"res_info.res_md5"`
}

// baseExtra 是对照用的别的几样（存在 extra 列）。
type baseExtra struct {
	Images          []BaseImage   `json:"images"`
	Video           *BaseVideo    `json:"video"`
	Packages        []BasePackage `json:"packages"`
	ItemVersion     string        `json:"item_version"`
	ItemStatus      string        `json:"item_status"`
	ApplyReviewTime string        `json:"apply_review_time"`
	Truncated       []string      `json:"truncated,omitempty"`
	// ActivityDiscounts 是 discount 里平台活动的那些段（is_activity_discount 不为 0）：不进资料，只读显示。
	ActivityDiscounts []BaseDiscount `json:"activity_discounts,omitempty"`
	// 同步生成电脑版（pc.go；只有手机版的提交取）：sync_item_info.channel 的图（不带 version 的旧图位只读带出）、电脑版那件的
	// 作品 ID、can_synchronize_pc（详情里有时才有；平时取作品列表里的，见 listings.can_sync_pc）。电脑版的提交只取
	// relate_item_id（对应的手机版那件，PEItemID）。b71 之前电脑版的快照把它记在 PCItemID 里（view 里按平台改过来）。
	PCImages  []BaseImage `json:"pc_images,omitempty"`
	PCItemID  string      `json:"pc_item_id,omitempty"`
	CanSyncPC *bool       `json:"can_synchronize_pc,omitempty"`
	PEItemID  string      `json:"pe_item_id,omitempty"`
	// 前置组件与主包 / 副包（dlc.go；只有手机版的提交取）：dlc_info 的原样（名字、副包名单、online_dlc_id），prerequisite_items。
	DLC           *BaseDLC   `json:"dlc,omitempty"`
	Prerequisites []BaseWork `json:"prerequisites,omitempty"`
}

// BaseView 是详情里的 base：网易上的现状（只给更新类的提交）。
type BaseView struct {
	Status       string `json:"status" enum:"pending,ready,failed" doc:"pending 在读（还没读过、要求了重读；之前读到的照旧给出）；ready 读到了；failed 最近一次读失败（error 是原因）"`
	FetchedAt    *int64 `json:"fetched_at" doc:"下面这份是什么时候读到的（Unix 秒）；还没读到过时 null"`
	Error        string `json:"error,omitempty" doc:"最近一次读失败的原因（status 是 failed 时）"`
	ErrorAt      *int64 `json:"error_at,omitempty" doc:"最近一次读失败的时刻"`
	RefreshAfter int64  `json:"refresh_after" doc:"这个时刻（Unix 秒）之后才能再要求重读"`
	// Form 是现状里预填的那些键的值（info 是过滤后的）；还没读到过时为 null。
	Form            *map[string]json.RawMessage `json:"form" doc:"网易上的资料：item_name、info（过滤后的）、pri_type、sub_type、mod_second_type、mod_version、label_type_list、tags、price_type、price、price_rank、discount（不含平台活动的那些段，见 activity_discounts）、is_original 里网易有的；还没读到过时 null"`
	Images          []BaseImage                 `json:"images" doc:"宣传图（channel），按图位编号"`
	Video           *BaseVideo                  `json:"video" doc:"视频；没有时 null"`
	Packages        []BasePackage               `json:"packages" doc:"资源包（res）"`
	ItemVersion     string                      `json:"item_version" doc:"网易上的作品版本号"`
	ItemStatus      string                      `json:"item_status" doc:"网易上的状态原文（online、reject、init……）"`
	ApplyReviewTime string                      `json:"apply_review_time" doc:"最近一次提审的时刻（网易给的原文）"`
	Truncated       []string                    `json:"truncated" doc:"form 里取的时候截过的键（item_name 超过 200 字或带控制字符、info 超过上限、label_type_list 超过 32 个、tags 超过 40 个或名字太长、discount 有取不出的段或超过 10 段）；没有时空数组"`
	// ActivityDiscounts 是平台活动的折扣。
	ActivityDiscounts []BaseDiscount `json:"activity_discounts" doc:"网易上平台活动的折扣（discount 里 is_activity_discount 不为 0 的段，最多 10 段）：不进资料、不能改，往网易传时原样带回；没有时空数组"`
	// 同步生成电脑版。
	PCImages  []BaseImage `json:"pc_images" doc:"网易上现有的电脑版宣传图（sync_item_info.channel，按图位编号；version 为 0 的是现行配置里没有的旧图位，只读带出、不参与校验）；没有时空数组。更新里没换的图位沿用这些"`
	PCItemID  string      `json:"pc_item_id" doc:"手机版 add-ons 的提交：同步出来的电脑版那件的作品 ID（relate_item_id）；没同步、别的提交为空串"`
	CanSyncPC *bool       `json:"can_synchronize_pc" doc:"手机版 add-ons 的提交：网易说这件作品能不能同步生成电脑版（作品列表里的 can_synchronize_pc，平台定时读列表时记下）；还没读到过、别的提交为 null"`
	PEItemID  string      `json:"pe_item_id" doc:"电脑版的提交：对应的手机版那件的作品 ID（relate_item_id）；别的提交、没有关联时空串"`
	// 前置组件与主包 / 副包。
	DLC           *BaseDLC   `json:"dlc" doc:"手机版 add-ons 的提交：网易上的主包 / 副包（dlc_info 的 dlc_type、dlc_switch、master、slave_list 和顶层的 online_dlc_id；只读显示）；详情里没有 dlc_info、别的提交为 null"`
	Prerequisites []BaseWork `json:"prerequisites" doc:"手机版 add-ons 的提交：网易上的前置组件（prerequisite_items，编号和名字）；没有时空数组"`
}

// ───────────────────────── 从详情里取东西 ─────────────────────────

// baseSnapshot 是从一份详情原文里取出来的。
type baseSnapshot struct {
	form       Form
	extra      baseExtra
	infoImages []string
}

// extractBase 从详情原文里取出资料（规整成资料的写法，取不出的键不要）、对照用的几样、正文里的网易图片地址。原文不是对象时
// 报错。
func extractBase(raw json.RawMessage, platform string) (*baseSnapshot, error) {
	var d map[string]json.RawMessage
	if !bytes.HasPrefix(bytes.TrimSpace(raw), []byte("{")) || json.Unmarshal(raw, &d) != nil {
		return nil, errors.New("网易返回的作品详情不是对象")
	}
	out := &baseSnapshot{form: Form{}, extra: baseExtra{Images: []BaseImage{}, Packages: []BasePackage{}}, infoImages: []string{}}
	text := func(key string) (string, bool) {
		var s string
		if v, ok := d[key]; !ok || json.Unmarshal(v, &s) != nil {
			return "", false
		}
		return s, true
	}
	truncated := func(k string) { out.extra.Truncated = append(out.extra.Truncated, k) }
	if s, ok := text(FieldItemName); ok {
		s = strings.TrimSpace(s)
		clean := strings.TrimSpace(shortText(s, maxBaseTitleRunes))
		if clean != s {
			truncated(FieldItemName)
		}
		out.form.setStr(FieldItemName, clean)
	}
	if s, ok := text(FieldInfo); ok {
		out.infoImages = infoImageURLs(s)
		allowed := setOf(out.infoImages)
		if res := sanitizeInfo(s, nil, allowed); !res.Invalid {
			info := res.HTML
			if utf8.RuneCountInString(info) > MaxInfoRunes {
				// 截短再过滤一遍（截断处半个标签变成文字，结构照旧规整）；过滤会补上结束标签，留些余量。
				truncated(FieldInfo)
				info = sanitizeInfo(string([]rune(info)[:MaxInfoRunes-1000]), nil, allowed).HTML
			}
			if utf8.RuneCountInString(info) <= MaxInfoRunes {
				out.form.setStr(FieldInfo, info)
			}
		}
	}
	for _, k := range []string{FieldPriType, FieldSubType, FieldModSecondType, FieldPrice, FieldPriceRank} {
		if n, ok := looseInt(d[k]); ok {
			out.form[k] = json.RawMessage(strconv.FormatInt(n, 10))
		}
	}
	for _, k := range []string{FieldModVersion, FieldPriceType} {
		if s, ok := text(k); ok && s != "" {
			out.form.setStr(k, s)
		}
	}
	if v, ok := d[FieldLabels]; ok {
		var list []json.RawMessage
		if json.Unmarshal(v, &list) == nil {
			parts := []string{}
			for _, e := range list {
				if len(parts) >= maxBaseLabels {
					truncated(FieldLabels)
					break
				}
				if n, ok := looseInt(e); ok {
					parts = append(parts, strconv.FormatInt(n, 10))
				}
			}
			out.form[FieldLabels] = json.RawMessage("[" + strings.Join(parts, ",") + "]")
		}
	}
	if v, ok := d[FieldTags]; ok {
		var list []json.RawMessage
		if json.Unmarshal(v, &list) == nil {
			tags := []Tag{}
			cut := false
			for _, e := range list {
				if len(tags) >= maxBaseTags {
					cut = true
					break
				}
				var t struct {
					Name   string          `json:"name"`
					Source json.RawMessage `json:"source"`
				}
				if json.Unmarshal(e, &t) != nil || t.Name == "" {
					continue
				}
				name := shortText(t.Name, maxBaseTagRunes)
				if name != t.Name {
					cut = true
				}
				src, _ := looseInt(t.Source)
				tags = append(tags, Tag{Name: name, Source: src})
			}
			if cut {
				truncated(FieldTags)
			}
			b, _ := json.Marshal(tags)
			out.form[FieldTags] = b
		}
	}
	if v, ok := d[FieldIsOriginal]; ok {
		if b, ok := looseBool(v); ok {
			out.form[FieldIsOriginal] = json.RawMessage(strconv.FormatBool(b))
		}
	}
	if v, ok := d[FieldDiscount]; ok {
		// 平台活动的段另记（只读）；取不出的段、超过上限的不进资料，记成截过。
		if own, activity, cut, ok := baseDiscounts(v); ok {
			if cut {
				truncated(FieldDiscount)
			}
			out.form[FieldDiscount] = encodeDiscounts(own)
			if len(activity) > 0 {
				out.extra.ActivityDiscounts = activity
			}
		}
	}

	switch platform {
	case "pe":
		extractPC(d, out)
		extractDLC(d, out)
	case "pc":
		out.extra.PEItemID = relatedItem(d)
	}
	var channels []json.RawMessage
	if json.Unmarshal(d["channel"], &channels) == nil {
		for _, e := range channels {
			var c struct {
				ID      json.RawMessage `json:"channel_id"`
				URL     json.RawMessage `json:"channel_url"`
				Version json.RawMessage `json:"version"`
			}
			id, ok := int64(0), false
			if json.Unmarshal(e, &c) == nil {
				id, ok = looseInt(c.ID)
			}
			if !ok || len(out.extra.Images) >= maxBaseImages {
				continue
			}
			version, _ := looseInt(c.Version)
			out.extra.Images = append(out.extra.Images, BaseImage{Slot: int(id), URL: mediaURL(c.URL), Version: int(version)})
		}
		sort.SliceStable(out.extra.Images, func(i, j int) bool { return out.extra.Images[i].Slot < out.extra.Images[j].Slot })
	}
	var videos []json.RawMessage
	if json.Unmarshal(d["video_info_list"], &videos) == nil && len(videos) > 0 {
		var v struct {
			URL   json.RawMessage `json:"url"`
			Cover json.RawMessage `json:"cover"`
			Size  json.RawMessage `json:"size"`
		}
		if json.Unmarshal(videos[0], &v) == nil {
			size, _ := looseInt(v.Size)
			out.extra.Video = &BaseVideo{URL: mediaURL(v.URL), Cover: mediaURL(v.Cover), Size: size}
		}
	}
	var res []json.RawMessage
	if json.Unmarshal(d["res"], &res) == nil {
		for _, e := range res {
			var r struct {
				Name string `json:"res_name"`
				Info struct {
					Size json.RawMessage `json:"res_size"`
					MD5  string          `json:"res_md5"`
				} `json:"res_info"`
			}
			if json.Unmarshal(e, &r) != nil || len(out.extra.Packages) >= maxBasePackages {
				continue
			}
			size, _ := looseInt(r.Info.Size)
			out.extra.Packages = append(out.extra.Packages, BasePackage{Name: shortText(path.Base(strings.ReplaceAll(r.Name, "\\", "/")), 200),
				Size: size, MD5: shortText(r.Info.MD5, 64)})
		}
	}
	if s, ok := text("item_version"); ok {
		out.extra.ItemVersion = shortText(s, 32)
	}
	if s, ok := text("status"); ok {
		out.extra.ItemStatus = shortText(s, 32)
	}
	if s, ok := text("apply_review_time"); ok {
		out.extra.ApplyReviewTime = shortText(s, 64)
	}
	return out, nil
}

// infoImageURLs 是一段正文里 img 的 src 中 AllowedMediaURL 的那些（按出现的先后、去重，最多 maxInfoImageURLs 个）。
func infoImageURLs(raw string) []string {
	out := []string{}
	if raw == "" {
		return out
	}
	nodes, err := html.ParseFragment(strings.NewReader(raw), &html.Node{Type: html.ElementNode, Data: "body", DataAtom: atom.Body})
	if err != nil {
		return out
	}
	seen := map[string]bool{}
	stack := make([]*html.Node, 0, len(nodes))
	for i := len(nodes) - 1; i >= 0; i-- {
		stack = append(stack, nodes[i])
	}
	for len(stack) > 0 && len(out) < maxInfoImageURLs {
		n := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if n.Type == html.ElementNode && n.DataAtom == atom.Img {
			for _, a := range n.Attr {
				if a.Namespace == "" && strings.EqualFold(a.Key, "src") {
					if AllowedMediaURL(a.Val) && !seen[a.Val] {
						seen[a.Val] = true
						out = append(out, a.Val)
					}
					break
				}
			}
		}
		for c := n.LastChild; c != nil; c = c.PrevSibling {
			stack = append(stack, c)
		}
	}
	return out
}

func setOf(list []string) map[string]bool {
	out := make(map[string]bool, len(list))
	for _, s := range list {
		out[s] = true
	}
	return out
}

// mediaURL 取一个地址字段（字符串，或者 {url: 字符串}）：是 AllowedMediaURL 的才给。
func mediaURL(raw json.RawMessage) *string {
	var s string
	if json.Unmarshal(raw, &s) != nil {
		var o struct {
			URL string `json:"url"`
		}
		if json.Unmarshal(raw, &o) != nil {
			return nil
		}
		s = o.URL
	}
	if !AllowedMediaURL(s) {
		return nil
	}
	return &s
}

// looseInt 认整数、写成字符串的整数（网易的回复有时这样）。
func looseInt(raw json.RawMessage) (int64, bool) {
	raw = bytes.TrimSpace(raw)
	if n, ok := jsonInt(raw); ok {
		return n, true
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		if n, err := strconv.ParseInt(strings.TrimSpace(s), 10, 64); err == nil {
			return n, true
		}
	}
	return 0, false
}

// looseBool 认 true / false、1 / 0。
func looseBool(raw json.RawMessage) (bool, bool) {
	var b bool
	if json.Unmarshal(raw, &b) == nil {
		return b, true
	}
	if n, ok := looseInt(raw); ok && (n == 0 || n == 1) {
		return n == 1, true
	}
	return false, false
}

// shortText 去掉控制字符、截到 n 个字。
func shortText(s string, n int) string {
	s = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, s)
	if utf8.RuneCountInString(s) > n {
		s = string([]rune(s)[:n])
	}
	return s
}

// ───────────────────────── 读、存 ─────────────────────────

// baseRow 是 submission_bases 的一行（不含原文）。
type baseRow struct {
	status      string
	seed        sql.NullString
	form        sql.NullString
	extra       sql.NullString
	infoImages  string
	fetchedAt   sql.NullInt64
	requestedAt int64
	errText     sql.NullString
	errorAt     sql.NullInt64
	prefilledAt sql.NullInt64
	// prefilled：预填所依据的现状（见文件开头；预填之前、升级之前预填的为空）。
	prefilled sql.NullString
	timeouts  int
	// listSyncPC、listCanSync：这份提交的上架项上记下的作品列表里的 sync_pc_flag、can_synchronize_pc（0024；没读到过为空）。
	listSyncPC  sql.NullInt64
	listCanSync sql.NullInt64
}

func loadBase(ctx context.Context, q db.Querier, submissionID int64) (*baseRow, error) {
	var r baseRow
	err := q.QueryRowContext(ctx, `SELECT b.status, b.seed, b.form, b.extra, b.info_images, b.fetched_at, b.requested_at, b.error, b.error_at,
		b.prefilled_at, b.prefilled, b.timeouts, l.sync_pc_flag, l.can_sync_pc
		FROM submission_bases b JOIN submissions x ON x.id = b.submission_id LEFT JOIN listings l ON l.id = x.listing_id
		WHERE b.submission_id = ?`, submissionID).Scan(&r.status, &r.seed, &r.form, &r.extra, &r.infoImages,
		&r.fetchedAt, &r.requestedAt, &r.errText, &r.errorAt, &r.prefilledAt, &r.prefilled, &r.timeouts, &r.listSyncPC, &r.listCanSync)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &r, nil
}

// baseForm 是快照里的资料（没读到过时为 nil）。
func (r *baseRow) baseForm() Form {
	if r == nil || !r.form.Valid {
		return nil
	}
	f, err := parseForm(r.form.String)
	if err != nil {
		return nil
	}
	return f
}

// basisForm 是"改了哪些键"的依据（r10 M3）：预填时记下的依据（prefilled）里有的键用它，没有的用这份现状 form。升级到 0028 之前
// 预填、又已经重读过现状的草稿（prefilled 为空）退回用最近一次的快照当依据（r10 复查提过）：真机上没有这种草稿（2026-12-09
// 负责人删了唯一的旧提交），不再处理。
func basisForm(form Form, prefilled sql.NullString) Form {
	out := form.clone()
	if prefilled.Valid {
		if p, err := parseForm(prefilled.String); err == nil {
			for k, v := range p {
				out[k] = v
			}
		}
	}
	return out
}

// env 是按这份快照规整资料要的：正文里认的网易图片地址、原有标签的 source。
func (r *baseRow) env() formEnv {
	var e formEnv
	if r == nil {
		return e
	}
	var urls []string
	if json.Unmarshal([]byte(r.infoImages), &urls) == nil {
		e.baseImages = setOf(urls)
	}
	if f := r.baseForm(); f != nil {
		if tags, ok := f.tags(); ok {
			e.baseTags = make(map[string]int64, len(tags))
			for _, t := range tags {
				e.baseTags[t.Name] = t.Source
			}
		}
	}
	return e
}

// view 是详情里的 base。同步生成电脑版那几样只给手机版 add-ons 的提交（快照里有也不给：b71 之前不分平台都取了）；电脑版的
// 提交给对应的手机版那件（pe_item_id）。
func (r *baseRow) view(sub *Submission) *BaseView {
	v := &BaseView{Status: r.status, FetchedAt: ptr(r.fetchedAt), RefreshAfter: r.requestedAt + int64(BaseRefreshEvery/time.Second),
		Images: []BaseImage{}, Packages: []BasePackage{}, Truncated: []string{}, ActivityDiscounts: []BaseDiscount{}, PCImages: []BaseImage{},
		Prerequisites: []BaseWork{}}
	if r.status == BaseFailed {
		v.Error, v.ErrorAt = r.errText.String, ptr(r.errorAt)
	}
	if f := r.baseForm(); f != nil {
		m := map[string]json.RawMessage(f)
		v.Form = &m
	}
	var ex baseExtra
	if r.extra.Valid && json.Unmarshal([]byte(r.extra.String), &ex) == nil {
		if ex.Images != nil {
			v.Images = ex.Images
		}
		if ex.Packages != nil {
			v.Packages = ex.Packages
		}
		v.Video, v.ItemVersion, v.ItemStatus, v.ApplyReviewTime = ex.Video, ex.ItemVersion, ex.ItemStatus, ex.ApplyReviewTime
		if ex.Truncated != nil {
			v.Truncated = ex.Truncated
		}
		if ex.ActivityDiscounts != nil {
			v.ActivityDiscounts = ex.ActivityDiscounts
		}
		if ex.PCImages != nil {
			v.PCImages = ex.PCImages
		}
		v.PCItemID, v.CanSyncPC, v.PEItemID = ex.PCItemID, ex.CanSyncPC, ex.PEItemID
		v.DLC = ex.DLC
		if ex.Prerequisites != nil {
			v.Prerequisites = ex.Prerequisites
		}
	}
	if c := nullBool(r.listCanSync); c != nil {
		v.CanSyncPC = c
	}
	if !supported(sub) {
		if sub.Platform == "pc" && v.PEItemID == "" {
			v.PEItemID = v.PCItemID // b71 之前电脑版的快照把 relate_item_id 记在这里
		}
		v.PCImages, v.PCItemID, v.CanSyncPC, v.DLC, v.Prerequisites = []BaseImage{}, "", nil, nil, []BaseWork{}
		if v.Form != nil {
			for k := range *v.Form {
				if addonsKey(k) {
					delete(*v.Form, k)
				}
			}
		}
	}
	if sub.Platform != "pc" {
		v.PEItemID = ""
	}
	return v
}

// nullBool 是库里可以为空的 0 / 1。
func nullBool(n sql.NullInt64) *bool {
	if !n.Valid {
		return nil
	}
	b := n.Int64 != 0
	return &b
}

// BaseFor 是详情里的 base：更新类的提交在网易上的现状；新建作品的、没有快照的（上一版就结束了的提交）为 nil。
func (s *Store) BaseFor(ctx context.Context, sub *Submission) (*BaseView, error) {
	if sub.Kind != KindUpdate {
		return nil, nil
	}
	r, err := loadBase(ctx, s.DB, sub.ID)
	if err != nil || r == nil {
		return nil, err
	}
	return r.view(sub), nil
}

// baseState 是一份更新类提交的现状，核对用（ruleBuilder）。
type baseState struct {
	read   bool   // 读到过（有快照：即使后来重读失败，旧的照旧用）
	failed string // 最近一次读失败的原因（status 是 failed 时）
	facts  Form   // 快照里的资料，不含 info、item_name（核对定价、类别用不着，正文可能很长）；没读到过时为 nil
	// title、infoVisible：快照里的作品名、正文有没有可见文字。更新类的资料里没有这两个键时是"照网易上的"，item_name、info
	// 两条 blockers 按它们判断。
	title       string
	infoVisible bool
	// 同步生成电脑版：can_synchronize_pc（作品列表里的，没读到过时取详情里的，都没有时 nil）、作品列表里的 sync_pc_flag（详情里
	// 没有 sync_pc 时用它）、快照里的电脑版介绍（facts 里不带，比"改没改"用）。
	canSyncPC  *bool
	listSyncPC *bool
	pcInfo     sql.NullString
	// basis、basisPCInfo：比"用户改了哪些键"的依据（basisForm：预填所依据的现状，没有时同 facts、pcInfo；同样不含 info、
	// item_name、pc_info）。facts 是网易上此刻的事实（同步了没有之类），basis 只拿来比改没改。
	basis       Form
	basisPCInfo sql.NullString
}

// pcSynced：网易上这件已经同步生成了电脑版（详情的 sync_pc_flag；详情里没有时看作品列表的）。只对手机版 add-ons 有意义
// （调用方看 supported）。
func (b *baseState) pcSynced() bool {
	if b == nil || !b.read {
		return false
	}
	if v, ok := b.facts[FieldSyncPC]; ok {
		return string(v) == "true"
	}
	return b.listSyncPC != nil && *b.listSyncPC
}

// baseStates 是一批提交的现状，键是提交编号；没有现状那一行的不在里面。
func baseStates(ctx context.Context, q db.Querier, ids []int64) (map[int64]baseState, error) {
	out := map[int64]baseState{}
	if len(ids) == 0 {
		return out, nil
	}
	args := make([]any, len(ids))
	for i, id := range ids {
		args[i] = id
	}
	rows, err := q.QueryContext(ctx, `SELECT b.submission_id, b.status, COALESCE(b.error, ''),
			json_remove(b.form, '$.info', '$.item_name', '$.pc_info'), COALESCE(json_extract(b.form, '$.item_name'), ''),
			COALESCE(json_extract(b.form, '$.info'), ''), COALESCE(b.extra, '{}'), json_extract(b.form, '$.pc_info'),
			l.sync_pc_flag, l.can_sync_pc, json_remove(b.prefilled, '$.info', '$.item_name', '$.pc_info'),
			json_extract(b.prefilled, '$.pc_info'), json_type(b.prefilled, '$.pc_info')
		FROM submission_bases b JOIN submissions x ON x.id = b.submission_id LEFT JOIN listings l ON l.id = x.listing_id
		WHERE b.submission_id IN (`+placeholders(len(ids))+`)`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var status, failure, title, info, extra string
		var facts, pcInfo, prefilled, prefilledPC, prefilledPCType sql.NullString
		var listSync, listCan sql.NullInt64
		if err := rows.Scan(&id, &status, &failure, &facts, &title, &info, &extra, &pcInfo, &listSync, &listCan, &prefilled, &prefilledPC,
			&prefilledPCType); err != nil {
			return nil, err
		}
		st := baseState{title: strings.TrimSpace(title), infoVisible: sanitizeInfo(info, nil, nil).Visible, pcInfo: pcInfo,
			listSyncPC: nullBool(listSync), canSyncPC: nullBool(listCan)}
		var ex baseExtra
		if st.canSyncPC == nil && json.Unmarshal([]byte(extra), &ex) == nil {
			st.canSyncPC = ex.CanSyncPC
		}
		if status == BaseFailed {
			st.failed = failure
		}
		if facts.Valid {
			if f, err := parseForm(facts.String); err == nil {
				st.read, st.facts = true, f
			}
		}
		st.basis, st.basisPCInfo = st.facts, pcInfo
		if st.facts != nil && prefilled.Valid {
			st.basis = basisForm(st.facts, prefilled)
			if prefilledPCType.Valid {
				st.basisPCInfo = prefilledPC
			}
		}
		out[id] = st
	}
	return out, rows.Err()
}

// kickChan 是叫醒读现状的后台的通道（容量 1：叫过还没醒的不再叠）。
func (s *Store) kickChan() chan struct{} {
	s.kickOnce.Do(func() { s.kick = make(chan struct{}, 1) })
	return s.kick
}

func (s *Store) kickBases() {
	select {
	case s.kickChan() <- struct{}{}:
	default:
	}
}

// BaseKick 是叫醒读现状的后台的通道：建了更新类的草稿、要求重读时会往里放一个（cmd/arris 的后台循环等它或者定时）。
func (s *Store) BaseKick() <-chan struct{} { return s.kickChan() }

// RunBaseReads 读一轮到期的现状（status 是 pending、提交是草稿、已退回、待审批的），返回处理了几件（读到、复用、记失败、记一次
// 超时都算）。没有接 Bases 时什么都不做。各网易账号各读各的（同时进行；账号管理器里同一个账号本来就是串行的），一个账号里
// 按要求的先后：还没读到过的先看能不能复用同一上架项的快照；再看这个账号的预算，没有了就留到下一轮；读失败、超时之后这个
// 账号这一轮不再读。ctx 取消（服务退出）时停下，正在读的那件照旧是 pending（下次启动再读）。
func (s *Store) RunBaseReads(ctx context.Context) (int, error) {
	if s.Bases == nil {
		return 0, nil
	}
	rows, err := s.DB.QueryContext(ctx, `SELECT b.submission_id, s.account_id, s.platform, COALESCE(s.listing_id, 0), COALESCE(l.item_id, ''),
			b.form IS NOT NULL
		FROM submission_bases b JOIN submissions s ON s.id = b.submission_id LEFT JOIN listings l ON l.id = s.listing_id
		WHERE b.status = 'pending' AND s.state IN ('draft', 'returned', 'pending')
		ORDER BY b.requested_at, b.submission_id LIMIT ?`, baseBatch)
	if err != nil {
		return 0, err
	}
	groups := map[int64][]baseJob{}
	var accounts []int64
	for rows.Next() {
		var j baseJob
		if err := rows.Scan(&j.id, &j.accountID, &j.platform, &j.listingID, &j.itemID, &j.read); err != nil {
			rows.Close()
			return 0, err
		}
		if _, ok := groups[j.accountID]; !ok {
			accounts = append(accounts, j.accountID)
		}
		groups[j.accountID] = append(groups[j.accountID], j)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	var wg sync.WaitGroup
	var mu sync.Mutex
	n := 0
	var errs []error
	for _, acc := range accounts {
		jobs := groups[acc]
		wg.Go(func() {
			k, err := s.readAccountBases(ctx, acc, jobs)
			mu.Lock()
			n += k
			if err != nil {
				errs = append(errs, err)
			}
			mu.Unlock()
		})
	}
	wg.Wait()
	return n, errors.Join(errs...)
}

// baseJob 是一件要读的现状。
type baseJob struct {
	id        int64
	accountID int64
	platform  string
	listingID int64
	itemID    string
	read      bool // 读到过（要求了重读的）：不复用别的提交的
}

// readAccountBases 读一个账号的这些现状（见 RunBaseReads）。
func (s *Store) readAccountBases(ctx context.Context, acc int64, jobs []baseJob) (int, error) {
	n := 0
	for _, j := range jobs {
		if ctx.Err() != nil {
			return n, nil
		}
		if !j.read {
			reused, err := s.reuseBase(ctx, j)
			if err != nil {
				return n, err
			}
			if reused {
				n++
				continue
			}
		}
		if j.itemID == "" {
			readErr := errors.New("上架项没有作品 ID")
			if err := s.failBase(context.WithoutCancel(ctx), j.id, readErr); err != nil {
				return n, err
			}
			s.logReadFailure(j, readErr)
			n++
			continue
		}
		if !s.takeBudget(acc) {
			return n, nil // 这个账号这一分钟的预算用完了：留 pending，下一轮再读
		}
		rctx, cancel := context.WithTimeout(ctx, cmp.Or(s.baseReadTimeout, BaseReadTimeout))
		data, readErr := s.Bases.ReadItemDetail(rctx, j.accountID, j.platform, j.itemID)
		timedOut := readErr != nil && rctx.Err() != nil && ctx.Err() == nil
		cancel()
		if ctx.Err() != nil {
			return n, nil // 服务退出：这件照旧是 pending
		}
		if timedOut {
			if err := s.noteBaseTimeout(context.WithoutCancel(ctx), j.id); err != nil {
				return n, err
			}
			s.logReadFailure(j, fmt.Errorf("读取超时（等了 %s）", cmp.Or(s.baseReadTimeout, BaseReadTimeout)))
			return n + 1, nil // 这个账号多半正忙：这一轮不再读它
		}
		var snap *baseSnapshot
		if readErr == nil {
			if len(data) > MaxBaseBytes {
				readErr = fmt.Errorf("网易返回的作品详情超过 %d KiB", MaxBaseBytes>>10)
			} else {
				snap, readErr = extractBase(data, j.platform)
			}
		}
		if readErr != nil {
			if err := s.failBase(context.WithoutCancel(ctx), j.id, readErr); err != nil {
				return n, err
			}
			s.logReadFailure(j, readErr)
			return n + 1, nil // 读失败：这个账号这一轮不再读
		}
		form, err := snap.form.encode()
		if err != nil {
			return n, err
		}
		extra, err := json.Marshal(snap.extra)
		if err != nil {
			return n, err
		}
		raw := string(data)
		if err := s.storeBase(context.WithoutCancel(ctx), j.id, storedBase{raw: &raw, form: form, extra: string(extra),
			infoImages: snap.infoImages, fetchedAt: s.now()}); err != nil {
			return n, err
		}
		s.baseMu.Lock()
		delete(s.readFails, j.id)
		s.baseMu.Unlock()
		n++
	}
	return n, nil
}

// logReadFailure 记一行 WARN：读一件现状失败了（含超时、账号未登录）——提交编号、账号编号、平台、原因、这是连续第几次（读成功
// 清零，只记在内存里）。不写作品名、正文；原因是网易或账号管理器给的说明（截到 300 字，邮箱已经打码）。被预算挡住、留到下一轮
// 的不算失败，不记。
func (s *Store) logReadFailure(j baseJob, reason error) {
	s.baseMu.Lock()
	if s.readFails == nil {
		s.readFails = map[int64]int{}
	}
	s.readFails[j.id]++
	n := s.readFails[j.id]
	s.baseMu.Unlock()
	log := s.Log
	if log == nil {
		log = slog.Default()
	}
	log.Warn("读取提交的网易现状失败", "submission", j.id, "account", j.accountID, "platform", j.platform, "reason", baseErrorText(reason),
		"attempt", n)
}

// takeBudget 从账号 acc 这一分钟的预算里拿一次；没有了返回假。
func (s *Store) takeBudget(acc int64) bool {
	now := s.now()
	window := int64(BaseBudgetWindow / time.Second)
	s.baseMu.Lock()
	defer s.baseMu.Unlock()
	if s.budget == nil {
		s.budget = map[int64][]int64{}
	}
	kept := s.budget[acc][:0]
	for _, at := range s.budget[acc] {
		if now-at < window {
			kept = append(kept, at)
		}
	}
	if len(kept) >= BaseReadsPerAccount {
		s.budget[acc] = kept
		return false
	}
	s.budget[acc] = append(kept, now)
	return true
}

// reuseBase：同一个上架项 BaseReuseWithin 里别的提交读到过快照时，拿来给这一件（不读网易）。
func (s *Store) reuseBase(ctx context.Context, j baseJob) (bool, error) {
	if j.listingID == 0 {
		return false, nil
	}
	var raw sql.NullString
	var form, extra, images string
	var fetchedAt int64
	err := s.DB.QueryRowContext(ctx, `SELECT b.raw, b.form, b.extra, b.info_images, b.fetched_at FROM submission_bases b
		JOIN submissions x ON x.id = b.submission_id
		WHERE x.listing_id = ? AND b.submission_id <> ? AND b.form IS NOT NULL AND b.fetched_at >= ?
		ORDER BY b.fetched_at DESC, b.submission_id DESC LIMIT 1`, j.listingID, j.id, s.now()-int64(BaseReuseWithin/time.Second)).
		Scan(&raw, &form, &extra, &images, &fetchedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var urls []string
	_ = json.Unmarshal([]byte(images), &urls)
	b := storedBase{form: form, extra: extra, infoImages: urls, fetchedAt: fetchedAt}
	if raw.Valid {
		b.raw = &raw.String
	}
	return true, s.storeBase(context.WithoutCancel(ctx), j.id, b)
}

func (s *Store) failBase(ctx context.Context, id int64, readErr error) error {
	_, err := s.DB.ExecContext(ctx, `UPDATE submission_bases SET status = 'failed', error = ?, error_at = ?, timeouts = 0
		WHERE submission_id = ? AND status = 'pending'`, baseErrorText(readErr), s.now(), id)
	return err
}

func baseErrorText(err error) string {
	msg := strings.TrimSpace(err.Error())
	if utf8.RuneCountInString(msg) > maxBaseErrorRunes {
		msg = string([]rune(msg)[:maxBaseErrorRunes]) + "…"
	}
	if msg == "" {
		msg = "读取失败"
	}
	return msg
}

// noteBaseTimeout 记一次读超时：不到 BaseTimeoutsToFail 次的留 pending（下一轮自动再读），到了记 failed。
func (s *Store) noteBaseTimeout(ctx context.Context, id int64) error {
	msg := fmt.Sprintf("读取超时（账号可能正忙），连续 %d 次，请稍后重读", BaseTimeoutsToFail)
	_, err := s.DB.ExecContext(ctx, `UPDATE submission_bases SET timeouts = timeouts + 1,
			status = CASE WHEN timeouts + 1 >= ? THEN 'failed' ELSE status END,
			error = CASE WHEN timeouts + 1 >= ? THEN ? ELSE error END,
			error_at = CASE WHEN timeouts + 1 >= ? THEN ? ELSE error_at END
		WHERE submission_id = ? AND status = 'pending'`, BaseTimeoutsToFail, BaseTimeoutsToFail, msg, BaseTimeoutsToFail, s.now(), id)
	return err
}

// storedBase 是要存的一份现状（读到的，或者复用别的提交的）。
type storedBase struct {
	raw        *string // 原文；复用的那一份原文已经清掉时为 nil
	form       string
	extra      string
	infoImages []string
	fetchedAt  int64
}

// storeBase 存一份现状（只存进还是 pending 的那一行），顺带在提交能改时预填（prefillDueTx）。
func (s *Store) storeBase(ctx context.Context, id int64, b storedBase) error {
	return db.Tx(ctx, s.DB, func(tx *sql.Tx) error {
		cur, err := loadBase(ctx, tx, id)
		if err != nil || cur == nil || cur.status != BasePending {
			return err
		}
		// 正文里认的地址：历次快照的并集（用户的资料可能还引用着上一份里的图）。
		var urls []string
		_ = json.Unmarshal([]byte(cur.infoImages), &urls)
		seen := setOf(urls)
		for _, u := range b.infoImages {
			if !seen[u] && len(urls) < maxInfoImageURLs {
				seen[u] = true
				urls = append(urls, u)
			}
		}
		if urls == nil {
			urls = []string{}
		}
		images, _ := json.Marshal(urls)
		// 预填过的：先把依据定下来（没记过依据的——升级之前预填的——拿换掉之前的这份现状当依据），再换现状（r10 M3）。
		var basis any
		if cur.prefilledAt.Valid {
			if old := cur.baseForm(); old != nil || cur.prefilled.Valid {
				text, err := formBasis(basisForm(old, cur.prefilled))
				if err != nil {
					return err
				}
				basis = text
			}
		}
		if _, err := tx.ExecContext(ctx, `UPDATE submission_bases SET status = 'ready', raw = ?, form = ?, extra = ?, info_images = ?,
			fetched_at = ?, error = NULL, error_at = NULL, timeouts = 0, prefilled = COALESCE(?, prefilled) WHERE submission_id = ?`,
			b.raw, b.form, b.extra, string(images), b.fetchedAt, basis, id); err != nil {
			return err
		}
		return s.prefillDueTx(ctx, tx, id)
	})
}

// formBasis 是依据存进库的写法：只留 prefillKeys；值逐字照资料的写法（不转义 <>&，比的时候按字节比）。
func formBasis(f Form) (string, error) {
	out := map[string]json.RawMessage{}
	for _, k := range prefillKeys {
		if v, ok := f[k]; ok {
			out[k] = v
		}
	}
	b, err := encodeBody(out)
	return string(b), err
}

// prefillDueTx 在该预填的时候预填：读到过现状、有建草稿时的资料（seed）、还没预填过、提交这时能改（草稿、已退回）。读到时
// 提交已经提交审批了的，等撤回、被退回到能改时再补（Withdraw、Return 里调它）。已经预填过的，这时让没改过的键跟着现状走
// （followBaseTx，r10 M3）。
func (s *Store) prefillDueTx(ctx context.Context, tx *sql.Tx, id int64) error {
	cur, err := loadBase(ctx, tx, id)
	if err != nil || cur == nil || !cur.seed.Valid || !cur.form.Valid {
		return err
	}
	sub, err := load(ctx, tx, id)
	if err != nil || !editable(sub.State) || sub.Kind != KindUpdate {
		return err
	}
	if cur.prefilledAt.Valid {
		return s.followBaseTx(ctx, tx, sub, cur)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE submission_bases SET prefilled_at = ? WHERE submission_id = ?`, s.now(), id); err != nil {
		return err
	}
	return s.prefillTx(ctx, tx, sub, cur)
}

// prefillTx 把现状里的 prefillKeys 预填进资料（见文件开头）。现状里的值过不了资料的检查的那个键不填（也不算进基准）；
// 预填后的资料过不了检查（比如太大）就整个不预填。审计记成系统做的（不论是后台读到时，还是用户撤回时顺带做的）。
func (s *Store) prefillTx(ctx context.Context, tx *sql.Tx, sub *Submission, base *baseRow) error {
	seed, err := parseForm(base.seed.String)
	if err != nil {
		return nil
	}
	files, err := filesOf(ctx, tx, sub.ID)
	if err != nil {
		return err
	}
	env := base.env()
	env.images, env.platform = detailImages(files[sub.ID]), sub.Platform
	have := base.baseForm()
	next, baseline := sub.Form.clone(), seed.clone()
	basis := Form{}
	var filled []string
	for _, k := range prefillKeys {
		v, ok := have[k]
		if !ok || (addonsKey(k) && pcOff(sub.Platform, next)) { // 不适用的电脑版这一组按不认识的键：不预填（主类别排在前面，已预填）
			continue
		}
		single, _, _, err := normalizeForm(Form{k: v}, env)
		if err != nil {
			continue
		}
		v = single[k]
		baseline[k] = v
		basis[k] = v
		if sameValue(sub.Form[k], seed[k]) {
			next[k] = v
			filled = append(filled, k)
		}
	}
	basisText, err := formBasis(basis)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE submission_bases SET prefilled = ? WHERE submission_id = ?`, basisText, sub.ID); err != nil {
		return err
	}
	_, title, text, err := normalizeForm(next, env)
	if err != nil {
		return nil
	}
	baselineForm, _, _, err := normalizeForm(baseline, env)
	if err != nil {
		return nil
	}
	digest := changeDigest(baselineForm, sub.Platform)
	if text == sub.FormText && digest == sub.InitialDigest {
		return nil
	}
	if _, err := tx.ExecContext(ctx, `UPDATE submissions SET form = ?, title = ?, form_schema = ?, initial_form_digest = ?,
		revision = revision + 1, updated_at = ? WHERE id = ?`, text, title, FormSchema, digest, s.now(), sub.ID); err != nil {
		return err
	}
	if filled == nil {
		filled = []string{}
	}
	var rev int64
	if err := tx.QueryRowContext(ctx, `SELECT revision FROM submissions WHERE id = ?`, sub.ID).Scan(&rev); err != nil {
		return err
	}
	return s.audit(context.Background(), tx, ActionFormPrefilled, sub.ID, map[string]any{"fields": filled, "revision": rev})
}

// followBaseTx：重读到新的现状之后（提交能改时），没改过的键（资料里的值和依据一样）跟着新现状走——值和依据都换成新的；
// 改过的保留（r10 M3）。"至少改了点什么"的基准跟着换成"建草稿时的资料 + 新的依据"。新现状里过不了资料检查的键不动。
func (s *Store) followBaseTx(ctx context.Context, tx *sql.Tx, sub *Submission, base *baseRow) error {
	seed, err := parseForm(base.seed.String)
	if err != nil {
		return nil
	}
	files, err := filesOf(ctx, tx, sub.ID)
	if err != nil {
		return err
	}
	env := base.env()
	env.images, env.platform = detailImages(files[sub.ID]), sub.Platform
	have, basis := base.baseForm(), basisForm(Form{}, base.prefilled)
	next, newBasis := sub.Form.clone(), basis.clone()
	var moved []string
	for _, k := range prefillKeys {
		v, ok := have[k]
		if !ok || (addonsKey(k) && pcOff(sub.Platform, next)) {
			continue
		}
		single, _, _, err := normalizeForm(Form{k: v}, env)
		if err != nil {
			continue
		}
		v = single[k]
		b, prefilled := basis[k]
		if !prefilled || sameValue(v, b) {
			continue // 没预填过的键不动（重读不新预填）；这个键网易上没变
		}
		if sameValue(sub.Form[k], basis[k]) { // 用户没改过：跟着新现状走
			next[k], newBasis[k] = v, v
			moved = append(moved, k)
		}
	}
	if len(moved) == 0 {
		return nil
	}
	baseline := seed.clone()
	for k, v := range newBasis {
		baseline[k] = v
	}
	_, title, text, err := normalizeForm(next, env)
	if err != nil {
		return nil
	}
	baselineForm, _, _, err := normalizeForm(baseline, env)
	if err != nil {
		return nil
	}
	basisText, err := formBasis(newBasis)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE submission_bases SET prefilled = ? WHERE submission_id = ?`, basisText, sub.ID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE submissions SET form = ?, title = ?, form_schema = ?, initial_form_digest = ?,
		revision = revision + 1, updated_at = ? WHERE id = ?`, text, title, FormSchema, changeDigest(baselineForm, sub.Platform), s.now(),
		sub.ID); err != nil {
		return err
	}
	var rev int64
	if err := tx.QueryRowContext(ctx, `SELECT revision FROM submissions WHERE id = ?`, sub.ID).Scan(&rev); err != nil {
		return err
	}
	return s.audit(context.Background(), tx, ActionFormPrefilled, sub.ID, map[string]any{"fields": moved, "refresh": true, "revision": rev})
}

// RefreshBase 要求重读这份提交在网易上的现状：只有提交人，只在草稿、已退回时，只有更新类的提交（409 bad_kind）。限频两道，
// 都要过（429 refresh_too_soon，带 retry_after，取两者里要等得久的）：同一个人 BaseRefreshPerUser 一次（不论哪一份提交）；
// 同一份提交离上一次要求（建草稿也算）BaseRefreshEvery。之前读到的快照留着，读到新的再换；读到时资料里预填过、用户没改过的
// 键跟着新现状走，改过的不动（followBaseTx，r10 M3）；连续超时的次数清零。按人的那一道记在内存里（重启后清零）。
func (s *Store) RefreshBase(ctx context.Context, a Actor, id int64) (*View, error) {
	now := s.now()
	perUser := int64(BaseRefreshPerUser / time.Second)
	s.baseMu.Lock()
	if s.refreshed == nil {
		s.refreshed = map[int64]int64{}
	}
	last, had := s.refreshed[a.UserID]
	userWait := int64(0)
	if had {
		userWait = last + perUser - now
	}
	if userWait <= 0 {
		s.refreshed[a.UserID] = now // 先占上；下面失败了再还回去
	}
	s.baseMu.Unlock()
	undo := func() {
		s.baseMu.Lock()
		defer s.baseMu.Unlock()
		if s.refreshed[a.UserID] == now {
			if had {
				s.refreshed[a.UserID] = last
			} else {
				delete(s.refreshed, a.UserID)
			}
		}
	}
	err := db.Tx(ctx, s.DB, func(tx *sql.Tx) error {
		sub, err := mutable(ctx, tx, a, id, nil)
		if err != nil {
			return err
		}
		if sub.Kind != KindUpdate {
			return apperr.New(http.StatusConflict, "bad_kind", "只有更新已有上架项的提交有网易上的现状")
		}
		cur, err := loadBase(ctx, tx, id)
		if err != nil {
			return err
		}
		wait := userWait
		if cur != nil {
			wait = max(wait, cur.requestedAt+int64(BaseRefreshEvery/time.Second)-now)
		}
		if wait > 0 {
			return &RetryError{After: time.Duration(wait) * time.Second, app: apperr.New(http.StatusTooManyRequests, "refresh_too_soon",
				fmt.Sprintf("刚要求过重读，%d 秒后再试", wait))}
		}
		if cur == nil {
			_, err := tx.ExecContext(ctx, `INSERT INTO submission_bases (submission_id, status, requested_at) VALUES (?, 'pending', ?)`, id, now)
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE submission_bases SET status = 'pending', requested_at = ?, error = NULL, error_at = NULL,
			timeouts = 0 WHERE submission_id = ?`, now, id)
		return err
	})
	if err != nil {
		undo()
		return nil, err
	}
	s.kickBases()
	return s.Get(ctx, a, id)
}
