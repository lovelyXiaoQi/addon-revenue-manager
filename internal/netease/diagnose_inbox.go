package netease

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

// 本文件是 Cookie 模式探测里关于站内消息、作品审核反馈、公告的几项检查（Client.Diagnose 调用）。
// 和别的检查一样：只发 GET、相邻请求隔开、只报结构和取值的分布——消息和公告的标题、正文、编号、具体时间都不报；
// 站内消息只取列表和未读数，从不打开某一封（打开会被网易标成已读）。

const (
	diagMailSpan       = 20 // 第一页要几封（和网页一样）
	diagMailFilterSpan = 10 // 按类别筛时要几封
	// 查审核反馈的作品：最多 3 个，其中最多 2 个是被驳回、下架的（最想知道它们的反馈长什么样），1 个是正常的。
	diagMaxFeedbackItems   = 3
	diagMaxFeedbackTrouble = 2
	// 只看结构的检查：回复最多读这么多，结构最多列这么多个路径、深入这么多层。
	sketchBodyLimit = 4 << 20
	maxSketchPaths  = 60
	maxSketchDepth  = 6

	orderNewestFirst = "从新到旧"
)

// MailboxCheck 是站内消息的检查：未读数、第一页、翻页、翻过头、按类别筛。只取列表，从不打开某一封。
type MailboxCheck struct {
	Unread      CallResult // mailbox/unread/count
	UnreadCount int64

	List CallResult // 第一页：mailbox/?start=0&span=20（本包 ListMail 的写法）
	// NoSlash 是第一页没拿到成功的回复时，换成 MCDevManager 不带尾斜杠的 mailbox 再试的结果（没试时 Tried 为假）。
	NoSlash CallResult
	Path    string // 拿到第一页用的路径：mailbox/ 或 mailbox；都没拿到时为空
	Decode  string // 本包解析第一页的结果：空 = 正常，否则是出错的说明

	Count         int64
	HasCount      bool
	ListUnread    int64 // 第一页回复里的 unread_count
	HasListUnread bool
	Returned      int

	DataFields   []FieldType
	Fields       []FieldType  // 每封消息的字段和类型（这次取到的全部消息，按 _id 去重）
	DataCounts   []ValueCount // data 里名字以 count 结尾的数字字段：各种消息数
	MailCounts   []ValueCount // data.mail_counts：各类别的消息数
	UnreadCounts []ValueCount // data.unread_mail_counts：各类别的未读数
	Types        []ValueCount // mail_type 的取值
	ReadFlags    []ValueCount // have_read 的取值
	TimeShapes   []ValueCount // time 的格式（数字换成 #）
	TimeUnparsed int          // time 有值、本包却解析不了的消息数
	IDShapes     []ValueCount // _id 的样子
	TitleLengths string       // 标题有几个字
	Order        string       // 第一页按 time 排的顺序
	UnreadFirst  string       // 第一页里未读的是不是排在前面
	ReviewTitles []ValueCount // 审核通知的标题里有没有“通过”“未通过”这类字样

	Paging  MailPagingCheck   // start=1&span=2
	End     MailPagingCheck   // start=count：翻过头之后
	Filters []MailFilterCheck // 按类别筛
}

// MailPagingCheck 是换一组 start / span 再取一次列表。
type MailPagingCheck struct {
	Query   string // 如 start=1&span=2
	Skipped string // 没做的原因
	CallResult
	Count        int64
	HasCount     bool
	Returned     int
	SpanHonored  bool // 给的不超过 span 条
	StartHonored bool // 给的第一条是第一页里的第 start+1 条
}

// MailFilterCheck 是按类别（mail_type）筛一次站内消息。2026-12 实测：筛出来的只有这一类，但 count 仍是全部消息的
// 总数（不随筛选变），这一类有多少要看 mail_counts。
type MailFilterCheck struct {
	Type string
	CallResult
	Count       int64
	HasCount    bool
	Returned    int
	Matching    int   // 给的消息里类别就是这一类的
	Expected    int64 // 第一页回复的 mail_counts 里这一类的数
	HasExpected bool
	All         int64 // 第一页回复的 count（全部消息的总数）
	HasAll      bool
}

// FeedbackCheck 是一个作品的审核反馈（items/categories/{段}/{作品ID}/feedback）的检查。
type FeedbackCheck struct {
	Item    string // 作品 ID（只留前后 4 位）
	Segment string
	Status  string // 这个作品在作品列表里的 status（带引号）
	CallResult
	DataKind       string       // data 的类型：对象、数组、null、（缺失）
	FromList       bool         // data 是带 feedbacks 数组的对象
	Entries        int          // 原始的条数
	NonEmpty       int          // 本包认为有内容的条数
	Fields         []FieldType  // 各条的字段和类型
	BodyLengths    string       // 意见原文（rich_feedback、feedback、content 里第一个不为空的）有几个字
	WithHTML       int          // 原文里带 HTML 标签的条数
	OpTimeShapes   []ValueCount // op_time 的格式
	PackErrorCodes []ValueCount // pack_error_code 的取值
	Decode         string       // 本包解析的结果：空 = 正常
}

