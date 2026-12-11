package auth

import (
	"context"
	"database/sql"
	"fmt"
	"sync"
	"testing"
	"time"

	"arris/internal/db"
)

func newThrottle(c *clock) *Throttle {
	return &Throttle{Window: 15 * time.Minute, MaxPerUser: 5, MaxPerIP: 20, MaxPerDevice: 5, MaxReauth: 5, Now: c.Now}
}

// throttleEnv：newUserDB 里有 alice（1）和 bob（2）。
type throttleEnv struct {
	t    *testing.T
	ctx  context.Context
	conn *sql.DB
	c    *clock
	th   *Throttle
}

func newThrottleEnv(t *testing.T) *throttleEnv {
	c := newClock()
	return &throttleEnv{t: t, ctx: context.Background(), conn: newUserDB(t), c: c, th: newThrottle(c)}
}

func uid(id int64) *int64 { return &id }

func stranger(key string, user *int64, ip string) Attempt {
	return Attempt{Scope: ScopeLogin, UserKey: key, UserID: user, IP: ip}
}

func (e *throttleEnv) reserve(a Attempt) (*Ticket, *Block) {
	e.t.Helper()
	var tk *Ticket
	var b *Block
	err := db.Tx(e.ctx, e.conn, func(tx *sql.Tx) error {
		var err error
		tk, b, err = e.th.Reserve(e.ctx, tx, a)
		return err
	})
	if err != nil {
		e.t.Fatal(err)
	}
	return tk, b
}

// try 是一次完整的尝试：占名额，然后按 ok 记成功或失败。被拒时返回 Block。
func (e *throttleEnv) try(a Attempt, ok bool) *Block {
	e.t.Helper()
	tk, b := e.reserve(a)
	if b != nil {
		return b
	}
	if ok {
		if _, err := e.th.Succeed(e.ctx, e.conn, tk); err != nil {
			e.t.Fatal(err)
		}
	} else if _, err := e.th.Fail(e.ctx, e.conn, tk); err != nil {
		e.t.Fatal(err)
	}
	return nil
}

func (e *throttleEnv) blocked(a Attempt) *Block {
	e.t.Helper()
	b, err := e.th.Check(e.ctx, e.conn, a)
	if err != nil {
		e.t.Fatal(err)
	}
	return b
}

func TestThrottleLocksAUsernameAfterFiveFailures(t *testing.T) {
	e := newThrottleEnv(t)
	alice := stranger("alice", uid(1), "1.1.1.1")
	for i := 0; i < 4; i++ {
		if b := e.try(alice, false); b != nil {
			t.Fatalf("第 %d 次不应被拒：%+v", i+1, b)
		}
	}
	e.c.Advance(time.Minute)
	if e.try(alice, false) != nil {
		t.Fatal("第 5 次还能试")
	}
	b := e.blocked(alice)
	if b == nil || b.Limit != LimitUser {
		t.Fatalf("失败 5 次应锁定用户名, got %+v", b)
	}
	// 最早的 4 次在 0 分钟、第 5 次在 1 分钟：要等到第 1 次（倒数第 5 条）离开窗口，还有 14 分钟。
	if b.RetryAfter != 14*time.Minute {
		t.Fatalf("RetryAfter = %v, want 14m", b.RetryAfter)
	}
	// 锁的是账号，换 IP、换写法（按账号 id 计）都一样。
	if e.blocked(stranger("ALICE", uid(1), "2.2.2.2")) == nil {
		t.Fatal("锁定应针对账号，与 IP、大小写无关")
	}
	if e.blocked(stranger("bob", uid(2), "2.2.2.2")) != nil {
		t.Fatal("别的账号不受影响")
	}
	e.c.Advance(14*time.Minute - time.Second)
	if e.blocked(alice) == nil {
		t.Fatal("窗口内仍应锁定")
	}
	e.c.Advance(time.Second)
	if b := e.blocked(alice); b != nil {
		t.Fatalf("最早一次失败离开窗口后应解除, got %+v", b)
	}
}

func TestThrottleCountsUnknownUsernamesTheSameWay(t *testing.T) {
	e := newThrottleEnv(t)
	for i := 0; i < 5; i++ {
		e.try(stranger("ghost", nil, "1.1.1.1"), false)
	}
	if b := e.blocked(stranger("ghost", nil, "3.3.3.3")); b == nil || b.Limit != LimitUser {
		t.Fatalf("不存在的用户名也应锁定，否则锁不锁会暴露账号是否存在, got %+v", b)
	}
}

