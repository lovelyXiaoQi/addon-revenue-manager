package works

// b92：删除、上架、预约上架、取消预约。

import (
	"strings"
	"testing"
	"time"

	"arris/internal/netease"
)

// initDetail 是一件从未上架的 init 作品的详情（item_real_status 99，不设主副包）。
func initDetail(id, name string, extra string) string {
	return `{"item_id":"` + id + `","item_name":"` + name + `","status":"init","item_real_status":99,"price_type":"diamond","price":300,` +
		`"price_rank":0,"dlc_info":{"dlc_switch":false,"dlc_type":"off","master":null,"slave_list":null},"prerequisite_items":[]` + extra + `}`
}

func (e *env) startDel(name string) (*OperationView, error) {
	return e.s.Start(e.ctx, e.op, 1, StartInput{Kind: KindDelete, ConfirmName: name})
}

// 删除：从未上架的 init、名字对得上才发（DELETE、不带正文）；网易接受后读完整的列表看它不在了 → done；上架项走"从列表里消失"
// 的那条路（缺席计数），流水、组件不动；之后这件作品的任何作品操作都挡住（deleted_on_netease），提交详情的 work 标出已删除。
func TestDeleteDone(t *testing.T) {
	e := newEnv(t)
	e.ne.detail[item1] = initDetail(item1, "齿轮工坊", "")
	p, err := e.s.Preview(e.ctx, e.op, 1, StartInput{Kind: KindDelete})
	if err != nil || p.Method != "DELETE" || p.Path != "items/categories/pe/"+item1 || string(p.Body) != "null" || p.Work == nil ||
		p.Work.Name != "齿轮工坊" || p.Work.ItemRealStatus == nil || *p.Work.ItemRealStatus != 99 || len(p.Blockers) != 0 || len(p.Reads) != 2 {
		t.Fatalf("预览：%v %+v", err, p)
	}
	for _, bad := range []string{"", "   ", strings.Repeat("名", MaxConfirmNameRunes+1)} {
		_, err = e.startDel(bad)
		wantCode(t, err, "bad_confirm_name")
	}
	_, err = e.s.Start(e.ctx, e.op, 1, StartInput{Kind: KindApplyReview, ConfirmName: "齿轮工坊"})
	wantCode(t, err, "bad_confirm_name")
	// b103：发起时不和平台记的名字比（人照预览里详情的名字输入）；后台紧挨着写之前和刚读的详情比，不一样就不发。
	x, err := e.startDel("齿轮")
	if err != nil {
		t.Fatalf("发起时只看形状：%v", err)
	}
	e.run()
	if x = e.get(1, x.ID); x.State != StateFailed || x.ErrorCode != "name_changed" || e.ne.writeCount() != 0 {
		t.Fatalf("名字不一样：%+v", x)
	}
	e.exec(`UPDATE components SET name = '平台记的旧名字' WHERE id = 1`)
	v, err := e.startDel("齿轮工坊")
	if err != nil || v.ConfirmName != "齿轮工坊" {
		t.Fatalf("发起：%v %+v", err, v)
	}
	e.run()
	v = e.get(1, v.ID)
	w := e.ne.writes[0]
	if v.State != StateDone || w.op != netease.WorkDelete || w.raw != nil || v.RealStatusBefore == nil || *v.RealStatusBefore != 99 || v.Method != "DELETE" {
		t.Fatalf("删除：%+v %+v", v, w)
	}
	// 上架项直接记成消失（b94：平台自己删的、刚读过完整的列表确认它不在了，不等定时拉取）；别的上架项不计缺席（作品操作的读不计）。
	var missing *int64
	if err := e.conn.QueryRow(`SELECT missing_since FROM listings WHERE id = 1`).Scan(&missing); err != nil || missing == nil {
		t.Fatalf("上架项没记成消失：%v", err)
	}
	var absent2 int
	if err := e.conn.QueryRow(`SELECT absent_count FROM listings WHERE id = 2`).Scan(&absent2); err != nil || absent2 != 0 {
		t.Fatalf("作品操作的读计了缺席：%d %v", absent2, err)
	}
	var n int
	_ = e.conn.QueryRow(`SELECT COUNT(*) FROM components WHERE id = 1`).Scan(&n)
	if n != 1 {
		t.Fatal("组件被删了")
	}
	wv, _ := e.s.List(e.ctx, e.op, 1, 0, 0)
	if wv.DeletedOnNetease == nil || *wv.DeletedOnNetease != v.ID || wv.Can.ApplyReview || wv.Can.Delete ||
		wv.Can.Blockers[KindApplyReview][0].Code != "deleted_on_netease" && !hasBlocker(wv.Can.Blockers[KindApplyReview], "deleted_on_netease") {
		t.Fatalf("删除之后：%+v", wv)
	}
	sum, _ := e.s.Summary(e.ctx, e.op, 1)
	if sum == nil || sum.DeletedOnNetease == nil {
		t.Fatalf("提交详情的 work：%+v", sum)
	}
}