// NewsCheck 是开发者平台首页新闻（square/news/）的检查。
type NewsCheck struct {
	CallResult
	Decode       string
	Count        int64
	HasCount     bool
	Returned     int
	DataFields   []FieldType
	Fields       []FieldType
	LinkHosts    []ValueCount // 文章地址的主机名
	TitleLengths string
	Paging       MailPagingCheck // start=1&span=2 起不起作用（抓包里没见过翻页参数）
}

// SketchCheck 是只看结构的检查：这些回复没有参考实现解析过，只报 HTTP 状态、类型、大小和 JSON 的结构
// （字段路径、类型、个数），不含任何值。
type SketchCheck struct {
	Host, Path string
	CallResult
	ContentType string
	Bytes       int
	Shape       string      // JSON 对象、JSON 数组、JSONP、HTML……
	Sketch      []FieldType // JSON 的结构：路径（类型×个数）
	Omitted     int         // 太多、没列出的路径数
}

// failedForReal 报告一次调用是不是真的失败了（不是没做、不是取消、不是请求数到了上限）。
func failedForReal(r CallResult) bool {
	if !r.Tried || r.OK {
		return false
	}
	switch r.Problem {
	case errProbeBudget.Error(), errCheckBudget.Error(), "已取消":
		return false
	}
	return true
}

// named 放行显示出来的名字（字段名、类别名），原样返回。
func (d *diagnosis) named(list []ValueCount) []ValueCount {
	for _, v := range list {
		d.allowed(v.Value)
	}
	return list
}

// ───────────────────────── 站内消息 ─────────────────────────

// mailSurvey 汇总探测途中看到的站内消息（按 _id 去重；原文只在包内）。
type mailSurvey struct {
	seen                     map[string]bool
	objs                     []map[string]json.RawMessage
	types, reads, times, ids counter
	badTimes                 int
	titleLens                []int
	review                   counter
}

func (sv *mailSurvey) add(o map[string]json.RawMessage) {
	key := rawIdentity(o) // 没有编号的消息用整条原文认
	if id := strings.TrimSpace(flexOf(o["_id"]).str()); id != "" {
		key = "id:" + id
	}
	if sv.seen[key] {
		return
	}
	sv.seen[key] = true
	sv.objs = append(sv.objs, o)
	sv.types.add(enumValue(presentRaw(o, "mail_type")))
	sv.reads.add(enumValue(presentRaw(o, "have_read")))
	raw, has := presentRaw(o, "time")
	sv.times.add(timeShape(raw, has))
	if text := strings.TrimSpace(flexOf(raw).str()); text != "" {
		if _, ok := parseLooseTime(text); !ok {
			sv.badTimes++
		}
	}
	sv.ids.add(mailIDShape(presentRaw(o, "_id")))
	title := flexOf(o["title"]).str()
	sv.titleLens = append(sv.titleLens, utf8.RuneCountInString(title))
	if flexOf(o["mail_type"]).str() == MailTypeReviewNotice {
		sv.review.add(reviewTitleKind(title))
	}
}

// mailSecrets 记下一封消息里的原文：编号、标题、时间……（类别等枚举取值另外放行）。
func (d *diagnosis) mailSecrets(o map[string]json.RawMessage) {
	for _, v := range o {
		d.secrets.addLeaves(v, false)
	}
	d.secrets.addField(o, "_id")
}

// mailReply 是一次站内消息列表请求看到的东西（含原文，只在包内用）。
type mailReply struct {
	data  map[string]json.RawMessage // 成功的回复里的 data；没拿到成功的回复时为 nil
	mails []map[string]json.RawMessage
}

// fetchMail 取一次站内消息列表，结果写进 res。get 是具体怎么取（本包的 ListMail，或者换一种写法）。
func (r *cookieRun) fetchMail(res *CallResult, get func(ctx context.Context) error) mailReply {
	var rep mailReply
	if r.stopped(res) {
		return rep
	}
	exs, err := r.call("", get)
	last := lastOf(exs)
	*res = r.result(err, last)
	r.noteHalt(err, false)
	if data, ok := envelopeData(last); ok {
		rep.data = data
		rep.mails, _, _ = objectsIn(data["mail"])
		for _, o := range rep.mails {
			r.mailSecrets(o)
		}
	}
	return rep
}

// mailVariant 用别的路径、参数取一次站内消息列表（照样用本包的解析）。
func (r *cookieRun) mailVariant(path, query string) func(ctx context.Context) error {
	return func(ctx context.Context) error {
		data, err := r.c.apiGetLimit(ctx, r.s, path, query, smallBodyLimit)
		if err != nil {
			return err
		}
		_, err = decodeMailPage(data)
		return err
	}
}

