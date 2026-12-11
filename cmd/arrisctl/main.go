// Command arrisctl 是平台的命令行客户端：凭个人访问令牌准备组件的上传提交（扫本地素材目录、本地检查、问资料、上传、提交审批、
// 查状态），查自己看得到的组件的流水（订单数、钻石数；令牌要带"查询流水"的范围）。只经平台，不接触网易的凭据。命令的实现在 internal/localpack（以后 arrisctl mcp 那层也调它们），这里只解析参数和打印。
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"arris/internal/client"
	"arris/internal/localpack"
)

// version 在构建时注入：go build -ldflags "-X main.version=1.2.3" ./cmd/arrisctl
var version = "dev"

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if runtime.GOOS == "windows" {
		if exe, err := os.Executable(); err == nil {
			cleanupOld(exe) // 上次 arrisctl update 换下来的 .old
		}
	}
	os.Exit(newApp().run(ctx, os.Args[1:]))
}

type app struct {
	stdin          io.Reader
	stdout, stderr io.Writer
	getenv         func(string) string
	credDir        string
	taskDir        string
	isTerminal     func() bool
	readSecret     func() (string, error)
	httpc          *http.Client  // 测试换掉（测试服务端是自签名的 https）；nil 用默认的
	mcpTransport   mcp.Transport // 测试换掉；nil 用 stdio
	// exePath、goos、goarch 是 update 换掉的是哪个文件、要哪个系统的（测试换掉）。
	exePath      func() (string, error)
	goos, goarch string
	now          func() time.Time // 查流水的"今天"（测试换掉）；nil 用 time.Now
}

func (a *app) hc() *http.Client { return a.httpc }

func newApp() *app {
	dir, _ := localpack.CredDir()
	return &app{stdin: os.Stdin, stdout: os.Stdout, stderr: os.Stderr, getenv: os.Getenv, credDir: dir, isTerminal: stdinIsTerminal,
		readSecret: readSecretLine, exePath: os.Executable, goos: runtime.GOOS, goarch: runtime.GOARCH}
}

const usage = `arrisctl：平台的命令行客户端（令牌在平台的「设置 · 工具」里建）

  arrisctl login                         从标准输入读令牌（不回显），验证后加密存在本机；ARRIS_URL 或 --url 给平台地址
  arrisctl logout                        删掉存下的令牌
  arrisctl whoami                        平台、本人、令牌（只显示前缀）、范围、到期
  arrisctl targets                       能新建的账号、能更新的作品
  arrisctl options --account 账号 --platform pe [--kind new|update]
  arrisctl scan 目录 [--account 账号 --platform pe --kind new|update --package 包.zip]
  arrisctl draft new --account 账号 --platform pe
  arrisctl draft update --account 账号 --platform pe --listing 作品编号
  arrisctl set 提交 键=值 …              price=free|diamond:档位  discount="2026-12-20~2026-12-26 85"  info=@简介.md pc_brief=@简介-电脑版.txt --dir 目录
                                         dlc_type=slave dlc_master=主包编号  prerequisite_item_ids=前置编号（arrisctl options 看能选的）
  arrisctl push 提交 目录 [--only 路径,…] [--package 包.zip]
  arrisctl push --status 任务            arrisctl push --resume 任务
  arrisctl status 提交 [--refresh]       状态、还差什么、发往网易的进度、下一步是谁的事（--refresh：更新类提交要求平台重读网易上的现状）
  arrisctl list [--state 状态]           状态：draft pending returned approved sending sent failed unknown confirm_queue cancelled
  arrisctl submit 提交 [--yes]           arrisctl withdraw 提交         arrisctl cancel 提交 [--yes]
  arrisctl flow daily [--from 日期 --to 日期 | --days N] [--component 组件编号] [--platform pe|pc] [--account 账号]
  arrisctl flow components [--from 日期 --to 日期 | --days N] [--platform pe|pc] [--account 账号]
                                         查流水：每天 / 每个组件的订单数与钻石数（不是钱）；日期是北京日期，不给是最近 7 天；
                                         令牌要带『查询流水』的范围
  arrisctl mcp --root 目录 [--root …] [--debug]   给 AI 工具用的 stdio MCP 服务（也认 ARRIS_ROOTS）
  arrisctl mcp config claude|codex|gemini|vscode [--root 目录]   打印登记命令或配置片段（不改文件）
  arrisctl skill install [--project] [--dir 目录] [--dry-run]     装技能说明 arris-upload
  arrisctl version
  arrisctl update [--check]              换成平台带的那一版（和平台不一样时；--check 只说一不一样）
  每个命令加 --json 打印结构化结果。
  审批之后的发往网易、挂到主包、提审、上架、删除、自测、改价都由有『作品操作』权限的人在平台网页上做，这个工具做不了。
`

