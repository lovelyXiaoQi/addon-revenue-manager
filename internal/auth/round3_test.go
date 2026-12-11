package auth

import (
	"context"
	"testing"
	"time"
)

// 本文件是身份确认与第二因素限次独立评审（4519a0f，H1、H2、L1、L2）在 auth 这一层的回归测试。

// H1：身份确认换发会话。旧令牌当场作废，新令牌带着确认时间、沿用原来的创建时间和绝对过期时间，CSRF 令牌换新；
// 同一个账号别的会话不受影响、也没有确认时间；已经过期的、不是这个账号的会话换不出来。
func TestRotateReplacesTheTokenAndKeepsTheExpiry(t *testing.T) {
	ctx := context.Background()
	conn := newUserDB(t)
	c := newClock()
	s := newSessionStore(c)
	owner, err := s.Create(ctx, conn, 1, "ip", "laptop")
	if err != nil {
		t.Fatal(err)
	}
	other, err := s.Create(ctx, conn, 1, "ip", "phone")
	if err != nil {
		t.Fatal(err)
	}
	c.Advance(time.Hour)
	at := c.Now().Unix()
	if got, err := s.Rotate(ctx, conn, owner.ID, 2, at, "ip2", "laptop"); err != nil || got != nil {
		t.Fatalf("不是这个账号的会话：%+v %v", got, err)
	}
	fresh, err := s.Rotate(ctx, conn, owner.ID, 1, at, "ip2", "laptop")
	if err != nil || fresh == nil {
		t.Fatalf("Rotate = %+v %v", fresh, err)
	}
	if fresh.Token == owner.Token || fresh.CSRFToken == owner.CSRFToken || fresh.ID == owner.ID || fresh.ExpiresAt != owner.ExpiresAt {
		t.Fatalf("换发的会话：%+v，原来的：%+v", fresh, owner)
	}
	if sess, err := s.Lookup(ctx, conn, owner.Token); err != nil || sess != nil {
		t.Fatalf("旧令牌应作废：%+v %v", sess, err)
	}
	sess, err := s.Lookup(ctx, conn, fresh.Token)
	if err != nil || sess == nil || sess.ReauthAt != at || sess.CreatedAt != c.Now().Add(-time.Hour).Unix() ||
		sess.ExpiresAt != owner.ExpiresAt || sess.CSRFToken != fresh.CSRFToken || sess.IP != "ip2" {
		t.Fatalf("新令牌：%+v %v", sess, err)
	}
	if sess, err := s.Lookup(ctx, conn, other.Token); err != nil || sess == nil || sess.ReauthAt != 0 {
		t.Fatalf("别的会话不受影响、也没有确认时间：%+v %v", sess, err)
	}
	// 到了绝对过期时间：换不出来，Get 也看不到它（不删，只读）。
	c.Advance(12 * time.Hour)
	if got, err := s.Rotate(ctx, conn, fresh.ID, 1, c.Now().Unix(), "ip", "laptop"); err != nil || got != nil {
		t.Fatalf("过期的会话：%+v %v", got, err)
	}
	if got, err := s.Get(ctx, conn, fresh.ID); err != nil || got != nil {
		t.Fatalf("Get 过期的会话：%+v %v", got, err)
	}
	var n int
	if err := conn.QueryRow(`SELECT COUNT(*) FROM sessions WHERE id = ?`, fresh.ID).Scan(&n); err != nil || n != 1 {
		t.Fatalf("Get 只读，不删：%d %v", n, err)
	}
}