func (r *cookieRun) checkMailbox() {
	mb := &r.cd.Mailbox
	sv := &mailSurvey{seen: map[string]bool{}}
	defer r.finishMailSurvey(mb, sv) // 中途停了也把已经看到的汇总进报告

	if !r.stopped(&mb.Unread) {
		exs, err := r.call("", func(ctx context.Context) error {
			n, err := r.c.MailUnreadCount(ctx, r.s)
			mb.UnreadCount = n
			return err
		})
		mb.Unread = r.result(err, lastOf(exs))
		r.noteHalt(err, false)
	}

	firstQuery := fmt.Sprintf("start=0&span=%d", diagMailSpan)
	first := r.fetchMail(&mb.List, func(ctx context.Context) error {
		_, err := r.c.ListMail(ctx, r.s, MailQuery{Span: diagMailSpan})
		return err
	})
	path, used := mailboxPath, mb.List
	if first.data == nil && mb.List.Tried && mb.List.HTTPStatus != 0 && !mb.List.NotLoggedIn {
		// 带尾斜杠的写法（mcdev_income）没拿到成功的回复：换成 MCDevManager 不带尾斜杠的写法再试一次。
		first = r.fetchMail(&mb.NoSlash, r.mailVariant("mailbox", firstQuery))
		path, used = "mailbox", mb.NoSlash
	}
	if first.data == nil {
		return
	}
	mb.Path = path
	if !used.OK {
		mb.Decode = used.Problem // 回复是成功的，是本包解析不了
	}
	d := first.data
	mb.Count, mb.HasCount = countOf(d)
	if raw, ok := d["unread_count"]; ok {
		mb.ListUnread, mb.HasListUnread = flexOf(raw).integer()
	}
	mb.Returned = len(first.mails)
	mb.DataFields = r.fields([]map[string]json.RawMessage{d})
	mb.DataCounts = r.named(countFields(d))
	mb.MailCounts = r.named(mapCounts(d["mail_counts"]))
	mb.UnreadCounts = r.named(mapCounts(d["unread_mail_counts"]))

	var ids []string
	var times []time.Time
	var reads []bool
	unparsed := 0
	for _, o := range first.mails {
		sv.add(o)
		ids = append(ids, strings.TrimSpace(flexOf(o["_id"]).str()))
		if t, ok := parseLooseTime(flexOf(o["time"]).str()); ok {
			times = append(times, t)
		} else {
			unparsed++
		}
		if raw, has := o["have_read"]; has {
			if read, ok := flexOf(raw).boolean(); ok {
				reads = append(reads, read)
			}
		}
	}
	mb.Order = timeOrder(times, unparsed)
	mb.UnreadFirst = unreadFirst(reads)

	// 翻页：start=1&span=2 给的第一封应该是第一页的第二封。
	pg := &mb.Paging
	pg.Query = "start=1&span=2"
	if len(ids) < 2 || ids[1] == "" {
		pg.Skipped = "第一页不到 2 封，测不出翻页参数"
	} else {
		rep := r.fetchMail(&pg.CallResult, r.mailVariant(path, pg.Query))
		if rep.data != nil {
			pg.Count, pg.HasCount = countOf(rep.data)
			pg.Returned = len(rep.mails)
			pg.SpanHonored = pg.Returned > 0 && pg.Returned <= 2
			pg.StartHonored = pg.Returned > 0 && strings.TrimSpace(flexOf(rep.mails[0]["_id"]).str()) == ids[1]
			for _, o := range rep.mails {
				sv.add(o)
			}
		}
	}

	// 翻过头：start=count 应该给空列表。
	end := &mb.End
	switch {
	case !mb.HasCount:
		end.Skipped = "第一页的回复里没有 count，不知道到头在哪"
	case mb.Count == 0:
		end.Skipped = "一封消息都没有，测不出"
	default:
		end.Query = fmt.Sprintf("start=%d&span=2", mb.Count)
		rep := r.fetchMail(&end.CallResult, r.mailVariant(path, end.Query))
		if rep.data != nil {
			end.Count, end.HasCount = countOf(rep.data)
			end.Returned = len(rep.mails)
			for _, o := range rep.mails {
				sv.add(o)
			}
		}
	}

	// 按类别筛：审核通知（作品审核结果）和系统通知（mcdev_income 叫它“公告”）。
	if mb.HasCount && mb.Count == 0 {
		return
	}
	expected := map[string]int64{}
	if o, ok := objectOf(d["mail_counts"]); ok {
		for k, v := range o {
			if n, ok := flexOf(v).integer(); ok {
				expected[k] = n
			}
		}
	}
	for _, t := range []string{MailTypeReviewNotice, MailTypeSystemNotice} {
		fc := MailFilterCheck{Type: t, All: mb.Count, HasAll: mb.HasCount}
		fc.Expected, fc.HasExpected = expected[t]
		rep := r.fetchMail(&fc.CallResult, r.mailVariant(path, fmt.Sprintf("start=0&span=%d&mail_type=%s", diagMailFilterSpan, t)))
		if rep.data != nil {
			fc.Count, fc.HasCount = countOf(rep.data)
			fc.Returned = len(rep.mails)
			for _, o := range rep.mails {
				if flexOf(o["mail_type"]).str() == t {
					fc.Matching++
				}
				sv.add(o)
			}
		}
		mb.Filters = append(mb.Filters, fc)
	}
}

