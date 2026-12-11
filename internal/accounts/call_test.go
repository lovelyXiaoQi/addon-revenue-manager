package accounts

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"arris/internal/flow"
)

func TestExpiredSessionReloginsAndRetries(t *testing.T) {
	h := newHarness(t)
	id := h.withLogin("账号 1")
	h.f.set(func(f *fakeNetEase) {
		f.items["pe"] = []fakeItem{{ItemID: testItemID, Name: "青铜重工", Status: "online"}}
	})
	h.f.revokeAll()

	list, err := h.m.ListItems(h.ctx, id, "pe")
	items := list.Items
	if err != nil || len(items) != 1 || items[0].ItemID != testItemID || items[0].Name != "青铜重工" || !list.Complete {
		t.Fatalf("自动重新登录后重试应成功：%+v %v", items, err)
	}
	want := []string{"/items/categories/pe/", "ini", "powGetP", "gt", "l", "/users/login", "/items/categories/pe/"}
	if !slices.Equal(h.f.names(), want) {
		t.Fatalf("步骤：%v", h.f.names())
	}
	if ini := h.f.find("ini")[0]; ini.cookie != "l_s_device=dev-1" {
		t.Fatalf("自动重新登录带上设备 Cookie：%q", ini.cookie)
	}
	if got := kinds(h.takeEvents()); !slices.Equal(got, []string{EventSessionExpired, EventAutoRelogin}) {
		t.Fatalf("事件：%v", got)
	}
	s := h.stored(id)
	if s.state != StateOK || s.lastError != "" || !strings.Contains(h.sessionJSON(id), `"sess-from-login-2"`) {
		t.Fatalf("%+v", s)
	}
}

func TestAutoReloginFailureBacksOff(t *testing.T) {
	h := newHarness(t)
	id := h.withLogin("账号 1")
	h.f.revokeAll()
	h.f.script("l", ursReply{body: `{"ret":"413"}`})

	_, err := h.m.ListItems(h.ctx, id, "pe")
	if !errors.Is(err, flow.ErrAccountUnavailable) || codeOf(t, err) != "netease_unavailable" {
		t.Fatalf("%v", err)
	}
	if !strings.Contains(err.Error(), "网易账号或密码错误") {
		t.Fatalf("应说明原因：%v", err)
	}
	s := h.stored(id)
	if s.state != StateExpired || s.lastError != "自动重新登录失败：网易账号或密码错误" {
		t.Fatalf("%+v", s)
	}
	events := h.takeEvents()
	if got := kinds(events); !slices.Equal(got, []string{EventSessionExpired, EventAutoReloginFailed}) {
		t.Fatalf("事件：%v", got)
	}
	if e := events[1]; e.Ret != 413 || e.Message != "网易账号或密码错误" || e.AccountID != id || e.Label != "账号 1" {
		t.Fatalf("%+v", e)
	}
	if h.f.count("l") != 1 {
		t.Fatalf("%v", h.f.names())
	}

	// 30 分钟内：不再自动重新登录，也不拿失效的会话去试
	h.f.reset()
	h.clock.Advance(29 * time.Minute)
	for range 3 {
		if _, err := h.m.DailyTotals(h.ctx, id, "pe", testItemID, "2026-11-19", "2026-11-20"); !errors.Is(err, flow.ErrAccountUnavailable) {
			t.Fatalf("%v", err)
		}
	}
	if len(h.f.allCalls()) != 0 || len(h.takeEvents()) != 0 {
		t.Fatalf("冷却期内不该有任何请求：%v", h.f.names())
	}
	if s := h.stored(id); s.lastError != "自动重新登录失败：网易账号或密码错误" {
		t.Fatalf("冷却期内不覆盖失败原因：%q", s.lastError)
	}

	// 过了 30 分钟再试一次；又失败，下一次要等 60 分钟
	h.clock.Advance(2 * time.Minute)
	if _, err := h.m.ListItems(h.ctx, id, "pe"); !errors.Is(err, flow.ErrAccountUnavailable) {
		t.Fatalf("%v", err)
	}
	if got := h.f.names(); !slices.Equal(got, []string{"ini", "powGetP", "gt", "l"}) {
		t.Fatalf("已知失效的会话直接重新登录：%v", got)
	}
	if got := kinds(h.takeEvents()); !slices.Equal(got, []string{EventAutoReloginFailed}) {
		t.Fatalf("已经是失效状态，不再发 session_expired：%v", got)
	}
	h.f.reset()
	h.clock.Advance(59 * time.Minute)
	_, _ = h.m.ListItems(h.ctx, id, "pe")
	if h.f.count("l") != 0 {
		t.Fatal("第二次失败后要等 60 分钟")
	}
	h.clock.Advance(2 * time.Minute)
	h.f.script("l") // 密码问题解决了
	if _, err := h.m.ListItems(h.ctx, id, "pe"); err != nil {
		t.Fatal(err)
	}
	if h.f.count("l") != 1 {
		t.Fatalf("%v", h.f.names())
	}
	if s := h.stored(id); s.state != StateOK || s.lastError != "" {
		t.Fatalf("%+v", s)
	}
}

