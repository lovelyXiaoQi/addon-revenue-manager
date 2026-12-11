package works

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"arris/internal/accounts"
	"arris/internal/apperr"
	"arris/internal/catalog"
	"arris/internal/db"
	"arris/internal/netease"
	"arris/internal/submissions"
)

// 挂到主包（attach_master，b85）：作品按"不设"建出来之后，由平台发一次整份往返的更新（POST items/categories/pe/{作品}/update，
// 走 accounts.Manager.WriteItem：只发一次），把它设成某个主包的副包。真机上验过的（探测工具 0.8.5，2026-12-09）：
//
//   - 主包自己的详情：dlc_info = {dlc_switch: true, dlc_type: "master", master: {它自己}, slave_list: [{item_id, item_name}…]}；
//     主包和它名下每件副包拿到的 slave_list 逐项一致、先后一样；名单里可以有未上架的作品、已经不存在的作品的残留。
//   - 主包必须已上架：设成一件 init 作品的副包，网易回 status "fail"、msg「关联主包未上架」，两件都没变。
//   - 没验的：写入时 slave_list 是不是权威的、名单里那项已删作品的残留网易收不收。
//
// 所以：写之前（同一次操作里、紧挨着写）读作品列表（要完整：主包在架、这件 init）、读主包（dlc_type 是 master、名单形状对）、
// 读这件作品（dlc_type 是 off）；任何一条不满足就不写。正文 = 这件作品的最新详情（去掉只读的键、为空的效果类型）+ dlc_info：
// {dlc_switch: true, dlc_type: "slave", master: {主包, 主包详情里的名字}, slave_list: 主包此刻的名单（每一项原文、先后不变，
// 已有自己先去掉）+ 末尾自己}。别的键一个不动。写之前把主包此刻的名单（list_before）记进这次操作，永远留着；写完读主包和这件：
// list_before 里有一项不见了就记 slaves_missing、发通知（不自动补救）；自己挂上了、别的都在才算 done。

// SlaveRef 是名单里的一项（编号、名字）。
type SlaveRef struct {
	ItemID   string `json:"item_id"`
	ItemName string `json:"item_name"`
}

// SlaveEntry 是预览里主包名单的一项：在不在这个账号的作品列表里、状态。
type SlaveEntry struct {
	ItemID   string `json:"item_id"`
	ItemName string `json:"item_name"`
	InList   bool   `json:"in_list" doc:"在这个网易账号的作品列表里（不在的可能是已删作品的残留，原样带回）"`
	Status   string `json:"status" doc:"作品列表里的状态原文；不在列表里时空串"`
	// OtherAccount：不在这个账号的列表里、但平台记着它是别的网易账号的作品（r14 Z2）——不当残留。
	OtherAccount string `json:"other_account" doc:"不在这个网易账号的作品列表里、平台记着它是别的网易账号的作品时，那个账号在平台里的名字（不当残留：不见了照 missing 处理）；别的为空串"`
	// Acknowledged：只在预览的 lost 里有意义（r16 V1）。
	Acknowledged bool `json:"acknowledged" doc:"预览的 lost 里：这一件人放行过（同一个网易账号以前挂到这个主包时带 lost_acknowledged 发起、放行的就有它），不再为它挡；别处一律 false"`
}

// PreviewMaster 是预览里的主包。
type PreviewMaster struct {
	ItemID string       `json:"item_id"`
	Name   string       `json:"name" doc:"主包详情里的名字（读不到时是平台记的组件名）"`
	Status string       `json:"status" doc:"作品列表里主包的状态"`
	Count  int          `json:"count" doc:"主包此刻名下的副包个数（名单的项数）"`
	Slaves []SlaveEntry `json:"slaves" doc:"主包此刻的名单，原来的先后"`
}

