package iam

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"arris/internal/apperr"
	"arris/internal/audit"
	"arris/internal/auth"
	"arris/internal/db"
	"arris/internal/perm"
)

// 个人访问令牌：命令行和 AI 工具以某个人的身份调平台接口用。
//
//   - 写法、存法见 auth.NewAccessToken：库里只有 SHA-256 和随机部分的前 8 位（显示用）；明文只在新建的回答里出现一次。
//   - 范围（scope）决定令牌能打哪些接口（接口白名单在 HTTP 层，是"范围 → 接口"的一张表）；能做成的还要本人此刻有权限：
//     每个请求重新加载本人的权限，令牌身份的 Perms 只留下它的范围借得到的那几个节点（TokenScope.Lends ∩ 本人此刻的）。
//     本人被撤了权限、停用了，令牌当场跟着失效；账号不是完整会话的状态（没改初始密码、该设置双因素身份认证而没设置）时
//     令牌不能用。
//   - 令牌不对应任何会话：过不了身份确认、做不了要会话的事（requireStepUp、requireLiveSession 回 403 token_not_allowed），
//     也不能管令牌（建、列、吊销都只接网页的会话）。
//   - 令牌只替本人准备自己的上传：借不到看全部提交、审批的权限（uploads.view.all、uploads.review），凭令牌只看得到、
//     打得开本人的提交，别人的一律 404（同普通成员）。
//   - 有效期必填（tokenLifetimes：7、30、90 天），每人同时最多 MaxActiveTokens 个能用的（没吊销、没过期）。
//   - 自动吊销本人全部令牌：本人改密码、本人停用双因素身份认证、管理员（或命令行）重置他的密码、重置他的双因素身份认证、
//     强制退出、停用他的账号。本人"退出其他地方的登录"不吊销（那是日常操作）。
//
// 审计：auth.token_created（本人新建；对象是令牌编号）、auth.token_revoked（本人吊销）、admin.token_revoked（管理员吊销别人的；
// 对象是用户名）、auth.tokens_revoked_all（改密码、重置、停用账号时的自动吊销；对象是用户名，详情 count、reason）。强制退出、
// 本人停用双因素身份认证吊销的个数写进那一条审计自己的详情（tokens），不另写。详情只有名字、前缀、范围、到期、个数，没有令牌
// 本身。凭令牌做的事，审计的操作人仍是本人，另记 token_id（见 recordBy、api.AuditHook）。

// 令牌的范围。取值是对外约定（接口、库里的 scopes），不能改。
const (
	ScopeUploadsRead  = "uploads.read"  // 提交列表、详情、建草稿的选项、表单配置、上传进度
	ScopeUploadsWrite = "uploads.write" // 含 uploads.read；建草稿、改资料、传文件、提交审批、撤回、以提交人身份撤销
	ScopeIncomeRead   = "income.read"   // 查询流水：按天、按组件的订单数与钻石数（b121，负责人 2026-12-10 定"可以做，前提是要有权限"）
)

// TokenScope 是令牌的一个范围。
type TokenScope struct {
	Key   string
	Label string
	// Implies 是它包含的别的范围（声明了它就等于也声明了这些）。
	Implies []string
	// Needs：本人此刻至少持有其中一个节点，这个范围才有效（新建令牌时也按它挡：够不着的范围不能选）。
	Needs []string
	// Lends 是这个范围借得到的本人权限节点：令牌身份的 Perms 是本人此刻的权限和各范围的 Lends 的交集。
	// 能打哪些接口另由 HTTP 层的白名单决定；这里给的是那些接口的处理函数要看的节点（自己的提交、能更新哪些组件）。
	Lends []string
}

// uploadLends：上传的接口要看的节点。不借 uploads.view.all、uploads.review：令牌是交给命令行和 AI 工具的长期凭据，用途是替
// 这个人准备他自己的上传，审批人的令牌泄露了也不能翻出全体成员没公开的资料（评审 r7 M3）。income.view.* 是"更新能选哪些
// 上架项"（流水里看得到的组件）要的；上传的范围打不到流水的接口（白名单里流水只登记在 income.read 下）。
var uploadLends = []string{"uploads.submit", "uploads.view.own", "income.view.own", "income.view.all"}

