package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"arris/internal/notify"
)

// newTodoEnv 在结算环境上（newBalanceEnv：乙、丙该打款了）造出各类待处理事项：
//
//   - 2026-11 已经结束，只录了账号 1 手机版：账号 1 电脑版、账号 2、账号 3 有流水没录到账；
//     2026-10 没有任何流水；2027-01（2026-12-23 至 2027-01-22）还没结束，有流水也不催；
//   - 拉取：齿轮工坊手机版连续失败 2 次、旅行背包手机版 2 次——要报；齿轮工坊电脑版只失败 1 次；
//     账号 1 的没登记的作品失败 5 次但设成了跳过拉取，田园厨房失败 3 次但已从网易作品列表里消失，
//     星辉矿业失败 4 次但账号 3 停用了——都不报；
//   - 分成比例：账号 2、账号 3 的没登记的作品有流水没比例；新加的"未来作品"有流水、比例 2027-02-01 才生效；
//     新加的"新作品"没有流水（不报）；账号 1 的没登记的作品设成了跳过拉取，库里已有的流水照算（结算里也照算，报）。
func newTodoEnv(t *testing.T) *settleEnv {
	e := newBalanceEnv(t)
	// newBalanceEnv 把 2026-11 三笔都录了：清掉两笔，只留账号 1 手机版。
	nov := e.periods(e.c)[0]
	e.setBank(e.c, nov.ID, "账号 1", "pc", nil)
	e.setBank(e.c, nov.ID, "账号 2", "pe", nil)
	e.createPeriod(e.c, 2026, 10)
	e.addFlow(e.component["账号 1/齿轮工坊"], "pe", "2027-01-10", 1, 300, 0)
	e.createPeriod(e.c, 2027, 1)

	state := func(key, platform string, failures int, lastError string) {
		t.Helper()
		if _, err := e.conn.Exec(`INSERT INTO sync_state (listing_id, last_attempt_at, last_error, failures) VALUES (?, ?, ?, ?)`,
			e.listingID(e.component[key], platform), 1_799_999_000+failures, lastError, failures); err != nil {
			t.Fatal(err)
		}
	}
	state("账号 1/齿轮工坊", "pe", 2, "网易接口超时")
	state("账号 1/齿轮工坊", "pc", 1, "网易接口超时")
	state("账号 2/旅行背包", "pe", 2, "429 请求太频繁")
	state("账号 1/没登记的作品", "pe", 5, "x")
	state("账号 2/田园厨房", "pe", 3, "x")
	state("账号 3/星辉矿业", "pe", 4, "x")
	if err := e.cat.SetSkipSync(e.ctx, e.component["账号 1/没登记的作品"], "pe", true); err != nil {
		t.Fatal(err)
	}
	if _, err := e.conn.Exec(`UPDATE listings SET missing_since = 1 WHERE id = ?`, e.listingID(e.component["账号 2/田园厨房"], "pe")); err != nil {
		t.Fatal(err)
	}
	if _, err := e.conn.Exec(`UPDATE netease_accounts SET is_active = 0 WHERE id = ?`, e.acct["账号 3"]); err != nil {
		t.Fatal(err)
	}

	e.component["账号 1/未来作品"] = e.addComponent(e.acct["账号 1"], "4600000000000000098", "未来作品", "pe")
	e.addFlow(e.component["账号 1/未来作品"], "pe", "2027-01-02", 1, 5_000, 0)
	e.setShares(e.component["账号 1/未来作品"], "2027-02-01", e.share("甲", 10000))
	e.component["账号 2/新作品"] = e.addComponent(e.acct["账号 2"], "4600000000000000099", "新作品", "pe")
	return e
}

func todosOf(t *testing.T, c *client) []todoView {
	t.Helper()
	var todos []todoView
	c.get("/api/overview/todos").wantStatus(http.StatusOK).decode(&todos)
	return todos
}

func kindsOf(todos []todoView) string {
	var kinds []string
	for _, td := range todos {
		kinds = append(kinds, td.Kind)
	}
	return strings.Join(kinds, " ")
}

