package qqcmd

import (
	"context"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"arris/internal/bjtime"
	"arris/internal/catalog"
	"arris/internal/flow"
	"arris/internal/iam"
	"arris/internal/ledger"
	"arris/internal/notify"
	"arris/internal/pending"
	"arris/internal/perm"
)

// incomeFamily 是流水的节点族：income.view.all 看全部组件，income.view.own 看与自己有关的。
const incomeFamily = "income.view"

// worksNode 是作品状态要的权限（同网页的组件列表 GET /api/components，看到的也是全部组件）。
const worksNode = "items.view"

// pendingNodes 是能看到待处理事项里至少一类的节点（同总览：每一类只给有权处理它的人）。
var pendingNodes = []string{"settings.netease", "income.manage", "sync.manage", "payments.manage", "items.manage"}

// maxChoices：组件重名时最多列几个可见的短选项。
const maxChoices = 3

// dayOf 是时刻 t 的北京日期。
func dayOf(t time.Time) bjtime.Day { return bjtime.Of(t) }

// ran 是执行一条指令的结果：回复、结果代号；只认出一个组件时它的编号（追问记它）；组件重名时列出的那几个的编号（追问时回
// 「1」「2」选）。
type ran struct {
	reply     string
	outcome   string
	component int64
	choices   []int64
}

func reply(text, outcome string) ran { return ran{reply: text, outcome: outcome} }

// run 按发问人此刻的权限执行一条（已经校验过的）指令。
func (s *Service) run(ctx context.Context, v *iam.Viewer, cmd Command, at time.Time) (ran, error) {
	today := dayOf(at)
	switch cmd.Kind {
	case KindHelp:
		return reply(s.helpText(ctx, v)+s.channelNote(ctx), OutcomeOK), nil
	case KindToday, KindPeriod, KindFlow, KindAccount, KindItem, KindRank:
		if v.Scope(incomeFamily) == perm.ScopeNone {
			return reply(TextForbidden, OutcomeForbidden), nil
		}
		if cmd.Kind == KindRank {
			return s.rankReply(ctx, v, cmd, today)
		}
		return s.flowReply(ctx, v, cmd, today)
	case KindWorks:
		if !v.Has(worksNode) {
			return reply(TextForbidden, OutcomeForbidden), nil
		}
		return s.worksReply(ctx, cmd, today)
	case KindPending:
		if !s.seesPending(v) {
			return reply(TextForbidden, OutcomeForbidden), nil
		}
		text, outcome, err := s.pendingReply(ctx, v, today)
		return reply(text, outcome), err
	case KindSync:
		if !v.Has("sync.manage") {
			return reply(TextForbidden, OutcomeForbidden), nil
		}
		text, outcome, err := s.syncReply(ctx, today)
		return reply(text, outcome), err
	}
	return reply(TextUnknown, OutcomeUnknown), nil
}

// available 是这个人现在能用的指令名，按帮助里的顺序。
func (s *Service) available(v *iam.Viewer) []string {
	var out []string
	if v.Scope(incomeFamily) != perm.ScopeNone {
		out = append(out, "今日流水", "本期流水", "流水", "账号流水", "组件流水", "排行")
	}
	if v.Has(worksNode) {
		out = append(out, "作品状态")
	}
	if s.seesPending(v) {
		out = append(out, "待处理事项")
	}
	if v.Has("sync.manage") {
		out = append(out, "拉取状态")
	}
	return out
}

// seesPending：至少能看待处理事项里的一类（settings.notify 看程序错误和 QQ 渠道待核的条数）。
func (s *Service) seesPending(v *iam.Viewer) bool {
	return v.Perms.HasAny(pendingNodes...) || v.Has("settings.notify")
}

// usage 是帮助里每条指令带参数的写法。
var usage = map[string]string{
	"流水": "流水 时间", "账号流水": "账号流水 账号名 时间", "组件流水": "组件流水 组件 时间",
	"排行": "排行 时间 前N", "作品状态": "作品状态 组件或状态",
}

