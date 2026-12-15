// Command neprobe 是一次性的网易开发者平台协议探测工具。
//
// 平台访问网易我的世界开发者平台用的是非官方协议，协议客户端（internal/netease）是照三份参考实现写的、
// 只用假服务器测过。负责人在自己的电脑上用自己的开发者账号运行这个工具，对真实服务做一遍只读检查
// （或者走一遍邮箱密码登录），得到一份不含 Cookie、密码、买家信息的报告，发给开发方核对协议。
//
// 用法见 neprobe --help。
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"os/signal"
	"os/user"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strings"
	"time"

	"arris/internal/bjtime"
	"arris/internal/netease"
)

// 0.2.0：加了“核实上游事实”的四节（上架时间、订单回复、作品总数、身份标识）。
// 0.3.0：加了订单号重复的诊断（--dup-orders）。
// 0.4.0：订单回复的核对按平台的新身份（订单号加付费类型）算；--dup-orders 的汇总写出只差付费类型和钻石数的有几个。
// 0.5.0：--dup-orders 对按平台身份重复、内容相同的几行也给出细节（逐键比较、倍数、日期、付费类型、钻石数、与价格的关系），
// 把网易给的 count、total_diamonds、total_points 和几种算法对照；加 --range 分几段时间各取一遍对照；最多 10 个作品。
// 0.5.1：订单回复的核对跟着平台改成拿行数和 count 比，同一（订单号，付费类型）内容相同的几行写成"平台会并成一条"；
// 报告不再把"平台按账号 + item_id 合并两个平台的作品"列为不符（平台按 relate_item_id 合并）。
// 0.6.0：加了作品与提审的只读核实（--works，只发 GET），先做第十节"审核轮次的线索"和 --works-only。
// 0.6.1：--works 补上其余各节（列表字段与冷却线索、作品详情、表单配置、设置、账号权限字段、标签、电脑版的审核反馈、
// 加 --file-token 才要的上传凭证）和"给二期的结论"；加 --works-max。
// 0.6.2：第八节把上传凭证里的大小与类型限制（fsizeLimit、mimeLimit、uploadLimit、method、https、rmMeta）的值写出来；
// 加 --file-token-only（只做第八节）。
// 0.6.3：表单配置、设置、默认标签完整写（值是一段 JSON 的字符串另外解开再写一遍）；默认标签改读带尾斜杠的 item-tag/；
// 第二节的手机版样本补写和作品表单有关的字段；加 --works-form（只做资料表单要的几样）。
// 0.7.0：加收益预估的核实（--incomes，只发 GET）：结算单列表、账号类型、激励金明细、商品化模组、数据分析概览，并用订单接口的
// 钻石按参考实现的模型算最近几个月份的税前收益、和结算单比、反推生态费率；报告含收益金额，不要外发。
// 0.7.1：付费类型、退款状态的名字（付费钻石、运营免费钻石、免费积分……）是公开的枚举，不再当原文登记：--dup-orders 报告里
// "付费钻石全部行之和"这样的标签不再被换成 ***。
// 0.8.0：加写探测（--write 步骤 --confirm 步骤，--dry-run）：W0 只传文件服务器，W1 新建、更新、提审、撤回、自测、删除一件
// 免费的手机版测试作品；每次只做一个步骤，写请求不重试，结果不明就停下、落盘、之后的写步骤拒绝。
// 0.8.1：更新类步骤认 --drop-keys（整份往返时另外去掉的顶层键），dlc_info 默认去掉（真机原样发回被拒）；报告列出更新正文
// 发出的顶层键和被拒时 errors 的顶层键；自己写进网易的测试文字读回来不再被脱敏复查当成敏感内容。
// 0.8.2：加 --works --works-sync（只读）：手机版里同步生成电脑版的 add-ons 作品的同步字段与 sync_item_info 的形状、电脑版
// 那边对应的那件、表单配置里电脑版这一侧；写探测的报告里，更新类正文值为 null、空串、空数组、空对象的顶层键各列一行。
// 0.8.3：加 --via-relay（任何模式都认）：开发者平台接口、登录服务经中转（环境变量 ARRIS_NETEASE_RELAY，IP:端口）连，
// TLS 照常和真实主机握手；文件服务器照样直连。默认直连。
// 0.8.4：加 --works --works-dlc（只读）：最近建的 add-ons 和前置模组（pri_type 9）的详情里前置组件（prerequisite_items /
// prerequisite_item_ids）与主包 / 副包（dlc_info）的形状，两种候选搜索的回复形状，前置模组和 add-ons 的详情差别。
// 0.8.6：--works 作品ID --works-marks（只读）：认新作品要用的值（资源包的 md5、各文件的地址、详情里 <img> 的 src）只写指纹
// （SHA-256 前 16 位）；新建测试主包、测试副包二时作品名派生的"……付费备注"读回来不再被脱敏复查当成敏感内容。
// 0.8.5：主包 / 副包的写法在真机上验（b84）。--works --works-dlc 作品ID[,…] [--follow]（只读）：读指定作品（顺着主包、名单
// 再读）的 dlc_info、online_dlc_id、名单是否逐项一致。写探测认多件测试作品（--work main|master|slave2，旧状态文件读成 main），
// 加 dlc-attach、dlc-keep、dlc-detach、create --with-dlc、status --all；正文里的主包只能是登记的测试主包（写死的检查）；
// 更新时为空的 pri_effect_type、sub_effect_type 不发。
// 0.8.7：--works-marks 的报告里 res_info.res_size、video_info_list[].size（文件大小，6 位以上的数字）照写，不再被脱敏复查换成 ***。
// 0.8.8：--works 作品ID[,…] --works-price（只读，最多 6 件、10 个请求）：改价要看的键照写原值——列表行的状态与预约上架时刻、详情的
// 定价、折扣（每段的起止与折扣值）、discount_activity_status、is_in_promotion_application、渠道价、名字里含 price / discount /
// promotion / activity / channel 的顶层键、上架时刻、版本，定价设置的档位表、adjust_price_tip、改价冷却；末尾小结。
// 0.9.0：推广位申请记录和资格的只读汇总。
const toolVersion = "0.9.0"

// 文件都放在数据目录（默认 data，仓库里已被 git 忽略）。
const (
	defaultDataDir   = "data"
	cookieFileName   = "netease-cookie.txt"
	sessionFileName  = "netease-session.json"
	passwordFileName = "netease-password.txt"
	defaultPassEnv   = "NEPROBE_PASSWORD"

	maxCookieFile   = 64 << 10
	maxSessionFile  = 1 << 20
	maxPasswordFile = 4 << 10
)

// 退出码：0 生成了报告（结论都在报告里，包括 Cookie 失效、登录失败）；1 出了意外（比如写不了文件）；
// 2 参数或输入文件不对。
const (
	exitOK    = 0
	exitError = 1
	exitUsage = 2
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	os.Exit(newApp().run(ctx, os.Args[1:]))
}

// app 是一次运行用到的外部依赖，测试里可以换掉。
type app struct {
	stdout, stderr io.Writer
	getenv         func(string) string
	now            func() time.Time
	newClient      func() *netease.Client
	// onCaptchaPage（测试用，可为 nil）在验证码页面准备好时被调用。
	onCaptchaPage func(url string)
	// captchaTimeout（测试用）不为 0 时代替 --captcha-timeout，免得测试真的等。
	captchaTimeout time.Duration
	// restrict 把文件的访问权限收紧到只有当前用户。
	restrict func(path string) error
}

