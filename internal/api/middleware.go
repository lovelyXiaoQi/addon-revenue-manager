package api

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"runtime/debug"
	"time"

	"arris/internal/apperr"
	"arris/internal/auth"
	"arris/internal/iam"
)

// 中间件按 Server.chain 里的顺序从外到内套上，每个只做一件事。

// logRequests 为每个请求写一行日志：方法、路径（不含查询串）、状态码、耗时、来访 IP、账号 id（凭个人访问令牌来的另有
// token_id；认令牌失败的另有 token_reject，是原因；来访地址认不出来、没按地址计数的再有 token_fail_untracked），以及服务器
// 内部错误的真实原因。不记 Cookie、Authorization 头、令牌、
// 请求体和响应体。
// 它也负责创建请求状态（requestState），所以必须在最外层。
func (s *Server) logRequests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w}
		st := &requestState{response: rec}
		next.ServeHTTP(rec, r.WithContext(context.WithValue(r.Context(), stateKey{}, st)))

		status := rec.status
		if status == 0 {
			status = http.StatusOK
		}
		attrs := []slog.Attr{
			slog.String("method", r.Method),
			slog.String("path", r.URL.Path),
			slog.Int("status", status),
			slog.Int64("ms", time.Since(start).Milliseconds()),
			slog.String("ip", st.client.IP),
		}
		if st.principal != nil {
			attrs = append(attrs, slog.Int64("user_id", st.principal.UserID))
			if st.principal.TokenID != 0 {
				attrs = append(attrs, slog.Int64("token_id", st.principal.TokenID))
			}
		}
		if st.tokenReject != "" {
			attrs = append(attrs, slog.String("token_reject", st.tokenReject))
		}
		if st.tokenFailUntracked {
			attrs = append(attrs, slog.Bool("token_fail_untracked", true))
		}
		level := slog.LevelInfo
		switch {
		case st.failure != nil:
			attrs = append(attrs, slog.String("error", st.failure.Error()))
			level = slog.LevelError
		case status == http.StatusServiceUnavailable:
			// 503 是预料之中的"忙、正在退出"（登录时哈希排队满了、服务正在停）：记 WARN。记成 ERROR 的话，
			// 一次登录洪水就是几百行 ERROR，把真正的故障淹掉。
			level = slog.LevelWarn
		case status == statusClientClosed:
			// 499：客户端自己断开了（切走页面等），不是服务器的错，记普通的一行。
		case status >= http.StatusInternalServerError:
			level = slog.LevelError
		}
		s.log.LogAttrs(r.Context(), level, "请求", attrs...)
	})
}

// statusRecorder 记下响应的状态码。
type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (w *statusRecorder) WriteHeader(code int) {
	if w.status == 0 && code >= 200 {
		w.status = code
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusRecorder) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return w.ResponseWriter.Write(b)
}

func (w *statusRecorder) Flush() {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	_ = http.NewResponseController(w.ResponseWriter).Flush()
}

func (w *statusRecorder) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// recoverPanic 把处理过程中的 panic 变成 500（接口是统一的错误格式），真实原因和调用栈写日志。
// 放在安全响应头里面，这样 500 响应也带着那些头。
func (s *Server) recoverPanic(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			v := recover()
			if v == nil {
				return
			}
			if err, ok := v.(error); ok && errors.Is(err, http.ErrAbortHandler) {
				panic(v) // net/http 用它表示"中断这个响应"，照原样交回去
			}
			st := stateOf(r.Context())
			st.fail(fmt.Errorf("panic: %v\n%s", v, debug.Stack()))
			if st.response != nil && st.response.status != 0 {
				return // 响应已经开始写了，只能记日志
			}
			if isAPIPath(r.URL.Path) {
				writeError(w, errInternal())
				return
			}
			http.Error(w, "服务器内部错误", http.StatusInternalServerError)
		}()
		next.ServeHTTP(w, r)
	})
}

// limitBody 限制请求体大小（limit 按请求给出：传一片单独放宽，见 bodyLimit）。超过时读请求体的一方会拿到
// *http.MaxBytesError，接口返回 413 body_too_large。
func limitBody(next http.Handler, limit func(*http.Request) int64) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Body != nil {
			r.Body = http.MaxBytesReader(w, r.Body, limit(r))
		}
		next.ServeHTTP(w, r)
	})
}

