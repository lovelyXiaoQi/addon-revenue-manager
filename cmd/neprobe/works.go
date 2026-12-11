package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"arris/internal/netease"
)

// ───────────────────────── 作品与提审的只读核实（--works）─────────────────────────
//
// 二期（组件上传与提审）开工前的只读核实：只发 GET。各节对应核实项 R1–R10：一、作品列表里的字段和冷却线索（works_sections.go）；二、作品详情；三、表单配置 mc_consts；四、设置；
// 五、账号的权限字段；六、标签；七、电脑版的审核反馈；八、上传凭证（加 --file-token 才做）；九、R11 这次不做；十、审核轮次
// 的线索（本文件）；最后"给二期的结论"。--works-only 只做第十节；--file-token-only 只做第八节（先读一次表单配置取 fp_type）；
// --works-form 只做资料表单要的几样（第二节的手机版 add-ons 样本、第三、四、六节，见 works_form.go）。
//
// 第十节：平台靠作品列表里 status 的变化发现审核结果，一件本来就是 reject 的作品原样再提审又被驳回时，两次刷新之间 status
// 走了 reject → 审核中 → reject，前后都是 reject，平台看不出来。这一节把列表、详情里和审核有关的时间的原值、审核反馈的条数
// 和每条的时间写出来，末尾每件作品一行"指纹"，在再触发一次驳回的前后各跑一次、比这几行。
//
// 脱敏：作品名、简介、意见原文、地址、模组码、关联的作品 ID、账号标识、上传凭证不写原值，作品 ID 只留前后 4 位，地址只写
// 主机；时间不是秘密，照原值写；mc_consts、setting/common 里的公开配置照写。见过的原文（时间和公开配置除外）都进复查的
// 原文表，收尾时在报告里再查一遍。

const (
	worksMaxIDs         = 10 // --works 最多指定几件
	worksAutoReview     = 6  // 第十节没指定作品时最多查几件
	worksChangeLogs     = 5  // change_log 最多列几条
	worksDefaultDetails = 12 // 第二节默认最多查几件的详情（--works-max）
	worksMaxDetails     = 20
)

var worksSegments = []netease.Platform{netease.PlatformPE, netease.PlatformPC}

// worksOptions 是 --works 的参数。
type worksOptions struct {
	ids        []string // 指定的作品；空 = 自动挑
	only       bool     // --works-only：只做第十节
	maxDetails int      // --works-max：第二节最多查几件
	fileToken  bool     // --file-token：做第八节
	tokenOnly  bool     // --file-token-only：只做第八节（不读作品列表、详情）
	form       bool     // --works-form：只做资料表单要的几样
	sync       bool     // --works-sync：只做同步生成电脑版的那一节（works_sync.go）
	dlc        bool     // --works-dlc：只做前置组件与主包 / 副包的那一节（works_dlc.go）；指定了作品时只读那几件的主包 / 副包形状
	follow     bool     // --follow：--works-dlc 指定作品时，顺着它们的主包、副包名单再读
	marks      bool     // --works-marks：只读一件作品里认新作品要用的值，写指纹（works_marks.go）
	price      bool     // --works-price：只读几件作品里和改价有关的键的原值（works_price.go）
}

// worksAutoStatuses 是第十节没指定作品时挑的状态，按这个先后（同一种状态手机版在前）。
var worksAutoStatuses = []string{netease.ItemStatusReject, netease.ItemStatusReviewing, netease.ItemStatusPreparing, netease.ItemStatusAccept}

// worksReviewFields 是第十节写出的列表、详情里的字段，按这个顺序。
var worksReviewFields = []string{"status", "item_real_status", "apply_review_time", "repeat_apply_review_time", "update_time",
	"create_time", "online_time", "first_online_time", "first_accept_time", "queue_position", "urgent_status", "item_version"}

// worksTimeKey 认出像时间的键（op_time、apply_review_time、create_date、created_at……；can_update_pc 这种不算）：它们的值
// 不是秘密，照原值写。
var worksTimeKey = regexp.MustCompile(`(?i)((^|_)(time|date|timestamp)($|_)|_at$)`)

// worksSafeText 是可以照原样写出来的短取值（版本号、状态、时间这一类）用到的字符。
var worksSafeText = regexp.MustCompile(`^[0-9A-Za-z_.:+\-/ ]+$`)

// worksZone 认出带时区的时间写法（Z、+08:00、+0800、+08）。
var worksZone = regexp.MustCompile(`\d(Z|[+-]\d{2}(:?\d{2})?)$`)

