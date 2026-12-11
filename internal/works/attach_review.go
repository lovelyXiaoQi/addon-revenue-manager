package works

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"arris/internal/apperr"
	"arris/internal/db"
)

// r12 评审（评 640cadd）的修复（b89）：挂到主包写之前、写之后多看几样。
//
//   - M4：预览给出主包名单的摘要（list_digest：各项 item_id 按先后用逗号连起来的 SHA-256），发起时带回；后台真发之前读到的名单
//     算出来不一样就不发（list_changed）——人点头的名单就是发出去的那份。
//   - M3：写之前记下名单每一项在不在作品列表里（related_before）；写完 / 核对时不见了的分两类：写之前就不在列表里的（残留，
//     residue_dropped，不发通知、不挡"生效"）和在列表里的（missing，slaves_missing）。
//   - M2：写之前记下主包（列表里的 status、apply_review_time，详情的 item_version）和名单里每件在列表里的副包（status、
//     apply_review_time）；写完 / 核对时比一次，变了的记进 related_changed、停成结果不明、发通知。
//   - M1：以前对同一个主包的操作写之前在列表里的副包，此刻不在名单里了（master_lost_slaves）——不发，除非发起时带
//     lost_acknowledged。

// relatedOne 是写之前记下的一件：在不在作品列表里、列表里的状态和最近一次提审的时刻（主包另有详情里的 item_version）。
type relatedOne struct {
	InList          bool   `json:"in_list"`
	OtherAccount    string `json:"other_account,omitempty"`
	Status          string `json:"status"`
	ApplyReviewTime string `json:"apply_review_time"`
	ItemVersion     string `json:"item_version,omitempty"`
}

// relatedState 是写之前记下的主包和名单每一项（related_before）。
type relatedState struct {
	Master relatedOne            `json:"master"`
	Items  map[string]relatedOne `json:"items"`
}

// RelatedChange 是写完 / 核对时主包或原有副包变了的一样。
type RelatedChange struct {
	ItemID   string `json:"item_id"`
	ItemName string `json:"item_name"`
	Role     string `json:"role" enum:"master,slave" doc:"master 主包、slave 名单里原有的副包"`
	Key      string `json:"key" enum:"status,apply_review_time,item_version,in_list" doc:"变的是哪一样：列表里的状态、最近一次提审的时刻、主包详情的 item_version、在不在作品列表里。before / after：in_list 时是字符串 \"true\" / \"false\"，别的是原文字符串（空的是空串）"`
	Before   string `json:"before"`
	After    string `json:"after"`
	// Minor：只是主包详情的 item_version 变了（r14：网易可能把主包名单变了算成主包的一次更新）。判断照旧保守（related_changed），
	// 页面可以用平常色；定成生效不要额外的确认字段。
	Minor bool `json:"minor" doc:"只是主包的 item_version 变了（挂副包时网易可能本来就会让它涨）：判断照旧停在 related_changed，页面可用平常色；定成生效不要额外确认"`
}

// versionOnly：变了的只有主包的 item_version（r14）。
func versionOnly(list []RelatedChange) bool {
	if len(list) == 0 {
		return false
	}
	for _, c := range list {
		if !c.Minor {
			return false
		}
	}
	return true
}

// otherAccountOf：平台记着 itemID 是别的网易账号（不是 accountID）的作品时，那个账号在平台里的名字（listings 不看 missing_since）；
// 没有时空串（r14 Z2）。
func otherAccountOf(ctx context.Context, q db.Querier, accountID int64, itemID string) string {
	var label string
	_ = q.QueryRowContext(ctx, `SELECT COALESCE(a.label, '') FROM listings l JOIN netease_accounts a ON a.id = l.account_id
		WHERE l.item_id = ? AND l.account_id <> ? ORDER BY l.id LIMIT 1`, itemID, accountID).Scan(&label)
	return label
}

// listDigest 是名单的摘要：各项 item_id 按先后用逗号连起来的 SHA-256（十六进制小写）。
func listDigest(refs []SlaveRef) string {
	ids := make([]string, 0, len(refs))
	for _, r := range refs {
		ids = append(ids, r.ItemID)
	}
	sum := sha256.Sum256([]byte(strings.Join(ids, ",")))
	return hex.EncodeToString(sum[:])
}

