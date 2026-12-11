package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"arris/internal/netease"
)

// ───── 步骤 ─────

var writeStepsAll = []*writeStep{
	{name: "files", write: true, maxReq: 12, run: runFiles,
		what: "W0：只传文件服务器，不动作品——16×16 的 PNG（image、secure=false）带与不带 Accept 各一次，几 KB 的 zip（zip_package）secure=true、false 各一次；每次传完不带 Cookie 试取回执里的地址"},
	{name: "create", write: true, maxReq: 12, budget: createBudget, run: runCreate, guard: createGuard,
		what: "新建一件免费的手机版 add-ons 测试作品（--work 选建哪一件：main、master 测试主包、slave2 第二件测试副包）：读表单配置现选类别，传行为包和三张必填图位的图，POST items/categories/pe/upload（is_check_apply false），拿到 ID 立刻落盘，再读列表和详情；--with-dlc（只对 slave2）时正文里直接带副包的 dlc_info，先读、发完再读测试主包和登记的副包"},
	{name: "find", maxReq: 1, run: runFind, guard: findGuard,
		what: "只读：按测试作品名在手机版作品列表里找；加 --confirm find 时把找到的 ID 记进状态（新建结果不明时用）"},
	{name: "status", maxReq: 3, budget: statusBudget, run: runStatus, guard: statusGuard,
		what: "只读：测试作品在列表、详情、审核反馈里的现状（--all：登记的几件都读一遍，列表 + 各自的详情）；加 --confirm status 时解除上一次的\"结果不明\""},
	{name: "dlc-attach", write: true, maxReq: dlcStepRequests, run: runDLCAttach, guard: dlcStepGuard,
		what: "把一件测试作品（--work main / slave2）设成测试主包的副包：读它和测试主包的详情 → 整份往返更新，dlc_info 换成 --shape 的写法（no-list：不带 slave_list；full：测试主包此刻的名单去掉自己再加上自己；self-only：名单只有自己）→ 读测试主包和登记的每件副包"},
	{name: "dlc-keep", write: true, maxReq: dlcStepRequests, run: runDLCKeep, guard: dlcStepGuard,
		what: "已经是测试主包副包的那件只改详情里一句话：--mode keep 把 dlc_info 原样带回，--mode drop 去掉这个键；发完读测试主包和登记的每件副包"},
	{name: "dlc-detach", write: true, maxReq: dlcStepRequests, run: runDLCDetach, guard: dlcStepGuard,
		what: "副包改回不设：dlc_switch false、dlc_type \"off\"，master 与 slave_list 原样带回（--shape asis）/ 置 null（null）/ 去掉这两个键（drop-lists）；发完读测试主包和登记的每件副包"},
	{name: "update-info", write: true, maxReq: 3, run: runUpdateInfo, guard: needItem,
		what: "只改详情里的一句话：读最新详情 → 去掉只读的键 → 改 info → POST …/update（不认识的键保留），再读一次详情"},
	{name: "update-package", write: true, maxReq: 5, run: runUpdatePackage, guard: needItem,
		what: "换一个新的行为包：传新包，res[0] 换成新回执、add_version true、去掉旧的 res_id（--keep-res-id：add_version false、保留 res_id），POST …/update，再读一次详情"},
	{name: "body-rewrite", write: true, maxReq: 5, run: runBodyRewrite, guard: needItem,
		what: "换包，但回执的 body 换一种写法（紧凑 ↔ Python 默认的空格）再发，看 body 要不要逐字一致"},
	{name: "bad-request", write: true, maxReq: 2, run: runBadRequest, guard: needItem,
		what: "故意提交带 <b> 的详情，记错误信封的形状（预期被拒、作品不变）"},
	{name: "apply-review", write: true, maxReq: 8, run: runApplyReview, guard: needItem,
		what: "提审：PUT …/apply_review（is_check_apply false，审核备注\"" + writeReviewNote + "\"），之后每 20 秒读一次列表、最多 6 次；要求排队确认时不自动再发"},
	{name: "apply-review-confirm", write: true, maxReq: 8, run: runApplyReviewConfirm, guard: queueGuard,
		what: "提审回复要求排队确认之后：同样的正文带 is_check_apply true 再发一次，之后每 20 秒读一次列表、最多 6 次"},
	{name: "cancel-review", write: true, maxReq: 3, run: runCancelReview, guard: needItem,
		what: "撤回提审：列表里是 preparing / reviewing 时 PUT …/cancel_review，再读一次列表；别的状态不发"},
	{name: "self-test", write: true, maxReq: 8, run: runSelfTest, guard: needItem,
		what: "免机审自测：init 时 PUT …/self-test-apply（self_test_pass_check true），之后每 20 秒读一次列表、最多 6 次"},
	{name: "cancel-self-test", write: true, maxReq: 3, run: runCancelSelfTest, guard: needItem,
		what: "取消自测：列表里是 self_test / self_test_prepare 时 PUT …/cancel_self_test，再读一次列表"},
	{name: "delete", write: true, maxReq: 3, budget: deleteBudget, run: runDelete, guard: needItem,
		what: "删除测试作品（--work 选哪一件）：列表里是 init 时 DELETE items/categories/pe/{…}，再读列表确认没了；删测试主包前先读它，名下还挂着副包就不删"},
}

func findWriteStep(name string) *writeStep {
	for _, s := range writeStepsAll {
		if s.name == name {
			return s
		}
	}
	return nil
}

func writeStepNames() []string {
	var out []string
	for _, s := range writeStepsAll {
		out = append(out, s.name)
	}
	return out
}

func createBudget(opt writeOptions) int {
	if opt.withDLC {
		return 12 + 3 // 先读测试主包；发完读测试主包和 main
	}
	return 12
}

func statusBudget(opt writeOptions) int {
	if opt.all {
		return 1 + len(workRoles)
	}
	return 3
}

func deleteBudget(opt writeOptions) int {
	if opt.work == roleMaster {
		return 4
	}
	return 3
}

func statusGuard(st *writeState, opt writeOptions) string {
	if opt.all {
		if roles, _ := st.created(); len(roles) == 0 {
			return "状态文件里一件建成了的测试作品都没有。"
		}
		return ""
	}
	return needItem(st, opt)
}

func createGuard(st *writeState, opt writeOptions) string {
	label := roleLabel(opt.work)
	if w := st.work(opt.work, false); w != nil {
		switch w.Item {
		case itemCreated:
			return "已经有" + label + "（" + maskID(w.ItemID) + "），先 delete" + workFlag(opt.work) + "。"
		case itemUnknown:
			return "上一次新建" + label + "的结果不明，先用 find" + workFlag(opt.work) + " 核对。"
		}
	}
	if opt.withDLC {
		if r := workReady(st, roleMaster); r != "" {
			return "--with-dlc 要先有测试主包：" + r
		}
	}
	return ""
}

