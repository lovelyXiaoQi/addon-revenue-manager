package submissions

// b117：same 按凭什么认出来的分两种（match_by）。文件的地址相同（url）——认出了那次建成的作品，只能选中它；只有资源包的 md5 相同
// （md5）——可能是那次建成的，也可能是有人在网易的网页上用同一个 zip 另建的：不许再发照旧，算成功并选中它要带
// confirmed_platform_created。

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestMatchMarksBy(t *testing.T) {
	m := receiptMarks{MD5s: []string{"aaaa0000"}, URLs: []string{"https://x19.fp.ps.netease.com/file/1"}}
	detail := func(md5, url string) json.RawMessage {
		d := map[string]any{}
		if md5 != "" {
			d["res"] = []any{map[string]any{"res_info": map[string]any{"res_md5": md5}}}
		}
		if url != "" {
			d["channel"] = []any{map[string]any{"channel_id": 3, "channel_url": url}}
		}
		b, _ := json.Marshal(d)
		return b
	}
	for name, c := range map[string]struct {
		d               json.RawMessage
		match, by, text string
	}{
		"只有地址相同":    {detail("bbbb", m.URLs[0]), MatchSame, MatchByURL, "地址"},
		"只有 md5 相同": {detail("aaaa0000", "https://x19.fp.ps.netease.com/file/2"), MatchSame, MatchByMD5, "也可能是有人用同一个资源包另建的"},
		"两样都中":      {detail("aaaa0000", m.URLs[0]), MatchSame, MatchByURL, "地址"},
		"都不同":       {detail("bbbb", "https://x19.fp.ps.netease.com/file/2"), MatchDifferent, "", "不同"},
	} {
		match, why, by := matchMarksBy(m, c.d)
		if match != c.match || by != c.by || !strings.Contains(why, c.text) {
			t.Errorf("%s：%s %s %q", name, match, by, why)
		}
	}
	// b117 之前记下的认作品结果没有 by：按说明的文字补。
	for why, want := range map[string]string{"有一个文件的地址和这份提交的回执一样": MatchByURL, "资源包的 md5 和这份提交传的一样": MatchByMD5} {
		if got := (matchResult{Match: MatchSame, Why: why}).by(); got != want {
			t.Errorf("%q → %q", why, got)
		}
	}
	if got := (matchResult{Match: MatchUnknown, Why: "地址"}).by(); got != "" {
		t.Errorf("不是 same 没有 by：%q", got)
	}
}

// packageMD5 是提交 id 的资源包回执里的 md5。
func (se *sendEnv) packageMD5(id int64) string {
	se.t.Helper()
	var body string
	if err := se.conn.QueryRow(`SELECT r.body FROM submission_receipts r JOIN submission_files f ON f.id = r.file_id
		WHERE r.submission_id = ? AND f.role = 'package'`, id).Scan(&body); err != nil {
		se.t.Fatal(err)
	}
	return receiptMD5(body)
}

// twinSetup：网易其实建成了（回 502），读回来的详情里资源包的 md5 和回执一样，宣传图的地址和回执一样（keepURLs）或者不一样；
// 等够时间、核对两次。
func twinSetup(t *testing.T, se *sendEnv, keepURLs bool) (*View, string) {
	t.Helper()
	se.ne.now = func() time.Time { return se.clock.Now().Add(2 * time.Second) }
	v := se.approvedNew(newOpts{free: true})
	se.ne.failWrites("applied502")
	se.mustSend(v.ID, false)
	se.run()
	ours := se.createdItems()[0]
	url := "https://x19.fp.ps.netease.com/file/elsewhere.png"
	if keepURLs {
		url = se.imageURLOf(v.ID)
	}
	d := se.ne.item(ours)
	d["res"], _ = json.Marshal([]any{map[string]any{"res_info": map[string]any{"res_md5": se.packageMD5(v.ID)}}})
	d["channel"], _ = json.Marshal([]any{map[string]any{"channel_id": 3, "channel_url": url}})
	text, _ := json.Marshal(d)
	se.ne.putItem(ours, string(text))
	v = se.get(se.op, v.ID)
	se.clock.Advance(RetryWaitNew)
	v, _ = se.s.Check(se.ctx, se.op, v.ID, v.Revision)
	se.clock.Advance(RetryCheckGap)
	v, _ = se.s.Check(se.ctx, se.op, v.ID, v.Revision)
	return v, ours
}

