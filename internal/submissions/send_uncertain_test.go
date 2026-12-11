package submissions

// r11 评审（复查二，评 1b24674）的修复（b87）：P1 "不是它"先关掉、P3 账号名下未了结的新建的手动了结、P4 开关关着时副包 / 主包
// 先不让更新；另有新建传到网易之后详情的形状（component_id、send.listing_id、send.started_by_name）。复现搬自 r11 的探针，断言
// 改成正确的行为。

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
)

// withMatchVerified 把"认作品的两个前提"开关切成给定的值，测完关回去（这一版默认都关着）。
func withMatchVerified(t *testing.T, md5, url bool) {
	t.Helper()
	m, u := matchMD5Verified, matchURLVerified
	matchMD5Verified, matchURLVerified = md5, url
	t.Cleanup(func() { matchMD5Verified, matchURLVerified = m, u })
}

// P1：same 只要任一样相同、不靠前提；"不是它"只凭核实了的前提——都关着时一律 unknown（说明里写明这一版只认"就是它"），
// 只开 md5 就只凭 md5、只开地址就只凭地址，都开着要两样都比过、都不同。
func TestMatchMarksPremises(t *testing.T) {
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
	other, otherURL := "bbbb1111", "https://x19.fp.ps.netease.com/file/2"
	cases := []struct {
		md5, url  bool
		d         json.RawMessage
		want, why string
	}{
		{false, false, detail("AAAA0000", ""), MatchSame, "md5"},
		{false, false, detail("", m.URLs[0]), MatchSame, "地址"},
		{false, false, detail(other, otherURL), MatchUnknown, "这一版只认"},
		{false, false, detail("", ""), MatchUnknown, "没有可比的"},
		{true, false, detail(other, ""), MatchDifferent, "md5 不同"},
		{true, false, detail("", otherURL), MatchUnknown, "没有可比的"},
		{false, true, detail("", otherURL), MatchDifferent, "地址没有一个相同"},
		{false, true, detail(other, ""), MatchUnknown, "没有可比的"},
		{true, true, detail(other, otherURL), MatchDifferent, "也没有一个相同"},
		{true, true, detail(other, ""), MatchUnknown, "没有可比的"},
	}
	withMatchVerified(t, true, true)
	for i, c := range cases {
		matchMD5Verified, matchURLVerified = c.md5, c.url
		got, why := matchMarks(m, c.d)
		if got != c.want || !strings.Contains(why, c.why) {
			t.Errorf("%d（md5 %v、地址 %v）：%s %s", i, c.md5, c.url, got, why)
		}
	}
}

// b94：两个前提默认打开（真机核实过：1 件作品、2 次读、10 个地址 + 1 个 md5）。结果不明之后网页上建了一件不相干的 init 作品（md5、
// 地址都比过、都不同）→ different，不挡；同样的作品要是已经提审（不是 init）→ unknown，挡着。
func TestMatchDefaultOn(t *testing.T) {
	if !matchMD5Verified || !matchURLVerified {
		t.Fatal("两个开关应默认打开")
	}
	for status, want := range map[string]string{"init": MatchDifferent, "reviewing": MatchUnknown} {
		se := newSendEnv(t)
		v := se.approvedNew(newOpts{free: true})
		se.ne.failWrites("502")
		se.mustSend(v.ID, false)
		se.run()
		other := "4600000000000000555"
		se.ne.putItem(other, `{"item_id":"`+other+`","item_name":"网页上建的别的","status":"`+status+`","res":[{"res_info":{"res_md5":"0123456789abcdef0123456789abcdef"}}],
			"channel":[{"channel_id":5,"channel_url":"https://x19.fp.ps.netease.com/file/elsewhere"}]}`)
		v = se.get(se.op, v.ID)
		v, _ = se.s.Check(se.ctx, se.op, v.ID, v.Revision)
		if c := v.Send.Check; len(c.Found) != 1 || c.Found[0].Match != want {
			t.Fatalf("%s：%+v", status, c)
		}
	}
}

