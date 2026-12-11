package works

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"arris/internal/apperr"
	"arris/internal/audit"
	"arris/internal/catalog"
	"arris/internal/db"
	"arris/internal/db/dbtest"
	"arris/internal/flow"
	"arris/internal/netease"
)

// fakeNE 是假的网易（作品操作这一层）：作品列表里每件作品的状态、apply_review_time；写请求按脚本回答，记下每一次。
type fakeNE struct {
	mu      sync.Mutex
	now     func() time.Time
	items   map[string]*fakeItem
	writes  []fakeWrite
	script  []string // 下一个写请求怎么回（用掉一个少一个）：ok、rejected、no_login、timeout（不生效）、applied_unknown（生效了但结果不明）、queue（is_check_apply false 时要求排队确认）、not_sent
	lists   int
	listErr error
	// incomplete：作品列表不完整（网易说的件数比给的多）。
	incomplete bool
	// detail：作品编号 → 详情原文（挂到主包读主包、这件作品）；没有的读详情回 404。
	detail map[string]string
	reads  []string
}

type fakeItem struct {
	status, reviewTime string
	hidden             bool   // 作品列表里不给（已删作品的残留）
	appoint            string // 列表里的 appoint_online_time
}

type fakeWrite struct {
	itemID, op string
	body       map[string]any
	raw        []byte
}

func (f *fakeNE) OperateWork(_ context.Context, _ int64, itemID, op string, body []byte) (*netease.WriteResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var b map[string]any
	_ = json.Unmarshal(body, &b)
	f.writes = append(f.writes, fakeWrite{itemID: itemID, op: op, body: b, raw: body})
	how := "ok"
	if len(f.script) > 0 {
		how, f.script = f.script[0], f.script[1:]
	}
	apply := func() {
		it := f.items[itemID]
		switch op {
		case netease.WorkApplyReview:
			it.status, it.reviewTime = netease.ItemStatusReviewing, f.now().UTC().Format("2006-01-02T15:04:05.000000+00:00")
		case netease.WorkCancelReview:
			it.status = netease.ItemStatusInit
		case netease.WorkOnline:
			it.status = netease.ItemStatusOnline
		case netease.WorkAppointOnline:
			if t, ok := b["appoint_online_time"].(string); ok {
				it.appoint = strings.Replace(t, " ", "T", 1) + "+08:00" // 列表里的写法没见过：这里给 RFC 3339
			} else {
				it.appoint = ""
			}
		case netease.WorkDelete:
			delete(f.items, itemID)
			delete(f.detail, itemID)
		case netease.WorkSelfTest:
			it.status = netease.ItemStatusSelfTest
		case netease.WorkCancelSelfTest:
			it.status = netease.ItemStatusInit
		case netease.WorkChangePrice:
			// 改价：详情里的三个价格字段换成发来的。
			var d map[string]any
			_ = json.Unmarshal([]byte(f.detail[itemID]), &d)
			if d == nil {
				d = map[string]any{}
			}
			for _, k := range []string{"price", "price_rank", "price_type"} {
				d[k] = b[k]
			}
			text, _ := json.Marshal(d)
			f.detail[itemID] = string(text)
		}
	}
	switch how {
	case "rejected":
		return &netease.WriteResult{Outcome: netease.WriteRejected, HTTPStatus: 200, Status: "params error", Body: []byte(`{"status":"params error","errors":{"apply_review_text":["含有非法字符"]}}`),
			Errors: json.RawMessage(`{"apply_review_text":["含有非法字符"]}`)}, nil
	case "no_login":
		return &netease.WriteResult{Outcome: netease.WriteNotLoggedIn, HTTPStatus: 200, Status: "no_login"}, nil
	case "timeout":
		return &netease.WriteResult{Outcome: netease.WriteUnknown, Reason: "没拿到回复：请求超时"}, nil
	case "applied_unknown":
		apply()
		return &netease.WriteResult{Outcome: netease.WriteUnknown, HTTPStatus: 502, Reason: "HTTP 502"}, nil
	case "not_sent":
		return nil, errors.New("网易登录已失效，请先重新登录")
	case "queue":
		if b["is_check_apply"] != true {
			return &netease.WriteResult{Outcome: netease.WriteOK, HTTPStatus: 200, Status: "ok", Data: json.RawMessage(`{"need_check_apply":true,"queue_length":12}`)}, nil
		}
	}
	apply()
	return &netease.WriteResult{Outcome: netease.WriteOK, HTTPStatus: 200, Status: "ok", Data: json.RawMessage(`{"need_check_apply":false,"queue_length":0}`)}, nil
}

func (f *fakeNE) ListItems(_ context.Context, _ int64, _ string) (flow.ItemList, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lists++
	if f.listErr != nil {
		return flow.ItemList{}, f.listErr
	}
	out := flow.ItemList{Complete: !f.incomplete}
	for id, it := range f.items {
		if it.hidden {
			continue
		}
		ri := catalog.RemoteItem{ItemID: id, Name: "齿轮工坊", Status: it.status, ApplyReviewTime: it.reviewTime, AppointOnlineTime: it.appoint}
		// 列表行里的定价照详情里的（有的话）。
		var d struct {
			PriceType string `json:"price_type"`
			Price     int64  `json:"price"`
		}
		if json.Unmarshal([]byte(f.detail[id]), &d) == nil {
			ri.PriceType, ri.Price = d.PriceType, d.Price
		}
		out.Items = append(out.Items, ri)
	}
	out.Want = int64(len(out.Items))
	if f.incomplete {
		out.Want++
	}
	return out, nil
}

