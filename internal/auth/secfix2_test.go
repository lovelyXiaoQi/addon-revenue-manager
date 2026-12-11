package auth

import (
	"context"
	"errors"
	"runtime"
	"testing"
	"time"
)

// 本文件是登录限次独立评审（7fb6b4a）那几条在 auth 这一层的回归测试。

// L1：结算只对仍在进行中的那一行生效。管理员解锁删掉了进行中的记录，迟到的结算什么都不做（以前按编号直接 UPDATE，
// 编号还可能被新的尝试复用，改到别人的记录上）。
func TestLateSettlementAfterUnlockChangesNothing(t *testing.T) {
	e := newThrottleEnv(t)
	alice := stranger("alice", uid(1), "1.1.1.1")
	old, _ := e.reserve(alice)
	if _, err := e.th.Unlock(e.ctx, e.conn, "alice", 1); err != nil {
		t.Fatal(err)
	}
	fresh, _ := e.reserve(stranger("bob", uid(2), "1.1.1.1"))
	if fresh.ID <= old.ID {
		t.Fatalf("编号复用了：旧 %d、新 %d", old.ID, fresh.ID)
	}
	if r, err := e.th.Fail(e.ctx, e.conn, old); err != nil || r != nil {
		t.Fatalf("迟到的失败：%v %v", r, err)
	}
	if _, err := e.th.Succeed(e.ctx, e.conn, old); err != nil {
		t.Fatal(err)
	}
	if n := e.count(`SELECT COUNT(*) FROM login_attempts WHERE user_id = 1`); n != 0 {
		t.Fatalf("解锁之后迟到的结算不该留下记录：%d", n)
	}
	if n := e.count(`SELECT COUNT(*) FROM login_attempts WHERE user_id = 2 AND outcome = 2`); n != 1 {
		t.Fatalf("别人的进行中不该被改：%d", n)
	}
	// 结算两次：第二次什么都不做。
	if _, err := e.th.Fail(e.ctx, e.conn, fresh); err != nil {
		t.Fatal(err)
	}
	if _, err := e.th.Succeed(e.ctx, e.conn, fresh); err != nil {
		t.Fatal(err)
	}
	if n := e.count(`SELECT COUNT(*) FROM login_attempts WHERE user_id = 2 AND outcome = 0`); n != 1 {
		t.Fatalf("先到的结算算数：%d", n)
	}
	if n := e.count(`SELECT COUNT(*) FROM login_attempts WHERE user_id = 2 AND outcome = 1`); n != 0 {
		t.Fatal("同一个名额不能结算两次")
	}
}

// M3：成功按完成的时刻计（以前按占名额的时刻，排了很久的登录完成时可能已经不在窗口里）。
// L1：失败、成功的先后按完成的先后（先占名额、后完成的失败，算在先完成的成功之后）。
func TestSettlementUsesCompletionTimeAndOrder(t *testing.T) {
	e := newThrottleEnv(t)
	e.th.MaxSuccessPerUser, e.th.SuccessWindow = 1, 10*time.Minute
	alice := stranger("alice", uid(1), "1.1.1.1")
	slow, _ := e.reserve(alice)
	e.c.Advance(11 * time.Minute)
	if _, err := e.th.Succeed(e.ctx, e.conn, slow); err != nil {
		t.Fatal(err)
	}
	if b, _ := e.th.CheckSuccess(e.ctx, e.conn, alice); b == nil || b.RetryAfter != 10*time.Minute {
		t.Fatalf("成功按完成时刻算进窗口：%+v", b)
	}

	e2 := newThrottleEnv(t)
	bob := stranger("bob", uid(2), "1.1.1.1")
	for i := 0; i < 3; i++ {
		e2.try(bob, false)
	}
	failing, _ := e2.reserve(bob) // 先占名额（3 次失败 + 1 个进行中）
	winning, _ := e2.reserve(bob)
	if _, err := e2.th.Succeed(e2.ctx, e2.conn, winning); err != nil { // 先完成的成功清掉前面 3 次失败
		t.Fatal(err)
	}
	if _, err := e2.th.Fail(e2.ctx, e2.conn, failing); err != nil { // 后完成的失败算在成功之后
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		e2.try(bob, false)
	}
	if b := e2.blocked(bob); b != nil {
		t.Fatalf("成功之后只有 4 次失败，不该锁：%+v", b)
	}
	e2.try(bob, false)
	if b := e2.blocked(bob); b == nil || b.Limit != LimitUser {
		t.Fatalf("成功之后第 5 次失败应锁（后完成的那次失败算在成功之后）：%+v", b)
	}
}

// L3：等待时间向上取整：说"N 秒后再试"，N 秒后一定能试（以前四舍五入，可能早了不到半秒）。
func TestRetryAfterIsRoundedUp(t *testing.T) {
	e := newThrottleEnv(t)
	e.c.Advance(600 * time.Millisecond) // 记录的时间是整秒，现在比它晚 0.6 秒
	alice := stranger("alice", uid(1), "1.1.1.1")
	for i := 0; i < 5; i++ {
		e.try(alice, false)
	}
	b := e.blocked(alice)
	if b == nil || b.RetryAfter%time.Second != 0 {
		t.Fatalf("要等整秒：%+v", b)
	}
	e.c.Advance(b.RetryAfter - time.Second)
	if e.blocked(alice) == nil {
		t.Fatal("还没到说好的时间就放开了，说明往小了取整")
	}
	e.c.Advance(time.Second)
	if b := e.blocked(alice); b != nil {
		t.Fatalf("到了说好的时间应能再试：%+v", b)
	}
	if ceilSeconds(1500*time.Millisecond) != 2*time.Second || ceilSeconds(0) != time.Second || ceilSeconds(3*time.Second) != 3*time.Second {
		t.Fatal("ceilSeconds")
	}
}

