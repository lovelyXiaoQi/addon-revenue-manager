package db

import (
	"bytes"
	"strings"
	"testing"
)

// 0050（b170）：49 的库里原样存下的宣传图升级后 normalized=0（给出去之前要重新编码），字节、引用、确认都不变；新写的可以是 1，
// 别的值写不进；按引用找图的两个索引在。
func TestUpgrade49MarksLegacyPromotionImages(t *testing.T) {
	c := openAt(t, t.TempDir(), 49)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := c.Exec(q, args...); err != nil {
			t.Fatal(err)
		}
	}
	banner, source := strings.Repeat("a", 64), strings.Repeat("b", 64)
	blob := []byte("legacy upload with trailer")
	exec(`INSERT INTO netease_accounts(id,label,created_at,updated_at) VALUES(1,'测试',0,0)`)
	exec(`INSERT INTO components(id,account_id,item_id,name,created_at,updated_at) VALUES(1,1,'4600000000000000001','组件',0,0)`)
	exec(`INSERT INTO promotion_images(sha256,format,width,height,size,data,created_at) VALUES(?,'png',940,450,?,?,1),(?,'jpeg',4000,2000,?,?,1)`,
		banner, len(blob), blob, source, len(blob), blob)
	exec(`INSERT INTO promotion_materials(component_id,account_id,version,item_id,mode,feature,activity,update_text,extra,regular,valid_from,valid_until,overrides,
		image_sha256,image_confirmed,updated_at,source_sha256,crop) VALUES(1,1,1,'4600000000000000001','rotate','特色','活动','更新','',1,'','','[]',?,1,1,?,'{"x":0,"y":0,"width":4000,"height":1915}')`,
		banner, source)
	if err := MigrateTo(t.Context(), c, 50); err != nil {
		t.Fatal(err)
	}
	var count int
	var data []byte
	if err := c.QueryRow(`SELECT COUNT(*), MAX(i.data) FROM promotion_materials m JOIN promotion_images i ON i.sha256 IN (m.image_sha256, m.source_sha256)
		WHERE i.normalized=0 AND m.image_confirmed=1`).Scan(&count, &data); err != nil || count != 2 || !bytes.Equal(data, blob) {
		t.Fatal(count, err)
	}
	exec(`INSERT INTO promotion_images(sha256,format,width,height,size,data,created_at,normalized) VALUES(?,'png',940,450,?,?,2,1)`, strings.Repeat("c", 64), len(blob), blob)
	if _, err := c.Exec(`UPDATE promotion_images SET normalized=2`); err == nil {
		t.Fatal("normalized 只能是 0 或 1")
	}
	for _, name := range []string{"promotion_materials_image", "promotion_materials_source"} {
		if err := c.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='index' AND name=?`, name).Scan(&count); err != nil || count != 1 {
			t.Fatal(name, count, err)
		}
	}
	var chk string
	if err := c.QueryRow(`PRAGMA integrity_check`).Scan(&chk); err != nil || chk != "ok" {
		t.Fatal(chk, err)
	}
	if err := c.QueryRow("SELECT COUNT(*) FROM pragma_foreign_key_check").Scan(&count); err != nil || count != 0 {
		t.Fatal(count, err)
	}
}
