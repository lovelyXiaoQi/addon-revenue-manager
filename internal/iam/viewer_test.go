package iam

import (
	"context"
	"testing"

	"arris/internal/db/dbtest"
)

// LoadViewer 读的是账号此刻的状态和生效权限（角色加个人授予、减否定）；Usable 和完整会话的条件一致，另外要求启用中。
func TestLoadViewerReadsCurrentStateAndPermissions(t *testing.T) {
	ctx := context.Background()
	conn := dbtest.New(t)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := conn.Exec(q, args...); err != nil {
			t.Fatalf("%s：%v", q, err)
		}
	}
	exec(`INSERT INTO members (id, name, created_at, updated_at) VALUES (7, '甲', 0, 0)`)
	exec(`INSERT INTO users (id, username, display_name, password_hash, member_id, is_active, must_change_password, totp_secret_enc, created_at, updated_at) VALUES
		(1, 'own', '看自己的', 'h', 7, 1, 0, NULL, 0, 0),
		(2, 'fin', '财务', 'h', NULL, 1, 0, 'enc', 0, 0),
		(3, 'fin2', '财务二', 'h', NULL, 1, 0, NULL, 0, 0),
		(4, 'off', '停用', 'h', NULL, 0, 0, NULL, 0, 0),
		(5, 'new', '新号', 'h', NULL, 1, 1, NULL, 0, 0)`)
	exec(`INSERT INTO user_roles (user_id, role_id) SELECT 1, id FROM roles WHERE name = 'member'`)
	exec(`INSERT INTO user_roles (user_id, role_id) SELECT u.column1, r.id FROM roles r, (VALUES (2), (3)) u WHERE r.name = 'finance'`)
	exec(`INSERT INTO user_permissions (user_id, node) VALUES (2, '-income.view.all'), (4, 'income.view.own'), (5, 'income.view.own')`)

	v, err := LoadViewer(ctx, conn, 1)
	if err != nil || v == nil {
		t.Fatalf("LoadViewer: %v %v", v, err)
	}
	if v.Username != "own" || v.DisplayName != "看自己的" || v.MemberID == nil || *v.MemberID != 7 || !v.Usable() ||
		v.Scope("income.view") != "own" || v.Has("sync.manage") {
		t.Fatalf("看自己的：%+v", v)
	}
	v, _ = LoadViewer(ctx, conn, 2)
	if !v.Usable() || v.Scope("income.view") != "" || !v.Has("sync.manage") {
		t.Fatalf("财务、否定了 income.view.all：%+v scope=%q", v, v.Scope("income.view"))
	}
	for id, why := range map[int64]string{3: "持有特权节点却没设置双因素身份认证", 4: "停用", 5: "还没改初始密码"} {
		v, err := LoadViewer(ctx, conn, id)
		if err != nil || v == nil || v.Usable() {
			t.Fatalf("%s 应不可用：%+v %v", why, v, err)
		}
	}
	if v, err := LoadViewer(ctx, conn, 99); v != nil || err != nil {
		t.Fatalf("不存在的账号：%+v %v", v, err)
	}

	// 改了库里的权限，下一次读到的就是新的。
	exec(`DELETE FROM user_roles WHERE user_id = 1`)
	if v, _ := LoadViewer(ctx, conn, 1); v.Scope("income.view") != "" {
		t.Fatalf("撤掉角色之后：%+v", v)
	}
}
