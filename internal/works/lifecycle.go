package works

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"arris/internal/apperr"
	"arris/internal/catalog"
	"arris/internal/db"
	"arris/internal/netease"
	"arris/internal/reviews"
	"arris/internal/submissions"
)

// b92：作品操作再加三种（四个 kind）——删除（只对从未上架的未提审作品）、上架、预约上架（和取消预约）。
//
//   - 删除（delete）：DELETE items/categories/pe/{作品}，不带正文（W1 真机核实过：init 的测试作品删除成功、删完列表里没有它；
//     两份参考实现同，都只在 init 时给删除）。门槛最高：写之前刚读的完整列表里是 init，详情里 item_real_status 是 99（从未上架）、
//     没有 first_online_time / online_time，不是主包（名单不空）也不是副包，详情里的名字和发起时输入的 confirm_name 逐字一样。
//     删完读列表看它不在了才算 done；平台这边走"作品从列表里消失"的那条路（完整列表镜像时记 missing_since），不删流水、组件、提交。
//   - 上架（online）：PUT …/online，正文 {"op_platform": "all"}（MCDevManager 的写法；mcdev_income 发 {}）。只对 accept。
//   - 预约上架（appoint_online）：PUT …/appoint_online，正文 {"appoint_online_time": "YYYY-MM-DD HH:MM:00"（北京时间）,
//     "op_platform": "all"}。只对 accept；时刻至少在 10 分钟之后、不超过 90 天（参考实现都没有上限，90 天是平台定的）。
//   - 取消预约（cancel_appoint）：同一条路径，appoint_online_time 为 null（两份参考实现同）。对已经预约的（列表里状态是
//     appoint_online，或者 accept 且 appoint_online_time 有值）。
//
// 上架、预约、取消预约都没有任何实证（真机没发过），结果不明一律停下由人核对。

// 这几种操作的种类。
const (
	KindDelete        = "delete"
	KindOnline        = "online"
	KindAppointOnline = "appoint_online"
	KindCancelAppoint = "cancel_appoint"
)

// ItemStatusAppointOnline 是预约上架之后列表里的状态（mcdev_income resource_workflow.dart L409 按它给"取消定时上架"；没实证）。
const ItemStatusAppointOnline = "appoint_online"

// 预约上架的时刻：离现在至少 AppointMinLead、至多 AppointMaxLead（参考实现都没有上限，90 天是平台定的，没核实）。
const (
	AppointMinLead = 10 * time.Minute
	AppointMaxLead = 90 * 24 * time.Hour
	// AppointLayout 是请求里的写法（北京时间到分钟）；发给网易的是 appointSendLayout（秒恒为 00，参考实现同）。
	AppointLayout     = "2006-01-02 15:04"
	appointSendLayout = "2006-01-02 15:04:05"
)

var bj = time.FixedZone("CST", 8*3600)

// netOp 是这一种在网易那边的操作（取消预约走 appoint_online 那条路径）。
func netOp(kind string) string {
	switch kind {
	case KindCancelAppoint:
		return netease.WorkAppointOnline
	case KindDelete:
		return netease.WorkDelete
	case KindSelfTest:
		return netease.WorkSelfTest
	case KindCancelSelfTest:
		return netease.WorkCancelSelfTest
	case KindChangePrice:
		return netease.WorkChangePrice
	}
	return kind
}

// lifecycleBody 是要发的正文（删除不带，nil）。
func lifecycleBody(kind, appointTime string) []byte {
	switch kind {
	case KindOnline:
		return []byte(`{"op_platform":"all"}`)
	case KindAppointOnline:
		b, _ := json.Marshal(appointTime)
		return []byte(`{"appoint_online_time":` + string(b) + `,"op_platform":"all"}`)
	case KindCancelAppoint:
		return []byte(`{"appoint_online_time":null,"op_platform":"all"}`)
	}
	return nil
}

// ParseAppointTime 把请求里的预约时刻（北京时间 "YYYY-MM-DD HH:MM"）换成发给网易的写法；不对 400 bad_appoint_time。
func ParseAppointTime(s string, now int64) (string, error) {
	t, err := time.ParseInLocation(AppointLayout, strings.TrimSpace(s), bj)
	if err != nil {
		return "", apperr.BadRequest("bad_appoint_time", "appoint_time 是北京时间 YYYY-MM-DD HH:MM")
	}
	switch {
	case t.Unix() < now+int64(AppointMinLead/time.Second):
		return "", apperr.BadRequest("bad_appoint_time", fmt.Sprintf("预约上架的时刻要在 %d 分钟之后", int(AppointMinLead/time.Minute)))
	case t.Unix() > now+int64(AppointMaxLead/time.Second):
		return "", apperr.BadRequest("bad_appoint_time", fmt.Sprintf("预约上架的时刻不能超过 %d 天之后", int(AppointMaxLead/(24*time.Hour))))
	}
	return t.Format(appointSendLayout), nil
}

// sameMoment：网易列表里的预约时刻（原文，写法没见过）和发出去的是同一刻（认 RFC 3339 和北京时间的"年-月-日 时:分:秒"）。
func sameMoment(got, sent string) bool {
	want, err := time.ParseInLocation(appointSendLayout, sent, bj)
	if err != nil || strings.TrimSpace(got) == "" {
		return false
	}
	for _, layout := range []string{time.RFC3339Nano, appointSendLayout, AppointLayout} {
		var t time.Time
		if layout == time.RFC3339Nano {
			t, err = time.Parse(layout, strings.TrimSpace(got))
		} else {
			t, err = time.ParseInLocation(layout, strings.TrimSpace(got), bj)
		}
		if err == nil {
			return t.Equal(want)
		}
	}
	return false
}

