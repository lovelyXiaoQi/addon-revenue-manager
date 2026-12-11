package qqcmd

import (
	"context"
	"database/sql"
	"errors"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"arris/internal/accounts"
	"arris/internal/bjtime"
	"arris/internal/catalog"
	"arris/internal/db/dbtest"
	"arris/internal/flow"
	"arris/internal/ledger"
	"arris/internal/notify"
	"arris/internal/secret"
)

// 测试的世界（今天是北京时间 2026-12-08 10:00）：
//
//	网易账号 1（正常）、2（登录失效，启用中）
//	组件 1 风铃小径   负责人成员 1   listing 11（PE）、12（PC）
//	组件 2 月光 工坊                 listing 21（PE）      11-10 有一单（上一期 2026-11 缺到账）、连续失败 3 次
//	组件 3 雨后       负责人成员 1   listing 31（PE）
//	组件 4 雨后                      listing 41（PE）      一行流水都没有
//	组件 5 雾港       负责人成员 2   listing 51（PE）
//	组件 6 前置       负责人成员 1   listing 61（PE，跳过拉取）
//
// 本期 2026-12（11-22～12-22）已建。11-22～12-07 每个 listing（41、61 除外）每天 1 单 10 钻，都在第二天取的；今天：
// 11 三单（退一单）净 200 钻 09:20 取、12 一单 50 钻 09:50、21 五单 500 钻 09:30、31 拉过是 0（09:40）、51 两单 80 钻
// 09:35、61 九单 900 钻（跳过拉取，不算）。listing 都是 11-22 看见上架的（之前的日子不用拉）。
//
// 账号：all（财务：看全部流水、到账、拉取、打款、网易账号）、own（成员 1，只看自己的）、none（只有 members.view）、
// admin（全部权限）。

var today = bjtime.Day("2026-12-08")

// at 是今天 hh:mm 的时刻。
func at(hour, minute int) time.Time {
	return today.Start().Add(time.Duration(hour)*time.Hour + time.Duration(minute)*time.Minute)
}

type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

// fakeAccounts 是网易账号管理器的 List。
type fakeAccounts struct{ list []accounts.Account }

func (f *fakeAccounts) List(context.Context) ([]accounts.Account, error) { return f.list, nil }

// fakeRecognizer 记下被问了几次、给了什么（组件名、上一条），回答固定的指令。
type fakeRecognizer struct {
	cmd        Command
	ok         bool
	err        error
	calls      int
	components []string
	last       RecognizeInput
}

func (r *fakeRecognizer) Recognize(_ context.Context, in RecognizeInput) (Command, bool, error) {
	r.calls++
	r.components, r.last = in.Components, in
	return r.cmd, r.ok, r.err
}

