// Package iam 是账号与权限的业务流程：登录、当前用户（Principal）的加载与检查、改密码、
// 两步验证的绑定与停用、本人的会话、账号和角色管理（含防提权规则）、命令行辅助、定期清理。
//
// 它把 internal/auth 的基础件（密码、会话、防爆破、TOTP、恢复码）和 internal/perm 的权限匹配
// 接成完整流程。状态码、错误代号和文案是对前端的约定，前端按代号分支，改了要和前端一起改。
//
// 返回给调用方的业务错误一律是 *apperr.Error，HTTP 层原样转给前端，前端按代号分支；
// 其余错误（数据库出错、密钥无法解密）是服务器内部问题。
//
// 事务：数据库以 _txlock=immediate 打开，db.Tx 一开始就拿写锁，所以 argon2 的哈希和校验
// （慢、每次占 64 MiB）一律放在事务外，事务里只做读写。审计行和它记录的修改写在同一个事务里。
//
// 本包不打日志，密码、会话令牌、CSRF 令牌、两步验证密钥、恢复码不会出现在错误信息和审计详情里。
package iam

import (
	"cmp"
	"context"
	"database/sql"
	"strings"
	"time"

	"arris/internal/auth"
	"arris/internal/config"
	"arris/internal/secret"
)

// PasswordHasher 是本包用到的密码工具，*auth.Passwords 实现了它。
// 抽成接口是为了测试能核对"用户名不存在时也做了一次同等成本的校验"这类只看耗时才看得出的行为。
//
// Verify、VerifyDummy 名额满了就排队（重新验证用）；TryVerify、TryVerifyDummy（陌生设备的登录）、TryVerifyKnown
// （已识别设备的登录）各排各的队，排队的太多时返回 auth.ErrBusy。
type PasswordHasher interface {
	Hash(ctx context.Context, password string) (string, error)
	Verify(ctx context.Context, encoded, password string) (bool, error)
	VerifyDummy(ctx context.Context, password string) error
	TryVerify(ctx context.Context, encoded, password string) (bool, error)
	TryVerifyKnown(ctx context.Context, encoded, password string) (bool, error)
	TryVerifyDummy(ctx context.Context, password string) error
	NeedsRehash(encoded string) bool
	CheckPolicy(password, username, displayName string) error
}

// DefaultStepUpTTL 是身份确认之后多久之内可以做高危的管理操作。从确认的那一刻算，期间做了操作也不顺延：偷到会话的人
// 不能靠一直操作把它续下去。10 分钟够一轮后台操作做完（新建几个账号、一个个配角色、把临时密码交出去，每个都要填表、
// 复制），一个管理员连着做五六个只确认一次；过了要再确认。登录不算确认：管理员平时登录多半只是看看，只有真的要做
// 高危操作时会话才进入"已确认"，偷到的会话大多数时候用不了这些操作。
const DefaultStepUpTTL = 10 * time.Minute

// Service 是账号与权限的全部业务。字段都可以在测试里替换。
type Service struct {
	DB        *sql.DB
	Box       *secret.Box // 加密双因素身份认证的密钥、计算恢复码摘要、算用户名键
	Passwords PasswordHasher
	Sessions  *auth.SessionStore
	Devices   *auth.DeviceStore
	Throttle  *auth.Throttle
	// HashGate 限制同一个账号同时在算的密码哈希（含排队）最多 auth.MaxHashesPerAccount 个，多出来的回答 503 busy。
	// 登录、重新验证、改密码时算新密码的哈希都过它（同一个键，见 accountGate）。
	HashGate *auth.KeyGate
	// StepUpTTL 是确认身份的有效期（见 StepUp）；0 时取 DefaultStepUpTTL。
	StepUpTTL time.Duration
	Now       func() time.Time
	// MinPasswordLength 是新密码的最短长度，给前端显示规则用（检查在 Passwords.CheckPolicy 里）。
	MinPasswordLength int
}

// Client 是发起请求的一端。IP 由 HTTP 层按受信代理规则算好（登录防爆破按它计数）；
// UserAgent 只用来在"我的登录"里帮用户认出设备。
type Client struct {
	IP        string
	UserAgent string
}