// worksFlag 是 --works：单写就开启（作品自动挑），后面跟作品 ID（几个用逗号分开）就只查这些。
type worksFlag struct {
	on  bool
	ids itemFlag
}

func (f *worksFlag) String() string   { return f.ids.String() }
func (f *worksFlag) IsBoolFlag() bool { return true }

func (f *worksFlag) Set(v string) error {
	f.on = true
	switch v {
	case "", "true":
		return nil
	case "false":
		f.on = false
		return nil
	}
	return f.ids.Set(v)
}

var idListArg = regexp.MustCompile(`^[0-9][0-9,]*$`)

// joinWorksArg：--works 后面隔着空格跟着作品 ID 时并成 --works=作品ID（能单写的参数，flag 包不认隔开的值）。
func joinWorksArg(args []string) []string {
	out := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		if (args[i] == "--works" || args[i] == "-works") && i+1 < len(args) && idListArg.MatchString(args[i+1]) {
			out = append(out, args[i]+"="+args[i+1])
			i++
			continue
		}
		out = append(out, args[i])
	}
	return out
}

func (a *app) works(ctx context.Context, in *input, opt worksOptions, maxRequests int, dataDir string) int {
	client, pacer := a.pacedClient(maxRequests)
	if opt.maxDetails <= 0 {
		opt.maxDetails = worksDefaultDetails
	}
	r := &worksRun{a: a, c: client, s: in.session, pacer: pacer, red: newRedactor(), opt: opt,
		lists: map[netease.Platform]*netease.RawItemList{}, details: map[string]*rawResult{}, feedbacks: map[string]*rawResult{},
		cool: map[netease.Platform]*coolFinding{}, detailKeys: map[netease.Platform]map[string]bool{}, settings: map[string]json.RawMessage{}}
	for _, id := range opt.ids {
		r.red.secret(id)
	}
	text := r.report(ctx, in.describe)
	code := a.saveReport(text, dataDir, "works")
	a.keepSession(in, dataDir)
	return code
}

// worksRun 是一次 --works。
type worksRun struct {
	a     *app
	c     *netease.Client
	s     *netease.Session
	pacer *pacedTransport
	red   *redactor
	opt   worksOptions
	lists map[netease.Platform]*netease.RawItemList
	// details、feedbacks 是取过的详情、审核反馈（键是"段/作品ID"）：后面的节用到同一件就不重取。
	details, feedbacks map[string]*rawResult

	// 给"给二期的结论"用的：各节看到的。
	cool       map[netease.Platform]*coolFinding
	detailKeys map[netease.Platform]map[string]bool // 第二节各段样本详情里出现过的顶层键
	consts     map[string]json.RawMessage           // 第三节的 mc_consts（拿到了才有）
	fpTypes    []string                             // 第三节里出现过的 fp_type
	settings   map[string]json.RawMessage           // 第四节的设置
	me         map[string]json.RawMessage           // 第五节的 users/me
	tokens     []tokenFinding                       // 第八节
}

// rawResult 是一次原样读取的结果。
type rawResult struct {
	data json.RawMessage
	err  error
}

// detail 取一件作品的详情；这次运行里取过就用取过的。
func (r *worksRun) detail(ctx context.Context, p netease.Platform, id string) (json.RawMessage, error) {
	key := string(p) + "/" + id
	if c := r.details[key]; c != nil {
		return c.data, c.err
	}
	fmt.Fprintf(r.a.stderr, "  取%s作品 %s 的详情……\n", platformText(p), maskID(id))
	data, err := r.c.ItemDetailRaw(ctx, r.s, p, id)
	if err == nil {
		r.red.walk(data, "", 0)
	}
	r.details[key] = &rawResult{data, err}
	return data, err
}

// feedbackRaw 取一件作品的审核反馈；这次运行里取过就用取过的。
func (r *worksRun) feedbackRaw(ctx context.Context, p netease.Platform, id string) (json.RawMessage, error) {
	key := string(p) + "/" + id
	if c := r.feedbacks[key]; c != nil {
		return c.data, c.err
	}
	fmt.Fprintf(r.a.stderr, "  取%s作品 %s 的审核反馈……\n", platformText(p), maskID(id))
	data, err := r.c.ItemFeedbackRaw(ctx, r.s, p, id)
	if err == nil {
		r.red.walk(data, "", 0)
	}
	r.feedbacks[key] = &rawResult{data, err}
	return data, err
}

