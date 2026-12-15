package iam

import (
	"context"
	"database/sql"
	"errors"

	"arris/internal/apperr"
	"arris/internal/auth"
	"arris/internal/db"
	"arris/internal/perm"
)

// Principal 是一次请求的调用者：已登录的账号、它的生效权限和所用的会话。
//
// HTTP 层每个请求按顺序做：
//
//	p, err := svc.Authenticate(ctx, cookie, iam.Client{IP: ip, UserAgent: ua}) // 401 not_authenticated
//	err = p.CheckCSRF(r.Header.Get("X-CSRF-Token"))                            // 只对写请求；403 csrf_failed
//	err = p.RequireFullSession()                                               // 403 password_change_required / totp_setup_required
//	err = p.Require("payments.manage")                                         // 已含上一步；403 forbidden
//
// 登录、登出、/me、改密码、两步验证的绑定（setup、enable）允许"受限会话"（还没改初始密码或还没绑定两步验证），
// 不做 RequireFullSession；其余接口都要求完整会话。本包的方法在需要时也会自己再检查一遍。
type Principal struct {
	UserID             int64
	Username           string // 库里的写法（登录时输入的大小写可能不同）
	DisplayName        string
	MemberID           *int64 // 绑定的成员；nil = 没绑定（.own 节点看不到任何数据）
	Perms              perm.Set
	SessionID          int64
	CSRFToken          string
	MustChangePassword bool
	TOTPEnabled        bool
	// ReauthAt 是这个会话最近一次确认身份的时间（Unix 秒；0 = 没确认过），SessionExpiresAt 是会话的绝对过期时间，
	// 都是请求开始时读出来的。高危操作在事务里还会按库里的值再判断一次（见 requireStepUp）。
	ReauthAt         int64
	SessionExpiresAt int64
	Client           Client // 发起这次请求的一端，审计和防爆破用
	// TokenID 不为 0：这次请求是凭个人访问令牌来的（AuthenticateToken，见 tokens.go）。这时没有会话：SessionID、ReauthAt、
	// SessionExpiresAt 为 0，CSRFToken 为空；Perms 只剩令牌的范围借得到的那几个节点（本人此刻有的）；TokenScopes 是令牌
	// 声明的范围（规整过）。令牌过不了身份确认，也做不了要会话的事（requireStepUp、requireLiveSession 回 403
	// token_not_allowed）。
	TokenID     int64
	TokenScopes []string
	// TokenName、TokenShown 是这个令牌的名字和随机部分的前 8 位：审计写入时一起存下（令牌行随账号删掉之后照样认得出）。
	TokenName  string
	TokenShown string
}

// TOTPRequired 判断账号是否必须开启两步验证（持有任何特权节点）。
func (p *Principal) TOTPRequired() bool { return perm.Requires2FA(p.Perms) }

// NeedsTOTPSetup 判断账号是否必须先绑定两步验证才能做别的事。
func (p *Principal) NeedsTOTPSetup() bool { return p.TOTPRequired() && !p.TOTPEnabled }

// Has 判断是否持有节点。
func (p *Principal) Has(node string) bool { return p.Perms.Has(node) }

// Scope 返回在某个节点族（如 "payments.view"）上的数据范围：perm.ScopeAll、perm.ScopeOwn 或 perm.ScopeNone。
func (p *Principal) Scope(base string) string { return p.Perms.Scope(base) }

// CheckCSRF 校验写请求带来的 X-CSRF-Token（常数时间比较）。不符时返回 403 csrf_failed。
func (p *Principal) CheckCSRF(sent string) error {
	if !auth.CSRFEqual(sent, p.CSRFToken) {
		return errCSRF()
	}
	return nil
}

// RequireFullSession 要求会话已经完成初始设置：改过初始密码（否则 403 password_change_required），
// 需要两步验证的账号已经绑定（否则 403 totp_setup_required）。
func (p *Principal) RequireFullSession() error {
	if p.MustChangePassword {
		return errPasswordChangeRequired()
	}
	if p.NeedsTOTPSetup() {
		return errTOTPSetupRequired()
	}
	return nil
}