// incomeLends：查询流水（income.read）只借看流水的两个节点：有 income.view.all 的看全部组件，只有 income.view.own 的只看与自己
// 有关的（同网页）。白名单里只登记按天、按组件的两个只读接口（不含导出、结算期、到账、打款、结余、预估、拉取）：只有组件、平台、
// 订单数、钻石数，没有分成比例和金额。不包含别的范围，也不被别的范围包含。
var incomeLends = []string{"income.view.own", "income.view.all"}

// tokenScopes 是全部范围，顺序即展示顺序。只在这里增删（加一行，再在 HTTP 层的白名单里登记接口）。
// Needs 只列借得到的节点：此刻有效的范围就是令牌真能用的。
var tokenScopes = [...]TokenScope{
	{Key: ScopeUploadsRead, Label: "查看提交", Needs: []string{"uploads.submit", "uploads.view.own"}, Lends: uploadLends},
	{Key: ScopeUploadsWrite, Label: "准备和提交上传", Implies: []string{ScopeUploadsRead}, Needs: []string{"uploads.submit"},
		Lends: uploadLends},
	{Key: ScopeIncomeRead, Label: "查询流水", Needs: incomeLends, Lends: incomeLends},
}

func tokenScope(key string) (TokenScope, bool) {
	for _, sc := range tokenScopes {
		if sc.Key == key {
			return sc, true
		}
	}
	return TokenScope{}, false
}

// KnownTokenScope 判断 key 是不是一个范围。HTTP 层登记接口时用它防止写错。
func KnownTokenScope(key string) bool {
	_, ok := tokenScope(key)
	return ok
}

// ScopeCovered 判断声明了 declared 的令牌含不含范围 scope：声明了它本身，或者声明了包含它的范围。
func ScopeCovered(declared []string, scope string) bool {
	for _, d := range declared {
		if d == scope {
			return true
		}
		if sc, ok := tokenScope(d); ok && slices.Contains(sc.Implies, scope) {
			return true
		}
	}
	return false
}

// reachable 判断本人权限 perms 够不够得着范围 scope（Needs 里至少有一个）。
func reachable(scope string, perms perm.Set) bool {
	sc, ok := tokenScope(scope)
	return ok && perms.HasAny(sc.Needs...)
}

// effectiveScopes 是 declared 展开（含被包含的）之后，本人权限 perms 此刻够得着的范围，按展示顺序；总是非 nil。
func effectiveScopes(declared []string, perms perm.Set) []string {
	out := []string{}
	for _, sc := range tokenScopes {
		if ScopeCovered(declared, sc.Key) && perms.HasAny(sc.Needs...) {
			out = append(out, sc.Key)
		}
	}
	return out
}

// lentPerms 是声明了 declared 的令牌借得到的本人权限：perms ∩ 各范围（含被包含的）的 Lends。
func lentPerms(declared []string, perms perm.Set) perm.Set {
	var nodes []string
	for _, sc := range tokenScopes {
		if ScopeCovered(declared, sc.Key) {
			nodes = append(nodes, sc.Lends...)
		}
	}
	return perms.Intersect(perm.Of(nodes...))
}

// TokenEffective 判断凭令牌来的 p 此刻能不能用范围 scope：令牌含这个范围，本人此刻的权限也够得着。会话身份一律为假。
func (p *Principal) TokenEffective(scope string) bool {
	return p.TokenID != 0 && ScopeCovered(p.TokenScopes, scope) && reachable(scope, p.Perms)
}

// 有效期与个数。
const (
	// DefaultTokenDays 是新建时不选有效期的默认值。
	DefaultTokenDays = 30
	// MaxActiveTokens 是每人同时最多几个能用的令牌（没吊销、没过期）。
	MaxActiveTokens = 5
	// maxTokenName 是名字的最多字数（去掉首尾空白后）。
	maxTokenName = 60
	// maxTokenScopesInput 是新建时 scopes 最多带几项（去重之前）。
	maxTokenScopesInput = 8
	// tokenTouchInterval：last_used_at 每分钟最多写一次（同会话的 last_seen_at）。
	tokenTouchInterval = 60
	// tokenListLimit 是令牌列表最多列几个（能用的在前）。
	tokenListLimit = 100
)

