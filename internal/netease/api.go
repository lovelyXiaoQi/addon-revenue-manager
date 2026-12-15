package netease

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Platform 是作品所在的平台：手机版（pe）或电脑版（pc）。
type Platform string

const (
	PlatformPE Platform = "pe"
	PlatformPC Platform = "pc"
)

// segment 是接口路径里的平台段：电脑版在网易接口里叫 comp。
func (p Platform) segment() (string, bool) {
	switch p {
	case PlatformPE:
		return "pe", true
	case PlatformPC:
		return "comp", true
	}
	return "", false
}

// ErrNotLoggedIn 表示会话已失效（网易回 status=no_login 或 HTTP 401），要重新登录或重新粘贴 Cookie。
var ErrNotLoggedIn = errors.New("网易登录已失效")

// APIError 是开发者平台接口除“未登录”外的失败：连不上、HTTP 错误、status 不是 ok、回复格式不对。
type APIError struct {
	HTTPStatus int    // 0 表示没拿到回复
	Status     string // 回复里的 status（不是 ok 时）
	Message    string // 网易给的 msg / message；或本包的中文说明（Status 为空时）
	err        error
}

func (e *APIError) Error() string {
	switch {
	case e.Status != "" && e.Message != "":
		return "网易开发者平台返回错误（status=" + e.Status + "）：" + e.Message
	case e.Status != "":
		return "网易开发者平台返回错误（status=" + e.Status + "）"
	case e.Message != "":
		return e.Message
	}
	return fmt.Sprintf("网易开发者平台请求失败（HTTP %d）", e.HTTPStatus)
}

// Unwrap 返回网络错误、取消等底层原因。
func (e *APIError) Unwrap() error { return e.err }

func formatError(what string) *APIError {
	return &APIError{HTTPStatus: http.StatusOK, Message: "网易返回的" + what + "格式不对"}
}

// apiGet 调一个开发者平台接口，返回回复里的 data。
// HTTP 200 不等于成功：status 必须是 "ok"（缺了也算失败）。
func (c *Client) apiGet(ctx context.Context, s *Session, path, rawQuery string) (json.RawMessage, error) {
	return c.apiGetLimit(ctx, s, path, rawQuery, apiBodyLimit)
}

// apiGetLimit 是 apiGet，回复最多读 limit 字节（超了返回包着 ErrResponseTooLarge 的 *APIError）。
func (c *Client) apiGetLimit(ctx context.Context, s *Session, path, rawQuery string, limit int64) (json.RawMessage, error) {
	if s == nil {
		return nil, ErrNotLoggedIn
	}
	u := &url.URL{Scheme: "https", Host: apiHost, Path: "/" + path, RawQuery: rawQuery}
	resp, err := c.send(ctx, s, http.MethodGet, u, c.webHeaders(), nil, limit)
	if err != nil {
		return nil, &APIError{Message: "连接网易开发者平台失败：" + netReason(err), err: err}
	}
	if resp.status == http.StatusUnauthorized {
		return nil, ErrNotLoggedIn
	}
	if resp.status < 200 || resp.status > 299 {
		return nil, &APIError{HTTPStatus: resp.status, Message: fmt.Sprintf("网易开发者平台请求失败（HTTP %d）", resp.status)}
	}
	var r struct {
		Status  flex            `json:"status"`
		Msg     flex            `json:"msg"`
		Message flex            `json:"message"`
		Data    json.RawMessage `json:"data"`
	}
	if !isJSONObject(resp.body) || json.Unmarshal(resp.body, &r) != nil {
		return nil, &APIError{HTTPStatus: resp.status, Message: "网易开发者平台的回复不是 JSON"}
	}
	msg := r.Msg.str()
	if msg == "" {
		msg = r.Message.str()
	}
	// 网易的说明可能带着账号的邮箱：它会进 last_error、审计和日志。
	msg = RedactEmails(msg)
	switch status := r.Status.str(); status {
	case "ok":
		return r.Data, nil
	case "no_login":
		return nil, ErrNotLoggedIn
	case "":
		text := "网易开发者平台的回复里没有 status"
		if msg != "" {
			text += "：" + truncateRunes(msg, 200)
		}
		return nil, &APIError{HTTPStatus: resp.status, Message: text}
	default:
		return nil, &APIError{HTTPStatus: resp.status, Status: truncateRunes(status, 64), Message: truncateRunes(msg, 200)}
	}
}