func TestThrottleSuccessResetsTheUsernameCounter(t *testing.T) {
	e := newThrottleEnv(t)
	alice := stranger("alice", uid(1), "1.1.1.1")
	for i := 0; i < 4; i++ {
		e.try(alice, false)
	}
	e.try(alice, true)
	for i := 0; i < 4; i++ {
		e.try(alice, false)
	}
	if e.blocked(alice) != nil {
		t.Fatal("成功登录之前的失败不应再计入")
	}
	// 与成功登录同一秒的失败也要计入（按记录顺序而不是时间判断"之后"）。
	e.try(alice, false)
	if e.blocked(alice) == nil {
		t.Fatal("成功之后同一秒内的 5 次失败应锁定")
	}
	// 已识别设备上的成功登录不清零：主人登录一次，撞密码的人不该因此又多出 5 次机会。
	e.try(Attempt{Scope: ScopeDevice, UserKey: "alice", UserID: uid(1), IP: "9.9.9.9", Device: "d1"}, true)
	if e.blocked(alice) == nil {
		t.Fatal("已识别设备上的成功登录不应解开陌生设备的锁")
	}
}

func TestThrottleBlocksAnIPAcrossUsernames(t *testing.T) {
	e := newThrottleEnv(t)
	for i := 0; i < 19; i++ {
		e.try(stranger(fmt.Sprintf("guess%d", i), nil, "6.6.6.6"), false)
	}
	if e.blocked(stranger("alice", uid(1), "6.6.6.6")) != nil {
		t.Fatal("同一 IP 失败 19 次不应封禁")
	}
	e.try(stranger("guess19", nil, "6.6.6.6"), false)
	if b := e.blocked(stranger("alice", uid(1), "6.6.6.6")); b == nil || b.Limit != LimitIP {
		t.Fatalf("同一 IP 失败 20 次应封禁，对任何用户名都一样, got %+v", b)
	}
	if e.blocked(stranger("alice", uid(1), "7.7.7.7")) != nil {
		t.Fatal("别的 IP 不受影响")
	}
	e.c.Advance(15 * time.Minute)
	if e.blocked(stranger("alice", uid(1), "6.6.6.6")) != nil {
		t.Fatal("窗口过后应解除 IP 封禁")
	}
}

func TestThrottleGroupsIPv6ByPrefix(t *testing.T) {
	e := newThrottleEnv(t)
	for i := 0; i < 20; i++ {
		// 同一个 /64 里每次换一个地址。
		e.try(stranger(fmt.Sprintf("g%d", i), nil, fmt.Sprintf("2001:db8:1:2::%x", i+1)), false)
	}
	if b := e.blocked(stranger("alice", uid(1), "2001:db8:1:2:ffff::1")); b == nil || b.Limit != LimitIP {
		t.Fatalf("同一个 /64 里换地址不应绕过按 IP 的限次, got %+v", b)
	}
	if e.blocked(stranger("alice", uid(1), "2001:db8:1:3::1")) != nil {
		t.Fatal("别的 /64 不受影响")
	}
	for in, want := range map[string]string{
		"2001:db8:1:2:3:4:5:6": "2001:db8:1:2::/64", "1.2.3.4": "1.2.3.4", "::ffff:1.2.3.4": "1.2.3.4",
		"fe80::1%eth0": "fe80::/64", "unknown": "unknown",
	} {
		if got := CountingIP(in); got != want {
			t.Errorf("CountingIP(%q) = %q, want %q", in, got, want)
		}
	}
}

// 已识别设备的尝试不受按用户名、按 IP 的限制，只受它自己的。
func TestThrottleDeviceAttemptsHaveTheirOwnBudget(t *testing.T) {
	e := newThrottleEnv(t)
	for i := 0; i < 5; i++ {
		e.try(stranger("alice", uid(1), "6.6.6.6"), false)
	}
	for i := 0; i < 15; i++ {
		e.try(stranger(fmt.Sprintf("g%d", i), nil, "6.6.6.6"), false)
	}
	if b := e.blocked(stranger("alice", uid(1), "8.8.8.8")); b == nil || b.Limit != LimitUser {
		t.Fatalf("陌生设备登录 alice 应被锁, got %+v", b)
	}
	dev := Attempt{Scope: ScopeDevice, UserKey: "alice", UserID: uid(1), IP: "6.6.6.6", Device: "d1"}
	if b := e.blocked(dev); b != nil {
		t.Fatalf("带着有效标记的登录不受按用户名、按 IP 的锁定影响, got %+v", b)
	}
	for i := 0; i < 4; i++ {
		e.try(dev, false)
	}
	if e.blocked(dev) != nil {
		t.Fatal("标记失败 4 次不应锁")
	}
	e.try(dev, false)
	if b := e.blocked(dev); b == nil || b.Limit != LimitDevice {
		t.Fatalf("标记失败 5 次应锁住这个标记, got %+v", b)
	}
	if e.blocked(Attempt{Scope: ScopeDevice, UserKey: "alice", UserID: uid(1), IP: "6.6.6.6", Device: "d2"}) != nil {
		t.Fatal("别的标记不受影响")
	}
	// 标记的失败不算进陌生设备的计数：bob 在同一个 IP 上照样能试（IP 上陌生设备的失败是 20）。
	if n := e.count(`SELECT COUNT(*) FROM login_attempts WHERE scope = 'login'`); n != 20 {
		t.Fatalf("陌生设备的记录 = %d, want 20", n)
	}
}

