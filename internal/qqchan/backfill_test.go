package qqchan

import (
	"strings"
	"testing"

	"arris/internal/notify"
)

const backfillKey = "notify.qq_channel_backfilled"

// saveBot 只保存机器人配置（启用、主动发送关），不启动。
func (e *env) saveBot() {
	e.t.Helper()
	on, off := true, false
	if _, err := e.rt.SaveConfig(e.ctx, BotInput{AppID: testAppID, Secret: testSecret, Enabled: &on, ActiveSend: &off}, Actor{Username: "admin"}); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) marked() bool {
	e.t.Helper()
	return e.count(`SELECT COUNT(*) FROM settings WHERE key = ?`, backfillKey) == 1
}

func (e *env) qqChannels() int {
	e.t.Helper()
	return e.count(`SELECT COUNT(*) FROM notify_channels WHERE type = 'qq'`)
}

// 目标群已确认（在"确认时自动建"之前确认的）、没有 QQ 渠道、没有记号：启动时补建一个——和确认时自动建的一模一样（启用、默认
// 类别、名字、补上最近 24 小时没有渠道收到的通知），审计写明是启动时补建，记一行 INFO，写上记号。
func TestStartupBackfillsQQChannel(t *testing.T) {
	e := newEnv(t)
	e.saveBot()
	e.target(groupA)
	before, err := e.notify.Post(e.ctx, notify.KindListingMissing, []notify.Item{{ComponentID: 1, ComponentName: "补建之前的", Platform: "pe"}})
	if err != nil {
		t.Fatal(err)
	}
	e.start(e.rt)
	chID, active, ok, err := notify.QQChannel(e.ctx, e.conn)
	if err != nil || !ok || !active {
		t.Fatalf("%d %v %v %v", chID, active, ok, err)
	}
	e.chID = chID
	ch, err := e.notify.Channel(e.ctx, chID)
	if err != nil || ch.Name != notify.QQChannelAutoName || strings.Join(ch.Categories, ",") != strings.Join(notify.DefaultCategories(), ",") {
		t.Fatalf("%+v %v", ch, err)
	}
	if status, _, _, _ := e.delivery(before); status != "held" {
		t.Fatalf("补建之前的通知没补上：%s", status)
	}
	var detail string
	if err := e.conn.QueryRow(`SELECT detail FROM audit_log WHERE action = ? AND username = 'system'`, notify.ActionChannelCreated).Scan(&detail); err != nil ||
		!strings.Contains(detail, notify.QQChannelBackfillSource) {
		t.Fatalf("审计：%q %v", detail, err)
	}
	if !e.marked() || !strings.Contains(e.logs.String(), "启动时补建了一个") {
		t.Fatal("没写记号或没记日志")
	}
	if p := e.rt.Problems(); len(p) != 0 {
		t.Fatalf("建了之后不该有问题：%+v", p)
	}
	// 管理员之后特意删掉：重启不再建回来，问题里有"没有 QQ 渠道"
	if err := e.notify.DeleteChannel(e.ctx, chID); err != nil {
		t.Fatal(err)
	}
	e.rt.Stop()
	e.rt = e.newRuntime()
	e.start(e.rt)
	if n := e.qqChannels(); n != 0 {
		t.Fatalf("删掉的又建回来了：%d", n)
	}
	if !e.hasProblem(ProblemChannelMissing) {
		t.Fatalf("%+v", e.rt.Problems())
	}
}

// 不建的情况：记号已经在；已经有 QQ 渠道（不动它）；目标群是别的状态；只有旧 AppID 的目标群；机器人没配置。除了记号已在的，
// 都写上记号。
func TestStartupBackfillSkips(t *testing.T) {
	for _, c := range []struct {
		name  string
		setup func(e *env)
		mark  bool // 启动之后应有记号
	}{
		{"记号已在", func(e *env) {
			e.saveBot()
			e.target(groupA)
			e.exec(`INSERT INTO settings (key, value, updated_at) VALUES (?, '{}', 0)`, backfillKey)
		}, true},
		{"已有 QQ 渠道", func(e *env) {
			e.saveBot()
			e.target(groupA)
			off := false
			if _, err := e.notify.CreateChannel(e.ctx, notify.ChannelInput{Type: notify.ChannelQQ, Name: "我的 QQ", IsActive: &off}); err != nil {
				e.t.Fatal(err)
			}
		}, true},
		{"目标群不可用", func(e *env) {
			e.saveBot()
			e.target(groupA)
			e.exec(`UPDATE qq_target SET state = 'unavailable'`)
		}, true},
		{"机器人被移出群", func(e *env) {
			e.saveBot()
			e.target(groupA)
			e.exec(`UPDATE qq_target SET state = 'removed'`)
		}, true},
		{"只有旧 AppID 的目标群", func(e *env) {
			e.saveBot()
			e.exec(`INSERT INTO qq_target (app_id, group_id, state, confirmed_at) VALUES ('999', ?, 'confirmed', 1)`, groupA)
		}, true},
		{"没确认目标群", func(e *env) { e.saveBot() }, true},
		{"机器人没配置", func(e *env) {}, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newEnv(t)
			c.setup(e)
			before := e.qqChannels()
			if err := e.rt.Start(e.ctx); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(e.rt.Stop)
			if n := e.qqChannels(); n != before {
				t.Fatalf("QQ 渠道 %d → %d", before, n)
			}
			if e.marked() != c.mark {
				t.Fatal("记号不对")
			}
			if c.name == "已有 QQ 渠道" {
				if n := e.count(`SELECT COUNT(*) FROM notify_channels WHERE name = '我的 QQ' AND is_active = 0`); n != 1 {
					t.Fatal("已有的渠道被动了")
				}
			}
		})
	}
}

