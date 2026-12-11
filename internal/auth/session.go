package auth

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"time"

	"arris/internal/db"
)

// 每个请求都写一次 last_seen_at 太浪费；空闲超时以分钟计，一分钟的误差无所谓。
const sessionTouchInterval = 60

// 浏览器标识只用来在"我的登录"里帮用户认出设备，截断以免占地方。
const maxUserAgentRunes = 300

// MaxSessionsPerAccount 是一个账号同时最多有几个会话，新建时淘汰最久没用的。一个人同时开着的浏览器（一个浏览器的
// 几个标签页共用一个会话）加上没退出就关掉的，10 个绰绰有余；以前没有上限，脚本刷登录一分钟多出三千多个活着的会话，
// "按会话限速"也就按会话数成倍放大。
const MaxSessionsPerAccount = 10

// Session 是会话表里的一行。
type Session struct {
	ID         int64
	UserID     int64
	CSRFToken  string // List 返回的结果里为空：别的会话的 CSRF 令牌没有理由离开数据库
	CreatedAt  int64
	LastSeenAt int64
	ExpiresAt  int64 // 绝对过期时间；空闲过期由 LastSeenAt + 空闲时长决定
	// ReauthAt 是这个会话最近一次确认身份（登录密码 + 动态验证码或恢复码）的时间（Unix 秒）；0 = 没确认过。
	// 只有 Lookup、Get 填它。
	ReauthAt  int64
	IP        string
	UserAgent string
}

// IssuedSession 是刚创建的会话。Token 是要写进 Cookie 的原始令牌，只在这里出现一次，库里只有它的 SHA-256。
type IssuedSession struct {
	ID        int64
	Token     string
	CSRFToken string
	ExpiresAt int64 // Unix 秒；Cookie 的有效期应与之一致
}

// SessionStore 管理服务端会话。浏览器拿着随机令牌（HttpOnly Cookie），库里只存它的 SHA-256，
// 所以读到会话表也无法登录。每个会话有自己的 CSRF 令牌，前端在 X-CSRF-Token 里带回。
type SessionStore struct {
	Idle time.Duration // 无操作多久失效
	Max  time.Duration // 从登录起最长有效多久
	Now  func() time.Time
}

// HashToken 返回令牌在库里的存法。
func HashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

func (s *SessionStore) now() int64 { return s.Now().Unix() }

func (s *SessionStore) idleSeconds() int64 { return int64(s.Idle / time.Second) }

// Create 为 userID 新建会话，从现在起最长有效 Max。账号的会话超过 MaxSessionsPerAccount 个时淘汰最久没用的。
func (s *SessionStore) Create(ctx context.Context, q db.Querier, userID int64, ip, userAgent string) (*IssuedSession, error) {
	return s.CreateUntil(ctx, q, userID, ip, userAgent, 0)
}

