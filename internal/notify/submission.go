package notify

import (
	"context"

	"arris/internal/db"
	"arris/internal/submissions"
)

// SubmissionEvent 交给提交单（submissions.Store.Notify）：在它改状态的同一个事务 q 里记下一件"上传审批"的事
// （notify_conditions 里的单次的事，同一份提交还没发出去的换成这一件），之后由每一轮对照按合并和间隔的规则发出去
// （同"发现新作品"：等 Gather、两条之间隔 Cooldown）。和提交单的修改一起提交、一起回滚。
//
//   - 提交审批 → submission_pending（新的待审批提交）；
//   - 批准 → submission_approved；退回 → submission_returned（带审批意见）；发往网易成功 → submission_sent；
//   - 一份提交离开了待审批（撤回、撤销、批准、退回），它还没发出去的 submission_pending 不再发；
//   - 一份提交被永久删除了，关于它的、还没发出去的三种都不再发（通知里链到它的地址已经打不开）；已经发出去的不管。
func (s *Service) SubmissionEvent(ctx context.Context, q db.Querier, e submissions.Event) error {
	if e.Kind == submissions.EventDeleted {
		_, err := q.ExecContext(ctx, `DELETE FROM notify_conditions WHERE key IN (?, ?, ?, ?) AND notified_at IS NULL`,
			condKey(KindSubmissionPending, e.SubmissionID), condKey(KindSubmissionApproved, e.SubmissionID),
			condKey(KindSubmissionReturned, e.SubmissionID), condKey(KindSubmissionSent, e.SubmissionID))
		return err
	}
	if e.Kind != submissions.EventSubmitted {
		if _, err := q.ExecContext(ctx, `DELETE FROM notify_conditions WHERE key = ? AND notified_at IS NULL`,
			condKey(KindSubmissionPending, e.SubmissionID)); err != nil {
			return err
		}
	}
	var kind string
	switch e.Kind {
	case submissions.EventSubmitted:
		kind = KindSubmissionPending
	case submissions.EventApproved:
		kind = KindSubmissionApproved
	case submissions.EventReturned:
		kind = KindSubmissionReturned
	case submissions.EventSent:
		kind = KindSubmissionSent
	default:
		return nil
	}
	it := Item{SubmissionID: e.SubmissionID, SubmissionKind: e.SubmissionKind, Title: e.Title, ComponentName: e.ComponentName,
		AccountID: e.AccountID, AccountLabel: e.AccountLabel, Platform: e.Platform, Submitter: e.Submitter}
	if kind == KindSubmissionReturned {
		it.Note = e.Note
	}
	return putOccurrence(ctx, q, kind, e.SubmissionID, it, s.now().Unix())
}