func (r *cookieRun) finishMailSurvey(mb *MailboxCheck, sv *mailSurvey) {
	mb.Fields = r.fields(sv.objs)
	mb.Types = r.enums(&sv.types)
	mb.ReadFlags = r.enums(&sv.reads)
	mb.TimeShapes = r.enums(&sv.times)
	mb.TimeUnparsed = sv.badTimes
	mb.IDShapes = r.enums(&sv.ids)
	mb.TitleLengths = lengthRange(sv.titleLens)
	mb.ReviewTitles = r.enums(&sv.review)
}

// countFields 取 data 里名字以 count 结尾的数量字段（count、unread_count、notice_count……），按名字排好。
func countFields(data map[string]json.RawMessage) []ValueCount {
	var out []ValueCount
	for k, v := range data {
		if !strings.HasSuffix(k, "count") {
			continue
		}
		if n, ok := smallCount(v); ok {
			out = append(out, ValueCount{safeFieldName(k), n})
		}
	}
	slices.SortFunc(out, func(a, b ValueCount) int { return strings.Compare(a.Value, b.Value) })
	return out
}

// mapCounts 取一个“类别 → 数量”的对象（如 mail_counts），按键排好；不是对象、值不是数量的跳过。
func mapCounts(raw json.RawMessage) []ValueCount {
	o, ok := objectOf(raw)
	if !ok {
		return nil
	}
	var out []ValueCount
	for k, v := range o {
		if n, ok := smallCount(v); ok {
			out = append(out, ValueCount{safeFieldName(k), n})
		}
	}
	slices.SortFunc(out, func(a, b ValueCount) int { return strings.Compare(a.Value, b.Value) })
	return out
}

// countSum 把各类别的数加起来；一项都没有时 ok 为假。
func countSum(list []ValueCount) (int64, bool) {
	var sum int64
	for _, v := range list {
		sum += int64(v.Count)
	}
	return sum, len(list) > 0
}

// smallCount 取一个数量：非负整数，不超过一千万（再大的多半不是数量，比如编号，不报）。
func smallCount(raw json.RawMessage) (int, bool) {
	n, ok := flexOf(raw).integer()
	if !ok || n < 0 || n > 10_000_000 {
		return 0, false
	}
	return int(n), true
}

// mailIDShape 说一个消息编号长什么样（不报编号本身）。
func mailIDShape(raw json.RawMessage, present bool) string {
	if !present {
		return "（缺失）"
	}
	f := flexOf(raw)
	switch f.kind {
	case flexNull:
		return "null"
	case flexNumber:
		return "数字"
	case flexString:
	default:
		return "（" + jsonKind(raw) + "）"
	}
	s := strings.TrimSpace(f.text)
	switch {
	case s == "":
		return `""`
	case len(s) == 24 && isHex(s):
		return "24 位十六进制（像 MongoDB 的 ObjectId）"
	case isDigits(s):
		return fmt.Sprintf("%d 位数字", len(s))
	case validMailID(s):
		return fmt.Sprintf("%d 个字符（字母、数字、_、-）", len(s))
	}
	return "含别的字符（本包不认，会报错）"
}

func isHex(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !('0' <= c && c <= '9' || 'a' <= c && c <= 'f' || 'A' <= c && c <= 'F') {
			return false
		}
	}
	return s != ""
}

// reviewTitleKind 看审核通知的标题里有没有表示结果的字样（报告只说属于哪一类，不报标题）。
func reviewTitleKind(title string) string {
	switch {
	case containsAny(title, "未通过", "不通过", "驳回", "拒绝"):
		return "含“未通过／不通过／驳回／拒绝”"
	case strings.Contains(title, "通过"):
		return "含“通过”（没有上一类字样）"
	case strings.Contains(title, "下架"):
		return "含“下架”"
	case strings.Contains(title, "上架"):
		return "含“上架”"
	}
	return "这几种字样都不含"
}

func containsAny(s string, subs ...string) bool {
	for _, sub := range subs {
		if strings.Contains(s, sub) {
			return true
		}
	}
	return false
}

// timeOrder 说一串时间（按列表里的先后）是怎么排的。
func timeOrder(times []time.Time, unparsed int) string {
	note := ""
	if unparsed > 0 {
		note = fmt.Sprintf("（另有 %d 封的时间没有或解析不了）", unparsed)
	}
	if len(times) < 2 {
		return "看不出（能解析的时间不到 2 个）" + note
	}
	desc, asc := true, true
	for i := 1; i < len(times); i++ {
		if times[i].After(times[i-1]) {
			desc = false
		}
		if times[i].Before(times[i-1]) {
			asc = false
		}
	}
	switch {
	case desc && asc:
		return "看不出（时间都一样）" + note
	case desc:
		return orderNewestFirst + note
	case asc:
		return "从旧到新" + note
	}
	return "乱序（既不是从新到旧，也不是从旧到新）" + note
}

// unreadFirst 说一页里未读的是不是都排在已读的前面。
func unreadFirst(reads []bool) string {
	hasRead, hasUnread := slices.Contains(reads, true), slices.Contains(reads, false)
	if !hasRead || !hasUnread {
		return "看不出未读的是不是排在前面（这一页全是已读或全是未读）"
	}
	seenRead := false
	for _, read := range reads {
		if read {
			seenRead = true
		} else if seenRead {
			return "未读和已读混着排"
		}
	}
	return "未读的都排在已读前面"
}