// Require 要求完整会话，并持有全部 nodes（不传节点时只检查完整会话）。缺节点时返回 403 forbidden。
func (p *Principal) Require(nodes ...string) error {
	if err := p.RequireFullSession(); err != nil {
		return err
	}
	if !p.Perms.HasAll(nodes...) {
		return apperr.Forbidden()
	}
	return nil
}

// RequireAny 要求完整会话，并持有 nodes 中至少一个。
func (p *Principal) RequireAny(nodes ...string) error {
	if err := p.RequireFullSession(); err != nil {
		return err
	}
	if !p.Perms.HasAny(nodes...) {
		return apperr.Forbidden()
	}
	return nil
}

// RequireScope 要求完整会话，并在 bases 中至少一个节点族上有 .own 或 .all。
func (p *Principal) RequireScope(bases ...string) error {
	if err := p.RequireFullSession(); err != nil {
		return err
	}
	for _, b := range bases {
		if p.Perms.Scope(b) != perm.ScopeNone {
			return nil
		}
	}
	return apperr.Forbidden()
}

// Authenticate 用 Cookie 里的会话令牌加载调用者。
//
//   - 没带令牌：401 not_authenticated「请先登录」
//   - 令牌无效或会话已过期：401 not_authenticated「登录已过期，请重新登录」
//   - 账号不存在或已停用：删掉这个会话，401 not_authenticated「请先登录」
//
// 会话的 last_seen_at 每分钟最多刷新一次（见 auth.SessionStore.Lookup）。
func (s *Service) Authenticate(ctx context.Context, token string, client Client) (*Principal, error) {
	if token == "" {
		return nil, errNotAuthenticated()
	}
	sess, err := s.Sessions.Lookup(ctx, s.DB, token)
	if err != nil {
		return nil, err
	}
	if sess == nil {
		return nil, errSessionExpired()
	}
	u, err := loadUser(ctx, s.DB, sess.UserID)
	if err != nil {
		return nil, err
	}
	if u == nil || !u.IsActive {
		if err := s.Sessions.Revoke(ctx, s.DB, sess.ID); err != nil {
			return nil, err
		}
		return nil, errNotAuthenticated()
	}
	perms, err := loadPerms(ctx, s.DB, u.ID)
	if err != nil {
		return nil, err
	}
	return &Principal{
		UserID:             u.ID,
		Username:           u.Username,
		DisplayName:        u.DisplayName,
		MemberID:           u.MemberID,
		Perms:              perms,
		SessionID:          sess.ID,
		CSRFToken:          sess.CSRFToken,
		MustChangePassword: u.MustChangePassword,
		TOTPEnabled:        u.totpEnabled(),
		ReauthAt:           sess.ReauthAt,
		SessionExpiresAt:   sess.ExpiresAt,
		Client:             client,
	}, nil
}

// SessionValid 判断令牌是否对应一个启用账号的有效会话。给"没登录只给登录页"的前端文件服务用，
// 不加载权限，也不区分受限会话。
func (s *Service) SessionValid(ctx context.Context, token string) (bool, error) {
	sess, err := s.Sessions.Lookup(ctx, s.DB, token)
	if err != nil || sess == nil {
		return false, err
	}
	var active bool
	err = s.DB.QueryRowContext(ctx, `SELECT is_active FROM users WHERE id = ?`, sess.UserID).Scan(&active)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return active, err
}