func TestCooldownSurvivesRestart(t *testing.T) {
	h := newHarness(t)
	id := h.withLogin("账号 1")
	h.f.revokeAll()
	h.f.script("l", ursReply{body: `{"ret":"413"}`})
	if _, err := h.m.ListItems(h.ctx, id, "pe"); err == nil {
		t.Fatal("应失败")
	}
	// 进程重启：内存里的冷却期没了，按库里的失败时间推算
	h.m = h.newManager()
	h.f.reset()
	h.clock.Advance(10 * time.Minute)
	_, _ = h.m.ListItems(h.ctx, id, "pe")
	if len(h.f.allCalls()) != 0 {
		t.Fatalf("重启后仍在冷却期内：%v", h.f.names())
	}
	h.clock.Advance(21 * time.Minute)
	_, _ = h.m.ListItems(h.ctx, id, "pe")
	if h.f.count("l") != 1 {
		t.Fatalf("冷却期过了再试：%v", h.f.names())
	}
}

func TestExpiredWithoutPasswordIsUnavailable(t *testing.T) {
	h := newHarness(t)
	id := h.withCookie("账号 1", "pasted-1")
	h.f.revokeAll()

	_, err := h.m.DailyTotals(h.ctx, id, "pc", testItemID, "2026-11-20", "2026-11-20")
	if !errors.Is(err, flow.ErrAccountUnavailable) || codeOf(t, err) != "netease_unavailable" {
		t.Fatalf("%v", err)
	}
	if err.Error() != "网易登录已失效" {
		t.Fatalf("%q", err.Error())
	}
	if h.f.count("ini") != 0 || h.f.count("/items/categories/comp/"+testItemID+"/incomes/") != 1 {
		t.Fatalf("没存密码不重新登录：%v", h.f.names())
	}
	events := h.takeEvents()
	if got := kinds(events); !slices.Equal(got, []string{EventSessionExpired}) || !strings.Contains(events[0].Message, "拉取流水") {
		t.Fatalf("%+v", events)
	}
	if s := h.stored(id); s.state != StateExpired || !s.lastErrorAt.Valid {
		t.Fatalf("%+v", s)
	}
	// 之后的自动调用不再拿失效的会话去试
	h.f.reset()
	if _, err := h.m.ListItems(h.ctx, id, "pe"); !errors.Is(err, flow.ErrAccountUnavailable) {
		t.Fatalf("%v", err)
	}
	if len(h.f.allCalls()) != 0 || len(h.takeEvents()) != 0 {
		t.Fatalf("%v", h.f.names())
	}
}

func TestAutoReloginNeedingCaptchaFailsFast(t *testing.T) {
	h := newHarness(t)
	id := h.withLogin("账号 1")
	h.f.revokeAll()
	h.f.script("l", ursReply{body: `{"ret":"447"}`})

	_, err := h.m.ListItems(h.ctx, id, "pe")
	if !errors.Is(err, flow.ErrAccountUnavailable) || !strings.Contains(err.Error(), "验证") {
		t.Fatalf("%v", err)
	}
	if h.challengeCount() != 0 {
		t.Fatal("自动重新登录没有人过验证码，不该留挑战")
	}
	events := h.takeEvents()
	if len(events) != 2 || events[1].Kind != EventAutoReloginFailed || events[1].Captcha != "smart" || events[1].Ret != 447 {
		t.Fatalf("%+v", events)
	}
	if s := h.stored(id); s.state != StateExpired || !strings.Contains(s.lastError, "验证") {
		t.Fatalf("%+v", s)
	}
}

