package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"arris/internal/iam"
	"arris/internal/notify"
)

// 永久删除的测试：已撤销的提交（单个、批量）、成员、平台账号。规则见 internal/submissions/delete.go、internal/catalog 的
// DeleteMember、internal/iam/delete.go。

// fkClean 断言库里的外键都对得上（PRAGMA foreign_key_check 没有输出）。
func (h *harness) fkClean() {
	h.t.Helper()
	if n := h.count(`SELECT COUNT(*) FROM pragma_foreign_key_check`); n != 0 {
		h.t.Fatalf("外键检查有 %d 行", n)
	}
}

// diskPath 是提交文件在暂存目录里的完整路径。
func (e *uploadsEnv) diskPath(fileID int64) string {
	e.t.Helper()
	var p string
	if err := e.conn.QueryRow(`SELECT path FROM submission_files WHERE id = ?`, fileID).Scan(&p); err != nil {
		e.t.Fatal(err)
	}
	return filepath.Join(e.subs.Dir, filepath.FromSlash(p))
}

func exists(t *testing.T, path string) bool {
	t.Helper()
	_, err := os.Stat(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
	return err == nil
}

func (e *uploadsEnv) detail(c *client, id int64) submissionView {
	e.t.Helper()
	var v submissionView
	c.get(fmt.Sprintf("/api/submissions/%d", id)).wantStatus(http.StatusOK).decode(&v)
	return v
}

// 只有已撤销的能删（草稿、待审批、已退回、已批准的 409 not_cancelled）；提交人删自己的、审批人删任何人的、看不到的 404、
// 没有上传权限的 403、凭令牌 403；删掉之后提交、文件记录和磁盘上的文件、上传会话和临时文件、网易现状的快照都没了，还没发的
// 通知不再发（发过的不管）；审计留一份摘要；外键干净。
func TestDeleteCancelledSubmission(t *testing.T) {
	e := newUploadsEnv(t)
	del := func(c *client, id int64) *response { return c.delete(fmt.Sprintf("/api/submissions/%d", id)) }
	v := e.create(e.m, map[string]any{"kind": "update", "account_id": 1, "platform": "pe", "listing_id": e.listingID(e.comp, "pe")})
	f := e.uploadFile(e.m, v.ID, "proof", "证明.png", pngData(t, 8, 8), 1<<20)
	if d := e.detail(e.m, v.ID); d.Can.Delete || e.detail(e.b, v.ID).Can.Delete {
		t.Fatal("草稿不能删")
	}
	del(e.m, v.ID).wantError(http.StatusConflict, "not_cancelled")
	for _, state := range []string{"pending", "returned", "approved"} {
		e.exec(`UPDATE submissions SET state = ?, content_digest = printf('%064d', 0) WHERE id = ?`, state, v.ID)
		del(e.m, v.ID).wantError(http.StatusConflict, "not_cancelled")
		del(e.b, v.ID).wantError(http.StatusConflict, "not_cancelled")
		if e.detail(e.b, v.ID).Can.Delete {
			t.Fatalf("%s 不能删", state)
		}
	}
	e.exec(`UPDATE submissions SET state = 'draft', content_digest = NULL WHERE id = ?`, v.ID)
	// 审批人撤销的：文件留 14 天，这时还在磁盘上。
	cur := e.detail(e.b, v.ID)
	e.b.post(fmt.Sprintf("/api/submissions/%d/cancel", v.ID), map[string]any{"revision": cur.Revision, "note": "不要了"}).
		wantStatus(http.StatusOK)
	file := e.diskPath(f.ID)
	if !exists(t, file) || e.count(`SELECT COUNT(*) FROM submission_bases WHERE submission_id = ?`, v.ID) != 1 {
		t.Fatal("撤销之后文件、快照应还在")
	}
	// 留下的上传会话（正常撤销时已经作废；这里模拟崩在中间留下的）和它的临时文件。
	sid := strings.Repeat("ab", 32)
	e.exec(`INSERT INTO upload_sessions (id, submission_id, role, name, size, user_id, created_at, updated_at, expires_at)
		VALUES (?, ?, 'package', 'a.zip', 10, ?, 0, 0, 9999999999)`, sid, v.ID, e.member.ID)
	temp := filepath.Join(e.subs.Dir, "tmp", sid)
	if err := os.WriteFile(temp, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	// 还没发的"退回"、发过的"批准"。
	e.exec(`INSERT INTO notify_conditions (key, kind, payload, first_seen_at, last_seen_at, ready_at) VALUES (?, ?, '{}', 0, 0, 0)`,
		fmt.Sprintf("%s:%d", notify.KindSubmissionReturned, v.ID), notify.KindSubmissionReturned)
	e.exec(`INSERT INTO notify_conditions (key, kind, payload, first_seen_at, last_seen_at, ready_at, notified_at) VALUES (?, ?, '{}', 0, 0, 0, 1)`,
		fmt.Sprintf("%s:%d", notify.KindSubmissionApproved, v.ID), notify.KindSubmissionApproved)

	if !e.detail(e.m, v.ID).Can.Delete || !e.detail(e.b, v.ID).Can.Delete {
		t.Fatal("已撤销的：提交人、审批人都能删")
	}
	tok, _ := e.issueToken(e.member, "写", iam.ScopeUploadsWrite)
	if e.detail(e.bearer(tok), v.ID).Can.Delete {
		t.Fatal("凭令牌的 can.delete 恒为假")
	}
	del(e.bearer(tok), v.ID).wantError(http.StatusForbidden, "token_not_allowed")
	del(e.m2, v.ID).wantError(http.StatusNotFound, "not_found")
	viewer := e.makeUser("viewer", userOpts{roles: []string{"viewer"}})
	del(e.loggedIn(viewer), v.ID).wantError(http.StatusForbidden, "forbidden")
	del(e.m, 99999).wantError(http.StatusNotFound, "not_found")

	del(e.m, v.ID).wantStatus(http.StatusOK)
	e.m.get(fmt.Sprintf("/api/submissions/%d", v.ID)).wantError(http.StatusNotFound, "not_found")
	for _, table := range []string{"submissions WHERE id", "submission_files WHERE submission_id", "upload_sessions WHERE submission_id",
		"submission_bases WHERE submission_id"} {
		if n := e.count(`SELECT COUNT(*) FROM `+table+` = ?`, v.ID); n != 0 {
			t.Fatalf("%s 还有 %d 行", table, n)
		}
	}
	if exists(t, file) || exists(t, temp) || exists(t, filepath.Join(e.subs.Dir, itoa(v.ID))) {
		t.Fatal("磁盘上留下了文件")
	}
	if e.count(`SELECT COUNT(*) FROM notify_conditions WHERE key = ?`, fmt.Sprintf("%s:%d", notify.KindSubmissionReturned, v.ID)) != 0 ||
		e.count(`SELECT COUNT(*) FROM notify_conditions WHERE key = ?`, fmt.Sprintf("%s:%d", notify.KindSubmissionApproved, v.ID)) != 1 {
		t.Fatal("还没发的通知应撤掉，发过的不管")
	}
	rows := e.auditOf("walter", "uploads.submission_deleted")
	var sum map[string]any
	if len(rows) != 1 || rows[0].Target != itoa(v.ID) || json.Unmarshal([]byte(rows[0].Detail), &sum) != nil {
		t.Fatalf("审计：%+v", rows)
	}
	if sum["title"] != "齿轮工坊" || sum["account_label"] != "账号 1" || sum["platform"] != "pe" || sum["kind"] != "update" ||
		sum["item_id"] != "4600000000000000001" || sum["creator_name"] != "walter" || sum["created_by"] != float64(e.member.ID) ||
		sum["ended_at"] == nil || sum["submission_id"] != float64(v.ID) || sum["files_on_disk"] != float64(1) ||
		sum["bytes_on_disk"] != float64(f.Size) {
		t.Fatalf("审计的摘要：%s", rows[0].Detail)
	}
	// 审批人删别人的。
	w := e.create(e.m, map[string]any{"kind": "new", "account_id": 1, "platform": "pe"})
	e.m.post(fmt.Sprintf("/api/submissions/%d/cancel", w.ID), map[string]any{"revision": w.Revision}).wantStatus(http.StatusOK)
	del(e.b, w.ID).wantStatus(http.StatusOK)
	if n := len(e.auditOf("frank", "uploads.submission_deleted")); n != 1 {
		t.Fatalf("审批人删的审计：%d", n)
	}
	// 编号不复用。
	if x := e.create(e.m, map[string]any{"kind": "new", "account_id": 1, "platform": "pe"}); x.ID <= w.ID {
		t.Fatalf("编号复用了：%d", x.ID)
	}
	e.fkClean()
}

// 批量删已撤销的：默认只删自己的；审批人 mine=false 删全部人的，没有审批权的 mine=false 照样只删自己的；没有可删的什么都不写；
// 审计一条带个数和编号；凭令牌 403。
func TestDeleteCancelledInBatch(t *testing.T) {
	e := newUploadsEnv(t)
	mk := func(c *client, cancel bool) int64 {
		v := e.create(c, map[string]any{"kind": "new", "account_id": 1, "platform": "pe"})
		if cancel {
			c.post(fmt.Sprintf("/api/submissions/%d/cancel", v.ID), map[string]any{"revision": v.Revision}).wantStatus(http.StatusOK)
		}
		return v.ID
	}
	a, b, keep := mk(e.m, true), mk(e.m, true), mk(e.m, false)
	other := mk(e.m2, true)
	var res deletedSubmissionsView
	tok, _ := e.issueToken(e.member, "写", iam.ScopeUploadsWrite)
	e.bearer(tok).post("/api/submissions/delete-cancelled", nil).wantError(http.StatusForbidden, "token_not_allowed")
	e.m.post("/api/submissions/delete-cancelled?mine=false", nil).wantStatus(http.StatusOK).decode(&res)
	if res.Deleted != 2 || !reflect.DeepEqual(res.IDs, []int64{a, b}) || res.Remaining != 0 {
		t.Fatalf("成员删自己的：%+v", res)
	}
	if e.count(`SELECT COUNT(*) FROM submissions WHERE id IN (?, ?)`, keep, other) != 2 {
		t.Fatal("草稿、别人的不该删")
	}
	// 审计一条：个数、编号，和每一份的摘要（同单个删除的；评审 r9 L2）。
	rows := e.auditOf("walter", "uploads.submissions_deleted")
	var batch struct {
		All         bool             `json:"all"`
		Count       int              `json:"count"`
		IDs         []int64          `json:"ids"`
		Submissions []map[string]any `json:"submissions"`
	}
	if len(rows) != 1 || json.Unmarshal([]byte(rows[0].Detail), &batch) != nil || batch.All || batch.Count != 2 ||
		!reflect.DeepEqual(batch.IDs, []int64{a, b}) || len(batch.Submissions) != 2 {
		t.Fatalf("审计：%+v", rows)
	}
	for i, s := range batch.Submissions {
		if s["submission_id"] != float64(batch.IDs[i]) || s["creator_name"] != "walter" || s["account_label"] != "账号 1" ||
			s["kind"] != "new" || s["platform"] != "pe" || s["files_on_disk"] != float64(0) || s["ended_at"] == nil {
			t.Fatalf("第 %d 份的摘要：%v", i, s)
		}
	}
	e.b.post("/api/submissions/delete-cancelled", nil).wantStatus(http.StatusOK).decode(&res)
	if res.Deleted != 0 || len(res.IDs) != 0 || res.Remaining != 0 || len(e.auditOf("frank", "uploads.submissions_deleted")) != 0 {
		t.Fatalf("审批人自己没有已撤销的：%+v", res)
	}
	e.b.post("/api/submissions/delete-cancelled?mine=false", nil).wantStatus(http.StatusOK).decode(&res)
	if res.Deleted != 1 || res.IDs[0] != other {
		t.Fatalf("审批人删全部人的：%+v", res)
	}
	e.fkClean()
}

// 成员：被分成比例 / 应得 / 打款引用的各自拒绝并给对原因（表驱动：每种组合），列表与详情的 can_delete、delete_blockers 与真删的
// 结果一致；干净的删得掉，绑定的账号解除绑定（.own 的人从此看不到任何成员的数据，也不报错）、负责的组件不再有负责人；删后结余、
// 年终结算、成员列表、打款页不出错；没有 members.manage 的人 403、看不到这两个字段。
func TestDeleteMember(t *testing.T) {
	e := newAdminEnv(t)
	acc := e.addAccount("账号 1", 0)
	comp := e.addComponent(acc, "4600000000000000001", "齿轮工坊", "pe")
	e.exec(`INSERT INTO periods (id, year, month, start_day, end_day, settlement_day, created_at) VALUES (1, 2026, 11, '2026-10-23', '2026-11-21', 21, 0)`)
	e.exec(`INSERT INTO period_accounts (period_id, account_id, platform) VALUES (1, ?, 'pe')`, acc)
	type memberItem struct {
		ID             int64     `json:"id"`
		CanDelete      *bool     `json:"can_delete"`
		DeleteBlockers *[]string `json:"delete_blockers"`
	}
	ids := map[int]int64{}
	for mask := 0; mask < 8; mask++ {
		var m memberView
		e.c.post("/api/members", map[string]any{"name": fmt.Sprintf("组合%d", mask)}).wantStatus(http.StatusOK).decode(&m)
		ids[mask] = m.ID
		if mask&1 != 0 {
			day := fmt.Sprintf("2027-01-%02d", mask+1) // 还没生效的一套也算
			e.exec(`INSERT INTO share_sets (component_id, effective_from, created_at) VALUES (?, ?, 0)`, comp, day)
			e.exec(`INSERT INTO share_entries (set_id, member_id, ratio_bps) SELECT id, ?, 10000 FROM share_sets
				WHERE component_id = ? AND effective_from = ?`, m.ID, comp, day)
		}
		if mask&2 != 0 {
			e.exec(`INSERT INTO period_shares (period_id, member_id, account_id, platform, earned_fen) VALUES (1, ?, ?, 'pe', 10)`, m.ID, acc)
		}
		if mask&4 != 0 {
			e.exec(`INSERT INTO payments (member_id, amount_fen, payment_date, created_at) VALUES (?, 100, '2026-12-01', 0)`, m.ID)
		}
	}
	var list []memberItem
	e.c.get("/api/members").wantStatus(http.StatusOK).decode(&list)
	byID := map[int64]memberItem{}
	for _, it := range list {
		byID[it.ID] = it
	}
	for mask := 0; mask < 8; mask++ {
		want := []string{}
		for i, code := range []string{"shares", "earned", "payments"} {
			if mask&(1<<i) != 0 {
				want = append(want, code)
			}
		}
		it := byID[ids[mask]]
		if it.CanDelete == nil || *it.CanDelete != (mask == 0) || it.DeleteBlockers == nil || !reflect.DeepEqual(*it.DeleteBlockers, want) {
			t.Fatalf("组合 %d 的列表：%+v", mask, it)
		}
		d, _ := detailOf(t, e.c, ids[mask])
		if d.CanDelete == nil || *d.CanDelete != (mask == 0) || !reflect.DeepEqual(d.DeleteBlockers, want) {
			t.Fatalf("组合 %d 的详情：%+v %v", mask, d.CanDelete, d.DeleteBlockers)
		}
		r := e.c.delete("/api/members/" + itoa(ids[mask]))
		if mask == 0 {
			r.wantStatus(http.StatusOK)
			continue
		}
		if eb := r.wantError(http.StatusConflict, "member_in_use"); !reflect.DeepEqual(eb.Reasons, want) {
			t.Fatalf("组合 %d 的原因：%+v", mask, eb)
		}
		if e.count(`SELECT COUNT(*) FROM members WHERE id = ?`, ids[mask]) != 1 {
			t.Fatalf("组合 %d 不该删掉", mask)
		}
	}

	// 干净的、有绑定账号、是负责人的：解除绑定、清掉负责人。
	var m memberView
	e.c.post("/api/members", map[string]any{"name": "清白"}).wantStatus(http.StatusOK).decode(&m)
	bound := e.makeUser("bound", userOpts{roles: []string{"member"}, member: m.ID})
	e.setOwner(comp, m.ID)
	bc := e.loggedIn(bound)
	viewer := e.makeUser("viewer", userOpts{roles: []string{"viewer"}})
	vc := e.loggedIn(viewer)
	vc.delete("/api/members/"+itoa(m.ID)).wantError(http.StatusForbidden, "forbidden")
	var raw []map[string]json.RawMessage
	vc.get("/api/members").wantStatus(http.StatusOK).decode(&raw)
	if _, ok := raw[0]["can_delete"]; ok {
		t.Fatal("没有 members.manage 的人不该有 can_delete")
	}
	if dv, _ := detailOf(t, vc, m.ID); dv.CanDelete != nil || dv.DeleteBlockers != nil {
		t.Fatal("没有 members.manage 的人详情里是 null")
	}
	var res memberDeletedView
	e.c.delete("/api/members/" + itoa(m.ID)).wantStatus(http.StatusOK).decode(&res)
	if !res.OK || len(res.UnboundAccounts) != 1 || res.UnboundAccounts[0].Username != "bound" ||
		!reflect.DeepEqual(res.ClearedComponents, []int64{comp}) {
		t.Fatalf("删除的回答：%+v", res)
	}
	if e.count(`SELECT COUNT(*) FROM users WHERE id = ? AND member_id IS NULL`, bound.ID) != 1 ||
		e.count(`SELECT COUNT(*) FROM components WHERE id = ? AND owner_member_id IS NULL`, comp) != 1 {
		t.Fatal("绑定、负责人应置空")
	}
	e.wantAudit(e.admin, "members.deleted", "清白",
		fmt.Sprintf(`{"cleared_components":[%d],"member_id":%d,"name":"清白","unbound_accounts":["bound"]}`, comp, m.ID))
	// 解除绑定的账号（只有 .own）：什么成员的数据都看不到，也不报错。
	for _, path := range []string{"/api/balances", "/api/payments", "/api/auth/me"} {
		bc.get(path).wantStatus(http.StatusOK)
	}
	bc.get("/api/members/"+itoa(m.ID)).wantError(http.StatusNotFound, "not_found")
	var balances []json.RawMessage
	bc.get("/api/balances").decode(&balances)
	if len(balances) != 0 {
		t.Fatalf("没绑定成员的看到了结余：%s", balances)
	}
	// 管理员这边各页照常。
	for _, path := range []string{"/api/balances", "/api/payments", "/api/members", "/api/settlements/2026", "/api/components"} {
		e.c.get(path).wantStatus(http.StatusOK)
	}
	e.c.get("/api/members/"+itoa(m.ID)).wantError(http.StatusNotFound, "not_found")
	// 名称可以再用，编号不复用。
	var again memberView
	e.c.post("/api/members", map[string]any{"name": "清白"}).wantStatus(http.StatusOK).decode(&again)
	if again.ID <= m.ID {
		t.Fatalf("编号复用了：%d", again.ID)
	}
	e.fkClean()
}

// 平台账号：不能删自己、最后一个拥有全部权限的、管不了的人；没身份确认 403；列表的 can_delete、delete_blocker 与之一致；删后
// 会话、令牌、QQ 绑定失效；没结束的提交被撤销（文件清掉）、已撤销和已批准的留着且提交人显示为已删除的账号；审计里旧记录的操作人
// 名字还在；绑定的成员不动；用户名可以重新使用；外键干净。
func TestDeleteUser(t *testing.T) {
	e := newUploadsEnv(t)
	tok, _ := e.issueToken(e.member, "命令行", iam.ScopeUploadsWrite)
	e.exec(`INSERT INTO qq_bindings (app_id, scene, group_id, openid, user_id, created_at) VALUES ('app', 'group', 'g1', 'o1', ?, 0)`, e.member.ID)
	draft := e.create(e.m, map[string]any{"kind": "new", "account_id": 1, "platform": "pe"})
	f := e.uploadFile(e.m, draft.ID, "proof", "证明.png", pngData(t, 8, 8), 1<<20)
	file := e.diskPath(f.ID)
	pending := e.create(e.m, map[string]any{"kind": "new", "account_id": 1, "platform": "pe"})
	approved := e.create(e.m, map[string]any{"kind": "new", "account_id": 1, "platform": "pe"})
	cancelled := e.create(e.m, map[string]any{"kind": "new", "account_id": 1, "platform": "pe"})
	e.exec(`UPDATE submissions SET state = 'pending', content_digest = printf('%064d', 0) WHERE id = ?`, pending.ID)
	e.exec(`UPDATE submissions SET state = 'approved', content_digest = printf('%064d', 0), review_decision = 'approved',
		reviewed_by = ? WHERE id = ?`, e.boss.ID, approved.ID)
	e.m.post(fmt.Sprintf("/api/submissions/%d/cancel", cancelled.ID), map[string]any{"revision": cancelled.Revision}).wantStatus(http.StatusOK)
	path := "/api/admin/users/" + itoa(e.member.ID)

	// 管不了的、最后一个拥有全部权限的、自己；列表里的 delete_blocker 和它们一致。
	e.makeRole("helpdesk", "admin.users", "balance.view.own", "payments.view.own", "income.view.own", "uploads.submit", "uploads.view.own")
	help := e.makeUser("help", userOpts{roles: []string{"helpdesk"}, totp: true, member: memberWalter})
	hc := e.loggedIn(help)
	hc.reauth(help)
	blockers := func(c *client) map[string]*string {
		var list []iam.UserView
		c.get("/api/admin/users").wantStatus(http.StatusOK).decode(&list)
		out := map[string]*string{}
		for _, u := range list {
			if u.CanDelete != (u.DeleteBlocker == nil) {
				t.Fatalf("can_delete 和 delete_blocker 对不上：%+v", u)
			}
			out[u.Username] = u.DeleteBlocker
		}
		return out
	}
	hb := blockers(hc)
	if hb["help"] == nil || *hb["help"] != "self" || hb["frank"] == nil || *hb["frank"] != "last_admin" || hb["sm"] == nil ||
		*hb["sm"] != "not_manageable" || hb["walter"] != nil {
		t.Fatalf("帮手看到的：%v", hb)
	}
	hc.delete("/api/admin/users/"+itoa(help.ID)).wantError(http.StatusConflict, "delete_self")
	hc.delete("/api/admin/users/"+itoa(e.boss.ID)).wantError(http.StatusConflict, "last_admin")
	hc.delete("/api/admin/users/"+itoa(e.member2.ID)).wantError(http.StatusForbidden, "forbidden")
	e.b.delete("/api/admin/users/99999").wantError(http.StatusNotFound, "not_found")
	e.b.delete("/api/admin/users/"+itoa(e.boss.ID)).wantError(http.StatusConflict, "delete_self")
	e.b.delete(path).wantError(http.StatusForbidden, "reauth_required")
	e.m.delete(path).wantError(http.StatusForbidden, "forbidden")
	e.bearer(tok).delete(path).wantError(http.StatusForbidden, "token_not_allowed")
	if e.count(`SELECT COUNT(*) FROM users WHERE id = ?`, e.member.ID) != 1 {
		t.Fatal("没删成的不该动")
	}
	if bb := blockers(e.b); bb["frank"] == nil || *bb["frank"] != "self" || bb["walter"] != nil || bb["help"] != nil {
		t.Fatalf("管理员看到的：%v", bb)
	}

	e.b.reauth(e.boss)
	var res deletedUserView
	e.b.delete(path).wantStatus(http.StatusOK).decode(&res)
	if res.Username != "walter" || res.Sessions < 1 || res.Devices != 1 || res.Tokens != 1 || res.QQBindings != 1 || res.SubmissionsCancelled != 2 {
		t.Fatalf("删除的回答：%+v", res)
	}
	e.m.get("/api/auth/me").wantError(http.StatusUnauthorized, "not_authenticated")
	e.bearer(tok).get("/api/submissions").wantError(http.StatusUnauthorized, "token_invalid")
	for _, q := range []string{`SELECT COUNT(*) FROM qq_bindings WHERE user_id = ?`, `SELECT COUNT(*) FROM access_tokens WHERE user_id = ?`,
		`SELECT COUNT(*) FROM sessions WHERE user_id = ?`, `SELECT COUNT(*) FROM login_devices WHERE user_id = ?`,
		`SELECT COUNT(*) FROM user_roles WHERE user_id = ?`} {
		if n := e.count(q, e.member.ID); n != 0 {
			t.Fatalf("%s：%d", q, n)
		}
	}
	// 他的提交：没结束的撤销了（文件清掉），已撤销、已批准的留着；提交人显示为已删除的账号。
	for id, state := range map[int64]string{draft.ID: "cancelled", pending.ID: "cancelled", approved.ID: "approved", cancelled.ID: "cancelled"} {
		v := e.detail(e.b, id)
		if v.State != state || !v.CreatorDeleted || v.CreatedBy != nil || v.CreatorName != "" {
			t.Fatalf("提交 %d：%+v", id, v)
		}
	}
	if v := e.detail(e.b, approved.ID); v.ReviewerDeleted || v.ReviewerName != "frank" {
		t.Fatalf("审批人还在：%+v", v)
	}
	if exists(t, file) || e.count(`SELECT COUNT(*) FROM submissions WHERE id = ? AND files_purged_at IS NOT NULL`, draft.ID) != 1 {
		t.Fatal("撤销的草稿文件应清掉")
	}
	rows := e.auditOf("frank", "uploads.cancelled")
	if len(rows) != 2 || !strings.Contains(rows[0].Detail, `"note":"账号已删除"`) {
		t.Fatalf("自动撤销的审计：%+v", rows)
	}
	// 审计：旧记录的操作人名字还在；删账号这一条带摘要。
	if e.count(`SELECT COUNT(*) FROM audit_log WHERE username = 'walter' AND user_id IS NULL`) == 0 ||
		e.count(`SELECT COUNT(*) FROM audit_log WHERE user_id = ?`, e.member.ID) != 0 {
		t.Fatal("旧审计的操作人")
	}
	deleted := e.auditOf("frank", "admin.user_deleted")
	if len(deleted) != 1 || deleted[0].Target != "walter" ||
		deleted[0].Detail != fmt.Sprintf(`{"user_id":%d,"username":"walter","display_name":"walter","roles":["member"],"member_id":%d,"sessions":%d,"devices":1,"tokens":1,"qq_bindings":1,"submissions_cancelled":2}`,
			e.member.ID, memberWalter, res.Sessions) {
		t.Fatalf("删账号的审计：%+v", deleted)
	}
	// 绑定的成员不动；用户名可以再用、编号不复用。
	if e.count(`SELECT COUNT(*) FROM members WHERE id = ?`, memberWalter) != 1 {
		t.Fatal("成员不该动")
	}
	var created iam.CreatedUser
	e.b.post("/api/admin/users", map[string]any{"username": "walter", "display_name": "新小明"}).wantStatus(http.StatusOK).decode(&created)
	if created.User.ID <= help.ID {
		t.Fatalf("编号复用了：%d", created.User.ID)
	}
	if e.detail(e.b, approved.ID).CreatorDeleted != true {
		t.Fatal("同名的新账号不是原来的提交人")
	}
	e.fkClean()
}