// attachPlan 是写之前读到、算好的。
type attachPlan struct {
	masterName string
	listBefore json.RawMessage   // 主包此刻的 slave_list 原文（数组）
	items      []json.RawMessage // 名单的每一项原文
	refs       []SlaveRef
	selfName   string
	selfStatus string
	dlcInfo    []byte // 要发的 dlc_info
	body       []byte // 要发的整份正文
	already    bool   // 已经挂在这个主包下了
	master     *PreviewMaster
	digest     string                        // 名单的摘要（listDigest）
	items0     map[string]catalog.RemoteItem // 刚读的作品列表（预览给 lost 标此刻的状态）
	related    *relatedState                 // 写之前记下的主包和名单每一项（related_before）
}

// listRead 是读一次作品列表的结果。
type listRead struct {
	items    map[string]catalog.RemoteItem
	complete bool
	problem  string
}

// readList 读一次这个账号的作品列表（读请求，走账号的队列；带着"完不完整"），镜像进平台的上架项。作品操作前后读列表是人发起的，
// 按前台排（b88）。
func (s *Store) readList(ctx context.Context, accountID int64, platform string) (*listRead, error) {
	return s.readListAs(accounts.Foreground(ctx), accountID, platform)
}

// readListAs 同 readList，按调用方 ctx 的前台 / 后台排（到点自动读审核反馈的那次按后台，r20 R4）。
func (s *Store) readListAs(ctx context.Context, accountID int64, platform string) (*listRead, error) {
	rctx, cancel := context.WithTimeout(ctx, ListTimeout)
	defer cancel()
	started := s.now()
	list, err := s.Writer.ListItems(rctx, accountID, platform)
	if err != nil {
		return nil, err
	}
	// 作品操作的读只更新拿到的、不计缺席（b94：和定时拉取交错着读会把网易一次瞬时漏项凑成"连续两次缺席"）；平台自己删掉的作品
	// 由删除那一步直接记消失（catalog.MarkDeleted）。
	if _, err := s.catalog().MirrorPartialAt(context.WithoutCancel(ctx), accountID, platform, list.Items, started); err != nil {
		s.logger().Warn("作品操作：读到的作品列表没镜像进上架项", "account", accountID, "error", err.Error())
	}
	out := &listRead{items: map[string]catalog.RemoteItem{}, complete: list.Complete}
	for _, it := range list.Items {
		out.items[it.ItemID] = it
	}
	if !list.Complete {
		out.problem = list.Problem
		if out.problem == "" {
			out.problem = fmt.Sprintf("网易说有 %d 件、读到 %d 件", list.Want, len(list.Items))
		}
	}
	return out, nil
}

func (s *Store) readDetail(ctx context.Context, accountID int64, platform, itemID string) (json.RawMessage, error) {
	rctx, cancel := context.WithTimeout(ctx, ListTimeout)
	defer cancel()
	return s.Writer.ReadItemDetail(rctx, accountID, platform, itemID)
}

func validItemID(s string) bool { return len(s) == 19 && strings.Trim(s, "0123456789") == "" }

// jsonObject 解一个 JSON 对象（不是对象时 ok 为假）。
func jsonObject(raw json.RawMessage) (map[string]json.RawMessage, bool) {
	t := bytes.TrimSpace(raw)
	if len(t) == 0 || t[0] != '{' {
		return nil, false
	}
	var m map[string]json.RawMessage
	if json.Unmarshal(t, &m) != nil {
		return nil, false
	}
	return m, true
}

func jsonString(raw json.RawMessage) string {
	var s string
	_ = json.Unmarshal(raw, &s)
	return s
}

// refID 是名单一项里的作品编号（字符串或数字都认，数字按原文）；认不出时空串。
func refID(raw json.RawMessage) string {
	t := strings.TrimSpace(string(raw))
	var s string
	if json.Unmarshal([]byte(t), &s) != nil {
		s = t
	}
	if !validItemID(s) {
		return ""
	}
	return s
}

// slaveList 解名单：要是数组、每一项是带 19 位作品编号的对象；返回每一项的原文和编号、名字。
func slaveList(raw json.RawMessage) ([]json.RawMessage, []SlaveRef, bool) {
	var items []json.RawMessage
	t := bytes.TrimSpace(raw)
	if len(t) == 0 || t[0] != '[' || json.Unmarshal(t, &items) != nil {
		return nil, nil, false
	}
	refs := make([]SlaveRef, 0, len(items))
	for _, e := range items {
		o, ok := jsonObject(e)
		if !ok || refID(o["item_id"]) == "" {
			return nil, nil, false
		}
		refs = append(refs, SlaveRef{ItemID: refID(o["item_id"]), ItemName: jsonString(o["item_name"])})
	}
	return items, refs, true
}