func (f *fakeNE) ReadItemDetail(_ context.Context, _ int64, _, itemID string) (json.RawMessage, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reads = append(f.reads, itemID)
	d, ok := f.detail[itemID]
	if !ok {
		return nil, errors.New("网易返回错误（HTTP 404）")
	}
	return json.RawMessage(d), nil
}

// WriteItem 是挂到主包的整份往返更新：脚本 ok（照单收下：这件的 dlc_info 换成发来的，主包的名单换成发来的 slave_list）、
// drop_one（收下，但主包的名单少了第一项）、unlisted（回 status fail「关联主包未上架」，什么都不变）、timeout（不变，结果不明）、
// applied_unknown（照单收下，但结果不明）、ignore（回 ok、什么都不变）。
func (f *fakeNE) WriteItem(_ context.Context, _ int64, itemID string, body []byte) (*netease.WriteResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var b map[string]any
	_ = json.Unmarshal(body, &b)
	f.writes = append(f.writes, fakeWrite{itemID: itemID, op: "update", body: b, raw: body})
	how := "ok"
	if len(f.script) > 0 {
		how, f.script = f.script[0], f.script[1:]
	}
	apply := func(dropFirst bool) {
		var m map[string]json.RawMessage
		_ = json.Unmarshal(body, &m)
		var dlc struct {
			Master    map[string]string `json:"master"`
			SlaveList []json.RawMessage `json:"slave_list"`
		}
		_ = json.Unmarshal(m["dlc_info"], &dlc)
		var self map[string]json.RawMessage
		_ = json.Unmarshal([]byte(f.detail[itemID]), &self)
		self["dlc_info"] = m["dlc_info"]
		text, _ := json.Marshal(self)
		f.detail[itemID] = string(text)
		mid := dlc.Master["item_id"]
		var master map[string]json.RawMessage
		_ = json.Unmarshal([]byte(f.detail[mid]), &master)
		var mdlc map[string]json.RawMessage
		_ = json.Unmarshal(master["dlc_info"], &mdlc)
		list := dlc.SlaveList
		if dropFirst && len(list) > 1 {
			list = list[1:]
		}
		lt, _ := json.Marshal(list)
		mdlc["slave_list"] = lt
		mt, _ := json.Marshal(mdlc)
		master["dlc_info"] = mt
		text, _ = json.Marshal(master)
		f.detail[mid] = string(text)
	}
	ok := &netease.WriteResult{Outcome: netease.WriteOK, HTTPStatus: 200, Status: "ok", Data: json.RawMessage(`{"item_id":"` + itemID + `"}`)}
	switch how {
	case "unlisted":
		return &netease.WriteResult{Outcome: netease.WriteRejected, HTTPStatus: 200, Status: "fail", Msg: "关联主包未上架",
			Body: []byte(`{"status":"fail","msg":"关联主包未上架"}`)}, nil
	case "timeout":
		return &netease.WriteResult{Outcome: netease.WriteUnknown, Reason: "没拿到回复：请求超时"}, nil
	case "applied_unknown":
		apply(false)
		return &netease.WriteResult{Outcome: netease.WriteUnknown, HTTPStatus: 502, Reason: "HTTP 502"}, nil
	case "drop_one":
		apply(true)
		return ok, nil
	case "ignore":
		return ok, nil
	}
	apply(false)
	return ok, nil
}

func (f *fakeNE) set(id, status, reviewTime string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.items[id] = &fakeItem{status: status, reviewTime: reviewTime}
}

func (f *fakeNE) writeCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.writes)
}

func (f *fakeNE) failNext(how ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.script = append(f.script, how...)
}

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *clock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

const (
	item1 = "4600000000000000001"
	item2 = "4600000000000000002"
)

type env struct {
	t       *testing.T
	ctx     context.Context
	conn    *sql.DB
	s       *Store
	ne      *fakeNE
	clock   *clock
	op      Actor
	changed int
}

func newEnv(t *testing.T) *env {
	t.Helper()
	e := &env{t: t, ctx: context.Background(), conn: dbtest.New(t), clock: &clock{t: time.Unix(1_800_000_000, 0)}}
	e.ne = &fakeNE{now: e.clock.Now, items: map[string]*fakeItem{}, detail: map[string]string{}}
	e.exec(`INSERT INTO users (id, username, display_name, password_hash, is_active, must_change_password, totp_secret_enc, created_at, updated_at)
		VALUES (1, 'op', '运营', 'x', 1, 0, 'enc', 0, 0)`)
	e.exec(`INSERT INTO netease_accounts (id, label, session_state, is_active, sort_order, created_at, updated_at) VALUES (1, '账号 1', 'ok', 1, 0, 0, 0)`)
	e.exec(`INSERT INTO components (id, account_id, item_id, name, created_at, updated_at) VALUES (1, 1, ?, '齿轮工坊', 0, 0), (2, 1, ?, '别的', 0, 0)`,
		item1, item2)
	e.exec(`INSERT INTO listings (id, component_id, account_id, platform, item_id, status, first_seen_at, last_seen_at) VALUES
		(1, 1, 1, 'pe', ?, 'init', 0, 0), (2, 2, 1, 'pe', ?, 'init', 0, 0)`, item1, item2)
	e.ne.set(item1, netease.ItemStatusInit, "")
	e.ne.set(item2, netease.ItemStatusInit, "")
	e.s = e.newStore()
	e.op = Actor{UserID: 1, Operate: true}
	return e
}

