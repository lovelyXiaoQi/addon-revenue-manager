package submissions

// r16 复查（评 80ca006，"复查六"）剩的三条（b99）：N7 定结论时那一条的状态检查和了结在同一个事务里、S1 同名的不判"不是它"、
// S2 平台删掉的作品的资源包不再算"已经建成过"。S1 的复现搬自 r16 的探针（TestR16DifferentMisjudgeWithSwitchesOn），断言改成
// 正确的行为。

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"
)

// misjudgeSetup 是 r11 P1 的情形：网易其实建成了（回 502），之后详情里资源包的 md5、宣传图的地址都和回执不一样（两个前提同时
// 不成立），作品仍是 init；rename 不为空时网易上的名字改成它。等够时间、核对两次，返回那份提交和网易上建成的那件。
func misjudgeSetup(t *testing.T, se *sendEnv, rename string) (*View, string) {
	t.Helper()
	se.ne.now = func() time.Time { return se.clock.Now().Add(2 * time.Second) }
	v := se.approvedNew(newOpts{free: true})
	se.ne.failWrites("applied502")
	se.mustSend(v.ID, false)
	se.run()
	ours := se.createdItems()[0]
	d := se.ne.item(ours)
	var res []map[string]any
	_ = json.Unmarshal(d["res"], &res)
	for _, r := range res {
		r["res_info"] = map[string]any{"res_md5": "0000000000000000000000000000beef"}
	}
	var ch []map[string]any
	_ = json.Unmarshal(d["channel"], &ch)
	for _, c := range ch {
		if u, ok := c["channel_url"].(string); ok {
			c["channel_url"] = u + "?imageView&thumbnail=992x558"
		}
	}
	d["res"], _ = json.Marshal(res)
	d["channel"], _ = json.Marshal(ch)
	if rename != "" {
		d["item_name"], _ = json.Marshal(rename)
	}
	text, _ := json.Marshal(d)
	se.ne.putItem(ours, string(text))
	v = se.get(se.op, v.ID)
	se.clock.Advance(RetryWaitNew)
	v, _ = se.s.Check(se.ctx, se.op, v.ID, v.Revision)
	se.clock.Advance(RetryCheckGap)
	v, _ = se.s.Check(se.ctx, se.op, v.ID, v.Revision)
	return v, ours
}

// S1：两个开关打开（默认）时，同名（规整之后）、仍是 init、md5 与地址都对不上的新作品——判 unknown（说明里点明同名），挡着再发；
// 只能人选它算成功，网易上只有一件。改了名的同一情形照旧判"不是它"（开关打开的规则不变）。
func TestSameNameNotDifferent(t *testing.T) {
	if !matchMD5Verified || !matchURLVerified {
		t.Fatal("两个开关应默认打开")
	}
	se := newSendEnv(t)
	v, ours := misjudgeSetup(t, se, "")
	c := v.Send.Check
	if c.Outcome != CheckFound || len(c.Found) != 1 || !c.Found[0].SameName || c.Found[0].Match != MatchUnknown ||
		!strings.Contains(c.Found[0].MatchReason, "同名") || v.Send.Retry.Blocked != "found_on_netease" || v.Can.SendRetry {
		t.Fatalf("核对：%+v %+v", c, v.Send.Retry)
	}
	_, err := se.s.Resolve(se.ctx, se.op, v.ID, v.Revision, ResolveRetry, "", true)
	wantCode(t, err, "found_on_netease")
	if v, err = se.s.Resolve(se.ctx, se.op, v.ID, v.Revision, ResolveSent, ours, false); err != nil || v.State != StateSent || len(se.createdItems()) != 1 {
		t.Fatalf("算成功：%v %+v，网易上 %v", err, v.Send, se.createdItems())
	}

	se2 := newSendEnv(t)
	v2, _ := misjudgeSetup(t, se2, "网页上改了名")
	if c := v2.Send.Check; len(c.Found) != 1 || c.Found[0].SameName || c.Found[0].Match != MatchDifferent {
		t.Fatalf("改了名：%+v", c)
	}
}

// hookBases 在读某件作品的详情时先跑 onRead（模拟别人在这期间动了库）。
type hookBases struct {
	BaseSource
	item   string
	onRead func()
}

func (h *hookBases) ReadItemDetail(ctx context.Context, a int64, p, itemID string) (json.RawMessage, error) {
	if itemID == h.item && h.onRead != nil {
		f := h.onRead
		h.onRead = nil
		f()
	}
	return h.BaseSource.ReadItemDetail(ctx, a, p, itemID)
}

