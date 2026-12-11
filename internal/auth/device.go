package auth

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"arris/internal/db"
)

// 已识别设备（"在这个浏览器上成功登录过这个账号"）的标记。
//
// 登录成功后，服务端给这个浏览器发一个随机标记（32 字节，与会话令牌同样的生成方式），绑定到刚登录的账号，库里只存它的
// SHA-256（login_devices）；浏览器把它放在一个 __Host- 前缀、HttpOnly、Secure、SameSite=Strict 的 Cookie 里
// （HTTP 层负责，见 internal/api）。同一个浏览器登录过几个账号就有几个标记，一个 Cookie 里最多放 MaxDeviceTokens 个，
// 最近用过的在前。
//
// 带着对这个用户名有效的标记来登录，就不受"按用户名锁定"的影响，只按这个标记自己的失败次数限制（Throttle 的
// ScopeDevice）：陌生人撞密码把用户名锁住，账号的主人在自己常用的浏览器上照样能登录。标记伪造不了（随机数），
// 换一个账号用不了（绑定账号），被偷走了也只多出这一个标记自己的那份失败次数，而且要先有密码才谈得上。
//
// 有效期：每次凭它成功登录顺延 DeviceTTL。改密码、管理员重置密码或双因素身份认证、管理员让它全部退出登录、停用账号时，
// 这个账号发出的标记全部作废（RevokeAll）。
//
// 个数：一个账号最多 MaxDevicesPerAccount 个有记录的标记，新发一个时淘汰最久没用来登录过的。

// MaxDeviceTokens 是一个 Cookie 里最多带几个标记（一个浏览器最多记住几个账号）。
const MaxDeviceTokens = 5

// MaxDevicesPerAccount 是一个账号最多有几个标记。一个人常用的浏览器（办公室、家里、笔记本、手机）加上清过 Cookie、
// 换过电脑留下的，10 个绰绰有余；以前没有上限，每次不带标记登录成功就多一个（复查时连刷一分钟多出三千多个）。
// 淘汰的是最久没用来登录过的，被淘汰的浏览器下次按陌生设备登录、重新拿一个。
const MaxDevicesPerAccount = 10

// DefaultDeviceTTL：60 天没在这个浏览器上成功登录过，就不再认它。团队成员至少一两个月会登录一次；
// 更久没用的浏览器（换掉的电脑、借用过的电脑）应该自然失效。
const DefaultDeviceTTL = 60 * 24 * time.Hour

// 浏览器标识只用来在管理界面里帮人认出设备，截断以免占地方。
const maxDeviceUserAgentRunes = 300

// DeviceStore 管理已识别设备的标记。
type DeviceStore struct {
	TTL time.Duration
	Now func() time.Time
}

// Device 是一个对某个账号有效的标记（库里的一行）。
type Device struct {
	Hash   string // 标记的 SHA-256
	Token  string // 原始标记（只在这次请求里有，从 Cookie 来）
	UserID int64
}

func (s *DeviceStore) ttl() time.Duration {
	if s.TTL > 0 {
		return s.TTL
	}
	return DefaultDeviceTTL
}

// ParseDeviceTokens 把 Cookie 的值拆成标记：用 "." 分隔，每个都必须是 NewToken 的形状（43 个 URL 安全的 Base64 字符），
// 其余的丢掉；最多取前 MaxDeviceTokens 个，去重。
func ParseDeviceTokens(value string) []string {
	var out []string
	seen := map[string]bool{}
	for _, part := range strings.Split(value, ".") {
		if len(out) == MaxDeviceTokens {
			break
		}
		if !isToken43(part) || seen[part] {
			continue
		}
		seen[part] = true
		out = append(out, part)
	}
	return out
}

// JoinDeviceTokens 是 ParseDeviceTokens 的反过程。
func JoinDeviceTokens(tokens []string) string { return strings.Join(tokens, ".") }

func isToken43(s string) bool {
	if len(s) != 43 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
			return false
		}
	}
	return true
}

