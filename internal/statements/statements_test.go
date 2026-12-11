package statements

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"arris/internal/db"
	"arris/internal/db/dbtest"
	"arris/internal/netease"
)

// 测试数据全是编的数。

type call struct {
	account  int64
	platform string
	withPay  bool
}

type auditRow struct {
	action, target string
	detail         any
}

type env struct {
	t         *testing.T
	ctx       context.Context
	conn      *sql.DB
	s         *Store
	now       time.Time
	mu        sync.Mutex
	replies   map[string]func() (*netease.StatementList, error) // 平台 → 回复
	calls     []call
	events    []Event
	audits    []auditRow
	hang      bool
	notifyErr error
}

func newEnv(t *testing.T) *env {
	t.Helper()
	// 北京时间 2027-01-03 16:00：离每月 10 日起等上个月结算单的日子（monthly.go）还有几天，这里的测试按平常的 6 小时算。
	e := &env{t: t, ctx: context.Background(), conn: dbtest.New(t), now: time.Unix(1_800_000_000-12*86400, 0),
		replies: map[string]func() (*netease.StatementList, error){}}
	if _, err := e.conn.Exec(`INSERT INTO netease_accounts (id, label, session_state, created_at, updated_at) VALUES (1, '账号 1', 'ok', 0, 0),
		(2, '账号 2', 'ok', 0, 0)`); err != nil {
		t.Fatal(err)
	}
	e.s = New(e.conn)
	e.s.Now = func() time.Time { return e.now }
	e.s.Fetch = func(ctx context.Context, accountID int64, platform string, withPay bool) (*netease.StatementList, error) {
		e.mu.Lock()
		e.calls = append(e.calls, call{accountID, platform, withPay})
		reply, hang := e.replies[platform], e.hang
		e.mu.Unlock()
		if hang {
			<-ctx.Done()
			return nil, ctx.Err()
		}
		if reply == nil {
			return &netease.StatementList{Statements: []netease.Statement{}}, nil
		}
		if withPay {
			if _, err := e.conn.Exec(`UPDATE netease_accounts SET pay_type = 'company_owned' WHERE id = ?`, accountID); err != nil {
				t.Fatal(err)
			}
		}
		return reply()
	}
	e.s.Notify = func(ctx context.Context, q db.Querier, ev Event) error {
		if e.notifyErr != nil {
			return e.notifyErr
		}
		e.events = append(e.events, ev)
		return nil
	}
	e.s.Audit = func(ctx context.Context, q db.Querier, action, target string, detail any) error {
		e.audits = append(e.audits, auditRow{action, target, detail})
		return nil
	}
	return e
}

func (e *env) serve(platform string, list ...netease.Statement) {
	e.replies[platform] = func() (*netease.StatementList, error) {
		return &netease.StatementList{Statements: slices.Clone(list), Listed: len(list), Count: int64(len(list))}, nil
	}
}

func (e *env) fail(platform string, err error) {
	e.replies[platform] = func() (*netease.StatementList, error) { return nil, err }
}

func (e *env) takeCalls() []call {
	out := e.calls
	e.calls = nil
	return out
}

func stmt(id, month string, income int64) netease.Statement {
	return netease.Statement{ID: id, Month: month, IncomeFen: income, TaxFen: 0, PlayPlanFen: 1200, IncentiveFen: 300, TotalDiamond: 123456,
		Status: "applying", Type: "company_owned", OpTime: "2026-11-10 08:00:00"}
}

func (e *env) refresh(account int64) error {
	e.t.Helper()
	return e.s.RefreshStatements(e.ctx, account)
}

func (e *env) due(account int64) bool {
	e.t.Helper()
	d, err := e.s.StatementsDue(e.ctx, account, e.now)
	if err != nil {
		e.t.Fatal(err)
	}
	return d
}