// requireLiveSession 在事务里确认发起请求的会话还在、没有过期（绝对过期、空闲过期）、账号仍然启用；不然 401。
// 校验密码要一两百毫秒，这期间管理员可能已经重置了密码或停用了账号（两者都会删掉全部会话），会话也可能刚好到期，
// 这时不能再替这个会话改密码、改双因素身份认证、做管理操作或发新会话。
func (s *Service) requireLiveSession(ctx context.Context, q db.Querier, p *Principal) error {
	if p.TokenID != 0 {
		// 访问令牌没有会话：要会话的事（改密码、双因素身份认证、身份确认、管理操作）一律不行，不靠"找不到会话"碰巧挡住。
		return ErrTokenNotAllowed()
	}
	sess, err := s.Sessions.Get(ctx, q, p.SessionID)
	if err != nil {
		return err
	}
	if sess == nil || sess.UserID != p.UserID {
		return errSessionExpired()
	}
	ok, err := exists(ctx, q, `SELECT 1 FROM users WHERE id = ? AND is_active = 1`, p.UserID)
	if err != nil {
		return err
	}
	if !ok {
		return errSessionExpired()
	}
	return nil
}

// liveActor 是管理操作在事务里重读的操作人：先 requireLiveSession，再按库里现在的值换上权限、绑定的成员、
// 是否要先改密码和设置双因素身份认证，要求仍然持有 node（不然 403）。返回副本，事务里的防提权检查都用它：
// 请求开始时加载的 Principal 可能已经过时（校验密码、算哈希、排队的这段时间里，别的管理员可能撤掉了它的权限）。
func (s *Service) liveActor(ctx context.Context, q db.Querier, p *Principal, node string) (*Principal, error) {
	if err := s.requireLiveSession(ctx, q, p); err != nil {
		return nil, err
	}
	u, err := loadUser(ctx, q, p.UserID)
	if err != nil {
		return nil, err
	}
	if u == nil {
		return nil, errSessionExpired()
	}
	perms, err := loadPerms(ctx, q, p.UserID)
	if err != nil {
		return nil, err
	}
	fresh := *p
	fresh.MemberID, fresh.Perms = u.MemberID, perms
	fresh.MustChangePassword, fresh.TOTPEnabled = u.MustChangePassword, u.totpEnabled()
	if err := fresh.Require(node); err != nil {
		return nil, err
	}
	return &fresh, nil
}

// RequireLiveStepUp 供在别的业务包里排队的敏感操作使用。与发送占位共用事务，重查会话、权限和身份确认。
func (s *Service) RequireLiveStepUp(ctx context.Context, q db.Querier, p *Principal, node string, others ...string) error {
	if p == nil {
		return errNotAuthenticated()
	}
	fresh, err := s.liveActor(ctx, q, p, node)
	if err != nil {
		return err
	}
	if err = fresh.Require(others...); err != nil {
		return err
	}
	return s.requireStepUp(ctx, q, fresh)
}

// RequireGrantOwner 核对已完成身份确认的持续授权。后台不保存操作者的会话，每次执行均在事务内重读当前权限。
func (s *Service) RequireGrantOwner(ctx context.Context, q db.Querier, userID int64, nodes ...string) error {
	u, err := loadUser(ctx, q, userID)
	if err != nil {
		return err
	}
	if u == nil || !u.IsActive || !u.totpEnabled() || u.MustChangePassword {
		return apperr.Forbidden()
	}
	set, err := loadPerms(ctx, q, userID)
	if err != nil {
		return err
	}
	if !set.HasAll(nodes...) {
		return apperr.Forbidden()
	}
	return nil
}

// Me 是当前用户的信息，登录、改密码和 /api/auth/me 都返回它（形状是对前端的约定，见 web/src/types/auth.ts）。
type Me struct {
	User        MeUser   `json:"user"`
	Permissions []string `json:"permissions"` // 生效权限，字母序
	CSRFToken   string   `json:"csrf_token"`  // 前端在写请求的 X-CSRF-Token 里带回
	// PasswordPolicy 是新密码的规则（改密码的表单照它提示和预先检查；最终以服务端的检查为准）。
	PasswordPolicy PasswordPolicy `json:"password_policy"`
}

