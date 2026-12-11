package qqchan

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"arris/internal/apperr"
	"arris/internal/qqbot"
)

// 指令面板的同步：假腾讯上挂一套假的面板接口（fakePanels），走真的运行时。腾讯的 message、trace_id 里放了 SECRET 字样：
// 环境收尾时核对日志里没有它们（newEnv）。

// ───────────────────────── 假的面板接口 ─────────────────────────

// fakePanel 是假腾讯上的一个面板。
type fakePanel struct {
	id, remark, target string
	items              []qqbot.PanelItem
	groups             []string
	created            time.Time
	version            int
}

// panelFault 是某一次请求的异常。
type panelFault struct {
	status int           // 回答的状态码；0 = 照常回答
	body   string        // 回答的内容
	apply  bool          // 照常做完这一步，再按 status、body 回答（做了却回了错：结果不明）
	cut    bool          // 照常做完这一步，然后掐断连接，不回答
	delay  time.Duration // 照常做完这一步，等这么久再回答（客户端早就超时了）
}

// fakePanels 是假的面板接口：列表（按 cursor 翻页）、建（每个机器人最多 20 个）、改、增删关联的群、删。
type fakePanels struct {
	mu       sync.Mutex
	list     []*fakePanel
	n        int                                // 建过几个（编号 p_1、p_2……）
	calls    []string                           // 收到的请求：list、create、update <编号>、add <编号>、del <编号>、delete <编号>
	counts   map[string]int                     // 每种操作收到第几次了
	fault    func(op string, n int) *panelFault // 不为 nil 时由它决定第 n 次 op 有没有异常（在锁里调）
	pageSize int                                // 每页最多几条；0 = 按请求的 limit
	gate     chan struct{}                      // 不为 nil 时每个请求先等它
	inflight int
	peak     int
}

// installPanels 挂上假的面板接口。收尾时核对同步没有读写库出错（出错只记一行日志，库里的样子看不出来）。
func (e *env) installPanels() *fakePanels {
	fp := &fakePanels{counts: map[string]int{}}
	e.fake.set(func(f *fakeQQ) { f.panels = fp })
	e.t.Cleanup(func() {
		if out := e.logs.String(); strings.Contains(out, "QQ：同步指令面板时读写库出错") || strings.Contains(out, "QQ：读指令面板的状态出错") {
			e.t.Errorf("同步指令面板时读写库出错：\n%s", out)
		}
	})
	return fp
}

func (fp *fakePanels) set(fn func(fp *fakePanels)) {
	fp.mu.Lock()
	defer fp.mu.Unlock()
	fn(fp)
}

func (fp *fakePanels) seed(list ...*fakePanel) {
	fp.set(func(fp *fakePanels) { fp.list = append(fp.list, list...) })
}

func (fp *fakePanels) ops() []string {
	fp.mu.Lock()
	defer fp.mu.Unlock()
	return append([]string(nil), fp.calls...)
}

func (fp *fakePanels) inFlight() (now, peak int) {
	fp.mu.Lock()
	defer fp.mu.Unlock()
	return fp.inflight, fp.peak
}

// get 是面板 id 此刻的样子（副本，关联的群排好序）；没有时 ok 为假。
func (fp *fakePanels) get(id string) (fakePanel, bool) {
	fp.mu.Lock()
	defer fp.mu.Unlock()
	for _, p := range fp.list {
		if p.id == id {
			cp := *p
			cp.items = slices.Clone(p.items)
			cp.groups = slices.Sorted(slices.Values(p.groups))
			return cp, true
		}
	}
	return fakePanel{}, false
}

func (fp *fakePanels) size() int {
	fp.mu.Lock()
	defer fp.mu.Unlock()
	return len(fp.list)
}

func (fp *fakePanels) find(id string) *fakePanel {
	for _, p := range fp.list {
		if p.id == id {
			return p
		}
	}
	return nil
}

const (
	panelNotFound = `{"err_code":40030006,"message":"面板不存在 UPSTREAM-SECRET","trace_id":"TRACE-SECRET"}`
	panelBadParam = `{"err_code":40030001,"message":"参数错误 UPSTREAM-SECRET"}`
)

func (fp *fakePanels) serve(w http.ResponseWriter, r *http.Request, body []byte) {
	fp.mu.Lock()
	fp.inflight++
	fp.peak = max(fp.peak, fp.inflight)
	gate := fp.gate
	fp.mu.Unlock()
	defer func() {
		fp.mu.Lock()
		fp.inflight--
		fp.mu.Unlock()
	}()
	if gate != nil {
		<-gate
	}
	op, id := panelOp(r, body)
	fp.mu.Lock()
	fp.counts[op]++
	call := op
	if id != "" {
		call += " " + id
	}
	fp.calls = append(fp.calls, call)
	var f *panelFault
	if fp.fault != nil {
		f = fp.fault(op, fp.counts[op])
	}
	if f != nil && !f.apply && !f.cut && f.delay == 0 {
		fp.mu.Unlock()
		writeStatus(w, f.status, f.body)
		return
	}
	status, out := fp.apply(op, id, r, body)
	fp.mu.Unlock()
	if f != nil {
		if f.cut {
			if hj, ok := w.(http.Hijacker); ok {
				if c, _, err := hj.Hijack(); err == nil {
					c.Close()
					return
				}
			}
		}
		time.Sleep(f.delay)
		if f.status != 0 {
			status, out = f.status, f.body
		}
	}
	writeStatus(w, status, out)
}

func writeStatus(w http.ResponseWriter, status int, body string) {
	w.WriteHeader(status)
	_, _ = w.Write([]byte(body))
}

// panelOp 是请求的操作和面板编号。
func panelOp(r *http.Request, body []byte) (op, id string) {
	rest := strings.TrimPrefix(strings.TrimPrefix(r.URL.Path, "/v2/panels"), "/")
	id, sub, _ := strings.Cut(rest, "/")
	switch {
	case rest == "" && r.Method == http.MethodGet:
		return "list", ""
	case rest == "" && r.Method == http.MethodPost:
		return "create", ""
	case sub == "target" && r.Method == http.MethodPut:
		var in struct {
			Op string `json:"op"`
		}
		_ = json.Unmarshal(body, &in)
		return in.Op, id
	case sub == "" && r.Method == http.MethodPut:
		return "update", id
	case sub == "" && r.Method == http.MethodDelete:
		return "delete", id
	}
	return r.Method + " " + r.URL.Path, ""
}

// apply 照常做一步（在锁里）。
func (fp *fakePanels) apply(op, id string, r *http.Request, body []byte) (int, string) {
	reply := func(v any) (int, string) {
		out, _ := json.Marshal(v)
		return http.StatusOK, string(out)
	}
	switch op {
	case "list":
		q := r.URL.Query()
		start, _ := strconv.Atoi(q.Get("cursor"))
		limit, err := strconv.Atoi(q.Get("limit"))
		if q.Get("scope") != "group" || !q.Has("cursor") || err != nil || limit < 1 || limit > 50 || start < 0 || start > len(fp.list) {
			return http.StatusBadRequest, panelBadParam
		}
		if fp.pageSize > 0 {
			limit = min(limit, fp.pageSize)
		}
		end := min(start+limit, len(fp.list))
		recs := []any{}
		for _, p := range fp.list[start:end] {
			recs = append(recs, map[string]any{"panel_id": p.id, "scope": "group", "target_type": p.target,
				"panel": map[string]any{"items": p.items, "remark": p.remark}, "created_at": p.created.Format(time.RFC3339),
				"updated_at": p.created.Format(time.RFC3339), "version": p.version})
		}
		next := ""
		if end < len(fp.list) {
			next = strconv.Itoa(end)
		}
		return reply(map[string]any{"records": recs, "next_cursor": next, "is_end": next == ""})
	case "create":
		var in struct {
			Scope      string      `json:"scope"`
			TargetType string      `json:"target_type"`
			Groups     []string    `json:"group_openids"`
			Panel      qqbot.Panel `json:"panel"`
		}
		if json.Unmarshal(body, &in) != nil || in.Scope != "group" || in.TargetType != "specific" || len(in.Groups) == 0 ||
			len(in.Groups) > 20 || len(in.Panel.Items) == 0 || len(in.Panel.Items) > 20 {
			return http.StatusBadRequest, panelBadParam
		}
		if len(fp.list) >= 20 {
			return http.StatusBadRequest, `{"err_code":40030013,"message":"超出数量限制 UPSTREAM-SECRET","limit":20}`
		}
		fp.n++
		p := &fakePanel{id: fmt.Sprintf("p_%d", fp.n), remark: in.Panel.Remark, target: "specific", items: in.Panel.Items,
			groups: in.Groups, created: time.Now(), version: 1}
		fp.list = append(fp.list, p)
		return reply(map[string]string{"panel_id": p.id})
	case "update":
		p := fp.find(id)
		if p == nil {
			return http.StatusBadRequest, panelNotFound
		}
		var in struct {
			Panel qqbot.Panel `json:"panel"`
		}
		if json.Unmarshal(body, &in) != nil || len(in.Panel.Items) == 0 {
			return http.StatusBadRequest, panelBadParam
		}
		p.items, p.remark = in.Panel.Items, in.Panel.Remark
		p.version++
		return reply(map[string]int{"version": p.version})
	case "add", "del":
		p := fp.find(id)
		if p == nil {
			return http.StatusBadRequest, panelNotFound
		}
		if p.target == "all" {
			return http.StatusBadRequest, `{"err_code":40030021,"message":"全局面板 UPSTREAM-SECRET"}`
		}
		var in struct {
			Groups []string `json:"group_openids"`
		}
		if json.Unmarshal(body, &in) != nil || len(in.Groups) == 0 || len(in.Groups) > 20 {
			return http.StatusBadRequest, panelBadParam
		}
		for _, g := range in.Groups {
			has := slices.Contains(p.groups, g)
			switch {
			case op == "add" && !has:
				p.groups = append(p.groups, g)
			case op == "del" && has:
				p.groups = slices.DeleteFunc(p.groups, func(x string) bool { return x == g })
			}
		}
		return reply(map[string]any{})
	case "delete":
		fp.list = slices.DeleteFunc(fp.list, func(p *fakePanel) bool { return p.id == id })
		return http.StatusOK, `{}`
	}
	return http.StatusNotFound, `{}`
}

