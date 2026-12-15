package pending

import (
	"context"
	"time"

	"arris/internal/db"
	"arris/internal/submissions"
	"arris/internal/works"
)

// 发往网易、作品操作里停下来等人的几类（b97）。总览的待处理事项（internal/api 的 GET /api/overview/todos）和通知
// （internal/notify：send_unknown、send_failed、send_commit_waiting、work_op_unknown、uncertain_create_open）用的是这同一份判断。
// 只读库，不读网易。都给有 works.operate 的人；已批准没发的另给提交人和审批人（总览按人挑）。
const (
	// KindSendApprovedIdle：提交已批准（approved），超过 ApprovedIdleAfter 没动，还没发往网易。
	KindSendApprovedIdle = "send_approved_idle"
	// KindSendAwaitingCommit：文件传完、停在待确认（sending / awaiting_commit）；离回执过期不到 CommitUrgentWithin 的要紧。
	KindSendAwaitingCommit = "send_awaiting_commit"
	// KindSendFailed：发送失败（failed）。
	KindSendFailed = "send_failed"
	// KindSendUnknown：发送结果不明（unknown），要紧。
	KindSendUnknown = "send_unknown"
	// KindSendConfirmQueue：等确认排队（confirm_queue）。
	KindSendConfirmQueue = "send_confirm_queue"
	// KindUncertainCreates：网易账号名下有没了结的新建（按账号），要紧：它挡着这个账号所有的新建。
	KindUncertainCreates = "uncertain_creates"
	// KindWorkOpUnknown：作品操作结果不明（unknown），要紧。
	KindWorkOpUnknown = "work_op_unknown"
	// KindWorkOpConfirmQueue：作品操作等确认排队（queue_confirm）。
	KindWorkOpConfirmQueue = "work_op_confirm_queue"
	// KindDLCMissing：主包已挂但有副包缺失（作品的 dlc.has_missing），要紧。
	KindDLCMissing = "dlc_missing"
	// KindSentNotApplied：传到网易超过 SentIdleAfter、作品还是待提交审核、没有提审。
	KindSentNotApplied = "sent_not_applied"
	// KindAcceptedNotOnline：审核通过超过 AcceptedIdleAfter、没上架也没预约上架。
	KindAcceptedNotOnline = "accepted_not_online"
	// KindReviewRejectedIdle：审核驳回（最近一轮驳回，r20 R3）超过 RejectedIdleAfter，没有新的提审、自测，也没有新的更新提交（b106）。给 works.operate 和打得开组件页（items.view，b117）的组件的
	// 负责人；不发通知（驳回本身已有通知）。
	KindReviewRejectedIdle = "review_rejected_idle"
)

const (
	ApprovedIdleAfter  = 24 * time.Hour
	CommitUrgentWithin = 30 * time.Minute
	SentIdleAfter      = 24 * time.Hour
	AcceptedIdleAfter  = 24 * time.Hour
	RejectedIdleAfter  = 24 * time.Hour
	// CommitWaitNotify：文件传完等确认超过这么久发一次通知（回执 2 小时过期）。
	CommitWaitNotify = time.Hour
)

// StopKinds 是这几类，按总览里的先后（要紧的在前）。
var StopKinds = []string{KindSendUnknown, KindUncertainCreates, KindWorkOpUnknown, KindDLCMissing, KindSendAwaitingCommit,
	KindSendFailed, KindSendConfirmQueue, KindWorkOpConfirmQueue, KindSendApprovedIdle, KindSentNotApplied, KindAcceptedNotOnline,
	KindReviewRejectedIdle}