// helpText 是帮助的回复（两三行）：这个人现在能用的指令（带参数的写法）；能查流水的再写时间的写法；识别器在用时再写一句
// 直接问的例子。
func (s *Service) helpText(ctx context.Context, v *iam.Viewer) string {
	names := s.available(v)
	if len(names) == 0 {
		return TextNoCommands
	}
	shown := make([]string, 0, len(names))
	for _, n := range names {
		if u, ok := usage[n]; ok {
			n = u
		}
		shown = append(shown, n)
	}
	lines := []string{"可用指令" + sep + strings.Join(shown, listSep)}
	if slices.Contains(names, "流水") {
		lines = append(lines, TextHelpSpans)
	}
	if s.recognizerActive(ctx) {
		lines = append(lines, TextHelpAsk)
	}
	return strings.Join(lines, "\n")
}

// memberOf 是账号绑定的成员；没绑定、或者编号不是正数时为 nil（同 HTTP 层的 boundMember：账本用 0 表示不限成员）。
func memberOf(v *iam.Viewer) *int64 {
	if v.MemberID == nil || *v.MemberID <= 0 {
		return nil
	}
	return v.MemberID
}

// flowComponents 是发问人能看流水的组件，每个只留要拉流水的平台（跳过拉取的不算；一个平台都不剩的组件不要），按组件编号。
// 同 HTTP 层 /api/flow/* 的 selectFlow：能看全部的看全部，只能看自己的按 catalog.VisibleComponentIDs（今天的分成、负责、
// 单独授权）。没有流水权限的什么都没有。
func (s *Service) flowComponents(ctx context.Context, v *iam.Viewer, today bjtime.Day) ([]catalog.Component, error) {
	var visible map[int64]bool
	switch v.Scope(incomeFamily) {
	case perm.ScopeNone:
		return nil, nil
	case perm.ScopeOwn:
		var err error
		if visible, err = s.deps.Catalog.VisibleComponentIDs(ctx, v.UserID, memberOf(v), today); err != nil {
			return nil, err
		}
		if len(visible) == 0 {
			return nil, nil
		}
	}
	all, err := s.deps.Catalog.ListComponents(ctx)
	if err != nil {
		return nil, err
	}
	var out []catalog.Component
	for _, c := range all {
		if visible != nil && !visible[c.ID] {
			continue
		}
		var platforms []catalog.Listing
		for _, l := range c.Platforms {
			if !l.SkipSync {
				platforms = append(platforms, l)
			}
		}
		if len(platforms) == 0 {
			continue
		}
		c.Platforms = platforms
		out = append(out, c)
	}
	return out, nil
}

// askableComponents 是交给识别器的组件：能看流水的（flowComponents），加上有 items.view 时的全部组件（作品状态问得到的），
// 按组件编号、不重复。
func (s *Service) askableComponents(ctx context.Context, v *iam.Viewer, today bjtime.Day) ([]catalog.Component, error) {
	if v.Has(worksNode) {
		return s.deps.Catalog.ListComponents(ctx)
	}
	return s.flowComponents(ctx, v, today)
}

// ambiguous 是组件重名时的回复：最多 maxChoices 个可见的短选项（带序号，回序号就选中，见 followup.go），提示怎么发。
func ambiguous(matched []catalog.Component, command string) ran {
	shown := matched[:min(len(matched), maxChoices)]
	parts := make([]string, 0, len(shown))
	ids := make([]int64, 0, len(shown))
	for i, c := range shown {
		parts = append(parts, strconv.Itoa(i+1)+". #"+strconv.FormatInt(c.ID, 10)+" "+componentName(c))
		ids = append(ids, c.ID)
	}
	return ran{reply: "重名" + sep + strings.Join(parts, listSep) + "；回序号选一个，或发「" + command + " #编号」", outcome: OutcomeAmbiguous,
		choices: ids}
}

// flowSpan 是一条流水指令实际看的时间段：今日流水是今天，本期流水是本期，别的照指令（空 = 今天）。
func flowSpan(cmd Command) Span {
	switch cmd.Kind {
	case KindToday:
		return SpanToday
	case KindPeriod:
		return SpanPeriod
	}
	if cmd.Span == "" {
		return SpanToday
	}
	return cmd.Span
}

