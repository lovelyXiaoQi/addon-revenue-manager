package db

import (
	"context"
	"testing"
)

// 0029（b82）：用 0028 的结构建库，升级后多出作品操作表：种类只收小写字母和下划线（以后加种类不用改表），状态只收那几种；
// 同一件作品同一时间只有一个没定结论的操作（部分唯一索引），定了结论的不算。integrity、外键都对。
func TestUpgradeFromVersion28AddsWorkOperations(t *testing.T) {
	conn := openAt(t, t.TempDir(), 28)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := conn.Exec(q, args...); err != nil {
			t.Fatalf("%s：%v", q, err)
		}
	}
	exec(`INSERT INTO netease_accounts (id, label, created_at, updated_at) VALUES (1, '账号 1', 0, 0)`)
	exec(`INSERT INTO components (id, account_id, item_id, name, created_at, updated_at) VALUES (1, 1, '4600000000000000001', '齿轮工坊', 0, 0)`)
	exec(`INSERT INTO listings (id, component_id, account_id, platform, item_id, status, first_seen_at, last_seen_at)
		VALUES (5, 1, 1, 'pe', '4600000000000000001', 'init', 3, 4)`)
	if err := MigrateTo(context.Background(), conn, 29); err != nil {
		t.Fatalf("升级：%v", err)
	}
	insert := `INSERT INTO work_operations (listing_id, account_id, platform, item_id, kind, state, created_at, updated_at)
		VALUES (5, 1, 'pe', '4600000000000000001', ?, ?, 0, 0)`
	exec(insert, "apply_review", "unknown")
	for _, c := range [][2]string{{"apply_review", "pending"}, {"Apply", "done"}, {"apply_review", "sent"}, {"self-test", "done"}} {
		if _, err := conn.Exec(insert, c[0], c[1]); err == nil {
			t.Errorf("%v 应被挡住", c)
		}
	}
	exec(`UPDATE work_operations SET state = 'not_done', resolution = 'not_done' WHERE id = 1`)
	exec(insert, "self_test_apply", "pending") // 以后的种类：写法对就收
	var chk string
	var fk int
	if err := conn.QueryRow(`PRAGMA integrity_check`).Scan(&chk); err != nil || chk != "ok" {
		t.Fatalf("integrity：%s %v", chk, err)
	}
	if err := conn.QueryRow(`SELECT COUNT(*) FROM pragma_foreign_key_check`).Scan(&fk); err != nil || fk != 0 {
		t.Fatalf("外键：%d %v", fk, err)
	}
}
