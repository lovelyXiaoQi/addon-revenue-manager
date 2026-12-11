package auth

import (
	"context"
	"database/sql"
	"strings"
	"testing"
	"time"

	"arris/internal/db/dbtest"
)

// clock 是测试用的可拨动时钟。
type clock struct{ t time.Time }

func (c *clock) Now() time.Time          { return c.t }
func (c *clock) Advance(d time.Duration) { c.t = c.t.Add(d) }

func newClock() *clock { return &clock{t: time.Unix(1_800_000_000, 0)} }

// newUserDB 返回一个已迁移的库，里面有 id 为 1 和 2 的两个账号（会话表有外键指向账号）。
func newUserDB(t *testing.T) *sql.DB {
	t.Helper()
	conn := dbtest.New(t)
	for _, name := range []string{"alice", "bob"} {
		if _, err := conn.Exec(`INSERT INTO users (username, display_name, password_hash, created_at, updated_at)
			VALUES (?, ?, 'x', 0, 0)`, name, name); err != nil {
			t.Fatal(err)
		}
	}
	return conn
}

func newSessionStore(c *clock) *SessionStore {
	return &SessionStore{Idle: 2 * time.Hour, Max: 12 * time.Hour, Now: c.Now}
}

func TestSessionTokenIsStoredHashed(t *testing.T) {
	ctx := context.Background()
	conn := newUserDB(t)
	c := newClock()
	s := newSessionStore(c)

	issued, err := s.Create(ctx, conn, 1, "10.0.0.1", "Mozilla/5.0")
	if err != nil {
		t.Fatal(err)
	}
	if len(issued.Token) != 43 || len(issued.CSRFToken) != 43 || issued.Token == issued.CSRFToken {
		t.Fatalf("令牌形状不对: %+v", issued)
	}
	if issued.ExpiresAt != c.t.Add(12*time.Hour).Unix() {
		t.Fatalf("ExpiresAt = %d, want 登录时间 + 12 小时", issued.ExpiresAt)
	}
	var stored, csrf, ip, ua string
	if err := conn.QueryRow(`SELECT token_hash, csrf_token, ip, user_agent FROM sessions WHERE id = ?`, issued.ID).
		Scan(&stored, &csrf, &ip, &ua); err != nil {
		t.Fatal(err)
	}
	if stored == issued.Token || stored != HashToken(issued.Token) || len(stored) != 64 {
		t.Fatalf("库里应只有令牌的 SHA-256, got %q", stored)
	}
	if csrf != issued.CSRFToken || ip != "10.0.0.1" || ua != "Mozilla/5.0" {
		t.Fatalf("会话行内容不对: %q %q %q", csrf, ip, ua)
	}
	// 已知向量：SHA-256("test-token")。
	if HashToken("test-token") != "4c5dc9b7708905f77f5e5d16316b5dfb425e68cb326dcd55a860e90a7707031e" {
		t.Fatalf("HashToken = %s", HashToken("test-token"))
	}

	got, err := s.Lookup(ctx, conn, issued.Token)
	if err != nil || got == nil {
		t.Fatalf("Lookup = %v, %v", got, err)
	}
	if got.ID != issued.ID || got.UserID != 1 || got.CSRFToken != issued.CSRFToken {
		t.Fatalf("Lookup 结果不对: %+v", got)
	}
	for _, bad := range []string{"", issued.Token + "x", stored, strings.ToUpper(issued.Token)} {
		if got, err := s.Lookup(ctx, conn, bad); err != nil || got != nil {
			t.Fatalf("Lookup(%q) = %v, %v; want nil", bad, got, err)
		}
	}
}

func TestSessionIdleExpiry(t *testing.T) {
	ctx := context.Background()
	conn := newUserDB(t)
	c := newClock()
	s := newSessionStore(c)
	issued, _ := s.Create(ctx, conn, 1, "ip", "ua")

	c.Advance(2*time.Hour - time.Second)
	if got, _ := s.Lookup(ctx, conn, issued.Token); got == nil {
		t.Fatal("空闲不到 2 小时不应失效")
	}
	// 上一次查询刷新了 last_seen_at，从那时起再空闲满 2 小时才失效。
	c.Advance(2*time.Hour - time.Second)
	if got, _ := s.Lookup(ctx, conn, issued.Token); got == nil {
		t.Fatal("有操作就应续期")
	}
	c.Advance(2 * time.Hour)
	if got, err := s.Lookup(ctx, conn, issued.Token); err != nil || got != nil {
		t.Fatalf("空闲满 2 小时应失效, got %v, %v", got, err)
	}
	var n int
	conn.QueryRow(`SELECT COUNT(*) FROM sessions`).Scan(&n)
	if n != 0 {
		t.Fatal("过期的会话应在查到时删除")
	}
}