// 重新验证只按账号计数，和登录互不相干。
func TestThrottleReauthIsCountedSeparately(t *testing.T) {
	e := newThrottleEnv(t)
	for i := 0; i < 20; i++ {
		e.try(stranger("alice", uid(1), "6.6.6.6"), false)
	}
	reauth := Attempt{Scope: ScopeReauth, UserKey: "alice", UserID: uid(1), IP: "6.6.6.6"}
	if b := e.blocked(reauth); b != nil {
		t.Fatalf("门外的失败不应连累已登录会话的重新验证, got %+v", b)
	}
	for i := 0; i < 5; i++ {
		e.try(reauth, false)
	}
	if b := e.blocked(reauth); b == nil || b.Limit != LimitReauth {
		t.Fatalf("重新验证失败 5 次应锁住重新验证, got %+v", b)
	}
	if e.blocked(Attempt{Scope: ScopeReauth, UserKey: "bob", UserID: uid(2), IP: "6.6.6.6"}) != nil {
		t.Fatal("别的账号的重新验证不受影响")
	}
	e.c.Advance(15 * time.Minute)
	e.try(reauth, true)
	for i := 0; i < 4; i++ {
		e.try(reauth, false)
	}
	if e.blocked(reauth) != nil {
		t.Fatal("成功之后重新计数")
	}
}

func (e *throttleEnv) count(q string, args ...any) int {
	e.t.Helper()
	var n int
	if err := e.conn.QueryRow(q, args...).Scan(&n); err != nil {
		e.t.Fatal(err)
	}
	return n
}

// 进行中的尝试也占名额；撤销的不计数。
func TestThrottlePendingAttemptsCount(t *testing.T) {
	e := newThrottleEnv(t)
	alice := stranger("alice", uid(1), "1.1.1.1")
	var tickets []*Ticket
	for i := 0; i < 5; i++ {
		tk, b := e.reserve(alice)
		if b != nil {
			t.Fatalf("第 %d 个名额不应被拒", i+1)
		}
		tickets = append(tickets, tk)
	}
	if _, b := e.reserve(alice); b == nil {
		t.Fatal("5 个进行中的尝试已经占满了名额")
	}
	for _, tk := range tickets[:2] {
		if err := e.th.Release(e.ctx, e.conn, tk); err != nil {
			t.Fatal(err)
		}
	}
	if _, b := e.reserve(alice); b != nil {
		t.Fatal("撤销的名额应空出来")
	}
	if n := e.count(`SELECT COUNT(*) FROM login_attempts`); n != 4 {
		t.Fatalf("记录 = %d, want 4（撤销的删掉了）", n)
	}
}

// 一批并发的尝试里，能占到名额的不会比限次多（Reserve 在写事务里检查和占位）。
func TestThrottleConcurrentReservationsNeverExceedTheLimit(t *testing.T) {
	e := newThrottleEnv(t)
	const n = 60
	var mu sync.Mutex
	got := 0
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			var tk *Ticket
			err := db.Tx(e.ctx, e.conn, func(tx *sql.Tx) error {
				var err error
				tk, _, err = e.th.Reserve(e.ctx, tx, stranger(fmt.Sprintf("u%d", i), nil, "5.5.5.5"))
				return err
			})
			if err != nil {
				t.Error(err)
				return
			}
			if tk != nil {
				mu.Lock()
				got++
				mu.Unlock()
			}
		}(i)
	}
	wg.Wait()
	if got != 20 {
		t.Fatalf("并发 %d 个尝试占到了 %d 个名额, want 20（按 IP 的限次）", n, got)
	}
}

func TestThrottleFailReportsTheMomentALockStarts(t *testing.T) {
	e := newThrottleEnv(t)
	alice := stranger("alice", uid(1), "1.1.1.1")
	var reached [][]string
	for i := 0; i < 5; i++ {
		tk, _ := e.reserve(alice)
		r, err := e.th.Fail(e.ctx, e.conn, tk)
		if err != nil {
			t.Fatal(err)
		}
		reached = append(reached, r)
	}
	for i, r := range reached {
		want := 0
		if i == 4 {
			want = 1
		}
		if len(r) != want || (want == 1 && r[0] != LimitUser) {
			t.Fatalf("第 %d 次失败报告 %v", i+1, r)
		}
	}
}

