package works

// b102：自测、取消自测、改价。

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"arris/internal/netease"
	"arris/internal/submissions"
)

// fakeForms 是表单配置（钻石定价的档位：300、600、1000、2000）。
type fakeForms struct {
	ready bool
	tip   string
}

func (f fakeForms) FormOptions(context.Context, int64) (submissions.FormOptions, error) {
	if !f.ready {
		return submissions.EmptyOptions(submissions.SlotsPending), nil
	}
	o := submissions.EmptyOptions(submissions.SlotsReady)
	at := int64(1_800_000_000)
	o.FetchedAt, o.PriceAdjustTip = &at, f.tip
	o.PriceTypes = []submissions.PriceTypeOption{{ID: "free", Title: "免费"}, {ID: "diamond", Title: "钻石"}}
	for i, p := range []int64{300, 600, 1000, 2000} {
		o.PriceRanks = append(o.PriceRanks, submissions.PriceRankOption{Rank: i, Price: p})
	}
	return o, nil
}

func priceDetail(price, rank int64, extra string) string {
	b, _ := json.Marshal(map[string]any{"item_id": item1, "item_name": "齿轮工坊", "status": "online", "item_real_status": 1,
		"price_type": "diamond", "price": price, "price_rank": rank, "discount": []any{}, "discount_activity_status": "init", "is_in_promotion_application": false,
		"is_joint_activity": false, "activity_only": false, "pe_activity_coupon": []any{}, "joint_activity_detail": map[string]any{}, "joint_activity_name": "",
		"dlc_info": map[string]any{"dlc_switch": false, "dlc_type": "off"}})
	s := string(b)
	if extra != "" {
		s = strings.TrimSuffix(s, "}") + "," + extra + "}"
	}
	return s
}

// priceEnv：作品 1 已上架、钻石 600（档位 1），表单配置读到了。
func priceEnv(t *testing.T) *env {
	e := newEnv(t)
	e.exec(`UPDATE listings SET status = 'online', price_type = 'diamond', price = 600 WHERE id = 1`)
	e.ne.set(item1, netease.ItemStatusOnline, "")
	e.ne.detail[item1] = priceDetail(600, 1, "")
	e.s.Forms = fakeForms{ready: true}
	return e
}

func i64(n int64) *int64 { return &n }

// 自测：只对 init；预览不发请求，给出两种（机审 / 免机审）的叫法和出处、要发的正文；发起选免机审，后台读列表再判断、发 PUT
// …/self-test-apply（{"is_check_apply": false, "self_test_pass_check": true}）、读列表看状态变成 self_test → done。之后取消自测：
// PUT …/cancel_self_test、正文 {}、回到 init → done。自测中的作品不能删、不能再自测；init 的不能取消自测。
func TestSelfTestAndCancel(t *testing.T) {
	e := newEnv(t)
	p, err := e.s.Preview(e.ctx, e.op, 1, StartInput{Kind: KindSelfTest, PassCheck: true})
	if err != nil || p.Method != "PUT" || p.Path != "items/categories/pe/"+item1+"/self-test-apply" ||
		string(p.Body) != `{"is_check_apply":false,"self_test_pass_check":true}` || len(p.SelfTestModes) != 2 || p.SelfTestModes[1].Label != "免机审自测" ||
		len(p.Blockers) != 0 || e.ne.lists != 0 || len(p.Unverified) == 0 {
		t.Fatalf("预览：%v %+v", err, p)
	}
	_, err = e.s.Start(e.ctx, e.op, 1, StartInput{Kind: KindApplyReview, PassCheck: true})
	wantCode(t, err, "bad_pass_check")
	_, err = e.s.Start(e.ctx, e.op, 1, StartInput{Kind: KindCancelSelfTest})
	wantBlocked(t, err, "status_not_allowed")
	v, err := e.s.Start(e.ctx, e.op, 1, StartInput{Kind: KindSelfTest, PassCheck: true})
	if err != nil || v.PassCheck == nil || !*v.PassCheck || v.SelfTestMode != "免机审自测" {
		t.Fatalf("发起：%v %+v", err, v)
	}
	e.run()
	v = e.get(1, v.ID)
	w := e.ne.writes[0]
	if v.State != StateDone || w.op != netease.WorkSelfTest || string(w.raw) != `{"is_check_apply":false,"self_test_pass_check":true}` ||
		v.StatusAfter != netease.ItemStatusSelfTest {
		t.Fatalf("自测：%+v %s %s", v, w.op, w.raw)
	}
	wv, _ := e.s.List(e.ctx, e.op, 1, 0, 0)
	if wv.Status != netease.ItemStatusSelfTest || wv.Can.SelfTest || wv.Can.Delete || !wv.Can.CancelSelfTest ||
		!hasBlocker(wv.Can.Blockers[KindDelete], "status_not_allowed") {
		t.Fatalf("自测中：%+v", wv.Can)
	}
	c, err := e.s.Start(e.ctx, e.op, 1, StartInput{Kind: KindCancelSelfTest})
	if err != nil {
		t.Fatal(err)
	}
	e.run()
	c = e.get(1, c.ID)
	if c.State != StateDone || e.ne.writes[1].op != netease.WorkCancelSelfTest || string(e.ne.writes[1].raw) != `{}` || c.PassCheck != nil {
		t.Fatalf("取消自测：%+v %s", c, e.ne.writes[1].raw)
	}
	// 自测准备中也能取消（两份参考实现同）。
	e.exec(`UPDATE listings SET status = 'self_test_prepare' WHERE id = 1`)
	if wv, _ = e.s.List(e.ctx, e.op, 1, 0, 0); !wv.Can.CancelSelfTest {
		t.Fatalf("自测准备中：%+v", wv.Can.Blockers[KindCancelSelfTest])
	}
}