func TestSessionAbsoluteExpiry(t *testing.T) {
	ctx := context.Background()
	conn := newUserDB(t)
	c := newClock()
	s := newSessionStore(c)
	issued, _ := s.Create(ctx, conn, 1, "ip", "ua")

	// 一直有操作也只能用到登录后 12 小时。
	for elapsed := time.Duration(0); elapsed < 12*time.Hour-30*time.Minute; elapsed += 30 * time.Minute {
		c.Advance(30 * time.Minute)
		if got, _ := s.Lookup(ctx, conn, issued.Token); got == nil {
			t.Fatalf("登录后 %v 不应失效", elapsed+30*time.Minute)
		}
	}
	c.t = time.Unix(issued.ExpiresAt, 0)
	if got, _ := s.Lookup(ctx, conn, issued.Token); got != nil {
		t.Fatal("到了绝对过期时间应失效")
	}
}

func TestSessionTouchIsThrottled(t *testing.T) {
	ctx := context.Background()
	conn := newUserDB(t)
	c := newClock()
	s := newSessionStore(c)
	issued, _ := s.Create(ctx, conn, 1, "ip", "ua")
	created := c.t.Unix()

	lastSeen := func() int64 {
		var v int64
		conn.QueryRow(`SELECT last_seen_at FROM sessions WHERE id = ?`, issued.ID).Scan(&v)
		return v
	}
	c.Advance(59 * time.Second)
	s.Lookup(ctx, conn, issued.Token)
	if lastSeen() != created {
		t.Fatal("一分钟内不应写 last_seen_at")
	}
	c.Advance(time.Second)
	got, _ := s.Lookup(ctx, conn, issued.Token)
	if lastSeen() != created+60 || got.LastSeenAt != created+60 {
		t.Fatal("满一分钟应更新 last_seen_at")
	}
}

func TestSessionUserAgentIsTruncated(t *testing.T) {
	ctx := context.Background()
	conn := newUserDB(t)
	s := newSessionStore(newClock())
	issued, _ := s.Create(ctx, conn, 1, "ip", strings.Repeat("浏", 500))
	var ua string
	conn.QueryRow(`SELECT user_agent FROM sessions WHERE id = ?`, issued.ID).Scan(&ua)
	if ua != strings.Repeat("浏", 300) {
		t.Fatalf("浏览器标识应截到 300 个字符, got %d", len([]rune(ua)))
	}
}

