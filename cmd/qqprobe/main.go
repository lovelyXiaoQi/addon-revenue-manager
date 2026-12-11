// Command qqprobe 是 QQ 机器人协议探测工具：负责人用自己的机器人凭据运行，生成一份脱敏的报告发给开发方。
//
// 先换凭证、取网关（新旧域名各一次），确认后建长连接；负责人在要测的群里 @机器人 带上终端显示的口令，绑定群和人；
// 之后按终端提示在那个群里 @机器人、请群主切换一次群消息推送，工具只往那个群发带【探测 n/N】前缀的测试消息。
// 报告只有结构、类型、长度、码、时序和去标识化的相等关系。用法见 qqprobe --help。
package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"strings"
	"time"

	"arris/internal/bjtime"
	"arris/internal/qqbot"
)

const toolVersion = "0.3.0"

const (
	defaultDataDir = "data"
	configFileName = "qqbot.json"
	envAppID       = "QQBOT_APP_ID"
	envAppSecret   = "QQBOT_APP_SECRET"
	maxConfigFile  = 4 << 10
)

// 退出码：0 测完、报告已保存；3 报告已保存但没测完（没确认、Ctrl+C、终态、有步骤跳过或超时、凭证或网关失败）；
// 1 出了意外（写不了报告）；2 参数、凭据文件不对，或者另一个探测正在用这个机器人。
const (
	exitOK         = 0
	exitError      = 1
	exitUsage      = 2
	exitIncomplete = 3
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	os.Exit(newApp().run(ctx, os.Args[1:]))
}

// endpoint 是一组接口地址：新域名和旧域名各一组。
type endpoint struct {
	name     string
	tokenURL string
	apiBase  string
}

type app struct {
	stdout, stderr io.Writer
	stdin          io.Reader
	getenv         func(string) string
	now            func() time.Time
	endpoints      []endpoint
	// newClient 建客户端；测试里换成连假服务器的。
	newClient func(appID, secret string) *qqbot.Client
	// allowGateway（测试用，可为 nil）代替 qqbot.ValidGatewayURL 判断网关地址。
	allowGateway func(raw string) bool
	// streamHook（测试用，可为 nil）改长连接的设置（时钟、等待）。
	streamHook func(o *qqbot.StreamOptions)
	// timing（测试用，可为 nil）代替各处的等待时长。
	timing *flowTiming
}

func newApp() *app {
	return &app{
		stdout: os.Stdout, stderr: os.Stderr, stdin: os.Stdin, getenv: os.Getenv, now: time.Now, newClient: qqbot.New,
		endpoints: []endpoint{
			{"新域名", qqbot.DefaultTokenURL, qqbot.DefaultAPIBase},
			{"旧域名", qqbot.LegacyTokenURL, qqbot.LegacyAPIBase},
		},
	}
}

func (a *app) gatewayOK(raw string) bool {
	if a.allowGateway != nil {
		return a.allowGateway(raw)
	}
	return qqbot.ValidGatewayURL(raw)
}

