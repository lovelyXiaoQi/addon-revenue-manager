package ledger

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"unicode/utf8"

	"arris/internal/apperr"
	"arris/internal/bjtime"
	"arris/internal/db"
)

// Payment 是给成员的一笔打款记录。
type Payment struct {
	ID          int64
	MemberID    int64
	MemberName  string
	AmountFen   int64  // 税前
	PostTaxFen  *int64 // 税后，可不填
	PaymentDate bjtime.Day
	Notes       string
	CreatedAt   int64
}

type PaymentInput struct {
	MemberID    int64
	AmountFen   int64
	PostTaxFen  *int64
	PaymentDate bjtime.Day
	Notes       string
	// RequestID 是调用方生成的请求编号（可不填）：同一个编号重复提交只记一次，回答的是第一次记下的那一笔。
	RequestID string
}

// 打款日期的范围：不早于 earliestPaymentDay，不晚于今天之后 paymentDaysAhead 天（日期填错一位年份的，挡在这里）。
const (
	earliestPaymentDay = bjtime.Day("2000-01-01")
	paymentDaysAhead   = 7
)

// validRequestID：请求编号是 1–64 个字母、数字或 -_.: 。
func validRequestID(id string) bool {
	if id == "" || len(id) > 64 {
		return false
	}
	for _, r := range id {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("-_.:", r)) {
			return false
		}
	}
	return true
}

// CreatePayment 记一笔打款。审计动作是 payments.created，target 是成员名称，详情是金额和日期。
//
// 打款日期要在 2000-01-01 到今天之后 7 天之间（400 bad_date）。带了请求编号（in.RequestID）的，编号和当时记下的内容
// 独立保留在 payment_requests 里（打款删了它还在）：这个编号已经用过、内容也一样时，不再记、不写审计——那一笔还在就原样
// 返回它（网络重试、连点不会记成两笔），已经删了回答 409 payment_deleted（迟到的重试不会把删掉的打款再记一遍）；内容
// 不一样时回答 409 request_id_conflict。
func (s *Service) CreatePayment(ctx context.Context, in PaymentInput, by *int64) (*Payment, error) {
	if in.AmountFen == 0 || in.AmountFen <= -maxFen || in.AmountFen >= maxFen {
		return nil, apperr.BadRequest("bad_amount", "金额格式不对")
	}
	if in.PostTaxFen != nil && (*in.PostTaxFen <= -maxFen || *in.PostTaxFen >= maxFen) {
		return nil, apperr.BadRequest("bad_amount", "金额格式不对")
	}
	if _, err := bjtime.Parse(string(in.PaymentDate)); err != nil {
		return nil, apperr.BadRequest("bad_date", "打款日期格式应为 YYYY-MM-DD")
	}
	if latest := bjtime.Of(s.Now()).AddDays(paymentDaysAhead); in.PaymentDate < earliestPaymentDay || in.PaymentDate > latest {
		return nil, apperr.BadRequest("bad_date", fmt.Sprintf("打款日期应在 %s 到 %s 之间", earliestPaymentDay, latest))
	}
	if in.RequestID != "" && !validRequestID(in.RequestID) {
		return nil, apperr.BadRequest("bad_request_id", "请求编号应为 1–64 个字母、数字或 -_.:")
	}
	notes := strings.TrimSpace(in.Notes)
	if utf8.RuneCountInString(notes) > 500 {
		return nil, apperr.BadRequest("bad_notes", "备注不能超过 500 个字符")
	}
	now := s.Now().Unix()
	p := &Payment{MemberID: in.MemberID, AmountFen: in.AmountFen, PostTaxFen: in.PostTaxFen,
		PaymentDate: in.PaymentDate, Notes: notes, CreatedAt: now}
	err := db.Tx(ctx, s.DB, func(tx *sql.Tx) error {
		if in.RequestID != "" {
			prev, done, err := lookupRequest(ctx, tx, in.RequestID)
			if err != nil {
				return err
			}
			if done {
				if !prev.sameAs(in, notes) {
					return apperr.New(http.StatusConflict, "request_id_conflict", "这个请求编号已经用来记过另一笔打款，内容和这次不一样")
				}
				got, err := scanPayment(tx.QueryRowContext(ctx,
					`SELECT `+paymentColumns+` FROM payments p JOIN members m ON m.id = p.member_id WHERE p.id = ?`, prev.paymentID))
				if errors.Is(err, sql.ErrNoRows) {
					return apperr.New(http.StatusConflict, "payment_deleted", "这个请求编号记过的打款已经删除")
				}
				if err != nil {
					return err
				}
				p = got // 重复提交：不再记，回答第一次记下的那一笔
				return nil
			}
		}
		err := tx.QueryRowContext(ctx, `SELECT name FROM members WHERE id = ?`, in.MemberID).Scan(&p.MemberName)
		if errors.Is(err, sql.ErrNoRows) {
			return apperr.NotFound("成员")
		}
		if err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx,
			`INSERT INTO payments (member_id, amount_fen, post_tax_fen, payment_date, notes, request_id, created_at, created_by)
			 VALUES (?, ?, ?, ?, NULLIF(?, ''), NULLIF(?, ''), ?, ?)`,
			in.MemberID, in.AmountFen, nullInt(in.PostTaxFen), string(in.PaymentDate), notes, in.RequestID, now, nullInt(by))
		if err != nil {
			return err
		}
		p.ID, _ = res.LastInsertId()
		if in.RequestID != "" {
			if _, err := tx.ExecContext(ctx,
				`INSERT INTO payment_requests (request_id, payment_id, member_id, amount_fen, post_tax_fen, payment_date, notes, created_at)
				 VALUES (?, ?, ?, ?, ?, ?, NULLIF(?, ''), ?)`,
				in.RequestID, p.ID, p.MemberID, p.AmountFen, nullInt(p.PostTaxFen), string(p.PaymentDate), notes, now); err != nil {
				return err
			}
		}
		return s.audit(ctx, tx, "payments.created", p.MemberName, paymentDetail(p))
	})
	if err != nil {
		return nil, err
	}
	return p, nil
}