// 第一次读成功的那一批是底数、不通知；之后第一次出现的才通知，不带金额；按网易的编号更新：状态变了只更新，金额变了记审计（详情写
// 变了哪几项，不写金额）；网易不再列出的不删。账号还没记下结算类型时第一个平台的那次调用顺带读它。
func TestStoreBaselineNotifyAndUpdate(t *testing.T) {
	e := newEnv(t)
	e.serve("pe", stmt("aa01", "2026-09", 1_000_00), stmt("aa02", "2026-10", 2_000_00))
	e.serve("pc", stmt("bb01", "2026-10", 50_00))
	if !e.due(1) {
		t.Fatal("没读过应到期")
	}
	if err := e.refresh(1); err != nil {
		t.Fatal(err)
	}
	if c := e.takeCalls(); !slices.Equal(c, []call{{1, "pe", true}, {1, "pc", false}}) {
		t.Fatalf("%+v", c)
	}
	if len(e.events) != 0 || len(e.audits) != 0 {
		t.Fatalf("底数不通知：%+v %+v", e.events, e.audits)
	}
	rows, err := ListIn(e.ctx, e.conn, Filter{AccountID: 1})
	if err != nil || len(rows) != 3 || rows[0].Platform != "pe" || rows[0].Statement.Month != "2026-10" || rows[0].Statement.IncomeFen != 2_000_00 ||
		rows[2].Platform != "pc" || rows[0].FirstSeenAt != e.now.Unix() {
		t.Fatalf("%+v %v", rows, err)
	}
	if e.due(1) {
		t.Fatal("刚读过不该到期")
	}

	// 6 小时后：新出一张、旧的一张状态变了、另一张金额变了、pc 那张网易不再列出。
	e.now = e.now.Add(MaxAge)
	if !e.due(1) {
		t.Fatal("6 小时后应到期")
	}
	changed := stmt("aa01", "2026-09", 1_000_00)
	changed.Status = "pay_success"
	moved := stmt("aa02", "2026-10", 2_100_00)
	moved.TaxFen = 5
	e.serve("pe", changed, moved, stmt("aa03", "2026-11", 3_000_00))
	e.serve("pc")
	if err := e.refresh(1); err != nil {
		t.Fatal(err)
	}
	if c := e.takeCalls(); !slices.Equal(c, []call{{1, "pe", false}, {1, "pc", false}}) {
		t.Fatalf("已记下结算类型，不再读：%+v", c)
	}
	if len(e.events) != 1 || e.events[0] != (Event{StatementID: e.events[0].StatementID, AccountID: 1, AccountLabel: "账号 1", Platform: "pe",
		Month: "2026-11"}) || e.events[0].StatementID == 0 {
		t.Fatalf("通知：%+v", e.events)
	}
	if len(e.audits) != 1 || e.audits[0].action != "income.statement_changed" || e.audits[0].target != "1/pe/2026-10" {
		t.Fatalf("审计：%+v", e.audits)
	}
	raw, _ := json.Marshal(e.audits[0].detail)
	if !strings.Contains(string(raw), `"fields":["income","tax"]`) || strings.Contains(string(raw), "210000") || strings.Contains(string(raw), "2100") {
		t.Fatalf("详情只写变了哪几项、不写金额：%s", raw)
	}
	rows, _ = ListIn(e.ctx, e.conn, Filter{AccountID: 1, Platform: "pe"})
	if len(rows) != 3 || rows[2].Statement.Status != "pay_success" || rows[1].Statement.IncomeFen != 2_100_00 || rows[1].LastSeenAt != e.now.Unix() ||
		rows[1].FirstSeenAt == rows[1].LastSeenAt {
		t.Fatalf("%+v", rows)
	}
	if pc, _ := ListIn(e.ctx, e.conn, Filter{Platform: "pc"}); len(pc) != 1 || pc[0].LastSeenAt == e.now.Unix() {
		t.Fatalf("不再列出的不删：%+v", pc)
	}
	if got, _ := ListIn(e.ctx, e.conn, Filter{Months: []string{"2026-11", "2026-09"}}); len(got) != 2 {
		t.Fatalf("%+v", got)
	}

	// 新接入的账号：它第一次读到的那一批也是底数。
	e.serve("pe", stmt("cc01", "2026-10", 9))
	if err := e.refresh(2); err != nil {
		t.Fatal(err)
	}
	if len(e.events) != 1 {
		t.Fatalf("新账号的底数不通知：%+v", e.events)
	}
	if pay, err := PayTypesIn(e.ctx, e.conn); err != nil || pay[1] != "company_owned" || pay[2] != "company_owned" {
		t.Fatalf("%+v %v", pay, err)
	}
}

