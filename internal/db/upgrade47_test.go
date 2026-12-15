package db

import (
	"path/filepath"
	"strings"
	"testing"
)

// 从已有素材库升级。唯一约束按开发者生效，两个本地账号不能给同一开发者放出两份并发额度。
func TestUpgrade46PromotionApplications(t *testing.T) {
	conn := openAt(t, t.TempDir(), 46)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := conn.Exec(q, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO netease_accounts(id,label,created_at,updated_at) VALUES (1,'甲',1,1),(2,'乙',1,1)`)
	exec(`INSERT INTO components(id,account_id,item_id,name,created_at,updated_at)
		VALUES (1,1,'4600000000000000001','作品',0,0),(2,2,'4600000000000000002','作品',0,0)`)
	exec(`INSERT INTO users (id,username,display_name,password_hash,created_at,updated_at) VALUES(71,'u','操作人','x',0,0)`)
	exec(`INSERT INTO promotion_materials(component_id,account_id,version,item_id,mode,feature,activity,update_text,extra,regular,valid_from,valid_until,overrides,image_confirmed,updated_at)
		SELECT id,account_id,1,item_id,'off','已有草稿','','','',0,'','','[]',0,1 FROM components`)
	if err := MigrateTo(t.Context(), conn, 47); err != nil {
		t.Fatal(err)
	}
	const insert = `INSERT INTO promotion_applications(id,account_id,component_id,version,item_id,item_name,start_time,developer,fingerprint,baseline_ids,
		rule_version,state,recent,expires_at,created_at,updated_at,started_by,confirmed_by)
		VALUES (?,?,?,1,?,'作品',1797782400,?,?,'[]',0,'checking',0,10,1,1,71,71)`
	a, b, c := strings.Repeat("a", 32), strings.Repeat("b", 32), strings.Repeat("c", 32)
	hash := strings.Repeat("d", 64)
	exec(insert, a, 1, 1, "4600000000000000001", a+a, hash)
	for _, args := range [][]any{
		{b, 2, 2, "4600000000000000002", a + a, hash},
		{a, 2, 2, "4600000000000000002", b + b, hash},
		{b, 2, 1, "4600000000000000001", b + b, hash},
	} {
		if _, err := conn.Exec(insert, args...); err == nil {
			t.Error("接受了并发或跨账号的占位")
		}
	}
	exec(insert, b, 2, 2, "4600000000000000002", b+b, hash)
	for _, q := range []string{
		`UPDATE promotion_applications SET state='done'`,
		`UPDATE promotion_applications SET state='submitting'`,
		`UPDATE promotion_applications SET state='confirm'`,
		`UPDATE promotion_applications SET attempt=3`,
		`UPDATE promotion_applications SET version=2`,
		`UPDATE promotion_applications SET state='failed',image_url='https://example.com/image'`,
		`UPDATE promotion_applications SET baseline_ids='{}'`,
	} {
		if _, err := conn.Exec(q); err == nil {
			t.Error(q)
		}
	}
	exec(`UPDATE promotion_applications SET state='done',attempt=1,remote_id='receipt' WHERE id=?`, a)
	if _, err := conn.Exec(insert, c, 1, 1, "4600000000000000001", a+a, hash); err == nil {
		t.Fatal("同组件同周重复提交")
	}
	exec(`UPDATE promotion_applications SET state='unknown',attempt=1,sent_at=9 WHERE id=?`, b)
	exec(`DELETE FROM users WHERE id=71`)
	backup := filepath.Join(t.TempDir(), "promotion.db")
	if err := Backup(t.Context(), conn, backup); err != nil {
		t.Fatal(err)
	}
	restored, err := Open(backup)
	if err != nil {
		t.Fatal(err)
	}
	defer restored.Close()
	var n int
	err = restored.QueryRow(`SELECT COUNT(*) FROM promotion_applications a JOIN promotion_materials m ON a.component_id=m.component_id AND a.version=m.version
		WHERE m.feature='已有草稿' AND a.started_by IS NULL AND a.confirmed_by IS NULL AND
		((a.state='done' AND a.remote_id='receipt') OR (a.state='unknown' AND a.sent_at=9))`).Scan(&n)
	if err != nil || n != 2 {
		t.Fatal(n, err)
	}
}