// paymentRequest 是 payment_requests 的一行：一个用过的请求编号和它当时记下的内容。
type paymentRequest struct {
	paymentID  int64
	memberID   int64
	amountFen  int64
	postTaxFen *int64
	date       bjtime.Day
	notes      string
}

// lookupRequest 在 q 里找请求编号 id 用过没有：payment_requests 里有就是它；没有时再看 payments.request_id（0004 之前、
// 或者别的入口直接写进 payments 的），有就当成用过。done 为假：没用过。
func lookupRequest(ctx context.Context, q db.Querier, id string) (r paymentRequest, done bool, err error) {
	var postTax sql.NullInt64
	var date string
	err = q.QueryRowContext(ctx,
		`SELECT payment_id, member_id, amount_fen, post_tax_fen, payment_date, COALESCE(notes, '') FROM payment_requests WHERE request_id = ?`,
		id).Scan(&r.paymentID, &r.memberID, &r.amountFen, &postTax, &date, &r.notes)
	if errors.Is(err, sql.ErrNoRows) {
		err = q.QueryRowContext(ctx,
			`SELECT id, member_id, amount_fen, post_tax_fen, payment_date, COALESCE(notes, '') FROM payments WHERE request_id = ?`,
			id).Scan(&r.paymentID, &r.memberID, &r.amountFen, &postTax, &date, &r.notes)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return r, false, nil
	}
	if err != nil {
		return r, false, err
	}
	r.postTaxFen, r.date = nullablePtr(postTax), bjtime.Day(date)
	return r, true, nil
}