// H2：后台解锁只清已经结算的失败（陌生设备按用户名的、已识别设备的、重新验证的密码和第二因素的），进行中的照常结算，
// 成功登录的限速、"等动态验证码"的计数、按来访地址的计数都不动。以前按账号整段删掉，连进行中的也删，迟到的结算漏记。
func TestClearFailuresKeepsPendingSuccessesAndAddressCounts(t *testing.T) {
	e := newThrottleEnv(t)
	e.th.MaxSuccessPerUser, e.th.MaxFactor = 2, 5
	alice := stranger("alice", uid(1), "1.1.1.1")
	device := Attempt{Scope: ScopeDevice, UserKey: "alice", UserID: uid(1), IP: "1.1.1.1", Device: "d1"}
	reauth := Attempt{Scope: ScopeReauth, UserKey: "alice", UserID: uid(1), IP: "1.1.1.1"}
	factor := Attempt{Scope: ScopeFactor, UserKey: "alice", UserID: uid(1), IP: "1.1.1.1"}
	for i := 0; i < 5; i++ {
		for _, a := range []Attempt{device, reauth, factor} {
			if b := e.try(a, false); b != nil {
				t.Fatalf("%s 第 %d 次：%+v", a.Scope, i+1, b)
			}
		}
	}
	e.try(alice, true)
	e.try(alice, true)
	// 一次在途的登录（已经占了名额、还在算哈希），再加 4 次失败：按用户名的满了。
	inFlight, b := e.reserve(alice)
	if b != nil {
		t.Fatalf("占名额：%+v", b)
	}
	for i := 0; i < 4; i++ {
		e.try(alice, false)
	}
	// 别人从同一个地址失败两次。
	e.try(stranger("bob", uid(2), "1.1.1.1"), false)
	e.try(stranger("bob", uid(2), "1.1.1.1"), false)
	for _, a := range []Attempt{alice, device, reauth, factor} {
		if e.blocked(a) == nil {
			t.Fatalf("%s 解锁之前应锁着", a.Scope)
		}
	}
	addressCount := func() int {
		return e.count(`SELECT COUNT(*) FROM login_attempts WHERE scope = 'login' AND ip = '1.1.1.1' AND outcome IN (0, 2)`)
	}
	ipBefore := addressCount()
	if ipBefore != 7 {
		t.Fatalf("地址的计数：%d", ipBefore)
	}

	n, err := e.th.ClearFailures(e.ctx, e.conn, 1)
	if err != nil || n != 19 {
		t.Fatalf("ClearFailures = %d %v, want 19", n, err)
	}
	for _, a := range []Attempt{stranger("alice", uid(1), "2.2.2.2"), reauth, factor} {
		if b := e.blocked(a); b != nil {
			t.Fatalf("%s 应解除：%+v", a.Scope, b)
		}
	}
	// 已识别设备：标记自己的失败清了（它照样还受成功登录的限速，那个不清）。
	if b, err := e.th.BlockFor(e.ctx, e.conn, device, LimitDevice); err != nil || b != nil {
		t.Fatalf("已识别设备的失败应清掉：%+v %v", b, err)
	}
	if got := addressCount(); got != ipBefore {
		t.Fatalf("按来访地址的计数不动：%d → %d", ipBefore, got)
	}
	if b, _ := e.th.CheckSuccess(e.ctx, e.conn, alice); b == nil {
		t.Fatal("成功登录的限速不动")
	}
	if e.count(`SELECT COUNT(*) FROM login_attempts WHERE user_id = 2 AND outcome = 0`) != 2 {
		t.Fatal("别的账号不动")
	}
	// 在途的那一次照常结算（以前被删掉，迟到的结算什么都不做，漏记一次成功）。
	if _, err := e.th.Succeed(e.ctx, e.conn, inFlight); err != nil {
		t.Fatal(err)
	}
	if got := e.count(`SELECT COUNT(*) FROM login_attempts WHERE user_id = 1 AND outcome = 1`); got != 3 {
		t.Fatalf("在途的那一次应记成成功：%d", got)
	}
	if e.count(`SELECT COUNT(*) FROM login_attempts WHERE outcome = 2`) != 0 {
		t.Fatal("不该留下进行中的")
	}
}