// worksItem 是一件要查的作品：哪个段、作品 ID、列表里那一行。
type worksItem struct {
	platform netease.Platform
	id       string
	row      map[string]json.RawMessage
}

func (r *worksRun) errText(err error) string { return probeErrText(err, r.pacer, r.red) }

func (r *worksRun) report(ctx context.Context, input string) string {
	w := &textWriter{}
	w.line(0, "输入："+input)
	w.line(0, "只读：只发 GET。作品名、简介、意见原文、地址、模组码、关联的作品 ID、账号标识、上传凭证不写原值，作品 ID 只留前后 4 位，"+
		"地址只写主机；时间照原值写，括号里是换算成的北京时间；表单配置、设置是网易给所有开发者的公开配置，照写。")
	if r.opt.sync {
		w.line(0, "这次只做同步生成电脑版那一节（--works-sync）：两个段的作品列表、手机版 sync_pc_flag 为 true 的 add-ons 作品详情最多 2 件、"+
			"它们在电脑版那边对应的作品详情、表单配置（items/mc_consts/），一共不超过 7 个请求，全是 GET。")
		r.readLists(ctx, w)
		w.blank()
		r.syncSection(ctx, w)
		return r.finish(w)
	}
	if r.opt.marks {
		r.marksSection(ctx, w)
		return r.finish(w)
	}
	if r.opt.price {
		r.priceSection(ctx, w)
		return r.finish(w)
	}
	if r.opt.dlc && len(r.opt.ids) > 0 {
		r.dlcTargets(ctx, w)
		return r.finish(w)
	}
	if r.opt.dlc {
		w.line(0, fmt.Sprintf("这次只做前置组件与主包 / 副包那一节（--works-dlc）：手机版的作品列表、最近建的 add-ons（pri_type 2）最多 %d 件和"+
			"前置模组（pri_type 9）最多 %d 件的详情、两种候选搜索（查询词「%s」），一共不超过 %d 个请求，全是 GET。", worksDLCAddons,
			worksDLCPrereqs, worksDLCQuery, 1+worksDLCAddons+worksDLCPrereqs+2))
		r.readPE(ctx, w)
		w.blank()
		r.dlcSection(ctx, w)
		return r.finish(w)
	}
	if r.opt.form {
		w.line(0, "这次只做资料表单要的几样（--works-form）：两个段的作品列表、表单配置（items/mc_consts/）、两项设置、默认标签（item-tag/）、"+
			"手机版 add-ons（pri_type 2）作品的详情最多 3 件（在架的、驳回的、待提交的各一件）。表单配置、设置、默认标签是公开配置，完整写。")
		r.readLists(ctx, w)
		for _, section := range []func(context.Context, *textWriter){r.formDetailSamples, r.mcConsts, r.settingsSection, r.itemTags} {
			w.blank()
			section(ctx, w)
		}
		return r.finish(w)
	}
	if r.opt.tokenOnly {
		w.line(0, "这次只做第八节（--file-token-only）：先读一次表单配置（items/mc_consts/）取资源包的 fp_type，再要上传凭证；不读作品列表、详情。")
		r.tokenTypes(ctx, w)
		w.blank()
		r.fileTokens(ctx, w)
		return r.finish(w)
	}
	if r.opt.only {
		w.line(0, "这次只做第十节（--works-only）：两个段的作品列表各 1 个请求，每件作品的详情、审核反馈各 1 个请求。")
	} else {
		token := "没加 --file-token，不要上传凭证"
		if r.opt.fileToken {
			token = "加了 --file-token，要了上传凭证（不传文件、不改作品）"
		}
		w.line(0, fmt.Sprintf("这次查了：两个段的作品列表；最多 %d 件作品的详情；表单配置（mc_consts 两种写法）；两项设置；账号信息（users/me）；默认标签（item-tag/）；"+
			"一件被驳回的电脑版作品的审核反馈（有的话）；第十节每件作品的详情、审核反馈（前面取过的不重取）；%s。", r.opt.maxDetails, token))
	}
	r.readLists(ctx, w)
	if !r.opt.only {
		for _, section := range []func(context.Context, *textWriter){r.listFields, r.detailSamples, r.mcConsts, r.settingsSection, r.account,
			r.itemTags, r.pcFeedback, r.fileTokens} {
			w.blank()
			section(ctx, w)
		}
		w.blank()
		w.line(0, "九、前置、DLC 的搜索接口（R11）：这次不做。")
	}
	w.blank()
	r.reviewRounds(ctx, w, r.opt.ids)
	if !r.opt.only {
		w.blank()
		r.conclusions(w)
	}
	return r.finish(w)
}