// N7：写之前被账号名下那一条挡住、认出来就是那次建成的，人选中它算成功——查过那一条之后、算成功之前，那一条被别处了结了：整个
// 定结论不生效（409 check_outdated），这一份仍是结果不明，那一条照别处的了结，不被改成 matched。
func TestResolveSentCreateResolvedMeanwhile(t *testing.T) {
	se := newSendEnv(t)
	v := se.approvedNew(newOpts{free: true, pkg: "同一个包"})
	se.ne.failWrites("need_check")
	se.mustSend(v.ID, false)
	se.run()
	rec, _ := loadReceipts(se.ctx, se.conn, v.ID)
	var url string
	for _, r := range rec[v.ID] {
		if r.FileType == "image" && r.URL != "" {
			url = r.URL
		}
	}
	twin := "4699000000000066666"
	se.ne.putItem(twin, `{"item_id":"`+twin+`","item_name":"青铜重工：奇思联动","status":"init","channel":[{"channel_id":3,"channel_url":"`+url+`"}]}`)
	y := se.approvedNew(newOpts{free: true, pkg: "同一个包"})
	se.mustSend(y.ID, false)
	se.run()
	v = se.get(se.op, v.ID)
	v, _ = se.s.Check(se.ctx, se.op, v.ID, v.Revision)
	if _, err := se.s.Resolve(se.ctx, se.op, v.ID, v.Revision, ResolveAbandon, "", true); err != nil {
		t.Fatal(err)
	}
	y = se.get(se.op, y.ID)
	if y.State != StateUnknown || y.Send.ErrorCode != "uncertain_create_found" || y.Send.UncertainCreateID == nil {
		t.Fatalf("挡住：%s %+v", y.State, y.Send)
	}
	createID := *y.Send.UncertainCreateID
	se.s.Bases = &hookBases{BaseSource: se.sender, item: twin, onRead: func() {
		se.exec(`UPDATE uncertain_creates SET resolved_at = 1, resolution = 'not_created', resolved_by = ? WHERE id = ?`, se.op.UserID, createID)
	}}
	_, err := se.s.Resolve(se.ctx, se.op, y.ID, y.Revision, ResolveSent, "", false)
	wantCode(t, err, "check_outdated")
	if y = se.get(se.op, y.ID); y.State != StateUnknown {
		t.Fatalf("不该算成功：%s %+v", y.State, y.Send)
	}
	if got := se.openCreates(); !slices.Equal(got, []string{itoa(v.ID) + ":not_created:"}) {
		t.Fatalf("那一条：%v", got)
	}
}

// S2：同账号已传到网易（sent）的新建用过同一个资源包，但那件作品后来被平台在网易上删掉了（作品操作里 done 的删除）——不再算
// "已经建成过"：预览、发送前检查不挡，写之前那一道也不挡，不用带 confirmed_same_package。删除没做成（failed）的照旧挡。
func TestPackageCreatedButDeleted(t *testing.T) {
	se := newSendEnv(t)
	a := se.approvedNew(newOpts{free: true, pkg: "同一个包"})
	se.mustSend(a.ID, false)
	se.run()
	if a = se.get(se.op, a.ID); a.State != StateSent || a.Send.ListingID == nil {
		t.Fatalf("A：%s %+v", a.State, a.Send)
	}
	se.exec(`INSERT INTO work_operations (listing_id, account_id, platform, item_id, kind, state, created_at, updated_at)
		VALUES (?, ?, 'pe', ?, 'delete', 'failed', 0, 0)`, *a.Send.ListingID, a.AccountID, a.Send.ItemID)
	b := se.approvedNew(newOpts{free: true, pkg: "同一个包"})
	p, _ := se.s.Preview(se.ctx, se.op, b.ID)
	if !slices.Contains(p.Blockers, "package_already_created") {
		t.Fatalf("删除没做成，照旧挡：%v", p.Blockers)
	}
	se.exec(`UPDATE work_operations SET state = 'done' WHERE kind = 'delete'`)
	if p, _ = se.s.Preview(se.ctx, se.op, b.ID); slices.Contains(p.Blockers, "package_already_created") {
		t.Fatalf("删掉了还挡：%v", p.Blockers)
	}
	if err := se.s.CheckSend(se.ctx, se.op, b.ID, b.Revision, SendOptions{}); err != nil {
		t.Fatalf("发送前检查：%v", err)
	}
	se.mustSend(b.ID, false)
	se.run()
	if b = se.get(se.op, b.ID); b.State != StateSent || se.ne.writeCount() != 2 {
		t.Fatalf("B：%s %+v", b.State, b.Send)
	}
}