// flowHead 是流水回复的开头：指定账号或组件时是"名称｜起止"；今天是"今日流水 MM-DD"，本期、上期是"本期 起止"、"上期 起止"，
// 别的是"流水 起止"。今日流水、本期流水的回复和流水 今天、流水 本期一样。
func flowHead(cmd Command, sp Span, w dayRange, today bjtime.Day, name string) string {
	switch {
	case cmd.Kind == KindItem || cmd.Kind == KindAccount:
		return name + sep + rangeText(w, today)
	case sp == SpanToday:
		return "今日流水 " + rangeText(w, today)
	case w.prefix != "":
		return rangeText(w, today)
	}
	return "流水 " + rangeText(w, today)
}

// flowReply 回答今日流水、本期流水、流水、账号流水、组件流水：起止永远写出来；按天的每天一行（最多 MaxDailyDays 天）。组件重名时先把
// 时间、按天校验完再回短选项（不让人先选了组件才知道时间写得不对）。
func (s *Service) flowReply(ctx context.Context, v *iam.Viewer, cmd Command, today bjtime.Day) (ran, error) {
	comps, err := s.flowComponents(ctx, v, today)
	if err != nil {
		return ran{}, err
	}
	var out ran
	var name string
	var matched []catalog.Component
	if cmd.Kind == KindItem {
		if matched = match(comps, cmd.Component); len(matched) == 0 {
			return reply(TextNoItem, OutcomeNoVisible), nil
		}
		if len(matched) == 1 {
			comps, name, out.component = matched, componentName(matched[0]), matched[0].ID
		}
	}
	sp := flowSpan(cmd)
	w, problem, outcome, err := s.spanRange(ctx, sp, today)
	if err != nil || problem != "" {
		out.reply, out.outcome = problem, outcome
		return out, err
	}
	if cmd.Daily && w.days() > MaxDailyDays {
		out.reply, out.outcome = ProblemDailyTooLong, OutcomeBadArgs
		return out, nil
	}
	if len(matched) > 1 {
		return ambiguous(matched, "组件流水"), nil
	}
	groups, err := s.flowAccounts(ctx, comps, cmd.Kind == KindAccount)
	if err != nil {
		return ran{}, err
	}
	if cmd.Kind == KindAccount {
		a, ok := matchAccount(groups, cmd.Account)
		if !ok {
			return reply(TextNoAccount, OutcomeNoVisible), nil
		}
		comps = slices.DeleteFunc(comps, func(c catalog.Component) bool { return c.AccountID != a.id })
		name, groups = a.name, nil
	}
	head := flowHead(cmd, sp, w, today, name)
	if len(comps) == 0 {
		out.reply, out.outcome = head+sep+TextNoVisible, OutcomeNoVisible
		return out, nil
	}
	data, err := s.loadListingFlows(ctx, comps, w, today)
	if err != nil {
		return ran{}, err
	}
	totals, err := data.sum(data.ids)
	if err != nil {
		return ran{}, err
	}
	cov := data.coverageOf(data.ids)
	var daily string
	if cmd.Daily {
		daily, err = s.dailyLines(ctx, data.ids, w, cov, today)
		if err != nil {
			return ran{}, err
		}
	}
	lines := make([]string, 0, len(groups))
	for _, a := range groups {
		t, err := data.sum(a.ids)
		if err != nil {
			return ran{}, err
		}
		lines = append(lines, flowText(a.name, t, data.coverageOf(a.ids), today))
	}
	out.reply = flowReplyText(head, totals, cov, today, lines, daily)
	out.outcome = OutcomeOK
	return out, nil
}

// 合计和各账号小计共用可见平台的两份查询结果，避免逐个账号重查时恰逢后台拉到新订单。
type listingFlows struct {
	ids      []int64
	vanished map[int64]bjtime.Day
	sums     map[int64]flow.Totals
	fetched  map[int64]flow.RangeFetch
}

