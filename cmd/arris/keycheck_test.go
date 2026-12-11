package main

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"arris/internal/accounts"
	"arris/internal/auth"
	"arris/internal/netease"
	"arris/internal/secret"
)

// otherSecretKey 是"另一把"服务器密钥：不是加密库里数据的那一把。
const otherSecretKey = "another-server-key-0123456789"

// seal 用 key 加密 plain（用途 purpose）。
func seal(t *testing.T, key, plain, purpose string) string {
	t.Helper()
	box, err := secret.New(key)
	if err != nil {
		t.Fatal(err)
	}
	enc, err := box.EncryptString(plain, purpose)
	if err != nil {
		t.Fatal(err)
	}
	return enc
}

// sealTOTP 给账号放一个用 key 加密的两步验证密钥（像绑定过两步验证那样）。
func (e *cliEnv) sealTOTP(username, key string) {
	e.t.Helper()
	e.exec(`UPDATE users SET totp_secret_enc = ? WHERE username = ?`, seal(e.t, key, "JBSWY3DPEHPK3PXP", auth.TOTPSecretPurpose), username)
}

func (e *cliEnv) keyFileExists() bool {
	e.t.Helper()
	_, err := os.Stat(filepath.Join(e.dir, "secret.key"))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		e.t.Fatal(err)
	}
	return err == nil
}

// 第 11 条：手上的密钥不是加密库里数据的那一把时拒绝启动，说清楚怎么办；对的那一把照常启动。
func TestServeRefusesAServerKeyThatDidNotEncryptTheData(t *testing.T) {
	e := newCLIEnv(t)
	t.Setenv("ARRIS_LISTEN", "127.0.0.1:0")
	e.run(goodNewPassword+"\n", "user", "create", "alice", "--role", "admin", "--password-stdin").wantOK(t)
	e.sealTOTP("alice", testSecretKey)

	_, stop, logs := startServe(t)
	if code := stop(); code != exitOK || strings.Contains(logs.String(), "解不开") {
		t.Fatalf("对的密钥应照常启动：%d\n%s", code, logs.String())
	}

	// 环境变量里换成了别的密钥。
	t.Setenv("ARRIS_SECRET_KEY", otherSecretKey)
	r := e.run("", "serve")
	r.wantFail(t, exitError, "错误：服务器密钥（来自 环境变量 ARRIS_SECRET_KEY）解不开库里加密的数据")
	for _, want := range []string{"核对了 1 条，一条都解不开", "把 ARRIS_SECRET_KEY 设回原来的密钥", "arris reset-encrypted --yes"} {
		if !strings.Contains(r.stderr, want) {
			t.Fatalf("应说清楚怎么办（%q）：%s", want, r.stderr)
		}
	}
	if strings.Contains(r.stderr, otherSecretKey) || strings.Contains(r.stderr, testSecretKey) {
		t.Fatal("错误信息里不该有密钥")
	}

	// 密钥文件里是别的密钥。
	t.Setenv("ARRIS_SECRET_KEY", "")
	if err := os.WriteFile(filepath.Join(e.dir, "secret.key"), []byte(otherSecretKey), 0o600); err != nil {
		t.Fatal(err)
	}
	e.run("", "serve").wantFail(t, exitError, filepath.Join(e.dir, "secret.key")+"）解不开库里加密的数据")

	// 只有网易账号的会话是加密的（没有人开两步验证）也一样核对。
	e.exec(`UPDATE users SET totp_secret_enc = NULL`)
	e.exec(`INSERT INTO netease_accounts (label, cookies_enc, is_active, created_at, updated_at) VALUES ('账号 1', ?, 0, 0, 0)`,
		seal(t, testSecretKey, `{"cookies":[]}`, accounts.PurposeSession))
	e.run("", "serve").wantFail(t, exitError, "解不开库里加密的数据")
	if err := os.WriteFile(filepath.Join(e.dir, "secret.key"), []byte(testSecretKey), 0o600); err != nil {
		t.Fatal(err)
	}
	_, stop, logs = startServe(t, withFakeNetEase(newFakeNetEase(t)))
	if code := stop(); code != exitOK {
		t.Fatalf("密钥文件放回对的那一把后应能启动：%d\n%s", code, logs.String())
	}
}