// UserInfo 是 users/me 里用得上的部分。
type UserInfo struct {
	// UserID 是网易开发者平台的用户编号（回复里的 user_id，字符串；没有时为空串）：同一个本地账号只认一个，换了就是换了人。
	UserID          string
	Nickname        string
	Level           int64
	OnSaleItemCount int64
	// PayType 是结算类型（pay_type）原文：见过 company_owned、individual_withhold、individual_owned。没给、不是文字、带控制
	// 字符、超过 64 个字节时为空串。收益预估据此决定估不估税。
	PayType string
	// PromotionAgreement 为真时网页要求本人确认推广协议，没给或看不懂时保持未知。
	PromotionAgreement *bool
}

// UserInfo 取当前账号的信息；也用来检查会话是否还有效（失效时返回 ErrNotLoggedIn）。
func (c *Client) UserInfo(ctx context.Context, s *Session) (*UserInfo, error) {
	data, err := c.apiGet(ctx, s, "users/me", "")
	if err != nil {
		return nil, err
	}
	var d struct {
		UserID    flex            `json:"user_id"`
		Nickname  flex            `json:"nickname"`
		Level     flex            `json:"level"`
		OnSale    flex            `json:"onsale_item_count"`
		PayType   flex            `json:"pay_type"`
		Agreement json.RawMessage `json:"agreement"`
	}
	if !isJSONObject(data) || json.Unmarshal(data, &d) != nil {
		return nil, formatError("账号信息")
	}
	uid, _ := d.UserID.scalar() // 字符串或数字原文；真假值、对象当作没给
	payType := ""
	if d.PayType.kind == flexString && len(strings.TrimSpace(d.PayType.text)) <= 64 {
		payType = statementText(d.PayType)
	}
	var agreements struct {
		Promotion flex `json:"promotion_banner"`
	}
	// 推广协议的形状变化不应影响正常登录。
	if json.Unmarshal(d.Agreement, &agreements) != nil {
		agreements.Promotion = flex{}
	}
	return &UserInfo{UserID: strings.TrimSpace(uid), Nickname: d.Nickname.str(), Level: d.Level.intOr0(),
		OnSaleItemCount: d.OnSale.intOr0(), PayType: payType, PromotionAgreement: optionalBool(agreements.Promotion)}, nil
}

// Item 是作品列表里的一项。字段和顺序与 catalog.RemoteItem 完全相同，可以直接类型转换。
type Item struct {
	ItemID     string // 19 位数字，按字符串处理
	Name       string
	Status     string // init、reviewing、accept、reject、online……：见 ItemStatus* 和 ItemStatusLabel
	PriceType  string
	Price      int64 // 解析不了记 0（只是展示信息）
	OnlineTime string
	// RelateItemID 是作品列表里的 relate_item_id：同一件作品在电脑版上是另一个作品 ID，电脑版那件用它指向
	// 手机版的那件（2026-12 实测）。没有这个字段、为空，或者不像作品 ID（不是数字、全是 0）时为空串。
	RelateItemID string
	// ApplyReviewTime 是作品列表里的 apply_review_time：最近一次提审的时刻，网易给的原文（2026-12 实测如
	// "2026-12-08T18:12:47.203000+00:00"），不解析、原样留着——它是一轮审核的身份，只拿来比相等（见 internal/notify 的
	// 作品审核）。没有这个字段、不是字符串、全是空白、有控制字符、超过 MaxApplyReviewTime 个字节时为空串。
	ApplyReviewTime string
	// SyncPC、CanSyncPC 是作品列表里的 sync_pc_flag（这件已经同步生成了电脑版）、can_synchronize_pc（网易让不让它同步生成
	// 电脑版）——详情里没有后者（协议文档）。没有这个字段、为 null、写法认不出时为 nil。
	SyncPC    *bool
	CanSyncPC *bool
	// PriType 是作品列表里的 pri_type（主类别：2 add-ons、9 前置模组……；真机手机版的列表行都带）；没给、不是非负整数时 nil。
	PriType *int64
	// CreateTime 是作品列表里的 create_time：建立的时刻，网易给的原文（真机如 "2026-12-09T09:23:01.379000+00:00"），不解析；
	// 规则同 ApplyReviewTime（核对"结果不明"的新建时给人看、按时刻比，见 internal/submissions）。
	CreateTime string
	// AppointOnlineTime 是作品列表里的 appoint_online_time：预约上架的时刻，网易给的原文（不解析；没有、不是字符串时空串）。
	AppointOnlineTime string
}

