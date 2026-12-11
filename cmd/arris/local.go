package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"arris/internal/config"
	"arris/internal/fileacl"
	"arris/internal/iam"
	"arris/internal/secret"
)

const (
	localDirName    = "arris-data"
	localListenOnly = "127.0.0.1:8000"
	localListenLAN  = "0.0.0.0:8000"
	localAdmin      = "admin"
)

// local 是 local 命令：在自己的电脑上（Windows、macOS、Linux）直接运行平台，先试用，或者只在局域网里用。不用安装脚本、Caddy、HTTPS。
//
//   - 数据目录默认是可执行文件旁边的 arris-data（--dir 改）：库、服务器密钥（secret.key）、上传的暂存都在里面。
//   - 第一次运行：建数据目录，生成服务器密钥（Unix 上 0600），建库；还没有任何账号时建管理员 admin，临时密码只显示这一次
//     （首次登录照常改密码、设置双因素身份认证）。之后再运行：密钥、账号都沿用。
//   - 然后照 serve 启动，只有这几项配置不同：数据目录和密钥文件按上面；默认只听 127.0.0.1:8000，--lan 时听 0.0.0.0:8000；
//     会话 Cookie 不要求 HTTPS；没有对外地址（写请求的 Origin 要和 Host 对得上；通知里不带链接）。其余的照 ARRIS_* 环境变量；
//     ARRIS_DATA_DIR、ARRIS_LISTEN、ARRIS_SECRET_KEY、ARRIS_COOKIE_SECURE、ARRIS_PUBLIC_ORIGIN、ARRIS_TRUSTED_PROXIES 在这里不起作用。
//   - 同一个数据目录同时只能有一个 arris local：拿着数据目录里 local.lock 的独占锁，拿不到就退出，什么都不改（见 locallock.go）。
//   - 不信任任何代理（前面没有反向代理，X-Forwarded-For 一律不认）；只认 Host 是本机的请求（见 localhost.go）。
//   - Windows 上第一次建数据目录时，目录只给当前用户和 SYSTEM 访问；secret.key 也一样，已有的放得太开时收紧（见 fileacl）。
//
// arris local user …：对本机运行的数据目录跑 arris user 的子命令（丢了密码、换了手机时用），见 localUser。
//
// serve 和生产环境的默认值都不变。
func (a *app) local(ctx context.Context, args []string) error {
	if len(args) > 0 && args[0] == "user" {
		return a.localUser(ctx, args[1:])
	}
	fs := a.newFlagSet("local")
	dir := fs.String("dir", "", "数据目录")
	listen := fs.String("listen", "", "监听的地址:端口")
	lan := fs.Bool("lan", false, "在局域网里开放")
	positional, err := parseArgs(fs, args)
	if err != nil {
		return err
	}
	if len(positional) != 0 {
		return errUsage
	}
	addr, err := localListen(*listen, *lan)
	if err != nil {
		return err
	}
	if *dir == "" {
		if *dir, err = defaultLocalDir(); err != nil {
			return err
		}
	}
	base, err := config.Load()
	if err != nil {
		return err
	}
	cfg, err := localConfig(base, *dir, addr)
	if err != nil {
		return err
	}
	if err := a.localDataDir(cfg.DataDir); err != nil {
		return err
	}
	// 锁在建库、升级库结构之前拿：同一个数据目录开第二个时，它什么都不碰就退出。
	lock, err := lockDataDir(cfg.DataDir)
	if errors.Is(err, errDataDirBusy) {
		return fmt.Errorf("这个数据目录已经有一个 arris local 在用（%s）：同一个数据目录同时只能开一个，先停掉那一个", cfg.DataDir)
	}
	if err != nil {
		return fmt.Errorf("拿数据目录的锁（%s）：%w", filepath.Join(cfg.DataDir, localLockName), err)
	}
	defer lock.Close()
	if err := a.localPrepare(ctx, cfg); err != nil {
		return err
	}
	names := localHostNames()
	return a.serveConfig(ctx, cfg, func(ln net.Addr) { a.localBanner(cfg, ln, *lan) },
		func(h http.Handler) http.Handler { return localHostGuard(names, h) })
}

// localDataDir 建数据目录。是这次新建的就把它的访问权限收紧到只有当前用户（Windows 上还有 SYSTEM，里面以后的文件跟着继承）；
// 已有的目录照原样，不动它的权限。收紧不了（例如 FAT32、exFAT 的盘）只提醒。
func (a *app) localDataDir(dir string) error {
	_, err := os.Stat(dir)
	created := errors.Is(err, fs.ErrNotExist)
	if err != nil && !created {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("建数据目录 %s：%w", dir, err)
	}
	if created {
		if err := fileacl.Restrict(dir, true); err != nil {
			fmt.Fprintf(a.stderr, "注意：数据目录 %s 的访问权限没能收紧到只有%s（%v）\n", dir, fileacl.RestrictedTo, err)
		}
	}
	return nil
}

