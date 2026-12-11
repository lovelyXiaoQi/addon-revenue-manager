package netease

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// LoginProbe 是登录模式探测（Client.DiagnoseLogin）的参数。
type LoginProbe struct {
	Email, Password string
	// Device 是以前保存的会话（可为 nil）：和平台一样，只带其中的设备 Cookie。
	Device *Session
	// Captcha 在网易要求验证码时被调用：让人在浏览器里过验证码，返回易盾给的 validate。round 从 1 数起。
	// 返回错误（超时、取消）就不再继续登录。为 nil 时遇到验证码直接结束。
	Captcha func(ctx context.Context, kind, captchaID string, round int) (validate string, err error)
	// Progress（可为 nil）在每个请求发出前被调用，同 DiagnoseOptions.Progress。
	Progress func(n int, what string)
}

// LoginDiagnosis 是登录模式的结论。
type LoginDiagnosis struct {
	DeviceCookies []string // 带上的设备 Cookie：“名字（域）”
	Steps         []LoginStep
	Puzzles       []PuzzleObservation
	NextURLs      NextURLObservation
	SessSetBy     string // NTES_SESS 是哪一次请求的回复种下的；空表示没种下
	Captchas      []CaptchaObservation
	Confirm       ConfirmObservation // users/login
	Success       bool
	FailRet       int        // 失败时网易的 ret（0 表示不是网易回的）
	FailDetail    string     // 失败时网易的 dt
	FailReason    string     // 本工具的中文说明（不含网易的原话）
	ModeText      bool       // 网易在回复里附带了说明文字（可能含个人信息，不显示）
	Result        []string   // 登录得到的会话里的 Cookie：“名字（域）”
	Check         CallResult // 登录后用新会话调一次账号信息
}

// LoginStep 是登录服务（dl.reg.163.com）的一步。
type LoginStep struct {
	Step         string
	HTTPStatus   int
	Ret          string // 字符串带引号、数字不带
	Detail       string // dt
	CapFlag      string
	HasCapID     bool
	CapIDChanged bool // 和之前拿到的 capId 不同
	HasTicket    bool // 回复里有 tk（登录票据）
	HasPuzzle    bool // 回复里有 pVInfo（工作量证明题）
	NextURLs     int  // nextUrls 的个数；-1 表示回复里没有这个字段
	HasMode      bool // 回复里有 mode（网易的说明文字）
	SetCookies   []string
	Took         time.Duration
	Problem      string // 没拿到回复时的原因
}

// PuzzleObservation 是一道工作量证明题（powGetP 的 pVInfo）。数值只保留两位有效数字。
type PuzzleObservation struct {
	T, MinTime, MaxTime          int64 // 平方次数；最短、最长计算时间（毫秒）
	HasT, HasMinTime, HasMaxTime bool
	ModBits                      int    // 模数的位数
	NeedCheck                    string // 原样（枚举）
	HashFunc                     string
	Solved                       bool          // 交了答案（后面跟着发了 gt）
	Solve                        time.Duration // 从拿到题到发出 gt：计算加等待
	Waited                       time.Duration // 其中为凑够 minTime 等的时间
	Verdict                      string        // 交答案那一轮 l（或 gt）的 ret
	Rejected                     bool          // 被判校验失败（803–806）
}

// NextURLObservation 是 l 的回复里的 nextUrls。
type NextURLObservation struct {
	Present   bool
	Count     int
	Hosts     []ValueCount // 主机名 → 个数
	GoSteps   int          // 其中是登录服务 go 步的
	Untrusted int          // 不在信任名单里、本包不会访问的
	Visits    []string     // 访问其他主机的结果：“主机：HTTP 状态，种下的 Cookie”
}

// CaptchaObservation 是一次验证码。
type CaptchaObservation struct {
	Round    int
	Kind     string // slide、click、smart
	Ret      int    // 触发验证的 ret；0 表示 ini 的 capFlag
	IDSource string // 验证码 id 的来历
	Outcome  string
}