// Entry 是其中一件。各类用到的字段不同，用不到的是零值：
//
//   - 发往网易的几类：SubmissionID、SubmissionKind、Title（作品名）、AccountID / AccountLabel、Platform、ListingID / ComponentID /
//     ComponentName（更新的、新建挂上了的）、At（进入这个状态的时刻）；失败、结果不明、等确认排队另有 Code（error_code）；网易明确
//     拒绝的另有 Fields（网易指出的字段名）；等确认另有 ReceiptsOldestAt、ValidUntil（回执有效时刻）；已批准没发另有 CreatedBy、
//     ReviewedBy（按人挑）；
//   - 未了结的新建：AccountID / AccountLabel、Count（几条）、At（最早那一条结果不明的时刻）、Title、SubmissionID（最早那一条的）；
//   - 作品操作的两类：OperationID、OpKind、Code、ListingID / ComponentID / ComponentName、AccountID / AccountLabel、Platform、At；
//   - 副包缺失：ListingID / ComponentID / ComponentName、AccountID / AccountLabel、Platform、OperationID（那次挂到主包）、MasterName、
//     Count（少了几件）、At（那次做成的时刻）；
//   - 传到网易还没提审：ListingID / ComponentID / ComponentName、AccountID / AccountLabel、Platform、SubmissionID、At（传到网易的
//     时刻）、MasterNotAttached；
//   - 审核通过还没上架：ListingID / ComponentID / ComponentName、AccountID / AccountLabel、Platform、At（看到审核通过的时刻）；
//   - 推广位的几类（promotions.go）：AccountID / AccountLabel、ComponentID / ComponentName（作品名）、ItemID、Platform、StartTime、
//     At、PromotionID（网易待更正没有）、ValidUntil（等待二次确认、二次确认已过期、可重试的未提交的截止）、ReleaseAt、
//     ApplicationID、Code（结果不明而回执和记录对不上时是 receipt_conflict）。
type Entry struct {
	SubmissionID      int64
	SubmissionKind    string
	OperationID       int64
	OpKind            string
	ListingID         int64
	ComponentID       int64
	ComponentName     string
	AccountID         int64
	AccountLabel      string
	Title             string
	Platform          string
	At                int64
	Urgent            bool
	Code              string
	Fields            []string
	ReceiptsOldestAt  int64
	ValidUntil        int64
	Count             int
	MasterName        string
	MasterNotAttached bool
	CreatedBy         int64
	ReviewedBy        int64
	// b110：未了结的新建那几条的编号（最多 20 个）；作品操作结果不明时 related_changed 里只有主包版本号变了。
	UncertainCreateIDs        []int64
	RelatedChangedVersionOnly bool
	// OwnerMemberID：组件的负责人（审核驳回未处理按它给负责人看，b106）；没有时 0。
	OwnerMemberID int64
	// 推广位的几类（promotions.go）：本地申请操作的编号（网易待更正没有）、作品 ID、展示周（北京周一零时的 Unix 秒）、
	// 可以核实未受理的时刻（结果不明才有）、网易的申请编号（网易待更正，或结果不明时回执里的）。截止写在 ValidUntil。
	PromotionID   string
	ItemID        string
	StartTime     int64
	ReleaseAt     int64
	ApplicationID string
}

// Group 是一类：有的才给。
type Group struct {
	Kind    string
	Entries []Entry
}

// Since 是这一类最早的那一件的时刻。
func (g Group) Since() int64 {
	var out int64
	for _, e := range g.Entries {
		if out == 0 || e.At > 0 && e.At < out {
			out = e.At
		}
	}
	return out
}

// Urgent：这一类里有要紧的。
func (g Group) Urgent() bool {
	for _, e := range g.Entries {
		if e.Urgent {
			return true
		}
	}
	return false
}