// shortJSON 是给人看的原文片段。
func shortJSON(raw json.RawMessage) string {
	t := string(bytes.TrimSpace(raw))
	if t == "" {
		return "（没有）"
	}
	if r := []rune(t); len(r) > 60 {
		t = string(r[:60]) + "…"
	}
	return t
}

// attachDLC 是要发的 dlc_info：主包、主包此刻的名单（每一项原文、先后不变；已有自己的先去掉）、末尾自己。
func attachDLC(masterID, masterName string, items []json.RawMessage, refs []SlaveRef, selfID, selfName string) []byte {
	var b bytes.Buffer
	master, _ := json.Marshal(map[string]string{"item_id": masterID, "item_name": masterName})
	b.WriteString(`{"dlc_switch":true,"dlc_type":"slave","master":`)
	b.Write(master)
	b.WriteString(`,"slave_list":[`)
	first := true
	for i, e := range items {
		if refs[i].ItemID == selfID {
			continue
		}
		if !first {
			b.WriteByte(',')
		}
		first = false
		b.Write(bytes.TrimSpace(e))
	}
	self, _ := json.Marshal(map[string]string{"item_id": selfID, "item_name": selfName})
	if !first {
		b.WriteByte(',')
	}
	b.Write(self)
	b.WriteString("]}")
	return b.Bytes()
}

// attachBody 是整份往返的正文：这件作品的最新详情，照原来的先后，去掉只读的键、为空的 pri_effect_type / sub_effect_type、
// 详情里要是有的 is_check_apply；dlc_info 换成 dlc（详情里没有就接在末尾）；末尾 is_check_apply: false。别的键原样。
func attachBody(detail json.RawMessage, dlc []byte) ([]byte, error) {
	keys, vals, err := orderedKeys(detail)
	if err != nil {
		return nil, err
	}
	// 去掉的键、sync_item_info 的写法同 2.4 的更新（submissions.RoundTripDrop、RoundTripSyncInfo，r12 L4）。
	drop := submissions.RoundTripDrop(vals)
	if info, ok := submissions.RoundTripSyncInfo(vals["sync_item_info"]); ok {
		vals["sync_item_info"] = info
	}
	var b bytes.Buffer
	b.WriteByte('{')
	put := func(k string, v []byte) {
		if b.Len() > 1 {
			b.WriteByte(',')
		}
		key, _ := json.Marshal(k)
		b.Write(key)
		b.WriteByte(':')
		b.Write(v)
	}
	wroteDLC := false
	for _, k := range keys {
		switch {
		case drop[k]:
		case k == "dlc_info":
			put(k, dlc)
			wroteDLC = true
		default:
			put(k, bytes.TrimSpace(vals[k]))
		}
	}
	if !wroteDLC {
		put("dlc_info", dlc)
	}
	put("is_check_apply", []byte("false"))
	b.WriteByte('}')
	return b.Bytes(), nil
}

