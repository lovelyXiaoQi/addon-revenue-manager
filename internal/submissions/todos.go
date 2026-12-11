package submissions

import (
	"context"
	"database/sql"
	"encoding/json"
	"regexp"
	"sort"
	"time"

	"arris/internal/db"
)

// 发往网易里停下来等人的提交（b97）：总览的待处理（internal/pending）和通知（internal/notify）用同一份。只读库，不读网易。

// Stop 是一份停下来等人的提交。
type Stop struct {
	ID            int64
	Kind          string // new / update
	AccountID     int64
	AccountLabel  string
	Platform      string
	Title         string // 作品名（提交里的）
	ComponentID   int64  // update 的组件；新建传到网易、挂上了上架项的那个组件；没有时 0
	ComponentName string
	ListingID     int64 // update 的上架项；新建挂上的上架项；没有时 0
	State         string
	Phase         string // sending 时的阶段
	CreatedBy     int64  // 0 = 没有（用户删了）
	ReviewedBy    int64
	At            int64  // 最近一次变动（updated_at）：进入这个状态的时刻
	ErrorCode     string // failed、unknown、confirm_queue 时 submission_sends.error_code；没有时空串
	Rejected      bool   // 网易明确拒绝（submission_sends.result = rejected）
	// Fields：网易明确拒绝时回复的 errors 里指出的字段名（只要顶层的键，不要文案），按字典序；不是字段名样子的键（字母或下划线开头、
	// 字母数字下划线，最多 48 个）不要。
	Fields []string
	// ReceiptsOldestAt、ReceiptsValidUntil：文件传完等确认（sending / awaiting_commit）时，要发的文件里最早的回执的时刻、加
	// ReceiptMaxAge（过了就确认不了）；没有回执时 0。
	ReceiptsOldestAt   int64
	ReceiptsValidUntil int64
}

// AwaitingCommit：文件传完、停在待确认。
func (s Stop) AwaitingCommit() bool { return s.State == StateSending && s.Phase == PhaseAwaitingCommit }

// fieldName 是字段名的样子：字母或下划线开头（r17 P2：纯数字的键——作品编号、下标——不算字段名，不进通知和待处理）。
var fieldName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,47}$`)

// Stops 返回已批准没发（approved）、文件传完等确认（sending 且停在 awaiting_commit）、发送失败（failed）、结果不明（unknown）、
// 等确认排队（confirm_queue）的提交，按编号。
func Stops(ctx context.Context, q db.Querier) ([]Stop, error) {
	rows, err := q.QueryContext(ctx, `SELECT s.id, s.kind, s.account_id, COALESCE(a.label, ''), s.platform, s.title, s.state,
		COALESCE(x.phase, ''), COALESCE(s.created_by, 0), COALESCE(s.reviewed_by, 0), s.updated_at, COALESCE(x.error_code, ''),
		COALESCE(x.result, ''), x.netease_errors, COALESCE(s.listing_id, x.listing_id, 0), COALESCE(l.component_id, 0), COALESCE(c.name, '')
		FROM submissions s LEFT JOIN submission_sends x ON x.submission_id = s.id
		LEFT JOIN netease_accounts a ON a.id = s.account_id
		LEFT JOIN listings l ON l.id = COALESCE(s.listing_id, x.listing_id)
		LEFT JOIN components c ON c.id = l.component_id
		WHERE s.state IN ('approved', 'failed', 'unknown', 'confirm_queue') OR s.state = 'sending' AND x.phase = 'awaiting_commit'
		ORDER BY s.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Stop
	for rows.Next() {
		var st Stop
		var result string
		var errs sql.NullString
		if err := rows.Scan(&st.ID, &st.Kind, &st.AccountID, &st.AccountLabel, &st.Platform, &st.Title, &st.State, &st.Phase, &st.CreatedBy,
			&st.ReviewedBy, &st.At, &st.ErrorCode, &result, &errs, &st.ListingID, &st.ComponentID, &st.ComponentName); err != nil {
			return nil, err
		}
		if st.State != StateSending {
			st.Phase = ""
		}
		st.Rejected = st.State == StateFailed && result == "rejected"
		if st.Rejected && errs.Valid {
			var m map[string]json.RawMessage
			if json.Unmarshal([]byte(errs.String), &m) == nil {
				for k := range m {
					if fieldName.MatchString(k) {
						st.Fields = append(st.Fields, k)
					}
				}
				sort.Strings(st.Fields)
			}
		}
		out = append(out, st)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	for i := range out {
		if !out[i].AwaitingCommit() {
			continue
		}
		sub, err := load(ctx, q, out[i].ID)
		if err != nil {
			return nil, err
		}
		files, err := filesOf(ctx, q, sub.ID)
		if err != nil {
			return nil, err
		}
		rec, err := loadReceipts(ctx, q, sub.ID)
		if err != nil {
			return nil, err
		}
		if oldest, ok := oldestReceipt(sendFiles(sub, files[sub.ID]), rec[sub.ID]); ok {
			out[i].ReceiptsOldestAt, out[i].ReceiptsValidUntil = oldest, oldest+int64(ReceiptMaxAge/time.Second)
		}
	}
	return out, nil
}