// PasswordPolicy 是新密码的规则：长度按字符计；不能包含用户名（用户名至少 3 个字符时）；强度评分至少 3（zxcvbn，0–4）。
type PasswordPolicy struct {
	MinLength int `json:"min_length"`
	MaxLength int `json:"max_length"`
	MinScore  int `json:"min_score"`
}

// MeUser 是 Me 里的账号部分。
type MeUser struct {
	ID                 int64   `json:"id"`
	Username           string  `json:"username"`
	DisplayName        string  `json:"display_name"`
	MemberID           *int64  `json:"member_id"`
	MemberName         *string `json:"member_name"`
	MustChangePassword bool    `json:"must_change_password"`
	TOTPEnabled        bool    `json:"totp_enabled"`
	TOTPRequired       bool    `json:"totp_required"`
	// Roles 是本人的角色（显示名，按角色编号；没有角色时是空数组），「设置 · 工具」页显示用。
	Roles []string `json:"roles"`
}

// Me 返回当前用户的信息。受限会话也能调用。
func (s *Service) Me(ctx context.Context, p *Principal) (*Me, error) {
	return s.loadMe(ctx, s.DB, p.UserID, p.CSRFToken)
}

// passwordPolicy 是给前端看的新密码规则。
func (s *Service) passwordPolicy() PasswordPolicy {
	return PasswordPolicy{MinLength: s.MinPasswordLength, MaxLength: auth.MaxPasswordLength, MinScore: auth.MinPasswordScore}
}

func (s *Service) loadMe(ctx context.Context, q db.Querier, userID int64, csrf string) (*Me, error) {
	me, err := loadMe(ctx, q, userID, csrf)
	if err != nil {
		return nil, err
	}
	me.PasswordPolicy = s.passwordPolicy()
	return me, nil
}

func loadMe(ctx context.Context, q db.Querier, userID int64, csrf string) (*Me, error) {
	var u MeUser
	var member sql.NullInt64
	var memberName sql.NullString
	err := q.QueryRowContext(ctx,
		`SELECT u.id, u.username, u.display_name, u.member_id, m.name, u.must_change_password,
		        u.totp_secret_enc IS NOT NULL
		   FROM users u LEFT JOIN members m ON m.id = u.member_id WHERE u.id = ?`, userID).
		Scan(&u.ID, &u.Username, &u.DisplayName, &member, &memberName, &u.MustChangePassword, &u.TOTPEnabled)
	if err != nil {
		return nil, err
	}
	u.MemberID, u.MemberName = ptrInt(member), ptrString(memberName)
	perms, err := loadPerms(ctx, q, userID)
	if err != nil {
		return nil, err
	}
	u.TOTPRequired = perm.Requires2FA(perms)
	if u.Roles, err = queryStrings(ctx, q,
		`SELECT r.display_name FROM user_roles ur JOIN roles r ON r.id = ur.role_id WHERE ur.user_id = ? ORDER BY r.id`, userID); err != nil {
		return nil, err
	}
	return &Me{User: u, Permissions: perms.Keys(), CSRFToken: csrf}, nil
}

// NodeView 是权限节点登记表里的一项，给账号和角色编辑器用。
type NodeView struct {
	Key        string `json:"key"`
	Label      string `json:"label"`
	Group      string `json:"group"`
	Privileged bool   `json:"privileged"` // 持有它的账号必须开启两步验证
}

// PermissionNodes 按展示顺序返回全部权限节点。需要 admin.users 或 admin.roles。
func PermissionNodes(p *Principal) ([]NodeView, error) {
	if err := p.RequireAny("admin.users", "admin.roles"); err != nil {
		return nil, err
	}
	nodes := perm.Nodes()
	out := make([]NodeView, 0, len(nodes))
	for _, n := range nodes {
		out = append(out, NodeView{Key: n.Key, Label: n.Label, Group: n.Group, Privileged: n.Privileged})
	}
	return out, nil
}