func newApp() *app {
	return &app{
		stdout: os.Stdout, stderr: os.Stderr, getenv: os.Getenv, now: time.Now,
		newClient: netease.NewClient, restrict: restrictToOwner,
	}
}

func (a *app) run(ctx context.Context, args []string) int {
	args, code, ok := a.takeViaRelay(args)
	if !ok {
		return code
	}
	mode := "cookie"
	if len(args) > 0 {
		switch args[0] {
		case "cookie", "login":
			mode, args = args[0], args[1:]
		case "help", "-h", "-help", "--help", "/?":
			fmt.Fprint(a.stdout, usageText)
			return exitOK
		}
	}
	for _, arg := range args {
		if isPasswordFlag(arg) {
			fmt.Fprintln(a.stderr, "为了安全，密码不能写在命令行参数里（会留在命令历史和进程列表里）。")
			fmt.Fprintln(a.stderr, "请把密码写进 data\\"+passwordFileName+"（用完删掉），或者放进环境变量 "+defaultPassEnv+"。运行 neprobe --help 看详细说明。")
			return exitUsage
		}
	}
	if mode == "login" {
		return a.login(ctx, args)
	}
	if isWriteArgs(args) {
		return a.writeProbe(ctx, args)
	}
	return a.cookie(ctx, args)
}

// isPasswordFlag：-password、--password=… 之类（-password-file、-password-env 不算）。
func isPasswordFlag(arg string) bool {
	if !strings.HasPrefix(arg, "-") {
		return false
	}
	name, _, _ := strings.Cut(strings.TrimLeft(arg, "-"), "=")
	switch strings.ToLower(name) {
	case "password", "passwd", "pw", "pass":
		return true
	}
	return false
}

// newFlags 建一个参数解析器：出错时用中文说明，不打印 flag 包自己的英文用法。
func (a *app) newFlags(name string) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	return fs
}

func (a *app) parseFlags(fs *flag.FlagSet, args []string) (ok bool, code int) {
	err := fs.Parse(args)
	switch {
	case errors.Is(err, flag.ErrHelp):
		fmt.Fprint(a.stdout, usageText)
		return false, exitOK
	case err != nil:
		fmt.Fprintln(a.stderr, "参数不对："+flagProblem(err))
		fmt.Fprintln(a.stderr, "运行 neprobe --help 看用法。")
		return false, exitUsage
	case fs.NArg() > 0:
		fmt.Fprintf(a.stderr, "多了不认识的参数：%s\n运行 neprobe --help 看用法。\n", strings.Join(fs.Args(), " "))
		return false, exitUsage
	}
	return true, exitOK
}

// flagProblem 把 flag 包常见的英文报错换成中文。
func flagProblem(err error) string {
	msg := err.Error()
	if name, ok := strings.CutPrefix(msg, "flag provided but not defined: "); ok {
		return "不认识的参数 " + name
	}
	if name, ok := strings.CutPrefix(msg, "flag needs an argument: "); ok {
		return "参数 " + name + " 后面要跟一个值"
	}
	if strings.HasPrefix(msg, "invalid value ") {
		if i := strings.Index(msg, " for flag "); i > 0 {
			name, _, _ := strings.Cut(msg[i+len(" for flag "):], ":")
			return "参数 " + name + " 的值 " + msg[len("invalid value "):i] + " 不对"
		}
	}
	return msg
}

// itemFlag 收集可以写多次、也可以用逗号分开的 --item。
type itemFlag []string

func (f *itemFlag) String() string { return strings.Join(*f, ",") }

func (f *itemFlag) Set(v string) error {
	for _, part := range strings.Split(v, ",") {
		if part = strings.TrimSpace(part); part != "" {
			*f = append(*f, part)
		}
	}
	return nil
}

// ───────────────────────── Cookie 模式 ─────────────────────────