// 失败退避：一个平台失败不影响另一个；连续失败时 10 分钟起逐次加倍，最长 6 小时；成功清零；超时按失败记（"读取超时"），
// 调用方取消时什么都不记；失败的平台第一次读成功的那一批照样算底数。
func TestRefreshBackoffAndTimeout(t *testing.T) {
	e := newEnv(t)
	e.serve("pe", stmt("aa01", "2026-10", 100))
	e.fail("pc", errors.New("网易开发者平台请求失败（HTTP 502）"))
	if err := e.refresh(1); err == nil || !strings.Contains(err.Error(), "502") {
		t.Fatalf("%v", err)
	}
	states, err := ReadStatesIn(e.ctx, e.conn)
	if err != nil || len(states) != 2 || states[0].Platform != "pe" || states[0].Failures != 0 || states[1].Failures != 1 ||
		!strings.Contains(states[1].LastError, "502") || states[1].FirstOKAt != nil {
		t.Fatalf("%+v %v", states, err)
	}
	e.takeCalls()
	for i, wait := range []time.Duration{10 * time.Minute, 20 * time.Minute, 40 * time.Minute} {
		e.now = e.now.Add(wait - time.Second)
		if e.due(1) {
			t.Fatalf("第 %d 次失败后 %v 内不该到期", i+1, wait)
		}
		e.now = e.now.Add(time.Second)
		if !e.due(1) {
			t.Fatalf("第 %d 次失败后 %v 应到期", i+1, wait)
		}
		_ = e.refresh(1)
		if c := e.takeCalls(); !slices.Equal(c, []call{{1, "pc", false}}) {
			t.Fatalf("只读到期的平台：%+v", c)
		}
	}
	if got := retryAfter(30); got != RetryMax {
		t.Fatalf("最长 6 小时：%v", got)
	}
	// 恢复：成功清零；这一批是 pc 的底数，不通知。
	e.serve("pc", stmt("bb01", "2026-10", 7))
	e.now = e.now.Add(80 * time.Minute)
	if err := e.refresh(1); err != nil {
		t.Fatal(err)
	}
	if states, _ := ReadStatesIn(e.ctx, e.conn); states[1].Failures != 0 || states[1].LastError != "" || states[1].FirstOKAt == nil {
		t.Fatalf("%+v", states)
	}
	if len(e.events) != 0 {
		t.Fatalf("%+v", e.events)
	}

	// 超时：按失败记"读取超时"。
	e.now = e.now.Add(MaxAge)
	e.hang = true
	ctx, cancel := context.WithTimeout(e.ctx, 30*time.Millisecond)
	defer cancel()
	if err := e.s.RefreshStatements(ctx, 1); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("%v", err)
	}
	if states, _ := ReadStatesIn(e.ctx, e.conn); states[0].Failures != 1 || states[0].LastError != "读取超时" {
		t.Fatalf("%+v", states)
	}
	// 调用方取消：不记。
	ctx2, cancel2 := context.WithCancel(e.ctx)
	cancel2()
	e.now = e.now.Add(RetryMax)
	_ = e.s.RefreshStatements(ctx2, 1)
	if states, _ := ReadStatesIn(e.ctx, e.conn); states[0].Failures != 1 {
		t.Fatalf("取消时不该记：%+v", states)
	}
}