// lengthRange 把一组字数写成“最少～最多 个字”。
func lengthRange(lens []int) string {
	if len(lens) == 0 {
		return ""
	}
	lo, hi := slices.Min(lens), slices.Max(lens)
	if lo == hi {
		return fmt.Sprintf("都是 %d 个字", lo)
	}
	return fmt.Sprintf("%d～%d 个字", lo, hi)
}

// ───────────────────────── 审核反馈 ─────────────────────────

type feedbackCandidate struct {
	id       string
	platform Platform
	status   string
}

// pickFeedbackItems 挑要查审核反馈的作品：先挑被驳回、下架的（最多 2 个），再挑一个审核通过或已上架的；手机版在前。
func pickFeedbackItems(pe, pc *itemList) []feedbackCandidate {
	var out []feedbackCandidate
	seen := map[string]bool{}
	pick := func(limit int, statuses ...string) {
		n := 0
		for _, st := range statuses {
			for _, l := range []*itemList{pe, pc} {
				if l == nil {
					continue
				}
				for _, it := range l.items {
					if n >= limit {
						return
					}
					if it.status == st && !seen[it.id] && validItemID(it.id) {
						seen[it.id] = true
						out = append(out, feedbackCandidate{id: it.id, platform: l.platform, status: it.status})
						n++
					}
				}
			}
		}
	}
	pick(diagMaxFeedbackTrouble, ItemStatusReject, ItemStatusSystemOffline, ItemStatusOffline)
	pick(diagMaxFeedbackItems-diagMaxFeedbackTrouble, ItemStatusAccept, ItemStatusOnline)
	return out
}

// envelopeRaw 取一次成功回复（HTTP 2xx、status=ok）里 data 的原文（可以不是对象）；present 报告回复里有没有 data。
func envelopeRaw(ex *exchange) (raw json.RawMessage, present, ok bool) {
	if ex == nil || ex.Status < 200 || ex.Status > 299 {
		return nil, false, false
	}
	o, isObj := objectOf(ex.Body)
	if !isObj || flexOf(o["status"]).str() != "ok" {
		return nil, false, false
	}
	raw, present = o["data"]
	return raw, present, true
}

func (r *cookieRun) checkFeedback(pe, pc *itemList) {
	cands := pickFeedbackItems(pe, pc)
	if len(cands) == 0 {
		r.cd.FeedbackNote = "作品列表没拿到，或者没有被驳回、下架、审核通过、已上架的作品，没查审核反馈"
		return
	}
	for _, cand := range cands {
		fc := FeedbackCheck{Item: maskItemID(cand.id), Status: r.allowed(enumString(cand.status))}
		fc.Segment, _ = cand.platform.segment()
		r.secrets.add(cand.id)
		if r.stopped(&fc.CallResult) {
			r.cd.Feedback = append(r.cd.Feedback, fc)
			continue
		}
		var notes []ReviewNote
		exs, err := r.call("", func(ctx context.Context) error {
			var err error
			notes, err = r.c.ReviewFeedback(ctx, r.s, cand.platform, cand.id)
			return err
		})
		last := lastOf(exs)
		fc.CallResult = r.result(err, last)
		r.noteHalt(err, false)
		if raw, present, ok := envelopeRaw(last); ok {
			if err != nil {
				fc.Decode = fc.Problem // 回复是成功的，是本包解析不了
			}
			fc.NonEmpty = len(notes)
			r.surveyFeedback(&fc, raw, present)
		}
		r.cd.Feedback = append(r.cd.Feedback, fc)
	}
}

// surveyFeedback 统计审核反馈的结构：几条、什么字段、意见有多长、带不带 HTML（意见原文不报）。
func (r *cookieRun) surveyFeedback(fc *FeedbackCheck, raw json.RawMessage, present bool) {
	fc.DataKind = "（缺失）"
	if present {
		fc.DataKind = jsonKind(raw)
	}
	entries, fromList, ok := feedbackEntries(raw)
	fc.FromList = fromList
	if !ok {
		return
	}
	fc.Entries = len(entries)
	var objs []map[string]json.RawMessage
	var lens []int
	var opTimes, codes counter
	for _, e := range entries {
		o, isObj := objectOf(e)
		if !isObj {
			continue
		}
		objs = append(objs, o)
		for _, v := range o {
			r.secrets.addLeaves(v, false)
		}
		body := ""
		for _, k := range []string{"rich_feedback", "feedback", "content"} {
			if s := flexOf(o[k]).str(); strings.TrimSpace(s) != "" {
				body = s
				break
			}
		}
		lens = append(lens, utf8.RuneCountInString(body))
		if strings.Contains(body, "<") && strings.Contains(body, ">") {
			fc.WithHTML++
		}
		if v, has := o["op_time"]; has {
			opTimes.add(timeShape(v, true))
		}
		if v, has := o["pack_error_code"]; has {
			codes.add(enumValue(v, true))
		}
	}
	fc.Fields = r.fields(objs)
	fc.BodyLengths = lengthRange(lens)
	fc.OpTimeShapes = r.enums(&opTimes)
	fc.PackErrorCodes = r.enums(&codes)
}