// MaxApplyReviewTime 是提审时间原文最长几个字节，超了当作没有（库里的列同样限长）。
const MaxApplyReviewTime = 64

type wireItem struct {
	ItemID          flex `json:"item_id"`
	ItemName        flex `json:"item_name"`
	Status          flex `json:"status"`
	PriceType       flex `json:"price_type"`
	Price           flex `json:"price"`
	OnlineTime      flex `json:"online_time"`
	RelateItemID    flex `json:"relate_item_id"`
	ApplyReviewTime flex `json:"apply_review_time"`
	SyncPCFlag      flex `json:"sync_pc_flag"`
	CanSyncPC       flex `json:"can_synchronize_pc"`
	PriType         flex `json:"pri_type"`
	CreateTime      flex `json:"create_time"`
	AppointOnline   flex `json:"appoint_online_time"`
}

// optionalInt 是一个可以不给的非负整数；没有、不是非负整数时 nil。
func optionalInt(f flex) *int64 {
	if n, ok := f.integer(); ok && n >= 0 {
		return &n
	}
	return nil
}

// optionalBool 取一个可以不给的真假值：没有、null、认不出的写法为 nil（boolean 的写法：true/false、1/0、"true"/"false"）。
func optionalBool(f flex) *bool {
	if f.kind == flexMissing || f.kind == flexNull {
		return nil
	}
	if v, ok := f.boolean(); ok {
		return &v
	}
	return nil
}

// applyReviewTime 整理 apply_review_time：只认字符串，原文照留（不去空白、不解析）；空的、全是空白的、带控制字符的、太长的
// 当作没有。
func applyReviewTime(f flex) string {
	if f.kind != flexString || strings.TrimSpace(f.text) == "" || len(f.text) > MaxApplyReviewTime ||
		strings.ContainsFunc(f.text, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
		return ""
	}
	return f.text
}

// relateItemID 整理 relate_item_id。实测电脑版作品带着它（字符串），没有关联的不带这个字段，手机版作品
// 有时带着空串；不是作品 ID 的值（例如 "0"）当作没有，免得把不相干的电脑版作品并到一个不存在的作品上。
func relateItemID(f flex) string {
	id := strings.TrimSpace(f.str())
	if !validItemID(id) || strings.Trim(id, "0") == "" {
		return ""
	}
	return id
}

const (
	// itemsSpan 是一页要的条数：要得很大，实际上一次就全拿到了。
	itemsSpan     = 114514
	maxItemsPages = 100
)

// errItemsIncomplete 是“作品列表翻不全”的底层原因（包在 *APIError 里），探测工具靠它认出这种错误。
var errItemsIncomplete = errors.New("作品列表不完整")

// ItemList 是读到的一个平台的作品列表。Complete 为假：网易给的证据不够说明这就是全部作品（见 ListItems），Problem 是
// 原因——Items 是拿到的那些，可以照常用，但不能据此判断哪些作品已经下架。Want 是网易说的作品数（没给时为 0）。
type ItemList struct {
	Items    []Item
	Complete bool
	Want     int64
	Problem  string // Complete 为假时：为什么不能当成完整的列表（给人看的一句话）
}

