package netease

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
)

// 登录模式的探测：用 login_test.go 的假网易（会解密每一步的参数、按密码判断）。

const usersMeOK = `{"status":"ok","data":{"nickname":"昵称SECRET","uid":"UID-SECRET-1"}}`

func TestDiagnoseLoginHappyPath(t *testing.T) {
	f, c, _ := newFakeNetEase(t)
	f.on("/users/me", reply(usersMeOK))
	var progress []string
	r, sess := c.DiagnoseLogin(context.Background(), LoginProbe{
		Email: testEmail, Password: testPassword,
		Progress: func(n int, what string) { progress = append(progress, what) },
	})
	ld := r.Login
	if r.Mode != DiagnoseLoginMode || r.Cookie != nil || !ld.Success || sess == nil || !sess.Has("NTES_SESS") {
		t.Fatalf("应登录成功：%+v", ld)
	}
	var steps []string
	for _, st := range ld.Steps {
		steps = append(steps, st.Step)
	}
	if !slices.Equal(steps, []string{"ini", "powGetP", "gt", "l"}) {
		t.Fatalf("步骤：%v", steps)
	}
	ini, power, gt, l := ld.Steps[0], ld.Steps[1], ld.Steps[2], ld.Steps[3]
	if ini.Ret != `"201"` || ini.CapFlag != "0" || !ini.HasCapID || ini.CapIDChanged || ini.HTTPStatus != 200 ||
		!slices.Equal(ini.SetCookies, []string{"l_s_device（仅 dl.reg.163.com）"}) {
		t.Errorf("ini：%+v", ini)
	}
	if !power.HasPuzzle || !gt.HasTicket || l.NextURLs != -1 || !slices.Equal(l.SetCookies, []string{"NTES_SESS（.163.com）"}) {
		t.Errorf("powGetP %+v / gt %+v / l %+v", power, gt, l)
	}
	// 题：t=50、minTime=30、maxTime=2000（两位有效数字），模数 64 位；算完等够 30 毫秒才交
	if len(ld.Puzzles) != 1 {
		t.Fatalf("%+v", ld.Puzzles)
	}
	pz := ld.Puzzles[0]
	if pz.T != 50 || pz.MinTime != 30 || pz.MaxTime != 2000 || !pz.HasT || pz.ModBits != 64 || pz.HashFunc != `"VDF_FUNCTION"` ||
		pz.NeedCheck != "true" || !pz.Solved || pz.Solve != 30*time.Millisecond || pz.Waited != 30*time.Millisecond ||
		pz.Verdict != `"201"` || pz.Rejected {
		t.Errorf("题：%+v", pz)
	}
	if ld.SessSetBy != "登录步骤 l" || ld.NextURLs.Present || len(ld.Captchas) != 0 {
		t.Errorf("%+v", ld)
	}
	if c := ld.Confirm; !c.Tried || c.HTTPStatus != 200 || c.Status != `"ok"` {
		t.Errorf("users/login：%+v", c)
	}
	if !ld.Check.OK || !slices.Contains(ld.Result, "NTES_SESS（.163.com）") || !slices.Contains(ld.Result, "l_s_device（仅 dl.reg.163.com）") {
		t.Errorf("登录后的会话：%+v %v", ld.Check, ld.Result)
	}
	if len(r.Mismatches) != 0 {
		t.Errorf("不符：%v", r.Mismatches)
	}
	if want := []string{"登录步骤 ini", "登录步骤 powGetP", "登录步骤 gt", "登录步骤 l", "登录确认 users/login", "账号信息 users/me（登录后检查会话）"}; !slices.Equal(progress, want) {
		t.Errorf("进度：%v", progress)
	}
	text := r.Text()
	for _, want := range []string{"登录成功", "t 约 50 次，minTime 约 30 毫秒，maxTime 约 2000 毫秒，模数 64 位", "题解被接受了",
		"l 的回复里没有 nextUrls", "NTES_SESS 是在“登录步骤 l”的回复里种下的", "这次登录没有要求验证码", "用新会话调账号信息：成功"} {
		if !strings.Contains(text, want) {
			t.Errorf("报告里缺“%s”：\n%s", want, text)
		}
	}
	assertClean(t, r, testEmail, testPassword, "someone", "sess-from-login", "ticket-1")
}

