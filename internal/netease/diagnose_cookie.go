package netease

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"arris/internal/bjtime"
)

// DiagnoseOptions 是 Cookie 模式探测（Client.Diagnose）的参数。
type DiagnoseOptions struct {
	// ItemIDs 是要查订单的作品（最多 3 个）；空则从作品列表里挑，最多找两个有订单的。
	ItemIDs []string
	// Days 是查最近几天的订单；0 表示 30 天，最多 366 天。
	Days int
	// MaxRequests 是这次最多发多少个请求；0 表示 60，最多 200。相邻请求之间固定至少隔 1 秒。
	MaxRequests int
	// Progress（可为 nil）在每个请求发出前被调用：n 从 1 数起，what 是脱敏后的说明。
	Progress func(n int, what string)
	// Input 说明会话从哪来（如“粘贴的 Cookie”），原样写进报告；不要放敏感内容。
	Input string
	// InputAge 是输入的会话文件保存了多久（0 表示不知道），用来估计会话能活多久。
	InputAge time.Duration
}

// CookieDiagnosis 是 Cookie 模式的结论。
type CookieDiagnosis struct {
	Input    string
	InputAge time.Duration
	Cookies  []string // 输入会话里的 Cookie：“名字（域）”
	LoggedIn bool     // 账号信息接口认这份会话
	Stopped  string   // 提前结束的原因；空表示该做的检查都做了

	Account      AccountCheck
	Rotation     RotationCheck
	PE, PC       ListCheck        // 本包 ListItems 的写法（span=114514）
	ThirdPartyPE ListVariantCheck // 加 is_third_party=false
	ThirdPartyPC ListVariantCheck
	Java         ListVariantCheck // 电脑版换成 java 段
	Paging       ItemPagingCheck  // start / span 是否起作用
	Overlap      OverlapCheck     // 两个平台的 item_id 是否重合
	OrderDays    int
	Orders       []OrderCheck
	OrderNote    string          // 没查订单、或没找到有订单的作品时的说明
	ShipFilter   ShipFilterCheck // 订单的时间窗是不是按发货时间筛选

	Mailbox       MailboxCheck    // 站内消息
	Feedback      []FeedbackCheck // 几个作品的审核反馈
	FeedbackNote  string          // 没查审核反馈时的说明
	News          NewsCheck       // 首页的开发者新闻
	SquareContent SketchCheck     // 首页的横幅和弹窗（只看结构）

	Facts UpstreamFacts // 核实上游事实：上架时间、订单回复、作品总数、身份标识（diagnose_facts.go）
}

// ShipWindow 是一次订单请求返回的订单，按发货时间（ship_time）和请求的时间窗（begin_time～end_time，两端都含）比较的结果。
type ShipWindow struct {
	Inside   int // 落在时间窗内
	Before   int // 早于 begin_time
	After    int // 晚于 end_time
	Unparsed int // 发货时间没有或解析不了
}

func (w *ShipWindow) add(o ShipWindow) {
	w.Inside += o.Inside
	w.Before += o.Before
	w.After += o.After
	w.Unparsed += o.Unparsed
}

// ShipFilterCheck 核对订单接口的 begin_time / end_time 是不是按发货时间筛选的。平台按日期区间取订单、
// 再按发货时间归到各天；网易若按别的时间（比如下单时间）筛，区间边缘的订单会被归到没有请求的那一天而漏掉。
type ShipFilterCheck struct {
	Requests int             // 有订单返回、参与统计的订单请求数
	Total    ShipWindow      // 这些请求合计
	Day      *DayWindowCheck // 恰好一个北京日的时间窗；没有订单时不做
}

// DayWindowCheck 用恰好一个北京日（00:00:00.000～23:59:59.999）的时间窗再取一次订单，
// 看返回的订单按发货时间归日后是不是都在这一天。报告里不显示是哪一天。
type DayWindowCheck struct {
	Item    string // 作品 ID（只留前后 4 位）
	Segment string
	CallResult
	Count     int64
	Returned  int
	Truncated bool
	SameDay   int // 按发货时间归日后就在请求的那一天
	OtherDay  int // 归到了别的日子
	Unparsed  int // 发货时间没有或解析不了
}

// AccountCheck 是账号信息接口（users/me）的检查。
type AccountCheck struct {
	Full         CallResult  // 带全部 Cookie
	FullSent     []string    // 那次实际带出的 Cookie 名字
	SessOnly     CallResult  // 只带 NTES_SESS
	SessOnlySent []string    // 那次实际带出的 Cookie 名字
	Fields       []FieldType // 回复 data 里的字段和类型
}

// RotationCheck 是“网易会不会在接口回复里换 Cookie”的检查。
type RotationCheck struct {
	Responses      int // 拿到回复的请求数
	WithSetCookie  int // 其中回复带 Set-Cookie 的
	Changes        []CookieChange
	SessRotated    bool // NTES_SESS 的值被换过
	SessionChanged bool // 探测结束时会话（Cookie 罐）和开始时不一样了：平台遇到这种情况要把会话重新存一次
}

// CookieChange 是回复里对某个 Cookie 的一类操作。
type CookieChange struct {
	Name   string
	Domain string // Set-Cookie 的 Domain（带点）；“仅 主机名”表示只属于发回复的主机
	Kind   string // 新增、改值、原值（值没变，可能只是续期）、删除
	Times  int
}

// ListCheck 是一个平台的作品列表的检查，用的是本包 ListItems 的写法。
type ListCheck struct {
	Platform string // pe / pc
	Segment  string // 接口路径里的平台段：pe / comp
	CallResult
	Count     int64 // 第一页回复里的 count
	HasCount  bool
	FirstPage int // 第一页实际给了几条
	Pages     int // ListItems 一共请求了几页
	Items     int // ListItems 最后交出的作品数（去重后）；它报错时为 0
	Distinct  int // 这几页原始回复里一共有几个不同的作品（ListItems 报错时也数得出来）
	// Incomplete：ListItems 报“作品列表不完整”——翻到的一页全是前面拿到过的作品，而作品还不够 count。
	Incomplete bool
	// EndedOnEmptyPage：ListItems 是翻到空页才停的（空页即停，不报错）。
	EndedOnEmptyPage bool
	Duplicates       int // 重复出现的 item_id
	DataFields       []FieldType
	Fields           []FieldType // 作品条目里的字段和类型
	Statuses         []ValueCount
	RealStatuses     []ValueCount // item_real_status 的取值（含义参考实现里没有定论）
	StatusDetails    []ValueCount // status、item_real_status、weak_offline 三个一起的组合
	PriceTypes       []ValueCount
	PriTypes         []ValueCount
	SyncFlags        []ValueCount // sync_pc_flag 的取值
	IDKinds          []ValueCount // item_id 是字符串还是数字
	IDLengths        []ValueCount
	IDPrefixes       []ValueCount // item_id 的前两位
	BadIDs           int          // 缺失、为空或不是纯数字的 item_id
	// PriceNotInteger 是 price 有值但不是整数的作品数（本包会记成 0）。
	PriceNotInteger int
	Rows            int     // 各页 item 的条数加起来（含重复的、item_id 不能用的）
	PageCounts      []int64 // 每一页回复里的 count，按页的顺序；没给（或不是整数）的记 -1
	IDMinLen        int     // 纯数字 item_id 最少几位（没有纯数字的为 0）
	IDMaxLen        int
	// Complete、NotComplete：ListItems 没报错时，它判这个列表完不完整（ItemList.Complete、Problem）。
	Complete    bool
	NotComplete string
}

