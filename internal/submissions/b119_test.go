package submissions

// b119（r22 复查九 S9-1）：同一次核对里认出了几件 same 时怎么选——有凭文件地址认出来的（url）就是它、只能选它、不要确认，同一次
// 里只凭 md5 的不能选；没有 url、只凭 md5 的一件时就是它（要确认），几件时要用 item_id 指明（400 item_id_required）。

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// twinWorks：网易其实建成了（回 502）那一件 ours，读回来的详情 keepURL 时带一个回执的地址（凭地址认得出），否则只有资源包的 md5
// 一样；另外网页上有人用同一个 zip、同一个名字又建了 extra 件（只有 md5 一样，建立时刻更晚：同名排前、新的在前，排在 ours 前面）。
// 等够时间、核对两次。
func twinWorks(t *testing.T, se *sendEnv, keepURL bool, extra ...string) (*View, string) {
	t.Helper()
	se.ne.now = func() time.Time { return se.clock.Now().Add(2 * time.Second) }
	v := se.approvedNew(newOpts{free: true})
	se.ne.failWrites("applied502")
	se.mustSend(v.ID, false)
	se.run()
	ours := se.createdItems()[0]
	md5 := se.packageMD5(v.ID)
	url := "https://x19.fp.ps.netease.com/file/elsewhere.png"
	if keepURL {
		url = se.imageURLOf(v.ID)
	}
	d := se.ne.item(ours)
	d["res"], _ = json.Marshal([]any{map[string]any{"res_info": map[string]any{"res_md5": md5}}})
	d["channel"], _ = json.Marshal([]any{map[string]any{"channel_id": 3, "channel_url": url}})
	text, _ := json.Marshal(d)
	se.ne.putItem(ours, string(text))
	for i, id := range extra {
		at := se.clock.Now().Add(time.Duration(i+1) * time.Minute).UTC().Format("2006-01-02T15:04:05.000000+00:00")
		name, _ := json.Marshal(v.Title)
		se.ne.putItem(id, `{"item_id":"`+id+`","item_name":`+string(name)+`,"status":"init","create_time":"`+at+`",`+
			`"res":[{"res_info":{"res_md5":"`+md5+`"}}],"channel":[{"channel_id":3,"channel_url":"https://x19.fp.ps.netease.com/file/hand-`+id+`.png"}]}`)
	}
	v = se.get(se.op, v.ID)
	se.clock.Advance(RetryWaitNew)
	v, _ = se.s.Check(se.ctx, se.op, v.ID, v.Revision)
	se.clock.Advance(RetryCheckGap)
	v, _ = se.s.Check(se.ctx, se.op, v.ID, v.Revision)
	return v, ours
}

func matchesOf(found []CheckItem) string {
	var out []string
	for _, it := range found {
		out = append(out, it.ItemID[len(it.ItemID)-3:]+":"+it.Match+"/"+it.MatchBy)
	}
	return strings.Join(out, " ")
}

// url 与 md5 并存、md5 那件排在前面：选 url 那件不要确认，不给 item_id 也是它；选 md5 那件 400。
func TestResolveSentURLBeatsMD5(t *testing.T) {
	se := newSendEnv(t)
	hand := "4600000000000000447"
	v, ours := twinWorks(t, se, true, hand)
	f := v.Send.Check.Found
	if len(f) != 2 || f[0].ItemID != hand || f[0].MatchBy != MatchByMD5 || f[1].ItemID != ours || f[1].MatchBy != MatchByURL {
		t.Fatalf("核对：%s", matchesOf(f))
	}
	_, err := se.s.Resolve(se.ctx, se.op, v.ID, v.Revision, ResolveSent, hand, true)
	wantCode(t, err, "bad_item_id")
	if err := se.s.CheckResolve(se.ctx, se.op, v.ID, v.Revision, ResolveSent, ours, false); err != nil {
		t.Fatalf("选凭地址认出来的那件不要确认：%v", err)
	}
	if v, err = se.s.Resolve(se.ctx, se.op, v.ID, v.Revision, ResolveSent, "", false); err != nil || v.State != StateSent || v.Send.ItemID != ours {
		t.Fatalf("不给 item_id 就是凭地址认出来的那件：%v %+v", err, v)
	}
}