// P1 的复现（原 TestR11DifferentMisjudge）：网易上建成的就是这一件，但详情里资源包的 md5、宣传图的地址都和回执不一样（两个前提
// 都不成立时）。这一版不判 different：认不出（unknown），挡着再发，网易上只有一件。
func TestDifferentNotConcluded(t *testing.T) {
	withMatchVerified(t, false, false) // 两个前提都关着时（b94 起默认打开）
	se := newSendEnv(t)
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
	text, _ := json.Marshal(d)
	se.ne.putItem(ours, string(text))
	v = se.get(se.op, v.ID)
	se.clock.Advance(RetryWaitNew)
	v, _ = se.s.Check(se.ctx, se.op, v.ID, v.Revision)
	se.clock.Advance(RetryCheckGap)
	v, _ = se.s.Check(se.ctx, se.op, v.ID, v.Revision)
	c := v.Send.Check
	if c.Outcome != CheckFound || len(c.Found) != 1 || c.Found[0].Match != MatchUnknown || !strings.Contains(c.Found[0].MatchReason, "这一版只认") ||
		v.Send.Retry.Blocked != "found_on_netease" || v.Can.SendRetry {
		t.Fatalf("核对：%+v %+v", c, v.Send.Retry)
	}
	_, err := se.s.Resolve(se.ctx, se.op, v.ID, v.Revision, ResolveRetry, "", true)
	wantCode(t, err, "found_on_netease")
	// 只能人选它算成功。
	if v, err = se.s.Resolve(se.ctx, se.op, v.ID, v.Revision, ResolveSent, ours, false); err != nil || v.State != StateSent || len(se.createdItems()) != 1 {
		t.Fatalf("算成功：%v %+v，网易上 %v", err, v.Send, se.createdItems())
	}
}

// uncertainAccount 是：一份新建写了、结果不明（502、没生效），核对后放弃——账号名下留下一条未了结的新建。返回那份提交和记录的编号。
func uncertainAccount(t *testing.T, se *sendEnv) (*View, int64) {
	t.Helper()
	v := se.approvedNew(newOpts{free: true})
	se.ne.failWrites("502")
	se.mustSend(v.ID, false)
	se.run()
	v = se.get(se.op, v.ID)
	v, _ = se.s.Check(se.ctx, se.op, v.ID, v.Revision)
	v, err := se.s.Resolve(se.ctx, se.op, v.ID, v.Revision, ResolveAbandon, "", true)
	if err != nil {
		t.Fatalf("放弃：%v", err)
	}
	var id int64
	if err := se.conn.QueryRow(`SELECT id FROM uncertain_creates WHERE submission_id = ?`, v.ID).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return v, id
}

