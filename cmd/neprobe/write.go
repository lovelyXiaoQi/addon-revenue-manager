package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"arris/internal/bjtime"
	"arris/internal/netease"
)

// ───────────────────────── 写探测（--write）─────────────────────────
//
// 二期"往网易传、提审"的写接口在真机上一条都没验证过（核实项 W0、W1）。负责人
// 同意做两项：W0 只往文件服务器传两个小测试文件；W1 新建一件免费的手机版测试作品、测完删掉。规矩比只读探测严得多：
//
//   - 默认什么都不写：--write <步骤> 每次只做一个步骤，必须同时带 --confirm <同一个步骤>；不带或对不上只打印"将要做什么"。
//   - --dry-run 把将要发的每个请求（方法、主机、路径、查询串、请求头的名字、正文）列出来，一个请求都不发；真跑时记下的请求
//     和它一模一样（同一段代码走两遍，只是演练时不发；靠前面回复才知道的值写成"第 N 个请求的……"）。
//   - 写请求从不重试：超时、断线、3xx、5xx、回复不是 JSON 记成"结果不明"，立刻停下落盘，之后的写步骤一律拒绝，直到用只读的
//     步骤核对、主会话加 --confirm 确认（新建不明用 find，别的用 status）。未登录不重登重发。
//   - 请求之间至少隔 2 秒，一次运行最多 --max-requests 个（默认 20）；每个步骤开工前先比它最多要发几个。
//   - 状态落盘 data\neprobe-write-state.json（本机私有：回执、回复原文照存）；新建拿到作品 ID 立刻落盘再做别的。
//   - 只碰状态文件里登记的测试作品（0.8.5 起可以有三件，按角色：main 是原来那一件，master 是测试主包，slave2 是第二件测试
//     副包；--work 选哪一件，缺省 main）：路径里的作品 ID 只从状态文件来，没有"对任意作品 ID 写"的入口；网易那边的路径另有
//     白名单（netease.ProbeWriteAllowed：上架、改价这些不在里面）。删除只在 init 时。
//   - 主包 / 副包（write_dlc.go）：正文里 dlc_info.master.item_id 只能是状态文件里登记为 master 的那一件，slave_list、
//     online_dlc_id、relate_item_id 里只能是登记的测试作品——netease.CheckProbeDLC 写死的检查，对不上的一个字节都不发。
//   - 报告 data\neprobe-write-<步骤>-日期-时间.txt：开头写这次做了哪些写操作；凭证、签名、Cookie、回执原文不写，地址只写主机，
//     作品 ID 只留前后 4 位；网易的报错文案照写。

const (
	writeStateName   = "neprobe-write-state.json"
	writeMinInterval = 2 * time.Second
	writeDefaultMax  = 20
	writeMaxLimit    = 40
	writePollEvery   = 20 * time.Second
	writePolls       = 6
	maxWriteState    = 16 << 20
	writeAPIHost     = "mc-launcher.webapp.163.com"
)

// 测试作品在状态文件里的情况。
const (
	itemNone    = "none"    // 还没建（或者核对过：上一次新建没有建成）
	itemUnknown = "unknown" // 新建的结果不明：要用 find 核对
	itemCreated = "created" // 建成了，ID 在 item_id
	itemDeleted = "deleted" // 删掉了
)

// 测试作品的角色（--work）。
const (
	roleMain   = "main"   // 0.8.0 建的那一件（旧状态文件里唯一的那件）
	roleMaster = "master" // 测试主包
	roleSlave2 = "slave2" // 第二件测试副包
)

var workRoles = []string{roleMain, roleMaster, roleSlave2}

// roleLabel 是报告、路径里的叫法。
func roleLabel(role string) string {
	switch role {
	case roleMaster:
		return "测试主包"
	case roleSlave2:
		return "测试副包二"
	}
	return "测试作品"
}

// writeStep 是写探测的一个步骤。
type writeStep struct {
	name   string
	write  bool                       // 会发写请求（文件服务器的上传也算）：真跑要 --confirm
	maxReq int                        // 最多发几个请求
	budget func(opt writeOptions) int // 按参数算最多发几个请求（nil 用 maxReq）
	what   string
	guard  func(st *writeState, opt writeOptions) string // 状态不对时的理由（空 = 可以做）
	run    func(ctx context.Context, x *writeRun)
}