// CreateUntil 同 Create，只是绝对过期时间不晚于 notAfter（Unix 秒；0 表示不限）。改密码、设置双因素身份认证换发会话时用：
// 新会话沿用旧会话的绝对过期时间，不能靠反复改密码把一次登录一直续下去。
func (s *SessionStore) CreateUntil(ctx context.Context, q db.Querier, userID int64, ip, userAgent string,
	notAfter int64) (*IssuedSession, error) {
	token, csrf := NewToken(), NewToken()
	now := s.now()
	expires := now + int64(s.Max/time.Second)
	if notAfter > 0 && notAfter < expires {
		expires = notAfter
	}
	res, err := q.ExecContext(ctx,
		`INSERT INTO sessions (token_hash, user_id, csrf_token, created_at, last_seen_at, expires_at, ip, user_agent)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		HashToken(token), userID, csrf, now, now, expires, ip, firstRunes(userAgent, maxUserAgentRunes))
	if err != nil {
		return nil, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return nil, err
	}
	// 先清掉这个账号已经过期（绝对过期或空闲过期）、还没清理的会话：它们不该占名额，也不该让还在用的被挤掉。
	if _, err := q.ExecContext(ctx, `DELETE FROM sessions WHERE user_id = ? AND id != ? AND (expires_at <= ? OR last_seen_at <= ?)`,
		userID, id, now, now-s.idleSeconds()); err != nil {
		return nil, err
	}
	// 还超过上限的淘汰最久没活动的（刚建的这个一定留着）。last_seen_at 最多每 60 秒写一次（sessionTouchInterval），
	// 一分钟以内都用过的几个分不出先后，按编号淘汰较早建的；同一个账号攒到 10 个以上还在一分钟内都用过，可以接受。
	if _, err := q.ExecContext(ctx,
		`DELETE FROM sessions WHERE user_id = ? AND id != ? AND id NOT IN (
		   SELECT id FROM sessions WHERE user_id = ? AND id != ? ORDER BY last_seen_at DESC, id DESC LIMIT ?)`,
		userID, id, userID, id, MaxSessionsPerAccount-1); err != nil {
		return nil, err
	}
	return &IssuedSession{ID: id, Token: token, CSRFToken: csrf, ExpiresAt: expires}, nil
}

// MarkReauth 在会话 sessionID 上原地记下确认身份的时间 at（Unix 秒），令牌不换。只给测试准备"已确认"的会话用；
// 正式的身份确认用 Rotate：确认之前被复制走的令牌不能跟着获得确认。
func (s *SessionStore) MarkReauth(ctx context.Context, q db.Querier, sessionID, at int64) error {
	_, err := q.ExecContext(ctx, `UPDATE sessions SET reauth_at = ? WHERE id = ?`, at, sessionID)
	return err
}

// Get 返回会话 sessionID，绝对过期、空闲过期都还没到；没有或已过期时返回 nil, nil。只读：不刷新 last_seen_at，
// 也不删过期的（事务里复查会话用）。
func (s *SessionStore) Get(ctx context.Context, q db.Querier, sessionID int64) (*Session, error) {
	var sess Session
	var ip, ua sql.NullString
	var reauth sql.NullInt64
	err := q.QueryRowContext(ctx,
		`SELECT id, user_id, csrf_token, created_at, last_seen_at, expires_at, reauth_at, ip, user_agent
		 FROM sessions WHERE id = ?`, sessionID).
		Scan(&sess.ID, &sess.UserID, &sess.CSRFToken, &sess.CreatedAt, &sess.LastSeenAt, &sess.ExpiresAt, &reauth, &ip, &ua)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	sess.IP, sess.UserAgent, sess.ReauthAt = ip.String, ua.String, reauth.Int64
	if s.expired(sess) {
		return nil, nil
	}
	return &sess, nil
}

// expired 判断会话到现在是否已经过期（绝对过期或空闲过期）。
func (s *SessionStore) expired(sess Session) bool {
	now := s.now()
	return now >= sess.ExpiresAt || now-sess.LastSeenAt >= s.idleSeconds()
}

// Rotate 给会话 sessionID 换一枚新令牌和新的 CSRF 令牌，并记下确认身份的时间 reauthAt（Unix 秒）：身份确认成功时用。
// 旧的那一行删掉（旧令牌当场作废，凭旧令牌已经在路上的请求在事务里也找不到它），新的一行沿用旧会话的创建时间和
// 绝对过期时间，最近活动记为现在，来访地址和浏览器标识取这一次请求的。确认之前被复制走的令牌因此不能跟着获得确认；
// 同一个账号别的会话不受影响。会话不存在、已过期、不属于 userID 时返回 nil, nil。必须在事务里调用。
func (s *SessionStore) Rotate(ctx context.Context, q db.Querier, sessionID, userID, reauthAt int64, ip, userAgent string) (*IssuedSession, error) {
	old, err := s.Get(ctx, q, sessionID)
	if err != nil || old == nil || old.UserID != userID {
		return nil, err
	}
	if _, err := q.ExecContext(ctx, `DELETE FROM sessions WHERE id = ?`, sessionID); err != nil {
		return nil, err
	}
	token, csrf := NewToken(), NewToken()
	res, err := q.ExecContext(ctx,
		`INSERT INTO sessions (token_hash, user_id, csrf_token, created_at, last_seen_at, expires_at, reauth_at, ip, user_agent)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		HashToken(token), userID, csrf, old.CreatedAt, s.now(), old.ExpiresAt, reauthAt, ip, firstRunes(userAgent, maxUserAgentRunes))
	if err != nil {
		return nil, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return nil, err
	}
	return &IssuedSession{ID: id, Token: token, CSRFToken: csrf, ExpiresAt: old.ExpiresAt}, nil
}

