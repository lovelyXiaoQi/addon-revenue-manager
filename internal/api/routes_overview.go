package api

import (
	"context"
	"net/http"
	"slices"

	"github.com/danielgtaylor/huma/v2"

	"arris/internal/catalog"
	"arris/internal/notify"
	"arris/internal/pending"
)

// 接口组「总览」：待处理事项（总览的「待处理」面板和顶栏的通知都用它，web/src/types/overview.ts 的 Todo）。
// 任何完整会话都能调用，每一类只给有权处理它的人，一个权限都没有的人得到空列表：
//
//   - account_expired、account_error（settings.netease）：启用中的网易账号登录已失效、最近一次检查出错；
//   - bank_missing（income.manage）：已经结束的结算期里，有流水却还没录入到账的"账号 × 平台"（读成功过结算单、网易还没出这个月
//     的不催：出了会自动填）；
//   - period_uncalculated、bank_mismatch、deductions_changed、shares_changed（income.manage）：到账已填还没算分成的期（结束了的）、
//     到账和网易结算单不一致的（含按结算单填的、还没算、那张结算单后来用不了 / 同月不止一张 / 不再列出的）、扣除项在计算之后
//     改过的、分成设置在计算之后变了的（每一期一条）；
//   - sync_failed（sync.manage）：还在定时拉取的"组件 × 平台"连续失败了 2 次以上；
//   - payout_due（payments.manage）：到了打款周期的成员；
//   - shares_missing（items.manage）：有过流水、今天却没有生效的分成比例的组件；
//   - program_fault（settings.notify）：通知的某一处后台处理连续出了程序错误（notify.Service.Faults，只在内存里，重启从零
//     数起）。它属于通知的"系统问题"一类，平台里能看到这一类的只有通知设置页（settings.notify），所以同样给 settings.notify；
//   - qq_problem（settings.notify）：QQ 机器人现在的问题（qqchan.Runtime.Problems）：长连接终态、目标群不可用或被移出、
//     长连接断开超过 2 分钟、主动发送开着而目标群未授权机器人主动发言、主动发送因为不认识的错误码暂停，每类一条。负责人不用飞书，QQ 是唯一的通知渠道，机器人自己出了问题时只能在这里看到；
//   - notify_no_channel（settings.notify）：一个启用的通知渠道都没有、最近 24 小时里却产生过通知（通知哪儿都发不出去）；QQ 已经
//     报了没有 QQ 渠道、QQ 渠道停用时不重复列；
//   - qq_review（settings.notify）：QQ 渠道上结果待核的送达记录有几条（合成一条）；
//   - submissions_pending（uploads.review）：待审批的提交有几份（合成一条；前端链到 /uploads）；
//   - submissions_returned（uploads.submit）：自己建的提交被退回了几份（合成一条；前端链到 /uploads）；
//   - 发往网易、作品操作里停下来等人的几类（works.operate；b97，判断在 internal/pending 的 Stops，通知用的是同一份）：
//     send_unknown、uncertain_creates、work_op_unknown、dlc_missing、send_awaiting_commit、send_failed、send_confirm_queue、
//     work_op_confirm_queue、send_approved_idle、sent_not_applied、accepted_not_online，每类一条，entries 是其中的每一件。
//     send_approved_idle 另给没有 works.operate 的提交人、审批人（只列自己提交的、自己批准的）；
//   - 推广位里停下来等人的几类（b175；要 promotions.view，网易待更正之外的四类——等待二次确认、确认已过期、结果不明、
//     可重试——另要 promotions.apply，能确认、回查、重试的人；判断在 internal/promotions 的 PendingAttention，和推广位页面
//     同一套，internal/pending 的 Promotions 转成这里的样子）：
//     promotion_confirm、promotion_confirm_expired、promotion_unknown、promotion_retry、promotion_to_modify，每类一条，entries 是
//     其中的每一件。侧栏「推广位」的角标是这几类的 count 之和（和「上传」的角标一样从这里取数）。
//
// 前五类和最后两类的判断写在 internal/pending（前五类通知用的是同一套），这里只按权限挑、转成响应。
// 文字由前端按 kind 组织，这里只给数字和名字。
const groupOverview = "总览"