// ListVariantCheck 是换一种写法再取一次作品列表，和本包的写法比较。
type ListVariantCheck struct {
	Segment string
	Query   string // 和本包写法不同的那部分
	CallResult
	Count    int64
	HasCount bool
	Returned int
	Compared bool // 跟本包写法的第一页比较过
	SameIDs  bool // item_id 集合完全相同
	OnlyHere int  // 只在这次结果里有的
	OnlyBase int  // 只在本包写法的结果里有的
}

// ItemPagingCheck 用 start=1&span=2 看翻页参数起不起作用。
type ItemPagingCheck struct {
	Segment string
	Skipped string // 没做的原因
	CallResult
	Returned     int
	SpanHonored  bool // 最多给了 2 条（span 起作用）
	StartHonored bool // 给的第一条是全列表的第二条（start 起作用）
}

// OverlapCheck 比较两个平台的作品列表。
type OverlapCheck struct {
	Done           bool
	Skipped        string
	PE, PC         int // 两个列表的作品数（去重后）
	Shared         int // 两个列表里都有的 item_id
	SharedSameName int
	SharedDiffName int
	// relate_item_id、sync_pc_flag：mcdev_income 认为“同步到电脑版”的作品在电脑版列表里是另一件作品，
	// 用 relate_item_id 指向手机版的那件。这里核对这个说法。
	PCWithRelate    int // 电脑版里 relate_item_id 不为空的
	PCRelateToPE    int // 其中指向手机版列表里某件作品的
	RelatedSameName int
	RelatedDiffName int
	PEWithRelate    int
	PERelateToPC    int
	PESyncFlag      int // sync_pc_flag 为真的作品数
	PCSyncFlag      int
}

// OrderCheck 是一个作品的订单检查。
type OrderCheck struct {
	Item    string // 作品 ID（只留前后 4 位）
	Listed  string // 在哪个作品列表里：pe、pc、pe+pc，或空（都不在）
	Segment string // 查订单用的平台段
	Picked  string // 指定 / 自动挑选
	Days    int
	CallResult
	Count          int64
	Returned       int
	Truncated      bool
	DataFields     []FieldType
	Fields         []FieldType  // 订单条目里的字段和类型
	PointKinds     []ValueCount // point 的 JSON 类型
	ShipTimeShapes []ValueCount // ship_time 的格式（数字换成 #）
	// ShipTimeUnparsed 是本包解析不了 ship_time 的订单数（付费订单的话不会按天归入流水）。
	ShipTimeUnparsed int
	PointTypes       []ValueCount
	RefundStatuses   []ValueCount
	Window           ShipWindow // 返回的订单的发货时间和请求时间窗的比较
	// Decode 是本包解析这批订单的结果：空 = 正常，否则是出错的说明（这时 CallResult.OK 为假）。
	Decode        string
	Paging        []OrderVariantCheck // 被截断时试的翻页参数
	OtherSegments []OrderVariantCheck // 同一个 item_id 用别的平台段去取
	RefundFilter  *OrderVariantCheck  // 加 refund_status=310（mcdev_income 用它单独数退款）
	// Reply 是这次回复按平台拉流水的核对规则看的统计（订单号、总数、发货时间、取值）；没拿到成功的回复时为 nil。
	Reply *OrderReplyStats
}

// OrderVariantCheck 是换一种参数再取一次订单。
type OrderVariantCheck struct {
	Name string // 如 “comp 段”、“start=0 span=1500”
	CallResult
	Count    int64
	HasCount bool
	Returned int
	New      int        // 和本包写法相比，多出来的不同订单
	Window   ShipWindow // 返回的订单的发货时间和请求时间窗的比较
}

// Diagnose 用一份现成的会话（粘贴的 Cookie 或登录模式存下的会话）对开发者平台做只读检查：
// 账号信息、两个平台的作品列表（几种写法）、几个作品的审核反馈、站内消息（只取列表和未读数，不打开任何一封）、
// 首页新闻和公告、挑一两个作品的订单，逐项核对本包的协议假设；最后核实几项上游事实（作品的上架时间、订单回复、
// 作品总数、身份标识，见 diagnose_facts.go）。
//
// 只发 GET，只访问开发者平台；相邻请求至少隔 1 秒（用 Client.Sleep 等，测试里可以换掉）；总数不超过 MaxRequests。
// 每项检查失败都只记在报告里，不影响后面的检查；会话一开始就失效时直接结束。
// 网易在回复里换的 Cookie 会收进 s（和平台平时一样），s.Changed() 为真时调用方应把它重新存一次。
func (c *Client) Diagnose(ctx context.Context, s *Session, opt DiagnoseOptions) *DiagnoseReport {
	maxRequests := opt.MaxRequests
	if maxRequests <= 0 {
		maxRequests = diagDefaultMaxRequests
	}
	// 至少 2 个：账号信息一个，最后只带 NTES_SESS 的那个一个（cookieMode 会先扣下它，上限不能扣成 0——0 表示不限）。
	maxRequests = max(min(maxRequests, diagMaxRequestsCap), 2)
	d := c.newDiagnosis(DiagnoseCookieMode, maxRequests, diagMinInterval, opt.Progress)
	cd := &CookieDiagnosis{Input: opt.Input, InputAge: opt.InputAge, OrderDays: opt.Days}
	if cd.OrderDays <= 0 {
		cd.OrderDays = diagDefaultDays
	}
	cd.OrderDays = min(cd.OrderDays, diagMaxDays)
	d.report.Cookie = cd
	d.cookieMode(ctx, s, opt.ItemIDs, maxRequests, cd)
	d.finish()
	return d.report
}

// itemList 是探测从一个作品列表里读到的东西（含作品名等原文，只在包内用）。
type itemList struct {
	ok        bool
	platform  Platform
	items     []listedItem // 去重后，按列表顺序
	ids       map[string]listedItem
	firstPage []string // 第一页的 item_id（按顺序）
}

type listedItem struct {
	id, name, status, relate string
	price                    int64
	syncPC                   bool
	obj                      map[string]json.RawMessage // 作品条目的原文（上架时间那一项要读各种时间字段）
}