func hasBlocker(list []Blocker, code string) bool {
	for _, b := range list {
		if b.Code == code {
			return true
		}
	}
	return false
}

// 删除的门槛：reject / accept / online 不删；上过架的 init（item_real_status 8、有上架时刻）不删；是主包（名单不空）、是副包不删；
// 网易上的名字和输入的不一样不删；列表不完整不删。都不发写请求。
func TestDeleteBlocked(t *testing.T) {
	for name, c := range map[string]struct {
		status, detail string
		incomplete     bool
		want           string
	}{
		"reject": {status: netease.ItemStatusReject, detail: initDetail(item1, "齿轮工坊", ""), want: "status_not_allowed"},
		"accept": {status: netease.ItemStatusAccept, detail: initDetail(item1, "齿轮工坊", ""), want: "status_not_allowed"},
		"online": {status: netease.ItemStatusOnline, detail: initDetail(item1, "齿轮工坊", ""), want: "status_not_allowed"},
		"上过架":    {status: netease.ItemStatusInit, detail: strings.Replace(initDetail(item1, "齿轮工坊", ""), `"item_real_status":99`, `"item_real_status":8`, 1), want: "status_not_allowed"},
		"有上架时刻":  {status: netease.ItemStatusInit, detail: initDetail(item1, "齿轮工坊", `,"first_online_time":"2026-01-01 00:00:00"`), want: "status_not_allowed"},
		"是主包":    {status: netease.ItemStatusInit, detail: strings.Replace(initDetail(item1, "齿轮工坊", ""), `"dlc_type":"off","master":null,"slave_list":null`, `"dlc_type":"master","master":{"item_id":"`+item1+`"},"slave_list":[{"item_id":"4600000000000000061","item_name":"副包"}]`, 1), want: "has_slaves"},
		"是副包":    {status: netease.ItemStatusInit, detail: strings.Replace(initDetail(item1, "齿轮工坊", ""), `"dlc_type":"off","master":null`, `"dlc_type":"slave","master":{"item_id":"4600000000000000050"}`, 1), want: "is_slave"},
		"名字变了":   {status: netease.ItemStatusInit, detail: initDetail(item1, "改了名", ""), want: "name_changed"},
		"列表不完整":  {status: netease.ItemStatusInit, detail: initDetail(item1, "齿轮工坊", ""), incomplete: true, want: "list_incomplete"},
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			e.ne.detail[item1] = c.detail
			v, err := e.startDel("齿轮工坊")
			if err != nil {
				t.Fatal(err)
			}
			e.ne.set(item1, c.status, "")
			e.ne.incomplete = c.incomplete
			e.run()
			if v = e.get(1, v.ID); v.State != StateFailed || v.ErrorCode != c.want || e.ne.writeCount() != 0 {
				t.Fatalf("%+v", v)
			}
		})
	}
}

// 删除结果不明（超时）：核对——还在、状态没变 → not_effective；列表不完整、没看到它 → 409 list_incomplete（不记）；网易那边其实
// 删了、列表完整 → effective，定成生效。
func TestDeleteUnknownCheck(t *testing.T) {
	e := newEnv(t)
	e.ne.detail[item1] = initDetail(item1, "齿轮工坊", "")
	e.ne.failNext("timeout")
	v, _ := e.startDel("齿轮工坊")
	e.run()
	if v = e.get(1, v.ID); v.State != StateUnknown || v.ErrorCode != "write_unknown" {
		t.Fatalf("%+v", v)
	}
	if v, err := e.s.Check(e.ctx, e.op, 1, v.ID); err != nil || v.Check.Outcome != OutcomeNotEffective {
		t.Fatalf("还在：%v %+v", err, v.Check)
	}
	e.ne.items[item1].hidden, e.ne.incomplete = true, true
	_, err := e.s.Check(e.ctx, e.op, 1, v.ID)
	wantCode(t, err, "list_incomplete")
	e.ne.incomplete = false
	if v, err = e.s.Check(e.ctx, e.op, 1, v.ID); err != nil || v.Check.Outcome != OutcomeEffective {
		t.Fatalf("删了：%v %+v", err, v.Check)
	}
	if v, err = e.s.Resolve(e.ctx, e.op, 1, v.ID, ResolveInput{Decision: DecisionDone}); err != nil || v.State != StateDone {
		t.Fatalf("定结论：%v %+v", err, v)
	}
}