func TestInterruptedReloginLeavesAccountExpired(t *testing.T) {
	h := newHarness(t)
	id := h.withLogin("账号 1")
	h.f.revokeAll()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	h.f.set(func(f *fakeNetEase) {
		f.onLogin = func(step string) {
			if step == "ini" {
				cancel() // 调用方在重新登录途中走开了
			}
		}
	})
	if _, err := h.m.ListItems(ctx, id, "pe"); !errors.Is(err, context.Canceled) {
		t.Fatalf("%v", err)
	}
	if s := h.stored(id); s.state != StateExpired || s.lastError != "网易登录已失效，正在自动重新登录" {
		t.Fatalf("事件已经发了，库里也要记着失效：%+v", s)
	}
	if got := kinds(h.takeEvents()); !slices.Equal(got, []string{EventSessionExpired}) {
		t.Fatalf("%v", got)
	}
	// 被取消不算重新登录失败，不进冷却：下一次马上接着重新登录
	h.f.set(func(f *fakeNetEase) { f.onLogin = nil })
	if _, err := h.m.ListItems(h.ctx, id, "pe"); err != nil {
		t.Fatal(err)
	}
	if got := kinds(h.takeEvents()); !slices.Equal(got, []string{EventAutoRelogin}) {
		t.Fatalf("%v", got)
	}
}

func TestInactiveOrUnconfiguredAccountsDoNotCallNetEase(t *testing.T) {
	h := newHarness(t)
	off := h.withCookie("账号 1", "pasted-1")
	no := false
	if _, err := h.m.Update(h.ctx, off, AccountPatch{IsActive: &no}); err != nil {
		t.Fatal(err)
	}
	bare := h.create("账号 2")
	h.f.reset()
	for _, id := range []int64{off, bare} {
		if _, err := h.m.ListItems(h.ctx, id, "pe"); !errors.Is(err, flow.ErrAccountUnavailable) {
			t.Fatalf("%d：%v", id, err)
		}
		if _, err := h.m.DailyTotals(h.ctx, id, "pe", testItemID, "2026-11-20", "2026-11-20"); !errors.Is(err, flow.ErrAccountUnavailable) {
			t.Fatalf("%d：%v", id, err)
		}
	}
	if len(h.f.allCalls()) != 0 {
		t.Fatalf("不该调网易：%v", h.f.names())
	}
	if _, err := h.m.ListItems(h.ctx, off, "pe"); err.Error() != "网易账号已停用" {
		t.Fatalf("%v", err)
	}
	// 停用的账号仍可以手动检查
	if a, err := h.m.Check(h.ctx, off); err != nil || a.SessionState != StateOK {
		t.Fatalf("%+v %v", a, err)
	}
	// 没有凭据的账号检查也不调网易
	h.f.reset()
	if a, err := h.m.Check(h.ctx, bare); err != nil || a.SessionState != StateNone || len(h.f.allCalls()) != 0 {
		t.Fatalf("%+v %v %v", a, err, h.f.names())
	}
}

func TestUnreadableSession(t *testing.T) {
	h := newHarness(t)
	id := h.create("账号 1")
	if _, err := h.conn.Exec(`UPDATE netease_accounts SET cookies_enc = 'v1:AAAA', session_state = 'ok' WHERE id = ?`, id); err != nil {
		t.Fatal(err)
	}
	_, err := h.m.ListItems(h.ctx, id, "pe")
	if !errors.Is(err, flow.ErrAccountUnavailable) || !strings.Contains(err.Error(), "无法解密") {
		t.Fatalf("%v", err)
	}
	if s := h.stored(id); s.state != StateError || !strings.Contains(s.lastError, "无法解密") {
		t.Fatalf("%+v", s)
	}
	if len(h.f.allCalls()) != 0 {
		t.Fatal("解不开就不调网易")
	}
}

func TestRotatedCookiesArePersisted(t *testing.T) {
	h := newHarness(t)
	id := h.withCookie("账号 1", "pasted-1")
	h.f.scriptAPI("/users/me", apiReply{body: `{"status":"ok","data":{"nickname":"小红"}}`, rotate: true})

	a, err := h.m.Check(h.ctx, id)
	if err != nil || a.SessionState != StateOK || a.Nickname != "小红" {
		t.Fatalf("%+v %v", a, err)
	}
	session := h.sessionJSON(id) // 从库里重新读出来
	if strings.Contains(session, `"pasted-1"`) || !strings.Contains(session, `"rotated-`) {
		t.Fatalf("轮换后的 Cookie 应回存：%s", session)
	}
	// 重启后用库里的新 Cookie 仍然能用（旧的已经被网易作废）
	h.m = h.newManager()
	h.f.reset()
	if a, err := h.m.Check(h.ctx, id); err != nil || a.SessionState != StateOK {
		t.Fatalf("%+v %v", a, err)
	}
	if me := h.f.find("/users/me"); len(me) != 1 || !strings.Contains(me[0].cookie, "NTES_SESS=rotated-") {
		t.Fatalf("%+v", me)
	}
}