// sameAs 报告这一次提交（in，备注已去掉首尾空白）和当时记下的内容是不是同一笔。
func (r paymentRequest) sameAs(in PaymentInput, notes string) bool {
	return r.memberID == in.MemberID && r.amountFen == in.AmountFen && r.date == in.PaymentDate && r.notes == notes &&
		(r.postTaxFen == nil) == (in.PostTaxFen == nil) && (r.postTaxFen == nil || *r.postTaxFen == *in.PostTaxFen)
}

// PaymentFilter 的零值表示不限。
type PaymentFilter struct {
	MemberID int64
	From, To bjtime.Day // 打款日期范围，含两端
	Limit    int        // 默认 50，最多 500
	Offset   int
}

const paymentColumns = `p.id, p.member_id, m.name, p.amount_fen, p.post_tax_fen, p.payment_date, COALESCE(p.notes, ''), p.created_at`

func scanPayment(row interface{ Scan(...any) error }) (*Payment, error) {
	var p Payment
	var postTax sql.NullInt64
	var date string
	if err := row.Scan(&p.ID, &p.MemberID, &p.MemberName, &p.AmountFen, &postTax, &date, &p.Notes, &p.CreatedAt); err != nil {
		return nil, err
	}
	p.PostTaxFen, p.PaymentDate = nullablePtr(postTax), bjtime.Day(date)
	return &p, nil
}

// ListPayments 返回符合条件的打款记录（新的在前）和总条数（同一个只读事务里读，见 Reader）。
func (s *Service) ListPayments(ctx context.Context, f PaymentFilter) ([]Payment, int, error) {
	var out []Payment
	var total int
	err := s.Read(ctx, func(r *Reader) error {
		var err error
		out, total, err = r.ListPayments(ctx, f)
		return err
	})
	return out, total, err
}

