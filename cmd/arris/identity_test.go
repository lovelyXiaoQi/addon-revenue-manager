package main

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"arris/internal/auth"
	"arris/internal/db"
	"arris/internal/db/dbtest"
)

// writeForeignDB 在 path 写一个别的程序的库：结构版本 3、没有应用标识，有 members、users、payments 这几张同名的表（放了几行），
// 没有这个平台结构版本 3 该有的网易账号、作品、流水。
func writeForeignDB(t *testing.T, path string) {
	t.Helper()
	conn, err := db.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	for _, q := range []string{
		`CREATE TABLE members (id INTEGER PRIMARY KEY, name TEXT)`,
		`CREATE TABLE users (id INTEGER PRIMARY KEY, username TEXT, password_hash TEXT)`,
		`CREATE TABLE payments (id INTEGER PRIMARY KEY, member_id INTEGER, amount INTEGER)`,
		`INSERT INTO members (name) VALUES ('成员甲')`,
		`INSERT INTO users (username, password_hash) VALUES ('frank', 'x')`,
		`PRAGMA user_version = 3`,
	} {
		if _, err := conn.Exec(q); err != nil {
			t.Fatalf("%s：%v", q, err)
		}
	}
}

// 别的程序的库（结构版本 3，表不全）放在数据目录里：db-check 回 3；serve、user 各子命令、backup、init、reset-encrypted 都拒绝
// （退出码 1），库文件和目录原样不动——尤其不能被当成这个平台的库升级。
func TestCommandsRefuseADatabaseOfAnotherPlatform(t *testing.T) {
	e := newCLIEnv(t)
	t.Setenv("ARRIS_LISTEN", "127.0.0.1:0")
	writeForeignDB(t, filepath.Join(e.dir, "arris.db"))
	before := filesIn(t, e.dir)
	e.run("", "db-check").wantCode(t, dbCheckDamaged, "", "不是这个平台的数据库（结构版本 3 该有的表缺")
	for _, args := range [][]string{
		{"serve"},
		{"user", "list"},
		{"user", "create", "frank", "--role", "admin"},
		{"user", "reset-password", "frank"},
		{"user", "reset-totp", "frank"},
		{"user", "unlock", "frank"},
		{"backup"},
		{"backup", filepath.Join(t.TempDir(), "copy.db")},
		{"init"},
		{"reset-encrypted", "--yes"},
	} {
		e.run("", args...).wantFail(t, exitError, "不是这个平台的数据库")
		if after := filesIn(t, e.dir); after != before {
			t.Fatalf("%v 改动了数据目录：\n%s\n%s", args, before, after)
		}
	}
}