// ───────────────────────── 公告 ─────────────────────────

// newsSecrets 记下一条新闻里的原文：标题、摘要、文章地址。
func (d *diagnosis) newsSecrets(o map[string]json.RawMessage) {
	for _, v := range o {
		d.secrets.addLeaves(v, false)
	}
}

// newsKey 是一条新闻去重用的键（和 NewsItem.Key 一样）。
func newsKey(o map[string]json.RawMessage) string {
	return NewsItem{Title: strings.TrimSpace(flexOf(o["title"]).str()), Link: strings.TrimSpace(flexOf(o["link"]).str())}.Key()
}

// linkHost 取文章地址的主机名（不报路径）。
func linkHost(link string) string {
	if link == "" {
		return "（没有地址）"
	}
	u, err := url.Parse(link)
	if err != nil || u.Hostname() == "" {
		return "（不是网址）"
	}
	return safeHost(strings.ToLower(u.Hostname()))
}

func (r *cookieRun) checkNews() {
	nc := &r.cd.News
	if r.stopped(&nc.CallResult) {
		return
	}
	exs, err := r.call("", func(ctx context.Context) error {
		_, err := r.c.DeveloperNews(ctx, r.s)
		return err
	})
	last := lastOf(exs)
	nc.CallResult = r.result(err, last)
	r.noteHalt(err, false)
	data, ok := envelopeData(last)
	if !ok {
		return
	}
	if err != nil {
		nc.Decode = nc.Problem // 回复是成功的，是本包解析不了
	}
	nc.DataFields = r.fields([]map[string]json.RawMessage{data})
	nc.Count, nc.HasCount = countOf(data)
	objs, _, _ := objectsIn(data["data"])
	nc.Returned = len(objs)
	var hosts counter
	var lens []int
	var keys []string
	for _, o := range objs {
		r.newsSecrets(o)
		hosts.add(linkHost(strings.TrimSpace(flexOf(o["link"]).str())))
		lens = append(lens, utf8.RuneCountInString(strings.TrimSpace(flexOf(o["title"]).str())))
		keys = append(keys, newsKey(o))
	}
	nc.Fields = r.fields(objs)
	nc.LinkHosts = r.enums(&hosts)
	nc.TitleLengths = lengthRange(lens)

	// 翻页：抓包里没带参数；试试作品列表那样的 start / span 起不起作用。
	pg := &nc.Paging
	pg.Query = "start=1&span=2"
	if len(keys) < 2 {
		pg.Skipped = "第一次给的不到 2 条，测不出翻页参数"
		return
	}
	if r.stopped(&pg.CallResult) {
		return
	}
	var pdata json.RawMessage
	exs, err = r.call("", func(ctx context.Context) error {
		var err error
		pdata, err = r.c.apiGetLimit(ctx, r.s, "square/news/", pg.Query, smallBodyLimit)
		return err
	})
	pg.CallResult = r.result(err, lastOf(exs))
	r.noteHalt(err, false)
	if err != nil {
		return
	}
	d, _ := objectOf(pdata)
	pg.Count, pg.HasCount = countOf(d)
	page, _, _ := objectsIn(d["data"])
	pg.Returned = len(page)
	for _, o := range page {
		r.newsSecrets(o)
	}
	pg.SpanHonored = pg.Returned > 0 && pg.Returned <= 2
	pg.StartHonored = pg.Returned > 0 && newsKey(page[0]) == keys[1]
}

func (r *cookieRun) checkSquareContent() {
	sc := &r.cd.SquareContent
	sc.Host, sc.Path = apiHost, "/square/content/"
	if r.stopped(&sc.CallResult) {
		return
	}
	exs, err := r.call("", func(ctx context.Context) error {
		_, err := r.c.apiGetLimit(ctx, r.s, "square/content/", "", sketchBodyLimit)
		return err
	})
	last := lastOf(exs)
	sc.CallResult = r.result(err, last)
	r.noteHalt(err, false)
	r.sketch(sc, last)
}

// sketch 把一次回复的样子写进 sc：Content-Type、大小、是什么；是 JSON（或 JSONP）的话再列出结构。
// 回复里的字符串都记为敏感值（报告本来就只有字段名、类型和个数）。
func (r *cookieRun) sketch(sc *SketchCheck, ex *exchange) {
	if ex == nil || ex.Status == 0 {
		return
	}
	sc.ContentType = r.allowed(mediaType(ex.Header.Get("Content-Type")))
	sc.Bytes = len(ex.Body)
	body, shape := jsonBody(ex.Body)
	sc.Shape = shape
	if body == nil {
		return
	}
	r.secrets.addLeaves(body, false)
	sc.Sketch, sc.Omitted = sketchJSON(body)
	for _, f := range sc.Sketch {
		r.allowed(f.Name)
		for _, part := range strings.Split(f.Name, ".") {
			r.allowed(strings.TrimRight(part, "[]"))
		}
	}
}

