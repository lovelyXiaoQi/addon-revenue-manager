package db

import (
	"context"
	"strings"
	"testing"
)

// 0044（b150）：用 0043 的结构建库、放进一个账号和一个通知渠道，升级后多一张空的 brand（"没设过"），原来的数据照旧；名称、图标
// 写得进，不成对的、超长的、带换行的、首尾有空格的、版本号不是 12 位十六进制的、尺寸越界的写不进，只能有一行。管理员角色还是 *
// （新节点 settings.brand 自动就有）。integrity 对。
func TestUpgradeFromVersion43AddsBrand(t *testing.T) {
	conn := openAt(t, t.TempDir(), 43)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := conn.Exec(q, args...); err != nil {
			t.Fatalf("%s：%v", q, err)
		}
	}
	exec(`INSERT INTO users (id, username, display_name, password_hash, created_at, updated_at) VALUES (7, 'frank', 'D', 'x', 0, 0)`)
	exec(`INSERT INTO notify_channels (type, name, created_at, updated_at) VALUES ('feishu', '团队群', 0, 0)`)
	if err := MigrateTo(context.Background(), conn, 44); err != nil {
		t.Fatalf("升级：%v", err)
	}
	var n int
	if err := conn.QueryRow(`SELECT (SELECT COUNT(*) FROM brand) * 100 + (SELECT COUNT(*) FROM users) * 10 +
		(SELECT COUNT(*) FROM notify_channels)`).Scan(&n); err != nil || n != 11 {
		t.Fatalf("升级后：%d %v", n, err)
	}
	var nodes string
	if err := conn.QueryRow(`SELECT group_concat(p.node) FROM role_permissions p JOIN roles r ON r.id = p.role_id
		WHERE r.name = 'admin'`).Scan(&nodes); err != nil || nodes != "*" {
		t.Fatalf("管理员角色：%q %v", nodes, err)
	}
	exec(`INSERT INTO brand (id, name, updated_at, updated_by) VALUES (1, '星河工作室', 1, 7)`)
	exec(`UPDATE brand SET icon_png = x'89504e47', icon_version = '3f2a9c01b7de', icon_width = 32, icon_height = 2048`)
	exec(`UPDATE brand SET name = ?`, strings.Repeat("字", 20))
	for _, bad := range []string{
		`INSERT INTO brand (id, name, updated_at) VALUES (2, 'x', 0)`, // 只能有一行
		`UPDATE brand SET name = '` + strings.Repeat("字", 21) + `'`,
		`UPDATE brand SET name = ' 星河'`,
		`UPDATE brand SET name = '星' || char(10) || '河'`,
		`UPDATE brand SET icon_png = NULL`, // 图标的几项要同时有、同时没有
		`UPDATE brand SET icon_version = NULL`,
		`UPDATE brand SET icon_width = NULL`,
		`UPDATE brand SET icon_version = '3F2A9C01B7DE'`, // 小写十六进制
		`UPDATE brand SET icon_version = '3f2a9c01b7d'`,  // 12 位
		`UPDATE brand SET icon_version = 'default00000'`,
		`UPDATE brand SET icon_width = 31`,
		`UPDATE brand SET icon_height = 2049`,
		`UPDATE brand SET icon_png = x''`,
	} {
		if _, err := conn.Exec(bad); err == nil {
			t.Errorf("写进去了：%s", bad)
		}
	}
	exec(`UPDATE brand SET icon_png = NULL, icon_version = NULL, icon_width = NULL, icon_height = NULL`)
	exec(`DELETE FROM users WHERE id = 7`)
	var by *int64
	if err := conn.QueryRow(`SELECT updated_by FROM brand`).Scan(&by); err != nil || by != nil {
		t.Fatalf("删了账号，updated_by 置空：%v %v", by, err)
	}
	var chk string
	if err := conn.QueryRow(`PRAGMA integrity_check`).Scan(&chk); err != nil || chk != "ok" {
		t.Fatalf("integrity：%s %v", chk, err)
	}
}