// 设定：默认按结算期、费率自动；改了记审计（详情是改了的项），和现在一样时不写；不认识的时间窗、超出范围的费率 400。
func TestSettings(t *testing.T) {
	e := newEnv(t)
	st, err := LoadSettingsIn(e.ctx, e.conn)
	if err != nil || st.Window != WindowPeriod || st.EcoPPM != nil {
		t.Fatalf("%+v %v", st, err)
	}
	ppm := int64(352_500)
	if _, err := e.conn.Exec(`INSERT INTO users (id, username, display_name, password_hash, created_at, updated_at) VALUES (7, 'frank', 'Frank', 'x', 0, 0)`); err != nil {
		t.Fatal(err)
	}
	by := int64(7)
	if err := e.s.SaveSettings(e.ctx, Settings{Window: WindowNatural, EcoPPM: &ppm}, &by); err != nil {
		t.Fatal(err)
	}
	if st, _ := LoadSettingsIn(e.ctx, e.conn); st.Window != WindowNatural || st.EcoPPM == nil || *st.EcoPPM != 352_500 {
		t.Fatalf("%+v", st)
	}
	raw, _ := json.Marshal(e.audits[0].detail)
	if len(e.audits) != 1 || e.audits[0].action != "income.estimate_settings_updated" || string(raw) != `{"eco_rate_ppm":352500,"window":"natural"}` {
		t.Fatalf("%+v %s", e.audits, raw)
	}
	if err := e.s.SaveSettings(e.ctx, Settings{Window: WindowNatural, EcoPPM: &ppm}, &by); err != nil || len(e.audits) != 1 {
		t.Fatalf("一样时不写：%v %d", err, len(e.audits))
	}
	if err := e.s.SaveSettings(e.ctx, Settings{Window: WindowNatural}, &by); err != nil || len(e.audits) != 2 {
		t.Fatal(err)
	}
	if raw, _ := json.Marshal(e.audits[1].detail); string(raw) != `{"eco_rate_ppm":null}` {
		t.Fatalf("%s", raw)
	}
	bad := int64(1_000_000)
	for _, st := range []Settings{{Window: "month"}, {Window: WindowPeriod, EcoPPM: &bad}} {
		if err := e.s.SaveSettings(e.ctx, st, nil); err == nil {
			t.Fatalf("%+v 应拒绝", st)
		}
	}
	// 存的读不懂时按默认。
	if _, err := e.conn.Exec(`UPDATE settings SET value = '{"window":"x"}' WHERE key = ?`, SettingsKey); err != nil {
		t.Fatal(err)
	}
	if st, _ := LoadSettingsIn(e.ctx, e.conn); st != DefaultSettings() {
		t.Fatalf("%+v", st)
	}
}

// 两种时间窗：M 月期（上月结算日的次日到本月结算日）和自然月。
func TestMonthRange(t *testing.T) {
	for _, c := range []struct{ month, window, from, to string }{
		{"2026-11", WindowPeriod, "2026-10-23", "2026-11-21"},
		{"2026-11", WindowNatural, "2026-11-01", "2026-11-30"},
		{"2026-01", WindowPeriod, "2025-12-23", "2026-01-22"},
		{"2028-02", WindowNatural, "2028-02-01", "2028-02-29"},
	} {
		from, to, err := MonthRange(c.month, c.window)
		if err != nil || string(from) != c.from || string(to) != c.to {
			t.Errorf("%+v：%s %s %v", c, from, to, err)
		}
	}
	if _, _, err := MonthRange("2026-13", WindowPeriod); err == nil {
		t.Fatal("月份不对应报错")
	}
	if _, _, err := MonthRange("2026-11", "x"); err == nil {
		t.Fatal("时间窗不对应报错")
	}
	if PrevMonth("2026-01", 1) != "2025-12" || PrevMonth("2026-03", 3) != "2025-12" {
		t.Fatal(PrevMonth("2026-01", 1))
	}
}

