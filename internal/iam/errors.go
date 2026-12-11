package iam

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"arris/internal/apperr"
	"arris/internal/auth"
)

// 以下错误的状态码、代号和文案是对前端的约定，前端按代号分支。
// 都写成函数而不是包级变量：*apperr.Error 是指针，共用一个实例等于共用可变状态。

// RetryError 是要人过一会儿再试的错误：被限次拒绝（429 too_many_attempts）、服务器正忙（503 busy）。
// 错误链里有一个 *apperr.Error（状态码、代号、文案），RetryAfter 是多久之后可以再试。
// HTTP 层据此加 Retry-After 头（GetHeaders 让 Huma 直接认出来），并在响应体里给出秒数。
type RetryError struct {
	RetryAfter time.Duration
	app        *apperr.Error
}

func (e *RetryError) Error() string { return e.app.Message }
func (e *RetryError) Unwrap() error { return e.app }

// RetryAfterSeconds 是向上取整的秒数，至少 1。
func (e *RetryError) RetryAfterSeconds() int64 {
	s := int64((e.RetryAfter + time.Second - 1) / time.Second)
	return max(s, 1)
}

// GetHeaders 实现 huma.HeadersError：响应带上 Retry-After。
func (e *RetryError) GetHeaders() http.Header {
	h := http.Header{}
	h.Set("Retry-After", strconv.FormatInt(e.RetryAfterSeconds(), 10))
	return h
}

// waitText 把等待时间说成人话：一分钟以内说秒，否则向上取整说分钟。
func waitText(d time.Duration) string {
	if d < time.Minute {
		return fmt.Sprintf("%d 秒", max(int64((d+time.Second-1)/time.Second), 1))
	}
	return fmt.Sprintf("%d 分钟", int64((d+time.Minute-1)/time.Minute))
}

// errTooManyAttempts：被限次拒绝。文案说清还要等多久（以前固定写"15 分钟"，被锁的时间其实不一定是这么久）。
// 不说是哪一种限次（按用户名、按来访地址……），免得给试探的人更多信息。
func errTooManyAttempts(wait time.Duration) error {
	return &RetryError{RetryAfter: wait, app: apperr.New(http.StatusTooManyRequests, "too_many_attempts",
		"尝试次数过多，请 "+waitText(wait)+"后再试")}
}

// errTooManyLogins：成功的登录太频繁（或者"密码对了、没带动态验证码"太多），代号同 too_many_attempts，说明和输错太多
// 被锁的分开：只在凭据证明之后、或者带着这个账号的已识别设备标记时才会给，说出来不暴露什么。
func errTooManyLogins(wait time.Duration) error {
	return &RetryError{RetryAfter: wait, app: apperr.New(http.StatusTooManyRequests, "too_many_attempts",
		"登录过于频繁，请 "+waitText(wait)+"后再试")}
}

// errBlocked 把限次的拒绝说成人话：成功的登录太频繁的单说，其余都是"尝试次数过多"。
func errBlocked(b *auth.Block) error {
	if b.Limit == auth.LimitUserRate || b.Limit == auth.LimitAwaiting {
		return errTooManyLogins(b.RetryAfter)
	}
	return errTooManyAttempts(b.RetryAfter)
}

// busyRetry：服务器正忙时建议多久后再试。排满的队一两秒就能消化掉。
const busyRetry = 2 * time.Second

// errBusy：排队等算密码哈希的请求太多，这一次没有校验（不计失败）。
func errBusy() error {
	return &RetryError{RetryAfter: busyRetry, app: apperr.New(http.StatusServiceUnavailable, "busy", "服务器正忙，请稍后再试")}
}

func errNotAuthenticated() error {
	return apperr.New(http.StatusUnauthorized, "not_authenticated", "请先登录")
}

func errSessionExpired() error {
	return apperr.New(http.StatusUnauthorized, "not_authenticated", "登录已过期，请重新登录")
}

