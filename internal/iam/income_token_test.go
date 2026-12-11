package iam

import (
	"net/http"
	"reflect"
	"testing"
)

// b121：查询流水（income.read）。新建时本人要有 income.view.own、income.view.all 之一（够不着 403 forbidden）；凭令牌只借得到看
// 流水的节点（借不到上传的）；本人此刻失去 income.view.* 之后，这个范围当场失效（令牌还认得出，但 TokenEffective 为假、
// 此刻有效的范围里没有它）。
func TestIncomeReadToken(t *testing.T) {
	e := newEnv(t)
	member := e.makeUser("walter", userOpts{nodes: []string{"income.view.own", "uploads.submit"}, totp: true})
	p := e.principal(member)
	created, err := e.svc.CreateToken(e.ctx, p, CreateTokenInput{Name: "查流水", Scopes: []string{ScopeIncomeRead}})
	must(t, err)
	if !reflect.DeepEqual(created.Token.Scopes, []string{"income.read"}) || !reflect.DeepEqual(created.Token.EffectiveScopes, []string{"income.read"}) {
		t.Fatalf("新建：%+v", created.Token)
	}
	tp, err := e.svc.AuthenticateToken(e.ctx, created.Secret, Client{IP: testIP})
	must(t, err)
	if !tp.TokenEffective(ScopeIncomeRead) || tp.TokenEffective(ScopeUploadsRead) || !reflect.DeepEqual(tp.Perms.Keys(), []string{"income.view.own"}) {
		t.Fatalf("令牌身份：%+v %v", tp, tp.Perms.Keys())
	}

	// 够不着：只有上传权限的人不能建。
	uploader := e.makeUser("uploader", userOpts{nodes: []string{"uploads.submit"}, totp: true})
	_, err = e.svc.CreateToken(e.ctx, e.principal(uploader), CreateTokenInput{Name: "x", Scopes: []string{ScopeIncomeRead}})
	wantErr(t, err, http.StatusForbidden, "forbidden")

	// 本人失去 income.view.own：令牌还认得出，查询流水这个范围当场失效。
	if _, err := e.conn.Exec(`DELETE FROM user_permissions WHERE user_id = ? AND node = 'income.view.own'`, member.ID); err != nil {
		t.Fatal(err)
	}
	tp, err = e.svc.AuthenticateToken(e.ctx, created.Secret, Client{IP: testIP})
	must(t, err)
	if tp.TokenEffective(ScopeIncomeRead) || tp.Has("income.view.own") {
		t.Fatalf("失去权限之后：%+v", tp)
	}
	info, err := e.svc.TokenInfo(e.ctx, tp)
	must(t, err)
	if len(info.Token.EffectiveScopes) != 0 {
		t.Fatalf("此刻有效的范围：%v", info.Token.EffectiveScopes)
	}
}
