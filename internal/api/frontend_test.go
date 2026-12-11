package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
)

// testDist 是一个自己造的小构建目录，结构与 Vite 的产物相同：登录页入口依赖 login.js、共享块、
// 样式、字体和一个按需加载的块；应用入口有自己的脚本、样式和页面块；favicon 和 theme.js 是固定名字的文件。
func testDist() fstest.MapFS {
	file := func(s string) *fstest.MapFile { return &fstest.MapFile{Data: []byte(s)} }
	return fstest.MapFS{
		"index.html": file("APP-INDEX"),
		"login.html": file("LOGIN-PAGE"),
		".vite/manifest.json": file(`{
			"login.html": {"file": "assets/login.js", "src": "login.html", "isEntry": true,
				"imports": ["_shared.js"], "css": ["assets/login.css"], "assets": ["assets/font.woff2"],
				"dynamicImports": ["src/login/lazy.tsx"]},
			"src/login/lazy.tsx": {"file": "assets/login-lazy.js", "isDynamicEntry": true},
			"_shared.js": {"file": "assets/shared.js"},
			"index.html": {"file": "assets/app.js", "src": "index.html", "isEntry": true,
				"imports": ["_shared.js"], "css": ["assets/app.css"], "dynamicImports": ["src/pages/payments.tsx"]},
			"src/pages/payments.tsx": {"file": "assets/payments.js", "isDynamicEntry": true}
		}`),
		"assets/login.js":      file("LOGIN-JS"),
		"assets/login-lazy.js": file("LOGIN-LAZY-JS"),
		"assets/shared.js":     file("SHARED-JS"),
		"assets/login.css":     file("LOGIN-CSS"),
		"assets/font.woff2":    file("FONT"),
		"assets/app.js":        file("APP-JS"),
		"assets/app.css":       file("APP-CSS"),
		"assets/payments.js":   file("PAYMENTS-JS"),
		"favicon.png":          file("FAVICON"),
		"theme.js":             file("THEME-JS"),
	}
}

// 应用自己的文件：没登录时一个字节都不能给出去。
var appOnly = []string{"APP-INDEX", "APP-JS", "APP-CSS", "PAYMENTS-JS", "FAVICON", "THEME-JS", "manifest"}

func TestNewFrontendCollectsTheLoginPageClosure(t *testing.T) {
	f, err := NewFrontend(testDist(), func(*http.Request) bool { return false })
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for k := range f.pages.public {
		got = append(got, k)
	}
	slices.Sort(got)
	want := []string{"assets/font.woff2", "assets/login-lazy.js", "assets/login.css", "assets/login.js", "assets/shared.js"}
	if !slices.Equal(got, want) {
		t.Fatalf("公开文件 = %v, want %v", got, want)
	}
}

func TestNewFrontendRejectsIncompleteBuilds(t *testing.T) {
	for name, mutate := range map[string]func(fstest.MapFS){
		"缺 index.html": func(m fstest.MapFS) { delete(m, "index.html") },
		"缺 login.html": func(m fstest.MapFS) { delete(m, "login.html") },
		"缺清单":          func(m fstest.MapFS) { delete(m, ".vite/manifest.json") },
		"清单坏了":         func(m fstest.MapFS) { m[".vite/manifest.json"] = &fstest.MapFile{Data: []byte("{")} },
		"清单没有登录入口": func(m fstest.MapFS) {
			m[".vite/manifest.json"] = &fstest.MapFile{Data: []byte(`{"index.html": {"file": "assets/app.js"}}`)}
		},
	} {
		dist := testDist()
		mutate(dist)
		if _, err := NewFrontend(dist, func(*http.Request) bool { return false }); err == nil {
			t.Fatalf("%s：应该报错", name)
		}
	}
}