// orderedKeys 是一个 JSON 对象原文的键（原来的先后，去重）和值。
func orderedKeys(raw json.RawMessage) ([]string, map[string]json.RawMessage, error) {
	m, ok := jsonObject(raw)
	if !ok {
		return nil, nil, errors.New("详情不是 JSON 对象")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	_, _ = dec.Token()
	var keys []string
	seen := map[string]bool{}
	for dec.More() {
		t, err := dec.Token()
		if err != nil {
			return nil, nil, err
		}
		k, _ := t.(string)
		var skip json.RawMessage
		if err := dec.Decode(&skip); err != nil {
			return nil, nil, err
		}
		if !seen[k] {
			seen[k] = true
			keys = append(keys, k)
		}
	}
	return keys, m, nil
}

func emptyJSON(raw json.RawMessage) bool {
	switch strings.TrimSpace(string(raw)) {
	case "", "null", `""`, "[]", "{}":
		return true
	}
	return false
}

// attachPlanFor 是挂到主包写之前的那几次读和判断：返回算好的正文、名单，和不能写的原因（code 同 Blocker）。读不到的也按原因
// 给出（不是 error）。读的先后是作品列表 → 这件作品的详情 → 最后读主包（r12 L2：读完主包立刻落库、发出，把"读到名单之后网页上
// 有人改了主包"的窗口缩到最小）。主包的形状（r12 M4）：dlc_type 是 master、slave_list 是不空的、每项带 19 位编号的对象数组、
// dlc_info.master 指向它自己、名字取得到（dlc_info.master.item_name，空时用顶层 item_name），任何一条不满足都不写。
func (s *Store) attachPlanFor(ctx context.Context, accountID int64, platform, itemID, masterID, fallbackName string) (*attachPlan, []Blocker) {
	p := &attachPlan{master: &PreviewMaster{ItemID: masterID, Name: fallbackName, Slaves: []SlaveEntry{}}}
	var out []Blocker
	add := func(code, detail string) { out = append(out, Blocker{Code: code, Detail: detail}) }
	list, err := s.readList(ctx, accountID, platform)
	if err != nil {
		add("list_failed", "读作品列表失败："+err.Error())
		return p, out
	}
	if !list.complete {
		add("list_incomplete", "作品列表不完整（"+list.problem+"）：再试一次")
		return p, out
	}
	p.items0 = list.items
	m, okM := list.items[masterID]
	switch {
	case !okM:
		add("master_missing", "作品列表里没有主包 "+masterID)
	case m.Status != netease.ItemStatusOnline:
		add("master_not_online", fmt.Sprintf("主包在网易上是「%s」：主包要已上架（网易会回「关联主包未上架」）", statusLabel(m.Status)))
	}
	p.master.Status = m.Status
	p.related = &relatedState{Master: relatedOne{InList: okM, Status: m.Status, ApplyReviewTime: m.ApplyReviewTime}, Items: map[string]relatedOne{}}
	self, okS := list.items[itemID]
	switch {
	case !okS:
		add("listing_missing", "作品列表里没有这件作品")
	case self.Status != netease.ItemStatusInit:
		add("status_not_allowed", fmt.Sprintf("网易上是「%s」：挂到主包这一版只对「%s」的作品做", statusLabel(self.Status), statusLabel(netease.ItemStatusInit)))
	case self.PriType != nil && *self.PriType != 2:
		add("not_supported", "这件不是 add-ons（主类别 2）")
	}
	p.selfStatus = self.Status
	// 这件作品的详情（更新的底）。
	selfRaw, err := s.readDetail(ctx, accountID, platform, itemID)
	if err != nil {
		add("base_read_failed", "读这件作品的详情失败："+err.Error())
		return p, out
	}
	sd, ok := jsonObject(selfRaw)
	if !ok {
		add("self_shape_unknown", "这件作品的详情不是 JSON 对象")
		return p, out
	}
	p.selfName = jsonString(sd["item_name"])
	sdlc, ok := jsonObject(sd["dlc_info"])
	if !ok {
		add("self_shape_unknown", "这件作品详情里的 dlc_info 不是对象："+shortJSON(sd["dlc_info"]))
		return p, out
	}
	switch t := jsonString(sdlc["dlc_type"]); t {
	case "off":
	case "slave":
		mo, _ := jsonObject(sdlc["master"])
		if refID(mo["item_id"]) == masterID {
			p.already = true
			add("already_attached", "已经挂在这个主包下了")
		} else {
			add("already_slave", "已经是别的主包（"+refID(mo["item_id"])+"）的副包：换主包这一版不做")
		}
		return p, out
	case "master":
		add("self_is_master", "这件自己是主包")
		return p, out
	default:
		add("self_shape_unknown", "这件作品详情里的 dlc_type 认不出："+shortJSON(sdlc["dlc_type"]))
		return p, out
	}
	// 最后读主包的详情。
	raw, err := s.readDetail(ctx, accountID, platform, masterID)
	if err != nil {
		add("master_read_failed", "读主包的详情失败："+err.Error())
		return p, out
	}
	d, ok := jsonObject(raw)
	if !ok {
		add("master_shape_unknown", "主包的详情不是 JSON 对象")
		return p, out
	}
	p.related.Master.ItemVersion = jsonString(d["item_version"])
	dlc, ok := jsonObject(d["dlc_info"])
	if !ok {
		add("master_shape_unknown", "主包详情里的 dlc_info 不是对象："+shortJSON(d["dlc_info"]))
		return p, out
	}
	switch t := jsonString(dlc["dlc_type"]); t {
	case "master":
	case "off":
		add("master_not_master", "这件还不是主包（名下没有副包）：把一件作品变成主包这一版不做")
		return p, out
	case "slave":
		add("master_not_master", "这件是别的主包的副包，不是主包")
		return p, out
	default:
		add("master_shape_unknown", "主包详情里的 dlc_type 认不出："+shortJSON(dlc["dlc_type"]))
		return p, out
	}
	mo, _ := jsonObject(dlc["master"])
	if id := refID(mo["item_id"]); id != masterID {
		add("master_shape_unknown", "主包详情里的 dlc_info.master 指向的不是它自己（"+shortJSON(dlc["master"])+"）")
		return p, out
	}
	name := jsonString(mo["item_name"])
	if name == "" {
		name = jsonString(d["item_name"])
	}
	if name == "" {
		add("master_shape_unknown", "主包的名字取不到（dlc_info.master.item_name 和 item_name 都是空的）")
		return p, out
	}
	p.masterName, p.master.Name = name, name
	items, refs, ok := slaveList(dlc["slave_list"])
	switch {
	case !ok:
		add("master_shape_unknown", "主包的 slave_list 不是带作品编号的对象的数组："+shortJSON(dlc["slave_list"]))
		return p, out
	case len(refs) == 0:
		add("master_shape_unknown", "主包的 slave_list 是空的：主包名下该有副包，读到的东西不对")
		return p, out
	}
	p.items, p.refs, p.listBefore = items, refs, json.RawMessage(bytes.TrimSpace(dlc["slave_list"]))
	p.digest = listDigest(refs)
	p.master.Count = len(refs)
	for _, r := range refs {
		e := SlaveEntry{ItemID: r.ItemID, ItemName: r.ItemName}
		one := relatedOne{}
		if it, ok := list.items[r.ItemID]; ok {
			e.InList, e.Status = true, it.Status
			one = relatedOne{InList: true, Status: it.Status, ApplyReviewTime: it.ApplyReviewTime}
		} else {
			// 不在这个账号的列表里：平台记着它是别的网易账号的作品（含已经记成消失的）就不当残留（r14 Z2）。
			e.OtherAccount = otherAccountOf(ctx, s.DB, accountID, r.ItemID)
			one.OtherAccount = e.OtherAccount
		}
		p.related.Items[r.ItemID] = one
		p.master.Slaves = append(p.master.Slaves, e)
	}
	p.dlcInfo = attachDLC(masterID, p.masterName, p.items, p.refs, itemID, p.selfName)
	if p.body, err = attachBody(selfRaw, p.dlcInfo); err != nil {
		add("self_shape_unknown", "拼不出正文："+err.Error())
	}
	return p, out
}

// alertMissing 报"主包名下原有的副包少了"（每一项带写之前的状态）。
func (s *Store) alertMissing(ctx context.Context, o *opRow, missing []SlaveEntry) {
	if s.Alert == nil || len(missing) == 0 {
		return
	}
	a := SlavesMissing{OperationID: o.id, AccountID: o.accountID, ListingID: o.listingID, ItemID: o.itemID,
		MasterItemID: nullText(o.masterItemID), MasterName: nullText(o.masterName), Missing: missing}
	_ = s.DB.QueryRowContext(ctx, `SELECT label FROM netease_accounts WHERE id = ?`, o.accountID).Scan(&a.AccountLabel)
	_ = s.DB.QueryRowContext(ctx, `SELECT component_id FROM listings WHERE id = ?`, o.listingID).Scan(&a.ComponentID)
	if err := s.Alert(context.WithoutCancel(ctx), a); err != nil {
		s.logger().Error("作品操作：主包名下的副包少了，通知没发出去", "operation", o.id, "error", err.Error())
	}
}

// runAttach 做一次排着的挂到主包：读（作品列表、这件作品、最后主包）、判断，名单和预览时人看过的对得上（list_digest）、以前挂过的
// 副包都还在（或者人放行过）才落库（writing、正文、名单、写之前的状态一起）、发一次。
func (s *Store) runAttach(ctx context.Context, o *opRow) {
	stop := func(code, reason string) {
		s.logOp("挂到主包没有发", o.id, "code", code)
		_ = s.settle(ctx, o.id, StatePending, StateFailed, code, reason, nil, after{})
	}
	if s.Writer == nil {
		stop("sender_unavailable", "服务没有接上网易（没发）")
		return
	}
	master := nullText(o.masterItemID)
	plan, blocked := s.attachPlanFor(ctx, o.accountID, o.platform, o.itemID, master, nullText(o.masterName))
	if ctx.Err() != nil {
		return // 服务退出：留在 pending
	}
	defer s.changed()
	if plan.already {
		_ = s.settle(ctx, o.id, StatePending, StateDone, "already_attached", "已经挂在这个主包下了：没有发", nil, after{status: plan.selfStatus})
		return
	}
	if len(blocked) > 0 {
		parts := make([]string, 0, len(blocked))
		for _, b := range blocked {
			parts = append(parts, b.Detail)
		}
		stop(blocked[0].Code, strings.Join(parts, "；")+"（没发）")
		return
	}
	if d := nullText(o.listDigest); d != "" && d != plan.digest {
		stop("list_changed", "主包的名单在预览之后变了，重新预览（没发）")
		return
	}
	lost, err := lostSlaves(ctx, s.DB, o.accountID, o.id, master, o.itemID, plan.refs)
	if err != nil {
		s.logOp("挂到主包查以前的名单失败（没发）", o.id, "error", err.Error())
		return
	}
	if fresh := unacked(lost); len(fresh) > 0 && !o.lostAcknowledged {
		b := lostBlocker(lost)
		stop(b.Code, b.Detail+"（没发）")
		return
	}
	var acked any // 带 lost_acknowledged 发起的：记下这一刻放行的那几件（r16 V1）
	if o.lostAcknowledged && len(lost) > 0 {
		acked = idsJSON(lost)
	}
	related, _ := json.Marshal(plan.related)
	wctx := context.WithoutCancel(ctx)
	var busy []Blocker
	marked := false
	err = db.Tx(wctx, s.DB, func(tx *sql.Tx) error {
		l, err := loadListing(wctx, tx, o.listingID)
		if err != nil {
			return err
		}
		if busy, err = s.blockers(wctx, tx, l, o.kind, o.id); err != nil || len(busy) > 0 {
			return err
		}
		now := s.now()
		res, err := tx.ExecContext(wctx, `UPDATE work_operations SET state = 'writing', attempts = attempts + 1, request = ?, written_at = ?,
			status_before = ?, master_name = COALESCE(NULLIF(?, ''), master_name), list_before = ?, related_before = ?,
			lost_acked = COALESCE(?, lost_acked), updated_at = ? WHERE id = ? AND state = 'pending'`,
			string(plan.body), now, plan.selfStatus, plan.masterName, string(plan.listBefore), string(related), acked, now, o.id)
		if err != nil {
			return err
		}
		n, _ := res.RowsAffected()
		marked = n == 1
		return nil
	})
	if err != nil {
		s.logOp("挂到主包落库失败（没发）", o.id, "error", err.Error())
		return
	}
	if len(busy) > 0 {
		stop(busy[0].Code, busy[0].Detail+"（没发）")
		return
	}
	if !marked {
		return
	}
	if o, err = loadOp(wctx, s.DB, o.id); err != nil {
		return
	}
	cctx, cancel := context.WithTimeout(wctx, netease.WriteTimeout)
	res, err := s.Writer.WriteItem(cctx, o.accountID, o.itemID, plan.body)
	cancel()
	if err != nil {
		_ = s.settle(wctx, o.id, StateWriting, StateFailed, "netease_unavailable", "没发出去："+err.Error(), nil, after{})
		return
	}
	switch res.Outcome {
	case netease.WriteOK:
		s.attachAfter(wctx, o, res, false)
	case netease.WriteRejected:
		s.attachAfter(wctx, o, res, true)
	case netease.WriteNotLoggedIn:
		_ = s.settle(wctx, o.id, StateWriting, StateFailed, "netease_no_login", "网易说没登录（没处理）：重新登录网易账号之后再发起", res, after{})
	case netease.WriteNotSent:
		_ = s.settle(wctx, o.id, StateWriting, StateFailed, "netease_unavailable", res.Reason, res, after{})
	default:
		s.logOp("挂到主包的结果不明", o.id, "reason", res.Reason)
		_ = s.settle(wctx, o.id, StateWriting, StateUnknown, "write_unknown", "不知道网易生效没有（"+res.Reason+"）：没有自动重发，先核对", res, after{})
	}
}

// attachAfter 收尾网易明确回答了的写（接受或拒绝）：读作品列表、主包和这件作品（attachVerify）——
//   - 读不了：拒绝的 → 结果不明（rejected_unverified，名单变没变没核对，r12 L1）；接受的 → 结果不明（not_reflected）；
//   - 原有的、写之前在作品列表里的副包少了 → 结果不明 + slaves_missing + 通知；
//   - 主包或原有副包的状态 / 提审时刻 / 主包的 item_version 变了 → 结果不明 + related_changed + 通知（r12 M2）；
//   - 拒绝的 → rejected；接受、挂上了 → done（只有残留不见了也算，residue_dropped 留着给人看，不发通知，r12 M3）；
//     接受、没看到挂上 → 结果不明（not_reflected）。
func (s *Store) attachAfter(ctx context.Context, o *opRow, res *netease.WriteResult, rejected bool) {
	v, err := s.attachVerify(ctx, o)
	if err != nil {
		if rejected {
			_ = s.settle(ctx, o.id, StateWriting, StateUnknown, "rejected_unverified", "网易拒绝了；之后再读失败（"+err.Error()+
				"）：名单变没变没核对，先核对", res, after{})
		} else {
			_ = s.settle(ctx, o.id, StateWriting, StateUnknown, "not_reflected", "网易回了 ok，之后核对失败（"+err.Error()+"）：先核对", res, after{})
		}
		return
	}
	x := after{status: v.status, missing: v.missing, residue: v.residue, changed: v.changed, verify: true}
	switch {
	case len(v.missing) > 0:
		_ = s.settle(ctx, o.id, StateWriting, StateUnknown, "slaves_missing", "主包名下原有的副包不见了："+entryText(v.missing)+
			"（平台没有自动补救：照写之前的名单在网易的网页上挂回，再核对、定结论）", res, x)
		s.alertMissing(ctx, o, v.missing)
	case len(v.changed) > 0:
		_ = s.settle(ctx, o.id, StateWriting, StateUnknown, "related_changed", "写完之后主包或原有副包变了："+changeText(v.changed)+
			"（先在网易的网页上看，再核对、定结论）", res, x)
		s.alertRelated(ctx, o, v.changed)
	case rejected:
		_ = s.settle(ctx, o.id, StateWriting, StateRejected, "netease_rejected", "网易拒绝了（主包的名单没变）", res, x)
	case v.outcome == OutcomeEffective:
		_ = s.settle(ctx, o.id, StateWriting, StateDone, "", v.reason, res, x)
	default:
		_ = s.settle(ctx, o.id, StateWriting, StateUnknown, "not_reflected", "网易回了 ok，但还没看到挂上（"+v.reason+"）：先核对", res, x)
	}
}

// resolveMaster 是发起 / 预览挂到主包时的主包：给了 master_item_id 用它；没给、带了 submission_id 的取那份提交资料里的
// dlc_master。400 bad_master。
func resolveMaster(ctx context.Context, q db.Querier, l *listingRow, in StartInput) (string, error) {
	m := strings.TrimSpace(in.MasterItemID)
	if m == "" && in.SubmissionID != nil {
		var v sql.NullString
		if err := q.QueryRowContext(ctx, `SELECT json_extract(form, '$.dlc_master') FROM submissions WHERE id = ?`, *in.SubmissionID).Scan(&v); err != nil &&
			!errors.Is(err, sql.ErrNoRows) {
			return "", err
		}
		m = strings.TrimSpace(v.String)
		if m == "" {
			return "", apperr.BadRequest("bad_master", "那份提交的资料里没有主包：给 master_item_id")
		}
	}
	switch {
	case m == "":
		return "", apperr.BadRequest("bad_master", "挂到主包要给 master_item_id（或者带 submission_id，取那份提交资料里的主包）")
	case !validItemID(m):
		return "", apperr.BadRequest("bad_master", "master_item_id 要是 19 位数字的作品编号")
	case m == l.itemID:
		return "", apperr.BadRequest("bad_master", "主包不能是这件作品自己")
	}
	return m, nil
}

// masterCandidates 是这个账号能选的主包（同 internal/submissions 的候选：同一个网易账号、手机版、pri_type 2、在架，不含自己）。
func masterCandidates(ctx context.Context, q db.Querier, l *listingRow) ([]submissions.WorkOption, error) {
	_, masters, err := submissions.WorkCandidates(ctx, q, l.accountID)
	if err != nil {
		return nil, err
	}
	out := []submissions.WorkOption{}
	for _, m := range masters {
		if m.ItemID != l.itemID {
			out = append(out, m)
		}
	}
	return out, nil
}

// masterBlockers 是主包此刻（按平台记的）能不能选：不在候选里 → master_not_candidate。
func masterBlockers(ctx context.Context, q db.Querier, l *listingRow, master string) ([]Blocker, string, error) {
	list, err := masterCandidates(ctx, q, l)
	if err != nil {
		return nil, "", err
	}
	if i := slices.IndexFunc(list, func(o submissions.WorkOption) bool { return o.ItemID == master }); i >= 0 {
		return nil, list[i].Name, nil
	}
	return []Blocker{{Code: "master_not_candidate", Detail: "主包 " + master + " 不在能选的主包里（同一个网易账号、手机版 add-ons、在架、不是自己）"}}, "", nil
}

// attachUnverified 是挂到主包没有实证的写法。
func attachUnverified() []Unverified {
	return []Unverified{
		{Key: "dlc_info.slave_list",
			How:   "带主包此刻的完整名单：每一项原文、先后不变（已有自己先去掉），末尾加上自己",
			Basis: "真机读到主包和名下每件副包的 slave_list 逐项一致、先后一样（探测工具 0.8.5，2026-12-09）；写入时它是权威的、参考的还是网易不看，没核实——带完整名单在三种情况下都不会少",
			Check: "写完平台立刻读主包：list_before 的每一项都还在、自己也在（少了就记 slaves_missing、发通知）"},
		{Key: "对 init 作品带 dlc_info 的整份往返更新",
			How:   "POST items/categories/pe/{作品}/update：最新详情去掉只读的键和为空的效果类型，dlc_info 换成副包的写法，别的键一个不动，末尾 is_check_apply: false",
			Basis: "真机对一件 init 测试作品发过带 dlc_info（不带 slave_list）的同样形状的更新，走到了业务校验（「关联主包未上架」，两件都没变）；带完整名单、主包在架的没发过",
			Check: "写完读这件作品：dlc_type 是 slave、master 指向主包；被拒时看 msg、errors 的原文"},
		{Key: "名单里已不存在的那一项",
			How:   "主包名单里不在作品列表里的项（可能是已删作品的残留，读详情 404）也原样带回",
			Basis: "真机主包的名单里有一项已删作品的残留；网易收不收它没试过",
			Check: "被拒时看 errors 是不是指着 slave_list 的某一项"},
	}
}