// Stops 返回这几类（有的才给），按 StopKinds 的先后；每类里按时刻（同 SQL 给的先后）。now 是此刻。
func Stops(ctx context.Context, q db.Querier, now time.Time) ([]Group, error) {
	byKind := map[string][]Entry{}
	sends, err := submissions.Stops(ctx, q)
	if err != nil {
		return nil, err
	}
	idleBefore := now.Add(-ApprovedIdleAfter).Unix()
	for _, s := range sends {
		e := Entry{SubmissionID: s.ID, SubmissionKind: s.Kind, ListingID: s.ListingID, ComponentID: s.ComponentID, ComponentName: s.ComponentName,
			AccountID: s.AccountID, AccountLabel: s.AccountLabel, Title: s.Title, Platform: s.Platform, At: s.At, Code: s.ErrorCode,
			CreatedBy: s.CreatedBy, ReviewedBy: s.ReviewedBy}
		var kind string
		switch {
		case s.State == submissions.StateApproved:
			if s.At > idleBefore {
				continue
			}
			kind, e.Code = KindSendApprovedIdle, ""
		case s.AwaitingCommit():
			kind, e.Code = KindSendAwaitingCommit, ""
			e.ReceiptsOldestAt, e.ValidUntil = s.ReceiptsOldestAt, s.ReceiptsValidUntil
			e.Urgent = s.ReceiptsValidUntil > 0 && now.Unix() >= s.ReceiptsValidUntil-int64(CommitUrgentWithin/time.Second)
		case s.State == submissions.StateFailed:
			kind, e.Fields = KindSendFailed, s.Fields
		case s.State == submissions.StateUnknown:
			kind, e.Urgent = KindSendUnknown, true
		case s.State == submissions.StateConfirmQueue:
			kind = KindSendConfirmQueue
		default:
			continue
		}
		byKind[kind] = append(byKind[kind], e)
	}
	creates, err := submissions.OpenCreates(ctx, q)
	if err != nil {
		return nil, err
	}
	for _, c := range creates {
		byKind[KindUncertainCreates] = append(byKind[KindUncertainCreates], Entry{AccountID: c.AccountID, AccountLabel: c.AccountLabel,
			Count: c.Count, At: c.Since, Title: c.Title, SubmissionID: c.SubmissionID, Urgent: true, UncertainCreateIDs: c.IDs})
	}
	ops, err := works.OpStops(ctx, q)
	if err != nil {
		return nil, err
	}
	for _, o := range ops {
		e := Entry{OperationID: o.ID, OpKind: o.Kind, ListingID: o.ListingID, ComponentID: o.ComponentID, ComponentName: o.ComponentName,
			AccountID: o.AccountID, AccountLabel: o.AccountLabel, Platform: o.Platform, At: o.At, Code: o.ErrorCode,
			RelatedChangedVersionOnly: o.RelatedChangedVersionOnly}
		kind := KindWorkOpConfirmQueue
		if o.State == works.StateUnknown {
			kind, e.Urgent = KindWorkOpUnknown, true
		}
		byKind[kind] = append(byKind[kind], e)
	}
	stalled := func(kind string, list []works.Stalled, urgent bool) {
		for _, s := range list {
			byKind[kind] = append(byKind[kind], Entry{ListingID: s.ListingID, ComponentID: s.ComponentID, ComponentName: s.ComponentName,
				AccountID: s.AccountID, AccountLabel: s.AccountLabel, Platform: s.Platform, At: s.At, OperationID: s.OperationID,
				MasterName: s.MasterName, Count: s.Missing, SubmissionID: s.SubmissionID, MasterNotAttached: s.MasterNotAttached, Urgent: urgent,
				OwnerMemberID: s.OwnerMemberID})
		}
	}
	missing, err := works.DLCMissing(ctx, q)
	if err != nil {
		return nil, err
	}
	stalled(KindDLCMissing, missing, true)
	notApplied, err := works.SentNotApplied(ctx, q, now, SentIdleAfter)
	if err != nil {
		return nil, err
	}
	stalled(KindSentNotApplied, notApplied, false)
	accepted, err := works.AcceptedNotOnline(ctx, q, now, AcceptedIdleAfter)
	if err != nil {
		return nil, err
	}
	stalled(KindAcceptedNotOnline, accepted, false)
	rejected, err := works.ReviewRejectedIdle(ctx, q, now, RejectedIdleAfter)
	if err != nil {
		return nil, err
	}
	stalled(KindReviewRejectedIdle, rejected, false)
	var out []Group
	for _, k := range StopKinds {
		if list := byKind[k]; len(list) > 0 {
			out = append(out, Group{Kind: k, Entries: list})
		}
	}
	return out, nil
}