// withFakeNetEase 让 serve 的网易账号管理器指向假网易（库里有网易账号的测试一律加上，绝不碰真的网易）。
func withFakeNetEase(fake *fakeNetEase) func(*app) {
	return func(a *app) {
		a.tuneAccounts = func(m *accounts.Manager) {
			m.Client = &netease.Client{HTTP: fake.srv.Client(), APIBase: fake.srv.URL, URSBase: fake.srv.URL}
			m.MinInterval = 0
		}
	}
}

// 第 11 条：密钥丢了（没有环境变量也没有 secret.key）而库里有密文时，不生成新密钥、拒绝启动；全新的库照旧生成。
func TestServeGeneratesAKeyOnlyForAFreshDatabase(t *testing.T) {
	e := newCLIEnv(t)
	t.Setenv("ARRIS_LISTEN", "127.0.0.1:0")
	t.Setenv("ARRIS_SECRET_KEY", "")

	// 全新的库（init 建的，init 不碰密钥）：serve 生成密钥，下次启动用同一把。
	e.run("", "init").wantOK(t)
	if e.keyFileExists() {
		t.Fatal("init 不该生成密钥")
	}
	_, stop, logs := startServe(t)
	if code := stop(); code != exitOK || !strings.Contains(logs.String(), "生成了新的密钥") || !e.keyFileExists() {
		t.Fatalf("全新的库应生成密钥：%d\n%s", code, logs.String())
	}
	key, err := os.ReadFile(filepath.Join(e.dir, "secret.key"))
	if err != nil {
		t.Fatal(err)
	}
	e.run(goodNewPassword+"\n", "user", "create", "alice", "--role", "admin", "--password-stdin").wantOK(t)
	e.sealTOTP("alice", string(key))
	_, stop, logs = startServe(t)
	if code := stop(); code != exitOK || strings.Contains(logs.String(), "生成了新的密钥") {
		t.Fatalf("第二次启动应沿用生成的密钥：%d\n%s", code, logs.String())
	}

	// 密钥文件丢了：拒绝启动，不生成新的。
	if err := os.Remove(filepath.Join(e.dir, "secret.key")); err != nil {
		t.Fatal(err)
	}
	r := e.run("", "serve")
	r.wantFail(t, exitError, "错误：没有找到服务器密钥（ARRIS_SECRET_KEY 没有设置，"+filepath.Join(e.dir, "secret.key")+" 也不存在），"+
		"库里有用服务器密钥加密的数据，没有启动")
	if !strings.Contains(r.stderr, "把原来的 secret.key 放回数据目录") || !strings.Contains(r.stderr, "arris reset-encrypted --yes") {
		t.Fatalf("应说清楚怎么办：%s", r.stderr)
	}
	if e.keyFileExists() {
		t.Fatal("库里有密文时不该生成新密钥")
	}
	// 还没确认的两步验证密钥（绑定到一半）也算。
	e.exec(`UPDATE users SET totp_pending_secret_enc = totp_secret_enc, totp_secret_enc = NULL`)
	e.run("", "serve").wantFail(t, exitError, "没有找到服务器密钥")
	if e.keyFileExists() {
		t.Fatal("库里有密文时不该生成新密钥")
	}
}

