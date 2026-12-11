package dbtest

import (
	"database/sql"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// migrationClockWrites 是迁移里写"当前时刻"的地方：哪个迁移、写进哪张表的哪一列（存 Unix 秒）、怎么写的。模板库是测试进程里第一次
// New 时建的，这些列在模板库和从头迁移的库上会差几秒到几分钟；TestTemplateMatchesFreshMigration 对这些列只核对两边都是各自建库
// 那段时间里的时刻，别的列逐值相等。新迁移再写当前时刻却没登记在这里，TestMigrationClockWritesAreRegistered 会失败。
var migrationClockWrites = []struct{ migration, column, how string }{
	{"0001_init.sql", "roles.created_at", "五个内置角色，unixepoch()"},
	{"0017_form_options_and_bases.sql", "submission_bases.requested_at",
		"给升级前还没结束的更新类提交补一行，strftime('%s', 'now')；新库里没有提交，不写行"},
}

// nowSQL 认 SQL 里取当前时刻的写法：unixepoch()、julianday()、datetime()、date()、time() 不带参数，带 'now' 的，CURRENT_*。
var nowSQL = regexp.MustCompile(`(?i)\b(unixepoch|julianday|datetime|date|time)\s*\(\s*\)|'now'|\bcurrent_(timestamp|date|time)\b`)

// b129：迁移里每一处写当前时刻的都登记了，登记的每一条在迁移里都找得到、列也确实存在。
func TestMigrationClockWritesAreRegistered(t *testing.T) {
	dir := filepath.Join("..", "migrations")
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	registered := map[string]bool{}
	for _, w := range migrationClockWrites {
		registered[w.migration] = true
	}
	found := map[string]bool{}
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".sql") {
			continue
		}
		body, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		for i, line := range strings.Split(string(body), "\n") {
			if c := strings.Index(line, "--"); c >= 0 {
				line = line[:c]
			}
			m := nowSQL.FindString(line)
			if m == "" {
				continue
			}
			if !found[e.Name()] && !registered[e.Name()] {
				t.Errorf("迁移 %s 第 %d 行写了当前时刻（%s）。从模板拷出来的库里，这一列是模板建成的时刻（比测试开始早几秒到几分钟），"+
					"不是测试自己迁移的时刻：把 {迁移, 表.列, 怎么写的} 登记进 dbtest_test.go 的 migrationClockWrites（只是列的默认值、"+
					"迁移时不写行的也登记并写明），再看一下有没有测试依赖这一列不早于测试开始", e.Name(), i+1, m)
			}
			found[e.Name()] = true
		}
	}
	conn := NewAt(t, 0)
	for _, w := range migrationClockWrites {
		if !found[w.migration] {
			t.Errorf("migrationClockWrites 登记了 %s（%s），迁移里却没找到写当前时刻的地方：删掉这一条或改对迁移名", w.migration, w.column)
		}
		table, column, ok := strings.Cut(w.column, ".")
		var n int
		if err := conn.QueryRow(`SELECT COUNT(*) FROM pragma_table_info(?) WHERE name = ?`, table, column).Scan(&n); !ok || err != nil || n != 1 {
			t.Errorf("migrationClockWrites 登记的列 %s 在最新结构里不存在（%v）", w.column, err)
		}
	}
}

// b125 / b129：从模板写出来的库和从头迁移到最新的库是同一份内容——结构（sqlite_schema 的每一行）、文件头里的几项（user_version、
// 应用标识、日志模式、页大小……）、每张表的每一行（含 sqlite_sequence 的自增计数）逐值相等；只有 migrationClockWrites 里的列各自
// 是建库那段时间里的时刻。值按类型写（整数十进制、浮点、文本、BLOB 十六进制、NULL），大整数也比得出差别。库文件完整、外键没有断的；
// 两个库各自写入互不影响。
func TestTemplateMatchesFreshMigration(t *testing.T) {
	copied := New(t)
	tplFrom, tplTo := template.migrateStart, template.migrateEnd
	// 等到模板建成之后的下一秒再从头迁移：没登记的"当前时刻"列在两边一定不一样，不会碰巧同一秒而看不出来。
	for time.Now().Unix() <= tplTo.Unix() {
		time.Sleep(10 * time.Millisecond)
	}
	freshFrom := time.Now()
	fresh := NewAt(t, 0)
	freshTo := time.Now()

	a, aClock := dump(t, fresh, freshFrom, freshTo)
	b, bClock := dump(t, copied, tplFrom, tplTo)
	if a != b {
		al, bl := strings.Split(a, "\n"), strings.Split(b, "\n")
		for i := range min(len(al), len(bl)) {
			if al[i] != bl[i] {
				t.Fatalf("模板写出来的库和从头迁移的不一样（第一处不同）：\n从头迁移：%s\n模板：    %s\n"+
					"如果是迁移写入了当前时刻，把那一列登记进 migrationClockWrites", al[i], bl[i])
			}
		}
		t.Fatalf("模板写出来的库和从头迁移的行数不一样：\n从头迁移：%s\n模板：%s", a, b)
	}
	if aClock["roles.created_at"] != 5 || bClock["roles.created_at"] != 5 {
		t.Fatalf("五个内置角色的 created_at 都要核对到：从头迁移 %v，模板 %v", aClock, bClock)
	}
	var mode string
	if err := copied.QueryRow(`PRAGMA journal_mode`).Scan(&mode); err != nil || mode != "wal" {
		t.Fatalf("拷出来的库应是 WAL：%q %v", mode, err)
	}
	for _, q := range []string{`PRAGMA integrity_check`, `PRAGMA foreign_key_check`} {
		rows := queryLines(t, copied, q)
		if q == `PRAGMA integrity_check` && !slices.Equal(rows, []string{`text:"ok"`}) || q == `PRAGMA foreign_key_check` && len(rows) != 0 {
			t.Fatalf("%s：%v", q, rows)
		}
	}
	other := New(t)
	if _, err := copied.Exec(`INSERT INTO members (name, created_at, updated_at) VALUES ('只在这个库里', 0, 0)`); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := other.QueryRow(`SELECT COUNT(*) FROM members WHERE name = '只在这个库里'`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("另一个库不该看到：%d %v", n, err)
	}
}

