package works

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"

	"arris/internal/bjtime"
	"arris/internal/db"
	"arris/internal/submissions"
)

// 作品操作、网易上停着等人推下一步的作品（b97）：总览的待处理（internal/pending）和通知（internal/notify）用同一份。只读库，
// 不读网易。

// OpStop 是一次停下来等人的作品操作：结果不明（unknown）、等确认排队（queue_confirm）。
type OpStop struct {
	ID            int64
	ListingID     int64
	ComponentID   int64
	AccountID     int64
	AccountLabel  string
	ComponentName string
	Platform      string
	Kind          string
	State         string
	ErrorCode     string // 结果不明的代号（slaves_missing、related_changed、unexpected_online……）；没有时空串
	At            int64  // 最近一次变动（updated_at）
	// RelatedChangedVersionOnly：挂到主包、related_changed 里只有主包的 item_version 变了（同操作的 related_changed_version_only，b110）。
	RelatedChangedVersionOnly bool
}

// OpStops 返回结果不明、等确认排队的作品操作，按编号。
func OpStops(ctx context.Context, q db.Querier) ([]OpStop, error) {
	rows, err := q.QueryContext(ctx, `SELECT o.id, o.listing_id, l.component_id, o.account_id, COALESCE(a.label, ''), COALESCE(c.name, ''),
		o.platform, o.kind, o.state, COALESCE(o.error_code, ''), o.updated_at, o.related_changed
		FROM work_operations o JOIN listings l ON l.id = o.listing_id JOIN components c ON c.id = l.component_id
		LEFT JOIN netease_accounts a ON a.id = o.account_id
		WHERE o.state IN ('unknown', 'queue_confirm') ORDER BY o.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []OpStop
	for rows.Next() {
		var o OpStop
		var related sql.NullString
		if err := rows.Scan(&o.ID, &o.ListingID, &o.ComponentID, &o.AccountID, &o.AccountLabel, &o.ComponentName, &o.Platform, &o.Kind,
			&o.State, &o.ErrorCode, &o.At, &related); err != nil {
			return nil, err
		}
		if related.Valid {
			var list []RelatedChange
			if json.Unmarshal([]byte(related.String), &list) == nil {
				o.RelatedChangedVersionOnly = versionOnly(list)
			}
		}
		out = append(out, o)
	}
	return out, rows.Err()
}

// Stalled 是一件停在网易上的作品：主包已挂但有副包缺失、传到网易还没提审、审核通过还没上架。
type Stalled struct {
	ListingID     int64
	ComponentID   int64
	AccountID     int64
	AccountLabel  string
	ComponentName string
	Platform      string
	At            int64 // 从什么时候起：挂到主包做成的时刻、传到网易的时刻、看到审核通过的时刻
	// 主包已挂但有副包缺失：那次挂到主包的操作、主包名、少了几件。
	OperationID int64
	MasterName  string
	Missing     int
	// 传到网易还没提审：最近一次传到网易的那份提交；MasterNotAttached 是资料要求挂到主包（send.dlc_not_sent）而平台还没挂过。
	SubmissionID      int64
	MasterNotAttached bool
	// OwnerMemberID：组件的负责人（审核驳回未处理给负责人看，b106）；没有时 0。
	OwnerMemberID int64
}

const stalledColumns = `l.id, l.component_id, l.account_id, COALESCE(a.label, ''), COALESCE(c.name, ''), l.platform`

const stalledFrom = ` FROM listings l JOIN components c ON c.id = l.component_id LEFT JOIN netease_accounts a ON a.id = l.account_id`

// DeletedOps 是平台在网易上删掉了的作品：上架项编号 → 那次删除操作（done 的删除）的编号（组件详情的 platforms[].deleted_on_netease）。
func DeletedOps(ctx context.Context, q db.Querier) (map[int64]int64, error) {
	rows, err := q.QueryContext(ctx, `SELECT listing_id, MAX(id) FROM work_operations WHERE kind = 'delete' AND state = 'done' GROUP BY listing_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]int64{}
	for rows.Next() {
		var listing, op int64
		if err := rows.Scan(&listing, &op); err != nil {
			return nil, err
		}
		out[listing] = op
	}
	return out, rows.Err()
}

// notDeleted：平台没在网易上删掉它（作品操作里 done 的删除）。
const notDeleted = ` AND NOT EXISTS (SELECT 1 FROM work_operations d WHERE d.listing_id = l.id AND d.kind = 'delete' AND d.state = 'done')`