// 拉取时一件作品出错，不记到账号上：账号保持 ok，同一账号的其他作品照常拉。
func TestItemFailureDoesNotTouchTheAccount(t *testing.T) {
	h := newHarness(t)
	id := h.withCookie("账号 1", "pasted-1")
	const otherItem = "4668510487232153602"
	h.f.set(func(f *fakeNetEase) { f.orders = []fakeOrder{{at: bj("2026-11-19", 10, 0, 0), point: 100}} })

	// 网易对这一件作品的订单接口返回错误
	h.f.scriptAPI("/items/categories/pe/"+testItemID+"/incomes/", apiReply{body: `{"status":"error","msg":"作品不存在"}`})
	_, err := h.m.DailyTotals(h.ctx, id, "pe", testItemID, "2026-11-19", "2026-11-19")
	if errors.Is(err, flow.ErrAccountUnavailable) || codeOf(t, err) != "netease_error" ||
		err.Error() != "网易开发者平台返回错误（status=error）：作品不存在" {
		t.Fatalf("错误原样返回给调度器，不算账号不可用：%v", err)
	}
	if s := h.stored(id); s.state != StateOK || s.lastError != "" || s.lastErrorAt.Valid {
		t.Fatalf("账号保持 ok、last_error 为空：%+v", s)
	}

	// 紧接着拉同一账号的另一件作品：照常成功，并更新 last_ok_at
	h.clock.Advance(time.Minute)
	got, err := h.m.DailyTotals(h.ctx, id, "pe", otherItem, "2026-11-19", "2026-11-19")
	if err != nil || got["2026-11-19"].NetDiamonds != 100 {
		t.Fatalf("%v %v", got, err)
	}
	if s := h.stored(id); s.state != StateOK || s.lastError != "" || s.lastOKAt.Int64 != h.clock.Now().Unix() {
		t.Fatalf("%+v", s)
	}

	// 作品列表的回复格式不对也一样
	h.f.scriptAPI("/items/categories/pe/", apiReply{body: `{"status":"ok","data":{"count":3}}`})
	if _, err := h.m.ListItems(h.ctx, id, "pe"); codeOf(t, err) != "netease_error" {
		t.Fatalf("%v", err)
	}
	if s := h.stored(id); s.state != StateOK || s.lastError != "" || s.lastErrorAt.Valid {
		t.Fatalf("%+v", s)
	}
	if len(h.takeEvents()) != 0 {
		t.Fatal("拉取出错不发事件")
	}
}

// 网络错误：拉取时不改账号状态；保活遇到同样的错误把账号标成 error、发事件，之后成功又清回 ok。
func TestNetworkErrorsCountOnlyForAccountChecks(t *testing.T) {
	h := newHarness(t)
	id := h.withCookie("账号 1", "pasted-1")
	h.clock.Advance(2 * time.Hour) // 闲置超过 KeepAliveIdle，保活会检查它
	h.f.set(func(f *fakeNetEase) { f.drop = true })

	_, err := h.m.ListItems(h.ctx, id, "pe")
	if errors.Is(err, flow.ErrAccountUnavailable) || codeOf(t, err) != "netease_error" ||
		!strings.HasPrefix(err.Error(), "连接网易开发者平台失败：") {
		t.Fatalf("%v", err)
	}
	_, err = h.m.DailyTotals(h.ctx, id, "pc", testItemID, "2026-11-19", "2026-11-19")
	if errors.Is(err, flow.ErrAccountUnavailable) || !strings.HasPrefix(err.Error(), "连接网易开发者平台失败：") {
		t.Fatalf("%v", err)
	}
	if s := h.stored(id); s.state != StateOK || s.lastError != "" || s.lastErrorAt.Valid {
		t.Fatalf("拉取遇到网络错误不改账号状态：%+v", s)
	}
	if len(h.takeEvents()) != 0 {
		t.Fatal("拉取出错不发事件")
	}

	if err := h.m.KeepAlive(h.ctx); err != nil {
		t.Fatal(err)
	}
	s := h.stored(id)
	if s.state != StateError || !strings.HasPrefix(s.lastError, "连接网易开发者平台失败：") || !s.lastErrorAt.Valid {
		t.Fatalf("保活遇到同样的错误标 error：%+v", s)
	}
	events := h.takeEvents()
	if len(events) != 1 || events[0].Kind != EventKeepAliveFailed || events[0].AccountID != id || events[0].Message != s.lastError {
		t.Fatalf("%+v", events)
	}

	h.f.set(func(f *fakeNetEase) { f.drop = false })
	if err := h.m.KeepAlive(h.ctx); err != nil {
		t.Fatal(err)
	}
	if s := h.stored(id); s.state != StateOK || s.lastError != "" || s.lastErrorAt.Valid || s.lastOKAt.Int64 != h.clock.Now().Unix() {
		t.Fatalf("恢复后清回 ok：%+v", s)
	}
	if len(h.takeEvents()) != 0 {
		t.Fatal("恢复时没有事件")
	}
}