// ───────────────────────── 环境 ─────────────────────────

func (e *env) panelRow() panelRow {
	e.t.Helper()
	p, err := loadPanel(e.ctx, e.conn, testAppID)
	if err != nil {
		e.t.Fatal(err)
	}
	return p
}

func (e *env) panelStatus() PanelStatus {
	e.t.Helper()
	return e.status().Panel
}

// waitPanel 等库里的同步记录满足 cond，而且没有同步在跑：同步途中存的进度（面板编号、关联的群）也会让 cond 提前成立；同步在跑时
// 状态是 pending，日志也可能还没记。先读库、再看有没有在跑：读到满足 cond 的记录之后没有同步在跑，读到的就是做完了的结果（反过来
// 先看后读不行：看完、读之前，一次同步可能刚好开始并落了库，还没做完）。
func (e *env) waitPanel(what string, cond func(p panelRow) bool) {
	e.t.Helper()
	e.eventually(what, func() bool {
		p, err := loadPanel(e.ctx, e.conn, testAppID)
		return err == nil && cond(p) && !e.rt.panelBusy.Load()
	})
}

// autoPanel 是此刻来的一次自动请求（时机 trig），同步地做完。
func (e *env) autoPanel(trig string) {
	e.t.Helper()
	e.rt.autoPanel(e.ctx, e.rt.panelRequest(trig))
}

// panelAudits 是同步指令面板的审计：操作人、来源、详情，按先后。
func (e *env) panelAudits() []string {
	e.t.Helper()
	rows, err := e.conn.Query(`SELECT COALESCE(username, ''), COALESCE(ip, ''), COALESCE(detail, '') FROM audit_log WHERE action = ? ORDER BY id`,
		ActionPanelSynced)
	if err != nil {
		e.t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var who, ip, detail string
		if err := rows.Scan(&who, &ip, &detail); err != nil {
			e.t.Fatal(err)
		}
		out = append(out, who+" "+ip+" "+detail)
	}
	return out
}

// seedPanelRow 直接写一行同步记录：panel、group 同步成功过、成功时的版本是 version。
func (e *env) seedPanelRow(panel, group string, version int) {
	e.t.Helper()
	e.exec(`INSERT INTO qq_panel (app_id, panel_id, group_id, synced_version, result, attempt_version, attempt_group, attempt_at, ok_at, updated_at)
		VALUES (?, ?, ?, ?, 'ok', ?, ?, 1, 1, 1)`, testAppID, panel, group, version, version, group)
}

var manualActor = Actor{Username: "admin", IP: "192.0.2.7"}

// 审计的操作人和来源：手动同步的是 manualActor，自动的是系统。
const (
	byManual = "admin 192.0.2.7"
	bySystem = "system server"
)

// auditLine 是 panelAudits 里的一条：操作人和来源、结果码、触发方式（版本号是这一版的）。
func auditLine(who, result, trigger string) string {
	return fmt.Sprintf(`%s {"result":%q,"trigger":%q,"version":%d}`, who, result, trigger, panelVersion)
}

// failOn 是只在 op 的第几次（列在 nth 里的；不列就是每一次）回 status、body 的异常。
func failOn(op string, status int, body string, nth ...int) func(string, int) *panelFault {
	return func(o string, n int) *panelFault {
		if o != op || (len(nth) > 0 && !slices.Contains(nth, n)) {
			return nil
		}
		return &panelFault{status: status, body: body}
	}
}

// ───────────────────────── 时机 ─────────────────────────

// 目标群确认之后：确认的回复照常发出（指令面板的同步排在回复之后、在另一个 goroutine 里），然后翻列表、建一个只关联目标群的面板：
// 面板项是这一版的表、备注是平台的标记；库里记下编号、群、版本；状态从 pending（同步中）到 ok。第一次成功不记审计（自动的只记转变）。
func TestPanelSyncedAfterTargetConfirmed(t *testing.T) {
	e := newEnv(t)
	e.user("boss", false)
	fp := e.installPanels()
	e.configure()
	e.autoPanel(panelStart) // 上线时的那次决定，在这里同步地再做一遍
	if calls := fp.ops(); len(calls) != 0 {
		t.Fatalf("没有目标群时不该调面板接口：%v", calls)
	}
	if st := e.panelStatus(); st.State != PanelOff || st.Version != panelVersion || len(st.Items) != len(panelItems) || st.Current {
		t.Fatalf("没有目标群：%+v", st)
	}
	gate := make(chan struct{})
	release := sync.OnceFunc(func() { close(gate) })
	t.Cleanup(release)
	fp.set(func(fp *fakePanels) { fp.gate = gate })
	if got := e.confirmIn(groupA); got != textTargetRouted {
		t.Fatalf("确认群的回复：%q", got)
	}
	e.eventually("同步卡在腾讯那边", func() bool { n, _ := fp.inFlight(); return n == 1 })
	if st := e.panelStatus(); st.State != PanelPending || st.Current {
		t.Fatalf("同步中：%+v", st)
	}
	fp.set(func(fp *fakePanels) { fp.gate = nil })
	release()
	e.waitPanel("建好", func(p panelRow) bool { return p.result == PanelOK })
	if calls := fp.ops(); !slices.Equal(calls, []string{"list", "create"}) {
		t.Fatalf("%v", calls)
	}
	p, _ := fp.get("p_1")
	if p.remark != panelRemark || p.target != "specific" || !slices.Equal(p.groups, []string{groupA}) || len(p.items) != len(panelItems) {
		t.Fatalf("建的面板：%+v", p)
	}
	for i, it := range p.items {
		if it.Type != qqbot.PanelItemCommand || it.OnlyAdmin || it.Name != panelItems[i].Name || it.Desc != panelItems[i].Desc {
			t.Fatalf("第 %d 项：%+v", i+1, it)
		}
	}
	row := e.panelRow()
	if row.panelID != "p_1" || row.groupID != groupA || row.oldGroup != "" || row.syncedVersion != panelVersion || row.okAt == 0 ||
		row.retryAt != 0 || row.failures != 0 || row.errKind != "" || row.attemptGroup != groupA || row.attemptVersion != panelVersion {
		t.Fatalf("库里：%+v", row)
	}
	st := e.panelStatus()
	if st.State != PanelOK || !st.Current || st.Error != "" || st.Code != 0 || st.OKAt.IsZero() || st.AttemptAt.IsZero() || !st.RetryAt.IsZero() {
		t.Fatalf("状态：%+v", st)
	}
	if got := e.panelAudits(); len(got) != 0 {
		t.Fatalf("第一次成功不记审计：%v", got)
	}
	if !strings.Contains(e.logs.String(), "QQ：指令面板已同步") {
		t.Fatalf("日志：%s", e.logs.String())
	}
}

