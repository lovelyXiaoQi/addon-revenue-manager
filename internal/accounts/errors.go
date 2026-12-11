package accounts

import (
	"errors"
	"net/http"

	"arris/internal/apperr"
	"arris/internal/flow"
	"arris/internal/netease"
)

// 给界面的错误都是 *apperr.Error，或者在错误链里带着一个（用 apperr.As 取）。
// 都写成函数而不是包级变量：*apperr.Error 是指针，共用一个实例等于共用可变状态。

func errNotFound() error { return apperr.NotFound("网易账号") }

func errBadLabel() error {
	return apperr.BadRequest("bad_label", "账号名称应为 1–32 个字符，且只能是一行文本")
}

func errLabelExists() error { return apperr.BadRequest("label_exists", "账号名称已存在") }

// invalidInput 是长度、格式上限的错误，与 iam 一致用 400 invalid_input。
func invalidInput(message string) error { return apperr.BadRequest("invalid_input", message) }

// 验证码挑战不存在、过期或不是自己的，都是这一条。
func errChallengeExpired() error {
	return apperr.New(http.StatusNotFound, "netease_challenge_expired", "安全验证已过期")
}

// "立即重新登录"时没保存密码：说清楚缺的是密码，单独一个代号 netease_no_password，界面据此直接打开邮箱密码登录，
// 不当成网易拒绝了登录。
func errNoPassword() error {
	return apperr.BadRequest("netease_no_password", "未保存密码")
}

func errPasswordUnreadable() error {
	return apperr.BadRequest("netease_credentials_unreadable", "保存的密码无法解密")
}

func errCredentialsChanged() error {
	return apperr.New(http.StatusConflict, "netease_credentials_changed", "安全验证期间登录信息已被修改或清除")
}

// errBadCookie 的文案来自 netease.SessionFromCookieHeader，里面不会有粘贴的内容。
func errBadCookie(message string) error { return apperr.BadRequest("bad_cookie", message) }

func errCookieInvalid() error {
	return apperr.BadRequest("netease_cookie_invalid", "Cookie 无效，未保存")
}

func errBadPlatform() error { return apperr.BadRequest("bad_platform", "平台只能是 pe 或 pc") }

func errBadItemID() error { return apperr.BadRequest("bad_item_id", "作品 ID 格式不对") }

func errBadDate(message string) error { return apperr.BadRequest("bad_date", message) }

// errIncomplete：网易给的订单不完整或自相矛盾（截断后拆到很小仍不全、总数对不上、没有订单号、发货时间不在所查的那一段、
// 有发货时间解析不了的付费订单），这次拉取作废。
func errIncomplete(message string) error {
	return apperr.New(http.StatusBadGateway, "netease_orders_incomplete", message)
}

// 记进 last_error_code 的几个代号（见 markError）：与上面这些错误的代号相同。
const (
	codeUnavailable           = "netease_unavailable"
	codeNetease               = "netease_error"
	codeLoginFailed           = "netease_login_failed"
	codeCredentialsUnreadable = "netease_credentials_unreadable"
)

// errCode 是 err 带的业务错误代号；没有时为空串。
func errCode(err error) string {
	if ae, ok := apperr.As(err); ok {
		return ae.Code
	}
	return ""
}

// errIdentityMismatch：这次登录、导入的 Cookie、检查到的网易身份不是这个账号记下的那一个（或者网易没给身份），
// 新凭据没有保存（409 netease_identity_mismatch）。missing 为假时是另一个身份（*identityConflictError）。
func errIdentityMismatch(missing bool) error {
	if missing {
		return apperr.New(http.StatusConflict, "netease_identity_mismatch", "网易未返回用户编号，无法核对网易身份，未保存")
	}
	return &identityConflictError{app: apperr.New(http.StatusConflict, "netease_identity_mismatch", "网易身份与这个账号记录的不一致，未保存")}
}

// identityConflictError：网易说的是另一个身份（不是没给）。检查、保活、自动重新登录遇到它时，这个账号暂停取数
// （netease_accounts.identity_mismatch_at，见 errIdentityBlocked），直到用记下的身份核对成功。
type identityConflictError struct{ app *apperr.Error }