func TestTodos(t *testing.T) {
	e := newTodoEnv(t)
	r := e.c.get("/api/overview/todos").wantStatus(http.StatusOK)
	var raw []json.RawMessage
	r.decode(&raw)
	var todos []todoView
	r.decode(&todos)
	if kindsOf(todos) != "bank_missing sync_failed sync_failed payout_due payout_due shares_missing" {
		t.Fatalf("管理员看到全部四类：%s", r.body)
	}

	nov := todos[0]
	if nov.PeriodLabel != "2026-11" || strings.Join(nov.AccountLabels, "、") != "账号 1 PC、账号 2、账号 3" || nov.PeriodID == 0 {
		t.Fatalf("到账待录入（账号 1 有两个平台，带上平台）：%+v", nov)
	}
	wantKeys(t, "bank_missing", raw[0], "kind", "period_id", "period_label", "account_labels")

	gear, bag := todos[1], todos[2]
	if gear.ComponentID != e.component["账号 1/齿轮工坊"] || gear.ComponentName != "齿轮工坊" || gear.ItemID != "4600000000000000001" ||
		gear.Platform != "pe" || gear.Failures != 2 || gear.LastError != "网易接口超时" || gear.LastAttemptAt != 1_799_999_002 {
		t.Fatalf("齿轮工坊拉取失败：%+v", gear)
	}
	if bag.ComponentID != e.component["账号 2/旅行背包"] || bag.LastError != "429 请求太频繁" {
		t.Fatalf("旅行背包拉取失败：%+v", bag)
	}
	wantKeys(t, "sync_failed", raw[1], "kind", "component_id", "component_name", "item_id", "platform", "failures", "last_error",
		"last_attempt_at")

	walter, sm := todos[3], todos[4]
	if walter.MemberID != memberWalter || walter.MemberName != "小明" || walter.NextDeadline != "2027-01-09" || walter.DaysLeft != -6 {
		t.Fatalf("小明已过期 6 天：%+v", walter)
	}
	if sm.MemberID != memberSM || sm.NextDeadline != "" || sm.DaysLeft != 0 {
		t.Fatalf("司马某从没打过款：%+v", sm)
	}
	wantKeys(t, "payout_due", raw[3], "kind", "member_id", "member_name", "next_deadline", "days_left")
	if !strings.Contains(string(raw[4]), `"next_deadline":""`) || !strings.Contains(string(raw[4]), `"days_left":0`) {
		t.Fatalf("空的截止日、0 天也要给出：%s", raw[4])
	}

	if fmt.Sprint(todos[5].ComponentIDs) != fmt.Sprint([]int64{e.component["账号 1/没登记的作品"], e.component["账号 2/没登记的作品"],
		e.component["账号 3/没登记的作品"], e.component["账号 1/未来作品"]}) {
		t.Fatalf("没有分成比例的组件：%+v", todos[5])
	}
	wantKeys(t, "shares_missing", raw[5], "kind", "component_ids")

	// 录齐了到账、拉取恢复了、设了比例：对应的那一类就没有了。
	e.setBank(e.c, nov.PeriodID, "账号 1", "pc", 1)
	e.setBank(e.c, nov.PeriodID, "账号 2", "pe", 1)
	e.setBank(e.c, nov.PeriodID, "账号 3", "pe", 1)
	if _, err := e.conn.Exec(`UPDATE sync_state SET failures = 0`); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"账号 1/没登记的作品", "账号 2/没登记的作品", "账号 3/没登记的作品"} {
		e.setShares(e.component[key], "2026-01-01", e.share("丁", 10000))
	}
	e.setShares(e.component["账号 1/未来作品"], "2027-01-15", e.share("丁", 10000)) // 今天起生效
	// b53：录了到账还没算的期是"待计算"；比例往回填到了已经算过的期里，是"分成设置在计算之后变了"。
	if got := kindsOf(todosOf(t, e.c)); got != "period_uncalculated shares_changed payout_due payout_due" {
		t.Fatalf("处理完以后：%s", got)
	}
}