// 库里同步成功的不是这一版：长连接上线时只改面板项（PUT），不翻列表、不建、不动关联的群；成功转成功不记审计。已经是这一版时，
// 重新上线不再调。
func TestPanelVersionChangeUpdates(t *testing.T) {
	e := newEnv(t)
	fp := e.installPanels()
	fp.seed(&fakePanel{id: "p_9", remark: panelRemark, target: "specific", groups: []string{groupA},
		items: []qqbot.PanelItem{{Type: qqbot.PanelItemCommand, Name: "旧的", Desc: "旧版"}}, created: time.Now(), version: 1})
	e.target(groupA)
	e.seedPanelRow("p_9", groupA, panelVersion+1) // 别的版本（版本号从 1 起，这里用一个更大的）
	e.configure()
	e.waitPanel("改成这一版", func(p panelRow) bool { return p.syncedVersion == panelVersion })
	if calls := fp.ops(); !slices.Equal(calls, []string{"update p_9"}) {
		t.Fatalf("%v", calls)
	}
	p, _ := fp.get("p_9")
	if len(p.items) != len(panelItems) || p.items[0].Name != panelItems[0].Name || p.version != 2 || !slices.Equal(p.groups, []string{groupA}) {
		t.Fatalf("%+v", p)
	}
	if st := e.panelStatus(); st.State != PanelOK || !st.Current {
		t.Fatalf("%+v", st)
	}
	e.autoPanel(panelStart)
	e.autoPanel(panelCheck)
	if calls := fp.ops(); len(calls) != 1 {
		t.Fatalf("已经是这一版，不该再调：%v", calls)
	}
	if got := e.panelAudits(); len(got) != 0 {
		t.Fatalf("%v", got)
	}
}

// 不调面板接口：没配置、没有目标群、机器人停用、运行时没启动、长连接进了终态（封禁）。手动同步回 409 说清是哪一样，状态是 off。
func TestPanelNotCalledWhenNotRunning(t *testing.T) {
	wantCode := func(t *testing.T, err error, code string) {
		t.Helper()
		if ae, ok := apperr.As(err); !ok || ae.Status != http.StatusConflict || ae.Code != code {
			t.Fatalf("应为 409 %s：%v", code, err)
		}
	}
	on, off := true, false
	t.Run("没配置", func(t *testing.T) {
		e := newEnv(t)
		fp := e.installPanels()
		wantCode(t, e.rt.SyncPanel(e.ctx, manualActor), "qq_not_configured")
		if st := e.panelStatus(); st.State != PanelOff || st.Version != panelVersion || len(st.Items) == 0 {
			t.Fatalf("%+v", st)
		}
		if calls := fp.ops(); len(calls) != 0 {
			t.Fatalf("%v", calls)
		}
	})
	t.Run("没有目标群", func(t *testing.T) {
		e := newEnv(t)
		fp := e.installPanels()
		e.configure()
		wantCode(t, e.rt.SyncPanel(e.ctx, manualActor), "qq_target_unconfirmed")
		e.autoPanel(panelCheck)
		e.exec(`INSERT INTO qq_target (app_id, group_id, state, confirmed_at) VALUES (?, ?, 'removed', 0)`, testAppID, groupA)
		wantCode(t, e.rt.SyncPanel(e.ctx, manualActor), "qq_target_unconfirmed") // 机器人被移出了群
		e.autoPanel(panelCheck)
		if calls := fp.ops(); len(calls) != 0 {
			t.Fatalf("%v", calls)
		}
		if st := e.panelStatus(); st.State != PanelOff {
			t.Fatalf("%+v", st)
		}
	})
	t.Run("停用", func(t *testing.T) {
		e := newEnv(t)
		fp := e.installPanels()
		e.target(groupA)
		if _, err := e.rt.SaveConfig(e.ctx, BotInput{AppID: testAppID, Secret: testSecret, Enabled: &off}, Actor{Username: "admin"}); err != nil {
			t.Fatal(err)
		}
		if err := e.rt.Start(e.ctx); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(e.rt.Stop)
		wantCode(t, e.rt.SyncPanel(e.ctx, manualActor), "qq_not_running")
		e.autoPanel(panelCheck)
		e.autoPanel(panelStart)
		if calls := fp.ops(); len(calls) != 0 {
			t.Fatalf("%v", calls)
		}
		if st := e.panelStatus(); st.State != PanelOff {
			t.Fatalf("%+v", st)
		}
	})
	t.Run("没启动", func(t *testing.T) {
		e := newEnv(t)
		fp := e.installPanels()
		e.target(groupA)
		if _, err := e.rt.SaveConfig(e.ctx, BotInput{AppID: testAppID, Secret: testSecret, Enabled: &on}, Actor{Username: "admin"}); err != nil {
			t.Fatal(err)
		}
		wantCode(t, e.rt.SyncPanel(e.ctx, manualActor), "qq_not_running")
		if calls := fp.ops(); len(calls) != 0 {
			t.Fatalf("%v", calls)
		}
	})
	t.Run("终态", func(t *testing.T) {
		e := newEnv(t)
		fp := e.installPanels()
		e.configure()
		e.target(groupA) // 上线之后才有目标群：上线时没有同步
		e.fake.closeWith(4915)
		e.eventually("终态", func() bool { return e.status().State == qqbot.StateTerminal })
		wantCode(t, e.rt.SyncPanel(e.ctx, manualActor), "qq_not_running")
		e.autoPanel(panelCheck)
		if calls := fp.ops(); len(calls) != 0 {
			t.Fatalf("%v", calls)
		}
		if st := e.panelStatus(); st.State != PanelOff {
			t.Fatalf("%+v", st)
		}
	})
}

// 同一时刻只有一个同步：自动同步卡在腾讯那边时来了手动同步，手动的等它做完再做；腾讯那边从来没有两个面板请求同时在处理。
func TestPanelSingleFlight(t *testing.T) {
	e := newEnv(t)
	e.user("boss", false)
	fp := e.installPanels()
	e.configure()
	gate := make(chan struct{})
	release := sync.OnceFunc(func() { close(gate) })
	t.Cleanup(release)
	fp.set(func(fp *fakePanels) { fp.gate = gate })
	e.confirmIn(groupA)
	e.eventually("自动同步卡住", func() bool { n, _ := fp.inFlight(); return n == 1 })
	done := make(chan error, 1)
	go func() { done <- e.rt.SyncPanel(e.ctx, manualActor) }()
	// 自动同步拿着 panelSem 卡在腾讯那边：手动的这时不可能做完（等没等到、在哪等，看下面请求的先后和同时在处理的个数）
	select {
	case err := <-done:
		t.Fatalf("手动同步没等正在跑的：%v", err)
	default:
	}
	fp.set(func(fp *fakePanels) { fp.gate = nil })
	release()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("手动同步没回来")
	}
	if calls := fp.ops(); !slices.Equal(calls, []string{"list", "create", "update p_1"}) {
		t.Fatalf("%v", calls)
	}
	if _, peak := fp.inFlight(); peak != 1 {
		t.Fatalf("同时有 %d 个面板请求", peak)
	}
	if got := e.panelAudits(); len(got) != 1 || got[0] != auditLine(byManual, "ok", "manual") {
		t.Fatalf("%v", got)
	}
}

// 排着的自动请求，在它之后有同步记下了结果：作废，不再跑。这里排着的是"上线"，之后一次手动同步碰上凭据一类的失败：上线在失败之前，
// 说明不了凭证已经能用，不重试；失败之后才来的上线照样再试一次。
func TestPanelStaleAutoRequestSkipped(t *testing.T) {
	e := newEnv(t)
	fp := e.installPanels()
	fp.set(func(fp *fakePanels) {
		fp.fault = failOn("list", http.StatusUnauthorized, `{"err_code":11243,"message":"UPSTREAM-SECRET"}`)
	})
	e.target(groupA)
	e.configure()
	e.waitPanel("失败", func(p panelRow) bool { return p.result == PanelFailed })
	queued := e.rt.panelRequest(panelStart)
	if err := e.rt.SyncPanel(e.ctx, manualActor); err != nil {
		t.Fatal(err)
	}
	n := len(fp.ops())
	e.rt.autoPanel(e.ctx, queued)
	if calls := fp.ops(); len(calls) != n {
		t.Fatalf("作废的请求又跑了一遍：%v", calls)
	}
	e.autoPanel(panelStart)
	if calls := fp.ops(); len(calls) != n+2 || calls[n] != "list" {
		t.Fatalf("失败之后的上线应再试（换一个凭证再试一次，共两次列表）：%v", calls)
	}
}