type fixture struct {
	t      *testing.T
	ctx    context.Context
	conn   *sql.DB
	box    *secret.Box
	clock  *fakeClock
	svc    *Service
	faults []notify.Fault
	users  map[string]int64
	next   int // 下一个匿名编号
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	conn := dbtest.New(t)
	box, err := secret.New("qqcmd-test-secret-key-0123456789")
	if err != nil {
		t.Fatal(err)
	}
	fx := &fixture{t: t, ctx: context.Background(), conn: conn, box: box, clock: &fakeClock{t: at(10, 0)}, users: map[string]int64{}}
	cat := catalog.New(conn)
	cat.Now = fx.clock.Now
	fl := flow.NewStore(conn)
	fl.Now = fx.clock.Now
	led := ledger.NewService(conn, cat, fl)
	led.Now = fx.clock.Now
	fx.svc = New(Deps{DB: conn, Box: box, Catalog: cat, Flow: fl, Ledger: led, Now: fx.clock.Now,
		Netease: &fakeAccounts{list: []accounts.Account{
			{ID: 1, Label: "账号 1", SessionState: accounts.StateOK, IsActive: true},
			{ID: 2, Label: "账号 2", SessionState: accounts.StateExpired, IsActive: true},
		}},
		Faults: func() []notify.Fault { return fx.faults },
	})
	// 启用着的 QQ 渠道（编号 9）：帮助、待处理事项的回复不带"本群收不到通知"（那一句另有测试）。
	fx.exec(`INSERT INTO notify_channels (id, type, name, is_active, categories, created_at, updated_at) VALUES (9, 'qq', 'QQ 群', 1, '[]', 0, 0)`)
	fx.exec(`INSERT INTO members (id, name, created_at, updated_at) VALUES (1, '甲', 0, 0), (2, '乙', 0, 0)`)
	fx.exec(`INSERT INTO netease_accounts (id, label, session_state, created_at, updated_at) VALUES (1, '账号 1', 'ok', 0, 0), (2, '账号 2', 'expired', 0, 0)`)
	fx.exec(`INSERT INTO components (id, account_id, item_id, name, owner_member_id, created_at, updated_at) VALUES
		(1, 1, '4600000000000000011', '风铃小径', 1, 0, 0),
		(2, 1, '4600000000000000021', '月光 工坊', NULL, 0, 0),
		(3, 1, '4600000000000000031', '雨后', 1, 0, 0),
		(4, 1, '4600000000000000041', '雨后', NULL, 0, 0),
		(5, 1, '4600000000000000051', '雾港', 2, 0, 0),
		(6, 1, '4600000000000000061', '前置', 1, 0, 0)`)
	fx.exec(`INSERT INTO listings (id, component_id, account_id, platform, item_id, skip_sync, status, first_seen_at, last_seen_at,
		ever_listed, listed_from_day) VALUES
		(11, 1, 1, 'pe', '4600000000000000011', 0, 'online', 0, 0, 1, '2026-11-22'),
		(12, 1, 1, 'pc', '4600000000000000012', 0, 'online', 0, 0, 1, '2026-11-22'),
		(21, 2, 1, 'pe', '4600000000000000021', 0, 'online', 0, 0, 1, '2026-11-22'),
		(31, 3, 1, 'pe', '4600000000000000031', 0, 'online', 0, 0, 1, '2026-11-22'),
		(41, 4, 1, 'pe', '4600000000000000041', 0, 'online', 0, 0, 1, '2026-11-22'),
		(51, 5, 1, 'pe', '4600000000000000051', 0, 'online', 0, 0, 1, '2026-11-22'),
		(61, 6, 1, 'pe', '4600000000000000061', 1, 'online', 0, 0, 1, '2026-11-22')`)
	fx.exec(`INSERT INTO periods (year, month, start_day, end_day, settlement_day, created_at) VALUES
		(2026, 11, '2026-10-23', '2026-11-21', 21, 0), (2026, 12, '2026-11-22', '2026-12-22', 22, 0)`)
	for _, id := range []int64{11, 12, 21, 31, 51} {
		for _, d := range bjtime.Range("2026-11-22", "2026-12-07") {
			fx.row(id, d, 1, 0, 10, 0, d.AddDays(1).Start().Add(time.Hour).Unix())
		}
	}
	fx.row(21, "2026-11-10", 1, 0, 10, 0, bjtime.Day("2026-11-11").Start().Unix())
	fx.row(11, today, 3, 1, 300, 100, at(9, 20).Unix())
	fx.row(12, today, 1, 0, 50, 0, at(9, 50).Unix())
	fx.row(21, today, 5, 0, 500, 0, at(9, 30).Unix())
	fx.row(31, today, 0, 0, 0, 0, at(9, 40).Unix())
	fx.row(51, today, 2, 0, 80, 0, at(9, 35).Unix())
	fx.row(61, today, 9, 0, 900, 0, at(9, 0).Unix())
	fx.exec(`INSERT INTO sync_state (listing_id, last_attempt_at, last_success_at, failures) VALUES
		(11, ?, ?, 0), (12, ?, ?, 0), (21, ?, ?, 3), (31, ?, ?, 0), (51, ?, ?, 0)`,
		at(9, 20).Unix(), at(9, 20).Unix(), at(9, 50).Unix(), at(9, 50).Unix(), at(9, 55).Unix(), at(-1, 0).Unix(),
		at(9, 40).Unix(), at(9, 40).Unix(), at(9, 35).Unix(), at(9, 35).Unix())

	fx.user("all", userSpec{roles: []string{"finance"}, totp: true})
	fx.user("own", userSpec{roles: []string{"member"}, member: 1})
	fx.user("none", userSpec{nodes: []string{"members.view"}})
	fx.user("admin", userSpec{roles: []string{"admin"}, totp: true})
	return fx
}

