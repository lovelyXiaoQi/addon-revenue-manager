package api

// b116 端到端回归测试的装置：真的服务端（harness 的处理链）+ 真的账号管理器（accounts.Manager + netease.Client，对着假网易）+
// 照 cmd/arris/serve.go 接起来的提交、作品操作、表单配置、通知、调度器。后台都不自己跑：测试用 runSends、runWorks、evaluate、
// refreshListings 显式地"跑一轮"，时钟是 harness 的可拨动时钟（账号管理器的限速等待也拨它，不真等）。

import (
	"context"
	"crypto/md5"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"arris/internal/accounts"
	"arris/internal/flow"
	"arris/internal/formconfig"
	"arris/internal/netease"
	"arris/internal/notify"
	"arris/internal/works"
)

// 假网易里一开始就有的作品（账号"主账号"，手机版）：在架的主包、它名单里的 6 项（4 件在架、1 件 init、1 项残留——不在作品
// 列表里、读详情 404，真机 2026-12-09 的样子）、一件带长期折扣的、一件 20000 钻石的。
const (
	e2eMaster   = "4692000000000000050"
	e2eSlaveA   = "4692000000000000051"
	e2eSlaveB   = "4692000000000000052"
	e2eSlaveC   = "4692000000000000053"
	e2eSlaveD   = "4692000000000000054"
	e2eSlaveI   = "4692000000000000055" // init 的副包
	e2eResidue  = "4692000000000000056" // 名单里的残留
	e2eDiscount = "4692000000000000060" // 600 钻石、带一段到 2030 年的折扣
	e2eTop      = "4692000000000000061" // 20000 钻石（档位 6）
)

type e2eEnv struct {
	*harness
	ne     *e2eNetEase
	mgr    *accounts.Manager
	forms  *formconfig.Store
	syncer *flow.Syncer
	ops    *works.Store
	acc    int64

	member *testUser // 成员（小明）：只用个人访问令牌
	boss   *testUser // 管理员：批准
	op     *testUser // 有 works.operate 的人：发送、作品操作、看审核意见
	viewer *testUser // 只有 items.view：看审核状态、看不到意见原文
	tok    *client   // 成员的令牌（uploads.write）
	bc     *client
	oc     *client
}