func (a *app) run(ctx context.Context, args []string) int {
	for _, arg := range args {
		switch arg {
		case "help", "-h", "-help", "--help", "/?":
			fmt.Fprint(a.stdout, usageText)
			return exitOK
		}
		if isSecretFlag(arg) {
			fmt.Fprintln(a.stderr, "AppSecret 不能写在命令行参数里，写进 data\\"+configFileName+" 或环境变量 "+envAppSecret+"。")
			return exitUsage
		}
	}
	fset := flag.NewFlagSet("qqprobe", flag.ContinueOnError)
	fset.SetOutput(io.Discard)
	dataDir := fset.String("data", defaultDataDir, "")
	config := fset.String("config", "", "")
	wait := fset.Duration("wait", 5*time.Minute, "")
	resumeWait := fset.Duration("resume-wait", 20*time.Second, "")
	var o flowOptions
	fset.BoolVar(&o.longResume, "long-resume", false, "")
	fset.BoolVar(&o.replyWindow, "reply-window", false, "")
	fset.BoolVar(&o.staleResume, "stale-resume", false, "")
	fset.BoolVar(&o.proactiveOnly, "proactive-only", false, "")
	if err := fset.Parse(args); err != nil || fset.NArg() > 0 {
		fmt.Fprintln(a.stderr, "参数不对。用法见 qqprobe --help。")
		return exitUsage
	}
	switch {
	case o.proactiveOnly && (o.longResume || o.replyWindow || o.staleResume):
		fmt.Fprintln(a.stderr, "参数不对：--proactive-only 不能和 --long-resume、--reply-window、--stale-resume 一起用。")
		return exitUsage
	case *wait < 30*time.Second || *wait > 30*time.Minute:
		fmt.Fprintln(a.stderr, "--wait 要在 30s 到 30m 之间。")
		return exitUsage
	case *resumeWait < 5*time.Second || *resumeWait > 2*time.Minute:
		fmt.Fprintln(a.stderr, "--resume-wait 要在 5s 到 2m 之间。")
		return exitUsage
	}
	if *config == "" {
		*config = filepath.Join(*dataDir, configFileName)
	}
	appID, secret, code := a.credentials(*config)
	if code != exitOK {
		return code
	}
	release, holder, err := acquireLock(*dataDir, appID, time.Now())
	if err != nil {
		if errors.Is(err, errLocked) {
			fmt.Fprintf(a.stderr, "这个机器人的另一个探测正在运行（进程 %d，%s 开始）。\n", holder.PID, holder.Started.In(bjtime.Zone).Format("15:04:05"))
		} else {
			fmt.Fprintln(a.stderr, "建不了锁文件："+fileProblem(err))
		}
		return exitUsage
	}
	defer release()
	t := defaultTiming()
	t.wait, t.resumeHold = *wait, *resumeWait
	if a.timing != nil {
		t = *a.timing
	}

	r := &report{}
	if o.proactiveOnly {
		r.mode = "只测主动消息（--proactive-only）"
	}
	total := 2*len(a.endpoints) + flowSteps(o, t)
	var mainClient *qqbot.Client
	var gateway *qqbot.Gateway
	// 预检（新旧域名的换凭证、取网关）里出现停止类的失败（HTTP 401、429 不管业务码；凭据、封禁、下线；限频）：和后面一样
	// 锁存停止，余下的预检不再请求，不建长连接、不往群里发。连不上、超时这类不是停止类的失败只记失败、照常往下走。
	stopWhy, stopResult := "", ""
	preStop := func(s *step, err error) {
		var ae *qqbot.APIError
		if stopWhy == "" && ctx.Err() == nil && errors.As(err, &ae) {
			if res, why := stopClass(ae); res != "" {
				stopWhy, stopResult = s.Name+"："+why, res
			}
		}
	}
	n := 0
	for i, ep := range a.endpoints {
		c := a.newClient(appID, secret)
		c.TokenURL, c.APIBase = ep.tokenURL, ep.apiBase

		n++
		s := r.add(&step{Name: fmt.Sprintf("换凭证（%s %s）", ep.name, hostLabel(ep.tokenURL)), P: "P01"})
		tokenOK := false
		if ctx.Err() != nil {
			s.Result = "已中止"
		} else if stopWhy != "" {
			s.Result = stopResult
		} else if info, err := c.RenewToken(ctx); err != nil {
			s.fail(ctx, err)
			preStop(s, err)
		} else {
			tokenOK = true
			s.Result = "成功"
			typ := "数字"
			if info.TTLAsString {
				typ = "字符串"
			}
			s.Detail = fmt.Sprintf("expires_in=%d 秒（JSON %s）；凭证长度 %d", int(info.TTL.Seconds()), typ, info.TokenLength)
			if info.TTL > 2*time.Hour {
				r.mismatch(fmt.Sprintf("%s expires_in 是 %d 秒，超过文档说的 7200 秒", ep.name, int(info.TTL.Seconds())))
			}
		}
		a.progress(n, total, s)

		n++
		g := r.add(&step{Name: fmt.Sprintf("取网关 GET /gateway/bot（%s %s）", ep.name, hostLabel(ep.apiBase)), P: "P01 P03"})
		switch {
		case ctx.Err() != nil:
			g.Result = "已中止"
		case stopWhy != "":
			g.Result = stopResult
		case !tokenOK:
			g.Result = "跳过（没换到凭证）"
		default:
			if gw, err := c.GatewayBot(ctx); err != nil {
				g.fail(ctx, err)
				preStop(g, err)
			} else {
				g.Result = "成功"
				g.Detail = fmt.Sprintf("url=%s；shards=%d；会话剩余 %d/%d，%s后重置；max_concurrency=%d",
					gatewayLabel(gw.URL), gw.Shards, gw.SessionsRemaining, gw.SessionsTotal, hours(gw.ResetAfter), gw.MaxConcurrency)
				if !qqbot.ValidGatewayURL(gw.URL) {
					r.mismatch(ep.name + " 网关地址不是 qq.com 下的 wss:// 地址")
				}
				if gw.SessionsRemaining < 10 {
					r.mismatch(fmt.Sprintf("%s 今天剩余可建会话只有 %d 次", ep.name, gw.SessionsRemaining))
				}
				if gw.ResetAfter <= 0 || gw.MaxConcurrency <= 0 || gw.SessionsTotal <= 0 || gw.SessionsRemaining > gw.SessionsTotal {
					r.mismatch(ep.name + " 网关的会话配额字段缺失、为 0 或不合规")
				}
				if i == 0 {
					mainClient, gateway = c, gw
				}
			}
		}
		a.progress(n, total, g)
	}
	for _, s := range r.steps {
		if s.Code != 0 && s.Kind == qqbot.KindOther {
			r.mismatch(fmt.Sprintf("错误码 %d 不在本包的分类表里（%s）", s.Code, s.Name))
		}
		if strings.HasPrefix(s.Name, "换凭证") && s.HTTPStatus != 0 && s.HTTPStatus != 200 {
			r.mismatch(fmt.Sprintf("%s 失败时 HTTP 状态码是 %d（文档说失败也是 200）", s.Name, s.HTTPStatus))
		}
	}
	var secrets []string
	complete := false
	switch {
	case stopWhy != "":
		r.observe("停止：" + stopWhy)
		r.skip("长连接和群里的各项：预检时已停止，没有建长连接，也没有往群里发")
		fmt.Fprintln(a.stderr, "停止：预检时出现停止类的失败，不建长连接、不往群里发。")
	case gateway != nil && a.gatewayOK(gateway.URL):
		secrets, complete = a.interactive(ctx, r, mainClient, gateway, t, o, total)
	default:
		r.skip("长连接和群里的各项：新域名没取到可用的网关")
	}
	for _, s := range r.steps {
		if incomplete(s.Result) {
			complete = false
		}
	}
	if ctx.Err() != nil {
		complete = false
	}
	code = a.publish(r, *dataDir, append(secrets, appID, secret))
	if code == exitOK && !complete {
		return exitIncomplete
	}
	return code
}