func findGuard(st *writeState, opt writeOptions) string {
	if w := st.work(opt.work, false); w == nil || w.TestName == "" {
		return "状态文件里没有" + roleLabel(opt.work) + "的名字（还没 create" + workFlag(opt.work) + " 过）。"
	}
	return ""
}

func queueGuard(st *writeState, opt writeOptions) string {
	if r := needItem(st, opt); r != "" {
		return r
	}
	if !st.work(opt.work, false).QueueConfirm {
		return "上一次提审没有要求排队确认。"
	}
	return ""
}

// ───── 读 ─────

const listQueryShown = "start=0&span=114514&sort=create_time&order=ASC"

// listRow 读手机版作品列表，取测试作品那一行（没有时 nil）。演练时没有回复。
func (x *writeRun) listRow(ctx context.Context, note string) (map[string]json.RawMessage, bool) {
	data, ok := x.read(ctx, "读", "items/categories/pe/", "items/categories/pe/", listQueryShown, note, func() (json.RawMessage, error) {
		list, err := x.c.ItemListRaw(ctx, x.s, netease.PlatformPE)
		if err != nil {
			return nil, err
		}
		out := map[string]any{"count": len(list.Rows), "row": nil}
		for _, row := range list.Rows {
			if itemIDOf(row["item_id"]) == x.w.ItemID {
				out["row"] = row
			}
		}
		return json.Marshal(out)
	})
	if !ok || x.dry {
		return nil, ok
	}
	var d struct {
		Row map[string]json.RawMessage `json:"row"`
	}
	_ = json.Unmarshal(data, &d)
	r := x.reqs[len(x.reqs)-1]
	x.status = statusOf(d.Row)
	if d.Row == nil {
		r.result = append(r.result, "列表里没有测试作品")
	} else {
		r.result = append(r.result, rowLine(d.Row))
	}
	return d.Row, true
}

// rowLine 是列表行、详情里和状态有关的几个字段（取值是状态代号、时间、数字，照写）。
func rowLine(row map[string]json.RawMessage) string {
	var parts []string
	for _, k := range []string{"status", "item_real_status", "apply_review_time", "queue_position", "urgent_status", "item_version", "repeat_apply_review_time"} {
		if v, ok := row[k]; ok && jsonType(v) != "对象" && jsonType(v) != "数组" {
			parts = append(parts, k+"="+truncateText(string(v), 64))
		}
	}
	if len(parts) == 0 {
		return "（没有状态字段）"
	}
	return strings.Join(parts, "、")
}

func statusOf(row map[string]json.RawMessage) string {
	var s string
	_ = json.Unmarshal(row["status"], &s)
	return s
}

func itemIDOf(raw json.RawMessage) string {
	raw = bytes.TrimSpace(raw)
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return strings.TrimSpace(s)
	}
	if isDigits(string(raw)) {
		return string(raw)
	}
	return ""
}

// readDetail 读测试作品的详情（对象）。
func (x *writeRun) readDetail(ctx context.Context, note string) (map[string]json.RawMessage, bool) {
	path, shown := x.itemPath("")
	data, ok := x.read(ctx, "读", path, shown, "", note, func() (json.RawMessage, error) {
		return x.c.ItemDetailRaw(ctx, x.s, netease.PlatformPE, x.w.ItemID)
	})
	if !ok || x.dry {
		return nil, ok
	}
	var m map[string]json.RawMessage
	if jsonType(data) != "对象" || json.Unmarshal(data, &m) != nil {
		x.stop = "详情不是对象"
		return nil, false
	}
	if id, has := m["item_id"]; has && itemIDOf(id) != x.w.ItemID {
		x.stop = "详情里的作品 ID 和状态文件里的对不上"
		return nil, false
	}
	x.reqs[len(x.reqs)-1].result = append(x.reqs[len(x.reqs)-1].result, rowLine(m), filesLine(m), x.dlcLine(m))
	x.detailRaw = data
	return m, true
}

// filesLine 是详情里文件字段的形状：res、channel、video_info_list（地址只写主机）。
func filesLine(m map[string]json.RawMessage) string {
	var parts []string
	var res []map[string]json.RawMessage
	if json.Unmarshal(m["res"], &res) == nil {
		for i, e := range res {
			keys := rawKeys(e)
			url := ""
			if v := e["res_url"]; jsonType(v) == "字符串" {
				var s string
				_ = json.Unmarshal(v, &s)
				url = "res_url " + strconv.Quote(hostOnly(s))
			} else if v != nil {
				url = "res_url 是" + jsonType(v)
			}
			parts = append(parts, fmt.Sprintf("res[%d] 键 %s；%s；add_version=%s", i, strings.Join(keys, "、"), url, string(e["add_version"])))
		}
	}
	var ch []map[string]json.RawMessage
	if json.Unmarshal(m["channel"], &ch) == nil {
		var ids []string
		for _, e := range ch {
			ids = append(ids, string(e["channel_id"])+"（version "+string(e["version"])+"，"+jsonType(e["channel_url"])+"）")
		}
		parts = append(parts, "channel："+strings.Join(ids, "、"))
	}
	if v, ok := m["video_info_list"]; ok {
		parts = append(parts, "video_info_list："+jsonType(v)+" "+truncateText(string(v), 2))
	}
	return strings.Join(parts, "；")
}

// hostOnly：像地址的只留主机；占位串（res_url）照写。
func hostOnly(s string) string {
	if u, err := url.Parse(s); err == nil && u.Host != "" {
		return u.Host + "（地址只写主机）"
	}
	if len(s) <= 16 && worksSafeText.MatchString(s) {
		return s
	}
	return fmt.Sprintf("（%d 个字符）", len(s))
}

// ───── 文件服务器 ─────

func placeholderUploadURL(secure bool) string {
	if secure {
		return "https://pfp.ps.netease.com/x19s/file/new/"
	}
	return "https://fp.ps.netease.com/x19/file/new/"
}

