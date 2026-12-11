package api

import (
	"net/http"
	"regexp"
	"sort"
	"testing"

	"github.com/danielgtaylor/huma/v2"
)

// 两条全量的权限检查。接口清单取自 OpenAPI 文档，所以以后加的接口自动纳入检查：
// 新接口要么声明了权限节点（need / needAny / needScope），要么得在下面的 openToAnyAccount 里写明理由。

// openToAnyAccount 是任何登录账号都能用的接口（不需要权限节点）。
var openToAnyAccount = map[string]bool{
	// 团队名称和图标（b150）：登录了就能取，不要求权限节点。
	"GET /api/brand":                         true,
	"GET /api/brand/icon":                    true,
	"POST /api/auth/logout":                  true,
	"GET /api/auth/me":                       true,
	"POST /api/auth/password":                true,
	"POST /api/auth/totp/setup":              true,
	"POST /api/auth/totp/enable":             true,
	"POST /api/auth/totp/disable":            true,
	"POST /api/auth/totp/recovery-codes":     true,
	"POST /api/auth/reauth":                  true,
	"GET /api/auth/sessions":                 true,
	"POST /api/auth/sessions/revoke-others":  true,
	"DELETE /api/auth/sessions/{session_id}": true,
	// 总览要显示"每多少分钟拉取一次"，间隔不是敏感信息。
	"GET /api/sync/settings": true,
	// 待处理事项：每一类只在调用者有处理它的权限时出现，一个权限都没有就是空列表（见 overview_test.go）。
	"GET /api/overview/todos": true,
	// 本人的 QQ 绑定：只操作自己的；群里的查询照样按账号此刻的权限回答，没有权限节点的人绑上了也什么都查不到（见 qq_test.go）。
	"GET /api/auth/qq-bindings":                 true,
	"POST /api/auth/qq-bindings/code":           true,
	"DELETE /api/auth/qq-bindings/{binding_id}": true,
	// 本人的访问令牌：只管自己的；新建时范围要本人此刻够得着（没有上传权限的人什么范围都建不了，见 tokens_test.go），列表、
	// 吊销要留给权限被撤掉的人收拾自己的令牌。
	"GET /api/auth/tokens":                    true,
	"POST /api/auth/tokens":                   true,
	"POST /api/auth/tokens/{token_id}/revoke": true,
	// 平台带的命令行工具：登录的人都能下载（arrisctl 本身不给任何权限，凭令牌做什么照样按本人此刻的权限）。
	"GET /api/client/latest":          true,
	"GET /api/client/download/{name}": true,
}

type route struct{ method, path string }

// apiRoutes 列出 OpenAPI 文档里的全部接口（隐藏的健康检查不在其中）。
func apiRoutes(api huma.API) []route {
	var out []route
	for path, item := range api.OpenAPI().Paths {
		for method, op := range map[string]*huma.Operation{
			http.MethodGet: item.Get, http.MethodPost: item.Post, http.MethodPut: item.Put,
			http.MethodPatch: item.Patch, http.MethodDelete: item.Delete,
		} {
			if op != nil {
				out = append(out, route{method, path})
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].path+out[i].method < out[j].path+out[j].method })
	return out
}

var pathParam = regexp.MustCompile(`\{[^}]+\}`)

func concrete(path string) string { return pathParam.ReplaceAllString(path, "2026") }

