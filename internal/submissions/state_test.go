package submissions

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// inState 造一份提交人是 owner、处在 state 的新建作品提交（带资源包、作品名、详情）。
func (e *env) inState(state string) *View {
	e.t.Helper()
	sub := e.newDraft(e.owner, KindNew, 0)
	e.mustUpload(e.owner, sub.ID, RolePackage, nil, "a.zip", zipBytes(e.t, map[string]string{"a": "1"}))
	v := e.get(e.owner, sub.ID)
	v, err := e.s.UpdateForm(e.ctx, e.owner, sub.ID, v.Revision, patch(FieldItemName, "作品", FieldInfo, "<p>介绍</p>"))
	if err != nil {
		e.t.Fatal(err)
	}
	switch state {
	case StateDraft:
	case StateCancelled:
		v, err = e.s.Cancel(e.ctx, e.owner, sub.ID, v.Revision, "", false)
	default:
		if v, err = e.s.Submit(e.ctx, e.owner, sub.ID, v.Revision); err != nil {
			break
		}
		switch state {
		case StateReturned:
			v, err = e.s.Return(e.ctx, e.boss, sub.ID, v.Revision, "图不清楚")
		case StateApproved:
			v, err = e.s.Approve(e.ctx, e.boss, sub.ID, v.Revision, "")
		}
	}
	if err != nil {
		e.t.Fatalf("造 %s：%v", state, err)
	}
	if v.State != state {
		e.t.Fatalf("造出来的是 %s", v.State)
	}
	return v
}

// 每条允许的边和每条不允许的边。
func TestStateMachine(t *testing.T) {
	states := []string{StateDraft, StatePending, StateReturned, StateApproved, StateCancelled}
	type action struct {
		name    string
		allowed map[string]string // 允许的起点 → 终点
		do      func(e *env, v *View) (*View, error)
	}
	editOK := func(e *env, v *View) (*View, error) {
		return e.s.UpdateForm(e.ctx, e.owner, v.ID, v.Revision, patch(FieldUpdateSummary, "改"))
	}
	actions := []action{
		{"提交审批", map[string]string{StateDraft: StatePending, StateReturned: StatePending},
			func(e *env, v *View) (*View, error) { return e.s.Submit(e.ctx, e.owner, v.ID, v.Revision) }},
		{"撤回", map[string]string{StatePending: StateDraft},
			func(e *env, v *View) (*View, error) { return e.s.Withdraw(e.ctx, e.owner, v.ID, v.Revision) }},
		{"批准", map[string]string{StatePending: StateApproved},
			func(e *env, v *View) (*View, error) { return e.s.Approve(e.ctx, e.boss, v.ID, v.Revision, "可以") }},
		{"退回", map[string]string{StatePending: StateReturned},
			func(e *env, v *View) (*View, error) { return e.s.Return(e.ctx, e.boss, v.ID, v.Revision, "再改改") }},
		{"提交人撤销", map[string]string{StateDraft: StateCancelled, StatePending: StateCancelled, StateReturned: StateCancelled},
			func(e *env, v *View) (*View, error) { return e.s.Cancel(e.ctx, e.owner, v.ID, v.Revision, "", false) }},
		{"审批人撤销", map[string]string{StateDraft: StateCancelled, StatePending: StateCancelled, StateReturned: StateCancelled,
			StateApproved: StateCancelled},
			func(e *env, v *View) (*View, error) {
				return e.s.Cancel(e.ctx, e.boss2, v.ID, v.Revision, "不做了", true)
			}},
		{"改资料", map[string]string{StateDraft: StateDraft, StateReturned: StateReturned}, editOK},
	}
	for _, a := range actions {
		for _, from := range states {
			t.Run(a.name+"/"+from, func(t *testing.T) {
				e := newEnv(t)
				v := e.inState(from)
				got, err := a.do(e, v)
				to, ok := a.allowed[from]
				if !ok {
					wantCode(t, err, "bad_state")
					if cur := e.get(e.boss, v.ID); cur.State != from || cur.Revision != v.Revision {
						t.Fatalf("不允许的边不该改任何东西：%s r%d", cur.State, cur.Revision)
					}
					return
				}
				if err != nil {
					t.Fatalf("应允许：%v", err)
				}
				if got.State != to || got.Revision != v.Revision+1 {
					t.Fatalf("%s → %s，want %s；revision %d → %d", from, got.State, to, v.Revision, got.Revision)
				}
				if to == StateCancelled && got.EndedAt == nil {
					t.Fatal("撤销要记结束时刻")
				}
			})
		}
	}
}

// revision 对不上（别人改过、撤回过）回 409，什么都不改。
func TestRevisionConflict(t *testing.T) {
	e := newEnv(t)
	v := e.inState(StatePending)
	if _, err := e.s.Withdraw(e.ctx, e.owner, v.ID, v.Revision); err != nil {
		t.Fatal(err)
	}
	_, err := e.s.Approve(e.ctx, e.boss, v.ID, v.Revision, "")
	wantCode(t, err, "revision_conflict")
	_, err = e.s.Return(e.ctx, e.boss, v.ID, v.Revision, "x")
	wantCode(t, err, "revision_conflict")
	_, err = e.s.UpdateForm(e.ctx, e.owner, v.ID, v.Revision, patch(FieldItemName, "新"))
	wantCode(t, err, "revision_conflict")
	_, err = e.s.Cancel(e.ctx, e.owner, v.ID, v.Revision+5, "", false)
	wantCode(t, err, "revision_conflict")
	if cur := e.get(e.owner, v.ID); cur.State != StateDraft || cur.Title != "作品" {
		t.Fatalf("%+v", cur.Submission)
	}
}