// 自测遇到要排队确认：停在 queue_confirm（同提审）；离第一次请求不到 3 分钟不让确认；确认之后同样的正文带 is_check_apply: true 再发
// （pass_check 照旧），生效了 done。
func TestSelfTestQueue(t *testing.T) {
	e := newEnv(t)
	e.ne.script = []string{"queue"}
	v := e.start(1, KindSelfTest, "")
	e.run()
	if v = e.get(1, v.ID); v.State != StateQueueConfirm || v.ErrorCode != "need_check_apply" || v.QueueLength == nil || *v.QueueLength != 12 ||
		!strings.Contains(string(e.ne.writes[0].raw), `"self_test_pass_check":false`) {
		t.Fatalf("排队：%+v", v)
	}
	_, err := e.s.ConfirmQueue(e.ctx, e.op, 1, v.ID)
	wantCode(t, err, "confirm_too_soon")
	e.clock.Advance(ConfirmWait)
	if _, err := e.s.ConfirmQueue(e.ctx, e.op, 1, v.ID); err != nil {
		t.Fatal(err)
	}
	e.run()
	if v = e.get(1, v.ID); v.State != StateDone || string(e.ne.writes[1].raw) != `{"is_check_apply":true,"self_test_pass_check":false}` ||
		v.Attempts != 2 {
		t.Fatalf("确认之后：%+v %s", v, e.ne.writes[1].raw)
	}
}

// 自测结果不明：核对（读列表）看到状态变成自测中 → 生效，定成 done；看到还是 init → 没生效。
func TestSelfTestUnknownCheck(t *testing.T) {
	e := newEnv(t)
	e.ne.script = []string{"applied_unknown"}
	v := e.start(1, KindSelfTest, "")
	e.run()
	if v = e.get(1, v.ID); v.State != StateUnknown || v.ErrorCode != "write_unknown" {
		t.Fatalf("结果不明：%+v", v)
	}
	v, err := e.s.Check(e.ctx, e.op, 1, v.ID)
	if err != nil || v.Check.Outcome != OutcomeEffective || !v.Can.ResolveDone {
		t.Fatalf("核对：%v %+v", err, v.Check)
	}
	if v, err = e.s.Resolve(e.ctx, e.op, 1, v.ID, ResolveInput{Decision: DecisionDone}); err != nil || v.State != StateDone {
		t.Fatalf("定成生效：%v %+v", err, v)
	}
	// 超时、没生效：核对看到还是 init → 没生效。
	e2 := newEnv(t)
	e2.ne.script = []string{"timeout"}
	w := e2.start(1, KindSelfTest, "")
	e2.run()
	e2.clock.Advance(ResolveWait)
	if w, err = e2.s.Check(e2.ctx, e2.op, 1, w.ID); err != nil || w.Check.Outcome != OutcomeNotEffective {
		t.Fatalf("核对没生效：%v %+v", err, w.Check)
	}
}