func TestVisitorOnlyGetsTheLoginPageAndItsFiles(t *testing.T) {
	h := newHarness(t, withFrontend(testDist()))
	c := h.client()

	for _, path := range []string{"/", "/payments", "/members/3", "/index.html", "/login.html", "/INDEX.HTML", "/no/such/file.js"} {
		r := c.get(path)
		r.wantStatus(http.StatusOK)
		if string(r.body) != "LOGIN-PAGE" {
			t.Fatalf("%s 应返回登录页：%s", path, r.body)
		}
		wantHeader(t, r, "Cache-Control", "no-store")
		wantHeader(t, r, "Content-Type", "text/html; charset=utf-8")
	}
	for path, want := range map[string]string{
		"/assets/login.js": "LOGIN-JS", "/assets/shared.js": "SHARED-JS", "/assets/login.css": "LOGIN-CSS",
		"/assets/font.woff2": "FONT", "/assets/login-lazy.js": "LOGIN-LAZY-JS",
	} {
		r := c.get(path)
		r.wantStatus(http.StatusOK)
		if string(r.body) != want {
			t.Fatalf("%s：%s", path, r.body)
		}
		wantHeader(t, r, "Cache-Control", "public, max-age=31536000, immutable")
	}
	wantHeader(t, c.get("/assets/login.js"), "Content-Type", "text/javascript; charset=utf-8")
	wantHeader(t, c.get("/assets/login.css"), "Content-Type", "text/css; charset=utf-8")
	wantHeader(t, c.get("/assets/font.woff2"), "Content-Type", "font/woff2")

	// 应用自己的文件存在，但没有会话时和不存在的地址一样只给登录页（以前回 404，看得出文件存在）。
	for _, path := range []string{"/assets/app.js", "/assets/app.css", "/assets/payments.js", "/favicon.png", "/theme.js"} {
		r := c.get(path)
		r.wantStatus(http.StatusOK)
		if string(r.body) != "LOGIN-PAGE" {
			t.Fatalf("%s 应返回登录页：%s", path, r.body)
		}
	}
	c.get("/.vite/manifest.json").wantStatus(http.StatusNotFound)
}

// 第 8 条：没有会话时，存在但不公开的文件和不存在的地址回应完全一样（状态、头、内容），从回应上分不出哪些文件存在。
func TestExistingAppFilesLookMissingWithoutASession(t *testing.T) {
	h := newHarness(t, withFrontend(testDist()))
	c := h.client()
	// 比较除 Date 以外的全部响应头。
	snapshot := func(path string) string {
		r := c.get(path)
		hdr := r.header.Clone()
		hdr.Del("Date")
		var b strings.Builder
		_ = hdr.Write(&b)
		return fmt.Sprintf("%d\n%s\n%s", r.status, b.String(), r.body)
	}
	for existing, missing := range map[string]string{
		"/assets/app.js":       "/assets/app-nope.js",
		"/assets/app.css":      "/assets/nope.css",
		"/assets/payments.js":  "/assets/payments-nope.js",
		"/favicon.png":         "/favicon-nope.png",
		"/theme.js":            "/theme-nope.js",
		"/.vite/manifest.json": "/.vite/nope.json",
	} {
		if got, want := snapshot(existing), snapshot(missing); got != want {
			t.Fatalf("%s 和 %s 的回应应完全一样：\n%s\n---\n%s", existing, missing, got, want)
		}
	}
	// HEAD 也一样。
	head := func(path string) string {
		r := c.do(http.MethodHead, path, nil)
		return fmt.Sprintf("%d %q %q %q", r.status, r.header.Get("Content-Type"), r.header.Get("Cache-Control"), r.header.Get("Content-Length"))
	}
	if got, want := head("/assets/app.js"), head("/assets/app-nope.js"); got != want {
		t.Fatalf("HEAD：%s ≠ %s", got, want)
	}
}