// 确认目标群之前排着的自动请求作废：确认自己的那次同步会做，同一版本、同一目标群不连着同步两遍。确认是人的操作，照做：刚同步过也
// 再做一遍。
func TestPanelConfirmMakesQueuedRequestsStale(t *testing.T) {
	e := newEnv(t)
	e.user("boss", false)
	fp := e.installPanels()
	e.configure()
	queued := e.rt.panelRequest(panelStart) // 上线时排下的、还没轮到的一个
	e.confirmIn(groupA)
	e.waitPanel("建好", func(p panelRow) bool { return p.result == PanelOK && p.attemptGroup == groupA })
	if calls := fp.ops(); !slices.Equal(calls, []string{"list", "create"}) {
		t.Fatalf("%v", calls)
	}
	// 腾讯那边看起来不是这一版了：排着的那个轮到了也不做，新来的上线照做
	e.exec(`UPDATE qq_panel SET synced_version = ?`, panelVersion+1)
	e.rt.autoPanel(e.ctx, queued)
	if calls := fp.ops(); len(calls) != 2 {
		t.Fatalf("确认之前排着的请求又跑了：%v", calls)
	}
	e.autoPanel(panelStart)
	if calls := fp.ops(); !slices.Equal(calls, []string{"list", "create", "update p_1"}) {
		t.Fatalf("%v", calls)
	}
	e.autoPanel(panelConfirmed)
	if calls := fp.ops(); !slices.Equal(calls, []string{"list", "create", "update p_1", "update p_1"}) {
		t.Fatalf("确认照做：%v", calls)
	}
}

// ───────────────────────── 怎么同步 ─────────────────────────

// 建面板的结果不明（超时、连接断了、5xx）：这一次不再建，记临时失败、1 分钟后重试；重试先翻列表、按备注接管那个面板（改面板项，
// 关联的群按建的时候记下的对齐：没变就不 add），不会建出第二个。审计只记失败转成功那一次。
func TestPanelUnknownCreateAdoptedByRemark(t *testing.T) {
	for _, tc := range []struct {
		name  string
		fault panelFault
		kind  string
	}{
		{"超时", panelFault{delay: 2 * time.Second}, PanelErrTimeout},
		{"连接断了", panelFault{cut: true}, PanelErrNetwork},
		{"502", panelFault{apply: true, status: http.StatusBadGateway, body: `{"message":"UPSTREAM-SECRET"}`}, PanelErrHTTP},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			e.panelTimeout = 600 * time.Millisecond
			e.rt = e.newRuntime()
			fp := e.installPanels()
			fp.set(func(fp *fakePanels) {
				fp.fault = func(op string, n int) *panelFault {
					if op == "create" && n == 1 {
						f := tc.fault
						return &f
					}
					return nil
				}
			})
			e.target(groupA)
			e.configure()
			e.waitPanel("第一次同步有结果", func(p panelRow) bool { return p.attemptAt != 0 })
			row := e.panelRow()
			if row.result != PanelFailed || row.errKind != tc.kind || row.panelID != "" || row.groupID != groupA || row.failures != 1 ||
				row.retryAt != e.clock.Now().Add(time.Minute).Unix() {
				t.Fatalf("结果不明：%+v", row)
			}
			if st := e.panelStatus(); st.State != PanelFailed || st.Error != tc.kind || st.RetryAt.IsZero() || st.Current {
				t.Fatalf("%+v", st)
			}
			if fp.size() != 1 {
				t.Fatalf("腾讯那边应已经建了一个：%d", fp.size())
			}
			e.clock.Advance(30 * time.Second)
			e.autoPanel(panelCheck)
			if calls := fp.ops(); !slices.Equal(calls, []string{"list", "create"}) {
				t.Fatalf("还没到重试的时刻：%v", calls)
			}
			e.clock.Advance(31 * time.Second)
			e.autoPanel(panelCheck)
			if calls := fp.ops(); !slices.Equal(calls, []string{"list", "create", "list", "update p_1"}) {
				t.Fatalf("重试应按备注接管：%v", calls)
			}
			row = e.panelRow()
			if row.result != PanelOK || row.panelID != "p_1" || row.groupID != groupA || row.failures != 0 || row.retryAt != 0 || fp.size() != 1 {
				t.Fatalf("接管之后：%+v，腾讯那边 %d 个", row, fp.size())
			}
			if got := e.panelAudits(); len(got) != 1 || got[0] != auditLine(bySystem, "ok", "retry") {
				t.Fatalf("审计：%v", got)
			}
		})
	}
}

// 列表看不全的时候不建：带平台备注的面板编号不能用、列表翻不完（游标绕回来了）都算这一次失败（临时的，下一次再翻），不能当成
// "没有我们的面板"再建一个。
func TestPanelNoCreateWhenListIsUnclear(t *testing.T) {
	t.Run("编号不能用", func(t *testing.T) {
		e := newEnv(t)
		fp := e.installPanels()
		fp.seed(&fakePanel{id: "p/1", remark: panelRemark, target: "specific", groups: []string{groupA}, created: time.Now(), version: 1})
		e.target(groupA)
		e.configure()
		e.waitPanel("失败", func(p panelRow) bool { return p.result == PanelFailed })
		if calls := fp.ops(); !slices.Equal(calls, []string{"list"}) || fp.size() != 1 {
			t.Fatalf("%v", calls)
		}
		if row := e.panelRow(); row.errKind != PanelErrBadReply || row.retryAt == 0 || row.panelID != "" {
			t.Fatalf("%+v", row)
		}
	})
	t.Run("翻不完", func(t *testing.T) {
		e := newEnv(t)
		fp := e.installPanels()
		fp.set(func(fp *fakePanels) {
			fp.fault = func(op string, _ int) *panelFault {
				if op == "list" {
					return &panelFault{status: http.StatusOK, body: `{"records":[],"next_cursor":"same","is_end":false}`}
				}
				return nil
			}
		})
		e.target(groupA)
		e.configure()
		e.waitPanel("失败", func(p panelRow) bool { return p.result == PanelFailed })
		if calls := fp.ops(); !slices.Equal(calls, []string{"list", "list"}) || fp.size() != 0 {
			t.Fatalf("%v", calls)
		}
		if row := e.panelRow(); row.errKind != PanelErrBadReply || row.retryAt == 0 {
			t.Fatalf("%+v", row)
		}
	})
}

// 真机（b146）：列面板时腾讯回了 200 和一个没有 records 的对象。proto3 风格的 JSON 把空列表省掉了：顶层的键全是认识的就是"一个
// 面板都没有"，去建。
func TestPanelListWithoutRecordsCreates(t *testing.T) {
	for _, body := range []string{`{}`, `{"is_end":true}`, `{"next_cursor":""}`} {
		t.Run(body, func(t *testing.T) {
			e := newEnv(t)
			fp := e.installPanels()
			fp.set(func(fp *fakePanels) {
				fp.fault = func(op string, _ int) *panelFault {
					if op == "list" {
						return &panelFault{status: http.StatusOK, body: body}
					}
					return nil
				}
			})
			e.target(groupA)
			e.configure()
			e.waitPanel("建好", func(p panelRow) bool { return p.result == PanelOK })
			if calls := fp.ops(); !slices.Equal(calls, []string{"list", "create"}) {
				t.Fatalf("%v", calls)
			}
			if row := e.panelRow(); row.panelID != "p_1" || row.groupID != groupA || row.syncedVersion != panelVersion {
				t.Fatalf("%+v", row)
			}
		})
	}
}