// ConfirmObservation 是登录成功后的 POST users/login。
type ConfirmObservation struct {
	Tried      bool
	HTTPStatus int
	Status     string
	SetCookies []string
}

type waitRecord struct {
	at time.Time
	d  time.Duration
}

// DiagnoseLogin 用邮箱和密码走一遍真实的登录流程（和平台用的是同一个 LoginFlow），把每一步看到的
// 东西记进报告：ret、种下的 Cookie、工作量证明题的规模和耗时、nextUrls、验证码、users/login 的结果。
// 登录成功时同时返回会话（里面是登录凭据，调用方要妥善保存），失败时会话为 nil。
//
// 登录的请求照平台平时的节奏发，不额外等待；总数有个防失控的上限。
func (c *Client) DiagnoseLogin(ctx context.Context, p LoginProbe) (*DiagnoseReport, *Session) {
	d := c.newDiagnosis(DiagnoseLoginMode, diagLoginMaxRequests, 0, p.Progress)
	ld := &LoginDiagnosis{}
	d.report.Login = ld
	d.secrets.add(p.Email)
	d.secrets.add(p.Password)
	if local, _, ok := strings.Cut(p.Email, "@"); ok {
		d.secrets.add(local)
	}
	var waits []waitRecord
	sleep := d.c.Sleep
	d.c.Sleep = func(ctx context.Context, dur time.Duration) error {
		waits = append(waits, waitRecord{at: d.c.now(), d: dur})
		return sleep(ctx, dur)
	}
	ld.DeviceCookies = cookieList(p.Device.Persistent())
	d.sessionSecrets(p.Device)

	sess, err := d.login(ctx, p, ld)
	if err == nil && sess != nil {
		ld.Success = true
		ld.Result = cookieList(sess)
		d.sessionSecrets(sess)
		from := d.pt.count()
		_, uerr := d.c.UserInfo(withProbeLabel(ctx, "登录后检查会话"), sess)
		exs := d.pt.since(from)
		ld.Check = d.result(uerr, lastOf(exs))
		if last := lastOf(exs); last != nil {
			if o, ok := objectOf(last.Body); ok {
				d.secrets.addLeaves(o["data"], true)
			}
		}
	} else {
		sess = nil
		var le *LoginError
		var ce *CaptchaRequiredError
		switch {
		case errors.As(err, &ce):
			ld.FailRet = ce.Ret
			ld.FailReason = "网易要求验证码，验证没有完成"
		case errors.As(err, &le):
			ld.FailRet, ld.FailDetail = le.Ret, d.allowed(enumString(le.Detail))
			if le.Detail == "" {
				ld.FailDetail = ""
			}
			ld.FailReason, ld.ModeText = loginFailText(le)
		case err != nil:
			ld.FailReason = err.Error()
		}
	}
	d.analyzeLogin(ld, waits)
	d.loginMismatches(ld)
	d.finish()
	return d.report, sess
}

// loginMismatches 列出登录过程中看到的、与本包现有做法不符的地方。
func (d *diagnosis) loginMismatches(ld *LoginDiagnosis) {
	for _, pz := range ld.Puzzles {
		if pz.Rejected {
			d.mismatch("工作量证明题被判校验失败（ret=" + pz.Verdict + "）：本包“算满 t 次、再等到 minTime”的解法网易不认，或者耗时没对上")
			break
		}
	}
	if ld.Success && ld.Check.Tried && !ld.Check.OK {
		d.mismatch("登录成功了，但用新会话调账号信息不成功（" + ld.Check.Problem + "）：登录流程可能还差一步")
	}
	if !ld.Success && ld.FailRet != 0 && retMessage(ld.FailRet, strings.Trim(ld.FailDetail, `"`)) == "" &&
		captchaKindByRet(ld.FailRet) == "" && ld.FailRet != 200 && ld.FailRet != 201 {
		d.mismatch(fmt.Sprintf("登录服务回了本包的文案表里没有的 ret=%d：本包只能给出笼统的“网易登录失败”", ld.FailRet))
	}
	if n := ld.NextURLs.Untrusted; n > 0 {
		d.mismatch(fmt.Sprintf("nextUrls 里有 %d 个地址不在本包的信任名单里（只认 163.com、netease.com、126.com、126.net、yeah.net），本包不会访问它们", n))
	}
	if ld.Success && ld.SessSetBy == "" {
		d.mismatch("登录成功了，但没看到哪个回复种下 NTES_SESS：本包判断登录成功的依据可能要改")
	}
}

