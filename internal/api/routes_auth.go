package api

import (
	"bytes"
	"context"
	"encoding/base64"
	"image/png"
	"net/http"

	"github.com/danielgtaylor/huma/v2"
	"github.com/pquerna/otp"

	"arris/internal/iam"
)

// 接口组「认证与本人」：登录、退出、当前用户、改密码、双因素身份认证、身份确认、自己的会话。
// 没有注册接口：账号由管理员在后台或用命令行创建。
const groupAuth = "认证与本人"

func (s *Server) routesAuth(api huma.API) {
	huma.Register(api, s.op(huma.Operation{
		Method: http.MethodPost, Path: "/api/auth/login", Summary: "登录", Tags: []string{groupAuth},
		Description: "成功时写入会话 Cookie 和已识别设备 Cookie，返回当前用户。启用了双因素身份认证、没带 code：401 totp_required；" +
			"code 是刚用过的那一组动态验证码：400 totp_code_reused（不计失败）。" +
			"429 too_many_attempts、503 busy 带 Retry-After 头和 retry_after（秒）。",
	}, public()), s.login)
	huma.Register(api, s.op(huma.Operation{
		Method: http.MethodPost, Path: "/api/auth/logout", Summary: "退出登录", Tags: []string{groupAuth},
		Description: "清除会话 Cookie，回答 {\"ok\": true}；会话已失效时同样回答成功。会话有效时要带 X-CSRF-Token。不受写请求限速。",
	}, optionalSession()), s.logout)
	huma.Register(api, s.op(huma.Operation{
		Method: http.MethodGet, Path: "/api/auth/me", Summary: "当前用户", Tags: []string{groupAuth},
	}, signedIn()), s.me)
	huma.Register(api, s.op(huma.Operation{
		Method: http.MethodPost, Path: "/api/auth/password", Summary: "修改自己的密码", Tags: []string{groupAuth},
		Description: "启用了双因素身份认证时要带 code，没带：400 second_factor_required。成功后全部会话和已识别设备失效，" +
			"换上新的会话 Cookie（期限不延长），响应里是新的 csrf_token。",
	}, signedIn()), s.changePassword)
	huma.Register(api, s.op(huma.Operation{
		Method: http.MethodPost, Path: "/api/auth/totp/setup", Summary: "开始设置双因素身份认证", Tags: []string{groupAuth},
		Description: "返回密钥、otpauth 地址和二维码（PNG data URI），用 /api/auth/totp/enable 确认后生效；10 分钟内、在同一个会话里确认。" +
			"更换身份验证器时要带 code。",
	}, signedIn()), s.totpSetup)
	huma.Register(api, s.op(huma.Operation{
		Method: http.MethodPost, Path: "/api/auth/totp/enable", Summary: "确认设置双因素身份认证", Tags: []string{groupAuth},
		Description: "返回 10 个恢复码（只出现这一次）和当前用户。全部会话失效，换上新的会话 Cookie（期限不延长），me 里是新的 csrf_token。",
	}, signedIn()), s.totpEnable)
	huma.Register(api, s.op(huma.Operation{
		Method: http.MethodPost, Path: "/api/auth/totp/disable", Summary: "停用双因素身份认证", Tags: []string{groupAuth},
		Description: "自己的访问令牌全部吊销（原因 totp_disabled）。",
	}, fullSession()), s.totpDisable)
	huma.Register(api, s.op(huma.Operation{
		Method: http.MethodPost, Path: "/api/auth/totp/recovery-codes", Summary: "重新生成恢复码", Tags: []string{groupAuth},
	}, fullSession()), s.regenerateRecoveryCodes)
	huma.Register(api, s.op(huma.Operation{
		Method: http.MethodPost, Path: "/api/auth/reauth", Summary: "身份确认", Tags: []string{groupAuth},
		Description: "密码加动态验证码或恢复码。成功时换发会话：换上新的会话 Cookie（期限不变），旧令牌作废，响应里是新的 csrf_token；" +
			"新会话在 reauth_until（Unix 秒）之前可以做要身份确认的操作，那些操作没确认时回答 403 reauth_required。" +
			"刚用过的那一组动态验证码：400 totp_code_reused（不计失败）。",
	}, fullSession()), s.reauth)
	huma.Register(api, s.op(huma.Operation{
		Method: http.MethodGet, Path: "/api/auth/sessions", Summary: "我的登录（会话列表）", Tags: []string{groupAuth},
		Description: "最近活动的在前；expires_at 是空闲超时和最长有效期里先到的那个。",
	}, fullSession()), s.listSessions)
	huma.Register(api, s.op(huma.Operation{
		Method: http.MethodPost, Path: "/api/auth/sessions/revoke-others", Summary: "退出其他地方的登录", Tags: []string{groupAuth},
	}, fullSession()), s.revokeOtherSessions)
	huma.Register(api, s.op(huma.Operation{
		Method: http.MethodDelete, Path: "/api/auth/sessions/{session_id}", Summary: "退出某一个会话", Tags: []string{groupAuth},
		Description: "退出当前会话时同时清除会话 Cookie。不是自己的会话：404。",
	}, fullSession()), s.revokeSession)
}