func (a *app) cookie(ctx context.Context, args []string) int {
	fs := a.newFlags("neprobe cookie")
	dataDir := fs.String("data", defaultDataDir, "")
	cookieFile := fs.String("cookie-file", "", "")
	sessionFile := fs.String("session", "", "")
	days := fs.Int("days", 30, "")
	maxRequests := fs.Int("max-requests", 60, "")
	var items, dup, ranges itemFlag
	var works worksFlag
	fs.Var(&items, "item", "")
	fs.Var(&dup, "dup-orders", "")
	fs.Var(&ranges, "range", "")
	fs.Var(&works, "works", "")
	worksOnly := fs.Bool("works-only", false, "")
	worksMax := fs.Int("works-max", worksDefaultDetails, "")
	fileToken := fs.Bool("file-token", false, "")
	tokenOnly := fs.Bool("file-token-only", false, "")
	formOnly := fs.Bool("works-form", false, "")
	syncOnly := fs.Bool("works-sync", false, "")
	dlcOnly := fs.Bool("works-dlc", false, "")
	follow := fs.Bool("follow", false, "")
	marks := fs.Bool("works-marks", false, "")
	price := fs.Bool("works-price", false, "")
	incomes := fs.Bool("incomes", false, "")
	promotions := fs.Bool("promotions", false, "")
	incomesMonths := fs.Int("incomes-months", incomesDefaultMonths, "")
	incomesItems := fs.Int("incomes-items", incomesDefaultItems, "")
	if ok, code := a.parseFlags(fs, joinWorksArg(args)); !ok {
		return code
	}
	daysSet, worksMaxSet, maxSet, incomesOptSet := false, false, false, false
	fs.Visit(func(f *flag.Flag) {
		daysSet = daysSet || f.Name == "days"
		worksMaxSet = worksMaxSet || f.Name == "works-max"
		maxSet = maxSet || f.Name == "max-requests"
		incomesOptSet = incomesOptSet || f.Name == "incomes-months" || f.Name == "incomes-items"
	})
	maxLimit := 200
	if *promotions {
		conflict := false
		fs.Visit(func(f *flag.Flag) {
			switch f.Name {
			case "data", "cookie-file", "session", "max-requests", "promotions":
			default:
				conflict = true
			}
		})
		if conflict {
			fmt.Fprintln(a.stderr, "--promotions 只能单独核实推广位。")
			return exitUsage
		}
	}
	if *incomes || incomesOptSet {
		switch {
		case !*incomes:
			fmt.Fprintln(a.stderr, "--incomes-months、--incomes-items 要和 --incomes 一起用。")
			return exitUsage
		case works.on || len(dup) > 0 || len(items) > 0 || len(ranges) > 0 || daysSet:
			fmt.Fprintln(a.stderr, "--incomes 不能和 --works、--dup-orders、--item、--days、--range 一起用。")
			return exitUsage
		case *incomesMonths < 1 || *incomesMonths > incomesMaxMonths:
			fmt.Fprintf(a.stderr, "--incomes-months 要在 1 到 %d 之间。\n", incomesMaxMonths)
			return exitUsage
		case *incomesItems < 1 || *incomesItems > incomesMaxItems:
			fmt.Fprintf(a.stderr, "--incomes-items 要在 1 到 %d 之间。\n", incomesMaxItems)
			return exitUsage
		}
		maxLimit = incomesMaxRequests
		if !maxSet {
			*maxRequests = incomesDefaultRequests
		}
	}
	if *dlcOnly && (!works.on || *syncOnly || *formOnly || *worksOnly || worksMaxSet || *fileToken || *tokenOnly) {
		fmt.Fprintln(a.stderr, "--works-dlc 要和 --works 一起用，只做前置与主包副包那一节：不能和 --works-sync、--works-form、--works-only、--works-max、--file-token、--file-token-only 一起用。")
		return exitUsage
	}
	if *marks && (!works.on || len(works.ids) != 1 || *dlcOnly || *syncOnly || *formOnly || *worksOnly || worksMaxSet || *fileToken || *tokenOnly) {
		fmt.Fprintln(a.stderr, "--works-marks 要写成 --works 作品ID --works-marks（只读一件），不能和 --works-dlc、--works-sync、--works-form、--works-only、--works-max、--file-token、--file-token-only 一起用。")
		return exitUsage
	}
	if *price && (!works.on || len(works.ids) < 1 || len(works.ids) > worksPriceMax || *marks || *dlcOnly || *syncOnly || *formOnly || *worksOnly ||
		worksMaxSet || *fileToken || *tokenOnly) {
		fmt.Fprintf(a.stderr, "--works-price 要写成 --works 作品ID[,作品ID…] --works-price（1 到 %d 件），不能和 --works-marks、--works-dlc、--works-sync、"+
			"--works-form、--works-only、--works-max、--file-token、--file-token-only 一起用。\n", worksPriceMax)
		return exitUsage
	}
	if *follow && (!*dlcOnly || len(works.ids) == 0) {
		fmt.Fprintln(a.stderr, "--follow 只用于 --works --works-dlc 作品ID（读这几件时顺着它们的主包、副包名单再读）。")
		return exitUsage
	}
	if *dlcOnly && len(works.ids) > worksDLCTargetMax {
		fmt.Fprintf(a.stderr, "--works-dlc 最多指定 %d 件（一共不超过 %d 个请求，含一次作品列表）。\n", worksDLCTargetMax, worksDLCTargetRequests)
		return exitUsage
	}
	if *syncOnly && (!works.on || *formOnly || *worksOnly || worksMaxSet || *fileToken || *tokenOnly || len(works.ids) > 0) {
		fmt.Fprintln(a.stderr, "--works-sync 要和 --works 一起用，只做同步那一节：不能指定作品，也不能和 --works-form、--works-only、--works-max、--file-token、--file-token-only 一起用。")
		return exitUsage
	}
	if works.on || *worksOnly || worksMaxSet || *fileToken || *tokenOnly || *formOnly {
		switch {
		case !works.on:
			fmt.Fprintln(a.stderr, "--works-only、--works-max、--file-token、--file-token-only、--works-form 要和 --works 一起用。")
			return exitUsage
		case *formOnly && (*worksOnly || worksMaxSet || *fileToken || *tokenOnly || len(works.ids) > 0):
			fmt.Fprintln(a.stderr, "--works-form 只做资料表单要的几样，不能指定作品，也不能和 --works-only、--works-max、--file-token、--file-token-only 一起用。")
			return exitUsage
		case *worksOnly && (worksMaxSet || *fileToken || *tokenOnly):
			fmt.Fprintln(a.stderr, "--works-only 只做第十节，不能和 --works-max、--file-token、--file-token-only 一起用。")
			return exitUsage
		case *tokenOnly && (worksMaxSet || len(works.ids) > 0):
			fmt.Fprintln(a.stderr, "--file-token-only 只做第八节，不能指定作品，也不能和 --works-max 一起用。")
			return exitUsage
		case *worksMax < 1 || *worksMax > worksMaxDetails:
			fmt.Fprintf(a.stderr, "--works-max 要在 1 到 %d 之间。\n", worksMaxDetails)
			return exitUsage
		case len(dup) > 0 || len(items) > 0 || len(ranges) > 0 || daysSet:
			fmt.Fprintln(a.stderr, "--works 不能和 --dup-orders、--item、--days、--range 一起用。")
			return exitUsage
		case len(works.ids) > worksMaxIDs:
			fmt.Fprintf(a.stderr, "--works 最多指定 %d 个作品。\n", worksMaxIDs)
			return exitUsage
		}
		for _, id := range works.ids {
			if !isDigits(id) {
				fmt.Fprintln(a.stderr, "--works 后面应该是作品 ID（一串数字，几个用逗号分开），或者不写（自动挑）。")
				return exitUsage
			}
		}
	}
	if len(dup) > 0 && !daysSet {
		*days = dupDefaultDays
	}
	switch {
	case len(ranges) > 0 && len(dup) == 0:
		fmt.Fprintln(a.stderr, "--range 只能和 --dup-orders 一起用。")
		return exitUsage
	case len(ranges) > 0 && daysSet:
		fmt.Fprintln(a.stderr, "--range 和 --days 只能用一个。")
		return exitUsage
	case len(ranges) > dupMaxRanges:
		fmt.Fprintf(a.stderr, "--range 最多 %d 段。\n", dupMaxRanges)
		return exitUsage
	}
	today := bjtime.Of(a.now())
	dupRanges := []dupRange{{from: today.AddDays(-(*days - 1)), to: today}}
	if len(ranges) > 0 {
		dupRanges = dupRanges[:0]
		for _, s := range ranges {
			rg, problem := parseDupRange(s, today)
			if problem != "" {
				fmt.Fprintln(a.stderr, "--range "+s+" 不对："+problem+"。写法是 开始日期~结束日期，例如 2026-10-09~2026-11-04；结束日期不写就是到今天。")
				return exitUsage
			}
			dupRanges = append(dupRanges, rg)
		}
	}
	switch {
	case *days < 1 || *days > 366:
		fmt.Fprintln(a.stderr, "--days 要在 1 到 366 之间。")
		return exitUsage
	case *maxRequests < 5 || *maxRequests > maxLimit:
		fmt.Fprintf(a.stderr, "--max-requests 要在 5 到 %d 之间。\n", maxLimit)
		return exitUsage
	case *cookieFile != "" && *sessionFile != "":
		fmt.Fprintln(a.stderr, "--cookie-file 和 --session 只能用一个。")
		return exitUsage
	case len(items) > 3:
		fmt.Fprintln(a.stderr, "--item 最多 3 个。")
		return exitUsage
	case len(dup) > 0 && len(items) > 0:
		fmt.Fprintln(a.stderr, "--dup-orders 和 --item 只能用一个。")
		return exitUsage
	case len(dup) > dupMaxItems:
		fmt.Fprintf(a.stderr, "--dup-orders 最多 %d 个作品。\n", dupMaxItems)
		return exitUsage
	}
	for _, id := range items {
		if !isDigits(id) {
			fmt.Fprintln(a.stderr, "--item 应该是作品 ID（一串数字）。")
			return exitUsage
		}
	}
	for _, id := range dup {
		if !isDigits(id) {
			fmt.Fprintln(a.stderr, "--dup-orders 应该是作品 ID（一串数字，几个用逗号分开）。")
			return exitUsage
		}
	}
	if *marks {
		*maxRequests = min(*maxRequests, worksMarksRequests) // 放在范围检查之后：这一项的上限 3 比通用的下限 5 还小
	}
	if *price {
		*maxRequests = min(*maxRequests, worksPriceRequests)
	}

	in, code := a.loadInput(*dataDir, *cookieFile, *sessionFile)
	if in == nil {
		return code
	}
	fmt.Fprintf(a.stderr, "用的是 %s。\n", in.path)
	if *promotions {
		return a.promotions(ctx, in, *maxRequests, *dataDir)
	}
	if *incomes {
		fmt.Fprintf(a.stderr, "开始收益预估的核实（只发 GET：结算单列表、账号信息、激励金明细、商品化模组、数据分析概览、作品列表和订单；不读结算单详情，"+
			"不申请结算）：最近 %d 个月份、最多 %d 件作品，每个请求之间至少隔 1 秒，最多 %d 个请求。报告含收益金额，不要外发。按 Ctrl+C 可以中途停止。\n",
			*incomesMonths, *incomesItems, *maxRequests)
		return a.incomes(ctx, in, incomesOptions{months: *incomesMonths, items: *incomesItems}, *maxRequests, *dataDir)
	}
	if works.on {
		fmt.Fprintf(a.stderr, "开始作品与提审的只读核实（只发 GET，不修改任何东西）：每个请求之间至少隔 1 秒，最多 %d 个请求。按 Ctrl+C 可以中途停止。\n",
			*maxRequests)
		if *fileToken || *tokenOnly {
			fmt.Fprintln(a.stderr, "要上传凭证：会让网易签发几个上传凭证（不传文件、不改任何作品）。")
		}
		return a.works(ctx, in, worksOptions{ids: works.ids, only: *worksOnly, maxDetails: *worksMax, fileToken: *fileToken || *tokenOnly,
			tokenOnly: *tokenOnly, form: *formOnly, sync: *syncOnly, dlc: *dlcOnly, follow: *follow, marks: *marks, price: *price}, *maxRequests, *dataDir)
	}
	if len(dup) > 0 {
		fmt.Fprintf(a.stderr, "开始订单号重复的诊断（只读：只读取作品列表和订单，不修改任何东西）：%d 个作品、%d 段时间，每个请求之间至少隔 1 秒，最多 %d 个请求。按 Ctrl+C 可以中途停止。\n",
			len(dup), len(dupRanges), *maxRequests)
		return a.dupOrders(ctx, in, dup, dupRanges, *maxRequests, *dataDir)
	}
	fmt.Fprintln(a.stderr, "开始只读检查：只读取账号信息、作品列表、审核反馈、站内消息列表、首页新闻和公告、订单，不修改任何东西。")
	fmt.Fprintln(a.stderr, "站内消息只看列表，不会打开任何一封（打开会被网易标成已读）。")
	fmt.Fprintf(a.stderr, "每个请求之间至少隔 1 秒，最多 %d 个请求，大约需要一到两分钟。按 Ctrl+C 可以中途停止。\n", *maxRequests)

	report := a.newClient().Diagnose(ctx, in.session, netease.DiagnoseOptions{
		ItemIDs: items, Days: *days, MaxRequests: *maxRequests,
		Progress: a.progress, Input: in.describe, InputAge: in.age,
	})
	code = a.publish(report, *dataDir, "Cookie 模式")

	// 网易换了 Cookie：和平台一样把新的会话存下来，下次运行会用它（它比粘贴的 Cookie 新）。
	if in.session.Changed() {
		target := filepath.Join(*dataDir, sessionFileName)
		if err := a.saveSession(in.session, target); err != nil {
			fmt.Fprintln(a.stderr, "网易在检查中更新了 Cookie，但新的会话没能保存："+err.Error())
		} else {
			fmt.Fprintf(a.stdout, "网易在检查中更新了 Cookie，新的会话已保存到 %s（里面是登录凭据，不要发给别人）。\n", target)
		}
	}
	return code
}