// writeOptions 是 --write 的参数。
type writeOptions struct {
	confirm   string
	dry       bool
	body      string   // create：lean / full
	keepResID bool     // update-package：add_version false、保留 res_id
	dropKeys  []string // 更新类步骤：整份往返时另外去掉的顶层键（--drop-keys）
	work      string   // --work：main / master / slave2
	shape     string   // --shape：dlc-attach、create --with-dlc 的 no-list / full / self-only；dlc-detach 的 asis / null / drop-lists
	mode      string   // --mode：dlc-keep 的 keep / drop
	withDLC   bool     // --with-dlc：create --work slave2 时正文里直接带副包的 dlc_info
	all       bool     // --all：status 把登记的几件都读一遍
}

// maxRequests 是这一步按参数最多发几个请求。
func (s *writeStep) maxRequests(opt writeOptions) int {
	if s.budget != nil {
		return s.budget(opt)
	}
	return s.maxReq
}

// ───── 状态文件 ─────

// workState 是一件测试作品在状态文件里的情况。
type workState struct {
	Item         string `json:"item"`
	ItemID       string `json:"item_id,omitempty"`
	TestName     string `json:"test_name,omitempty"`
	PackUUID     string `json:"pack_uuid,omitempty"`
	ModuleUUID   string `json:"module_uuid,omitempty"`
	PackPatch    int    `json:"pack_patch,omitempty"`
	QueueConfirm bool   `json:"queue_confirm,omitempty"` // 提审的回复要求排队确认，还没确认
}

// writeState 是状态文件。main 那一件的几个键在顶层（0.8.4 及以前的状态文件只有它，原样读成 main），master、slave2 在 works 里。
type writeState struct {
	Version int `json:"version"`
	workState
	Works   map[string]*workState `json:"works,omitempty"`
	Blocked *writeBlock           `json:"blocked,omitempty"`
	Steps   []writeStepLog        `json:"steps"`
}

type writeBlock struct {
	Step   string `json:"step"`
	Work   string `json:"work,omitempty"` // 哪一件（空 = main）
	At     string `json:"at"`
	Reason string `json:"reason"`
}

// work 是角色 role 的那一件；make 为真时没有就建一个空的（create 用）。main 永远有。
func (st *writeState) work(role string, create bool) *workState {
	if role == "" || role == roleMain {
		return &st.workState
	}
	w := st.Works[role]
	if w == nil && create {
		if st.Works == nil {
			st.Works = map[string]*workState{}
		}
		w = &workState{Item: itemNone}
		st.Works[role] = w
	}
	return w
}

// created 是建成了的测试作品：角色 → 作品 ID（按 workRoles 的先后取 roles）。
func (st *writeState) created() (roles []string, ids map[string]string) {
	ids = map[string]string{}
	for _, r := range workRoles {
		if w := st.work(r, false); w != nil && w.Item == itemCreated {
			roles = append(roles, r)
			ids[r] = w.ItemID
		}
	}
	return roles, ids
}

// roleOf 是作品 ID 对应的角色（不是登记的测试作品时为空）。
func (st *writeState) roleOf(id string) string {
	for _, r := range workRoles {
		if w := st.work(r, false); w != nil && w.ItemID != "" && w.ItemID == id {
			return r
		}
	}
	return ""
}

type writeStepLog struct {
	Step     string        `json:"step"`
	Started  string        `json:"started"`
	Finished string        `json:"finished,omitempty"`
	Result   string        `json:"result,omitempty"`
	Requests []writeReqLog `json:"requests"`
}

// writeReqLog 是状态文件里的一个请求：原文照存（本机私有）。
type writeReqLog struct {
	N          int      `json:"n"`
	At         string   `json:"at"`
	Kind       string   `json:"kind"`
	Method     string   `json:"method"`
	URL        string   `json:"url"`
	Body       string   `json:"body,omitempty"`
	HTTPStatus int      `json:"http_status,omitempty"`
	Outcome    string   `json:"outcome"`
	Reason     string   `json:"reason,omitempty"`
	Reply      string   `json:"reply,omitempty"`
	Signature  string   `json:"signature,omitempty"`
	Receipt    *receipt `json:"receipt,omitempty"`
}

// receipt 是一个上传回执：交给作品接口的是 {body, file_type, sign}，url 只是记下来。
type receipt struct {
	Body     string `json:"body"`
	FileType string `json:"file_type"`
	Sign     string `json:"sign"`
	URL      string `json:"url,omitempty"`
}

func (r *receipt) value() map[string]any {
	return map[string]any{"body": r.Body, "file_type": r.FileType, "sign": r.Sign}
}