// 列表外面包了一层（{"data":{…}}）：不认识，算回复不对（临时的，按时再试），不建；日志里带回复的形状，没有值。
func TestPanelWrappedListNotCreated(t *testing.T) {
	e := newEnv(t)
	fp := e.installPanels()
	fp.set(func(fp *fakePanels) {
		fp.fault = func(op string, _ int) *panelFault {
			if op == "list" {
				return &panelFault{status: http.StatusOK, body: `{"data":{"records":[],"note":"VALUE-SECRET"}}`}
			}
			return nil
		}
	})
	e.target(groupA)
	e.configure()
	e.waitPanel("失败", func(p panelRow) bool { return p.result == PanelFailed })
	row := e.panelRow()
	if row.errKind != PanelErrBadReply || row.httpStatus != 200 || row.code != 0 || row.retryAt != e.clock.Now().Add(time.Minute).Unix() {
		t.Fatalf("%+v", row)
	}
	logs := e.logs.String()
	if !strings.Contains(logs, "QQ：同步指令面板失败") || !strings.Contains(logs, "error=bad_reply") || !strings.Contains(logs, "shape=data:object") {
		t.Fatalf("日志：%s", logs)
	}
	e.clock.Advance(time.Minute)
	e.autoPanel(panelCheck)
	if calls := fp.ops(); !slices.Equal(calls, []string{"list", "list"}) || fp.size() != 0 {
		t.Fatalf("不该建：%v", calls)
	}
	if n := strings.Count(e.logs.String(), "shape=data:object"); n != 2 {
		t.Fatalf("每次失败都记一行、带形状：%d", n)
	}
}

// 改面板的回复是 {}（proto3 把为 0 的 version 省掉了）：算改成了。
func TestPanelUpdateEmptyReply(t *testing.T) {
	e := newEnv(t)
	fp := e.installPanels()
	fp.seed(&fakePanel{id: "p_9", remark: panelRemark, target: "specific", groups: []string{groupA},
		items: []qqbot.PanelItem{{Type: qqbot.PanelItemCommand, Name: "旧的", Desc: "旧版"}}, created: time.Now(), version: 1})
	fp.set(func(fp *fakePanels) {
		fp.fault = func(op string, _ int) *panelFault {
			if op == "update" {
				return &panelFault{apply: true, status: http.StatusOK, body: `{}`}
			}
			return nil
		}
	})
	e.target(groupA)
	e.seedPanelRow("p_9", groupA, panelVersion+1)
	e.configure()
	e.waitPanel("改成这一版", func(p panelRow) bool { return p.syncedVersion == panelVersion })
	if calls := fp.ops(); !slices.Equal(calls, []string{"update p_9"}) {
		t.Fatalf("%v", calls)
	}
	if row := e.panelRow(); row.result != PanelOK || row.panelID != "p_9" {
		t.Fatalf("%+v", row)
	}
}

// 腾讯说库里记着的面板不存在（40030006）：清掉记录、翻列表，没有就重建（只关联目标群）。手动同步每次记一条审计。
func TestPanelGoneRecreated(t *testing.T) {
	e := newEnv(t)
	fp := e.installPanels()
	e.target(groupA)
	e.seedPanelRow("p_gone", groupA, panelVersion)
	e.configure()
	e.autoPanel(panelStart) // 上线时的那次决定，在这里同步地再做一遍
	if calls := fp.ops(); len(calls) != 0 {
		t.Fatalf("已经是最新的，上线时不该调：%v", calls)
	}
	if err := e.rt.SyncPanel(e.ctx, manualActor); err != nil {
		t.Fatal(err)
	}
	if calls := fp.ops(); !slices.Equal(calls, []string{"update p_gone", "list", "create"}) {
		t.Fatalf("%v", calls)
	}
	row := e.panelRow()
	if row.result != PanelOK || row.panelID != "p_1" || row.groupID != groupA || row.oldGroup != "" {
		t.Fatalf("%+v", row)
	}
	if p, _ := fp.get("p_1"); !slices.Equal(p.groups, []string{groupA}) {
		t.Fatalf("%+v", p)
	}
	if got := e.panelAudits(); len(got) != 1 || got[0] != auditLine(byManual, "ok", "manual") {
		t.Fatalf("%v", got)
	}
	// 记着的面板不见了，列表里接管来的那个改的时候也说不存在：一次同步里只重来一次，第二次算失败（40030006，不自动重试），
	// 记录清掉（下一次从列表开始）
	e.exec(`UPDATE qq_panel SET panel_id = 'p_gone2'`)
	fp.set(func(fp *fakePanels) { fp.fault = failOn("update", http.StatusBadRequest, panelNotFound) })
	mark := len(fp.ops())
	if err := e.rt.SyncPanel(e.ctx, manualActor); err != nil {
		t.Fatal(err)
	}
	if calls := fp.ops()[mark:]; !slices.Equal(calls, []string{"update p_gone2", "list", "update p_1"}) {
		t.Fatalf("%v", calls)
	}
	if row := e.panelRow(); row.result != PanelFailed || row.code != 40030006 || row.retryAt != 0 || row.panelID != "" || row.groupID != "" {
		t.Fatalf("%+v", row)
	}
}

// 换了目标群：改面板项，先 add 新群、再 del 旧群。del 旧群只是尽力而为：临时失败时同步照样算成（ok，腾讯那边是最新的），旧群
// 记着，到了退避的时刻接着 del（改面板项、只 del，不再 add），没到时刻的检查不调；目标群换回还没 del 掉的旧群时不再 add 它，只 del
// 刚才那个。一直是成功：自动的不记审计。
func TestPanelTargetChangeAddsThenDeletes(t *testing.T) {
	e := newEnv(t)
	e.user("boss", false)
	fp := e.installPanels()
	fp.set(func(fp *fakePanels) {
		fp.fault = failOn("del", http.StatusServiceUnavailable, `{"message":"UPSTREAM-SECRET"}`, 2, 4)
	})
	e.configure()
	e.confirmIn(groupA)
	e.waitPanel("建好", func(p panelRow) bool { return p.result == PanelOK && p.groupID == groupA })
	tail := func(from int) []string { return fp.ops()[from:] }
	groups := func() []string { p, _ := fp.get("p_1"); return p.groups }

	mark := len(fp.ops())
	e.confirmIn(groupB)
	e.waitPanel("换到 B", func(p panelRow) bool { return p.result == PanelOK && p.attemptGroup == groupB })
	if got := tail(mark); !slices.Equal(got, []string{"update p_1", "add p_1", "del p_1"}) {
		t.Fatalf("%v", got)
	}
	if got := groups(); !slices.Equal(got, []string{groupB}) {
		t.Fatalf("%v", got)
	}

	// 换回 A，del B 临时失败：照样算成，旧群记着，1 分钟后接着 del
	mark = len(fp.ops())
	e.confirmIn(groupA)
	e.waitPanel("换回 A", func(p panelRow) bool { return p.result == PanelOK && p.attemptGroup == groupA })
	if got := tail(mark); !slices.Equal(got, []string{"update p_1", "add p_1", "del p_1"}) {
		t.Fatalf("%v", got)
	}
	row := e.panelRow()
	if row.groupID != groupA || row.oldGroup != groupB || row.errKind != "" || row.failures != 1 ||
		row.retryAt != e.clock.Now().Add(time.Minute).Unix() {
		t.Fatalf("%+v", row)
	}
	if got := groups(); !slices.Equal(got, []string{groupA, groupB}) {
		t.Fatalf("%v", got)
	}
	if st := e.panelStatus(); st.State != PanelOK || !st.Current || st.Error != "" || !st.RetryAt.IsZero() {
		t.Fatalf("旧群没 del 掉也算 ok：%+v", st)
	}
	if logs := e.logs.String(); !strings.Contains(logs, "QQ：指令面板的旧群没 del 掉") || !strings.Contains(logs, "http=503") {
		t.Fatalf("日志：%s", logs)
	}
	mark = len(fp.ops())
	e.clock.Advance(30 * time.Second)
	e.autoPanel(panelCheck)
	if got := tail(mark); len(got) != 0 {
		t.Fatalf("还没到时刻：%v", got)
	}
	e.clock.Advance(30 * time.Second)
	e.autoPanel(panelCheck)
	if got := tail(mark); !slices.Equal(got, []string{"update p_1", "del p_1"}) {
		t.Fatalf("接着 del：%v", got)
	}
	if row := e.panelRow(); row.result != PanelOK || row.groupID != groupA || row.oldGroup != "" || row.retryAt != 0 || row.failures != 0 ||
		!slices.Equal(groups(), []string{groupA}) {
		t.Fatalf("%+v %v", row, groups())
	}
	e.autoPanel(panelCheck)
	if got := tail(mark); len(got) != 2 {
		t.Fatalf("都做完了不该再调：%v", got)
	}

	// 换到 B，del A 又临时失败；接着又换回 A：A 本来就关联着，不再 add，只 del B
	e.confirmIn(groupB)
	e.waitPanel("换到 B、A 还没 del", func(p panelRow) bool { return p.attemptGroup == groupB && p.oldGroup == groupA })
	mark = len(fp.ops())
	e.confirmIn(groupA)
	e.waitPanel("换回 A", func(p panelRow) bool { return p.attemptGroup == groupA && p.oldGroup == "" })
	if got := tail(mark); !slices.Equal(got, []string{"update p_1", "del p_1"}) {
		t.Fatalf("%v", got)
	}
	if row := e.panelRow(); row.result != PanelOK || row.groupID != groupA || row.retryAt != 0 || !slices.Equal(groups(), []string{groupA}) {
		t.Fatalf("%+v %v", row, groups())
	}
	if got := e.panelAudits(); len(got) != 0 {
		t.Fatalf("一直是成功，不记审计：%v", got)
	}
}