// 上架：只对 accept；正文 {"op_platform":"all"}；读列表看到 online → done；预览给出作品名、定价、主副包、前置。网易拒绝 → 原文照存。
func TestOnline(t *testing.T) {
	e := newEnv(t)
	e.exec(`UPDATE listings SET status = 'accept' WHERE id = 1`)
	e.ne.set(item1, netease.ItemStatusAccept, "")
	e.ne.detail[item1] = initDetail(item1, "齿轮工坊", "")
	p, err := e.s.Preview(e.ctx, e.op, 1, StartInput{Kind: KindOnline})
	if err != nil || p.Method != "PUT" || p.Path != "items/categories/pe/"+item1+"/online" || string(p.Body) != `{"op_platform":"all"}` || p.Work == nil ||
		p.Work.PriceType != "diamond" || p.Work.Price != 300 || p.Work.PriceRank == nil || p.Work.DLCType != "off" || len(p.Blockers) != 0 {
		t.Fatalf("预览：%v %+v %+v", err, p, p.Work)
	}
	v, err := e.s.Start(e.ctx, e.op, 1, StartInput{Kind: KindOnline})
	if err != nil {
		t.Fatal(err)
	}
	e.run()
	if v = e.get(1, v.ID); v.State != StateDone || e.ne.writes[0].op != netease.WorkOnline || string(e.ne.writes[0].raw) != `{"op_platform":"all"}` {
		t.Fatalf("上架：%+v", v)
	}
	// init 的不放行（按平台记的状态就挡）；平台记的是 accept、网易上其实是 init：后台读到再挡。
	e2 := newEnv(t)
	_, err = e2.s.Start(e2.ctx, e2.op, 1, StartInput{Kind: KindOnline})
	wantBlocked(t, err, "status_not_allowed")
	e2.exec(`UPDATE listings SET status = 'accept' WHERE id = 1`)
	e2.ne.detail[item1] = initDetail(item1, "齿轮工坊", "")
	v2, _ := e2.s.Start(e2.ctx, e2.op, 1, StartInput{Kind: KindOnline})
	e2.run()
	if v2 = e2.get(1, v2.ID); v2.State != StateFailed || v2.ErrorCode != "status_not_allowed" || e2.ne.writeCount() != 0 {
		t.Fatalf("网易上是 init：%+v", v2)
	}
	// 被拒：原文照存。
	e3 := newEnv(t)
	e3.exec(`UPDATE listings SET status = 'accept' WHERE id = 1`)
	e3.ne.set(item1, netease.ItemStatusAccept, "")
	e3.ne.detail[item1] = initDetail(item1, "齿轮工坊", "")
	e3.ne.failNext("rejected")
	v3, _ := e3.s.Start(e3.ctx, e3.op, 1, StartInput{Kind: KindOnline})
	e3.run()
	if v3 = e3.get(1, v3.ID); v3.State != StateRejected || v3.NeteaseStatus != "params error" {
		t.Fatalf("被拒：%+v", v3)
	}
}