func newE2E(t *testing.T) *e2eEnv {
	t.Helper()
	h := newHarness(t)
	e := &e2eEnv{harness: h}
	e.ne = newE2ENetEase(t, h.clock.Now)
	sleep := func(ctx context.Context, d time.Duration) error {
		h.clock.Advance(d)
		return ctx.Err()
	}
	// 账号管理器用 harness 里那一个（pending.Finder、总览、账号接口用的也是它），只把网易客户端换成对着假网易的。
	e.mgr = h.accts.Manager
	e.mgr.Client = &netease.Client{
		HTTP:     &http.Client{Transport: apiOnly{host: e.ne.host, rt: e.ne.srv.Client().Transport}, Timeout: 30 * time.Second},
		APIBase:  e.ne.srv.URL,
		URSBase:  e.ne.srv.URL,
		FileHTTP: &http.Client{Transport: fileTransport{f: e.ne, rt: e.ne.srv.Client().Transport}},
		Now:      h.clock.Now,
		Sleep:    sleep,
	}
	e.mgr.Now, e.mgr.Sleep = h.clock.Now, sleep
	e.mgr.SetMinInterval(0)   // 限速另有专门的测试；这里一个请求拨一次钟会让"3 分钟内""24 小时"这些断言漂
	e.mgr.ForegroundGrace = 0 // 同上（前台优先那条支线只看规则 1：锁空出来先给等着的前台）

	// 表单配置（宣传图图位、资料选项、定价档位）：经账号管理器读，提交和改价共用同一份缓存。
	e.forms = formconfig.New(h.conn)
	e.forms.Now, e.forms.Fetch = h.clock.Now, e.mgr.ReadFormConfig
	h.subs.Slots, h.subs.Forms = e.forms, e.forms
	h.subs.Bases = e.mgr
	h.subs.Sender, h.subs.Catalog = e.mgr, h.cat
	h.subs.Log = newTestLogger(h.logs)

	// 作品操作：同 serve.go。
	e.ops = h.srv.deps.Works
	e.ops.Writer, e.ops.Catalog, e.ops.Changed, e.ops.Log = e.mgr, h.cat, h.notes.ListingsChanged, newTestLogger(h.logs)
	e.ops.Forms, e.ops.Feedback = e.forms, e.mgr
	e.ops.Alert = func(ctx context.Context, a works.SlavesMissing) error {
		_, err := h.notes.Post(ctx, notify.KindDLCSlavesMissing, []notify.Item{e2eSlavesMissingItem(a)})
		return err
	}
	e.ops.AlertRelated = func(ctx context.Context, a works.RelatedChanged) error {
		_, err := h.notes.Post(ctx, notify.KindDLCRelatedChanged, []notify.Item{e2eRelatedChangedItem(a)})
		return err
	}

	// 调度器（定时刷新作品列表、拉流水）：作品列表经它镜像进上架项、组件。
	e.syncer = flow.NewSyncer(h.fl, h.cat, e.mgr, newTestLogger(h.logs))
	e.syncer.Now = h.clock.Now
	e.syncer.FormConfigs = e.forms

	// 网易上已有的作品。
	at := h.clock.Now()
	slaves := []string{e2eSlaveA, e2eSlaveB, e2eSlaveC, e2eSlaveD, e2eSlaveI, e2eResidue}
	names := map[string]string{e2eSlaveA: "副包甲", e2eSlaveB: "副包乙", e2eSlaveC: "副包丙", e2eSlaveD: "副包丁", e2eSlaveI: "副包戊", e2eResidue: "已删的副包"}
	list := []any{}
	for _, id := range slaves {
		list = append(list, map[string]any{"item_id": id, "item_name": names[id]})
	}
	m := onlineWork(e2eMaster, "青铜重工主包", 300, 0, at)
	m["dlc_info"] = map[string]any{"dlc_switch": true, "dlc_type": "master", "master": map[string]any{"item_id": e2eMaster, "item_name": "青铜重工主包"},
		"slave_list": list}
	m["online_dlc_id"] = e2eMaster
	e.ne.put(m, true)
	for _, id := range slaves {
		if id == e2eResidue {
			continue // 删掉了的作品：没有详情、不在列表里
		}
		w := onlineWork(id, names[id], 300, 0, at)
		if id == e2eSlaveI {
			w["status"], w["item_real_status"] = "init", 99
			delete(w, "online_time")
			w["first_online_time"] = nil
		}
		w["dlc_info"] = map[string]any{"dlc_switch": true, "dlc_type": "slave", "master": map[string]any{"item_id": e2eMaster, "item_name": "青铜重工主包"},
			"slave_list": list}
		w["online_dlc_id"] = e2eMaster
		e.ne.put(w, true)
	}
	d := onlineWork(e2eDiscount, "长期折扣", 600, 1, at)
	d["discount"] = []any{map[string]any{"begin_at": 1790784000, "discount": 75, "end_at": 1919779199, "is_activity_discount": 0, "vip_discount": 75}}
	e.ne.put(d, true)
	e.ne.put(onlineWork(e2eTop, "最贵的", 20000, 6, at), true)

	// 网易账号：导入 Cookie（假网易认它），读一次作品列表、表单配置。
	e.acc = h.addAccount("主账号", 0)
	if _, err := e.mgr.ImportCookie(h.ctx, e.acc, "NTES_SESS="+e2eSession); err != nil {
		t.Fatalf("导入 Cookie：%v", err)
	}
	e.refreshListings()
	if err := e.forms.RefreshFormConfig(h.ctx, e.acc); err != nil {
		t.Fatalf("读表单配置：%v", err)
	}

	// 人。
	e.member = h.makeUser("walter", userOpts{roles: []string{"member"}, member: memberWalter})
	e.boss = h.makeUser("frank", userOpts{roles: []string{"admin"}, member: memberFrank, totp: true})
	e.op = h.makeUser("operator", userOpts{nodes: []string{"works.operate", "uploads.view.all", "items.view"}, totp: true})
	e.viewer = h.makeUser("watcher", userOpts{nodes: []string{"items.view"}})
	secret, _ := h.issueToken(e.member, "命令行", "uploads.write")
	e.tok = h.bearer(secret)
	e.bc, e.oc = h.loggedIn(e.boss), h.loggedIn(e.op)
	return e
}

