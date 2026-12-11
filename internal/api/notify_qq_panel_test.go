package api

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"arris/internal/apperr"
	"arris/internal/qqchan"
)

// QQ 机器人的指令面板（群里 ＠机器人 时弹出的那一排指令）：状态里的 panel、手动重新同步。同步本身（调腾讯的接口）在 internal/qqchan
// 里测；这里的运行时不启动（fakeQQRuntime），"在跑"的情形用它的替身方法。

var qqPanelKeys = []string{"state", "error", "code", "http_status", "ok_at", "attempt_at", "retry_at", "retry_on_online", "current", "version",
	"items"}

// GET /api/notify/qq 的 panel：没配置、没在跑时是 off，照样列出这一版的面板项（名字、说明）和版本号；库里的同步记录给出最近成功、
// 最近同步的时刻，面板编号、群编号不进回答。运行时报来的 failed、ok 原样投影，没有的码、时刻是 null。
func TestQQPanelInStatus(t *testing.T) {
	e := newAdminEnv(t)
	r := e.c.get("/api/notify/qq").wantStatus(http.StatusOK)
	var raw map[string]json.RawMessage
	r.decode(&raw)
	wantKeys(t, "指令面板", raw["panel"], qqPanelKeys...)
	var shape struct {
		Items []json.RawMessage `json:"items"`
	}
	if err := json.Unmarshal(raw["panel"], &shape); err != nil || len(shape.Items) == 0 {
		t.Fatalf("%s %v", raw["panel"], err)
	}
	wantKeys(t, "面板项", shape.Items[0], "name", "desc")
	want := qqchan.PanelItems()
	v := e.qqView()
	p := v.Panel
	if p.State != "off" || p.Error != "" || p.Code != nil || p.HTTPStatus != nil || p.OKAt != nil || p.AttemptAt != nil || p.RetryAt != nil ||
		p.Current || p.Version < 1 || len(p.Items) != len(want) {
		t.Fatalf("没配置：%+v", p)
	}
	for i, it := range p.Items {
		if it.Name != want[i].Name || it.Desc != want[i].Desc {
			t.Fatalf("第 %d 项：%+v", i+1, it)
		}
	}

	// 目标群已确认、库里有同步记录，运行时没在跑：off，时刻照给，腾讯那边是这一版（current）
	e.saveQQ(map[string]any{"app_id": qqAppID, "app_secret": qqAppSecret, "enabled": true})
	e.confirmQQTarget()
	e.exec(`INSERT INTO qq_panel (app_id, panel_id, group_id, synced_version, result, attempt_version, attempt_group, attempt_at, ok_at, updated_at)
		VALUES (?, 'PANEL-SECRET-1', ?, ?, 'ok', ?, ?, 1799999000, 1799999000, 1799999000)`, qqAppID, qqGroup, p.Version, p.Version, qqGroup)
	r = e.c.get("/api/notify/qq").wantStatus(http.StatusOK)
	if strings.Contains(string(r.body), "PANEL-SECRET") || strings.Contains(string(r.body), qqGroup) {
		t.Fatalf("回答里不该有面板编号、群编号：%s", r.body)
	}
	r.decode(&v)
	if p := v.Panel; p.State != "off" || !p.Current || p.OKAt == nil || *p.OKAt != 1799999000 || p.AttemptAt == nil || p.Error != "" {
		t.Fatalf("没在跑：%+v", p)
	}

	// 运行时报来的：临时失败（429，没有错误码，有下一次重试）、永久失败（错误码，不自动重试）、凭据一类（上线时再试）、成功
	at, retry := time.Unix(1_800_000_000, 0), time.Unix(1_800_000_060, 0)
	e.qq.setPanel(&qqchan.PanelStatus{State: qqchan.PanelFailed, Error: qqchan.PanelErrHTTP, HTTPStatus: 429, AttemptAt: at, RetryAt: retry,
		Version: 1, Items: want}, nil)
	if p := e.qqView().Panel; p.State != "failed" || p.Error != "http" || p.Code != nil || p.HTTPStatus == nil || *p.HTTPStatus != 429 ||
		p.RetryAt == nil || *p.RetryAt != retry.Unix() || p.RetryOnOnline || p.OKAt != nil || p.Current {
		t.Fatalf("429：%+v", p)
	}
	e.qq.setPanel(&qqchan.PanelStatus{State: qqchan.PanelFailed, Error: qqchan.PanelErrRejected, Code: 11253, HTTPStatus: 403, AttemptAt: at,
		Version: 1, Items: want}, nil)
	if p := e.qqView().Panel; p.Error != "rejected" || p.Code == nil || *p.Code != 11253 || p.HTTPStatus == nil || *p.HTTPStatus != 403 ||
		p.RetryAt != nil || p.RetryOnOnline {
		t.Fatalf("11253：%+v", p)
	}
	e.qq.setPanel(&qqchan.PanelStatus{State: qqchan.PanelFailed, Error: qqchan.PanelErrRejected, Code: 11243, HTTPStatus: 401, AttemptAt: at,
		RetryOnOnline: true, Version: 1, Items: want}, nil)
	if p := e.qqView().Panel; p.Code == nil || *p.Code != 11243 || p.RetryAt != nil || !p.RetryOnOnline {
		t.Fatalf("11243：%+v", p)
	}
	e.qq.setPanel(&qqchan.PanelStatus{State: qqchan.PanelOK, OKAt: at, AttemptAt: at, Current: true, Version: 1, Items: want}, nil)
	if p := e.qqView().Panel; p.State != "ok" || !p.Current || p.OKAt == nil || *p.OKAt != at.Unix() || p.Error != "" || p.Code != nil ||
		p.HTTPStatus != nil || p.RetryAt != nil || p.RetryOnOnline {
		t.Fatalf("成功：%+v", p)
	}
}