func (e *env) newStore() *Store {
	s := New(e.conn)
	s.Writer, s.Now = e.ne, e.clock.Now
	s.Audit = func(ctx context.Context, q db.Querier, action, target string, detail any) error {
		return audit.Record(ctx, q, audit.System(action, target, detail, e.clock.Now()))
	}
	s.Changed = func() { e.changed++ }
	return s
}

func (e *env) exec(q string, args ...any) {
	e.t.Helper()
	if _, err := e.conn.Exec(q, args...); err != nil {
		e.t.Fatalf("%s：%v", q, err)
	}
}

func (e *env) run() {
	e.t.Helper()
	if _, err := e.s.Run(e.ctx); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) start(listing int64, kind, note string) *OperationView {
	e.t.Helper()
	v, err := e.s.Start(e.ctx, e.op, listing, StartInput{Kind: kind, Note: note})
	if err != nil {
		e.t.Fatalf("发起：%v", err)
	}
	return v
}

func (e *env) get(listing, id int64) *OperationView {
	e.t.Helper()
	v, err := e.s.Get(e.ctx, e.op, listing, id)
	if err != nil {
		e.t.Fatal(err)
	}
	return v
}

func (e *env) listingStatus(id int64) (string, string) {
	e.t.Helper()
	var st, rt string
	if err := e.conn.QueryRow(`SELECT COALESCE(status, ''), COALESCE(apply_review_time, '') FROM listings WHERE id = ?`, id).Scan(&st, &rt); err != nil {
		e.t.Fatal(err)
	}
	return st, rt
}

func (e *env) actions(id int64) []string {
	e.t.Helper()
	rows, err := e.conn.Query(`SELECT action, detail FROM audit_log WHERE target = ? ORDER BY id`, itoa(id))
	if err != nil {
		e.t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var a, d string
		_ = rows.Scan(&a, &d)
		if strings.Contains(d, "reply") || strings.Contains(d, "含有非法字符") {
			e.t.Errorf("审计详情里有回复原文：%s", d)
		}
		out = append(out, strings.TrimPrefix(a, "works.operation_"))
	}
	return out
}

func wantCode(t *testing.T, err error, code string) {
	t.Helper()
	ae, ok := apperr.As(err)
	if !ok || ae.Code != code {
		t.Fatalf("要 %s，得到 %v", code, err)
	}
}

func wantBlocked(t *testing.T, err error, codes ...string) {
	t.Helper()
	var be *BlockedError
	if !errors.As(err, &be) || !slices.Equal(be.Codes, codes) {
		t.Fatalf("要 work_blocked %v，得到 %v", codes, err)
	}
}

// 提审成功：发起落库成 pending；后台先读列表（按读到的状态再判断）、发一次 PUT …/apply_review（{"apply_review_text": 备注,
// "is_check_apply": false}）、再读列表确认 apply_review_time 变了才算 done；平台记的上架项跟着变；通知那边被叫醒；审计不含回复。
func TestApplyReviewDone(t *testing.T) {
	e := newEnv(t)
	v := e.start(1, KindApplyReview, "  测试方法：进存档  ")
	if v.State != StatePending || v.Note != "测试方法：进存档" || v.Path != "items/categories/pe/"+item1+"/apply_review" || v.Method != "PUT" ||
		string(v.Request) != "null" || e.ne.writeCount() != 0 {
		t.Fatalf("发起：%+v", v)
	}
	e.run()
	v = e.get(1, v.ID)
	if v.State != StateDone || v.Attempts != 1 || e.ne.writeCount() != 1 || v.StatusBefore != "init" || v.StatusAfter != "reviewing" ||
		v.ReviewTimeAfter == "" || v.FinishedAt == nil || v.WrittenAt == nil || *v.HTTPStatus != 200 {
		t.Fatalf("提审：%+v", v)
	}
	if string(v.Request) != `{"apply_review_text":"测试方法：进存档","is_check_apply":false}` {
		t.Fatalf("正文：%s", v.Request)
	}
	if st, rt := e.listingStatus(1); st != "reviewing" || rt != v.ReviewTimeAfter || e.changed == 0 {
		t.Fatalf("上架项：%s %s，叫醒 %d 次", st, rt, e.changed)
	}
	if got := e.actions(v.ID); !slices.Equal(got, []string{"started", "result"}) {
		t.Fatalf("审计：%v", got)
	}
	// 再跑一轮不会再发。
	e.run()
	if e.ne.writeCount() != 1 {
		t.Fatal("又发了一次")
	}
}

// 网易明确拒绝：原文照存（status、errors），作品状态不变；能再发起。没登录：没处理（failed），账号用不了时没发（failed）。
func TestApplyReviewRejectedAndNotSent(t *testing.T) {
	e := newEnv(t)
	e.ne.failNext("rejected")
	v := e.start(1, KindApplyReview, "")
	e.run()
	v = e.get(1, v.ID)
	if v.State != StateRejected || v.ErrorCode != "netease_rejected" || v.NeteaseStatus != "params error" ||
		string(v.NeteaseErrors) != `{"apply_review_text":["含有非法字符"]}` {
		t.Fatalf("被拒：%+v", v)
	}
	_ = e.actions(v.ID)
	e.ne.failNext("no_login")
	v = e.start(1, KindApplyReview, "")
	e.run()
	if v = e.get(1, v.ID); v.State != StateFailed || v.ErrorCode != "netease_no_login" {
		t.Fatalf("没登录：%+v", v)
	}
	e.ne.failNext("not_sent")
	v = e.start(1, KindApplyReview, "")
	e.run()
	if v = e.get(1, v.ID); v.State != StateFailed || v.ErrorCode != "netease_unavailable" || e.ne.writeCount() != 3 {
		t.Fatalf("没发出去：%+v", v)
	}
}