// 评审 L4：存库出错（这里是通知写不进去）和读网易失败一样记失败、退避，不会每分钟再读一次网易；什么都没存（事务回滚）。
func TestSaveFailureBacksOff(t *testing.T) {
	e := newEnv(t)
	e.serve("pe", stmt("aa01", "2026-10", 100))
	if err := e.refresh(1); err != nil { // 底数
		t.Fatal(err)
	}
	e.now = e.now.Add(MaxAge)
	e.serve("pe", stmt("aa01", "2026-10", 100), stmt("aa02", "2026-11", 200))
	e.notifyErr = errors.New("写不进通知")
	if err := e.refresh(1); err == nil || !strings.Contains(err.Error(), "保存结算单失败") {
		t.Fatalf("%v", err)
	}
	e.takeCalls()
	states, _ := ReadStatesIn(e.ctx, e.conn)
	if states[0].Platform != "pe" || states[0].Failures != 1 || !strings.Contains(states[0].LastError, "保存结算单失败") {
		t.Fatalf("%+v", states)
	}
	if rows, _ := ListIn(e.ctx, e.conn, Filter{Platform: "pe"}); len(rows) != 1 {
		t.Fatalf("存库失败时什么都不存：%+v", rows)
	}
	for range 5 { // 5 分钟里不再读网易
		e.now = e.now.Add(time.Minute)
		if e.due(1) {
			if err := e.refresh(1); err != nil && !strings.Contains(err.Error(), "保存") {
				t.Fatal(err)
			}
		}
	}
	for _, c := range e.takeCalls() {
		if c.platform == "pe" {
			t.Fatalf("退避期里又读了网易：%+v", c)
		}
	}
	e.notifyErr = nil
	e.now = e.now.Add(RetryBase)
	if err := e.refresh(1); err != nil {
		t.Fatal(err)
	}
	if len(e.events) != 1 || e.events[0].Month != "2026-11" {
		t.Fatalf("恢复后通知：%+v", e.events)
	}
}

// 评审 L5：网易说的张数比列出的多（没列全）不算读成功、不当底数、什么都不存，照常退避；第一次读成功时哪怕是空列表也是底数；网易
// 不再列出的结算单留着、标成不在了（Listed 为假），OnlyListed 只要还列着的；时钟倒退时更新不会撞约束。
func TestListedAndIncompleteLists(t *testing.T) {
	e := newEnv(t)
	e.replies["pe"] = func() (*netease.StatementList, error) {
		return &netease.StatementList{Statements: []netease.Statement{}, Listed: 0, Count: 48}, nil
	}
	if err := e.refresh(1); err == nil || !strings.Contains(err.Error(), "说有 48 张，列出 0 张") {
		t.Fatalf("%v", err)
	}
	if states, _ := ReadStatesIn(e.ctx, e.conn); states[0].FirstOKAt != nil || states[0].Failures != 1 {
		t.Fatalf("没列全不算读成功：%+v", states)
	}
	// 第一次读成功：空列表（网易确实说 0 张）也是底数。
	e.serve("pe")
	e.now = e.now.Add(RetryBase)
	if err := e.refresh(1); err != nil {
		t.Fatal(err)
	}
	if states, _ := ReadStatesIn(e.ctx, e.conn); states[0].FirstOKAt == nil {
		t.Fatalf("%+v", states)
	}
	e.now = e.now.Add(MaxAge)
	e.serve("pe", stmt("old1", "2026-10", 100), stmt("old2", "2026-11", 200))
	if err := e.refresh(1); err != nil {
		t.Fatal(err)
	}
	if len(e.events) != 2 {
		t.Fatalf("底数之后新出的都通知：%+v", e.events)
	}
	// 网易重新出了 2026-11 的结算单（新的编号），旧的那张不再列出。
	e.now = e.now.Add(MaxAge)
	e.serve("pe", stmt("old1", "2026-10", 100), stmt("new2", "2026-11", 210))
	if err := e.refresh(1); err != nil {
		t.Fatal(err)
	}
	rows, _ := ListIn(e.ctx, e.conn, Filter{Platform: "pe", Months: []string{"2026-11"}})
	if len(rows) != 2 {
		t.Fatalf("不再列出的留着：%+v", rows)
	}
	for _, r := range rows {
		if r.Listed != (r.Statement.ID == "new2") {
			t.Fatalf("%s 的 Listed：%v", r.Statement.ID, r.Listed)
		}
	}
	if listed, _ := ListIn(e.ctx, e.conn, Filter{Platform: "pe", Months: []string{"2026-11"}, OnlyListed: true}); len(listed) != 1 ||
		listed[0].Statement.ID != "new2" {
		t.Fatalf("%+v", listed)
	}
	// 时钟倒退一小时：照常更新，不撞"最近一次看到早于第一次"的约束，还列着的照样算还列着。
	e.now = e.now.Add(-time.Hour)
	if _, err := e.conn.Exec(`UPDATE netease_statement_reads SET last_ok_at = 0`); err != nil {
		t.Fatal(err)
	}
	if err := e.refresh(1); err != nil {
		t.Fatal(err)
	}
	if listed, _ := ListIn(e.ctx, e.conn, Filter{Platform: "pe", OnlyListed: true}); len(listed) != 2 {
		t.Fatalf("%+v", listed)
	}
}