// 网易账号这一类：启用中的账号登录已失效、出错的各一条，排在最前，状态和原因来自账号管理器；要 settings.netease。
func TestAccountTodos(t *testing.T) {
	e := newAdminEnv(t)
	ok := e.addAccount("正常", 0)
	expired := e.addAccount("失效", 1)
	broken := e.addAccount("出错", 2)
	off := e.addAccount("停用的失效账号", 3)
	none := e.addAccount("还没登录", 4)
	e.setAccount(expired, "session_state = 'expired', last_error = '网易登录已失效，自动重新登录失败：网易账号或密码错误', last_error_at = 1799990000")
	e.setAccount(broken, "session_state = 'error', last_error = '连接网易开发者平台失败：请求超时', last_error_at = 1799991000")
	e.setAccount(off, "session_state = 'expired', is_active = 0, last_error = 'x', last_error_at = 1")
	e.setAccount(none, "session_state = 'none'")
	_ = ok

	r := e.c.get("/api/overview/todos").wantStatus(http.StatusOK)
	var todos []todoView
	r.decode(&todos)
	var raw []json.RawMessage
	r.decode(&raw)
	if kindsOf(todos) != "account_expired account_error" {
		t.Fatalf("账号这一类：%s", r.body)
	}
	if todos[0].AccountID != expired || todos[0].AccountLabel != "失效" || todos[0].LastError != "网易登录已失效，自动重新登录失败：网易账号或密码错误" ||
		todos[0].LastErrorAt == nil || *todos[0].LastErrorAt != 1799990000 {
		t.Fatalf("失效：%+v", todos[0])
	}
	if todos[1].AccountID != broken || todos[1].LastError != "连接网易开发者平台失败：请求超时" {
		t.Fatalf("出错：%+v", todos[1])
	}
	wantKeys(t, "account_expired", raw[0], "kind", "account_id", "account_label", "last_error", "last_error_at")
	wantKeys(t, "account_error", raw[1], "kind", "account_id", "account_label", "last_error", "last_error_at")

	// 只有 settings.netease 的看得到这一类；有别的权限、没有它的看不到。
	e.makeRole("netease-only", "settings.netease")
	keeper := e.loggedIn(e.makeUser("keeper", userOpts{roles: []string{"netease-only"}, totp: true}))
	if got := kindsOf(todosOf(t, keeper)); got != "account_expired account_error" {
		t.Fatalf("只有 settings.netease：%s", got)
	}
	e.makeRole("everything-else", "income.manage", "sync.manage", "payments.manage", "items.manage")
	other := e.loggedIn(e.makeUser("other", userOpts{roles: []string{"everything-else"}, totp: true}))
	if got := kindsOf(todosOf(t, other)); strings.Contains(got, "account") {
		t.Fatalf("没有 settings.netease：%s", got)
	}

	// 恢复正常就没有了。
	e.setAccount(expired, "session_state = 'ok', last_error = NULL, last_error_at = NULL")
	e.setAccount(broken, "session_state = 'ok'")
	if got := kindsOf(todosOf(t, e.c)); got != "" {
		t.Fatalf("都正常了：%s", got)
	}
}