// 提审要排队确认：停在 queue_confirm（排队长度给出，没有第二个请求）；确认之后带 is_check_apply: true 再发一次、生效了 done。
// 确认之前作品的状态变了：不发，转成结果不明。
func TestQueueConfirm(t *testing.T) {
	e := newEnv(t)
	e.ne.failNext("queue")
	v := e.start(1, KindApplyReview, "备注")
	e.run()
	v = e.get(1, v.ID)
	if v.State != StateQueueConfirm || v.QueueLength == nil || *v.QueueLength != 12 || e.ne.writeCount() != 1 || v.Can.ConfirmQueue ||
		v.ConfirmAfter == nil || *v.ConfirmAfter != e.clock.Now().Unix()+int64(ConfirmWait/time.Second) ||
		!v.Can.Check || len(v.Blockers) != 0 || !slices.ContainsFunc(v.Unverified, func(u Unverified) bool { return strings.Contains(u.Key, "确认排队") }) {
		t.Fatalf("排队：%+v", v)
	}
	// 同一件作品不能再发起；别的作品（同一个账号）可以。
	_, err := e.s.Start(e.ctx, e.op, 1, StartInput{Kind: KindApplyReview})
	wantBlocked(t, err, "operation_open")
	e.run()
	if e.ne.writeCount() != 1 {
		t.Fatal("没确认就再发了")
	}
	// 离第一次请求不到 3 分钟不让确认（r11 W2），带 Retry-After。
	_, err = e.s.ConfirmQueue(e.ctx, e.op, 1, v.ID)
	var re *RetryError
	if !errors.As(err, &re) || re.RetryAfterSeconds() != int64(ConfirmWait/time.Second) {
		t.Fatalf("太早：%v", err)
	}
	wantCode(t, err, "confirm_too_soon")
	e.clock.Advance(ConfirmWait)
	if v = e.get(1, v.ID); !v.Can.ConfirmQueue {
		t.Fatalf("够 3 分钟：%+v", v.Can)
	}
	v, err = e.s.ConfirmQueue(e.ctx, e.op, 1, v.ID)
	if err != nil || v.State != StatePending || !v.CheckApply || v.ConfirmedBy == nil || *v.ConfirmedBy != e.op.UserID ||
		v.ConfirmedByName == nil || *v.ConfirmedByName != "运营" || v.ConfirmedAt == nil || v.ConfirmedByDeleted {
		t.Fatalf("确认排队：%v %+v", err, v)
	}
	e.run()
	v = e.get(1, v.ID)
	if v.State != StateDone || v.Attempts != 2 || e.ne.writeCount() != 2 || string(v.Request) != `{"apply_review_text":"备注","is_check_apply":true}` {
		t.Fatalf("确认之后：%+v", v)
	}
	if got := e.actions(v.ID); !slices.Equal(got, []string{"started", "result", "queue_confirmed", "result"}) {
		t.Fatalf("审计：%v", got)
	}
	_, err = e.s.ConfirmQueue(e.ctx, e.op, 1, v.ID)
	wantCode(t, err, "bad_state")

	// 确认之前状态变了（第一次可能已经生效）：不发，结果不明。
	e.ne.failNext("queue")
	v2 := e.start(2, KindApplyReview, "")
	e.run()
	e.ne.set(item2, netease.ItemStatusReviewing, "2026-12-09T09:00:00.000000+00:00")
	e.clock.Advance(ConfirmWait)
	if _, err := e.s.ConfirmQueue(e.ctx, e.op, 2, v2.ID); err != nil {
		t.Fatal(err)
	}
	e.run()
	if v2 = e.get(2, v2.ID); v2.State != StateUnknown || v2.ErrorCode != "changed_before_confirm" || e.ne.writeCount() != 3 {
		t.Fatalf("确认之前变了：%+v，写了 %d 次", v2, e.ne.writeCount())
	}
}