// input 是 Cookie 模式的输入。
type input struct {
	session  *netease.Session
	path     string
	describe string        // 写进报告的说明（只有文件名，不带目录，免得带出电脑的用户名）
	age      time.Duration // 会话文件保存了多久（只对登录模式保存的会话有意义）
}

func (a *app) loadInput(dataDir, cookieFile, sessionFile string) (*input, int) {
	switch {
	case cookieFile != "":
		return a.readCookie(cookieFile)
	case sessionFile != "":
		return a.readSession(sessionFile)
	}
	cookiePath := filepath.Join(dataDir, cookieFileName)
	sessionPath := filepath.Join(dataDir, sessionFileName)
	ci, cErr := os.Stat(cookiePath)
	si, sErr := os.Stat(sessionPath)
	switch {
	case cErr == nil && sErr == nil:
		// 两个都有时用新的那个：多半是后来又粘贴了一次，或者后来又用登录模式登录了一次。
		if si.ModTime().After(ci.ModTime()) {
			fmt.Fprintf(a.stderr, "%s 和 %s 都在，用较新的 %s（可以用 --cookie-file 或 --session 指定）。\n", cookiePath, sessionPath, sessionPath)
			return a.readSession(sessionPath)
		}
		fmt.Fprintf(a.stderr, "%s 和 %s 都在，用较新的 %s（可以用 --cookie-file 或 --session 指定）。\n", cookiePath, sessionPath, cookiePath)
		return a.readCookie(cookiePath)
	case cErr == nil:
		return a.readCookie(cookiePath)
	case sErr == nil:
		return a.readSession(sessionPath)
	}
	fmt.Fprintf(a.stderr, missingInputText, cookiePath, sessionPath, cookiePath)
	return nil, exitUsage
}

const missingInputText = `没有找到输入文件。

Cookie 模式需要下面两个文件中的一个：
  %s    从浏览器复制的 Cookie（步骤见下）
  %s  登录模式保存的会话（运行 neprobe login 生成）

怎么复制 Cookie：
  1. 用 Chrome 或 Edge 打开 https://mcdev.webapp.163.com/ 并登录开发者平台；
  2. 按 F12 打开开发者工具，切到“网络”（Network）标签，再按 F5 刷新页面；
  3. 在请求列表里点一个发往 mc-launcher.webapp.163.com 的请求（比如名字是 me 的那个）；
  4. 在右边“标头”（Headers）里找到“请求标头”（Request Headers）下面的 Cookie 一行，右键“复制值”；
  5. 新建文本文件 %s，把复制的内容粘贴进去保存。

运行 neprobe --help 看完整说明。
`

func (a *app) readCookie(path string) (*input, int) {
	data, err := readLimited(path, maxCookieFile)
	if err != nil {
		fmt.Fprintf(a.stderr, "读不了 %s：%s\n", path, fileProblem(err))
		return nil, exitUsage
	}
	s, err := netease.SessionFromCookieHeader(strings.TrimSpace(stripBOM(string(data))))
	if err != nil {
		// 这里的错误信息不含粘贴的内容。
		fmt.Fprintf(a.stderr, "%s 里的内容不对：%s。\n请按 neprobe --help 里的步骤，从浏览器“网络”面板复制发往 mc-launcher.webapp.163.com 的请求的 Cookie 整串。\n", path, err)
		return nil, exitUsage
	}
	return &input{session: s, path: path, describe: "从浏览器复制的 Cookie（" + filepath.Base(path) + "）"}, exitOK
}

func (a *app) readSession(path string) (*input, int) {
	data, err := readLimited(path, maxSessionFile)
	if err != nil {
		fmt.Fprintf(a.stderr, "读不了 %s：%s\n", path, fileProblem(err))
		return nil, exitUsage
	}
	var s netease.Session
	if err := json.Unmarshal(bytes.TrimPrefix(data, []byte("\ufeff")), &s); err != nil {
		fmt.Fprintf(a.stderr, "%s 不是登录模式保存的会话：%s。可以删掉它重新运行 neprobe login。\n", path, err)
		return nil, exitUsage
	}
	in := &input{session: &s, path: path, describe: "登录模式保存的会话（" + filepath.Base(path) + "）"}
	if fi, err := os.Stat(path); err == nil {
		in.age = a.now().Sub(fi.ModTime())
	}
	return in, exitOK
}

func (a *app) progress(n int, what string) {
	fmt.Fprintf(a.stderr, "  [%d] %s\n", n, what)
}

