package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/danielgtaylor/huma/v2"

	"arris/internal/apperr"
)

// addTestRoute 在组装好的服务上加一个只为测试用的接口（要求完整会话）。
func addTestRoute[I, O any](h *harness, method, path string, handler func(context.Context, *I) (*O, error)) {
	h.t.Helper()
	huma.Register(h.srv.api, h.srv.op(huma.Operation{Method: method, Path: path}, fullSession()), handler)
}

func TestUnknownErrorsBecomeA500WithoutDetails(t *testing.T) {
	h := newHarness(t)
	addTestRoute(h, http.MethodGet, "/api/test/boom", func(context.Context, *struct{}) (*body[okBody], error) {
		return nil, fmt.Errorf("查询流水: %w", errors.New("disk I/O error secret-xyz"))
	})
	c := h.loggedIn(h.makeUser("alice", userOpts{roles: []string{"viewer"}}))
	r := c.get("/api/test/boom")
	e := r.wantError(http.StatusInternalServerError, "internal")
	if e.Detail != "服务器内部错误" || strings.Contains(string(r.body), "secret-xyz") || strings.Contains(string(r.body), "disk") {
		t.Fatalf("500 响应不该带出内部错误：%s", r.body)
	}
	wantHeader(t, r, "Cache-Control", "no-store")
	logs := h.logs.String()
	if !strings.Contains(logs, "secret-xyz") || !strings.Contains(logs, "level=ERROR") || !strings.Contains(logs, "/api/test/boom") {
		t.Fatalf("内部错误应写进日志：%s", logs)
	}
}

func TestBusinessErrorsPassThroughUnchanged(t *testing.T) {
	h := newHarness(t)
	addTestRoute(h, http.MethodPost, "/api/test/conflict", func(context.Context, *struct{}) (*body[okBody], error) {
		return nil, fmt.Errorf("包了一层: %w", apperr.New(http.StatusConflict, "period_locked", "结算期已经定格，不能再改"))
	})
	addTestRoute(h, http.MethodGet, "/api/test/missing", func(context.Context, *struct{}) (*body[okBody], error) {
		return nil, apperr.NotFound("成员")
	})
	c := h.loggedIn(h.makeUser("alice", userOpts{roles: []string{"viewer"}}))
	e := c.post("/api/test/conflict", nil).wantError(http.StatusConflict, "period_locked")
	if e.Detail != "结算期已经定格，不能再改" {
		t.Fatalf("文案：%s", e.Detail)
	}
	if e := c.get("/api/test/missing").wantError(http.StatusNotFound, "not_found"); e.Detail != "成员不存在" {
		t.Fatalf("文案：%s", e.Detail)
	}
	if strings.Contains(h.logs.String(), "level=ERROR") {
		t.Fatalf("业务错误不是服务器错误：%s", h.logs.String())
	}
}

func TestPanicsBecomeA500(t *testing.T) {
	h := newHarness(t)
	addTestRoute(h, http.MethodGet, "/api/test/panic", func(context.Context, *struct{}) (*body[okBody], error) {
		panic("nil map secret-panic")
	})
	c := h.loggedIn(h.makeUser("alice", userOpts{roles: []string{"viewer"}}))
	r := c.get("/api/test/panic")
	r.wantError(http.StatusInternalServerError, "internal")
	if strings.Contains(string(r.body), "secret-panic") {
		t.Fatalf("响应：%s", r.body)
	}
	wantHeader(t, r, "X-Robots-Tag", "noindex, nofollow") // panic 之后的响应也带着安全头
	if logs := h.logs.String(); !strings.Contains(logs, "secret-panic") || !strings.Contains(logs, "goroutine") {
		t.Fatalf("panic 和调用栈应写进日志：%s", logs)
	}
	// 服务还活着。
	c.get("/api/auth/me").wantStatus(http.StatusOK)
}