// P3 的复现（原 TestR11AccountPermanentlyBlocked）：那次其实没建成、提交被放弃；之后网页上建了一件没有资源包、没有宣传图的作品
// （前置模组）——认不出，这个账号别的新建都不写（send.uncertain_create_id 指着那一条）。手动了结：列出来（基线之后新出现的全部
// 作品和认法、离那次写多久、能不能了结和原因）；不到 24 小时 409 resolve_too_soon（带 Retry-After）、没带确认字段 400；满 24 小时、
// 列表完整、没有同名的、带确认字段才了结成 not_created（记下了结的人，审计列出当时的全部作品编号）；之后别的新建照常发。
func TestUncertainCreateManualResolve(t *testing.T) {
	se := newSendEnv(t)
	v, id := uncertainAccount(t, se)
	shell := "4600000000000000444"
	se.ne.putItem(shell, `{"item_id":"`+shell+`","item_name":"青铜重工前置","status":"online","pri_type":9}`)
	w := se.approvedNew(newOpts{free: true})
	se.exec(`UPDATE submissions SET form = json_set(form, '$.item_name', '另一件完全不同的作品') WHERE id = ?`, w.ID)
	se.mustSend(w.ID, false)
	se.run()
	if w = se.get(se.op, w.ID); w.State != StateFailed || w.Send.ErrorCode != "uncertain_create_unresolved" || w.Send.UncertainCreateID == nil ||
		*w.Send.UncertainCreateID != id {
		t.Fatalf("挡住：%s %+v", w.State, w.Send)
	}
	_, err := se.s.UncertainCreates(se.ctx, Actor{UserID: se.owner.UserID}, v.AccountID)
	wantCode(t, err, "forbidden")
	_, err = se.s.UncertainCreates(se.ctx, se.op, 999)
	wantCode(t, err, "not_found")
	list, err := se.s.UncertainCreates(se.ctx, se.op, v.AccountID)
	if err != nil || len(list.Items) != 1 || !list.ListComplete || list.ReadAt == 0 {
		t.Fatalf("列出：%v %+v", err, list)
	}
	it := list.Items[0]
	if it.ID != id || it.SubmissionID == nil || *it.SubmissionID != v.ID || it.SubmissionState != StateCancelled || it.ItemName != "青铜重工：奇思联动" ||
		len(it.Found) != 1 || it.Found[0].ItemID != shell || it.Found[0].Match != MatchUnknown || it.Can.NotCreated || !it.Can.Matched ||
		len(it.Blockers.NotCreated) != 1 || it.Blockers.NotCreated[0].Code != "resolve_too_soon" || it.ResolvableAt != it.FirstWriteAt+int64(UncertainWait/time.Second) {
		t.Fatalf("那一条：%+v", it)
	}
	in := UncertainResolveInput{Decision: DecisionNotCreated}
	wantCode(t, se.s.CheckResolveUncertain(se.ctx, se.op, v.AccountID, id, in), "confirmation_required")
	in.ConfirmedNotOnNetease = true
	err = se.s.CheckResolveUncertain(se.ctx, se.op, v.AccountID, id, in)
	var re *RetryError
	if !errors.As(err, &re) || re.After <= 0 {
		t.Fatalf("不到 24 小时：%v", err)
	}
	wantCode(t, err, "resolve_too_soon")
	wantCode(t, se.s.CheckResolveUncertain(se.ctx, se.op, v.AccountID+1, id, in), "not_found")
	wantCode(t, se.s.CheckResolveUncertain(se.ctx, se.op, v.AccountID, id, UncertainResolveInput{Decision: "gone"}), "bad_decision")
	se.clock.Advance(UncertainWait)
	// 列表不完整：不了结。
	se.lossy(shell)
	_, err = se.s.ResolveUncertain(se.ctx, se.op, v.AccountID, id, in)
	wantCode(t, err, "list_incomplete")
	se.lossy()
	got, err := se.s.ResolveUncertain(se.ctx, se.op, v.AccountID, id, in)
	if err != nil || got.Resolution != DecisionNotCreated || got.ResolvedAt == nil || got.Can.NotCreated {
		t.Fatalf("了结：%v %+v", err, got)
	}
	var by int64
	_ = se.conn.QueryRow(`SELECT COALESCE(resolved_by, 0) FROM uncertain_creates WHERE id = ?`, id).Scan(&by)
	var detail string
	_ = se.conn.QueryRow(`SELECT detail FROM audit_log WHERE action = ? AND target = ?`, ActionUncertainResolved, itoa(id)).Scan(&detail)
	if by != se.op.UserID || !strings.Contains(detail, shell) || !strings.Contains(detail, `"not_created"`) || !strings.Contains(detail, `"confirmed_not_on_netease":true`) {
		t.Fatalf("了结的人、审计：%d %s", by, detail)
	}
	_, err = se.s.ResolveUncertain(se.ctx, se.op, v.AccountID, id, in)
	wantCode(t, err, "already_resolved")
	if list, _ = se.s.UncertainCreates(se.ctx, se.op, v.AccountID); len(list.Items) != 0 {
		t.Fatalf("了结之后还列着：%+v", list)
	}
	se.mustSend(w.ID, false)
	se.run()
	if w = se.get(se.op, w.ID); w.State != StateSent || w.Send.UncertainCreateID != nil {
		t.Fatalf("了结之后：%s %+v", w.State, w.Send)
	}
}

