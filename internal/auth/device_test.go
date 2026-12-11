package auth

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestDeviceTokensParseAndJoin(t *testing.T) {
	a, b := NewToken(), NewToken()
	got := ParseDeviceTokens(a + ".bad." + b + "." + a + "." + strings.Repeat("x", 44))
	if len(got) != 2 || got[0] != a || got[1] != b {
		t.Fatalf("ParseDeviceTokens = %v", got)
	}
	if JoinDeviceTokens(got) != a+"."+b {
		t.Fatal("JoinDeviceTokens 应与 Parse 互逆")
	}
	var many []string
	for i := 0; i < 8; i++ {
		many = append(many, NewToken())
	}
	if n := len(ParseDeviceTokens(JoinDeviceTokens(many))); n != MaxDeviceTokens {
		t.Fatalf("最多取 %d 个, got %d", MaxDeviceTokens, n)
	}
}

func TestDeviceTokenIsBoundToItsAccountAndExpires(t *testing.T) {
	ctx := context.Background()
	conn := newUserDB(t)
	c := newClock()
	s := &DeviceStore{TTL: 60 * 24 * time.Hour, Now: c.Now}

	tokens, err := s.Remember(ctx, conn, 1, nil, nil, "10.0.0.1", "Mozilla")
	if err != nil || len(tokens) != 1 {
		t.Fatalf("Remember = %v, %v", tokens, err)
	}
	var stored string
	conn.QueryRow(`SELECT token_hash FROM login_devices WHERE user_id = 1`).Scan(&stored)
	if stored != HashToken(tokens[0]) {
		t.Fatal("库里应只存标记的 SHA-256")
	}
	if d, _ := s.Match(ctx, conn, 1, tokens); d == nil || d.Token != tokens[0] {
		t.Fatal("标记应对发给的账号有效")
	}
	if d, _ := s.Match(ctx, conn, 2, tokens); d != nil {
		t.Fatal("标记不能拿去给别的账号用")
	}
	if d, _ := s.Match(ctx, conn, 1, []string{NewToken()}); d != nil {
		t.Fatal("编出来的标记无效")
	}
	// 再次成功登录：顺延，不换标记。
	c.Advance(59 * 24 * time.Hour)
	d, _ := s.Match(ctx, conn, 1, tokens)
	again, err := s.Remember(ctx, conn, 1, d, tokens, "10.0.0.2", "Mozilla")
	if err != nil || len(again) != 1 || again[0] != tokens[0] {
		t.Fatalf("顺延时应保留原来的标记, got %v, %v", again, err)
	}
	c.Advance(59 * 24 * time.Hour)
	if d, _ := s.Match(ctx, conn, 1, tokens); d == nil {
		t.Fatal("顺延之后仍在有效期内")
	}
	c.Advance(24 * time.Hour)
	if d, _ := s.Match(ctx, conn, 1, tokens); d != nil {
		t.Fatal("60 天没用过应失效")
	}
	if n, _ := s.Prune(ctx, conn); n != 1 {
		t.Fatalf("Prune = %d, want 1", n)
	}
}

func TestDeviceCookieKeepsOtherAccountsAndDropsDeadTokens(t *testing.T) {
	ctx := context.Background()
	conn := newUserDB(t)
	c := newClock()
	s := &DeviceStore{TTL: time.Hour, Now: c.Now}
	bob, _ := s.Remember(ctx, conn, 2, nil, nil, "", "")
	dead := NewToken()
	list, err := s.Remember(ctx, conn, 1, nil, append([]string{dead}, bob...), "", "")
	if err != nil || len(list) != 2 || list[1] != bob[0] {
		t.Fatalf("应保留别的账号仍有效的标记、去掉无效的：%v, %v", list, err)
	}
	if n, _ := s.RevokeAll(ctx, conn, 1); n != 1 {
		t.Fatalf("RevokeAll = %d", n)
	}
	if d, _ := s.Match(ctx, conn, 1, list); d != nil {
		t.Fatal("作废之后不再有效")
	}
	if d, _ := s.Match(ctx, conn, 2, list); d == nil {
		t.Fatal("只作废指定账号的")
	}
}