// 第 11 条：账号维护命令不加密也不解密任何东西，密钥对不对都照常做（密钥丢了正要用 reset-totp），只提醒一句；
// 密钥丢了时不替库里的密文生成新密钥（不然 serve 就以为找到了密钥）。
func TestUserCommandsWithALostOrWrongKey(t *testing.T) {
	e := newCLIEnv(t)
	e.run(goodNewPassword+"\n", "user", "create", "alice", "--role", "admin", "--password-stdin").wantOK(t)
	e.run(goodNewPassword+"\n", "user", "create", "bob", "--role", "viewer", "--password-stdin").wantOK(t)
	e.sealTOTP("alice", testSecretKey)
	e.sealTOTP("bob", testSecretKey)

	// 对的密钥：没有提醒。
	if r := e.run("", "user", "list").wantOK(t); r.stderr != "" {
		t.Fatalf("对的密钥不该提醒：%s", r.stderr)
	}
	// 别的密钥：照常做，提醒一句。
	t.Setenv("ARRIS_SECRET_KEY", otherSecretKey)
	r := e.run("", "user", "list").wantOK(t)
	if !strings.Contains(r.stdout, "alice") || !strings.Contains(r.stderr, "注意：现在的服务器密钥解不开库里加密的数据") {
		t.Fatalf("stdout：%s\nstderr：%s", r.stdout, r.stderr)
	}
	// 密钥丢了：照常做、提醒，不生成密钥文件。
	t.Setenv("ARRIS_SECRET_KEY", "")
	r = e.run("", "user", "reset-totp", "alice").wantOK(t)
	if !strings.Contains(r.stderr, "注意：没有找到服务器密钥") || e.keyFileExists() {
		t.Fatalf("stderr：%s；密钥文件：%v", r.stderr, e.keyFileExists())
	}
	e.run("", "user", "unlock", "bob").wantOK(t)
	if e.keyFileExists() {
		t.Fatal("库里还有密文（bob 的）时不该生成密钥")
	}
	// 密文都清掉了（相当于全新的库）：和 serve 一样生成密钥。
	e.run("", "user", "reset-totp", "bob").wantOK(t)
	if r := e.run("", "user", "list").wantOK(t); r.stderr != "" || !e.keyFileExists() {
		t.Fatalf("没有密文时应照旧生成密钥：%s", r.stderr)
	}
}

// 第 11 条：备份不需要密钥，也不生成；手上的密钥对不上库里的数据时提醒一句（备份照样做）。
func TestBackupWarnsAboutAMismatchedKey(t *testing.T) {
	e := newCLIEnv(t)
	e.run(goodNewPassword+"\n", "user", "create", "alice", "--role", "admin", "--password-stdin").wantOK(t)
	e.sealTOTP("alice", testSecretKey)
	if r := e.run("", "backup", filepath.Join(t.TempDir(), "a.db")).wantOK(t); r.stderr != "" {
		t.Fatalf("对的密钥不该提醒：%s", r.stderr)
	}
	t.Setenv("ARRIS_SECRET_KEY", otherSecretKey)
	r := e.run("", "backup", filepath.Join(t.TempDir(), "b.db")).wantOK(t)
	if !strings.HasPrefix(r.stdout, "已备份到 ") || !strings.Contains(r.stderr, "现在的服务器密钥解不开库里加密的数据") {
		t.Fatalf("stdout：%s\nstderr：%s", r.stdout, r.stderr)
	}
	t.Setenv("ARRIS_SECRET_KEY", "")
	r = e.run("", "backup", filepath.Join(t.TempDir(), "c.db")).wantOK(t)
	if !strings.Contains(r.stderr, "没有找到服务器密钥") || e.keyFileExists() {
		t.Fatalf("stderr：%s；密钥文件：%v", r.stderr, e.keyFileExists())
	}
}

