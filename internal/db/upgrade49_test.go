package db

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"
)

// 升级旧库保留图片字节、确认、历史版本和已回读的申请。调度默认关闭，备份保留尚未执行的时间。
func TestUpgrade47PromotionScheduleAndImages(t *testing.T) {
	c := openAt(t, t.TempDir(), 47)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := c.Exec(q, args...); err != nil {
			t.Fatal(err)
		}
	}
	hash := strings.Repeat("a", 64)
	blob := []byte("old image")
	exec(`INSERT INTO users(id,username,display_name,password_hash,created_at,updated_at) VALUES(1,'user','授权人','x',0,0)`)
	exec(`INSERT INTO netease_accounts(id,label,created_at,updated_at) VALUES(1,'测试',0,0),(2,'第二个',0,0)`)
	exec(`INSERT INTO components(id,account_id,item_id,name,created_at,updated_at) VALUES(1,1,'4600000000000000001','组件',0,0)`)
	exec(`INSERT INTO promotion_images(sha256,format,width,height,size,data,created_at) VALUES(?,'png',940,450,?,?,1)`, hash, len(blob), blob)
	for i := 1; i <= 2; i++ {
		exec(`INSERT INTO promotion_materials(component_id,account_id,version,item_id,mode,feature,activity,update_text,extra,regular,valid_from,valid_until,overrides,image_sha256,image_confirmed,updated_at)
			VALUES(1,1,?,'4600000000000000001','rotate','特色','活动','更新','',1,'','','[]',?,?,1)`, i, hash, i == 2)
	}
	exec(`INSERT INTO promotion_applications(id,account_id,developer,component_id,version,item_id,item_name,start_time,rule_version,fingerprint,baseline_ids,state,remote_id,recent,expires_at,created_at,updated_at)
		VALUES(?,1,?,1,2,'4600000000000000001','组件',1797782400,0,?,'[]','done','remote',0,1,1,1)`, hash[:32], hash, hash)
	if err := MigrateTo(t.Context(), c, 49); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := c.QueryRow("SELECT COUNT(*) FROM promotion_schedules").Scan(&count); err != nil || count != 0 {
		t.Fatal("升级不能自动启用定时申请", err)
	}
	exec(`INSERT INTO promotion_images(sha256,format,width,height,size,data,created_at) VALUES(?,'png',1880,900,?,?,1)`, strings.Repeat("b", 64), len(blob), blob)
	exec(`INSERT INTO promotion_schedules(account_id,revision,developer,enabled,rule_version,end_time,through_day,materials,approved_by,approved_at,updated_at)
		VALUES(1,1,?,1,0,'18:00','2027-01-10','[{"component_id":1,"version":2}]',1,1,1)`, hash)
	const slot = `INSERT INTO promotion_slots(developer,execution_week,ordinal,account_id,revision,display_week,run_at,end_at,state,updated_at)
		VALUES(?,1797782400,1,1,1,1798992000,1797822000,1797829200,'scheduled',1)`
	exec(slot, hash)
	if _, err := c.Exec(slot, hash); err == nil {
		t.Fatal("同一个时段重复占位")
	}
	exec("DELETE FROM users WHERE id=1")
	dest := filepath.Join(t.TempDir(), "schedule.db")
	if err := Backup(t.Context(), c, dest); err != nil {
		t.Fatal(err)
	}
	r, err := Open(dest)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	var read []byte
	if err := r.QueryRow(`SELECT COUNT(*), i.data FROM promotion_materials m JOIN promotion_images i ON i.sha256=m.image_sha256
		WHERE m.source_sha256 IS NULL AND m.crop IS NULL AND m.image_confirmed=(m.version=2)`).Scan(&count, &read); err != nil || count != 2 || !bytes.Equal(read, blob) {
		t.Fatal(count, err)
	}
	for _, q := range []string{
		"SELECT COUNT(*) FROM promotion_applications WHERE remote_id='remote' AND automatic=0",
		"SELECT COUNT(*) FROM promotion_schedules WHERE approved_by IS NULL",
		"SELECT COUNT(*) FROM promotion_slots WHERE state='scheduled' AND run_at=1797822000",
	} {
		if err := r.QueryRow(q).Scan(&count); err != nil || count != 1 {
			t.Fatal(q, count, err)
		}
	}
	if err := r.QueryRow("select count(*) from pragma_foreign_key_check").Scan(&count); err != nil || count != 0 {
		t.Fatal(count, err)
	}
}