// token 要一个上传凭证；凭证里的地址不在白名单时停下。
func (x *writeRun) token(ctx context.Context, fileType string, secure bool) (*netease.FileToken, bool) {
	q := "file_type=" + fileType + "&secure=" + strconv.FormatBool(secure)
	data, ok := x.read(ctx, "凭证", "filepicker/file_token", "filepicker/file_token", q, "要一个上传凭证", func() (json.RawMessage, error) {
		return x.c.FileTokenRaw(ctx, x.s, fileType, secure)
	})
	if !ok {
		return nil, false
	}
	if x.dry {
		return &netease.FileToken{URL: placeholderUploadURL(secure)}, true
	}
	r := x.reqs[len(x.reqs)-1]
	tok, err := netease.ParseFileToken(data)
	if err != nil {
		x.stop = "凭证认不出：" + err.Error()
		r.result = append(r.result, x.stop)
		return nil, false
	}
	x.red.secret(tok.Token)
	u, _ := url.Parse(tok.URL)
	host := ""
	if u != nil {
		host = u.Host + u.Path
	}
	r.result = append(r.result, "凭证：Policy 开头；JSON 的键："+strings.Join(tok.Keys, "、")+"；url："+host)
	if _, err := netease.CheckUploadURL(tok.URL); err != nil {
		x.stop = "凭证里的上传地址不在白名单里，没传（" + err.Error() + "）"
		return nil, false
	}
	return tok, true
}

// upload 把一个测试文件传到凭证里的地址。被拒、结果不明都停下（只影响文件服务器：多一个没人引用的文件，不动作品，不记 blocked）。
func (x *writeRun) upload(ctx context.Context, tok *netease.FileToken, f testFile, accept bool) (*receipt, bool) {
	tokenN := len(x.reqs)
	u, err := url.Parse(tok.URL)
	if err != nil {
		x.stop = "上传地址认不出"
		return nil, false
	}
	show := fmt.Sprintf("multipart：Authorization = <第 %d 个请求拿到的凭证全文>（在前）；fpfile = %s（Content-Type %s；%s）", tokenN, f.name, f.contentType, f.what)
	r := x.add(&writeReq{kind: "上传", method: "POST", host: u.Host, path: u.Path, headers: uploadHeaders(accept), show: show, note: "传" + f.what})
	if x.dry {
		return &receipt{Body: fmt.Sprintf("<第 %d 个请求的回复正文原文>", r.n), FileType: f.fileType, Sign: fmt.Sprintf("<第 %d 个请求的 x-ntes-signature>", r.n)}, true
	}
	if ctx.Err() != nil {
		x.stop = "中途停止了（没传）"
		return nil, false
	}
	res := x.c.UploadFile(ctx, tok, netease.UploadFile{Name: f.name, ContentType: f.contentType, Body: bytes.NewReader(f.data),
		Size: int64(len(f.data)), NoAccept: !accept})
	if res.Outcome != netease.WriteNotSent {
		x.wrote = append(x.wrote, "POST "+u.Host+u.Path+"（上传 "+f.name+"）")
	}
	rec := &receipt{Body: res.JSON, FileType: f.fileType, Sign: res.Signature}
	var body map[string]json.RawMessage
	if json.Unmarshal([]byte(res.JSON), &body) == nil {
		_ = json.Unmarshal(body["url"], &rec.URL)
	}
	x.red.secret(res.Signature)
	x.red.secret(res.JSON)
	x.red.secret(rec.URL)
	x.secretsIn(json.RawMessage(res.JSON))
	sig := "没有"
	if res.Signature != "" {
		sig = fmt.Sprintf("有（%d 个字符）", len(res.Signature))
	}
	r.result = append(r.result, fmt.Sprintf("HTTP %d，结果：%s；x-ntes-signature %s；回复的 Content-Type %q；JSON 包在 <textarea> 里：%v；文件 %d 字节",
		res.HTTPStatus, outcomeText(res.Outcome), sig, res.ContentType, res.Wrapped, len(f.data)))
	if res.JSON != "" {
		r.result = append(r.result, "正文："+objectShape(res.JSON), "分隔符："+separatorText(res.JSON))
		if rec.URL != "" {
			r.result = append(r.result, "url 的主机："+hostOnly(rec.URL))
		}
	} else if res.Outcome != netease.WriteOK {
		r.result = append(r.result, "回复原文（前 200 字）："+truncateText(strings.TrimSpace(string(res.Body)), 200))
	}
	if res.Reason != "" {
		r.result = append(r.result, "说明："+res.Reason)
	}
	l := writeReqLog{Kind: "上传", Method: "POST", URL: tok.URL, Body: fmt.Sprintf("multipart：%s（%d 字节）", f.name, len(f.data)),
		HTTPStatus: res.HTTPStatus, Outcome: string(res.Outcome), Reason: res.Reason, Reply: string(res.Body), Signature: res.Signature}
	if res.Outcome == netease.WriteOK {
		l.Receipt = rec
	}
	x.logReq(l)
	switch res.Outcome {
	case netease.WriteOK:
		return rec, true
	case netease.WriteUnknown:
		x.stop = "上传的结果不明（" + res.Reason + "）：不重传，停在这里（只影响文件服务器，不动作品）"
	default:
		x.stop = "上传没成（" + res.Reason + "）"
	}
	return nil, false
}

// fetch 不带 Cookie 试取回执里的地址，只记状态码。
func (x *writeRun) fetch(ctx context.Context, rec *receipt) {
	uploadN := len(x.reqs)
	r := x.add(&writeReq{kind: "试取", method: "HEAD", host: fmt.Sprintf("<第 %d 个请求的回执里 url 的主机>", uploadN), path: "（路径不写）",
		headers: fetchHeaders, note: "不带 Cookie 试一下回执里的地址能不能直接取（只记状态码）"})
	if x.dry {
		return
	}
	if rec.URL == "" {
		r.result = append(r.result, "回执里没有 url，没试")
		return
	}
	status, err := x.c.ProbeFetch(ctx, rec.URL)
	l := writeReqLog{Kind: "试取", Method: "HEAD", URL: rec.URL, HTTPStatus: status, Outcome: "ok"}
	if err != nil {
		l.Outcome, l.Reason = "error", err.Error()
		r.result = append(r.result, "主机 "+hostOnly(rec.URL)+"：没取到（"+probeErrText(err, x.pacer, x.red)+"）")
	} else {
		r.result = append(r.result, fmt.Sprintf("主机 %s：HTTP %d", hostOnly(rec.URL), status))
	}
	x.logReq(l)
}

// ───── W0 ─────