func (s *Service) loadListingFlows(ctx context.Context, comps []catalog.Component, w dayRange, today bjtime.Day) (*listingFlows, error) {
	data := &listingFlows{vanished: map[int64]bjtime.Day{}}
	for _, c := range comps {
		for _, l := range c.Platforms {
			data.ids = append(data.ids, l.ID)
			if l.MissingSince != nil {
				data.vanished[l.ID] = dayOf(time.Unix(*l.MissingSince, 0))
			}
		}
	}
	var err error
	data.sums, err = s.deps.Flow.SumListings(ctx, data.ids, w.from, w.to)
	if err != nil {
		if ledger.IsSQLOverflow(err) {
			return nil, ledger.ErrOverflow()
		}
		return nil, err
	}
	data.fetched, err = s.deps.Flow.FetchedRange(ctx, data.ids, w.from, w.to, today)
	return data, err
}

func (data *listingFlows) sum(ids []int64) (flow.Totals, error) {
	var total flow.Totals
	for _, id := range ids {
		var ok bool
		if total, ok = ledger.AddTotalsChecked(total, data.sums[id]); !ok {
			return total, ledger.ErrOverflow()
		}
	}
	return total, nil
}

// coverageOf 按选中的平台单独取最早的拉取时刻、按天去重争议。已消失的平台从消失那天起不再算缺。
func (data *listingFlows) coverageOf(ids []int64) coverage {
	cov := coverage{missingDays: map[bjtime.Day]int{}, listings: len(ids)}
	disputed := map[bjtime.Day]bool{}
	for _, id := range ids {
		f := data.fetched[id]
		cov.rows += f.Rows
		for _, d := range f.Missing {
			if gone, ok := data.vanished[id]; !ok || d < gone {
				cov.missing++
				cov.missingDays[d]++
			}
		}
		for _, d := range f.Disputed {
			disputed[d] = true
		}
		if f.TodayAt > 0 && (cov.todayAt == 0 || f.TodayAt < cov.todayAt) {
			cov.todayAt = f.TodayAt
		}
	}
	cov.disputed = len(disputed)
	return cov
}

type flowAccount struct {
	id   int64
	name string
	ids  []int64
}

// flowAccounts 只用网易账号目录取显示名和顺序。哪些账号和平台能列，完全由 flowComponents 决定。
func (s *Service) flowAccounts(ctx context.Context, comps []catalog.Component, includeSingle bool) ([]flowAccount, error) {
	byAccount := map[int64][]int64{}
	for _, c := range comps {
		for _, l := range c.Platforms {
			byAccount[c.AccountID] = append(byAccount[c.AccountID], l.ID)
		}
	}
	if len(byAccount) == 0 || len(byAccount) == 1 && !includeSingle {
		return nil, nil
	}
	list, err := s.deps.Netease.List(ctx)
	if err != nil {
		return nil, err
	}
	groups := make([]flowAccount, 0, len(byAccount))
	counts := make(map[string]int, len(byAccount))
	for _, a := range list {
		if ids := byAccount[a.ID]; len(ids) > 0 {
			name := accountName(a.ID, a.Label)
			groups = append(groups, flowAccount{a.ID, name, ids})
			counts[name]++
			delete(byAccount, a.ID)
		}
	}
	// 库里名称唯一，但合并空白、去掉零宽字符后可能重名。
	for i, a := range groups {
		if counts[a.name] > 1 {
			groups[i].name = accountName(a.id, "")
		}
	}
	// 即使目录缺项也要列出那一份，保证各行加起来和合计一致。
	for _, id := range slices.Sorted(maps.Keys(byAccount)) {
		groups = append(groups, flowAccount{id, accountName(id, ""), byAccount[id]})
	}
	return groups, nil
}

// 编号必须带 #，避免和纯数字的账号名混淆。按群里实际显示的名字匹配，不能拿登录邮箱试探账号。
func matchAccount(groups []flowAccount, q string) (flowAccount, bool) {
	if accountNumberName.MatchString(q) {
		q = foldSpanText(strings.TrimPrefix(q, "账号 "))
	} else {
		q = notify.QQAccountLabel(q)
	}
	for _, a := range groups {
		if q == "#"+itoa(a.id) || q == a.name {
			return a, true
		}
	}
	return flowAccount{}, false
}