const (
	itemsQuery = "start=0&span=114514&sort=create_time&order=ASC"
	// diagMaxListPages：用本包 ListItems 取列表时最多让它翻这么多页，免得 start 不起作用时把请求数耗光。
	diagMaxListPages = 5
	// 会话中途失效时的说明（这时最后的“只带 NTES_SESS”也不用做了）。
	haltExpired  = "会话在探测途中失效了（网易说没有登录），后面的检查没做"
	haltCanceled = "探测被中途取消"
)

// cookieRun 是 Cookie 模式一次探测里各项检查共用的状态。
type cookieRun struct {
	*diagnosis
	ctx  context.Context
	s    *Session
	cd   *CookieDiagnosis
	halt string // 不再往下做的原因

	userIDs []string  // 每次账号信息回复里 user_id 的原文（只在包内比较前后是否相同）
	busiest *busyItem // 订单一节里订单最多的作品（拆窗口那一项用）
}

func (d *diagnosis) cookieMode(ctx context.Context, s *Session, itemIDs []string, maxRequests int, cd *CookieDiagnosis) {
	d.sessionSecrets(s)
	cd.Cookies = cookieList(s)
	if s == nil || !s.Has(sessionCookieName) {
		cd.Stopped = "输入的会话里没有 NTES_SESS（开发者平台认的登录 Cookie），没法检查"
		return
	}
	run := &cookieRun{diagnosis: d, ctx: ctx, s: s, cd: cd}
	baseline := cookieValues(s)
	// 给最后一项（只带 NTES_SESS 调账号信息）留一个请求。
	d.pt.setMax(maxRequests - 1)
	if !run.checkAccount() {
		cd.Stopped = run.halt
		return
	}
	pe := run.checkList(PlatformPE, &cd.PE)
	pc := run.checkList(PlatformPC, &cd.PC)
	run.checkOverlap(pe, pc)
	run.checkVariant(&cd.ThirdPartyPE, "pe", "is_third_party=false", "is_third_party=false&"+itemsQuery, pe)
	run.checkVariant(&cd.ThirdPartyPC, "comp", "is_third_party=false", "is_third_party=false&"+itemsQuery, pc)
	run.checkVariant(&cd.Java, "java", "java 段", itemsQuery, pc)
	run.checkItemPaging(pe, pc)
	// 站内消息、审核反馈、公告放在订单之前：订单这次已经核对过，请求数不够时先保证这几项（它们是新加的）。
	run.checkFeedback(pe, pc)
	run.checkMailbox()
	run.checkNews()
	run.checkSquareContent()
	run.checkOrders(itemIDs, pe, pc)
	// 核实上游事实（diagnose_facts.go）：作品的上架时间（拿订单反证）、拆开的时间窗；作品总数和身份标识不另发请求。
	run.checkListingTimes(pe, pc)
	run.checkWindowSplit()
	d.pt.setMax(maxRequests)
	run.checkSessOnly()
	run.checkIdentity()
	run.checkRotation(baseline)
	cd.Stopped = run.halt
	run.mismatches()
}

// stopped 报告是不是该停了；停了的话把原因写进 res（跳过的检查也算一项结果）。
func (r *cookieRun) stopped(res *CallResult) bool {
	if r.halt == "" && r.ctx.Err() != nil {
		r.halt = haltCanceled
	}
	if r.halt == "" && r.pt.exhausted() {
		r.halt = errProbeBudget.Error()
	}
	if r.halt != "" && res != nil {
		res.Problem = "没做：" + r.halt
	}
	return r.halt != ""
}

// noteHalt 看一个错误是不是意味着后面的检查都不用做了。sessionMatters 为真表示这项检查用的是
// 一定该认的会话，它说没登录就是会话失效了。
func (r *cookieRun) noteHalt(err error, sessionMatters bool) {
	switch {
	case err == nil || r.halt != "":
	case errors.Is(err, errProbeBudget):
		r.halt = errProbeBudget.Error()
	case r.ctx.Err() != nil:
		r.halt = haltCanceled
	case sessionMatters && errors.Is(err, ErrNotLoggedIn):
		r.halt = haltExpired
	}
}

// call 调一个本包的函数，返回这次调用发出的请求。
func (r *cookieRun) call(label string, fn func(ctx context.Context) error) ([]*exchange, error) {
	from := r.pt.count()
	ctx := r.ctx
	if label != "" {
		ctx = withProbeLabel(ctx, label)
	}
	err := fn(ctx)
	return r.pt.since(from), err
}

// ───────────────────────── 账号信息 ─────────────────────────

func (r *cookieRun) checkAccount() bool {
	a := &r.cd.Account
	exs, err := r.call("带全部 Cookie", func(ctx context.Context) error {
		_, err := r.c.UserInfo(ctx, r.s)
		return err
	})
	last := lastOf(exs)
	a.Full = r.result(err, last)
	if last != nil {
		a.FullSent = last.SentCookies
		if o, ok := objectOf(last.Body); ok {
			r.secrets.addLeaves(o["data"], true) // 账号信息里全是个人信息
			if data, ok := objectOf(o["data"]); ok {
				a.Fields = r.fields([]map[string]json.RawMessage{data})
			}
		}
	}
	r.noteUserID("带全部 Cookie", last)
	switch {
	case err == nil:
		r.cd.LoggedIn = true
		return true
	case errors.Is(err, ErrNotLoggedIn):
		r.halt = "Cookie 已经失效（网易说没有登录），后面的检查没做"
		return false
	case r.ctx.Err() != nil:
		r.halt = haltCanceled
		return false
	case last == nil || last.Status == 0:
		r.halt = "连不上网易开发者平台（" + a.Full.Problem + "），后面的检查没做"
		return false
	}
	// 回复了但不是成功（HTTP 500、status 不是 ok、本包解析不了……）：还不能断定没登录，接着做后面的检查。
	r.cd.LoggedIn = a.Full.Status == `"ok"`
	return true
}

// fields 是 surveyFields，并放行显示出来的字段名。
func (d *diagnosis) fields(objs []map[string]json.RawMessage) []FieldType {
	out := surveyFields(objs)
	for _, f := range out {
		d.allowed(f.Name)
	}
	return out
}

// checkSessOnly 只带 NTES_SESS 再调一次账号信息。放在最后做：万一网易借这次回复换了 Cookie，
// 也不会影响前面的检查；换下来的 Cookie 同样收进主会话。
func (r *cookieRun) checkSessOnly() {
	a := &r.cd.Account
	switch {
	case r.ctx.Err() != nil || r.halt == haltCanceled:
		a.SessOnly.Problem = "没做：" + haltCanceled
		return
	case r.halt == haltExpired:
		a.SessOnly.Problem = "没做：" + haltExpired
		return
	}
	only := &Session{}
	r.s.mu.Lock()
	for _, c := range r.s.cookies {
		if c.Name == sessionCookieName {
			only.cookies = append(only.cookies, c)
		}
	}
	r.s.mu.Unlock()
	exs, err := r.call("只带 NTES_SESS", func(ctx context.Context) error {
		_, err := r.c.UserInfo(ctx, only)
		return err
	})
	last := lastOf(exs)
	a.SessOnly = r.result(err, last)
	r.noteUserID("只带 NTES_SESS", last)
	if last == nil || last.Header == nil {
		return
	}
	a.SessOnlySent = last.SentCookies
	if _, cookieURL, err := r.c.route(&url.URL{Scheme: "https", Host: apiHost, Path: "/users/me"}); err == nil {
		r.s.store(cookieURL, last.Header, r.c.now())
	}
}