// OpenCreate 是一个网易账号名下没了结的新建（uncertain_creates，b87）。
type OpenCreate struct {
	AccountID    int64
	AccountLabel string
	Count        int     // 几条
	Since        int64   // 最早的那一条结果不明的时刻
	Title        string  // 最早的那一条的作品名
	SubmissionID int64   // 最早的那一条的提交；没有时 0
	IDs          []int64 // 这个账号名下没了结的那几条的编号（早的在前，最多 MaxOpenCreateIDs 个；b110）
}

// MaxOpenCreateIDs：OpenCreate.IDs 最多给几个。
const MaxOpenCreateIDs = 20

// OpenCreates 返回名下有没了结的新建的网易账号，按平台里账号的顺序。
func OpenCreates(ctx context.Context, q db.Querier) ([]OpenCreate, error) {
	rows, err := q.QueryContext(ctx, `SELECT u.account_id, COALESCE(n.label, ''), u.uncertain_at, u.item_name, COALESCE(u.submission_id, 0), u.id
		FROM uncertain_creates u LEFT JOIN netease_accounts n ON n.id = u.account_id WHERE u.resolved_at IS NULL
		ORDER BY COALESCE(n.sort_order, 0), u.account_id, u.uncertain_at, u.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []OpenCreate
	for rows.Next() {
		var c OpenCreate
		var id int64
		if err := rows.Scan(&c.AccountID, &c.AccountLabel, &c.Since, &c.Title, &c.SubmissionID, &id); err != nil {
			return nil, err
		}
		if n := len(out); n > 0 && out[n-1].AccountID == c.AccountID {
			out[n-1].Count++
			if len(out[n-1].IDs) < MaxOpenCreateIDs {
				out[n-1].IDs = append(out[n-1].IDs, id)
			}
			continue
		}
		c.Count, c.IDs = 1, []int64{id}
		out = append(out, c)
	}
	return out, rows.Err()
}

// DLCNotSentIn 同提交详情的 send.dlc_not_sent：资料要求挂到主包下，这一版没随发送写出（在 q 里查）。
func DLCNotSentIn(ctx context.Context, q db.Querier, id int64) (bool, error) {
	sub, err := load(ctx, q, id)
	if err != nil {
		return false, err
	}
	if _, ok := sub.Form[FieldDLCType]; !ok {
		return false, nil
	}
	basis := Form{}
	var form, prefilled sql.NullString
	switch err := q.QueryRowContext(ctx, `SELECT form, prefilled FROM submission_bases WHERE submission_id = ?`, id).Scan(&form, &prefilled); {
	case err == nil && form.Valid:
		if f, err := parseForm(form.String); err == nil {
			basis = basisForm(f, prefilled)
		}
	case err != nil && err != sql.ErrNoRows:
		return false, err
	}
	return dlcRequested(sub, basis), nil
}