func listPaymentsIn(ctx context.Context, q db.Querier, f PaymentFilter) ([]Payment, int, error) {
	where, args := paymentWhere(f)
	var total int
	if err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM payments p`+where, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	limit := f.Limit
	if limit < 1 {
		limit = 50
	}
	if limit > 500 {
		limit = 500
	}
	offset := f.Offset
	if offset < 0 {
		offset = 0
	}
	rows, err := q.QueryContext(ctx,
		`SELECT `+paymentColumns+` FROM payments p JOIN members m ON m.id = p.member_id`+where+
			` ORDER BY p.payment_date DESC, p.id DESC LIMIT ? OFFSET ?`, append(args, limit, offset)...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	var out []Payment
	for rows.Next() {
		p, err := scanPayment(rows)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, *p)
	}
	return out, total, rows.Err()
}

// PaymentSums 是符合筛选条件的打款的合计（不受分页影响）。
type PaymentSums struct {
	Count          int
	AmountFen      int64 // 税前合计（冲正的负数照减）
	PostTaxFen     int64 // 填了税后金额的那些笔的税后合计
	PostTaxMissing int   // 没填税后金额的笔数（它们不在 PostTaxFen 里）
}

// SumPayments 按 f 的成员和日期条件合计打款（Limit、Offset 不看），一次查询。合计越界时 422 amount_overflow。
func (s *Service) SumPayments(ctx context.Context, f PaymentFilter) (PaymentSums, error) {
	sums, err := sumPaymentsIn(ctx, s.DB, f)
	return sums, mapSQLOverflow(err)
}

func sumPaymentsIn(ctx context.Context, q db.Querier, f PaymentFilter) (PaymentSums, error) {
	where, args := paymentWhere(f)
	var sums PaymentSums
	err := q.QueryRowContext(ctx,
		`SELECT COUNT(*), COALESCE(SUM(p.amount_fen), 0), COALESCE(SUM(p.post_tax_fen), 0),
		        COALESCE(SUM(CASE WHEN p.post_tax_fen IS NULL THEN 1 ELSE 0 END), 0)
		 FROM payments p`+where, args...).Scan(&sums.Count, &sums.AmountFen, &sums.PostTaxFen, &sums.PostTaxMissing)
	return sums, err
}

// paymentWhere 是 ListPayments、SumPayments 共用的筛选条件（以 " WHERE" 开头，表别名 p）。
func paymentWhere(f PaymentFilter) (string, []any) {
	where := ` WHERE 1 = 1`
	var args []any
	if f.MemberID != 0 {
		where += ` AND p.member_id = ?`
		args = append(args, f.MemberID)
	}
	if f.From != "" {
		where += ` AND p.payment_date >= ?`
		args = append(args, string(f.From))
	}
	if f.To != "" {
		where += ` AND p.payment_date <= ?`
		args = append(args, string(f.To))
	}
	return where, args
}

// YearScope 是"有数据的年份"里一种数据看谁的：All 看全部；Member 不为 0 时只看和这位成员有关的；都没有时这一种不看。
type YearScope struct {
	All    bool
	Member int64
}

// Years 返回有数据的年份，新的在前（没有时是空切片）。两种数据各按各的范围：
//
//   - periods：结算期的年份——全部结算期，或这位成员有应得记录的结算期；
//   - payments：打款日期的年份——全部打款，或给这位成员的打款。
//
// 调用方按看的人各自的权限给这两个范围（看得到结算期、应得的才给结算期的年份，看得到打款、已付的才给打款的年份）。
func (s *Service) Years(ctx context.Context, periods, payments YearScope) ([]int, error) {
	var parts []string
	var args []any
	switch {
	case periods.All:
		parts = append(parts, `SELECT year AS y FROM periods`)
	case periods.Member != 0:
		parts = append(parts, `SELECT p.year AS y FROM periods p
		                       WHERE EXISTS (SELECT 1 FROM period_shares ps WHERE ps.period_id = p.id AND ps.member_id = ?)`)
		args = append(args, periods.Member)
	}
	switch {
	case payments.All:
		parts = append(parts, `SELECT CAST(substr(payment_date, 1, 4) AS INTEGER) AS y FROM payments`)
	case payments.Member != 0:
		parts = append(parts, `SELECT CAST(substr(payment_date, 1, 4) AS INTEGER) AS y FROM payments WHERE member_id = ?`)
		args = append(args, payments.Member)
	}
	out := []int{}
	if len(parts) == 0 {
		return out, nil
	}
	rows, err := s.DB.QueryContext(ctx, `SELECT DISTINCT y FROM (`+strings.Join(parts, ` UNION ALL `)+`) ORDER BY y DESC`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var y int
		if err := rows.Scan(&y); err != nil {
			return nil, err
		}
		out = append(out, y)
	}
	return out, rows.Err()
}

// DeletePayment 删除一笔打款并返回被删的内容（记录本身没了，审计日志要留下它的内容）。
// 审计动作是 payments.deleted，target 是成员名称，详情是被删记录的内容。
func (s *Service) DeletePayment(ctx context.Context, id int64) (*Payment, error) {
	var p *Payment
	err := db.Tx(ctx, s.DB, func(tx *sql.Tx) error {
		var err error
		p, err = scanPayment(tx.QueryRowContext(ctx,
			`SELECT `+paymentColumns+` FROM payments p JOIN members m ON m.id = p.member_id WHERE p.id = ?`, id))
		if errors.Is(err, sql.ErrNoRows) {
			return apperr.NotFound("打款记录")
		}
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM payments WHERE id = ?`, id); err != nil {
			return err
		}
		detail := paymentDetail(p)
		detail["notes"] = p.Notes
		return s.audit(ctx, tx, "payments.deleted", p.MemberName, detail)
	})
	if err != nil {
		return nil, err
	}
	return p, nil
}

// 距离打款截止还剩几天时开始提醒。
const RemindDaysBefore = 2