// dailyLines 是按天的那几行（每行前面换行）：每天的净钻石、订单、退款；那一天全部平台都没拉到的只说"未拉取"，有平台没拉到的
// 后面加"部分未拉取"。
func (s *Service) dailyLines(ctx context.Context, ids []int64, w dayRange, cov coverage, today bjtime.Day) (string, error) {
	points, err := s.deps.Flow.Daily(ctx, ids, w.from, w.to)
	if err != nil {
		if ledger.IsSQLOverflow(err) {
			return "", ledger.ErrOverflow()
		}
		return "", err
	}
	var b strings.Builder
	for _, p := range points {
		b.WriteString("\n" + dayLabel(p.Day, today))
		switch n := cov.missingDays[p.Day]; {
		case n > 0 && n >= cov.listings:
			b.WriteString(sep + textNotFetched)
			continue
		default:
			b.WriteString(sep + "净钻石 " + itoa(p.NetDiamonds) + sep + "订单 " + itoa(p.OrderCount) + sep + "退款 " + itoa(p.RefundCount))
			if n > 0 {
				b.WriteString(sep + textPartial)
			}
		}
	}
	return b.String(), nil
}

// rankReply 回答排行：可见范围同流水（只能看自己的只排他看得到的组件），这段时间没有流水的组件不列；默认前 DefaultTop、
// 按净钻石，相同的按另一项、再按组件名排。不写时间按本期，没有本期时按本月。
func (s *Service) rankReply(ctx context.Context, v *iam.Viewer, cmd Command, today bjtime.Day) (ran, error) {
	comps, err := s.flowComponents(ctx, v, today)
	if err != nil {
		return ran{}, err
	}
	sp := cmd.Span
	if sp == "" {
		cur, _, err := s.periodsAround(ctx, today)
		if err != nil {
			return ran{}, err
		}
		sp = SpanThisMonth
		if cur != nil {
			sp = SpanPeriod
		}
	}
	w, problem, outcome, err := s.spanRange(ctx, sp, today)
	if err != nil || problem != "" {
		return reply(problem, outcome), err
	}
	by := "按净钻石"
	if cmd.By == RankByOrders {
		by = "按订单"
	}
	head := "排行 " + rangeText(w, today) + sep + by
	if len(comps) == 0 {
		return reply(head+sep+TextNoVisible, OutcomeNoVisible), nil
	}
	data, err := s.loadListingFlows(ctx, comps, w, today)
	if err != nil {
		return ran{}, err
	}
	cov := data.coverageOf(data.ids)
	if cov.rows == 0 && cov.missing > 0 {
		return reply(head+sep+textNotFetched, OutcomeOK), nil
	}
	type row struct {
		c catalog.Component
		t flow.Totals
	}
	var rows []row
	for _, c := range comps {
		var t flow.Totals
		for _, l := range c.Platforms {
			var ok bool
			if t, ok = ledger.AddTotalsChecked(t, data.sums[l.ID]); !ok {
				return ran{}, ledger.ErrOverflow()
			}
		}
		if t.OrderCount != 0 || t.RefundCount != 0 || t.NetDiamonds != 0 || t.GrossDiamonds != 0 || t.RefundDiamonds != 0 {
			rows = append(rows, row{c, t})
		}
	}
	key := func(t flow.Totals) (int64, int64) {
		if cmd.By == RankByOrders {
			return t.OrderCount, t.NetDiamonds
		}
		return t.NetDiamonds, t.OrderCount
	}
	slices.SortStableFunc(rows, func(a, b row) int {
		a1, a2 := key(a.t)
		b1, b2 := key(b.t)
		switch {
		case a1 != b1:
			return cmpDesc(a1, b1)
		case a2 != b2:
			return cmpDesc(a2, b2)
		}
		if c := strings.Compare(componentName(a.c), componentName(b.c)); c != 0 {
			return c
		}
		return cmpDesc(b.c.ID, a.c.ID)
	})
	parts := []string{head}
	if cov.todayAt > 0 {
		parts = append(parts, "截至 "+clockText(cov.todayAt, today))
	}
	if cov.missing > 0 {
		parts = append(parts, textPartial)
	}
	if cov.disputed > 0 {
		parts = append(parts, "争议 "+strconv.Itoa(cov.disputed)+" 天")
	}
	if len(rows) == 0 {
		return reply(strings.Join(append(parts, "无流水"), sep), OutcomeOK), nil
	}
	top := cmd.Top
	if top == 0 {
		top = DefaultTop
	}
	var b strings.Builder
	b.WriteString(strings.Join(parts, sep))
	for i, r := range rows[:min(top, len(rows))] {
		b.WriteString("\n" + strconv.Itoa(i+1) + " " + componentName(r.c) + sep + "净钻石 " + itoa(r.t.NetDiamonds) + sep + "订单 " +
			itoa(r.t.OrderCount))
	}
	return reply(b.String(), OutcomeOK), nil
}