// 补建的事务失败（这里让写记号失败）：渠道也没建成、没有记号；下次启动再试，建成。
func TestStartupBackfillAllOrNothing(t *testing.T) {
	e := newEnv(t)
	e.saveBot()
	e.target(groupA)
	e.exec(`CREATE TRIGGER fail_backfill BEFORE INSERT ON settings WHEN NEW.key = '` + backfillKey + `'
		BEGIN SELECT RAISE(ABORT, 'injected'); END`)
	e.start(e.rt)
	if e.qqChannels() != 0 || e.marked() || !strings.Contains(e.logs.String(), "补建 QQ 渠道出错") {
		t.Fatalf("失败时留了半截：渠道 %d 记号 %v", e.qqChannels(), e.marked())
	}
	e.exec(`DROP TRIGGER fail_backfill`)
	e.rt.Stop()
	e.rt = e.newRuntime()
	e.start(e.rt)
	if e.qqChannels() != 1 || !e.marked() {
		t.Fatalf("下次启动没建成：渠道 %d 记号 %v", e.qqChannels(), e.marked())
	}
}

// 目标群已确认、机器人启用着：没有 QQ 渠道、QQ 渠道停用了各是一类问题（设置页、总览看的 Problems），建了、启用了就没有；
// 它们不在 Health 里（不往别的渠道发 qq_down）；机器人停用时没有。
func TestChannelProblems(t *testing.T) {
	e := newEnv(t)
	e.configure() // 先启动（那时还没确认目标群：记号写上了，不会补建）
	e.target(groupA)
	has := func(id int64) bool { return e.hasProblem(id) }
	inHealth := func() bool {
		for _, p := range e.rt.Health().Problems {
			if p.ID == ProblemChannelMissing || p.ID == ProblemChannelDisabled {
				return true
			}
		}
		return false
	}
	if !has(ProblemChannelMissing) || has(ProblemChannelDisabled) || inHealth() {
		t.Fatalf("没有渠道：%+v", e.rt.Problems())
	}
	for _, p := range e.rt.Problems() {
		if p.ID == ProblemChannelMissing && (p.Since == 0 || p.Problem != "没有 QQ 渠道，通知不会发到群里") {
			t.Fatalf("%+v", p)
		}
	}
	ch := e.channel()
	if has(ProblemChannelMissing) || has(ProblemChannelDisabled) {
		t.Fatalf("建了之后：%+v", e.rt.Problems())
	}
	off, on := false, true
	if _, err := e.notify.UpdateChannel(e.ctx, ch, notify.ChannelPatch{IsActive: &off}); err != nil {
		t.Fatal(err)
	}
	if !has(ProblemChannelDisabled) || has(ProblemChannelMissing) || inHealth() {
		t.Fatalf("停用了：%+v", e.rt.Problems())
	}
	if _, err := e.notify.UpdateChannel(e.ctx, ch, notify.ChannelPatch{IsActive: &on}); err != nil {
		t.Fatal(err)
	}
	if has(ProblemChannelDisabled) {
		t.Fatalf("启用了：%+v", e.rt.Problems())
	}
	// 机器人停用：没有问题
	if err := e.notify.DeleteChannel(e.ctx, ch); err != nil {
		t.Fatal(err)
	}
	if _, err := e.rt.SaveConfig(e.ctx, BotInput{AppID: testAppID, Enabled: &off}, Actor{Username: "admin"}); err != nil {
		t.Fatal(err)
	}
	if p := e.rt.Problems(); len(p) != 0 {
		t.Fatalf("停用了机器人：%+v", p)
	}
}