// sessionOut 是登录、改密码的响应：写入（换上）新的会话 Cookie（登录时还有"已识别设备"的 Cookie），响应体是当前用户。
type sessionOut struct {
	SetCookie []*http.Cookie `header:"Set-Cookie"`
	Body      *iam.Me
}

// okCookieOut 是会结束当前会话的操作的响应：SetCookie 不为 nil 时清除会话 Cookie。
type okCookieOut struct {
	SetCookie *http.Cookie `header:"Set-Cookie"`
	Body      okBody
}

type loginInput struct {
	Body struct {
		Username string `json:"username" doc:"不区分大小写"`
		Password string `json:"password"`
		Code     string `json:"code,omitempty" doc:"动态验证码或恢复码"`
	}
}

func (s *Server) login(ctx context.Context, in *loginInput) (*sessionOut, error) {
	res, err := s.deps.IAM.Login(ctx, iam.LoginInput{
		Username:     in.Body.Username,
		Password:     in.Body.Password,
		Code:         in.Body.Code,
		DeviceTokens: stateOf(ctx).deviceTokens,
		Client:       clientOf(ctx),
	})
	if err != nil {
		return nil, err
	}
	cookies := []*http.Cookie{s.sessionCookie(res.Session)}
	if res.DeviceTokens != nil {
		cookies = append(cookies, s.deviceCookie(res.DeviceTokens))
	}
	return &sessionOut{SetCookie: cookies, Body: res.Me}, nil
}

// logout 退出登录。会话已经失效（或没带）时照样清掉 Cookie、回答成功：退出本来就是要离开，
// 没有什么可以告诉对方的；会话有效时登录检查已经加载了它，写请求也已经过了 CSRF 检查。
func (s *Server) logout(ctx context.Context, _ *struct{}) (*okCookieOut, error) {
	if p := principalOf(ctx); p != nil {
		if err := s.deps.IAM.Logout(ctx, p); err != nil {
			return nil, err
		}
	}
	return &okCookieOut{SetCookie: s.expiredSessionCookie(), Body: okBody{OK: true}}, nil
}

func (s *Server) me(ctx context.Context, _ *struct{}) (*body[*iam.Me], error) {
	me, err := s.deps.IAM.Me(ctx, principalOf(ctx))
	if err != nil {
		return nil, err
	}
	return respond(me), nil
}

type changePasswordInput struct {
	Body struct {
		CurrentPassword string `json:"current_password"`
		NewPassword     string `json:"new_password"`
		Code            string `json:"code,omitempty" doc:"动态验证码或恢复码；启用了双因素身份认证时必填"`
	}
}

func (s *Server) changePassword(ctx context.Context, in *changePasswordInput) (*sessionOut, error) {
	res, err := s.deps.IAM.ChangePassword(ctx, principalOf(ctx), iam.ChangePasswordInput{
		CurrentPassword: in.Body.CurrentPassword,
		NewPassword:     in.Body.NewPassword,
		Code:            in.Body.Code,
	})
	if err != nil {
		return nil, err
	}
	return &sessionOut{SetCookie: []*http.Cookie{s.sessionCookie(res.Session)}, Body: res.Me}, nil
}

type totpSetupInput struct {
	Body struct {
		Password string `json:"password" doc:"当前密码"`
		Code     string `json:"code,omitempty" doc:"动态验证码或恢复码；更换身份验证器时必填"`
	}
}

// totpSetupBody 是开始设置双因素身份认证的响应。
type totpSetupBody struct {
	Secret     string `json:"secret" doc:"Base32 密钥"`
	OTPAuthURI string `json:"otpauth_uri" doc:"otpauth:// 地址"`
	QRCode     string `json:"qr_code" doc:"二维码，PNG data URI"`
	ExpiresAt  int64  `json:"expires_at" doc:"确认的截止时刻（Unix 秒）"`
	ExpiresIn  int64  `json:"expires_in" doc:"还剩多少秒（按服务器时钟，最少 0）"`
}

// qrSize 是二维码图片的边长（像素）。
const qrSize = 240

func (s *Server) totpSetup(ctx context.Context, in *totpSetupInput) (*body[totpSetupBody], error) {
	setup, err := s.deps.IAM.TOTPSetup(ctx, principalOf(ctx), iam.TOTPSetupInput{Password: in.Body.Password, Code: in.Body.Code})
	if err != nil {
		return nil, err
	}
	qr, err := qrDataURI(setup.OTPAuthURI)
	if err != nil {
		return nil, err
	}
	return respond(totpSetupBody{Secret: setup.Secret, OTPAuthURI: setup.OTPAuthURI, QRCode: qr, ExpiresAt: setup.ExpiresAt,
		ExpiresIn: max(setup.ExpiresAt-s.now().Unix(), 0)}), nil
}