// 登录后的确认请求遇到网络错误：登录照样成功，账号不标 error。
func TestLoginSucceedsWhenConfirmationHitsNetworkError(t *testing.T) {
	h := newHarness(t)
	id := h.create("账号 1")
	h.f.set(func(f *fakeNetEase) { f.drop = true }) // 只影响开发者平台，登录服务照常
	if c, err := h.m.Login(h.ctx, id, testEmail, testPassword, true, 1); err != nil || c != nil {
		t.Fatalf("%v %+v", err, c)
	}
	if len(h.f.find("/users/me")) == 0 {
		t.Fatal("应试过确认")
	}
	s := h.stored(id)
	if s.state != StateOK || s.lastError != "" || s.lastErrorAt.Valid || !s.cookiesEnc.Valid || !s.passwordEnc.Valid {
		t.Fatalf("%+v", s)
	}
}

func TestCheck(t *testing.T) {
	h := newHarness(t)
	id := h.withCookie("账号 1", "pasted-1")
	h.f.set(func(f *fakeNetEase) { f.nickname = "新昵称" })
	h.clock.Advance(time.Hour)
	a, err := h.m.Check(h.ctx, id)
	if err != nil || a.SessionState != StateOK || a.Nickname != "新昵称" || *a.LastOKAt != h.clock.Now().Unix() {
		t.Fatalf("%+v %v", a, err)
	}
	// 失效：没存密码，返回失效状态而不是错误
	h.f.revokeAll()
	a, err = h.m.Check(h.ctx, id)
	if err != nil || a.SessionState != StateExpired || a.LastError == "" {
		t.Fatalf("%+v %v", a, err)
	}
	if got := kinds(h.takeEvents()); !slices.Equal(got, []string{EventSessionExpired}) {
		t.Fatalf("%v", got)
	}
	// 手动检查已失效的账号仍会问一次网易（会话也许又好了）
	h.f.reset()
	h.f.accept("pasted-1")
	if a, err := h.m.Check(h.ctx, id); err != nil || a.SessionState != StateOK || len(h.f.find("/users/me")) != 1 {
		t.Fatalf("%+v %v", a, err)
	}
}

func TestSameAccountCallsAreSerializedAndRateLimited(t *testing.T) {
	h := newHarness(t)
	h.m.MinInterval = 3 * time.Second // 在第一次用到账号之前设
	id := h.withCookie("账号 1", "pasted-1")
	h.f.set(func(f *fakeNetEase) { f.hold = 20 * time.Millisecond })

	var wg sync.WaitGroup
	errs := make([]error, 4)
	for i := range errs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, errs[i] = h.m.ListItems(h.ctx, id, "pe")
		}()
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	h.f.mu.Lock()
	maxInflight := h.f.maxInflight
	h.f.mu.Unlock()
	if maxInflight != 1 || h.f.count("/items/categories/pe/") != 4 {
		t.Fatalf("同一账号的请求应排队：最多同时 %d 个，%v", maxInflight, h.f.names())
	}
	// 导入 Cookie 用掉了第一个名额，之后每个请求都要等 3 秒（假时钟，不真的等）
	sleeps := h.clock.takeSleeps()
	if len(sleeps) != 4 {
		t.Fatalf("等待：%v", sleeps)
	}
	for _, d := range sleeps {
		if d < 3*time.Second-time.Millisecond || d > 3*time.Second+time.Millisecond {
			t.Fatalf("每次应等约 3 秒：%v", sleeps)
		}
	}

	// 取消等待：返回 ctx 的错误，不记到账号上
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := h.m.ListItems(ctx, id, "pe"); !errors.Is(err, context.Canceled) {
		t.Fatalf("%v", err)
	}
	if s := h.stored(id); s.state != StateOK || s.lastError != "" {
		t.Fatalf("%+v", s)
	}
}

func TestDifferentAccountsAreNotSerialized(t *testing.T) {
	h := newHarness(t)
	a := h.withCookie("账号 1", "pasted-1")
	b := h.withCookie("账号 2", "pasted-2")
	h.f.set(func(f *fakeNetEase) { f.hold = 300 * time.Millisecond })
	var wg sync.WaitGroup
	for _, id := range []int64{a, b} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := h.m.ListItems(h.ctx, id, "pe"); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	h.f.mu.Lock()
	defer h.f.mu.Unlock()
	if h.f.maxInflight != 2 {
		t.Fatalf("不同账号的请求可以同时进行：最多同时 %d 个", h.f.maxInflight)
	}
}