// identifyClient 按受信代理规则算出来访 IP（登录防爆破按它计数），连同浏览器标识、"已识别设备"Cookie 里的标记
// 放进请求状态。受信代理转来的请求没带来访地址时告警（见 proxyWarning）。
func (s *Server) identifyClient(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ip, viaProxyOnly := resolveClient(r, s.deps.Config)
		st := stateOf(r.Context())
		st.client = iam.Client{IP: ip, UserAgent: r.UserAgent()}
		st.clientViaProxyOnly = viaProxyOnly
		if c, err := r.Cookie(s.deps.Config.DeviceCookieName()); err == nil {
			st.deviceTokens = auth.ParseDeviceTokens(c.Value)
		}
		// 健康检查是部署脚本在本机直接调的，不算；本机直接连过来（回环地址、没带任何转发头）的也不算——那是人在本机上
		// 用浏览器或命令行，不经过代理。经代理过来（带了转发头）却没带来访地址的照报。
		if viaProxyOnly && r.URL.Path != "/api/health" && !directLoopback(r) {
			s.proxyWarn.note(s.log, ip, s.deps.IAM.Now())
		}
		next.ServeHTTP(w, r)
	})
}

// checkOrigin 拒绝来源不对的写请求（403 bad_origin），在登录检查之前：跨站的写请求不管登没登录都一样被拒。
func (s *Server) checkOrigin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if isAPIPath(r.URL.Path) && isUnsafeMethod(r.Method) &&
			!originAllowed(r, s.deps.Config.PublicOrigin, s.deps.Config.CookieSecure) {
			writeError(w, errBadOrigin())
			return
		}
		next.ServeHTTP(w, r)
	})
}

// requireLogin 在路由之前加载当前用户。/api 下除了声明为 public() 的接口，没有有效会话一律返回同一个 401，
// 不管路径存不存在、方法对不对——这样没登录的人探测不出有哪些接口。
// 放行按"方法 + 原样的路径"精确匹配，编码过的写法（/api/auth/%6Cogin）不算。
// 带个人访问令牌（Authorization: Bearer arris_pat_…）的 /api 请求走 tokenLogin：认令牌、按白名单放行，公开接口也一样。
func (s *Server) requireLogin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if token, ok := bearerToken(r); ok && isAPIPath(r.URL.Path) {
			s.tokenLogin(w, r, next, token)
			return
		}
		key := r.Method + " " + r.URL.EscapedPath()
		if !isAPIPath(r.URL.Path) || (s.public[key] && !s.optional[key]) {
			next.ServeHTTP(w, r)
			return
		}
		st := stateOf(r.Context())
		p, err := s.deps.IAM.Authenticate(r.Context(), s.sessionToken(r), st.client)
		if err != nil {
			if ae, ok := apperr.As(err); ok && ae.Status == http.StatusUnauthorized {
				if s.optional[key] {
					// 带着有效会话才加载；没有也放行（退出登录：会话失效了照样"成功"）。
					next.ServeHTTP(w, r)
					return
				}
				writeError(w, errNotLoggedIn())
				return
			}
			writeError(w, toHTTPError(r.Context(), err))
			return
		}
		st.principal = p
		next.ServeHTTP(w, r)
	})
}

// checkCSRF 要求已登录的写请求带上本会话的 X-CSRF-Token（403 csrf_failed）。登录请求没有会话，只过来源检查。
// 凭个人访问令牌来的不查：令牌在 Authorization 头里，浏览器不会替跨站的页面带上，CSRF 防的那种攻击不成立（跨站的页面
// 要带这个头得先过 CORS 预检，平台不回任何 CORS 头）；令牌和会话 Cookie 也不能同时带（requireLogin）。
func (s *Server) checkCSRF(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if p := principalOf(r.Context()); p != nil && p.TokenID == 0 && isUnsafeMethod(r.Method) {
			if err := p.CheckCSRF(r.Header.Get("X-CSRF-Token")); err != nil {
				writeError(w, toHTTPError(r.Context(), err))
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}