func loadWriteState(path string) (*writeState, error) {
	data, err := readLimited(path, maxWriteState)
	if errors.Is(err, os.ErrNotExist) {
		return &writeState{Version: 1, Item: itemNone, Steps: []writeStepLog{}}, nil
	}
	if err != nil {
		return nil, errors.New(fileProblem(err))
	}
	var st writeState
	if err := json.Unmarshal(bytes.TrimPrefix(data, []byte("\ufeff")), &st); err != nil || st.Version != 1 {
		return nil, errors.New("不是写探测的状态文件，或者格式不对")
	}
	seen := map[string]string{}
	for role := range st.Works {
		if role != roleMaster && role != roleSlave2 || st.Works[role] == nil {
			return nil, fmt.Errorf("状态文件里有不认识的测试作品 %q", role)
		}
	}
	for _, role := range workRoles {
		w := st.work(role, false)
		if w == nil {
			continue
		}
		if w.Item == "" {
			w.Item = itemNone
		}
		if w.Item == itemCreated && (!isDigits(w.ItemID) || len(w.ItemID) != 19) {
			return nil, errors.New("状态文件里的作品 ID 不是 19 位数字")
		}
		if w.ItemID != "" {
			if other, dup := seen[w.ItemID]; dup {
				return nil, fmt.Errorf("状态文件里 %s 和 %s 是同一件作品", other, role)
			}
			seen[w.ItemID] = role
		}
	}
	return &st, nil
}

// saveWriteState 先写临时文件、收紧权限，再换掉旧文件。
func (a *app) saveWriteState(st *writeState, path string) error {
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return errors.New(fileProblem(err))
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".neprobe-write-*.tmp")
	if err != nil {
		return errors.New(fileProblem(err))
	}
	name := tmp.Name()
	defer os.Remove(name)
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return errors.New(fileProblem(err))
	}
	if err := tmp.Close(); err != nil {
		return errors.New(fileProblem(err))
	}
	if err := a.restrict(name); err != nil {
		fmt.Fprintln(a.stderr, "提示：没能把状态文件的权限收紧到只有你自己能读（"+err.Error()+"）。")
	}
	if err := os.Rename(name, path); err != nil {
		return errors.New(fileProblem(err))
	}
	return nil
}

// ───── 命令 ─────

// isWriteArgs：参数里有 --write（写探测走自己的参数解析）。
func isWriteArgs(args []string) bool {
	for _, a := range args {
		name, _, _ := strings.Cut(strings.TrimLeft(a, "-"), "=")
		if strings.HasPrefix(a, "-") && name == "write" {
			return true
		}
	}
	return false
}