// finish 写报告的末尾（请求数），做脱敏复查，返回报告的全文。
func (r *worksRun) finish(w *textWriter) string {
	w.blank()
	if r.pacer.hit {
		w.line(0, fmt.Sprintf("请求数到了上限（%d 个），到上限之后的请求都没发，上面写着“请求数到了上限”的都是因为这个；可以用 --max-requests 放大。", r.pacer.max))
	}
	w.line(0, fmt.Sprintf("请求：一共 %d 个，全是 GET（相邻两个至少隔 1 秒）。", r.pacer.count()))
	scrubbed, n, checked := r.red.scrub(w.String())
	if n > 0 {
		scrubbed += fmt.Sprintf("脱敏复查：在报告里发现 %d 处疑似敏感内容（检查了 %d 个原文），已经替换成 ***。这说明工具本身有缺陷，请告诉开发方（报告仍然可以发）。\n", n, checked)
	} else {
		scrubbed += fmt.Sprintf("脱敏复查：检查了 %d 个原文（作品名、作品 ID、意见原文、地址、编号、长串等），报告里一处也没有出现。\n", checked)
	}
	return scrubbed
}

// readLists 读两个段的作品列表（各一个请求），把里面的原文记进复查表。
func (r *worksRun) readLists(ctx context.Context, w *textWriter) {
	for _, p := range []netease.Platform{netease.PlatformPE, netease.PlatformPC} {
		fmt.Fprintf(r.a.stderr, "  读取%s的作品列表……\n", platformText(p))
		list, err := r.c.ItemListRaw(ctx, r.s, p)
		if err != nil {
			w.line(0, fmt.Sprintf("%s的作品列表没拿到：%s。", platformText(p), r.errText(err)))
			continue
		}
		for _, row := range list.Rows {
			r.red.walkObject(row)
		}
		r.lists[p] = list
		s := fmt.Sprintf("%s的作品列表：%d 件", platformText(p), len(list.Rows))
		switch {
		case !list.CountKnown:
			s += "（网易没给总数）"
		case int64(len(list.Rows)) != list.Count:
			s += fmt.Sprintf("（网易说 %d 件；只发了一次请求，没翻页）", list.Count)
		}
		w.line(0, s+"。")
	}
}

// ───── 第十节：审核轮次的线索 ─────

func (r *worksRun) reviewRounds(ctx context.Context, w *textWriter, ids []string) {
	w.line(0, "十、审核轮次的线索")
	items := r.pickReview(w, ids)
	var prints []string
	for i, it := range items {
		if r.pacer.hit {
			w.line(1, fmt.Sprintf("请求数到了上限（%d 个，可以用 --max-requests 放大），后面 %d 件没查。", r.pacer.max, len(items)-i))
			break
		}
		prints = append(prints, r.reviewItem(ctx, w, i+1, it))
	}
	if len(prints) == 0 {
		return
	}
	w.line(1, "指纹（每件一行：段 作品 | status | apply_review_time | repeat_apply_review_time | update_time | 反馈条数 | 最新 op_time；"+
		"列表里没有的写 -；再触发一次驳回的前后各跑一次，比这几行）：")
	for _, p := range prints {
		w.line(2, p)
	}
}

// pickReview 挑第十节要查的作品：指定了就按指定的（两个段的列表里作品 ID 是它的都查），没指定就挑列表里 reject、
// reviewing、preparing、accept 的，最多 worksAutoReview 件。
func (r *worksRun) pickReview(w *textWriter, ids []string) []worksItem {
	var out []worksItem
	if len(ids) > 0 {
		var missing []string
		seen := map[string]bool{}
		for _, id := range ids {
			if seen[id] {
				continue
			}
			seen[id] = true
			found := false
			for _, p := range []netease.Platform{netease.PlatformPE, netease.PlatformPC} {
				if list := r.lists[p]; list != nil {
					for _, row := range list.Rows {
						if orderID(row["item_id"]) == id {
							out = append(out, worksItem{platform: p, id: id, row: row})
							found = true
						}
					}
				}
			}
			if !found {
				missing = append(missing, maskID(id))
			}
		}
		w.line(1, fmt.Sprintf("查的是指定的 %d 件作品（两个段的列表里作品 ID 是它的都查）。", len(seen)))
		if len(missing) > 0 {
			w.line(1, "两个段拿到的列表里都没有、没查的："+strings.Join(missing, "、")+"。")
		}
		return out
	}
	total := 0
	for _, status := range worksAutoStatuses {
		for _, p := range []netease.Platform{netease.PlatformPE, netease.PlatformPC} {
			list := r.lists[p]
			if list == nil {
				continue
			}
			for _, row := range list.Rows {
				id := orderID(row["item_id"])
				if strings.TrimSpace(valueText(row["status"], hasKey(row, "status"))) != status || !isDigits(id) {
					continue
				}
				total++
				if len(out) < worksAutoReview {
					out = append(out, worksItem{platform: p, id: id, row: row})
				}
			}
		}
	}
	if total == 0 {
		w.line(1, "没指定作品；列表里没有 reject、reviewing、preparing、accept 的作品，这一节没查。可以用 --works 作品ID 指定。")
		return nil
	}
	w.line(1, fmt.Sprintf("没指定作品：挑列表里 reject、reviewing、preparing、accept 的（按这个先后，同一种手机版在前），最多 %d 件；符合的一共 %d 件，这次查 %d 件。",
		worksAutoReview, total, len(out)))
	return out
}