// 超时（结果不明）：没有第二个请求；核对——没生效：离那一次写不到 10 分钟不能定成没生效，之后的核对显示没生效才行；定成
// 没生效之后能再发起。生效了（回 502 但改好了）：核对 effective，定成生效了。
func TestUnknownCheckResolve(t *testing.T) {
	e := newEnv(t)
	e.ne.failNext("timeout")
	v := e.start(1, KindApplyReview, "")
	e.run()
	v = e.get(1, v.ID)
	if v.State != StateUnknown || v.ErrorCode != "write_unknown" || e.ne.writeCount() != 1 || v.ResolveAfter == nil || v.Can.ResolveNotDone {
		t.Fatalf("超时：%+v", v)
	}
	e.run()
	if e.ne.writeCount() != 1 {
		t.Fatal("结果不明之后又发了")
	}
	_, err := e.s.Resolve(e.ctx, e.op, 1, v.ID, ResolveInput{Decision: DecisionNotDone, ConfirmedOnNeteaseWeb: false})
	wantCode(t, err, "check_required")
	if v, err = e.s.Check(e.ctx, e.op, 1, v.ID); err != nil || v.Check == nil || v.Check.Outcome != OutcomeNotEffective || v.Can.ResolveDone {
		t.Fatalf("核对：%v %+v", err, v.Check)
	}
	_, err = e.s.Resolve(e.ctx, e.op, 1, v.ID, ResolveInput{Decision: DecisionDone, ConfirmedOnNeteaseWeb: false})
	wantCode(t, err, "check_not_effective")
	_, err = e.s.Resolve(e.ctx, e.op, 1, v.ID, ResolveInput{Decision: DecisionNotDone, ConfirmedOnNeteaseWeb: false})
	wantCode(t, err, "resolve_too_soon")
	e.clock.Advance(ResolveWait)
	_, err = e.s.Resolve(e.ctx, e.op, 1, v.ID, ResolveInput{Decision: DecisionNotDone, ConfirmedOnNeteaseWeb: false})
	wantCode(t, err, "check_too_early")
	_, err = e.s.Start(e.ctx, e.op, 1, StartInput{Kind: KindApplyReview})
	wantBlocked(t, err, "operation_open")
	v, _ = e.s.Check(e.ctx, e.op, 1, v.ID)
	if !v.Can.ResolveNotDone {
		t.Fatalf("等够之后核对：%+v", v.Can)
	}
	_, err = e.s.Resolve(e.ctx, e.op, 1, v.ID, ResolveInput{Decision: "maybe", ConfirmedOnNeteaseWeb: false})
	wantCode(t, err, "bad_decision")
	if v, err = e.s.Resolve(e.ctx, e.op, 1, v.ID, ResolveInput{Decision: DecisionNotDone, ConfirmedOnNeteaseWeb: false}); err != nil || v.State != StateNotDone || v.Resolution != DecisionNotDone ||
		v.ResolvedBy == nil || v.FinishedAt == nil {
		t.Fatalf("定成没生效：%v %+v", err, v)
	}
	if got := e.actions(v.ID); !slices.Equal(got, []string{"started", "result", "checked", "checked", "resolved"}) {
		t.Fatalf("审计：%v", got)
	}
	// 定成没生效之后能再发起。
	v = e.start(1, KindApplyReview, "")
	e.run()
	if v = e.get(1, v.ID); v.State != StateDone {
		t.Fatalf("再发起：%+v", v)
	}

	// 回 502 但生效了：核对 effective → 定成生效了。
	e.ne.failNext("applied_unknown")
	v = e.start(2, KindApplyReview, "")
	e.run()
	v, _ = e.s.Check(e.ctx, e.op, 2, e.get(2, v.ID).ID)
	if v.Check.Outcome != OutcomeEffective || !v.Can.ResolveDone {
		t.Fatalf("生效了：%+v", v.Check)
	}
	_, err = e.s.Resolve(e.ctx, e.op, 2, v.ID, ResolveInput{Decision: DecisionNotDone, ConfirmedOnNeteaseWeb: false})
	wantCode(t, err, "check_not_conclusive")
	if v, err = e.s.Resolve(e.ctx, e.op, 2, v.ID, ResolveInput{Decision: DecisionDone, ConfirmedOnNeteaseWeb: false}); err != nil || v.State != StateDone {
		t.Fatalf("定成生效了：%v %+v", err, v)
	}
}

// 撤回提审：审核中时 PUT …/cancel_review（正文 {}），状态回到不是审核中才算 done；不能带备注。
func TestCancelReview(t *testing.T) {
	e := newEnv(t)
	e.exec(`UPDATE listings SET status = 'reviewing' WHERE id = 1`)
	e.ne.set(item1, netease.ItemStatusReviewing, "2026-12-09T09:00:00.000000+00:00")
	_, err := e.s.Start(e.ctx, e.op, 1, StartInput{Kind: KindCancelReview, Note: "x"})
	wantCode(t, err, "bad_note")
	_, err = e.s.Start(e.ctx, e.op, 1, StartInput{Kind: KindApplyReview})
	wantBlocked(t, err, "status_not_allowed")
	v := e.start(1, KindCancelReview, "")
	e.run()
	if v = e.get(1, v.ID); v.State != StateDone || string(v.Request) != "{}" || v.StatusAfter != "init" ||
		v.Path != "items/categories/pe/"+item1+"/cancel_review" {
		t.Fatalf("撤回：%+v", v)
	}
}

// 状态不允许时不发：平台记的不允许 → 发起就挡；平台记的允许、刚读到的不允许 → 后台不发（failed status_not_allowed）。读列表
// 失败也不发。
func TestStatusNotAllowedNotSent(t *testing.T) {
	e := newEnv(t)
	e.exec(`UPDATE listings SET status = 'online' WHERE id = 1`)
	_, err := e.s.Start(e.ctx, e.op, 1, StartInput{Kind: KindApplyReview})
	wantBlocked(t, err, "status_not_allowed")
	p, err := e.s.Preview(e.ctx, e.op, 1, StartInput{Kind: KindApplyReview, Note: "备注"})
	if err != nil || len(p.Blockers) != 1 || p.Blockers[0].Code != "status_not_allowed" || !strings.Contains(p.Blockers[0].Detail, "已上架") ||
		string(p.Body) != `{"apply_review_text":"备注","is_check_apply":false}` || !slices.Equal(p.AllowedStatuses, []string{"init", "reject"}) {
		t.Fatalf("预览：%+v %v", p, err)
	}
	e.exec(`UPDATE listings SET status = 'init' WHERE id = 1`)
	e.ne.set(item1, netease.ItemStatusOnline, "")
	v := e.start(1, KindApplyReview, "")
	e.run()
	if v = e.get(1, v.ID); v.State != StateFailed || v.ErrorCode != "status_not_allowed" || e.ne.writeCount() != 0 {
		t.Fatalf("刚读到的不允许：%+v", v)
	}
	if st, _ := e.listingStatus(1); st != "online" {
		t.Fatalf("读到的没镜像进上架项：%s", st)
	}
	e.exec(`UPDATE listings SET status = 'init' WHERE id = 2`)
	e.ne.listErr = errors.New("网易那边出错")
	v = e.start(2, KindApplyReview, "")
	e.run()
	if v = e.get(2, v.ID); v.State != StateFailed || v.ErrorCode != "list_failed" || e.ne.writeCount() != 0 {
		t.Fatalf("读列表失败：%+v", v)
	}
	// reject 的作品放行，未核实里单列。
	e.ne.listErr = nil
	e.exec(`UPDATE listings SET status = 'reject' WHERE id = 1`)
	p, _ = e.s.Preview(e.ctx, e.op, 1, StartInput{Kind: KindApplyReview})
	if len(p.Blockers) != 0 || !slices.ContainsFunc(p.Unverified, func(u Unverified) bool { return strings.Contains(u.Key, "reject") }) {
		t.Fatalf("reject：%+v", p)
	}
}