// ───────────────────────── 登录模式 ─────────────────────────

func (a *app) login(ctx context.Context, args []string) int {
	fs := a.newFlags("neprobe login")
	email := fs.String("email", "", "")
	passwordFile := fs.String("password-file", "", "")
	passwordEnv := fs.String("password-env", defaultPassEnv, "")
	dataDir := fs.String("data", defaultDataDir, "")
	captchaTimeout := fs.Duration("captcha-timeout", 5*time.Minute, "")
	if ok, code := a.parseFlags(fs, args); !ok {
		return code
	}
	*email = strings.TrimSpace(*email)
	switch {
	case *email == "":
		fmt.Fprintln(a.stderr, "登录模式要用 --email 给出开发者账号的邮箱，例如：neprobe login --email 你的邮箱")
		return exitUsage
	case !strings.Contains(*email, "@"):
		fmt.Fprintln(a.stderr, "--email 应该是完整的邮箱地址（带 @）。")
		return exitUsage
	case *captchaTimeout < 10*time.Second || *captchaTimeout > 30*time.Minute:
		fmt.Fprintln(a.stderr, "--captcha-timeout 要在 10s 到 30m 之间。")
		return exitUsage
	}
	password, fromFile, code := a.readPassword(*dataDir, *passwordFile, *passwordEnv)
	if code != exitOK {
		return code
	}
	if a.captchaTimeout > 0 {
		*captchaTimeout = a.captchaTimeout
	}

	sessionPath := filepath.Join(*dataDir, sessionFileName)
	var device *netease.Session
	if data, err := readLimited(sessionPath, maxSessionFile); err == nil {
		var s netease.Session
		if json.Unmarshal(bytes.TrimPrefix(data, []byte("\ufeff")), &s) == nil {
			device = &s
			fmt.Fprintf(a.stderr, "找到上次保存的会话 %s：和平台一样，带上里面的设备 Cookie（旧的登录 Cookie 不带）。\n", sessionPath)
		}
	}

	fmt.Fprintln(a.stderr, "开始登录（和平台用的是同一套登录流程）……")
	var srv *captchaServer
	defer func() {
		if srv != nil {
			srv.Close()
		}
	}()
	captcha := func(ctx context.Context, kind, id string, round int) (string, error) {
		if srv == nil {
			s, err := startCaptchaServer(*captchaTimeout)
			if err != nil {
				return "", err
			}
			srv = s
		}
		return srv.Ask(ctx, kind, id, round, func(url string) {
			fmt.Fprintln(a.stderr)
			fmt.Fprintf(a.stderr, "网易要求先过一道%s（第 %d 次）。请用浏览器打开下面的地址完成验证（只有这台电脑能打开，%s 内有效）：\n", kindName(kind), round, waitText(*captchaTimeout))
			fmt.Fprintln(a.stderr, "    "+url)
			fmt.Fprintln(a.stderr, "完成后回到这里，工具会自动继续。")
			if round > 1 {
				fmt.Fprintln(a.stderr, "（如果浏览器里还开着上一次的页面，请刷新它。）")
			}
			if a.onCaptchaPage != nil {
				a.onCaptchaPage(url)
			}
		})
	}

	report, sess := a.newClient().DiagnoseLogin(ctx, netease.LoginProbe{
		Email: *email, Password: password, Device: device, Captcha: captcha, Progress: a.progress,
	})
	if srv != nil {
		srv.Close()
		srv = nil
	}
	code = a.publish(report, *dataDir, "登录模式")
	if sess != nil {
		if err := a.saveSession(sess, sessionPath); err != nil {
			fmt.Fprintln(a.stderr, "登录成功了，但会话没能保存："+err.Error())
			code = exitError
		} else {
			fmt.Fprintf(a.stdout, "登录得到的会话已保存到 %s（里面是登录凭据，不要发给任何人）。现在可以直接运行 neprobe 做 Cookie 模式的检查。\n", sessionPath)
		}
	}
	if fromFile != "" {
		fmt.Fprintf(a.stdout, "提醒：密码文件 %s 用完请删掉。\n", fromFile)
	}
	return code
}

// readPassword 按 --password-file、环境变量、data 下的默认文件的顺序找密码。fromFile 是读的文件（用完提醒删掉）。
func (a *app) readPassword(dataDir, file, env string) (password, fromFile string, code int) {
	read := func(path string) (string, string, int) {
		data, err := readLimited(path, maxPasswordFile)
		if err != nil {
			fmt.Fprintf(a.stderr, "读不了密码文件 %s：%s\n", path, fileProblem(err))
			return "", "", exitUsage
		}
		// 只去掉文件开头的 BOM 和末尾的换行：密码里的空格要保留。
		pw := strings.TrimRight(stripBOM(string(data)), "\r\n")
		if pw == "" || strings.ContainsAny(pw, "\r\n") {
			fmt.Fprintf(a.stderr, "密码文件 %s 里应该只有一行密码。\n", path)
			return "", "", exitUsage
		}
		return pw, path, exitOK
	}
	if file != "" {
		return read(file)
	}
	if env != "" {
		if pw := a.getenv(env); pw != "" {
			return pw, "", exitOK
		}
	}
	def := filepath.Join(dataDir, passwordFileName)
	if _, err := os.Stat(def); err == nil {
		return read(def)
	}
	fmt.Fprintf(a.stderr, `没有找到密码。为了安全，密码不能写在命令行参数里，请用下面一种方式给出：
  1. 新建文本文件 %s，里面只写密码这一行，运行完删掉它；
  2. 或者在同一个 PowerShell 窗口里先运行  $env:%s = Read-Host  ，回车后输入密码再回车
     （输入时屏幕上看得见，但不会记进命令历史），然后再运行 neprobe login。
`, def, env)
	return "", "", exitUsage
}

// ───────────────────────── 输出 ─────────────────────────

// publish 把报告加上开头的说明，打印到终端并存进数据目录。
func (a *app) publish(r *netease.DiagnoseReport, dataDir, modeName string) int {
	now := a.now().In(bjtime.Zone)
	var b strings.Builder
	b.WriteString("网易开发者平台协议探测报告（" + modeName + "）\n")
	b.WriteString("生成时间：" + now.Format("2006-01-02 15:04:05") + "（北京时间）\n")
	b.WriteString("工具版本：" + versionText() + "\n")
	b.WriteString("本报告不含 Cookie、密码、买家信息，可以直接发给开发方。\n")
	b.WriteString("站内消息、公告只报数量、类别和格式，不含标题、正文和编号。\n")
	b.WriteString("（各节标题后面的〔6.x〕是开发方对照用的编号，可以不管。）\n")
	b.WriteString(r.Text())
	return a.saveReport(b.String(), dataDir, string(r.Mode))
}