func (s *Server) routesOverview(api huma.API) {
	huma.Register(api, s.op(huma.Operation{
		Method: http.MethodGet, Path: "/api/overview/todos", Summary: "待处理事项", Tags: []string{groupOverview},
		Description: "按 account_expired / account_error（要 settings.netease）、bank_missing、period_uncalculated、bank_mismatch、" +
			"deductions_changed、shares_changed（income.manage）、" +
			"sync_failed（sync.manage）、payout_due（payments.manage）、shares_missing（items.manage）、" +
			"program_fault、notify_no_channel、qq_problem、qq_review（settings.notify）的顺序，每一类只在当前账号有对应权限时出现。" +
			"notify_no_channel：一个启用的通知渠道都没有、最近 24 小时里却产生过通知（count 是条数）；同时有 QQ 的 channel_missing、" +
			"channel_disabled 问题时只列那一条更具体的。最后是 submissions_pending（uploads.review：待审批的提交，count 份）、" +
			"submissions_returned（uploads.submit：自己建的被退回的提交，count 份），没有时不列。" +
			"之后是发往网易、作品操作里停下来等人的几类（works.operate；有的才列，每类一条，count 件、since 最早的那件的时刻、urgent 有要紧的、" +
			"entries 每一件）：send_unknown 发送结果不明（要紧）、uncertain_creates 网易账号名下未了结的新建（按账号，count 是条数之和，要紧）、" +
			"work_op_unknown 作品操作结果不明（要紧；code 是 slaves_missing、related_changed、unexpected_online 等）、dlc_missing 主包已挂但有" +
			"副包缺失（要紧）、send_awaiting_commit 文件传完等确认（valid_until 是回执有效时刻，离过期不到 30 分钟的要紧）、send_failed 发送" +
			"失败（code；网易明确拒绝的 fields 是网易指出的字段名）、send_confirm_queue 等确认排队、work_op_confirm_queue 作品操作等确认排队、" +
			"send_approved_idle 已批准超过 24 小时没动（没有 works.operate 的提交人、审批人只看到自己提交的、自己批准的）、sent_not_applied" +
			" 传到网易超过 24 小时、作品还是待提交审核、没有提审（master_not_attached：资料要求挂到主包而平台还没挂）、accepted_not_online 审核" +
			"通过超过 24 小时、没上架也没有平台做的预约上架（网易上记着预约时刻的也不算）、review_rejected_idle 审核驳回超过 24 小时（从最近一轮驳回算），没有新的提审 / 自测、" +
			"也没有新的更新提交（at 是看到驳回的时刻；没有 works.operate 的组件负责人只看到自己负责的，并且要有 items.view——打得开组件页；没有的不给这一类，驳回的通知照旧）。" +
			"最后是推广位里停下来等人的几类（promotions.view；网易待更正之外的四类另要 promotions.apply；只算启用中的网易账号；有的才列，每类一条，形状同上）：" +
			"promotion_confirm 等待二次确认（要紧；valid_until 是确认截止）、promotion_confirm_expired 二次确认已过期（要紧；valid_until 是" +
			"过了的那个截止；确认不了了，这一笔还占着这个开发者，要取消后才能继续申请）、promotion_unknown 结果不明（要紧；release_at 是" +
			"可以核实未受理的时刻；code 为 receipt_conflict 时回执和网易记录对不上）、promotion_retry 排期时段的申请确定没发出过、时段结束" +
			"（valid_until）前还能重试、promotion_to_modify 网易的申请记录要求更正（推广位页面完整读到网易的申请记录时记进库，再读时整批替换）。" +
			"侧栏「推广位」的角标是这五类的 count 之和。只读库，不读网易。",
	}, fullSession()), s.listTodos)
}