// 改价：预览读列表和详情——现价、全部档位、能改成的（上下各一档）；带了档位给出要改成的和正文。发起要带 price_rank、confirm_price
// （400）；同档、跨档、免费的、配置没读到的挡住；能做的落库，后台读列表和详情再判断、记下写之前的定价、POST …/change_price，
// 读详情三个字段都对 → done；审计带前后的钻石数和档位。
func TestChangePriceDone(t *testing.T) {
	e := priceEnv(t)
	p, err := e.s.Preview(e.ctx, e.op, 1, StartInput{Kind: KindChangePrice})
	if err != nil || p.Method != "POST" || p.Path != "items/categories/pe/"+item1+"/change_price" || string(p.Body) != "null" ||
		p.Work == nil || p.Work.Price != 600 || p.Work.PriceRank == nil || *p.Work.PriceRank != 1 || len(p.PriceRanks) != 4 ||
		len(p.PriceChoices) != 2 || p.PriceChoices[0].Price != 300 || p.PriceChoices[1].Price != 1000 || len(p.Blockers) != 0 {
		t.Fatalf("预览：%v %+v", err, p)
	}
	p, err = e.s.Preview(e.ctx, e.op, 1, StartInput{Kind: KindChangePrice, PriceRank: i64(2)})
	if err != nil || p.PriceNew == nil || *p.PriceNew != (PriceSet{PriceType: "diamond", Price: 1000, PriceRank: 2}) ||
		string(p.Body) != `{"price":1000,"price_rank":2,"price_type":"diamond"}` {
		t.Fatalf("预览带档位：%v %+v", err, p)
	}
	_, err = e.s.Preview(e.ctx, e.op, 1, StartInput{Kind: KindChangePrice, PriceRank: i64(9)})
	wantCode(t, err, "bad_price")
	for _, c := range []struct {
		in   StartInput
		code string
	}{
		{StartInput{Kind: KindChangePrice}, "bad_price"},
		{StartInput{Kind: KindChangePrice, PriceRank: i64(9), ConfirmPrice: i64(1000)}, "bad_price"},
		{StartInput{Kind: KindChangePrice, PriceRank: i64(2)}, "bad_confirm_price"},
		{StartInput{Kind: KindChangePrice, PriceRank: i64(2), ConfirmPrice: i64(999)}, "bad_confirm_price"},
		{StartInput{Kind: KindOnline, PriceRank: i64(2)}, "bad_price"},
		{StartInput{Kind: KindSelfTest, ConfirmPrice: i64(2)}, "bad_price"},
	} {
		_, err := e.s.Start(e.ctx, e.op, 1, c.in)
		wantCode(t, err, c.code)
	}
	_, err = e.s.Start(e.ctx, e.op, 1, StartInput{Kind: KindChangePrice, PriceRank: i64(1), ConfirmPrice: i64(600)})
	wantBlocked(t, err, "price_unchanged")
	_, err = e.s.Start(e.ctx, e.op, 1, StartInput{Kind: KindChangePrice, PriceRank: i64(3), ConfirmPrice: i64(2000)})
	wantBlocked(t, err, "price_step_too_large")
	v, err := e.s.Start(e.ctx, e.op, 1, StartInput{Kind: KindChangePrice, PriceRank: i64(2), ConfirmPrice: i64(1000)})
	if err != nil || v.PriceNew == nil || v.PriceNew.Price != 1000 {
		t.Fatalf("发起：%v %+v", err, v)
	}
	e.run()
	v = e.get(1, v.ID)
	w := e.ne.writes[0]
	if v.State != StateDone || w.op != netease.WorkChangePrice || string(w.raw) != `{"price":1000,"price_rank":2,"price_type":"diamond"}` ||
		v.PriceBefore == nil || *v.PriceBefore != (PriceSet{PriceType: "diamond", Price: 600, PriceRank: 1}) || v.PriceAfter == nil ||
		*v.PriceAfter != *v.PriceNew || v.StatusChanged || v.Method != "POST" {
		t.Fatalf("改价：%+v %s", v, w.raw)
	}
	var detail string
	_ = e.conn.QueryRow(`SELECT detail FROM audit_log WHERE action = ? ORDER BY id DESC LIMIT 1`, ActionResult).Scan(&detail)
	if !strings.Contains(detail, `"price_before":{"price":600,"price_rank":1,"price_type":"diamond"}`) ||
		!strings.Contains(detail, `"price_after":{"price":1000,"price_rank":2,"price_type":"diamond"}`) {
		t.Fatalf("审计：%s", detail)
	}
}