// 手动重新同步：要 settings.notify，不要身份确认（同重连）；没配置、没在跑时 409 说清是哪一样，什么都没调、不写审计；运行时在跑时
// 同步做完才回答，回答是之后的状态（panel 里是结果），操作人交给运行时（它写审计）；运行时回的错误原样转出。
func TestQQPanelSync(t *testing.T) {
	e := newAdminEnv(t)
	fresh := e.loggedIn(e.admin) // 没做身份确认的会话
	fresh.post("/api/notify/qq/panel/sync", nil).wantError(http.StatusConflict, "qq_not_configured")
	e.saveQQ(map[string]any{"app_id": qqAppID, "app_secret": qqAppSecret, "enabled": true})
	e.confirmQQTarget()
	fresh.post("/api/notify/qq/panel/sync", nil).wantError(http.StatusConflict, "qq_not_running") // 测试里运行时不启动
	if n := e.auditCount(qqchan.ActionPanelSynced); n != 0 {
		t.Fatalf("没同步不该写审计：%d", n)
	}

	synced := false
	e.qq.setPanel(nil, func() error {
		synced = true
		e.qq.setPanel(&qqchan.PanelStatus{State: qqchan.PanelOK, Current: true, Version: 1, OKAt: e.clock.Now(), AttemptAt: e.clock.Now(),
			Items: qqchan.PanelItems()}, nil)
		return nil
	})
	r := fresh.post("/api/notify/qq/panel/sync", nil).wantStatus(http.StatusOK)
	wantKeys(t, "QQ 机器人", r.body, qqViewKeys...)
	var v qqView
	r.decode(&v)
	if !synced || v.Panel.State != "ok" || !v.Panel.Current || v.Panel.OKAt == nil || *v.Panel.OKAt != e.clock.Now().Unix() {
		t.Fatalf("同步之后：%v %+v", synced, v.Panel)
	}
	e.qq.mu.Lock()
	actors := append([]qqchan.Actor(nil), e.qq.panelActors...)
	e.qq.mu.Unlock()
	if last := actors[len(actors)-1]; last.UserID != e.admin.ID || last.Username != e.admin.Username || last.IP != "192.0.2.10" {
		t.Fatalf("操作人：%+v", last)
	}

	e.qq.setPanel(nil, func() error { return apperr.New(http.StatusConflict, "qq_target_unconfirmed", "QQ 目标群未确认") })
	e.c.post("/api/notify/qq/panel/sync", nil).wantError(http.StatusConflict, "qq_target_unconfirmed")

	// 没有 settings.notify 的人：403，运行时没被叫到
	before := len(actors) + 1
	other := e.loggedIn(e.makeUser("walter", userOpts{roles: []string{"member"}, member: memberWalter}))
	other.post("/api/notify/qq/panel/sync", nil).wantError(http.StatusForbidden, "forbidden")
	e.qq.mu.Lock()
	n := len(e.qq.panelActors)
	e.qq.mu.Unlock()
	if n != before {
		t.Fatalf("没权限的人不该叫到运行时：%d → %d", before, n)
	}
}

// 手动重新同步照写请求的限速（同重连）：一个会话突发 30 个以内不受影响，再多 429 rate_limited（带 Retry-After）；读状态不受影响，
// 过一秒补一个。
func TestQQPanelSyncRateLimited(t *testing.T) {
	h := newHarness(t, withDeps(func(d *Deps) { d.WriteBurst = -1 })) // 用正式的数字
	admin := h.makeUser("frank", userOpts{roles: []string{"admin"}, totp: true, member: memberFrank})
	c := h.loggedIn(admin)
	for range 30 {
		c.post("/api/notify/qq/panel/sync", nil).wantError(http.StatusConflict, "qq_not_configured")
	}
	c.post("/api/notify/qq/panel/sync", nil).wantError(http.StatusTooManyRequests, "rate_limited")
	c.get("/api/notify/qq").wantStatus(http.StatusOK)
	h.clock.Advance(time.Second)
	c.post("/api/notify/qq/panel/sync", nil).wantError(http.StatusConflict, "qq_not_configured")
	c.post("/api/notify/qq/panel/sync", nil).wantError(http.StatusTooManyRequests, "rate_limited")
}