// 批准前核对：内容摘要变了（库里的资料被改了）、文件不在了、文件内容变了，都不能批。
func TestApproveVerifiesContent(t *testing.T) {
	cases := map[string]struct {
		tamper func(e *env, v *View)
		code   string
	}{
		"资料被改了": {func(e *env, v *View) {
			e.exec(`UPDATE submissions SET form = '{"item_name":"偷偷改的"}' WHERE id = ?`, v.ID)
		}, "content_changed"},
		"文件被删了": {func(e *env, v *View) { removeFile(e.t, e, v.Files[0].Path) }, "file_missing"},
		"文件被换了": {func(e *env, v *View) { truncateFile(e.t, e, v.Files[0].Path, 3) }, "file_changed"},
		"同样大小、内容被改": {func(e *env, v *View) {
			b := e.readFile(v.Files[0].Path)
			b[0] ^= 1
			removeFile(e.t, e, v.Files[0].Path)
			appendFile(e.t, e, v.Files[0].Path, b)
		}, "file_changed"},
		"多了一个文件": {func(e *env, v *View) {
			e.exec(`INSERT INTO submission_files (submission_id, role, name, size, sha256, content_type, path, uploaded_at)
				VALUES (?, 'proof', 'x.png', 1, ?, 'image/png', 'x', 0)`, v.ID, strings.Repeat("0", 64))
		}, "content_changed"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			v := e.inState(StatePending)
			c.tamper(e, v)
			_, err := e.s.Approve(e.ctx, e.boss, v.ID, v.Revision, "")
			wantCode(t, err, c.code)
			if cur := e.get(e.boss, v.ID); cur.State != StatePending {
				t.Fatal(cur.State)
			}
		})
	}
}

// 提交人批准自己的提交：没有 uploads.review.own 的，只有在有审批权的有效账号只剩他一个时可以；有的随时可以（审计带 self）；
// 退回、撤销自己的可以。
func TestSelfApproval(t *testing.T) {
	e := newEnv(t)
	sub := e.newDraft(e.boss, KindNew, 0)
	e.mustUpload(e.boss, sub.ID, RolePackage, nil, "a.zip", zipBytes(t, map[string]string{"a": "1"}))
	v := e.get(e.boss, sub.ID)
	v, _ = e.s.UpdateForm(e.ctx, e.boss, sub.ID, v.Revision, patch(FieldItemName, "自己的", FieldInfo, "字"))
	v, err := e.s.Submit(e.ctx, e.boss, sub.ID, v.Revision)
	if err != nil {
		t.Fatal(err)
	}
	if v.Can.Approve || !v.Can.Return || !v.Can.Withdraw {
		t.Fatalf("can：%+v", v.Can)
	}
	_, err = e.s.Approve(e.ctx, e.boss, sub.ID, v.Revision, "")
	wantCode(t, err, "self_approval")
	// 另一个审批人还没设置双因素身份认证：不算有效账号，只剩他一个，可以批自己的。
	e.exec(`UPDATE users SET totp_secret_enc = NULL WHERE id = ?`, userBoss2)
	if v := e.get(e.boss, sub.ID); !v.Can.Approve {
		t.Fatalf("只剩他一个时 can.approve：%+v", v.Can)
	}
	// 再把它恢复、改成停用：同样只剩他一个。
	e.exec(`UPDATE users SET totp_secret_enc = 'enc', is_active = 0 WHERE id = ?`, userBoss2)
	if _, err := e.s.Approve(e.ctx, e.boss, sub.ID, v.Revision, "只有我"); err != nil {
		t.Fatal(err)
	}
	if !SelfApprovalAllowed(false, []int64{3}, 3) || SelfApprovalAllowed(false, []int64{3, 4}, 3) || SelfApprovalAllowed(false, []int64{4}, 3) ||
		SelfApprovalAllowed(false, nil, 3) || !SelfApprovalAllowed(true, []int64{3, 4}, 3) || !SelfApprovalAllowed(true, nil, 3) {
		t.Fatal("规则")
	}
	// 退回自己的：可以。
	e.exec(`UPDATE users SET is_active = 1 WHERE id = ?`, userBoss2)
	sub2 := e.newDraft(e.boss, KindNew, 0)
	e.mustUpload(e.boss, sub2.ID, RolePackage, nil, "a.zip", zipBytes(t, map[string]string{"a": "1"}))
	v2 := e.get(e.boss, sub2.ID)
	v2, _ = e.s.UpdateForm(e.ctx, e.boss, sub2.ID, v2.Revision, patch(FieldItemName, "x", FieldInfo, "字"))
	v2, _ = e.s.Submit(e.ctx, e.boss, sub2.ID, v2.Revision)
	if _, err := e.s.Return(e.ctx, e.boss, sub2.ID, v2.Revision, "自己退回"); err != nil {
		t.Fatal(err)
	}
	// 有 uploads.review.own：另一个审批人照常有效时也能批自己的；can.approve 同一个判断；审计带 self。
	own := e.boss
	own.ReviewOwn = true
	sub3 := e.newDraft(e.boss, KindNew, 0)
	e.mustUpload(e.boss, sub3.ID, RolePackage, nil, "a.zip", zipBytes(t, map[string]string{"a": "1"}))
	v3 := e.get(e.boss, sub3.ID)
	v3, _ = e.s.UpdateForm(e.ctx, e.boss, sub3.ID, v3.Revision, patch(FieldItemName, "y", FieldInfo, "字"))
	v3, _ = e.s.Submit(e.ctx, e.boss, sub3.ID, v3.Revision)
	if e.get(e.boss, sub3.ID).Can.Approve || !e.get(own, sub3.ID).Can.Approve {
		t.Fatal("can.approve 应只给有 uploads.review.own 的")
	}
	wantCode(t, e.s.CheckApprove(e.ctx, e.boss, sub3.ID, v3.Revision, ""), "self_approval")
	if err := e.s.CheckApprove(e.ctx, own, sub3.ID, v3.Revision, ""); err != nil {
		t.Fatal(err)
	}
	if v3, err = e.s.Approve(e.ctx, own, sub3.ID, v3.Revision, ""); err != nil || v3.State != StateApproved {
		t.Fatalf("有节点的批自己的：%v", err)
	}
	var detail string
	if err := e.conn.QueryRow(`SELECT detail FROM audit_log WHERE action = ? AND target = ? ORDER BY id DESC LIMIT 1`, ActionApproved,
		itoa(sub3.ID)).Scan(&detail); err != nil || !strings.Contains(detail, `"self":true`) {
		t.Fatalf("审计：%s %v", detail, err)
	}
	if err := e.conn.QueryRow(`SELECT detail FROM audit_log WHERE action = ? AND target = ? ORDER BY id DESC LIMIT 1`, ActionApproved,
		itoa(sub.ID)).Scan(&detail); err != nil || !strings.Contains(detail, `"self":true`) {
		t.Fatalf("只剩他一个时批自己的，审计同样带 self：%s %v", detail, err)
	}
}