// ───────────────────────── Cookie 轮换 ─────────────────────────

func cookieValues(s *Session) map[string]string {
	out := map[string]string{}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, c := range s.cookies {
		if _, seen := out[c.Name]; !seen {
			out[c.Name] = c.Value
		}
	}
	return out
}

func (r *cookieRun) checkRotation(known map[string]string) {
	rot := &r.cd.Rotation
	type key struct{ name, domain, kind string }
	counts := map[key]int{}
	var order []key
	for _, ex := range r.pt.since(0) {
		if ex.Status == 0 {
			continue
		}
		rot.Responses++
		lines := ex.Header.Values("Set-Cookie")
		if len(lines) > 0 {
			rot.WithSetCookie++
		}
		for _, line := range lines {
			hc, err := http.ParseSetCookie(line)
			if err != nil {
				continue
			}
			k := key{name: safeCookieName(hc.Name), domain: cookieDomainText(hc.Domain, ex.Host)}
			old, had := known[hc.Name]
			switch {
			case setCookieDeletes(hc, ex.End):
				k.kind = "删除"
				delete(known, hc.Name)
			case !had:
				k.kind = "新增"
				known[hc.Name] = hc.Value
			case old != hc.Value:
				k.kind = "改值"
				known[hc.Name] = hc.Value
				if hc.Name == sessionCookieName {
					rot.SessRotated = true
				}
			default:
				k.kind = "原值"
			}
			if counts[k] == 0 {
				order = append(order, k)
			}
			counts[k]++
		}
	}
	for _, k := range order {
		rot.Changes = append(rot.Changes, CookieChange{Name: k.name, Domain: k.domain, Kind: k.kind, Times: counts[k]})
	}
	rot.SessionChanged = r.s.Changed()
}

// ───────────────────────── 作品列表 ─────────────────────────

// envelopeData 取一次成功回复（HTTP 2xx、status=ok）里的 data 对象。
func envelopeData(ex *exchange) (map[string]json.RawMessage, bool) {
	if ex == nil || ex.Status < 200 || ex.Status > 299 {
		return nil, false
	}
	o, ok := objectOf(ex.Body)
	if !ok || flexOf(o["status"]).str() != "ok" {
		return nil, false
	}
	return objectOf(o["data"])
}

func countOf(data map[string]json.RawMessage) (int64, bool) {
	raw, ok := data["count"]
	if !ok {
		return 0, false
	}
	return flexOf(raw).integer()
}

// presentRaw 取对象里的一个字段：值和“有没有这个字段”。
func presentRaw(o map[string]json.RawMessage, key string) (json.RawMessage, bool) {
	raw, ok := o[key]
	return raw, ok
}

// itemSecrets 记下一个作品条目里的原文（作品名、ID、各种说明文字）；枚举取值另外放行。
func (d *diagnosis) itemSecrets(o map[string]json.RawMessage) {
	for _, v := range o {
		d.secrets.addLeaves(v, false)
	}
	for _, k := range []string{"item_id", "relate_item_id"} {
		d.secrets.addField(o, k)
	}
}

func (r *cookieRun) checkList(p Platform, out *ListCheck) *itemList {
	seg, _ := p.segment()
	out.Platform, out.Segment = string(p), seg
	if r.stopped(&out.CallResult) {
		return nil
	}
	var items []Item
	reset := r.pt.limitCheck(diagMaxListPages)
	exs, err := r.call("", func(ctx context.Context) error {
		list, err := r.c.ListItems(ctx, r.s, p)
		items = list.Items
		out.Complete, out.NotComplete = list.Complete, list.Problem
		return err
	})
	reset()
	out.CallResult = r.result(err, lastOf(exs))
	out.Pages = len(exs)
	out.Items = len(items)
	out.Incomplete = errors.Is(err, errItemsIncomplete)
	r.noteHalt(err, true)

	list := &itemList{ok: err == nil, platform: p, ids: map[string]listedItem{}}
	var objs, dataObjs []map[string]json.RawMessage
	var ids idSurvey
	var statuses, realStatuses, statusDetails, priceTypes, priTypes, syncFlags counter
	distinct := map[string]bool{} // 和 ListItems 一样：item_id 去掉空白后不为空就算一个作品
	lastPage := -1
	for i, ex := range exs {
		data, ok := envelopeData(ex)
		if !ok {
			continue
		}
		dataObjs = append(dataObjs, data)
		page, _, _ := objectsIn(data["item"])
		lastPage = len(page)
		if i == 0 {
			out.Count, out.HasCount = countOf(data)
			out.FirstPage = len(page)
		}
		out.Rows += len(page)
		out.PageCounts = append(out.PageCounts, pageCount(data))
		for _, o := range page {
			objs = append(objs, o)
			r.itemSecrets(o)
			if raw := strings.TrimSpace(flexOf(o["item_id"]).str()); raw != "" {
				distinct[raw] = true
			}
			id := ids.add(presentRaw(o, "item_id"))
			if n := len(id); n > 0 {
				if out.IDMinLen == 0 || n < out.IDMinLen {
					out.IDMinLen = n
				}
				out.IDMaxLen = max(out.IDMaxLen, n)
			}
			statuses.add(enumValue(presentRaw(o, "status")))
			if raw, has := presentRaw(o, "item_real_status"); has {
				realStatuses.add(enumValue(raw, true))
			}
			statusDetails.add("status=" + enumValue(presentRaw(o, "status")) + "，item_real_status=" +
				enumValue(presentRaw(o, "item_real_status")) + "，weak_offline=" + enumValue(presentRaw(o, "weak_offline")))
			priceTypes.add(enumValue(presentRaw(o, "price_type")))
			if raw, has := presentRaw(o, "pri_type"); has {
				priTypes.add(enumValue(raw, true))
			}
			if raw, has := presentRaw(o, "sync_pc_flag"); has {
				syncFlags.add(enumValue(raw, true))
			}
			price := flexOf(o["price"])
			if (price.kind == flexString && strings.TrimSpace(price.text) != "") || price.kind == flexNumber {
				if _, ok := price.integer(); !ok {
					out.PriceNotInteger++
				}
			}
			if id == "" {
				continue
			}
			if i == 0 {
				list.firstPage = append(list.firstPage, id)
			}
			if _, dup := list.ids[id]; dup {
				out.Duplicates++
				continue
			}
			it := listedItem{
				id: id, name: strings.TrimSpace(flexOf(o["item_name"]).str()), status: flexOf(o["status"]).str(),
				relate: strings.TrimSpace(flexOf(o["relate_item_id"]).str()), price: flexOf(o["price"]).intOr0(),
				syncPC: flexOf(o["sync_pc_flag"]).truthy(), obj: o,
			}
			if it.relate == "0" {
				it.relate = ""
			}
			list.ids[id] = it
			list.items = append(list.items, it)
		}
	}
	out.DataFields = r.fields(dataObjs)
	out.Fields = r.fields(objs)
	out.Statuses = r.enums(&statuses)
	out.RealStatuses = r.enums(&realStatuses)
	out.StatusDetails = r.enums(&statusDetails)
	out.PriceTypes = r.enums(&priceTypes)
	out.PriTypes = r.enums(&priTypes)
	out.SyncFlags = r.enums(&syncFlags)
	out.IDKinds = r.enums(&ids.kinds)
	out.IDLengths = r.enums(&ids.lengths)
	out.IDPrefixes = r.enums(&ids.prefixes)
	out.BadIDs = ids.bad
	out.Distinct = len(distinct)
	out.EndedOnEmptyPage = err == nil && len(exs) > 1 && lastPage == 0
	if !list.ok && len(list.items) == 0 {
		return nil
	}
	return list
}