// mediaType 取 Content-Type 里的类型（去掉 charset 之类的参数）；不像类型的不报。
func mediaType(header string) string {
	t, _, _ := strings.Cut(header, ";")
	t = strings.ToLower(strings.TrimSpace(t))
	if len(t) > 64 {
		return "（异常）"
	}
	for i := 0; i < len(t); i++ {
		c := t[i]
		if !('a' <= c && c <= 'z' || '0' <= c && c <= '9' || strings.IndexByte("/.+-", c) >= 0) {
			return "（异常）"
		}
	}
	return t
}

// jsonBody 看回复是什么；是 JSON 对象、数组，或者 JSONP 包着的 JSON 时，同时返回那段 JSON。
func jsonBody(body []byte) (json.RawMessage, string) {
	b := bytes.TrimSpace(bytes.TrimPrefix(body, []byte("\xef\xbb\xbf")))
	switch {
	case len(b) == 0:
		return nil, "空的"
	case b[0] == '{' && json.Valid(b):
		return b, "JSON 对象"
	case b[0] == '[' && json.Valid(b):
		return b, "JSON 数组"
	case b[0] == '{' || b[0] == '[':
		return nil, "看着像 JSON，但解析不了（可能不完整）"
	case b[0] == '<':
		return nil, "HTML 或 XML"
	}
	if inner, ok := unwrapJSONP(b); ok {
		return inner, "JSONP（一个函数调用包着 JSON）"
	}
	if json.Valid(b) {
		return nil, "JSON 的单个值（不是对象也不是数组）"
	}
	return nil, "别的文字（不是 JSON）"
}

// unwrapJSONP 认出 name(...) 或 name(...); 这样的 JSONP，返回括号里的 JSON。
func unwrapJSONP(b []byte) (json.RawMessage, bool) {
	open := bytes.IndexByte(b, '(')
	if open <= 0 || open > 128 {
		return nil, false
	}
	name := bytes.TrimSpace(b[:open])
	if len(name) == 0 {
		return nil, false
	}
	for i, c := range name {
		ok := c == '_' || c == '$' || c == '.' || 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || i > 0 && '0' <= c && c <= '9'
		if !ok {
			return nil, false
		}
	}
	rest := bytes.TrimSpace(bytes.TrimSuffix(bytes.TrimSpace(b[open+1:]), []byte(";")))
	if !bytes.HasSuffix(rest, []byte(")")) {
		return nil, false
	}
	inner := bytes.TrimSpace(rest[:len(rest)-1])
	if !json.Valid(inner) {
		return nil, false
	}
	return inner, true
}

// sketchJSON 列出一段 JSON 的结构：每个路径（对象的字段用“.”连起来，数组的元素记作“[]”）出现了几次、各是什么类型，
// 同一个数组里的元素合在一起算。最多深入 maxSketchDepth 层、列 maxSketchPaths 个路径，omitted 是没列出的路径数。
// 只有字段名（看着不像字段名的换掉）、类型和个数，不含任何值。
func sketchJSON(raw json.RawMessage) (out []FieldType, omitted int) {
	kinds := map[string]*counter{}
	var order []string
	var walk func(path string, raw json.RawMessage, depth int)
	walk = func(path string, raw json.RawMessage, depth int) {
		if path != "" {
			c := kinds[path]
			if c == nil {
				c = &counter{}
				kinds[path] = c
				order = append(order, path)
			}
			c.add(jsonKind(raw))
		}
		if depth >= maxSketchDepth {
			return
		}
		switch jsonKind(raw) {
		case kindObject:
			o, _ := objectOf(raw)
			keys := make([]string, 0, len(o))
			for k := range o {
				keys = append(keys, k)
			}
			slices.Sort(keys)
			for _, k := range keys {
				name := safeFieldName(k)
				if path != "" {
					name = path + "." + name
				}
				walk(name, o[k], depth+1)
			}
		case kindArray:
			var list []json.RawMessage
			if json.Unmarshal(raw, &list) == nil {
				for _, v := range list {
					walk(path+"[]", v, depth+1)
				}
			}
		}
	}
	walk("", raw, 0)
	if len(order) > maxSketchPaths {
		omitted = len(order) - maxSketchPaths
		order = order[:maxSketchPaths]
	}
	for _, p := range order {
		out = append(out, FieldType{Name: p, Kinds: kinds[p].list()})
	}
	return out, omitted
}

// ───────────────────────── 与现有假设不符的地方 ─────────────────────────