// 谁能做什么：只有提交人能改、提交审批、撤回；只有审批人能批准、退回；提交人不能撤销已批准的；没有审批权的不能撤销别人的。
func TestWhoMayAct(t *testing.T) {
	e := newEnv(t)
	v := e.inState(StatePending)
	viewer := Actor{UserID: 99, ViewAll: true}
	_, err := e.s.Withdraw(e.ctx, e.boss, v.ID, v.Revision)
	wantCode(t, err, "forbidden")
	_, err = e.s.Approve(e.ctx, e.owner, v.ID, v.Revision, "")
	wantCode(t, err, "forbidden")
	_, err = e.s.Return(e.ctx, viewer, v.ID, v.Revision, "x")
	wantCode(t, err, "forbidden")
	_, err = e.s.Cancel(e.ctx, viewer, v.ID, v.Revision, "", false)
	wantCode(t, err, "forbidden")
	// 看不到的：404（不泄露存在与否）。
	_, err = e.s.Withdraw(e.ctx, e.other, v.ID, v.Revision)
	wantCode(t, err, "not_found")
	_, err = e.s.Get(e.ctx, e.other, v.ID)
	wantCode(t, err, "not_found")
	_, err = e.s.Get(e.ctx, e.owner, 999)
	wantCode(t, err, "not_found")
	// 能看全部、没有提交权限的：看得到，不能改。
	if got, err := e.s.Get(e.ctx, viewer, v.ID); err != nil || got.Can != (Can{}) {
		t.Fatalf("%+v %v", got, err)
	}
	approved := e.inState(StateApproved)
	_, err = e.s.Cancel(e.ctx, e.owner, approved.ID, approved.Revision, "", false)
	wantCode(t, err, "bad_state")
	// 审批人撤销已批准的：先要身份确认（接口层确认过才是 true），再要写原因。
	_, err = e.s.Cancel(e.ctx, e.boss2, approved.ID, approved.Revision, "网易那边不收了", false)
	wantCode(t, err, "reauth_required")
	_, err = e.s.Cancel(e.ctx, e.boss2, approved.ID, approved.Revision, "", true)
	wantCode(t, err, "note_required")
	_, err = e.s.Return(e.ctx, e.boss, v.ID, v.Revision, "   ")
	wantCode(t, err, "note_required")
	_, err = e.s.Return(e.ctx, e.boss, v.ID, v.Revision, strings.Repeat("长", MaxNoteRunes+1))
	wantCode(t, err, "bad_note")
	if c := e.get(e.owner, approved.ID).Can; c.Cancel || c.Edit {
		t.Fatalf("提交人对已批准的：%+v", c)
	}
	if c := e.get(e.boss2, approved.ID).Can; !c.Cancel || !c.CancelNeedsNote || c.Approve {
		t.Fatalf("审批人对已批准的：%+v", c)
	}
	// 审批人撤销已批准的，意见记下来。
	got, err := e.s.Cancel(e.ctx, e.boss2, approved.ID, approved.Revision, "网易那边不收了", true)
	if err != nil || got.ReviewNote != "网易那边不收了" || got.ReviewedBy == nil || *got.ReviewedBy != userBoss2 {
		t.Fatalf("%+v %v", got, err)
	}
}

