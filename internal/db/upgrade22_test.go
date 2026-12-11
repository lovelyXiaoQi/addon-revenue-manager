package db

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"testing"
)

// tableShape 是一张表的结构：列、索引（含部分索引的定义）、外键、STRICT / WITHOUT ROWID。重建表的迁移前后拿它比。
func tableShape(t *testing.T, conn *sql.DB, table string) string {
	t.Helper()
	var parts []string
	q := func(label, query string) {
		rows, err := conn.Query(query, table)
		if err != nil {
			t.Fatalf("%s：%v", label, err)
		}
		defer rows.Close()
		cols, _ := rows.Columns()
		for rows.Next() {
			vals := make([]any, len(cols))
			ptrs := make([]any, len(cols))
			for i := range vals {
				ptrs[i] = &vals[i]
			}
			if err := rows.Scan(ptrs...); err != nil {
				t.Fatal(err)
			}
			var b strings.Builder
			b.WriteString(label + ":")
			for i, v := range vals {
				if cols[i] == "seq" || cols[i] == "id" && label == "fk" {
					continue
				}
				text := "NULL"
				switch x := v.(type) {
				case []byte:
					text = string(x)
				case string:
					text = x
				case int64:
					text = fmt.Sprint(x)
				}
				b.WriteString(cols[i] + "=" + strings.Join(strings.Fields(text), " ") + " ")
			}
			parts = append(parts, b.String())
		}
	}
	q("col", `SELECT name, type, "notnull", dflt_value, pk FROM pragma_table_info(?)`)
	q("idx", `SELECT name, "unique", origin, partial FROM pragma_index_list(?) ORDER BY name`)
	q("fk", `SELECT "table", "from", "to", on_update, on_delete FROM pragma_foreign_key_list(?)`)
	q("tbl", `SELECT type, ncol, wr, strict FROM pragma_table_list(?)`)
	q("idxsql", `SELECT name, sql FROM sqlite_master WHERE type = 'index' AND tbl_name = ? ORDER BY name`)
	return strings.Join(parts, "\n")
}