// del 旧群永久失败（如 40030012）：不再重试，old_group_id 清掉，记一行日志（带码）；同步算成，状态 ok（目标群看得到面板）。
func TestPanelOldGroupDelGivesUpOnPermanentFailure(t *testing.T) {
	e := newEnv(t)
	e.user("boss", false)
	fp := e.installPanels()
	fp.set(func(fp *fakePanels) {
		fp.fault = failOn("del", http.StatusBadRequest, `{"err_code":40030012,"message":"UPSTREAM-SECRET"}`)
	})
	e.configure()
	e.confirmIn(groupA)
	e.waitPanel("建好", func(p panelRow) bool { return p.result == PanelOK && p.attemptGroup == groupA })
	mark := len(fp.ops())
	e.confirmIn(groupB)
	e.waitPanel("换到 B", func(p panelRow) bool { return p.result == PanelOK && p.attemptGroup == groupB })
	if got := fp.ops()[mark:]; !slices.Equal(got, []string{"update p_1", "add p_1", "del p_1"}) {
		t.Fatalf("%v", got)
	}
	row := e.panelRow()
	if row.groupID != groupB || row.oldGroup != "" || row.retryAt != 0 || row.failures != 0 || row.errKind != "" || row.code != 0 {
		t.Fatalf("%+v", row)
	}
	if st := e.panelStatus(); st.State != PanelOK || !st.Current || st.Code != 0 {
		t.Fatalf("%+v", st)
	}
	if p, _ := fp.get("p_1"); !slices.Equal(p.groups, []string{groupA, groupB}) {
		t.Fatalf("旧群 del 不掉就留着：%+v", p)
	}
	if logs := e.logs.String(); !strings.Contains(logs, "QQ：指令面板 del 旧群失败，不再重试") || !strings.Contains(logs, "code=40030012") {
		t.Fatalf("日志：%s", logs)
	}
	mark = len(fp.ops())
	e.clock.Advance(2 * time.Hour)
	e.autoPanel(panelCheck)
	e.autoPanel(panelStart)
	if got := fp.ops()[mark:]; len(got) != 0 {
		t.Fatalf("不该再 del：%v", got)
	}
}

// 凭据一类的失败（这里是 401 带 11243：换过一次凭证还是这样）：不按时间重试，到了时刻的检查也不试；长连接重新上线时再试一次——能
// 上线说明凭证已经能用了。状态里说上线时再试。别的永久失败（11253）上线也不试，见 TestPanelPermanentFailuresNotRetried。
func TestPanelAuthFailureRetriedWhenOnline(t *testing.T) {
	e := newEnv(t)
	fp := e.installPanels()
	var bad atomic.Bool
	bad.Store(true)
	fp.set(func(fp *fakePanels) {
		fp.fault = func(op string, _ int) *panelFault {
			if op == "list" && bad.Load() {
				return &panelFault{status: http.StatusUnauthorized, body: `{"err_code":11243,"message":"UPSTREAM-SECRET"}`}
			}
			return nil
		}
	})
	e.target(groupA)
	e.configure()
	e.waitPanel("失败", func(p panelRow) bool { return p.result == PanelFailed })
	if calls := fp.ops(); !slices.Equal(calls, []string{"list", "list"}) {
		t.Fatalf("凭证失效先换一个再试一次：%v", calls)
	}
	row := e.panelRow()
	if row.errKind != PanelErrRejected || row.code != 11243 || row.httpStatus != 401 || row.retryAt != 0 {
		t.Fatalf("%+v", row)
	}
	if st := e.panelStatus(); st.State != PanelFailed || !st.RetryOnOnline || !st.RetryAt.IsZero() || st.Code != 11243 {
		t.Fatalf("%+v", st)
	}
	if !strings.Contains(e.logs.String(), "retry_in=online") {
		t.Fatalf("日志：%s", e.logs.String())
	}
	e.clock.Advance(3 * time.Hour)
	e.autoPanel(panelCheck)
	if calls := fp.ops(); len(calls) != 2 {
		t.Fatalf("不按时间重试：%v", calls)
	}
	bad.Store(false)
	e.fake.drop() // 长连接断了，重新上线
	e.waitPanel("上线后再试", func(p panelRow) bool { return p.result == PanelOK })
	if calls := fp.ops(); !slices.Equal(calls, []string{"list", "list", "list", "create"}) {
		t.Fatalf("%v", calls)
	}
	if st := e.panelStatus(); st.State != PanelOK || st.RetryOnOnline {
		t.Fatalf("%+v", st)
	}
	if got := e.panelAudits(); len(got) != 1 || got[0] != auditLine(bySystem, "ok", panelStart) {
		t.Fatalf("%v", got)
	}
}

// 列表里有两个带平台备注的面板（翻到后面几页才有），还有一个带同样备注却是全局生效的：接管最早建的那个（改面板项、add 目标群；
// 不知道它关联着哪些群，不 del），别的一个都不动。
func TestPanelAdoptsEarliestOfOurs(t *testing.T) {
	e := newEnv(t)
	fp := e.installPanels()
	base := time.Now().Add(-time.Hour)
	var list []*fakePanel
	for i := range 9 {
		list = append(list, &fakePanel{id: fmt.Sprintf("other_%d", i), remark: "别人的", target: "specific", groups: []string{"OTHER-GROUP"},
			items: []qqbot.PanelItem{{Type: "command", Name: "x"}}, created: base, version: 1})
	}
	list = append(list,
		&fakePanel{id: "p_new", remark: panelRemark, target: "specific", groups: []string{"OLD-GROUP-SECRET"}, created: base.Add(time.Minute), version: 1},
		&fakePanel{id: "p_all", remark: panelRemark, target: "all", created: base.Add(-time.Hour), version: 1},
		&fakePanel{id: "p_old", remark: panelRemark, target: "specific", groups: []string{"OLD-GROUP-SECRET"}, created: base.Add(-time.Minute), version: 1})
	fp.seed(list...)
	fp.set(func(fp *fakePanels) { fp.pageSize = 5 })
	e.target(groupA) // 库里没有同步记录（如：库是从备份恢复的），腾讯那边有以前建的
	e.configure()
	e.waitPanel("接管", func(p panelRow) bool { return p.attemptAt != 0 })
	if calls := fp.ops(); !slices.Equal(calls, []string{"list", "list", "list", "update p_old", "add p_old"}) {
		t.Fatalf("%v", calls)
	}
	row := e.panelRow()
	if row.result != PanelOK || row.panelID != "p_old" || row.groupID != groupA || row.oldGroup != "" {
		t.Fatalf("%+v", row)
	}
	if p, _ := fp.get("p_old"); !slices.Equal(p.groups, []string{groupA, "OLD-GROUP-SECRET"}) || p.version != 2 || len(p.items) != len(panelItems) {
		t.Fatalf("%+v", p)
	}
	for _, id := range []string{"p_new", "p_all", "other_3"} {
		if p, _ := fp.get(id); p.version != 1 {
			t.Fatalf("%s 不该动：%+v", id, p)
		}
	}
	if !strings.Contains(e.logs.String(), "count=2") {
		t.Fatalf("几个带平台备注的应记一行：%s", e.logs.String())
	}
}