func TestRouteInventoryIsComplete(t *testing.T) {
	h := newHarness(t)
	routes := map[route]bool{}
	for _, r := range apiRoutes(h.srv.api) {
		routes[r] = true
	}
	for _, want := range []route{
		{"POST", "/api/auth/login"}, {"PATCH", "/api/admin/users/{user_id}"}, {"DELETE", "/api/auth/sessions/{session_id}"},
		{"GET", "/api/admin/audit"}, {"GET", "/api/auth/permission-nodes"},
		{"PATCH", "/api/members/{member_id}"}, {"PATCH", "/api/components/{component_id}/platforms/{platform}"},
		{"DELETE", "/api/components/{component_id}/shares/{set_id}"}, {"GET", "/api/flow/export"}, {"PUT", "/api/sync/settings"},
		{"GET", "/api/periods/{period_id}/events"}, {"PUT", "/api/periods/{period_id}/accounts/{account_id}/{platform}"},
		{"DELETE", "/api/payments/{payment_id}"}, {"GET", "/api/balances"}, {"GET", "/api/settlements/{year}"},
		{"GET", "/api/overview/todos"},
		{"GET", "/api/netease/accounts"}, {"POST", "/api/netease/accounts"}, {"PATCH", "/api/netease/accounts/{account_id}"},
		{"POST", "/api/netease/accounts/{account_id}/login"}, {"POST", "/api/netease/accounts/{account_id}/relogin"},
		{"POST", "/api/netease/challenges/{challenge_id}"}, {"GET", "/api/netease/challenges/{challenge_id}/frame"},
		{"PUT", "/api/netease/accounts/{account_id}/cookie"}, {"DELETE", "/api/netease/accounts/{account_id}/credentials"},
		{"POST", "/api/netease/accounts/{account_id}/check"},
		{"POST", "/api/components/{component_id}/sync"}, {"POST", "/api/sync/run"}, {"POST", "/api/periods/{period_id}/sync"},
		{"POST", "/api/sync/accounts/{account_id}/listings"}, {"GET", "/api/sync/jobs"},
		{"GET", "/api/members/{member_id}"}, {"GET", "/api/years"},
		{"GET", "/api/auth/qq-bindings"}, {"POST", "/api/auth/qq-bindings/code"}, {"DELETE", "/api/auth/qq-bindings/{binding_id}"},
	} {
		if !routes[want] {
			t.Fatalf("缺少 %v", want)
		}
	}
	if len(routes) < 24 {
		t.Fatalf("接口太少：%d", len(routes))
	}
	for key := range openToAnyAccount {
		found := false
		for r := range routes {
			found = found || r.method+" "+r.path == key
		}
		if !found {
			t.Fatalf("openToAnyAccount 里的 %s 不存在", key)
		}
	}
}

// test_every_route_requires_login
func TestEveryRouteRequiresLogin(t *testing.T) {
	h := newHarness(t)
	c := h.client()
	for _, r := range apiRoutes(h.srv.api) {
		res := c.do(r.method, concrete(r.path), nil)
		if r.method == http.MethodPost && r.path == "/api/auth/login" {
			res.wantError(http.StatusBadRequest, "invalid_input")
			continue
		}
		if r.method == http.MethodPost && r.path == "/api/auth/logout" {
			// 退出登录幂等：没有会话也回答成功并清 Cookie，不透露别的（见 TestLogoutIsIdempotent）。
			res.wantStatus(http.StatusOK)
			continue
		}
		if res.status != http.StatusUnauthorized {
			t.Errorf("%s %s 没登录也能进：%d %s", r.method, r.path, res.status, res.body)
		}
	}
}

// test_an_account_without_nodes_is_denied_everything_else：没有任何权限节点的完整会话，
// 除了 openToAnyAccount 里的接口，一律 403（在校验参数之前，所以随便什么请求体都一样）。
func TestAnAccountWithoutNodesIsDeniedEverythingElse(t *testing.T) {
	h := newHarness(t)
	c := h.loggedIn(h.makeUser("nobody", userOpts{}))
	for _, r := range apiRoutes(h.srv.api) {
		key := r.method + " " + r.path
		if openToAnyAccount[key] || key == "POST /api/auth/login" {
			continue
		}
		res := c.do(r.method, concrete(r.path), "{}")
		if res.status != http.StatusForbidden {
			t.Errorf("%s 没有权限节点也能进：%d %s", key, res.status, res.body)
		}
	}
}