func runFiles(ctx context.Context, x *writeRun) {
	img := testFile{name: writeW0ImageName, contentType: "image/png", fileType: "image", data: solidPNG(16, 16), what: "16×16 的纯色 PNG"}
	zf := testFile{name: writeW0ZipName, contentType: "application/zip", fileType: "zip_package", data: w0Zip(), what: "几 KB 的测试 zip（一个说明是测试的文本文件）"}
	for _, c := range []struct {
		f              testFile
		secure, accept bool
	}{{img, false, true}, {img, false, false}, {zf, true, true}, {zf, false, true}} {
		tok, ok := x.token(ctx, c.f.fileType, c.secure)
		if !ok {
			return
		}
		rec, ok := x.upload(ctx, tok, c.f, c.accept)
		if !ok {
			return
		}
		x.fetch(ctx, rec)
	}
	x.next = "W0 做完了：文件服务器上留下 4 个没人引用的小文件。"
}

// ───── 新建 ─────

// createChoices 是从表单配置选的：次类别"其他功能"、模组类别"物品道具"（没有就第一个不是 VIP 的）、modAPI 版本里最新的、推荐
// 标签玩法和主题两组各第一个、手机版必填的图位（required 1、不是 VIP 的）。
type channelSpec struct {
	id, width, height int
	version           json.RawMessage
}

func chooseFromConsts(raw json.RawMessage) (createChoice, []channelSpec, string, error) {
	var c struct {
		SubType       map[string]map[string][]map[string]json.RawMessage `json:"sub_type"`
		ModSecondType map[string][]map[string]json.RawMessage            `json:"mod_second_type"`
		ModVersion    []string                                           `json:"mod_version"`
		LabelType     map[string][]map[string]json.RawMessage            `json:"label_type"`
		Channel       map[string][]map[string]json.RawMessage            `json:"channel"`
	}
	if err := json.Unmarshal(raw, &c); err != nil {
		return createChoice{}, nil, "", errors.New("表单配置的形状和以前不一样")
	}
	title := func(e map[string]json.RawMessage) string {
		var s string
		_ = json.Unmarshal(e["title"], &s)
		return s
	}
	vip := func(e map[string]json.RawMessage) bool { return string(e["vip_only"]) == "true" }
	pick := func(list []map[string]json.RawMessage, want string) map[string]json.RawMessage {
		for _, e := range list {
			if title(e) == want && !vip(e) {
				return e
			}
		}
		for _, e := range list {
			if !vip(e) && want == "" {
				return e
			}
		}
		return nil
	}
	sub := pick(c.SubType["pe"]["2"], "其他功能")
	mod := pick(c.ModSecondType["2"], "物品道具")
	if mod == nil {
		mod = pick(c.ModSecondType["2"], "")
	}
	g1, g2 := pick(c.LabelType["1"], ""), pick(c.LabelType["2"], "")
	latest := ""
	for _, v := range c.ModVersion {
		if latest == "" || versionLess(latest, v) {
			latest = v
		}
	}
	if sub == nil || mod == nil || g1 == nil || g2 == nil || latest == "" {
		return createChoice{}, nil, "", errors.New("表单配置里缺次类别「其他功能」、模组类别、推荐标签或 modAPI 版本")
	}
	var chans []channelSpec
	for _, e := range c.Channel["pe"] {
		if string(e["required"]) != "1" && string(e["required"]) != "true" || vip(e) {
			continue
		}
		id, _ := strconv.Atoi(string(e["id"]))
		w, _ := strconv.Atoi(string(e["width"]))
		h, _ := strconv.Atoi(string(e["height"]))
		if id <= 0 || w <= 0 || h <= 0 || w > 4096 || h > 4096 {
			return createChoice{}, nil, "", errors.New("表单配置里的图位尺寸认不出")
		}
		chans = append(chans, channelSpec{id: id, width: w, height: h, version: e["version"]})
	}
	if len(chans) == 0 {
		return createChoice{}, nil, "", errors.New("表单配置里手机版没有必填图位")
	}
	ch := createChoice{subType: sub["id"], modSecondType: mod["id"], modVersion: latest,
		labels: []json.RawMessage{g1["id"], g2["id"]}}
	for _, s := range chans {
		ch.channels = append(ch.channels, channelChoice{id: s.id, version: s.version})
	}
	desc := fmt.Sprintf("从表单配置选的：次类别 %s（%s）、模组类别 %s（%s）、modAPI 版本 %q、推荐标签 %s（%s）、%s（%s）；必填图位 %d 个",
		sub["id"], title(sub), mod["id"], title(mod), latest, g1["id"], title(g1), g2["id"], title(g2), len(chans))
	return ch, chans, desc, nil
}

// versionLess：a < b（按点分的数字比，2.10 > 2.9）。
func versionLess(a, b string) bool {
	pa, pb := strings.Split(a, "."), strings.Split(b, ".")
	for i := 0; i < max(len(pa), len(pb)); i++ {
		var x, y int
		if i < len(pa) {
			x, _ = strconv.Atoi(pa[i])
		}
		if i < len(pb) {
			y, _ = strconv.Atoi(pb[i])
		}
		if x != y {
			return x < y
		}
	}
	return false
}

// defaultChannels 是演练时的必填图位（2026-12-09 真机的 mc_consts：迭代ICON、组件ICON、pos机）。
var defaultChannels = []channelSpec{{id: 3, width: 992, height: 558}, {id: 5, width: 1000, height: 1000}, {id: 6, width: 900, height: 580}}