// 敏感原文（邮箱、密码、Cookie 的值、票据、nextUrl 里的一次性票据、验证结果、昵称）一样都不能进报告。
func TestDiagnoseLoginReportHasNoSecrets(t *testing.T) {
	f, c, _ := newFakeNetEase(t)
	f.on("ini", reply(`{"ret":"201","capFlag":0,"capId":"`+testSmartID+`"}`, "l_s_device=DEV-SECRET-0001; Path=/; Max-Age=86400"))
	f.on("gt", reply(`{"ret":"201","tk":"TK-SECRET-0001"}`))
	f.on("l",
		reply(`{"ret":"447","capId":"`+strings.Repeat("b", 32)+`"}`, "URS_RISK=RISK-SECRET-0001; Path=/"),
		reply(`{"ret":"201","nextUrls":["https://dl.reg.163.com/dl/zj/mail/go?ticket=TICKET-SECRET-0001&pd=x19_developer","https://passport.126.com/sync?ticket=TICKET-SECRET-0002"]}`,
			"NTES_SESS=SESS-SECRET-0001; Domain=.163.com; Path=/; Secure"))
	f.on("go", reply(`{"ret":"201"}`, "S_INFO=SINFO-SECRET-0001; Domain=.163.com; Path=/"))
	f.page("passport.126.com/sync", reply("", "P_INFO=PINFO-SECRET-0001; Domain=.126.com; Path=/"))
	f.on("/users/login", reply(`{"status":"ok","data":{"urs":"`+testEmail+`"}}`, "mc_login=MCLOGIN-SECRET-0001; Path=/"))
	f.on("/users/me", reply(usersMeOK))
	var gotKind, gotID string
	r, sess := c.DiagnoseLogin(context.Background(), LoginProbe{
		Email: testEmail, Password: testPassword,
		Captcha: func(ctx context.Context, kind, id string, round int) (string, error) {
			gotKind, gotID = kind, id
			return "VALIDATE-SECRET-0001", nil
		},
	})
	ld := r.Login
	if !ld.Success || sess == nil || gotKind != CaptchaSmart || gotID != strings.Repeat("b", 32) {
		t.Fatalf("%+v kind=%s", ld, gotKind)
	}
	if len(ld.Captchas) != 1 || ld.Captchas[0].Kind != CaptchaSmart || ld.Captchas[0].Ret != 447 ||
		ld.Captchas[0].IDSource != "智能验证的 capId" || ld.Captchas[0].Outcome != `校验步骤 vfscp 回 ret="201"，之后登录成功` {
		t.Errorf("验证码：%+v", ld.Captchas)
	}
	// l 回 447 时带了和 ini 不同的 capId
	var l447 *LoginStep
	for i := range ld.Steps {
		if ld.Steps[i].Step == "l" && ld.Steps[i].Ret == `"447"` {
			l447 = &ld.Steps[i]
		}
	}
	if l447 == nil || !l447.HasCapID || !l447.CapIDChanged {
		t.Errorf("447 的那一步：%+v", l447)
	}
	// 两道题：第一轮 l 回 447（要验证码，不是题解的问题），第二轮被接受；每道题只算自己那一次等待
	if len(ld.Puzzles) != 2 || ld.Puzzles[0].Verdict != `"447"` || ld.Puzzles[1].Verdict != `"201"` ||
		ld.Puzzles[0].Waited != 30*time.Millisecond || ld.Puzzles[1].Waited != 30*time.Millisecond ||
		ld.Puzzles[0].Waited > ld.Puzzles[0].Solve {
		t.Errorf("题：%+v", ld.Puzzles)
	}
	if text := r.Text(); !strings.Contains(text, `回了 ret="447"，不是题解的问题`) || !strings.Contains(text, `回了 ret="201"，题解被接受了`) {
		t.Error(text)
	}
	n := ld.NextURLs
	if !n.Present || n.Count != 2 || n.GoSteps != 1 || n.Untrusted != 0 ||
		!slices.Equal(n.Hosts, []ValueCount{{"dl.reg.163.com", 1}, {"passport.126.com", 1}}) ||
		!slices.Equal(n.Visits, []string{"passport.126.com：HTTP 200，种下 P_INFO（.126.com）"}) {
		t.Errorf("nextUrls：%+v", n)
	}
	if ld.SessSetBy != "登录步骤 l" || !slices.Equal(ld.Confirm.SetCookies, []string{"mc_login（仅 mc-launcher.webapp.163.com）"}) {
		t.Errorf("%q %+v", ld.SessSetBy, ld.Confirm)
	}
	text := r.Text()
	if !strings.Contains(text, "l 回 447 时带了 capId，和之前拿到的不同") || !strings.Contains(text, "访问 passport.126.com：HTTP 200") {
		t.Error(text)
	}
	assertClean(t, r, testEmail, testPassword, "someone", "example.com", strings.Repeat("b", 32), testSmartID)
}