// cmpDesc 是从大到小排的比较。
func cmpDesc(a, b int64) int {
	switch {
	case a > b:
		return -1
	case a < b:
		return 1
	}
	return 0
}

// componentName 是回复里组件的名字；网易没给名字的写内部编号。
func componentName(c catalog.Component) string {
	if name := external(c.Name); name != "" {
		return name
	}
	return "#" + strconv.FormatInt(c.ID, 10)
}

// match 在 comps（已经只剩可见的）里找 q 指的组件：平台内部的组件编号（可以带 #）、19 位作品 ID（组件的主 ID 或某个平台上
// 的作品 ID，按字符串比）、名字（空白合一、英文不分大小写，整名相同）。几种都算，可能找到多个（重名、多账号同号）。
func match(comps []catalog.Component, q string) []catalog.Component {
	key := normalizeName(q)
	digits := strings.TrimLeft(key, "#＃")
	isDigits := digits != "" && strings.Trim(digits, "0123456789") == ""
	var id int64 = -1
	if isDigits && len(digits) <= 18 {
		id, _ = strconv.ParseInt(digits, 10, 64)
	}
	var out []catalog.Component
	for _, c := range comps {
		hit := c.ID == id || strings.EqualFold(normalizeName(c.Name), key)
		if !hit && isDigits && len(digits) == 19 {
			hit = c.ItemID == digits || slices.ContainsFunc(c.Platforms, func(l catalog.Listing) bool { return l.ItemID == digits })
		}
		if hit {
			out = append(out, c)
		}
	}
	return out
}

// pendingReply 回答待处理事项：各类的件数，每一类只在发问人有对应权限时出现（同 /api/overview/todos 的分支和顺序），只是不列
// 结算期的"到账未录"：群里只提醒网易出了新的结算单（负责人 2026-12-10 定，见 notify 的 spec.retired），总览里照旧有。
// 件数同总览面板的条数（网易账号一个一条、结算期一个一条、"组件 × 平台"一个一条、成员一个一条），没设分成的按组件个数，
// QQ 渠道结果待核的按送达记录条数（同总览的 qq_review；有才写）。
func (s *Service) pendingReply(ctx context.Context, v *iam.Viewer, today bjtime.Day) (string, string, error) {
	find := &pending.Finder{Netease: s.deps.Netease, Catalog: s.deps.Catalog, Flow: s.deps.Flow, Ledger: s.deps.Ledger}
	parts := []string{"待处理"}
	add := func(label string, n int) {
		if n > 0 {
			parts = append(parts, label+" "+strconv.Itoa(n))
		}
	}
	if v.Has("settings.netease") {
		list, err := find.Accounts(ctx)
		if err != nil {
			return "", "", err
		}
		var expired, failed int
		for _, a := range list {
			if a.Kind == pending.KindAccountExpired {
				expired++
			} else {
				failed++
			}
		}
		add("登录失效", expired)
		add("检查失败", failed)
	}
	var components []catalog.Component
	if v.Has("sync.manage") || v.Has("items.manage") {
		var err error
		if components, err = s.deps.Catalog.ListComponents(ctx); err != nil {
			return "", "", err
		}
	}
	if v.Has("sync.manage") {
		failures, err := find.SyncFailures(ctx, components)
		if err != nil {
			return "", "", err
		}
		add("拉取失败", len(failures))
	}
	if v.Has("payments.manage") {
		due, err := find.PayoutsDue(ctx, today)
		if err != nil {
			return "", "", err
		}
		add("待打款", len(due))
	}
	if v.Has("items.manage") {
		ids, err := find.SharesMissing(ctx, components, today)
		if err != nil {
			return "", "", err
		}
		add("未设分成", len(ids))
	}
	if v.Has("settings.notify") {
		if s.deps.Faults != nil {
			add("程序错误", len(s.deps.Faults()))
		}
		n, err := notify.QQReviewCount(ctx, s.deps.DB)
		if err != nil {
			return "", "", err
		}
		add("QQ 待核", n)
	}
	if len(parts) == 1 {
		parts = append(parts, "无")
	}
	return strings.Join(parts, sep), OutcomeOK, nil
}