func runCreate(ctx context.Context, x *writeRun) {
	x.w.TestName = writeTestNameFor(x.role, x.a.now())
	x.w.PackUUID, x.w.ModuleUUID, x.w.PackPatch = newUUID(), newUUID(), 0
	x.showOwnTexts() // 名字刚定：它和派生出的"……付费备注"读回来不算敏感内容（0.8.5 新建测试主包时的误报）
	consts, ok := x.read(ctx, "读", "items/mc_consts/", "items/mc_consts/", "", "读表单配置（次类别、模组类别、modAPI 版本、推荐标签、必填图位现读现选）",
		func() (json.RawMessage, error) { return x.c.McConstsRaw(ctx, x.s, true) })
	if !ok {
		return
	}
	var masterBefore map[string]json.RawMessage
	masterN := 0
	if x.opt.withDLC {
		if masterBefore, _, ok = x.readWork(ctx, roleMaster, "读测试主包此刻的详情（它的名单；正文里的 dlc_info 指向它）", false); !ok {
			return
		}
		if !x.checkOurs(map[string]map[string]json.RawMessage{roleMaster: masterBefore}) {
			return
		}
		masterN = len(x.reqs)
	}
	placeholder := createChoice{subType: "<表单配置：手机版 add-ons 的次类别「其他功能」的 id>", modSecondType: "<表单配置：模组类别「物品道具」的 id>",
		modVersion: "<表单配置：modAPI 版本里最新的>", labels: "<表单配置：推荐标签玩法、主题两组各第一个的 id>"}
	choice, chans := placeholder, defaultChannels
	if !x.dry {
		var desc string
		var err error
		if choice, chans, desc, err = chooseFromConsts(consts); err != nil {
			x.stop = err.Error()
			return
		}
		x.note("%s", desc)
	}
	for _, c := range chans {
		placeholder.channels = append(placeholder.channels, channelChoice{id: c.id, version: fmt.Sprintf("<表单配置里图位 %d 的 version>", c.id)})
	}
	pack := testFile{name: writePackName, contentType: "application/zip", fileType: "zip_package", secure: true,
		data: behaviorPack(x.w.PackUUID, x.w.ModuleUUID, 0), what: "最小的行为包（ArrisProbe_BP/manifest.json）"}
	tok, ok := x.token(ctx, pack.fileType, pack.secure)
	if !ok {
		return
	}
	packRec, ok := x.upload(ctx, tok, pack, true)
	if !ok {
		return
	}
	packShow := fmt.Sprintf("<第 %d 个请求的回执 {body, file_type, sign}>", len(x.reqs))
	images, imagesShow := map[int]any{}, map[int]any{}
	for _, c := range chans {
		f := testFile{name: fmt.Sprintf("arris-probe-%d.png", c.id), contentType: "image/png", fileType: "image", data: solidPNG(c.width, c.height),
			what: fmt.Sprintf("图位 %d 的纯色 PNG %d×%d", c.id, c.width, c.height)}
		tok, ok := x.token(ctx, f.fileType, false)
		if !ok {
			return
		}
		rec, ok := x.upload(ctx, tok, f, true)
		if !ok {
			return
		}
		images[c.id] = rec.value()
		imagesShow[c.id] = fmt.Sprintf("<第 %d 个请求的回执 {body, file_type, sign}>", len(x.reqs))
	}
	build := func(ch createChoice, pk any, imgs map[int]any) map[string]any {
		body := leanCreateBody(x.w.TestName, ch, pk, imgs)
		if x.opt.body == "full" {
			full := fullCreateDefaults()
			for k, v := range body {
				full[k] = v
			}
			body = full
		}
		return body
	}
	show := showJSON(build(placeholder, packShow, imagesShow))
	if x.opt.withDLC {
		show += "\n另加 " + x.slaveDLCShow(x.opt.shape, "", x.w.TestName, masterN)
	}
	x.w.Item, x.w.ItemID, x.w.QueueConfirm = itemNone, "", false
	if err := x.save(); err != nil { // 测试作品名先落盘：结果不明时 find 要用
		x.stop = "状态文件没能保存，不新建：" + err.Error()
		return
	}
	note := "新建" + roleLabel(x.role) + "（" + x.opt.body + " 正文，is_check_apply false）"
	if x.opt.withDLC {
		note = "新建" + roleLabel(x.role) + "，正文里直接带副包的 dlc_info（" + x.opt.shape + "）"
	}
	res := x.send(ctx, "POST", "items/categories/pe/upload", "items/categories/pe/upload", show, note,
		func() ([]byte, error) {
			body := build(choice, packRec.value(), images)
			if x.opt.withDLC {
				master := x.st.work(roleMaster, false)
				var list json.RawMessage
				if o, ok := jsonObject(masterBefore["dlc_info"]); ok {
					list = o["slave_list"]
				}
				dlc, err := slaveDLC(x.opt.shape, master.ItemID, cmpOr(textOf(masterBefore["item_name"]), master.TestName), "", x.w.TestName, list)
				if err != nil {
					return nil, err
				}
				x.noteSent(dlc)
				body["dlc_info"] = dlc
			}
			return encodeJSON(body)
		})
	if res == nil {
		return
	}
	if !x.dry {
		switch res.Outcome {
		case netease.WriteOK:
			id := ""
			var d map[string]json.RawMessage
			if json.Unmarshal(res.Data, &d) == nil {
				id = itemIDOf(d["item_id"])
			}
			if len(id) != 19 || !isDigits(id) {
				x.w.Item = itemUnknown
				x.block("新建的回复里没有作品 ID")
				x.stop = "回复是 ok，但没有作品 ID：结果不明，不再新建"
				x.next = "neprobe --write find（只读）按作品名「" + x.w.TestName + "」在列表里找；主会话确认后加 --confirm find。"
				_ = x.save()
				return
			}
			x.w.ItemID, x.w.Item = id, itemCreated
			if err := x.save(); err != nil {
				fmt.Fprintln(x.a.stderr, "作品 ID 没能落盘："+err.Error())
			}
			x.red.secret(id)
			x.note("测试作品建成了：%s（ID 已经落盘）", maskID(id))
			if string(d["need_check_apply"]) == "true" {
				x.note("回复里 need_check_apply=true（queue_length=%s）：is_check_apply 是 false 时也要求排队确认，照实记下，没有再发", string(d["queue_length"]))
			}
		case netease.WriteRejected:
			x.stop = "新建被拒绝（错误的形状和原文见上）"
			x.next = "主会话看了错误再决定下一次用哪种正文（--body lean / full）；工具不自动换正文重发。"
			return
		case netease.WriteUnknown:
			x.w.Item = itemUnknown
			x.next = "neprobe --write find（只读）按作品名「" + x.w.TestName + "」在列表里找；主会话确认后加 --confirm find。"
			_ = x.save()
			return
		default:
			return
		}
	}
	if _, ok := x.listRow(ctx, "新建后在列表里看它"); !ok {
		return
	}
	mine, ok := x.readDetail(ctx, "新建后读它的详情（status、item_real_status、item_version、各文件字段读回来的形状）")
	if !ok {
		return
	}
	if x.opt.withDLC {
		x.readAfter(ctx, x.role, masterBefore, map[string]map[string]json.RawMessage{x.role: mine})
	}
	x.next = "测试作品不上架；接着可以 update-info、update-package、bad-request、apply-review……，最后 delete。"
}

// ───── 只读：find、status ─────