// reviewItem 写一件作品：列表那一行、详情、审核反馈；返回它的指纹。
func (r *worksRun) reviewItem(ctx context.Context, w *textWriter, n int, it worksItem) string {
	w.line(1, fmt.Sprintf("%d. %s 作品 %s", n, platformText(it.platform), maskID(it.id)))
	w.line(2, "列表那一行：")
	var absent []string
	for _, k := range worksReviewFields {
		if _, ok := it.row[k]; !ok {
			absent = append(absent, k)
			continue
		}
		w.line(3, k+"："+r.fieldText(k, it.row))
	}
	if len(absent) > 0 {
		w.line(3, "没有这个字段的："+strings.Join(absent, "、"))
	}

	detail, err := r.detail(ctx, it.platform, it.id)
	switch {
	case err != nil:
		w.line(2, "详情没拿到："+r.errText(err)+"。")
	default:
		obj, wrap, ok := detailObject(detail)
		if !ok {
			w.line(2, "详情的 data 不是对象（"+jsonType(detail)+"）。")
			break
		}
		head := "详情（同名字段和列表对照）："
		if wrap != "" {
			head = "详情（data 里又包了一层 " + wrap + "；同名字段和列表对照）："
		}
		w.line(2, head)
		r.compareDetail(w, obj, it.row)
		r.changeLog(w, obj)
	}

	count, latest := r.feedback(ctx, w, it)
	return strings.Join([]string{platformText(it.platform) + " " + maskID(it.id), r.printValue(it.row, "status"),
		r.printValue(it.row, "apply_review_time"), r.printValue(it.row, "repeat_apply_review_time"), r.printValue(it.row, "update_time"),
		count, latest}, " | ")
}

// detailObject 取详情的作品对象：data 本身；data 里没有 item_id、又正好包着 item、detail、data 里的一个对象时取里面那层
// （mcdev_income 兼容这几种写法），wrap 是那一层的键名。
func detailObject(data json.RawMessage) (obj map[string]json.RawMessage, wrap string, ok bool) {
	if jsonType(data) != "对象" || json.Unmarshal(data, &obj) != nil {
		return nil, "", false
	}
	if _, has := obj["item_id"]; has {
		return obj, "", true
	}
	for _, k := range []string{"item", "detail", "data"} {
		var inner map[string]json.RawMessage
		if raw, has := obj[k]; has && jsonType(raw) == "对象" && json.Unmarshal(raw, &inner) == nil {
			return inner, k, true
		}
	}
	return obj, "", true
}

// fieldText 是一行里一个字段写进报告的样子：时间照原值（括号里是北京时间），别的短取值照写，长的只写类型和长度。
func (r *worksRun) fieldText(k string, row map[string]json.RawMessage) string {
	raw, ok := row[k]
	if !ok {
		return "没有这个字段"
	}
	if worksTimeKey.MatchString(k) {
		return r.timeText(raw)
	}
	s := r.scalarText(raw)
	if k == "status" {
		if label := netease.ItemStatusLabel(strings.Trim(s, `"`)); label != "" {
			s += "（" + label + "）"
		}
	}
	return s
}

