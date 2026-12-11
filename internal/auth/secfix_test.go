package auth

import (
	"context"
	"errors"
	"runtime"
	"testing"
	"time"
)

// 本文件是安全复查第二轮（F1）在 auth 这一层的回归测试。

// F1：每个标记的"进行中"不被成功清零。修之前：成功一次就把之前占着的名额全部"清零"，拿正确的密码并发刷，
// 同一个标记同时在算的哈希没有上限。
func TestSuccessDoesNotClearPendingAttempts(t *testing.T) {
	e := newThrottleEnv(t)
	dev := Attempt{Scope: ScopeDevice, UserKey: "alice", UserID: uid(1), IP: "6.6.6.6", Device: "d1"}
	var tickets []*Ticket
	for i := 0; i < 5; i++ {
		tk, b := e.reserve(dev)
		if b != nil {
			t.Fatalf("第 %d 个名额不应被拒", i+1)
		}
		tickets = append(tickets, tk)
	}
	// 最后占的那个先算完、成功了（并发时常有的事）：前面 4 个还在算。
	if _, err := e.th.Succeed(e.ctx, e.conn, tickets[4]); err != nil {
		t.Fatal(err)
	}
	// 还有 4 个在进行中：再占一个到 5 个，第 6 个必须被拒。
	if _, b := e.reserve(dev); b != nil {
		t.Fatal("4 个进行中，第 5 个应能占到")
	}
	if _, b := e.reserve(dev); b == nil {
		t.Fatal("成功一次不应把还在进行中的尝试清零：5 个进行中时第 6 个应被拒")
	}
}

// queued 是正在排队（还没拿到计算名额）的个数，几种排队加起来。
// （修之前只有一个计数 p.waiting：这个测试先照那个写、确认它失败，修好后改成这样。）
func queued(p *Passwords) int64 {
	return p.internal.waiting.Load() + p.known.waiting.Load() + p.stranger.waiting.Load()
}

// F1：已识别设备那一路、重新验证那一路排的队，不占陌生设备的队。修之前几种共用一个排队计数，已识别设备的请求一多，
// 陌生设备全部"正忙"。已识别设备那一路自己也有上限。
func TestOtherQueuesDoNotStarveStrangers(t *testing.T) {
	p := NewPasswords(12, 1, cheapParams())
	hold := make(chan struct{})
	started := make(chan struct{}, 1)
	p.computing = func() {
		select {
		case started <- struct{}{}:
		default:
		}
		<-hold
	}
	const flood = QueuePerSlot
	results := make(chan error, flood+QueuePerSlot+2)
	go func() { _, err := p.Verify(context.Background(), cffiCheapHash, "x"); results <- err }()
	<-started
	// 重新验证那一路、已识别设备那一路各排满 8 个。
	for i := 0; i < flood; i++ {
		go func() { _, err := p.Verify(context.Background(), cffiCheapHash, "x"); results <- err }()
	}
	for i := 0; i < QueuePerSlot; i++ {
		go func() { _, err := p.TryVerifyKnown(context.Background(), cffiCheapHash, "x"); results <- err }()
	}
	for queued(p) < flood+QueuePerSlot {
		runtime.Gosched()
	}
	if _, err := p.TryVerifyKnown(context.Background(), cffiCheapHash, "x"); !errors.Is(err, ErrBusy) {
		t.Fatalf("已识别设备那一路排满了还排：%v", err)
	}
	strangerDone := make(chan error, 1)
	go func() { _, err := p.TryVerify(context.Background(), cffiCheapHash, "x"); strangerDone <- err }()
	select {
	case err := <-strangerDone:
		if errors.Is(err, ErrBusy) {
			t.Fatal("别的队排满了，陌生设备的登录也被判正忙")
		}
		t.Fatalf("不该这么快就算完：%v", err)
	case <-time.After(50 * time.Millisecond):
	}
	close(hold)
	for i := 0; i < flood+QueuePerSlot+1; i++ {
		if err := <-results; err != nil {
			t.Fatal(err)
		}
	}
	if err := <-strangerDone; err != nil {
		t.Fatalf("陌生设备的校验应排上：%v", err)
	}
}