func errCSRF() error {
	return apperr.New(http.StatusForbidden, "csrf_failed", "请刷新页面后重试")
}

func errPasswordChangeRequired() error {
	return apperr.New(http.StatusForbidden, "password_change_required", "请先修改初始密码")
}

func errTOTPSetupRequired() error {
	return apperr.New(http.StatusForbidden, "totp_setup_required", "请先设置双因素身份认证")
}

func errInvalidCredentials() error {
	return apperr.New(http.StatusUnauthorized, "invalid_credentials", "用户名或密码错误")
}

// 登录时：密码对了、账号开了两步验证但没填验证码。
func errTOTPCodeNeeded() error {
	return apperr.New(http.StatusUnauthorized, "totp_required", "请输入动态验证码")
}

// 登录时验证码不对是 401（还没登录），已登录后的敏感操作里验证码不对是 400。
func errLoginInvalidTOTP() error {
	return apperr.New(http.StatusUnauthorized, "invalid_totp", msgInvalidTOTP)
}

func errInvalidTOTP() error {
	return apperr.BadRequest("invalid_totp", msgInvalidTOTP)
}

const msgInvalidTOTP = "动态验证码不正确"

// errTOTPCodeReused：提交的正是这个账号最后一次被接受的那一组动态验证码（刚登录、刚确认过身份，屏幕上还是那一组）。
// 防重放照旧不接受，但不算一次输错；登录时和已登录之后都是 400。
func errTOTPCodeReused() error {
	return apperr.BadRequest("totp_code_reused", "此动态验证码已使用过")
}

// 恢复码不对时单说恢复码（以前和验证码不对说的一样，让人以为是验证码的问题）。用过的和不存在的说法相同，
// 不透露"这个恢复码确实存在、只是用过了"。
const msgInvalidRecovery = "恢复码不正确或已使用"

func errLoginInvalidRecovery() error {
	return apperr.New(http.StatusUnauthorized, "invalid_recovery_code", msgInvalidRecovery)
}

func errInvalidRecovery() error {
	return apperr.BadRequest("invalid_recovery_code", msgInvalidRecovery)
}

// errSecondFactorRequired：开了两步验证的账号做要第二因素的操作（换绑、改密码、身份确认）时没带验证码。
// 不计失败（不是一次验证）。
func errSecondFactorRequired() error {
	return apperr.BadRequest("second_factor_required", "请输入动态验证码或恢复码")
}

func errInvalidPassword() error {
	return apperr.BadRequest("invalid_password", "登录密码不正确")
}

// errStepUpRequired：高危的管理操作要求这个会话最近确认过身份（见 StepUp）。前端收到这个代号就弹出确认身份的窗口，
// 确认之后把原来的请求再发一次。用 403 而不是 401：前端收到 401 会刷新页面（当成会话失效）。
func errStepUpRequired() error {
	return apperr.New(http.StatusForbidden, "reauth_required", "请先完成身份确认")
}

// errTOTPNotStarted 是确认绑定时没有能用的待绑定密钥（代号都是 totp_not_started），按服务端分得清的情况各给各的说明。
func errTOTPNotStarted() error {
	return apperr.BadRequest("totp_not_started", "请先生成二维码")
}

func errTOTPPendingExpired() error {
	return apperr.BadRequest("totp_not_started", "二维码已过期，请重新生成")
}

func errTOTPPendingElsewhere() error {
	return apperr.BadRequest("totp_not_started", "二维码不是在当前会话中生成的，请重新生成")
}

func errTOTPNotEnabled() error {
	return apperr.BadRequest("totp_not_enabled", "尚未启用双因素身份认证")
}

// 持有需要两步验证的节点的账号不能自己关掉两步验证。代号单用 totp_mandatory，不和登录时的 totp_required
// （"请输入两步验证码"）混用。
func errTOTPMandatory() error {
	return apperr.BadRequest("totp_mandatory", "此账号必须启用双因素身份认证")
}