// ───── 后台：显式地跑一轮 ─────

// runSends 让发送的后台跑一轮并等它做完（sendLoop 的一圈），之后通知对照一轮（正式运行时作品列表镜像进来会叫醒通知）。
func (e *e2eEnv) runSends() {
	e.t.Helper()
	if _, err := e.subs.RunSends(e.ctx); err != nil {
		e.t.Fatalf("发送的后台：%v", err)
	}
	e.subs.WaitSends()
	e.evaluate()
}

// runWorks 让作品操作的后台跑一轮（worksLoop 的一圈）：做排着的操作、读到点的审核反馈。
func (e *e2eEnv) runWorks() {
	e.t.Helper()
	if _, err := e.ops.Run(e.ctx); err != nil {
		e.t.Fatalf("作品操作的后台：%v", err)
	}
	e.evaluate() // 正式运行时作品操作读到的列表镜像进来会叫醒通知（ops.Changed）
}

// evaluate 让通知对照一轮（作品列表的变化、要处理的事）。
func (e *e2eEnv) evaluate() {
	e.t.Helper()
	if err := e.notes.Evaluate(e.ctx); err != nil {
		e.t.Fatalf("通知对照：%v", err)
	}
}

// refreshListings 让调度器刷新一次作品列表（镜像进上架项、组件）。
func (e *e2eEnv) refreshListings() {
	e.t.Helper()
	if _, err := e.syncer.RefreshListings(e.ctx, e.acc, nil); err != nil {
		e.t.Fatalf("刷新作品列表：%v", err)
	}
	e.evaluate()
}

// ───── 小工具 ─────

// step 给每一步的报错加上"第几步、做什么"。
type e2eStep struct {
	t    *testing.T
	name string
}

func (e *e2eEnv) step(name string) *e2eStep {
	e.t.Logf("── %s", name)
	return &e2eStep{t: e.t, name: name}
}

func (s *e2eStep) fail(format string, args ...any) {
	s.t.Helper()
	s.t.Fatalf("[%s] "+format, append([]any{s.name}, args...)...)
}

// check 不成立时报"期望 / 实际"。
func (s *e2eStep) check(cond bool, want string, got any) {
	s.t.Helper()
	if !cond {
		s.t.Fatalf("[%s] 期望 %s；实际 %+v", s.name, want, got)
	}
}

func (e *e2eEnv) scalar(q string, args ...any) string {
	e.t.Helper()
	var v sql.NullString
	if err := e.conn.QueryRow(q, args...).Scan(&v); err != nil && err != sql.ErrNoRows {
		e.t.Fatalf("%s：%v", q, err)
	}
	return v.String
}

// listingOf 是作品编号在平台里的上架项。
func (e *e2eEnv) listingOf(itemID string) int64 {
	e.t.Helper()
	var id int64
	if err := e.conn.QueryRow(`SELECT id FROM listings WHERE account_id = ? AND platform = 'pe' AND item_id = ?`, e.acc, itemID).Scan(&id); err != nil {
		e.t.Fatalf("上架项 %s：%v", itemID, err)
	}
	return id
}

func decodeBody(t *testing.T, raw []byte) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("正文不是 JSON 对象：%s", raw)
	}
	return m
}

func jsonText(v any) string {
	raw, _ := json.Marshal(v)
	return string(raw)
}