// 第 11 条：密钥确实找不回来时，reset-encrypted 清掉库里用它加密的数据，服务才能起来；不加 --yes 只列出来；
// 现在的密钥解得开库里的数据时拒绝（密钥没丢）。
func TestResetEncryptedData(t *testing.T) {
	e := newCLIEnv(t)
	t.Setenv("ARRIS_LISTEN", "127.0.0.1:0")
	e.run(goodNewPassword+"\n", "user", "create", "alice", "--role", "admin", "--password-stdin").wantOK(t)
	e.run(goodNewPassword+"\n", "user", "create", "bob", "--role", "viewer", "--password-stdin").wantOK(t)
	e.sealTOTP("alice", testSecretKey)
	e.exec(`INSERT INTO user_recovery_codes (user_id, code_hash) SELECT id, 'x' FROM users WHERE username = 'alice'`)
	e.exec(`INSERT INTO netease_accounts (label, email, password_enc, cookies_enc, session_state, created_at, updated_at)
		VALUES ('账号 1', 'someone@example.com', ?, ?, 'ok', 0, 0)`,
		seal(t, testSecretKey, "pw", accounts.PurposePassword), seal(t, testSecretKey, `{"cookies":[]}`, accounts.PurposeSession))
	e.exec(`INSERT INTO sessions (token_hash, user_id, csrf_token, created_at, last_seen_at, expires_at)
		SELECT 'h-' || username, id, 'c', 0, 0, 4102444800 FROM users`)

	// 密钥没丢：拒绝。
	e.run("", "reset-encrypted", "--yes").wantFail(t, exitError, "现在的服务器密钥解得开库里加密的数据（核对了 3 条，解开 3 条），密钥没有丢，不需要清")

	// 密钥丢了。不加 --yes：只列出来，什么都不改。
	t.Setenv("ARRIS_SECRET_KEY", "")
	r := e.run("", "reset-encrypted").wantOK(t)
	for _, want := range []string{"双因素身份认证密钥：1 条", "网易账号的密码：1 条", "网易账号的会话：1 条", "什么都没改。确认要清掉就加 --yes 再运行一次。"} {
		if !strings.Contains(r.stdout, want) {
			t.Fatalf("输出里应有 %q：%s", want, r.stdout)
		}
	}
	if e.count(`SELECT COUNT(*) FROM users WHERE totp_secret_enc IS NOT NULL`) != 1 {
		t.Fatal("不加 --yes 不该改")
	}
	e.run("", "serve").wantFail(t, exitError, "没有找到服务器密钥")

	r = e.run("", "reset-encrypted", "--yes").wantOK(t)
	if !strings.Contains(r.stdout, "已清掉 1 个账号的双因素身份认证、1 个网易账号的凭据。现在可以启动服务了（会生成新的服务器密钥") {
		t.Fatalf("输出：%s", r.stdout)
	}
	if e.count(`SELECT COUNT(*) FROM users WHERE totp_secret_enc IS NOT NULL OR totp_pending_secret_enc IS NOT NULL`) != 0 ||
		e.count(`SELECT COUNT(*) FROM user_recovery_codes`) != 0 ||
		e.count(`SELECT COUNT(*) FROM netease_accounts WHERE password_enc IS NULL AND cookies_enc IS NULL
			AND session_state = 'none' AND email = 'someone@example.com'`) != 1 {
		t.Fatal("加密的数据应已清掉（网易账号的邮箱保留）")
	}
	// 清掉了两步验证的账号的会话作废，别的账号的不动（同 user reset-totp）。
	if e.count(`SELECT COUNT(*) FROM sessions WHERE token_hash = 'h-alice'`) != 0 || e.count(`SELECT COUNT(*) FROM sessions WHERE token_hash = 'h-bob'`) != 1 {
		t.Fatal("会话：清掉两步验证的账号的会话应作废，别的不动")
	}
	if e.count(`SELECT COUNT(*) FROM audit_log WHERE action = 'cli.encrypted_data_reset' AND username = 'cli'
		AND detail = '{"users":1,"netease_accounts":1,"notify_channels":0,"qq_bot":0,"qq_sessions":0}'`) != 1 {
		t.Fatal("应写审计 cli.encrypted_data_reset")
	}
	if r := e.run("", "reset-encrypted", "--yes").wantOK(t); r.stdout != "库里没有用服务器密钥加密的数据，不用清。\n" {
		t.Fatalf("再清一次：%s", r.stdout)
	}
	// 服务现在起得来（生成新密钥）。
	_, stop, logs := startServe(t, withFakeNetEase(newFakeNetEase(t)))
	if code := stop(); code != exitOK || !e.keyFileExists() {
		t.Fatalf("清掉后应能启动：%d\n%s", code, logs.String())
	}
	e.run("", "reset-encrypted", "extra").wantFail(t, exitUsage, "用法：arris")
	if r := e.run("", "help").wantOK(t); !strings.Contains(r.stdout, "reset-encrypted [--yes]") {
		t.Fatalf("help：%s", r.stdout)
	}
}
