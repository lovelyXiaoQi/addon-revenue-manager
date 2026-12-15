package promotions

import (
	"context"
	"database/sql"
	"time"
	"unicode/utf8"

	"arris/internal/db"
	"arris/internal/netease"
)

// 推广位里停下来等人回来处理的几件（总览的待处理和侧栏「推广位」角标用；internal/pending 只按这里的分类转成待处理事项）。
// 判断和推广位页面同一套：
//
//   - 等待二次确认：申请停在 confirm，截止（expires_at）之前要人确认或取消；
//   - 二次确认已过期：申请还停在 confirm，截止已经过了，确认不了了（核对时说"确认已失效"，页面写"确认已过期，请取消继续申请"）。
//     它不会自己了结，一直占着这个开发者（同一开发者只能有一笔没了结的申请），要人取消（或回查）之后才能继续申请；
//   - 结果不明：申请停在 unknown，不知道网易受理没有，没有截止。ReleaseAt 是可以核实未受理的时刻（同 scanOperation、页面的
//     mayResolve；回执冲突、有回执的为 0）；
//   - 可重试的未提交：排期时段关联的申请确定没发出过（retryableSlot，同一个条件也管着页面的"重试"按钮、核对单和提交），时段还没
//     结束、排期没有改过或暂停过（同 Schedule 返回的 retryable）。截止是时段结束；
//   - 网易待更正：网易申请记录的状态是 to_modify（记录页的 applicationStatus 同一个值，显示"待更正"）。这些记录只在实时读网易时
//     拿得到：推广位页面完整读到时由 NoteCorrections 记进 promotion_corrections（迁移 0051），这里读那张表。
//
// 只算启用中的网易账号（推广位页面只列它们）。只读库，不读网易。
type Attention struct {
	Confirm        []Waiting    // 截止早的在前
	ConfirmExpired []Waiting    // 截止早的在前（过期最久的在前）
	Unknown        []Waiting    // 进入这个状态早的在前
	Retry          []Waiting    // 截止（时段结束）早的在前
	ToModify       []Correction // 申请时间早的在前
}

// Waiting 是一笔停下来等人的本地申请操作。
type Waiting struct {
	Operation
	AccountLabel string
	// Deadline：等待二次确认、二次确认已过期是确认截止；可重试的未提交是时段结束（之后不能重试）；结果不明为 0。
	Deadline int64
}

// Correction 是一条网易要求更正的申请记录。ComponentID 是平台里对应的组件（按账号和作品 ID 找上架项；找不到时 0）。
type Correction struct {
	AccountID    int64
	AccountLabel string
	ComponentID  int64
	netease.PromotionApplication
}

// StatusToModify 是网易申请记录里"待更正"的状态。
const StatusToModify = "to_modify"