// validDigest：64 位小写十六进制。
func validDigest(s string) bool {
	if len(s) != 64 {
		return false
	}
	for _, r := range s {
		if !(r >= '0' && r <= '9' || r >= 'a' && r <= 'f') {
			return false
		}
	}
	return true
}

func parseRelated(n sql.NullString) *relatedState {
	if !n.Valid {
		return nil
	}
	var r relatedState
	if json.Unmarshal([]byte(n.String), &r) != nil {
		return nil
	}
	return &r
}

// entriesOf 是名单（list_before 原文）每一项带上写之前在不在列表里、状态（没记下 related_before 的旧操作：都按不在、空串）。
func entriesOf(listBefore sql.NullString, rel *relatedState) []SlaveEntry {
	out := []SlaveEntry{}
	for _, r := range refsOf(listBefore) {
		e := SlaveEntry{ItemID: r.ItemID, ItemName: r.ItemName}
		if rel != nil {
			if one, ok := rel.Items[r.ItemID]; ok {
				e.InList, e.Status, e.OtherAccount = one.InList, one.Status, one.OtherAccount
			}
		}
		out = append(out, e)
	}
	return out
}

// verifyResult 是写之后（或核对时）读到的。
type verifyResult struct {
	outcome, reason string
	status          string // 这件作品此刻的状态（详情里的）
	missing         []SlaveEntry
	residue         []SlaveEntry
	changed         []RelatedChange
}