// 提示：改设定在一个事务里读、合并、写，两个人各改一项不会互相覆盖。
func TestUpdateSettingsMerges(t *testing.T) {
	e := newEnv(t)
	ppm := int64(330_000)
	if _, err := e.s.UpdateSettings(e.ctx, func(st *Settings) { st.EcoPPM = &ppm }, nil); err != nil {
		t.Fatal(err)
	}
	got, err := e.s.UpdateSettings(e.ctx, func(st *Settings) { st.Window = WindowNatural }, nil)
	if err != nil || got.Window != WindowNatural || got.EcoPPM == nil || *got.EcoPPM != 330_000 {
		t.Fatalf("%+v %v", got, err)
	}
	if _, err := e.s.UpdateSettings(e.ctx, func(st *Settings) { st.Window = "x" }, nil); err == nil {
		t.Fatal("不认识的时间窗应拒绝")
	}
	if st, _ := LoadSettingsIn(e.ctx, e.conn); st.Window != WindowNatural || *st.EcoPPM != 330_000 {
		t.Fatalf("%+v", st)
	}
}

// 结算单存好之后调 AfterSave（按结算单填到账）；它出错时只记日志，不算读失败、不动退避，下次读到时再调。
func TestAfterSaveHook(t *testing.T) {
	e := newEnv(t)
	var logs strings.Builder
	e.s.Log = slog.New(slog.NewTextHandler(&logs, nil))
	calls := 0
	var fail error
	e.s.AfterSave = func(ctx context.Context) error {
		calls++
		return fail
	}
	e.serve("pe", stmt("aa01", "2026-10", 100))
	if err := e.refresh(1); err != nil || calls != 2 { // 两个平台各存一次
		t.Fatalf("%v %d", err, calls)
	}
	e.now = e.now.Add(MaxAge)
	fail = errors.New("账目出错")
	if err := e.refresh(1); err != nil || calls != 4 {
		t.Fatalf("%v %d", err, calls)
	}
	if !strings.Contains(logs.String(), "按结算单填到账失败") || !strings.Contains(logs.String(), "账目出错") {
		t.Fatalf("%s", logs.String())
	}
	states, _ := ReadStatesIn(e.ctx, e.conn)
	for _, st := range states {
		if st.Failures != 0 || st.LastError != "" {
			t.Fatalf("填到账失败不算读失败：%+v", states)
		}
	}
	// 读成功照常记下：下一次要过 MaxAge 才读，那时再填。
	if due, _ := e.s.StatementsDue(e.ctx, 1, e.now); due {
		t.Fatal("刚读成功，不该到期")
	}
	fail = nil
	e.now = e.now.Add(MaxAge)
	if err := e.refresh(1); err != nil || calls != 6 {
		t.Fatalf("%v %d", err, calls)
	}
}
