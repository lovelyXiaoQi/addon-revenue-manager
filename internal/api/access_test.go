package api

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/danielgtaylor/huma/v2"

	"arris/internal/iam"
	"arris/internal/perm"
)

func TestOperationsWithUnknownNodesPanicAtRegistration(t *testing.T) {
	h := newHarness(t)
	for name, r := range map[string]rule{
		"拼错的节点":       need("admin.user"),
		"任一里拼错":       needAny("admin.users", "admin.rolez"),
		"不是节点族":       needScope("members.view"),
		"把 .own 当节点族": needScope("payments.view.own"),
	} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("%s：应在登记时 panic", name)
				}
			}()
			h.srv.op(huma.Operation{Method: http.MethodGet, Path: "/api/test/x"}, r)
		}()
	}
	func() {
		defer func() {
			if recover() == nil {
				t.Error("公开接口的路径不能带参数")
			}
		}()
		h.srv.op(huma.Operation{Method: http.MethodGet, Path: "/api/test/{id}"}, public())
	}()
}

func TestOperationDefaults(t *testing.T) {
	h := newHarness(t)
	o := h.srv.op(huma.Operation{Method: http.MethodPost, Path: "/api/admin/users/{user_id}/unlock", Description: "说明"}, need("admin.users"))
	if o.OperationID != "post-admin-users-user_id-unlock" || !strings.HasPrefix(o.Description, "说明\n\n需要权限：admin.users") ||
		len(o.Middlewares) != 1 {
		t.Fatalf("操作：%q %q %d", o.OperationID, o.Description, len(o.Middlewares))
	}
	// 退出登录也"公开"：会话失效时也能成功退出（带着有效会话时照常加载、要过 CSRF 检查）。
	if h.srv.public["GET /api/health"] != true || h.srv.public["HEAD /api/health"] != true ||
		h.srv.public["POST /api/auth/login"] != true || h.srv.public["POST /api/auth/logout"] != true ||
		len(h.srv.public) != 4 || !h.srv.optional["POST /api/auth/logout"] || len(h.srv.optional) != 1 {
		t.Fatalf("公开接口：%v %v", h.srv.public, h.srv.optional)
	}
}

// needScope 和 scopeOf：只有 .own 的人只看与自己成员身份相关的数据，没绑定成员时什么都看不到。
func TestDataScope(t *testing.T) {
	h := newHarness(t)
	addTestRoute(h, http.MethodGet, "/api/test/scope", func(ctx context.Context, _ *struct{}) (*body[dataScope], error) {
		return respond(scopeOf(ctx, "payments.view")), nil
	})
	huma.Register(h.srv.api, h.srv.op(huma.Operation{Method: http.MethodGet, Path: "/api/test/scoped"},
		needScope("payments.view", "balance.view")), func(ctx context.Context, _ *struct{}) (*body[okBody], error) {
		return okResponse(), nil
	})
	type scopeJSON struct {
		All      bool
		MemberID *int64
	}
	get := func(u *testUser) (scopeJSON, *client) {
		c := h.loggedIn(u)
		var s scopeJSON
		c.get("/api/test/scope").wantStatus(http.StatusOK).decode(&s)
		return s, c
	}

	s, c := get(h.makeUser("viewer", userOpts{roles: []string{"viewer"}, member: memberFrank}))
	if !s.All {
		t.Fatalf(".all：%+v", s)
	}
	c.get("/api/test/scoped").wantStatus(http.StatusOK)

	s, c = get(h.makeUser("member", userOpts{roles: []string{"member"}, member: memberWalter}))
	if s.All || s.MemberID == nil || *s.MemberID != memberWalter {
		t.Fatalf(".own：%+v", s)
	}
	c.get("/api/test/scoped").wantStatus(http.StatusOK)

	s, c = get(h.makeUser("unbound", userOpts{roles: []string{"member"}}))
	if s.All || s.MemberID != nil {
		t.Fatalf("没绑定成员：%+v", s)
	}
	c.get("/api/test/scoped").wantStatus(http.StatusOK)

	// 访客只有 income.view.own：两个节点族都没有，403。
	_, c = get(h.makeUser("visitor", userOpts{roles: []string{"visitor"}}))
	c.get("/api/test/scoped").wantError(http.StatusForbidden, "forbidden")

	own := dataScope{MemberID: ptr(memberWalter)}
	if !own.Sees(memberWalter) || own.Sees(memberFrank) || (dataScope{}).Sees(memberFrank) || !(dataScope{All: true}).Sees(memberSM) {
		t.Fatal("Sees")
	}
}

func TestRuleCheck(t *testing.T) {
	full := &iam.Principal{Perms: perm.Resolve([]string{"members.view", "payments.view.own"})}
	restricted := &iam.Principal{Perms: perm.All(), MustChangePassword: true}
	needs2FA := &iam.Principal{Perms: perm.All()}
	for _, tc := range []struct {
		r    rule
		p    *iam.Principal
		code string
	}{
		{signedIn(), restricted, ""},
		{signedIn(), needs2FA, ""},
		{fullSession(), restricted, "password_change_required"},
		{fullSession(), needs2FA, "totp_setup_required"},
		{fullSession(), full, ""},
		{need("members.view"), full, ""},
		{need("members.view", "members.manage"), full, "forbidden"},
		{needAny("members.manage", "members.view"), full, ""},
		{needAny("members.manage", "items.view"), full, "forbidden"},
		{needScope("payments.view"), full, ""},
		{needScope("balance.view"), full, "forbidden"},
		{need("members.view"), restricted, "password_change_required"},
	} {
		err := tc.r.check(tc.p)
		got := ""
		if err != nil {
			got = toHTTPError(context.Background(), err).Code
		}
		if got != tc.code {
			t.Errorf("%+v：%q, want %q", tc.r, got, tc.code)
		}
	}
}