func TestKeepAlive(t *testing.T) {
	h := newHarness(t)
	idle := h.withCookie("闲着的", "idle-1")
	h.clock.Advance(2 * time.Hour)
	fresh := h.withCookie("刚用过", "fresh-1")
	expiredNoPassword := h.withCookie("失效没密码", "dead-1")
	h.f.set(func(f *fakeNetEase) { delete(f.valid, "dead-1") })
	if a, _ := h.m.Check(h.ctx, expiredNoPassword); a.SessionState != StateExpired {
		t.Fatal("准备失效账号")
	}
	inactive := h.withCookie("停用的", "off-1")
	no := false
	if _, err := h.m.Update(h.ctx, inactive, AccountPatch{IsActive: &no}); err != nil {
		t.Fatal(err)
	}
	broken := h.withCookie("出过错的", "broken-1")
	h.f.scriptAPI("/users/me", apiReply{body: `{"status":"error","msg":"系统繁忙"}`})
	if a, _ := h.m.Check(h.ctx, broken); a.SessionState != StateError {
		t.Fatal("准备出错账号")
	}
	h.create("没凭据的")
	h.settle()

	if err := h.m.KeepAlive(h.ctx); err != nil {
		t.Fatal(err)
	}
	var checked []string
	for _, c := range h.f.find("/users/me") {
		checked = append(checked, cookieValue(c.cookie, "NTES_SESS"))
	}
	if !slices.Equal(checked, []string{"idle-1", "broken-1"}) {
		t.Fatalf("只检查闲着的和出过错的：%v（全部请求 %v）", checked, h.f.names())
	}
	for _, id := range []int64{idle, broken, fresh} {
		if s := h.stored(id); s.state != StateOK {
			t.Fatalf("%d：%+v", id, s)
		}
	}
	if s := h.stored(expiredNoPassword); s.state != StateExpired {
		t.Fatalf("%+v", s)
	}
	if len(h.takeEvents()) != 0 {
		t.Fatal("都正常时没有事件")
	}
}

func TestKeepAliveRelogsExpiredAccounts(t *testing.T) {
	h := newHarness(t)
	ready := h.withLogin("可以重试的")
	h.f.revokeAll()
	// 一小时前自动重新登录失败过（库里记着）；重启后冷却期已过
	if _, err := h.conn.Exec(`UPDATE netease_accounts SET session_state = 'expired', last_error = '旧原因', last_error_at = ? WHERE id = ?`,
		h.clock.Now().Add(-time.Hour).Unix(), ready); err != nil {
		t.Fatal(err)
	}
	h.m = h.newManager()
	if err := h.m.KeepAlive(h.ctx); err != nil {
		t.Fatal(err)
	}
	if want := []string{"ini", "powGetP", "gt", "l", "/users/login", "/users/me"}; !slices.Equal(h.f.names(), want) {
		t.Fatalf("失效的账号直接重新登录，再确认一次：%v", h.f.names())
	}
	if got := kinds(h.takeEvents()); !slices.Equal(got, []string{EventAutoRelogin}) {
		t.Fatalf("%v", got)
	}
	if s := h.stored(ready); s.state != StateOK || s.nickname != "测试开发者" {
		t.Fatalf("%+v", s)
	}

	// 十分钟前才失败过：还在冷却期，保活不碰它
	h2 := newHarness(t)
	waiting := h2.withLogin("还在冷却的")
	if _, err := h2.conn.Exec(`UPDATE netease_accounts SET session_state = 'expired', last_error = '旧原因', last_error_at = ? WHERE id = ?`,
		h2.clock.Now().Add(-10*time.Minute).Unix(), waiting); err != nil {
		t.Fatal(err)
	}
	h2.m = h2.newManager() // 重启：冷却期从库里推算
	if err := h2.m.KeepAlive(h2.ctx); err != nil {
		t.Fatal(err)
	}
	if len(h2.f.allCalls()) != 0 {
		t.Fatalf("%v", h2.f.names())
	}
	if s := h2.stored(waiting); s.lastError != "旧原因" {
		t.Fatalf("冷却期内不覆盖原因：%q", s.lastError)
	}
}