// login 走登录流程，遇到验证码时交给 p.Captcha。
func (d *diagnosis) login(ctx context.Context, p LoginProbe, ld *LoginDiagnosis) (*Session, error) {
	if strings.TrimSpace(p.Email) == "" || p.Password == "" {
		return nil, errors.New("邮箱或密码是空的，没有登录")
	}
	flow := d.c.NewLogin(p.Email, p.Password, p.Device)
	sess, err := flow.Start(ctx)
	for round := 1; ; round++ {
		var ce *CaptchaRequiredError
		if !errors.As(err, &ce) {
			return sess, err
		}
		obs := CaptchaObservation{Round: round, Kind: d.allowed(safeToken(ce.Kind)), Ret: ce.Ret, IDSource: "智能验证的 capId"}
		if ce.CaptchaID == captchaProductKey {
			obs.IDSource = "开发者平台的易盾 productKey"
		}
		switch {
		case round > diagMaxCaptchaRounds:
			obs.Outcome = "验证次数太多，不再继续"
		case p.Captcha == nil:
			obs.Outcome = "需要验证码，但这次没有提供验证码页面"
		}
		if obs.Outcome != "" {
			ld.Captchas = append(ld.Captchas, obs)
			return nil, err
		}
		validate, cerr := p.Captcha(ctx, ce.Kind, ce.CaptchaID, round)
		if cerr != nil {
			obs.Outcome = "没有完成：" + captchaErrorText(ctx, cerr)
			ld.Captchas = append(ld.Captchas, obs)
			return nil, err
		}
		d.secrets.add(validate)
		from := d.pt.count()
		sess, err = flow.Answer(ctx, validate)
		obs.Outcome = answerOutcome(d.pt.since(from), err)
		ld.Captchas = append(ld.Captchas, obs)
	}
}

func captchaErrorText(ctx context.Context, err error) string {
	if ctx.Err() != nil || errors.Is(err, context.Canceled) {
		return "已取消"
	}
	return truncateRunes(err.Error(), 100)
}

// answerOutcome 说明交了验证结果之后怎样：校验那一步的 ret，以及之后的登录结果。
func answerOutcome(exs []*exchange, err error) string {
	check := "没有发出校验请求"
	if len(exs) > 0 && exs[0].Host == ursHost {
		code := replyCode(exs[0])
		if code == "" {
			code = "（没有 ret）"
		}
		check = "校验步骤 " + safeToken(strings.TrimPrefix(exs[0].Path, "/dl/zj/mail/")) + " 回 ret=" + code
	}
	var ce *CaptchaRequiredError
	var le *LoginError
	switch {
	case err == nil:
		return check + "，之后登录成功"
	case errors.As(err, &ce) && ce.Ret == retWrongAnswer:
		return check + "，网易判定验证没通过，要求重做"
	case errors.As(err, &ce):
		return check + fmt.Sprintf("，之后网易又要求验证（ret=%d）", ce.Ret)
	case errors.As(err, &le):
		return check + fmt.Sprintf("，之后登录失败（ret=%d）", le.Ret)
	}
	return check
}