// 0022（评审 r9 L6）：用 0021 的结构建库，放进 6 种用途的文件（含已清掉的、删掉过的最大编号 40）和带 hash_state 的上传会话，
// 升级后：两张表的行逐字段相同；自增计数接着原来的（新文件拿 41），sqlite_sequence 不留 _v3；列、索引（含唯一的部分索引）、
// 外键（ON DELETE SET NULL / CASCADE）、STRICT / WITHOUT ROWID 与升级前逐项相同；库结构里不留 _v2 / _v3；integrity、外键
// 都对。新用途 pc_image 带图位、和 image 同号不冲突；同一个 pc_image 图位两张、不带图位、package 带图位、不认识的用途挡住；
// 删账号时上传会话跟着删、文件的上传人置空。
func TestUpgradeFromVersion21AddsPCImageRole(t *testing.T) {
	conn := openAt(t, t.TempDir(), 21)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := conn.Exec(q, args...); err != nil {
			t.Fatalf("%s：%v", q, err)
		}
	}
	tables := []string{"submission_files", "upload_sessions"}
	before := map[string]string{}
	for _, table := range tables {
		before[table] = tableShape(t, conn, table)
	}
	digest := strings.Repeat("0", 64)
	exec(`INSERT INTO users (id, username, display_name, password_hash, created_at, updated_at) VALUES (1, 'frank', 'Frank', 'x', 0, 0)`)
	exec(`INSERT INTO netease_accounts (id, label, session_state, created_at, updated_at) VALUES (1, '账号 1', 'ok', 0, 0)`)
	exec(`INSERT INTO submissions (id, kind, account_id, platform, title, initial_form_digest, state, created_by, created_at, updated_at)
		VALUES (1, 'new', 1, 'pe', '新作品', '` + digest + `', 'draft', 1, 0, 0)`)
	for i, r := range []string{"package", "image", "video", "video_cover", "proof", "detail_image", "detail_image"} {
		var slot, purged any
		if r == "image" {
			slot = 7
		}
		if i == 2 {
			purged = 9
		}
		exec(`INSERT INTO submission_files (id, submission_id, role, slot, name, size, sha256, content_type, meta, path, uploaded_by, uploaded_at,
			receipt, purged_at) VALUES (?, 1, ?, ?, ?, 10, ?, 'x/y', '{"k":1}', ?, 1, 7, 'r', ?)`, i+1, r, slot, r+".bin", digest,
			fmt.Sprintf("1/%d", i+1), purged)
	}
	exec(`INSERT INTO submission_files (id, submission_id, role, slot, name, size, sha256, content_type, path, uploaded_at)
		VALUES (40, 1, 'detail_image', NULL, 'x', 1, '` + digest + `', 'x/y', '1/40', 0)`)
	exec(`DELETE FROM submission_files WHERE id = 40`)
	exec(`INSERT INTO upload_sessions (id, submission_id, role, slot, name, size, sha256, received, hash_state, user_id, created_at, updated_at, expires_at)
		VALUES ('` + digest + `', 1, 'image', 9, 'd.png', 100, '` + digest + `', 40, x'0102', 1, 1, 2, 3),
		       ('` + strings.Repeat("1", 64) + `', 1, 'detail_image', NULL, 'e.png', 5, NULL, 0, NULL, 1, 1, 2, 3)`)
	dump := func() string {
		t.Helper()
		var a, b string
		if err := conn.QueryRow(`SELECT group_concat(x, ' ') FROM (SELECT id || ':' || role || ':' || COALESCE(slot, '-') || ':' || name || ':' ||
			size || ':' || sha256 || ':' || content_type || ':' || meta || ':' || path || ':' || COALESCE(uploaded_by, '-') || ':' || uploaded_at ||
			':' || COALESCE(receipt, '-') || ':' || COALESCE(purged_at, '-') AS x FROM submission_files ORDER BY id)`).Scan(&a); err != nil {
			t.Fatal(err)
		}
		if err := conn.QueryRow(`SELECT group_concat(x, ' ') FROM (SELECT id || ':' || role || ':' || COALESCE(slot, '-') || ':' || name || ':' ||
			size || ':' || COALESCE(sha256, '-') || ':' || received || ':' || COALESCE(hex(hash_state), '-') || ':' || user_id || ':' ||
			created_at || ':' || updated_at || ':' || expires_at AS x FROM upload_sessions ORDER BY id)`).Scan(&b); err != nil {
			t.Fatal(err)
		}
		return a + "\n" + b
	}
	rowsBefore := dump()
	seq := func() int64 {
		t.Helper()
		var n int64
		if err := conn.QueryRow(`SELECT seq FROM sqlite_sequence WHERE name = 'submission_files'`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	seqBefore := seq()

	if err := MigrateTo(context.Background(), conn, 22); err != nil {
		t.Fatalf("升级：%v", err)
	}
	if rowsAfter := dump(); rowsAfter != rowsBefore {
		t.Fatalf("行变了：\n%s\n---\n%s", rowsBefore, rowsAfter)
	}
	if seqAfter := seq(); seqBefore != 40 || seqAfter != 40 {
		t.Fatalf("自增计数：升级前 %d、升级后 %d", seqBefore, seqAfter)
	}
	var stray, leftover, fk int
	var chk string
	_ = conn.QueryRow(`SELECT COUNT(*) FROM sqlite_sequence WHERE name LIKE '%\_v_' ESCAPE '\'`).Scan(&stray)
	_ = conn.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE name LIKE '%\_v_' ESCAPE '\' OR sql LIKE '%\_v2%' ESCAPE '\'
		OR sql LIKE '%\_v3%' ESCAPE '\'`).Scan(&leftover)
	if stray != 0 || leftover != 0 {
		t.Fatalf("残留：sqlite_sequence %d 行、库结构 %d 处", stray, leftover)
	}
	for _, table := range tables {
		if after := tableShape(t, conn, table); after != before[table] {
			t.Errorf("%s 的结构变了：\n升级前：\n%s\n升级后：\n%s", table, before[table], after)
		}
	}
	if err := conn.QueryRow(`PRAGMA integrity_check`).Scan(&chk); err != nil || chk != "ok" {
		t.Fatalf("integrity：%s %v", chk, err)
	}
	if err := conn.QueryRow(`SELECT COUNT(*) FROM pragma_foreign_key_check`).Scan(&fk); err != nil || fk != 0 {
		t.Fatalf("外键：%d %v", fk, err)
	}

	res, err := conn.Exec(`INSERT INTO submission_files (submission_id, role, slot, name, size, sha256, content_type, path, uploaded_at)
		VALUES (1, 'pc_image', 7, 'p.png', 10, '` + digest + `', 'image/png', '1/41', 0)`)
	if err != nil {
		t.Fatalf("电脑版宣传图（和手机版的 7 同号）：%v", err)
	}
	if id, _ := res.LastInsertId(); id != 41 {
		t.Fatalf("新文件编号 %d（删掉过的 40 不复用）", id)
	}
	for what, q := range map[string]string{
		"同一个 pc_image 图位两张": `INSERT INTO submission_files (submission_id, role, slot, name, size, sha256, content_type, path, uploaded_at)
			VALUES (1, 'pc_image', 7, 'q.png', 10, '` + digest + `', 'image/png', '1/42', 0)`,
		"pc_image 不带图位": `INSERT INTO submission_files (submission_id, role, slot, name, size, sha256, content_type, path, uploaded_at)
			VALUES (1, 'pc_image', NULL, 'q.png', 10, '` + digest + `', 'image/png', '1/42', 0)`,
		"package 带图位": `INSERT INTO submission_files (submission_id, role, slot, name, size, sha256, content_type, path, uploaded_at)
			VALUES (1, 'package', 3, 'q.zip', 10, '` + digest + `', 'x/y', '1/42', 0)`,
		"不认识的用途": `INSERT INTO upload_sessions (id, submission_id, role, slot, name, size, user_id, created_at, updated_at, expires_at)
			VALUES ('` + strings.Repeat("2", 64) + `', 1, 'pc_video', NULL, 'v', 10, 1, 0, 0, 1)`,
	} {
		if _, err := conn.Exec(q); err == nil {
			t.Errorf("%s 应被挡住", what)
		}
	}
	exec(`INSERT INTO upload_sessions (id, submission_id, role, slot, name, size, user_id, created_at, updated_at, expires_at)
		VALUES ('` + strings.Repeat("3", 64) + `', 1, 'pc_image', 1005, 'v.png', 10, 1, 0, 0, 1)`)
	exec(`DELETE FROM users WHERE id = 1`)
	var sessions, uploaders int
	_ = conn.QueryRow(`SELECT COUNT(*) FROM upload_sessions`).Scan(&sessions)
	_ = conn.QueryRow(`SELECT COUNT(*) FROM submission_files WHERE uploaded_by IS NOT NULL`).Scan(&uploaders)
	if sessions != 0 || uploaders != 0 {
		t.Fatalf("删账号之后：上传会话 %d 行、还带上传人的文件 %d 行", sessions, uploaders)
	}
}
