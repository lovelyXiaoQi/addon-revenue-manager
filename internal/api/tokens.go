package api

import (
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"path"
	"sort"
	"strings"
	"time"

	"arris/internal/apperr"
	"arris/internal/auth"
	"arris/internal/iam"
)

// 个人访问令牌在 HTTP 层（谁能建、能做什么、怎么认见 internal/iam 的 tokens.go）：
//
//   - 登录检查（requireLogin）：请求带 Authorization: Bearer arris_pat_… 时走令牌（Bearer 后面不是 arris_pat_ 开头的照没带
//     处理）。同时带了会话 Cookie 400 ambiguous_credentials；认不出来 401 token_invalid（不分原因，原因写进请求日志的
//     token_reject），同一来访地址认错太多之后再认错的 429 too_many_attempts（tokenFails；认得出来的好令牌不受影响）。
//     认出来之后按白名单放行：在进处理函数之前，
//     "方法 路径模板"不在 tokenWhitelist 里的、令牌的范围不含它要的范围的，一律 403 token_not_allowed；范围含、本人此刻
//     的权限却够不着的 403 forbidden。公开接口（登录、健康检查）带着令牌也一样过这一关。
//   - 请求限速（limitWrites）：令牌的写请求按令牌分桶（容量、补充速度同会话的桶），按账号的桶和网页共用；令牌的读请求另有
//     按令牌的桶（tokenReads）。传一片照旧不算写请求。
//   - CSRF（checkCSRF）：只有令牌身份跳过（令牌不会被浏览器自动带上）。来源检查不变（命令行不带 Origin）。
//   - 请求日志多记 token_id。Authorization 头、令牌明文不进日志、审计、错误信息。

// tokenWhitelist 是个人访问令牌能打的接口：范围 → "方法 路径模板"（同 OpenAPI 文档里的写法）。范围包含的范围（uploads.write
// 含 uploads.read）能打的它也能打。空串那一组任何范围都行（token-info 只接令牌；命令行工具的版本与下载网页的会话也能用）。
// 名单外的一律 403 token_not_allowed。
//
// 这张表和接口登记处的标记（viaToken、tokenOnlyRule）必须一致，New 时核对（checkTokenWhitelist），对不上就起不来。
// 加范围：iam 里加一个范围，这里加一组，再给那几个接口的 rule 加 viaToken。
//
// 不进来的：一切要身份确认的操作、审批人的操作（批准、退回）、取文件的内容（工具不下载）、/api/auth/* 里除 token-info 以外
// 的（含令牌管理本身）、账务（流水的导出、结算期、到账、打款、结余、年终、预估）、拉取设置与立即拉取（会去打网易）、设定、
// 网易账号、通知渠道、账号与角色管理。流水只进按天、按组件的两个只读接口（b121：只有组件、平台、订单数、钻石数）。
var tokenWhitelist = map[string][]string{
	iam.ScopeUploadsRead: {
		"GET /api/submissions",
		"GET /api/submissions/options",
		"GET /api/submissions/form-config",
		"GET /api/submissions/{submission_id}",
		"GET /api/uploads/{upload_id}",
	},
	iam.ScopeUploadsWrite: {
		"POST /api/submissions",
		"PATCH /api/submissions/{submission_id}",
		"POST /api/submissions/{submission_id}/base/refresh",
		"POST /api/submissions/{submission_id}/uploads",
		"PUT /api/uploads/{upload_id}",
		"POST /api/uploads/{upload_id}/complete",
		"DELETE /api/uploads/{upload_id}",
		"DELETE /api/submissions/{submission_id}/files/{file_id}",
		"POST /api/submissions/{submission_id}/submit",
		"POST /api/submissions/{submission_id}/withdraw",
		// 只走提交人撤销自己的草稿、待审批、已退回这一支；审批人的那几支 403 token_not_allowed（见 cancelSubmission）。
		"POST /api/submissions/{submission_id}/cancel",
	},
	iam.ScopeIncomeRead: {
		"GET /api/flow/daily",
		"GET /api/flow/components",
	},
	"": {
		"GET /api/auth/token-info",
		"GET /api/client/latest",
		"GET /api/client/download/{name}",
	},
}

// noteTokenRoute 在登记接口时记下令牌能不能打它（s.op、rawRoute 调用）。
func (s *Server) noteTokenRoute(method, path string, r rule) {
	switch {
	case r.tokenOnly, r.tokenAny:
		s.tokenRoutes[method+" "+path] = ""
	case r.token != "":
		s.tokenRoutes[method+" "+path] = r.token
	}
}

// checkTokenWhitelist 核对接口登记处的标记和 tokenWhitelist 一致：表里的每一项都登记了、标的范围一样，标了的都在表里。
func (s *Server) checkTokenWhitelist() error {
	want := map[string]string{}
	for scope, routes := range tokenWhitelist {
		if scope != "" && !iam.KnownTokenScope(scope) {
			return fmt.Errorf("api: 令牌白名单里有未知的范围 %q", scope)
		}
		for _, r := range routes {
			if prev, dup := want[r]; dup {
				return fmt.Errorf("api: 令牌白名单里 %s 出现了两次（%q、%q）", r, prev, scope)
			}
			want[r] = scope
		}
	}
	var problems []string
	for r, scope := range want {
		got, ok := s.tokenRoutes[r]
		switch {
		case !ok:
			problems = append(problems, r+" 在白名单里，接口登记处没有标")
		case got != scope:
			problems = append(problems, fmt.Sprintf("%s 白名单里是 %q，登记处标的是 %q", r, scope, got))
		}
	}
	for r := range s.tokenRoutes {
		if _, ok := want[r]; !ok {
			problems = append(problems, r+" 登记处标了令牌能用，白名单里没有")
		}
	}
	if len(problems) > 0 {
		sort.Strings(problems)
		return errors.New("api: 令牌白名单和接口登记处对不上：" + strings.Join(problems, "；"))
	}
	return nil
}