func runFind(ctx context.Context, x *writeRun) {
	x.red.show(x.w.TestName)
	data, ok := x.read(ctx, "读", "items/categories/pe/", "items/categories/pe/", listQueryShown, "按测试作品名「"+x.w.TestName+"」在手机版作品列表里找",
		func() (json.RawMessage, error) {
			list, err := x.c.ItemListRaw(ctx, x.s, netease.PlatformPE)
			if err != nil {
				return nil, err
			}
			var hits []map[string]json.RawMessage
			for _, row := range list.Rows {
				var name string
				if json.Unmarshal(row["item_name"], &name) == nil && strings.TrimSpace(name) == x.w.TestName {
					hits = append(hits, row)
				}
			}
			return json.Marshal(hits)
		})
	if !ok || x.dry {
		return
	}
	var hits []map[string]json.RawMessage
	_ = json.Unmarshal(data, &hits)
	x.note("同名的作品 %d 件", len(hits))
	for _, h := range hits {
		id := itemIDOf(h["item_id"])
		x.red.secret(id)
		x.note("  %s：%s", maskID(id), rowLine(h))
	}
	if x.opt.confirm != "find" {
		if x.w.Item == itemUnknown {
			x.next = "主会话核对过上面的结果后，加 --confirm find：0 件 = 没建成（可以再 create），1 件 = 记下它的 ID。"
		}
		return
	}
	if x.w.Item != itemUnknown {
		x.note("新建的结果不是\"不明\"，不用确认，状态没动")
		return
	}
	switch len(hits) {
	case 0:
		x.w.Item, x.st.Blocked = itemNone, nil
		x.note("主会话确认：上一次新建没有建成。状态改回\"还没有测试作品\"")
	case 1:
		x.w.ItemID, x.w.Item, x.st.Blocked = itemIDOf(hits[0]["item_id"]), itemCreated, nil
		x.note("主会话确认：测试作品是 %s，ID 记进状态", maskID(x.w.ItemID))
	default:
		x.note("同名的不止一件，不确认；请主会话在网页上核对")
	}
}

func runStatus(ctx context.Context, x *writeRun) {
	if x.opt.all {
		runStatusAll(ctx, x)
		return
	}
	if _, ok := x.listRow(ctx, "测试作品在列表里的那一行"); !ok {
		return
	}
	if _, ok := x.readDetail(ctx, "测试作品的详情"); !ok {
		return
	}
	path, shown := x.itemPath("/feedback")
	data, ok := x.read(ctx, "读", path, shown, "", "测试作品的审核反馈", func() (json.RawMessage, error) {
		return x.c.ItemFeedbackRaw(ctx, x.s, netease.PlatformPE, x.w.ItemID)
	})
	if !ok || x.dry {
		return
	}
	x.reqs[len(x.reqs)-1].result = append(x.reqs[len(x.reqs)-1].result, "data："+dataShape(data))
	if x.opt.confirm == "status" && x.st.Blocked != nil {
		x.note("主会话确认：解除上一次 %s 的\"结果不明\"", x.st.Blocked.Step)
		x.st.Blocked = nil
	}
}

// ───── 更新 ─────

// dropped 是更新时从详情里去掉的键：只读元数据、默认去掉的（defaultDropKeys）、这次 --drop-keys 额外去掉的。
func (x *writeRun) dropped() map[string]bool {
	out := map[string]bool{}
	for _, list := range [][]string{readOnlyKeys, defaultDropKeys, x.opt.dropKeys} {
		for _, k := range list {
			out[k] = true
		}
	}
	return out
}

// updateBody 是更新的正文：最新详情（raw，键照原来的先后）去掉 dropped 的键、改几个键（原来有的在原位置，没有的接在后面）、
// 末尾 is_check_apply false；别的键（含不认识的）原样。
func (x *writeRun) updateBody(raw json.RawMessage, changes map[string]any) ([]byte, error) {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, errors.New("详情不是对象")
	}
	drop := x.dropped()
	for _, k := range netease.ItemUpdateDropIfEmpty {
		if _, changed := changes[k]; !changed && isEmptyValue(m[k]) {
			drop[k] = true // 为空时不发（W1：换过包之后原样发回报"数据不能为空"）
		}
	}
	var b bytes.Buffer
	b.WriteByte('{')
	first := true
	put := func(k string, v []byte) {
		if !first {
			b.WriteByte(',')
		}
		first = false
		key, _ := json.Marshal(k)
		b.Write(key)
		b.WriteByte(':')
		b.Write(v)
	}
	done := map[string]bool{}
	encode := func(k string) ([]byte, error) {
		if v, ok := changes[k]; ok {
			return encodeJSON(v)
		}
		return m[k], nil
	}
	for _, k := range topKeys(raw) {
		if drop[k] || done[k] || k == "is_check_apply" {
			continue
		}
		v, err := encode(k)
		if err != nil {
			return nil, err
		}
		done[k] = true
		put(k, v)
	}
	keys := make([]string, 0, len(changes))
	for k := range changes {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if !done[k] {
			v, err := encodeJSON(changes[k])
			if err != nil {
				return nil, err
			}
			put(k, v)
		}
	}
	put("is_check_apply", []byte("false"))
	b.WriteByte('}')
	return b.Bytes(), nil
}

func (x *writeRun) updateShow(detailN int, changes ...string) string {
	extra := "这次没有额外去掉的键"
	if len(x.opt.dropKeys) > 0 {
		extra = "这次额外去掉（--drop-keys）：" + strings.Join(x.opt.dropKeys, "、")
	}
	return fmt.Sprintf("第 %d 个请求读到的详情，去掉只读的键（%s），去掉默认不发的键（%s），为空时不发的键（%s）为空就去掉，%s，再改：\n%s\nis_check_apply → false\n别的键（含不认识的）照原来的先后原样发回。",
		detailN, strings.Join(readOnlyKeys, "、"), strings.Join(defaultDropKeys, "、"), strings.Join(netease.ItemUpdateDropIfEmpty, "、"), extra,
		strings.Join(changes, "\n"))
}

// compareDetail 写出更新前后的对照：status、item_version、res 的 res_id 和文件摘要。
func (x *writeRun) compareDetail(before, after map[string]json.RawMessage) {
	x.note("更新前：%s", rowLine(before))
	x.note("更新后：%s", rowLine(after))
	x.note("item_version：%s → %s（%s）", string(before["item_version"]), string(after["item_version"]), changedText(before["item_version"], after["item_version"]))
	x.note("res：res_id %s → %s（%s）；res_info %s；cdn_info %s", resField(before, "res_id"), resField(after, "res_id"),
		changedText(json.RawMessage(resField(before, "res_id")), json.RawMessage(resField(after, "res_id"))),
		changedText(json.RawMessage(resField(before, "res_info")), json.RawMessage(resField(after, "res_info"))),
		changedText(json.RawMessage(resField(before, "cdn_info")), json.RawMessage(resField(after, "cdn_info"))))
}

func changedText(a, b json.RawMessage) string {
	if bytes.Equal(bytes.TrimSpace(a), bytes.TrimSpace(b)) {
		return "没变"
	}
	return "变了"
}