// tokenLifetimes 是能选的有效期（天）。不发永久令牌。
var tokenLifetimes = [...]int{7, 30, 90}

// 吊销的原因（access_tokens.revoke_reason）。取值是对外约定，不能改。
const (
	RevokeSelf            = "self"             // 本人吊销
	RevokeAdmin           = "admin"            // 管理员吊销
	RevokePasswordChanged = "password_changed" // 本人改密码
	RevokePasswordReset   = "password_reset"   // 管理员或命令行重置了密码
	RevokeTOTPReset       = "totp_reset"       // 管理员或命令行重置了双因素身份认证
	RevokeTOTPDisabled    = "totp_disabled"    // 本人停用了双因素身份认证（建令牌要先启用它）
	RevokeForcedLogout    = "forced_logout"    // 管理员强制退出（让这个账号在所有地方退出登录）
	RevokeUserDisabled    = "user_disabled"    // 账号停用
)

// 审计动作。
const (
	ActionTokenCreated      = "auth.token_created"
	ActionTokenRevoked      = "auth.token_revoked"
	ActionAdminTokenRevoked = "admin.token_revoked"
	ActionTokensRevokedAll  = "auth.tokens_revoked_all"
)

// 令牌的状态（TokenView.Status）。
const (
	TokenActive  = "active"
	TokenExpired = "expired"
	TokenRevoked = "revoked"
)

// TokenView 是令牌列表里的一个（没有明文）。
type TokenView struct {
	ID              int64    `json:"id"`
	Name            string   `json:"name"`
	Prefix          string   `json:"prefix" doc:"arris_pat_ 加随机部分的前 8 位，只用来认出是哪一个"`
	Scopes          []string `json:"scopes" doc:"声明的范围（规整过：去掉了被别的范围包含的）"`
	EffectiveScopes []string `json:"effective_scopes" doc:"此刻实际有效的范围（含被包含的，按本人此刻的权限）；吊销了、过期了的是空数组"`
	CreatedAt       int64    `json:"created_at"`
	ExpiresAt       int64    `json:"expires_at"`
	LastUsedAt      *int64   `json:"last_used_at" doc:"最近一次用它的时刻（每分钟最多记一次）；没用过为 null"`
	LastUsedIP      *string  `json:"last_used_ip" doc:"那一次的来访地址"`
	RevokedAt       *int64   `json:"revoked_at"`
	RevokeReason    *string  `json:"revoke_reason" enum:"self,admin,password_changed,password_reset,totp_reset,totp_disabled,forced_logout,user_disabled" doc:"self 本人吊销、admin 管理员吊销、password_changed 本人改了密码、password_reset 密码被重置、totp_reset 双因素身份认证被重置、totp_disabled 本人停用了双因素身份认证、forced_logout 被强制退出、user_disabled 账号停用；没吊销为 null"`
	Status          string   `json:"status" enum:"active,expired,revoked"`
}

// tokenRow 是令牌表里的一行。
type tokenRow struct {
	ID           int64
	UserID       int64
	Name         string
	Shown        string
	Scopes       []string
	CreatedAt    int64
	ExpiresAt    int64
	LastUsedAt   *int64
	LastUsedIP   *string
	RevokedAt    *int64
	RevokeReason *string
}

const tokenColumns = `id, user_id, name, prefix, scopes, created_at, expires_at, last_used_at, last_used_ip, revoked_at, revoke_reason`

// scanToken 读一行；没有时返回 nil, nil。
func scanToken(row scanner) (*tokenRow, error) {
	var t tokenRow
	var scopes string
	var lastUsed, revoked sql.NullInt64
	var lastIP, reason sql.NullString
	err := row.Scan(&t.ID, &t.UserID, &t.Name, &t.Shown, &scopes, &t.CreatedAt, &t.ExpiresAt, &lastUsed, &lastIP, &revoked, &reason)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal([]byte(scopes), &t.Scopes); err != nil {
		return nil, fmt.Errorf("令牌 %d 的范围读不出来：%w", t.ID, err)
	}
	t.LastUsedAt, t.LastUsedIP, t.RevokedAt, t.RevokeReason = ptrInt(lastUsed), ptrString(lastIP), ptrInt(revoked), ptrString(reason)
	return &t, nil
}