// ListItems 返回账号在某个平台上的全部作品（按创建时间升序）。
//
// 通常一次请求就拿全；收到的行数还不够回复里的 count 时接着往后翻（start 取已收到的行数），空页即停，
// 按 item_id 去重。
//
// 列表缺失、翻页次数超限、或者翻到的一页全是前面已经拿到过的作品（网易没认 start，一直给同一页）
// 而作品还不够 count 时，都报错，而不是交出不完整的列表——调用方会把没出现的作品标成“已消失”。
// 只有每一页都给了总数、各页的总数一样、每一行的作品 ID 都是能拿来拉订单的写法（1–32 位数字，见 validItemID）、
// 并且不重复的作品数正好等于总数，才算完整。别的一律交出拿到的那些，Complete 为假（调用方照常新增、更新，但不判断
// 谁消失了），Problem 写明是哪一种：
//
//   - 网易没给作品总数，或者有的页没给；
//   - 翻页途中网易给的总数变了（列表在变，拿到的是哪个时刻的说不清）；
//   - 有的行的作品 ID 不能用（空的、不是数字的——比如 true——认不出是哪件，就不能断定别的作品不在了），这样的行不进结果；
//   - 不重复的作品数和总数不一样（同一件重复出现不能拿来凑数）。
func (c *Client) ListItems(ctx context.Context, s *Session, p Platform) (ItemList, error) {
	seg, ok := p.segment()
	if !ok {
		return ItemList{}, errors.New("平台只能是 pe 或 pc")
	}
	items := []Item{}
	seen := map[string]bool{}
	fetched := 0 // 已经收到的行数（含重复和 item_id 为空的），下一页从这里开始
	extra := 0   // 网易列出了、但不进结果的行：作品 ID 不能用的，同一页里重复的（只用来决定还要不要往后翻）
	blank := 0   // 其中作品 ID 不能用的
	var want, changedTo int64
	hasWant, changed, countGap := false, false, false
	noteCount := func(count int64) {
		switch {
		case !hasWant:
			want, hasWant = count, true
		case count != want && !changed:
			changed, changedTo = true, count
		}
	}
	for page := 0; ; page++ {
		if page == maxItemsPages {
			return ItemList{}, &APIError{HTTPStatus: http.StatusOK, Message: "网易作品列表翻页次数超过上限"}
		}
		query := fmt.Sprintf("start=%d&span=%d&sort=create_time&order=ASC", fetched, itemsSpan)
		data, err := c.apiGet(ctx, s, "items/categories/"+seg+"/", query)
		if err != nil {
			return ItemList{}, err
		}
		var d struct {
			Item  json.RawMessage `json:"item"`
			Count flex            `json:"count"`
		}
		if !isJSONObject(data) || json.Unmarshal(data, &d) != nil {
			return ItemList{}, formatError("作品列表")
		}
		count, hasCount := d.Count.integer()
		if hasCount && count < 0 {
			hasCount = false // 负数的总数不算给了总数
		}
		if hasCount {
			noteCount(count)
		} else {
			countGap = true
		}
		if isJSONNull(d.Item) {
			if hasCount && count == 0 {
				break // 没有作品（翻页途中变成 0 的，按总数变了算）
			}
			return ItemList{}, formatError("作品列表")
		}
		var list []wireItem
		if err := json.Unmarshal(d.Item, &list); err != nil {
			return ItemList{}, formatError("作品列表")
		}
		if len(list) == 0 {
			break
		}
		added, skipped, repeated := 0, 0, 0 // 新作品；本页不进结果的行；前面的页里出现过的作品
		onPage := map[string]bool{}
		for _, w := range list {
			id := strings.TrimSpace(w.ItemID.str())
			if w.ItemID.kind == flexBool || !validItemID(id) {
				id = "" // 拿它拉不了订单，不当成作品
			}
			switch {
			case id == "":
				skipped++
				blank++
			case onPage[id]:
				skipped++
			case seen[id]:
				repeated++
			default:
				added++
				seen[id] = true
				items = append(items, Item{
					ItemID:            id,
					Name:              w.ItemName.str(),
					Status:            w.Status.str(),
					PriceType:         w.PriceType.str(),
					Price:             w.Price.intOr0(),
					OnlineTime:        w.OnlineTime.str(),
					RelateItemID:      relateItemID(w.RelateItemID),
					ApplyReviewTime:   applyReviewTime(w.ApplyReviewTime),
					CreateTime:        applyReviewTime(w.CreateTime),
					AppointOnlineTime: applyReviewTime(w.AppointOnline),
					SyncPC:            optionalBool(w.SyncPCFlag),
					CanSyncPC:         optionalBool(w.CanSyncPC),
					PriType:           optionalInt(w.PriType),
				})
			}
			if id != "" {
				onPage[id] = true
			}
		}
		if added == 0 && repeated > 0 {
			// 这一页给的全是前面拿到过的作品：网易没认 start，再往后翻也是同一页。
			// 这一页的行不算数（它们是重复给的），作品不够就是拿不全。
			if hasCount && int64(len(items)+extra) < count {
				return ItemList{}, &APIError{
					HTTPStatus: http.StatusOK,
					Message: fmt.Sprintf("网易作品列表不完整：网易说有 %d 个作品，翻了 %d 页只拿到 %d 个，后面的页给的都是已经拿到过的作品",
						count, page+1, len(items)),
					err: errItemsIncomplete,
				}
			}
			break
		}
		fetched += len(list)
		extra += skipped
		if !hasCount || int64(len(items)+extra) >= count {
			break
		}
	}
	out := ItemList{Items: items, Want: want}
	switch {
	case !hasWant:
		out.Problem = "网易没有给作品总数"
	case countGap:
		out.Problem = "有的页网易没有给作品总数"
	case changed:
		out.Problem = fmt.Sprintf("翻页途中网易给的作品总数变了（%d → %d）", want, changedTo)
	case blank > 0:
		out.Problem = fmt.Sprintf("有 %d 行没有能用的作品 ID", blank)
	case int64(len(items)) < want:
		out.Problem = fmt.Sprintf("网易说有 %d 件，只拿到 %d 件", want, len(items))
	case int64(len(items)) > want:
		out.Problem = fmt.Sprintf("网易说有 %d 件，拿到了 %d 件", want, len(items))
	default:
		out.Complete = true
	}
	return out, nil
}

