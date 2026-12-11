package api

import (
	"net/http"
	"time"

	"arris/internal/auth"
)

// 会话 Cookie：名字带 __Host- 前缀（只有本地 HTTP 调试关掉 Secure 时没有，见 config.SessionCookieName），
// HttpOnly、Secure、Path=/、不设 Domain、SameSite=Strict，有效期等于会话的最长寿命。
// 浏览器只拿得到随机令牌，库里存的是它的哈希；CSRF 令牌在响应体里给前端，不放进 Cookie。
//
// 写入和更换：登录、改密码、设置双因素身份认证、身份确认成功时。清除：退出、吊销当前会话时，以及前端页面发现浏览器
// 带着失效的会话时。
// 接口因会话失效返回 401 时不清除：同一时刻可能有一个改密码的请求刚换上了新 Cookie，
// 晚到的那个 401 若带着"删除 Cookie"，会把新 Cookie 一起删掉。前端收到 401 会刷新页面，页面请求会清掉旧 Cookie。

// sessionToken 取出请求带来的会话令牌；没有时返回空串。
func (s *Server) sessionToken(r *http.Request) string {
	c, err := r.Cookie(s.deps.Config.SessionCookieName())
	if err != nil {
		return ""
	}
	return c.Value
}

// sessionCookie 是装着新会话令牌的 Cookie，有效期到会话的绝对过期时间。
func (s *Server) sessionCookie(sess *auth.IssuedSession) *http.Cookie {
	maxAge := sess.ExpiresAt - s.deps.IAM.Now().Unix()
	if maxAge < 1 {
		maxAge = 1
	}
	return &http.Cookie{
		Name:     s.deps.Config.SessionCookieName(),
		Value:    sess.Token,
		Path:     "/",
		MaxAge:   int(maxAge),
		Secure:   s.deps.Config.CookieSecure,
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
	}
}

// expiredSessionCookie 让浏览器立即删掉会话 Cookie（Max-Age=0，另带一个过去的 Expires 给老浏览器）。
// 属性要和写入时一致，__Host- Cookie 才删得掉。
func (s *Server) expiredSessionCookie() *http.Cookie {
	return &http.Cookie{
		Name:     s.deps.Config.SessionCookieName(),
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		Expires:  time.Unix(0, 0).UTC(),
		Secure:   s.deps.Config.CookieSecure,
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
	}
}

// clearSessionCookie 在普通的 http.Handler 里清除会话 Cookie。
func (s *Server) clearSessionCookie(w http.ResponseWriter) {
	http.SetCookie(w, s.expiredSessionCookie())
}

// deviceCookie 是"已识别设备"的 Cookie（见 internal/auth 的 device.go）：值是这个浏览器记住的标记，用 "." 隔开，
// 刚登录的账号的在最前。属性同会话 Cookie（__Host- 前缀、HttpOnly、Secure、Path=/、不设 Domain、SameSite=Strict），
// 有效期是标记的有效期（每次成功登录顺延）。只在登录成功时写，退出登录不清（它要跨越多次登录才有用）。
func (s *Server) deviceCookie(tokens []string) *http.Cookie {
	return &http.Cookie{
		Name:     s.deps.Config.DeviceCookieName(),
		Value:    auth.JoinDeviceTokens(tokens),
		Path:     "/",
		MaxAge:   int(s.deps.IAM.Devices.TTL / time.Second),
		Secure:   s.deps.Config.CookieSecure,
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
	}
}
