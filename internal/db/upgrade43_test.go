package db

import (
	"context"
	"testing"
)

// 0043（b142）：用 0042 的结构建库、放进一个已确认的 QQ 目标群，升级后多一张空的 qq_panel，目标群照旧；成功、失败两种记录写得进，
// 不成对的写不进（失败才有类别和码、只有失败的排自动重试、有旧群要 del 就一定有面板）。integrity 对。
func TestUpgradeFromVersion42AddsQQPanel(t *testing.T) {
	conn := openAt(t, t.TempDir(), 42)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := conn.Exec(q, args...); err != nil {
			t.Fatalf("%s：%v", q, err)
		}
	}
	exec(`INSERT INTO qq_target (app_id, group_id, state, confirmed_at) VALUES ('102', 'g', 'confirmed', 0)`)
	if err := MigrateTo(context.Background(), conn, 43); err != nil {
		t.Fatalf("升级：%v", err)
	}
	var n int
	if err := conn.QueryRow(`SELECT (SELECT COUNT(*) FROM qq_panel) * 10 + (SELECT COUNT(*) FROM qq_target WHERE group_id = 'g')`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("升级后：%d %v", n, err)
	}
	exec(`INSERT INTO qq_panel (app_id, panel_id, group_id, synced_version, result, attempt_version, attempt_group, attempt_at, ok_at, updated_at)
		VALUES ('102', 'p_1', 'g', 1, 'ok', 1, 'g', 5, 5, 5)`)
	exec(`UPDATE qq_panel SET result = 'failed', error_kind = 'http', http_status = 429, failures = 1, retry_at = 65, old_group_id = 'h'`)
	// 成功了、旧群还没 del 掉：排着按时间的重试
	exec(`UPDATE qq_panel SET result = 'ok', error_kind = NULL, http_status = NULL`)
	exec(`INSERT INTO qq_panel (app_id, group_id, result, error_kind, code, updated_at) VALUES ('103', 'g', 'failed', 'rejected', 11253, 0)`)
	for _, q := range []string{
		`UPDATE qq_panel SET old_group_id = NULL WHERE app_id = '102'`,                                         // 成功了、没有旧群却排了重试
		`UPDATE qq_panel SET result = 'ok' WHERE app_id = '103'`,                                               // 成功了还带着类别和码
		`UPDATE qq_panel SET error_kind = NULL WHERE app_id = '103'`,                                           // 失败没有类别
		`UPDATE qq_panel SET error_kind = 'other' WHERE app_id = '103'`,                                        // 不认识的类别
		`UPDATE qq_panel SET retry_at = 9, result = NULL, error_kind = NULL, code = NULL WHERE app_id = '103'`, // 没失败却排了重试
		`UPDATE qq_panel SET old_group_id = 'h' WHERE app_id = '103'`,                                          // 有旧群却没有面板
		`UPDATE qq_panel SET failures = -1 WHERE app_id = '102'`,
		`UPDATE qq_panel SET synced_version = 0 WHERE app_id = '102'`,
		`UPDATE qq_panel SET panel_id = '' WHERE app_id = '102'`,
		`UPDATE qq_panel SET http_status = 42 WHERE app_id = '102'`,
		`INSERT INTO qq_panel (app_id, updated_at) VALUES ('', 0)`,
	} {
		if _, err := conn.Exec(q); err == nil {
			t.Errorf("应该被挡住：%s", q)
		}
	}
	var chk string
	if err := conn.QueryRow(`PRAGMA integrity_check`).Scan(&chk); err != nil || chk != "ok" {
		t.Fatalf("integrity：%s %v", chk, err)
	}
}