// 同一个账号同一时间只写一样：有提交在发、有作品操作排着时不放行；同一件作品有结果不明的提交时不放行；后台真的发之前在事务里
// 再查一遍（发起之后才开始发送的提交照样挡住，没发）。
func TestAccountAndItemBusy(t *testing.T) {
	e := newEnv(t)
	e.exec(`INSERT INTO submissions (id, kind, account_id, platform, listing_id, title, form, initial_form_digest, state, created_by, created_at, updated_at)
		VALUES (7, 'update', 1, 'pe', 2, 't', '{}', ?, 'sending', 1, 0, 0)`, strings.Repeat("0", 64))
	_, err := e.s.Start(e.ctx, e.op, 1, StartInput{Kind: KindApplyReview})
	wantBlocked(t, err, "account_busy")
	_, err = e.s.Start(e.ctx, e.op, 2, StartInput{Kind: KindApplyReview})
	wantBlocked(t, err, "account_busy", "submission_open")
	e.exec(`UPDATE submissions SET state = 'unknown' WHERE id = 7`)
	_, err = e.s.Start(e.ctx, e.op, 2, StartInput{Kind: KindApplyReview})
	wantBlocked(t, err, "submission_open")
	// 排着一个操作：同账号的别的作品不放行。
	v := e.start(1, KindApplyReview, "")
	_, err = e.s.Start(e.ctx, e.op, 2, StartInput{Kind: KindApplyReview})
	wantBlocked(t, err, "account_busy", "submission_open")
	// 发起之后、后台发之前开始了发送：不发。
	e.exec(`UPDATE submissions SET state = 'sending', listing_id = 2 WHERE id = 7`)
	e.run()
	if v = e.get(1, v.ID); v.State != StateFailed || v.ErrorCode != "account_busy" || e.ne.writeCount() != 0 {
		t.Fatalf("后台再查：%+v", v)
	}
}

// 进程在 writing 时退出：重启后一律结果不明，不再发；pending 的接着做。
func TestRestartWritingIsUnknown(t *testing.T) {
	e := newEnv(t)
	v2 := e.start(2, KindApplyReview, "")
	e.exec(`INSERT INTO work_operations (listing_id, account_id, platform, item_id, kind, state, attempts, started_by, created_at, updated_at,
		written_at) VALUES (1, 1, 'pe', ?, 'apply_review', 'writing', 1, 1, 0, 0, 0)`, item1)
	v := &OperationView{ID: v2.ID + 1}
	e.s = e.newStore()
	e.run()
	if v = e.get(1, v.ID); v.State != StateUnknown || v.ErrorCode != "interrupted" {
		t.Fatalf("writing：%+v", v)
	}
	if v2 = e.get(2, v2.ID); v2.State != StateDone || e.ne.writeCount() != 1 {
		t.Fatalf("pending：%+v，写了 %d 次", v2, e.ne.writeCount())
	}
}

// 审核备注：最多 500 字、不能有 HTML 标签和控制字符；kind 不对；没有 works.operate；不是手机版；服务没接上网易。
func TestStartValidation(t *testing.T) {
	e := newEnv(t)
	for _, note := range []string{strings.Repeat("字", MaxNoteRunes+1), "<b>粗</b>", "a</p>", "响\x07铃"} {
		_, err := e.s.Start(e.ctx, e.op, 1, StartInput{Kind: KindApplyReview, Note: note})
		wantCode(t, err, "bad_note")
	}
	if n, err := NormalizeNote("版本 < 2，a>b\r\n第二行"); err != nil || n != "版本 < 2，a>b\n第二行" {
		t.Fatalf("%q %v", n, err)
	}
	_, err := e.s.Start(e.ctx, e.op, 1, StartInput{Kind: "self-test-apply"}) // 网易的路径名不是种类
	wantCode(t, err, "bad_kind")
	_, err = e.s.Start(e.ctx, Actor{UserID: 1}, 1, StartInput{Kind: KindApplyReview})
	wantCode(t, err, "forbidden")
	_, err = e.s.Start(e.ctx, e.op, 99, StartInput{Kind: KindApplyReview})
	wantCode(t, err, "not_found")
	e.exec(`UPDATE listings SET platform = 'pc' WHERE id = 2`)
	_, err = e.s.Start(e.ctx, e.op, 2, StartInput{Kind: KindApplyReview})
	wantBlocked(t, err, "not_supported")
	e.s.Writer = nil
	_, err = e.s.Start(e.ctx, e.op, 1, StartInput{Kind: KindApplyReview})
	wantBlocked(t, err, "sender_unavailable")
	sub := int64(42)
	e.s.Writer = e.ne
	_, err = e.s.Start(e.ctx, e.op, 1, StartInput{Kind: KindApplyReview, SubmissionID: &sub})
	wantCode(t, err, "bad_submission")
}