// attachVerify 是写之后（或核对时）读作品列表、主包和这件作品的详情：
//   - list_before 里此刻不在主包名单里的：写之前在作品列表里的进 missing，不在的（残留）进 residue（没有 related_before 的旧操作
//     一律当 missing）；
//   - 主包、名单里写之前在列表里的副包，状态 / 提审时刻 / 主包的 item_version 和写之前不一样的进 changed；
//   - outcome：自己在主包的名单里、自己的 dlc_type 是 slave 且 master 指向主包 → effective；自己还是 off、不在名单里 →
//     not_effective；别的 unclear。
//
// 读失败时 err 是读接口的错误（网易读不了时的 409 netease_unavailable、502 netease_error 等原样）。
func (s *Store) attachVerify(ctx context.Context, o *opRow) (*verifyResult, error) {
	itemID, masterID := o.itemID, nullText(o.masterItemID)
	rel := parseRelated(o.relatedBefore)
	list, err := s.readList(ctx, o.accountID, o.platform)
	if err != nil {
		return nil, err
	}
	raw, err := s.readDetail(ctx, o.accountID, o.platform, masterID)
	if err != nil {
		return nil, err
	}
	d, _ := jsonObject(raw)
	dlc, _ := jsonObject(d["dlc_info"])
	_, now, okList := slaveList(dlc["slave_list"])
	nowIDs := map[string]bool{}
	for _, r := range now {
		nowIDs[r.ItemID] = true
	}
	v := &verifyResult{missing: []SlaveEntry{}, residue: []SlaveEntry{}, changed: []RelatedChange{}}
	before := entriesOf(o.listBefore, rel)
	for _, e := range before {
		if e.ItemID == itemID || nowIDs[e.ItemID] {
			continue
		}
		if rel != nil && !e.InList && e.OtherAccount == "" {
			v.residue = append(v.residue, e)
		} else {
			v.missing = append(v.missing, e)
		}
	}
	// 定成生效之后的核对（少了的副包回没回来）只看 missing，不再拿写之前的状态比（r14 Z3：几天前的基线比出来的变化不是这次写的）。
	if rel != nil && o.state != StateDone {
		cmp := func(id, name, role, key, before, after string) {
			if before != after {
				v.changed = append(v.changed, RelatedChange{ItemID: id, ItemName: name, Role: role, Key: key, Before: before, After: after})
			}
		}
		masterName := nullText(o.masterName)
		if m, ok := list.items[masterID]; ok {
			cmp(masterID, masterName, "master", "status", rel.Master.Status, m.Status)
			cmp(masterID, masterName, "master", "apply_review_time", rel.Master.ApplyReviewTime, m.ApplyReviewTime)
		} else if list.complete {
			cmp(masterID, masterName, "master", "in_list", "true", "false")
		}
		if rel.Master.ItemVersion != "" {
			if after := jsonString(d["item_version"]); after != rel.Master.ItemVersion {
				v.changed = append(v.changed, RelatedChange{ItemID: masterID, ItemName: masterName, Role: "master", Key: "item_version",
					Before: rel.Master.ItemVersion, After: after, Minor: true})
			}
		}
		for _, e := range before {
			one := rel.Items[e.ItemID]
			if e.ItemID == itemID || !one.InList {
				continue
			}
			it, ok := list.items[e.ItemID]
			switch {
			case ok:
				cmp(e.ItemID, e.ItemName, "slave", "status", one.Status, it.Status)
				cmp(e.ItemID, e.ItemName, "slave", "apply_review_time", one.ApplyReviewTime, it.ApplyReviewTime)
			case list.complete:
				cmp(e.ItemID, e.ItemName, "slave", "in_list", "true", "false")
			}
		}
	}
	selfRaw, err := s.readDetail(ctx, o.accountID, o.platform, itemID)
	if err != nil {
		return nil, err
	}
	sd, _ := jsonObject(selfRaw)
	sdlc, _ := jsonObject(sd["dlc_info"])
	selfType := jsonString(sdlc["dlc_type"])
	mo, _ := jsonObject(sdlc["master"])
	v.status = jsonString(sd["status"])
	switch {
	case !okList && strings.TrimSpace(string(dlc["slave_list"])) != "null":
		v.outcome, v.reason = OutcomeUnclear, "主包的 slave_list 形状认不出："+shortJSON(dlc["slave_list"])
	case nowIDs[itemID] && selfType == "slave" && refID(mo["item_id"]) == masterID:
		v.outcome, v.reason = OutcomeEffective, fmt.Sprintf("挂上了：这件的 dlc_type 是 slave、主包是 %s，主包名单里有它（%d 项）", masterID, len(now))
	case !nowIDs[itemID] && selfType == "off":
		v.outcome, v.reason = OutcomeNotEffective, "还没挂上：这件的 dlc_type 还是 off，主包名单里没有它"
	default:
		v.outcome, v.reason = OutcomeUnclear, fmt.Sprintf("看不出来：这件的 dlc_type 是 %q、主包名单里%s它", selfType,
			map[bool]string{true: "有", false: "没有"}[nowIDs[itemID]])
	}
	if len(v.residue) > 0 {
		v.reason += "；名单里写之前就不在作品列表里的（残留）不见了：" + entryText(v.residue)
	}
	return v, nil
}

// readErr 是核对时读网易失败的错误：读接口给的（409 netease_unavailable 之类）原样，别的 502 netease_error（和提审、撤回一致）。
func readErr(err error) error {
	if _, ok := apperr.As(err); ok {
		return err
	}
	return apperr.New(http.StatusBadGateway, "netease_error", err.Error())
}

func entryText(list []SlaveEntry) string {
	parts := make([]string, 0, len(list))
	for _, e := range list {
		state := "写之前不在作品列表里"
		if e.InList {
			state = "写之前是「" + statusLabel(e.Status) + "」"
		}
		parts = append(parts, fmt.Sprintf("%s（%s，%s）", e.ItemID, e.ItemName, state))
	}
	return strings.Join(parts, "、")
}

func changeText(list []RelatedChange) string {
	parts := make([]string, 0, len(list))
	for _, c := range list {
		parts = append(parts, fmt.Sprintf("%s（%s）的 %s：%s → %s", c.ItemID, c.ItemName, c.Key, orDash(c.Before), orDash(c.After)))
	}
	return strings.Join(parts, "；")
}

func orDash(s string) string {
	if s == "" {
		return "（空）"
	}
	return s
}

