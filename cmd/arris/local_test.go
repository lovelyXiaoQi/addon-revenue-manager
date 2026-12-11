package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"arris/internal/config"
	"arris/internal/db"
	"arris/internal/fileacl"
	"arris/internal/iam"
)

// startLocal 在后台跑 local（参数照给的），返回地址、停止函数（等它退出并返回退出码）、标准输出和日志。
func startLocal(t *testing.T, args ...string) (string, func() int, *syncBuffer, *syncBuffer) {
	t.Helper()
	out, logs := &syncBuffer{}, &syncBuffer{}
	addrs := make(chan net.Addr, 1)
	ctx, cancel := context.WithCancel(context.Background())
	a := &app{stdin: strings.NewReader(""), stdout: out, stderr: logs, iamOptions: []iam.Option{cheapArgon2()},
		onListen: func(addr net.Addr) { addrs <- addr }}
	done := make(chan int, 1)
	go func() { done <- a.run(ctx, append([]string{"local"}, args...)) }()
	select {
	case addr := <-addrs:
		var once sync.Once
		code := -1
		stop := func() int {
			once.Do(func() {
				cancel()
				select {
				case code = <-done:
				case <-time.After(30 * time.Second):
					t.Error("local 30 秒内没有退出")
				}
			})
			return code
		}
		t.Cleanup(func() { stop() })
		return "http://" + addr.String(), stop, out, logs
	case code := <-done:
		cancel()
		t.Fatalf("local 没起来（退出码 %d）：%s\n%s", code, out.String(), logs.String())
	case <-time.After(30 * time.Second):
		cancel()
		t.Fatal("local 30 秒内没有开始监听")
	}
	return "", nil, nil, nil
}

var tempPasswordRe = regexp.MustCompile(`临时密码[^\n]*\n\n\s+(\S+)\n`)