func (a *app) run(ctx context.Context, args []string) int {
	if len(args) == 0 || args[0] == "help" || args[0] == "-h" || args[0] == "--help" {
		fmt.Fprint(a.stdout, usage)
		return 0
	}
	for _, arg := range args {
		if name, _, _ := strings.Cut(strings.TrimLeft(arg, "-"), "="); strings.HasPrefix(arg, "-") && (name == "token" || name == "password") {
			fmt.Fprintln(a.stderr, "令牌不能写在命令行参数里（会进命令历史和进程列表）：用 arrisctl login 或环境变量 ARRIS_TOKEN。")
			return 2
		}
	}
	cmd, rest := args[0], args[1:]
	if (cmd == "draft" || cmd == "skill" || cmd == "flow" || cmd == "mcp" && len(rest) > 0 && rest[0] == "config") && len(rest) > 0 {
		cmd, rest = cmd+" "+rest[0], rest[1:]
	}
	fs := flag.NewFlagSet("arrisctl "+cmd, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	asJSON := fs.Bool("json", false, "")
	account := fs.String("account", "", "")
	platform := fs.String("platform", "pe", "")
	kind := fs.String("kind", "", "")
	listing := fs.String("listing", "", "")
	pkg := fs.String("package", "", "")
	dir := fs.String("dir", "", "")
	only := fs.String("only", "", "")
	status := fs.String("status", "", "")
	resume := fs.String("resume", "", "")
	state := fs.String("state", "", "")
	yes := fs.Bool("yes", false, "")
	baseURL := fs.String("url", "", "")
	refresh := fs.Bool("refresh", false, "")
	var roots rootFlag
	fs.Var(&roots, "root", "")
	debug := fs.Bool("debug", false, "")
	project := fs.Bool("project", false, "")
	dryRun := fs.Bool("dry-run", false, "")
	check := fs.Bool("check", false, "")
	from := fs.String("from", "", "")
	to := fs.String("to", "", "")
	days := fs.Int("days", 0, "")
	component := fs.Int64("component", 0, "")
	pos, err := parseInterleaved(fs, rest)
	if err != nil {
		fmt.Fprintln(a.stderr, "参数不对："+err.Error())
		return 2
	}
	platformSet := false
	fs.Visit(func(f *flag.Flag) { platformSet = platformSet || f.Name == "platform" })
	out := func(v any, text func()) int {
		if *asJSON {
			enc := json.NewEncoder(a.stdout)
			enc.SetIndent("", "  ")
			_ = enc.Encode(v)
		} else {
			text()
		}
		return 0
	}
	switch cmd {
	case "version":
		return out(map[string]string{"version": versionText()}, func() { fmt.Fprintln(a.stdout, "arrisctl "+versionText()) })
	case "login":
		return a.login(ctx, *baseURL)
	case "mcp":
		return a.runMCP(ctx, roots, *debug)
	case "mcp config":
		if len(pos) != 1 {
			return a.usage("mcp config 后面是 claude、codex、gemini 或 vscode")
		}
		return a.mcpConfig(pos[0], roots)
	case "skill install":
		return a.skillInstall(*project, *dir, *dryRun)
	case "flow daily", "flow components":
		p := ""
		if platformSet {
			p = *platform
		}
		return a.flow(ctx, strings.TrimPrefix(cmd, "flow "), flowArgs{from: *from, to: *to, days: *days, component: *component, platform: p,
			account: *account}, out)
	case "logout":
		if err := localpack.DeleteCreds(a.credDir); err != nil {
			return a.fail(err)
		}
		fmt.Fprintln(a.stdout, "已删掉存下的令牌。")
		return 0
	}
	c, err := a.client()
	if err != nil {
		return a.fail(err)
	}
	id := func(i int) (int64, bool) {
		if len(pos) <= i {
			return 0, false
		}
		n, err := strconv.ParseInt(pos[i], 10, 64)
		return n, err == nil && n > 0
	}
	switch cmd {
	case "update":
		return a.update(ctx, c, *check, out)
	case "whoami":
		r, err := localpack.Whoami(ctx, c, versionText())
		if err != nil {
			return a.fail(err)
		}
		return out(r, func() {
			labels := make([]string, 0, len(r.Scopes))
			for _, sc := range r.Scopes {
				labels = append(labels, client.ScopeLabel(sc))
			}
			fmt.Fprintf(a.stdout, "%s  %s（%s）\n令牌 %s…（%s）  范围 %s  到期 %s\n平台 %s  客户端 %s\n", r.URL, r.DisplayName, r.Username, r.TokenPrefix,
				r.TokenName, strings.Join(labels, "、"), timeText(r.ExpiresAt), r.ServerVersion, r.ClientVersion)
		})
	case "targets":
		t, err := c.Targets(ctx)
		if err != nil {
			return a.fail(err)
		}
		return out(t, func() {
			for _, acc := range t.Accounts {
				fmt.Fprintf(a.stdout, "账号 %d  %s\n", acc.ID, acc.Label)
				for _, l := range t.Listings {
					if l.AccountID == acc.ID {
						open := ""
						if l.HasOpenSubmission {
							open = "  已有没结束的提交"
						}
						fmt.Fprintf(a.stdout, "  %s  %s  %s  %s%s\n", l.Platform, l.ItemID, l.ComponentName, l.Status, open)
					}
				}
			}
		})
	case "options":
		accID, err := a.accountID(ctx, c, *account)
		if err != nil {
			return a.fail(err)
		}
		cfg, err := c.FormConfig(ctx, accID, *platform, cmpOr(*kind, "new"))
		if err != nil {
			return a.fail(err)
		}
		return out(cfg, func() { printOptions(a.stdout, cfg) })
	case "scan":
		if len(pos) != 1 {
			return a.usage("scan 后面是素材目录")
		}
		p := localpack.ScanParams{Dir: pos[0], Platform: *platform, Kind: *kind, Package: *pkg}
		if *account != "" {
			if p.AccountID, err = a.accountID(ctx, c, *account); err != nil {
				return a.fail(err)
			}
		}
		r, err := localpack.ScanFolder(ctx, c, p)
		if err != nil {
			return a.fail(err)
		}
		return out(r, func() { printScan(a.stdout, r) })
	case "draft new", "draft update":
		k := strings.TrimPrefix(cmd, "draft ")
		sub, err := localpack.CreateDraft(ctx, c, localpack.CreateParams{Account: *account, Platform: *platform, Kind: k, Listing: *listing})
		if err != nil {
			return a.fail(err)
		}
		return out(sub, func() { printSubmission(a.stdout, sub) })
	case "set":
		sid, ok := id(0)
		if !ok || len(pos) < 2 {
			return a.usage("set 提交 键=值 …")
		}
		fields := map[string]string{}
		for _, kv := range pos[1:] {
			k, v, ok := strings.Cut(kv, "=")
			if !ok || k == "" {
				return a.usage("set 的参数写成 键=值：" + kv)
			}
			fields[k] = v
		}
		r, err := localpack.SetFieldsChecked(ctx, c, sid, localpack.SetParams{Fields: fields, Dir: *dir})
		if err != nil {
			return a.fail(err)
		}
		for _, w := range r.Warnings { // 提示写到标准错误：--json 的输出照旧只有提交
			fmt.Fprintln(a.stderr, "提示："+w)
		}
		return out(r.Submission, func() { printSubmission(a.stdout, r.Submission) })
	case "push":
		return a.push(ctx, c, pos, *status, *resume, *only, *pkg, out)
	case "status":
		sid, ok := id(0)
		if !ok {
			return a.usage("status 后面是提交编号")
		}
		if *refresh {
			if _, err := c.RefreshBase(ctx, sid); err != nil {
				return a.fail(err)
			}
		}
		r, err := localpack.Check(ctx, c, sid)
		if err != nil {
			return a.fail(err)
		}
		return out(r, func() { printCheck(a.stdout, r) })
	case "submit", "withdraw", "cancel":
		sid, ok := id(0)
		if !ok {
			return a.usage(cmd + " 后面是提交编号")
		}
		if cmd != "withdraw" && !*yes && !a.isTerminal() {
			fmt.Fprintln(a.stderr, "不是终端：要"+map[string]string{"submit": "提交审批", "cancel": "撤销"}[cmd]+"请加 --yes。")
			return 2
		}
		// 先读这一版给人看，按这一版做（评审 L1）：之后内容变了平台回 revision_conflict，不自动重试。
		cur, err := c.Get(ctx, sid)
		if err != nil {
			return a.fail(err)
		}
		if cmd != "withdraw" && !*yes {
			fmt.Fprintf(a.stdout, "提交 %d  作品名「%s」  账号「%s」  文件 %d 个  还差 %d 项  revision %d\n", cur.ID, cur.Title, cur.AccountLabel,
				len(cur.Files), len(cur.Blockers), cur.Revision)
			if !a.confirm(fmt.Sprintf("确定%s？（y/N）", map[string]string{"submit": "提交审批", "cancel": "撤销（文件当场清掉）"}[cmd])) {
				fmt.Fprintln(a.stdout, "没做。")
				return 1
			}
		}
		sub, err := localpack.Act(ctx, c, sid, cmd, cur.Revision)
		if client.IsCode(err, "revision_conflict") {
			return a.fail(fmt.Errorf("提交在你确认之后变过，没有执行：请用 arrisctl status %d 看一眼再做", sid))
		}
		if err != nil {
			return a.fail(err)
		}
		return out(sub, func() { printSubmission(a.stdout, sub) })
	case "list":
		page, err := c.List(ctx, *state, 0)
		if err != nil {
			return a.fail(err)
		}
		return out(page, func() {
			states, wide := make([]string, len(page.Items)), 0
			for i := range page.Items {
				states[i] = localpack.StateText(&page.Items[i])
				wide = max(wide, displayWidth(states[i]))
			}
			for i, s := range page.Items {
				fmt.Fprintf(a.stdout, "%-6d %s %-6s %s  %s\n", s.ID, padRight(states[i], wide), s.Kind, s.Title, timeText(s.UpdatedAt))
			}
		})
	}
	return a.usage("不认识的命令 " + cmd)
}

// parseInterleaved 认参数和位置参数混着写（flag 包遇到第一个位置参数就停）。
func parseInterleaved(fs *flag.FlagSet, args []string) ([]string, error) {
	var pos []string
	for {
		if err := fs.Parse(args); err != nil {
			return nil, err
		}
		args = fs.Args()
		if len(args) == 0 {
			return pos, nil
		}
		pos = append(pos, args[0])
		args = args[1:]
	}
}

func (a *app) usage(msg string) int {
	fmt.Fprintln(a.stderr, msg+"。arrisctl help 看用法。")
	return 2
}

// fail 打印错误：只有错误本身（平台的代号和说明），不带请求头、令牌。
func (a *app) fail(err error) int {
	fmt.Fprintln(a.stderr, "失败："+err.Error())
	var ae *client.APIError
	if errors.As(err, &ae) && (ae.Status == 401 || ae.Code == "token_not_allowed") {
		fmt.Fprintln(a.stderr, "令牌过期、被吊销或范围不够：去平台的「设置 · 工具」看看，再 arrisctl login。")
	}
	return 1
}

func (a *app) client() (*client.Client, error) {
	cr, err := localpack.LoadCreds(a.getenv, a.credDir)
	if err != nil {
		return nil, err
	}
	if cr.Warning != "" {
		fmt.Fprintln(a.stderr, "提示："+cr.Warning)
	}
	c, err := client.New(cr.URL, cr.Token, a.hc())
	if err != nil {
		return nil, err
	}
	c.UserAgent = "arrisctl/" + version
	return c, nil
}

func (a *app) accountID(ctx context.Context, c *client.Client, name string) (int64, error) {
	t, err := c.Targets(ctx)
	if err != nil {
		return 0, err
	}
	for _, acc := range t.Accounts {
		if acc.Label == name || strconv.FormatInt(acc.ID, 10) == name {
			return acc.ID, nil
		}
	}
	return 0, fmt.Errorf("没有账号 %q（arrisctl targets 看能选的）", name)
}

func (a *app) confirm(prompt string) bool {
	fmt.Fprint(a.stdout, prompt+" ")
	line, _ := bufio.NewReader(a.stdin).ReadString('\n')
	return strings.EqualFold(strings.TrimSpace(line), "y") || strings.EqualFold(strings.TrimSpace(line), "yes")
}

// login 从标准输入读令牌（终端下不回显；不接受命令行参数），调 token-info 验证后存下。
func (a *app) login(ctx context.Context, url string) int {
	url = cmpOr(url, a.getenv("ARRIS_URL"))
	if url == "" {
		if cr, err := localpack.LoadCreds(func(string) string { return "" }, a.credDir); err == nil || cr.URL != "" {
			url = cr.URL
		}
	}
	if url == "" {
		return a.usage("要给平台地址：--url https://… 或环境变量 ARRIS_URL")
	}
	var token string
	var err error
	if a.isTerminal() {
		fmt.Fprint(a.stderr, "粘贴令牌（不回显），回车：")
		token, err = a.readSecret()
		fmt.Fprintln(a.stderr)
	} else {
		token, err = bufio.NewReader(a.stdin).ReadString('\n')
		if errors.Is(err, io.EOF) {
			err = nil
		}
	}
	if err != nil {
		return a.fail(errors.New("没读到令牌"))
	}
	token = strings.TrimSpace(token)
	c, err := client.New(url, token, a.hc())
	if err != nil {
		return a.fail(err)
	}
	c.UserAgent = "arrisctl/" + version
	ti, err := c.TokenInfo(ctx)
	if err != nil {
		return a.fail(err)
	}
	if err := localpack.SaveCreds(a.credDir, localpack.Creds{URL: c.BaseURL(), Token: token}); err != nil {
		return a.fail(err)
	}
	fmt.Fprintf(a.stdout, "已登录：%s（%s），令牌 %s…，到期 %s。\n", ti.DisplayName, ti.Username, ti.Prefix, timeText(ti.ExpiresAt))
	return 0
}

func (a *app) push(ctx context.Context, c *client.Client, pos []string, status, resume, only, pkg string, out func(any, func()) int) int {
	e := &localpack.Engine{Client: c, TaskDir: a.taskDir}
	switch {
	case status != "":
		t, err := e.Load(status)
		if err != nil {
			return a.fail(err)
		}
		return out(t, func() { printTask(a.stdout, t) })
	case resume != "":
		t, err := e.Run(ctx, resume)
		if t != nil {
			out(t, func() { printTask(a.stdout, t) })
		}
		if err != nil {
			return a.fail(err)
		}
		return 0
	}
	if len(pos) != 2 {
		return a.usage("push 提交 目录")
	}
	sid, err := strconv.ParseInt(pos[0], 10, 64)
	if err != nil {
		return a.usage("push 后面是提交编号")
	}
	sub, err := c.Get(ctx, sid)
	if err != nil {
		return a.fail(err)
	}
	var pcSlots []client.PCSlot
	if sub.Options != nil && sub.Options.PC != nil {
		pcSlots = sub.Options.PC.Slots
	}
	scan, err := localpack.Scan(pos[1], localpack.ScanOptions{Slots: sub.Slots, SlotsKnown: sub.SlotsStatus == "ready", Package: pkg, Kind: sub.Kind,
		PCSlots: pcSlots, SyncPC: string(sub.Form["sync_pc"]) == "true"})
	if err != nil {
		return a.fail(err)
	}
	var list []string
	if only != "" {
		list = strings.Split(only, ",")
	}
	t, err := e.NewTask(scan, sid, list, sub.Files)
	if err != nil {
		return a.fail(err)
	}
	fmt.Fprintf(a.stderr, "任务 %s：%d 个文件。断了用 arrisctl push --resume %s 接着传。\n", t.ID, len(t.Files), t.ID)
	t, err = e.Run(ctx, t.ID)
	if t != nil {
		out(t, func() { printTask(a.stdout, t) })
	}
	if err != nil {
		return a.fail(err)
	}
	return 0
}

func cmpOr(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

func timeText(sec int64) string {
	if sec == 0 {
		return "—"
	}
	return time.Unix(sec, 0).In(time.FixedZone("CST", 8*3600)).Format("2006-01-02 15:04")
}

func versionText() string {
	v := version
	if info, ok := debug.ReadBuildInfo(); ok {
		for _, s := range info.Settings {
			if s.Key == "vcs.revision" && len(s.Value) >= 7 {
				v += "（" + s.Value[:7] + "）"
			}
		}
	}
	return v
}

// rootFlag 收集可以写多次的 --root。
type rootFlag []string

func (r *rootFlag) String() string     { return strings.Join(*r, ",") }
func (r *rootFlag) Set(v string) error { *r = append(*r, v); return nil }