// 通知后台连续出了程序错误：排在最后，一处一条（哪一处、连续几次、第一次的时间）；只给 settings.notify（通知的"系统问题"
// 平台里只有通知设置页看得到）。好了就没有了。
func TestProgramFaultTodos(t *testing.T) {
	e := newAdminEnv(t)
	if got := kindsOf(todosOf(t, e.c)); got != "" {
		t.Fatalf("没有程序错误：%s", got)
	}
	e.notes.setFaults([]notify.Fault{{Where: "读网易：看站内消息", Count: 3, Since: 1_799_990_000}, {Where: "对照数据", Count: 5, Since: 1_799_990_100}})
	r := e.c.get("/api/overview/todos").wantStatus(http.StatusOK)
	var todos []todoView
	r.decode(&todos)
	var raw []json.RawMessage
	r.decode(&raw)
	if kindsOf(todos) != "program_fault program_fault" || todos[0].Where != "读网易：看站内消息" || todos[0].Failures != 3 ||
		todos[0].Since != 1_799_990_000 || todos[1].Where != "对照数据" {
		t.Fatalf("程序错误：%s", r.body)
	}
	wantKeys(t, "program_fault", raw[0], "kind", "where", "failures", "since")

	e.makeRole("notify-only", "settings.notify")
	keeper := e.loggedIn(e.makeUser("keeper", userOpts{roles: []string{"notify-only"}, totp: true}))
	if got := kindsOf(todosOf(t, keeper)); got != "program_fault program_fault" {
		t.Fatalf("只有 settings.notify：%s", got)
	}
	e.makeRole("everything-else", "settings.netease", "income.manage", "sync.manage", "payments.manage", "items.manage")
	other := e.loggedIn(e.makeUser("other", userOpts{roles: []string{"everything-else"}, totp: true}))
	if got := kindsOf(todosOf(t, other)); strings.Contains(got, "program_fault") {
		t.Fatalf("没有 settings.notify：%s", got)
	}
	e.notes.setFaults([]notify.Fault{})
	if got := kindsOf(todosOf(t, e.c)); got != "" {
		t.Fatalf("好了：%s", got)
	}
}

// 电脑版那一行拉取失败时，给的是电脑版自己的作品 ID（拿去网易查它用的那个），不是组件的主 ID。
func TestSyncFailedTodoShowsThePlatformsOwnItemID(t *testing.T) {
	e := newAdminEnv(t)
	acct := e.addAccount("账号 1", 0)
	const pe, pc = "4620000000000001375", "4620000000000009375"
	id := e.addMergedComponent(acct, pe, pc, "齿轮工坊")
	if _, err := e.conn.Exec(`INSERT INTO sync_state (listing_id, last_attempt_at, last_error, failures) VALUES (?, 1799999000, '网易接口超时', 3)`,
		e.listingID(id, "pc")); err != nil {
		t.Fatal(err)
	}
	todos := todosOf(t, e.c)
	if len(todos) != 1 || todos[0].Kind != "sync_failed" || todos[0].ComponentID != id || todos[0].Platform != "pc" || todos[0].ItemID != pc {
		t.Fatalf("电脑版拉取失败：%+v", todos)
	}
}

// 每一类只给有权处理它的人。
func TestTodosFollowPermissions(t *testing.T) {
	e := newTodoEnv(t)
	cashier := e.loggedIn(e.makeUser("cashier", userOpts{roles: []string{"finance"}, totp: true}))
	if got := kindsOf(todosOf(t, cashier)); got != "bank_missing sync_failed sync_failed payout_due payout_due" {
		t.Fatalf("财务（没有 items.manage）：%s", got)
	}
	for name, want := range map[string]string{
		"income.manage":   "bank_missing",
		"sync.manage":     "sync_failed sync_failed",
		"payments.manage": "payout_due payout_due",
		"items.manage":    "shares_missing",
	} {
		e.makeRole("only-"+name, name)
		u := e.loggedIn(e.makeUser("u-"+strings.ReplaceAll(name, ".", "-"), userOpts{roles: []string{"only-" + name}, totp: true}))
		if got := kindsOf(todosOf(t, u)); got != want {
			t.Errorf("只有 %s：%s, want %s", name, got, want)
		}
	}
	// 能看但不能处理的、成员、一个权限都没有的：空列表。
	for _, u := range []*testUser{
		e.makeUser("viewer", userOpts{roles: []string{"viewer"}}),
		e.makeUser("walter", userOpts{roles: []string{"member"}, member: memberWalter}),
		e.makeUser("nobody", userOpts{}),
	} {
		if r := e.loggedIn(u).get("/api/overview/todos").wantStatus(http.StatusOK); string(r.body) != "[]\n" {
			t.Errorf("%s：%s", u.Username, r.body)
		}
	}
	// 还没改初始密码的受限会话不行。
	fresh := e.loggedIn(e.makeUser("fresh", userOpts{mustChange: true}))
	fresh.get("/api/overview/todos").wantError(http.StatusForbidden, "password_change_required")
}