// 提交审批的最低要求：作品名、详情有可见文字、新建要有资源包、更新要改了点什么；还差的 409 submission_incomplete。
func TestSubmitRequirements(t *testing.T) {
	e := newEnv(t)
	sub := e.newDraft(e.owner, KindNew, 0)
	if got := strings.Join(sub.Blockers, ","); got != "item_name,info,package" {
		t.Fatalf("blockers：%s", got)
	}
	_, err := e.s.Submit(e.ctx, e.owner, sub.ID, sub.Revision)
	wantCode(t, err, "submission_incomplete")
	v, _ := e.s.UpdateForm(e.ctx, e.owner, sub.ID, sub.Revision, patch(FieldItemName, "名", FieldInfo, `<p> <img src="x"> </p>`))
	if got := strings.Join(v.Blockers, ","); got != "info,package" {
		t.Fatalf("只有空白的详情不算：%s", got)
	}
	// update：建草稿时填好了组件名；什么都不改不能提交审批，改了资料就可以（不用传文件）。
	up := e.newDraft(e.owner, KindUpdate, 1)
	if up.Title != "齿轮工坊" || up.ComponentName != "齿轮工坊" || up.ItemID != "4600000000000000001" {
		t.Fatalf("%+v", up.Submission)
	}
	up, _ = e.s.UpdateForm(e.ctx, e.owner, up.ID, up.Revision, patch(FieldInfo, "<p>说明</p>"))
	up, _ = e.s.UpdateForm(e.ctx, e.owner, up.ID, up.Revision, map[string]json.RawMessage{FieldInfo: nil})
	up, _ = e.s.UpdateForm(e.ctx, e.owner, up.ID, up.Revision, patch(FieldInfo, "<p>说明</p>"))
	if got := strings.Join(up.Blockers, ","); got != "" {
		t.Fatalf("改了详情：%s", got)
	}
	// 资料和建草稿时一样（作品名改了又改回来）、没有文件：算没改。
	up2, err := e.s.Create(e.ctx, e.owner, CreateInput{Kind: KindUpdate, AccountID: 1, Platform: "pc", ListingID: listingPtr(2)})
	if err != nil {
		t.Fatal(err)
	}
	e.markBaseRead(up2.ID)
	up2 = e.get(e.owner, up2.ID)
	up2v, _ := e.s.UpdateForm(e.ctx, e.owner, up2.ID, up2.Revision, patch(FieldItemName, "改了"))
	up2v, _ = e.s.UpdateForm(e.ctx, e.owner, up2.ID, up2v.Revision, patch(FieldItemName, "齿轮工坊"))
	if got := strings.Join(up2v.Blockers, ","); got != "info,no_change" {
		t.Fatalf("没改：%s", got)
	}
	// 补一个平台不认识的键也算没改（评审 L3：只比认识的键）；补更新纪要算改了。
	up2v, _ = e.s.UpdateForm(e.ctx, e.owner, up2.ID, up2v.Revision, map[string]json.RawMessage{"x_custom": json.RawMessage(`1`)})
	if got := strings.Join(up2v.Blockers, ","); got != "info,no_change" || string(up2v.Form["x_custom"]) != "1" {
		t.Fatalf("不认识的键：%s", got)
	}
	up2v, _ = e.s.UpdateForm(e.ctx, e.owner, up2.ID, up2v.Revision, patch(FieldUpdateSummary, "纪要"))
	if got := strings.Join(up2v.Blockers, ","); got != "info" {
		t.Fatalf("补了纪要：%s", got)
	}
	up2v, _ = e.s.UpdateForm(e.ctx, e.owner, up2.ID, up2v.Revision, map[string]json.RawMessage{FieldUpdateSummary: nil})
	e.mustUpload(e.owner, up2.ID, RoleProof, nil, "p.png", pngBytes(t, 4, 4))
	if got := strings.Join(e.get(e.owner, up2.ID).Blockers, ","); got != "info" {
		t.Fatalf("传了文件就算改了：%s", got)
	}
}

// 一个上架项同一时间只能有一份没结束的提交；update 只能选自己在流水里看得到的组件；账号要启用；上架项要属于账号和平台。
func TestCreateRules(t *testing.T) {
	e := newEnv(t)
	first := e.newDraft(e.owner, KindUpdate, 1)
	_, err := e.s.Create(e.ctx, e.owner, CreateInput{Kind: KindUpdate, AccountID: 1, Platform: "pe", ListingID: listingPtr(1)})
	wantCode(t, err, "submission_open")
	_, err = e.s.Create(e.ctx, e.boss, CreateInput{Kind: KindUpdate, AccountID: 1, Platform: "pe", ListingID: listingPtr(1)})
	wantCode(t, err, "submission_open")
	// 同一个组件的电脑版是另一个上架项：可以。
	if _, err := e.s.Create(e.ctx, e.owner, CreateInput{Kind: KindUpdate, AccountID: 1, Platform: "pc", ListingID: listingPtr(2)}); err != nil {
		t.Fatal(err)
	}
	// 撤销之后可以再建。
	if _, err := e.s.Cancel(e.ctx, e.owner, first.ID, first.Revision, "", false); err != nil {
		t.Fatal(err)
	}
	e.newDraft(e.owner, KindUpdate, 1)
	for code, in := range map[string]CreateInput{
		"not_found":        {Kind: KindUpdate, AccountID: 1, Platform: "pe", ListingID: listingPtr(3)}, // 看不到的组件
		"account_inactive": {Kind: KindNew, AccountID: 2, Platform: "pe"},
		"bad_listing":      {Kind: KindUpdate, AccountID: 1, Platform: "pe", ListingID: listingPtr(2)}, // 平台对不上
		"invalid_input":    {Kind: "delete", AccountID: 1, Platform: "pe"},
	} {
		_, err := e.s.Create(e.ctx, e.owner, in)
		wantCode(t, err, code)
	}
	_, err = e.s.Create(e.ctx, e.owner, CreateInput{Kind: KindNew, AccountID: 99, Platform: "pe"})
	wantCode(t, err, "not_found")
	_, err = e.s.Create(e.ctx, e.owner, CreateInput{Kind: KindNew, AccountID: 1, Platform: "pe", ListingID: listingPtr(1)})
	wantCode(t, err, "bad_listing")
	_, err = e.s.Create(e.ctx, e.owner, CreateInput{Kind: KindUpdate, AccountID: 1, Platform: "pe"})
	wantCode(t, err, "bad_listing")
	_, err = e.s.Create(e.ctx, e.owner, CreateInput{Kind: KindUpdate, AccountID: 1, Platform: "pe", ListingID: listingPtr(99)})
	wantCode(t, err, "not_found")
	_, err = e.s.Create(e.ctx, Actor{UserID: userOwner, ViewOwn: true}, CreateInput{Kind: KindNew, AccountID: 1, Platform: "pe"})
	wantCode(t, err, "forbidden")
	// 不限组件的（审批人）能选别人负责的组件。
	if _, err := e.s.Create(e.ctx, e.boss, CreateInput{Kind: KindUpdate, AccountID: 1, Platform: "pe", ListingID: listingPtr(3)}); err != nil {
		t.Fatal(err)
	}
	if n := e.count(`SELECT COUNT(*) FROM audit_log WHERE action = ?`, ActionCreated); n != 4 {
		t.Fatalf("建草稿的审计：%d", n)
	}
}