// loginFailText 是登录失败的说明。网易在 mode 里附带的说明文字（本包会原样放进错误信息）可能含个人信息，
// 这里换成按 ret 查表的说法。
func loginFailText(le *LoginError) (text string, hadMode bool) {
	if !strings.HasPrefix(le.Message, "网易：") {
		return le.Message, false
	}
	if m := retMessage(le.Ret, le.Detail); m != "" {
		return m, true
	}
	return fmt.Sprintf("网易登录失败（ret=%d）", le.Ret), true
}

// analyzeLogin 把登录过程中的请求逐个看一遍，填好 LoginDiagnosis 里观察到的部分。
func (d *diagnosis) analyzeLogin(ld *LoginDiagnosis, waits []waitRecord) {
	exs := d.pt.since(0)
	lastCapID := ""
	open := -1 // 拿到了题、还没看到这一轮 l 的结果的那道题（ld.Puzzles 的下标）
	for i, ex := range exs {
		if ld.SessSetBy == "" && setsSessionCookie(ex) {
			ld.SessSetBy = ex.describe()
		}
		switch {
		case ex.Host == ursHost && strings.HasPrefix(ex.Path, "/dl/zj/mail/"):
			step := strings.TrimPrefix(ex.Path, "/dl/zj/mail/")
			st := LoginStep{
				Step: safeToken(step), HTTPStatus: ex.Status, SetCookies: setCookieSummary(ex),
				Took: ex.End.Sub(ex.Start), NextURLs: -1,
			}
			if ex.Err != nil {
				st.Problem = probeErrorText(ex.Err)
			}
			o, ok := objectOf(ex.Body)
			if ok {
				d.secrets.addLeaves(ex.Body, false)
				st.Ret = d.allowed(enumValue(presentRaw(o, "ret")))
				if raw, has := o["dt"]; has {
					st.Detail = d.allowed(enumValue(raw, true))
				}
				if raw, has := o["capFlag"]; has {
					st.CapFlag = d.allowed(enumValue(raw, true))
				}
				if id := flexOf(o["capId"]).str(); id != "" {
					st.HasCapID = true
					st.CapIDChanged = lastCapID != "" && id != lastCapID
					lastCapID = id
				}
				st.HasTicket = flexOf(o["tk"]).str() != ""
				st.HasMode = isJSONObject(o["mode"])
				if raw, has := o["nextUrls"]; has {
					st.NextURLs = d.observeNextURLs(ld, raw)
				}
				if isJSONObject(o["pVInfo"]) {
					st.HasPuzzle = true
					pz := d.observePuzzle(o["pVInfo"])
					if i+1 < len(exs) && exs[i+1].Host == ursHost && exs[i+1].Path == "/dl/zj/mail/gt" {
						pz.Solved = true
						pz.Solve = exs[i+1].Start.Sub(ex.End)
						// 左闭右开：等待恰好落在两道题交界处时只算给后一道。
						for _, w := range waits {
							if !w.at.Before(ex.End) && w.at.Before(exs[i+1].Start) {
								pz.Waited += w.d
							}
						}
					}
					ld.Puzzles = append(ld.Puzzles, pz)
					open = len(ld.Puzzles) - 1
				}
				if open >= 0 && (step == "gt" || step == "l") {
					pz := &ld.Puzzles[open]
					if ret := flexOf(o["ret"]).intOr0(); ret >= 803 && ret <= 806 {
						pz.Rejected = true
					}
					if step == "l" || pz.Rejected {
						pz.Verdict = st.Ret
						open = -1
					}
				}
			}
			ld.Steps = append(ld.Steps, st)
		case ex.Host == apiHost && ex.Path == "/users/login":
			ld.Confirm = ConfirmObservation{
				Tried: true, HTTPStatus: ex.Status, Status: d.allowed(replyCode(ex)), SetCookies: setCookieSummary(ex),
			}
		case ex.Host == apiHost:
			// 登录后检查会话的 users/me，结果在 Check 里。
		default:
			visit := safeHost(ex.Host) + "：HTTP " + fmt.Sprint(ex.Status)
			if ex.Err != nil {
				visit = safeHost(ex.Host) + "：没拿到回复（" + probeErrorText(ex.Err) + "）"
			}
			if sc := setCookieSummary(ex); len(sc) > 0 {
				visit += "，种下 " + strings.Join(sc, "、")
			}
			ld.NextURLs.Visits = append(ld.NextURLs.Visits, visit)
		}
	}
}