// 路径花样：..、编码过的斜杠和点、大小写、多余的斜杠、查询串、片段。结果只能是 404 或登录页。
func TestPathTricksDoNotLeakAppFiles(t *testing.T) {
	h := newHarness(t, withFrontend(testDist()))
	c := h.client()
	for _, path := range []string{
		"/assets/../assets/app.js", "/assets/./app.js", "/assets/login.js/../app.js", "/x/../../assets/app.js",
		"/assets%2Fapp.js", "/assets%2fapp.js", "/%61ssets/app.js", "/assets/%61pp.js",
		"/ASSETS/app.js", "/Assets/App.js", "/assets/APP.JS",
		"//assets//app.js", "///assets/app.js", "/assets//app.js",
		"/assets/app.js?x=1", "/assets/app.js?", "/assets/app.js#x", "/favicon.png?v=2",
		"/.vite/manifest.json", "/.vite%2Fmanifest.json", "/%2Evite/manifest.json", "/assets/../.vite/manifest.json",
		"/%2e%2e/%2e%2e/etc/passwd", "/..%2f..%2findex.html", "/assets/app.js%00", "/assets\\app.js",
		"/index.html/", "/Index.html", "/assets/app.js/",
	} {
		r := c.get(path)
		body := string(r.body)
		if r.status == http.StatusOK && body != "LOGIN-PAGE" {
			t.Fatalf("%s 返回了 %d：%s", path, r.status, body)
		}
		if r.status != http.StatusOK && r.status != http.StatusNotFound {
			t.Fatalf("%s 返回了 %d：%s", path, r.status, body)
		}
		for _, secret := range appOnly {
			if strings.Contains(body, secret) {
				t.Fatalf("%s 泄露了应用文件：%s", path, body)
			}
		}
	}
}

func TestLoggedInBrowserGetsTheApp(t *testing.T) {
	h := newHarness(t, withFrontend(testDist()))
	// 受限会话（还没改初始密码）也拿得到应用页：要改密码的页面就在应用里。
	c := h.loggedIn(h.makeUser("alice", userOpts{roles: []string{"viewer"}, mustChange: true}))

	for _, path := range []string{"/", "/payments", "/members/3", "/index.html", "/login.html", "/no/such/file.js"} {
		r := c.get(path)
		r.wantStatus(http.StatusOK)
		if string(r.body) != "APP-INDEX" {
			t.Fatalf("%s 应回退到 index.html：%s", path, r.body)
		}
		wantHeader(t, r, "Cache-Control", "no-store")
	}
	for path, want := range map[string]string{
		"/assets/app.js": "APP-JS", "/assets/payments.js": "PAYMENTS-JS", "/favicon.png": "FAVICON", "/theme.js": "THEME-JS",
	} {
		r := c.get(path)
		r.wantStatus(http.StatusOK)
		if string(r.body) != want {
			t.Fatalf("%s：%s", path, r.body)
		}
	}
	wantHeader(t, c.get("/assets/app.js"), "Cache-Control", "private, max-age=31536000, immutable")
	wantHeader(t, c.get("/favicon.png"), "Cache-Control", "private, max-age=3600")
	wantHeader(t, c.get("/assets/login.js"), "Cache-Control", "public, max-age=31536000, immutable")
	// 清单登录了也不给。
	c.get("/.vite/manifest.json").wantStatus(http.StatusNotFound)
	// /api 下的未知路径不回退到 index.html。
	c.get("/api/nope").wantError(http.StatusNotFound, "not_found")
	c.get("/api/unknown/deep/path").wantError(http.StatusNotFound, "not_found")
	c.get("//api/x").wantError(http.StatusNotFound, "not_found")
	// HEAD 只给头。
	r := c.do(http.MethodHead, "/", nil)
	r.wantStatus(http.StatusOK)
	if len(r.body) != 0 {
		t.Fatalf("HEAD 不该有响应体：%s", r.body)
	}
	// 前端只接受 GET 和 HEAD。
	r = c.do(http.MethodPost, "/payments", nil)
	r.wantStatus(http.StatusMethodNotAllowed)
	wantHeader(t, r, "Allow", "GET, HEAD")
}