// P3：基线之后新出现的作品里有同名的——不能了结成没建成（409 same_name_found），只能选中它（matched）；选的要是新出现的、不是
// 平台自己发过的（400 bad_item_id）。那份提交还没定结论时由它自己定（409 submission_open）。
func TestUncertainCreateSameNameOnlyMatched(t *testing.T) {
	se := newSendEnv(t)
	v := se.approvedNew(newOpts{free: true})
	se.ne.failWrites("502")
	se.mustSend(v.ID, false)
	se.run()
	var id int64
	_ = se.conn.QueryRow(`SELECT id FROM uncertain_creates`).Scan(&id)
	in := UncertainResolveInput{Decision: DecisionNotCreated, ConfirmedNotOnNetease: true}
	se.clock.Advance(UncertainWait)
	wantCode(t, se.s.CheckResolveUncertain(se.ctx, se.op, v.AccountID, id, in), "submission_open")
	list, _ := se.s.UncertainCreates(se.ctx, se.op, v.AccountID)
	if len(list.Items) != 1 || list.Items[0].Can.NotCreated || list.Items[0].Can.Matched || list.Items[0].Blockers.Matched[0].Code != "submission_open" {
		t.Fatalf("提交还没定结论：%+v", list)
	}
	v = se.get(se.op, v.ID)
	v, _ = se.s.Check(se.ctx, se.op, v.ID, v.Revision)
	if _, err := se.s.Resolve(se.ctx, se.op, v.ID, v.Revision, ResolveAbandon, "", true); err != nil {
		t.Fatal(err)
	}
	twin := "4600000000000000445"
	se.ne.putItem(twin, `{"item_id":"`+twin+`","item_name":"青铜重工：奇思联动","status":"init"}`)
	list, _ = se.s.UncertainCreates(se.ctx, se.op, v.AccountID)
	if it := list.Items[0]; it.Can.NotCreated || !it.Can.Matched || !slices.Equal(it.SameName, []string{twin}) ||
		!slices.ContainsFunc(it.Blockers.NotCreated, func(b Blocker) bool { return b.Code == "same_name_found" }) {
		t.Fatalf("同名：%+v", it)
	}
	_, err := se.s.ResolveUncertain(se.ctx, se.op, v.AccountID, id, in)
	wantCode(t, err, "same_name_found")
	_, err = se.s.ResolveUncertain(se.ctx, se.op, v.AccountID, id, UncertainResolveInput{Decision: DecisionMatched, ItemID: "4600000000000000999"})
	wantCode(t, err, "bad_item_id")
	got, err := se.s.ResolveUncertain(se.ctx, se.op, v.AccountID, id, UncertainResolveInput{Decision: DecisionMatched, ItemID: twin})
	if err != nil || got.Resolution != DecisionMatched || got.MatchedItemID != twin {
		t.Fatalf("选中：%v %+v", err, got)
	}
	if got := se.openCreates(); !slices.Equal(got, []string{itoa(v.ID) + ":matched:" + twin}) {
		t.Fatalf("%v", got)
	}
}

// P4 的复现（原 TestR11KeptDLCSentOnUpdate）：开关关着时，网易上已经是副包的作品做更新——预览里是 blocker、发送 409 send_blocked
// （dlc_roundtrip_unverified）；审批时还不是、写之前读到最新详情是副包的，不写（failed，同一个代号）。提交审批不挡。
func TestDLCRoundtripBlocked(t *testing.T) {
	se := newSendEnv(t)
	se.dlcWorks()
	se.ne.putItem(item1, slaveDetail(item1, masterItem, "4600000000000000081", "4600000000000000082"))
	se.manualBases = true
	sub := se.newDraft(se.owner, KindUpdate, 1)
	se.runBases()
	se.mustSave(se.owner, sub.ID, rawPatch(FieldInfo, `"<p>只改详情</p>"`, FieldUpdateSummary, `"修个错字"`))
	if v := se.get(se.owner, sub.ID); slices.Contains(v.Blockers, "dlc_roundtrip_unverified") {
		t.Fatalf("提交审批不该挡：%v", v.Blockers)
	}
	se.exec(`UPDATE submissions SET state = 'approved', revision = revision + 1 WHERE id = ?`, sub.ID)
	p, err := se.s.Preview(se.ctx, se.op, sub.ID)
	if err != nil || !slices.Contains(p.Blockers, "dlc_roundtrip_unverified") || !strings.Contains(p.BlockerDetails["dlc_roundtrip_unverified"], "副包 / 主包") {
		t.Fatalf("预览：%v %+v", err, p.Blockers)
	}
	v := se.get(se.op, sub.ID)
	if v.Can.Send != true {
		t.Fatalf("%+v", v.Can)
	}
	_, err = se.s.Send(se.ctx, se.op, v.ID, v.Revision, false)
	wantCode(t, err, "send_blocked")
	var be *SendBlockedError
	if !errors.As(err, &be) || !slices.Contains(be.Codes, "dlc_roundtrip_unverified") {
		t.Fatalf("%v", err)
	}
	// 审批时不设、之后在网页上挂成了副包：写之前读到的最新详情是副包，不写。
	se2 := newSendEnv(t)
	se2.dlcWorks()
	w := se2.approvedUpdate()
	se2.ne.putItem(item1, slaveDetail(item1, masterItem))
	se2.mustSend(w.ID, false)
	se2.run()
	if w = se2.get(se2.op, w.ID); w.State != StateFailed || w.Send.ErrorCode != "dlc_roundtrip_unverified" || se2.ne.writeCount() != 0 {
		t.Fatalf("写之前：%s %+v", w.State, w.Send)
	}
}