// todoView 是一条待处理事项：按 kind 带不同的字段，JSON 里只出现这一种 kind 的字段（见 MarshalJSON；
// 结构上的 omitempty 只是让接口文档把它们标成可选）。
type todoView struct {
	Kind string `json:"kind" enum:"account_expired,account_error,bank_missing,period_uncalculated,bank_mismatch,deductions_changed,shares_changed,sync_failed,payout_due,shares_missing,program_fault,notify_no_channel,qq_problem,qq_review,submissions_pending,submissions_returned,send_unknown,uncertain_creates,work_op_unknown,dlc_missing,send_awaiting_commit,send_failed,send_confirm_queue,work_op_confirm_queue,send_approved_idle,sent_not_applied,accepted_not_online,review_rejected_idle,promotion_confirm,promotion_confirm_expired,promotion_unknown,promotion_retry,promotion_to_modify"`
	// account_expired、account_error（还有 last_error，与 sync_failed 共用）
	AccountID    int64  `json:"account_id,omitempty"`
	AccountLabel string `json:"account_label,omitempty"`
	LastErrorAt  *int64 `json:"last_error_at,omitempty" doc:"account_*：出错的时间；没记时间时为 null"`
	// bank_missing
	PeriodID      int64    `json:"period_id,omitempty"`
	PeriodLabel   string   `json:"period_label,omitempty" doc:"如 2026-11"`
	AccountLabels []string `json:"account_labels,omitempty" doc:"bank_missing：还没录入到账的「账号 × 平台」；period_uncalculated：录了到账还没算的；bank_mismatch：到账和结算单不一致的（含按结算单填的、还没算、结算单后来用不了或有歧义或不再列出的，看详情里的 statement_check.state）；shares_changed：分成设置变了的。账号在这一期有两个平台时带上 PE / PC"`
	// sync_failed
	ComponentID   int64  `json:"component_id,omitempty"`
	ComponentName string `json:"component_name,omitempty"`
	ItemID        string `json:"item_id,omitempty" doc:"这个平台上的作品自己的 ID（电脑版的和手机版的不同）；作品名为空时界面退回显示它"`
	Platform      string `json:"platform,omitempty" enum:"pe,pc"`
	Failures      int    `json:"failures,omitempty" doc:"sync_failed：连续失败次数；program_fault：连续出错次数"`
	LastError     string `json:"last_error,omitempty" doc:"sync_failed：最近一次拉取失败的原因；account_*：账号最近一次失败的原因"`
	LastAttemptAt int64  `json:"last_attempt_at,omitempty"`
	// payout_due
	MemberID     int64  `json:"member_id,omitempty"`
	MemberName   string `json:"member_name,omitempty"`
	NextDeadline string `json:"next_deadline,omitempty" doc:"上次打款日 + 周期；从未打款时为空字符串"`
	DaysLeft     int    `json:"days_left,omitempty" doc:"离截止还有几天，已经超过时为负；从未打款时为 0"`
	// shares_missing
	ComponentIDs []int64 `json:"component_ids,omitempty"`
	// program_fault（还有 failures）
	Where string `json:"where,omitempty" doc:"program_fault：哪一处后台处理（如\"读网易：看站内消息\"）"`
	Since int64  `json:"since,omitempty" doc:"program_fault：这一串的第一次（Unix 秒）；qq_problem：问题从什么时候开始；发往网易、作品操作、推广位的几类：最早的那一件的时刻"`
	// qq_problem（还有 since）
	Problem string `json:"problem,omitempty" enum:"terminal,target,offline,proactive_denied,active_stopped,channel_missing,channel_disabled" doc:"qq_problem：channel_missing 目标群已确认却没有 QQ 通知渠道、channel_disabled QQ 通知渠道停用了（通知不会发到群里）；terminal 长连接终态（凭据不对、封禁、下线……）；target 目标群不可用或机器人被移出；offline 长连接断开超过 2 分钟；proactive_denied 主动发送开着、目标群未授权机器人主动发言；active_stopped 主动发送暂停了、而不是因为目标群未授权（不认识的错误码，或者已授权仍被拒发）"`
	Reason  string `json:"reason,omitempty" doc:"qq_problem：原因（固定的说法、错误码）；qq_problem 时总是出现，没有时为空字符串"`
	// qq_review、notify_no_channel、submissions_pending、submissions_returned
	Count     int   `json:"count,omitempty" doc:"qq_review：结果待核的条数；notify_no_channel：最近 24 小时里产生、没有地方发的通知条数；submissions_pending、submissions_returned：提交的份数；shares_changed：分成设置变了的组件个数（各「账号 × 平台」相加）；发往网易、作品操作、推广位的几类：entries 的件数（uncertain_creates 是各账号条数之和）"`
	ChannelID int64 `json:"channel_id,omitempty" doc:"qq_review：QQ 渠道的编号"`
	// 发往网易、作品操作、推广位的几类（b97、b175；还有 count、since）
	Urgent  bool            `json:"urgent,omitempty" doc:"发往网易、作品操作、推广位的几类：这一类里有要紧的（entries 里 urgent 为真的）"`
	Entries []todoEntryView `json:"entries,omitempty" doc:"发往网易、作品操作、推广位的几类：其中的每一件；推广位的几类里有截止的按截止、早的在前，别的先后同 since"`
}