// setsSessionCookie 报告这次回复有没有种下（不是删除）NTES_SESS。
func setsSessionCookie(ex *exchange) bool {
	for _, line := range ex.Header.Values("Set-Cookie") {
		if hc, err := http.ParseSetCookie(line); err == nil && hc.Name == sessionCookieName && hc.Value != "" && !setCookieDeletes(hc, ex.End) {
			return true
		}
	}
	return false
}

// observeNextURLs 记下 nextUrls：个数、主机、有几个是 go 步、有几个不在信任名单里。返回个数（不是数组时为 0）。
func (d *diagnosis) observeNextURLs(ld *LoginDiagnosis, raw json.RawMessage) int {
	var list []json.RawMessage
	n := &ld.NextURLs
	n.Present = true
	if json.Unmarshal(raw, &list) != nil {
		return 0
	}
	*n = NextURLObservation{Present: true, Count: len(list), Visits: n.Visits}
	var hosts counter
	for _, item := range list {
		text := strings.TrimSpace(flexOf(item).str())
		d.secrets.add(text)
		if u, err := url.Parse(text); err == nil {
			for _, vs := range u.Query() {
				for _, v := range vs {
					d.secrets.add(v)
				}
			}
		}
		u, ok := trustedNextURL(text)
		if !ok {
			n.Untrusted++
			continue
		}
		hosts.add(safeHost(canonicalHost(u)))
		if canonicalHost(u) == ursHost && u.Path == "/dl/zj/mail/go" {
			n.GoSteps++
		}
	}
	n.Hosts = d.enums(&hosts)
	return len(list)
}

// observePuzzle 记下一道题的规模（两位有效数字）。
func (d *diagnosis) observePuzzle(raw json.RawMessage) PuzzleObservation {
	var info powInfo
	_ = json.Unmarshal(raw, &info)
	var args powArgs
	_ = json.Unmarshal(info.Args, &args)
	var pz PuzzleObservation
	if t, ok := args.T.integer(); ok {
		pz.T, pz.HasT = roughly(t), true
	}
	if v, ok := info.MinTime.integer(); ok {
		pz.MinTime, pz.HasMinTime = roughly(v), true
	}
	if v, ok := info.MaxTime.integer(); ok {
		pz.MaxTime, pz.HasMaxTime = roughly(v), true
	}
	if mod, ok := parseHex(hexText(args.Mod)); ok && mod != nil {
		pz.ModBits = mod.BitLen()
	}
	if info.NeedCheck.present() {
		pz.NeedCheck = d.allowed(enumValue(mustRaw(info.NeedCheck)))
	}
	if info.HashFunc.present() {
		pz.HashFunc = d.allowed(enumValue(mustRaw(info.HashFunc)))
	}
	return pz
}

// mustRaw 把一个 flex 还原成 JSON（给 enumValue 用）。
func mustRaw(f flex) (json.RawMessage, bool) {
	switch f.kind {
	case flexMissing:
		return nil, false
	case flexNull:
		return json.RawMessage("null"), true
	case flexString:
		b, _ := json.Marshal(f.text)
		return b, true
	case flexOther:
		return json.RawMessage("{}"), true
	}
	return json.RawMessage(f.text), true
}

// roughly 把一个数保留两位有效数字（报告只给数量级）。
func roughly(n int64) int64 {
	if n < 0 || n > math.MaxInt64/100 {
		return n // 负数、大得离谱的数不是正常的题，原样给出
	}
	scale := int64(1)
	for n/scale >= 100 {
		scale *= 10
	}
	q, r := n/scale, n%scale
	if 2*r >= scale {
		q++
	}
	return q * scale
}