func TestDiagnoseLoginSessSetByGoStepAndUntrustedNextURL(t *testing.T) {
	f, c, _ := newFakeNetEase(t)
	f.on("l", reply(`{"ret":"201","nextUrls":["https://dl.reg.163.com/dl/zj/mail/go?ticket=TICKET-SECRET-1","https://evil.example/steal?t=TICKET-SECRET-2"]}`))
	f.on("go", reply(`{"ret":"201"}`, sessCookie))
	f.on("/users/me", reply(usersMeOK))
	r, sess := c.DiagnoseLogin(context.Background(), LoginProbe{Email: testEmail, Password: testPassword})
	ld := r.Login
	if !ld.Success || sess == nil || ld.SessSetBy != "登录步骤 go" || ld.NextURLs.GoSteps != 1 || ld.NextURLs.Untrusted != 1 {
		t.Fatalf("%+v", ld)
	}
	if !strings.Contains(r.Text(), "登录 Cookie 要经过 nextUrls 里的 go 步才种下") {
		t.Error(r.Text())
	}
	if !slices.ContainsFunc(r.Mismatches, func(m string) bool { return strings.Contains(m, "1 个地址不在本包的信任名单里") }) {
		t.Errorf("%v", r.Mismatches)
	}
	assertClean(t, r, testEmail, testPassword, "evil.example/steal")
}

func TestDiagnoseLoginPuzzleRejected(t *testing.T) {
	f, c, _ := newFakeNetEase(t)
	f.on("l", reply(`{"ret":"806"}`))
	r, sess := c.DiagnoseLogin(context.Background(), LoginProbe{Email: testEmail, Password: testPassword})
	ld := r.Login
	if ld.Success || sess != nil || ld.FailRet != 806 || ld.FailReason != "网易登录的安全校验未通过" {
		t.Fatalf("%+v", ld)
	}
	// 本包整轮重试 3 次：3 道题都被判失败
	if len(ld.Puzzles) != 3 || !ld.Puzzles[0].Rejected || !ld.Puzzles[2].Rejected || ld.Puzzles[1].Verdict != `"806"` {
		t.Fatalf("%+v", ld.Puzzles)
	}
	if !slices.ContainsFunc(r.Mismatches, func(m string) bool { return strings.Contains(m, "工作量证明题被判校验失败") }) {
		t.Errorf("%v", r.Mismatches)
	}
	if !strings.Contains(r.Text(), "被判校验失败（ret=\"806\"）") {
		t.Error(r.Text())
	}
	assertClean(t, r, testEmail, testPassword)
}