// e2eSlavesMissingItem、e2eRelatedChangedItem 同 cmd/arris/serve.go 的 slavesMissingItem、relatedChangedItem（那边是 main 包，引不到）。
func e2eSlavesMissingItem(a works.SlavesMissing) notify.Item {
	parts := make([]string, 0, len(a.Missing))
	for i, m := range a.Missing {
		if i == 10 {
			parts = append(parts, fmt.Sprintf("等 %d 件", len(a.Missing)))
			break
		}
		state := "写之前不在作品列表里"
		if m.InList {
			state = "写之前是 " + m.Status
		}
		parts = append(parts, fmt.Sprintf("%s（%s，%s）", m.ItemName, m.ItemID, state))
	}
	return notify.Item{AccountID: a.AccountID, AccountLabel: a.AccountLabel, ComponentName: a.MasterName, ItemID: a.MasterItemID,
		ComponentID: a.ComponentID, OperationID: a.OperationID, OpKind: works.KindAttachMaster, Operation: works.KindAttachMaster,
		Platform: "pe", Reason: fmt.Sprintf("把 %s 挂到主包之后，名单里原有的 %d 件不见了：%s（作品操作 %d）。平台没有自动补，到网易开发者平台核对",
			a.ItemID, len(a.Missing), strings.Join(parts, "、"), a.OperationID)}
}

func e2eRelatedChangedItem(a works.RelatedChanged) notify.Item {
	parts := make([]string, 0, len(a.Changed))
	for i, c := range a.Changed {
		if i == 10 {
			parts = append(parts, fmt.Sprintf("等 %d 项", len(a.Changed)))
			break
		}
		parts = append(parts, fmt.Sprintf("%s（%s）的 %s：%s → %s", c.ItemName, c.ItemID, c.Key, c.Before, c.After))
	}
	return notify.Item{AccountID: a.AccountID, AccountLabel: a.AccountLabel, ComponentName: a.MasterName, ItemID: a.MasterItemID,
		ComponentID: a.ComponentID, OperationID: a.OperationID, OpKind: works.KindAttachMaster, Operation: works.KindAttachMaster,
		Platform: "pe", Reason: fmt.Sprintf("把 %s 挂到主包之后：%s（作品操作 %d）。到网易开发者平台看主包和副包是不是被重新送审了",
			a.ItemID, strings.Join(parts, "；"), a.OperationID)}
}

// relogin 重新登录管理员和有 works.operate 的人（时钟拨过会话的有效期之后）。
func (e *e2eEnv) relogin() {
	e.t.Helper()
	e.bc, e.oc = e.loggedIn(e.boss), e.loggedIn(e.op)
}

// opPreview 是作品操作的预览（有 works.operate 的人）。
func (e *e2eEnv) opPreview(listing int64, body map[string]any) works.Preview {
	e.t.Helper()
	var p works.Preview
	e.oc.post(fmt.Sprintf("/api/works/%d/operations/preview", listing), body).wantStatus(http.StatusOK).decode(&p)
	return p
}

// opStart 发起作品操作：先确认身份（作品操作的写都要），落库成 pending 就回答。
func (e *e2eEnv) opStart(listing int64, body map[string]any) works.OperationView {
	e.t.Helper()
	e.oc.reauth(e.op)
	var v works.OperationView
	e.oc.post(fmt.Sprintf("/api/works/%d/operations", listing), body).wantStatus(http.StatusOK).decode(&v)
	return v
}

func (e *e2eEnv) opGet(listing, id int64) works.OperationView {
	e.t.Helper()
	var v works.OperationView
	e.oc.get(fmt.Sprintf("/api/works/%d/operations/%d", listing, id)).wantStatus(http.StatusOK).decode(&v)
	return v
}

func (e *e2eEnv) workView(listing int64) works.WorkView {
	e.t.Helper()
	var v works.WorkView
	e.oc.get(fmt.Sprintf("/api/works/%d/operations", listing)).wantStatus(http.StatusOK).decode(&v)
	return v
}

// notifications 是某种通知产生了几条。
func (e *e2eEnv) notifications(kind string) int {
	e.t.Helper()
	return e.count(`SELECT COUNT(*) FROM notifications WHERE kind = ?`, kind)
}

func md5Hex(b []byte) string {
	sum := md5.Sum(b)
	return hex.EncodeToString(sum[:])
}