func (e *identityConflictError) Error() string { return e.app.Message }
func (e *identityConflictError) Unwrap() error { return e.app }

func isIdentityConflict(err error) bool {
	var e *identityConflictError
	return errors.As(err, &e)
}

// errIdentityBlocked：这个账号发现过另一个网易身份，还没有用记下的身份核对成功，刷新作品列表、拉流水一律拒绝。和
// errUnavailable 一样让调度器停下这个账号剩下的拉取（errors.Is(err, flow.ErrAccountUnavailable) 为真），代号是
// 409 netease_identity_mismatch。
func errIdentityBlocked() error {
	return &unavailableError{app: apperr.New(http.StatusConflict, "netease_identity_mismatch", "网易身份与这个账号记录的不一致，取数已暂停")}
}

// errIdentityUnverified：账号已有作品，网易身份还没记下，原来的会话核对不了身份（失效了、没有、网易没给），新凭据没有
// 保存（409 netease_identity_unverified）。管理员确认是同一个网易账号时用 LoginWith / ImportCookieWith 的 SameAccount。
func errIdentityUnverified() error {
	return apperr.New(http.StatusConflict, "netease_identity_unverified", "这个账号已有作品，未记录网易身份，原来的会话无法核对网易身份，未保存")
}

// errOrdersInvalid：网易给的订单数值有问题（钻石数是负数、大得不合理、合计越界），这次拉取作废。
func errOrdersInvalid(message string) error {
	return apperr.New(http.StatusBadGateway, "netease_orders_invalid", "网易订单数据异常："+message)
}

// LoginFailedError 是网易拒绝了登录。它的错误链里有一个
// 400 netease_login_failed 的 *apperr.Error，文案是网易给的说明（netease.LoginError.Message，已经是给管理员看的中文）；
// Ret 是网易登录服务的 ret（不是网易回的为 0），供 HTTP 层写进审计详情。
type LoginFailedError struct {
	Ret int
	app *apperr.Error
}

func errLoginFailed(message string, ret int) error {
	// 网易的说明会进审计详情（api 记 refused 时带上它）：像邮箱的部分打码。
	return &LoginFailedError{Ret: ret, app: apperr.BadRequest("netease_login_failed", netease.RedactEmails(message))}
}

func (e *LoginFailedError) Error() string { return e.app.Message }
func (e *LoginFailedError) Unwrap() error { return e.app }

// unavailableError：账号没有可用的会话（停用、没登录、会话失效又没能自动重新登录）。
// errors.Is(err, flow.ErrAccountUnavailable) 为真，调度器靠它停下这个账号剩下的拉取；
// 错误链里还有一个 409 netease_unavailable，经由调度器（如刷新作品列表）传到界面时能原样显示原因。
type unavailableError struct{ app *apperr.Error }

func errUnavailable(reason string) error {
	return &unavailableError{app: apperr.New(http.StatusConflict, "netease_unavailable", reason)}
}

func (e *unavailableError) Error() string        { return e.app.Message }
func (e *unavailableError) Is(target error) bool { return target == flow.ErrAccountUnavailable }
func (e *unavailableError) Unwrap() error        { return e.app }

// neteaseError：调网易失败了（连不上、HTTP 错误、status 不是 ok、回复格式不对）。错误链里既有原来的错误
// （*netease.APIError 等），也有一个 502 netease_error，文案就是原来的说明（netease 保证里面没有 Cookie）。
type neteaseError struct {
	app   *apperr.Error
	cause error
}

func errNetease(cause error) error {
	return &neteaseError{app: apperr.New(http.StatusBadGateway, "netease_error", cause.Error()), cause: cause}
}

// errNeteasePrefixed 同 errNetease，文案前面加一句说明在做什么。
func errNeteasePrefixed(prefix string, cause error) error {
	return &neteaseError{app: apperr.New(http.StatusBadGateway, "netease_error", prefix+cause.Error()), cause: cause}
}

func (e *neteaseError) Error() string   { return e.app.Message }
func (e *neteaseError) Unwrap() []error { return []error{e.app, e.cause} }