// todoEntryView 是发往网易、作品操作、推广位那几类待处理里的一件（pending.Entry）。各类用到的字段不同，用不到的是 null、空串、0、
// false、空数组。链接：有 submission_id 的链到提交（/uploads/{submission_id}）；作品操作、副包缺失、传到网易还没提审、审核通过还没
// 上架链到组件（/components/{component_id}，作品操作在那里）；uncertain_creates 链到网易账号页；推广位的几类链到推广位页面的那个
// 账号（account_id；promotion_id 是那一笔申请）。
type todoEntryView struct {
	SubmissionID      *int64   `json:"submission_id" doc:"提交编号：发往网易的几类；传到网易还没提审时是最近一次传到网易的那份；uncertain_creates 是最早那一条的（没有时 null）"`
	SubmissionKind    string   `json:"submission_kind" enum:"new,update," doc:"发往网易的几类：new 新建、update 更新；别的为空串"`
	OperationID       *int64   `json:"operation_id" doc:"作品操作编号：作品操作的两类；dlc_missing 是那次挂到主包；别的为 null"`
	OpKind            string   `json:"op_kind" doc:"作品操作的种类（apply_review、cancel_review、attach_master、delete、online、appoint_online、cancel_appoint）；别的为空串"`
	ListingID         *int64   `json:"listing_id" doc:"上架项编号；没有时 null（新建还没传到网易的、uncertain_creates）"`
	ComponentID       *int64   `json:"component_id" doc:"组件编号；没有时 null"`
	ComponentName     string   `json:"component_name" doc:"组件名（网易侧的作品名原文）；没有时空串"`
	AccountID         int64    `json:"account_id"`
	AccountLabel      string   `json:"account_label"`
	Title             string   `json:"title" doc:"发往网易的几类：提交里的作品名；uncertain_creates：最早那一条的作品名；别的为空串（看 component_name）"`
	Platform          string   `json:"platform" enum:"pe,pc,"`
	At                int64    `json:"at" doc:"从什么时候起（Unix 秒）：发往网易的几类是进入这个状态的时刻；uncertain_creates 是最早那一条结果不明的时刻；作品操作是最近一次变动；dlc_missing 是那次挂到主包做成的时刻；sent_not_applied 是传到网易的时刻；accepted_not_online 是看到审核通过的时刻；promotion_confirm、promotion_confirm_expired、promotion_unknown、promotion_retry 是那笔申请最近一次变动（进入这个状态）的时刻；promotion_to_modify 是在网易申请的时刻"`
	Urgent            bool     `json:"urgent" doc:"要紧：send_unknown、uncertain_creates、work_op_unknown、dlc_missing、promotion_confirm、promotion_confirm_expired、promotion_unknown 都是；send_awaiting_commit 离回执过期不到 30 分钟（含已过期）的是"`
	Code              string   `json:"code" doc:"send_failed、send_unknown、send_confirm_queue、work_op_unknown、work_op_confirm_queue：error_code（work_op_unknown 里 slaves_missing、related_changed、unexpected_online 要单独标出）；promotion_unknown：回执和网易记录对不上时是 receipt_conflict；没有时空串"`
	Fields            []string `json:"fields" doc:"send_failed、网易明确拒绝时：网易指出的字段名（不带网易的文案）；别的为空数组"`
	ValidUntil        *int64   `json:"valid_until" doc:"send_awaiting_commit：回执在这之前确认有效（同 send.receipts_valid_until）；promotion_confirm：确认截止；promotion_confirm_expired：已经过了的确认截止；promotion_retry：时段结束，之后不能重试；没有回执、别的为 null"`
	Count             int      `json:"count" doc:"uncertain_creates：这个账号名下几条；dlc_missing：少了几件副包；别的为 0"`
	MasterName        string   `json:"master_name" doc:"dlc_missing：主包名；别的为空串"`
	MasterNotAttached bool     `json:"master_not_attached" doc:"sent_not_applied：资料要求挂到主包（send.dlc_not_sent）而平台还没挂过"`
	// b110。
	UncertainCreateIDs        []int64 `json:"uncertain_create_ids" doc:"uncertain_creates：这个账号名下没了结的那几条的编号（早的在前，最多 20 个；页面定位到具体那一条）；别的为空数组"`
	RelatedChangedVersionOnly bool    `json:"related_changed_version_only" doc:"work_op_unknown：related_changed 里只有主包的 item_version 变了（同作品操作的 related_changed_version_only，页面用平常的说法）；别的为 false"`
	// b175：推广位的几类。
	PromotionID   string `json:"promotion_id" doc:"推广位里除 promotion_to_modify 之外的几类：本地申请操作的编号（同 /api/promotions/{account_id}/applications 里的 id；promotion_retry 是没发出去的那一笔，promotion_confirm_expired 是要取消的那一笔）；别的为空串"`
	ItemID        string `json:"item_id" doc:"推广位的几类：作品 ID（promotion_to_modify 是网易记录里的，也可能是电脑版的）；别的为空串"`
	StartTime     *int64 `json:"start_time" doc:"推广位的几类：展示周（北京周一零时，Unix 秒）；别的为 null"`
	ReleaseAt     *int64 `json:"release_at" doc:"promotion_unknown：从这时起可以核实未受理（同申请的 release_at；回执冲突、有回执时为 null）；别的为 null"`
	ApplicationID string `json:"application_id" doc:"promotion_to_modify：网易的申请编号；promotion_unknown：回执里的编号（有时）；别的为空串"`
}

