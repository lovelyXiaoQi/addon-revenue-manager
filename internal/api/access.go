package api

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	"github.com/danielgtaylor/huma/v2"

	"arris/internal/iam"
	"arris/internal/perm"
)

// rule 是一个接口的访问要求，登记接口时用 s.op(操作, 要求) 声明。
//
// 没登录的请求在路由之前就被统一拒绝（401，见 requireLogin），所以这里只管登录之后的事：
// 受限会话能不能用、要哪些权限节点。检查在解析和校验参数之前做，没权限的人只看到 403，看不到参数错误。
// 节点名在登记时用 perm.Known 校验，写错了启动（和测试）时就 panic。
type rule struct {
	public     bool
	optional   bool     // public 的一种：有有效会话就加载（写请求照样过 CSRF 检查），没有也放行
	restricted bool     // 受限会话（还没改初始密码或还没设置双因素身份认证）也能用
	all        []string // 要全部持有
	any        []string // 至少持有一个
	scopes     []string // 节点族，至少一个上有 .own 或 .all
	either     bool     // any 和 scopes 满足一样即可（needAnyOrScope）
	// token 是个人访问令牌能打这个接口要的范围（viaToken）；空 = 令牌不能用（403 token_not_allowed，见 tokens.go）。
	// 登记了的接口必须和 tokenWhitelist 那张表对得上（New 核对）。
	token string
	// tokenOnly：只接令牌，网页的会话 403 token_required（命令行的 whoami）。
	tokenOnly bool
	// tokenAny：网页的会话照常，个人访问令牌也能打、任何范围都行（命令行工具的下载，viaAnyToken）。
	tokenAny bool
}

// viaToken 声明个人访问令牌带着范围 scope 也能打这个接口（还要过原来的权限要求：令牌身份只借得到本人此刻的那几个节点）。
// 加了它的接口要同时登记进 tokenWhitelist。
func (r rule) viaToken(scope string) rule {
	r.token = scope
	return r
}

// viaAnyToken 声明个人访问令牌（任何范围）也能打这个接口，还要过原来的权限要求；网页的会话照常。要同时登记进 tokenWhitelist
// 的空串那一组。
func (r rule) viaAnyToken() rule {
	r.tokenAny = true
	return r
}

// tokenOnlyRule 只接个人访问令牌（任何范围都行），网页的会话 403 token_required。
func tokenOnlyRule() rule { return rule{tokenOnly: true} }

// public 不需要登录。只有登录和健康检查用它；路径里不能有参数（登录检查按"方法 路径"精确匹配放行）。
func public() rule { return rule{public: true} }

// optionalSession 不需要登录，但带着有效会话时照常加载它（principalOf 不为 nil，写请求要过 CSRF 检查）。
// 只有退出登录用它：会话已经失效时退出也要能"成功"。
func optionalSession() rule { return rule{public: true, optional: true} }

// signedIn 登录即可，受限会话也能用：登录后必须先做完的那几件事（退出、当前用户、改密码、绑定两步验证）。
func signedIn() rule { return rule{restricted: true} }

// fullSession 要求完整会话（改过初始密码、需要时已绑定两步验证），不要求具体的权限节点。
func fullSession() rule { return rule{} }

// need 要求完整会话，并持有全部 nodes。
func need(nodes ...string) rule { return rule{all: nodes} }

// needAny 要求完整会话，并持有 nodes 中至少一个。
func needAny(nodes ...string) rule { return rule{any: nodes} }

// needScope 要求完整会话，并在 bases（如 "payments.view"）中至少一个节点族上有 .own 或 .all。
// 具体能看哪些数据，在处理函数里用 scopeOf(ctx, base) 取。
func needScope(bases ...string) rule { return rule{scopes: bases} }

// needAnyOrScope 要求完整会话，并且持有 nodes 中至少一个，或者在 bases 中至少一个节点族上有 .own 或 .all。
// 能看哪一位、每一块给不给，在处理函数里按各自的权限判断（例如成员详情）。
func needAnyOrScope(nodes []string, bases ...string) rule {
	return rule{any: nodes, scopes: bases, either: true}
}

// check 按要求检查当前用户。Principal 的方法已经包含完整会话的检查。
func (r rule) check(p *iam.Principal) error {
	switch {
	case r.tokenOnly:
		if p.TokenID == 0 {
			return iam.ErrTokenRequired()
		}
		return nil
	case r.restricted:
		return nil
	case r.either:
		if err := p.RequireAny(r.any...); err == nil {
			return nil
		}
		return p.RequireScope(r.scopes...)
	case len(r.all) > 0:
		return p.Require(r.all...)
	case len(r.any) > 0:
		return p.RequireAny(r.any...)
	case len(r.scopes) > 0:
		return p.RequireScope(r.scopes...)
	}
	return p.RequireFullSession()
}