// resField 是 res 里各项某个键的原文（res_id 是数字，照写；别的只拿来比）。
func resField(m map[string]json.RawMessage, key string) string {
	var res []map[string]json.RawMessage
	_ = json.Unmarshal(m["res"], &res)
	var parts []string
	for _, e := range res {
		parts = append(parts, string(e[key]))
	}
	return "[" + strings.Join(parts, ",") + "]"
}

func runUpdateInfo(ctx context.Context, x *writeRun) {
	before, ok := x.readDetail(ctx, "读最新详情（整份往返的底）")
	if !ok {
		return
	}
	raw, info := x.detailRaw, writeInfoUpdated
	path, shown := x.itemPath("/update")
	res := x.send(ctx, "POST", path, shown, x.updateShow(len(x.reqs), "info → "+strconv.Quote(info)), "只改详情里的一句话",
		func() ([]byte, error) { return x.updateBody(raw, map[string]any{"info": info}) })
	if res == nil || !x.dry && res.Outcome != netease.WriteOK {
		return
	}
	after, ok := x.readDetail(ctx, "更新后读详情")
	if ok && !x.dry {
		x.compareDetail(before, after)
	}
}

func runUpdatePackage(ctx context.Context, x *writeRun) { x.replacePackage(ctx, false) }

func runBodyRewrite(ctx context.Context, x *writeRun) { x.replacePackage(ctx, true) }

// replacePackage 换一个新的行为包（rewrite：回执的 body 换一种写法再发）。
func (x *writeRun) replacePackage(ctx context.Context, rewrite bool) {
	before, ok := x.readDetail(ctx, "读最新详情（整份往返的底）")
	if !ok {
		return
	}
	detailN, raw := len(x.reqs), x.detailRaw
	var old []map[string]json.RawMessage
	if !x.dry && (json.Unmarshal(before["res"], &old) != nil || len(old) == 0) {
		x.stop = "详情里没有 res"
		return
	}
	pack := testFile{name: writePackName, contentType: "application/zip", fileType: "zip_package", secure: true,
		data: behaviorPack(x.w.PackUUID, x.w.ModuleUUID, x.w.PackPatch+1), what: "新的行为包（同一个包，版本号加 1）"}
	tok, ok := x.token(ctx, pack.fileType, pack.secure)
	if !ok {
		return
	}
	rec, ok := x.upload(ctx, tok, pack, true)
	if !ok {
		return
	}
	recN := len(x.reqs)
	changes := []string{fmt.Sprintf("res[0]：去掉 res_id；res_url → <第 %d 个请求的回执 {body, file_type, sign}>；res_name → %q；add_version → true（别的键照旧）", recN, writePackName)}
	if x.opt.keepResID {
		changes = []string{fmt.Sprintf("res[0]：保留 res_id；res_url → <第 %d 个请求的回执 {body, file_type, sign}>；res_name → %q；add_version → false（别的键照旧）", recN, writePackName)}
	}
	note := "换行为包"
	if rewrite {
		changes = append(changes, "回执的 body 换一种写法：原来带空格的压紧、原来紧凑的在冒号逗号后加空格（字符串、数字原样）")
		note = "换行为包，回执的 body 换一种写法"
	}
	sent := rec.Body
	if rewrite && !x.dry {
		sent = respaced(rec.Body)
		x.red.secret(sent)
		x.note("回执的 body：原文 %s；发出去的 %s", separatorText(rec.Body), separatorText(sent))
	}
	path, shown := x.itemPath("/update")
	res := x.send(ctx, "POST", path, shown, x.updateShow(detailN, changes...), note, func() ([]byte, error) {
		entry := map[string]any{}
		for k, v := range old[0] {
			entry[k] = v
		}
		entry["res_url"] = map[string]any{"body": sent, "file_type": rec.FileType, "sign": rec.Sign}
		entry["res_name"] = writePackName
		entry["add_version"] = !x.opt.keepResID
		if !x.opt.keepResID {
			delete(entry, "res_id")
		}
		list := []any{entry}
		for _, e := range old[1:] {
			list = append(list, e)
		}
		return x.updateBody(raw, map[string]any{"res": list})
	})
	if res == nil || !x.dry && res.Outcome != netease.WriteOK {
		return
	}
	if !x.dry {
		x.w.PackPatch++
		_ = x.save()
	}
	after, ok := x.readDetail(ctx, "更新后读详情")
	if ok && !x.dry {
		x.compareDetail(before, after)
	}
}

func runBadRequest(ctx context.Context, x *writeRun) {
	_, ok := x.readDetail(ctx, "读最新详情（整份往返的底）")
	if !ok {
		return
	}
	raw, info := x.detailRaw, writeInfoBad
	path, shown := x.itemPath("/update")
	res := x.send(ctx, "POST", path, shown, x.updateShow(len(x.reqs), "info → "+strconv.Quote(info)), "故意提交带 <b> 的详情",
		func() ([]byte, error) { return x.updateBody(raw, map[string]any{"info": info}) })
	if res != nil && res.Outcome == netease.WriteOK {
		x.note("没被拒：详情现在带着 <b>")
		x.next = "neprobe --write update-info --confirm update-info 改回去。"
	}
}

// ───── 提审、撤回、自测 ─────

// pollList 每 20 秒读一次列表，最多 writePolls 次；状态到了 stopAt 里的就停。
func (x *writeRun) pollList(ctx context.Context, stopAt ...string) {
	for i := 1; i <= writePolls; i++ {
		if !x.dry {
			sleep := x.c.Sleep
			if sleep == nil {
				sleep = func(ctx context.Context, d time.Duration) error {
					t := time.NewTimer(d)
					defer t.Stop()
					select {
					case <-t.C:
						return nil
					case <-ctx.Done():
						return ctx.Err()
					}
				}
			}
			if err := sleep(ctx, writePollEvery); err != nil {
				x.stop = "中途停止了"
				return
			}
		}
		row, ok := x.listRow(ctx, fmt.Sprintf("第 %d 次看状态（约 %d 秒后；最多 %d 次，到 %s 就停）", i, i*int(writePollEvery/time.Second), writePolls, strings.Join(stopAt, " / ")))
		if !ok || x.dry {
			continue
		}
		if slices.Contains(stopAt, statusOf(row)) {
			return
		}
	}
}