// compareDetail 写详情里的字段和列表里同名字段的对照：和列表不一样的、只有详情有的逐个写出取值；一样的、只有列表有的、
// 两边都没有的各并成一行只写键名。
func (r *worksRun) compareDetail(w *textWriter, detail, row map[string]json.RawMessage) {
	var same, onlyList, neither []string
	for _, k := range worksReviewFields {
		dv, dok := detail[k]
		lv, lok := row[k]
		switch {
		case !dok && !lok:
			neither = append(neither, k)
		case !dok:
			onlyList = append(onlyList, k)
		case lok && canonical(dv) == canonical(lv):
			same = append(same, k)
		case !lok:
			w.line(3, k+"："+r.fieldText(k, detail)+"（列表里没有这个字段）")
		default:
			w.line(3, k+"："+r.fieldText(k, detail)+"——和列表不一样")
		}
	}
	for _, g := range []struct {
		name string
		keys []string
	}{{"和列表一样的", same}, {"列表里有、详情里没有的", onlyList}, {"两边都没有的", neither}} {
		if len(g.keys) > 0 {
			w.line(3, g.name+"："+strings.Join(g.keys, "、"))
		}
	}
}

// timeText 写一个时间取值：字符串照原文加引号，认得出时括号里写北京时间（不带时区的写"不带时区"）；数字照写，像秒或毫秒
// 的时间戳时括号里写北京时间；认不出的短串照写并注明，长的只写长度。
func (r *worksRun) timeText(raw json.RawMessage) string {
	raw = bytes.TrimSpace(raw)
	switch jsonType(raw) {
	case "null":
		return "null"
	case "字符串":
		var s string
		_ = json.Unmarshal(raw, &s)
		if strings.TrimSpace(s) == "" {
			return "空串"
		}
		if t, ok := shipTime(raw); ok {
			r.red.show(s)
			if len(s) > 10 && worksZone.MatchString(s[10:]) {
				return `"` + s + `"（北京时间 ` + bjText(t) + "）"
			}
			return `"` + s + `"（不带时区）`
		}
		if utf8.RuneCountInString(s) <= 40 && worksSafeText.MatchString(s) {
			r.red.show(s)
			return `"` + s + `"（认不出是时间）`
		}
		return fmt.Sprintf("字符串（%d 字，认不出是时间）", utf8.RuneCountInString(s))
	case "数字":
		s := string(raw)
		r.red.show(s)
		if n, ok := jsonInt(raw); ok {
			switch {
			case n >= 1e9 && n < 1e10:
				return s + "（按秒算是北京时间 " + bjText(time.Unix(n, 0)) + "）"
			case n >= 1e12 && n < 1e13:
				return s + "（按毫秒算是北京时间 " + bjText(time.UnixMilli(n)) + "）"
			}
		}
		return s
	}
	return jsonType(raw)
}

// scalarText 写一个不是时间的短取值：数字、真假、null 照写；字符串是版本号、状态这样的短串时加引号照写，别的只写长度。
func (r *worksRun) scalarText(raw json.RawMessage) string {
	raw = bytes.TrimSpace(raw)
	switch jsonType(raw) {
	case "null", "真假":
		return string(raw)
	case "数字":
		if len(raw) > 20 {
			return fmt.Sprintf("数字（%d 位）", len(raw))
		}
		return r.red.show(string(raw))
	case "字符串":
		var s string
		_ = json.Unmarshal(raw, &s)
		switch {
		case s == "":
			return "空串"
		case utf8.RuneCountInString(s) <= 32 && worksSafeText.MatchString(s):
			return `"` + r.red.show(s) + `"`
		}
		return fmt.Sprintf("字符串（%d 字）", utf8.RuneCountInString(s))
	}
	return jsonType(raw)
}

// printValue 是指纹里的一个值：不加引号、不加注释；列表里没有这个字段写 -。
func (r *worksRun) printValue(row map[string]json.RawMessage, k string) string {
	raw, ok := row[k]
	if !ok {
		return "-"
	}
	return r.bareText(raw)
}

func (r *worksRun) bareText(raw json.RawMessage) string {
	raw = bytes.TrimSpace(raw)
	switch jsonType(raw) {
	case "null", "真假":
		return string(raw)
	case "数字":
		return r.red.show(string(raw))
	case "字符串":
		var s string
		_ = json.Unmarshal(raw, &s)
		switch {
		case s == "":
			return "空串"
		case utf8.RuneCountInString(s) <= 40 && worksSafeText.MatchString(s):
			return r.red.show(s)
		}
		return fmt.Sprintf("字符串%d字", utf8.RuneCountInString(s))
	}
	return jsonType(raw)
}