func TestKeepAliveFailureEventAndChallengeCleanup(t *testing.T) {
	h := newHarness(t)
	id := h.withCookie("账号 1", "pasted-1")
	h.clock.Advance(2 * time.Hour)
	h.f.scriptAPI("/users/me", apiReply{body: `{"status":"error","msg":"系统繁忙"}`})

	// 顺便留一个挑战，过期后保活时清掉
	other := h.create("账号 2")
	h.f.script("l", ursReply{body: `{"ret":"447"}`})
	if _, err := h.m.Login(h.ctx, other, testEmail, testPassword, true, 9); err != nil {
		t.Fatal(err)
	}
	h.clock.Advance(6 * time.Minute)

	if err := h.m.KeepAlive(h.ctx); err != nil {
		t.Fatal(err)
	}
	events := h.takeEvents()
	if len(events) != 1 || events[0].Kind != EventKeepAliveFailed || events[0].AccountID != id ||
		events[0].Message != "网易开发者平台返回错误（status=error）：系统繁忙" {
		t.Fatalf("%+v", events)
	}
	if s := h.stored(id); s.state != StateError {
		t.Fatalf("%+v", s)
	}
	if h.challengeCount() != 0 {
		t.Fatal("保活时清掉过期的挑战")
	}
	// 下一轮恢复
	if err := h.m.KeepAlive(h.ctx); err != nil {
		t.Fatal(err)
	}
	if s := h.stored(id); s.state != StateOK {
		t.Fatalf("%+v", s)
	}
}

// 第 16 条：过期的验证码挑战（拿着管理员输入的密码）可以单独定时清掉，不必等保活；没过期的不动。
func TestPruneChallengesDropsOnlyExpiredOnes(t *testing.T) {
	h := newHarness(t)
	a, b := h.create("账号 1"), h.create("账号 2")
	h.f.script("l", ursReply{body: `{"ret":"447"}`})
	if c, err := h.m.Login(h.ctx, a, testEmail, testPassword, true, 1); err != nil || c == nil {
		t.Fatalf("%v %+v", err, c)
	}
	h.clock.Advance(3 * time.Minute)
	if c, err := h.m.Login(h.ctx, b, testEmail, testPassword, true, 2); err != nil || c == nil {
		t.Fatalf("%v %+v", err, c)
	}
	if n := h.m.PruneChallenges(); n != 0 || h.challengeCount() != 2 {
		t.Fatalf("都没过期：清掉 %d 个，剩 %d 个", n, h.challengeCount())
	}
	h.clock.Advance(2 * time.Minute) // 第一个到期（5 分钟），第二个还有 3 分钟
	if n := h.m.PruneChallenges(); n != 1 || h.challengeCount() != 1 {
		t.Fatalf("应只清掉过期的那个：清掉 %d 个，剩 %d 个", n, h.challengeCount())
	}
	h.clock.Advance(3 * time.Minute)
	if n := h.m.PruneChallenges(); n != 1 || h.challengeCount() != 0 {
		t.Fatalf("第二个也过期了：清掉 %d 个，剩 %d 个", n, h.challengeCount())
	}
}

// 第 13 条：网易的说明（风控提示、接口的 msg）里带着账号的邮箱时，给界面的错误、last_error、事件里只有打码后的。
func TestNetEaseTextWithTheEmailIsMasked(t *testing.T) {
	h := newHarness(t)
	const masked = "mo***@example.net"
	refusal := ursReply{body: `{"ret":"421","mode":{"txt0":"您的帐号 ` + testEmail + ` 存在风险"}}`}
	var texts []string
	id := h.create("账号 1")

	// 手动登录被拒。
	h.f.script("l", refusal)
	_, err := h.m.Login(h.ctx, id, testEmail, testPassword, true, 1)
	texts = append(texts, asLoginFailed(t, err).Error(), h.stored(id).lastError)

	// 登录成功后，检查时网易回错误（msg 里有邮箱）：记到 last_error。
	h.f.script("l")
	if c, err := h.m.Login(h.ctx, id, testEmail, testPassword, true, 1); err != nil || c != nil {
		t.Fatalf("%v %+v", err, c)
	}
	h.f.scriptAPI("/users/me", apiReply{body: `{"status":"error","msg":"账号 ` + testEmail + ` 被限制"}`})
	if _, err := h.m.Check(h.ctx, id); err != nil {
		texts = append(texts, err.Error())
	}
	if s := h.stored(id); s.state != StateError || !strings.Contains(s.lastError, masked) {
		t.Fatalf("检查出错应记到 last_error（打码）：%+v", s)
	}
	texts = append(texts, h.stored(id).lastError)

	// 会话失效，自动重新登录被拒：事件、last_error、给调用方的错误。
	h.f.revokeAll()
	h.f.script("l", refusal)
	_, err = h.m.ListItems(h.ctx, id, "pe")
	if err == nil {
		t.Fatal("自动重新登录被拒应出错")
	}
	texts = append(texts, err.Error(), h.stored(id).lastError)
	events := h.takeEvents()
	raw, _ := json.Marshal(events)
	texts = append(texts, string(raw))
	if got := kinds(events); !slices.Contains(got, EventAutoReloginFailed) {
		t.Fatalf("应有事件：%v", got)
	}
	sawMasked := false
	for _, text := range texts {
		if strings.Contains(text, testEmail) {
			t.Errorf("完整邮箱泄露了：%s", text)
		}
		sawMasked = sawMasked || strings.Contains(text, masked)
	}
	if !sawMasked {
		t.Fatalf("网易的说明应保留（邮箱打码）：%q", texts)
	}
}