// bearerToken 取出 Authorization: Bearer 后面的个人访问令牌（Bearer 不分大小写）。后面不是 arris_pat_ 开头的不算令牌
// （照没带处理），ok 为假。
func bearerToken(r *http.Request) (token string, ok bool) {
	scheme, value, found := strings.Cut(r.Header.Get("Authorization"), " ")
	if !found || !strings.EqualFold(scheme, "Bearer") {
		return "", false
	}
	value = strings.TrimSpace(value)
	return value, strings.HasPrefix(value, auth.AccessTokenPrefix)
}

// 认令牌失败的限次：先认令牌，认得出来的好令牌一律放行，不受这里影响；只对认不出来的按来访地址计数（IPv6 按 /64 合并，见
// tokenFailKey），15 分钟里认错 tokenFailBurst 次之后，再认错的回 429 too_many_attempts（带 retry_after，代替 401），桶里
// 约 45 秒补回一次。令牌是 256 位随机数，猜不中，按摘要查库是一次走索引的查询；这里挡的是拿乱写的令牌刷接口。
// 以前是"先看限次再认"，所有人经同一个来访地址进来时（中转只转 TCP、受信代理没带来访地址），没有任何凭据的人每 45 秒发一个
// 乱写的令牌就能让全体的好令牌一直 429（评审 r7 M1）。来访地址认不出来（空、或者是受信代理自己的地址）时不按地址挡，只在请求
// 日志里记 token_fail_untracked。只在内存里（重启清零），键的个数有上限（tokenLimiterKeys，超了丢最久没动的）。
const (
	tokenFailBurst  = 20
	tokenFailRefill = tokenFailBurst / (15 * 60.0) // 每秒
)

// tokenFailKey 是认错按哪个来访地址计数：IPv4 原样，IPv6 按 /64 合并（一个人手里通常是一整段 /64，逐个地址计数既挡不住、
// 又会把计数表撑大）。来访地址认不出来（空、不是 IP、或者是受信代理自己的地址）时 ok 为假：不按地址挡。
func tokenFailKey(st *requestState) (key string, ok bool) {
	if st.clientViaProxyOnly {
		return "", false
	}
	addr, err := netip.ParseAddr(st.client.IP)
	if err != nil {
		return "", false
	}
	addr = addr.Unmap()
	if addr.Is4() {
		return addr.String(), true
	}
	return netip.PrefixFrom(addr, 64).Masked().String(), true
}

// tokenLogin 是登录检查里带令牌的那一支（见文件开头）。
func (s *Server) tokenLogin(w http.ResponseWriter, r *http.Request, next http.Handler, token string) {
	ctx := r.Context()
	st := stateOf(ctx)
	if s.sessionToken(r) != "" {
		writeError(w, errAmbiguousCredentials())
		return
	}
	p, err := s.deps.IAM.AuthenticateToken(ctx, token, st.client)
	if err != nil {
		var rej *iam.TokenRejected
		if errors.As(err, &rej) {
			st.tokenReject = rej.Reason
			if key, ok := tokenFailKey(st); !ok {
				st.tokenFailUntracked = true
			} else if allowed, wait := s.tokenFails.take(key); !allowed {
				writeError(w, errTokenThrottled(wait))
				return
			}
		}
		writeError(w, toHTTPError(ctx, err))
		return
	}
	st.principal = p
	if err := s.tokenAllowed(r, p); err != nil {
		writeError(w, toHTTPError(ctx, err))
		return
	}
	next.ServeHTTP(w, r)
}

// tokenAllowed 按白名单判断凭令牌来的 p 能不能打这个请求（在路由之前）：路径不规整的、"方法 路径模板"不在白名单里的、令牌的
// 范围不含这个接口要的 403 token_not_allowed；范围含、本人此刻的权限够不着这个范围的 403 forbidden。
func (s *Server) tokenAllowed(r *http.Request, p *iam.Principal) error {
	if ep := r.URL.EscapedPath(); path.Clean(ep) != ep {
		return iam.ErrTokenNotAllowed()
	}
	_, pattern := s.apiMux.Handler(r) // HEAD 落在 GET 的模板上
	scope, ok := s.tokenRoutes[pattern]
	switch {
	case !ok:
		return iam.ErrTokenNotAllowed()
	case scope == "":
		return nil
	case !iam.ScopeCovered(p.TokenScopes, scope):
		return iam.ErrTokenNotAllowed()
	case !p.TokenEffective(scope):
		return apperr.Forbidden()
	}
	return nil
}

func errAmbiguousCredentials() *httpError {
	return newHTTPError(http.StatusBadRequest, "ambiguous_credentials", "不能同时带会话 Cookie 和访问令牌")
}

func errTokenThrottled(wait time.Duration) *httpError {
	e := newHTTPError(http.StatusTooManyRequests, "too_many_attempts", "访问令牌认证失败次数过多，请稍后再试")
	secs := max(int64((wait+time.Second-1)/time.Second), 1)
	e.RetryAfter = &secs
	return e
}
