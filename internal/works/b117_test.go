package works

import (
	"database/sql"
	"strings"
	"testing"
	"time"
)

// b117：免费作品改价的预览里 price_type_fixed 只列一遍（按平台记的、刚读到的都判出来时只留刚读到的那一条）。
func TestPriceTypeFixedListedOnce(t *testing.T) {
	e := priceEnv(t)
	e.exec(`UPDATE listings SET price_type = 'free', price = 0 WHERE id = 1`)
	e.ne.detail[item1] = strings.NewReplacer(`"price_type":"diamond"`, `"price_type":"free"`, `"price":600`, `"price":0`, `"price_rank":1`, `"price_rank":-4`).
		Replace(priceDetail(600, 1, ""))
	p, err := e.s.Preview(e.ctx, e.op, 1, StartInput{Kind: KindChangePrice})
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, b := range p.Blockers {
		if b.Code == "price_type_fixed" {
			n++
			if !strings.Contains(b.Detail, "网易上的定价方式") {
				t.Errorf("留下的应是刚读到的那一条：%q", b.Detail)
			}
		}
	}
	if n != 1 {
		t.Fatalf("price_type_fixed 列了 %d 遍：%+v", n, p.Blockers)
	}
}

// b117：档位表（表单配置）还没读到时，作品页的 can.change_price 就是假的、blockers 里给出 price_options_unavailable（不等发起时才
// 409）；预览、发起时这一条也只列一遍。读到之后照常。
func TestChangePriceNeedsPriceTable(t *testing.T) {
	e := priceEnv(t)
	if wv, err := e.s.List(e.ctx, e.op, 1, 0, 0); err != nil || !wv.Can.ChangePrice {
		t.Fatalf("读到了档位表：%v %+v", err, wv.Can.Blockers[KindChangePrice])
	}
	e.s.Forms = fakeForms{ready: false}
	wv, err := e.s.List(e.ctx, e.op, 1, 0, 0)
	if err != nil || wv.Can.ChangePrice || len(wv.Can.Blockers[KindChangePrice]) != 1 ||
		wv.Can.Blockers[KindChangePrice][0].Code != "price_options_unavailable" {
		t.Fatalf("没读到档位表：%v %+v", err, wv.Can.Blockers[KindChangePrice])
	}
	p, err := e.s.Preview(e.ctx, e.op, 1, StartInput{Kind: KindChangePrice})
	n := 0
	for _, b := range p.Blockers {
		if b.Code == "price_options_unavailable" {
			n++
		}
	}
	if err != nil || n != 1 {
		t.Fatalf("预览：%v %+v", err, p.Blockers)
	}
	err = e.s.CheckStart(e.ctx, e.op, 1, StartInput{Kind: KindChangePrice, PriceRank: i64(2), ConfirmPrice: i64(1000)})
	wantCode(t, err, "work_blocked")
	if !strings.Contains(err.Error(), "定价档位") {
		t.Fatalf("说明：%v", err)
	}
}

// b117：改价写完、详情里的定价没变 → not_reflected，说明说的是"详情里的定价没变"（实际读的是详情），不说"列表里"。
func TestChangePriceNotReflectedSaysDetail(t *testing.T) {
	e := priceEnv(t)
	h := e.hook()
	h.afterWrite = func() { e.ne.detail[item1] = priceDetail(600, 1, "") }
	v, _ := e.s.Start(e.ctx, e.op, 1, StartInput{Kind: KindChangePrice, PriceRank: i64(2), ConfirmPrice: i64(1000)})
	e.run()
	if v = e.get(1, v.ID); v.State != StateUnknown || v.ErrorCode != "not_reflected" || !strings.Contains(v.Reason, "详情里的定价没变") ||
		strings.Contains(v.Reason, "列表") {
		t.Fatalf("说明：%+v", v)
	}
}

// dueAt 是这件作品安排的下一次读审核反馈的时刻；没有时 0。
func (e *env) dueAt(listing int64) int64 {
	e.t.Helper()
	var at sql.NullInt64
	_ = e.conn.QueryRow(`SELECT due_at FROM review_reads WHERE listing_id = ?`, listing).Scan(&at)
	return at.Int64
}

// b117：哪些出口排"过一会儿读一次审核反馈"——写到了网易的排（done、结果不明），什么都没写成的不排（要排队确认、被拒、没登录、
// 没发出去）。
func TestReviewReadScheduledOnlyAfterWrite(t *testing.T) {
	for name, c := range map[string]struct {
		script []string
		state  string
		due    bool
	}{
		"done":        {nil, StateDone, true},
		"结果不明":        {[]string{"timeout"}, StateUnknown, true},
		"要排队确认":       {[]string{"queue"}, StateQueueConfirm, false},
		"网易拒绝":        {[]string{"rejected"}, StateRejected, false},
		"网易说没登录":      {[]string{"no_login"}, StateFailed, false},
		"没发出去（账号不可用）": {[]string{"not_sent"}, StateFailed, false},
	} {
		e, _ := reviewEnv(t)
		e.ne.failNext(c.script...)
		v := e.start(1, KindApplyReview, "")
		e.run()
		if v = e.get(1, v.ID); v.State != c.state || (e.dueAt(1) != 0) != c.due {
			t.Errorf("%s：%s %s，排了读 %v", name, v.State, v.ErrorCode, e.dueAt(1) != 0)
		}
	}
}

// b117：要排队确认的提审——第一次（need_check_apply）不排读；3 分钟后确认、再发写成了，排在那之后一分钟，同一轮里不读。
func TestReviewReadAfterConfirmQueue(t *testing.T) {
	e, f := reviewEnv(t)
	e.ne.failNext("queue")
	v := e.start(1, KindApplyReview, "")
	e.run()
	if v = e.get(1, v.ID); v.State != StateQueueConfirm || e.dueAt(1) != 0 {
		t.Fatalf("要排队确认：%s，排了读 %d", v.State, e.dueAt(1))
	}
	e.clock.Advance(ConfirmWait)
	if _, err := e.s.ConfirmQueue(e.ctx, e.op, 1, v.ID); err != nil {
		t.Fatal(err)
	}
	e.run()
	if v = e.get(1, v.ID); v.State != StateDone || f.calls != 0 || e.dueAt(1) != e.clock.Now().Unix()+int64(ReviewReadDelay/time.Second) {
		t.Fatalf("确认后：%s，读了 %d 次，排在 %d", v.State, f.calls, e.dueAt(1))
	}
	e.clock.Advance(ReviewReadDelay)
	e.run()
	if f.calls != 1 {
		t.Fatalf("一分钟后读：%d", f.calls)
	}
}

// b117：服务在发的时候停了（writing → interrupted，结果不明）：可能已经写成，照样排一次读。
func TestReviewReadAfterInterrupted(t *testing.T) {
	e, _ := reviewEnv(t)
	v := e.start(1, KindApplyReview, "")
	e.exec(`UPDATE work_operations SET state = 'writing' WHERE id = ?`, v.ID)
	e.run()
	if v = e.get(1, v.ID); v.State != StateUnknown || v.ErrorCode != "interrupted" || e.dueAt(1) == 0 {
		t.Fatalf("interrupted：%s %s，排了读 %d", v.State, v.ErrorCode, e.dueAt(1))
	}
}