// 改价挡住的：平台记的是免费（price_type_fixed）；不是已上架（status_not_allowed）；表单配置没读到（price_options_unavailable）。
func TestChangePriceBlocked(t *testing.T) {
	e := priceEnv(t)
	e.exec(`UPDATE listings SET price_type = 'free', price = 0 WHERE id = 1`)
	_, err := e.s.Start(e.ctx, e.op, 1, StartInput{Kind: KindChangePrice, PriceRank: i64(2), ConfirmPrice: i64(1000)})
	wantBlocked(t, err, "price_type_fixed")
	e.exec(`UPDATE listings SET price_type = 'diamond', price = 600, status = 'accept' WHERE id = 1`)
	_, err = e.s.Start(e.ctx, e.op, 1, StartInput{Kind: KindChangePrice, PriceRank: i64(2), ConfirmPrice: i64(1000)})
	wantBlocked(t, err, "status_not_allowed")
	e.exec(`UPDATE listings SET status = 'online' WHERE id = 1`)
	e.s.Forms = fakeForms{}
	_, err = e.s.Start(e.ctx, e.op, 1, StartInput{Kind: KindChangePrice, PriceRank: i64(2), ConfirmPrice: i64(1000)})
	wantBlocked(t, err, "price_options_unavailable")
	// b117：档位表没读到时作品页上就不能改价（不等发起时才 409）。
	if wv, _ := e.s.List(e.ctx, e.op, 1, 0, 0); wv.Can.ChangePrice || !hasBlocker(wv.Can.Blockers[KindChangePrice], "price_options_unavailable") {
		t.Fatalf("档位表没读到：%+v", wv.Can.Blockers[KindChangePrice])
	}
}