// 作品的样子、能做什么、最近的操作（新的在前、翻页）；提交详情里的摘要。
func TestListAndSummary(t *testing.T) {
	e := newEnv(t)
	for range 3 {
		e.ne.failNext("rejected")
		e.start(1, KindApplyReview, "")
		e.run()
	}
	w, err := e.s.List(e.ctx, e.op, 1, 0, 2)
	if err != nil || len(w.Operations) != 2 || !w.HasMore || w.Operations[0].ID < w.Operations[1].ID || !w.Can.ApplyReview || w.Can.CancelReview ||
		len(w.Can.Blockers[KindCancelReview]) != 1 || w.Status != "init" || w.Name != "齿轮工坊" || !w.Can.AttachMaster || w.Dlc != nil ||
		w.MasterCandidates == nil {
		t.Fatalf("%+v %v", w, err)
	}
	w2, _ := e.s.List(e.ctx, e.op, 1, w.Operations[1].ID, 2)
	if len(w2.Operations) != 1 || w2.HasMore {
		t.Fatalf("下一页：%+v", w2)
	}
	sm, err := e.s.Summary(e.ctx, e.op, 1)
	if err != nil || sm.LastOperation == nil || sm.LastOperation.State != StateRejected || !sm.Can.ApplyReview {
		t.Fatalf("摘要：%+v %v", sm, err)
	}
	if _, err := e.s.List(e.ctx, Actor{UserID: 1}, 1, 0, 0); err == nil {
		t.Fatal("没有 works.operate 也能看")
	}
	if sm, err := e.s.Summary(e.ctx, e.op, 99); sm != nil || err != nil {
		t.Fatalf("不存在的上架项：%+v %v", sm, err)
	}
}

// 核对的判断。
func TestEffect(t *testing.T) {
	cases := []struct {
		kind, sb, tb, s, tm string
		found               bool
		want                string
	}{
		{KindApplyReview, "init", "", "reviewing", "T1", true, OutcomeEffective},
		{KindApplyReview, "reject", "T0", "reject", "T1", true, OutcomeEffective}, // 机审几秒内又驳回：只有提审时间变了
		{KindApplyReview, "reject", "T0", "reject", "T0", true, OutcomeNotEffective},
		{KindApplyReview, "init", "", "preparing", "", true, OutcomeEffective},
		{KindApplyReview, "init", "", "online", "", true, OutcomeUnclear},
		{KindApplyReview, "init", "", "", "", false, OutcomeUnclear},
		{KindCancelReview, "reviewing", "T0", "init", "T0", true, OutcomeEffective},
		{KindCancelReview, "reviewing", "T0", "reviewing", "T0", true, OutcomeNotEffective},
		{KindCancelReview, "reviewing", "T0", "reject", "T1", true, OutcomeUnclear},
	}
	for _, c := range cases {
		if got, _ := effect(c.kind, c.sb, c.tb, c.s, c.tm, c.found); got != c.want {
			t.Errorf("%+v：%s", c, got)
		}
	}
}

// 排着超过 10 分钟还没开始发的不再发（stale_pending）：第一次发起的记成 failed，确认排队之后的回到等确认排队；挂到主包一样；
// 过期之后能重新发起。
func TestStalePending(t *testing.T) {
	e := newEnv(t)
	v := e.start(1, KindApplyReview, "")
	e.clock.Advance(StaleAfter)
	e.run()
	if v = e.get(1, v.ID); v.State != StateFailed || v.ErrorCode != "stale_pending" || e.ne.writeCount() != 0 || e.ne.lists != 0 {
		t.Fatalf("过期：%+v，写 %d 次、读列表 %d 次", v, e.ne.writeCount(), e.ne.lists)
	}
	if got := e.actions(v.ID); !slices.Equal(got, []string{"started", "result"}) {
		t.Fatalf("审计：%v", got)
	}
	v = e.start(1, KindApplyReview, "")
	e.clock.Advance(StaleAfter - time.Second)
	e.run()
	if v = e.get(1, v.ID); v.State != StateDone || e.ne.writeCount() != 1 {
		t.Fatalf("没过期的照常发：%+v", v)
	}

	// 确认排队之后排着过期：回到等确认排队，可以再确认。
	e.ne.failNext("queue")
	v2 := e.start(2, KindApplyReview, "")
	e.run()
	e.clock.Advance(ConfirmWait)
	if _, err := e.s.ConfirmQueue(e.ctx, e.op, 2, v2.ID); err != nil {
		t.Fatal(err)
	}
	e.clock.Advance(StaleAfter + time.Minute)
	e.run()
	if v2 = e.get(2, v2.ID); v2.State != StateQueueConfirm || v2.ErrorCode != "stale_pending" || e.ne.writeCount() != 2 || !v2.Can.ConfirmQueue {
		t.Fatalf("确认之后过期：%+v，写 %d 次", v2, e.ne.writeCount())
	}

	// 挂到主包。
	a := attachEnv(t)
	o := a.attach()
	a.clock.Advance(StaleAfter)
	a.run()
	if o = a.get(1, o.ID); o.State != StateFailed || o.ErrorCode != "stale_pending" || a.ne.writeCount() != 0 || len(a.ne.reads) != 0 {
		t.Fatalf("挂到主包过期：%+v", o)
	}
}