// 资料：按键合并（null 删键、不认识的键保留），作品名同步到 title，详情过滤，更新纪要有空白就拒，各项上限，类型不对拒；
// 和现在一样时什么都不改。
func TestUpdateForm(t *testing.T) {
	e := newEnv(t)
	v := e.newDraft(e.owner, KindNew, 0)
	p := map[string]json.RawMessage{
		FieldItemName:      jsonStr("  齿轮工坊 2  "),
		FieldInfo:          jsonStr(`<p onclick="x">介绍<script>alert(1)</script></p>`),
		FieldUpdateSummary: jsonStr("修复了一个问题"),
		"price_type":       jsonStr("diamond"),
		"price":            json.RawMessage(`300`),
		"future_field":     json.RawMessage(`{"nested": [1, 2, {"z": true}]}`),
	}
	v, err := e.s.UpdateForm(e.ctx, e.owner, v.ID, v.Revision, p)
	if err != nil {
		t.Fatal(err)
	}
	if v.Title != "齿轮工坊 2" || v.Form.str(FieldInfo) != "<p>介绍</p>" || string(v.Form["future_field"]) != `{"nested":[1,2,{"z":true}]}` ||
		string(v.Form["price"]) != "300" || v.Revision != 2 {
		t.Fatalf("%+v %s", v.Submission, v.FormText)
	}
	if n := e.count(`SELECT COUNT(*) FROM audit_log WHERE action = ? AND detail LIKE '%"fields":["future_field","info","item_name","price","price_type","update_summary"]%'`,
		ActionFormUpdated); n != 1 {
		t.Fatal("审计只列改了哪些键")
	}
	// 一样的内容：不改。
	same, err := e.s.UpdateForm(e.ctx, e.owner, v.ID, v.Revision, patch(FieldItemName, "齿轮工坊 2"))
	if err != nil || same.Revision != v.Revision {
		t.Fatalf("没变不该加 revision：%d %v", same.Revision, err)
	}
	// null 删键，没带的不动。
	v, err = e.s.UpdateForm(e.ctx, e.owner, v.ID, v.Revision, map[string]json.RawMessage{"future_field": json.RawMessage("null")})
	if err != nil || v.Form["future_field"] != nil || v.Form.str(FieldItemName) != "齿轮工坊 2" {
		t.Fatalf("%v %v", v.Form, err)
	}
	for code, p := range map[string]map[string]json.RawMessage{
		"bad_update_summary": patch(FieldUpdateSummary, "有 空格"),
		"bad_item_name":      patch(FieldItemName, strings.Repeat("名", MaxTitleRunes+1)),
		"bad_review_note":    patch(FieldReviewNote, strings.Repeat("注", MaxReviewNoteRunes+1)),
		"bad_info":           patch(FieldInfo, strings.Repeat("字", MaxInfoRunes+1)),
		"bad_form":           {FieldItemName: json.RawMessage(`123`)},
		"form_too_large":     {"blob": jsonStr(strings.Repeat("x", MaxFormBytes))},
	} {
		_, err := e.s.UpdateForm(e.ctx, e.owner, v.ID, v.Revision, p)
		wantCode(t, err, code)
	}
	for _, bad := range []string{"换\n行", "制表\t", "全角　空格"} {
		_, err := e.s.UpdateForm(e.ctx, e.owner, v.ID, v.Revision, patch(FieldUpdateSummary, bad))
		wantCode(t, err, "bad_update_summary")
	}
	_, err = e.s.UpdateForm(e.ctx, e.owner, v.ID, v.Revision, patch(FieldItemName, "有\n换行"))
	wantCode(t, err, "bad_item_name")
	// 只能指向这份提交自己的详情插图。
	img := e.mustUpload(e.owner, v.ID, RoleDetailImage, nil, "i.png", pngBytes(t, 4, 4))
	other := e.newDraft(e.other, KindNew, 0)
	otherImg := e.mustUpload(e.other, other.ID, RoleDetailImage, nil, "o.png", pngBytes(t, 4, 4))
	v = e.get(e.owner, v.ID)
	v, err = e.s.UpdateForm(e.ctx, e.owner, v.ID, v.Revision, patch(FieldInfo,
		`<img src="`+ImageRef(img.ID)+`"><img src="`+ImageRef(otherImg.ID)+`"><img src="https://x/y.png">`))
	if err != nil || v.Form.str(FieldInfo) != `<img src="`+ImageRef(img.ID)+`">` {
		t.Fatalf("%s %v", v.Form.str(FieldInfo), err)
	}
}

