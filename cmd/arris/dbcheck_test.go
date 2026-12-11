package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"

	"arris/internal/auth"
	"arris/internal/db"
)

// 部署脚本和平台之间的约定：db-check、init、serve 的输出和退出码，部署脚本照着判断。

// filesIn 是目录里每个文件的名字、大小、修改时间和内容摘要（目录不存在时为空）：用来确认"什么都没有新建、改动"。
func filesIn(t *testing.T, dir string) string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return ""
	}
	if err != nil {
		t.Fatal(err)
	}
	var lines []string
	for _, e := range entries {
		info, err := e.Info()
		if err != nil {
			t.Fatal(err)
		}
		line := fmt.Sprintf("%s %d %d", e.Name(), info.Size(), info.ModTime().UnixNano())
		if info.Mode().IsRegular() {
			data, err := os.ReadFile(filepath.Join(dir, e.Name()))
			if err != nil {
				t.Fatal(err)
			}
			sum := sha256.Sum256(data)
			line += " " + hex.EncodeToString(sum[:])
		}
		lines = append(lines, line)
	}
	sort.Strings(lines)
	return strings.Join(lines, "\n")
}

func latestSchema(t *testing.T) int {
	t.Helper()
	v, err := db.LatestVersion()
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// okLine 是约定里正常时的那一行。
func okLine(t *testing.T, schema int, key string) string {
	return fmt.Sprintf("ok schema=%d app_schema=%d key=%s\n", schema, latestSchema(t), key)
}

// 手册第 15 节第 1 步（中转接法是 deploy/RELAY.md 第 15 节第 4 步；只设数据目录，不给密钥）：没有库时 db-check 回 2、serve 拒绝启动，什么都不建；init 之后 db-check 回 0。
func TestDeployPrecheckSequence(t *testing.T) {
	clearArrisEnv(t)
	dir := filepath.Join(t.TempDir(), "arris-precheck")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ARRIS_DATA_DIR", dir)
	t.Setenv("ARRIS_LISTEN", "127.0.0.1:0")
	e := &cliEnv{t: t, dir: dir}
	dbPath := filepath.Join(dir, "arris.db")

	r := e.run("", "db-check").wantCode(t, dbCheckMissing, "", "错误：数据库不存在："+dbPath)
	if r.stdout != "" {
		t.Fatalf("stdout：%q", r.stdout)
	}
	e.run("", "serve").wantFail(t, exitError, "错误：数据库不存在："+dbPath+"\n")
	if got := filesIn(t, dir); got != "" {
		t.Fatalf("db-check、serve 不该建任何文件：%s", got)
	}

	r = e.run("", "init").wantOK(t)
	if r.stdout != fmt.Sprintf("已新建 %s，结构版本 %d\n", dbPath, latestSchema(t)) {
		t.Fatalf("init：%q", r.stdout)
	}
	if e.keyFileExists() {
		t.Fatal("init 不该生成服务器密钥")
	}
	r = e.run("", "db-check").wantOK(t)
	if r.stdout != okLine(t, latestSchema(t), "none") || r.stderr != "" {
		t.Fatalf("db-check：%q %q", r.stdout, r.stderr)
	}
	// init 可以重复运行。
	if r := e.run("", "init").wantOK(t); r.stdout != fmt.Sprintf("%s 已是结构版本 %d\n", dbPath, latestSchema(t)) {
		t.Fatalf("再 init：%q", r.stdout)
	}

	// 有库之后 serve 照常启动（全新的库、没给密钥：生成密钥，同以前），健康检查照旧。
	base, stop, logs := startServe(t)
	res, body := httpDo(t, http.MethodGet, base+"/api/health", "", nil)
	if res.StatusCode != http.StatusOK || !strings.Contains(body, `"ok":true`) {
		t.Fatalf("健康检查：%d %s", res.StatusCode, body)
	}
	if code := stop(); code != exitOK {
		t.Fatalf("退出码 %d：%s", code, logs.String())
	}
}

// 负责人本机的用法：先 user create 建第一个管理员（顺带建库），再 serve。
func TestUserCreateThenServeStillWorks(t *testing.T) {
	e := newCLIEnv(t)
	t.Setenv("ARRIS_LISTEN", "127.0.0.1:0")
	e.run("", "serve").wantFail(t, exitError, "错误：数据库不存在："+filepath.Join(e.dir, "arris.db"))
	e.run("", "user", "create", "admin", "--role", "admin").wantOK(t)
	_, stop, logs := startServe(t)
	if code := stop(); code != exitOK {
		t.Fatalf("退出码 %d：%s", code, logs.String())
	}
	e.run("", "db-check").wantCode(t, dbCheckOK, okLine(t, latestSchema(t), "none"), "")
}

// 空文件（结构版本 0）：serve 不把它当新库从头建表；db-check 回 3。文件原样不动。
func TestEmptyDatabaseFileIsNotANewDatabase(t *testing.T) {
	e := newCLIEnv(t)
	t.Setenv("ARRIS_LISTEN", "127.0.0.1:0")
	path := filepath.Join(e.dir, "arris.db")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	before := filesIn(t, e.dir)
	e.run("", "serve").wantFail(t, exitError, "的结构版本是 0（空文件，或者不是这个平台的数据库），没有启动")
	e.run("", "db-check").wantCode(t, dbCheckDamaged, "", "的结构版本是 0")
	if info, err := os.Stat(path); err != nil || info.Size() != 0 {
		t.Fatalf("空文件应原样不动：%v %v", info, err)
	}
	if got := filesIn(t, e.dir); got != before {
		t.Fatalf("db-check 改动了目录：\n%s\n%s", before, got)
	}
}

// 补充①：检查一个旁边没有 -wal 的独立快照（在线备份写出来的、原样复制出来的库文件）时，所在目录的文件前后一样，
// 不留下 -wal、-shm；数据目录里干净关闭的库也一样。
func TestDBCheckCreatesNoFiles(t *testing.T) {
	e := newCLIEnv(t)
	e.run(goodNewPassword+"\n", "user", "create", "alice", "--role", "admin", "--password-stdin").wantOK(t)
	e.sealTOTP("alice", testSecretKey)

	backups := filepath.Join(t.TempDir(), "backups")
	snap := filepath.Join(backups, ".partial-arris-20261208-033000.db")
	e.run("", "backup", snap).wantOK(t)
	copied := filepath.Join(t.TempDir(), "copy.db")
	data, err := os.ReadFile(filepath.Join(e.dir, "arris.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(copied, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if data[18] != 2 || data[19] != 2 {
		t.Fatal("数据目录里的库文件头应标着 WAL 模式（只读打开这种库才会建 -wal、-shm）")
	}

	for _, c := range []struct{ dir, file string }{{backups, snap}, {filepath.Dir(copied), copied}, {e.dir, ""}} {
		args := []string{"db-check"}
		if c.file != "" {
			args = append(args, "--db", c.file)
		}
		before := filesIn(t, c.dir)
		for range 2 {
			if r := e.run("", args...).wantOK(t); r.stdout != okLine(t, latestSchema(t), "match") || r.stderr != "" {
				t.Fatalf("%v：%q %q", args, r.stdout, r.stderr)
			}
		}
		if after := filesIn(t, c.dir); after != before {
			t.Fatalf("%v 改动了目录：\n之前：\n%s\n之后：\n%s", args, before, after)
		}
	}
}

// 补充①：检查正在被服务使用的库（旁边已有 -wal、-shm）照常只读打开，读得到还在 WAL 里的数据。
func TestDBCheckLiveDatabase(t *testing.T) {
	e := newCLIEnv(t)
	e.run("", "init").wantOK(t)
	live := e.open()
	defer live.Close()
	// 还没并进主文件的加密数据：用对的密钥核对得上，说明读到了 WAL。
	if _, err := live.Exec(`INSERT INTO users (username, display_name, password_hash, totp_secret_enc, created_at, updated_at)
		VALUES ('alice', 'alice', 'x', ?, 0, 0)`, seal(t, testSecretKey, "JBSWY3DPEHPK3PXP", auth.TOTPSecretPurpose)); err != nil {
		t.Fatal(err)
	}
	for _, suffix := range []string{"-wal", "-shm"} {
		if _, err := os.Stat(filepath.Join(e.dir, "arris.db"+suffix)); err != nil {
			t.Fatalf("库开着时应有 %s：%v", suffix, err)
		}
	}
	e.run("", "db-check").wantCode(t, dbCheckOK, okLine(t, latestSchema(t), "match"), "")
	if _, err := live.Exec(`UPDATE users SET display_name = 'Alice'`); err != nil {
		t.Fatalf("检查之后照常写：%v", err)
	}
}

// 退出码 3：库文件写坏了、截断了、外键对不上。
func TestDBCheckDamagedDatabase(t *testing.T) {
	e := newCLIEnv(t)
	e.run(goodNewPassword+"\n", "user", "create", "alice", "--role", "admin", "--password-stdin").wantOK(t)
	for i := range 200 {
		e.exec(`INSERT INTO members (name, created_at, updated_at) VALUES (?, 0, 0)`, "成员 "+strconv.Itoa(i)+strings.Repeat("长", 50))
	}
	good, err := os.ReadFile(filepath.Join(e.dir, "arris.db"))
	if err != nil {
		t.Fatal(err)
	}
	write := func(data []byte) string {
		p := filepath.Join(t.TempDir(), "arris.db")
		if err := os.WriteFile(p, data, 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}

	e.run("", "db-check", "--db", write(good[:len(good)/2])).wantCode(t, dbCheckDamaged, "", "错误：")
	garbage := bytes.Repeat([]byte("not a database "), 300)
	e.run("", "db-check", "--db", write(garbage)).wantCode(t, dbCheckDamaged, "", "不是完好的数据库")
	// 文件头完好、中间一页写坏。
	broken := append([]byte(nil), good...)
	for i := 4096 * 3; i < 4096*4 && i < len(broken); i++ {
		broken[i] = 0xA5
	}
	e.run("", "db-check", "--db", write(broken)).wantCode(t, dbCheckDamaged, "", "错误：")

	// 外键对不上（绕过约束写进去的）。
	conn := e.open()
	c, err := conn.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{`PRAGMA foreign_keys = OFF`, `INSERT INTO user_recovery_codes (user_id, code_hash) VALUES (999, 'x')`} {
		if _, err := c.ExecContext(context.Background(), q); err != nil {
			t.Fatal(err)
		}
	}
	c.Close()
	conn.Close()
	e.run("", "db-check").wantCode(t, dbCheckDamaged, "", "错误：外键检查：表 user_recovery_codes 第 1 行引用的 users 不存在")
}

// 退出码 4：库的结构版本比程序新。比程序旧不算错（启动时会升级），照常回 0。
func TestDBCheckSchemaVersions(t *testing.T) {
	e := newCLIEnv(t)
	conn, err := db.Open(filepath.Join(e.dir, "arris.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := db.MigrateTo(context.Background(), conn, 1); err != nil {
		t.Fatal(err)
	}
	conn.Close()
	e.run("", "db-check").wantCode(t, dbCheckOK, okLine(t, 1, "none"), "")
	if r := e.run("", "init").wantOK(t); r.stdout != fmt.Sprintf("已升级 %s，结构版本 1 → %d\n", filepath.Join(e.dir, "arris.db"), latestSchema(t)) {
		t.Fatalf("init 升级：%q", r.stdout)
	}

	newer := latestSchema(t) + 1
	e.exec(`PRAGMA user_version = ` + strconv.Itoa(newer))
	r := e.run("", "db-check").wantCode(t, dbCheckTooNew, "", fmt.Sprintf("错误：库的结构版本 %d 比程序的 %d 新", newer, latestSchema(t)))
	if r.stdout != "" {
		t.Fatalf("stdout：%q", r.stdout)
	}
	e.run("", "init").wantFail(t, exitError, "比程序认识的")
	e.run("", "serve").wantFail(t, exitError, "比程序认识的")
}

// 退出码 5：密钥对不上，或者库里有加密数据而没有密钥；库里没有加密数据时不要密钥（key=none）。输出里没有密钥。
func TestDBCheckServerKey(t *testing.T) {
	e := newCLIEnv(t)
	e.run(goodNewPassword+"\n", "user", "create", "alice", "--role", "admin", "--password-stdin").wantOK(t)
	e.run("", "db-check").wantCode(t, dbCheckOK, okLine(t, latestSchema(t), "none"), "")
	t.Setenv("ARRIS_SECRET_KEY", "")
	e.run("", "db-check").wantCode(t, dbCheckOK, okLine(t, latestSchema(t), "none"), "")

	e.sealTOTP("alice", testSecretKey)
	var outputs []string
	check := func(code int, stdout, stderr string) {
		t.Helper()
		r := e.run("", "db-check").wantCode(t, code, stdout, stderr)
		outputs = append(outputs, r.stdout+r.stderr)
	}
	check(dbCheckKeyWrong, "", "错误：库里有用服务器密钥加密的数据，没有服务器密钥（ARRIS_SECRET_KEY 没有设置，"+
		filepath.Join(e.dir, "secret.key")+" 也不存在）")
	t.Setenv("ARRIS_SECRET_KEY", otherSecretKey)
	check(dbCheckKeyWrong, "", "错误：服务器密钥（来自 环境变量 ARRIS_SECRET_KEY）解不开库里加密的数据（核对了 1 条，一条都解不开）")
	t.Setenv("ARRIS_SECRET_KEY", "short")
	check(dbCheckKeyWrong, "", "服务器密钥用不了：服务器密钥太短")
	t.Setenv("ARRIS_SECRET_KEY", testSecretKey)
	check(dbCheckOK, okLine(t, latestSchema(t), "match"), "")
	// 密钥在数据目录的 secret.key 里。
	t.Setenv("ARRIS_SECRET_KEY", "")
	if err := os.WriteFile(filepath.Join(e.dir, "secret.key"), []byte(otherSecretKey), 0o600); err != nil {
		t.Fatal(err)
	}
	check(dbCheckKeyWrong, "", filepath.Join(e.dir, "secret.key")+"）解不开库里加密的数据")
	if err := os.WriteFile(filepath.Join(e.dir, "secret.key"), []byte(testSecretKey), 0o600); err != nil {
		t.Fatal(err)
	}
	check(dbCheckOK, okLine(t, latestSchema(t), "match"), "")
	for _, out := range outputs {
		if strings.Contains(out, testSecretKey) || strings.Contains(out, otherSecretKey) || strings.Contains(out, "short") {
			t.Fatalf("输出里不该有密钥：%s", out)
		}
	}
}

// 升级之前用新程序检查正在用的库（比程序旧）：以后新加的加密列在旧库里还没有，跳过它们，不是查询出错（回 1）。
func TestDBCheckSkipsEncryptedColumnsAnOlderDatabaseLacks(t *testing.T) {
	e := newCLIEnv(t)
	e.run(goodNewPassword+"\n", "user", "create", "alice", "--role", "admin", "--password-stdin").wantOK(t)
	// 程序认识的加密列比这个库多。
	saved := encryptedColumns
	defer func() { encryptedColumns = saved }()
	encryptedColumns = append(append([]encryptedColumn(nil), saved...),
		encryptedColumn{"qq_channels", "secret_enc", "qq-secret", "以后才有的表"},
		encryptedColumn{"users", "future_enc", "future", "以后才有的列"})
	e.run("", "db-check").wantCode(t, dbCheckOK, okLine(t, latestSchema(t), "none"), "")
	e.sealTOTP("alice", testSecretKey)
	e.run("", "db-check").wantCode(t, dbCheckOK, okLine(t, latestSchema(t), "match"), "")
}

// 用法不对回 1（2 留给"文件不存在"）；--help 照常。
func TestDBCheckUsage(t *testing.T) {
	e := newCLIEnv(t)
	e.run("", "db-check", "extra").wantCode(t, dbCheckFailed, "", "用法：arris db-check")
	e.run("", "db-check", "--bogus").wantCode(t, dbCheckFailed, "", "flag provided but not defined")
	e.run("", "db-check", "--help").wantCode(t, dbCheckOK, "退出码：0 正常", "")
	e.run("", "init", "extra").wantFail(t, exitUsage, "用法：arris")
	r := e.run("", "help").wantOK(t)
	for _, want := range []string{"init ", "db-check [--db 文件]", "数据库不存在时拒绝启动", "数据库不存在时新建"} {
		if !strings.Contains(r.stdout, want) {
			t.Fatalf("help 里应有 %q：%s", want, r.stdout)
		}
	}
}

// 补充③：部署脚本依赖的 arris version 的输出（arris <版本>）。GET /api/health 见 TestServeStartsAndShutsDown、
// TestDeployPrecheckSequence。
func TestVersionOutputIsPinned(t *testing.T) {
	old := version
	version = "1.4.2-rc.1"
	defer func() { version = old }()
	var out, errOut bytes.Buffer
	if code := (&app{stdout: &out, stderr: &errOut}).run(context.Background(), []string{"version"}); code != exitOK ||
		out.String() != "arris 1.4.2-rc.1\n" || errOut.Len() != 0 {
		t.Fatalf("%d %q %q", code, out.String(), errOut.String())
	}
}