func entryView(e pending.Entry) todoEntryView {
	id := func(n int64) *int64 {
		if n == 0 {
			return nil
		}
		return &n
	}
	v := todoEntryView{SubmissionID: id(e.SubmissionID), SubmissionKind: e.SubmissionKind, OperationID: id(e.OperationID), OpKind: e.OpKind,
		ListingID: id(e.ListingID), ComponentID: id(e.ComponentID), ComponentName: e.ComponentName, AccountID: e.AccountID,
		AccountLabel: e.AccountLabel, Title: e.Title, Platform: e.Platform, At: e.At, Urgent: e.Urgent, Code: e.Code, Fields: e.Fields,
		ValidUntil: id(e.ValidUntil), Count: e.Count, MasterName: e.MasterName, MasterNotAttached: e.MasterNotAttached,
		UncertainCreateIDs: e.UncertainCreateIDs, RelatedChangedVersionOnly: e.RelatedChangedVersionOnly,
		PromotionID: e.PromotionID, ItemID: e.ItemID, StartTime: id(e.StartTime), ReleaseAt: id(e.ReleaseAt), ApplicationID: e.ApplicationID}
	if v.Fields == nil {
		v.Fields = []string{}
	}
	if v.UncertainCreateIDs == nil {
		v.UncertainCreateIDs = []int64{}
	}
	return v
}

// stopTodo 是一类发往网易、作品操作、推广位的待处理（entries 已按调用者挑过）。
func stopTodo(kind string, entries []pending.Entry) todoView {
	g := pending.Group{Kind: kind, Entries: entries}
	t := todoView{Kind: kind, Since: g.Since(), Urgent: g.Urgent(), Entries: make([]todoEntryView, 0, len(entries))}
	for _, e := range entries {
		t.Entries = append(t.Entries, entryView(e))
		if kind == pending.KindUncertainCreates {
			t.Count += e.Count
		} else {
			t.Count++
		}
	}
	return t
}

var stopKinds = func() map[string]bool {
	out := map[string]bool{}
	for _, k := range append(slices.Clone(pending.StopKinds), pending.PromotionKinds...) {
		out[k] = true
	}
	return out
}()