func TestSessionListAndRevoke(t *testing.T) {
	ctx := context.Background()
	conn := newUserDB(t)
	c := newClock()
	s := newSessionStore(c)

	a1, _ := s.Create(ctx, conn, 1, "ip-a1", "ua-a1")
	c.Advance(2 * time.Minute)
	a2, _ := s.Create(ctx, conn, 1, "ip-a2", "ua-a2")
	c.Advance(2 * time.Minute)
	a3, _ := s.Create(ctx, conn, 1, "ip-a3", "ua-a3")
	b1, _ := s.Create(ctx, conn, 2, "ip-b1", "ua-b1")

	list, err := s.List(ctx, conn, 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 3 || list[0].ID != a3.ID || list[1].ID != a2.ID || list[2].ID != a1.ID {
		t.Fatalf("应按最近活动排序: %+v", list)
	}
	for _, sess := range list {
		if sess.CSRFToken != "" {
			t.Fatal("列表里不应带 CSRF 令牌")
		}
		if sess.UserID != 1 || sess.IP == "" || sess.UserAgent == "" {
			t.Fatalf("列表行内容不对: %+v", sess)
		}
	}
	if empty, _ := s.List(ctx, conn, 99); empty == nil || len(empty) != 0 {
		t.Fatal("没有会话时应返回空切片")
	}

	if n, err := s.RevokeAllExcept(ctx, conn, 1, a2.ID); err != nil || n != 2 {
		t.Fatalf("RevokeAllExcept = %d, %v; want 2", n, err)
	}
	if got, _ := s.Lookup(ctx, conn, a1.Token); got != nil {
		t.Fatal("其他会话应已失效")
	}
	if got, _ := s.Lookup(ctx, conn, a3.Token); got != nil {
		t.Fatal("其他会话应已失效")
	}
	if got, _ := s.Lookup(ctx, conn, a2.Token); got == nil {
		t.Fatal("保留的会话不应失效")
	}
	if got, _ := s.Lookup(ctx, conn, b1.Token); got == nil {
		t.Fatal("别的账号的会话不应受影响")
	}

	if err := s.Revoke(ctx, conn, a2.ID); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Lookup(ctx, conn, a2.Token); got != nil {
		t.Fatal("Revoke 后会话应失效")
	}

	b2, _ := s.Create(ctx, conn, 2, "ip", "ua")
	if n, err := s.RevokeAll(ctx, conn, 2); err != nil || n != 2 {
		t.Fatalf("RevokeAll = %d, %v; want 2", n, err)
	}
	for _, tok := range []string{b1.Token, b2.Token} {
		if got, _ := s.Lookup(ctx, conn, tok); got != nil {
			t.Fatal("RevokeAll 后全部会话应失效")
		}
	}
}

func TestSessionPrune(t *testing.T) {
	ctx := context.Background()
	conn := newUserDB(t)
	c := newClock()
	s := newSessionStore(c)

	idle, _ := s.Create(ctx, conn, 1, "ip", "ua")
	c.Advance(time.Hour)
	live, _ := s.Create(ctx, conn, 1, "ip", "ua")
	expired, _ := s.Create(ctx, conn, 2, "ip", "ua")
	conn.Exec(`UPDATE sessions SET expires_at = ? WHERE id = ?`, c.t.Unix(), expired.ID)
	c.Advance(time.Hour) // idle 已空闲满 2 小时；live 只空闲 1 小时

	n, err := s.Prune(ctx, conn)
	if err != nil || n != 2 {
		t.Fatalf("Prune = %d, %v; want 2", n, err)
	}
	var ids []int64
	rows, _ := conn.Query(`SELECT id FROM sessions`)
	for rows.Next() {
		var id int64
		rows.Scan(&id)
		ids = append(ids, id)
	}
	rows.Close()
	if len(ids) != 1 || ids[0] != live.ID {
		t.Fatalf("剩下的会话 = %v, want [%d]（删掉 %d 和 %d）", ids, live.ID, idle.ID, expired.ID)
	}
}

func TestCSRF(t *testing.T) {
	tok := NewToken()
	if len(tok) != 43 || strings.ContainsAny(tok, "+/=") {
		t.Fatalf("令牌应为 43 个 URL 安全字符: %q", tok)
	}
	if NewToken() == tok {
		t.Fatal("令牌应是随机的")
	}
	if !CSRFEqual(tok, tok) {
		t.Fatal("相同的令牌应通过")
	}
	for _, sent := range []string{"", tok + "x", tok[:42], strings.ToUpper(tok)} {
		if sent != tok && CSRFEqual(sent, tok) {
			t.Fatalf("CSRFEqual(%q) 应不通过", sent)
		}
	}
	if CSRFEqual("", "") {
		t.Fatal("会话里没有令牌时一律不通过")
	}
}

// 会话列表不列已经过期（空闲过期、绝对过期）但还没清理的会话，每条给出什么时候失效（以前全列、也没有失效时间）。
func TestSessionListSkipsExpiredSessions(t *testing.T) {
	ctx := context.Background()
	conn := newUserDB(t)
	c := newClock()
	s := newSessionStore(c)
	idle, _ := s.Create(ctx, conn, 1, "ip", "ua")
	c.Advance(time.Hour)
	live, _ := s.Create(ctx, conn, 1, "ip", "ua")
	old, _ := s.Create(ctx, conn, 1, "ip", "ua")
	conn.Exec(`UPDATE sessions SET expires_at = ? WHERE id = ?`, c.t.Add(time.Minute).Unix(), old.ID)
	c.Advance(time.Hour) // idle 空闲满 2 小时；old 过了绝对过期时间
	list, err := s.List(ctx, conn, 1)
	if err != nil || len(list) != 1 || list[0].ID != live.ID {
		t.Fatalf("List = %+v, %v; want 只有 %d（%d 空闲过期、%d 绝对过期）", list, err, live.ID, idle.ID, old.ID)
	}
	if got := s.EffectiveExpiry(list[0]); got != c.t.Add(time.Hour).Unix() {
		t.Fatalf("失效时间 = %d, want 空闲超时先到 %d", got, c.t.Add(time.Hour).Unix())
	}
	if n, _ := s.CountActive(ctx, conn, 1); n != 1 {
		t.Fatalf("CountActive = %d, want 1", n)
	}
}