// statusIs 读列表、核对测试作品此刻的状态；演练时当作是 want 里的第一个。
func (x *writeRun) statusIs(ctx context.Context, note string, want ...string) bool {
	row, ok := x.listRow(ctx, note)
	if !ok || x.dry {
		return ok
	}
	if st := statusOf(row); row == nil || !slices.Contains(want, st) {
		x.stop = fmt.Sprintf("测试作品此刻的状态是 %q，不是 %s，没发", st, strings.Join(want, " / "))
		return false
	}
	return true
}

func runApplyReview(ctx context.Context, x *writeRun) { x.applyReview(ctx, false) }

func runApplyReviewConfirm(ctx context.Context, x *writeRun) { x.applyReview(ctx, true) }

func (x *writeRun) applyReview(ctx context.Context, confirm bool) {
	if !x.statusIs(ctx, "提审前看状态（要是 init）", netease.ItemStatusInit) {
		return
	}
	body := map[string]any{"apply_review_text": writeReviewNote, "is_check_apply": confirm}
	path, shown := x.itemPath("/apply_review")
	note := "提审（is_check_apply false）"
	if confirm {
		note = "提审，确认排队（is_check_apply true）"
	}
	res := x.send(ctx, "PUT", path, shown, showJSON(body), note, func() ([]byte, error) { return encodeJSON(body) })
	if res == nil || !x.dry && res.Outcome != netease.WriteOK {
		return
	}
	if !x.dry {
		x.w.QueueConfirm = false
		var d map[string]json.RawMessage
		_ = json.Unmarshal(res.Data, &d)
		if string(d["need_check_apply"]) == "true" {
			x.w.QueueConfirm = !confirm
			_ = x.save()
			x.stop = fmt.Sprintf("网易要求排队确认（need_check_apply=true，queue_length=%s）：没生效，没自动再发", string(d["queue_length"]))
			x.next = "主会话决定：要排队就 neprobe --write apply-review-confirm --confirm apply-review-confirm；不提审就什么都不用做（作品还是 init）。"
			if confirm {
				x.next = "带 is_check_apply true 也还要求确认：停下，请主会话看。"
			}
			return
		}
		_ = x.save()
	}
	x.pollList(ctx, netease.ItemStatusReject, netease.ItemStatusAccept, netease.ItemStatusInit)
	x.next = "测试作品永远不上架：接着撤回 neprobe --write cancel-review --confirm cancel-review（preparing / reviewing 时才能撤回）。"
}

func runCancelReview(ctx context.Context, x *writeRun) {
	if !x.statusIs(ctx, "撤回前看状态（要是 preparing / reviewing）", netease.ItemStatusPreparing, netease.ItemStatusReviewing) {
		return
	}
	path, shown := x.itemPath("/cancel_review")
	res := x.send(ctx, "PUT", path, shown, "{}", "撤回提审", func() ([]byte, error) { return []byte("{}"), nil })
	if res == nil || !x.dry && res.Outcome != netease.WriteOK {
		return
	}
	x.listRow(ctx, "撤回后看状态")
}

func runSelfTest(ctx context.Context, x *writeRun) {
	if !x.statusIs(ctx, "自测前看状态（要是 init）", netease.ItemStatusInit) {
		return
	}
	body := map[string]any{"self_test_pass_check": true}
	path, shown := x.itemPath("/self-test-apply")
	res := x.send(ctx, "PUT", path, shown, showJSON(body), "免机审自测", func() ([]byte, error) { return encodeJSON(body) })
	if res == nil || !x.dry && res.Outcome != netease.WriteOK {
		return
	}
	if !x.dry {
		var d map[string]json.RawMessage
		_ = json.Unmarshal(res.Data, &d)
		if string(d["need_check_apply"]) == "true" {
			x.stop = "网易要求排队确认：没生效，没自动再发"
			return
		}
	}
	x.pollList(ctx, netease.ItemStatusSelfTest, netease.ItemStatusInit, netease.ItemStatusReject)
	x.next = "取消自测：neprobe --write cancel-self-test --confirm cancel-self-test。"
}

func runCancelSelfTest(ctx context.Context, x *writeRun) {
	if !x.statusIs(ctx, "取消前看状态（要是 self_test / self_test_prepare）", netease.ItemStatusSelfTest, netease.ItemStatusSelfTestPrepare) {
		return
	}
	path, shown := x.itemPath("/cancel_self_test")
	res := x.send(ctx, "PUT", path, shown, "{}", "取消自测", func() ([]byte, error) { return []byte("{}"), nil })
	if res == nil || !x.dry && res.Outcome != netease.WriteOK {
		return
	}
	x.listRow(ctx, "取消后看状态")
}

func runDelete(ctx context.Context, x *writeRun) {
	if !x.statusIs(ctx, "删除前看状态（只在 init 时删）", netease.ItemStatusInit) {
		switch x.status {
		case netease.ItemStatusPreparing, netease.ItemStatusReviewing:
			x.next = "先撤回提审：neprobe --write cancel-review --confirm cancel-review，回到 init 再删。"
		case netease.ItemStatusSelfTest, netease.ItemStatusSelfTestPrepare:
			x.next = "先取消自测：neprobe --write cancel-self-test --confirm cancel-self-test，回到 init 再删。"
		case "":
		default:
			x.next = "这个状态下参考实现不让删（只有 init 能删）：请主会话在网页上看，别上架。"
		}
		return
	}
	if x.role == roleMaster && !x.masterBeforeDelete(ctx) {
		return
	}
	path, shown := x.itemPath("")
	res := x.send(ctx, "DELETE", path, shown, "", "删除"+roleLabel(x.role), func() ([]byte, error) { return nil, nil })
	if res == nil || !x.dry && res.Outcome != netease.WriteOK {
		return
	}
	row, ok := x.listRow(ctx, "删除后在列表里确认没了")
	if !ok || x.dry {
		return
	}
	if row != nil {
		x.note("删除回了 ok，但列表里还有它：%s", rowLine(row))
		return
	}
	x.w.Item, x.w.QueueConfirm = itemDeleted, false
	_ = x.save()
	x.note("测试作品删掉了，状态文件标记完成")
}

// isEmptyValue：值是 null、空串、空数组、空对象（键不在时 raw 为 nil，也算空）。
func isEmptyValue(raw json.RawMessage) bool {
	switch string(bytes.TrimSpace(raw)) {
	case "", "null", `""`, "[]", "{}":
		return true
	}
	return false
}

// ───── JSON ─────

// encodeJSON 是发出去的正文：紧凑、不转义 <>&（详情是 HTML）。
func encodeJSON(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}

// showJSON 是报告、演练里的正文：缩进、键按字典序。
func showJSON(v any) string {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	_ = enc.Encode(v)
	return strings.TrimSuffix(buf.String(), "\n")
}
