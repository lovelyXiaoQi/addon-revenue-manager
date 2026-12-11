package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"testing"

	"arris/internal/catalog"
	"arris/internal/flow"
	"arris/internal/iam"
	"arris/internal/netease"
	"arris/internal/submissions"
	"arris/internal/works"
)

// b102Writer 是假网易（作品操作）：一件作品的状态、详情里的定价；自测、改价照单收下。
type b102Writer struct {
	mu     sync.Mutex
	itemID string
	status string
	price  [2]int64 // 钻石数、档位
	ops    []string
	bodies []string
}

func (w *b102Writer) OperateWork(_ context.Context, _ int64, _, op string, body []byte) (*netease.WriteResult, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.ops, w.bodies = append(w.ops, op), append(w.bodies, string(body))
	switch op {
	case netease.WorkSelfTest:
		w.status = netease.ItemStatusSelfTest
	case netease.WorkChangePrice:
		var b struct {
			Price     int64 `json:"price"`
			PriceRank int64 `json:"price_rank"`
		}
		_ = json.Unmarshal(body, &b)
		w.price = [2]int64{b.Price, b.PriceRank}
	}
	return &netease.WriteResult{Outcome: netease.WriteOK, HTTPStatus: 200, Status: "ok", Data: json.RawMessage(`{}`)}, nil
}

func (w *b102Writer) WriteItem(context.Context, int64, string, []byte) (*netease.WriteResult, error) {
	return nil, fmt.Errorf("不该整份更新")
}

func (w *b102Writer) ListItems(context.Context, int64, string) (flow.ItemList, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return flow.ItemList{Items: []catalog.RemoteItem{{ItemID: w.itemID, Name: "齿轮工坊", Status: w.status, PriceType: "diamond", Price: w.price[0]}},
		Complete: true, Want: 1}, nil
}

func (w *b102Writer) ReadItemDetail(context.Context, int64, string, string) (json.RawMessage, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return json.RawMessage(fmt.Sprintf(`{"item_id":%q,"item_name":"齿轮工坊","item_real_status":1,"price_type":"diamond","price":%d,"price_rank":%d,`+
		`"discount":[],"discount_activity_status":"init","is_in_promotion_application":false,"is_joint_activity":false,"activity_only":false,"pe_activity_coupon":[],"dlc_info":{"dlc_switch":false,"dlc_type":"off"}}`,
		w.itemID, w.price[0], w.price[1])), nil
}

// b102Forms 是表单配置：钻石档位 300、600、1000。
type b102Forms struct{}

func (b102Forms) FormOptions(context.Context, int64) (submissions.FormOptions, error) {
	o := submissions.EmptyOptions(submissions.SlotsReady)
	at := int64(1_800_000_000)
	o.FetchedAt = &at
	for i, p := range []int64{300, 600, 1000} {
		o.PriceRanks = append(o.PriceRanks, submissions.PriceRankOption{Rank: i, Price: p})
	}
	return o, nil
}