// NoteCorrections 记下账号 account 一次完整读到的申请记录 records（两端合在一起）里网易要求更正的那些：整批替换这个账号原来
// 记的（这次已经没有的删掉）。只存编号、平台、作品 ID、作品名（最多 200 个字）、展示周、申请时间；作品 ID 不是数字的存空串。
func (s *Store) NoteCorrections(ctx context.Context, account int64, records []netease.PromotionApplication) error {
	now := s.Now().Unix()
	return db.Tx(ctx, s.DB, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM promotion_corrections WHERE account_id=?`, account); err != nil {
			return err
		}
		for _, r := range records {
			if r.Status != StatusToModify || r.ID == "" || len(r.ID) > 100 ||
				(r.Platform != netease.PlatformPE && r.Platform != netease.PlatformPC) {
				continue
			}
			item := r.ItemID
			if len(item) > 32 || !allDigits(item) {
				item = ""
			}
			_, err := tx.ExecContext(ctx, `INSERT INTO promotion_corrections(account_id,application_id,platform,item_id,item_name,start_time,applied_at,seen_at)
				VALUES(?,?,?,?,?,?,?,?) ON CONFLICT(account_id,application_id) DO NOTHING`,
				account, r.ID, string(r.Platform), item, clip(r.Name, 200), r.Start, r.Applied, now)
			if err != nil {
				return err
			}
		}
		return nil
	})
}

func allDigits(s string) bool {
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

// clip 截到最多 n 个字（不截半个字）。
func clip(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n])
}

// activeOperations 是启用中账号上的、满足 where 的本地申请操作。
const activeOperations = ` FROM promotion_applications
	WHERE account_id IN (SELECT id FROM netease_accounts WHERE is_active=1) AND `

// labelled 让 scanOperation 多扫一列账号名称。
type labelled struct {
	row   interface{ Scan(...any) error }
	label *string
}

func (l labelled) Scan(dest ...any) error { return l.row.Scan(append(dest, l.label)...) }

func waitingIn(ctx context.Context, q db.Querier, where, order string, args ...any) ([]Waiting, error) {
	rows, err := q.QueryContext(ctx, `SELECT `+opColumns+`,
		(SELECT label FROM netease_accounts WHERE id=promotion_applications.account_id)`+activeOperations+where+` ORDER BY `+order, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Waiting
	for rows.Next() {
		var w Waiting
		op, err := scanOperation(labelled{rows, &w.AccountLabel})
		if err != nil {
			return nil, err
		}
		w.Operation = op.Operation
		out = append(out, w)
	}
	return out, rows.Err()
}

// PendingAttention 返回推广位里停下来等人的几件（见 Attention）。now 是此刻。
func PendingAttention(ctx context.Context, q db.Querier, now time.Time) (Attention, error) {
	var a Attention
	var err error
	// 页面：state 为 confirm、expires_at 还没到才能继续确认（Sender.Review 同一个条件），到了就只能取消。
	if a.Confirm, err = waitingIn(ctx, q, `state='confirm' AND expires_at>?`, `expires_at,created_at,id`, now.Unix()); err != nil {
		return a, err
	}
	if a.ConfirmExpired, err = waitingIn(ctx, q, `state='confirm' AND expires_at<=?`, `expires_at,created_at,id`, now.Unix()); err != nil {
		return a, err
	}
	for _, list := range [][]Waiting{a.Confirm, a.ConfirmExpired} {
		for i := range list {
			list[i].Deadline = list[i].Expires
		}
	}
	if a.Unknown, err = waitingIn(ctx, q, `state='unknown'`, `updated_at,created_at,id`); err != nil {
		return a, err
	}
	if a.Retry, err = retryable(ctx, q, now); err != nil {
		return a, err
	}
	if a.ToModify, err = corrections(ctx, q); err != nil {
		return a, err
	}
	return a, nil
}

// retryable 是可以重试的未提交：条件同 Schedule 里每个时段的 retryable（retryableSlot、排期还是那一版、时段没结束）。
func retryable(ctx context.Context, q db.Querier, now time.Time) ([]Waiting, error) {
	rows, err := q.QueryContext(ctx, `SELECT o.account_id,o.id,s.end_at FROM promotion_slots s
		JOIN promotion_applications o ON o.id=s.operation_id
		JOIN promotion_schedules ps ON ps.account_id=s.account_id
		WHERE `+retryableSlot+` AND s.revision=ps.revision AND s.end_at>?
		AND s.account_id IN (SELECT id FROM netease_accounts WHERE is_active=1)
		ORDER BY s.end_at,s.run_at,s.ordinal`, now.Unix())
	if err != nil {
		return nil, err
	}
	type ref struct {
		account int64
		id      string
		end     int64
	}
	var refs []ref
	for rows.Next() {
		var r ref
		if err := rows.Scan(&r.account, &r.id, &r.end); err != nil {
			rows.Close()
			return nil, err
		}
		refs = append(refs, r)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	var out []Waiting
	for _, r := range refs {
		list, err := waitingIn(ctx, q, `account_id=? AND id=?`, `id`, r.account, r.id)
		if err != nil {
			return nil, err
		}
		for _, w := range list {
			w.Deadline = r.end
			out = append(out, w)
		}
	}
	return out, nil
}

// corrections 是记下的待更正记录（只留启用中的账号），配上平台里对应的组件，申请时间早的在前。
func corrections(ctx context.Context, q db.Querier) ([]Correction, error) {
	rows, err := q.QueryContext(ctx, `SELECT c.account_id,a.label,c.application_id,c.platform,c.item_id,c.item_name,c.start_time,c.applied_at,
		COALESCE((SELECT l.component_id FROM listings l WHERE l.account_id=c.account_id AND l.item_id=c.item_id AND c.item_id<>''
		  ORDER BY l.platform='pe' DESC LIMIT 1),0)
		FROM promotion_corrections c JOIN netease_accounts a ON a.id=c.account_id
		WHERE a.is_active=1 ORDER BY c.applied_at,c.account_id,c.application_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Correction
	for rows.Next() {
		var c Correction
		var platform string
		if err := rows.Scan(&c.AccountID, &c.AccountLabel, &c.ID, &platform, &c.ItemID, &c.Name, &c.Start, &c.Applied, &c.ComponentID); err != nil {
			return nil, err
		}
		c.Platform, c.Status = netease.Platform(platform), StatusToModify
		out = append(out, c)
	}
	return out, rows.Err()
}
