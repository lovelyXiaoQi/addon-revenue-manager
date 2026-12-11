package submissions

import (
	"context"
	"database/sql"
	"net/http"

	"arris/internal/apperr"
	"arris/internal/db"
)

// 永久删除与删账号时的收尾。
//
//   - 只有已撤销（cancelled）的提交能删：草稿、已退回的先撤销再删，已批准的永远不能删（它是往网易发的依据）。提交人删自己的
//     （要 uploads.submit），有 uploads.review 的人删任何人的；看不到的照旧 404；不要身份确认。
//   - 删的是提交这一行和挂在它上面的全部：文件记录（还在的文件提交之后从磁盘上删掉，删不掉的启动时当孤儿收拾）、进行中的
//     上传会话（临时文件同样提交之后删）、网易现状的快照、审批信息（在提交这一行上）。关于它的、还没发出去的通知不再发
//     （EventDeleted）；待处理事项按库里现有的提交数，跟着就没了。编号不复用（AUTOINCREMENT）。
//   - 审计 uploads.submission_deleted（对象是提交编号，详情是一份小摘要，见 deletedSummary），批量的
//     uploads.submissions_deleted（一条，详情 count、ids、all 和每一份的摘要）。审计日志本身不删。

// 审计动作。
const (
	ActionDeleted      = "uploads.submission_deleted"
	ActionBatchDeleted = "uploads.submissions_deleted"
)

// MaxBatchDelete 是批量删一次最多删几份（多的回答里 remaining 不为 0，再调一次）：一个事务里删太多行会久占写锁。
const MaxBatchDelete = 500

// mayDelete 判断 a 能不能永久删除 sub（a 已经看得到它）：没有删的权（不是自己的、又没有审批权）403 forbidden；不是已撤销的
// 409 not_cancelled（已批准的单说）。
func mayDelete(a Actor, sub *Submission) error {
	if !a.Review && !(a.Submit && owns(a, sub.CreatedBy)) {
		return apperr.Forbidden()
	}
	switch sub.State {
	case StateCancelled:
		return nil
	case StateApproved:
		return apperr.New(http.StatusConflict, "not_cancelled", "已批准的提交不能删除")
	}
	return apperr.New(http.StatusConflict, "not_cancelled", "只有已撤销的提交能删除，现在是「"+StateLabel(sub.State)+"」，先撤销")
}

// Delete 永久删除提交 id（规则见文件开头）。看不到的、不存在的 404；没有删的权 403；不是已撤销的 409 not_cancelled。
// 审计 uploads.submission_deleted。
func (s *Store) Delete(ctx context.Context, a Actor, id int64) error {
	var gone deleted
	err := db.Tx(ctx, s.DB, func(tx *sql.Tx) error {
		sub, err := load(ctx, tx, id)
		if err != nil {
			return err
		}
		if !a.sees(sub.CreatedBy) {
			return errNotFound()
		}
		if err := mayDelete(a, sub); err != nil {
			return err
		}
		if gone, err = s.deleteTx(ctx, tx, sub); err != nil {
			return err
		}
		return s.audit(ctx, tx, ActionDeleted, id, gone.summary)
	})
	if err != nil {
		return err
	}
	gone.cleanup(s)
	return nil
}

// BatchDeleted 是批量删除的结果。
type BatchDeleted struct {
	IDs       []int64 // 删掉的，按编号
	Remaining int     // 还剩几份能删的（一次最多删 MaxBatchDelete 份；不为 0 时再调一次）
}