// db-check：结构版本不是正数、只有无关的表、应用标识是别的、版本 0 却有表的，都回 3；文件原样不动。
func TestDBCheckRefusesForeignDatabases(t *testing.T) {
	e := newCLIEnv(t)
	for _, c := range []struct {
		setup []string
		want  string
	}{
		{[]string{`CREATE TABLE notes (x TEXT)`, `PRAGMA user_version = 1`}, "结构版本 1 该有的表缺"},
		{[]string{`CREATE TABLE notes (x TEXT)`, `PRAGMA user_version = 5`}, "结构版本 5 该有的表缺"},
		{[]string{`CREATE TABLE notes (x TEXT)`, `PRAGMA user_version = -1`}, "结构版本 -1 不是正数"},
		{[]string{`PRAGMA user_version = -3`}, "结构版本 -3 不是正数"},
		{[]string{`CREATE TABLE notes (x TEXT)`}, "结构版本是 0"},
		{[]string{`CREATE TABLE notes (x TEXT)`, `PRAGMA application_id = 1234`, `PRAGMA user_version = 2`}, "应用标识是 0x4d2"},
	} {
		dir := t.TempDir()
		path := filepath.Join(dir, "x.db")
		conn, err := db.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		for _, q := range c.setup {
			if _, err := conn.Exec(q); err != nil {
				t.Fatal(err)
			}
		}
		conn.Close()
		before := filesIn(t, dir)
		e.run("", "db-check", "--db", path).wantCode(t, dbCheckDamaged, "", c.want)
		if after := filesIn(t, dir); after != before {
			t.Fatalf("%v 改动了目录", c.setup)
		}
	}
	// 这个平台 0008 之前的库（没有应用标识）照常：0；init 把它升到最新，带上应用标识。
	conn, err := db.Open(filepath.Join(e.dir, "arris.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := db.MigrateTo(context.Background(), conn, 7); err != nil {
		t.Fatal(err)
	}
	conn.Close()
	e.run("", "db-check").wantCode(t, dbCheckOK, okLine(t, 7, "none"), "")
	e.run("", "init").wantOK(t)
	e.run("", "db-check").wantCode(t, dbCheckOK, okLine(t, latestSchema(t), "none"), "")
}

// db-check 不检查（退出码 1）：符号链接、旁边有 -journal、有 -wal 而没有 -shm；什么都不建。
func TestDBCheckRefusesUnsettledFiles(t *testing.T) {
	e := newCLIEnv(t)
	e.run("", "init").wantOK(t)
	path := filepath.Join(e.dir, "arris.db")
	for _, c := range []struct {
		files []string
		want  string
	}{
		{[]string{"-journal"}, "旁边有 -journal"},
		{[]string{"-wal"}, "旁边有 -wal 而没有 -shm"},
	} {
		for _, suffix := range c.files {
			if err := os.WriteFile(path+suffix, []byte("leftover"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		before := filesIn(t, e.dir)
		r := e.run("", "db-check").wantCode(t, dbCheckFailed, "", c.want)
		if r.stdout != "" {
			t.Fatalf("stdout：%q", r.stdout)
		}
		if after := filesIn(t, e.dir); after != before {
			t.Fatalf("%v 改动了目录：\n%s\n%s", c.files, before, after)
		}
		for _, suffix := range c.files {
			if err := os.Remove(path + suffix); err != nil {
				t.Fatal(err)
			}
		}
	}
	e.run("", "db-check").wantCode(t, dbCheckOK, okLine(t, latestSchema(t), "none"), "")
	link := filepath.Join(t.TempDir(), "link.db")
	if err := os.Symlink(path, link); err != nil {
		t.Skipf("建不了符号链接：%v", err)
	}
	e.run("", "db-check", "--db", link).wantCode(t, dbCheckFailed, "", "是符号链接，不检查")
	// 悬空的符号链接按文件不存在。
	dangling := filepath.Join(t.TempDir(), "dangling.db")
	if err := os.Symlink(filepath.Join(t.TempDir(), "none.db"), dangling); err != nil {
		t.Fatal(err)
	}
	e.run("", "db-check", "--db", dangling).wantCode(t, dbCheckMissing, "", "数据库不存在")
}

// 密钥文件在而读不了（这里用一个同名目录代替读不了的文件）：回 1，不是 5——说明不了密钥对不对。
func TestDBCheckUnreadableKeyFileIsNotAWrongKey(t *testing.T) {
	e := newCLIEnv(t)
	e.run(goodNewPassword+"\n", "user", "create", "alice", "--role", "admin", "--password-stdin").wantOK(t)
	e.sealTOTP("alice", testSecretKey)
	t.Setenv("ARRIS_SECRET_KEY", "")
	if err := os.Mkdir(filepath.Join(e.dir, "secret.key"), 0o700); err != nil {
		t.Fatal(err)
	}
	r := e.run("", "db-check").wantCode(t, dbCheckFailed, "", "读取密钥文件")
	if strings.Contains(r.stderr, testSecretKey) {
		t.Fatal("输出里不该有密钥")
	}
}

// 先抽到的密文一条都解不开时扩大到全部再下结论：前 5 条坏了、第 6 条是对的密钥加密的，密钥算对。
func TestDBCheckWidensTheKeySampleBeforeGivingUp(t *testing.T) {
	e := newCLIEnv(t)
	e.run("", "init").wantOK(t)
	for i := range 5 {
		e.exec(`INSERT INTO users (username, display_name, password_hash, totp_secret_enc, created_at, updated_at)
			VALUES (?, 'x', 'x', 'v1.broken', 0, 0)`, "broken"+string(rune('a'+i)))
	}
	e.exec(`INSERT INTO users (username, display_name, password_hash, totp_secret_enc, created_at, updated_at)
		VALUES ('good', 'x', 'x', ?, 0, 0)`, seal(t, testSecretKey, "JBSWY3DPEHPK3PXP", auth.TOTPSecretPurpose))
	e.run("", "db-check").wantCode(t, dbCheckOK, okLine(t, latestSchema(t), "match"), "")
	t.Setenv("ARRIS_SECRET_KEY", otherSecretKey)
	r := e.run("", "db-check").wantCode(t, dbCheckKeyWrong, "", "核对了 6 条，一条都解不开")
	if strings.Contains(r.stderr, otherSecretKey) || strings.Contains(r.stderr, testSecretKey) {
		t.Fatal("输出里不该有密钥")
	}
}

// 帮助说清楚 db-check 动不动文件：不再说"不改动任何文件"。
func TestDBCheckHelpSaysWhatItTouches(t *testing.T) {
	e := newCLIEnv(t)
	r := e.run("", "db-check", "--help").wantCode(t, dbCheckOK, "退出码：0 正常", "")
	for _, want := range []string{"不新建任何文件", "已有的 -shm", "符号链接", "-journal", "同一个读事务"} {
		if !strings.Contains(r.stdout, want) {
			t.Fatalf("帮助里应有 %q：%s", want, r.stdout)
		}
	}
	if strings.Contains(r.stdout, "不改动任何文件") {
		t.Fatalf("帮助：%s", r.stdout)
	}
}

// 全新的空数据目录里 init 只建库，别的文件一个都不建（不生成密钥、不建 backups/、不留 -wal/-shm）。
func TestInitCreatesOnlyTheDatabase(t *testing.T) {
	e := newCLIEnv(t)
	t.Setenv("ARRIS_SECRET_KEY", "")
	e.run("", "init").wantOK(t)
	entries, err := os.ReadDir(e.dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, d := range entries {
		names = append(names, d.Name())
	}
	if !slices.Equal(names, []string{"arris.db"}) {
		t.Fatalf("数据目录：%v", names)
	}
	conn := e.open()
	defer conn.Close()
	if id, err := db.ApplicationIDOf(context.Background(), conn); err != nil || id != db.ApplicationID {
		t.Fatalf("新建的库应带着应用标识：%#x %v", id, err)
	}
}

// 备份先写临时名、检查通过才改成正式名，从不覆盖：成功之后目录里只有正式名；目标已存在时原样不动；检查不通过的不发布。
func TestBackupPublishesOnlyCheckedFiles(t *testing.T) {
	e := newCLIEnv(t)
	e.run("", "user", "create", "frank", "--role", "admin").wantOK(t)
	e.run("", "backup").wantOK(t)
	e.run("", "backup", filepath.Join(e.dir, "backups", "manual.db")).wantOK(t)
	names := func(dir string) []string {
		list, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, d := range list {
			out = append(out, d.Name())
		}
		return out
	}
	backups := filepath.Join(e.dir, "backups")
	if got := names(backups); !slices.Equal(got, []string{"arris-20261208-133000.db", "manual.db"}) {
		t.Fatalf("backups/：%v", got)
	}
	before := filesIn(t, backups)
	e.run("", "backup").wantFail(t, exitError, "目标文件已存在")
	if after := filesIn(t, backups); after != before {
		t.Fatalf("目标已存在时不该动：\n%s\n%s", before, after)
	}

	// 检查不通过的不发布；改名不覆盖已有的文件。
	dir := t.TempDir()
	garbage := filepath.Join(dir, ".arris-backup-x.partial")
	if err := os.WriteFile(garbage, []byte(strings.Repeat("not a database ", 300)), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := checkBackup(context.Background(), garbage); err == nil {
		t.Fatal("坏文件应通不过检查")
	}
	foreign := filepath.Join(dir, "foreign.db")
	conn, err := db.Open(foreign)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(`CREATE TABLE notes (x TEXT); PRAGMA user_version = 3`); err != nil {
		t.Fatal(err)
	}
	conn.Close()
	if err := checkBackup(context.Background(), foreign); err == nil || !strings.Contains(err.Error(), "不是这个平台的数据库") {
		t.Fatalf("别的库应通不过检查：%v", err)
	}
	dest := filepath.Join(dir, "dest.db")
	if err := os.WriteFile(dest, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := publishNoReplace(garbage, dest); err == nil || !strings.Contains(err.Error(), "目标文件已存在") {
		t.Fatalf("不该覆盖：%v", err)
	}
	if data, _ := os.ReadFile(dest); string(data) != "keep" {
		t.Fatalf("目标被改了：%q", data)
	}
}

// 重置加密数据时网易账号的错误代号一起清掉（同一条 UPDATE）。
func TestResetEncryptedClearsTheErrorCode(t *testing.T) {
	conn := dbtest.New(t)
	_, err := conn.Exec(`INSERT INTO netease_accounts (label, password_enc, last_error, last_error_code, session_state, created_at, updated_at)
		VALUES ('A', 'dummy', '旧错误', 'netease_identity_mismatch', 'error', 1, 1)`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = resetEncryptedData(context.Background(), conn, 2); err != nil {
		t.Fatal(err)
	}
	var msg, code, state string
	if err = conn.QueryRow(`SELECT COALESCE(last_error, ''), COALESCE(last_error_code, ''), session_state FROM netease_accounts`).
		Scan(&msg, &code, &state); err != nil || msg != "" || code != "" || state != "none" {
		t.Fatalf("%q %q %q %v", msg, code, state, err)
	}
}