func TestDiagnoseLoginCaptchaNotCompleted(t *testing.T) {
	for _, tc := range []struct {
		name    string
		captcha func(context.Context, string, string, int) (string, error)
		outcome string
	}{
		{"超时", func(context.Context, string, string, int) (string, error) {
			return "", errors.New("等了 5 分钟没有收到验证结果")
		}, "没有完成：等了 5 分钟没有收到验证结果"},
		{"没有验证码页面", nil, "需要验证码，但这次没有提供验证码页面"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, c, _ := newFakeNetEase(t)
			f.on("l", reply(`{"ret":"445"}`))
			r, sess := c.DiagnoseLogin(context.Background(), LoginProbe{Email: testEmail, Password: testPassword, Captcha: tc.captcha})
			ld := r.Login
			if ld.Success || sess != nil || ld.FailReason != "网易要求验证码，验证没有完成" || ld.FailRet != 445 {
				t.Fatalf("%+v", ld)
			}
			if len(ld.Captchas) != 1 || ld.Captchas[0].Kind != CaptchaClick || ld.Captchas[0].Outcome != tc.outcome ||
				ld.Captchas[0].IDSource != "开发者平台的易盾 productKey" {
				t.Fatalf("%+v", ld.Captchas)
			}
			if len(f.find("vfccp")) != 0 {
				t.Fatal("验证没完成时不该提交校验")
			}
			if !strings.Contains(r.Text(), "网易要求点选验证") {
				t.Error(r.Text())
			}
			assertClean(t, r, testEmail, testPassword)
		})
	}
}

func TestDiagnoseLoginCaptchaRoundsAreLimited(t *testing.T) {
	f, c, _ := newFakeNetEase(t)
	f.on("l", reply(`{"ret":"444"}`))
	f.on("vftcp", reply(`{"ret":"442"}`))
	rounds := 0
	r, _ := c.DiagnoseLogin(context.Background(), LoginProbe{Email: testEmail, Password: testPassword,
		Captcha: func(context.Context, string, string, int) (string, error) { rounds++; return "v", nil }})
	ld := r.Login
	if rounds != diagMaxCaptchaRounds || len(ld.Captchas) != diagMaxCaptchaRounds+1 ||
		ld.Captchas[diagMaxCaptchaRounds].Outcome != "验证次数太多，不再继续" ||
		ld.Captchas[0].Outcome != `校验步骤 vftcp 回 ret="442"，网易判定验证没通过，要求重做` {
		t.Fatalf("%d %+v", rounds, ld.Captchas)
	}
}

func TestDiagnoseLoginModeTextIsHidden(t *testing.T) {
	f, c, _ := newFakeNetEase(t)
	f.on("l", reply(`{"ret":"421","mode":{"txt0":"您的账号MODE-SECRET绑定的手机138****1234存在风险"}}`))
	r, _ := c.DiagnoseLogin(context.Background(), LoginProbe{Email: testEmail, Password: testPassword})
	ld := r.Login
	if ld.FailRet != 421 || !ld.ModeText || ld.FailReason != "网易账号存在安全风险" {
		t.Fatalf("%+v", ld)
	}
	if !ld.Steps[3].HasMode || !strings.Contains(r.Text(), "附带了一段说明文字，可能含个人信息，报告里不显示") {
		t.Error(r.Text())
	}
	assertClean(t, r, "MODE", "138****1234", testEmail, testPassword)
}