// lostSlaves 是同一个网易账号里任何作品以往对主包 masterID 的挂到主包操作（不只这一件，r14 Z1）里，写之前在作品列表里的副包，
// 并上各次挂成了的作品自己——此刻不在 refs（主包名单）里的（M1）。itemID 是这次要挂的作品（不算），self 是这次操作（不算）。
// 人放行过的（同一个账号、同一个主包以往带 lost_acknowledged 发起的操作记下的 lost_acked）照旧列出、标 Acknowledged（r16 V1），
// 挡不挡看 unacked。定结论时带的 missing_acknowledged 不算放行：那只是知道少了、好收场，补不补回还没定（M1）。
func lostSlaves(ctx context.Context, q db.Querier, accountID, self int64, masterID, itemID string, refs []SlaveRef) ([]SlaveEntry, error) {
	acked, err := ackedLost(ctx, q, accountID, self, masterID)
	if err != nil {
		return nil, err
	}
	rows, err := q.QueryContext(ctx, `SELECT o.list_before, o.related_before, o.item_id, CASE WHEN o.detached_at IS NULL THEN o.state ELSE 'detached' END,
		COALESCE((SELECT c.name FROM listings l JOIN components c ON c.id = l.component_id WHERE l.id = o.listing_id), '')
		FROM work_operations o WHERE o.account_id = ? AND o.id <> ? AND o.kind = 'attach_master' AND o.master_item_id = ?
		AND (o.related_before IS NOT NULL OR o.state = 'done') ORDER BY o.id`, accountID, self, masterID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	now := map[string]bool{}
	for _, r := range refs {
		now[r.ItemID] = true
	}
	out := []SlaveEntry{}
	seen := map[string]bool{}
	keep := func(e SlaveEntry) {
		if e.ItemID != itemID && !now[e.ItemID] && !seen[e.ItemID] {
			seen[e.ItemID] = true
			e.Acknowledged = acked[e.ItemID]
			out = append(out, e)
		}
	}
	for rows.Next() {
		var lb, rb sql.NullString
		var opItem, state, name string
		if err := rows.Scan(&lb, &rb, &opItem, &state, &name); err != nil {
			return nil, err
		}
		for _, e := range entriesOf(lb, parseRelated(rb)) {
			if e.InList || e.OtherAccount != "" {
				keep(e)
			}
		}
		if state == StateDone {
			keep(SlaveEntry{ItemID: opItem, ItemName: name, InList: true})
		}
	}
	return out, rows.Err()
}

// ackedLost 是同一个网易账号里以往对主包 masterID 的挂到主包操作（self 不算）里人放行过的那几件（lost_acked 的并集，r16 V1）。
// 放行只对"放行之后一直不在"的有效（r17 V2）：某一件放行之后又出现在之后某一次操作写之前读到的主包名单里（list_before，挂回来了），
// 或者之后有一次做成了的挂到主包挂的就是它，那一次之前的放行作废——它再丢要重新挡。
func ackedLost(ctx context.Context, q db.Querier, accountID, self int64, masterID string) (map[string]bool, error) {
	rows, err := q.QueryContext(ctx, `SELECT id, lost_acked, list_before, item_id, state FROM work_operations WHERE account_id = ? AND id <> ?
		AND kind = 'attach_master' AND master_item_id = ? ORDER BY id`, accountID, self, masterID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	acked, seen := map[string]int64{}, map[string]int64{} // 作品编号 → 最后一次放行 / 最后一次在名单里的那次操作
	for rows.Next() {
		var id int64
		var text, before sql.NullString
		var item, state string
		if err := rows.Scan(&id, &text, &before, &item, &state); err != nil {
			return nil, err
		}
		for _, r := range refsOf(before) {
			seen[r.ItemID] = id
		}
		if state == StateDone {
			seen[item] = id
		}
		if text.Valid {
			var ids []string
			_ = json.Unmarshal([]byte(text.String), &ids)
			for _, x := range ids {
				acked[x] = id
			}
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := map[string]bool{}
	for x, at := range acked {
		if at > seen[x] {
			out[x] = true
		}
	}
	return out, nil
}

// unacked 是 lost 里人还没放行过的。
func unacked(lost []SlaveEntry) []SlaveEntry {
	var out []SlaveEntry
	for _, e := range lost {
		if !e.Acknowledged {
			out = append(out, e)
		}
	}
	return out
}

// idsJSON 是这几项的作品编号（JSON 数组）。
func idsJSON(list []SlaveEntry) string {
	ids := make([]string, 0, len(list))
	for _, e := range list {
		ids = append(ids, e.ItemID)
	}
	b, _ := json.Marshal(ids)
	return string(b)
}

// lostBlocker 是 master_lost_slaves 的说明（lost 里放行过的另外点明：只有又少了新的才挡）。
func lostBlocker(lost []SlaveEntry) Blocker {
	fresh := unacked(lost)
	text := "以前挂到这个主包时在名单里的副包，此刻不在主包的名单里了：" + entryText(fresh)
	if n := len(lost) - len(fresh); n > 0 {
		text += fmt.Sprintf("（另有 %d 件以前放行过，不再挡）", n)
	}
	return Blocker{Code: "master_lost_slaves", Detail: text + "。先在网易的网页上补回；确实不要了的，在发起的确认框里勾选"}
}

// RelatedChanged 是"挂到主包之后主包或原有副包变了"的通知内容（Store.AlertRelated）。
type RelatedChanged struct {
	OperationID  int64
	AccountID    int64
	AccountLabel string
	ListingID    int64
	ComponentID  int64 // 这件作品（挂的那件）所在的组件：通知链到它的发布标签（b110）
	ItemID       string
	MasterItemID string
	MasterName   string
	Changed      []RelatedChange
}

// alertRelated 报"挂到主包之后主包或原有副包变了"。
func (s *Store) alertRelated(ctx context.Context, o *opRow, changed []RelatedChange) {
	if s.AlertRelated == nil || len(changed) == 0 {
		return
	}
	a := RelatedChanged{OperationID: o.id, AccountID: o.accountID, ListingID: o.listingID, ItemID: o.itemID,
		MasterItemID: nullText(o.masterItemID), MasterName: nullText(o.masterName), Changed: changed}
	_ = s.DB.QueryRowContext(ctx, `SELECT label FROM netease_accounts WHERE id = ?`, o.accountID).Scan(&a.AccountLabel)
	_ = s.DB.QueryRowContext(ctx, `SELECT component_id FROM listings WHERE id = ?`, o.listingID).Scan(&a.ComponentID)
	if err := s.AlertRelated(context.WithoutCancel(ctx), a); err != nil {
		s.logger().Error("作品操作：挂到主包之后主包或副包变了，通知没发出去", "operation", o.id, "error", err.Error())
	}
}

// jsonText 是 v 的 JSON 原文（nil 切片时 "[]"）。
func jsonText(v any) string {
	b, err := json.Marshal(v)
	if err != nil || string(b) == "null" {
		return "[]"
	}
	return string(b)
}

func strPtr(n sql.NullString) *string {
	if !n.Valid {
		return nil
	}
	s := n.String
	return &s
}

// hasEntries：库里的名单（missing 之类）不空。
func hasEntries(n sql.NullString) bool {
	var l []SlaveEntry
	return n.Valid && json.Unmarshal([]byte(n.String), &l) == nil && len(l) > 0
}

// attachMissingOpen：已经定成生效、但最近一次读的 missing 不空（人放行过）的挂到主包——还能核对，看少了的回来了没有（r12 M1）。
func attachMissingOpen(o *opRow) bool {
	return o.kind == KindAttachMaster && o.state == StateDone && hasEntries(o.missing)
}

// auditMissing 是审计详情里少了的副包（works.operation_result、operation_checked、operation_resolved 一致，b94）：missing_count 是
// 个数，missing 是前 20 项的 {item_id 后 4 位, in_list}。
func auditMissing(detail map[string]any, missing []SlaveEntry) {
	detail["missing_count"] = len(missing)
	list := []map[string]any{}
	for i, m := range missing {
		if i == 20 {
			break
		}
		id := m.ItemID
		if len(id) > 4 {
			id = id[len(id)-4:]
		}
		list = append(list, map[string]any{"item_id": id, "in_list": m.InList})
	}
	detail["missing"] = list
}