func TestThrottleUnlockClearsEverythingAboutTheAccount(t *testing.T) {
	e := newThrottleEnv(t)
	for i := 0; i < 5; i++ {
		e.try(stranger("alice", uid(1), "1.1.1.1"), false)
		e.try(stranger("bob", uid(2), "1.1.1.1"), false)
		e.try(Attempt{Scope: ScopeDevice, UserKey: "alice", UserID: uid(1), IP: "1.1.1.1", Device: "d1"}, false)
		e.try(Attempt{Scope: ScopeReauth, UserKey: "alice", UserID: uid(1), IP: "1.1.1.1"}, false)
	}
	n, err := e.th.Unlock(e.ctx, e.conn, "alice", 1)
	if err != nil || n != 15 {
		t.Fatalf("Unlock = %d, %v; want 15", n, err)
	}
	for _, a := range []Attempt{
		stranger("alice", uid(1), "2.2.2.2"),
		{Scope: ScopeDevice, UserKey: "alice", UserID: uid(1), IP: "1.1.1.1", Device: "d1"},
		{Scope: ScopeReauth, UserKey: "alice", UserID: uid(1), IP: "1.1.1.1"},
	} {
		if b := e.blocked(a); b != nil {
			t.Fatalf("%s 应解除, got %+v", a.Scope, b)
		}
	}
	if e.blocked(stranger("bob", uid(2), "2.2.2.2")) == nil {
		t.Fatal("Unlock 只针对指定的账号")
	}
}

func TestThrottleStatus(t *testing.T) {
	e := newThrottleEnv(t)
	st, err := e.th.Status(e.ctx, e.conn, 1)
	if err != nil || st.LockedUntil != nil || st.ReauthLockedUntil != nil || st.FailuresLastDay != 0 {
		t.Fatalf("Status = %+v, %v", st, err)
	}
	for i := 0; i < 5; i++ {
		e.try(stranger("alice", uid(1), fmt.Sprintf("1.1.1.%d", i)), false)
	}
	e.c.Advance(20 * time.Minute)
	for i := 0; i < 5; i++ {
		e.try(stranger("alice", uid(1), fmt.Sprintf("1.1.2.%d", i)), false)
	}
	st, _ = e.th.Status(e.ctx, e.conn, 1)
	if st.LockedUntil == nil || *st.LockedUntil != e.c.Now().Add(15*time.Minute).Unix() || st.FailuresLastDay != 10 {
		t.Fatalf("Status = %+v", st)
	}
}

func TestThrottlePrune(t *testing.T) {
	e := newThrottleEnv(t)
	e.try(stranger("old", nil, "1.1.1.1"), false)
	e.c.Advance(30*24*time.Hour + time.Second)
	e.try(stranger("new", nil, "1.1.1.1"), false)
	n, err := e.th.Prune(e.ctx, e.conn)
	if err != nil || n != 1 {
		t.Fatalf("Prune = %d, %v; want 1", n, err)
	}
	var left string
	e.conn.QueryRow(`SELECT user_key FROM login_attempts`).Scan(&left)
	if left != "new" {
		t.Fatalf("应只删 30 天前的记录, 剩下 %q", left)
	}
}

// 只锁了某个已识别设备（它自己的失败次数到了上限）：Status 的 LockedUntil 是 nil、DeviceLockedUntil 是那个标记锁到的时刻；
// 几个标记都锁了取最晚的；ClearFailures（后台的解锁）之后两者都是 nil。
func TestThrottleStatusShowsDeviceLocks(t *testing.T) {
	e := newThrottleEnv(t)
	dev := func(d string) Attempt {
		return Attempt{Scope: ScopeDevice, UserKey: "alice", UserID: uid(1), IP: "1.1.1.1", Device: d}
	}
	for i := 0; i < 5; i++ {
		e.try(dev("d1"), false)
	}
	first := e.c.Now().Add(15 * time.Minute).Unix()
	e.c.Advance(5 * time.Minute)
	for i := 0; i < 5; i++ {
		e.try(dev("d2"), false)
	}
	e.try(dev("d3"), false) // 只失败一次：没锁
	st, err := e.th.Status(e.ctx, e.conn, 1)
	if err != nil || st.LockedUntil != nil || st.DeviceLockedUntil == nil || *st.DeviceLockedUntil != e.c.Now().Add(15*time.Minute).Unix() ||
		*st.DeviceLockedUntil <= first {
		t.Fatalf("Status = %+v, %v", st, err)
	}
	if other, _ := e.th.Status(e.ctx, e.conn, 2); other.DeviceLockedUntil != nil {
		t.Fatalf("别的账号：%+v", other)
	}
	if _, err := e.th.ClearFailures(e.ctx, e.conn, 1); err != nil {
		t.Fatal(err)
	}
	if st, _ = e.th.Status(e.ctx, e.conn, 1); st.DeviceLockedUntil != nil || st.LockedUntil != nil {
		t.Fatalf("解锁之后：%+v", st)
	}
}