// 已经有 20 个面板（都不是我们的）：翻完列表、建的时候腾讯回 40030013，记永久失败、不自动重试；别人的面板一个都不碰。
func TestPanelLimitReached(t *testing.T) {
	e := newEnv(t)
	fp := e.installPanels()
	for i := range 20 {
		target := "specific"
		if i%5 == 0 {
			target = "all"
		}
		fp.seed(&fakePanel{id: fmt.Sprintf("other_%d", i), remark: fmt.Sprintf("别人的 %d", i), target: target,
			groups: []string{"OTHER-GROUP"}, items: []qqbot.PanelItem{{Type: "command", Name: "x"}}, created: time.Now(), version: 1})
	}
	fp.set(func(fp *fakePanels) { fp.pageSize = 8 })
	e.target(groupA)
	e.configure()
	e.waitPanel("失败", func(p panelRow) bool { return p.result == PanelFailed })
	if calls := fp.ops(); !slices.Equal(calls, []string{"list", "list", "list", "create"}) {
		t.Fatalf("%v", calls)
	}
	row := e.panelRow()
	if row.errKind != PanelErrRejected || row.code != 40030013 || row.retryAt != 0 || row.panelID != "" {
		t.Fatalf("%+v", row)
	}
	if st := e.panelStatus(); st.State != PanelFailed || st.Code != 40030013 || !st.RetryAt.IsZero() {
		t.Fatalf("%+v", st)
	}
	e.clock.Advance(3 * time.Hour)
	e.autoPanel(panelCheck)
	if calls := fp.ops(); len(calls) != 4 || fp.size() != 20 {
		t.Fatalf("不该再试：%v", calls)
	}
	for i := range 20 {
		if p, _ := fp.get(fmt.Sprintf("other_%d", i)); p.version != 1 || !slices.Equal(p.groups, []string{"OTHER-GROUP"}) {
			t.Fatalf("别人的面板被动了：%+v", p)
		}
	}
}

// ───────────────────────── 失败与重试 ─────────────────────────

// 11253（应用没有这个接口的权限）、40030020（内容有安全风险）：只试一次，不排重试；时间过了、重新上线、进程重启都不再自动试；手动
// 同步照样试。日志一行、带码；腾讯的原文不进日志（环境收尾时核对）、不进库、不进审计。
func TestPanelPermanentFailuresNotRetried(t *testing.T) {
	for _, tc := range []struct {
		op    string
		code  int64
		calls []string
	}{
		{"list", 11253, []string{"list"}},
		{"create", 40030020, []string{"list", "create"}},
	} {
		t.Run(strconv.FormatInt(tc.code, 10), func(t *testing.T) {
			e := newEnv(t)
			fp := e.installPanels()
			body := fmt.Sprintf(`{"err_code":%d,"message":"UPSTREAM-SECRET 原文","trace_id":"TRACE-SECRET"}`, tc.code)
			fp.set(func(fp *fakePanels) { fp.fault = failOn(tc.op, http.StatusBadRequest, body) })
			e.target(groupA)
			e.configure()
			e.waitPanel("失败", func(p panelRow) bool { return p.result == PanelFailed })
			row := e.panelRow()
			if row.errKind != PanelErrRejected || row.code != tc.code || row.httpStatus != 400 || row.retryAt != 0 || row.failures != 1 {
				t.Fatalf("%+v", row)
			}
			if st := e.panelStatus(); st.State != PanelFailed || st.Code != tc.code || st.HTTPStatus != 400 || !st.RetryAt.IsZero() {
				t.Fatalf("%+v", st)
			}
			if calls := fp.ops(); !slices.Equal(calls, tc.calls) {
				t.Fatalf("%v", calls)
			}
			e.clock.Advance(3 * time.Hour)
			e.autoPanel(panelCheck)
			e.autoPanel(panelStart)
			e.rt.Stop()
			e.rt = e.newRuntime()
			e.start(e.rt)
			e.autoPanel(panelStart) // 新进程上线时的那次决定，在这里同步地再做一遍
			if calls := fp.ops(); !slices.Equal(calls, tc.calls) {
				t.Fatalf("不该自动再试：%v", calls)
			}
			if err := e.rt.SyncPanel(e.ctx, manualActor); err != nil {
				t.Fatal(err)
			}
			if calls := fp.ops(); !slices.Equal(calls, append(slices.Clone(tc.calls), tc.calls...)) {
				t.Fatalf("手动同步应照样试：%v", calls)
			}
			want := auditLine(byManual, strconv.FormatInt(tc.code, 10), "manual")
			if got := e.panelAudits(); len(got) != 1 || got[0] != want {
				t.Fatalf("%v", got)
			}
			logs := e.logs.String()
			if strings.Count(logs, "QQ：同步指令面板失败") != 2 || !strings.Contains(logs, "code="+strconv.FormatInt(tc.code, 10)) ||
				!strings.Contains(logs, "retry_in=manual") {
				t.Fatalf("日志：%s", logs)
			}
			if n := e.count(`SELECT COUNT(*) FROM qq_panel WHERE COALESCE(panel_id, '') || COALESCE(error_kind, '') || COALESCE(attempt_group, '')
				LIKE '%UPSTREAM%'`); n != 0 {
				t.Fatal("库里有腾讯的原文")
			}
		})
	}
}

// 429：临时失败，退避重试——1 分钟、5 分钟、30 分钟，之后每小时；到时刻之前的检查不调；成功之后清零。自动的只在转变时记审计。
func TestPanelRateLimitedBacksOff(t *testing.T) {
	e := newEnv(t)
	fp := e.installPanels()
	var limited atomic.Bool
	limited.Store(true)
	fp.set(func(fp *fakePanels) {
		fp.fault = func(op string, _ int) *panelFault {
			if op == "list" && limited.Load() {
				return &panelFault{status: http.StatusTooManyRequests, body: `{"message":"UPSTREAM-SECRET"}`}
			}
			return nil
		}
	})
	e.target(groupA)
	e.configure()
	e.waitPanel("第一次", func(p panelRow) bool { return p.attemptAt != 0 })
	for i, wait := range []time.Duration{time.Minute, 5 * time.Minute, 30 * time.Minute, time.Hour, time.Hour} {
		row := e.panelRow()
		if row.result != PanelFailed || row.errKind != PanelErrHTTP || row.httpStatus != 429 || row.code != 0 || row.failures != int64(i+1) ||
			row.retryAt != e.clock.Now().Add(wait).Unix() {
			t.Fatalf("第 %d 次之后：%+v", i+1, row)
		}
		if st := e.panelStatus(); st.State != PanelFailed || st.HTTPStatus != 429 || !st.RetryAt.Equal(e.clock.Now().Add(wait)) {
			t.Fatalf("%+v", st)
		}
		n := len(fp.ops())
		e.clock.Advance(wait - time.Second)
		e.autoPanel(panelCheck)
		if len(fp.ops()) != n {
			t.Fatalf("第 %d 次之后还没到时刻就调了", i+1)
		}
		e.clock.Advance(time.Second)
		e.autoPanel(panelCheck)
		if len(fp.ops()) != n+1 {
			t.Fatalf("第 %d 次之后到了时刻没调：%v", i+1, fp.ops())
		}
	}
	limited.Store(false)
	e.clock.Advance(time.Hour)
	e.autoPanel(panelCheck)
	row := e.panelRow()
	if row.result != PanelOK || row.failures != 0 || row.retryAt != 0 || row.panelID != "p_1" {
		t.Fatalf("%+v", row)
	}
	if got := e.panelAudits(); len(got) != 1 || got[0] != auditLine(bySystem, "ok", "retry") {
		t.Fatalf("%v", got)
	}
}

// 自动同步的审计只记转变：成功转失败一条、失败转失败不记、失败转成功一条；手动的每次都记。
func TestPanelAuditsTransitionsOnly(t *testing.T) {
	e := newEnv(t)
	e.user("boss", false)
	fp := e.installPanels()
	e.configure()
	e.confirmIn(groupA)
	e.waitPanel("建好", func(p panelRow) bool { return p.result == PanelOK })
	fp.set(func(fp *fakePanels) {
		fp.fault = failOn("update", http.StatusServiceUnavailable, `{"message":"UPSTREAM-SECRET"}`)
	})
	e.autoPanel(panelConfirmed)
	e.clock.Advance(time.Minute)
	e.autoPanel(panelCheck)
	if row := e.panelRow(); row.result != PanelFailed || row.failures != 2 {
		t.Fatalf("%+v", row)
	}
	fp.set(func(fp *fakePanels) { fp.fault = nil })
	e.clock.Advance(5 * time.Minute)
	e.autoPanel(panelCheck)
	if err := e.rt.SyncPanel(e.ctx, manualActor); err != nil {
		t.Fatal(err)
	}
	want := []string{
		auditLine(bySystem, "http_503", "confirmed"),
		auditLine(bySystem, "ok", "retry"),
		auditLine(byManual, "ok", "manual"),
	}
	if got := e.panelAudits(); !slices.Equal(got, want) {
		t.Fatalf("%v", got)
	}
	for _, row := range e.panelAudits() {
		if strings.Contains(row, "SECRET") {
			t.Fatalf("审计里有不该有的：%s", row)
		}
	}
}