func (a *app) writeProbe(ctx context.Context, args []string) int {
	fs := a.newFlags("neprobe --write")
	stepName := fs.String("write", "", "")
	confirm := fs.String("confirm", "", "")
	dry := fs.Bool("dry-run", false, "")
	body := fs.String("body", "lean", "")
	keepResID := fs.Bool("keep-res-id", false, "")
	dropKeys := fs.String("drop-keys", "", "")
	maxRequests := fs.Int("max-requests", writeDefaultMax, "")
	work := fs.String("work", roleMain, "")
	shape := fs.String("shape", "", "")
	mode := fs.String("mode", "", "")
	withDLC := fs.Bool("with-dlc", false, "")
	all := fs.Bool("all", false, "")
	dataDir := fs.String("data", defaultDataDir, "")
	cookieFile := fs.String("cookie-file", "", "")
	sessionFile := fs.String("session", "", "")
	if ok, code := a.parseFlags(fs, args); !ok {
		return code
	}
	step := findWriteStep(*stepName)
	switch {
	case step == nil:
		fmt.Fprintf(a.stderr, "--write 后面是步骤名：%s。\n", strings.Join(writeStepNames(), "、"))
		return exitUsage
	case *body != "lean" && *body != "full":
		fmt.Fprintln(a.stderr, "--body 只能是 lean（精简）或 full（照网页示例的全量默认值）。")
		return exitUsage
	case *body != "lean" && step.name != "create":
		fmt.Fprintln(a.stderr, "--body 只用于 create。")
		return exitUsage
	case *keepResID && step.name != "update-package":
		fmt.Fprintln(a.stderr, "--keep-res-id 只用于 update-package。")
		return exitUsage
	case *maxRequests < 1 || *maxRequests > writeMaxLimit:
		fmt.Fprintf(a.stderr, "--max-requests 要在 1 到 %d 之间。\n", writeMaxLimit)
		return exitUsage
	case *cookieFile != "" && *sessionFile != "":
		fmt.Fprintln(a.stderr, "--cookie-file 和 --session 只能用一个。")
		return exitUsage
	}
	var drops []string
	if *dropKeys != "" {
		if !updateSteps[step.name] {
			fmt.Fprintln(a.stderr, "--drop-keys 只用于 update-info、update-package、body-rewrite、bad-request。")
			return exitUsage
		}
		for _, k := range strings.Split(*dropKeys, ",") {
			if k = strings.TrimSpace(k); !dropKeyName.MatchString(k) {
				fmt.Fprintf(a.stderr, "--drop-keys 里的 %q 不对：键名只能是小写字母、数字和下划线，几个用逗号分开。\n", k)
				return exitUsage
			}
			drops = append(drops, k)
		}
	}
	opt := writeOptions{confirm: *confirm, dry: *dry, body: *body, keepResID: *keepResID, dropKeys: drops, work: *work, shape: *shape,
		mode: *mode, withDLC: *withDLC, all: *all}
	if problem := checkDLCOptions(step, &opt); problem != "" {
		fmt.Fprintln(a.stderr, problem)
		return exitUsage
	}
	statePath := filepath.Join(*dataDir, writeStateName)
	st, err := loadWriteState(statePath)
	if err != nil {
		fmt.Fprintf(a.stderr, "读不了状态文件 %s：%s。不要手改它；要从头来就先确认测试作品已经删掉，再把它挪走。\n", statePath, err)
		return exitUsage
	}
	if reason := writeGuard(step, st, opt); reason != "" {
		fmt.Fprintln(a.stderr, "不做 "+step.name+"："+reason)
		return exitUsage
	}
	if n := step.maxRequests(opt); n > *maxRequests {
		fmt.Fprintf(a.stderr, "不做 %s：这个步骤最多要发 %d 个请求，超过了 --max-requests %d。\n", step.name, n, *maxRequests)
		return exitUsage
	}
	x := &writeRun{a: a, step: step, opt: opt, st: st, statePath: statePath, red: newRedactor(), role: opt.work, w: st.work(opt.work, step.name == "create")}
	x.showOwnTexts()
	if opt.dry || step.write && opt.confirm != step.name {
		x.dry = true
		step.run(ctx, x)
		fmt.Fprint(a.stdout, x.planText())
		return exitOK
	}
	in, code := a.loadInput(*dataDir, *cookieFile, *sessionFile)
	if in == nil {
		return code
	}
	x.c, x.pacer = a.pacedClient(*maxRequests)
	x.pacer.min = writeMinInterval
	x.s = in.session
	x.log = &writeStepLog{Step: step.name, Started: a.stamp(), Requests: []writeReqLog{}}
	st.Steps = append(st.Steps, writeStepLog{})
	fmt.Fprintf(a.stderr, "开始写探测 %s：%s（请求之间至少隔 2 秒，最多 %d 个）。按 Ctrl+C 可以中途停止。\n", step.name, step.what, *maxRequests)
	step.run(ctx, x)
	x.log.Finished = a.stamp()
	x.log.Result = cmpOr(x.stop, "做完了")
	if err := x.save(); err != nil {
		fmt.Fprintln(a.stderr, "状态文件没能保存："+err.Error())
	}
	code = a.saveReport(x.reportText(in.describe), *dataDir, "write-"+step.name)
	a.keepSession(in, *dataDir)
	return code
}

// writeGuard 是开工前的核对：结果不明时写步骤一律拒绝（不论是哪一件的）；再看步骤自己要的状态。
func writeGuard(step *writeStep, st *writeState, opt writeOptions) string {
	if step.write && st.Blocked != nil {
		role := cmpOr(st.Blocked.Work, roleMain)
		how := "用 neprobe --write status" + workFlag(role) + " 核对，主会话确认后加 --confirm status 解除"
		if w := st.work(role, false); w != nil && w.Item == itemUnknown {
			how = "用 neprobe --write find" + workFlag(role) + " 按作品名在列表里找，主会话确认后加 --confirm find 解除"
		}
		return fmt.Sprintf("上一次 %s 的结果不明（%s，%s，%s）：%s。", st.Blocked.Step, roleLabel(role), st.Blocked.Reason, st.Blocked.At, how)
	}
	if step.guard != nil {
		return step.guard(st, opt)
	}
	return ""
}

// workFlag 是命令行里的 --work（main 不写）。
func workFlag(role string) string {
	if role == "" || role == roleMain {
		return ""
	}
	return " --work " + role
}

// needItem 是要求已经有测试作品（--work 选的那一件）的步骤的核对。
func needItem(st *writeState, opt writeOptions) string {
	return workReady(st, opt.work)
}