// L2：两个窗口重叠时，等待时间取原样重试时还要过的全部计数里最长的。评审的例子：缺码的上限 10 秒后恢复、
// 已有 4 次失败，超额的这一次又记一次失败（按用户名的满了）：以前回答 10 秒，10 秒后还要等 890 秒。
func TestNextBlockCoversEveryWindowStillInTheWay(t *testing.T) {
	e := newThrottleEnv(t)
	e.th.MaxAwaitingPerUser = 3
	alice := stranger("alice", uid(1), "1.1.1.1")
	for i := 0; i < 3; i++ {
		tk, _ := e.reserve(alice)
		if err := e.th.Await(e.ctx, e.conn, tk); err != nil {
			t.Fatal(err)
		}
	}
	e.c.Advance(DefaultSuccessWindow - 10*time.Second)
	for i := 0; i < 4; i++ {
		e.try(alice, false)
	}
	tk, b := e.reserve(alice)
	if b != nil {
		t.Fatalf("还没锁：%+v", b)
	}
	if aw, _ := e.th.CheckAwaiting(e.ctx, e.conn, alice); aw == nil || aw.RetryAfter != 10*time.Second {
		t.Fatalf("缺码的上限 10 秒后恢复：%+v", aw)
	}
	if _, err := e.th.Fail(e.ctx, e.conn, tk); err != nil {
		t.Fatal(err)
	}
	next, err := e.th.NextBlock(e.ctx, e.conn, alice, LimitAwaiting)
	if err != nil || next == nil || next.Limit != LimitUser || next.RetryAfter != 15*time.Minute {
		t.Fatalf("NextBlock = %+v %v, want 按用户名 15 分钟", next, err)
	}
	// 缺码的那一种自己最长时，回答它。
	e2 := newThrottleEnv(t)
	e2.th.MaxAwaitingPerUser = 1
	tk, _ = e2.reserve(alice)
	if err := e2.th.Await(e2.ctx, e2.conn, tk); err != nil {
		t.Fatal(err)
	}
	if next, _ := e2.th.NextBlock(e2.ctx, e2.conn, alice, LimitAwaiting); next == nil || next.Limit != LimitAwaiting ||
		next.RetryAfter != DefaultSuccessWindow {
		t.Fatalf("NextBlock = %+v", next)
	}
	if next, _ := e2.th.NextBlock(e2.ctx, e2.conn, alice); next != nil {
		t.Fatalf("不带 also 时只看重试先过的那些：%+v", next)
	}
}

// L1：认出"最后一次被接受的那一组"：只有和它完全相同、而且那一步还在可接受的范围里才算；别的码、更早的、
// 还没用过任何码时都不算。
func TestTOTPReusedOnlyMatchesTheLastAcceptedCode(t *testing.T) {
	now := time.Unix(1_800_000_015, 0)
	step := TOTPStep(now)
	code := codeAt(t, refSecret, step)
	last := step
	if !TOTPReused(refSecret, code, &last, now) || !TOTPReused(refSecret, code[:3]+" "+code[3:], &last, now) {
		t.Fatal("刚用过的那一组")
	}
	if TOTPReused(refSecret, code, nil, now) {
		t.Fatal("没用过任何码")
	}
	if TOTPReused(refSecret, codeAt(t, refSecret, step-1), &last, now) || TOTPReused(refSecret, "abcdef", &last, now) {
		t.Fatal("不是那一组")
	}
	for _, wrong := range []string{"000000", "123456", "999999"} {
		if wrong != code && TOTPReused(refSecret, wrong, &last, now) {
			t.Fatalf("错码 %s 不该算", wrong)
		}
	}
	prev := step - 1
	if !TOTPReused(refSecret, codeAt(t, refSecret, prev), &prev, now) {
		t.Fatal("上一步的那一组还在范围里")
	}
	old := step - 2
	if TOTPReused(refSecret, codeAt(t, refSecret, old), &old, now) {
		t.Fatal("超出范围的不算（照常是错码）")
	}
}