// Huma 自带的参数校验（默认 422、RFC 7807）统一成 400 invalid_input，不回显参数值（里面可能有密码）。
func TestValidationErrorsAreUnified(t *testing.T) {
	h := newHarness(t)
	c := h.client()
	for _, tc := range []struct {
		body       string
		wantDetail string
	}{
		{`{"username": 1, "password": "hunter2-secret"}`, "请求参数不正确：用户名（body.username）"},
		{`{"username": "a"}`, "请求参数不正确：密码（body.password）"},
		{`{}`, "请求参数不正确：密码（body.password）、用户名（body.username）"},
		{`{"username": "a", "password": "hunter2-secret", "extra": 1}`, "请求参数不正确：多余的字段（body.extra）"},
		{`{"username": "a", "password": "hunter2-secret`, "请求参数不正确：请求内容（body）"},
		{`{"username": "a", "username": "b", "password": "hunter2-secret"}`, "请求参数不正确：请求内容（body）"},
		{`["hunter2-secret"]`, "请求参数不正确：请求内容（body）"},
		{``, "缺少请求内容"},
	} {
		var b any
		if tc.body != "" {
			b = tc.body
		}
		r := c.post("/api/auth/login", b)
		e := r.wantError(http.StatusBadRequest, "invalid_input")
		if !strings.HasPrefix(e.Detail, tc.wantDetail) {
			t.Fatalf("%s：%s", tc.body, e.Detail)
		}
		var raw map[string]any
		_ = json.Unmarshal(r.body, &raw)
		if strings.Contains(string(r.body), "hunter2") || raw["errors"] != nil || raw["title"] != nil {
			t.Fatalf("%s：%s", tc.body, r.body)
		}
	}
	if strings.Contains(h.logs.String(), "hunter2") {
		t.Fatal("请求体不能写进日志")
	}
	// 内容类型不对：415。
	c.post("/api/auth/login", `{"username": "a", "password": "b"}`, func(r *http.Request) {
		r.Header.Set("Content-Type", "text/plain")
	}).wantError(http.StatusUnsupportedMediaType, "unsupported_media_type")
}

func TestOversizedBodiesAreRejected(t *testing.T) {
	h := newHarness(t)
	big := `{"username": "a", "password": "` + strings.Repeat("x", maxBodyBytes) + `"}`
	h.client().post("/api/auth/login", big).wantError(http.StatusRequestEntityTooLarge, "body_too_large")
}

func TestUncleanAPIPathsAreNotFound(t *testing.T) {
	h := newHarness(t)
	c := h.loggedIn(h.makeUser("alice", userOpts{roles: []string{"viewer"}}))
	for _, path := range []string{"/api//auth/me", "/api/auth/./me", "/api/x/../auth/me", "/api/auth/me/", "/api%2Fauth%2Fme"} {
		c.get(path).wantError(http.StatusNotFound, "not_found")
	}
	// 编码过的普通字符照常路由（ServeMux 逐段解码后匹配）。
	c.get("/api/auth/%6De").wantStatus(http.StatusOK)
}

// 按路由覆盖默认响应头：处理函数自己设置的 CSP、X-Frame-Options 不被覆盖，其余安全头照常补上。
func TestRoutesCanOverrideSecurityHeaders(t *testing.T) {
	h := newHarness(t)
	const pageCSP = "default-src 'none'; frame-ancestors 'self'; sandbox allow-scripts"
	addTestRoute(h, http.MethodGet, "/api/test/page", func(context.Context, *struct{}) (*htmlOut, error) {
		return &htmlOut{ContentType: "text/html; charset=utf-8", CSP: pageCSP, FrameOptions: "SAMEORIGIN", Body: []byte("<p>hi</p>")}, nil
	})
	o := h.srv.op(huma.Operation{Method: http.MethodGet, Path: "/api/test/static"}, fullSession())
	o.Middlewares = append(o.Middlewares, overrideHeaders(map[string]string{"X-Frame-Options": "SAMEORIGIN"}))
	huma.Register(h.srv.api, o, func(context.Context, *struct{}) (*body[okBody], error) { return okResponse(), nil })

	c := h.loggedIn(h.makeUser("alice", userOpts{roles: []string{"viewer"}}))
	r := c.get("/api/test/page")
	r.wantStatus(http.StatusOK)
	if string(r.body) != "<p>hi</p>" {
		t.Fatalf("响应体：%s", r.body)
	}
	wantHeader(t, r, "Content-Security-Policy", pageCSP)
	wantHeader(t, r, "X-Frame-Options", "SAMEORIGIN")
	wantHeader(t, r, "Content-Type", "text/html; charset=utf-8")
	wantHeader(t, r, "Cache-Control", "no-store")
	wantHeader(t, r, "X-Content-Type-Options", "nosniff")
	wantHeader(t, r, "X-Robots-Tag", "noindex, nofollow")

	r = c.get("/api/test/static")
	wantHeader(t, r, "X-Frame-Options", "SAMEORIGIN")
	wantHeader(t, r, "Content-Security-Policy", defaultCSP)
	// 别的接口不受影响。
	wantHeader(t, c.get("/api/auth/me"), "X-Frame-Options", "DENY")
}