// Balance 是一个成员的应得、已付和结余，以及打款周期的提醒信息。
type Balance struct {
	MemberID         int64
	Name             string
	IsActive         bool
	EarnedFen        int64
	PaidFen          int64 // 税前
	BalanceFen       int64
	LastPaymentDate  bjtime.Day // 空 = 从未打款
	DaysSincePayment int        // 仅 LastPaymentDate 非空时有意义
	NextDeadline     bjtime.Day // 上次打款日 + 周期；从未打款或不提醒时为空
	PayoutCycleDays  *int64
	OverdueSoon      bool // 该提醒了：设了周期，并且从未打款或已临近/超过截止日
	// InCurrentShares：还在某个组件今天生效的分成比例里（停用了也照样在分钱）。
	InCurrentShares bool
}

// Balances 返回成员的账目。memberID 不为 0 时只返回这一位（不论是否在职）。
//
// memberID 为 0 时返回在职成员，以及这样的已停用成员：结余不为 0（还欠着他钱，或者多付了），或者还在某个组件今天
// 生效的分成比例里（停用了照样在分钱）。停用的人不能从账上消失——结余列表和打款提醒都用这份名单。
//
// "上次打款"只看正数的打款：冲正（负数）不是给了钱，不重置打款提醒。
func (s *Service) Balances(ctx context.Context, memberID int64) ([]Balance, error) {
	out, err := s.balancesIn(ctx, s.DB, memberID)
	return out, mapSQLOverflow(err)
}