// interactive 跑要人配合的部分，返回探测中见过的原文（编号、消息、昵称、键名、口令，publish 再用它查一遍报告）
// 和有没有确认、没碰到终态。
func (a *app) interactive(ctx context.Context, r *report, c *qqbot.Client, gw *qqbot.Gateway, t flowTiming, o flowOptions, total int) ([]string, bool) {
	f := newFlow(a, r, c, t, o, total)
	done := make(chan struct{})
	defer close(done)
	f.lines = readLines(a.stdin, done)
	// 长连接接着用刚才取到的网关和配额（记进共用的记账），不再多取一次。
	_ = qqbot.RecordGateway(ctx, f.quota, c.AppID(), gw, time.Now())
	f.samplesQ = append(f.samplesQ, fmt.Sprintf("| 开始 | 0 秒 | %d | 0 | 0 | 0 |", gw.SessionsRemaining))
	confirmed := f.confirm(ctx, gw)
	if confirmed && o.proactiveOnly {
		for _, step := range []func(context.Context){f.connect, f.bind, f.botStateStep, f.proactiveOnce, f.passiveControl} {
			f.safe(ctx, step)
		}
	} else if confirmed {
		steps := []func(context.Context){f.connect, f.bind, f.replySeq, f.dedupe, f.resumeShort, f.replayOld,
			func(ctx context.Context) { f.sample(ctx, "两次恢复后") }, f.lengthsAndLinks, f.proactive}
		if o.longResume {
			steps = append(steps, f.longResume)
		}
		if o.staleResume {
			steps = append(steps, f.staleResume)
		}
		steps = append(steps, f.intents, f.sampleStep)
		if o.replyWindow {
			steps = append(steps, f.replyWindowStep)
		}
		for _, step := range steps {
			f.safe(ctx, step) // 一步出了程序错误：停下，后面跳过，报告照样写
		}
	} else {
		r.skip("长连接和群里的各项：没有确认")
	}
	f.safe(ctx, func(context.Context) { f.latch(); f.stopStream() }) // 最后一步之后才报来的停止也记进报告
	f.endPending()
	f.safe(ctx, func(context.Context) { f.build() })
	f.mu.Lock()
	defer f.mu.Unlock()
	list := make([]string, 0, len(f.secrets))
	for s := range f.secrets {
		list = append(list, s)
	}
	return list, confirmed && f.stop == ""
}