// syncReply 回答拉取状态（sync.manage）：还在定时拉取的"组件 × 平台"（pending.PulledSold：不跳过拉取、还在网易作品列表里、
// 上过架或卖过、账号没停用）的最近一次成功、其中最旧的一次成功（数据至少截至那时）、正在失败的项数、最近 62 天有缺口和有
// 争议的项数（同 /api/sync/states）、从没成功过的项数。不带错误原文、邮箱、账号名。
func (s *Service) syncReply(ctx context.Context, today bjtime.Day) (string, string, error) {
	find := &pending.Finder{Netease: s.deps.Netease, Catalog: s.deps.Catalog, Flow: s.deps.Flow, Ledger: s.deps.Ledger}
	components, err := s.deps.Catalog.ListComponents(ctx)
	if err != nil {
		return "", "", err
	}
	accounts, err := s.deps.Netease.List(ctx)
	if err != nil {
		return "", "", err
	}
	sold, err := find.SoldNeverListed(ctx, components)
	if err != nil {
		return "", "", err
	}
	pulled := pending.PulledSold(components, pending.Inactive(accounts), sold)
	if len(pulled) == 0 {
		return "拉取" + sep + "无拉取对象", OutcomeOK, nil
	}
	states, err := s.deps.Flow.States(ctx)
	if err != nil {
		return "", "", err
	}
	ids := make([]int64, 0, len(pulled))
	for id := range pulled {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	cov, err := s.deps.Flow.RecentCoverageDisputesApart(ctx, ids, today)
	if err != nil {
		return "", "", err
	}
	var latest, oldest int64
	var failing, never, gaps, disputes int
	for _, id := range ids {
		st := states[id]
		switch {
		case st.LastSuccessAt == 0:
			never++
		default:
			latest = max(latest, st.LastSuccessAt)
			if oldest == 0 || st.LastSuccessAt < oldest {
				oldest = st.LastSuccessAt
			}
		}
		if st.Failures > 0 {
			failing++
		}
		if cov[id].MissingDays > 0 {
			gaps++
		}
		if cov[id].DisputedDays > 0 {
			disputes++
		}
	}
	parts := []string{"拉取"}
	if latest > 0 {
		parts = append(parts, "最近成功 "+clockText(latest, today))
		if oldest < latest {
			parts = append(parts, "截至 "+clockText(oldest, today))
		}
	}
	parts = append(parts, "失败 "+strconv.Itoa(failing)+" 项")
	if gaps > 0 {
		parts = append(parts, "缺口 "+strconv.Itoa(gaps)+" 项")
	}
	if disputes > 0 {
		parts = append(parts, "争议 "+strconv.Itoa(disputes)+" 项")
	}
	if never > 0 {
		parts = append(parts, "未拉过 "+strconv.Itoa(never)+" 项")
	}
	return strings.Join(parts, sep), OutcomeOK, nil
}
