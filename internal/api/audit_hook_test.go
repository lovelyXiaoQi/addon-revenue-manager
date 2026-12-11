package api

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"arris/internal/catalog"
	"arris/internal/db"
	"arris/internal/flow"
	"arris/internal/ledger"
	"arris/internal/submissions"
)

// 审计行写在业务包的事务里：回调写完审计行之后再出错，审计行和修改一起回滚，请求是 500。
func TestAuditFailureRollsBackTheWrite(t *testing.T) {
	e := newAdminEnv(t)
	real := e.cat.Audit
	e.cat.Audit = func(ctx context.Context, q db.Querier, action, target string, detail any) error {
		if err := real(ctx, q, action, target, detail); err != nil {
			return err
		}
		return errors.New("磁盘满了")
	}
	e.c.post("/api/members", map[string]any{"name": "甲"}).wantError(http.StatusInternalServerError, "internal")
	e.c.patch("/api/members/2", map[string]any{"name": "乙"}).wantError(http.StatusInternalServerError, "internal")
	if n := e.count(`SELECT COUNT(*) FROM members WHERE name IN ('甲', '乙')`); n != 0 {
		t.Fatal("审计失败时修改应回滚")
	}
	if n := e.auditCount("members.created") + e.auditCount("members.updated"); n != 0 {
		t.Fatalf("审计行也应回滚：%d", n)
	}
	if !strings.Contains(e.logs.String(), "磁盘满了") {
		t.Fatalf("真实原因应写进日志：%s", e.logs.String())
	}
}

// ctx 里没有当前用户（以后的定时任务、后台操作）时按系统操作记。
func TestAuditHookWithoutAUserRecordsTheSystem(t *testing.T) {
	h := newHarness(t)
	if _, err := h.cat.CreateMember(context.Background(), "后台建的", nil); err != nil {
		t.Fatal(err)
	}
	rows := h.auditOf("system", "members.created")
	if len(rows) != 1 || rows[0].UserID.Valid || rows[0].IP != "server" || rows[0].Target != "后台建的" ||
		rows[0].CreatedAt != h.clock.Now().Unix() {
		t.Fatalf("系统操作的审计：%+v", rows)
	}
}

// 业务服务没给、或者没接上审计回调，启动时就报错，而不是悄悄不记审计。
func TestNewRequiresAuditedBusinessServices(t *testing.T) {
	h := newHarness(t)
	audited := func() Deps {
		return Deps{Config: testConfig(), IAM: h.iam, Catalog: h.cat, Flow: h.fl, Ledger: h.led, Accounts: h.accts, Syncer: h.syncer,
			Notify: h.notes, QQ: h.qq, Submissions: h.subs}
	}
	if _, err := New(audited()); err != nil {
		t.Fatal(err)
	}
	for name, d := range map[string]func(*Deps){
		"没有组件服务":    func(d *Deps) { d.Catalog = nil },
		"没有流水服务":    func(d *Deps) { d.Flow = nil },
		"没有账本服务":    func(d *Deps) { d.Ledger = nil },
		"没有网易账号管理器": func(d *Deps) { d.Accounts = nil },
		"没有拉取调度器":   func(d *Deps) { d.Syncer = nil },
		"没有通知":      func(d *Deps) { d.Notify = nil },
		"没有 QQ 机器人": func(d *Deps) { d.QQ = nil },
		"组件没接审计":    func(d *Deps) { d.Catalog = &catalog.Store{DB: h.conn, Now: h.clock.Now} },
		"流水没接审计":    func(d *Deps) { d.Flow = &flow.Store{DB: h.conn, Now: h.clock.Now} },
		"账本没接审计":    func(d *Deps) { d.Ledger = ledger.NewService(h.conn, h.cat, h.fl) },
		"没有提交单":     func(d *Deps) { d.Submissions = nil },
		"提交单没接审计":   func(d *Deps) { d.Submissions = submissions.New(h.conn, h.t.TempDir()) },
	} {
		deps := audited()
		d(&deps)
		if _, err := New(deps); err == nil {
			t.Errorf("%s：应拒绝", name)
		}
	}
}