// 预约上架：时刻是北京时间 YYYY-MM-DD HH:MM、至少 10 分钟之后、不超过 90 天（不对 400）；发给网易的是 "YYYY-MM-DD HH:MM:00"；
// 列表里的 appoint_online_time 是这一刻 → done。取消预约：appoint_online_time 为 null；列表里没有预约时刻了 → done。
func TestAppointOnlineAndCancel(t *testing.T) {
	e := newEnv(t)
	e.exec(`UPDATE listings SET status = 'accept' WHERE id = 1`)
	e.ne.set(item1, netease.ItemStatusAccept, "")
	e.ne.detail[item1] = initDetail(item1, "齿轮工坊", "")
	now := e.clock.Now().In(bj)
	for _, bad := range []string{"", "2026/12/20 10:00", now.Add(5 * time.Minute).Format(AppointLayout), now.Add(91 * 24 * time.Hour).Format(AppointLayout)} {
		_, err := e.s.Start(e.ctx, e.op, 1, StartInput{Kind: KindAppointOnline, AppointTime: bad})
		wantCode(t, err, "bad_appoint_time")
	}
	_, err := e.s.Start(e.ctx, e.op, 1, StartInput{Kind: KindOnline, AppointTime: now.Add(time.Hour).Format(AppointLayout)})
	wantCode(t, err, "bad_appoint_time")
	at := now.Add(26 * time.Hour).Truncate(time.Minute)
	v, err := e.s.Start(e.ctx, e.op, 1, StartInput{Kind: KindAppointOnline, AppointTime: at.Format(AppointLayout)})
	if err != nil || v.AppointTime != at.Format("2006-01-02 15:04:00") {
		t.Fatalf("发起：%v %+v", err, v)
	}
	e.run()
	if v = e.get(1, v.ID); v.State != StateDone || !strings.Contains(string(e.ne.writes[0].raw), `"appoint_online_time":"`+at.Format("2006-01-02 15:04:00")+`"`) ||
		e.ne.writes[0].op != netease.WorkAppointOnline {
		t.Fatalf("预约：%+v %s", v, e.ne.writes[0].raw)
	}
	c, err := e.s.Start(e.ctx, e.op, 1, StartInput{Kind: KindCancelAppoint})
	if err != nil {
		t.Fatal(err)
	}
	e.run()
	if c = e.get(1, c.ID); c.State != StateDone || string(e.ne.writes[1].raw) != `{"appoint_online_time":null,"op_platform":"all"}` ||
		e.ne.writes[1].op != netease.WorkAppointOnline || c.Path != "items/categories/pe/"+item1+"/appoint_online" {
		t.Fatalf("取消预约：%+v %s", c, e.ne.writes[1].raw)
	}
	// b103：作品操作读的列表把预约时刻记进上架项（作品页、提交详情的 work 给出）；取消之后清掉。没有预约时取消：按平台记的就挡
	// （no_appointment）；平台记着、网易上其实已经没有了：后台读到再挡。
	if w, _ := e.s.List(e.ctx, e.op, 1, 0, 0); w.AppointOnlineTime != "" || w.Can.CancelAppoint ||
		!hasBlocker(w.Can.Blockers[KindCancelAppoint], "no_appointment") {
		t.Fatalf("取消之后：%+v", w)
	}
	_, err = e.s.Start(e.ctx, e.op, 1, StartInput{Kind: KindCancelAppoint})
	wantBlocked(t, err, "no_appointment")
	e.exec(`UPDATE listings SET appoint_online_time = '2026-12-20 10:00:00' WHERE id = 1`)
	d, err := e.s.Start(e.ctx, e.op, 1, StartInput{Kind: KindCancelAppoint})
	if err != nil {
		t.Fatal(err)
	}
	e.run()
	if d = e.get(1, d.ID); d.State != StateFailed || d.ErrorCode != "no_appointment" || e.ne.writeCount() != 2 {
		t.Fatalf("没有预约：%+v", d)
	}
}

// b103：网易上实际的预约时刻（网页上预约的也算）记进上架项：作品页、提交详情的 work 给出；能不能取消预约按它（审核通过而没有
// 预约时刻的不能取消；状态是 appoint_online 的能）。
func TestAppointOnlineTimeRecorded(t *testing.T) {
	e := newEnv(t)
	e.exec(`UPDATE listings SET status = 'accept' WHERE id = 1`)
	e.ne.set(item1, netease.ItemStatusAccept, "")
	e.ne.items[item1].appoint = "2027-02-01 10:00:00"
	e.ne.detail[item1] = initDetail(item1, "齿轮工坊", "")
	// 预览会读列表：记下预约时刻。
	if _, err := e.s.Preview(e.ctx, e.op, 1, StartInput{Kind: KindOnline}); err != nil {
		t.Fatal(err)
	}
	w, _ := e.s.List(e.ctx, e.op, 1, 0, 0)
	if w.AppointOnlineTime != "2027-02-01 10:00:00" || !w.Can.CancelAppoint {
		t.Fatalf("网页上预约的：%+v", w)
	}
	if sum, _ := e.s.Summary(e.ctx, e.op, 1); sum == nil || sum.AppointOnlineTime != "2027-02-01 10:00:00" {
		t.Fatalf("提交详情的 work：%+v", sum)
	}
	e.exec(`UPDATE listings SET status = 'appoint_online', appoint_online_time = NULL WHERE id = 1`)
	if w, _ = e.s.List(e.ctx, e.op, 1, 0, 0); !w.Can.CancelAppoint {
		t.Fatalf("状态是 appoint_online：%+v", w.Can.Blockers[KindCancelAppoint])
	}
	if KindLabel(KindCancelAppoint) != "取消预约" {
		t.Fatalf("叫法：%s", KindLabel(KindCancelAppoint))
	}
}
