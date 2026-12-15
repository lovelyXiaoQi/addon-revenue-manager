package db

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"
)

// 0046 原地升级不修改旧账号、组件或上架项，备份单文件包含素材和所有版本。
func TestUpgrade45PromotionLibraryAndBackup(t *testing.T) {
	conn := openAt(t, t.TempDir(), 45)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := conn.Exec(q, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO netease_accounts(id,label,created_at,updated_at) VALUES (1,'甲',1,1),(2,'乙',2,2)`)
	exec(`INSERT INTO components(id,account_id,item_id,name,created_at,updated_at) VALUES(41,1,'4600000000000000001','作品',0,0)`)
	exec(`INSERT INTO listings(component_id,account_id,platform,item_id,first_seen_at,last_seen_at) VALUES(41,1,'pe','4600000000000000001',0,0)`)
	if err := MigrateTo(t.Context(), conn, 46); err != nil {
		t.Fatal(err)
	}
	hash := strings.Repeat("a", 64)
	exec(`INSERT INTO promotion_images(sha256,format,width,height,size,data,created_at) VALUES (?,'png',940,450,4,x'89504e47',100)`, hash)
	const insert = `INSERT INTO promotion_materials(component_id,account_id,version,item_id,mode,feature,activity,update_text,extra,regular,valid_from,valid_until,overrides,image_sha256,image_confirmed,updated_at)
		VALUES(41,?,?,'4600000000000000001','priority','特色','活动','更新','',1,'','','[]',?,1,101)`
	exec(insert, 1, 1, hash)
	exec(insert, 1, 2, hash)
	exec(`INSERT INTO promotion_rules (account_id,version,weekly_cap,lead_weeks,weekday,run_time,updated_at) VALUES(1,1,4,2,1,'10:00',102)`)
	exec(`INSERT INTO users (id,username,display_name,password_hash,created_at,updated_at) VALUES(81,'editor','编辑者','x',0,0)`)
	exec(`UPDATE promotion_materials SET updated_by=81`)
	exec(`UPDATE promotion_rules SET updated_by=81`)
	exec(`DELETE FROM users WHERE id=81`)
	for _, a := range [][]any{{1, 2, hash}, {2, 3, hash}, {1, 3, nil}, {1, 3, strings.Repeat("0", 64)}} {
		if _, err := conn.Exec(insert, a...); err == nil {
			t.Error("允许冲突或错误关联", a)
		}
	}
	for _, q := range []string{
		`UPDATE promotion_rules SET weekly_cap=6`,
		`UPDATE promotion_rules SET run_time='24:75'`,
		`UPDATE promotion_materials SET valid_until='2026-12-31'`,
		`UPDATE promotion_materials SET overrides='{}'`,
		`UPDATE promotion_images SET width=941`,
		`UPDATE promotion_images SET size=3`,
		`DELETE FROM promotion_images`,
	} {
		if _, err := conn.Exec(q); err == nil {
			t.Error(q)
		}
	}
	dest := filepath.Join(t.TempDir(), "saved.db")
	if err := Backup(t.Context(), conn, dest); err != nil {
		t.Fatal(err)
	}
	copyDB, err := Open(dest)
	if err != nil {
		t.Fatal(err)
	}
	defer copyDB.Close()
	var name string
	var count, limit int
	var data []byte
	if err := copyDB.QueryRow(`SELECT c.name,COUNT(*),r.weekly_cap,i.data FROM promotion_materials m
		JOIN components c ON c.id=m.component_id JOIN listings l ON l.component_id=c.id AND l.item_id=m.item_id
		JOIN promotion_rules r ON r.account_id=m.account_id JOIN promotion_images i ON i.sha256=m.image_sha256
		WHERE m.updated_by IS NULL AND r.updated_by IS NULL GROUP BY c.id`).
		Scan(&name, &count, &limit, &data); err != nil || name != "作品" || count != 2 || limit != 4 || !bytes.Equal(data, []byte{137, 80, 78, 71}) {
		t.Fatal(name, count, limit, data, err)
	}
	var n int
	if err := copyDB.QueryRow(`SELECT COUNT(*) FROM pragma_foreign_key_check`).Scan(&n); err != nil || n != 0 {
		t.Fatal(n, err)
	}
}