// Lookup 返回令牌对应的有效会话；没有或已过期时返回 nil, nil。过期的会话顺手删掉。
// 距上次记录超过一分钟时更新 last_seen_at。
func (s *SessionStore) Lookup(ctx context.Context, q db.Querier, token string) (*Session, error) {
	if token == "" {
		return nil, nil
	}
	var sess Session
	var ip, ua sql.NullString
	var reauth sql.NullInt64
	err := q.QueryRowContext(ctx,
		`SELECT id, user_id, csrf_token, created_at, last_seen_at, expires_at, reauth_at, ip, user_agent
		 FROM sessions WHERE token_hash = ?`, HashToken(token)).
		Scan(&sess.ID, &sess.UserID, &sess.CSRFToken, &sess.CreatedAt, &sess.LastSeenAt, &sess.ExpiresAt, &reauth, &ip, &ua)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	sess.IP, sess.UserAgent, sess.ReauthAt = ip.String, ua.String, reauth.Int64
	now := s.now()
	if s.expired(sess) {
		if _, err := q.ExecContext(ctx, `DELETE FROM sessions WHERE id = ?`, sess.ID); err != nil {
			return nil, err
		}
		return nil, nil
	}
	if now-sess.LastSeenAt >= sessionTouchInterval {
		if _, err := q.ExecContext(ctx, `UPDATE sessions SET last_seen_at = ? WHERE id = ?`, now, sess.ID); err != nil {
			return nil, err
		}
		sess.LastSeenAt = now
	}
	return &sess, nil
}

// List 返回账号还有效的会话，最近活动的在前。不含 CSRF 令牌；已经过期（绝对过期或空闲过期）、还没清理的不列。
func (s *SessionStore) List(ctx context.Context, q db.Querier, userID int64) ([]Session, error) {
	now := s.now()
	rows, err := q.QueryContext(ctx,
		`SELECT id, user_id, created_at, last_seen_at, expires_at, ip, user_agent
		 FROM sessions WHERE user_id = ? AND expires_at > ? AND last_seen_at > ?
		 ORDER BY last_seen_at DESC, id DESC`, userID, now, now-s.idleSeconds())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Session{}
	for rows.Next() {
		var sess Session
		var ip, ua sql.NullString
		if err := rows.Scan(&sess.ID, &sess.UserID, &sess.CreatedAt, &sess.LastSeenAt, &sess.ExpiresAt, &ip, &ua); err != nil {
			return nil, err
		}
		sess.IP, sess.UserAgent = ip.String, ua.String
		out = append(out, sess)
	}
	return out, rows.Err()
}

// Revoke 删除一个会话。
func (s *SessionStore) Revoke(ctx context.Context, q db.Querier, sessionID int64) error {
	_, err := q.ExecContext(ctx, `DELETE FROM sessions WHERE id = ?`, sessionID)
	return err
}

// EffectiveExpiry 是会话什么时候失效（Unix 秒）：最长有效期和空闲超时里先到的那个。
func (s *SessionStore) EffectiveExpiry(sess Session) int64 {
	return min(sess.ExpiresAt, sess.LastSeenAt+s.idleSeconds())
}

// CountActive 返回账号还有效的会话个数。
func (s *SessionStore) CountActive(ctx context.Context, q db.Querier, userID int64) (int, error) {
	now := s.now()
	var n int
	err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM sessions WHERE user_id = ? AND expires_at > ? AND last_seen_at > ?`,
		userID, now, now-s.idleSeconds()).Scan(&n)
	return n, err
}

// RevokeAll 删除账号的全部会话，返回删除的个数（含已过期、还没清理的）。
func (s *SessionStore) RevokeAll(ctx context.Context, q db.Querier, userID int64) (int64, error) {
	res, err := q.ExecContext(ctx, `DELETE FROM sessions WHERE user_id = ?`, userID)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// RevokeAllExcept 删除账号除 keepSessionID 以外的全部会话，返回删除的个数。
func (s *SessionStore) RevokeAllExcept(ctx context.Context, q db.Querier, userID, keepSessionID int64) (int64, error) {
	res, err := q.ExecContext(ctx, `DELETE FROM sessions WHERE user_id = ? AND id != ?`, userID, keepSessionID)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// Prune 删除所有已过期（绝对过期或空闲过期）的会话，返回删除的条数。
func (s *SessionStore) Prune(ctx context.Context, q db.Querier) (int64, error) {
	now := s.now()
	res, err := q.ExecContext(ctx, `DELETE FROM sessions WHERE expires_at <= ? OR last_seen_at <= ?`, now, now-s.idleSeconds())
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}