// changeLog 写详情里的 change_log：条数、元素的键，最近几条里像时间的键的原值。
func (r *worksRun) changeLog(w *textWriter, obj map[string]json.RawMessage) {
	raw, ok := obj["change_log"]
	switch {
	case !ok:
		w.line(3, "change_log：没有这个字段")
		return
	case jsonType(raw) != "数组":
		w.line(3, "change_log："+jsonType(raw))
		return
	}
	var list []json.RawMessage
	_ = json.Unmarshal(raw, &list)
	type entry struct {
		n     int
		obj   map[string]json.RawMessage
		at    time.Time
		dated bool
	}
	keys := map[string]bool{}
	var entries []entry
	allDated := true
	for i, e := range list {
		var o map[string]json.RawMessage
		if jsonType(e) != "对象" || json.Unmarshal(e, &o) != nil {
			allDated = false
			entries = append(entries, entry{n: i + 1})
			continue
		}
		en := entry{n: i + 1, obj: o}
		for _, k := range sortedKeys(keysOf(o)) {
			keys[k] = true
			if worksTimeKey.MatchString(k) && !en.dated {
				en.at, en.dated = shipTime(o[k])
			}
		}
		allDated = allDated && en.dated
		entries = append(entries, en)
	}
	head := fmt.Sprintf("change_log：%d 条", len(list))
	if len(keys) > 0 {
		head += "；元素的键：" + strings.Join(sortedKeys(keys), "、")
	}
	if len(entries) == 0 {
		w.line(3, head+"。")
		return
	}
	shown := entries
	if allDated {
		slices.SortStableFunc(shown, func(a, b entry) int { return b.at.Compare(a.at) })
		head += fmt.Sprintf("；最近 %d 条（按里面第一个像时间的键，从新到旧）：", min(len(shown), worksChangeLogs))
	} else {
		head += fmt.Sprintf("；前 %d 条（按给的顺序：有的条目认不出时间，排不了）：", min(len(shown), worksChangeLogs))
	}
	w.line(3, head)
	for _, en := range shown[:min(len(shown), worksChangeLogs)] {
		if en.obj == nil {
			w.line(4, fmt.Sprintf("第 %d 条：不是对象", en.n))
			continue
		}
		var parts []string
		for _, k := range sortedKeys(keysOf(en.obj)) {
			if worksTimeKey.MatchString(k) {
				parts = append(parts, k+" "+r.timeText(en.obj[k]))
			}
		}
		if len(parts) == 0 {
			parts = append(parts, "没有像时间的键")
		}
		w.line(4, fmt.Sprintf("第 %d 条：%s", en.n, strings.Join(parts, "；")))
	}
}

// feedback 取并写一件作品的审核反馈；返回指纹里的反馈条数和最新一条的 op_time。
func (r *worksRun) feedback(ctx context.Context, w *textWriter, it worksItem) (count, latest string) {
	data, err := r.feedbackRaw(ctx, it.platform, it.id)
	if err != nil {
		w.line(2, "审核反馈没拿到："+r.errText(err)+"。")
		return "取不到", "取不到"
	}
	entries, shape, ok := feedbackShape(data)
	if !ok {
		w.line(2, "审核反馈："+shape+"，认不出是哪种写法。")
		return "形状认不出", "-"
	}
	keys := map[string]bool{}
	for _, e := range entries {
		var o map[string]json.RawMessage
		if json.Unmarshal(e, &o) == nil {
			for k := range o {
				keys[k] = true
			}
		}
	}
	head := fmt.Sprintf("审核反馈：%s，%d 条", shape, len(entries))
	if len(keys) > 0 {
		head += "；每条的键：" + strings.Join(sortedKeys(keys), "、")
	}
	w.line(2, head+"。")
	latestN := -1
	var latestAt time.Time
	latest = "-"
	for i, e := range entries {
		var o map[string]json.RawMessage
		if jsonType(e) != "对象" || json.Unmarshal(e, &o) != nil {
			w.line(3, fmt.Sprintf("第 %d 条：不是对象（%s）", i+1, jsonType(e)))
			continue
		}
		var parts []string
		if op, has := o["op_time"]; has {
			parts = append(parts, "op_time "+r.timeText(op))
			if at, ok := shipTime(op); ok && (latestN < 0 || at.After(latestAt)) {
				latestN, latestAt, latest = i+1, at, r.bareText(op)
			} else if !ok && jsonType(op) == "数字" {
				if n, ok := jsonInt(op); ok && n >= 1e9 && n < 1e10 && (latestN < 0 || time.Unix(n, 0).After(latestAt)) {
					latestN, latestAt, latest = i+1, time.Unix(n, 0), r.bareText(op)
				}
			}
		} else {
			parts = append(parts, "没有 op_time")
		}
		if code, has := o["pack_error_code"]; has {
			parts = append(parts, "pack_error_code "+r.scalarText(code))
		}
		for _, k := range []string{"feedback", "rich_feedback", "content"} {
			v, has := o[k]
			switch {
			case !has:
				if k != "content" {
					parts = append(parts, "没有 "+k)
				}
			case jsonType(v) == "字符串":
				parts = append(parts, fmt.Sprintf("%s %d 字", k, valueLen(v)))
			default:
				parts = append(parts, k+" "+jsonType(v))
			}
		}
		w.line(3, fmt.Sprintf("第 %d 条：%s", i+1, strings.Join(parts, "；")))
	}
	switch {
	case latestN > 0 && len(entries) > 1:
		w.line(3, fmt.Sprintf("按 op_time 最新的是第 %d 条。", latestN))
	case latestN < 0 && len(entries) > 0:
		w.line(3, "op_time 都认不出，看不出哪条最新。")
	}
	return strconv.Itoa(len(entries)), latest
}