// saveReport 把报告打印到终端，并存成数据目录里的 neprobe-<kind>-日期-时间.txt。kind 是 dup-orders、works 时在前面加上
// 报告的开头（诊断自己的报告不带）。
func (a *app) saveReport(text, dataDir, kind string) int {
	now := a.now().In(bjtime.Zone)
	title, note := "", ""
	switch kind {
	case "promotions":
		title, note = "推广位申请与资格", "只读汇总，不含账号、作品名称、编号、文案和素材地址。"
	case "dup-orders":
		title, note = "订单号重复的诊断", "本报告不含 Cookie、密码、订单号、买家信息、作品名，可以直接发给开发方。"
	case "works":
		title, note = "作品与提审的只读核实", "本报告不含 Cookie、密码、作品名、意见原文、地址、模组码、账号标识（作品 ID 只留前后 4 位；时间照原值写），可以直接发给开发方。"
	case "incomes":
		title, note = "收益预估的核实", "本报告含收益金额（负责人自己的账号），只给主会话看，不要外发。不含 Cookie、密码、银行卡号、真实姓名、手机号、"+
			"订单号、作品名（作品 ID 只留前后 4 位）。"
	default:
		if step, ok := strings.CutPrefix(kind, "write-"); ok {
			title, note = "写探测："+step, "这是对网易做了写操作（或者打算做而没做）的记录，见下一行。"
		}
	}
	if title != "" {
		var b strings.Builder
		b.WriteString("网易开发者平台协议探测报告（" + title + "）\n")
		b.WriteString("生成时间：" + now.Format("2006-01-02 15:04:05") + "（北京时间）\n")
		b.WriteString("工具版本：" + versionText() + "\n")
		b.WriteString(note + "\n")
		b.WriteString(text)
		text = b.String()
	}
	fmt.Fprintln(a.stdout)
	fmt.Fprint(a.stdout, text)

	name := fmt.Sprintf("neprobe-%s-%s.txt", kind, now.Format("20060102-150405"))
	path := filepath.Join(dataDir, name)
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		fmt.Fprintln(a.stderr, "报告没能保存（建不了数据目录）："+fileProblem(err))
		return exitError
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		fmt.Fprintln(a.stderr, "报告没能保存："+fileProblem(err))
		return exitError
	}
	fmt.Fprintln(a.stdout)
	fmt.Fprintf(a.stdout, "报告已保存到 %s。请把这个文件发给开发方（data 文件夹里的其他文件都不要发）。\n", path)
	return exitOK
}

func versionText() string {
	v := "neprobe " + toolVersion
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

// saveSession 把会话存成 JSON：先写临时文件、收紧权限，再换掉旧文件。终端里不显示内容。
func (a *app) saveSession(s *netease.Session, path string) error {
	data, err := json.Marshal(s)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return errors.New(fileProblem(err))
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".netease-session-*.tmp")
	if err != nil {
		return errors.New(fileProblem(err))
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName) // 换名成功后这里什么也删不掉
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return errors.New(fileProblem(err))
	}
	if err := tmp.Close(); err != nil {
		return errors.New(fileProblem(err))
	}
	if err := a.restrict(tmpName); err != nil {
		fmt.Fprintln(a.stderr, "提示：没能把会话文件的权限收紧到只有你自己能读（"+err.Error()+"）。请不要把 data 文件夹共享给别人。")
	}
	if err := os.Rename(tmpName, path); err != nil {
		return errors.New(fileProblem(err))
	}
	return nil
}

// restrictToOwner 让文件只有当前用户能读写：Windows 上用系统自带的 icacls 去掉继承来的权限、只给自己；
// 其他系统 chmod 600。icacls 在机器很忙时（安全软件扫描新文件、并行跑很多测试）偶尔要等很久：每次最多等 30 秒，
// 没成功再试一次。
func restrictToOwner(path string) error {
	if runtime.GOOS != "windows" {
		return os.Chmod(path, 0o600)
	}
	u, err := user.Current()
	if err != nil {
		return err
	}
	for attempt := 0; ; attempt++ {
		err := icacls(path, u.Uid)
		if err == nil || attempt == 1 {
			return err
		}
	}
}