func (t todoView) MarshalJSON() ([]byte, error) {
	var v any = struct {
		Kind string `json:"kind"`
	}{t.Kind}
	switch t.Kind {
	case "account_expired", "account_error":
		v = struct {
			Kind         string `json:"kind"`
			AccountID    int64  `json:"account_id"`
			AccountLabel string `json:"account_label"`
			LastError    string `json:"last_error"`
			LastErrorAt  *int64 `json:"last_error_at"`
		}{t.Kind, t.AccountID, t.AccountLabel, t.LastError, t.LastErrorAt}
	case pending.KindDeductionsChanged:
		v = struct {
			Kind        string `json:"kind"`
			PeriodID    int64  `json:"period_id"`
			PeriodLabel string `json:"period_label"`
		}{t.Kind, t.PeriodID, t.PeriodLabel}
	case pending.KindSharesChanged:
		v = struct {
			Kind          string   `json:"kind"`
			PeriodID      int64    `json:"period_id"`
			PeriodLabel   string   `json:"period_label"`
			AccountLabels []string `json:"account_labels"`
			Count         int      `json:"count"`
		}{t.Kind, t.PeriodID, t.PeriodLabel, t.AccountLabels, t.Count}
	case "bank_missing", pending.KindPeriodUncalculated, pending.KindBankMismatch:
		v = struct {
			Kind          string   `json:"kind"`
			PeriodID      int64    `json:"period_id"`
			PeriodLabel   string   `json:"period_label"`
			AccountLabels []string `json:"account_labels"`
		}{t.Kind, t.PeriodID, t.PeriodLabel, t.AccountLabels}
	case "sync_failed":
		v = struct {
			Kind          string `json:"kind"`
			ComponentID   int64  `json:"component_id"`
			ComponentName string `json:"component_name"`
			ItemID        string `json:"item_id"`
			Platform      string `json:"platform"`
			Failures      int    `json:"failures"`
			LastError     string `json:"last_error"`
			LastAttemptAt int64  `json:"last_attempt_at"`
		}{t.Kind, t.ComponentID, t.ComponentName, t.ItemID, t.Platform, t.Failures, t.LastError, t.LastAttemptAt}
	case "payout_due":
		v = struct {
			Kind         string `json:"kind"`
			MemberID     int64  `json:"member_id"`
			MemberName   string `json:"member_name"`
			NextDeadline string `json:"next_deadline"`
			DaysLeft     int    `json:"days_left"`
		}{t.Kind, t.MemberID, t.MemberName, t.NextDeadline, t.DaysLeft}
	case "shares_missing":
		v = struct {
			Kind         string  `json:"kind"`
			ComponentIDs []int64 `json:"component_ids"`
		}{t.Kind, t.ComponentIDs}
	case notify.KindProgramFault:
		v = struct {
			Kind     string `json:"kind"`
			Where    string `json:"where"`
			Failures int    `json:"failures"`
			Since    int64  `json:"since"`
		}{t.Kind, t.Where, t.Failures, t.Since}
	case todoQQProblem:
		v = struct {
			Kind    string `json:"kind"`
			Problem string `json:"problem"`
			Reason  string `json:"reason"`
			Since   int64  `json:"since"`
		}{t.Kind, t.Problem, t.Reason, t.Since}
	case todoNoChannel, pending.KindSubmissionsPending, pending.KindSubmissionsReturned:
		v = struct {
			Kind  string `json:"kind"`
			Count int    `json:"count"`
		}{t.Kind, t.Count}
	case todoQQReview:
		v = struct {
			Kind      string `json:"kind"`
			Count     int    `json:"count"`
			ChannelID int64  `json:"channel_id"`
		}{t.Kind, t.Count, t.ChannelID}
	default:
		if stopKinds[t.Kind] {
			v = struct {
				Kind    string          `json:"kind"`
				Count   int             `json:"count"`
				Since   int64           `json:"since"`
				Urgent  bool            `json:"urgent"`
				Entries []todoEntryView `json:"entries"`
			}{t.Kind, t.Count, t.Since, t.Urgent, t.Entries}
		}
	}
	return marshalCompact(v)
}

// pendingFinder 是这一层的待处理事项判断（与通知共用的那一套），用这一层的依赖。
func (s *Server) pendingFinder() *pending.Finder {
	return &pending.Finder{Netease: s.deps.Accounts, Catalog: s.deps.Catalog, Flow: s.deps.Flow, Ledger: s.deps.Ledger}
}