// 浏览器带着失效的会话打开页面：给登录页，并清掉那个 Cookie。
func TestStaleSessionCookieIsClearedOnPageLoad(t *testing.T) {
	h := newHarness(t, withFrontend(testDist()))
	c := h.loggedIn(h.makeUser("alice", userOpts{roles: []string{"viewer"}}))
	token := c.token
	c.post("/api/auth/logout", nil).wantStatus(http.StatusOK)

	c.token = token
	r := c.get("/payments")
	if string(r.body) != "LOGIN-PAGE" {
		t.Fatalf("会话失效后应给登录页：%s", r.body)
	}
	ck := r.sessionCookie(h.cfg.SessionCookieName())
	if ck == nil || ck.MaxAge >= 0 || ck.Value != "" || !ck.Secure || !ck.HttpOnly || ck.Path != "/" {
		t.Fatalf("应清掉旧 Cookie：%v", r.header.Values("Set-Cookie"))
	}
	if c.token != "" {
		t.Fatal("浏览器应删掉旧 Cookie")
	}
	// 接口返回 401 时不清（见 cookie.go 的说明）。
	c.token = token
	r = c.get("/api/auth/me")
	r.wantError(http.StatusUnauthorized, "not_authenticated")
	if len(r.header.Values("Set-Cookie")) != 0 {
		t.Fatalf("401 不该带 Set-Cookie：%v", r.header.Values("Set-Cookie"))
	}

	// 停用的账号的会话同样无效。
	bob := h.makeUser("bob", userOpts{roles: []string{"viewer"}})
	cb := h.loggedIn(bob)
	if _, err := h.conn.Exec(`UPDATE users SET is_active = 0 WHERE id = ?`, bob.ID); err != nil {
		t.Fatal(err)
	}
	if body := string(cb.get("/").body); body != "LOGIN-PAGE" {
		t.Fatalf("停用账号应拿到登录页：%s", body)
	}
}

// 没有前端文件时（没构建前端的开发环境）只有接口。
func TestWithoutFrontendOnlyTheAPIIsServed(t *testing.T) {
	h := newHarness(t)
	h.client().get("/").wantStatus(http.StatusNotFound)
	h.client().get("/api/health").wantStatus(http.StatusOK)
}

// Frontend 单独使用时，/api 下的地址也不回退到页面。
func TestFrontendNeverServesAPIPaths(t *testing.T) {
	f, err := NewFrontend(testDist(), func(*http.Request) bool { return true })
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/api", "/api/x", "/api/../api/x"} {
		rec := httptest.NewRecorder()
		f.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusNotFound || strings.Contains(rec.Body.String(), "APP-INDEX") {
			t.Fatalf("%s：%d %s", path, rec.Code, rec.Body.String())
		}
	}
}

// 开发、联调模式（Live，ARRIS_FRONTEND_DIST）：每个请求从目录重新读页面和清单，重新构建之后不用重启；构建到一半读不全时用上一次
// 读全的。编译进程序的那份（不是 Live）只在创建时读一次。
func TestLiveFrontendRereadsPages(t *testing.T) {
	dist := testDist()
	get := func(f *Frontend, path string) string {
		rec := httptest.NewRecorder()
		f.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		return rec.Body.String()
	}
	live, err := NewFrontend(dist, func(*http.Request) bool { return true })
	if err != nil {
		t.Fatal(err)
	}
	live.Live = true
	fixed, err := NewFrontend(dist, func(*http.Request) bool { return true })
	if err != nil {
		t.Fatal(err)
	}
	dist["index.html"] = &fstest.MapFile{Data: []byte("APP-INDEX-2")}
	if got := get(live, "/payments"); got != "APP-INDEX-2" {
		t.Fatalf("Live：%q", got)
	}
	if got := get(fixed, "/payments"); got != "APP-INDEX" {
		t.Fatalf("内嵌：%q", got)
	}
	delete(dist, "login.html") // 构建到一半
	if got := get(live, "/payments"); got != "APP-INDEX-2" {
		t.Fatalf("读不全时用上一次的：%q", got)
	}
}