// localListen 算出监听地址。不加 --lan 时只能是本机地址：要让局域网里的电脑连上来必须显式加 --lan（并看到明文的提醒）。
func localListen(listen string, lan bool) (string, error) {
	if listen == "" {
		if lan {
			return localListenLAN, nil
		}
		return localListenOnly, nil
	}
	host, port, err := net.SplitHostPort(listen)
	if n, perr := strconv.Atoi(port); err != nil || perr != nil || n < 0 || n > 65535 {
		return "", fmt.Errorf("--listen 要写成 地址:端口（如 127.0.0.1:8000），实际是 %q", listen)
	}
	if !lan && !loopbackHost(host) {
		return "", fmt.Errorf("--listen %s 不是本机地址：要让局域网里的电脑连上来，加 --lan（局域网明文 HTTP，只在信得过的网络里用）", listen)
	}
	return listen, nil
}

func loopbackHost(host string) bool {
	if host == "localhost" {
		return true
	}
	ip, err := netip.ParseAddr(host)
	return err == nil && ip.IsLoopback()
}

// defaultLocalDir 是可执行文件（解开链接）旁边的 arris-data。
func defaultLocalDir() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("找不到程序自己的位置（%w）：用 --dir 指定数据目录", err)
	}
	if real, err := filepath.EvalSymlinks(exe); err == nil {
		exe = real
	}
	return filepath.Join(filepath.Dir(exe), localDirName), nil
}

// localConfig 在环境变量给的配置上换掉本机运行不同的几项。
func localConfig(base config.Config, dir, listen string) (config.Config, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return base, err
	}
	cfg := base
	cfg.DataDir = abs
	cfg.Listen = listen
	// 密钥只认数据目录里的 secret.key：和库放在一起，一起备份。
	cfg.SecretKey = ""
	// 明文 HTTP：Cookie 带了 Secure，浏览器就不存、不发，登不上。
	cfg.CookieSecure = false
	// 没有对外地址：写请求的来源和 Host 对得上就放行（用 IP 访问也一样）；通知里不带链接。
	cfg.PublicOrigin = ""
	// 前面没有反向代理：X-Forwarded-For 一律不认，来访 IP 就是连接的来源（不然本机上的页面能伪造来访 IP，绕开按 IP 的登录限速）。
	cfg.TrustedProxies = nil
	return cfg, nil
}

// localPrepare 是第一次运行要做的（之后再运行时都是沿用）：数据目录、服务器密钥、库、第一个管理员。
func (a *app) localPrepare(ctx context.Context, cfg config.Config) error {
	if err := os.MkdirAll(cfg.DataDir, 0o700); err != nil {
		return fmt.Errorf("建数据目录 %s：%w", cfg.DataDir, err)
	}
	dbPath := cfg.DBPath()
	_, err := os.Stat(dbPath)
	fresh := errors.Is(err, fs.ErrNotExist)
	if err != nil && !fresh {
		return err
	}
	if fresh {
		// 全新的库：没有密钥就先生成。已经有 secret.key 的（库丢了、密钥还在）沿用它。
		if _, err := os.Stat(cfg.SecretKeyFile()); errors.Is(err, fs.ErrNotExist) {
			if _, err := secret.Generate(cfg.SecretKeyFile()); err != nil {
				return fmt.Errorf("生成服务器密钥：%w", err)
			}
			fmt.Fprintf(a.stdout, "已生成服务器密钥：%s\n", cfg.SecretKeyFile())
		} else if err != nil {
			return err
		}
	}
	a.localCheckKey(cfg.SecretKeyFile())
	existed, before, after, err := createOrMigrate(ctx, dbPath)
	if err != nil {
		return err
	}
	switch {
	case !existed:
		fmt.Fprintf(a.stdout, "已建库：%s（结构版本 %d）\n", dbPath, after)
	case before != after:
		fmt.Fprintf(a.stdout, "已升级库：%s（结构版本 %d → %d）\n", dbPath, before, after)
	}
	svc, conn, err := a.openIAMWith(ctx, cfg, false)
	if err != nil {
		return err
	}
	defer conn.Close()
	users, err := svc.CLIListUsers(ctx)
	if err != nil {
		return err
	}
	if len(users) > 0 {
		return nil
	}
	created, err := svc.CLICreateUser(ctx, iam.CLINewUser{Username: localAdmin, Roles: []string{"admin"}})
	if err != nil {
		return fmt.Errorf("建管理员 %s：%w", localAdmin, err)
	}
	fmt.Fprintf(a.stdout, "已创建管理员 %s\n", created.Username)
	a.printTempPassword(created.Username, created.TempPassword)
	return nil
}

// localBanner 在开始监听之后打印访问地址和要记住的事。
func (a *app) localBanner(cfg config.Config, ln net.Addr, lan bool) {
	host, port, _ := net.SplitHostPort(ln.String())
	w := a.stdout
	fmt.Fprintf(w, "\narris %s 在运行（Ctrl+C 停止）\n", version)
	if lan {
		fmt.Fprintln(w, "\n【注意】局域网明文 HTTP，只在信得过的网络里用：同一网络里的人看得到登录密码和会话。")
	}
	fmt.Fprintln(w)
	for _, u := range localURLs(host, port) {
		fmt.Fprintf(w, "  访问地址    %s\n", u)
	}
	fmt.Fprintf(w, "  数据目录    %s\n", cfg.DataDir)
	fmt.Fprintf(w, "  服务器密钥  %s\n", cfg.SecretKeyFile())
	fmt.Fprintln(w, "\n密钥和库要一起备份：密钥丢了，加密存的数据（网易登录、通知渠道的凭据）就解不开了。")
	fmt.Fprintln(w)
}