func (fx *fixture) exec(q string, args ...any) {
	fx.t.Helper()
	if _, err := fx.conn.Exec(q, args...); err != nil {
		fx.t.Fatalf("%s：%v", q, err)
	}
}

// row 写一行流水。
func (fx *fixture) row(listing int64, day bjtime.Day, orders, refunds, gross, refundDiamonds, fetchedAt int64) {
	fx.t.Helper()
	fx.exec(`INSERT INTO flow_daily (listing_id, day, order_count, refund_count, gross_diamonds, refund_diamonds, net_diamonds, fetched_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`, listing, string(day), orders, refunds, gross, refundDiamonds, gross-refundDiamonds, fetchedAt)
}

type userSpec struct {
	roles      []string
	nodes      []string
	member     int64
	totp       bool
	mustChange bool
}

// user 插一个账号（显示名 = 用户名的大写），记下编号。
func (fx *fixture) user(name string, o userSpec) int64 {
	fx.t.Helper()
	var member, totp any
	if o.member != 0 {
		member = o.member
	}
	if o.totp {
		totp = "enc"
	}
	res, err := fx.conn.Exec(`INSERT INTO users (username, display_name, password_hash, member_id, must_change_password,
		totp_secret_enc, created_at, updated_at) VALUES (?, ?, 'h', ?, ?, ?, 0, 0)`, name, strings.ToUpper(name), member, o.mustChange, totp)
	if err != nil {
		fx.t.Fatal(err)
	}
	id, _ := res.LastInsertId()
	for _, r := range o.roles {
		fx.exec(`INSERT INTO user_roles (user_id, role_id) SELECT ?, id FROM roles WHERE name = ?`, id, r)
	}
	for _, n := range o.nodes {
		fx.exec(`INSERT INTO user_permissions (user_id, node) VALUES (?, ?)`, id, n)
	}
	fx.users[name] = id
	return id
}

// sender 是一个新的匿名编号（群 g1、机器人 app1）。
func (fx *fixture) sender() Message {
	fx.next++
	return Message{AppID: "app1", Scene: SceneGroup, GroupID: "g1", SenderID: "member-openid-" + string(rune('A'+fx.next-1)) + "-x7",
		Nickname: "群昵称"}
}

// bound 是一个已经绑到账号 name 的发送者（直接写库）。
func (fx *fixture) bound(name string) Message {
	fx.t.Helper()
	m := fx.sender()
	fx.exec(`INSERT INTO qq_bindings (app_id, scene, group_id, openid, user_id, nickname, created_at) VALUES (?, ?, ?, ?, ?, '', 0)`,
		m.AppID, m.Scene, m.GroupID, m.SenderID, fx.users[name])
	return m
}

// amountLike 是回复里绝不能有的金额样式：货币记号，或者小数点后两位的数字。
var amountLike = regexp.MustCompile(`[元¥￥]|[0-9０-９][.．][0-9０-９]{2}`)

// ask 让 m 说一句话（时刻取时钟），返回结果。每一条回复都检查不带金额。
func (fx *fixture) ask(m Message, text string) Result {
	fx.t.Helper()
	m.Text = text
	if m.At.IsZero() {
		m.At = fx.clock.Now()
	}
	res, err := fx.svc.Handle(fx.ctx, m)
	if err != nil {
		fx.t.Fatalf("%q：%v", text, err)
	}
	if amountLike.MatchString(res.Reply) {
		fx.t.Fatalf("%q 的回复带了金额样式：%q", text, res.Reply)
	}
	return res
}

// reply 同 ask，只要回复文字；顺手把时钟拨过一分钟，免得一个测试里连问被限次挡住。
func (fx *fixture) reply(m Message, text string) string {
	fx.t.Helper()
	res := fx.ask(m, text)
	fx.clock.Advance(13 * time.Second)
	return res.Reply
}

func (fx *fixture) count(q string, args ...any) int {
	fx.t.Helper()
	var n int
	if err := fx.conn.QueryRow(q, args...).Scan(&n); err != nil {
		fx.t.Fatal(err)
	}
	return n
}

var errBoom = errors.New("识别器坏了")
