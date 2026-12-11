package netease

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"
)

// 密码、Cookie 的值、nextUrl 里的一次性票据、验证码答案，不论哪条错误路径都不能出现在错误信息里；
// 会话和登录流程打印、写日志时也只显示概况。
func TestSecretsNeverReachErrorsOrLogs(t *testing.T) {
	const (
		password = "Pass-SECRET-pw"
		sessVal  = "SESS-SECRET-value"
		devVal   = "DEV-SECRET-value"
		ticket   = "TICKET-SECRET"
		validate = "VALIDATE-SECRET"
	)
	sessSetCookie := "NTES_SESS=" + sessVal + "; Domain=.163.com; Path=/; Secure"
	ctx := context.Background()
	var errs []error
	var printed []any

	f, c, _ := newFakeNetEase(t)
	f.on("ini", reply(`{"ret":"201","capFlag":0,"capId":"`+testSmartID+`"}`, "l_s_device="+devVal+"; Path=/; Max-Age=86400"))

	// 密码错
	_, err := c.NewLogin(testEmail, password, nil).Start(ctx)
	errs = append(errs, err)

	// 要验证码；验证码答案被拒
	f.on("l", reply(`{"ret":"447"}`, sessSetCookie))
	flow := c.NewLogin(testEmail, password, nil)
	_, err = flow.Start(ctx)
	errs = append(errs, err)
	printed = append(printed, flow)
	f.on("vfscp", reply(`{"ret":"505"}`))
	_, err = flow.Answer(ctx, validate)
	errs = append(errs, err)

	// nextUrls 里带票据、而且都失败；最后没拿到 Cookie
	f.on("l", reply(`{"ret":"201","nextUrls":["https://dl.reg.163.com/dl/zj/mail/go?ticket=`+ticket+`","https://a.163.com/x?ticket=`+ticket+`"]}`))
	f.on("go", answer{status: http.StatusInternalServerError})
	f.page("a.163.com/x", answer{status: http.StatusInternalServerError})
	_, err = c.NewLogin(testEmail, password, nil).Start(ctx)
	errs = append(errs, err)

	// 登录成功，拿着带秘密的会话调业务接口出各种错
	f.on("l", reply(`{"ret":"201"}`, sessSetCookie))
	sess, err := c.NewLogin(testEmail, password, nil).Start(ctx)
	if err != nil {
		t.Fatal(err)
	}
	printed = append(printed, sess)
	for _, a := range []answer{
		reply(`{"status":"error","msg":"x"}`),
		{status: http.StatusInternalServerError},
		reply(`{"status":"no_login"}`),
		reply("not json"),
	} {
		f.on("/users/me", a)
		_, err = c.UserInfo(ctx, sess)
		errs = append(errs, err)
	}

	// 连不上
	f.srv.Close()
	_, err = c.NewLogin(testEmail, password, sess).Start(ctx)
	errs = append(errs, err)
	_, err = c.UserInfo(ctx, sess)
	errs = append(errs, err)
	_, err = c.ItemOrders(ctx, sess, PlatformPE, "1", time.Now(), time.Now())
	errs = append(errs, err)

	// 粘贴的 Cookie、存储的会话数据有问题
	_, err = SessionFromCookieHeader("P_INFO=" + sessVal)
	errs = append(errs, err)
	_, err = SessionFromCookieHeader("NTES_SESS=" + sessVal + "\x01")
	errs = append(errs, err)
	var bad Session
	err = json.Unmarshal([]byte(`{"cookies":[{"name":"NTES_SESS","value":"`+sessVal+`;x","domain":".163.com","path":"/"}]}`), &bad)
	errs = append(errs, err)

	secrets := []string{password, sessVal, devVal, ticket, validate}
	for i, err := range errs {
		if err == nil {
			t.Fatalf("第 %d 个场景应出错", i+1)
		}
		text := fmt.Sprintf("%v / %+v / %#v / %s", err, err, err, err.Error())
		for _, s := range secrets {
			if strings.Contains(text, s) {
				t.Errorf("第 %d 个错误泄露了秘密：%s", i+1, text)
			}
		}
	}
	for _, p := range printed {
		var buf bytes.Buffer
		slog.New(slog.NewJSONHandler(&buf, nil)).Info("x", "v", p)
		slog.New(slog.NewTextHandler(&buf, nil)).Info("x", "v", p)
		text := fmt.Sprintf("%v / %+v / %#v / %s", p, p, p, p) + buf.String()
		for _, s := range secrets {
			if strings.Contains(text, s) {
				t.Errorf("打印 %T 泄露了秘密：%s", p, text)
			}
		}
	}

	// 密码只以 RSA 密文出现在发出的请求里
	for _, call := range f.allCalls() {
		raw := fmt.Sprintf("%s %v %v", call.Body, call.Header, call.Payload)
		if strings.Contains(raw, password) {
			t.Fatalf("%s 请求里出现了明文密码", call.name(f.self))
		}
	}
}