// checkVariant 换一种写法取一次作品列表（只取一页），和本包写法的第一页比较。
func (r *cookieRun) checkVariant(out *ListVariantCheck, seg, what, query string, base *itemList) {
	out.Segment, out.Query = seg, what
	if r.stopped(&out.CallResult) {
		return
	}
	var data json.RawMessage
	// 请求明细里已经写着平台段和参数，不另起名字。
	exs, err := r.call("", func(ctx context.Context) error {
		var err error
		data, err = r.c.apiGet(ctx, r.s, "items/categories/"+seg+"/", query)
		return err
	})
	out.CallResult = r.result(err, lastOf(exs))
	r.noteHalt(err, false)
	if err != nil {
		return
	}
	d, ok := objectOf(data)
	if !ok {
		out.OK, out.Problem = false, "网易返回的作品列表格式不对"
		return
	}
	out.Count, out.HasCount = countOf(d)
	page, _, isList := objectsIn(d["item"])
	if !isList && !(out.HasCount && out.Count == 0) {
		out.OK, out.Problem = false, "网易返回的作品列表格式不对"
		return
	}
	out.Returned = len(page)
	here := map[string]bool{}
	for _, o := range page {
		r.itemSecrets(o)
		if id := strings.TrimSpace(flexOf(o["item_id"]).str()); id != "" {
			here[id] = true
		}
	}
	if base == nil || !base.ok {
		return
	}
	out.Compared = true
	baseSet := map[string]bool{}
	for _, id := range base.firstPage {
		baseSet[id] = true
	}
	for id := range here {
		if !baseSet[id] {
			out.OnlyHere++
		}
	}
	for id := range baseSet {
		if !here[id] {
			out.OnlyBase++
		}
	}
	out.SameIDs = out.OnlyHere == 0 && out.OnlyBase == 0
}

// checkItemPaging 用 start=1&span=2 取一次：最多给 2 条说明 span 起作用，第一条是全列表的第二条说明 start 起作用。
func (r *cookieRun) checkItemPaging(pe, pc *itemList) {
	out := &r.cd.Paging
	var base *itemList
	for _, l := range []*itemList{pe, pc} {
		if l != nil && l.ok && len(l.firstPage) >= 3 {
			base = l
			break
		}
	}
	if base == nil {
		out.Skipped = "两个平台的作品都不到 3 个（或作品列表没拿到），测不出翻页参数"
		return
	}
	out.Segment, _ = base.platform.segment()
	if r.stopped(&out.CallResult) {
		return
	}
	var data json.RawMessage
	exs, err := r.call("", func(ctx context.Context) error {
		var err error
		data, err = r.c.apiGet(ctx, r.s, "items/categories/"+out.Segment+"/", "start=1&span=2&sort=create_time&order=ASC")
		return err
	})
	out.CallResult = r.result(err, lastOf(exs))
	r.noteHalt(err, false)
	if err != nil {
		return
	}
	d, _ := objectOf(data)
	page, _, _ := objectsIn(d["item"])
	out.Returned = len(page)
	var ids []string
	for _, o := range page {
		r.itemSecrets(o)
		ids = append(ids, strings.TrimSpace(flexOf(o["item_id"]).str()))
	}
	out.SpanHonored = len(ids) > 0 && len(ids) <= 2
	out.StartHonored = len(ids) > 0 && ids[0] == base.firstPage[1]
}

// ───────────────────────── 两个平台的 item_id ─────────────────────────

func (r *cookieRun) checkOverlap(pe, pc *itemList) {
	out := &r.cd.Overlap
	if pe == nil || pc == nil || !pe.ok || !pc.ok {
		out.Skipped = "有一个平台的作品列表没拿到，没法比较"
		return
	}
	out.Done = true
	out.PE, out.PC = len(pe.items), len(pc.items)
	for _, it := range pe.items {
		if other, ok := pc.ids[it.id]; ok {
			out.Shared++
			if it.name == other.name {
				out.SharedSameName++
			} else {
				out.SharedDiffName++
			}
		}
		if it.syncPC {
			out.PESyncFlag++
		}
		if it.relate != "" {
			out.PEWithRelate++
			if _, ok := pc.ids[it.relate]; ok {
				out.PERelateToPC++
			}
		}
	}
	for _, it := range pc.items {
		if it.syncPC {
			out.PCSyncFlag++
		}
		if it.relate == "" {
			continue
		}
		out.PCWithRelate++
		if other, ok := pe.ids[it.relate]; ok {
			out.PCRelateToPE++
			if it.name == other.name {
				out.RelatedSameName++
			} else {
				out.RelatedDiffName++
			}
		}
	}
}

// ───────────────────────── 订单 ─────────────────────────

type orderCandidate struct {
	id       string
	platform Platform
	listed   string
	picked   string
}

const pickedByUser = "指定"

