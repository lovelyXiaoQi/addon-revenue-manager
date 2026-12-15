package db

import (
	"strings"
	"testing"
)

// 0051（b175）：50 的库升级后多了 promotion_corrections（网易待更正的申请记录），原有的推广位数据不动；按账号和申请编号唯一，
// 平台、作品 ID、编号、作品名的写法挡得住；网易账号删掉时跟着删。
func TestUpgrade50AddsPromotionCorrections(t *testing.T) {
	c := openAt(t, t.TempDir(), 50)
	exec := func(q string, args ...any) error {
		_, err := c.Exec(q, args...)
		return err
	}
	must := func(q string, args ...any) {
		t.Helper()
		if err := exec(q, args...); err != nil {
			t.Fatalf("%s：%v", q, err)
		}
	}
	must(`INSERT INTO netease_accounts(id,label,created_at,updated_at) VALUES(1,'账号一',0,0),(2,'账号二',0,0)`)
	must(`INSERT INTO promotion_rules(account_id,version,weekly_cap,lead_weeks,weekday,run_time,updated_at) VALUES(1,1,4,2,1,'10:00',1)`)
	if err := exec(`INSERT INTO promotion_corrections(account_id,application_id,platform,item_id,item_name,start_time,applied_at,seen_at)
		VALUES(1,'a',  'pe','46','x',0,0,0)`); err == nil {
		t.Fatal("50 的库里不该有这张表")
	}
	if err := MigrateTo(t.Context(), c, 51); err != nil {
		t.Fatal(err)
	}
	if v := userVersion(t, c); v != 51 {
		t.Fatalf("user_version = %d", v)
	}
	const ins = `INSERT INTO promotion_corrections(account_id,application_id,platform,item_id,item_name,start_time,applied_at,seen_at) VALUES(?,?,?,?,?,?,?,?)`
	must(ins, 1, "app-1", "pe", "4600000000000000001", "示例作品", 1798387200, 1797000000, 1797100000)
	must(ins, 1, "app-2", "pc", "", "电脑版", 0, 0, 0) // 作品 ID 可以是空的
	must(ins, 2, "app-1", "pe", "4600000000000000002", strings.Repeat("长", 200), 0, 0, 0)
	for what, args := range map[string][]any{
		"同一账号同一编号":   {1, "app-1", "pe", "46", "重复", 0, 0, 0},
		"平台":         {1, "app-3", "web", "46", "x", 0, 0, 0},
		"作品 ID 不是数字": {1, "app-4", "pe", "46x", "x", 0, 0, 0},
		"作品 ID 太长":   {1, "app-5", "pe", strings.Repeat("4", 33), "x", 0, 0, 0},
		"编号是空的":      {1, "", "pe", "46", "x", 0, 0, 0},
		"编号太长":       {1, strings.Repeat("a", 101), "pe", "46", "x", 0, 0, 0},
		"作品名太长":      {1, "app-6", "pe", "46", strings.Repeat("长", 201), 0, 0, 0},
		"账号不存在":      {9, "app-7", "pe", "46", "x", 0, 0, 0},
		"时间写成文字":     {1, "app-8", "pe", "46", "x", "昨天", 0, 0},
	} {
		if err := exec(ins, args...); err == nil {
			t.Errorf("%s 应被挡住", what)
		}
	}
	var n int
	if err := c.QueryRow(`SELECT COUNT(*) FROM promotion_corrections`).Scan(&n); err != nil || n != 3 {
		t.Fatal(n, err)
	}
	// 网易账号删掉：它的待更正跟着没，别的账号的不动；原有的推广位规则还在。
	must(`DELETE FROM promotion_rules WHERE account_id=2`)
	must(`DELETE FROM netease_accounts WHERE id=2`)
	if err := c.QueryRow(`SELECT COUNT(*) FROM promotion_corrections WHERE account_id=2`).Scan(&n); err != nil || n != 0 {
		t.Fatal("账号删掉之后待更正还在", n, err)
	}
	if err := c.QueryRow(`SELECT COUNT(*) FROM promotion_corrections WHERE account_id=1`).Scan(&n); err != nil || n != 2 {
		t.Fatal(n, err)
	}
	if err := c.QueryRow(`SELECT COUNT(*) FROM promotion_rules WHERE account_id=1 AND weekly_cap=4`).Scan(&n); err != nil || n != 1 {
		t.Fatal("原有的推广位规则不该变", n, err)
	}
	var chk string
	if err := c.QueryRow(`PRAGMA integrity_check`).Scan(&chk); err != nil || chk != "ok" {
		t.Fatal(chk, err)
	}
	if err := c.QueryRow("SELECT COUNT(*) FROM pragma_foreign_key_check").Scan(&n); err != nil || n != 0 {
		t.Fatal(n, err)
	}
}