// workReady：角色 role 的测试作品建成了（空 = 可以用），不然说为什么。
func workReady(st *writeState, role string) string {
	w := st.work(role, false)
	label := roleLabel(role)
	if w == nil {
		return "还没有" + label + "（先 create" + workFlag(role) + "）。"
	}
	switch w.Item {
	case itemCreated:
		if len(w.ItemID) == 19 && isDigits(w.ItemID) {
			return ""
		}
		return "状态文件里" + label + "的作品 ID 不对。"
	case itemUnknown:
		return label + "新建的结果不明，先用 find" + workFlag(role) + " 核对。"
	case itemDeleted:
		return label + "已经删掉了。"
	}
	return "还没有" + label + "（先 create" + workFlag(role) + "）。"
}

func (a *app) stamp() string { return a.now().In(bjtime.Zone).Format(time.RFC3339) }

func cmpOr(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

// ───── 一次运行 ─────

// writeRun 是一次写探测（或者它的演练）。
type writeRun struct {
	a         *app
	step      *writeStep
	opt       writeOptions
	role      string     // --work 选的那一件
	w         *workState // 它在状态文件里的情况（create 时可能刚建出来、还是空的）
	dry       bool
	c         *netease.Client
	s         *netease.Session
	pacer     *pacedTransport
	st        *writeState
	statePath string
	log       *writeStepLog
	red       *redactor
	reqs      []*writeReq
	lines     []string // 结果（报告用，已经是不含原文的说法）
	stop      string   // 中途停下的原因（空：做完了）
	status    string   // 最近一次在列表里看到的测试作品的 status
	detailRaw []byte   // 最近一次读到的详情原文（整份往返的底；键照原来的先后）
	next      string   // 下一步
	wrote     []string // 发出去的写请求（报告开头）
}

// writeReq 是一个请求：演练时只有前面几项，真跑时另有结果。
type writeReq struct {
	n       int
	kind    string // 读、写、凭证、上传、试取
	method  string
	host    string
	path    string
	query   string
	headers string
	show    string // 正文（演练和真跑一样）
	note    string
	result  []string
}

var (
	readHeaders   = "Accept、Accept-Language、Origin、Referer、User-Agent、Cookie（登录 Cookie）"
	writeHeaders  = readHeaders + "、Content-Type: application/json;charset=UTF-8"
	deleteHeaders = readHeaders
	fetchHeaders  = "User-Agent（不带 Cookie）"
)

func uploadHeaders(accept bool) string {
	h := "Content-Type: multipart/form-data、Origin、Referer、User-Agent"
	if accept {
		h += "、Accept: application/json"
	}
	return h + "（不带 Cookie）"
}

func (x *writeRun) add(r *writeReq) *writeReq {
	r.n = len(x.reqs) + 1
	x.reqs = append(x.reqs, r)
	return r
}

// logReq 把一个请求的原文记进状态文件（本机私有），并存盘。
func (x *writeRun) logReq(l writeReqLog) {
	l.N, l.At = len(x.reqs), x.a.stamp()
	x.log.Requests = append(x.log.Requests, l)
	if err := x.save(); err != nil {
		fmt.Fprintln(x.a.stderr, "状态文件没能保存："+err.Error())
	}
}

// save 把状态（连同这一步的记录）存盘；演练时什么都不存。
func (x *writeRun) save() error {
	if x.dry {
		return nil
	}
	x.st.Steps[len(x.st.Steps)-1] = *x.log
	return x.a.saveWriteState(x.st, x.statePath)
}

// showOwnTexts 放行工具自己写进网易的测试文字（ownTexts）：回复里读回来不算敏感内容（0.8.0 的误报）。名字在新建时才定，定了要
// 再放行一次——0.8.5 新建测试主包时 charge_desc（"接口测试主包 请忽略 MMDD付费备注"，45 个字节）读回来被当成长串记进了复查表，
// 报告里正文那一行被换成了 ***；main 的那一串只有 39 个字节，没到 40 个字节的门槛，所以以前没报。
func (x *writeRun) showOwnTexts() {
	for _, t := range ownTexts(x.st) {
		x.red.show(t)
	}
}

// block 记下结果不明：之后的写步骤一律拒绝。
func (x *writeRun) block(reason string) {
	x.st.Blocked = &writeBlock{Step: x.step.name, At: x.a.stamp(), Reason: reason}
	if x.role != roleMain {
		x.st.Blocked.Work = x.role
	}
}

func (x *writeRun) note(format string, args ...any) {
	x.lines = append(x.lines, fmt.Sprintf(format, args...))
}

// itemPath 是选的那件测试作品的路径：真的（发请求用）和报告里的（作品 ID 写成 {测试作品} / {测试主包} / {测试副包二}，演练、
// 真跑一样）。作品 ID 只从状态文件来。
func (x *writeRun) itemPath(suffix string) (string, string) {
	return workPath(x.st, x.role, suffix)
}

// workPath 是角色 role 那件测试作品的路径（真的、报告里的）。
func workPath(st *writeState, role, suffix string) (string, string) {
	id := ""
	if w := st.work(role, false); w != nil {
		id = w.ItemID
	}
	return "items/categories/pe/" + id + suffix, "items/categories/pe/{" + roleLabel(role) + "}" + suffix
}

// read 发一个读请求（演练时只记下）。path 是真的路径，shown 是报告里的（作品 ID 不写）。fn 失败时这一步停下（读不会改东西，不算结果不明）。
func (x *writeRun) read(ctx context.Context, kind, path, shown, query, note string, fn func() (json.RawMessage, error)) (json.RawMessage, bool) {
	r := x.add(&writeReq{kind: kind, method: "GET", host: writeAPIHost, path: shown, query: query, headers: readHeaders, note: note})
	if x.dry {
		return nil, true
	}
	if ctx.Err() != nil {
		x.stop = "中途停止了"
		return nil, false
	}
	data, err := fn()
	l := writeReqLog{Kind: kind, Method: "GET", URL: "https://" + writeAPIHost + "/" + path + queryText(query), Outcome: "ok", Reply: string(data)}
	if kind == "凭证" {
		l.Reply = "（上传凭证不存）"
	}
	if err != nil {
		l.Outcome, l.Reason = "error", err.Error()
		x.logReq(l)
		r.result = append(r.result, "没拿到："+probeErrText(err, x.pacer, x.red))
		x.stop = note + "没拿到"
		if errors.Is(err, netease.ErrNotLoggedIn) {
			x.next = "会话失效了：主会话重新准备会话（neprobe login，或重新复制 Cookie）后再跑这一步。"
		}
		return nil, false
	}
	x.logReq(l)
	x.secretsIn(data)
	r.result = append(r.result, "成功")
	return data, true
}

func queryText(q string) string {
	if q == "" {
		return ""
	}
	return "?" + q
}

// secretsIn 把回复里像地址、长串的原文记进复查表（报告里只写形状和挑出来的字段）。网易的报错（status、msg、message、errors）
// 是公开的文案，照写，不进复查表。
func (x *writeRun) secretsIn(raw json.RawMessage) {
	var walk func(v any, depth int)
	walk = func(v any, depth int) {
		if depth > 8 {
			return
		}
		switch t := v.(type) {
		case string:
			if strings.Contains(t, "://") || len(t) >= 40 {
				x.red.secret(t)
			}
		case map[string]any:
			for k, e := range t {
				if depth == 0 && (k == "status" || k == "msg" || k == "message" || k == "errors") {
					continue
				}
				walk(e, depth+1)
			}
		case []any:
			for _, e := range t {
				walk(e, depth+1)
			}
		}
	}
	var v any
	if json.Unmarshal(raw, &v) == nil {
		walk(v, 0)
	}
}

// send 发一个写请求（演练时只记下）。build 拼出真的正文（nil 正文用于 DELETE）。结果不明时记 blocked、停下；未登录、本地拒绝
// 时停下。返回 nil 表示没发。
func (x *writeRun) send(ctx context.Context, method, path, shown, show, note string, build func() ([]byte, error)) *netease.WriteResult {
	headers := writeHeaders
	if method == "DELETE" {
		headers = deleteHeaders
	}
	r := x.add(&writeReq{kind: "写", method: method, host: writeAPIHost, path: shown, headers: headers, show: show, note: note})
	if x.dry {
		return &netease.WriteResult{Outcome: "dry-run"}
	}
	if ctx.Err() != nil {
		x.stop = "中途停止了（写请求没发）"
		return nil
	}
	body, err := build()
	if err != nil {
		x.stop = "正文拼不出来：" + err.Error() + "（写请求没发）"
		r.result = append(r.result, "没发："+err.Error())
		return nil
	}
	if keys := topKeys(body); len(keys) > 0 {
		r.result = append(r.result, fmt.Sprintf("发出的顶层键（%d 个，按发出的先后，只列名字）：%s", len(keys), strings.Join(keys, "、")))
	}
	if updateSteps[x.step.name] {
		for _, g := range emptyKeys(body) {
			r.result = append(r.result, "值是"+g[0]+"的顶层键："+g[1])
		}
	}
	res := x.c.ProbeWriteGuarded(ctx, x.s, method, path, body, x.dlcGuard())
	if res.Outcome != netease.WriteNotSent {
		x.wrote = append(x.wrote, method+" "+shown+"（"+note+"）")
	}
	l := writeReqLog{Kind: "写", Method: method, URL: "https://" + writeAPIHost + "/" + path, Body: string(body), HTTPStatus: res.HTTPStatus,
		Outcome: string(res.Outcome), Reason: res.Reason, Reply: string(res.Body)}
	r.result = append(r.result, writeResultText(res)...)
	x.secretsIn(res.Body)
	switch res.Outcome {
	case netease.WriteUnknown:
		x.block(res.Reason)
		x.stop = "结果不明（" + res.Reason + "）：不重发，停在这里"
	case netease.WriteNotLoggedIn:
		x.stop = "网易说未登录（没处理）"
		x.next = "主会话重新准备会话（neprobe login，或重新复制 Cookie）后再跑这一步；工具不自动重登重发。"
	case netease.WriteNotSent:
		x.stop = "没发：" + res.Reason
	case netease.WriteRejected:
		x.stop = "网易拒绝了（status、msg、errors 见上面）"
	}
	x.logReq(l)
	return res
}

// writeResultText 是一次写请求的结果（报告用）：HTTP 状态、status、msg 原文、errors 的形状和原文、data 的形状。
func writeResultText(res *netease.WriteResult) []string {
	out := []string{fmt.Sprintf("HTTP %d，结果：%s", res.HTTPStatus, outcomeText(res.Outcome))}
	if res.Status != "" || res.Msg != "" {
		out = append(out, fmt.Sprintf("status=%q，msg 原文：「%s」", res.Status, res.Msg))
	}
	if len(res.Errors) > 0 && jsonType(res.Errors) != "null" {
		out = append(out, "errors："+jsonType(res.Errors)+"，原文 "+truncateText(string(res.Errors), 600))
		if keys := topKeys(res.Errors); len(keys) > 0 {
			out = append(out, "errors 的顶层键："+strings.Join(keys, "、"))
		}
	}
	if len(res.Data) > 0 {
		out = append(out, "data："+dataShape(res.Data))
	}
	if res.Outcome == netease.WriteUnknown || res.Outcome == netease.WriteNotSent {
		out = append(out, "说明："+res.Reason)
	}
	return out
}

func outcomeText(o netease.WriteOutcome) string {
	switch o {
	case netease.WriteOK:
		return "成功（status=ok）"
	case netease.WriteRejected:
		return "被拒绝"
	case netease.WriteNotLoggedIn:
		return "未登录（没处理）"
	case netease.WriteUnknown:
		return "结果不明"
	case netease.WriteNotSent:
		return "没发"
	}
	return string(o)
}

// dataShape 是 data 的形状；need_check_apply、queue_length 这种真假、数字照写，item_id 只写类型和长度。
func dataShape(raw json.RawMessage) string {
	if jsonType(raw) != "对象" {
		return jsonType(raw) + " " + truncateText(scalarText(raw), 80)
	}
	var m map[string]json.RawMessage
	_ = json.Unmarshal(raw, &m)
	s := objectShape(string(raw))
	var vals []string
	for _, k := range rawKeys(m) {
		switch t := jsonType(m[k]); {
		case k == "item_id":
			vals = append(vals, fmt.Sprintf("item_id 是%s，%d 个字符", t, len(strings.Trim(string(m[k]), `"`))))
		case t == "真假" || t == "数字" || t == "null":
			vals = append(vals, k+"="+string(m[k]))
		}
	}
	if len(vals) > 0 {
		s += "；" + strings.Join(vals, "，")
	}
	return s
}

func scalarText(raw json.RawMessage) string {
	switch jsonType(raw) {
	case "真假", "数字", "null":
		return string(raw)
	}
	return ""
}

func truncateText(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…（截断）"
}

func rawKeys(m map[string]json.RawMessage) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// ───── 输出 ─────

func (x *writeRun) requestLines(w *textWriter) {
	for _, r := range x.reqs {
		target := r.host + "/" + strings.TrimPrefix(r.path, "/") + queryText(r.query)
		w.line(1, fmt.Sprintf("%d. %s %s %s", r.n, r.kind, r.method, target))
		if r.note != "" {
			w.line(3, "做什么："+r.note)
		}
		w.line(3, "请求头："+r.headers)
		if r.show != "" {
			w.line(3, "正文：")
			for _, l := range strings.Split(r.show, "\n") {
				w.line(4, l)
			}
		}
		for _, res := range r.result {
			w.line(3, "→ "+res)
		}
	}
}

// planText 是演练（或者没带 --confirm）时打印的"将要做什么"。
func (x *writeRun) planText() string {
	w := &textWriter{}
	if x.opt.dry {
		w.line(0, "写探测的演练（--dry-run）："+x.step.name+"。一个请求都没发，状态文件没动。")
	} else {
		w.line(0, "将要做什么（没带 --confirm "+x.step.name+"，一个请求都没发）：")
	}
	w.line(0, "步骤："+x.step.name+" —— "+x.step.what)
	w.line(0, fmt.Sprintf("请求：最多 %d 个，相邻两个至少隔 2 秒；写请求不重试。", x.step.maxRequests(x.opt)))
	x.requestLines(w)
	for _, l := range x.lines {
		w.line(0, l)
	}
	if x.stop != "" {
		w.line(0, "演练停在："+x.stop)
	}
	if x.step.write {
		w.line(0, fmt.Sprintf("真跑：neprobe --write %s --confirm %s%s", x.step.name, x.step.name, x.flagText()))
	}
	text, _, _ := x.red.scrub(w.String())
	return text
}

// updateSteps 是整份往返的更新类步骤（认 --drop-keys）。
var updateSteps = map[string]bool{"update-info": true, "update-package": true, "body-rewrite": true, "bad-request": true}

var dropKeyName = regexp.MustCompile(`^[a-z0-9_]+$`)

func (x *writeRun) flagText() string {
	s := workFlag(x.role)
	if x.opt.shape != "" {
		s += " --shape " + x.opt.shape
	}
	if x.opt.mode != "" {
		s += " --mode " + x.opt.mode
	}
	if x.opt.withDLC {
		s += " --with-dlc"
	}
	if x.opt.all {
		s += " --all"
	}
	if len(x.opt.dropKeys) > 0 {
		s += " --drop-keys " + strings.Join(x.opt.dropKeys, ",")
	}
	if x.opt.body == "full" {
		s += " --body full"
	}
	if x.opt.keepResID {
		s += " --keep-res-id"
	}
	return s
}

func (x *writeRun) reportText(input string) string {
	w := &textWriter{}
	if len(x.wrote) == 0 {
		w.line(0, "这次没有发写请求（"+x.step.name+"）。")
	} else {
		w.line(0, "这次做了写操作："+strings.Join(x.wrote, "；")+"。")
	}
	w.line(0, "本报告不含 Cookie、上传凭证、签名、回执原文、地址（只写主机）；测试作品的 ID 只留前后 4 位；网易的报错文案照写。"+
		"回执和回复的原文只存在本机的 data\\"+writeStateName+"，不要外发。")
	w.line(0, "输入："+input)
	w.line(0, "步骤："+x.step.name+workFlag(x.role)+" —— "+x.step.what)
	for _, role := range workRoles {
		if wk := x.st.work(role, false); wk != nil && wk.ItemID != "" {
			w.line(0, fmt.Sprintf("%s（%s）：%s（下面路径里的 {%s}）", roleLabel(role), role, maskID(wk.ItemID), roleLabel(role)))
		}
	}
	w.blank()
	w.line(0, "请求（按发出的先后）：")
	x.requestLines(w)
	if len(x.lines) > 0 {
		w.blank()
		w.line(0, "结果：")
		for _, l := range x.lines {
			w.line(1, l)
		}
	}
	w.blank()
	if x.stop != "" {
		w.line(0, "停在："+x.stop+"。")
	}
	if x.next != "" {
		w.line(0, "下一步："+x.next)
	}
	if x.st.Blocked != nil {
		w.line(0, "状态：结果不明，之后的写步骤都会拒绝，直到核对并确认（见上面的下一步）。")
	}
	w.line(0, fmt.Sprintf("请求：一共 %d 个（写 %d 个），相邻两个至少隔 2 秒。", x.pacer.count(), len(x.wrote)))
	for _, role := range workRoles {
		if wk := x.st.work(role, false); wk != nil {
			x.red.secret(wk.ItemID)
		}
	}
	scrubbed, n, checked := x.red.scrub(w.String())
	if n > 0 {
		scrubbed += fmt.Sprintf("脱敏复查：发现 %d 处疑似敏感内容（检查了 %d 个原文），已经换成 ***。这说明工具有缺陷，请告诉开发方。\n", n, checked)
	} else {
		scrubbed += fmt.Sprintf("脱敏复查：检查了 %d 个原文（作品 ID、地址、凭证、签名、回执等），报告里一处也没有出现。\n", checked)
	}
	return scrubbed
}