// qrDataURI 把 otpauth 地址画成二维码，返回可以直接放进 <img src> 的 PNG data URI（全站 CSP 允许 img-src data:）。
func qrDataURI(otpauthURI string) (string, error) {
	key, err := otp.NewKeyFromURL(otpauthURI)
	if err != nil {
		return "", err
	}
	img, err := key.Image(qrSize, qrSize)
	if err != nil {
		return "", err
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return "", err
	}
	return "data:image/png;base64," + base64.StdEncoding.EncodeToString(buf.Bytes()), nil
}

type codeInput struct {
	Body struct {
		Code string `json:"code" doc:"动态验证码"`
	}
}

// totpEnabledBody 是确认设置的响应：恢复码，以及换发会话之后的当前用户（里面是新的 csrf_token）。
type totpEnabledBody struct {
	Codes []string `json:"recovery_codes"`
	Me    *iam.Me  `json:"me"`
}

type totpEnabledOut struct {
	SetCookie *http.Cookie `header:"Set-Cookie"`
	Body      totpEnabledBody
}

func (s *Server) totpEnable(ctx context.Context, in *codeInput) (*totpEnabledOut, error) {
	res, err := s.deps.IAM.TOTPEnable(ctx, principalOf(ctx), in.Body.Code)
	if err != nil {
		return nil, err
	}
	return &totpEnabledOut{SetCookie: s.sessionCookie(res.Session), Body: totpEnabledBody{Codes: res.Codes, Me: res.Me}}, nil
}

type passwordCodeInput struct {
	Body struct {
		Password string `json:"password" doc:"当前密码"`
		Code     string `json:"code" doc:"动态验证码或恢复码"`
	}
}

// reauthInput 是身份确认的请求。code 在这一层不是必填：没带时由 iam 回答 second_factor_required。
type reauthInput struct {
	Body struct {
		Password string `json:"password" doc:"登录密码"`
		Code     string `json:"code,omitempty" doc:"动态验证码或恢复码"`
	}
}

// reauthBody 是身份确认的响应体：换发的会话的 CSRF 令牌（新的会话令牌在 Set-Cookie 里），和它的确认有效到什么时候。
type reauthBody struct {
	ReauthUntil int64  `json:"reauth_until" doc:"这个时刻之前（Unix 秒，不含）可以做要身份确认的操作：确认后 10 分钟，且不晚于会话的绝对过期时间"`
	CSRFToken   string `json:"csrf_token" doc:"换发的会话的 CSRF 令牌，之后的写请求带它"`
}

type reauthOut struct {
	SetCookie *http.Cookie `header:"Set-Cookie"`
	Body      reauthBody
}

// reauth 身份确认成功时换发会话：换上新的会话 Cookie（期限不变），旧令牌当场作废；按会话的写请求限速接到新会话上，
// 不因确认而重置。
func (s *Server) reauth(ctx context.Context, in *reauthInput) (*reauthOut, error) {
	res, err := s.deps.IAM.StepUp(ctx, principalOf(ctx), iam.SecondFactorInput{Password: in.Body.Password, Code: in.Body.Code})
	if err != nil {
		return nil, err
	}
	s.writes.rekey(res.PreviousSessionID, res.Session.ID)
	return &reauthOut{SetCookie: s.sessionCookie(res.Session),
		Body: reauthBody{ReauthUntil: res.ReauthUntil, CSRFToken: res.Session.CSRFToken}}, nil
}

func (s *Server) totpDisable(ctx context.Context, in *passwordCodeInput) (*body[okBody], error) {
	err := s.deps.IAM.TOTPDisable(ctx, principalOf(ctx), iam.SecondFactorInput{Password: in.Body.Password, Code: in.Body.Code})
	if err != nil {
		return nil, err
	}
	return okResponse(), nil
}

func (s *Server) regenerateRecoveryCodes(ctx context.Context, in *passwordCodeInput) (*body[*iam.RecoveryCodes], error) {
	codes, err := s.deps.IAM.RegenerateRecoveryCodes(ctx, principalOf(ctx),
		iam.SecondFactorInput{Password: in.Body.Password, Code: in.Body.Code})
	if err != nil {
		return nil, err
	}
	return respond(codes), nil
}

func (s *Server) listSessions(ctx context.Context, _ *struct{}) (*body[[]iam.SessionView], error) {
	list, err := s.deps.IAM.ListSessions(ctx, principalOf(ctx))
	if err != nil {
		return nil, err
	}
	return respond(list), nil
}

func (s *Server) revokeOtherSessions(ctx context.Context, _ *struct{}) (*body[okBody], error) {
	if err := s.deps.IAM.RevokeOtherSessions(ctx, principalOf(ctx)); err != nil {
		return nil, err
	}
	return okResponse(), nil
}

type sessionIDInput struct {
	SessionID int64 `path:"session_id"`
}

func (s *Server) revokeSession(ctx context.Context, in *sessionIDInput) (*okCookieOut, error) {
	p := principalOf(ctx)
	if err := s.deps.IAM.RevokeSession(ctx, p, in.SessionID); err != nil {
		return nil, err
	}
	out := &okCookieOut{Body: okBody{OK: true}}
	if in.SessionID == p.SessionID {
		out.SetCookie = s.expiredSessionCookie()
	}
	return out, nil
}