func (t *tokenRow) status(now int64) string {
	switch {
	case t.RevokedAt != nil:
		return TokenRevoked
	case t.ExpiresAt <= now:
		return TokenExpired
	}
	return TokenActive
}

// view 是给人看的样子；perms 是令牌主人此刻的权限（算 effective_scopes）。
func (t *tokenRow) view(now int64, perms perm.Set) TokenView {
	v := TokenView{ID: t.ID, Name: t.Name, Prefix: auth.AccessTokenPrefix + t.Shown, Scopes: t.Scopes, EffectiveScopes: []string{},
		CreatedAt: t.CreatedAt, ExpiresAt: t.ExpiresAt, LastUsedAt: t.LastUsedAt, LastUsedIP: t.LastUsedIP, RevokedAt: t.RevokedAt,
		RevokeReason: t.RevokeReason, Status: t.status(now)}
	if v.Scopes == nil {
		v.Scopes = []string{}
	}
	if v.Status == TokenActive {
		v.EffectiveScopes = effectiveScopes(t.Scopes, perms)
	}
	return v
}

// loadOwnToken 读账号 userID 的令牌 tokenID；不是他的、不存在时 nil, nil。
func loadOwnToken(ctx context.Context, q db.Querier, userID, tokenID int64) (*tokenRow, error) {
	return scanToken(q.QueryRowContext(ctx, `SELECT `+tokenColumns+` FROM access_tokens WHERE id = ? AND user_id = ?`, tokenID, userID))
}

// ───────────────────────── 认令牌 ─────────────────────────

// AuthenticateToken 用个人访问令牌（Authorization: Bearer arris_pat_…）加载调用者，同 Authenticate 之于会话：每次重新加载
// 本人的权限。写法不对、不存在、吊销了、过期了、账号不存在或停用、还没改初始密码、该设置双因素身份认证而没设置：一律
// 401 token_invalid（*TokenRejected，原因只给服务端日志）。认出来的令牌 last_used_at、last_used_ip 每分钟最多写一次。
// 返回的调用者见 Principal.TokenID。
func (s *Service) AuthenticateToken(ctx context.Context, secret string, client Client) (*Principal, error) {
	reject := func(reason string) (*Principal, error) { return nil, &TokenRejected{Reason: reason} }
	if !auth.WellFormedAccessToken(secret) {
		return reject("malformed")
	}
	t, err := scanToken(s.DB.QueryRowContext(ctx, `SELECT `+tokenColumns+` FROM access_tokens WHERE token_hash = ?`,
		auth.HashToken(secret)))
	if err != nil {
		return nil, err
	}
	if t == nil {
		return reject("unknown")
	}
	now := s.Now().Unix()
	switch t.status(now) {
	case TokenRevoked:
		return reject("revoked")
	case TokenExpired:
		return reject("expired")
	}
	u, err := loadUser(ctx, s.DB, t.UserID)
	if err != nil {
		return nil, err
	}
	if u == nil {
		return reject("user_missing")
	}
	if !u.IsActive {
		return reject("user_inactive")
	}
	perms, err := loadPerms(ctx, s.DB, u.ID)
	if err != nil {
		return nil, err
	}
	p := &Principal{UserID: u.ID, Username: u.Username, DisplayName: u.DisplayName, MemberID: u.MemberID, Perms: perms,
		MustChangePassword: u.MustChangePassword, TOTPEnabled: u.totpEnabled(), Client: client}
	// 按本人完整的权限判断要不要先设置双因素身份认证（借来的节点更少，会漏判）。
	switch {
	case p.MustChangePassword:
		return reject("password_change_required")
	case p.NeedsTOTPSetup():
		return reject("totp_setup_required")
	}
	if t.LastUsedAt == nil || now-*t.LastUsedAt >= tokenTouchInterval {
		if _, err := s.DB.ExecContext(ctx,
			`UPDATE access_tokens SET last_used_at = ?, last_used_ip = ? WHERE id = ? AND (last_used_at IS NULL OR last_used_at <= ?)`,
			now, client.IP, t.ID, now-tokenTouchInterval); err != nil {
			return nil, err
		}
	}
	p.Perms = lentPerms(t.Scopes, perms)
	p.TokenID, p.TokenScopes, p.TokenName, p.TokenShown = t.ID, t.Scopes, t.Name, t.Shown
	return p, nil
}