// Match 返回 tokens 里对 userID 有效（没过期）的那个标记；没有时返回 nil。
// 只回答"对这个账号有没有"，不说别的标记对谁有效。
func (s *DeviceStore) Match(ctx context.Context, q db.Querier, userID int64, tokens []string) (*Device, error) {
	now := s.Now().Unix()
	for _, tok := range tokens {
		h := HashToken(tok)
		var one int
		err := q.QueryRowContext(ctx,
			`SELECT 1 FROM login_devices WHERE token_hash = ? AND user_id = ? AND expires_at > ?`, h, userID, now).Scan(&one)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, err
		}
		return &Device{Hash: h, Token: tok, UserID: userID}, nil
	}
	return nil, nil
}

// Remember 在 userID 成功登录之后调用：matched 不为 nil 时顺延它的有效期，否则给这个浏览器新发一个标记。
// 返回要写回 Cookie 的标记列表：这个账号的在最前，后面是 tokens 里其余仍然有效的（别的账号的），最多 MaxDeviceTokens 个；
// 已经失效的顺手去掉。
func (s *DeviceStore) Remember(ctx context.Context, q db.Querier, userID int64, matched *Device, tokens []string,
	ip, userAgent string) ([]string, error) {
	now := s.Now()
	expires := now.Add(s.ttl()).Unix()
	ua := firstRunes(userAgent, maxDeviceUserAgentRunes)
	var mine string
	if matched != nil {
		res, err := q.ExecContext(ctx,
			`UPDATE login_devices SET last_used_at = ?, expires_at = ?, ip = ?, user_agent = ? WHERE token_hash = ? AND user_id = ?`,
			now.Unix(), expires, ip, ua, matched.Hash, userID)
		if err != nil {
			return nil, err
		}
		if n, err := res.RowsAffected(); err != nil {
			return nil, err
		} else if n == 1 {
			mine = matched.Token
		}
	}
	if mine == "" {
		mine = NewToken()
		h := HashToken(mine)
		if _, err := q.ExecContext(ctx,
			`INSERT INTO login_devices (token_hash, user_id, created_at, last_used_at, expires_at, ip, user_agent)
			 VALUES (?, ?, ?, ?, ?, ?, ?)`, h, userID, now.Unix(), now.Unix(), expires, ip, ua); err != nil {
			return nil, err
		}
		// 过期的先清掉，再把超过上限的淘汰最久没用来登录过的（刚发的这个一定留着）。
		if _, err := q.ExecContext(ctx, `DELETE FROM login_devices WHERE user_id = ? AND token_hash != ? AND expires_at <= ?`,
			userID, h, now.Unix()); err != nil {
			return nil, err
		}
		if _, err := q.ExecContext(ctx,
			`DELETE FROM login_devices WHERE user_id = ? AND token_hash != ? AND token_hash NOT IN (
			   SELECT token_hash FROM login_devices WHERE user_id = ? AND token_hash != ?
			    ORDER BY last_used_at DESC, created_at DESC, token_hash LIMIT ?)`,
			userID, h, userID, h, MaxDevicesPerAccount-1); err != nil {
			return nil, err
		}
	}
	out := []string{mine}
	for _, tok := range tokens {
		if len(out) == MaxDeviceTokens {
			break
		}
		if tok == mine {
			continue
		}
		var one int
		err := q.QueryRowContext(ctx, `SELECT 1 FROM login_devices WHERE token_hash = ? AND expires_at > ?`,
			HashToken(tok), now.Unix()).Scan(&one)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, err
		}
		out = append(out, tok)
	}
	return out, nil
}

// RevokeAll 作废账号发出的全部标记，返回作废了几个。
func (s *DeviceStore) RevokeAll(ctx context.Context, q db.Querier, userID int64) (int64, error) {
	res, err := q.ExecContext(ctx, `DELETE FROM login_devices WHERE user_id = ?`, userID)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// Count 返回账号现在有效的标记个数（管理界面用）。
func (s *DeviceStore) Count(ctx context.Context, q db.Querier, userID int64) (int, error) {
	var n int
	err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM login_devices WHERE user_id = ? AND expires_at > ?`,
		userID, s.Now().Unix()).Scan(&n)
	return n, err
}

// Prune 删除过期的标记，返回删除的条数。
func (s *DeviceStore) Prune(ctx context.Context, q db.Querier) (int64, error) {
	res, err := q.ExecContext(ctx, `DELETE FROM login_devices WHERE expires_at <= ?`, s.Now().Unix())
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}