// 后台写之前按刚读的详情再判断：免费的、有还没结束的限时折扣、开了渠道价、和平台记的不一样跨了不止一档、读出来已经是新价——都不发
// （failed，原因同代号）。
func TestChangePriceBackgroundChecks(t *testing.T) {
	now := int64(1_800_000_000)
	for name, c := range map[string]struct {
		detail string
		code   string
	}{
		"免费": {strings.Replace(priceDetail(0, -4, ""), `"price_type":"diamond"`, `"price_type":"free"`, 1), "price_type_fixed"},
		"有折扣": {strings.Replace(priceDetail(600, 1, ""), `"discount":[]`, `"discount":[{"begin_at":1790784000,"discount":75,"end_at":`+itoa(now+3600)+
			`,"is_activity_discount":0,"vip_discount":75}]`, 1), "has_discount"},
		"折扣不认识": {strings.Replace(priceDetail(600, 1, ""), `"discount":[]`, `"discount":"x"`, 1), "price_shape_unknown"},
		"渠道价":   {priceDetail(600, 1, `"other_channel_price":900,"channel_price_rank":2`), "has_channel_price"},
		"跨档":    {priceDetail(300, 0, ""), "price_step_too_large"},
		"已经是新价": {priceDetail(1000, 2, ""), "price_unchanged"},
		"没有档位":  {strings.Replace(priceDetail(600, 1, ""), `"price_rank":1,`, ``, 1), "price_shape_unknown"},
	} {
		e := priceEnv(t)
		v, err := e.s.Start(e.ctx, e.op, 1, StartInput{Kind: KindChangePrice, PriceRank: i64(2), ConfirmPrice: i64(1000)})
		if err != nil {
			t.Fatalf("%s 发起：%v", name, err)
		}
		e.ne.detail[item1] = c.detail
		e.run()
		if v = e.get(1, v.ID); v.State != StateFailed || v.ErrorCode != c.code || len(e.ne.writes) != 0 {
			t.Errorf("%s：%s %s %q", name, v.State, v.ErrorCode, v.Reason)
		}
	}
	// 过期了的折扣、渠道价是 0 的不挡。
	e := priceEnv(t)
	e.ne.detail[item1] = strings.Replace(priceDetail(600, 1, `"other_channel_price":0`), `"discount":[]`,
		`"discount":[{"begin_at":1790784000,"discount":75,"end_at":`+itoa(now-1)+`,"is_activity_discount":0,"vip_discount":75}]`, 1)
	v, _ := e.s.Start(e.ctx, e.op, 1, StartInput{Kind: KindChangePrice, PriceRank: i64(0), ConfirmPrice: i64(300)})
	e.run()
	if v = e.get(1, v.ID); v.State != StateDone {
		t.Fatalf("过期折扣：%s %s %q", v.State, v.ErrorCode, v.Reason)
	}
}

// 写完读详情：价格变成了别的值 → 结果不明（price_mismatch，读到的在 price_after）；状态变了标 status_changed。没变 → not_reflected；
// 核对之后照样判断；被拒原文照存。
func TestChangePriceMismatchAndStatusChanged(t *testing.T) {
	e := priceEnv(t)
	h := e.hook()
	h.afterWrite = func() {
		e.ne.detail[item1] = priceDetail(1000, 3, "")
		e.ne.set(item1, netease.ItemStatusReviewing, "")
	}
	v, _ := e.s.Start(e.ctx, e.op, 1, StartInput{Kind: KindChangePrice, PriceRank: i64(2), ConfirmPrice: i64(1000)})
	e.run()
	if v = e.get(1, v.ID); v.State != StateUnknown || v.ErrorCode != "price_mismatch" || v.PriceAfter == nil || v.PriceAfter.PriceRank != 3 ||
		!v.StatusChanged || v.StatusAfter != netease.ItemStatusReviewing {
		t.Fatalf("对不上：%+v", v)
	}
	if v, err := e.s.Check(e.ctx, e.op, 1, v.ID); err != nil || v.Check.Outcome != OutcomeUnclear || v.Check.Price == nil || v.ErrorCode != "price_mismatch" {
		t.Fatalf("核对：%v %+v", err, v)
	}

	e2 := priceEnv(t)
	e2.ne.script = []string{"timeout"}
	w, _ := e2.s.Start(e2.ctx, e2.op, 1, StartInput{Kind: KindChangePrice, PriceRank: i64(2), ConfirmPrice: i64(1000)})
	e2.run()
	if w = e2.get(1, w.ID); w.State != StateUnknown || w.ErrorCode != "write_unknown" {
		t.Fatalf("超时：%+v", w)
	}
	e2.clock.Advance(ResolveWait)
	if w, err := e2.s.Check(e2.ctx, e2.op, 1, w.ID); err != nil || w.Check.Outcome != OutcomeNotEffective || !w.Can.ResolveNotDone {
		t.Fatalf("核对没生效：%v %+v", err, w.Check)
	}

	e3 := priceEnv(t)
	e3.ne.script = []string{"rejected"}
	r, _ := e3.s.Start(e3.ctx, e3.op, 1, StartInput{Kind: KindChangePrice, PriceRank: i64(0), ConfirmPrice: i64(300)})
	e3.run()
	if r = e3.get(1, r.ID); r.State != StateRejected || r.NeteaseStatus != "params error" || r.ErrorCode != "netease_rejected" {
		t.Fatalf("被拒：%+v", r)
	}
}
