package works

// r15 评审（评 0d5093e）对删除、上架、预约的几条（b94）。

import (
	"strings"
	"testing"
	"time"

	"arris/internal/netease"
)

// F1：作品操作的读只做"看见了"的那一半——网易列表里暂时漏掉一件，点两次预览也不算缺席、不记消失。
func TestOperationReadsDontCountAbsences(t *testing.T) {
	e := newEnv(t)
	e.ne.detail[item1] = initDetail(item1, "齿轮工坊", "")
	e.ne.items[item2].hidden = true
	for range 2 {
		if _, err := e.s.Preview(e.ctx, e.op, 1, StartInput{Kind: KindDelete}); err != nil {
			t.Fatal(err)
		}
		e.clock.Advance(time.Hour)
	}
	var absent int
	var missing *int64
	if err := e.conn.QueryRow(`SELECT absent_count, missing_since FROM listings WHERE id = 2`).Scan(&absent, &missing); err != nil || absent != 0 || missing != nil {
		t.Fatalf("预览计了缺席：%d %v %v", absent, missing, err)
	}
}

// F2：取消预约之后作品直接上架了 → 结果不明（unexpected_online），不算"取消了"。
// F3：预约后列表给了预约时刻、但不是发出去的那一刻 → 结果不明（appoint_time_mismatch），操作上给出读到的时刻。
func TestAppointR15(t *testing.T) {
	setup := func() *env {
		e := newEnv(t)
		e.exec(`UPDATE listings SET status = 'accept' WHERE id = 1`)
		e.ne.set(item1, netease.ItemStatusAccept, "")
		e.ne.detail[item1] = initDetail(item1, "齿轮工坊", "")
		return e
	}
	e := setup()
	e.ne.items[item1].appoint = "2026-12-20T10:00:00+08:00"
	e.exec(`UPDATE listings SET appoint_online_time = '2026-12-20T10:00:00+08:00' WHERE id = 1`)
	c, _ := e.s.Start(e.ctx, e.op, 1, StartInput{Kind: KindCancelAppoint})
	h := e.hook()
	h.afterWrite = func() { e.ne.set(item1, netease.ItemStatusOnline, "") }
	e.run()
	if c = e.get(1, c.ID); c.State != StateUnknown || c.ErrorCode != "unexpected_online" {
		t.Fatalf("取消之后上架了：%+v", c)
	}
	e2 := setup()
	at := e2.clock.Now().In(bj).Add(26 * time.Hour).Truncate(time.Minute)
	v, err := e2.s.Start(e2.ctx, e2.op, 1, StartInput{Kind: KindAppointOnline, AppointTime: at.Format(AppointLayout)})
	if err != nil {
		t.Fatal(err)
	}
	h2 := e2.hook()
	h2.afterWrite = func() { e2.ne.items[item1].appoint = at.Add(8 * time.Hour).Format("2006-01-02T15:04:05+08:00") }
	e2.run()
	if v = e2.get(1, v.ID); v.State != StateUnknown || v.ErrorCode != "appoint_time_mismatch" || v.AppointAfter == "" ||
		!strings.Contains(v.Reason, v.AppointAfter) {
		t.Fatalf("时刻对不上：%+v", v)
	}
	if v, err = e2.s.Check(e2.ctx, e2.op, 1, v.ID); err != nil || v.Check.Outcome != OutcomeUnclear || v.ErrorCode != "appoint_time_mismatch" {
		t.Fatalf("核对：%v %+v", err, v)
	}
}

// F4：删除时 dlc_info 缺了 → self_shape_unknown；是主包而名单读不出 → has_slaves；同步过电脑版 → has_pc_twin（预览的 work.sync_pc
// 为真）。
func TestDeleteR15(t *testing.T) {
	for name, c := range map[string]struct {
		detail, want string
	}{
		"dlc_info 缺了": {detail: `{"item_id":"` + item1 + `","item_name":"齿轮工坊","status":"init","item_real_status":99}`, want: "self_shape_unknown"},
		"主包名单读不出":     {detail: strings.Replace(initDetail(item1, "齿轮工坊", ""), `"dlc_type":"off","master":null,"slave_list":null`, `"dlc_type":"master","master":null,"slave_list":"x"`, 1), want: "has_slaves"},
		"同步过电脑版":      {detail: initDetail(item1, "齿轮工坊", `,"sync_pc_flag":true,"relate_item_id":"4620000000000000001"`), want: "has_pc_twin"},
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			e.ne.detail[item1] = c.detail
			p, _ := e.s.Preview(e.ctx, e.op, 1, StartInput{Kind: KindDelete})
			if !hasBlocker(p.Blockers, c.want) || (c.want == "has_pc_twin") != p.Work.SyncPC {
				t.Fatalf("预览：%+v %+v", p.Blockers, p.Work)
			}
			v, _ := e.startDel("齿轮工坊")
			e.run()
			if v = e.get(1, v.ID); v.State != StateFailed || v.ErrorCode != c.want || e.ne.writeCount() != 0 {
				t.Fatalf("%+v", v)
			}
		})
	}
}