func (r *cookieRun) checkOrders(specified []string, pe, pc *itemList) {
	cd := r.cd
	where := func(id string) (Platform, string) {
		_, inPE := pe.lookup(id)
		_, inPC := pc.lookup(id)
		switch {
		case inPE && inPC:
			return PlatformPE, "pe+pc"
		case inPE:
			return PlatformPE, "pe"
		case inPC:
			return PlatformPC, "pc"
		}
		return PlatformPE, ""
	}
	var cands []orderCandidate
	if len(specified) > 0 {
		for _, raw := range specified[:min(len(specified), diagMaxSpecifiedItems)] {
			id := strings.TrimSpace(raw)
			if !validItemID(id) {
				cd.Orders = append(cd.Orders, OrderCheck{
					Item: maskItemID(id), Picked: pickedByUser, Days: cd.OrderDays,
					CallResult: CallResult{Problem: "作品 ID 格式不对（应该是一串数字），没查"},
				})
				continue
			}
			p, listed := where(id)
			cands = append(cands, orderCandidate{id: id, platform: p, listed: listed, picked: pickedByUser})
		}
	} else {
		cands = autoPickItems(pe, pc)
		for i := range cands {
			cands[i].platform, cands[i].listed = where(cands[i].id)
		}
		if len(cands) == 0 {
			cd.OrderNote = "作品列表里没有可以查订单的作品（或者作品列表没拿到），没查订单"
			return
		}
	}

	// 请求里的时间只到毫秒（apiTime），比较发货时间用的也是这个精度。
	to := r.c.now().Truncate(time.Millisecond)
	from := to.Add(-time.Duration(cd.OrderDays) * 24 * time.Hour)
	found, tried := 0, 0
	pagingDone, refundDone := false, false
	for _, cand := range cands {
		if cand.picked != pickedByUser && found >= diagWantOrderItems {
			break
		}
		if r.stopped(nil) {
			break
		}
		tried++
		oc, sample := r.checkItemOrders(cand, from, to)
		withOrders := oc.OK && oc.Count > 0
		if withOrders {
			found++
		}
		r.noteBusiest(cand, oc, sample)
		if withOrders && cd.ShipFilter.Day == nil && sample != nil && len(sample.days.order) > 0 {
			// 挑订单最多的那个北京日，和平台按天取订单的写法一样再取一次。
			cd.ShipFilter.Day = r.checkDayWindow(cand, bjtime.Day(sample.days.list()[0].Value))
		}
		if withOrders || (cand.picked == pickedByUser && oc.OK) {
			for _, seg := range otherSegments(oc.Segment) {
				oc.OtherSegments = append(oc.OtherSegments, r.orderVariant(cand.id, seg, seg+" 段", "", from, to, nil))
			}
		}
		if oc.Truncated && !pagingDone && sample != nil {
			pagingDone = true
			oc.Paging = append(oc.Paging,
				r.orderVariant(cand.id, oc.Segment, fmt.Sprintf("start=0 span=%d", oc.Count), fmt.Sprintf("&start=0&span=%d", oc.Count), from, to, sample.ids),
				r.orderVariant(cand.id, oc.Segment, fmt.Sprintf("start=%d span=%d", oc.Returned, oc.Returned), fmt.Sprintf("&start=%d&span=%d", oc.Returned, oc.Returned), from, to, sample.ids),
			)
		}
		if withOrders && !refundDone {
			refundDone = true
			v := r.orderVariant(cand.id, oc.Segment, "refund_status=310", "&refund_status=310", from, to, nil)
			oc.RefundFilter = &v
		}
		cd.Orders = append(cd.Orders, oc)
	}
	if len(specified) == 0 && found == 0 && r.halt == "" {
		cd.OrderNote = fmt.Sprintf("自动试了 %d 个作品，最近 %d 天都没有订单，订单相关的问题这次答不了。可以指定一个有流水的作品，或者把天数放长。", tried, cd.OrderDays)
	}
	sf := &cd.ShipFilter
	for _, oc := range cd.Orders {
		sf.count(oc.Window)
		for _, v := range slices.Concat(oc.Paging, oc.OtherSegments) {
			sf.count(v.Window)
		}
		if oc.RefundFilter != nil {
			sf.count(oc.RefundFilter.Window)
		}
	}
}

// count 把一次订单请求的统计加进合计（没有订单返回的不算）。
func (sf *ShipFilterCheck) count(w ShipWindow) {
	if w.Inside+w.Before+w.After+w.Unparsed > 0 {
		sf.Requests++
		sf.Total.add(w)
	}
}

// shipWindow 数一数返回的订单的发货时间落在请求时间窗的哪一边（两端都含，和 ItemOrders 的约定一样）。
// 发货时间按本包的规则解析：不带时区的按北京时间。
func shipWindow(objs []map[string]json.RawMessage, from, to time.Time) ShipWindow {
	var w ShipWindow
	for _, o := range objs {
		t, ok := parseShipTime(flexOf(o["ship_time"]).str())
		switch {
		case !ok:
			w.Unparsed++
		case t.Before(from):
			w.Before++
		case t.After(to):
			w.After++
		default:
			w.Inside++
		}
	}
	return w
}

// orderSample 是一次订单请求里留给后面的检查用的东西（只在包内用）：每笔订单的身份、按发货时间归的北京日、发货时间。
type orderSample struct {
	ids   map[string]bool
	days  counter
	times []time.Time
}

// checkDayWindow 用恰好一个北京日的时间窗再取一次订单（平台按天取订单就是这么写的），
// 看返回的订单按发货时间归日后是不是都在这一天。
func (r *cookieRun) checkDayWindow(cand orderCandidate, day bjtime.Day) *DayWindowCheck {
	dw := &DayWindowCheck{Item: maskItemID(cand.id)}
	dw.Segment, _ = cand.platform.segment()
	if r.stopped(&dw.CallResult) {
		return dw
	}
	var orders *Orders
	exs, err := r.call("恰好一个北京日", func(ctx context.Context) error {
		var err error
		orders, err = r.c.ItemOrders(ctx, r.s, cand.platform, cand.id, day.Start(), day.End())
		return err
	})
	last := lastOf(exs)
	dw.CallResult = r.result(err, last)
	r.noteHalt(err, true)
	data, ok := envelopeData(last)
	if !ok {
		return dw
	}
	objs, _, _ := objectsIn(data["orders"])
	dw.Count, _ = countOf(data)
	dw.Returned = len(objs)
	dw.Truncated = int64(dw.Returned) < dw.Count
	if orders != nil {
		dw.Count, dw.Returned, dw.Truncated = orders.Count, len(orders.Orders), orders.Truncated()
	}
	for _, o := range objs {
		r.orderSecrets(o)
		t, ok := parseShipTime(flexOf(o["ship_time"]).str())
		switch {
		case !ok:
			dw.Unparsed++
		case bjtime.Of(t) == day:
			dw.SameDay++
		default:
			dw.OtherDay++
		}
	}
	return dw
}

func (l *itemList) lookup(id string) (listedItem, bool) {
	if l == nil {
		return listedItem{}, false
	}
	it, ok := l.ids[id]
	return it, ok
}