// Option 调整 New 的默认设置。
type Option func(*options)

type options struct {
	argon2 auth.Argon2Params
	now    func() time.Time
}

// WithArgon2Params 指定新密码哈希的参数。正式运行用默认值（同 argon2-cffi 的默认参数），测试里换成低成本参数。
func WithArgon2Params(p auth.Argon2Params) Option {
	return func(o *options) { o.argon2 = p }
}

// WithClock 指定时钟。会话、防爆破、两步验证、审计都从它取时间。
func WithClock(now func() time.Time) Option {
	return func(o *options) { o.now = now }
}

// New 按配置组装服务。cfg 应来自 config.Load（各项都有非零的默认值）；已识别设备和重新验证的几项为 0 时取默认值。
func New(conn *sql.DB, box *secret.Box, cfg config.Config, opts ...Option) *Service {
	o := options{argon2: auth.DefaultArgon2Params(), now: time.Now}
	for _, opt := range opts {
		opt(&o)
	}
	s := &Service{DB: conn, Box: box, Now: o.now, MinPasswordLength: cfg.PasswordMinLength}
	// 子组件通过闭包读 s.Now：测试里改 s.Now 一处，会话和防爆破跟着变。
	clock := func() time.Time { return s.Now() }
	s.Passwords = auth.NewPasswords(cfg.PasswordMinLength, cfg.HashConcurrency, o.argon2)
	s.Sessions = &auth.SessionStore{Idle: cfg.SessionIdle, Max: cfg.SessionMax, Now: clock}
	s.Devices = &auth.DeviceStore{TTL: cmp.Or(cfg.DeviceTTL, auth.DefaultDeviceTTL), Now: clock}
	// 成功登录的限速、"密码对了、没带动态验证码"的上限用 auth 的默认值（SuccessWindow 等为 0）。
	// 第二因素的失败上限和重新验证的密码一样。
	s.Throttle = &auth.Throttle{
		Window:       cfg.LoginWindow,
		MaxPerUser:   cfg.LoginMaxFailuresPerUser,
		MaxPerIP:     cfg.LoginMaxFailuresPerIP,
		MaxPerDevice: cmp.Or(cfg.LoginMaxFailuresPerDevice, 5),
		MaxReauth:    cmp.Or(cfg.ReauthMaxFailures, 5),
		MaxFactor:    cmp.Or(cfg.ReauthMaxFailures, 5),
		Now:          clock,
	}
	s.HashGate = auth.NewKeyGate(auth.MaxHashesPerAccount)
	return s
}

func (s *Service) stepUpTTL() time.Duration {
	if s.StepUpTTL > 0 {
		return s.StepUpTTL
	}
	return DefaultStepUpTTL
}

// CheckPasswordPolicy 检查新密码能否接受（长度、不含用户名、不易猜），不能时返回 400 weak_password。
// 命令行交互式设置密码时，先用它检查，再让用户确认输入。
func (s *Service) CheckPasswordPolicy(password, username, displayName string) error {
	return s.Passwords.CheckPolicy(password, username, displayName)
}

// loginKeyPurpose 是用户名键摘要的用途名。
const loginKeyPurpose = "login-key"

// userKey 是登录输入的用户名在防爆破计数里的键：去掉首尾空白、转小写之后，带服务器密钥的摘要（"~" + 64 位十六进制）。
// 一律用摘要、不存原文：对不上任何账号的输入可能是误填进用户名框的密码（correct-horse-battery-staple 这样的口令
// 合用户名格式，以前就原样进了库）。摘要带服务器密钥，库泄露了也没法离线穷举出原文；同一个输入的摘要每次一样，
// 按用户名的计数照样起作用。
func (s *Service) userKey(raw string) string {
	return "~" + s.Box.Digest(strings.ToLower(strings.TrimSpace(raw)), loginKeyPurpose)
}

// unknownUserTag 是审计里记的"没对上任何账号的输入"：用户名键的前 12 位十六进制（"~" 开头，不会是合法的用户名）。
// 认不出原文；同一个输入每次一样，管理员按对象筛得出"同一个错的用户名被试了很多次"。
func unknownUserTag(key string) string {
	if len(key) > 13 {
		return key[:13]
	}
	return key
}