// F1：同一个键同时最多 max 个；离开后空出来；多调用 leave 无害。
func TestKeyGateLimitsEachKey(t *testing.T) {
	g := NewKeyGate(MaxHashesPerAccount)
	l1, ok1 := g.Enter("id:1")
	l2, ok2 := g.Enter("id:1")
	_, ok3 := g.Enter("id:1")
	if !ok1 || !ok2 || ok3 {
		t.Fatalf("同一个账号第 3 个应被拒：%v %v %v", ok1, ok2, ok3)
	}
	if _, ok := g.Enter("id:2"); !ok {
		t.Fatal("别的账号不受影响")
	}
	l1()
	l1()
	if _, ok := g.Enter("id:1"); !ok {
		t.Fatal("离开一个之后应空出来")
	}
	if _, ok := g.Enter("id:1"); ok {
		t.Fatal("重复 leave 不应多空出位置")
	}
	l2()
	if NewKeyGate(0).max != 1 {
		t.Fatal("max 小于 1 时按 1")
	}
}

// F1 / M3 / M4：成功的登录按账号限速（SuccessWindow 内 MaxSuccessPerUser 次），陌生设备和已识别设备合计；刚好满了的
// 那次 Succeed 报告出来，被拒的那次等最早的成功离开窗口。失败不算进去。不按来访地址：同一个出口后面别的账号不受影响。
// 陌生设备的 Check、Reserve 不看它（没证明凭据就回答"成功太多"会暴露账号存在），由调用方在凭据证明之后用 CheckSuccess
// 裁决；带着这个账号的已识别设备标记的在 Check 里就看。
func TestThrottleLimitsSuccessfulLogins(t *testing.T) {
	e := newThrottleEnv(t)
	e.th.MaxSuccessPerUser, e.th.SuccessWindow = 3, 10*time.Minute
	alice := stranger("alice", uid(1), "1.1.1.1")
	aliceDev := Attempt{Scope: ScopeDevice, UserKey: "alice", UserID: uid(1), IP: "1.1.1.2", Device: "d1"}
	e.try(alice, false) // 失败不算
	var reports [][]string
	for i, a := range []Attempt{alice, aliceDev, alice} {
		tk, b := e.reserve(a)
		if b != nil {
			t.Fatalf("第 %d 次成功前不应被拒：%+v", i+1, b)
		}
		r, err := e.th.Succeed(e.ctx, e.conn, tk)
		if err != nil {
			t.Fatal(err)
		}
		reports = append(reports, r)
		e.c.Advance(time.Minute)
	}
	if len(reports[0]) != 0 || len(reports[1]) != 0 || len(reports[2]) != 1 || reports[2][0] != LimitUserRate {
		t.Fatalf("刚好满了才报告：%v", reports)
	}
	if b := e.blocked(aliceDev); b == nil || b.Limit != LimitUserRate || b.RetryAfter != 7*time.Minute {
		t.Fatalf("带着这个账号的标记，算哈希之前就看成功的限速：%+v", b)
	}
	if b := e.blocked(alice); b != nil {
		t.Fatalf("陌生设备在凭据证明之前看不出成功太多：%+v", b)
	}
	b, err := e.th.CheckSuccess(e.ctx, e.conn, alice)
	if err != nil || b == nil || b.Limit != LimitUserRate || b.RetryAfter != 7*time.Minute {
		t.Fatalf("凭据证明之后按账号裁决：%+v %v", b, err)
	}
	// 同一个地址上的别的账号不受影响（不按地址限成功）。
	bob := stranger("bob", uid(2), "1.1.1.1")
	for i := 0; i < 3; i++ {
		e.try(bob, true)
	}
	if b, _ := e.th.CheckSuccess(e.ctx, e.conn, stranger("bob", uid(2), "1.1.1.1")); b == nil {
		t.Fatal("bob 自己满了")
	}
	if b, _ := e.th.CheckSuccess(e.ctx, e.conn, stranger("carol", uid(3), "1.1.1.1")); b != nil {
		t.Fatalf("同一个地址的第三个账号不受影响：%+v", b)
	}
	e.c.Advance(10 * time.Minute)
	if b := e.blocked(aliceDev); b != nil {
		t.Fatalf("窗口过了恢复：%+v", b)
	}
	// 小于 0 是不限。
	e.th.MaxSuccessPerUser = -1
	for i := 0; i < 10; i++ {
		e.try(aliceDev, true)
	}
	if b := e.blocked(aliceDev); b != nil {
		t.Fatalf("不限：%+v", b)
	}
}