// TokenInfo 是凭令牌来的人看自己这个令牌（命令行的 whoami）。没有明文。
type TokenInfo struct {
	Token       TokenView
	UserID      int64
	Username    string
	DisplayName string
}

// TokenInfo 返回发起请求的这个令牌和它的主人。只接令牌（会话 403 token_required）。
func (s *Service) TokenInfo(ctx context.Context, p *Principal) (*TokenInfo, error) {
	if p == nil || p.TokenID == 0 {
		return nil, ErrTokenRequired()
	}
	t, err := loadOwnToken(ctx, s.DB, p.UserID, p.TokenID)
	if err != nil {
		return nil, err
	}
	if t == nil {
		return nil, &TokenRejected{Reason: "unknown"}
	}
	return &TokenInfo{Token: t.view(s.Now().Unix(), p.Perms), UserID: p.UserID, Username: p.Username, DisplayName: p.DisplayName}, nil
}

// ───────────────────────── 本人管理 ─────────────────────────

// sessionOnly：令牌的管理只接网页的会话（令牌不能建令牌、不能吊销别的令牌、不能延期）。
func sessionOnly(p *Principal) error {
	if p.TokenID != 0 {
		return ErrTokenNotAllowed()
	}
	return p.RequireFullSession()
}

// listTokens 列出账号 userID 的令牌：能用的在前，其余按新到旧，最多 tokenListLimit 个；perms 是他此刻的权限。
func (s *Service) listTokens(ctx context.Context, q db.Querier, userID int64, perms perm.Set) ([]TokenView, error) {
	now := s.Now().Unix()
	rows, err := q.QueryContext(ctx, `SELECT `+tokenColumns+` FROM access_tokens WHERE user_id = ?
		ORDER BY (revoked_at IS NULL AND expires_at > ?) DESC, id DESC LIMIT ?`, userID, now, tokenListLimit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []TokenView{}
	for rows.Next() {
		t, err := scanToken(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t.view(now, perms))
	}
	return out, rows.Err()
}

// ListTokens 列出自己的令牌（能用的在前，其余按新到旧，最多 100 个）。要完整会话；凭令牌来的 403 token_not_allowed。
func (s *Service) ListTokens(ctx context.Context, p *Principal) ([]TokenView, error) {
	if err := sessionOnly(p); err != nil {
		return nil, err
	}
	return s.listTokens(ctx, s.DB, p.UserID, p.Perms)
}

// CreateTokenInput 是新建令牌的请求。ExpiresInDays 为 0 时取 DefaultTokenDays。
type CreateTokenInput struct {
	Name          string
	Scopes        []string
	ExpiresInDays int
}

// CreatedToken 是新建的令牌：Secret 是明文，只在这里出现这一次。
type CreatedToken struct {
	Token  TokenView
	Secret string
}

// CreateToken 给自己新建一个令牌。先回答不用身份确认就能判定的：名字 400 bad_token_name、范围 400 bad_scopes、有效期
// 400 bad_expiry、本人此刻够不着的范围 403 forbidden（没有 uploads.submit 建不了 uploads.write）、能用的已有 5 个
// 409 token_limit、没启用双因素身份认证（身份确认要动态验证码）400 totp_not_enabled；都没有才要身份确认（403
// reauth_required，什么都没写），确认过的写进库、写审计 auth.token_created。凭令牌来的 403 token_not_allowed；要完整会话。
func (s *Service) CreateToken(ctx context.Context, p *Principal, in CreateTokenInput) (*CreatedToken, error) {
	if err := sessionOnly(p); err != nil {
		return nil, err
	}
	name, err := cleanTokenName(in.Name)
	if err != nil {
		return nil, err
	}
	scopes, err := normalizeScopes(in.Scopes)
	if err != nil {
		return nil, err
	}
	days := in.ExpiresInDays
	if days == 0 {
		days = DefaultTokenDays
	}
	if !slices.Contains(tokenLifetimes[:], days) {
		return nil, errBadExpiry()
	}
	secret, shown := auth.NewAccessToken()
	var out *CreatedToken
	err = db.Tx(ctx, s.DB, func(tx *sql.Tx) error {
		// 请求开始时加载的权限可能已经过时：按库里现在的判断够不够得着。
		if err := s.requireLiveSession(ctx, tx, p); err != nil {
			return err
		}
		perms, err := loadPerms(ctx, tx, p.UserID)
		if err != nil {
			return err
		}
		for _, sc := range scopes {
			if !reachable(sc, perms) {
				return errScopeUnreachable(sc)
			}
		}
		now := s.Now().Unix()
		var active int
		if err := tx.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM access_tokens WHERE user_id = ? AND revoked_at IS NULL AND expires_at > ?`, p.UserID, now).
			Scan(&active); err != nil {
			return err
		}
		if active >= MaxActiveTokens {
			return errTokenLimit()
		}
		// 身份确认要动态验证码（StepUp 不接受只有密码的确认）：没启用双因素身份认证的账号先说清楚，不让前端弹一个确认不了的窗口。
		on, err := totpEnabledNow(ctx, tx, p.UserID)
		if err != nil {
			return err
		}
		if !on {
			return apperr.BadRequest("totp_not_enabled", "建访问令牌要先启用双因素身份认证")
		}
		if err := s.requireStepUp(ctx, tx, p); err != nil {
			return err
		}
		scopesJSON, err := json.Marshal(scopes)
		if err != nil {
			return err
		}
		expires := now + int64(days)*86400
		res, err := tx.ExecContext(ctx, `INSERT INTO access_tokens (user_id, name, token_hash, prefix, scopes, created_at, expires_at)
			VALUES (?, ?, ?, ?, ?, ?, ?)`, p.UserID, name, auth.HashToken(secret), shown, string(scopesJSON), now, expires)
		if err != nil {
			return err
		}
		id, err := res.LastInsertId()
		if err != nil {
			return err
		}
		var detail fields
		detail.add("name", name)
		detail.add("prefix", auth.AccessTokenPrefix+shown)
		detail.add("scopes", scopes)
		detail.add("expires_at", expires)
		if err := s.recordBy(ctx, tx, p, ActionTokenCreated, strconv.FormatInt(id, 10), detail); err != nil {
			return err
		}
		t, err := loadOwnToken(ctx, tx, p.UserID, id)
		if err != nil {
			return err
		}
		out = &CreatedToken{Token: t.view(now, perms), Secret: secret}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// RevokeToken 吊销自己的令牌 tokenID：不是自己的、不存在的一律 404「令牌不存在」。已经吊销的原样回答（不再写审计）；过期了的
// 也可以吊销。审计 auth.token_revoked（对象是令牌编号）。凭令牌来的 403 token_not_allowed；要完整会话。
func (s *Service) RevokeToken(ctx context.Context, p *Principal, tokenID int64) (*TokenView, error) {
	if err := sessionOnly(p); err != nil {
		return nil, err
	}
	var out TokenView
	err := db.Tx(ctx, s.DB, func(tx *sql.Tx) error {
		t, err := loadOwnToken(ctx, tx, p.UserID, tokenID)
		if err != nil {
			return err
		}
		if t == nil {
			return apperr.NotFound("令牌")
		}
		if t, err = s.revokeOne(ctx, tx, t, p.UserID, RevokeSelf, func() error {
			return s.recordBy(ctx, tx, p, ActionTokenRevoked, strconv.FormatInt(t.ID, 10), tokenDetail(t, false))
		}); err != nil {
			return err
		}
		out = t.view(s.Now().Unix(), p.Perms)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &out, nil
}

// revokeOne 吊销一个令牌（已经吊销的什么都不做），吊销了才调用 record 写审计；返回读回来的这一行。
func (s *Service) revokeOne(ctx context.Context, tx *sql.Tx, t *tokenRow, by int64, reason string, record func() error) (*tokenRow, error) {
	if t.RevokedAt != nil {
		return t, nil
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE access_tokens SET revoked_at = ?, revoked_by = ?, revoke_reason = ? WHERE id = ? AND revoked_at IS NULL`,
		s.Now().Unix(), by, reason, t.ID); err != nil {
		return nil, err
	}
	if err := record(); err != nil {
		return nil, err
	}
	return loadOwnToken(ctx, tx, t.UserID, t.ID)
}

// tokenDetail 是审计详情里的令牌：名字和前缀（管理员吊销时另带编号：对象是用户名）。
func tokenDetail(t *tokenRow, withID bool) fields {
	var d fields
	if withID {
		d.add("token_id", t.ID)
	}
	d.add("name", t.Name)
	d.add("prefix", auth.AccessTokenPrefix+t.Shown)
	return d
}

// ───────────────────────── 管理员 ─────────────────────────

// ListUserTokens 列出账号 userID 的令牌（同 ListTokens 的排法）。要 admin.users；账号不存在 404。
func (s *Service) ListUserTokens(ctx context.Context, actor *Principal, userID int64) ([]TokenView, error) {
	if err := actor.Require("admin.users"); err != nil {
		return nil, err
	}
	var out []TokenView
	err := db.ReadTx(ctx, s.DB, func(tx *sql.Tx) error {
		u, err := loadUser(ctx, tx, userID)
		if err != nil {
			return err
		}
		if u == nil {
			return apperr.NotFound("账号")
		}
		perms, err := loadPerms(ctx, tx, userID)
		if err != nil {
			return err
		}
		out, err = s.listTokens(ctx, tx, userID, perms)
		return err
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// RevokeUserToken 吊销账号 userID 的令牌 tokenID。要 admin.users、能管理这个账号（权限不比自己多），要身份确认（先回答
// 账号、令牌不存在 404 和不能管理 403，再要确认）。已经吊销的原样回答。审计 admin.token_revoked（对象是用户名，详情
// token_id、name、prefix）。
func (s *Service) RevokeUserToken(ctx context.Context, actor *Principal, userID, tokenID int64) (*TokenView, error) {
	if err := actor.Require("admin.users"); err != nil {
		return nil, err
	}
	var out TokenView
	err := db.Tx(ctx, s.DB, func(tx *sql.Tx) error {
		target, fresh, err := s.manageableUser(ctx, tx, actor, userID, true, "")
		if err != nil {
			return err
		}
		t, err := loadOwnToken(ctx, tx, userID, tokenID)
		if err != nil {
			return err
		}
		if t == nil {
			return apperr.NotFound("令牌")
		}
		if err := s.requireStepUp(ctx, tx, fresh); err != nil {
			return err
		}
		if t, err = s.revokeOne(ctx, tx, t, fresh.UserID, RevokeAdmin, func() error {
			return s.recordBy(ctx, tx, actor, ActionAdminTokenRevoked, target.Username, tokenDetail(t, true))
		}); err != nil {
			return err
		}
		perms, err := loadPerms(ctx, tx, userID)
		if err != nil {
			return err
		}
		out = t.view(s.Now().Unix(), perms)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &out, nil
}

// ───────────────────────── 自动吊销 ─────────────────────────

// revokeTokens 在调用方的事务 tx 里吊销账号 userID 还能用的全部令牌（没吊销、没过期的），revoke_reason 记 reason，吊销人是
// 触发它的 actor（nil 是服务器上的命令行），返回吊销了几个。不写审计：调用方把个数写进自己那一条（强制退出、停用双因素
// 身份认证），或者用 revokeAllTokens 另写一条。
func (s *Service) revokeTokens(ctx context.Context, tx *sql.Tx, actor *Principal, userID int64, reason string) (int64, error) {
	now := s.Now().Unix()
	var by sql.NullInt64
	if actor != nil {
		by = sql.NullInt64{Int64: actor.UserID, Valid: true}
	}
	res, err := tx.ExecContext(ctx, `UPDATE access_tokens SET revoked_at = ?, revoked_by = ?, revoke_reason = ?
		WHERE user_id = ? AND revoked_at IS NULL AND expires_at > ?`, now, by, reason, userID, now)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// revokeAllTokens 同 revokeTokens，吊销了的另写一行审计 auth.tokens_revoked_all（对象是用户名，详情 count、reason），操作人是
// actor（本人或管理员；nil 是命令行）。改密码、重置密码、重置双因素身份认证、停用账号时调用：凭据换了、人不在了，事先交出去
// 的令牌不该还能用。
func (s *Service) revokeAllTokens(ctx context.Context, tx *sql.Tx, actor *Principal, userID int64, username, reason string) error {
	n, err := s.revokeTokens(ctx, tx, actor, userID, reason)
	if err != nil || n == 0 {
		return err
	}
	var detail fields
	detail.add("count", n)
	detail.add("reason", reason)
	if actor == nil {
		return s.record(ctx, tx, audit.Entry{Username: audit.CLIUsername, Action: ActionTokensRevokedAll, Target: username,
			Detail: detail, IP: audit.CLIIP})
	}
	return s.recordBy(ctx, tx, actor, ActionTokensRevokedAll, username, detail)
}

// ───────────────────────── 输入 ─────────────────────────

// cleanTokenName 去掉首尾空白，要求 1–60 个字、没有控制字符（400 bad_token_name）。
func cleanTokenName(raw string) (string, error) {
	name := strings.TrimSpace(raw)
	if n := runeLen(name); n < 1 || n > maxTokenName {
		return "", errBadTokenName()
	}
	for _, r := range name {
		if unicode.IsControl(r) || r == utf8.RuneError {
			return "", errBadTokenName()
		}
	}
	return name, nil
}

// normalizeScopes 校验范围（400 bad_scopes：没选、太多、不认识），去重、去掉被别的范围包含的，按展示顺序返回。
func normalizeScopes(raw []string) ([]string, error) {
	if len(raw) == 0 || len(raw) > maxTokenScopesInput {
		return nil, errBadScopes()
	}
	for _, r := range raw {
		if !KnownTokenScope(r) {
			return nil, errBadScopes()
		}
	}
	out := []string{}
	for _, sc := range tokenScopes {
		if !slices.Contains(raw, sc.Key) {
			continue
		}
		implied := false
		for _, other := range raw {
			if o, _ := tokenScope(other); other != sc.Key && slices.Contains(o.Implies, sc.Key) {
				implied = true
			}
		}
		if !implied {
			out = append(out, sc.Key)
		}
	}
	return out, nil
}

func errBadTokenName() error {
	return apperr.BadRequest("bad_token_name", fmt.Sprintf("名字应为 1–%d 个字，不能有控制字符", maxTokenName))
}

func errBadScopes() error {
	keys := make([]string, 0, len(tokenScopes))
	for _, sc := range tokenScopes {
		keys = append(keys, sc.Key)
	}
	return apperr.BadRequest("bad_scopes", "范围至少选一个，只能是 "+strings.Join(keys, "、"))
}

func errBadExpiry() error {
	days := make([]string, 0, len(tokenLifetimes))
	for _, d := range tokenLifetimes {
		days = append(days, strconv.Itoa(d))
	}
	return apperr.BadRequest("bad_expiry", "有效期只能是 "+strings.Join(days, "、")+" 天")
}

// errScopeUnreachable：本人此刻没有这个范围要的权限（403 forbidden）。
func errScopeUnreachable(scope string) error {
	sc, _ := tokenScope(scope)
	if len(sc.Needs) == 1 {
		return errForbidden(fmt.Sprintf("没有 %s，不能建范围是 %s 的令牌", sc.Needs[0], scope))
	}
	return errForbidden(fmt.Sprintf("%s 都没有，不能建范围是 %s 的令牌", strings.Join(sc.Needs, "、"), scope))
}

func errTokenLimit() error {
	return apperr.New(http.StatusConflict, "token_limit",
		fmt.Sprintf("能用的令牌已有 %d 个（每人最多 %d 个），先吊销用不着的", MaxActiveTokens, MaxActiveTokens))
}