// 列表：按范围（自己的、全部）、按状态、只看自己的、翻页；options 只列启用的账号和能更新的上架项，标出已有提交的。
func TestListAndOptions(t *testing.T) {
	e := newEnv(t)
	a := e.newDraft(e.owner, KindNew, 0)
	b := e.inState(StatePending)
	c := e.newDraft(e.other, KindNew, 0)
	e.newDraft(e.owner, KindUpdate, 1)
	ids := func(p *Page) string {
		var out []string
		for _, v := range p.Items {
			out = append(out, itoa(v.ID))
		}
		return strings.Join(out, ",")
	}
	p, err := e.s.List(e.ctx, e.owner, ListFilter{})
	if err != nil || ids(p) != "4,"+itoa(b.ID)+","+itoa(a.ID) || p.NextBeforeID != nil {
		t.Fatalf("自己的：%s %v", ids(p), err)
	}
	p, _ = e.s.List(e.ctx, e.boss, ListFilter{})
	if ids(p) != "4,"+itoa(c.ID)+","+itoa(b.ID)+","+itoa(a.ID) {
		t.Fatalf("全部：%s", ids(p))
	}
	p, _ = e.s.List(e.ctx, e.boss, ListFilter{Mine: true})
	if len(p.Items) != 0 {
		t.Fatalf("审批人自己的：%s", ids(p))
	}
	p, _ = e.s.List(e.ctx, e.boss, ListFilter{State: StatePending})
	if ids(p) != itoa(b.ID) || p.Items[0].Can.Approve != true {
		t.Fatalf("待审批：%s", ids(p))
	}
	p, _ = e.s.List(e.ctx, e.boss, ListFilter{Limit: 2})
	if len(p.Items) != 2 || p.NextBeforeID == nil {
		t.Fatalf("第一页：%s", ids(p))
	}
	p, _ = e.s.List(e.ctx, e.boss, ListFilter{Limit: 2, BeforeID: *p.NextBeforeID})
	if ids(p) != itoa(b.ID)+","+itoa(a.ID) || p.NextBeforeID != nil {
		t.Fatalf("第二页：%s", ids(p))
	}
	if p, _ := e.s.List(e.ctx, Actor{UserID: 50}, ListFilter{}); len(p.Items) != 0 {
		t.Fatal("没有权限的什么都看不到")
	}
	o, err := e.s.Options(e.ctx, e.owner)
	if err != nil || len(o.Accounts) != 1 || o.Accounts[0].Label != "账号 1" || len(o.Listings) != 2 ||
		o.Listings[0].ListingID != 1 || o.Listings[0].OpenSubmissionID == nil || o.Listings[1].Platform != "pc" ||
		o.Listings[1].OpenSubmissionID != nil {
		t.Fatalf("%+v %v", o, err)
	}
	if o, _ := e.s.Options(e.ctx, e.boss); len(o.Listings) != 3 {
		t.Fatalf("审批人不限组件：%+v", o.Listings)
	}
	e.exec(`UPDATE listings SET missing_since = 1 WHERE id = 2`)
	if o, _ := e.s.Options(e.ctx, e.owner); len(o.Listings) != 1 {
		t.Fatalf("从作品列表消失的不列：%+v", o.Listings)
	}
}

// 通知和审计：提交审批、批准、退回各通知一件；撤回、撤销是 closed（撤掉还没发的待审批）；每一步审计带起止状态。
func TestEventsAndAudit(t *testing.T) {
	e := newEnv(t)
	v := e.inState(StatePending)
	v, _ = e.s.Return(e.ctx, e.boss, v.ID, v.Revision, strings.Repeat("意见", 80))
	v, _ = e.s.Submit(e.ctx, e.owner, v.ID, v.Revision)
	v, _ = e.s.Withdraw(e.ctx, e.owner, v.ID, v.Revision)
	v, _ = e.s.Submit(e.ctx, e.owner, v.ID, v.Revision)
	v, _ = e.s.Approve(e.ctx, e.boss, v.ID, v.Revision, "好")
	_, _ = e.s.Cancel(e.ctx, e.boss, v.ID, v.Revision, "撤", true)
	var kinds []string
	for _, ev := range e.takeEvents() {
		kinds = append(kinds, ev.Kind)
		if ev.SubmissionID != v.ID || ev.Title != "作品" || ev.Submitter != "小明" || ev.AccountLabel != "账号 1" {
			t.Fatalf("%+v", ev)
		}
		if ev.Kind == EventReturned && ev.Note != strings.Repeat("意见", 80) {
			t.Fatalf("退回带意见：%q", ev.Note)
		}
	}
	if got := strings.Join(kinds, ","); got != "submitted,returned,submitted,closed,submitted,approved,closed" {
		t.Fatalf("通知：%s", got)
	}
	for action, n := range map[string]int{ActionSubmitted: 3, ActionReturned: 1, ActionWithdrawn: 1, ActionApproved: 1, ActionCancelled: 1} {
		if got := e.count(`SELECT COUNT(*) FROM audit_log WHERE action = ? AND target = ? AND detail LIKE '%"from":%"to":%'`, action,
			itoa(v.ID)); got != n {
			t.Errorf("%s：%d 条", action, got)
		}
	}
	if n := e.count(`SELECT COUNT(*) FROM audit_log WHERE action = ? AND detail LIKE '%"note":"好"%'`, ActionApproved); n != 1 {
		t.Error("批准的审计带意见")
	}
}