// isSecretFlag：--secret、--app-secret=…、--token 之类。
func isSecretFlag(arg string) bool {
	if !strings.HasPrefix(arg, "-") {
		return false
	}
	name, _, _ := strings.Cut(strings.TrimLeft(arg, "-"), "=")
	name = strings.NewReplacer("-", "", "_", "").Replace(strings.ToLower(name))
	switch name {
	case "secret", "appsecret", "clientsecret", "token", "accesstoken":
		return true
	}
	return false
}

// credentials 先看环境变量（两个都有才用），再看配置文件。
func (a *app) credentials(path string) (appID, secret string, code int) {
	if id, sec := strings.TrimSpace(a.getenv(envAppID)), strings.TrimSpace(a.getenv(envAppSecret)); id != "" && sec != "" {
		appID, secret = id, sec
	} else {
		data, err := readLimited(path, maxConfigFile)
		if err != nil {
			fmt.Fprintf(a.stderr, "读不了 %s：%s\n%s", path, fileProblem(err), configHelp)
			return "", "", exitUsage
		}
		var f struct {
			AppID     json.RawMessage `json:"app_id"`
			AppSecret string          `json:"app_secret"`
		}
		if json.Unmarshal(bytes.TrimPrefix(data, []byte{0xEF, 0xBB, 0xBF}), &f) != nil { // 记事本存的 UTF-8 带 BOM
			fmt.Fprintf(a.stderr, "%s 不是 JSON。\n%s", path, configHelp)
			return "", "", exitUsage
		}
		appID = strings.Trim(strings.TrimSpace(string(f.AppID)), `"`)
		secret = strings.TrimSpace(f.AppSecret)
	}
	switch {
	case !isDigits(appID):
		fmt.Fprintf(a.stderr, "app_id 应该是一串数字。\n%s", configHelp)
		return "", "", exitUsage
	case secret == "" || strings.ContainsAny(secret, " \t\r\n"):
		fmt.Fprintf(a.stderr, "app_secret 是空的或带空白。\n%s", configHelp)
		return "", "", exitUsage
	}
	return appID, secret, exitOK
}

