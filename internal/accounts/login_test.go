package accounts

import (
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestLoginStoresEncryptedCredentials(t *testing.T) {
	h := newHarness(t)
	id := h.create("账号 1")
	c, err := h.m.Login(h.ctx, id, "  "+testEmail+" ", testPassword, true, 1)
	if err != nil || c != nil {
		t.Fatalf("%v %+v", err, c)
	}
	if want := []string{"ini", "powGetP", "gt", "l", "/users/login", "/users/me"}; !slices.Equal(h.f.names(), want) {
		t.Fatalf("步骤：%v", h.f.names())
	}
	a, err := h.m.Get(h.ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if a.SessionState != StateOK || !a.HasPassword || a.EmailMasked != "mo***@example.net" || a.Nickname != "测试开发者" ||
		a.LastLoginAt == nil || a.LastOKAt == nil || a.LastError != "" {
		t.Fatalf("%+v", a)
	}
	s := h.stored(id)
	if s.email.String != testEmail {
		t.Fatalf("邮箱：%q", s.email.String)
	}
	// 库里是密文；两种用途互相解不开。
	if !strings.HasPrefix(s.passwordEnc.String, "v1:") || strings.Contains(s.passwordEnc.String, testPassword) {
		t.Fatalf("密码不是密文：%q", s.passwordEnc.String)
	}
	if pw, err := h.box.DecryptString(s.passwordEnc.String, PurposePassword); err != nil || pw != testPassword {
		t.Fatalf("解密码：%q %v", pw, err)
	}
	if _, err := h.box.Decrypt(s.passwordEnc.String, PurposeSession); err == nil {
		t.Fatal("密码的密文不该能当会话解开")
	}
	if !strings.HasPrefix(s.cookiesEnc.String, "v1:") || strings.Contains(s.cookiesEnc.String, "sess-from-login") {
		t.Fatalf("会话不是密文：%q", s.cookiesEnc.String)
	}
	if _, err := h.box.Decrypt(s.cookiesEnc.String, PurposePassword); err == nil {
		t.Fatal("会话的密文不该能当密码解开")
	}
	// 存的是整个 Cookie 罐：登录 Cookie 和设备 Cookie 都在
	session := h.sessionJSON(id)
	if !strings.Contains(session, `"sess-from-login-1"`) || !strings.Contains(session, `"l_s_device"`) {
		t.Fatalf("会话：%s", session)
	}
}

func TestLoginSavePasswordOrNot(t *testing.T) {
	h := newHarness(t)
	id := h.create("账号 1")
	if _, err := h.m.Login(h.ctx, id, testEmail, testPassword, false, 1); err != nil {
		t.Fatal(err)
	}
	if s := h.stored(id); s.passwordEnc.Valid || !s.cookiesEnc.Valid || s.state != StateOK {
		t.Fatalf("不保存密码：%+v", s)
	}
	if a, _ := h.m.Get(h.ctx, id); a.HasPassword {
		t.Fatal("HasPassword 应为假")
	}
	if _, err := h.m.Login(h.ctx, id, testEmail, testPassword, true, 1); err != nil {
		t.Fatal(err)
	}
	if a, _ := h.m.Get(h.ctx, id); !a.HasPassword {
		t.Fatal("保存了密码")
	}
	// 再用"不保存"登录一次：原来存的密码清掉，免得之后拿它自动重新登录
	if _, err := h.m.Login(h.ctx, id, testEmail, testPassword, false, 1); err != nil {
		t.Fatal(err)
	}
	if s := h.stored(id); s.passwordEnc.Valid {
		t.Fatal("不保存密码时应清掉原来的")
	}
}

func TestLoginRefusedKeepsWorkingCredentials(t *testing.T) {
	h := newHarness(t)
	id := h.withLogin("账号 1")
	before := h.stored(id)

	h.f.script("l", ursReply{body: `{"ret":"413"}`})
	_, err := h.m.Login(h.ctx, id, "second.maker@example.net", "wrong-password", true, 1)
	if codeOf(t, err) != "netease_login_failed" || statusOf(t, err) != http.StatusBadRequest {
		t.Fatalf("%v", err)
	}
	if lf := asLoginFailed(t, err); lf.Ret != 413 || err.Error() != "网易账号或密码错误" {
		t.Fatalf("%d %q", lf.Ret, err.Error())
	}
	after := h.stored(id)
	if after.email != before.email || after.passwordEnc != before.passwordEnc || after.cookiesEnc != before.cookiesEnc ||
		after.state != StateOK || after.lastError != "" {
		t.Fatalf("被拒的登录不该改动原来的凭据：%+v", after)
	}

	// 风控时把网易自己的说明带给界面
	h.f.script("l", ursReply{body: `{"ret":"421","mode":{"txt0":"您的账号存在风险<br>请到 <b>网易账号中心</b> 处理"}}`})
	_, err = h.m.Login(h.ctx, id, testEmail, testPassword, true, 1)
	if err == nil || err.Error() != "网易：您的账号存在风险 请到 网易账号中心 处理" {
		t.Fatalf("%v", err)
	}
}

func TestLoginInputValidation(t *testing.T) {
	h := newHarness(t)
	id := h.create("账号 1")
	cases := []struct{ email, password string }{
		{"ab", testPassword},
		{strings.Repeat("a", 101), testPassword},
		{"bad@line\nbreak.test", testPassword},
		{testEmail, ""},
		{testEmail, strings.Repeat("p", 129)},
	}
	for _, c := range cases {
		if _, err := h.m.Login(h.ctx, id, c.email, c.password, true, 1); codeOf(t, err) != "invalid_input" {
			t.Errorf("%q / %d 个字符的密码：%v", c.email, len(c.password), err)
		}
	}
	if len(h.f.allCalls()) != 0 {
		t.Fatalf("输入不对时不该调网易：%v", h.f.names())
	}
}

func TestLoginReplaysDeviceCookiesOfTheSameEmail(t *testing.T) {
	h := newHarness(t)
	id := h.withLogin("账号 1") // ini 种下 l_s_device=dev-1

	if _, err := h.m.Login(h.ctx, id, strings.ToUpper(testEmail), testPassword, true, 1); err != nil {
		t.Fatal(err)
	}
	if ini := h.f.find("ini")[0]; ini.cookie != "l_s_device=dev-1" {
		t.Fatalf("同一个邮箱再登录，ini 应带上设备 Cookie：%q", ini.cookie)
	}
	if l := h.f.find("l")[0]; strings.Contains(l.cookie, "NTES_SESS") {
		t.Fatalf("旧的 NTES_SESS 不能带进新的登录：%q", l.cookie)
	}
	h.f.reset()
	if _, err := h.m.Login(h.ctx, id, "third.maker@example.net", testPassword, true, 1); err != nil {
		t.Fatal(err)
	}
	if ini := h.f.find("ini")[0]; ini.cookie != "" {
		t.Fatalf("换了邮箱不带设备 Cookie：%q", ini.cookie)
	}
}

func TestLoginWithCaptcha(t *testing.T) {
	h := newHarness(t)
	id := h.create("账号 1")
	h.f.script("l", ursReply{body: `{"ret":"447"}`}, ursReply{body: `{"ret":"201"}`, grant: true})

	c, err := h.m.Login(h.ctx, id, testEmail, testPassword, true, 7)
	if err != nil || c == nil {
		t.Fatalf("%v %+v", err, c)
	}
	if c.Kind != "smart" || c.CaptchaID != smartID || c.AccountID != id || c.Origin != ChallengeLogin ||
		c.ID == "" || c.ExpiresAt != h.clock.Now().Add(5*time.Minute).Unix() {
		t.Fatalf("%+v", c)
	}
	if s := h.stored(id); s.state != StateNone || s.email.Valid || s.passwordEnc.Valid || s.cookiesEnc.Valid {
		t.Fatalf("过验证码之前什么都不存：%+v", s)
	}
	if got, ok := h.m.LookupChallenge(c.ID, 7); !ok || *got != *c {
		t.Fatalf("LookupChallenge：%+v %v", got, ok)
	}

	next, err := h.m.AnswerChallenge(h.ctx, c.ID, " validate-token ", 7)
	if err != nil || next != nil {
		t.Fatalf("%v %+v", err, next)
	}
	if want := []string{"ini", "powGetP", "gt", "l", "vfscp", "powGetP", "gt", "l", "/users/login", "/users/me"}; !slices.Equal(h.f.names(), want) {
		t.Fatalf("步骤：%v", h.f.names())
	}
	a, _ := h.m.Get(h.ctx, id)
	if a.SessionState != StateOK || !a.HasPassword || a.EmailMasked != "mo***@example.net" {
		t.Fatalf("%+v", a)
	}
	// 回答过的挑战作废
	if _, err := h.m.AnswerChallenge(h.ctx, c.ID, "again", 7); codeOf(t, err) != "netease_challenge_expired" ||
		statusOf(t, err) != http.StatusNotFound || err.Error() != "安全验证已过期" {
		t.Fatalf("%v", err)
	}
	if h.challengeCount() != 0 {
		t.Fatal("完成的挑战应从内存里删掉")
	}
}

func TestCaptchaWrongAnswerAsksAgain(t *testing.T) {
	h := newHarness(t)
	id := h.create("账号 1")
	h.f.script("l", ursReply{body: `{"ret":"444"}`}, ursReply{body: `{"ret":"201"}`, grant: true})
	h.f.script("vftcp", ursReply{body: `{"ret":"442"}`}, ursReply{body: `{"ret":"201"}`})

	first, err := h.m.Login(h.ctx, id, testEmail, testPassword, true, 1)
	if err != nil || first.Kind != "slide" {
		t.Fatalf("%v %+v", err, first)
	}
	again, err := h.m.AnswerChallenge(h.ctx, first.ID, "wrong", 1)
	if err != nil || again == nil || again.Kind != "slide" || again.ID == first.ID || again.Origin != ChallengeLogin {
		t.Fatalf("答错后应再来一道：%v %+v", err, again)
	}
	if _, err := h.m.AnswerChallenge(h.ctx, first.ID, "x", 1); codeOf(t, err) != "netease_challenge_expired" {
		t.Fatalf("旧的挑战应作废：%v", err)
	}
	if next, err := h.m.AnswerChallenge(h.ctx, again.ID, "right", 1); err != nil || next != nil {
		t.Fatalf("%v %+v", err, next)
	}
	if h.f.count("vftcp") != 2 || h.f.count("ini") != 1 {
		t.Fatalf("同一个登录流程继续：%v", h.f.names())
	}
	if s := h.stored(id); s.state != StateOK {
		t.Fatalf("%+v", s)
	}
}

func TestCaptchaRefusedAfterAnswer(t *testing.T) {
	h := newHarness(t)
	id := h.create("账号 1")
	h.f.script("l", ursReply{body: `{"ret":"447"}`})
	h.f.script("vfscp", ursReply{body: `{"ret":"505"}`})
	c, err := h.m.Login(h.ctx, id, testEmail, testPassword, true, 1)
	if err != nil {
		t.Fatal(err)
	}
	_, err = h.m.AnswerChallenge(h.ctx, c.ID, "v", 1)
	if codeOf(t, err) != "netease_login_failed" || err.Error() != "安全验证次数过多" || asLoginFailed(t, err).Ret != 505 {
		t.Fatalf("%v", err)
	}
	if _, err := h.m.AnswerChallenge(h.ctx, c.ID, "v", 1); codeOf(t, err) != "netease_challenge_expired" {
		t.Fatalf("回答过一次就作废：%v", err)
	}
}

func TestChallengeRules(t *testing.T) {
	t.Run("五分钟过期", func(t *testing.T) {
		h := newHarness(t)
		id := h.create("账号 1")
		h.f.script("l", ursReply{body: `{"ret":"447"}`}, ursReply{body: `{"ret":"201"}`, grant: true})
		c, err := h.m.Login(h.ctx, id, testEmail, testPassword, true, 1)
		if err != nil {
			t.Fatal(err)
		}
		h.clock.Advance(4*time.Minute + 59*time.Second)
		if _, ok := h.m.LookupChallenge(c.ID, 1); !ok {
			t.Fatal("还没到 5 分钟")
		}
		h.clock.Advance(time.Second)
		if _, err := h.m.AnswerChallenge(h.ctx, c.ID, "v", 1); codeOf(t, err) != "netease_challenge_expired" {
			t.Fatalf("%v", err)
		}
		if h.challengeCount() != 0 {
			t.Fatal("过期的挑战应清掉")
		}
		if h.f.count("vfscp") != 0 {
			t.Fatal("过期后不该再调网易")
		}
	})

	t.Run("别人不能回答", func(t *testing.T) {
		h := newHarness(t)
		id := h.create("账号 1")
		h.f.script("l", ursReply{body: `{"ret":"447"}`}, ursReply{body: `{"ret":"201"}`, grant: true})
		c, err := h.m.Login(h.ctx, id, testEmail, testPassword, true, 1)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := h.m.AnswerChallenge(h.ctx, c.ID, "v", 2); codeOf(t, err) != "netease_challenge_expired" {
			t.Fatalf("%v", err)
		}
		if _, ok := h.m.LookupChallenge(c.ID, 2); ok {
			t.Fatal("别人查不到")
		}
		if _, err := h.m.AnswerChallenge(h.ctx, c.ID, "v", 1); err != nil {
			t.Fatalf("别人试过之后发起人仍能回答：%v", err)
		}
	})

	t.Run("格式不对不作废", func(t *testing.T) {
		h := newHarness(t)
		id := h.create("账号 1")
		h.f.script("l", ursReply{body: `{"ret":"447"}`}, ursReply{body: `{"ret":"201"}`, grant: true})
		c, err := h.m.Login(h.ctx, id, testEmail, testPassword, true, 1)
		if err != nil {
			t.Fatal(err)
		}
		for _, v := range []string{"", "   ", "a\nb", strings.Repeat("v", 4097)} {
			if _, err := h.m.AnswerChallenge(h.ctx, c.ID, v, 1); codeOf(t, err) != "invalid_input" {
				t.Fatalf("%q：%v", v, err)
			}
		}
		if _, err := h.m.AnswerChallenge(h.ctx, c.ID, "v", 1); err != nil {
			t.Fatalf("格式不对的回答不该让挑战作废：%v", err)
		}
	})

	t.Run("同一用户发起新的就作废旧的", func(t *testing.T) {
		h := newHarness(t)
		a, b := h.create("账号 1"), h.create("账号 2")
		h.f.script("l", ursReply{body: `{"ret":"447"}`}, ursReply{body: `{"ret":"447"}`}, ursReply{body: `{"ret":"447"}`},
			ursReply{body: `{"ret":"201"}`, grant: true})
		other, err := h.m.Login(h.ctx, a, testEmail, testPassword, true, 2)
		if err != nil {
			t.Fatal(err)
		}
		oldOne, err := h.m.Login(h.ctx, a, testEmail, testPassword, true, 1)
		if err != nil {
			t.Fatal(err)
		}
		newOne, err := h.m.Login(h.ctx, b, testEmail, testPassword, true, 1)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := h.m.AnswerChallenge(h.ctx, oldOne.ID, "v", 1); codeOf(t, err) != "netease_challenge_expired" {
			t.Fatalf("旧的应作废：%v", err)
		}
		if _, ok := h.m.LookupChallenge(other.ID, 2); !ok {
			t.Fatal("别人的挑战不受影响")
		}
		if _, err := h.m.AnswerChallenge(h.ctx, newOne.ID, "v", 1); err != nil {
			t.Fatal(err)
		}
		if s := h.stored(b); s.state != StateOK {
			t.Fatalf("%+v", s)
		}
	})

	t.Run("总数有上限", func(t *testing.T) {
		h := newHarness(t)
		id := h.create("账号 1")
		h.f.script("l", ursReply{body: `{"ret":"447"}`})
		var all []*Challenge
		for user := int64(1); user <= 25; user++ {
			c, err := h.m.Login(h.ctx, id, testEmail, testPassword, false, user)
			if err != nil {
				t.Fatal(err)
			}
			all = append(all, c)
		}
		if n := h.challengeCount(); n != maxChallenges {
			t.Fatalf("内存里有 %d 个挑战", n)
		}
		for i, c := range all {
			_, ok := h.m.LookupChallenge(c.ID, int64(i+1))
			if ok != (i >= 5) {
				t.Fatalf("第 %d 个挑战：%v（应挤掉最早的 5 个）", i+1, ok)
			}
		}
	})
}

func TestReloginUsesStoredPassword(t *testing.T) {
	h := newHarness(t)
	id := h.withLogin("账号 1")
	before := h.stored(id)
	h.f.script("l", ursReply{body: `{"ret":"445"}`}, ursReply{body: `{"ret":"201"}`, grant: true})

	c, err := h.m.Relogin(h.ctx, id, 3)
	if err != nil || c == nil || c.Kind != "click" || c.Origin != ChallengeRelogin || c.AccountID != id {
		t.Fatalf("重新登录也可能要验证码：%v %+v", err, c)
	}
	if ini := h.f.find("ini")[0]; ini.cookie != "l_s_device=dev-1" {
		t.Fatalf("重新登录带上设备 Cookie：%q", ini.cookie)
	}
	if next, err := h.m.AnswerChallenge(h.ctx, c.ID, "t", 3); err != nil || next != nil {
		t.Fatalf("%v %+v", err, next)
	}
	after := h.stored(id)
	if after.email != before.email || after.passwordEnc != before.passwordEnc {
		t.Fatal("重新登录不改邮箱和密码")
	}
	if !strings.Contains(h.sessionJSON(id), `"sess-from-login-2"`) || after.state != StateOK {
		t.Fatalf("应换上新会话：%s", h.sessionJSON(id))
	}

	// 没存密码不能重新登录
	cookieOnly := h.withCookie("账号 2", "pasted-1")
	_, err = h.m.Relogin(h.ctx, cookieOnly, 3)
	if codeOf(t, err) != "netease_no_password" || err.Error() != "未保存密码" {
		t.Fatalf("%v", err)
	}
	if len(h.f.allCalls()) != 0 {
		t.Fatal("没存密码时不调网易")
	}
}

func TestReloginFailureIsRecordedAndCoolsDownAutoRelogin(t *testing.T) {
	h := newHarness(t)
	id := h.withLogin("账号 1")
	h.f.script("l", ursReply{body: `{"ret":"413"}`})
	_, err := h.m.Relogin(h.ctx, id, 1)
	if codeOf(t, err) != "netease_login_failed" || asLoginFailed(t, err).Ret != 413 {
		t.Fatalf("%v", err)
	}
	s := h.stored(id)
	if s.state != StateOK || s.lastError != "重新登录失败：网易账号或密码错误" || !s.lastErrorAt.Valid {
		t.Fatalf("手动重新登录失败只记原因，原来的会话可能还能用：%+v", s)
	}
	// 冷却期内会话失效了，也不自动拿这个密码去试
	h.f.revokeAll()
	h.f.script("l")
	h.f.reset()
	if _, err := h.m.ListItems(h.ctx, id, "pe"); err == nil {
		t.Fatal("应失败")
	}
	if h.f.count("l") != 0 {
		t.Fatalf("冷却期内不该自动重新登录：%v", h.f.names())
	}
	h.clock.Advance(31 * time.Minute)
	if _, err := h.m.ListItems(h.ctx, id, "pe"); err != nil {
		t.Fatalf("过了冷却期自动重新登录：%v", err)
	}
	if h.f.count("l") != 1 {
		t.Fatalf("%v", h.f.names())
	}
}

func TestCredentialsChangedWhileWaitingForCaptcha(t *testing.T) {
	t.Run("重新登录期间换了邮箱", func(t *testing.T) {
		h := newHarness(t)
		id := h.withLogin("账号 1")
		h.f.script("l", ursReply{body: `{"ret":"447"}`}, ursReply{body: `{"ret":"201"}`, grant: true})
		c, err := h.m.Relogin(h.ctx, id, 1)
		if err != nil || c == nil {
			t.Fatalf("%v %+v", err, c)
		}
		// 另一个管理员用别的邮箱登录了这个账号
		if _, err := h.m.Login(h.ctx, id, "fourth.maker@example.net", "another-password", true, 2); err != nil {
			t.Fatal(err)
		}
		replaced := h.stored(id)
		_, err = h.m.AnswerChallenge(h.ctx, c.ID, "v", 1)
		if codeOf(t, err) != "netease_credentials_changed" || statusOf(t, err) != http.StatusConflict {
			t.Fatalf("%v", err)
		}
		if after := h.stored(id); after.cookiesEnc != replaced.cookiesEnc || after.email.String != "fourth.maker@example.net" {
			t.Fatal("旧凭据登上的会话不能盖掉新的")
		}
	})

	t.Run("等验证码时清除了凭据", func(t *testing.T) {
		h := newHarness(t)
		id := h.create("账号 1")
		h.f.script("l", ursReply{body: `{"ret":"447"}`}, ursReply{body: `{"ret":"201"}`, grant: true})
		c, err := h.m.Login(h.ctx, id, testEmail, testPassword, true, 1)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := h.m.ClearCredentials(h.ctx, id); err != nil {
			t.Fatal(err)
		}
		if _, err := h.m.AnswerChallenge(h.ctx, c.ID, "v", 1); codeOf(t, err) != "netease_challenge_expired" {
			t.Fatalf("%v", err)
		}
		if s := h.stored(id); s.state != StateNone || s.cookiesEnc.Valid || s.passwordEnc.Valid {
			t.Fatalf("清除后不能被复活：%+v", s)
		}
	})
}

func TestLoginConfirmFindsSessionRejected(t *testing.T) {
	h := newHarness(t)
	id := h.create("账号 1")
	// 登录服务种下了 NTES_SESS，开发者平台却不认它
	h.f.script("l", ursReply{body: `{"ret":"201"}`, extra: "NTES_SESS=unknown-1; Domain=.163.com; Path=/"})
	_, err := h.m.Login(h.ctx, id, testEmail, testPassword, true, 1)
	if codeOf(t, err) != "netease_login_failed" || err.Error() != "网易登录成功，开发者平台仍提示未登录" {
		t.Fatalf("%v", err)
	}
	if s := h.stored(id); s.state != StateExpired || !s.cookiesEnc.Valid {
		t.Fatalf("%+v", s)
	}
}

func TestImportCookie(t *testing.T) {
	h := newHarness(t)
	id := h.create("账号 1")
	h.f.set(func(f *fakeNetEase) { f.nickname = "小明" })
	for i, raw := range []string{
		"NTES_SESS=%s; P_INFO=abc",
		"Cookie: NTES_SESS=%s; other=1",
		"Set-Cookie: NTES_SESS=%s; Domain=.163.com; Path=/; HttpOnly\r\nSet-Cookie: P_INFO=x; Path=/",
		"%s",
		"  NTES_SESS=%s  ",
	} {
		value := "pasted-" + string(rune('a'+i))
		h.f.accept(value)
		h.f.reset()
		a, err := h.m.ImportCookie(h.ctx, id, strings.Replace(raw, "%s", value, 1))
		if err != nil {
			t.Fatalf("%q：%v", raw, err)
		}
		if a.SessionState != StateOK || a.Nickname != "小明" || a.LastLoginAt == nil || a.LastOKAt == nil || a.HasPassword {
			t.Fatalf("%q：%+v", raw, a)
		}
		me := h.f.find("/users/me")
		if len(me) != 1 || !strings.Contains(me[0].cookie, "NTES_SESS="+value) {
			t.Fatalf("%q：先用它取一次账号信息：%+v", raw, me)
		}
		if !strings.Contains(h.sessionJSON(id), `"`+value+`"`) {
			t.Fatalf("%q：应保存", raw)
		}
	}

	before := h.stored(id)
	// 网易不认：不保存
	if _, err := h.m.ImportCookie(h.ctx, id, "NTES_SESS=stale-1"); codeOf(t, err) != "netease_cookie_invalid" {
		t.Fatalf("%v", err)
	}
	// 解析不了：不调网易
	h.f.reset()
	if _, err := h.m.ImportCookie(h.ctx, id, "hello world"); codeOf(t, err) != "bad_cookie" || err.Error() != "Cookie 里没有 NTES_SESS" {
		t.Fatalf("%v", err)
	}
	if len(h.f.allCalls()) != 0 {
		t.Fatal("解析不了时不该调网易")
	}
	// 网易出错：没法确认，也不保存
	h.f.accept("fine-1")
	h.f.scriptAPI("/users/me", apiReply{body: `{"status":"error","msg":"系统繁忙"}`})
	_, err := h.m.ImportCookie(h.ctx, id, "NTES_SESS=fine-1")
	if codeOf(t, err) != "netease_error" || statusOf(t, err) != http.StatusBadGateway || !strings.Contains(err.Error(), "系统繁忙") {
		t.Fatalf("%v", err)
	}
	if after := h.stored(id); after != before {
		t.Fatalf("无效的 Cookie 不该改动任何东西：%+v", after)
	}
}

func TestImportCookieKeepsDeviceCookies(t *testing.T) {
	h := newHarness(t)
	id := h.withLogin("账号 1") // 会话里有 l_s_device=dev-1
	h.f.accept("pasted-1")
	if _, err := h.m.ImportCookie(h.ctx, id, "NTES_SESS=pasted-1; P_INFO=p"); err != nil {
		t.Fatal(err)
	}
	session := h.sessionJSON(id)
	if !strings.Contains(session, `"pasted-1"`) || !strings.Contains(session, `"dev-1"`) || strings.Contains(session, "sess-from-login") {
		t.Fatalf("粘贴的会话加上原来的设备 Cookie：%s", session)
	}
	if s := h.stored(id); s.email.String != testEmail || !s.passwordEnc.Valid {
		t.Fatal("导入 Cookie 不动保存的邮箱和密码")
	}
	h.f.reset()
	if _, err := h.m.Relogin(h.ctx, id, 1); err != nil {
		t.Fatal(err)
	}
	if ini := h.f.find("ini")[0]; ini.cookie != "l_s_device=dev-1" {
		t.Fatalf("导入之后再登录，网易还能认出设备：%q", ini.cookie)
	}
}

func TestClearCredentials(t *testing.T) {
	h := newHarness(t)
	id := h.withLogin("账号 1")
	a, err := h.m.ClearCredentials(h.ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if a.SessionState != StateNone || a.HasPassword || a.EmailMasked != "" || a.LastError != "" || a.Nickname != "测试开发者" {
		t.Fatalf("%+v", a)
	}
	if s := h.stored(id); s.email.Valid || s.passwordEnc.Valid || s.cookiesEnc.Valid || s.state != StateNone {
		t.Fatalf("密文应清空：%+v", s)
	}
	if _, err := h.m.ListItems(h.ctx, id, "pe"); err == nil {
		t.Fatal("清除凭据后不能再拉")
	}
	if len(h.f.allCalls()) != 0 {
		t.Fatal("没有凭据时不调网易")
	}
	if _, err := h.m.Relogin(h.ctx, id, 1); codeOf(t, err) != "netease_no_password" {
		t.Fatalf("%v", err)
	}
}