// autoPickItems 挑要查订单的作品：先挑上架中、有价格的，手机版在前，最多 diagMaxOrderCandidates 个。
func autoPickItems(pe, pc *itemList) []orderCandidate {
	var out []orderCandidate
	seen := map[string]bool{}
	pick := func(l *itemList, ok func(listedItem) bool) {
		if l == nil {
			return
		}
		for _, it := range l.items {
			if len(out) >= diagMaxOrderCandidates {
				return
			}
			if !seen[it.id] && validItemID(it.id) && ok(it) {
				seen[it.id] = true
				out = append(out, orderCandidate{id: it.id, picked: "自动挑选"})
			}
		}
	}
	paidOnline := func(it listedItem) bool { return it.status == "online" && it.price > 0 }
	online := func(it listedItem) bool { return it.status == "online" }
	anything := func(listedItem) bool { return true }
	for _, rule := range []func(listedItem) bool{paidOnline, online, anything} {
		pick(pe, rule)
		pick(pc, rule)
	}
	return out
}

// otherSegments 是查同一个 item_id 时要试的其他平台段。
func otherSegments(seg string) []string {
	var out []string
	for _, s := range []string{"pe", "comp", "java"} {
		if s != seg {
			out = append(out, s)
		}
	}
	return out
}

// orderIdentity 认出同一行订单（比较翻页结果、拆开的时间窗用）：有订单号用订单号加付费类型（平台认的身份：一笔订单用
// 几种钻石付时网易按付费类型各给一行），没有就用整条原文。
func orderIdentity(o map[string]json.RawMessage) string {
	if id := flexOf(o["app_orderid"]).str(); id != "" {
		return "id:" + id + "\x00" + flexOf(o["point_type"]).str()
	}
	return rawIdentity(o)
}