// fail 记一步的失败：只有 HTTP 状态码、业务码、本包的类别和固定的说法——不写对方的 message，也不写网络错误的原文
// （里面可能有地址、代理、主机名，甚至凭据的片段）。
func (s *step) fail(ctx context.Context, err error) {
	if ctx.Err() != nil {
		s.Result = "已中止"
		return
	}
	s.Result = "失败"
	var ae *qqbot.APIError
	if !errors.As(err, &ae) {
		s.Detail = "本工具没认出的错误"
		return
	}
	s.HTTPStatus, s.Code, s.Kind = ae.HTTPStatus, ae.Code, ae.Kind
	switch ae.Kind {
	case qqbot.KindNetwork:
		s.Detail = "网络：" + qqbot.NetworkClass(err)
	case qqbot.KindRedirect:
		s.Detail = "接口回了重定向，没有跟随"
	case qqbot.KindUnconfirmed:
		s.Detail = "回复里没有有效的回执"
	}
}

func (a *app) progress(n, total int, s *step) {
	status := s.Result
	if s.Code != 0 {
		status += fmt.Sprintf(" %d", s.Code)
	} else if s.HTTPStatus != 0 && s.Result == "失败" {
		status += fmt.Sprintf(" HTTP %d", s.HTTPStatus)
	}
	fmt.Fprintf(a.stderr, "[%d/%d] %s\n       %s\n", n, total, s.Name, status)
}

// publish 打印报告并存到数据目录。存之前用探测中见过的原文和凭据再查一遍（正常一处也没有），查到的换成 ***。
// 文件独占创建（同一秒两次运行不会互相覆盖）、名字带随机后缀、只有当前用户能读写。
func (a *app) publish(r *report, dataDir string, secrets []string) int {
	now := a.now().In(bjtime.Zone)
	var keep []string
	for _, s := range secrets {
		if len(s) >= 3 {
			keep = append(keep, s)
		}
	}
	text, n := scrub(r.text(now), keep)
	text += fmt.Sprintf("脱敏复查：替换 %d 处\n", n)
	fmt.Fprintln(a.stdout)
	fmt.Fprint(a.stdout, text)
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		fmt.Fprintln(a.stderr, "报告没能保存："+fileProblem(err))
		return exitError
	}
	var path string
	for attempt := 0; ; attempt++ {
		suffix := make([]byte, 3)
		_, _ = rand.Read(suffix)
		path = filepath.Join(dataDir, "qqprobe-"+now.Format("20060102-150405")+"-"+hex.EncodeToString(suffix)+".txt")
		file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if errors.Is(err, fs.ErrExist) && attempt < 5 {
			continue
		}
		if err != nil {
			fmt.Fprintln(a.stderr, "报告没能保存："+fileProblem(err))
			return exitError
		}
		_, werr := file.WriteString(text)
		if cerr := file.Close(); werr != nil || cerr != nil {
			fmt.Fprintln(a.stderr, "报告没能保存："+fileProblem(errors.Join(werr, cerr)))
			return exitError
		}
		break
	}
	fmt.Fprintln(a.stdout)
	fmt.Fprintln(a.stdout, "报告：", path)
	return exitOK
}

// knownHosts 是可以原样写进报告的主机（腾讯的接口域名）；别的写“其他主机”。
var knownHosts = map[string]bool{"api.bot.qq.com": true, "bots.qq.com": true, "api.sgroup.qq.com": true, "sandbox.api.sgroup.qq.com": true}

func hostLabel(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || !knownHosts[strings.ToLower(u.Hostname())] || (u.Port() != "" && u.Port() != "443") {
		return "（其他主机）"
	}
	return strings.ToLower(u.Hostname())
}

// gatewayLabel 只写协议、白名单里的主机和标准路径（/websocket、/websocket/、/），别的写成类别。
func gatewayLabel(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return "（不像地址）"
	}
	scheme := u.Scheme
	if scheme != "wss" && scheme != "ws" && scheme != "https" && scheme != "http" {
		scheme = "（其他协议）"
	}
	path := u.EscapedPath()
	switch path {
	case "", "/", "/websocket", "/websocket/":
	default:
		path = "（其他路径）"
	}
	if u.RawQuery != "" {
		path += "（带查询参数）"
	}
	return scheme + "://" + hostLabel(raw) + path
}

