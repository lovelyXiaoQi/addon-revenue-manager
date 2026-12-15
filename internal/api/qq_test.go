package api

import (
	"net/http"
	"strconv"
	"testing"
	"time"

	"arris/internal/qqcmd"
)

// 本人的 QQ 绑定：网页上生成码（只在这一次回复里给出），群里 @机器人 用它绑上，列出、解绑都只碰自己的；受限会话不能用；
// 生成码、绑定、解绑都写审计，审计里没有码。
func TestQQBindingEndpoints(t *testing.T) {
	h := newHarness(t)
	alice := h.makeUser("alice", userOpts{roles: []string{"member"}, member: memberFrank})
	bob := h.makeUser("bob", userOpts{roles: []string{"member"}, member: memberWalter})
	c := h.loggedIn(alice)

	var list []map[string]any
	c.get("/api/auth/qq-bindings").wantStatus(http.StatusOK).decode(&list)
	if len(list) != 0 {
		t.Fatalf("还没绑：%v", list)
	}
	var first, code struct {
		Code      string `json:"code"`
		ExpiresAt int64  `json:"expires_at"`
	}
	c.post("/api/auth/qq-bindings/code", nil).wantStatus(http.StatusOK).decode(&first)
	c.post("/api/auth/qq-bindings/code", nil).wantStatus(http.StatusOK).decode(&code)
	if len(code.Code) != qqcmd.CodeDigits || code.Code == first.Code || code.ExpiresAt != h.clock.Now().Add(qqcmd.CodeTTL).Unix() {
		t.Fatalf("码：%+v %+v", first, code)
	}

	svc := qqcmd.New(qqcmd.Deps{DB: h.conn, Box: h.box, Catalog: h.cat, Flow: h.fl, Ledger: h.led, Netease: h.accts, Now: h.clock.Now})
	group := qqcmd.Message{AppID: "app", Scene: qqcmd.SceneGroup, GroupID: "group-1", SenderID: "member-1", Nickname: "小 A"}
	group.Text = "绑定 " + first.Code
	if res, err := svc.Handle(h.ctx, group); err != nil || res.Reply != qqcmd.TextBadCode {
		t.Fatalf("被新码作废的：%+v %v", res, err)
	}
	group.Text = "绑定 " + code.Code
	if res, err := svc.Handle(h.ctx, group); err != nil || res.Reply != "已绑定 alice。可用指令：今日流水／本期流水／流水／账号流水／组件流水／排行；随时发「帮助」再看" {
		t.Fatalf("绑定：%+v %v", res, err)
	}

	c.get("/api/auth/qq-bindings").wantStatus(http.StatusOK).decode(&list)
	if len(list) != 1 || list[0]["scene"] != "group" || list[0]["nickname"] != "小 A" || len(list[0]) != 4 {
		t.Fatalf("列出：%v", list)
	}
	id := int64(list[0]["id"].(float64))
	path := "/api/auth/qq-bindings/" + strconv.FormatInt(id, 10)

	// 别人看不到、解不了。
	other := h.loggedIn(bob)
	other.get("/api/auth/qq-bindings").wantStatus(http.StatusOK).decode(&list)
	if len(list) != 0 {
		t.Fatalf("别人的列表：%v", list)
	}
	other.delete(path).wantError(http.StatusNotFound, "not_found")

	c.delete(path).wantStatus(http.StatusOK)
	c.delete(path).wantError(http.StatusNotFound, "not_found")
	group.Text = "今日流水"
	if res, _ := svc.Handle(h.ctx, group); res.Reply != qqcmd.TextNotBound {
		t.Fatalf("解绑之后：%+v", res)
	}

	for _, action := range []string{"qq.bind_code_created", "qq.binding_created", "qq.binding_deleted"} {
		if n := h.count(`SELECT COUNT(*) FROM audit_log WHERE action = ? AND user_id = ?`, action, alice.ID); n == 0 {
			t.Fatalf("没有审计 %s", action)
		}
	}
	if n := h.count(`SELECT COUNT(*) FROM audit_log WHERE action = 'qq.bind_code_created' AND ip = '192.0.2.10'`); n != 2 {
		t.Fatalf("生成码的审计应记来访地址：%d", n)
	}
	if n := h.count(`SELECT COUNT(*) FROM audit_log WHERE COALESCE(detail, '') || COALESCE(target, '') LIKE '%' || ? || '%'
		OR COALESCE(detail, '') || COALESCE(target, '') LIKE '%' || ? || '%' OR COALESCE(detail, '') LIKE '%member-1%'`,
		code.Code, first.Code); n != 0 {
		t.Fatalf("审计里不该有码和匿名编号：%d", n)
	}
}

// 受限会话（还没改初始密码）不能生成码；没登录 401（见 routes_test.go 的全量检查）。码过期以后无效。
func TestQQBindCodeNeedsFullSession(t *testing.T) {
	h := newHarness(t)
	fresh := h.makeUser("fresh", userOpts{roles: []string{"member"}, mustChange: true})
	h.loggedIn(fresh).post("/api/auth/qq-bindings/code", nil).wantError(http.StatusForbidden, "password_change_required")

	carol := h.makeUser("carol", userOpts{roles: []string{"member"}})
	c := h.loggedIn(carol)
	var code struct {
		Code string `json:"code"`
	}
	c.post("/api/auth/qq-bindings/code", nil).wantStatus(http.StatusOK).decode(&code)
	h.clock.Advance(qqcmd.CodeTTL + time.Second)
	svc := qqcmd.New(qqcmd.Deps{DB: h.conn, Box: h.box, Catalog: h.cat, Flow: h.fl, Ledger: h.led, Netease: h.accts, Now: h.clock.Now})
	res, err := svc.Handle(h.ctx, qqcmd.Message{AppID: "app", Scene: qqcmd.SceneGroup, GroupID: "g", SenderID: "m", Text: "绑定 " + code.Code})
	if err != nil || res.Reply != qqcmd.TextBadCode {
		t.Fatalf("过期的码：%+v %v", res, err)
	}
}
