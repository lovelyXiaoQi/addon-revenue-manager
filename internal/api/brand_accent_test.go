package api

import (
	"net/http"
	"strings"
	"testing"
)

// b160：界面主色。GET /api/brand 多回 accent（没设过是 ""，受限会话也能读）；PUT /api/brand/accent 要 settings.brand：
// 没有的 403、没登录 401、令牌 403 token_not_allowed；"" 和 #RRGGBB（大小写都收，存成小写）收，三位的、没有 # 的、不是十六进制的、
// 带空白的 400 invalid_input，说明里是"主色（body.accent）"。回答同 GET /api/brand，名称和图标不受影响。审计 {from, to}，
// 和现在一样时不写。
func TestBrandAccent(t *testing.T) {
	e := newAdminEnv(t)
	fresh := e.loggedIn(e.makeUser("fresh", userOpts{roles: []string{"viewer"}, mustChange: true}))
	raw := map[string]any{}
	fresh.get("/api/brand").wantStatus(http.StatusOK).decode(&raw)
	if a, ok := raw["accent"]; !ok || a != "" || len(raw) != 3 {
		t.Fatalf("没设过：%v", raw)
	}
	put := func(c *client, accent any) *response {
		t.Helper()
		return c.do(http.MethodPut, "/api/brand/accent", map[string]any{"accent": accent})
	}

	viewer := e.loggedIn(e.makeUser("viewer", userOpts{roles: []string{"viewer"}}))
	put(viewer, "#b04aa6").wantError(http.StatusForbidden, "forbidden")
	put(fresh, "#b04aa6").wantError(http.StatusForbidden, "password_change_required")
	put(e.client(), "#b04aa6").wantError(http.StatusUnauthorized, "not_authenticated")
	secret, _ := e.issueToken(e.admin, "上传", "uploads.write")
	put(e.bearer(secret), "#b04aa6").wantError(http.StatusForbidden, "token_not_allowed")
	e.makeRole("门面", "settings.brand")
	du := e.makeUser("designer", userOpts{roles: []string{"门面"}, totp: true})
	designer := e.loggedIn(du)

	e.c.do(http.MethodPut, "/api/brand", map[string]string{"name": "星河工作室"}).wantStatus(http.StatusOK)
	before := e.c.brand()
	var v brandView
	put(designer, "#B04AA6").wantStatus(http.StatusOK).decode(&v)
	if v.Accent != "#b04aa6" || v.Name != "星河工作室" || v.IconVersion != before.IconVersion || fresh.brand() != v {
		t.Fatalf("存成小写，名称、图标不变：%+v", v)
	}
	e.wantAudit(du, "settings.brand_accent_updated", "", `{"from":"","to":"#b04aa6"}`)

	for _, bad := range []any{"#abc", "abcdef", "#abcdeg", " #abcdef", "#abcdef ", "#abcdef\n", " ", "#abcdef00", "粉", "pink"} {
		eb := put(e.c, bad).wantError(http.StatusBadRequest, "invalid_input")
		if !strings.HasPrefix(eb.Detail, "请求参数不正确：主色（body.accent），") || !strings.Contains(eb.Detail, "# 加 6 位十六进制") {
			t.Errorf("%q：%s", bad, eb.Detail)
		}
	}
	put(e.c, 3).wantError(http.StatusBadRequest, "invalid_input")
	put(e.c, nil).wantError(http.StatusBadRequest, "invalid_input")
	e.c.do(http.MethodPut, "/api/brand/accent", map[string]any{}).wantError(http.StatusBadRequest, "invalid_input")
	if got := e.c.brand().Accent; got != "#b04aa6" {
		t.Fatalf("不合规的不改动：%q", got)
	}

	n := e.auditCount("settings.brand_accent_updated")
	put(e.c, "#b04aa6").wantStatus(http.StatusOK)
	put(e.c, "#B04AA6").wantStatus(http.StatusOK)
	if e.auditCount("settings.brand_accent_updated") != n {
		t.Fatal("和现在一样（大小写不同也算一样）时不写审计")
	}
	put(e.c, "#0EA5E9").wantStatus(http.StatusOK).decode(&v)
	e.wantAudit(e.admin, "settings.brand_accent_updated", "", `{"from":"#b04aa6","to":"#0ea5e9"}`)
	put(e.c, "").wantStatus(http.StatusOK).decode(&v)
	if v.Accent != "" || e.c.brand().Accent != "" {
		t.Fatalf("回到默认：%+v", v)
	}
	e.wantAudit(e.admin, "settings.brand_accent_updated", "", `{"from":"#0ea5e9","to":""}`)
	put(e.c, "").wantStatus(http.StatusOK)
	if e.auditCount("settings.brand_accent_updated") != n+2 {
		t.Fatal("已经是默认时再恢复默认，不写审计")
	}

	// 改名称、换图标、删图标不动主色。
	put(e.c, "#0ea5e9").wantStatus(http.StatusOK)
	e.c.do(http.MethodPut, "/api/brand", map[string]string{"name": "银河"}).wantStatus(http.StatusOK).decode(&v)
	if v.Accent != "#0ea5e9" {
		t.Fatalf("改名称：%+v", v)
	}
	e.c.putIcon(brandPNG(t, 32, 32), "image/png").wantStatus(http.StatusOK).decode(&v)
	if v.Accent != "#0ea5e9" {
		t.Fatalf("换图标：%+v", v)
	}
	e.c.delete("/api/brand/icon").wantStatus(http.StatusOK).decode(&v)
	if v.Accent != "#0ea5e9" || fresh.brand().Accent != "#0ea5e9" {
		t.Fatalf("删图标：%+v", v)
	}
}