// PreviewWork 是预览里读到的这件作品（删除、上架用来确认是哪件、卖什么价）。
type PreviewWork struct {
	ItemID            string     `json:"item_id"`
	Name              string     `json:"name" doc:"详情里的作品名（删除时 confirm_name 要逐字等于它）"`
	Platform          string     `json:"platform" enum:"pe,pc"`
	Status            string     `json:"status" doc:"刚读的作品列表里的状态"`
	ItemRealStatus    *int64     `json:"item_real_status" doc:"详情里的 item_real_status（1 在架、8 上过架现在不在架、99 从未上架、100 自测）；没有时 null"`
	ApplyReviewTime   string     `json:"apply_review_time" doc:"最近一次提审的时刻（列表里的原文）；审核通过的时刻接口里没找到"`
	OnlineTime        string     `json:"online_time" doc:"详情里的 online_time 原文"`
	FirstOnlineTime   string     `json:"first_online_time" doc:"详情里的 first_online_time 原文"`
	AppointOnlineTime string     `json:"appoint_online_time" doc:"列表里的 appoint_online_time（已经预约时有）：网易给的原文，照存照给；见过的写法有 RFC 3339 与「年-月-日 时:分:秒」（参考实现），不带时区的按北京时间"`
	PriceType         string     `json:"price_type" doc:"定价方式原文（free、diamond……）"`
	Price             int64      `json:"price"`
	PriceRank         *int64     `json:"price_rank" doc:"钻石定价的档位下标；没有时 null"`
	DLCType           string     `json:"dlc_type" doc:"主包 / 副包：off、master、slave；认不出时空串"`
	MasterItemID      string     `json:"master_item_id" doc:"是副包时主包的编号"`
	Slaves            int        `json:"slaves" doc:"是主包时名单里有几项"`
	Prerequisites     []SlaveRef `json:"prerequisites" doc:"前置组件（详情里的 prerequisite_items）"`
	// SyncPC：r15。
	SyncPC bool `json:"sync_pc" doc:"同步生成了电脑版（详情里 sync_pc_flag 为真，或有 relate_item_id）：上架 / 预约带 op_platform all，电脑版多半会跟着上架；删除这一版不做（has_pc_twin）"`
	// Detached：b115（r20）。
	Detached *DetachSeen `json:"detached" doc:"删除：平台挂过它到主包、这次读到它已不在主包名下时的判断（预览只给出判断，不改平台记的；后台真发删除、确认能删时才把那次挂到主包标成已摘）；平台没挂过、还在主包名下、读不清的 null"`
}

// DetachSeen 是删除前读到的"平台挂过的这件已不在主包名下"（b115）。
type DetachSeen struct {
	OperationID  int64  `json:"operation_id" doc:"平台那次挂到主包的作品操作"`
	MasterItemID string `json:"master_item_id"`
	MasterName   string `json:"master_name" doc:"平台记的主包作品名；没有时空串"`
	How          string `json:"how" enum:"not_in_list,master_gone" doc:"not_in_list：读到的主包名单里已经没有它（在网易的网页上摘掉了）；master_gone：主包已不在本账号完整的作品列表里、读主包的详情网易回 404（主包在网易上删了）"`
	slaves       int    // 读到的主包名单有几项（审计用）
}

// lifecycleRead 是写之前（或预览时）读到、判断过的。
type lifecycleRead struct {
	work    PreviewWork
	reads   []string
	blocked []Blocker
	listed  bool      // 列表读到了、完整、这件在里面
	price   *PriceSet // 改价：详情里的现价（读不出时 nil）
}

