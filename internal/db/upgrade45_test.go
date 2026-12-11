package db

import (
	"context"
	"testing"
)

// 0045（b160）：用 0044 的结构建库、放进设过名称和图标的一行 brand，升级后多一列 accent，那一行是 ”（没设过），名称、图标照旧；
// ” 和 # 加 6 位小写十六进制写得进，大写的、三位的、没有 # 的、不是十六进制的、带空白的、NULL 写不进。integrity 对。
func TestUpgradeFromVersion44AddsBrandAccent(t *testing.T) {
	conn := openAt(t, t.TempDir(), 44)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := conn.Exec(q, args...); err != nil {
			t.Fatalf("%s：%v", q, err)
		}
	}
	exec(`INSERT INTO brand (id, name, icon_png, icon_version, icon_width, icon_height, updated_at)
		VALUES (1, '星河工作室', x'89504e47', '3f2a9c01b7de', 64, 64, 1)`)
	if err := MigrateTo(context.Background(), conn, 45); err != nil {
		t.Fatalf("升级：%v", err)
	}
	var row string
	if err := conn.QueryRow(`SELECT name || '|' || icon_version || '|' || icon_width || '|[' || accent || ']' FROM brand`).Scan(&row); err != nil ||
		row != "星河工作室|3f2a9c01b7de|64|[]" {
		t.Fatalf("升级后：%q %v", row, err)
	}
	exec(`UPDATE brand SET accent = '#b04aa6'`)
	exec(`UPDATE brand SET accent = '#0099ff'`)
	exec(`UPDATE brand SET accent = ''`)
	for _, bad := range []string{"'#B04AA6'", "'#abc'", "'b04aa6'", "'#b04aag'", "' #b04aa6'", "'#b04aa6 '", "'#b04aa60'", "NULL",
		"'#b04a a6'"} {
		if _, err := conn.Exec(`UPDATE brand SET accent = ` + bad); err == nil {
			t.Errorf("写进去了：%s", bad)
		}
	}
	exec(`DELETE FROM brand`)
	exec(`INSERT INTO brand (id, updated_at) VALUES (1, 0)`) // 新的一行不写 accent 就是 ''
	var accent string
	if err := conn.QueryRow(`SELECT accent FROM brand`).Scan(&accent); err != nil || accent != "" {
		t.Fatalf("默认值：%q %v", accent, err)
	}
	var chk string
	if err := conn.QueryRow(`PRAGMA integrity_check`).Scan(&chk); err != nil || chk != "ok" {
		t.Fatalf("integrity：%s %v", chk, err)
	}
}