// inboxMismatches 是站内消息、审核反馈、新闻这几项里与本包假设不符的地方。
func (r *cookieRun) inboxMismatches() {
	mb := r.cd.Mailbox
	switch {
	case mb.Path == "mailbox":
		r.mismatch("站内消息列表带尾斜杠（mailbox/）不行（" + mb.List.Problem + "），不带尾斜杠（mailbox，MCDevManager 的写法）可以：本包的 ListMail 用的是带尾斜杠的，要改")
	case mb.Path == "" && failedForReal(mb.List):
		text := "站内消息列表（mailbox/）没取到：" + mb.List.Problem
		if mb.NoSlash.Tried {
			text += "；不带尾斜杠（mailbox）也试了：" + mb.NoSlash.Problem
		}
		r.mismatch(text + "。本包的 ListMail 现在用不了")
	}
	if mb.Decode != "" {
		r.mismatch("站内消息列表回复成功，但本包解析不了：" + mb.Decode)
	}
	if u := mb.Unread; failedForReal(u) {
		if u.Status == `"ok"` {
			r.mismatch("未读消息数（mailbox/unread/count）回复成功，但本包解析不了：" + u.Problem)
		} else {
			r.mismatch("未读消息数（mailbox/unread/count）没取到：" + u.Problem)
		}
	}
	for _, v := range mb.Types {
		if raw, ok := unquote(v.Value); ok && raw != "" && MailTypeLabel(raw) == "" {
			r.mismatch(fmt.Sprintf("站内消息里出现了参考实现里没有的 mail_type 取值 %s（%d 封）：平台只能原样显示它的类别", v.Value, v.Count))
		}
	}
	if mb.TimeUnparsed > 0 {
		r.mismatch(fmt.Sprintf("有 %d 封站内消息的 time 本包解析不了（格式见“站内消息”一节）：这些消息排不了先后", mb.TimeUnparsed))
	}
	if mb.Order != "" && !strings.HasPrefix(mb.Order, orderNewestFirst) && !strings.HasPrefix(mb.Order, "看不出") {
		r.mismatch("站内消息第一页不是按时间从新到旧排的（" + mb.Order + "）：平台找新消息时不能只看第一页")
	}
	if pg := mb.Paging; pg.OK && !pg.StartHonored {
		r.mismatch("站内消息列表的 start 不起作用（start=1&span=2 给的第一封不是第一页的第二封）：平台翻页拿不到后面的消息")
	}
	if pg := mb.Paging; pg.OK && !pg.SpanHonored {
		r.mismatch(fmt.Sprintf("站内消息列表的 span 不起作用（要 2 封给了 %d 封）", pg.Returned))
	}
	if end := mb.End; end.OK && end.Returned > 0 {
		r.mismatch(fmt.Sprintf("站内消息列表翻过头（%s）还给了 %d 封：平台不能靠空页判断翻到头了，要靠 count", end.Query, end.Returned))
	}
	for _, fc := range mb.Filters {
		if !fc.OK {
			continue
		}
		if fc.Matching < fc.Returned {
			r.mismatch(fmt.Sprintf("按 mail_type=%s 筛选不起作用：给的 %d 封里只有 %d 封是这一类", fc.Type, fc.Returned, fc.Matching))
		}
		// 筛选时 count 不随筛选变（仍是全部消息的总数）是 2026-12 实测的样子，本包照此写了 ListMail 的说明；变了就说一声。
		if fc.HasCount && fc.HasAll && fc.Count != fc.All {
			r.mismatch(fmt.Sprintf("按 mail_type=%s 筛选时 count=%d，不再是全部消息的总数 %d（以前实测筛选时 count 不变）：ListMail 关于 Total 的说明要改", fc.Type, fc.Count, fc.All))
		}
	}
	if sum, ok := countSum(mb.MailCounts); ok && mb.HasCount && sum != mb.Count {
		r.mismatch(fmt.Sprintf("站内消息的 mail_counts 各项加起来是 %d，和 count=%d 对不上（以前实测两者相等，mail_counts 是各类别的消息数）", sum, mb.Count))
	}

	for _, fc := range r.cd.Feedback {
		name := "作品 " + fc.Item + "（" + fc.Status + "，" + fc.Segment + " 段）的审核反馈"
		switch {
		case fc.Decode != "":
			r.mismatch(name + "回复成功，但本包解析不了：" + fc.Decode)
		case failedForReal(fc.CallResult):
			r.mismatch(name + "没取到：" + fc.Problem)
		case fc.Entries > 0 && fieldKinds(fc.Fields, "rich_feedback") == nil && fieldKinds(fc.Fields, "feedback") == nil &&
			fieldKinds(fc.Fields, "content") == nil:
			r.mismatch(name + "里没有 rich_feedback、feedback、content 中的任何一个字段：本包取不到意见原文")
		case fc.OK && fc.Status == `"`+ItemStatusReject+`"` && fc.NonEmpty == 0:
			r.mismatch(name + "是空的：被驳回的作品，这个接口却没给驳回原因")
		}
	}

	if nc := r.cd.News; nc.Decode != "" {
		r.mismatch("开发者新闻（square/news/）回复成功，但本包解析不了：" + nc.Decode)
	} else if failedForReal(nc.CallResult) {
		r.mismatch("开发者新闻（square/news/）没取到：" + nc.Problem + "。这个地址只在 mcdev_income 的一次抓包里见过，本包的 DeveloperNews 现在用不了")
	}
}

// unquote 取出 enumValue 写成 "..." 的字符串取值；不是这种写法的 ok 为假。
func unquote(v string) (string, bool) {
	if len(v) < 2 || v[0] != '"' || v[len(v)-1] != '"' {
		return "", false
	}
	return v[1 : len(v)-1], true
}