// localURLs 是能用来打开平台的地址：听在所有地址上时列出本机和每个局域网 IPv4 地址，否则就是听的那一个。
func localURLs(host, port string) []string {
	url := func(h string) string { return "http://" + net.JoinHostPort(h, port) + "/" }
	ip, err := netip.ParseAddr(host)
	if host != "" && (err != nil || !ip.IsUnspecified()) {
		return []string{url(host)}
	}
	out := []string{url("127.0.0.1")}
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return out
	}
	for _, a := range addrs {
		p, err := netip.ParsePrefix(a.String())
		if err != nil {
			continue
		}
		if ip := p.Addr(); ip.Is4() && !ip.IsLoopback() && !ip.IsLinkLocalUnicast() {
			out = append(out, url(ip.String()))
		}
	}
	return out
}

// localCheckKey 看服务器密钥文件的访问权限（文件不在时什么都不做）：比只给当前用户宽的（Windows 上继承了所在目录的、
// 给了别的账号或组的），收紧到只有当前用户（Windows 上还有 SYSTEM）；收紧不了就提醒一句。
func (a *app) localCheckKey(path string) {
	if _, err := os.Stat(path); err != nil {
		return
	}
	loose, err := fileacl.Loose(path)
	if err != nil {
		fmt.Fprintf(a.stderr, "注意：查不了服务器密钥文件 %s 的访问权限（%v）\n", path, err)
		return
	}
	if !loose {
		return
	}
	if err := fileacl.Restrict(path, false); err != nil {
		fmt.Fprintf(a.stderr, "注意：服务器密钥文件 %s 别的账号也能访问，没能收紧到只有%s（%v）：把数据目录放到自己的用户目录下\n",
			path, fileacl.RestrictedTo, err)
		return
	}
	fmt.Fprintf(a.stdout, "已把服务器密钥文件的访问权限收紧到只有%s：%s\n", fileacl.RestrictedTo, path)
}

// localUser 是 arris local user <子命令…> [--dir 数据目录]：照本机运行的数据目录和其中的 secret.key 跑 arris user 的子命令
// （create、list、reset-password、reset-totp、unlock），不用设环境变量。丢了临时密码、换了手机、输错密码被锁住时用。
// 它也拿数据目录的锁：arris local 正开着这个目录时不动它的库，叫人先停掉。库还不存在时不新建（先运行一次 arris local）。
func (a *app) localUser(ctx context.Context, args []string) error {
	dir, rest, err := takeDirFlag(args)
	if err != nil {
		fmt.Fprintln(a.stderr, err)
		return errUsage
	}
	if dir == "" {
		if dir, err = defaultLocalDir(); err != nil {
			return err
		}
	}
	base, err := config.Load()
	if err != nil {
		return err
	}
	cfg, err := localConfig(base, dir, localListenOnly)
	if err != nil {
		return err
	}
	if _, err := os.Stat(cfg.DBPath()); errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("数据目录 %s 里还没有库：先运行一次 arris local（数据目录不在默认位置的加 --dir）", cfg.DataDir)
	} else if err != nil {
		return err
	}
	lock, err := lockDataDir(cfg.DataDir)
	if errors.Is(err, errDataDirBusy) {
		return fmt.Errorf("数据目录 %s 正被 arris local 用着：先停掉正在运行的 arris local（在它的窗口里按 Ctrl+C），再运行这条命令", cfg.DataDir)
	}
	if err != nil {
		return fmt.Errorf("拿数据目录的锁（%s）：%w", filepath.Join(cfg.DataDir, localLockName), err)
	}
	defer lock.Close()
	a.cliConfig = &cfg
	defer func() { a.cliConfig = nil }()
	return a.user(ctx, rest)
}

// takeDirFlag 从参数里取出 --dir 数据目录（也认 --dir=…、-dir），可以写在任何位置；其余的原样留给 user 的子命令。
func takeDirFlag(args []string) (dir string, rest []string, err error) {
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			rest = append(rest, args[i:]...)
			break
		}
		name, value, hasValue := strings.Cut(strings.TrimLeft(arg, "-"), "=")
		if !strings.HasPrefix(arg, "-") || name != "dir" {
			rest = append(rest, arg)
			continue
		}
		if !hasValue {
			if i+1 >= len(args) {
				return "", nil, errors.New("--dir 后面要跟数据目录")
			}
			i++
			value = args[i]
		}
		if value == "" {
			return "", nil, errors.New("--dir 后面要跟数据目录")
		}
		dir = value
	}
	return dir, rest, nil
}