// lifecycleCheck 读作品列表（要完整）和这件作品的详情（删除、上架、预约都读：删除要 item_real_status 和名字，上架、预约要给人看
// 定价；改价要现价、限时折扣、渠道价），按种类判断能不能发。confirmName、want（改价要改成的）是发起时给的（预览时可以为空）。
func (s *Store) lifecycleCheck(ctx context.Context, listingID, accountID int64, platform, itemID, kind, confirmName string,
	want *PriceSet, ranks []submissions.PriceRankOption) *lifecycleRead {
	r := &lifecycleRead{work: PreviewWork{ItemID: itemID, Platform: platform, Prerequisites: []SlaveRef{}}, reads: []string{}}
	add := func(code, detail string) { r.blocked = append(r.blocked, Blocker{Code: code, Detail: detail}) }
	r.reads = append(r.reads, "作品列表")
	list, err := s.readList(ctx, accountID, platform)
	if err != nil {
		add("list_failed", "读作品列表失败："+err.Error())
		return r
	}
	if !list.complete {
		add("list_incomplete", "作品列表不完整（"+list.problem+"）：再试一次")
		return r
	}
	it, ok := list.items[itemID]
	if !ok {
		add("listing_missing", "作品列表里没有这件作品")
		return r
	}
	r.listed = true
	r.work.Status, r.work.ApplyReviewTime, r.work.AppointOnlineTime = it.Status, it.ApplyReviewTime, it.AppointOnlineTime
	r.work.Name = it.Name
	r.reads = append(r.reads, "这件作品的详情")
	raw, err := s.readDetail(ctx, accountID, platform, itemID)
	if err != nil {
		add("base_read_failed", "读这件作品的详情失败："+err.Error())
		return r
	}
	d, ok := jsonObject(raw)
	if !ok {
		add("self_shape_unknown", "这件作品的详情不是 JSON 对象")
		return r
	}
	if n := jsonString(d["item_name"]); n != "" {
		r.work.Name = n
	}
	if n, ok := jsonInt(d["item_real_status"]); ok {
		r.work.ItemRealStatus = &n
	}
	r.work.OnlineTime, r.work.FirstOnlineTime = jsonString(d["online_time"]), jsonString(d["first_online_time"])
	r.work.PriceType = jsonString(d["price_type"])
	if n, ok := jsonInt(d["price"]); ok {
		r.work.Price = n
	}
	if n, ok := jsonInt(d["price_rank"]); ok {
		r.work.PriceRank = &n
	}
	dlc, dlcOK := jsonObject(d["dlc_info"])
	slavesOK := true
	if dlcOK {
		r.work.DLCType = jsonString(dlc["dlc_type"])
		mo, _ := jsonObject(dlc["master"])
		if r.work.DLCType == "slave" {
			r.work.MasterItemID = refID(mo["item_id"])
		}
		if r.work.DLCType == "master" {
			_, refs, ok := slaveList(dlc["slave_list"])
			r.work.Slaves, slavesOK = len(refs), ok
		}
	}
	r.work.SyncPC = strings.TrimSpace(string(d["sync_pc_flag"])) == "true" || (refID(d["relate_item_id"]) != "" && !emptyJSON(d["relate_item_id"]))
	if _, refs, ok := slaveList(d["prerequisite_items"]); ok {
		r.work.Prerequisites = refs
	}
	switch kind {
	case KindDelete:
		switch {
		case it.Status != netease.ItemStatusInit:
			add("status_not_allowed", fmt.Sprintf("网易上是「%s」：删除只对从未上架的「%s」作品", statusLabel(it.Status), statusLabel(netease.ItemStatusInit)))
		case r.work.ItemRealStatus == nil || *r.work.ItemRealStatus != 99:
			add("status_not_allowed", "详情里的 item_real_status 不是 99（从未上架）："+shortJSON(d["item_real_status"]))
		case !emptyJSON(d["first_online_time"]) || !emptyJSON(d["online_time"]):
			add("status_not_allowed", "详情里有上架时刻（first_online_time / online_time）：上过架的不删")
		}
		switch {
		case !dlcOK:
			add("self_shape_unknown", "详情里的 dlc_info 缺了或认不出："+shortJSON(d["dlc_info"]))
		case r.work.DLCType == "master" && !slavesOK:
			add("has_slaves", "这件是主包，名单读不出："+shortJSON(dlc["slave_list"]))
		case r.work.DLCType == "master" && r.work.Slaves > 0:
			add("has_slaves", fmt.Sprintf("这件是主包、名下有 %d 项：删除这一版不做", r.work.Slaves))
		case r.work.DLCType == "slave":
			add("is_slave", "这件是副包（主包 "+r.work.MasterItemID+"）：删掉会在主包的名单里留下残留，先在网易的网页上摘掉")
		case r.work.DLCType != "" && r.work.DLCType != "off" && r.work.DLCType != "master":
			add("self_shape_unknown", "详情里的 dlc_type 认不出："+r.work.DLCType)
		case r.work.DLCType == "off" || r.work.DLCType == "":
			// 平台挂过它到主包（b107 D1）：以刚读的为准——这件已经不是副包，再读那个主包、名单里也没有它，才算在网页上摘掉了。
			if b := s.detachedCheck(ctx, r, list, listingID, accountID, platform, itemID); b != nil {
				r.blocked = append(r.blocked, *b)
			}
		}
		if r.work.SyncPC {
			add("has_pc_twin", "这件同步生成了电脑版（sync_pc_flag / relate_item_id）：删了手机版、电脑版那件会怎样没见过，这一版不删")
		}
		if confirmName != "" && confirmName != r.work.Name {
			add("name_changed", "网易上的名字是「"+r.work.Name+"」，和确认时输入的不一样")
		}
	case KindOnline, KindAppointOnline:
		if it.Status != netease.ItemStatusAccept {
			add("status_not_allowed", fmt.Sprintf("网易上是「%s」：%s只对「%s」（审核通过、未上架）的作品", statusLabel(it.Status), KindLabel(kind),
				statusLabel(netease.ItemStatusAccept)))
		}
	case KindChangePrice:
		var more []Blocker
		r.price, more = priceBlockers(it.Status, d, want, ranks, s.now())
		r.blocked = append(r.blocked, more...)
	case KindCancelAppoint:
		switch {
		case it.Status == netease.ItemStatusAccept && strings.TrimSpace(it.AppointOnlineTime) == "":
			add("no_appointment", "审核通过、没有预约上架：没有可取消的")
		case it.Status != ItemStatusAppointOnline && it.Status != netease.ItemStatusAccept:
			add("status_not_allowed", fmt.Sprintf("网易上是「%s」、没有预约上架：没有可取消的", statusLabel(it.Status)))
		}
	}
	return r
}