// 新建传到网易之后的形状：提交顶层的 component_id 是挂上的组件，send.listing_id 是挂上的上架项（同一个组件），
// send.started_by_name 是发起的人现在的显示名（账号删了为 null）。
func TestSentNewShape(t *testing.T) {
	se := newSendEnv(t)
	v := se.approvedNew(newOpts{free: true})
	if v.ComponentID != nil {
		t.Fatalf("没发之前：%v", *v.ComponentID)
	}
	se.mustSend(v.ID, false)
	se.run()
	v = se.get(se.op, v.ID)
	if v.State != StateSent || v.Send.ListingID == nil || v.ComponentID == nil || v.Send.StartedByName == nil || *v.Send.StartedByName == "" {
		t.Fatalf("%s %+v component %v", v.State, v.Send, v.ComponentID)
	}
	var comp int64
	if err := se.conn.QueryRow(`SELECT component_id FROM listings WHERE id = ?`, *v.Send.ListingID).Scan(&comp); err != nil || comp != *v.ComponentID {
		t.Fatalf("组件：%d %v", comp, err)
	}
	var name string
	_ = se.conn.QueryRow(`SELECT display_name FROM users WHERE id = ?`, se.op.UserID).Scan(&name)
	if *v.Send.StartedByName != name {
		t.Fatalf("发起人：%s", *v.Send.StartedByName)
	}
	// 列表里同样。
	list, err := se.s.List(se.ctx, se.op, ListFilter{})
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range list.Items {
		if it.ID == v.ID && (it.ComponentID == nil || *it.ComponentID != comp) {
			t.Fatalf("列表：%v", it.ComponentID)
		}
	}
	se.exec(`UPDATE submission_sends SET started_by = NULL WHERE submission_id = ?`, v.ID)
	if v = se.get(se.op, v.ID); v.Send.StartedByName != nil || !v.Send.StartedByDeleted {
		t.Fatalf("账号删了：%+v", v.Send)
	}
}

// 模组标签最多 tag_limit 个（真机 2026-12-10：表单配置 item_tag_limit 3；发了 5 个网易不报错、只留 3 个）：保存不拦，提交审批前的
// 检查挡（blocker tags），发送前同样挡（已批准的旧提交也不发）；配置没读到时按 3；配置里给了别的上限按它。
func TestTagLimit(t *testing.T) {
	se := newSendEnv(t)
	v := se.approvedNew(newOpts{free: true})
	five := `[{"name":"生存"},{"name":"武器"},{"name":"一"},{"name":"二"},{"name":"三"}]`
	se.exec(`UPDATE submissions SET form = json_set(form, '$.tags', json(?)) WHERE id = ?`, five, v.ID)
	v = se.get(se.op, v.ID)
	p, err := se.s.Preview(se.ctx, se.op, v.ID)
	if err != nil || !slices.Contains(p.Blockers, "tags") || !strings.Contains(p.BlockerDetails["tags"], "最多 3 个") {
		t.Fatalf("预览：%v %v %v", err, p.Blockers, p.BlockerDetails)
	}
	_, err = se.s.Send(se.ctx, se.op, v.ID, v.Revision, false)
	var be *SendBlockedError
	if !errors.As(err, &be) || !slices.Contains(be.Codes, "tags") {
		t.Fatalf("发送：%v", err)
	}
	// 配置里给了 5：放行。
	se.opts.mu.Lock()
	se.opts.o.TagLimit = 5
	se.opts.mu.Unlock()
	if p, _ = se.s.Preview(se.ctx, se.op, v.ID); slices.Contains(p.Blockers, "tags") {
		t.Fatalf("上限 5：%v", p.Blockers)
	}
	// 草稿：保存不拦，提交审批前的检查挡；配置没读到时按 3。
	se.opts.mu.Lock()
	se.opts.o = EmptyOptions(SlotsPending)
	se.opts.mu.Unlock()
	d := se.newDraft(se.owner, KindNew, 0)
	d = se.mustSave(se.owner, d.ID, rawPatch(FieldTags, five))
	if !slices.Contains(d.Blockers, "tags") || !strings.Contains(d.BlockerDetails["tags"], "模组标签最多 3 个") {
		t.Fatalf("草稿：%v %v", d.Blockers, d.BlockerDetails)
	}
	o, err := se.s.OptionsFor(se.ctx, &d.Submission)
	if err != nil || o.TagLimit != DefaultTagLimit {
		t.Fatalf("选项：%v %+v", err, o)
	}
	d = se.mustSave(se.owner, d.ID, rawPatch(FieldTags, `[{"name":"生存"},{"name":"武器"},{"name":"一"}]`))
	if slices.Contains(d.Blockers, "tags") {
		t.Fatalf("3 个：%v", d.Blockers)
	}
}