// 作品列表不完整：发之前没看到这件 → 不发（list_incomplete）；核对时没看到 → 409 list_incomplete、不记。
func TestListIncomplete(t *testing.T) {
	e := newEnv(t)
	e.ne.incomplete = true
	e.ne.items[item1].hidden = true
	v := e.start(1, KindApplyReview, "")
	e.run()
	if v = e.get(1, v.ID); v.State != StateFailed || v.ErrorCode != "list_incomplete" || e.ne.writeCount() != 0 {
		t.Fatalf("发之前：%+v", v)
	}
	e.ne.incomplete, e.ne.items[item1].hidden = false, false
	e.ne.failNext("timeout")
	v = e.start(1, KindApplyReview, "")
	e.run()
	if v = e.get(1, v.ID); v.State != StateUnknown {
		t.Fatalf("超时：%+v", v)
	}
	e.ne.incomplete, e.ne.items[item1].hidden = true, true
	_, err := e.s.Check(e.ctx, e.op, 1, v.ID)
	wantCode(t, err, "list_incomplete")
	if v = e.get(1, v.ID); v.Check != nil || slices.Contains(e.actions(v.ID), "checked") {
		t.Fatalf("不完整也记了核对：%+v", v)
	}
	// 列表不完整但看到了这件：照常核对。
	e.ne.items[item1].hidden = false
	if v, err = e.s.Check(e.ctx, e.op, 1, v.ID); err != nil || v.Check == nil || v.Check.Outcome != OutcomeNotEffective {
		t.Fatalf("看到了：%v %+v", err, v)
	}
}

// W1 的复现（原 TestR11UnclearStuck）：结果不明之后核对"看不出来"（状态变了、apply_review_time 没给）——由人在网易的网页上
// 看过之后定结论：要带 confirmed_on_netease_web（没带 400）、离那一次写 10 分钟（不到 409 resolve_too_soon）；done、not_done
// 都能定；审计记下当时核对读到的状态、提审时间和原因。定了之后这件作品能再发起操作。
func TestUnclearResolvedByHuman(t *testing.T) {
	e := newEnv(t)
	e.ne.failNext("timeout")
	v := e.start(1, KindApplyReview, "")
	e.run()
	// 网易其实收下了：机审几秒内驳回，列表里状态是 reject，但这一行没有 apply_review_time。
	e.ne.set(item1, netease.ItemStatusReject, "")
	v, err := e.s.Check(e.ctx, e.op, 1, v.ID)
	if err != nil || v.Check.Outcome != OutcomeUnclear || !v.Can.ResolveNeedsWeb || v.Can.ResolveDone || v.Can.ResolveNotDone {
		t.Fatalf("核对：%v %+v %+v", err, v.Check, v.Can)
	}
	wantCode(t, e.s.CheckResolve(e.ctx, e.op, 1, v.ID, ResolveInput{Decision: DecisionDone, ConfirmedOnNeteaseWeb: false}), "confirmation_required")
	_, err = e.s.Resolve(e.ctx, e.op, 1, v.ID, ResolveInput{Decision: DecisionDone, ConfirmedOnNeteaseWeb: true})
	wantCode(t, err, "resolve_too_soon")
	e.clock.Advance(ResolveWait)
	if v = e.get(1, v.ID); !v.Can.ResolveDone || !v.Can.ResolveNotDone || !v.Can.ResolveNeedsWeb {
		t.Fatalf("够 10 分钟：%+v", v.Can)
	}
	if v, err = e.s.Resolve(e.ctx, e.op, 1, v.ID, ResolveInput{Decision: DecisionDone, ConfirmedOnNeteaseWeb: true}); err != nil || v.State != StateDone || v.Resolution != DecisionDone {
		t.Fatalf("定成生效：%v %+v", err, v)
	}
	var detail string
	_ = e.conn.QueryRow(`SELECT detail FROM audit_log WHERE action = ? AND target = ?`, ActionResolved, itoa(v.ID)).Scan(&detail)
	if !strings.Contains(detail, `"confirmed_on_netease_web":true`) || !strings.Contains(detail, `"check_status":"reject"`) ||
		!strings.Contains(detail, `"check_reason"`) {
		t.Fatalf("审计：%s", detail)
	}
	// 定成没生效也行。
	e.ne.set(item2, netease.ItemStatusInit, "")
	e.ne.failNext("timeout")
	w := e.start(2, KindApplyReview, "")
	e.run()
	e.ne.items[item2].hidden = true
	if w, err = e.s.Check(e.ctx, e.op, 2, w.ID); err != nil || w.Check.Outcome != OutcomeUnclear {
		t.Fatalf("核对：%v %+v", err, w.Check)
	}
	e.clock.Advance(ResolveWait)
	if w, err = e.s.Resolve(e.ctx, e.op, 2, w.ID, ResolveInput{Decision: DecisionNotDone, ConfirmedOnNeteaseWeb: true}); err != nil || w.State != StateNotDone {
		t.Fatalf("定成没生效：%v %+v", err, w)
	}
	e.ne.items[item2].hidden = false
	if _, err := e.s.Start(e.ctx, e.op, 2, StartInput{Kind: KindApplyReview}); err != nil {
		t.Fatalf("再发起：%v", err)
	}
}