// 待处理事项的计数：待审批的份数、某个人被退回的份数。
func TestCounts(t *testing.T) {
	e := newEnv(t)
	e.inState(StatePending)
	e.inState(StatePending)
	e.inState(StateReturned)
	if n, _ := CountPending(e.ctx, e.conn); n != 2 {
		t.Fatalf("待审批：%d", n)
	}
	if n, _ := CountReturned(e.ctx, e.conn, userOwner); n != 1 {
		t.Fatalf("被退回：%d", n)
	}
	if n, _ := CountReturned(e.ctx, e.conn, userOther); n != 0 {
		t.Fatalf("别人：%d", n)
	}
}

// 审批人撤销的满 14 天清文件：行和 SHA-256 留着，记审计（系统）；不满 14 天、没撤销的不动；过期的上传会话连同临时文件收走。
func TestPrune(t *testing.T) {
	e := newEnv(t)
	cancelled := e.inState(StatePending)
	cancelled, err := e.s.Cancel(e.ctx, e.boss2, cancelled.ID, cancelled.Revision, "重复了", false)
	if err != nil || cancelled.FilesPurgedAt != nil || !cancelled.Files[0].Live() {
		t.Fatalf("审批人撤销的文件先留着：%+v %v", cancelled, err)
	}
	approved := e.inState(StateApproved)
	draft := e.newDraft(e.owner, KindNew, 0)
	u, _ := e.s.Begin(e.ctx, e.owner, draft.ID, BeginInput{Role: RoleProof, Name: "a.png", Size: 100})
	if _, err := e.s.WriteChunk(e.ctx, e.owner, u.ID, 0, strings.NewReader("12345")); err != nil {
		t.Fatal(err)
	}
	e.clock.Advance(PurgeAfter - time.Second)
	if st, err := e.s.Prune(e.ctx); err != nil || st.Submissions != 0 || st.ExpiredSessions != 1 {
		t.Fatalf("不满 14 天：%+v %v", st, err)
	}
	e.wantConsistent()
	e.clock.Advance(time.Second)
	st, err := e.s.Prune(e.ctx)
	if err != nil || st.Submissions != 1 || st.Files != 1 || st.Bytes != cancelled.Files[0].Size {
		t.Fatalf("满 14 天：%+v %v", st, err)
	}
	e.wantConsistent()
	got := e.get(e.owner, cancelled.ID)
	if got.FilesPurgedAt == nil || got.Files[0].Live() || got.Files[0].SHA256 == "" {
		t.Fatalf("%+v", got.Files)
	}
	if e.get(e.owner, approved.ID).Files[0].PurgedAt != nil {
		t.Fatal("已批准的不清")
	}
	if n := e.count(`SELECT COUNT(*) FROM audit_log WHERE action = ? AND username = 'system' AND target = ?`, ActionFilesPurged,
		itoa(cancelled.ID)); n != 1 {
		t.Fatal("应记审计")
	}
	if st, _ := e.s.Prune(e.ctx); st.Submissions != 0 {
		t.Fatal("清过的不再清")
	}
	_, _, err = e.s.OpenFile(e.ctx, e.owner, cancelled.ID, cancelled.Files[0].ID)
	wantCode(t, err, "file_purged")
}

// 复查 N1：提交人撤销自己的（草稿、待审批、已退回）文件当场清掉——行和 SHA-256 留着，记审计 uploads.files_purged，
// 盘上的文件和目录删掉；定期清理不再管它。
func TestOwnerCancelPurgesFiles(t *testing.T) {
	for _, state := range []string{StateDraft, StatePending, StateReturned} {
		t.Run(state, func(t *testing.T) {
			e := newEnv(t)
			v := e.inState(state)
			got, err := e.s.Cancel(e.ctx, e.owner, v.ID, v.Revision, "", false)
			if err != nil || got.State != StateCancelled || got.FilesPurgedAt == nil || got.Files[0].Live() || got.Files[0].SHA256 == "" {
				t.Fatalf("%+v %v", got, err)
			}
			if n := e.count(`SELECT COUNT(*) FROM audit_log WHERE action = ? AND target = ?`, ActionFilesPurged, itoa(v.ID)); n != 1 {
				t.Fatal("应记审计")
			}
			if fs := e.files(); len(fs) != 0 {
				t.Fatalf("盘上还有：%v", fs)
			}
			e.wantConsistent()
			_, _, err = e.s.OpenFile(e.ctx, e.owner, v.ID, v.Files[0].ID)
			wantCode(t, err, "file_purged")
			e.clock.Advance(PurgeAfter)
			if st, err := e.s.Prune(e.ctx); err != nil || st.Submissions != 0 {
				t.Fatalf("清过的不再清：%+v %v", st, err)
			}
		})
	}
}

// 取文件：看得到这份提交的能取；看不到的 404；文件编号不属于这份提交也是 404。
func TestOpenFile(t *testing.T) {
	e := newEnv(t)
	v := e.inState(StatePending)
	f, fh, err := e.s.OpenFile(e.ctx, e.boss2, v.ID, v.Files[0].ID)
	if err != nil || f.ContentType != "application/zip" {
		t.Fatalf("%+v %v", f, err)
	}
	fh.Close()
	_, _, err = e.s.OpenFile(e.ctx, e.other, v.ID, v.Files[0].ID)
	wantCode(t, err, "not_found")
	other := e.inState(StateDraft)
	_, _, err = e.s.OpenFile(e.ctx, e.owner, other.ID, v.Files[0].ID)
	wantCode(t, err, "not_found")
}