// DLCMissing 返回主包已挂但有副包缺失的作品（作品详情 dlc.has_missing：最近一次做成了的挂到主包少了原有的副包、还没看到补回），
// 按那次操作的编号。
func DLCMissing(ctx context.Context, q db.Querier) ([]Stalled, error) {
	rows, err := q.QueryContext(ctx, `SELECT `+stalledColumns+`, o.id, COALESCE(o.master_name, ''), o.missing, COALESCE(o.finished_at, o.updated_at)`+
		stalledFrom+` JOIN work_operations o ON o.listing_id = l.id
		WHERE o.kind = 'attach_master' AND o.state = 'done' AND o.master_item_id IS NOT NULL AND o.missing IS NOT NULL AND o.detached_at IS NULL
		AND o.id = (SELECT MAX(x.id) FROM work_operations x WHERE x.listing_id = l.id AND x.kind = 'attach_master' AND x.state = 'done'
			AND x.master_item_id IS NOT NULL AND x.detached_at IS NULL)`+notDeleted+` ORDER BY o.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Stalled
	for rows.Next() {
		var s Stalled
		var missing string
		if err := rows.Scan(&s.ListingID, &s.ComponentID, &s.AccountID, &s.AccountLabel, &s.ComponentName, &s.Platform, &s.OperationID,
			&s.MasterName, &missing, &s.At); err != nil {
			return nil, err
		}
		var list []SlaveEntry
		if json.Unmarshal([]byte(missing), &list) != nil || len(list) == 0 {
			continue
		}
		s.Missing = len(list)
		out = append(out, s)
	}
	return out, rows.Err()
}

// SentNotApplied 返回传到网易（最近一次传到网易的那份提交 sent）超过 after、作品列表里还是待提交审核（init）、没有做成过（那次
// 传到网易之后）也没有正在进行的提审的作品；网易账号停用了的（作品列表不刷新，状态不准）、平台在网易上删掉了的、从作品列表消失了的
// 不算。按传到网易的先后。
func SentNotApplied(ctx context.Context, q db.Querier, now time.Time, after time.Duration) ([]Stalled, error) {
	rows, err := q.QueryContext(ctx, `SELECT `+stalledColumns+`, s.id, s.ended_at`+stalledFrom+`
		JOIN submissions s ON s.id = (SELECT s2.id FROM submissions s2 JOIN submission_sends x2 ON x2.submission_id = s2.id
			WHERE s2.state = 'sent' AND COALESCE(s2.listing_id, x2.listing_id) = l.id ORDER BY s2.ended_at DESC, s2.id DESC LIMIT 1)
		WHERE l.status = 'init' AND l.missing_since IS NULL AND COALESCE(a.is_active, 1) = 1 AND s.ended_at <= ?`+notDeleted+`
		AND NOT EXISTS (SELECT 1 FROM work_operations r WHERE r.listing_id = l.id AND r.kind = 'apply_review'
			AND (r.state IN ('pending', 'writing', 'unknown', 'queue_confirm') OR r.state = 'done' AND r.created_at >= s.ended_at))
		ORDER BY s.ended_at, l.id`, now.Add(-after).Unix())
	if err != nil {
		return nil, err
	}
	var out []Stalled
	for rows.Next() {
		var s Stalled
		if err := rows.Scan(&s.ListingID, &s.ComponentID, &s.AccountID, &s.AccountLabel, &s.ComponentName, &s.Platform, &s.SubmissionID,
			&s.At); err != nil {
			rows.Close()
			return nil, err
		}
		out = append(out, s)
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	for i := range out {
		notSent, err := submissions.DLCNotSentIn(ctx, q, out[i].SubmissionID)
		if err != nil {
			return nil, err
		}
		if !notSent {
			continue
		}
		d, err := dlcState(ctx, q, out[i].ListingID)
		if err != nil {
			return nil, err
		}
		out[i].MasterNotAttached = d == nil
	}
	return out, nil
}

// rejectedAt 是"看到驳回的时刻"（r20 R3）：平台亲眼看到它变成驳回的时刻（listings.status_at），和审核历史里最近一轮驳回的时刻
// （review_rounds 最新一轮是驳回的：反馈的 op_at，不晚于最后一次看到；认不出时第一次看到这一轮的时刻）里晚的那个——在网易网页上再提审、
// 几秒内又被驳回的，状态一直是驳回、status_at 不变，计时从最近这一轮算。
const rejectedAt = `MAX(l.status_at, COALESCE((SELECT COALESCE(MIN(rr.op_at, rr.last_seen_at), rr.first_seen_at) FROM review_rounds rr
	WHERE rr.listing_id = l.id AND rr.status = 'reject' ORDER BY rr.first_seen_at DESC, rr.id DESC LIMIT 1), 0))`

// ReviewRejectedIdle 返回审核驳回超过 after 没人处理的作品（b106）：列表里是 reject、平台亲眼看到它变成驳回（listings.status_at 不为空），
// 看到驳回（rejectedAt：最近一轮驳回）已经超过 after，之后没有新的提审 / 自测（发起了的、做成了的；失败、被拒、没生效的不算），也没有
// 这件作品新的更新提交（撤销的不算）；网易账号停用了的、平台删掉了的、从作品列表消失了的不算。带组件的负责人。按看到驳回的先后。
func ReviewRejectedIdle(ctx context.Context, q db.Querier, now time.Time, after time.Duration) ([]Stalled, error) {
	rows, err := q.QueryContext(ctx, `SELECT * FROM (SELECT `+stalledColumns+`, `+rejectedAt+` AS rejected_at, COALESCE(c.owner_member_id, 0)`+stalledFrom+`
		WHERE l.status = 'reject' AND l.missing_since IS NULL AND COALESCE(a.is_active, 1) = 1 AND l.status_at IS NOT NULL`+notDeleted+`) x
		WHERE x.rejected_at <= ?
		AND NOT EXISTS (SELECT 1 FROM work_operations r WHERE r.listing_id = x.id AND r.kind IN ('apply_review', 'self_test')
			AND r.created_at >= x.rejected_at AND r.state NOT IN ('failed', 'rejected', 'not_done'))
		AND NOT EXISTS (SELECT 1 FROM submissions s WHERE s.listing_id = x.id AND s.created_at >= x.rejected_at AND s.state <> 'cancelled')
		ORDER BY x.rejected_at, x.id`, now.Add(-after).Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Stalled
	for rows.Next() {
		var s Stalled
		if err := rows.Scan(&s.ListingID, &s.ComponentID, &s.AccountID, &s.AccountLabel, &s.ComponentName, &s.Platform, &s.At,
			&s.OwnerMemberID); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// AcceptedNotOnline 返回作品列表里审核通过（accept）超过 after（从平台亲眼看到它变成审核通过算，listings.status_at；第一次看到时
// 就已经是审核通过的、升级之前就是的，status_at 空着，不算——r17 P1）、没有预约上架的作品：
// 最近一次读到的作品列表里有预约时刻的（listings.appoint_online_time，网页上预约的也算，b103）不算，平台做成过的预约上架时刻还没到
// （之后没有做成的取消预约）的不算，有正在进行的上架、预约、取消预约的不算；网易账号停用了的、平台删掉了的、从作品列表消失了的
// 不算。按看到审核通过的先后。
func AcceptedNotOnline(ctx context.Context, q db.Querier, now time.Time, after time.Duration) ([]Stalled, error) {
	at := now.In(bjtime.Zone).Format("2006-01-02 15:04:05")
	rows, err := q.QueryContext(ctx, `SELECT `+stalledColumns+`, l.status_at`+stalledFrom+`
		WHERE l.status = 'accept' AND l.missing_since IS NULL AND COALESCE(a.is_active, 1) = 1 AND TRIM(COALESCE(l.appoint_online_time, '')) = ''
		AND l.status_at IS NOT NULL AND l.status_at <= ?`+notDeleted+`
		AND NOT EXISTS (SELECT 1 FROM work_operations r WHERE r.listing_id = l.id AND r.kind IN ('online', 'appoint_online', 'cancel_appoint')
			AND r.state IN ('pending', 'writing', 'unknown', 'queue_confirm'))
		AND NOT EXISTS (SELECT 1 FROM work_operations p WHERE p.listing_id = l.id AND p.kind = 'appoint_online' AND p.state = 'done'
			AND p.appoint_time > ? AND NOT EXISTS (SELECT 1 FROM work_operations x WHERE x.listing_id = l.id AND x.kind = 'cancel_appoint'
				AND x.state = 'done' AND x.id > p.id))
		ORDER BY l.status_at, l.id`, now.Add(-after).Unix(), at)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Stalled
	for rows.Next() {
		var s Stalled
		if err := rows.Scan(&s.ListingID, &s.ComponentID, &s.AccountID, &s.AccountLabel, &s.ComponentName, &s.Platform, &s.At); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}