// b129：值按类型写，大整数、整数和同样写法的文本、浮点、BLOB、NULL 各自分得开（原先 %q 把大于 0x10FFFF 的整数都写成同一个替换字符）。
func TestSQLValueIsTyped(t *testing.T) {
	vals := []any{int64(1796880959), int64(1796880961), int64(0x110000), int64(0x110001), "1796880959", float64(1796880959),
		[]byte("1796880959"), nil, int64(-1), "", []byte{}}
	seen := map[string]any{}
	for _, v := range vals {
		s := sqlValue(v)
		if prev, ok := seen[s]; ok {
			t.Fatalf("%#v 和 %#v 写成了同一个 %s", prev, v, s)
		}
		seen[s] = v
	}
}

// sqlValue 把一个值按类型写成文字（modernc 的驱动给出 int64、float64、string、[]byte、nil）。
func sqlValue(v any) string {
	switch x := v.(type) {
	case nil:
		return "NULL"
	case int64:
		return strconv.FormatInt(x, 10)
	case float64:
		return "real:" + strconv.FormatFloat(x, 'g', -1, 64)
	case string:
		return "text:" + strconv.Quote(x)
	case []byte:
		return "blob:x'" + hex.EncodeToString(x) + "'"
	case bool:
		return "bool:" + strconv.FormatBool(x)
	case time.Time:
		return "time:" + x.UTC().Format(time.RFC3339Nano)
	default:
		return fmt.Sprintf("%T:%#v", v, v)
	}
}

// queryLines 执行 q，每行的各列按类型写、用逗号连起来。
func queryLines(t *testing.T, conn *sql.DB, q string) []string {
	t.Helper()
	rows, err := conn.Query(q)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for rows.Next() {
		vals := scanRow(t, rows, len(cols))
		parts := make([]string, len(vals))
		for i, v := range vals {
			parts[i] = sqlValue(v)
		}
		out = append(out, strings.Join(parts, ", "))
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func scanRow(t *testing.T, rows *sql.Rows, n int) []any {
	t.Helper()
	vals := make([]any, n)
	ptrs := make([]any, n)
	for i := range vals {
		ptrs[i] = &vals[i]
	}
	if err := rows.Scan(ptrs...); err != nil {
		t.Fatal(err)
	}
	return vals
}

// dump 把库的内容写成一段可以比较的文字：文件头里的几项、结构、每张表排好序的行（每个值按类型写）。migrationClockWrites 里的列
// 要是 [from, to] 这段时间里的 Unix 秒（容一秒的取整），写成"<建库时刻>"；不是的记一条错误。clocked 是各列核对过几个值。
func dump(t *testing.T, conn *sql.DB, from, to time.Time) (text string, clocked map[string]int) {
	t.Helper()
	clockCols := map[string]bool{}
	for _, w := range migrationClockWrites {
		clockCols[w.column] = true
	}
	clocked = map[string]int{}
	var sb strings.Builder
	for _, p := range []string{"user_version", "application_id", "journal_mode", "page_size", "auto_vacuum", "encoding"} {
		fmt.Fprintf(&sb, "%s=%s\n", p, strings.Join(queryLines(t, conn, `PRAGMA `+p), " "))
	}
	var tables []string
	for _, line := range queryLines(t, conn, `SELECT type, name, tbl_name, sql FROM sqlite_schema ORDER BY type, name`) {
		sb.WriteString(line + "\n")
	}
	if err := func() error {
		rows, err := conn.Query(`SELECT name FROM sqlite_schema WHERE type = 'table' ORDER BY name`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var name string
			if err := rows.Scan(&name); err != nil {
				return err
			}
			tables = append(tables, name)
		}
		return rows.Err()
	}(); err != nil {
		t.Fatal(err)
	}
	for _, name := range tables {
		r, err := conn.Query(`SELECT * FROM "` + strings.ReplaceAll(name, `"`, `""`) + `"`)
		if err != nil {
			t.Fatal(err)
		}
		cols, _ := r.Columns()
		var lines []string
		for r.Next() {
			vals := scanRow(t, r, len(cols))
			parts := make([]string, len(vals))
			for i, v := range vals {
				col := name + "." + cols[i]
				if clockCols[col] && v != nil {
					sec, ok := v.(int64)
					if !ok || sec < from.Unix()-1 || sec > to.Unix()+1 {
						t.Errorf("%s = %s 不是建库那段时间（%d～%d）里的 Unix 秒", col, sqlValue(v), from.Unix(), to.Unix())
					}
					clocked[col]++
					parts[i] = cols[i] + "=<建库时刻>"
					continue
				}
				parts[i] = cols[i] + "=" + sqlValue(v)
			}
			lines = append(lines, strings.Join(parts, ", "))
		}
		if err := r.Err(); err != nil {
			t.Fatal(err)
		}
		r.Close()
		slices.Sort(lines)
		fmt.Fprintf(&sb, "%s（%d 行）\n", name, len(lines))
		for _, l := range lines {
			sb.WriteString("  " + l + "\n")
		}
	}
	return sb.String(), clocked
}