// listTodos 按类别的顺序、只挑调用者有权处理的几类：网易账号（启用中的账号登录已失效、出错的各一条，按平台里的顺序）、
// 到账待录入（每个结算期一条，早的在前）、拉取失败（每个"组件 × 平台"一条，按组件、手机版在前）、该打款了（每位成员
// 一条，按成员 id）、没有分成比例（合成一条，按组件 id）。
func (s *Server) listTodos(ctx context.Context, _ *struct{}) (*body[[]todoView], error) {
	p := principalOf(ctx)
	today := s.today()
	find := s.pendingFinder()
	out := []todoView{}
	if p.Has("settings.netease") {
		list, err := find.Accounts(ctx)
		if err != nil {
			return nil, err
		}
		for _, a := range list {
			out = append(out, todoView{Kind: a.Kind, AccountID: a.ID, AccountLabel: a.Label, LastError: a.LastError, LastErrorAt: a.LastErrorAt})
		}
	}
	if p.Has("income.manage") {
		periods, err := find.BankMissing(ctx, today)
		if err != nil {
			return nil, err
		}
		for _, b := range periods {
			out = append(out, todoView{Kind: pending.KindBankMissing, PeriodID: b.Period.ID, PeriodLabel: b.Period.Label(),
				AccountLabels: b.Labels})
		}
		notes, err := find.PeriodNotes(ctx, today)
		if err != nil {
			return nil, err
		}
		for _, n := range notes {
			if len(n.Uncalculated) > 0 {
				out = append(out, todoView{Kind: pending.KindPeriodUncalculated, PeriodID: n.Period.ID, PeriodLabel: n.Period.Label(),
					AccountLabels: pending.RefLabels(n.Uncalculated)})
			}
		}
		for _, n := range notes {
			if len(n.Mismatch) > 0 {
				out = append(out, todoView{Kind: pending.KindBankMismatch, PeriodID: n.Period.ID, PeriodLabel: n.Period.Label(),
					AccountLabels: pending.RefLabels(n.Mismatch)})
			}
		}
		for _, n := range notes {
			if n.DeductionsChanged {
				out = append(out, todoView{Kind: pending.KindDeductionsChanged, PeriodID: n.Period.ID, PeriodLabel: n.Period.Label()})
			}
		}
		for _, n := range notes {
			if len(n.SharesChanged) > 0 {
				count := 0
				for _, r := range n.SharesChanged {
					count += r.Components
				}
				out = append(out, todoView{Kind: pending.KindSharesChanged, PeriodID: n.Period.ID, PeriodLabel: n.Period.Label(),
					AccountLabels: pending.RefLabels(n.SharesChanged), Count: count})
			}
		}
	}
	var components []catalog.Component
	if p.Has("sync.manage") || p.Has("items.manage") {
		var err error
		if components, err = s.deps.Catalog.ListComponents(ctx); err != nil {
			return nil, err
		}
	}
	if p.Has("sync.manage") {
		failures, err := find.SyncFailures(ctx, components)
		if err != nil {
			return nil, err
		}
		for _, f := range failures {
			out = append(out, todoView{Kind: pending.KindSyncFailed, ComponentID: f.ComponentID, ComponentName: f.ComponentName,
				ItemID: f.ItemID, Platform: f.Platform, Failures: f.Failures, LastError: f.LastError, LastAttemptAt: f.LastAttemptAt})
		}
	}
	if p.Has("payments.manage") {
		due, err := find.PayoutsDue(ctx, today)
		if err != nil {
			return nil, err
		}
		for _, d := range due {
			out = append(out, todoView{Kind: pending.KindPayoutDue, MemberID: d.MemberID, MemberName: d.MemberName,
				NextDeadline: string(d.NextDeadline), DaysLeft: d.DaysLeft})
		}
	}
	if p.Has("items.manage") {
		ids, err := find.SharesMissing(ctx, components, today)
		if err != nil {
			return nil, err
		}
		if len(ids) > 0 {
			out = append(out, todoView{Kind: pending.KindSharesMissing, ComponentIDs: ids})
		}
	}
	if p.Has("settings.notify") {
		for _, f := range s.deps.Notify.Faults() {
			out = append(out, todoView{Kind: notify.KindProgramFault, Where: f.Where, Failures: f.Count, Since: f.Since})
		}
		qq, err := s.qqTodos(ctx)
		if err != nil {
			return nil, err
		}
		// 一个启用的渠道都没有：QQ 那边已经说了"没有 QQ 渠道""QQ 渠道已停用"时只列那一条（同一件事不报两遍）。
		specific := slices.ContainsFunc(qq, func(t todoView) bool {
			return t.Kind == todoQQProblem && (t.Problem == "channel_missing" || t.Problem == "channel_disabled")
		})
		if !specific {
			n, err := notify.NoActiveChannel(ctx, s.deps.Catalog.DB, s.now())
			if err != nil {
				return nil, err
			}
			if n > 0 {
				out = append(out, todoView{Kind: todoNoChannel, Count: n})
			}
		}
		out = append(out, qq...)
	}
	if p.Has("uploads.review") {
		n, err := pending.SubmissionsPending(ctx, s.deps.Catalog.DB)
		if err != nil {
			return nil, err
		}
		if n > 0 {
			out = append(out, todoView{Kind: pending.KindSubmissionsPending, Count: n})
		}
	}
	if p.Has("uploads.submit") {
		n, err := pending.SubmissionsReturned(ctx, s.deps.Catalog.DB, p.UserID)
		if err != nil {
			return nil, err
		}
		if n > 0 {
			out = append(out, todoView{Kind: pending.KindSubmissionsReturned, Count: n})
		}
	}
	// 发往网易、作品操作里停下来等人的几类：给 works.operate；已批准没发的另给提交人、审批人（只列自己的），审核驳回未处理的另给
	// 打得开组件页（items.view）的组件负责人（只列自己负责的）。
	operate := p.Has("works.operate")
	if operate || p.Has("uploads.submit") || p.Has("uploads.review") || p.MemberID != nil {
		groups, err := pending.Stops(ctx, s.deps.Catalog.DB, s.now())
		if err != nil {
			return nil, err
		}
		for _, g := range groups {
			entries := g.Entries
			if !operate {
				entries = nil
				for _, e := range g.Entries {
					switch {
					case g.Kind == pending.KindSendApprovedIdle && (e.CreatedBy == p.UserID || e.ReviewedBy == p.UserID):
						entries = append(entries, e)
					case g.Kind == pending.KindReviewRejectedIdle && p.Has("items.view") && p.MemberID != nil && e.OwnerMemberID == *p.MemberID:
						// 只给打得开组件页（要 items.view）的负责人：它链去组件页（b117）。驳回本身的通知照旧。
						entries = append(entries, e)
					}
				}
			}
			if len(entries) > 0 {
				out = append(out, stopTodo(g.Kind, entries))
			}
		}
	}
	// 推广位里停下来等人的几类（b175）：要 promotions.view（推广位页面看全部账号）；网易待更正之外的几类另要 promotions.apply
	// （确认、取消、回查、重试都要它），网易待更正只要看得到记录。
	if p.Has("promotions.view") {
		groups, err := pending.Promotions(ctx, s.deps.Catalog.DB, s.now())
		if err != nil {
			return nil, err
		}
		apply := p.Has("promotions.apply")
		for _, g := range groups {
			if g.Kind != pending.KindPromotionToModify && !apply {
				continue
			}
			out = append(out, stopTodo(g.Kind, g.Entries))
		}
	}
	return respond(out), nil
}

// 通知渠道和 QQ 机器人的几类待处理事项。
const (
	todoNoChannel = "notify_no_channel" // 一个启用的通知渠道都没有，通知却在产生
	todoQQProblem = "qq_problem"
	todoQQReview  = "qq_review"
)

// qqTodos 是 QQ 机器人的问题（每类一条）和结果待核的条数（有才列）。
func (s *Server) qqTodos(ctx context.Context) ([]todoView, error) {
	var out []todoView
	for _, p := range qqProblemViews(s.deps.QQ.Problems()) {
		out = append(out, todoView{Kind: todoQQProblem, Problem: p.Problem, Reason: p.Reason, Since: p.Since})
	}
	id, _, ok, err := notify.QQChannel(ctx, s.deps.Catalog.DB)
	if err != nil || !ok {
		return out, err
	}
	st, err := s.deps.QQ.Status(ctx)
	if err != nil {
		return nil, err
	}
	if st.Review > 0 {
		out = append(out, todoView{Kind: todoQQReview, Count: st.Review, ChannelID: id})
	}
	return out, nil
}