// DeleteCancelled 一次删掉 a 有权删的已撤销提交：all 为假（默认）只删自己建的；为真时有审批权的人删全部人的（没有审批权的
// 照样只删自己的——那就是他有权删的全部）。一个都没有时什么都不写。审计一条 uploads.submissions_deleted（详情 count、ids、
// all，以及 submissions：每一份的摘要，同单个删除的 uploads.submission_deleted；一次最多 MaxBatchDelete 份，几十 KB）。
// 没有 uploads.submit 也没有 uploads.review 的 403。
func (s *Store) DeleteCancelled(ctx context.Context, a Actor, all bool) (*BatchDeleted, error) {
	if !a.Submit && !a.Review {
		return nil, apperr.Forbidden()
	}
	everyone := all && a.Review
	filter, args := ` WHERE state = 'cancelled'`, []any{}
	if !everyone {
		filter += ` AND created_by = ?`
		args = append(args, a.UserID)
	}
	out := &BatchDeleted{IDs: []int64{}}
	var gone []deleted
	err := db.Tx(ctx, s.DB, func(tx *sql.Tx) error {
		out.IDs, gone = []int64{}, nil
		ids, err := queryInts(ctx, tx, `SELECT id FROM submissions`+filter+` ORDER BY id LIMIT ?`, append(args, MaxBatchDelete)...)
		if err != nil {
			return err
		}
		for _, id := range ids {
			sub, err := load(ctx, tx, id)
			if err != nil {
				return err
			}
			if !a.sees(sub.CreatedBy) || mayDelete(a, sub) != nil {
				continue // 筛选条件已经保证了；兜一道
			}
			g, err := s.deleteTx(ctx, tx, sub)
			if err != nil {
				return err
			}
			gone = append(gone, g)
			out.IDs = append(out.IDs, id)
		}
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM submissions`+filter, args...).Scan(&out.Remaining); err != nil {
			return err
		}
		if len(out.IDs) == 0 || s.Audit == nil {
			return nil
		}
		summaries := make([]map[string]any, len(gone))
		for i, g := range gone {
			summaries[i] = g.summary
		}
		return s.Audit(ctx, tx, ActionBatchDeleted, "", map[string]any{"count": len(out.IDs), "ids": out.IDs, "all": everyone,
			"submissions": summaries})
	})
	if err != nil {
		return nil, err
	}
	for _, g := range gone {
		g.cleanup(s)
	}
	return out, nil
}

// deleted 是删掉的一份提交在提交事务之后要从磁盘上删的：还在的文件、进行中的会话的临时文件；summary 是它留在审计里的摘要
// （见 deletedSummary；删账号时的收尾用不到）。
type deleted struct {
	id      int64
	files   []string
	temps   []string
	summary map[string]any
}

// cleanup 在事务提交之后删磁盘上的文件和提交的目录（删不掉的——比如正有人在下载——启动时当孤儿收拾，见 Recover）。
func (d deleted) cleanup(s *Store) {
	s.removeTemps(d.temps)
	if root, err := s.files(); err == nil {
		for _, p := range d.files {
			_ = root.Remove(p)
		}
		_ = root.Remove(itoa(d.id))
	}
}

// deleteTx 在事务里删掉提交 sub 和挂在它上面的全部行，通知那边撤掉关于它的、还没发的通知；返回提交之后要删的文件。
func (s *Store) deleteTx(ctx context.Context, tx *sql.Tx, sub *Submission) (deleted, error) {
	d := deleted{id: sub.ID}
	files, err := filesOf(ctx, tx, sub.ID)
	if err != nil {
		return d, err
	}
	var bytes int64
	for _, f := range files[sub.ID] {
		if f.Live() {
			d.files = append(d.files, f.Path)
			bytes += f.Size
		}
	}
	d.summary = deletedSummary(sub, len(d.files), bytes)
	if d.temps, err = queryStrings(ctx, tx, `SELECT id FROM upload_sessions WHERE submission_id = ?`, sub.ID); err != nil {
		return d, err
	}
	for _, q := range []string{
		`DELETE FROM upload_sessions WHERE submission_id = ?`,
		`DELETE FROM submission_files WHERE submission_id = ?`,
		`DELETE FROM submission_bases WHERE submission_id = ?`,
		`DELETE FROM submissions WHERE id = ?`,
	} {
		if _, err := tx.ExecContext(ctx, q, sub.ID); err != nil {
			return d, err
		}
	}
	return d, s.notify(ctx, tx, Event{Kind: EventDeleted, SubmissionID: sub.ID, SubmissionKind: sub.Kind, Title: sub.Title,
		ComponentName: sub.ComponentName, AccountID: sub.AccountID, AccountLabel: sub.AccountLabel, Platform: sub.Platform,
		Submitter: sub.CreatorName})
}

// deletedSummary 是删掉的提交留在审计里的摘要：编号、作品名（更新类没填作品名的是组件名）、网易账号、平台、新建还是更新、
// 作品编号（更新类）、提交人（编号和当时的显示名）、撤销于，以及删的时候还在盘上、跟着删掉的文件个数和字节数（审批人撤销的
// 文件要留 14 天，期间删除当场删掉，不另记 uploads.files_purged）。
func deletedSummary(sub *Submission, filesOnDisk int, bytesOnDisk int64) map[string]any {
	title := sub.Title
	if title == "" {
		title = sub.ComponentName
	}
	out := map[string]any{"submission_id": sub.ID, "title": title, "account_id": sub.AccountID, "account_label": sub.AccountLabel,
		"platform": sub.Platform, "kind": sub.Kind, "created_by": sub.CreatedBy, "creator_name": sub.CreatorName, "ended_at": sub.EndedAt,
		"files_on_disk": filesOnDisk, "bytes_on_disk": bytesOnDisk}
	if sub.ItemID != "" {
		out["item_id"] = sub.ItemID
	}
	return out
}

// ───────────────────────── 删账号时 ─────────────────────────

// NoteUserDeleted 是删账号时自动撤销的提交在审计里的原因。
const NoteUserDeleted = "账号已删除"

// CloseForDeletedUserTx 在删账号的事务 tx 里、删账号那一行之前，收拾这个账号建的提交：没结束的（草稿、待审批、已退回）照
// 提交人撤销自己的做法撤销——文件当场清掉（uploads.files_purged）、进行中的上传会话作废、还没发的"待审批"通知不再发——审计
// uploads.cancelled（操作人是删账号的人，详情 note 是 NoteUserDeleted、reason 是 user_deleted）；已撤销、已批准的不动（账号
// 删掉之后 created_by 由外键置空，详情里 creator_deleted）。返回撤销了几份，和事务提交之后要做的收尾（删临时文件、删清掉的
// 文件；事务没提交就别调）。
func (s *Store) CloseForDeletedUserTx(ctx context.Context, tx *sql.Tx, userID int64) (int64, func(), error) {
	ids, err := queryInts(ctx, tx, `SELECT id FROM submissions WHERE created_by = ? AND state IN `+personalStatesSQL+` ORDER BY id`, userID)
	if err != nil {
		return 0, nil, err
	}
	now := s.now()
	var after []deleted
	for _, id := range ids {
		sub, err := load(ctx, tx, id)
		if err != nil {
			return 0, nil, err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE submissions SET state = 'cancelled', ended_at = ?, revision = revision + 1, updated_at = ?
			WHERE id = ?`, now, now, id); err != nil {
			return 0, nil, err
		}
		d := deleted{id: id}
		if d.temps, err = queryStrings(ctx, tx, `SELECT id FROM upload_sessions WHERE submission_id = ?`, id); err != nil {
			return 0, nil, err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM upload_sessions WHERE submission_id = ?`, id); err != nil {
			return 0, nil, err
		}
		if err := s.audit(ctx, tx, ActionCancelled, id, map[string]any{"from": sub.State, "to": StateCancelled,
			"revision": sub.Revision + 1, "note": NoteUserDeleted, "reason": "user_deleted"}); err != nil {
			return 0, nil, err
		}
		if d.files, _, err = s.purgeFilesTx(ctx, tx, id, now); err != nil {
			return 0, nil, err
		}
		if err := s.notify(ctx, tx, Event{Kind: EventClosed, SubmissionID: id, SubmissionKind: sub.Kind, Title: sub.Title,
			ComponentName: sub.ComponentName, AccountID: sub.AccountID, AccountLabel: sub.AccountLabel, Platform: sub.Platform,
			Submitter: sub.CreatorName}); err != nil {
			return 0, nil, err
		}
		after = append(after, d)
	}
	return int64(len(ids)), func() {
		for _, d := range after {
			d.cleanup(s)
		}
	}, nil
}