func (s *Service) balancesIn(ctx context.Context, q db.Querier, memberID int64) ([]Balance, error) {
	today := bjtime.Of(s.Now())
	filter, args := ``, []any{string(today)}
	if memberID != 0 {
		filter, args = ` WHERE m.id = ?`, append(args, memberID)
	}
	rows, err := q.QueryContext(ctx,
		`SELECT m.id, m.name, m.is_active, m.payout_cycle_days,
		        COALESCE((SELECT SUM(earned_fen) FROM period_shares WHERE member_id = m.id), 0),
		        COALESCE((SELECT SUM(amount_fen) FROM payments WHERE member_id = m.id), 0),
		        COALESCE((SELECT MAX(payment_date) FROM payments WHERE member_id = m.id AND amount_fen > 0), ''),
		        EXISTS (SELECT 1 FROM share_entries e JOIN share_sets s ON s.id = e.set_id
		                WHERE e.member_id = m.id AND s.effective_from = (
		                    SELECT MAX(s2.effective_from) FROM share_sets s2
		                    WHERE s2.component_id = s.component_id AND s2.effective_from <= ?))
		 FROM members m`+filter+` ORDER BY m.id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Balance
	for rows.Next() {
		var b Balance
		var cycle sql.NullInt64
		var last string
		if err := rows.Scan(&b.MemberID, &b.Name, &b.IsActive, &cycle, &b.EarnedFen, &b.PaidFen, &last, &b.InCurrentShares); err != nil {
			return nil, err
		}
		var ok bool
		if b.BalanceFen, ok = subInt64(b.EarnedFen, b.PaidFen); !ok {
			return nil, errOverflow()
		}
		if memberID == 0 && !b.IsActive && b.BalanceFen == 0 && !b.InCurrentShares {
			continue
		}
		b.PayoutCycleDays = nullablePtr(cycle)
		if last != "" {
			// 库里的日期有约束，这里仍然先校验：格式不对时报错，而不是在算日子时崩掉。
			day, err := bjtime.Parse(last)
			if err != nil {
				return nil, fmt.Errorf("成员 %d 的打款日期格式不对: %w", b.MemberID, err)
			}
			b.LastPaymentDate = day
			b.DaysSincePayment = day.DaysUntil(today)
			if cycle.Valid {
				b.NextDeadline = day.AddDays(int(cycle.Int64))
			}
		}
		// 没设周期的成员是"有需要才打款"，从不提醒。
		if cycle.Valid {
			b.OverdueSoon = last == "" || int64(b.DaysSincePayment) >= cycle.Int64-RemindDaysBefore
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

// YearRow 是年终结算里的一行。
type YearRow struct {
	MemberID   int64
	Name       string
	IsActive   bool
	EarnedFen  int64 // 该年各结算期的应得
	PaidFen    int64 // 该自然年内的税前打款
	SurplusFen int64
}

// YearEnd 汇总某一年每位成员的应得、已付和结余：在职成员，以及这一年里有过应得行或打款记录的已停用成员（后者
// 不能漏）。按"有没有记录"判断，不按合计是不是 0：同一年一正一负两笔打款相抵的、各期应得一正一负相抵的、只有舍入后是 0 分的
// 应得行（到账很少、或者到账为 0 时定格下来的参与者）的，照样列出来。memberID 不为 0 时只看这一位，规则相同（管理员的
// 全年表和他自己的年报列不列他是一致的）。
//
// 年份在 2000–2100 之间；有数据（结算期、打款）更早的，放宽到有数据的最早那一年（补录的历史打款），别的 400 bad_year。
// 合计越界时 422 amount_overflow。
func (s *Service) YearEnd(ctx context.Context, year int, memberID int64) ([]YearRow, error) {
	out, err := s.yearEnd(ctx, year, memberID)
	return out, mapSQLOverflow(err)
}

// firstYear 是年终结算能看的最早一年：2000，有更早的数据（结算期的年份、打款日期的年份）时是那一年。
func (s *Service) firstYear(ctx context.Context) (int, error) {
	var earliest sql.NullInt64
	err := s.DB.QueryRowContext(ctx, `SELECT MIN(y) FROM (
		SELECT MIN(year) AS y FROM periods
		UNION ALL SELECT MIN(CAST(substr(payment_date, 1, 4) AS INTEGER)) FROM payments)`).Scan(&earliest)
	if err != nil {
		return 0, err
	}
	if earliest.Valid && earliest.Int64 < 2000 {
		return int(earliest.Int64), nil
	}
	return 2000, nil
}

func (s *Service) yearEnd(ctx context.Context, year int, memberID int64) ([]YearRow, error) {
	if year < 2000 || year > 2100 {
		first, err := s.firstYear(ctx)
		if err != nil {
			return nil, err
		}
		if year < first || year > 2100 {
			return nil, apperr.BadRequest("bad_year", fmt.Sprintf("年份应在 %d–2100 之间", first))
		}
	}
	from, to := fmt.Sprintf("%04d-01-01", year), fmt.Sprintf("%04d-01-01", year+1)
	query := `SELECT m.id, m.name, m.is_active,
	                 COALESCE((SELECT SUM(ps.earned_fen) FROM period_shares ps JOIN periods p ON p.id = ps.period_id
	                           WHERE ps.member_id = m.id AND p.year = ?), 0) AS earned,
	                 COALESCE((SELECT SUM(amount_fen) FROM payments
	                           WHERE member_id = m.id AND payment_date >= ? AND payment_date < ?), 0) AS paid,
	                 EXISTS (SELECT 1 FROM period_shares ps JOIN periods p ON p.id = ps.period_id
	                         WHERE ps.member_id = m.id AND p.year = ?)
	                 OR EXISTS (SELECT 1 FROM payments WHERE member_id = m.id AND payment_date >= ? AND payment_date < ?) AS has_records
	          FROM members m`
	args := []any{year, from, to, year, from, to}
	if memberID != 0 {
		query += ` WHERE m.id = ?`
		args = append(args, memberID)
	}
	query += ` ORDER BY m.id`
	rows, err := s.DB.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []YearRow
	for rows.Next() {
		var r YearRow
		var hasRecords bool
		if err := rows.Scan(&r.MemberID, &r.Name, &r.IsActive, &r.EarnedFen, &r.PaidFen, &hasRecords); err != nil {
			return nil, err
		}
		if !r.IsActive && !hasRecords {
			continue
		}
		var ok bool
		if r.SurplusFen, ok = subInt64(r.EarnedFen, r.PaidFen); !ok {
			return nil, errOverflow()
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