// 两件只凭 md5 认出来的：不给 item_id 400 item_id_required（说明里列出这两件）；给了别的 400 bad_item_id；给其中一件、不带确认
// 400 confirmation_required；带了确认才算成功。
func TestResolveSentTwoMD5NeedsItemID(t *testing.T) {
	se := newSendEnv(t)
	hand := "4600000000000000448"
	v, ours := twinWorks(t, se, false, hand)
	f := v.Send.Check.Found
	if len(f) != 2 || f[0].MatchBy != MatchByMD5 || f[1].MatchBy != MatchByMD5 {
		t.Fatalf("核对：%s", matchesOf(f))
	}
	_, err := se.s.Resolve(se.ctx, se.op, v.ID, v.Revision, ResolveSent, "", true)
	wantCode(t, err, "item_id_required")
	if !strings.Contains(err.Error(), hand) || !strings.Contains(err.Error(), ours) {
		t.Fatalf("说明里列出这两件：%v", err)
	}
	_, err = se.s.Resolve(se.ctx, se.op, v.ID, v.Revision, ResolveSent, "4600000000000000999", true)
	wantCode(t, err, "bad_item_id")
	_, err = se.s.Resolve(se.ctx, se.op, v.ID, v.Revision, ResolveSent, ours, false)
	wantCode(t, err, "confirmation_required")
	if v, err = se.s.Resolve(se.ctx, se.op, v.ID, v.Revision, ResolveSent, ours, true); err != nil || v.State != StateSent || v.Send.ItemID != ours {
		t.Fatalf("指明、带确认：%v %+v", err, v)
	}
}

// 一件只凭 md5 认出来的：不给 item_id 就是它，要带确认（同 b117 的 TestResolveSentMD5OnlyNeedsConfirm，这里只看不给 item_id 的那一支）。
func TestResolveSentOneMD5(t *testing.T) {
	se := newSendEnv(t)
	v, ours := twinWorks(t, se, false)
	if f := v.Send.Check.Found; len(f) != 1 || f[0].MatchBy != MatchByMD5 {
		t.Fatalf("核对：%s", matchesOf(f))
	}
	_, err := se.s.Resolve(se.ctx, se.op, v.ID, v.Revision, ResolveSent, "", false)
	wantCode(t, err, "confirmation_required")
	if v, err = se.s.Resolve(se.ctx, se.op, v.ID, v.Revision, ResolveSent, "", true); err != nil || v.Send.ItemID != ours {
		t.Fatalf("带确认：%v %+v", err, v)
	}
}

// 未了结的新建：基线之后凭地址认出了一件、另有一件只凭 md5 的——not_created 的说明只说凭地址的那件；matched 选 md5 那件 400，
// 选凭地址的那件不要确认。
func TestUncertainMatchedURLBeatsMD5(t *testing.T) {
	se := newSendEnv(t)
	v, id := uncertainAccount(t, se)
	md5 := se.packageMD5(v.ID)
	byURL, byMD5 := "4600000000000000451", "4600000000000000452"
	se.ne.putItem(byMD5, `{"item_id":"`+byMD5+`","item_name":"网页上用同一个包建的","status":"init","res":[{"res_info":{"res_md5":"`+md5+`"}}],`+
		`"channel":[{"channel_id":3,"channel_url":"https://x19.fp.ps.netease.com/file/hand.png"}]}`)
	se.ne.putItem(byURL, `{"item_id":"`+byURL+`","item_name":"那次建成的","status":"init","res":[{"res_info":{"res_md5":"`+md5+`"}}],`+
		`"channel":[{"channel_id":3,"channel_url":"`+se.imageURLOf(v.ID)+`"}]}`)
	se.clock.Advance(UncertainWait)
	list, err := se.s.UncertainCreates(se.ctx, se.op, v.AccountID)
	if err != nil || len(list.Items) != 1 {
		t.Fatalf("列出：%v %+v", err, list)
	}
	it := list.Items[0]
	if len(it.Blockers.NotCreated) != 1 || it.Blockers.NotCreated[0].Code != "same_found" || !strings.Contains(it.Blockers.NotCreated[0].Detail, byURL) ||
		strings.Contains(it.Blockers.NotCreated[0].Detail, byMD5) {
		t.Fatalf("说明：%+v", it.Blockers.NotCreated)
	}
	_, err = se.s.ResolveUncertain(se.ctx, se.op, v.AccountID, id, UncertainResolveInput{Decision: DecisionMatched, ItemID: byMD5, ConfirmedPlatformCreated: true})
	wantCode(t, err, "bad_item_id")
	got, err := se.s.ResolveUncertain(se.ctx, se.op, v.AccountID, id, UncertainResolveInput{Decision: DecisionMatched, ItemID: byURL})
	if err != nil || got.MatchedItemID != byURL {
		t.Fatalf("选凭地址的那件：%v %+v", err, got)
	}
}