func errSamePassword() error {
	return apperr.BadRequest("weak_password", "新密码不能与当前密码相同")
}

// errSelfChange：不能对自己做的操作。what 说出是哪个操作或字段（如"重置密码"、"角色、启用状态"）。
func errSelfChange(what string) error {
	msg := "不能对自己执行此操作"
	if what != "" {
		msg = "不能对自己" + what
	}
	return apperr.BadRequest("self_change", msg)
}

// idList 把编号写成"#3、#7"。
func idList(ids []int64) string {
	parts := make([]string, len(ids))
	for i, id := range ids {
		parts[i] = "#" + strconv.FormatInt(id, 10)
	}
	return strings.Join(parts, "、")
}

func errLastAdmin() error {
	return apperr.BadRequest("last_admin", "至少要保留一个拥有全部权限的启用账号")
}

func errUsernameTaken() error {
	return apperr.BadRequest("username_taken", "用户名已存在")
}

func errBadRole(ids []int64) error {
	return apperr.BadRequest("bad_role", "角色不存在："+idList(ids))
}

func errBadMember(id int64) error {
	return apperr.BadRequest("bad_member", "成员不存在："+idList([]int64{id}))
}

func errBadComponent(ids []int64) error {
	return apperr.BadRequest("bad_component", "组件不存在："+idList(ids))
}

func errRoleExists() error {
	return apperr.BadRequest("role_exists", "角色标识已存在")
}

// 防提权相关的 403 共用 forbidden 代号，文案说明是哪条规则。
const (
	msgCannotManage       = "不能管理权限比你多的账号"
	msgCannotGrant        = "不能授予你自己没有的权限"
	msgCannotBindSelf     = "不能把自己绑定到这位成员（会多看到这位成员的数据）"
	msgComponentGrants    = "授权组件需要「查看全部流水」权限"
	msgRoleHolderUpdate   = "这个角色分配给了权限比你多的账号，不能修改"
	msgRoleHolderDelete   = "这个角色分配给了权限比你多的账号，不能删除"
	msgSystemRoleReadOnly = "系统角色不能修改"
	msgSystemRoleDelete   = "系统角色不能删除"
)

func errForbidden(message string) error {
	return apperr.New(http.StatusForbidden, "forbidden", message)
}

func errSystemRole(message string) error {
	return apperr.BadRequest("system_role", message)
}

// ErrTokenNotAllowed：个人访问令牌不能做这件事（接口不在令牌的白名单里、范围不够、要身份确认、要会话、以审批人身份）。
// 用 403 而不是 401：令牌本身是好的，换一个令牌也一样。
func ErrTokenNotAllowed() error {
	return apperr.New(http.StatusForbidden, "token_not_allowed", "访问令牌不能用于这个操作")
}

// ErrTokenRequired：只接个人访问令牌的接口（命令行的 whoami）被网页的会话调用了。
func ErrTokenRequired() error {
	return apperr.New(http.StatusForbidden, "token_required", "只接受访问令牌")
}

// errTokenInvalid：令牌认不出来（写法不对、不存在、吊销了、过期了、账号停用或还没完成初始设置）。回答里不分原因，原因只写
// 服务端日志（见 TokenRejected）。
func errTokenInvalid() *apperr.Error {
	return apperr.New(http.StatusUnauthorized, "token_invalid", "访问令牌无效或已过期")
}

// TokenRejected 是认令牌失败（401 token_invalid）：错误链里是那个 *apperr.Error，Reason 是给服务端日志的原因
// （malformed、unknown、revoked、expired、user_missing、user_inactive、password_change_required、totp_setup_required），
// 不给客户端。不含令牌本身。
type TokenRejected struct {
	Reason string
}

func (e *TokenRejected) Error() string { return errTokenInvalid().Message }
func (e *TokenRejected) Unwrap() error { return errTokenInvalid() }

// invalidInput 是长度、条数等格式上限的错误。
func invalidInput(message string) error {
	return apperr.BadRequest("invalid_input", message)
}