// 联调：review_decision 是最近一次审批动作——退回、批准、审批人撤销记下；再提交审批、撤回、提交人自己撤销都不清它；
// reviewed_* 说的是那一次。上一版的行由迁移补上（见 internal/db 的升级测试）。
func TestReviewDecision(t *testing.T) {
	e := newEnv(t)
	v := e.inState(StateDraft)
	if v.ReviewDecision != "" {
		t.Fatalf("没审批过：%q", v.ReviewDecision)
	}
	v = e.fillAndSubmit(v.ID)
	v, err := e.s.Return(e.ctx, e.boss, v.ID, v.Revision, "图不清楚")
	if err != nil || v.ReviewDecision != ReviewReturned {
		t.Fatalf("退回：%+v %v", v.ReviewDecision, err)
	}
	if v, err = e.s.Submit(e.ctx, e.owner, v.ID, v.Revision); err != nil || v.ReviewDecision != ReviewReturned || v.ReviewNote != "图不清楚" {
		t.Fatalf("再提交不清：%q %v", v.ReviewDecision, err)
	}
	if v, err = e.s.Withdraw(e.ctx, e.owner, v.ID, v.Revision); err != nil || v.ReviewDecision != ReviewReturned {
		t.Fatalf("撤回不清：%q %v", v.ReviewDecision, err)
	}
	if v, err = e.s.Cancel(e.ctx, e.owner, v.ID, v.Revision, "", false); err != nil || v.ReviewDecision != ReviewReturned {
		t.Fatalf("提交人撤销不清：%q %v", v.ReviewDecision, err)
	}
	a := e.inState(StateApproved)
	if a.ReviewDecision != ReviewApproved {
		t.Fatalf("批准：%q", a.ReviewDecision)
	}
	if a, err = e.s.Cancel(e.ctx, e.boss2, a.ID, a.Revision, "不要了", true); err != nil || a.ReviewDecision != ReviewCancelled ||
		*a.ReviewedBy != userBoss2 {
		t.Fatalf("审批人撤销：%q %v", a.ReviewDecision, err)
	}
}

// 联调：批准、撤销之前不用确认身份就能判定的先判（CheckApprove、CheckCancel），不让人先确认身份、确认完才说不行。
func TestApproveAndCancelPrechecks(t *testing.T) {
	e := newEnv(t)
	mine := e.newDraft(e.boss, KindNew, 0) // boss 自己建、自己提交
	e.mustUpload(e.boss, mine.ID, RolePackage, nil, "a.zip", zipBytes(t, map[string]string{"a": "1"}))
	v, _ := e.s.UpdateForm(e.ctx, e.boss, mine.ID, e.get(e.boss, mine.ID).Revision, patch(FieldItemName, "作品", FieldInfo, "<p>介绍</p>"))
	v, err := e.s.Submit(e.ctx, e.boss, mine.ID, v.Revision)
	if err != nil {
		t.Fatal(err)
	}
	wantCode(t, e.s.CheckApprove(e.ctx, e.boss, mine.ID, v.Revision, ""), "self_approval")
	wantCode(t, e.s.CheckApprove(e.ctx, e.boss2, mine.ID, v.Revision+1, ""), "revision_conflict")
	wantCode(t, e.s.CheckApprove(e.ctx, e.owner, mine.ID, v.Revision, ""), "forbidden")
	wantCode(t, e.s.CheckApprove(e.ctx, e.boss2, 9999, 1, ""), "not_found")
	if err := e.s.CheckApprove(e.ctx, e.boss2, mine.ID, v.Revision, ""); err != nil {
		t.Fatal(err)
	}
	draft := e.inState(StateDraft)
	wantCode(t, e.s.CheckApprove(e.ctx, e.boss2, draft.ID, draft.Revision, ""), "bad_state")

	approved := e.inState(StateApproved)
	_, err = e.s.CheckCancel(e.ctx, e.boss2, approved.ID, approved.Revision, "")
	wantCode(t, err, "note_required")
	if reauth, err := e.s.CheckCancel(e.ctx, e.boss2, approved.ID, approved.Revision, "不要了"); err != nil || !reauth {
		t.Fatalf("撤销已批准的要确认身份：%v %v", reauth, err)
	}
	_, err = e.s.CheckCancel(e.ctx, e.owner, approved.ID, approved.Revision, "")
	wantCode(t, err, "bad_state")
	if reauth, err := e.s.CheckCancel(e.ctx, e.owner, draft.ID, draft.Revision, ""); err != nil || reauth {
		t.Fatalf("提交人撤销自己的：%v %v", reauth, err)
	}
	_, err = e.s.CheckCancel(e.ctx, e.other, draft.ID, draft.Revision, "")
	wantCode(t, err, "not_found")
}

// 评审 P5：审批人撤销的提交满 14 天清文件时，网易现状的原文跟着清空，对照用的留着。
func TestPruneClearsBaseRaw(t *testing.T) {
	e := newEnv(t)
	sub := e.newDraft(e.owner, KindUpdate, 1)
	v, err := e.s.Cancel(e.ctx, e.boss2, sub.ID, sub.Revision, "重复了", false)
	if err != nil {
		t.Fatal(err)
	}
	if n := e.count(`SELECT COUNT(*) FROM submission_bases WHERE submission_id = ? AND raw IS NOT NULL`, v.ID); n != 1 {
		t.Fatal("审批人撤销的先留着")
	}
	e.clock.Advance(PurgeAfter)
	if _, err := e.s.Prune(e.ctx); err != nil {
		t.Fatal(err)
	}
	if n := e.count(`SELECT COUNT(*) FROM submission_bases WHERE submission_id = ? AND raw IS NULL AND form IS NOT NULL`, v.ID); n != 1 {
		t.Fatal("满 14 天：原文清空、对照的留着")
	}
}