// jsonInt 是 JSON 里的整数（数字或数字字符串）。
func jsonInt(raw json.RawMessage) (int64, bool) {
	var n json.Number
	text := strings.Trim(strings.TrimSpace(string(raw)), `"`)
	if text == "" || text == "null" {
		return 0, false
	}
	n = json.Number(text)
	v, err := n.Int64()
	return v, err == nil
}

// runLifecycle 做一次排着的删除 / 上架 / 预约 / 取消预约：读（列表 → 详情）、判断，落库（writing、正文、写之前的状态）、发一次。
func (s *Store) runLifecycle(ctx context.Context, o *opRow) {
	stop := func(code, reason string) {
		s.logOp("作品操作没有发", o.id, "code", code)
		_ = s.settle(ctx, o.id, StatePending, StateFailed, code, reason, nil, after{})
	}
	if s.Writer == nil {
		stop("sender_unavailable", "服务没有接上网易（没发）")
		return
	}
	want := priceOf(o.priceNew)
	// 改价（r19 M2）：档位表要新（太旧就现读一次）；发起和真发之间表变了以此刻的为准——发起时确认的钻石数要还是表里那一档的。
	var ranks []submissions.PriceRankOption
	var tableBlocked []Blocker
	if o.kind == KindChangePrice {
		var b *Blocker
		if ranks, b = s.freshPriceTable(ctx, o.accountID); b != nil {
			tableBlocked = append(tableBlocked, *b)
		} else if want != nil {
			if p, ok := rankPrice(ranks, want.PriceRank); !ok || p != want.Price {
				tableBlocked = append(tableBlocked, Blocker{Code: "price_table_mismatch", Detail: fmt.Sprintf(
					"发起时确认的是 %s，此刻的档位表里%s：以此刻的表为准，对不上不改价", want.text(), map[bool]string{true: fmt.Sprintf("档位 %d 是 %d 钻石", want.PriceRank, p),
						false: fmt.Sprintf("没有档位 %d", want.PriceRank)}[ok])})
			}
		}
	}
	r := s.lifecycleCheck(ctx, o.listingID, o.accountID, o.platform, o.itemID, o.kind, nullText(o.confirmName), want, ranks)
	if ctx.Err() != nil {
		return // 服务退出：留在 pending
	}
	defer s.changed()
	r.blocked = append(tableBlocked, r.blocked...)
	if o.kind == KindChangePrice && want == nil {
		r.blocked = append(r.blocked, Blocker{Code: "price_shape_unknown", Detail: "这次改价没有记下要改成的定价"})
	}
	if o.kind == KindAppointOnline {
		if t, err := time.ParseInLocation(appointSendLayout, nullText(o.appointTime), bj); err != nil || t.Unix() <= s.now() {
			r.blocked = append(r.blocked, Blocker{Code: "appoint_time_passed", Detail: "预约的时刻已经过了：重新发起"})
		}
	}
	if len(r.blocked) > 0 {
		parts := make([]string, 0, len(r.blocked))
		for _, b := range r.blocked {
			parts = append(parts, b.Detail)
		}
		stop(r.blocked[0].Code, strings.Join(parts, "；")+"（没发）")
		return
	}
	body := lifecycleBody(o.kind, nullText(o.appointTime))
	if o.kind == KindChangePrice {
		body = want.body()
	}
	request := "null"
	if body != nil {
		request = string(body)
	}
	wctx := context.WithoutCancel(ctx)
	var busy []Blocker
	marked := false
	err := db.Tx(wctx, s.DB, func(tx *sql.Tx) error {
		l, err := loadListing(wctx, tx, o.listingID)
		if err != nil {
			return err
		}
		if busy, err = s.blockers(wctx, tx, l, o.kind, o.id); err != nil || len(busy) > 0 {
			return err
		}
		// 删除：平台挂过它、刚读到已不在主包名下（b107 D1、b115）——确认能删、真发之前才把那次挂到主包标成已摘。
		if o.kind == KindDelete && r.work.Detached != nil {
			if err := s.markDetached(wctx, tx, r.work.Detached, o); err != nil {
				return err
			}
		}
		now := s.now()
		res, err := tx.ExecContext(wctx, `UPDATE work_operations SET state = 'writing', attempts = attempts + 1, request = ?, written_at = ?,
			status_before = ?, review_time_before = NULLIF(?, ''), real_status_before = ?, appoint_before = NULLIF(?, ''),
			price_before = COALESCE(?, price_before), updated_at = ? WHERE id = ? AND state = 'pending'`, request, now, r.work.Status,
			r.work.ApplyReviewTime, r.work.ItemRealStatus, r.work.AppointOnlineTime, priceText(r.price), now, o.id)
		if err != nil {
			return err
		}
		n, _ := res.RowsAffected()
		marked = n == 1
		return nil
	})
	if err != nil {
		s.logOp("作品操作落库失败（没发）", o.id, "error", err.Error())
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
	res, err := s.Writer.OperateWork(cctx, o.accountID, o.itemID, netOp(o.kind), body)
	cancel()
	if err != nil {
		_ = s.settle(wctx, o.id, StateWriting, StateFailed, "netease_unavailable", "没发出去："+err.Error(), nil, after{})
		return
	}
	switch res.Outcome {
	case netease.WriteOK:
		s.lifecycleAfter(wctx, o, res)
	case netease.WriteRejected:
		_ = s.settle(wctx, o.id, StateWriting, StateRejected, "netease_rejected", "网易拒绝了（作品没被改动）", res, after{})
	case netease.WriteNotLoggedIn:
		_ = s.settle(wctx, o.id, StateWriting, StateFailed, "netease_no_login", "网易说没登录（没处理）：重新登录网易账号之后再发起", res, after{})
	case netease.WriteNotSent:
		_ = s.settle(wctx, o.id, StateWriting, StateFailed, "netease_unavailable", res.Reason, res, after{})
	default:
		s.logOp("作品操作的结果不明", o.id, "reason", res.Reason)
		_ = s.settle(wctx, o.id, StateWriting, StateUnknown, "write_unknown", "不知道网易生效没有（"+res.Reason+"）：没有自动重发，先核对", res, after{})
	}
}

// lifecycleAfter 收尾网易回 ok 的写：读一次作品列表（完整时镜像会把删掉的那件记成消失），看生效了没有；生效了 done，没看到
// （或读不了）结果不明（not_reflected）。回复里有没见过的形状（排队确认之类）也照样按列表判断，原文只存库。
func (s *Store) lifecycleAfter(ctx context.Context, o *opRow, res *netease.WriteResult) {
	lr, err := s.lifecycleRead(ctx, o)
	outcome, why := lr.outcome, lr.why
	x := after{status: lr.status, appoint: lr.appoint, price: lr.price}
	// 说的是实际读的那个东西（b117）：改价读详情里的定价，别的读作品列表。
	readWhat, notYet := "读作品列表核对失败", "但作品列表里还没看到变化"
	if o.kind == KindChangePrice {
		readWhat, notYet = "读作品列表、详情核对失败", "但详情里的定价没变"
	}
	switch {
	case err != nil:
		_ = s.settle(ctx, o.id, StateWriting, StateUnknown, "not_reflected", "网易回了 ok，"+readWhat+"（"+err.Error()+"）：先核对", res, x)
	case outcome == OutcomeUnclear && lifecycleCode(o.kind, why) != "":
		_ = s.settle(ctx, o.id, StateWriting, StateUnknown, lifecycleCode(o.kind, why), why, res, x)
	case outcome == OutcomeEffective:
		_ = s.settle(ctx, o.id, StateWriting, StateDone, "", why, res, x)
		s.markDeleted(ctx, o)
	default:
		_ = s.settle(ctx, o.id, StateWriting, StateUnknown, "not_reflected", "网易回了 ok，"+notYet+"（"+why+"）：先核对", res, x)
	}
}

// markDeleted：删除生效了（刚读的完整列表里没有它，或者人核对后定成生效）——上架项直接记成消失（b94），不等定时拉取。
func (s *Store) markDeleted(ctx context.Context, o *opRow) {
	if o.kind != KindDelete {
		return
	}
	if err := s.catalog().MarkDeleted(context.WithoutCancel(ctx), o.listingID, s.now()); err != nil {
		s.logger().Error("作品操作：删除之后上架项没记成消失", "operation", o.id, "error", err.Error())
	}
}

// errListIncomplete：核对时列表不完整、没看到这件（这次不记）。
var errListIncomplete = apperr.New(http.StatusConflict, "list_incomplete", "作品列表不完整，没看到这件作品：过一会儿再核对（这次没记）")

// lifecycleEffect 读作品列表（改价另读详情），判断这一次生效了没有：
//   - 删除：列表完整、没有它 → effective；还在、状态和写之前一样 → not_effective；别的 unclear；列表不完整、没看到它 → 错误
//     list_incomplete（不下结论）。
//   - 上架：状态是 online → effective；还是写之前的状态 → not_effective；别的 unclear。
//   - 预约：列表里的 appoint_online_time 等于发出去的（或者状态是 appoint_online）→ effective；状态没变、没有预约时刻 → not_effective。
//   - 取消预约：没有预约时刻、状态不是 appoint_online → effective；预约时刻没变 → not_effective。
//   - 改价：列表里还有它时读详情（judgePrice）：三个价格字段都等于发出去的 → effective；都还是写之前的 → not_effective；别的
//     unclear（price_mismatch）。状态照记（和写之前不一样时操作上标 status_changed）。
func (s *Store) lifecycleEffect(ctx context.Context, o *opRow) (outcome, why, status string, err error) {
	lr, err := s.lifecycleRead(ctx, o)
	return lr.outcome, lr.why, lr.status, err
}

// lcResult 是 lifecycleRead 读到、判断过的：另给预约时刻（appoint_online_time 原文，r15 F3）、改价读到的定价。
type lcResult struct {
	outcome, why, status, appoint string
	price                         *PriceSet
}

// lifecycleRead 同 lifecycleEffect，另给读到的预约时刻、定价。
func (s *Store) lifecycleRead(ctx context.Context, o *opRow) (lcResult, error) {
	list, err := s.readList(ctx, o.accountID, o.platform)
	if err != nil {
		return lcResult{}, err
	}
	it, found := list.items[o.itemID]
	r := lcResult{appoint: strings.TrimSpace(it.AppointOnlineTime)}
	if o.kind == KindChangePrice && found {
		if r.price, err = s.readPrice(ctx, o); err != nil {
			return lcResult{}, err
		}
		r.status = it.Status
		r.outcome, r.why = judgePrice(o, r.price)
		return r, nil
	}
	r.outcome, r.why, r.status, err = judgeLifecycle(o, list, it, found)
	return r, err
}

// judgeLifecycle 是 lifecycleEffect 的判断（不读网易）。
func judgeLifecycle(o *opRow, list *listRead, it catalog.RemoteItem, found bool) (outcome, why, status string, err error) {
	before := nullText(o.statusBefore)
	if !found {
		if !list.complete {
			return "", "", "", errListIncomplete
		}
		if o.kind == KindDelete {
			return OutcomeEffective, "作品列表里已经没有它了", "", nil
		}
		return OutcomeUnclear, "网易的作品列表里没有这件作品", "", nil
	}
	status = it.Status
	switch o.kind {
	case KindDelete:
		if status == before {
			return OutcomeNotEffective, "列表里还有它，状态还是「" + statusLabel(status) + "」", status, nil
		}
	case KindOnline:
		switch status {
		case netease.ItemStatusOnline:
			return OutcomeEffective, "上架了：状态是「" + statusLabel(status) + "」", status, nil
		case before:
			return OutcomeNotEffective, "状态还是「" + statusLabel(status) + "」", status, nil
		}
	case KindAppointOnline:
		got := strings.TrimSpace(it.AppointOnlineTime)
		switch {
		case got != "" && sameMoment(got, nullText(o.appointTime)):
			return OutcomeEffective, "预约上了：appoint_online_time 是 " + got + "，状态「" + statusLabel(status) + "」", status, nil
		case got != "" && got != strings.TrimSpace(nullText(o.appointBefore)):
			// r15 F3：列表给了预约时刻、但不是发出去的那一刻（时区、写法不同都在这里）——不算成功。
			return OutcomeUnclear, mismatchPrefix + "列表里的预约时刻是 " + got + "，发出去的是 " + nullText(o.appointTime), status, nil
		case got == "" && status == ItemStatusAppointOnline:
			return OutcomeEffective, "预约上了：状态「" + statusLabel(status) + "」（列表没给预约时刻，见未核实）", status, nil
		case status == before && got == strings.TrimSpace(nullText(o.appointBefore)):
			return OutcomeNotEffective, "状态还是「" + statusLabel(status) + "」，appoint_online_time 没变", status, nil
		}
	case KindCancelAppoint:
		switch {
		case status == netease.ItemStatusOnline:
			// r15 F2：取消预约之后作品直接上架了——不算"取消了"（平台记的状态已经更新，通知那边照常发"上架"）。
			return OutcomeUnclear, onlinePrefix + "取消预约之后作品的状态是「" + statusLabel(status) + "」：网易可能已经按预约上架了", status, nil
		case strings.TrimSpace(it.AppointOnlineTime) == "" && status == netease.ItemStatusAccept:
			return OutcomeEffective, "预约取消了：没有 appoint_online_time，状态回到「" + statusLabel(status) + "」", status, nil
		case status == before && strings.TrimSpace(it.AppointOnlineTime) == strings.TrimSpace(nullText(o.appointBefore)):
			return OutcomeNotEffective, "预约还在（" + it.AppointOnlineTime + "）", status, nil
		}
	}
	return OutcomeUnclear, "状态从「" + statusLabel(before) + "」变成了「" + statusLabel(status) + "」：看不出来", status, nil
}

// lifecycleUnverified 是这几种没有实证的写法。
func lifecycleUnverified(kind string) []Unverified {
	switch kind {
	case KindDelete:
		return []Unverified{{Key: "删除之后平台这边",
			How:   "网易接受后读一次完整的作品列表：它不在了才算 done；上架项照\"作品从列表里消失\"记 missing_since（流水、组件、提交都不删）",
			Basis: "删除本身 W1 真机核实过（DELETE items/categories/pe/{作品}，init 的测试作品删除成功、删完列表里没有它）；删完之后列表多久反映没量过",
			Check: "删完看作品列表里没有它、组件页这个平台标\"已从网易消失\""}}
	case KindOnline:
		return []Unverified{{Key: "online 的正文",
			How:   `PUT items/categories/pe/{作品}/online，正文 {"op_platform": "all"}`,
			Basis: "MCDevManager ResourceApi.kt L89-93、WorkReviewDTOs.kt L16-17（op_platform 默认 all，注释说依据开放平台文档第 6 节）；mcdev_income resource_commands.dart 发 {}（changeResourceStatus 的空 payload）；两份都只在 accept 时给上架；真机没发过",
			Check: "发完读列表：状态变成 online（或详情 item_real_status 变成 1）；被拒时看 errors；同步了电脑版的作品看电脑版那件跟着上没上"}}
	case KindAppointOnline:
		return []Unverified{{Key: "appoint_online 的正文与时刻",
			How:   `PUT items/categories/pe/{作品}/appoint_online，正文 {"appoint_online_time": "YYYY-MM-DD HH:MM:00"（北京时间）, "op_platform": "all"}；时刻至少 10 分钟之后、不超过 90 天`,
			Basis: "MCDevManager WorkManageUseCase.kt L72-84（格式 YYYY-MM-DD HH:mm:ss，带 op_platform all）；mcdev_income resource_commands.dart L142-155、resource_dialog.dart（本机时间 yyyy-MM-dd HH:mm:00，只要求在将来，不带 op_platform）；上限两份都没有，90 天是平台定的；真机没发过",
			Check: "发完读列表：appoint_online_time 是发出去的时刻（列表里的写法没见过；给了时刻就必须对上，对不上 appoint_time_mismatch）；状态变成 appoint_online 而列表没给时刻的也算生效（没核实）；到点之后看有没有自己上架"}}
	case KindChangePrice:
		return selfTestPriceUnverified(kind, false)
	case KindCancelAppoint:
		return []Unverified{{Key: "取消预约",
			How:   `PUT items/categories/pe/{作品}/appoint_online，正文 {"appoint_online_time": null, "op_platform": "all"}`,
			Basis: "两份参考实现都用 appoint_online_time: null 取消（mcdev_income 在状态 appoint_online 时给\"取消定时上架\"，resource_workflow.dart L409）；真机没发过",
			Check: "发完读列表：appoint_online_time 空了、状态回到 accept 才算生效；变成 online（网易可能已经按预约上架了）→ unexpected_online"}}
	}
	return []Unverified{}
}

// detachedCheck 是删除时平台挂过的副包（最近一次做成了的挂到主包，还没标已摘）的那一道（b107 D1）：这件的详情已经不是副包了
// （调用方判断过），再读那个主包——
//   - 读回来的就是那一件（详情里的 item_id 等于主包的编号，b115），名单里没有它：在网易的网页上摘掉了，放行（r.work.Detached 记下判断）；
//   - 主包读出来 404、不在本账号完整的作品列表 list 里、这件自己的 dlc_type 是 off：主包在网易上删了，同样放行（b115）；
//   - 主包读不到（不是 404，或者还在作品列表里）、读回来的不是那一件、形状认不出、名单里还有它：is_slave（说明里写清读到的是什么）。
//
// 这里只判断、不写库（b115：预览不能有写的副作用）：后台真发删除、确认能删时才标成已摘（markDetached）。平台没挂过：nil。
func (s *Store) detachedCheck(ctx context.Context, r *lifecycleRead, list *listRead, listingID, accountID int64, platform, itemID string) *Blocker {
	d, err := dlcState(ctx, s.DB, listingID)
	if err != nil {
		return &Blocker{Code: "is_slave", Detail: "查平台记的主包 / 副包出错（" + err.Error() + "）：确认不了，这一版不删"}
	}
	if d == nil {
		return nil
	}
	name := d.MasterName
	if name == "" {
		name = d.MasterItemID
	}
	r.reads = append(r.reads, "主包的详情")
	seen := &DetachSeen{OperationID: d.OperationID, MasterItemID: d.MasterItemID, MasterName: d.MasterName}
	raw, err := s.readDetail(ctx, accountID, platform, d.MasterItemID)
	if err != nil {
		_, inList := list.items[d.MasterItemID]
		if notFound(err) && !inList && list.complete && r.work.DLCType == "off" {
			seen.How = "master_gone"
			r.work.Detached = seen
			return nil
		}
		why := ""
		if notFound(err) && inList {
			why = "；主包还在本账号的作品列表里"
		}
		return &Blocker{Code: "is_slave", Detail: "平台挂过它到主包「" + name + "」下（作品操作 " + itoa(d.OperationID) + "），这件的详情里已经不是副包，" +
			"但读主包的详情失败（" + err.Error() + why + "）：确认不了主包名单里已经没有它，这一版不删"}
	}
	m, ok := jsonObject(raw)
	if got := refID(m["item_id"]); ok && got != d.MasterItemID {
		return &Blocker{Code: "is_slave", Detail: "平台挂过它到主包「" + name + "」下，读回来的主包详情不是那一件（item_id 是 " + shortJSON(m["item_id"]) +
			"）：按读不到处理，确认不了主包名单里已经没有它，这一版不删"}
	}
	dlc, dlcOK := jsonObject(m["dlc_info"])
	if !ok || !dlcOK {
		return &Blocker{Code: "is_slave", Detail: "平台挂过它到主包「" + name + "」下，主包详情里的 dlc_info 认不出（" + shortJSON(m["dlc_info"]) + "）：确认不了，这一版不删"}
	}
	var refs []SlaveRef
	if !emptyJSON(dlc["slave_list"]) {
		if _, refs, ok = slaveList(dlc["slave_list"]); !ok {
			return &Blocker{Code: "is_slave", Detail: "平台挂过它到主包「" + name + "」下，主包的名单认不出（" + shortJSON(dlc["slave_list"]) + "）：确认不了，这一版不删"}
		}
	}
	for _, ref := range refs {
		if ref.ItemID == itemID {
			return &Blocker{Code: "is_slave", Detail: "这件的详情里已经不是副包，但主包「" + name + "」的名单里还有它（" + itoa(int64(len(refs))) +
				" 项）：删掉会在主包的名单里留下残留，先在网易的网页上从主包摘掉"}
		}
	}
	// 摘掉了：记下判断（真发删除时才标成已摘）。
	seen.How, seen.slaves = "not_in_list", len(refs)
	r.work.Detached = seen
	return nil
}

// markDetached 把平台那次挂到主包标成已摘（作品的 dlc 不再显示主包已挂、already_attached 不再挡，审计 works.operation_detached）：
// 后台真发删除 o、确认能删的时候，在落 writing 的同一个事务里（b115）。已经标过的不再标。
func (s *Store) markDetached(ctx context.Context, tx *sql.Tx, seen *DetachSeen, o *opRow) error {
	res, err := tx.ExecContext(ctx, `UPDATE work_operations SET detached_at = ? WHERE id = ? AND detached_at IS NULL`, s.now(), seen.OperationID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return nil
	}
	detail := map[string]any{"listing_id": o.listingID, "item_id": o.itemID, "master_item_id": seen.MasterItemID, "how": seen.How,
		"seen_by": "delete", "delete_operation": o.id}
	if seen.How == "not_in_list" {
		detail["master_slaves"] = seen.slaves
	}
	return s.audit(ctx, tx, ActionDetached, seen.OperationID, detail)
}

// deletedOp 是这件作品在网易上被平台删掉的那次操作（done 的删除）；没有时 0。
func deletedOp(ctx context.Context, q db.Querier, listingID int64) (int64, error) {
	var id int64
	err := q.QueryRowContext(ctx, `SELECT id FROM work_operations WHERE listing_id = ? AND kind = 'delete' AND state = 'done' ORDER BY id DESC LIMIT 1`,
		listingID).Scan(&id)
	if err == sql.ErrNoRows {
		return 0, nil
	}
	return id, err
}

// previewLifecycle 补上删除、上架、预约、取消预约的预览：读作品列表、这件作品的详情（读不下去的后面不读），给出读到的这件作品、
// 要发的正文（删除不带：body 为 null）、挡住的原因。预约带了 appoint_time 时给出发给网易的写法（不对时 400）。
func (s *Store) previewLifecycle(ctx context.Context, p *Preview, l *listingRow, in StartInput) error {
	var want *PriceSet
	if in.Kind == KindChangePrice {
		w, ranks, blocked, err := s.priceWanted(ctx, l.accountID, in.PriceRank, in.ConfirmPrice, false)
		if err != nil {
			return err
		}
		want, p.PriceRanks, p.PriceNew = w, ranks, w
		if blocked != nil && !slices.ContainsFunc(p.Blockers, func(b Blocker) bool { return b.Code == blocked.Code }) {
			p.Blockers = append(p.Blockers, *blocked)
		}
		// 改价的规矩和这件作品平台记得的改价（r19 M1）；冷却、次数的 blocker 已经在 blockers 里了。
		if p.PriceRules, _, err = priceRules(ctx, s.DB, l.id, 0, s.now()); err != nil {
			return err
		}
		// 网易写给作者看的快速改价规矩（b114）：表单配置里的 adjust_price_tip，去掉 HTML、截到 200 字。
		if o, err := s.forms().FormOptions(ctx, l.accountID); err == nil && o.PriceAdjustTip != "" {
			p.PriceRules.AdjustTip = reviews.PlainText(o.PriceAdjustTip, 200)
		}
	}
	appoint := ""
	if in.Kind == KindAppointOnline && in.AppointTime != "" {
		var err error
		if appoint, err = ParseAppointTime(in.AppointTime, s.now()); err != nil {
			return err
		}
		p.AppointTime = appoint
	}
	p.Body = json.RawMessage("null")
	if b := lifecycleBody(in.Kind, appoint); b != nil {
		p.Body = b
	}
	if want != nil {
		p.Body = want.body()
	}
	if s.Writer == nil {
		return nil
	}
	r := s.lifecycleCheck(ctx, l.id, l.accountID, l.platform, l.itemID, in.Kind, in.ConfirmName, want, p.PriceRanks)
	p.Reads, p.Work = r.reads, &r.work
	// 刚读到的和按平台记的判出同一个代号（比如免费作品的 price_type_fixed）：只留刚读到的那一条（b117）。
	p.Blockers = slices.DeleteFunc(p.Blockers, func(b Blocker) bool {
		return slices.ContainsFunc(r.blocked, func(x Blocker) bool { return x.Code == b.Code })
	})
	p.Blockers = append(p.Blockers, r.blocked...)
	// 改价：能选的档位是两种口径（下标、价格）都和现在相邻的（r19 H1）。
	if r.price != nil && r.price.PriceType == "diamond" {
		if p2, ok := rankPrice(p.PriceRanks, r.price.PriceRank); ok && p2 == r.price.Price {
			p.PriceChoices = priceChoices(p.PriceRanks, r.price.PriceRank)
		}
	}
	return nil
}

// 看不出来时的两种专门的代号（r15）：说明的开头标出是哪一种。
const (
	mismatchPrefix = "预约时刻对不上："
	onlinePrefix   = "取消预约之后上架了："
)

// lifecycleCode 是结果不明时的 error_code：预约时刻对不上 appoint_time_mismatch、取消预约之后上架了 unexpected_online、改价读到的
// 价格对不上 price_mismatch；别的空串（用 not_reflected）。
func lifecycleCode(kind, why string) string {
	switch {
	case kind == KindChangePrice && strings.HasPrefix(why, priceMismatchPrefix):
		return "price_mismatch"
	case kind == KindAppointOnline && strings.HasPrefix(why, mismatchPrefix):
		return "appoint_time_mismatch"
	case kind == KindCancelAppoint && strings.HasPrefix(why, onlinePrefix):
		return "unexpected_online"
	}
	return ""
}
