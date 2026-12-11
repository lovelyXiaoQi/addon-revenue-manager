package iam

import (
	"strings"
	"testing"

	"github.com/pquerna/otp"

	"arris/internal/brand"
)

// b150：验证器应用里的发行方是团队名称：没设过时是「组件管理平台」；设了名称以后新绑定（含换绑）的用新名称，地址里按 UTF-8
// 转义；标签里名称自带的冒号换成全角的，验证器拆"发行方:用户名"时拆得对。
func TestTOTPIssuerFollowsBrandName(t *testing.T) {
	e := newEnv(t)
	user := e.makeUser("member1", userOpts{roles: []string{"member"}})
	_, p := e.sessionP(user)
	issuer := func(uri string) string {
		t.Helper()
		key, err := otp.NewKeyFromURL(uri)
		if err != nil {
			t.Fatalf("%s：%v", uri, err)
		}
		if key.AccountName() != "member1" {
			t.Fatalf("账号名：%s", uri)
		}
		return key.Issuer()
	}
	setup, err := e.svc.TOTPSetup(e.ctx, p, TOTPSetupInput{Password: testPassword})
	if err != nil {
		t.Fatal(err)
	}
	if got := issuer(setup.OTPAuthURI); got != "组件管理平台" {
		t.Fatalf("没设过名称：%q（%s）", got, setup.OTPAuthURI)
	}

	if _, err := (&brand.Store{DB: e.conn}).SetName(e.ctx, "星河:工作室 A&B", 0); err != nil {
		t.Fatal(err)
	}
	setup, err = e.svc.TOTPSetup(e.ctx, p, TOTPSetupInput{Password: testPassword})
	if err != nil {
		t.Fatal(err)
	}
	// 标签里发行方自带的冒号换成全角的（不和分隔用的冒号混淆），issuer 参数照原样。
	want := "otpauth://totp/%E6%98%9F%E6%B2%B3%EF%BC%9A%E5%B7%A5%E4%BD%9C%E5%AE%A4%20A%26B:member1?secret=" + setup.Secret +
		"&issuer=%E6%98%9F%E6%B2%B3%3A%E5%B7%A5%E4%BD%9C%E5%AE%A4%20A%26B"
	if setup.OTPAuthURI != want || issuer(setup.OTPAuthURI) != "星河:工作室 A&B" {
		t.Fatalf("设了名称：%s", setup.OTPAuthURI)
	}

	// 确认绑定，改名，再换绑：换绑时也用此刻的名称。
	res, err := e.svc.TOTPEnable(e.ctx, p, e.totp(setup.Secret, 0))
	if err != nil {
		t.Fatal(err)
	}
	p = e.reload(res.Session.Token)
	if _, err := (&brand.Store{DB: e.conn}).SetName(e.ctx, "银河", 0); err != nil {
		t.Fatal(err)
	}
	setup, err = e.svc.TOTPSetup(e.ctx, p, TOTPSetupInput{Password: testPassword, Code: res.Codes[0]})
	if err != nil {
		t.Fatal(err)
	}
	if got := issuer(setup.OTPAuthURI); got != "银河" || !strings.HasPrefix(setup.OTPAuthURI, "otpauth://totp/%E9%93%B6%E6%B2%B3:member1?") {
		t.Fatalf("换绑：%q（%s）", got, setup.OTPAuthURI)
	}
}