// F2：第二因素单独计数，只有它自己的成功才清零；重新验证的密码成功不清它。
func TestThrottleFactorIsCountedSeparately(t *testing.T) {
	e := newThrottleEnv(t)
	e.th.MaxFactor = 5
	factor := Attempt{Scope: ScopeFactor, UserKey: "alice", UserID: uid(1), IP: "1.1.1.1"}
	reauth := Attempt{Scope: ScopeReauth, UserKey: "alice", UserID: uid(1), IP: "1.1.1.1"}
	for i := 0; i < 4; i++ {
		e.try(factor, false)
		e.try(reauth, true)
	}
	e.try(factor, false)
	if b := e.blocked(factor); b == nil || b.Limit != LimitFactor {
		t.Fatalf("第二因素失败 5 次应锁（中间密码对了不清零）：%+v", b)
	}
	if b := e.blocked(reauth); b != nil {
		t.Fatalf("密码的计数不受影响：%+v", b)
	}
	st, err := e.th.Status(e.ctx, e.conn, 1)
	if err != nil || st.ReauthLockedUntil == nil {
		t.Fatalf("账号的锁定情况应看得出：%+v %v", st, err)
	}
	e.c.Advance(15 * time.Minute)
	e.try(factor, true)
	for i := 0; i < 4; i++ {
		e.try(factor, false)
	}
	if b := e.blocked(factor); b != nil {
		t.Fatalf("自己成功之后重新计数：%+v", b)
	}
}

// 成功的记录只留 1 天（只在窗口里有用），失败的留 30 天。
func TestThrottlePruneDropsOldSuccessesSooner(t *testing.T) {
	e := newThrottleEnv(t)
	e.try(stranger("alice", uid(1), "1.1.1.1"), true)
	e.try(stranger("alice", uid(1), "1.1.1.1"), false)
	e.c.Advance(24*time.Hour + time.Second)
	n, err := e.th.Prune(e.ctx, e.conn)
	if err != nil || n != 1 {
		t.Fatalf("Prune = %d, %v; want 1（只删一天前的成功）", n, err)
	}
	if left := e.count(`SELECT COUNT(*) FROM login_attempts WHERE outcome = 0`); left != 1 {
		t.Fatalf("失败的应留着：%d", left)
	}
}

// F1：每个账号的已识别设备标记有上限，发新的时淘汰最久没用的。修之前每次不带标记登录成功就多一个，没有上限。
func TestDeviceTokensPerAccountAreCapped(t *testing.T) {
	ctx := context.Background()
	conn := newUserDB(t)
	c := newClock()
	s := &DeviceStore{TTL: 60 * 24 * time.Hour, Now: c.Now}
	var first, last []string
	for i := 0; i < 15; i++ {
		tokens, err := s.Remember(ctx, conn, 1, nil, nil, "10.0.0.1", "ua")
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			first = tokens
		}
		last = tokens
		c.Advance(time.Second)
	}
	var n int
	if err := conn.QueryRow(`SELECT COUNT(*) FROM login_devices WHERE user_id = 1`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 10 {
		t.Fatalf("一个账号有 %d 个标记, want 10", n)
	}
	if d, _ := s.Match(ctx, conn, 1, first); d != nil {
		t.Fatal("最久没用的那个应被淘汰")
	}
	if d, _ := s.Match(ctx, conn, 1, last); d == nil {
		t.Fatal("刚发的标记必须有效")
	}
}

// F1：每个账号的会话有上限，新建时淘汰最久没用的。修之前可以随便开，"按会话限速"也就按会话数成倍放大。
func TestSessionsPerAccountAreCapped(t *testing.T) {
	ctx := context.Background()
	conn := newUserDB(t)
	c := newClock()
	s := newSessionStore(c)
	var first, last *IssuedSession
	for i := 0; i < 15; i++ {
		issued, err := s.Create(ctx, conn, 1, "ip", "ua")
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			first = issued
		}
		last = issued
		c.Advance(time.Second)
	}
	var n int
	if err := conn.QueryRow(`SELECT COUNT(*) FROM sessions WHERE user_id = 1`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 10 {
		t.Fatalf("一个账号有 %d 个会话, want 10", n)
	}
	if got, _ := s.Lookup(ctx, conn, first.Token); got != nil {
		t.Fatal("最久没用的会话应被淘汰")
	}
	if got, _ := s.Lookup(ctx, conn, last.Token); got == nil {
		t.Fatal("刚建的会话必须有效")
	}
}
