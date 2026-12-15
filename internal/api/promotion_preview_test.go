package api

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"arris/internal/netease"
	"arris/internal/promotions"
)

// 经过真实账号队列和读接口。模拟网易只开放查询白名单，申请上传凭证、传图或创建申请都会使测试失败。
func TestPromotionPreviewReadOnlyEndToEnd(t *testing.T) {
	h := promotionHarness(t)
	h.clock.Advance(time.Unix(1797091200, 0).Sub(h.clock.Now())) // 北京 12 月 13 日，本周执行对应 21 日展示
	var manual, incomplete atomic.Bool
	var peReads, pcReads atomic.Int32
	remote := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		session, err := r.Cookie("NTES_SESS")
		if err != nil || session.Value != "demo" || r.Method != http.MethodGet {
			t.Errorf("预演不应使用其他会话或发出 %s 请求", r.Method)
			w.WriteHeader(http.StatusForbidden)
			return
		}
		var data string
		switch r.URL.Path {
		case "/users/me":
			data = `{"user_id":"a","agreement":{"promotion_banner":false}}`
		case "/promotion-banner/positions/":
			data = `{"positions":[{"id":"6"}]}`
		case "/promotion-banner/pe/can_apply/":
			data = `{"permit":{"1797782400":true},"recent_records":{"1797782400":false}}`
		case "/promotion-banner/user-applications/":
			switch r.URL.Query().Get("platform") {
			case "pe":
				peReads.Add(1)
				data = `{"count":0,"applications":[]}`
				if manual.Load() {
					data = `{"count":1,"applications":[{"application_id":"manual","item_name":"同名","item_id":"4600000000000000002","start_time":1797782400,"apply_time":1797091234,"position_id":"6","status":"reviewing"}]}`
				}
			case "pc":
				pcReads.Add(1)
				data = `{"count":1,"applications":[{"application_id":"pc-existing","item_name":"同名","item_id":"5600000000000000001","start_time":1797782400,"apply_time":1797091000,"position_id":"4","status":"accept"}]}`
				if incomplete.Load() {
					data = `{"count":1,"applications":[]}`
				}
			default:
				t.Error("申请平台未知")
			}
		case "/items/categories/pe/":
			data = `{"count":2,"item":[{"item_id":"4600000000000000001","item_name":"同名","reject_reason":""},{"item_id":4600000000000000002,"item_name":"同名","reject_reason":""}]}`
		default:
			t.Error("预演请求越界", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		fmt.Fprintf(w, `{"status":"ok","data":%s}`, data)
	}))
	defer remote.Close()
	manager := h.accts.Manager
	manager.Client = netease.NewClient()
	manager.Client.APIBase, manager.Client.HTTP = remote.URL, remote.Client()
	manager.SetMinInterval(0)
	h.srv.deps.Accounts = manager
	if _, err := manager.ImportCookie(t.Context(), 91, "NTES_SESS=demo"); err != nil {
		t.Fatal(err)
	}
	author := h.loggedIn(h.makeUser("author", userOpts{nodes: []string{"promotions.materials.all"}}))
	viewer := h.loggedIn(h.makeUser("reader", userOpts{nodes: []string{"promotions.view"}}))
	const base = "/api/promotions/91"
	file := brandPNG(t, 940, 450)
	for i := 1; i <= 2; i++ {
		in := promotions.SaveInput{ItemID: fmt.Sprintf("460000000000000000%d", i), ImageAction: "replace",
			Draft: promotions.Draft{Mode: "priority", Feature: "仅供编辑者阅读", Activity: "活动文案", Update: "更新文案", Regular: true, ImageConfirmed: true}}
		author.saveMaterial(fmt.Sprintf("%s/materials/%d", base, 80+i), in, "图.png", file).wantStatus(200)
	}
	if peReads.Load() != 0 || pcReads.Load() != 0 || h.count("SELECT COUNT(*) FROM promotion_images") != 1 {
		t.Fatal("本地素材写入不能拉取网易记录，同图应只存一份")
	}
	read := func() promotions.Plan {
		t.Helper()
		h.clock.Advance(time.Minute)
		resp := viewer.get(base).wantStatus(200)
		for _, secret := range []string{"仅供编辑者阅读", "活动文案", "更新文案", "sha256", "image_confirmed"} {
			if bytes.Contains(resp.body, []byte(secret)) {
				t.Fatalf("查看权限不应返回素材字段 %s", secret)
			}
		}
		var v promotionView
		resp.decode(&v)
		if v.AccountID != 91 || len(v.Preview.Plans) != 2 || v.Preview.ThisStart != 1797782400 || len(v.Preview.Plans[0].Rows) != 2 {
			t.Fatal(v)
		}
		return v.Preview.Plans[0]
	}
	plan := read()
	if plan.Selected != 1 || plan.Used != 1 || plan.Capacity == nil || *plan.Capacity != 4 || plan.Rows[0].ComponentID != 82 || plan.Rows[1].State != "applied" {
		t.Fatal(plan)
	}
	// 同一开发者若有两个启用的本地账号，不能各推一份计划。
	if _, err := h.conn.Exec(`UPDATE netease_accounts SET netease_user_id='a' WHERE id=92`); err != nil {
		t.Fatal(err)
	}
	if p := read(); p.Selected != 0 || p.Capacity != nil || p.Rows[0].State != "blocked" || p.Blocked != "同一开发者绑定了多个启用账号" {
		t.Fatal(p)
	}
	if _, err := h.conn.Exec(`UPDATE netease_accounts SET is_active=0 WHERE id=92`); err != nil {
		t.Fatal(err)
	}
	manual.Store(true)
	if p := read(); p.Selected != 0 || p.Used != 2 || p.Capacity == nil || *p.Capacity != 3 || p.Rows[1].State != "applied" {
		t.Fatal(p)
	}
	incomplete.Store(true)
	h.clock.Advance(time.Minute)
	resp := viewer.get(base)
	resp.wantError(502, "promotions_incomplete")
	if bytes.Contains(resp.body, []byte("preview")) || peReads.Load() != 4 || pcReads.Load() != 4 {
		t.Fatal("预演须实时重读两端，读取不全不能返回过期结果")
	}
}