func hours(d time.Duration) string {
	if d < 0 {
		return "（不合规的时长）"
	}
	return fmt.Sprintf("%.1f 小时", d.Hours())
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func readLimited(path string, limit int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, errTooLarge
	}
	return data, nil
}

var errTooLarge = errors.New("文件太大")

func fileProblem(err error) string {
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return "文件不存在"
	case errors.Is(err, fs.ErrPermission):
		return "没有权限"
	case errors.Is(err, errTooLarge):
		return "文件太大"
	}
	var pe *fs.PathError
	if errors.As(err, &pe) {
		return pe.Err.Error()
	}
	return err.Error()
}

func versionText() string {
	v := "qqprobe " + toolVersion
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return v
	}
	var rev string
	modified := false
	for _, s := range info.Settings {
		switch s.Key {
		case "vcs.revision":
			rev = s.Value
		case "vcs.modified":
			modified = s.Value == "true"
		}
	}
	if rev == "" {
		return v
	}
	v += "（代码 " + rev[:min(7, len(rev))]
	if modified {
		v += "，含未提交的改动"
	}
	return v + "）"
}

const configHelp = `凭据文件 data\qqbot.json（UTF-8）：
  {"app_id": "机器人的 AppID", "app_secret": "机器人的 AppSecret"}
或环境变量 QQBOT_APP_ID、QQBOT_APP_SECRET（两个都设才用）。
`

const usageText = `qqprobe：QQ 机器人协议探测

用法（在仓库根目录运行）：
    qqprobe [--data 文件夹] [--config 文件] [--wait 时长] [--resume-wait 时长]
            [--long-resume] [--reply-window] [--stale-resume] [--proactive-only]

` + configHelp + `
前提：平台的 QQ 长连接已停用；手边有一个测试群，机器人在群里，群主在场。
同一个数据文件夹里同一个机器人同时只能跑一个探测（锁文件）；换一个 --data 文件夹不受这把锁限制，
那时要自己保证没有另一个探测在用同一个机器人。

参数：
    --data 文件夹       数据文件夹，默认 data；报告写到 data\qqprobe-日期-时间-随机.txt
    --config 文件       凭据文件，默认 data\qqbot.json
    --wait 时长         每一步等人操作的时间，默认 5m（30s～30m）
    --resume-wait 时长  断线恢复测试断开多久，默认 20s（5s～2m）
    --long-resume       另测断开 1、5、10 分钟后的恢复（建连上限加 3）
    --reply-window      另测 59、61 分钟时的被动回复（多发 2 条，建连上限加 1）
    --stale-resume      另用失效的会话 Resume 一次（建连上限加 2）
    --proactive-only    只测主动消息：绑定后查一次群内状态，发一条主动消息、一条被动回复作对照（最多发 2 条、建连 2 次；不能和上面三项同用）

步骤：新、旧域名各换一次凭证、取一次网关（这时就遇到限频、凭据不对、封禁之类的，直接停止，不建长连接、不往群里发）；
确认（显示发送条数和建连次数的上限）后建长连接；
在要测的群里 @机器人 带上终端显示的口令（3 分钟内有效），终端问“是你刚发的那条吗”时输入 y（输入 n 作废；认不出的输入不作废，会再问一遍）；
确认之前或之后几秒内同一个口令出现在别的群、别的人那里，这次绑定作废，一条都不发；绑定之后再出现，立即停止。
之后按提示 @机器人、请群主停用再启用一次群消息推送。
工具只往带口令 @ 它的那个群发消息，每条以【探测 n/N】开头，默认最多 22 条。
每一步回车跳过，Ctrl+C 中止（已做完的照样写进报告）。

退出码：0 测完；3 报告已保存但没测完；1 写不了报告；2 参数或凭据不对，或另一个探测正在运行。
`