func TestDiagnoseLoginWrongPasswordAndUnknownRet(t *testing.T) {
	_, c, _ := newFakeNetEase(t)
	r, sess := c.DiagnoseLogin(context.Background(), LoginProbe{Email: testEmail, Password: "wrong-password"})
	if ld := r.Login; sess != nil || ld.FailRet != 413 || ld.FailReason != "网易账号或密码错误" || len(r.Mismatches) != 0 {
		t.Fatalf("%+v %v", ld, r.Mismatches)
	}
	assertClean(t, r, testEmail, "wrong-password")

	f, c, _ := newFakeNetEase(t)
	f.on("l", reply(`{"ret":"777","dt":"09"}`))
	r, _ = c.DiagnoseLogin(context.Background(), LoginProbe{Email: testEmail, Password: testPassword})
	if ld := r.Login; ld.FailRet != 777 || ld.FailDetail != `"09"` || ld.FailReason != "网易登录失败（ret=777, dt=09）" {
		t.Fatalf("%+v", ld)
	}
	if !slices.ContainsFunc(r.Mismatches, func(m string) bool { return strings.Contains(m, "文案表里没有的 ret=777") }) {
		t.Errorf("%v", r.Mismatches)
	}
}

func TestDiagnoseLoginSessionUnusable(t *testing.T) {
	f, c, _ := newFakeNetEase(t)
	f.on("/users/me", reply(`{"status":"no_login"}`))
	r, sess := c.DiagnoseLogin(context.Background(), LoginProbe{Email: testEmail, Password: testPassword})
	ld := r.Login
	if !ld.Success || sess == nil || ld.Check.OK || !ld.Check.NotLoggedIn {
		t.Fatalf("%+v", ld)
	}
	if !slices.ContainsFunc(r.Mismatches, func(m string) bool {
		return strings.Contains(m, "登录成功了，但用新会话调账号信息不成功")
	}) ||
		!strings.Contains(r.Text(), "开发者平台却不认这份会话") {
		t.Errorf("%v\n%s", r.Mismatches, r.Text())
	}
}

func TestDiagnoseLoginReplaysDeviceCookies(t *testing.T) {
	f, c, _ := newFakeNetEase(t)
	f.on("/users/me", reply(usersMeOK))
	_, first := c.DiagnoseLogin(context.Background(), LoginProbe{Email: testEmail, Password: testPassword})
	if first == nil {
		t.Fatal("第一次应登录成功")
	}
	r, _ := c.DiagnoseLogin(context.Background(), LoginProbe{Email: testEmail, Password: testPassword, Device: first})
	if ld := r.Login; !slices.Equal(ld.DeviceCookies, []string{"l_s_device（仅 dl.reg.163.com）"}) || !ld.Success {
		t.Fatalf("%+v", ld)
	}
	if !strings.Contains(r.Text(), "带上了上次保存的 1 个设备 Cookie") {
		t.Error(r.Text())
	}
}

func TestDiagnoseLoginEmptyInput(t *testing.T) {
	f, c, _ := newFakeNetEase(t)
	r, sess := c.DiagnoseLogin(context.Background(), LoginProbe{Email: " ", Password: ""})
	if sess != nil || r.Login.FailReason != "邮箱或密码是空的，没有登录" || len(f.allCalls()) != 0 || len(r.Requests) != 0 {
		t.Fatalf("%+v", r.Login)
	}
}

func TestDiagnoseLoginDoesNotPace(t *testing.T) {
	f, c, clock := newFakeNetEase(t)
	f.on("/users/me", reply(usersMeOK))
	c.DiagnoseLogin(context.Background(), LoginProbe{Email: testEmail, Password: testPassword})
	// 只有解题时等的 30 毫秒：登录照平台平时的节奏走，不额外插等待
	if got := clock.Sleeps(); !slices.Equal(got, []time.Duration{30 * time.Millisecond}) {
		t.Fatalf("%v", got)
	}
}

func TestRoughly(t *testing.T) {
	for in, want := range map[int64]int64{0: 0, 7: 7, 99: 99, 100: 100, 123: 120, 125: 130, 1049: 1000, 1050: 1100, 123456: 120000, 4999999: 5000000, -5: -5} {
		if got := roughly(in); got != want {
			t.Errorf("%d → %d，应为 %d", in, got, want)
		}
	}
}