func TestOpenAPIOnlyWhenDocsAreEnabled(t *testing.T) {
	h := newHarness(t)
	c := h.loggedIn(h.makeUser("alice", userOpts{roles: []string{"viewer"}}))
	c.get("/api/openapi.json").wantError(http.StatusNotFound, "not_found")

	h = newHarness(t, withConfig(func(c *configT) { c.EnableDocs = true }))
	h.client().get("/api/openapi.json").wantError(http.StatusUnauthorized, "not_authenticated")
	// 第 10 条：受限会话（还没改初始密码）不给文档。
	h.loggedIn(h.makeUser("temp", userOpts{roles: []string{"viewer"}, mustChange: true})).
		get("/api/openapi.json").wantError(http.StatusForbidden, "password_change_required")
	c = h.loggedIn(h.makeUser("alice", userOpts{roles: []string{"viewer"}}))
	r := c.get("/api/openapi.json")
	r.wantStatus(http.StatusOK)
	var doc struct {
		OpenAPI string                    `json:"openapi"`
		Paths   map[string]map[string]any `json:"paths"`
		Comps   struct {
			Schemas map[string]struct {
				Properties map[string]any `json:"properties"`
			} `json:"schemas"`
		} `json:"components"`
	}
	r.decode(&doc)
	if doc.OpenAPI != "3.1.0" || doc.Paths["/api/auth/login"]["post"] == nil || doc.Paths["/api/admin/users/{user_id}"]["patch"] == nil {
		t.Fatalf("OpenAPI：%s", r.body[:200])
	}
	if doc.Paths["/api/health"] != nil {
		t.Fatal("健康检查不进文档")
	}
	if p := doc.Comps.Schemas["HttpError"].Properties; len(p) != 8 || p["code"] == nil || p["detail"] == nil || p["retry_after"] == nil ||
		p["current"] == nil || p["confirm"] == nil || p["received"] == nil || p["index"] == nil || p["reasons"] == nil {
		t.Fatalf("错误的 schema：%v", p)
	}
	if doc.Comps.Schemas["IamMe"].Properties["csrf_token"] == nil {
		t.Fatalf("iam.Me 的 schema 名字应带包名：%v", doc.Comps.Schemas)
	}
	// 没有文档界面，也没有 Huma 默认的那几个地址。
	for _, path := range []string{"/api/docs", "/api/openapi.yaml", "/docs", "/openapi.json", "/schemas/IamMe.json"} {
		if r := c.get(path); r.status == http.StatusOK && strings.Contains(string(r.body), "openapi") {
			t.Fatalf("%s 不该提供：%s", path, r.body)
		}
	}
}

// Huma 默认会往响应里加 $schema 字段和 Link 头，这里关掉了。
func TestResponsesCarryNoSchemaLinks(t *testing.T) {
	h := newHarness(t)
	c := h.loggedIn(h.makeUser("alice", userOpts{roles: []string{"viewer"}}))
	r := c.get("/api/auth/me")
	if strings.Contains(string(r.body), "$schema") || r.header.Get("Link") != "" {
		t.Fatalf("响应：%v %s", r.header, r.body)
	}
	wantHeader(t, r, "Content-Type", "application/json")
}

// 参数错误的说明：认得的参数写成"中文说法（位置）"，按最后一段的名字认（数组下标去掉），不论在 body、query 还是
// path 里；不认得的只写位置；最多列 5 个。界面靠说明里的位置把错误落到对应的框上，所以位置一定在。
func TestParamText(t *testing.T) {
	for loc, want := range map[string]string{
		"body.amount_fen":               "税前金额（body.amount_fen）",
		"body.entries[0].ratio_bps":     "比例（body.entries[0].ratio_bps）",
		"body.entries[1]":               "成员与比例（body.entries[1]）",
		"query.from":                    "开始日期（query.from）",
		"query.limit":                   "每页条数（query.limit）",
		"path.member_id":                "成员（path.member_id）",
		"body":                          "请求内容（body）",
		"body.something_new":            "body.something_new",
		"body.default_interval_minutes": "默认拉取间隔（body.default_interval_minutes）",
	} {
		if got := paramText(loc); got != want {
			t.Errorf("%s：%s, want %s", loc, got, want)
		}
	}
	// 查询参数、路径参数一样（Huma 校验的，和接口自己查的）。
	h := newHarness(t)
	c := h.loggedIn(h.makeUser("viewer", userOpts{roles: []string{"viewer"}}))
	for target, want := range map[string]string{
		"/api/payments?limit=0":                       "请求参数不正确：每页条数（query.limit）",
		"/api/payments?from=2026-1-1":                 "请求参数不正确：开始日期（query.from）",
		"/api/members/abc":                            "请求参数不正确：成员（path.member_id）",
		"/api/flow/daily?from=2026-01-01&to=2026-1-2": "请求参数不正确：结束日期（query.to）",
	} {
		if got := c.get(target).wantError(http.StatusBadRequest, "invalid_input"); got.Detail != want {
			t.Errorf("%s：%s, want %s", target, got.Detail, want)
		}
	}
}