// 自测、改价的接口（b102）：要 works.operate；pass_check 只给自测、price_rank / confirm_price 只给改价（400，在身份确认之前回答）；
// 改价的档位、确认的钻石数不对 400；能做的要身份确认，落库之后后台发（自测 PUT self-test-apply，改价 POST change_price）；
// can 里有这三种；令牌打不了。
func TestWorkSelfTestAndPriceRoutes(t *testing.T) {
	e := newUploadsEnv(t)
	op := e.makeUser("operator", userOpts{nodes: []string{"works.operate", "uploads.view.all"}, totp: true})
	oc := e.loggedIn(op)
	listing := e.listingID(e.comp, catalog.PlatformPE)
	var item string
	if err := e.conn.QueryRow(`SELECT item_id FROM listings WHERE id = ?`, listing).Scan(&item); err != nil {
		t.Fatal(err)
	}
	ww := &b102Writer{itemID: item, status: netease.ItemStatusInit, price: [2]int64{600, 1}}
	e.srv.deps.Works.Writer, e.srv.deps.Works.Forms = ww, b102Forms{}
	if _, err := e.conn.Exec(`UPDATE listings SET status = 'init', price_type = 'diamond', price = 600 WHERE id = ?`, listing); err != nil {
		t.Fatal(err)
	}
	base := fmt.Sprintf("/api/works/%d/operations", listing)
	e.m.post(base+"/preview", map[string]any{"kind": "self_test"}).wantError(http.StatusForbidden, "forbidden")
	var w works.WorkView
	oc.get(base).wantStatus(http.StatusOK).decode(&w)
	if !w.Can.SelfTest || w.Can.CancelSelfTest || w.Can.ChangePrice || len(w.Can.Blockers[works.KindChangePrice]) == 0 {
		t.Fatalf("init 时：%+v", w.Can)
	}
	var p works.Preview
	oc.post(base+"/preview", map[string]any{"kind": "self_test", "pass_check": true}).wantStatus(http.StatusOK).decode(&p)
	if string(p.Body) != `{"is_check_apply":false,"self_test_pass_check":true}` || len(p.SelfTestModes) != 2 {
		t.Fatalf("自测预览：%+v", p)
	}
	oc.post(base, map[string]any{"kind": "apply_review", "pass_check": true}).wantError(http.StatusBadRequest, "bad_pass_check")
	oc.post(base, map[string]any{"kind": "self_test", "price_rank": 1}).wantError(http.StatusBadRequest, "bad_price")
	oc.post(base, map[string]any{"kind": "self_test", "pass_check": true}).wantError(http.StatusForbidden, "reauth_required")
	oc.reauth(op)
	var v works.OperationView
	oc.post(base, map[string]any{"kind": "self_test", "pass_check": true}).wantStatus(http.StatusOK).decode(&v)
	if _, err := e.srv.deps.Works.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	oc.get(fmt.Sprintf("%s/%d", base, v.ID)).wantStatus(http.StatusOK).decode(&v)
	if v.State != works.StateDone || len(ww.ops) != 1 || ww.ops[0] != netease.WorkSelfTest || v.SelfTestMode != "免机审自测" {
		t.Fatalf("自测：%+v %v", v, ww.ops)
	}

	// 改价：已上架的作品。
	ww.mu.Lock()
	ww.status = netease.ItemStatusOnline
	ww.mu.Unlock()
	if _, err := e.conn.Exec(`UPDATE listings SET status = 'online' WHERE id = ?`, listing); err != nil {
		t.Fatal(err)
	}
	oc.post(base+"/preview", map[string]any{"kind": "change_price", "price_rank": 2}).wantStatus(http.StatusOK).decode(&p)
	if p.Method != "POST" || p.PriceNew == nil || p.PriceNew.Price != 1000 || len(p.PriceChoices) != 2 || p.Work == nil || p.Work.Price != 600 {
		t.Fatalf("改价预览：%+v", p)
	}
	oc.post(base, map[string]any{"kind": "change_price", "price_rank": 5, "confirm_price": 1000}).wantError(http.StatusBadRequest, "bad_price")
	oc.post(base, map[string]any{"kind": "change_price", "price_rank": 2, "confirm_price": 600}).wantError(http.StatusBadRequest, "bad_confirm_price")
	oc.post(base, map[string]any{"kind": "change_price", "price_rank": 2}).wantError(http.StatusBadRequest, "bad_confirm_price")
	oc.post(base, map[string]any{"kind": "change_price", "price_rank": 1, "confirm_price": 600}).wantError(http.StatusConflict, "work_blocked")
	oc.post(base, map[string]any{"kind": "change_price", "price_rank": 2, "confirm_price": 1000}).wantStatus(http.StatusOK).decode(&v)
	if _, err := e.srv.deps.Works.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	oc.get(fmt.Sprintf("%s/%d", base, v.ID)).wantStatus(http.StatusOK).decode(&v)
	if v.State != works.StateDone || ww.ops[1] != netease.WorkChangePrice || ww.bodies[1] != `{"price":1000,"price_rank":2,"price_type":"diamond"}` ||
		v.PriceBefore == nil || v.PriceBefore.Price != 600 || v.PriceAfter == nil || v.PriceAfter.Price != 1000 {
		t.Fatalf("改价：%+v %v", v, ww.bodies)
	}

	// 令牌打不了。
	secret, _ := e.issueToken(e.member, "命令行", iam.ScopeUploadsWrite)
	e.bearer(secret).post(base, map[string]any{"kind": "change_price", "price_rank": 1, "confirm_price": 600}).
		wantError(http.StatusForbidden, "token_not_allowed")
}