// M2："密码对了、还要动态验证码"不算失败也不算成功，单独计数；到了上限 CheckAwaiting 报告。
func TestAwaitingIsCountedOnItsOwn(t *testing.T) {
	e := newThrottleEnv(t)
	e.th.MaxAwaitingPerUser = 3
	alice := stranger("alice", uid(1), "1.1.1.1")
	for i := 0; i < 3; i++ {
		tk, b := e.reserve(alice)
		if b != nil {
			t.Fatalf("第 %d 次：%+v", i+1, b)
		}
		if err := e.th.Await(e.ctx, e.conn, tk); err != nil {
			t.Fatal(err)
		}
	}
	if b := e.blocked(alice); b != nil {
		t.Fatalf("等动态验证码不算失败：%+v", b)
	}
	if b, _ := e.th.CheckSuccess(e.ctx, e.conn, alice); b != nil {
		t.Fatalf("也不算成功：%+v", b)
	}
	if b, err := e.th.CheckAwaiting(e.ctx, e.conn, alice); err != nil || b == nil || b.Limit != LimitAwaiting {
		t.Fatalf("到了上限：%+v %v", b, err)
	}
	// 一天之后和成功的一起清理。
	e.c.Advance(24*time.Hour + time.Second)
	if n, err := e.th.Prune(e.ctx, e.conn); err != nil || n != 3 {
		t.Fatalf("Prune = %d %v", n, err)
	}
}

// L3：管理端看得出"成功的登录太频繁、暂停登录"，解锁时一并清掉。
func TestStatusShowsThrottlingAndUnlockClearsIt(t *testing.T) {
	e := newThrottleEnv(t)
	e.th.MaxSuccessPerUser = 2
	alice := stranger("alice", uid(1), "1.1.1.1")
	e.try(alice, true)
	e.try(alice, true)
	st, err := e.th.Status(e.ctx, e.conn, 1)
	if err != nil || st.ThrottledUntil == nil || *st.ThrottledUntil != e.c.Now().Add(DefaultSuccessWindow).Unix() || st.LockedUntil != nil {
		t.Fatalf("Status = %+v %v", st, err)
	}
	if _, err := e.th.Unlock(e.ctx, e.conn, "alice", 1); err != nil {
		t.Fatal(err)
	}
	if st, _ := e.th.Status(e.ctx, e.conn, 1); st.ThrottledUntil != nil {
		t.Fatalf("解锁之后：%+v", st)
	}
	if b, _ := e.th.CheckSuccess(e.ctx, e.conn, alice); b != nil {
		t.Fatalf("解锁之后能登录：%+v", b)
	}
}

// M6：新建会话超过上限时，先清掉已经过期的，再淘汰最久没活动的。以前把还没清理的过期会话也算进名额，
// 刚用过的浏览器可能被挤掉。
func TestSessionEvictionDropsExpiredOnesFirst(t *testing.T) {
	ctx := context.Background()
	conn := newUserDB(t)
	c := newClock()
	s := newSessionStore(c)
	laptop, err := s.Create(ctx, conn, 1, "ip", "laptop")
	if err != nil {
		t.Fatal(err)
	}
	var others []*IssuedSession
	for i := 0; i < 9; i++ {
		c.Advance(time.Second)
		o, err := s.Create(ctx, conn, 1, "ip", "other")
		if err != nil {
			t.Fatal(err)
		}
		others = append(others, o)
	}
	// 后建的三个已经绝对过期（还没被清理）。
	for _, o := range others[6:] {
		if _, err := conn.Exec(`UPDATE sessions SET expires_at = ? WHERE id = ?`, c.Now().Unix()-1, o.ID); err != nil {
			t.Fatal(err)
		}
	}
	c.Advance(time.Second)
	if _, err := s.Create(ctx, conn, 1, "ip", "new"); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Lookup(ctx, conn, laptop.Token); got == nil {
		t.Fatal("还有过期的可清，最早建的笔记本不该被挤掉")
	}
	var n int
	if err := conn.QueryRow(`SELECT COUNT(*) FROM sessions WHERE user_id = 1`).Scan(&n); err != nil || n != 8 {
		t.Fatalf("过期的三个清掉了，剩 7 个加新建的 1 个：%d %v", n, err)
	}
}

// M2：已登录之后的重新验证和算新哈希那一路也有排队上限（以前不设上限，全靠调用方按账号限）。
func TestInternalQueueIsCapped(t *testing.T) {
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
	results := make(chan error, QueuePerSlot+1)
	go func() { _, err := p.Verify(context.Background(), cffiCheapHash, "x"); results <- err }()
	<-started
	for i := 0; i < QueuePerSlot; i++ {
		go func() { _, err := p.Hash(context.Background(), "x"); results <- err }()
	}
	for p.internal.waiting.Load() < QueuePerSlot {
		runtime.Gosched()
	}
	if _, err := p.Verify(context.Background(), cffiCheapHash, "x"); !errors.Is(err, ErrBusy) {
		t.Fatalf("排满了还排：%v", err)
	}
	if _, err := p.Hash(context.Background(), "x"); !errors.Is(err, ErrBusy) {
		t.Fatalf("排满了还排：%v", err)
	}
	close(hold)
	for i := 0; i < QueuePerSlot+1; i++ {
		if err := <-results; err != nil {
			t.Fatal(err)
		}
	}
}