// rawIdentity 用一条记录的整条原文（键排好序）认出同一条记录。
func rawIdentity(o map[string]json.RawMessage) string {
	keys := make([]string, 0, len(o))
	for k := range o {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	var b strings.Builder
	for _, k := range keys {
		b.WriteString(k)
		b.WriteByte('=')
		b.Write(o[k])
		b.WriteByte(';')
	}
	return "raw:" + b.String()
}

// orderSecrets 记下一条订单里的原文：买家 ID、订单号、商品名、具体时间……（枚举取值另外放行）。
func (d *diagnosis) orderSecrets(o map[string]json.RawMessage) {
	for _, v := range o {
		d.secrets.addLeaves(v, false)
	}
	for _, k := range []string{"app_uid", "app_orderid", "uid", "user_id", "order_id"} {
		d.secrets.addField(o, k)
	}
}

func (r *cookieRun) checkItemOrders(cand orderCandidate, from, to time.Time) (OrderCheck, *orderSample) {
	oc := OrderCheck{Item: maskItemID(cand.id), Listed: cand.listed, Picked: cand.picked, Days: r.cd.OrderDays}
	oc.Segment, _ = cand.platform.segment()
	r.secrets.add(cand.id)
	if r.stopped(&oc.CallResult) {
		return oc, nil
	}
	var orders *Orders
	exs, err := r.call("", func(ctx context.Context) error {
		var err error
		orders, err = r.c.ItemOrders(ctx, r.s, cand.platform, cand.id, from, to)
		return err
	})
	last := lastOf(exs)
	oc.CallResult = r.result(err, last)
	r.noteHalt(err, true)
	data, ok := envelopeData(last)
	if !ok {
		return oc, nil
	}
	if err != nil {
		oc.Decode = oc.Problem // 回复是成功的，是本包解析不了
	}
	oc.DataFields = r.fields([]map[string]json.RawMessage{data})
	objs, _, _ := objectsIn(data["orders"])
	oc.Count, _ = countOf(data)
	oc.Returned = len(objs)
	oc.Truncated = int64(oc.Returned) < oc.Count
	if orders != nil {
		oc.Count, oc.Returned, oc.Truncated = orders.Count, len(orders.Orders), orders.Truncated()
	}
	var pointKinds, shapes, pointTypes, refunds counter
	sample := &orderSample{ids: map[string]bool{}}
	for _, o := range objs {
		r.orderSecrets(o)
		sample.ids[orderIdentity(o)] = true
		if raw, has := presentRaw(o, "point"); has {
			pointKinds.add(jsonKind(raw))
		} else {
			pointKinds.add("（缺失）")
		}
		raw, has := presentRaw(o, "ship_time")
		shapes.add(timeShape(raw, has))
		if t, ok := parseShipTime(flexOf(raw).str()); ok {
			sample.days.add(string(bjtime.Of(t)))
			sample.times = append(sample.times, t)
		} else {
			oc.ShipTimeUnparsed++
		}
		pointTypes.add(enumValue(presentRaw(o, "point_type")))
		refunds.add(enumValue(presentRaw(o, "refund_status")))
	}
	// 时段含当前时刻（to 就是现在），不算“整个在过去”。
	oc.Reply = r.replyStats(data, from, to, false)
	oc.Window = shipWindow(objs, from, to)
	oc.Fields = r.fields(objs)
	oc.PointKinds = r.enums(&pointKinds)
	oc.ShipTimeShapes = r.enums(&shapes)
	oc.PointTypes = r.enums(&pointTypes)
	oc.RefundStatuses = r.enums(&refunds)
	return oc, sample
}

// orderVariant 换一种参数（别的平台段、翻页参数、退款过滤）再取一次订单。base 不为 nil 时数一数多出来的订单。
func (r *cookieRun) orderVariant(itemID, seg, name, extra string, from, to time.Time, base map[string]bool) OrderVariantCheck {
	v := OrderVariantCheck{Name: name}
	if r.stopped(&v.CallResult) {
		return v
	}
	var data json.RawMessage
	query := "begin_time=" + apiTime(from) + "&end_time=" + apiTime(to) + extra
	// 请求明细里已经写着平台段和参数，不另起名字。
	exs, err := r.call("", func(ctx context.Context) error {
		var err error
		data, err = r.c.apiGet(ctx, r.s, "items/categories/"+seg+"/"+itemID+"/incomes/", query)
		return err
	})
	v.CallResult = r.result(err, lastOf(exs))
	r.noteHalt(err, false)
	if err != nil {
		return v
	}
	d, ok := objectOf(data)
	if !ok {
		v.OK, v.Problem = false, "网易返回的订单列表格式不对"
		return v
	}
	v.Count, v.HasCount = countOf(d)
	objs, _, _ := objectsIn(d["orders"])
	v.Returned = len(objs)
	v.Window = shipWindow(objs, from, to)
	for _, o := range objs {
		r.orderSecrets(o)
		if base != nil && !base[orderIdentity(o)] {
			v.New++
		}
	}
	return v
}

// ───────────────────────── 与现有假设不符的地方 ─────────────────────────

func (r *cookieRun) mismatches() {
	cd := r.cd
	if a := cd.Account.Full; a.Tried && !a.OK && a.Status == `"ok"` {
		r.mismatch("账号信息接口（users/me）回复成功，但本包解析不了：" + a.Problem)
	}
	truncatedList := false
	for _, l := range []*ListCheck{&cd.PE, &cd.PC} {
		name := "作品列表（" + l.Segment + " 段）"
		switch {
		case l.Incomplete:
			// ListItems 翻到的一页全是前面拿到过的作品：现在报错，不再悄悄交出残缺的列表。
			r.mismatch(fmt.Sprintf("%s翻页拿不全：网易说 count=%d，第一页给了 %d 条，又翻了 %d 页，给的都是前面出现过的作品，一共只有 %d 个不同的作品。"+
				"本包的 ListItems 这时报“作品列表不完整”（%s），不交出残缺的列表；网易多半不认 start 参数，见“翻页参数”一项",
				name, l.Count, l.FirstPage, l.Pages-1, l.Distinct, l.Problem))
		case l.Tried && !l.OK && l.Status == `"ok"`:
			r.mismatch(name + "回复成功，但本包没能拿全：" + l.Problem)
		}
		if l.HasCount && int64(l.FirstPage) < l.Count {
			truncatedList = true
			r.mismatch(fmt.Sprintf("%s一次要全（span=114514）时只给了 %d 条，count 是 %d：本包会接着用 start 翻页，翻页是否有效见“翻页参数”一项", name, l.FirstPage, l.Count))
		}
		if l.OK && l.EndedOnEmptyPage && l.HasCount && int64(l.Items) < l.Count {
			// 空页即停是有意保留的（count 可能把 item_id 为空的行、已删除的作品也算上了）；把实际的数字报出来，
			// 好判断这种情况在真实数据里会不会发生。
			r.mismatch(fmt.Sprintf("%s翻到空页就停了：网易说 count=%d，最后只拿到 %d 个作品。本包遇到空页不报错、交出已经拿到的；如果这些不是 item_id 为空或重复的行，平台会把缺的作品当成“已消失”", name, l.Count, l.Items))
		}
		if l.BadIDs > 0 {
			r.mismatch(fmt.Sprintf("%s里有 %d 个作品的 item_id 缺失、为空或不是纯数字：本包会跳过这些作品", name, l.BadIDs))
		}
		for _, v := range l.IDLengths {
			if v.Value != "19 位" {
				r.mismatch(fmt.Sprintf("%s里有 %d 个作品的 item_id 是 %s（开发约定里说作品 ID 是 19 位数字；本包按字符串处理，位数不影响解析）", name, v.Count, v.Value))
			}
		}
		if l.PriceNotInteger > 0 {
			r.mismatch(fmt.Sprintf("%s里有 %d 个作品的 price 不是整数：本包会把它们的价格记成 0", name, l.PriceNotInteger))
		}
		for _, f := range l.Fields {
			if f.Missing > 0 && slices.Contains([]string{"item_id", "item_name", "status", "price_type", "price", "online_time"}, f.Name) {
				r.mismatch(fmt.Sprintf("%s里有 %d 个作品缺少 %s 字段：本包会当成空", name, f.Missing, f.Name))
			}
		}
		for _, want := range []string{"item_id", "item_name", "status"} {
			if len(l.Fields) > 0 && fieldKinds(l.Fields, want) == nil {
				r.mismatch(name + "的作品条目里根本没有 " + want + " 字段")
			}
		}
		for _, v := range l.Statuses {
			if raw, ok := unquote(v.Value); ok && raw != "" && ItemStatusLabel(raw) == "" {
				r.mismatch(fmt.Sprintf("%s里出现了参考实现里没有的 status 取值 %s（%d 个作品）：平台和通知只能原样显示它，不知道是不是审核结果", name, v.Value, v.Count))
			}
		}
	}
	if p := cd.Paging; truncatedList && p.OK && !p.StartHonored {
		r.mismatch("作品列表会被截断，而 start 参数不起作用：本包的 ListItems 靠 start 翻页，拿不全，会报“作品列表不完整”")
	}
	for _, v := range []*ListVariantCheck{&cd.ThirdPartyPE, &cd.ThirdPartyPC} {
		if v.OK && v.Compared && !v.SameIDs {
			r.mismatch(fmt.Sprintf("作品列表（%s 段）加 is_third_party=false 后结果不一样（多 %d 个、少 %d 个）：本包没加这个参数", v.Segment, v.OnlyHere, v.OnlyBase))
		}
	}
	if j := cd.Java; j.OK && j.Compared && !j.SameIDs {
		r.mismatch(fmt.Sprintf("电脑版用 java 段和 comp 段取到的作品不一样（java 多 %d 个、少 %d 个）：本包用 comp", j.OnlyHere, j.OnlyBase))
	}
	if sf := cd.ShipFilter; sf.Total.Before+sf.Total.After > 0 || (sf.Day != nil && sf.Day.OtherDay > 0) {
		var evidence []string
		if n := sf.Total.Before + sf.Total.After; n > 0 {
			evidence = append(evidence, fmt.Sprintf("返回的订单里有 %d 条发货时间落在请求的时间窗外（早于 %d 条、晚于 %d 条）", n, sf.Total.Before, sf.Total.After))
		}
		if sf.Day != nil && sf.Day.OtherDay > 0 {
			evidence = append(evidence, fmt.Sprintf("按“恰好一个北京日”取时有 %d 条归到了别的日子", sf.Day.OtherDay))
		}
		r.mismatch("订单接口的时间窗不（完全）是按发货时间 ship_time 筛选的：" + strings.Join(evidence, "；") +
			"。平台按日期区间取订单、再按发货时间归日，区间边缘的订单会被归到没有请求的那一天而漏掉")
	}
	for _, oc := range cd.Orders {
		name := "作品 " + oc.Item + " 的订单（" + oc.Segment + " 段）"
		if oc.Decode != "" {
			r.mismatch(name + "回复成功，但本包解析不了：" + oc.Decode)
		}
		if oc.Truncated {
			r.mismatch(fmt.Sprintf("%s被截断：最近 %d 天 count=%d，只给了 %d 条。本包只报告截断（Orders.Truncated），按天汇总会少算，调用方要把时间段拆小重拉", name, oc.Days, oc.Count, oc.Returned))
		}
		if oc.ShipTimeUnparsed > 0 {
			r.mismatch(fmt.Sprintf("%s里有 %d 条 ship_time 本包解析不了：付费订单的话不会按天归入流水", name, oc.ShipTimeUnparsed))
		}
		for _, v := range oc.RefundStatuses {
			switch v.Value {
			case `""`, "null", "（缺失）", `"` + RefundStatusDone + `"`, `"` + RefundStatusPending + `"`:
			default:
				r.mismatch(fmt.Sprintf("%s里出现了本包不认识的 refund_status 取值 %s（%d 条）：本包只把“已退款”“退款中”算退款，这些会被当成没退款", name, v.Value, v.Count))
			}
		}
		for _, v := range oc.PointKinds {
			if v.Value != kindNumber && v.Value != kindString {
				r.mismatch(fmt.Sprintf("%s里有 %d 条订单的 point 是%s：付费订单遇到这种情况本包会整批报错", name, v.Count, v.Value))
			}
		}
	}
	r.factsMismatches()
	r.inboxMismatches()
}