func icacls(path, sid string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	// Windows 上 user.Current().Uid 是 SID；“*SID”的写法不受用户名里的空格、中文影响。
	cmd := exec.CommandContext(ctx, "icacls", path, "/inheritance:r", "/grant:r", "*"+sid+":F")
	if out, err := cmd.CombinedOutput(); err != nil {
		_ = out // icacls 的输出是本机编码的文字，不往外带
		return errors.New("icacls 没有成功")
	}
	return nil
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

// fileProblem 把文件错误说成一句中文（不带完整路径：路径里可能有电脑的用户名）。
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

func stripBOM(s string) string { return strings.TrimPrefix(s, "\ufeff") }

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

const usageText = `neprobe：网易开发者平台协议探测工具（一次性使用）

它用你自己的开发者账号，对网易我的世界开发者平台做一遍检查，生成一份报告发给开发方，
用来核对平台访问网易的方式对不对。报告里只有数量、是否、字段名和类型、网易的状态代号，
不含 Cookie、密码、买家信息、订单号、作品名、昵称，也不含站内消息和公告的标题、正文，
可以直接发出去。

请在仓库根目录（克隆下来的那个目录）里运行，文件都放在 data 文件夹（不会被提交）。

一、Cookie 模式（只读检查，推荐先做这个）

    neprobe
    neprobe --item 作品ID --days 60

  需要 data\netease-cookie.txt（从浏览器复制的 Cookie），或者登录模式保存的 data\netease-session.json；
  两个都有时用较新的那个。怎么复制 Cookie：
    1. 用 Chrome 或 Edge 打开 https://mcdev.webapp.163.com/ 并登录开发者平台；
    2. 按 F12 打开开发者工具，切到“网络”（Network）标签，再按 F5 刷新页面；
    3. 在请求列表里点一个发往 mc-launcher.webapp.163.com 的请求（比如名字是 me 的那个）；
    4. 在右边“标头”（Headers）的“请求标头”（Request Headers）里找到 Cookie 一行，右键“复制值”；
    5. 新建文本文件 data\netease-cookie.txt，把复制的内容粘贴进去保存。

  只读：只看账号信息、作品列表、几个作品的审核反馈、站内消息的列表（不打开任何一封，不会把消息
  标成已读）、首页新闻和公告、订单，不改任何东西；每个请求之间至少隔 1 秒，总数有上限，一般一到两
  分钟跑完。网易如果在检查中换了 Cookie，新的会话会存到 data\netease-session.json。

  参数：
    --item 作品ID        指定要查订单的作品（可以写多次，最多 3 个）；不写就自动挑
    --days 天数          查最近多少天的订单，默认 30（1～366）
    --max-requests 个数  最多发多少个请求，默认 60（5～200）
    --cookie-file 文件   指定 Cookie 文件
    --session 文件       指定会话文件
    --data 文件夹        数据文件夹，默认 data

二、登录模式（验证邮箱密码登录的全过程）

    neprobe login --email 你的邮箱

  为了安全，密码不能写在命令行里。请任选一种：
    1. 新建文本文件 data\netease-password.txt，里面只写密码这一行，运行完删掉它；
    2. 或者在同一个 PowerShell 窗口里先运行  $env:NEPROBE_PASSWORD = Read-Host  ，回车后输入密码再回车
       （输入时屏幕上看得见，但不会记进命令历史），然后再运行 neprobe login。

  如果网易要求验证码，工具会在这台电脑上开一个临时页面（地址形如 http://127.0.0.1:端口/），
  请用浏览器打开它完成验证，结果会自动交回工具；5 分钟内没完成就放弃。登录成功后，会话存到
  data\netease-session.json，之后直接运行 neprobe 就会用它做 Cookie 模式的检查。

  参数：
    --email 邮箱             开发者账号的邮箱（必填）
    --password-file 文件     指定密码文件
    --password-env 变量名    指定放密码的环境变量，默认 NEPROBE_PASSWORD
    --captcha-timeout 时长   等验证码的时间，默认 5m
    --data 文件夹            数据文件夹，默认 data

三、订单号重复的诊断（只读）

    neprobe --dup-orders 作品ID[,作品ID…]
    neprobe --dup-orders 作品ID --days 60
    neprobe --dup-orders 作品ID --range 2026-10-09~2026-11-04 --range 2026-11-05~

  平台拉流水时按订单号加付费类型认一行订单：同一个身份出现了不止一条、内容又不一样会整次作废，
  内容一样的并成一条、只算一次；和网易说的总数比的是行数。这个诊断照平台的办法把指定作品一段时间
  的订单原样取回，逐个键比较重复的几行，并把网易给的总数、钻石合计和几种算法对照，看清楚差在哪。
  输入文件同 Cookie 模式；只读取作品列表和订单，不改任何东西。
  报告里不写订单号、买家编号、昵称的原值（写报告里才有意义的代号），长串只写长度。

  参数：
    --dup-orders 作品ID  要诊断的作品（几个用逗号分开，最多 10 个）；手机版、电脑版里有它的都查
    --days 天数          查最近多少天，默认 35（1～366）
    --range 开始~结束    改成查这一段（北京日期，含两端；结束日期不写就是到今天）；可以写多次（最多 3 段），
                         每段各取一遍、最后对照；和 --days 只能用一个
    --max-requests 个数  最多发多少个请求，默认 60（5～200）；作品多、时间长时请放大

四、作品、提审与推广位的只读核实（只读，只发 GET）

    neprobe --works
    neprobe --works --file-token
    neprobe --works 作品ID[,作品ID…]
    neprobe --works --works-only
    neprobe --works --file-token-only
    neprobe --works --works-form
    neprobe --works --works-sync
    neprobe --works --works-dlc
    neprobe --works 作品ID[,作品ID…] --works-dlc [--follow]
    neprobe --works 作品ID --works-marks
    neprobe --works 作品ID[,作品ID…] --works-price

  给二期（组件上传与提审）定做法用。只发 GET，不改任何东西。报告分十节：
    一、作品列表里的字段：status、item_real_status、sync_pc_flag 的交叉计数，提审、上架相关字段的写法和分布，
        冷却线索（repeat_apply_review_time 减各个时间的差），first_online_time 和 online_time 的对照；
    二、作品详情：每段每种状态、从未上架的、同步和独立的电脑版各挑 1 件，看字段、类型、时间写法、资源包和图位；
    三、表单配置（items/mc_consts，两种写法）；四、定价档位和排队提示的设置；五、账号的权限字段（users/me）；
    六、默认标签（item-tag/）；七、被驳回的电脑版作品的审核反馈的形状；
    八、上传凭证（filepicker/file_token）：加了 --file-token 才做。这一步会让网易签发上传凭证，但不传文件、
        不改任何作品；凭证全文和签名不写进报告；
    九、前置、DLC 的搜索接口：这次不做；
    十、审核轮次的线索：每件作品写出列表、详情里和审核有关的时间的原值、更新记录（change_log）、审核反馈的条数
        和每条的时间；末尾每件一行“指纹”，在再提审一次的前后各跑一次、比这几行。
  最后一节“给二期的结论”。输入文件同 Cookie 模式。报告里不写作品名、意见原文、地址（只写主机）、模组码、
  关联的作品 ID、账号标识、上传凭证；作品 ID 只留前后 4 位；时间照原值写；表单配置、设置是公开配置，照写。

  参数：
    --works [作品ID,…]   开这项检查；后面跟作品 ID（几个用逗号分开，最多 10 个）就只查这些（第二节、第十节），
                         不跟就自动挑（第十节挑列表里 reject、reviewing、preparing、accept 的，最多 6 件）
    --works-max 件数     第二节最多查几件的详情，默认 12（1～20）
    --file-token         做第八节：要上传凭证（file_type 取 image、video、zip_package 和第三节里的别的 fp_type，
                         最多再 3 种；secure 各取 true、false）
    --works-only         只做第十节：请求数 = 2（两个段的作品列表）+ 每件作品 2 个（详情、审核反馈）
    --file-token-only    只做第八节：先读一次表单配置取 fp_type，再要凭证（约 9 个请求）；凭证里的大小与类型限制照写，
                         凭证全文、签名、uid 不写
    --works-form         只做资料表单要的几样：两个段的作品列表、表单配置、两项设置、默认标签，和手机版 add-ons
                         （pri_type 2）作品的详情（在架的、驳回的、待提交的各一件），约 9 个请求
    --works-sync         只做同步生成电脑版那一节（只读）：两个段的作品列表、手机版 sync_pc_flag 为 true 的 add-ons
                         作品详情最多 2 件（在架的优先）、电脑版那边对应的作品详情、表单配置；不超过 7 个请求
    --works-dlc          只做前置组件与主包 / 副包那一节（只读）：手机版作品列表、最近建的 add-ons 最多 10 件和前置模组
                         （pri_type 9）最多 2 件的详情、两种候选搜索（查询词「前置」）；不超过 15 个请求。
                         --works 后面跟了作品 ID 时改成只读这几件（最多 11 件）的主包 / 副包：dlc_info 各键（编号只留前后 4 位、
                         名字只写字数）、online_dlc_id、列表行的 status / pri_type、prerequisite_items 的个数、各件的名单是否
                         逐项一致；不超过 12 个请求（作品列表 1 + 详情）
    --follow             （只和 --works 作品ID --works-dlc 一起用）顺着读到的 master、slave_list、online_dlc_id 再读，
                         总数仍不超过 12 个
    --works-marks        （只和 --works 一个作品ID 一起用）只读这件里认新作品要用的值，只写指纹 = SHA-256(原文) 的前 16 位
                         十六进制（md5 先转小写，地址原样整串）：res[] 的 res_info / cdn_info 的 res_md5、res_size、res_name 的字数；
                         channel[] 的 channel_url；video_info_list[] 的 url、cover；corp_proof_image 和顶层别的像地址的键；
                         info 里 <img> 的 src。地址另写主机、扩展名、查询串的参数名。不超过 3 个请求（作品列表 1 + 详情 1）
    --works-price        （只和 --works 作品ID[,…] 一起用，最多 6 件）只读改价要看的键，照写原值与 JSON 类型：列表行的 status、
                         item_real_status、pri_type、sync_pc_flag、appoint_online_time；详情的 price_type、price、price_rank、
                         discount（每段的键、起止、折扣值）、discount_activity_status、is_in_promotion_application、
                         other_channel_price、channel_price_rank、名字里含 price / discount / promotion / activity / channel 的顶层键、
                         first_online_time、online_time、item_version；定价设置的档位表、adjust_price_tip、改价冷却；末尾小结。
                         作品名、地址、编号照旧脱敏。不超过 10 个请求（作品列表 1 + 每件详情 1 + 定价设置 1）
    --max-requests 个数  最多发多少个请求，默认 60（5～200）

  请求数：不加 --file-token 时最多约 2 + 12（详情）+ 2 + 2 + 1 + 1 + 1 + 12（第十节；前面取过的详情不重取）= 33 个；
  加 --file-token 再多 2 ×（3 + 最多 3）= 最多 12 个。

  单独核对推广位

    neprobe --promotions
    neprobe --promotions --session data/netease-session.json

  核对手机版资源中心的展示周、组件资格、账号限制、近期提示配置，以及手机版和电脑版的普通申请记录。
  只发 GET，不取上传凭证。报告只含展示日期、资格提示和各项计数。不能和 --works 等步骤合用。

五、收益预估的核实（只读，只发 GET；报告含收益金额，不要外发）

    neprobe --incomes
    neprobe --incomes --incomes-months 4 --max-requests 600

  给"收益预估"取真实数据：读网易的结算单列表（手机版、电脑版）、账号类型（users/me 只取 pay_type 和三个收益数）、
  激励金明细、商品化模组概况、数据分析概览；再对最近几个已有结算单的月份（只算手机版），用订单接口取每件作品这一期的
  订单，按参考实现的模型（生态费 30%、作品分档、分成返还、模组激励、流水激励、劳务报酬税）算税前收益，和结算单的
  income、tax、total_diamond 比，并反推实际生态费率（三种算法）。不读结算单详情（里面有银行卡号、真实姓名），不申请结算。
  报告存在本机、含收益金额，只给开发方的主会话看；结算单编号、银行卡、姓名、手机、邮箱、订单号、作品名不写。

  参数：
    --incomes                开这项核实
    --incomes-months 个数    算最近几个已有结算单的月份，默认 2（1～4）
    --incomes-items 件数     每个月份最多算几件作品，默认 100（1～200）；跳过从未上架的和前置模组
    --max-requests 个数      最多发多少个请求，加了 --incomes 时默认 300（5～600）

  请求数：前面几样约 7 个（不带尾斜杠的回 308 时多 1 个），订单是大头：月份数 × 作品数，每件作品每个月份至少 1 个，
  截断或回复太大时会多；开始时会在窗口里先估一个数。到上限就停，报告里写明算到哪。

六、写探测（会改网易上的东西：每一步都要主会话先告诉负责人、负责人点头才跑）

  规矩：
    - 每次只做一个步骤，必须带 --confirm 同一个步骤名；不带或对不上只打印"将要做什么"，一个请求都不发。
    - --dry-run 把将要发的每个请求（方法、主机、路径、查询串、请求头的名字、正文）列出来，一个请求都不发；
      先跑它，把要做的事告诉负责人，再真跑。
    - 写请求从不重试。超时、断线、3xx、5xx、回复不是 JSON 算"结果不明"：立刻停下落盘，之后的写步骤一律拒绝，
      直到用只读的 find / status 核对、主会话加 --confirm 确认。未登录不自动重登重发。
    - 请求之间至少隔 2 秒，一次运行最多 --max-requests 个（默认 20，1～40）。
    - 只碰状态文件 data\neprobe-write-state.json 里登记的测试作品：main（原来那一件）、master（测试主包）、slave2（第二件
      测试副包），--work 选哪一件，缺省 main；删除只在 init 时。dlc_info 里的主包只能是登记的测试主包，名单里只能是登记的
      测试作品——写死的检查，对不上的一个请求都不发。
      不调上架、预约上架、改价、加急、催审、弱下架、申请结算。测试作品永远不上架；提审之后要撤回。
    - 状态文件里有回执、回复的原文，只在本机，不要外发。报告不写凭证、签名、Cookie、回执原文，地址只写主机，
      作品 ID 只留前后 4 位。

    neprobe --write 步骤 --dry-run
    neprobe --write 步骤 --confirm 步骤

  步骤（括号里是最多几个请求）：
    files（12）                W0：只传文件服务器，不动作品：16×16 PNG 带与不带 Accept 各一次，几 KB 的 zip
                               secure=true、false 各一次，每次传完不带 Cookie 试取一次
    create（12）               新建免费的手机版 add-ons 测试作品；--body lean（默认，精简正文）或 full（照网页示例的全量默认值）
    find（1，只读）            按测试作品名在列表里找；新建结果不明时用，--confirm find 把结果记进状态
    status（3，只读）          测试作品的列表行、详情、审核反馈；--confirm status 解除上一次的"结果不明"
    update-info（3）           只改详情里的一句话（整份往返）
    update-package（5）        换一个新的行为包；--keep-res-id：add_version false、保留 res_id
                               （update-info、update-package、body-rewrite、bad-request 都认 --drop-keys a,b,c：整份往返时
                               另外去掉这些顶层键；dlc_info 默认就去掉）
    body-rewrite（5）          换包，回执的 body 换一种写法，看要不要逐字一致
    bad-request（2）           故意提交带 <b> 的详情，记错误的形状
    apply-review（8）          提审（is_check_apply false），之后每 20 秒看一次状态；要求排队确认时停下
    apply-review-confirm（8）  上一步要求排队确认后，带 is_check_apply true 再发
    cancel-review（3）         撤回提审（preparing / reviewing 时）
    self-test（8）             免机审自测；cancel-self-test（3）取消自测
    delete（3）                删除测试作品（init 时）；--work master 时先读测试主包（4），名下还挂着副包就不删
    （上面的步骤都认 --work main|master|slave2，缺省 main。）

  主包 / 副包（b84：先拿测试作品试清楚 dlc_info 的写法）：
    create --work master（12）            建测试主包"接口测试主包 请忽略 MMDD"（一件普通的 add-ons）
    create --work slave2 [--with-dlc [--shape no-list|full|self-only]]（12；--with-dlc 15）
                                          建第二件测试副包"接口测试副包二 请忽略 MMDD"；--with-dlc 时新建的正文里直接带
                                          副包的 dlc_info（缺省 no-list），先读、发完再读测试主包和 main
    dlc-attach --work main|slave2 --shape no-list|full|self-only（6）
                                          整份往返更新，dlc_info 换成副包：no-list 只带 dlc_switch、dlc_type、master；
                                          full 另带测试主包此刻的名单去掉自己再加上自己；self-only 的名单只有自己
    dlc-keep --work main|slave2 --mode keep|drop（6）
                                          已经是测试主包副包的那件只改详情里一句话，dlc_info 原样带回（keep）或去掉（drop）
    dlc-detach --work main|slave2 --shape asis|null|drop-lists（6）
                                          改回不设：dlc_switch false、dlc_type "off"，master 与 slave_list 原样 / 置 null / 去掉
    status --all（4，只读）               登记的几件都读一遍：列表行、详情里的 dlc_info、online_dlc_id、item_version
    这几步发完都读测试主包和登记的每件副包，报告写各自的 dlc_info、online_dlc_id，明说测试主包名下原来的副包还在不在；
    被网易拒绝时 status、msg、errors 的原文照写。

  报告存成 data\neprobe-write-步骤-日期-时间.txt，开头写这次做了哪些写操作。

七、经中转（任何模式都可以加，默认直连）

    set ARRIS_NETEASE_RELAY=10.8.0.1:8443
    neprobe --via-relay
    neprobe --via-relay --write 步骤 --confirm 步骤

  开发者平台接口、登录服务（mc-launcher.webapp.163.com、dl.reg.163.com、mcdev.webapp.163.com）的连接拨到中转地址，
  TLS 照常和真实主机握手（中转看不到 Cookie）；文件服务器照样直连。中转连不上就是失败，不改走直连。
  ARRIS_NETEASE_RELAY 只能是 IP:端口，IP 只能是内网或隧道地址；没设或不对时一个请求都不发。

报告：打印在窗口里，同时存成 data\neprobe-cookie-日期-时间.txt、data\neprobe-login-日期-时间.txt、
data\neprobe-dup-orders-日期-时间.txt、data\neprobe-works-日期-时间.txt、data\neprobe-incomes-日期-时间.txt 或
data\neprobe-write-步骤-日期-时间.txt。
除了 neprobe-incomes（含收益金额，只给开发方的主会话看）都可以直接发给开发方。

不要发给任何人：data\netease-cookie.txt、data\netease-session.json、data\netease-password.txt
（里面是你的登录凭据或密码）。用完可以把它们删掉。
`