// 只凭 md5 认出来的：found 里 match_by md5、说"可能是"；不许再发；算成功不带 confirmed_platform_created 400，带了才算成功（审计记下）。
// 凭地址认出来的照旧不用确认。
func TestResolveSentMD5OnlyNeedsConfirm(t *testing.T) {
	se := newSendEnv(t)
	v, ours := twinSetup(t, se, false)
	c := v.Send.Check
	if len(c.Found) != 1 || c.Found[0].Match != MatchSame || c.Found[0].MatchBy != MatchByMD5 || !strings.Contains(c.Found[0].MatchReason, "可能是") ||
		v.Send.Retry.Blocked != "found_on_netease" {
		t.Fatalf("核对：%+v %+v", c, v.Send.Retry)
	}
	_, err := se.s.Resolve(se.ctx, se.op, v.ID, v.Revision, ResolveRetry, "", true)
	wantCode(t, err, "found_on_netease")
	wantCode(t, se.s.CheckResolve(se.ctx, se.op, v.ID, v.Revision, ResolveSent, "", false), "confirmation_required")
	_, err = se.s.Resolve(se.ctx, se.op, v.ID, v.Revision, ResolveSent, ours, false)
	wantCode(t, err, "confirmation_required")
	if v, err = se.s.Resolve(se.ctx, se.op, v.ID, v.Revision, ResolveSent, "", true); err != nil || v.State != StateSent || v.Send.ItemID != ours {
		t.Fatalf("带了确认：%v %+v", err, v)
	}
	var detail string
	_ = se.conn.QueryRow(`SELECT detail FROM audit_log WHERE action = ? ORDER BY id DESC LIMIT 1`, ActionSendResolved).Scan(&detail)
	if !strings.Contains(detail, `"confirmed_platform_created":true`) {
		t.Fatalf("审计：%s", detail)
	}

	se2 := newSendEnv(t)
	v2, ours2 := twinSetup(t, se2, true)
	if f := v2.Send.Check.Found; len(f) != 1 || f[0].MatchBy != MatchByURL {
		t.Fatalf("凭地址：%+v", f)
	}
	if v2, err = se2.s.Resolve(se2.ctx, se2.op, v2.ID, v2.Revision, ResolveSent, "", false); err != nil || v2.Send.ItemID != ours2 {
		t.Fatalf("凭地址认出来的不用确认：%v %+v", err, v2)
	}
}

// 账号名下未了结的新建：网页上有人用同一个 zip 建了一件（文件地址都不同、资源包 md5 一样）——不能了结成没建成（same_found，说明里
// 说"可能是…另建的"）；选中它（matched）要带 confirmed_platform_created。
func TestUncertainMatchedMD5OnlyNeedsConfirm(t *testing.T) {
	se := newSendEnv(t)
	v, id := uncertainAccount(t, se)
	twin := "4600000000000000445"
	se.ne.putItem(twin, `{"item_id":"`+twin+`","item_name":"网页上用同一个包建的","status":"init","res":[{"res_info":{"res_md5":"`+se.packageMD5(v.ID)+`"}}],`+
		`"channel":[{"channel_id":3,"channel_url":"https://x19.fp.ps.netease.com/file/elsewhere.png"}]}`)
	se.clock.Advance(UncertainWait)
	list, err := se.s.UncertainCreates(se.ctx, se.op, v.AccountID)
	if err != nil || len(list.Items) != 1 {
		t.Fatalf("列出：%v %+v", err, list)
	}
	it := list.Items[0]
	if len(it.Found) != 1 || it.Found[0].Match != MatchSame || it.Found[0].MatchBy != MatchByMD5 || it.Can.NotCreated ||
		len(it.Blockers.NotCreated) != 1 || it.Blockers.NotCreated[0].Code != "same_found" || !strings.Contains(it.Blockers.NotCreated[0].Detail, "另建") {
		t.Fatalf("那一条：%+v", it)
	}
	_, err = se.s.ResolveUncertain(se.ctx, se.op, v.AccountID, id, UncertainResolveInput{Decision: DecisionNotCreated, ConfirmedNotOnNetease: true})
	wantCode(t, err, "same_found")
	_, err = se.s.ResolveUncertain(se.ctx, se.op, v.AccountID, id, UncertainResolveInput{Decision: DecisionMatched, ItemID: twin})
	wantCode(t, err, "confirmation_required")
	got, err := se.s.ResolveUncertain(se.ctx, se.op, v.AccountID, id, UncertainResolveInput{Decision: DecisionMatched, ItemID: twin,
		ConfirmedPlatformCreated: true})
	if err != nil || got.Resolution != DecisionMatched || got.MatchedItemID != twin {
		t.Fatalf("选中：%v %+v", err, got)
	}
	var detail string
	_ = se.conn.QueryRow(`SELECT detail FROM audit_log WHERE action = ? AND target = ?`, ActionUncertainResolved, itoa(id)).Scan(&detail)
	if !strings.Contains(detail, `"confirmed_platform_created":true`) {
		t.Fatalf("审计：%s", detail)
	}
}