// 密码、Cookie 的值、验证码答案、完整邮箱不能出现在任何错误、last_error、事件和视图里。
func TestSecretsNeverLeak(t *testing.T) {
	const (
		cookieSecret   = "cookie-SECRET-1"
		validateSecret = "validate-SECRET-token"
	)
	h := newHarness(t)
	ctx := h.ctx
	var errs []error
	keep := func(err error) {
		if err == nil {
			t.Fatalf("第 %d 个场景应出错", len(errs)+1)
		}
		errs = append(errs, err)
	}

	id := h.create("账号 1")
	// 密码错
	h.f.script("l", ursReply{body: `{"ret":"413"}`})
	_, err := h.m.Login(ctx, id, testEmail, testPassword, true, 1)
	keep(err)
	// 要验证码，答案被拒
	h.f.script("l", ursReply{body: `{"ret":"447"}`})
	h.f.script("vfscp", ursReply{body: `{"ret":"505"}`})
	c, err := h.m.Login(ctx, id, testEmail, testPassword, true, 1)
	if err != nil {
		t.Fatal(err)
	}
	_, err = h.m.AnswerChallenge(ctx, c.ID, validateSecret, 1)
	keep(err)
	// 粘贴的 Cookie 有问题
	_, err = h.m.ImportCookie(ctx, id, "P_INFO="+cookieSecret)
	keep(err)
	_, err = h.m.ImportCookie(ctx, id, "NTES_SESS="+cookieSecret+"\x01")
	keep(err)
	_, err = h.m.ImportCookie(ctx, id, "NTES_SESS="+cookieSecret)
	keep(err)
	// 登录成功后：会话失效，自动重新登录被拒、要验证码
	h.f.script("l")
	h.f.script("vfscp")
	if _, err := h.m.Login(ctx, id, testEmail, testPassword, true, 1); err != nil {
		t.Fatal(err)
	}
	h.f.revokeAll()
	h.f.script("l", ursReply{body: `{"ret":"413"}`})
	_, err = h.m.ListItems(ctx, id, "pe")
	keep(err)
	h.clock.Advance(time.Hour)
	h.f.script("l", ursReply{body: `{"ret":"447"}`})
	_, err = h.m.ListItems(ctx, id, "pe")
	keep(err)
	// 手动重新登录被拒
	h.f.script("l", ursReply{body: `{"ret":"413"}`})
	_, err = h.m.Relogin(ctx, id, 1)
	keep(err)
	// 网易出错、连不上
	h.f.script("l")
	h.clock.Advance(5 * time.Hour)
	h.f.scriptAPI("/items/categories/pe/", apiReply{body: `{"status":"error","msg":"x"}`})
	_, err = h.m.ListItems(ctx, id, "pe")
	keep(err)
	h.f.srv.Close()
	_, err = h.m.ListItems(ctx, id, "pe")
	keep(err)
	_, err = h.m.Relogin(ctx, id, 1)
	keep(err)

	var texts []string
	for _, err := range errs {
		texts = append(texts, fmt.Sprintf("%v / %+v / %s", err, err, err.Error()))
	}
	rows, err := h.conn.Query(`SELECT COALESCE(last_error, '') FROM netease_accounts`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}
		texts = append(texts, s)
	}
	rows.Close()
	events, _ := json.Marshal(h.takeEvents())
	list, _ := h.m.List(ctx)
	view, _ := json.Marshal(list)
	texts = append(texts, string(events), string(view))
	if !strings.Contains(string(events), EventAutoReloginFailed) {
		t.Fatalf("应有事件：%s", events)
	}
	for _, text := range texts {
		for _, secret := range []string{testPassword, cookieSecret, validateSecret, testEmail, "sess-from-login"} {
			if strings.Contains(text, secret) {
				t.Errorf("泄露了 %q：%s", secret, text)
			}
		}
	}
	// 库里的密码和会话都是密文
	var pw, ck string
	if err := h.conn.QueryRow(`SELECT password_enc, cookies_enc FROM netease_accounts WHERE id = ?`, id).Scan(&pw, &ck); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(pw, "v1:") || !strings.HasPrefix(ck, "v1:") || strings.Contains(pw+ck, testPassword) ||
		strings.Contains(pw+ck, "sess-from-login") || strings.Contains(pw+ck, "l_s_device") {
		t.Fatalf("库里不是密文：%q %q", pw, ck)
	}
}