func countUsers(t *testing.T, dbPath string) int {
	t.Helper()
	conn, err := db.OpenExisting(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	var n int
	if err := conn.QueryRow(`SELECT COUNT(*) FROM users`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// 第一次运行：建目录、生成密钥（Unix 上 0600）、建库、建管理员 admin 并只显示一次临时密码；能用它登录，会话 Cookie 不带 Secure。
// 第二次运行：密钥原样沿用，不再建管理员、不再显示密码。环境变量里的数据目录、密钥、Cookie、对外地址都不起作用。
func TestLocalFirstAndSecondRun(t *testing.T) {
	clearArrisEnv(t)
	other := t.TempDir()
	t.Setenv("ARRIS_DATA_DIR", other)
	t.Setenv("ARRIS_SECRET_KEY", testSecretKey)
	t.Setenv("ARRIS_COOKIE_SECURE", "1")
	t.Setenv("ARRIS_PUBLIC_ORIGIN", "https://arris.example.com")
	dir := filepath.Join(t.TempDir(), "data")

	base, stop, out, _ := startLocal(t, "--dir", dir, "--listen", "127.0.0.1:0")
	first := out.String()
	for _, want := range []string{"已生成服务器密钥", "已建库", "已创建管理员 admin", "访问地址    " + base + "/",
		"数据目录    " + dir, "服务器密钥  " + filepath.Join(dir, "secret.key"), "密钥和库要一起备份"} {
		if !strings.Contains(first, want) {
			t.Fatalf("第一次运行的输出里没有 %q：\n%s", want, first)
		}
	}
	if strings.Contains(first, "局域网明文") {
		t.Fatalf("没加 --lan 也提示了局域网：\n%s", first)
	}
	m := tempPasswordRe.FindStringSubmatch(first)
	if m == nil {
		t.Fatalf("没有显示临时密码：\n%s", first)
	}
	key, err := os.ReadFile(filepath.Join(dir, "secret.key"))
	if err != nil || len(key) < 16 {
		t.Fatalf("密钥文件：%q %v", key, err)
	}
	if runtime.GOOS != "windows" {
		for path, want := range map[string]os.FileMode{dir: 0o700, filepath.Join(dir, "secret.key"): 0o600} {
			if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != want {
				t.Errorf("%s 的权限：%v %v（应为 %v）", path, fi.Mode().Perm(), err, want)
			}
		}
	}
	// Windows 上权限位不起作用：看访问控制（只给当前用户和 SYSTEM、不继承）。
	for _, path := range []string{dir, filepath.Join(dir, "secret.key")} {
		if loose, err := fileacl.Loose(path); err != nil || loose {
			t.Errorf("%s 的访问权限放得太开：%v %v", path, loose, err)
		}
	}
	if entries, _ := os.ReadDir(other); len(entries) != 0 {
		t.Fatalf("ARRIS_DATA_DIR 指的目录被用了：%v", entries)
	}

	res, _ := httpDo(t, http.MethodGet, base+"/api/health", "", nil)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("健康检查：%d", res.StatusCode)
	}
	// 环境变量里的对外地址不起作用：Origin 和 Host 对得上就放行，用临时密码登得上，Cookie 没有 Secure、没有 __Host- 前缀。
	res, body := httpDo(t, http.MethodPost, base+"/api/auth/login", `{"username":"admin","password":"`+m[1]+`"}`,
		map[string]string{"Content-Type": "application/json", "Origin": base})
	if res.StatusCode != http.StatusOK {
		t.Fatalf("用临时密码登录：%d %s", res.StatusCode, body)
	}
	cookie := strings.Join(res.Header.Values("Set-Cookie"), "\n")
	if !strings.Contains(cookie, "arris_session=") || strings.Contains(cookie, "__Host-") || strings.Contains(cookie, "Secure") {
		t.Fatalf("会话 Cookie：%s", cookie)
	}
	if code := stop(); code != 0 {
		t.Fatalf("第一次运行的退出码 %d", code)
	}

	_, stop, out, _ = startLocal(t, "--dir", dir, "--listen", "127.0.0.1:0")
	second := out.String()
	if code := stop(); code != 0 {
		t.Fatalf("第二次运行的退出码 %d", code)
	}
	for _, bad := range []string{"已生成服务器密钥", "已建库", "已创建管理员", "临时密码"} {
		if strings.Contains(second, bad) {
			t.Fatalf("第二次运行又出现了 %q：\n%s", bad, second)
		}
	}
	if again, err := os.ReadFile(filepath.Join(dir, "secret.key")); err != nil || string(again) != string(key) {
		t.Fatalf("密钥变了：%v", err)
	}
	if n := countUsers(t, filepath.Join(dir, "arris.db")); n != 1 {
		t.Fatalf("账号数 %d", n)
	}
}

// --lan：醒目地提示明文；写请求的来源照样核对：和 Host（这里用 IP 访问）对得上的放行，别的来源、别的 IP 一律 403。
func TestLocalLANKeepsOriginCheck(t *testing.T) {
	clearArrisEnv(t)
	dir := t.TempDir()
	// 测试里不占用 0.0.0.0 和固定端口：--lan 加一个本机的 :0。
	base, stop, out, _ := startLocal(t, "--dir", dir, "--lan", "--listen", "127.0.0.1:0")
	if !strings.Contains(out.String(), "【注意】局域网明文 HTTP，只在信得过的网络里用") {
		t.Fatalf("没有提示局域网明文：\n%s", out.String())
	}
	login := `{"username":"admin","password":"wrong-password-123"}`
	for origin, want := range map[string]int{
		base:                       http.StatusUnauthorized,
		"http://evil.example":      http.StatusForbidden,
		"http://192.168.1.10:8000": http.StatusForbidden,
		strings.Replace(base, "http://", "https://", 1): http.StatusUnauthorized,
	} {
		res, body := httpDo(t, http.MethodPost, base+"/api/auth/login", login,
			map[string]string{"Content-Type": "application/json", "Origin": origin})
		if res.StatusCode != want {
			t.Errorf("Origin %s：%d（应为 %d）%s", origin, res.StatusCode, want, body)
		}
	}
	if code := stop(); code != 0 {
		t.Fatalf("退出码 %d", code)
	}
}

// 不加 --lan 时只能听本机地址；写错的地址拒绝。都在动任何文件之前。
func TestLocalListen(t *testing.T) {
	for _, c := range []struct {
		listen string
		lan    bool
		want   string // 空：应当拒绝
	}{
		{"", false, "127.0.0.1:8000"},
		{"", true, "0.0.0.0:8000"},
		{"127.0.0.1:9000", false, "127.0.0.1:9000"},
		{"localhost:9000", false, "localhost:9000"},
		{"[::1]:9000", false, "[::1]:9000"},
		{"0.0.0.0:9000", false, ""},
		{":9000", false, ""},
		{"192.168.1.5:9000", false, ""},
		{"192.168.1.5:9000", true, "192.168.1.5:9000"},
		{":9000", true, ":9000"},
		{"127.0.0.1", false, ""},
		{"127.0.0.1:http", false, ""},
		{"127.0.0.1:70000", false, ""},
	} {
		got, err := localListen(c.listen, c.lan)
		if c.want == "" {
			if err == nil {
				t.Errorf("localListen(%q, %v) = %q，应当拒绝", c.listen, c.lan, got)
			}
			continue
		}
		if err != nil || got != c.want {
			t.Errorf("localListen(%q, %v) = %q, %v（应为 %q）", c.listen, c.lan, got, err, c.want)
		}
	}

	clearArrisEnv(t)
	dir := filepath.Join(t.TempDir(), "data")
	r := (&cliEnv{t: t, dir: dir}).run("", "local", "--dir", dir, "--listen", "0.0.0.0:0")
	if r.code != exitError || !strings.Contains(r.stderr, "加 --lan") {
		t.Fatalf("没加 --lan 听 0.0.0.0：%+v", r)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("拒绝之前建了数据目录：%v", err)
	}
}

// 配置覆盖：数据目录、监听、密钥、Cookie、对外地址按 local 的；别的照环境变量。
func TestLocalConfig(t *testing.T) {
	clearArrisEnv(t)
	t.Setenv("ARRIS_DATA_DIR", t.TempDir())
	t.Setenv("ARRIS_LISTEN", "127.0.0.1:18000")
	t.Setenv("ARRIS_SECRET_KEY", testSecretKey)
	t.Setenv("ARRIS_COOKIE_SECURE", "1")
	t.Setenv("ARRIS_PUBLIC_ORIGIN", "https://arris.example.com")
	t.Setenv("ARRIS_SESSION_IDLE_MINUTES", "30")
	t.Setenv("ARRIS_TRUSTED_PROXIES", "127.0.0.1/32,10.0.0.0/8")
	base, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := localConfig(base, "rel-data", "127.0.0.1:9000")
	if err != nil {
		t.Fatal(err)
	}
	abs, _ := filepath.Abs("rel-data")
	if cfg.DataDir != abs || cfg.Listen != "127.0.0.1:9000" || cfg.SecretKey != "" || cfg.CookieSecure || cfg.PublicOrigin != "" ||
		len(cfg.TrustedProxies) != 0 || cfg.IsTrustedProxy(netip.MustParseAddr("127.0.0.1")) {
		t.Fatalf("覆盖的几项：%+v", cfg)
	}
	if cfg.SessionIdle != 30*time.Minute || cfg.SessionCookieName() != "arris_session" {
		t.Fatalf("别的配置：%v %s", cfg.SessionIdle, cfg.SessionCookieName())
	}
	if base.CookieSecure != true || base.PublicOrigin != "https://arris.example.com" || len(base.TrustedProxies) != 2 {
		t.Fatal("改到了原来的配置")
	}

	d, err := defaultLocalDir()
	if err != nil || filepath.Base(d) != "arris-data" {
		t.Fatalf("默认数据目录：%q %v", d, err)
	}
	exe, _ := os.Executable()
	if real, err := filepath.EvalSymlinks(exe); err == nil {
		exe = real
	}
	if filepath.Dir(d) != filepath.Dir(exe) {
		t.Fatalf("默认数据目录 %s 不在程序旁边（%s）", d, exe)
	}
}

// 听在所有地址上时，访问地址列出本机的 127.0.0.1 和局域网地址；听在某一个地址上时只列它。
func TestLocalURLs(t *testing.T) {
	if got := localURLs("127.0.0.1", "8000"); len(got) != 1 || got[0] != "http://127.0.0.1:8000/" {
		t.Fatalf("%v", got)
	}
	if got := localURLs("::1", "8000"); len(got) != 1 || got[0] != "http://[::1]:8000/" {
		t.Fatalf("%v", got)
	}
	for _, host := range []string{"0.0.0.0", "", "::"} {
		got := localURLs(host, "8000")
		if len(got) == 0 || got[0] != "http://127.0.0.1:8000/" {
			t.Fatalf("%q：%v", host, got)
		}
		for _, u := range got[1:] {
			if strings.Contains(u, "127.") || strings.Contains(u, "169.254.") {
				t.Fatalf("%q：多出了 %s", host, u)
			}
		}
	}
}

// hostDo 同 httpDo，Host 照给的写（http.Client 只认 req.Host，不认头里的 Host）。
func hostDo(t *testing.T, method, url, host, body string, header map[string]string) (*http.Response, string) {
	t.Helper()
	req, err := http.NewRequest(method, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Host = host
	for k, v := range header {
		req.Header.Set(k, v)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	return res, string(raw)
}

// M1：同一个数据目录同时只能有一个 arris local。拿不到锁时什么都不碰：空目录里不建库、不生成密钥；旧结构的库不升级。
// 锁是操作系统的：拿着的那个退出（这里是关掉文件、停掉第一个实例）以后，下一个就拿得到。
// 同一个进程里另开一个文件再拿锁，和另一个进程拿锁一样会失败（flock、LockFileEx 都按打开的文件算）。
// runLocalBriefly 跑一次 local。它要是真的开始监听了（本该拿不到锁却起来了），马上取消、以退出码 0 返回，测试照常判失败，不会卡住。
func runLocalBriefly(t *testing.T, args ...string) result {
	t.Helper()
	var out, errOut bytes.Buffer
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	a := &app{stdin: strings.NewReader(""), stdout: &out, stderr: &errOut, iamOptions: []iam.Option{cheapArgon2()},
		onListen: func(net.Addr) { cancel() }}
	code := a.run(ctx, append([]string{"local"}, args...))
	return result{code: code, stdout: out.String(), stderr: errOut.String()}
}

func TestLocalOneInstancePerDataDir(t *testing.T) {
	clearArrisEnv(t)
	ctx := context.Background()
	busy := "这个数据目录已经有一个 arris local 在用"

	dir := filepath.Join(t.TempDir(), "data")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	held, err := lockDataDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if again, err := lockDataDir(dir); !errors.Is(err, errDataDirBusy) {
		if again != nil {
			again.Close()
		}
		t.Fatalf("锁着的时候又拿到了：%v", err)
	}
	r := runLocalBriefly(t, "--dir", dir, "--listen", "127.0.0.1:0")
	if r.code != exitError || !strings.Contains(r.stderr, busy) {
		t.Fatalf("第二个实例：%+v", r)
	}
	for _, name := range []string{"arris.db", "secret.key"} {
		if _, err := os.Stat(filepath.Join(dir, name)); !os.IsNotExist(err) {
			t.Fatalf("拿不到锁也建了 %s：%v", name, err)
		}
	}
	held.Close()

	// 旧结构的库：拿不到锁时不升级。
	old := filepath.Join(t.TempDir(), "old")
	if err := os.MkdirAll(old, 0o700); err != nil {
		t.Fatal(err)
	}
	conn, err := db.Open(filepath.Join(old, "arris.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := db.MigrateTo(ctx, conn, 1); err != nil {
		t.Fatal(err)
	}
	conn.Close()
	if held, err = lockDataDir(old); err != nil {
		t.Fatal(err)
	}
	r = runLocalBriefly(t, "--dir", old, "--listen", "127.0.0.1:0")
	held.Close()
	if r.code != exitError || !strings.Contains(r.stderr, busy) {
		t.Fatalf("旧结构的库上开第二个：%+v", r)
	}
	conn, err = db.OpenExisting(filepath.Join(old, "arris.db"))
	if err != nil {
		t.Fatal(err)
	}
	v, err := db.Version(ctx, conn)
	conn.Close()
	if err != nil || v != 1 {
		t.Fatalf("库结构被动了：版本 %d %v", v, err)
	}

	// 两个真的实例：第一个开着时第二个起不来；第一个停了以后第二个起得来。
	_, stop, _, _ := startLocal(t, "--dir", dir, "--listen", "127.0.0.1:0")
	if r := runLocalBriefly(t, "--dir", dir, "--listen", "127.0.0.1:0"); r.code != exitError ||
		!strings.Contains(r.stderr, busy) {
		t.Fatalf("第一个开着时开第二个：%+v", r)
	}
	if code := stop(); code != 0 {
		t.Fatalf("第一个的退出码 %d", code)
	}
	_, stop, _, _ = startLocal(t, "--dir", dir, "--listen", "127.0.0.1:0")
	if code := stop(); code != 0 {
		t.Fatalf("第一个停了以后再开的退出码 %d", code)
	}
}

// L6：arris local user … 照本机运行的数据目录（--dir 写在哪都行，环境变量不起作用）跑 user 的子命令。
// arris local 开着时不动库，叫人先停掉；库还不存在时不新建。重置密码之后能用新的临时密码登录。
func TestLocalUser(t *testing.T) {
	clearArrisEnv(t)
	other := t.TempDir()
	t.Setenv("ARRIS_DATA_DIR", other)
	dir := filepath.Join(t.TempDir(), "data")
	env := &cliEnv{t: t, dir: dir}

	if r := env.run("", "local", "user", "list", "--dir", dir); r.code != exitError || !strings.Contains(r.stderr, "还没有库") {
		t.Fatalf("还没运行过 arris local：%+v", r)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("还没有库时建了数据目录：%v", err)
	}

	base, stop, out, _ := startLocal(t, "--dir", dir, "--listen", "127.0.0.1:0")
	first := tempPasswordRe.FindStringSubmatch(out.String())
	if first == nil {
		t.Fatalf("没有显示临时密码：\n%s", out.String())
	}
	if r := env.run("", "local", "user", "--dir", dir, "list"); r.code != exitError || !strings.Contains(r.stderr, "先停掉正在运行的 arris local") {
		t.Fatalf("arris local 开着时：%+v", r)
	}
	if code := stop(); code != 0 {
		t.Fatalf("退出码 %d", code)
	}

	if r := env.run("", "local", "user", "list", "--dir", dir).wantOK(t); !strings.Contains(r.stdout, "admin") {
		t.Fatalf("列出账号：%+v", r)
	}
	r := env.run("", "local", "user", "reset-password", "admin", "--dir="+dir).wantOK(t)
	again := tempPasswordRe.FindStringSubmatch(r.stdout)
	if again == nil || again[1] == first[1] {
		t.Fatalf("重置密码：%+v", r)
	}
	env.run("", "local", "user", "unlock", "admin", "--dir", dir).wantOK(t)
	env.run("", "local", "user", "reset-totp", "admin", "--dir", dir).wantOK(t)
	if entries, _ := os.ReadDir(other); len(entries) != 0 {
		t.Fatalf("ARRIS_DATA_DIR 指的目录被用了：%v", entries)
	}
	if r := env.run("", "local", "user", "list", "--dir"); r.code != exitUsage {
		t.Fatalf("--dir 后面没有目录：%+v", r)
	}

	base, stop, _, _ = startLocal(t, "--dir", dir, "--listen", "127.0.0.1:0")
	login := func(password string) int {
		res, _ := httpDo(t, http.MethodPost, base+"/api/auth/login", `{"username":"admin","password":"`+password+`"}`,
			map[string]string{"Content-Type": "application/json", "Origin": base})
		return res.StatusCode
	}
	if code := login(first[1]); code != http.StatusUnauthorized {
		t.Fatalf("旧的临时密码：%d", code)
	}
	if code := login(again[1]); code != http.StatusOK {
		t.Fatalf("新的临时密码：%d", code)
	}
	if code := stop(); code != 0 {
		t.Fatalf("退出码 %d", code)
	}
}

func TestTakeDirFlag(t *testing.T) {
	for _, c := range []struct {
		args []string
		dir  string
		rest []string
	}{
		{[]string{"list"}, "", []string{"list"}},
		{[]string{"list", "--dir", "d"}, "d", []string{"list"}},
		{[]string{"--dir", "d", "reset-password", "admin"}, "d", []string{"reset-password", "admin"}},
		{[]string{"reset-password", "--dir=d", "admin"}, "d", []string{"reset-password", "admin"}},
		{[]string{"unlock", "-dir", "d", "admin"}, "d", []string{"unlock", "admin"}},
		{[]string{"create", "dir", "--role", "admin"}, "", []string{"create", "dir", "--role", "admin"}},
		{[]string{"list", "--", "--dir", "d"}, "", []string{"list", "--", "--dir", "d"}},
	} {
		dir, rest, err := takeDirFlag(c.args)
		if err != nil || dir != c.dir || strings.Join(rest, " ") != strings.Join(c.rest, " ") {
			t.Errorf("takeDirFlag(%q) = %q %q %v", c.args, dir, rest, err)
		}
	}
	for _, bad := range [][]string{{"list", "--dir"}, {"list", "--dir="}} {
		if _, _, err := takeDirFlag(bad); err == nil {
			t.Errorf("takeDirFlag(%q) 应当报错", bad)
		}
	}
}

// L1：本机运行不信任代理（环境变量改不回来），伪造的 X-Forwarded-For 不进审计；只认本机的 Host，DNS 重绑定式的
// （Host 是别人的域名，Origin 同源）回 421，静态页面也一样；用 IP、localhost、本机的主机名都能用。
func TestLocalHostGuardAndNoProxy(t *testing.T) {
	clearArrisEnv(t)
	t.Setenv("ARRIS_TRUSTED_PROXIES", "127.0.0.1/32,::1/128")
	dir := t.TempDir()
	base, stop, _, _ := startLocal(t, "--dir", dir, "--listen", "127.0.0.1:0")
	_, port, _ := net.SplitHostPort(strings.TrimPrefix(base, "http://"))
	login := `{"username":"admin","password":"wrong-password-123"}`

	evil := "rebind.attacker.example:" + port
	res, body := hostDo(t, http.MethodPost, base+"/api/auth/login", evil, login, map[string]string{
		"Content-Type": "application/json", "Origin": "http://" + evil, "X-Forwarded-For": "203.0.113.77"})
	if res.StatusCode != http.StatusMisdirectedRequest || !strings.Contains(body, `"bad_host"`) {
		t.Fatalf("重绑定的 Host：%d %s", res.StatusCode, body)
	}
	// 空的 Host 在 TestLocalHostAllowed 里（http.Client 给空的 req.Host 填 URL 里的主机，这里发不出去）。
	for _, h := range []string{evil, "localhost.attacker.example:" + port, "127.0.0.1.nip.io:" + port} {
		if res, _ := hostDo(t, http.MethodGet, base+"/", h, "", nil); res.StatusCode != http.StatusMisdirectedRequest {
			t.Errorf("Host %q 的页面：%d", h, res.StatusCode)
		}
	}
	hosts := []string{"127.0.0.1:" + port, "localhost:" + port, "LocalHost:" + port, "[::1]:" + port, "192.168.1.10:" + port, "127.0.0.1"}
	if name, err := os.Hostname(); err == nil && name != "" {
		hosts = append(hosts, strings.ToUpper(name)+":"+port, strings.ToLower(name)+".local:"+port)
	}
	for _, h := range hosts {
		if res, body := hostDo(t, http.MethodGet, base+"/api/health", h, "", nil); res.StatusCode != http.StatusOK {
			t.Errorf("Host %q：%d %s", h, res.StatusCode, body)
		}
	}

	res, body = httpDo(t, http.MethodPost, base+"/api/auth/login", login, map[string]string{
		"Content-Type": "application/json", "Origin": base, "X-Forwarded-For": "203.0.113.77"})
	if res.StatusCode != http.StatusUnauthorized {
		t.Fatalf("带伪造 X-Forwarded-For 的登录：%d %s", res.StatusCode, body)
	}
	if code := stop(); code != 0 {
		t.Fatalf("退出码 %d", code)
	}
	conn, err := db.OpenExisting(filepath.Join(dir, "arris.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	rows, err := conn.Query(`SELECT COALESCE(ip, '') FROM audit_log WHERE action = 'auth.login_failed'`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var ips []string
	for rows.Next() {
		var ip string
		if err := rows.Scan(&ip); err != nil {
			t.Fatal(err)
		}
		ips = append(ips, ip)
	}
	if len(ips) != 1 || ips[0] != "127.0.0.1" {
		t.Fatalf("登录失败的审计记的 IP：%v（应该只有一条 127.0.0.1）", ips)
	}
}

func TestLocalHostAllowed(t *testing.T) {
	names := map[string]bool{"desk-01": true, "desk-01.local": true}
	for host, want := range map[string]bool{
		"127.0.0.1": true, "127.0.0.1:8000": true, "[::1]:8000": true, "[::1]": true, "::1": true,
		"192.168.1.10:8000": true, "[fe80::1]:8000": true, "localhost": true, "LOCALHOST:8000": true,
		"desk-01:8000": true, "DESK-01": true, "desk-01.local:8000": true,
		"": false, "evil.example": false, "evil.example:8000": false, "localhost.evil.example": false,
		"desk-01.evil.example": false, "127.0.0.1.nip.io": false, "[evil.example]:8000": false,
	} {
		if got := localHostAllowed(host, names); got != want {
			t.Errorf("localHostAllowed(%q) = %v，应为 %v", host, got, want)
		}
	}
}

// L7：已有的密钥文件放得太开（Windows 上继承了所在目录的访问控制，Unix 上 0644）的，启动时收紧到只有当前用户
// （Windows 上还有 SYSTEM）；本来就紧的不提。
func TestLocalCheckKeyTightens(t *testing.T) {
	path := filepath.Join(t.TempDir(), "secret.key")
	if err := os.WriteFile(path, []byte("k"), 0o644); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" {
		if err := os.Chmod(path, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if loose, err := fileacl.Loose(path); err != nil || !loose {
		t.Fatalf("测试的前提：文件应当是放宽的（%v %v）", loose, err)
	}
	var out, errOut bytes.Buffer
	a := &app{stdout: &out, stderr: &errOut}
	a.localCheckKey(path)
	if !strings.Contains(out.String(), "已把服务器密钥文件的访问权限收紧到只有") || errOut.Len() != 0 {
		t.Fatalf("输出：%q；注意：%q", out.String(), errOut.String())
	}
	if loose, err := fileacl.Loose(path); err != nil || loose {
		t.Fatalf("收紧之后 Loose = %v %v", loose, err)
	}
	if b, err := os.ReadFile(path); err != nil || string(b) != "k" {
		t.Fatalf("收紧之后读不了：%q %v", b, err)
	}
	out.Reset()
	a.localCheckKey(path)
	a.localCheckKey(filepath.Join(t.TempDir(), "missing.key"))
	if out.Len() != 0 || errOut.Len() != 0 {
		t.Fatalf("本来就紧的、不存在的不该提：%q %q", out.String(), errOut.String())
	}
}