// 换了 AppID：旧机器人的同步记录作废（腾讯那边的面板不删）；同步途中换了的，迟到的结果不把旧的这一行写回来。
func TestPanelForgottenWithOldApp(t *testing.T) {
	e := newEnv(t)
	e.user("boss", false)
	fp := e.installPanels()
	e.configure()
	e.confirmIn(groupA)
	e.waitPanel("建好", func(p panelRow) bool { return p.result == PanelOK })
	on := true
	if _, err := e.rt.SaveConfig(e.ctx, BotInput{AppID: "102000002", Secret: testSecret, Enabled: &on}, Actor{Username: "admin"}); err != nil {
		t.Fatal(err)
	}
	if n := e.count(`SELECT COUNT(*) FROM qq_panel`); n != 0 {
		t.Fatalf("旧机器人的记录应作废：%d", n)
	}
	if err := writePanel(e.ctx, e.conn, testAppID, panelRow{panelID: "p_1"}, e.clock.Now()); err != nil {
		t.Fatal(err)
	}
	if n := e.count(`SELECT COUNT(*) FROM qq_panel`); n != 0 || fp.size() != 1 {
		t.Fatalf("迟到的结果不该写回旧的那一行：%d，腾讯那边 %d 个", n, fp.size())
	}
}

// ───────────────────────── 规则 ─────────────────────────

// 失败的归类：临时的（退避重试）和永久的（等手动、等变化）。
func TestPanelFailureClassification(t *testing.T) {
	cases := []struct {
		err       error
		kind      string
		temporary bool
	}{
		{&qqbot.APIError{Kind: qqbot.KindNetwork}, PanelErrNetwork, true},
		{&qqbot.APIError{HTTPStatus: 502, Kind: qqbot.KindOther}, PanelErrHTTP, true},
		{&qqbot.APIError{HTTPStatus: 429, Kind: qqbot.KindRateLimited}, PanelErrHTTP, true},
		{&qqbot.APIError{HTTPStatus: 400, Code: 40030009, Kind: qqbot.KindOther}, PanelErrRejected, true},
		{&qqbot.APIError{HTTPStatus: 500, Code: 40099999, Kind: qqbot.KindOther}, PanelErrRejected, true}, // 5xx 带了不认识的码
		{&qqbot.APIError{HTTPStatus: 200, Kind: qqbot.KindUnconfirmed}, PanelErrBadReply, true},
		{&qqbot.APIError{HTTPStatus: 200, Kind: qqbot.KindOther}, PanelErrBadReply, true},
		{&qqbot.APIError{HTTPStatus: 401, Kind: qqbot.KindAuth}, PanelErrHTTP, false},
		{&qqbot.APIError{HTTPStatus: 401, Code: 11243, Kind: qqbot.KindAuth}, PanelErrRejected, false},
		{&qqbot.APIError{HTTPStatus: 200, Code: 11265, Kind: qqbot.KindAuth}, PanelErrRejected, false}, // 封禁
		{&qqbot.APIError{HTTPStatus: 503, Code: 40030020, Kind: qqbot.KindOther}, PanelErrRejected, false},
		{&qqbot.APIError{HTTPStatus: 400, Code: 40030001, Kind: qqbot.KindOther}, PanelErrRejected, false}, // 文档没列进两类的码
		{&qqbot.APIError{HTTPStatus: 404, Kind: qqbot.KindOther}, PanelErrHTTP, false},
		{&qqbot.APIError{HTTPStatus: 302, Kind: qqbot.KindRedirect}, PanelErrHTTP, false},
		{&qqbot.APIError{Kind: qqbot.KindOther}, PanelErrBadReply, false}, // 本地挡下的（编号不能用）
	}
	for code := range permanentPanelCodes {
		cases = append(cases, struct {
			err       error
			kind      string
			temporary bool
		}{&qqbot.APIError{HTTPStatus: 400, Code: code, Kind: qqbot.KindOther}, PanelErrRejected, false})
	}
	for _, tc := range cases {
		if f := panelFailureOf(tc.err); f.kind != tc.kind || f.temporary != tc.temporary {
			t.Errorf("%#v：%+v", tc.err, f)
		}
	}
	wrapped := fmt.Errorf("x: %w", &qqbot.APIError{HTTPStatus: 400, Code: 11253, Kind: qqbot.KindOther})
	if f := panelFailureOf(wrapped); f.kind != PanelErrRejected || f.code != 11253 || f.status != 400 || f.temporary {
		t.Errorf("%+v", f)
	}
	if f := panelFailureOf(errors.New("别的")); f.kind != PanelErrNetwork || !f.temporary {
		t.Errorf("%+v", f)
	}
	for n, want := range map[int64]time.Duration{0: time.Minute, 1: time.Minute, 2: 5 * time.Minute, 3: 30 * time.Minute, 4: time.Hour, 9: time.Hour} {
		if got := panelBackoffFor(n); got != want {
			t.Errorf("第 %d 次：%s", n, got)
		}
	}
}

// 自动同步做不做（目标群刚确认的除外）：时机是每分钟的检查（check）或者长连接上线（start）。
func TestPanelDue(t *testing.T) {
	now := time.Unix(10_000, 0)
	ok := panelRow{panelID: "p", groupID: "A", syncedVersion: panelVersion, result: PanelOK, attemptVersion: panelVersion, attemptGroup: "A", attemptAt: 1}
	failed := func(retry int64) panelRow {
		p := ok
		p.result, p.errKind, p.code, p.httpStatus, p.retryAt = PanelFailed, PanelErrRejected, 40030020, 400, retry
		return p
	}
	authFailed := func(code, status int64) panelRow {
		p := failed(0)
		p.code, p.httpStatus = code, status
		if code == 0 {
			p.errKind = PanelErrHTTP
		}
		return p
	}
	pending := func(retry int64) panelRow { p := ok; p.oldGroup, p.retryAt = "Z", retry; return p }
	cases := []struct {
		name  string
		p     panelRow
		group string
		trig  string
		want  bool
	}{
		{"没同步过", panelRow{}, "A", panelCheck, true},
		{"这一版、这个群", ok, "A", panelCheck, false},
		{"这一版、这个群，上线", ok, "A", panelStart, false},
		{"换了目标群", ok, "B", panelCheck, true},
		{"版本不同", func() panelRow { p := ok; p.syncedVersion = panelVersion + 1; return p }(), "A", panelStart, true},
		{"旧群还没 del、没排时刻", pending(0), "A", panelCheck, true},
		{"旧群还没 del、没到时刻", pending(now.Unix() + 1), "A", panelCheck, false},
		{"旧群还没 del、到了时刻", pending(now.Unix()), "A", panelCheck, true},
		{"临时失败、没到时刻", failed(now.Unix() + 1), "A", panelCheck, false},
		{"临时失败、没到时刻，上线", failed(now.Unix() + 1), "A", panelStart, false},
		{"临时失败、到了时刻", failed(now.Unix()), "A", panelCheck, true},
		{"永久失败", failed(0), "A", panelCheck, false},
		{"永久失败，上线", failed(0), "A", panelStart, false},
		{"凭据失败（11243）", authFailed(11243, 401), "A", panelCheck, false},
		{"凭据失败（11243），上线", authFailed(11243, 401), "A", panelStart, true},
		{"凭据失败（401 没有码），上线", authFailed(0, 401), "A", panelStart, true},
		{"凭据失败（AppSecret 不对 100016），上线", authFailed(100016, 200), "A", panelStart, true},
		{"永久失败、换了目标群", failed(0), "B", panelCheck, true},
		// 别的版本同步成功过、也在那一版上永久失败了，现在是这一版：内容变了，再试
		{"永久失败、换了版本", func() panelRow {
			p := failed(0)
			p.attemptVersion, p.syncedVersion = panelVersion+1, panelVersion+1
			return p
		}(), "A", panelCheck, true},
		// 这一版同步成功过，后来别的版本上的失败不算数：腾讯那边就是这一版
		{"别的版本上失败过", func() panelRow { p := failed(0); p.attemptVersion = panelVersion + 1; return p }(), "A", panelCheck, false},
	}
	for _, tc := range cases {
		if got := tc.p.due(tc.group, now, tc.trig); got != tc.want {
			t.Errorf("%s：%v", tc.name, got)
		}
	}
}