// ItemOrders 取一个作品在 [from, to] 内的订单（按发货时间筛，两端都含）。
// 要一个北京日期 D 的全部订单，传 D.Start() 和 D.End()（即 (D-1)T16:00:00.000Z 到 DT15:59:59.999Z）。
//
// 网易可能截断 orders（条数少于 count），用 Orders.Truncated 检查；截断时调用方应把时间段拆小重拉。
func (c *Client) ItemOrders(ctx context.Context, s *Session, p Platform, itemID string, from, to time.Time) (*Orders, error) {
	data, err := c.itemOrdersData(ctx, s, p, itemID, from, to)
	if err != nil {
		return nil, err
	}
	return decodeOrders(data)
}

// ItemOrdersRaw 同 ItemOrders 取 [from, to] 的订单（同一个请求），但不解析每一条，原样返回（见 RawOrders）。只给诊断用
// （cmd/neprobe 的 --dup-orders）：要看到本包没解析的字段。回复不是订单列表的样子（data 不是对象、orders 既不是对象的数组
// 也不是总数为 0 时的 null）时报格式错误；回复太大时同 ItemOrders，错误链里有 ErrResponseTooLarge。
func (c *Client) ItemOrdersRaw(ctx context.Context, s *Session, p Platform, itemID string, from, to time.Time) (*RawOrders, error) {
	data, err := c.itemOrdersData(ctx, s, p, itemID, from, to)
	if err != nil {
		return nil, err
	}
	return decodeRawOrders(data)
}

// itemOrdersData 发订单请求，返回回复的 data 原文。
func (c *Client) itemOrdersData(ctx context.Context, s *Session, p Platform, itemID string, from, to time.Time) (json.RawMessage, error) {
	seg, ok := p.segment()
	if !ok {
		return nil, errors.New("平台只能是 pe 或 pc")
	}
	if !validItemID(itemID) {
		return nil, errors.New("作品 ID 格式不对")
	}
	if to.Before(from) {
		return nil, errors.New("订单的时间段颠倒了")
	}
	// 时间是 UTC、带毫秒；冒号不转义（网易认这样直接拼进 URL 的写法）。
	query := "begin_time=" + apiTime(from) + "&end_time=" + apiTime(to)
	return c.apiGet(ctx, s, "items/categories/"+seg+"/"+itemID+"/incomes/", query)
}

func apiTime(t time.Time) string {
	return t.UTC().Format("2006-01-02T15:04:05.000Z")
}

// validItemID：作品 ID 是数字（网易的是 19 位），进 URL 路径前要确认没有别的字符。
func validItemID(id string) bool {
	if id == "" || len(id) > 32 {
		return false
	}
	for i := 0; i < len(id); i++ {
		if id[i] < '0' || id[i] > '9' {
			return false
		}
	}
	return true
}