// feedbackShape 把审核反馈的 data 拆成一条条（同 internal/netease 的 ReviewFeedback 认的几种写法：null、对象、带 feedbacks
// 数组的对象、数组），shape 是写进报告的说法；ok 为假表示认不出。
func feedbackShape(data json.RawMessage) (entries []json.RawMessage, shape string, ok bool) {
	data = bytes.TrimSpace(data)
	switch jsonType(data) {
	case "空", "null":
		return nil, "data 是 null", true
	case "对象":
		var o map[string]json.RawMessage
		_ = json.Unmarshal(data, &o)
		if list, has := o["feedbacks"]; has && jsonType(list) != "null" {
			if jsonType(list) != "数组" || json.Unmarshal(list, &entries) != nil {
				return nil, "data 是对象，feedbacks 是" + jsonType(list), false
			}
			return entries, "data 是带 feedbacks 数组的对象", true
		}
		return []json.RawMessage{data}, "data 是一个对象", true
	case "数组":
		if json.Unmarshal(data, &entries) != nil {
			return nil, "data 是数组但解不开", false
		}
		return entries, "data 是数组", true
	}
	return nil, "data 是" + jsonType(data), false
}

func keysOf(o map[string]json.RawMessage) map[string]bool {
	out := make(map[string]bool, len(o))
	for k := range o {
		out[k] = true
	}
	return out
}

// worksPublicKeys 是详情里取值来自网易公开配置的键（分类、版本、标签……）：不进原文表，免得和照写的 mc_consts 撞上、被误换成 ***。
var worksPublicKeys = map[string]bool{"tag": true, "tags": true, "label_type_list": true, "mc_version": true, "mod_version": true,
	"java_version": true, "price_type": true, "pri_type": true, "sub_type": true, "mod_second_type": true, "charge_type": true,
	"available_scope": true, "status": true, "running_status": true, "maintain": true}

// walkObject、walk 把一份回复里的原文记进复查表（同 redactor.leaves），但时间不算：像时间的字符串、像时间的键下的数字，
// 照原值写进报告，不是秘密；小写的短代号（枚举）、来自公开配置的键（worksPublicKeys）也不算。
func (r *redactor) walkObject(o map[string]json.RawMessage) {
	for k, v := range o {
		r.walk(v, k, 1)
	}
}

func (r *redactor) walk(raw json.RawMessage, key string, depth int) {
	if depth > 8 || worksPublicKeys[key] {
		return
	}
	raw = bytes.TrimSpace(raw)
	switch jsonType(raw) {
	case "字符串":
		var s string
		if json.Unmarshal(raw, &s) != nil || enumCode.MatchString(s) {
			return
		}
		if _, isTime := shipTime(raw); isTime {
			return
		}
		r.secret(s)
	case "数字":
		if !worksTimeKey.MatchString(key) {
			r.secret(string(raw))
		}
	case "对象":
		var o map[string]json.RawMessage
		if json.Unmarshal(raw, &o) == nil {
			for k, v := range o {
				r.walk(v, k, depth+1)
			}
		}
	case "数组":
		var list []json.RawMessage
		if json.Unmarshal(raw, &list) == nil {
			for _, v := range list {
				r.walk(v, key, depth+1)
			}
		}
	}
}