func (r rule) validate() error {
	if r.token != "" && !iam.KnownTokenScope(r.token) {
		return fmt.Errorf("未知的令牌范围 %q", r.token)
	}
	if (r.token != "" || r.tokenOnly || r.tokenAny) && (r.public || r.restricted) {
		return fmt.Errorf("公开接口、受限会话能用的接口不接令牌")
	}
	for _, n := range append(append([]string{}, r.all...), r.any...) {
		if !perm.Known(n) {
			return fmt.Errorf("未知的权限节点 %q", n)
		}
	}
	for _, b := range r.scopes {
		if !perm.Known(b+".own") || !perm.Known(b+".all") {
			return fmt.Errorf("%q 不是有 .own/.all 两档的节点族", b)
		}
	}
	return nil
}

// describe 写进 OpenAPI 文档的访问要求（个人访问令牌能用的另说明要哪个范围）。
func (r rule) describe() string {
	switch {
	case r.token != "":
		return r.describeAccess() + "个人访问令牌：要 " + r.token + " 范围。"
	case r.tokenAny:
		return r.describeAccess() + "个人访问令牌：任何范围都行。"
	}
	return r.describeAccess()
}

func (r rule) describeAccess() string {
	switch {
	case r.tokenOnly:
		return "只接个人访问令牌（Authorization: Bearer arris_pat_…，任何范围），网页的会话 403 token_required。"
	case r.optional:
		return "不需要登录；带着有效会话时按已登录处理（写请求要带 CSRF 令牌）。"
	case r.public:
		return "不需要登录。"
	case r.restricted:
		return "登录即可，受限会话也能用。"
	case r.either:
		return "需要以下任一权限：" + strings.Join(r.any, "、") + "；或者以下任一节点族的 .own 或 .all：" +
			strings.Join(r.scopes, "、") + "（.own 只看与自己成员身份相关的数据）。"
	case len(r.all) > 0:
		return "需要权限：" + strings.Join(r.all, "、") + "。"
	case len(r.any) > 0:
		return "需要以下任一权限：" + strings.Join(r.any, "、") + "。"
	case len(r.scopes) > 0:
		return "需要以下任一节点族的 .own 或 .all：" + strings.Join(r.scopes, "、") + "（.own 只看与自己成员身份相关的数据）。"
	}
	return "需要完整会话。"
}

// op 补全一个接口的定义并装上访问检查，返回值直接交给 huma.Register：
//
//	huma.Register(api, s.op(huma.Operation{
//		Method: http.MethodGet, Path: "/api/admin/users", Summary: "账号列表", Tags: []string{groupAdmin},
//	}, need("admin.users")), s.listUsers)
//
// OperationID 不填时按方法和路径生成；访问要求追加到文档说明里。
func (s *Server) op(o huma.Operation, r rule) huma.Operation {
	if err := r.validate(); err != nil {
		panic(fmt.Sprintf("api: 接口 %s %s: %v", o.Method, o.Path, err))
	}
	if o.OperationID == "" {
		o.OperationID = operationID(o.Method, o.Path)
	}
	if o.Description != "" {
		o.Description += "\n\n"
	}
	o.Description += r.describe()
	s.noteTokenRoute(o.Method, o.Path, r)
	if r.public {
		if strings.Contains(o.Path, "{") {
			panic(fmt.Sprintf("api: 公开接口的路径不能带参数：%s", o.Path))
		}
		s.public[o.Method+" "+o.Path] = true
		if o.Method == http.MethodGet {
			s.public[http.MethodHead+" "+o.Path] = true
		}
		if r.optional {
			s.optional[o.Method+" "+o.Path] = true
		}
		return o
	}
	o.Middlewares = append(o.Middlewares, func(ctx huma.Context, next func(huma.Context)) {
		p := principalOf(ctx.Context())
		if p == nil {
			// 只有把非公开接口挂到了公开路径上才会走到这里。
			writeHumaError(ctx, errNotLoggedIn())
			return
		}
		if err := r.check(p); err != nil {
			writeHumaError(ctx, err)
			return
		}
		next(ctx)
	})
	return o
}

// requireStepUp 要求发起请求的会话最近完成过身份确认（同 iam 里高危的管理操作，判断方式一样），没有时 403
// reauth_required。给不在 iam 里的高危操作用：网易账号的登录、重新登录、提交安全验证、导入 Cookie、清除凭据，
// 通知渠道的新建、删除和改接收地址、签名密钥、类别、启停。必须在第一次访问外部服务、任何写入之前调用：被要求确认时
// 什么都还没发生（只有中间件照常更新了会话的最近活动时间），前端确认之后把原请求原样重发不会有重复的副作用。
func (s *Server) requireStepUp(ctx context.Context) error {
	return s.deps.IAM.RequireStepUp(ctx, principalOf(ctx))
}

// operationID 由方法和路径生成，如 POST /api/admin/users/{user_id}/unlock → post-admin-users-user_id-unlock。
func operationID(method, path string) string {
	p := strings.TrimPrefix(path, "/api")
	p = strings.NewReplacer("{", "", "}", "").Replace(p)
	return strings.ToLower(method) + strings.ReplaceAll(p, "/", "-")
}
