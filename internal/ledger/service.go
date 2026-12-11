package ledger

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"arris/internal/apperr"
	"arris/internal/bjtime"
	"arris/internal/catalog"
	"arris/internal/db"
	"arris/internal/flow"
)

// Service 是结算相关的业务：结算期、到账金额、分成计算。打款和结余见 payments.go。
type Service struct {
	DB      *sql.DB
	Catalog *catalog.Store
	Flow    *flow.Store
	Now     func() time.Time
	// Audit 是审计回调（见 AuditFunc），可选：nil 时不记审计。正式运行时由 cmd/arris 接上 HTTP 层的实现。
	Audit AuditFunc
	// OnBankFilled 在按网易结算单自动填了一行到账时调用（见 statements.go），可选：nil 时不通知。正式运行时不接：结算期只提醒
	// 网易出了新的结算单（负责人 2026-12-10 定）。
	OnBankFilled BankFilledFunc
}

func NewService(conn *sql.DB, cat *catalog.Store, fl *flow.Store) *Service {
	return &Service{DB: conn, Catalog: cat, Flow: fl, Now: time.Now}
}

// 金额上限：10 亿元。超过这个数只可能是填错了。
const maxFen = 100_000_000_000

type Period struct {
	ID            int64
	Year          int
	Month         int
	StartDay      bjtime.Day // 含
	EndDay        bjtime.Day // 含，即结算日
	SettlementDay int
	Notes         string
	CreatedAt     int64
}

// Label 返回 "2026-11" 这样的名字。
func (p Period) Label() string { return fmt.Sprintf("%04d-%02d", p.Year, p.Month) }

const periodColumns = `id, year, month, start_day, end_day, settlement_day, COALESCE(notes, ''), created_at`

func scanPeriod(row interface{ Scan(...any) error }) (*Period, error) {
	var p Period
	var start, end string
	if err := row.Scan(&p.ID, &p.Year, &p.Month, &start, &end, &p.SettlementDay, &p.Notes, &p.CreatedAt); err != nil {
		return nil, err
	}
	// 库里的日期有约束，这里仍然先校验：格式不对时报错，而不是在后面算日子时崩掉。
	var err error
	if p.StartDay, err = bjtime.Parse(start); err != nil {
		return nil, fmt.Errorf("结算期 %d 的开始日期格式不对: %w", p.ID, err)
	}
	if p.EndDay, err = bjtime.Parse(end); err != nil {
		return nil, fmt.Errorf("结算期 %d 的结束日期格式不对: %w", p.ID, err)
	}
	return &p, nil
}

// CreatePeriod 建立某年某月的结算期，起止日期按结算日规则自动算出；照抄最近的上一期的按比例的扣除项（税费、范围不是组件的共有
// 成本，不指向已停用账号，见 deductions.go 的 copyable），网易这个月的结算单已经读到了的，按它填上到账（见 statements.go 的自动填）。
// 审计动作是 income.period_created，target 是 "2026-11" 这样的名字，详情是起止日期。
func (s *Service) CreatePeriod(ctx context.Context, year, month int, by *int64) (*Period, error) {
	if year < 2000 || year > 2100 || month < 1 || month > 12 {
		return nil, apperr.BadRequest("bad_period", "年份应在 2000–2100 之间，月份应在 1–12 之间")
	}
	var p *Period
	err := db.Tx(ctx, s.DB, func(tx *sql.Tx) error {
		var err error
		if p, err = s.createPeriodIn(ctx, tx, year, month, by); err != nil {
			return err
		}
		_, err = s.fillIn(ctx, tx, p.Label())
		return err
	})
	if err != nil {
		return nil, mapSQLOverflow(err)
	}
	return p, nil
}

// createPeriodIn 在调用方的事务里建结算期（by 为 nil 是系统建的），照抄上一期的扣除项，记审计。
func (s *Service) createPeriodIn(ctx context.Context, tx *sql.Tx, year, month int, by *int64) (*Period, error) {
	start, end := PeriodRange(year, month)
	now := s.Now().Unix()
	p := &Period{Year: year, Month: month, StartDay: start, EndDay: end, SettlementDay: SettlementDay(year, month), CreatedAt: now}
	res, err := tx.ExecContext(ctx,
		`INSERT INTO periods (year, month, start_day, end_day, settlement_day, created_at, created_by) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		year, month, string(start), string(end), p.SettlementDay, now, nullInt(by))
	if isUniqueViolation(err) {
		return nil, apperr.BadRequest("period_exists", fmt.Sprintf("%04d-%02d 的结算期已存在", year, month))
	}
	if err != nil {
		return nil, err
	}
	p.ID, _ = res.LastInsertId()
	if err := copyDeductions(ctx, tx, p.ID, year, month); err != nil {
		return nil, err
	}
	if err := s.audit(ctx, tx, "income.period_created", p.Label(),
		map[string]any{"start_day": string(start), "end_day": string(end)}); err != nil {
		return nil, err
	}
	return p, nil
}

func (s *Service) GetPeriod(ctx context.Context, id int64) (*Period, error) {
	return getPeriodIn(ctx, s.DB, id)
}

func getPeriodIn(ctx context.Context, q db.Querier, id int64) (*Period, error) {
	p, err := scanPeriod(q.QueryRowContext(ctx, `SELECT `+periodColumns+` FROM periods WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, apperr.NotFound("结算期")
	}
	return p, err
}

func (s *Service) ListPeriods(ctx context.Context) ([]Period, error) {
	return listPeriodsIn(ctx, s.DB)
}

func listPeriodsIn(ctx context.Context, q db.Querier) ([]Period, error) {
	rows, err := q.QueryContext(ctx, `SELECT `+periodColumns+` FROM periods ORDER BY year DESC, month DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Period
	for rows.Next() {
		p, err := scanPeriod(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *p)
	}
	return out, rows.Err()
}

// 结算期的进度。
const (
	StatusPending = "pending" // 还没录入任何到账金额
	StatusPartial = "partial" // 录了一部分，或录了还没计算
	StatusSettled = "settled" // 有流水的账号都已录入到账并计算
)

// AccountRow 是结算期里"账号 × 平台"的一行。
type AccountRow struct {
	AccountID          int64
	AccountLabel       string
	Platform           string
	TotalDiamonds      int64  // 该账号该平台全部组件的净钻石（设了跳过拉取的，库里已有的流水照算）
	RegisteredDiamonds int64  // 其中参与分成的（组件在结算期最后一天有生效的分成比例）
	BankAmountFen      *int64 // 银行实际到账；nil = 还没录入
	DistributableFen   *int64 // 分给成员的部分；nil = 还没计算
	CompanyFen         *int64 // 留在公账的部分
	// CalculatedAt 是计算的时间；算没算过看 Calculated()，不看它是不是 0（库里的计算时间可能恰好是 Unix 0）。
	CalculatedAt int64
	// Unverified：没录到账、这一期按现在的流水一钻都没有，而要拉流水的作品又有拦计算的缺口（没拉全的日子、没裁决的流水
	// 争议）——分不清是真没有流水，还是没拉到（算过的、录了到账的都不会是）。这样的行在，整期就不算结清。
	Unverified bool

	calculated bool // 库里的计算时间不是 NULL
}

// Calculated 报告这一行算过没有：按库里的计算时间是不是 NULL 判断。
func (r AccountRow) Calculated() bool { return r.calculated }

// statusOf 按"账号 × 平台"数出结算期的进度，并合计已录入的到账和已计算部分留在公账的钱：录了到账的看算没算；没录到账、
// 但这一期有流水（净钻石大于 0）的算"缺到账"；没录到账、流水又没拉全的（AccountRow.Unverified）算"待核对"。后两种在，
// 整期就不算结清。
//
// Detail 和 Summaries 用同一个判断，待处理事项（internal/pending）的"录入到账"按同样的口径挑行。合计越界时回答 errOverflow。
func statusOf(rows []AccountRow) (status string, bankTotal, company int64, err error) {
	withBank, uncalculated, missingBank := 0, 0, 0
	var bank, kept checkedSum
	for _, r := range rows {
		if r.BankAmountFen != nil {
			bank.add(*r.BankAmountFen)
			if r.Calculated() && r.CompanyFen != nil {
				kept.add(*r.CompanyFen)
			}
		}
		switch {
		case r.BankAmountFen != nil:
			withBank++
			if !r.Calculated() {
				uncalculated++
			}
		case r.TotalDiamonds > 0 || r.Unverified:
			missingBank++
		}
	}
	if bank.over || kept.over {
		return "", 0, 0, errOverflow()
	}
	switch {
	case withBank == 0:
		status = StatusPending
	case uncalculated > 0 || missingBank > 0:
		status = StatusPartial
	default:
		status = StatusSettled
	}
	return status, bank.v, kept.v, nil
}

// unverifiedCandidate 报告这一行要不要看流水拉全了没有才能定是不是"待核对"（见 AccountRow.Unverified）。
func (r AccountRow) unverifiedCandidate() bool {
	return r.BankAmountFen == nil && !r.Calculated() && r.TotalDiamonds <= 0
}

// MissingBank 报告这一行是不是"缺到账"：这一期有流水（净钻石大于 0）、还没录到账。
func (r AccountRow) MissingBank() bool {
	return r.BankAmountFen == nil && r.TotalDiamonds > 0
}

// RecordRow 是结算期里一个组件在一个平台上的流水和分成（"组件 × 平台"一行，对应一个 listing）。
type RecordRow struct {
	ListingID     int64
	ComponentID   int64
	ComponentName string // 网易侧的作品名
	ItemID        string
	AccountID     int64
	Platform      string
	SkipSync      bool // 设了跳过拉取：不拉、不查缺口，库里已有的流水照常计入
	Totals        flow.Totals
	Shares        []catalog.ShareEntry // 结算期最后一天生效的分成比例（两个平台共用一套）；没设比例时为空
	EarnedFen     *int64               // 这一行分到的金额；所在"账号 × 平台"还没计算或它不参与分成时为 nil
	Frozen        bool                 // 数字来自计算时的定格（而不是当前的实时流水）
	// MissingDays、CoveredThrough 是这一行的流水拉全了没有（见 coverage.go）：已经过去的日子里没拉全的天数；从结算期
	// 第一天起连续拉全到哪一天（今天有一行也算；上架下限之前的日子算拉全了），第一天就没拉全时为空。跳过拉取的、从未上架的
	// 平台不看，为零值。
	MissingDays    int
	CoveredThrough bjtime.Day
	// LiveTotals：所在"账号 × 平台"已经计算时，这一行现在的流水（与定格的 Totals 比，看算过之后有没有变）；
	// 没计算的行 Totals 本来就是实时的，这里为 nil。
	LiveTotals *flow.Totals
	// AllottedFen、ComponentCostFen：所在"账号 × 平台"已经计算时，这一行分到的（扣组件成本之前）和扣的组件成本；
	// EarnedFen 是扣了之后成员应得的合计。没计算、迁移 0020 之前算的为 nil。
	AllottedFen, ComponentCostFen *int64
}

// MemberShare 是一个成员在结算期里的应得合计。
type MemberShare struct {
	MemberID   int64
	MemberName string
	EarnedFen  int64
}

type Detail struct {
	Period       Period
	Status       string
	Accounts     []AccountRow
	Records      []RecordRow
	MemberShares []MemberShare
	BankTotalFen int64 // 已录入的到账合计
	CompanyFen   int64 // 已计算部分留在公账的合计
	// Checks 是各"账号 × 平台"的流水检查（流水拉全了没有、算过之后变了没有，见 coverage.go），与 Accounts 一一对应。
	Checks []FlowCheck
	// Listings 是要检查流水的每个"组件 × 平台"各自拉全了没有，不论它有没有出现在
	// Records 里（算完之后才新增的作品不在 Records 里，但它的缺口在 Checks 里）：页头的拉取情况按它数，与 Checks 同一口径。
	Listings []ListingCheck
	// Unfinished 是结算期里今天和以后的天数（还没过完，流水不可能拉全）；已经结束的结算期为 0。
	Unfinished int
	// Confirm 是现在计算要确认的内容（录了到账的"账号 × 平台"的拦计算的缺口、没裁决的流水争议和版本、关联日、
	// 没到的天数、这一期结束之后没拿到过完整作品列表的）：确认照算时原样带回（CalcOptions.Confirmed）。没有要确认的时为空。
	Confirm Confirmation
	// Extras 是各"账号 × 平台"的到账来源、和结算单的对照、扣除（见 detail_extras.go），与 Accounts 一一对应。
	Extras []RowExtra
	// Deductions 是这一期现在的扣除项；DeductionsChanged：有算过的行定格时的扣除项版本和现在的不一样（计算之后改过）。
	Deductions        PeriodDeductions
	DeductionsChanged bool
	// DeductionsError 是按现在的扣除项预览没算过的行时算不下去的原因（计算时会以同样的错误拒绝）；算得下去时为 nil。
	// DeductionsErrorIndex 是出错的那一项在 Deductions.Items 里的先后（从 0 数起）。
	DeductionsError      *apperr.Error
	DeductionsErrorIndex *int
	// DeductionsApplied 与 Deductions.Items 一一对应：这一项落没落到任何一行上（扣 0 也算）。有算过的行、扣除项在计算之后没改过时
	// 看定格的；别的看按现在的扣除项、现在的流水和比例预览的（预览算不下去时按截到 0 为止的预览）。范围是某个"账号 × 平台"而那一行
	// 没录到账、范围是某个组件而那个组件在要算的行里没有登记了比例的"组件 × 平台"的，不扣、为 false。
	DeductionsApplied []bool
	// DeductionsAmounts 与 Deductions.Items 一一对应：这一项全期扣了多少（各行合计）。口径同 DeductionsApplied：看定格的时是定格的
	// 合计，否则是按现在的扣除项预览的合计；没落上的、按现在的扣除项算不下去（DeductionsError 不为 nil）时为 nil。
	DeductionsAmounts []*int64
	// DeductionsFrozen：这一期算的时候用了扣除项（periodHasFrozenDeductions）。这时改、清一个算过的行的到账，整期算过的行都作废；
	// 没算过的行录到账、按结算单自动填不影响别的行。
	DeductionsFrozen bool
}

// ListingCheck 是结算期里一个要检查流水的"组件 × 平台"拉全了没有（Detail.Listings）。
type ListingCheck struct {
	ListingID   int64
	ComponentID int64
	AccountID   int64
	Platform    string
	Vanished    bool
	// MissingDays、CoveredThrough 同 RecordRow。
	MissingDays    int
	CoveredThrough bjtime.Day
	// Disputed 是这一期里它没裁决的流水争议的天数。
	Disputed int
	// Linked 是这一期里它的关联日（所属那批争议还没裁决完）的天数。
	Linked int
}

// listingInfo 是一个"组件 × 平台"及它所属组件的信息。listing 一定属于某个组件。
type listingInfo struct {
	ID            int64
	ComponentID   int64
	ComponentName string
	ItemID        string // 组件的主 ID
	ListingItemID string // 这个平台上的作品自己的 ID
	AccountID     int64
	Platform      string
	// SkipSync：设了跳过拉取。只影响拉取和缺口检查：库里已有的流水照常计入分母和分配（设跳过之前已经卖出去的钱是真的）。
	SkipSync bool
	Vanished bool // 网易作品列表里已经看不到它（missing_since 不为空）
	// VanishedDay：记成消失的那一天（missing_since 的北京日期）；没消失为空。
	VanishedDay bjtime.Day
	// Sold：库里有过它的订单（某一天 order_count 大于 0）。只对已经消失的查：消失那天及之前的缺口，卖过的要确认才能算。
	Sold bool
	// NeverListed：按从未上架处理（flow.NeverListedUnsoldSQL：从未上架，库里也没有过它的订单）。不拉流水，覆盖检查
	// 不看它。库里有过订单的照常检查；有流水行的金额无论如何照常计入、照常定格——钱不能因为状态说"没上过架"就丢掉。
	NeverListed bool
}

func (s *Service) loadListings(ctx context.Context, q db.Querier) ([]listingInfo, error) {
	// 按账号、平台（手机版在前：'pe' > 'pc'，所以倒序）、组件排。
	rows, err := q.QueryContext(ctx,
		`SELECT l.id, l.component_id, c.name, c.item_id, l.item_id, c.account_id, l.platform, l.skip_sync,
		        l.missing_since, CASE WHEN l.missing_since IS NULL THEN 0 ELSE EXISTS (
		            SELECT 1 FROM flow_daily sold WHERE sold.listing_id = l.id AND sold.order_count > 0) END,
		        `+flow.NeverListedUnsoldSQL("l")+`
		 FROM listings l JOIN components c ON c.id = l.component_id
		 ORDER BY c.account_id, l.platform DESC, l.component_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []listingInfo
	for rows.Next() {
		var l listingInfo
		var missing sql.NullInt64
		if err := rows.Scan(&l.ID, &l.ComponentID, &l.ComponentName, &l.ItemID, &l.ListingItemID, &l.AccountID, &l.Platform,
			&l.SkipSync, &missing, &l.Sold, &l.NeverListed); err != nil {
			return nil, err
		}
		if missing.Valid {
			l.Vanished, l.VanishedDay = true, bjtime.Of(time.Unix(missing.Int64, 0))
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

// checked 报告这个"组件 × 平台"的流水要不要检查拉全了没有：跳过拉取的、从未上架的不查（已经从网易作品列表消失的照查：
// 卖过的、消失那天及之前的缺口拦计算，别的只提醒，见 coverageByKey）。
func (l listingInfo) checked() bool { return !l.SkipSync && !l.NeverListed }

// checkedIDs 是要检查拉全了没有的"组件 × 平台"。
func checkedIDs(listings []listingInfo) []int64 {
	var ids []int64
	for _, l := range listings {
		if l.checked() {
			ids = append(ids, l.ID)
		}
	}
	return ids
}

type accountPlatform struct {
	AccountID int64
	Platform  string
}

type storedAccountRow struct {
	Bank, Total, Registered, Distributable, Company sql.NullInt64
	CalculatedAt                                    sql.NullInt64
	// BankSource、StatementID：到账从哪来（manual / statement）、依据的结算单。
	BankSource  string
	StatementID sql.NullInt64
	// Tax、Cost、ComponentCost、DeductionsRevision：计算时定格的税费、共有成本（不是组件的）、组件成本合计和扣除项的版本；
	// 没算过、迁移 0020 之前算的为空（按 0）。
	Tax, Cost, ComponentCost, DeductionsRevision sql.NullInt64
}

func (s *Service) loadStoredAccountRows(ctx context.Context, q db.Querier, periodID int64) (map[accountPlatform]storedAccountRow, error) {
	rows, err := q.QueryContext(ctx,
		`SELECT pa.account_id, pa.platform, pa.bank_amount_fen, pa.total_diamonds, pa.registered_diamonds, pa.distributable_fen,
		        pa.company_fen, pa.calculated_at, `+storedExtraColumns+`
		 FROM period_accounts pa WHERE pa.period_id = ?`, periodID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[accountPlatform]storedAccountRow)
	for rows.Next() {
		var key accountPlatform
		var r storedAccountRow
		if err := rows.Scan(&key.AccountID, &key.Platform, &r.Bank, &r.Total, &r.Registered, &r.Distributable, &r.Company,
			&r.CalculatedAt, &r.BankSource, &r.StatementID, &r.Tax, &r.Cost, &r.ComponentCost, &r.DeductionsRevision); err != nil {
			return nil, err
		}
		out[key] = r
	}
	return out, rows.Err()
}

// storedExtraColumns 是 period_accounts pa 里到账的来源和定格的扣除（迁移 0020 加的列），顺序同 storedAccountRow。
const storedExtraColumns = `pa.bank_source, pa.bank_statement_id, pa.tax_fen, pa.cost_fen, pa.component_cost_fen, pa.deductions_revision`

func nullablePtr(v sql.NullInt64) *int64 {
	if !v.Valid {
		return nil
	}
	n := v.Int64
	return &n
}

func nullInt(v *int64) sql.NullInt64 {
	if v == nil {
		return sql.NullInt64{}
	}
	return sql.NullInt64{Int64: *v, Valid: true}
}

func isUniqueViolation(err error) bool {
	return err != nil && strings.Contains(err.Error(), "UNIQUE constraint failed")
}

func (s *Service) accountLabels(ctx context.Context, q db.Querier) (map[int64]string, []int64, error) {
	rows, err := q.QueryContext(ctx, `SELECT id, label FROM netease_accounts ORDER BY sort_order, id`)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	labels := make(map[int64]string)
	var order []int64
	for rows.Next() {
		var id int64
		var label string
		if err := rows.Scan(&id, &label); err != nil {
			return nil, nil, err
		}
		labels[id] = label
		order = append(order, id)
	}
	return labels, order, rows.Err()
}

// Detail 汇总一个结算期：各"账号 × 平台"的到账与分成、每个"组件 × 平台"的流水、每个成员的应得。
// 已计算的账号用计算时定格的数字，其余用当前的实时流水。
//
// 各次查询在同一个只读事务里：中途有人计算、改到账、重拉流水，也不会拼出前后对不上的一份。
func (s *Service) Detail(ctx context.Context, periodID int64) (*Detail, error) {
	var d *Detail
	err := s.Read(ctx, func(r *Reader) error {
		var err error
		d, err = r.Detail(ctx, periodID)
		return err
	})
	return d, err
}

func (s *Service) detailIn(ctx context.Context, q db.Querier, periodID int64) (*Detail, error) {
	period, err := getPeriodIn(ctx, q, periodID)
	if err != nil {
		return nil, err
	}
	listings, err := s.loadListings(ctx, q)
	if err != nil {
		return nil, err
	}
	live, err := s.Flow.SumByListing(ctx, q, period.StartDay, period.EndDay)
	if err != nil {
		return nil, err
	}
	shares, err := s.Catalog.AllSharesOn(ctx, q, period.EndDay)
	if err != nil {
		return nil, err
	}
	stored, err := s.loadStoredAccountRows(ctx, q, periodID)
	if err != nil {
		return nil, err
	}
	labels, accountOrder, err := s.accountLabels(ctx, q)
	if err != nil {
		return nil, err
	}
	frozen, err := s.loadFrozenRecords(ctx, q, periodID)
	if err != nil {
		return nil, err
	}
	frozenShares, err := s.loadFrozenShareEntries(ctx, q, periodID)
	if err != nil {
		return nil, err
	}
	today := bjtime.Of(s.Now())
	open, err := loadOpenFacts(ctx, q, period.StartDay, period.EndDay)
	if err != nil {
		return nil, err
	}
	disputes := open.disputes
	covers, err := loadCovers(ctx, q, checkedIDs(listings), period.StartDay, period.EndDay, today, disputes)
	if err != nil {
		return nil, err
	}
	listTimes, err := catalog.CompleteListTimes(ctx, q)
	if err != nil {
		return nil, err
	}

	d := &Detail{Period: *period, Unfinished: unfinishedDays(*period, today)}
	rowIndex := make(map[accountPlatform]*AccountRow)
	ensureRow := func(key accountPlatform) *AccountRow {
		if r, ok := rowIndex[key]; ok {
			return r
		}
		r := &AccountRow{AccountID: key.AccountID, AccountLabel: labels[key.AccountID], Platform: key.Platform}
		if st, ok := stored[key]; ok {
			r.BankAmountFen = nullablePtr(st.Bank)
			if st.CalculatedAt.Valid {
				r.CalculatedAt, r.calculated = st.CalculatedAt.Int64, true
				r.TotalDiamonds, r.RegisteredDiamonds = st.Total.Int64, st.Registered.Int64
				r.DistributableFen, r.CompanyFen = nullablePtr(st.Distributable), nullablePtr(st.Company)
			}
		}
		rowIndex[key] = r
		return r
	}
	// 库里存着、这一期却没有作品对上的账号行也要显示出来。
	for key := range stored {
		ensureRow(key)
	}

	overflow := false
	for _, l := range listings {
		key := accountPlatform{l.AccountID, l.Platform}
		rec := RecordRow{
			ListingID: l.ID, ComponentID: l.ComponentID, ComponentName: l.ComponentName, ItemID: l.ItemID,
			AccountID: l.AccountID, Platform: l.Platform, SkipSync: l.SkipSync,
		}
		if l.checked() {
			c := covers[l.ID]
			rec.MissingDays, rec.CoveredThrough = len(c.missing), c.through
			d.Listings = append(d.Listings, ListingCheck{ListingID: l.ID, ComponentID: l.ComponentID, AccountID: l.AccountID,
				Platform: l.Platform, Vanished: l.Vanished, MissingDays: rec.MissingDays, CoveredThrough: rec.CoveredThrough,
				Disputed: len(disputes[l.ID]), Linked: len(open.links[l.ID])})
		}
		if fr, ok := frozen[l.ID]; ok {
			rec.Totals, rec.EarnedFen, rec.Frozen = fr.Totals, fr.EarnedFen, true
			rec.AllottedFen, rec.ComponentCostFen = fr.AllottedFen, fr.ComponentCostFen
			rec.Shares = frozenShares[l.ID]
			if row := ensureRow(key); row.Calculated() {
				now := live[l.ID] // 设了跳过拉取的，库里的流水照算
				rec.LiveTotals = &now
			}
		} else {
			if l.SkipSync && live[l.ID] == (flow.Totals{}) {
				continue // 跳过拉取、这一期又没有流水的不列
			}
			row := ensureRow(key)
			if row.Calculated() {
				// 所在账号已经计算过，而这一行当时没有被定格：说明它当时没有流水，这里不再用实时数字去改动已结算的结果。
				continue
			}
			rec.Totals = live[l.ID]
			if set := shares[l.ComponentID]; set != nil {
				rec.Shares = set.Entries
			}
			var ok bool
			if row.TotalDiamonds, ok = addInt64(row.TotalDiamonds, rec.Totals.NetDiamonds); !ok {
				overflow = true
			}
			if len(rec.Shares) > 0 && rec.Totals.NetDiamonds > 0 {
				if row.RegisteredDiamonds, ok = addInt64(row.RegisteredDiamonds, rec.Totals.NetDiamonds); !ok {
					overflow = true
				}
			}
		}
		d.Records = append(d.Records, rec)
	}
	if overflow {
		return nil, errOverflow()
	}
	coverage := coverageByKey(listings, covers, open)
	for key, r := range rowIndex {
		if c := coverage[key]; c != nil && c.Blocks() && r.unverifiedCandidate() {
			r.Unverified = true
		}
	}

	orderPos := make(map[int64]int, len(accountOrder))
	for i, id := range accountOrder {
		orderPos[id] = i
	}
	for _, r := range rowIndex {
		d.Accounts = append(d.Accounts, *r)
	}
	// 现在计算要确认的内容：和 calculate 同一个把关（gateOf），同一组要算的"账号 × 平台"。
	d.Confirm = gateOf(*period, calcKeys(stored, orderPos), coverage, listTimes, today).confirmation()
	sort.Slice(d.Accounts, func(i, j int) bool {
		a, b := d.Accounts[i], d.Accounts[j]
		if a.AccountID != b.AccountID {
			return orderPos[a.AccountID] < orderPos[b.AccountID]
		}
		return a.Platform > b.Platform // 手游（pe）排在端游（pc）前面
	})

	if d.Status, d.BankTotalFen, d.CompanyFen, err = statusOf(d.Accounts); err != nil {
		return nil, err
	}

	for _, r := range d.Accounts {
		key := accountPlatform{r.AccountID, r.Platform}
		check := FlowCheck{AccountID: r.AccountID, Platform: r.Platform}
		if c := coverage[key]; c != nil {
			check.Coverage = *c
		}
		check.ItemListAt = listTimes[catalog.AccountPlatform{AccountID: r.AccountID, Platform: r.Platform}]
		check.ItemListAfterEnd = itemListAfterEnd(*period, check.ItemListAt)
		if r.Calculated() {
			if check.Drift, err = driftOf(r, listings, live, frozen); err != nil {
				return nil, err
			}
		}
		d.Checks = append(d.Checks, check)
	}

	if d.MemberShares, err = s.memberShares(ctx, q, periodID, 0); err != nil {
		return nil, err
	}
	if err := s.detailExtras(ctx, q, d, stored, listings, live, shares, frozen, frozenShares, labels); err != nil {
		return nil, err
	}
	return d, nil
}

type frozenRecord struct {
	Totals    flow.Totals
	EarnedFen *int64
	// AllottedFen、ComponentCostFen：计算时这个"组件 × 平台"分到的（扣组件成本之前）和扣的组件成本（迁移 0020 之前算的为 nil）。
	AllottedFen, ComponentCostFen *int64
}

func (s *Service) loadFrozenRecords(ctx context.Context, q db.Querier, periodID int64) (map[int64]frozenRecord, error) {
	rows, err := q.QueryContext(ctx,
		`SELECT listing_id, order_count, refund_count, gross_diamonds, refund_diamonds, net_diamonds, earned_fen, allotted_fen,
		        component_cost_fen
		 FROM period_records WHERE period_id = ?`, periodID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[int64]frozenRecord)
	for rows.Next() {
		var id int64
		var earned, allotted, cost sql.NullInt64
		var fr frozenRecord
		if err := rows.Scan(&id, &fr.Totals.OrderCount, &fr.Totals.RefundCount,
			&fr.Totals.GrossDiamonds, &fr.Totals.RefundDiamonds, &fr.Totals.NetDiamonds, &earned, &allotted, &cost); err != nil {
			return nil, err
		}
		fr.EarnedFen, fr.AllottedFen, fr.ComponentCostFen = nullablePtr(earned), nullablePtr(allotted), nullablePtr(cost)
		out[id] = fr
	}
	return out, rows.Err()
}

// loadFrozenShareEntries 取出计算时保存的"组件 × 平台（listing）→ 成员比例"快照。
func (s *Service) loadFrozenShareEntries(ctx context.Context, q db.Querier, periodID int64) (map[int64][]catalog.ShareEntry, error) {
	rows, err := q.QueryContext(ctx,
		`SELECT ps.listing_id, ps.member_id, m.name, ps.ratio_bps
		 FROM period_shares ps JOIN members m ON m.id = ps.member_id
		 WHERE ps.period_id = ? AND ps.listing_id IS NOT NULL AND ps.ratio_bps IS NOT NULL
		 ORDER BY ps.listing_id, ps.member_id`, periodID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[int64][]catalog.ShareEntry)
	for rows.Next() {
		var listingID int64
		var e catalog.ShareEntry
		if err := rows.Scan(&listingID, &e.MemberID, &e.MemberName, &e.RatioBps); err != nil {
			return nil, err
		}
		out[listingID] = append(out[listingID], e)
	}
	return out, rows.Err()
}

// memberShares 返回结算期内各成员的应得合计；memberID 非 0 时只返回这一位。
func (s *Service) memberShares(ctx context.Context, q db.Querier, periodID, memberID int64) ([]MemberShare, error) {
	query := `SELECT ps.member_id, m.name, SUM(ps.earned_fen)
	          FROM period_shares ps JOIN members m ON m.id = ps.member_id
	          WHERE ps.period_id = ?`
	args := []any{periodID}
	if memberID != 0 {
		query += ` AND ps.member_id = ?`
		args = append(args, memberID)
	}
	query += ` GROUP BY ps.member_id, m.name ORDER BY ps.member_id`
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []MemberShare
	for rows.Next() {
		var m MemberShare
		if err := rows.Scan(&m.MemberID, &m.MemberName, &m.EarnedFen); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// MemberSharesFor 返回某位成员在一个结算期里的应得（给只能看自己账的人用）。
func (s *Service) MemberSharesFor(ctx context.Context, periodID, memberID int64) ([]MemberShare, error) {
	return s.memberShares(ctx, s.DB, periodID, memberID)
}

func mustExist(ctx context.Context, q db.Querier, what, query string, args ...any) error {
	var one int
	err := q.QueryRowContext(ctx, query, args...).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return apperr.NotFound(what)
	}
	return err
}

// clearCalculation 删掉某账号某平台在这个结算期里已定格的记录、应得和扣除。
func clearCalculation(ctx context.Context, tx *sql.Tx, periodID, accountID int64, platform string) error {
	if _, err := tx.ExecContext(ctx,
		`DELETE FROM period_shares WHERE period_id = ? AND account_id = ? AND platform = ?`,
		periodID, accountID, platform); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx,
		`DELETE FROM period_deduction_amounts WHERE period_id = ? AND account_id = ? AND platform = ?`,
		periodID, accountID, platform); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx,
		`DELETE FROM period_records WHERE period_id = ? AND listing_id IN (
		     SELECT l.id FROM listings l JOIN components c ON c.id = l.component_id
		     WHERE c.account_id = ? AND l.platform = ?)`,
		periodID, accountID, platform)
	return err
}

// CalcResult 是一次计算的摘要，用于界面提示和审计。
type CalcResult struct {
	Rows             int   // 计算了几个"账号 × 平台"
	DistributableFen int64 // 分给成员的合计
	CompanyFen       int64 // 留在公账的合计
	ByMember         map[int64]int64
	// Incomplete 是有拦计算的缺口、没裁决的流水争议或关联日、确认后照算的"账号 × 平台"（只有 CalcOptions.AcceptIncomplete 时才会有）。
	Incomplete []RowCoverage
	// 流水没裁决的争议（Coverage.Disputes）、已经消失又卖过的作品在消失那天及之前的缺口、关联日也在这里（拦计算的都算）。
	// Vanished 是有只提醒的缺口（已经从网易作品列表消失、没卖过的；卖过的、消失那天以后的）的"账号 × 平台"：不拦计算。
	Vanished []RowCoverage
	// ItemListUnverified 是这一期结束之后一次完整的作品列表都没拿到过、确认后照算的"账号 × 平台"（只有
	// CalcOptions.AcceptIncomplete 时才会有）。
	ItemListUnverified []ItemListCheck
	// Unfinished：这一期还没结束、确认后照算时，还有几天没到；否则为 0。
	Unfinished int
}

// ItemListCheck 是一个"账号 × 平台"最近一次拿到完整作品列表的时刻（0 = 没拿到过）。
type ItemListCheck struct {
	AccountID  int64
	Platform   string
	CompleteAt int64
}

// calcKeys 是要算的"账号 × 平台"：录了到账的。按账号在平台里的顺序（orderPos）、手机版在前。
func calcKeys(stored map[accountPlatform]storedAccountRow, orderPos map[int64]int) []accountPlatform {
	var keys []accountPlatform
	for key, st := range stored {
		if st.Bank.Valid {
			keys = append(keys, key)
		}
	}
	sort.Slice(keys, func(i, j int) bool {
		if a, b := orderPos[keys[i].AccountID], orderPos[keys[j].AccountID]; a != b {
			return a < b
		}
		return keys[i].Platform > keys[j].Platform
	})
	return keys
}

// itemListAfterEnd 报告 at（最近一次拿到完整作品列表的时刻）是不是在结算期 p 结束（结算日的次日零点，北京时间）之后。
func itemListAfterEnd(p Period, at int64) bool {
	return at != 0 && at >= p.EndDay.AddDays(1).Start().Unix()
}

// Calculate 等同于 CalculateWith(ctx, periodID, CalcOptions{By: by})：流水没拉全、这一期还没结束时拒绝计算。
func (s *Service) Calculate(ctx context.Context, periodID int64, by *int64) (*CalcResult, error) {
	return s.CalculateWith(ctx, periodID, CalcOptions{By: by})
}

// CalculateWith 对所有已录入到账金额的"账号 × 平台"计算分成，并把当时的流水和比例定格下来。
// 比例取结算期最后一天生效的那一组。可以重复执行：每次都按当前流水重新定格。一行到账都没录的回答 400 no_bank_amount。
//
// 计算前把关（见 coverage.go），按顺序：
//
//   - 要算的"账号 × 平台"里，要拉流水的"组件 × 平台"在结算期里已经过去的日子有没拉全的，或者这一期有没裁决的流水争议
//     （flow_disputes，不论设没设跳过拉取），回答 409 flow_incomplete，说明里列出组件、平台和日子。跳过拉取的、从未上架的
//     不查缺口，上架下限之前的日子不看（flow.ListingStarts）；已经从网易作品列表消失的，卖过的（库里有过它的订单）在消失
//     那天及之前的缺口照样拦，别的只在结果里提醒（Vanished）；这一期里的关联日（所属那批争议还没裁决完）也拦；
//   - 结算期结束之后，要算的"账号 × 平台"一次完整的作品列表都没拿到过（catalog.CompleteListTimes：可能有没发现的作品），
//     回答 409 item_list_unverified；
//   - 这一期还没结束（今天和以后的日子流水还没有；不管要算的行下面有没有在拉的作品）的，回答 409 period_not_ended。
//
// opt.AcceptIncomplete 为真时照算，缺了什么写进审计（全部明细，不截断）；照算时一律记下还剩几天（CalcResult.Unfinished）。
// opt.Confirmed 不为 nil 时先和此刻的待确认内容（Detail.Confirm 的同一个把关）比较，此刻有要确认的而对不上时回答 409
// confirm_stale（*ConfirmStaleError），什么都不写。
//
// 设了跳过拉取的平台，库里已有的流水照常计入分母和分配（跳过只影响拉取和缺口检查）。从未上架的"组件 × 平台"万一有流水
// （按定义不该有），照常计入、照常定格。钻石、金额的合计越界时整笔拒绝（422 amount_overflow），什么都不写。
//
// 审计动作是 income.calculated，target 是结算期 ID，详情是这次计算的合计和各成员的应得；
// 照算时另有 incomplete（缺的"账号 × 平台"、组件和日子、流水争议）、item_list_unverified（结算期结束之后没拿到过完整
// 作品列表的"账号 × 平台"）、unfinished_days（还没到的天数），有只提醒的缺口的另有 vanished。扣了扣除项的另有 deductions（各
// "账号 × 平台"的税费、共有成本、组件成本）。这次算的行里有原来算过的（重新计算）另有 previous_members（这些行原来各成员的应得）、
// member_changes（这些行前后的差）；同时有没有前值的行（没算过、被作废过）的，它们列在 previous_missing，不按 0 算差。
func (s *Service) CalculateWith(ctx context.Context, periodID int64, opt CalcOptions) (*CalcResult, error) {
	res, err := s.calculate(ctx, periodID, opt)
	return res, mapSQLOverflow(err)
}

func (s *Service) calculate(ctx context.Context, periodID int64, opt CalcOptions) (*CalcResult, error) {
	period, err := s.GetPeriod(ctx, periodID)
	if err != nil {
		return nil, err
	}
	by := opt.By
	result := &CalcResult{ByMember: make(map[int64]int64)}
	now := s.Now().Unix()
	today := bjtime.Of(s.Now())
	err = db.Tx(ctx, s.DB, func(tx *sql.Tx) error {
		stored, err := s.loadStoredAccountRows(ctx, tx, periodID)
		if err != nil {
			return err
		}
		listings, err := s.loadListings(ctx, tx)
		if err != nil {
			return err
		}
		live, err := s.Flow.SumByListing(ctx, tx, period.StartDay, period.EndDay)
		if err != nil {
			return err
		}
		shares, err := s.Catalog.AllSharesOn(ctx, tx, period.EndDay)
		if err != nil {
			return err
		}
		labels, accountOrder, err := s.accountLabels(ctx, tx)
		if err != nil {
			return err
		}
		byKey := make(map[accountPlatform][]listingInfo)
		for _, l := range listings { // 设了跳过拉取的也在：库里已有的流水照算
			key := accountPlatform{l.AccountID, l.Platform}
			byKey[key] = append(byKey[key], l)
		}

		// 要算的"账号 × 平台"：录了到账的。按账号在平台里的顺序、手机版在前。没有要算的，请人先录到账。
		orderPos := make(map[int64]int, len(accountOrder))
		for i, id := range accountOrder {
			orderPos[id] = i
		}
		keys := calcKeys(stored, orderPos)
		if len(keys) == 0 {
			return apperr.BadRequest("no_bank_amount", "请先录入到账金额")
		}

		open, err := loadOpenFacts(ctx, tx, period.StartDay, period.EndDay)
		if err != nil {
			return err
		}
		covers, err := loadCovers(ctx, tx, checkedIDs(listings), period.StartDay, period.EndDay, today, open.disputes)
		if err != nil {
			return err
		}
		listTimes, err := catalog.CompleteListTimes(ctx, tx)
		if err != nil {
			return err
		}
		g := gateOf(*period, keys, coverageByKey(listings, covers, open), listTimes, today)
		result.Incomplete, result.Vanished, result.ItemListUnverified = g.incomplete, g.vanished, g.itemLists
		// 这一期结没结束是单独的事实：要算的"账号 × 平台"下有没有在拉的作品都一样，没结束就要确认（见 errPeriodNotEnded）。
		unfinished := g.unfinished
		notEnded := unfinished > 0
		// 确认照算：此刻有要确认的，就要和确认的人看到的一样（见 CalcOptions.Confirmed）。
		if current := g.confirmation(); opt.AcceptIncomplete && opt.Confirmed != nil && !current.Empty() && !current.Equal(*opt.Confirmed) {
			return errConfirmStale(current)
		}
		if !opt.AcceptIncomplete {
			if len(result.Incomplete) > 0 {
				return errFlowIncomplete(result.Incomplete, labels, len(result.ItemListUnverified), unfinished)
			}
			if notEnded {
				return errPeriodNotEnded(*period, unfinished)
			}
			if len(result.ItemListUnverified) > 0 {
				return errItemListUnverified(result.ItemListUnverified, labels)
			}
		}
		if notEnded {
			result.Unfinished = unfinished
		}

		// 扣除项：先扣税费、共有成本，A2 照原来的规则分，再扣组件成本（Settle）。没有扣除项时就是原来的算法。
		pd, err := loadDeductions(ctx, tx, periodID)
		if err != nil {
			return err
		}
		componentOf := make(map[int64]int64, len(listings))
		componentNames := make(map[int64]string)
		for _, l := range listings {
			componentOf[l.ID] = l.ComponentID
			componentNames[l.ComponentID] = l.ComponentName
		}
		settleRows := make([]SettleRow, len(keys))
		for i, key := range keys {
			// 已登记 = 组件在结算期最后一天有生效的比例（两个平台共用这一套）；没有的，它这部分留在公账。
			total, items := itemsOf(byKey[key], live, shares)
			if total.over {
				return errOverflow() // 整笔不算：这一行和别的行都不写
			}
			settleRows[i] = SettleRow{AccountID: key.AccountID, Platform: key.Platform, BankFen: stored[key].Bank.Int64,
				TotalDiamonds: total.v, Items: items}
		}
		settled, err := Settle(settleRows, pd.Items, SettleOptions{ComponentOf: componentOf})
		var de *DeductionError
		if errors.As(err, &de) {
			return &ItemError{Err: deductionAPIError(de, labels, componentNames), Index: de.Position}
		}
		if err != nil {
			return err
		}
		// 重新计算：记下原来算过的行各成员的应得，审计里给出这些行前后的差。没有前值的行（没算过、被作废过）不按 0 算差，另列出来。
		var prevKeys []accountPlatform
		var missing []map[string]any
		for _, key := range keys {
			if stored[key].CalculatedAt.Valid {
				prevKeys = append(prevKeys, key)
			} else {
				missing = append(missing, map[string]any{"account_id": key.AccountID, "platform": key.Platform})
			}
		}
		recalculated := len(prevKeys) > 0
		var previous map[int64]int64
		after := map[int64]int64{} // 原来算过的行现在各成员的应得
		if recalculated {
			if previous, err = earnedOfRows(ctx, tx, periodID, prevKeys); err != nil {
				return err
			}
		}
		if err := writeDeductions(ctx, tx, "period_deduction_snapshot", periodID, pd.Items); err != nil {
			return err
		}
		var deductionRows []map[string]any
		for i, key := range keys {
			sr := settled.Rows[i]
			dist := sr.Dist
			result.Rows++
			if err := clearCalculation(ctx, tx, periodID, key.AccountID, key.Platform); err != nil {
				return err
			}
			earnedByListing := ByListing(dist.Shares)

			for _, l := range byKey[key] {
				t := live[l.ID]
				_, participates := earnedByListing[l.ID]
				if t == (flow.Totals{}) && !participates {
					continue // 没有流水的不必定格
				}
				var earned, allotted, cost sql.NullInt64
				if participates {
					earned = sql.NullInt64{Int64: earnedByListing[l.ID], Valid: true}
					allotted = sql.NullInt64{Int64: sr.Allotted[l.ID], Valid: true}
					if c := sr.ComponentCosts[l.ID]; c > 0 {
						cost = sql.NullInt64{Int64: c, Valid: true}
					}
				}
				if _, err := tx.ExecContext(ctx,
					`INSERT INTO period_records (period_id, listing_id, order_count, refund_count,
					                             gross_diamonds, refund_diamonds, net_diamonds, earned_fen, allotted_fen, component_cost_fen)
					 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
					periodID, l.ID, t.OrderCount, t.RefundCount,
					t.GrossDiamonds, t.RefundDiamonds, t.NetDiamonds, earned, allotted, cost); err != nil {
					return err
				}
			}
			for _, sh := range dist.Shares {
				if _, err := tx.ExecContext(ctx,
					`INSERT INTO period_shares (period_id, member_id, account_id, platform, listing_id, component_id, ratio_bps, earned_fen)
					 VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
					periodID, sh.MemberID, key.AccountID, key.Platform, sh.ListingID,
					componentOf[sh.ListingID], sh.Bps, sh.Fen); err != nil {
					return err
				}
				var ok bool
				if result.ByMember[sh.MemberID], ok = addInt64(result.ByMember[sh.MemberID], sh.Fen); !ok {
					return errOverflow()
				}
				if stored[key].CalculatedAt.Valid {
					after[sh.MemberID] += sh.Fen // 不会越界：不超过上面的合计
				}
			}
			if _, err := tx.ExecContext(ctx,
				`UPDATE period_accounts SET total_diamonds = ?, registered_diamonds = ?, distributable_fen = ?, company_fen = ?,
				        calculated_at = ?, calculated_by = ?, tax_fen = ?, cost_fen = ?, component_cost_fen = ?, deductions_revision = ?
				 WHERE period_id = ? AND account_id = ? AND platform = ?`,
				settleRows[i].TotalDiamonds, dist.RegisteredDiamonds, dist.DistributableFen, dist.CompanyFen, now, nullInt(by),
				sr.TaxFen, sr.CostFen, sr.ComponentCostFen, pd.Revision, periodID, key.AccountID, key.Platform); err != nil {
				return err
			}
			for _, a := range sr.Amounts {
				if _, err := tx.ExecContext(ctx, `INSERT INTO period_deduction_amounts (period_id, position, account_id, platform, listing_id,
					amount_fen) VALUES (?, ?, ?, ?, ?, ?)`, periodID, a.Position, key.AccountID, key.Platform, a.ListingID, a.AmountFen); err != nil {
					return err
				}
			}
			if len(sr.Amounts) > 0 {
				deductionRows = append(deductionRows, map[string]any{"account_id": key.AccountID, "platform": key.Platform,
					"bank_fen": sr.BankFen, "tax_fen": sr.TaxFen, "cost_fen": sr.CostFen, "component_cost_fen": sr.ComponentCostFen})
			}
			var ok1, ok2 bool
			result.DistributableFen, ok1 = addInt64(result.DistributableFen, dist.DistributableFen)
			result.CompanyFen, ok2 = addInt64(result.CompanyFen, dist.CompanyFen)
			if !ok1 || !ok2 {
				return errOverflow()
			}
		}
		detail := map[string]any{
			"period": period.Label(), "rows": result.Rows,
			"distributable_fen": result.DistributableFen, "company_fen": result.CompanyFen,
			"members": membersDetail(result.ByMember),
		}
		if len(result.Incomplete) > 0 {
			detail["incomplete"] = coverageDetail(result.Incomplete, false) // 确认照算：缺了什么、哪几天有争议
		}
		if len(result.ItemListUnverified) > 0 {
			var items []map[string]any
			for _, c := range result.ItemListUnverified {
				items = append(items, map[string]any{"account_id": c.AccountID, "platform": c.Platform, "complete_at": c.CompleteAt})
			}
			detail["item_list_unverified"] = items
		}
		if result.Unfinished > 0 {
			detail["unfinished_days"] = result.Unfinished
		}
		if len(result.Vanished) > 0 {
			detail["vanished"] = coverageDetail(result.Vanished, true)
		}
		if len(deductionRows) > 0 {
			detail["deductions"] = deductionRows // 各"账号 × 平台"的税费、共有成本、组件成本
		}
		if recalculated {
			// 重新计算：原来算过的行原来各成员的应得和这些行前后的差（谁多了、谁少了）；previous_missing 是这次算的行里没有前值的。
			detail["previous_members"] = membersDetail(previous)
			detail["member_changes"] = memberChanges(previous, after)
			if len(missing) > 0 {
				detail["previous_missing"] = missing
			}
		}
		return s.audit(ctx, tx, "income.calculated", periodTarget(periodID), detail)
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

// SetNotes 修改结算期的备注。审计动作是 income.period_notes_set，target 是结算期 ID，详情是新的备注。
// 和现在的备注一样时什么都不写，不记审计。
func (s *Service) SetNotes(ctx context.Context, periodID int64, notes string) error {
	if len([]rune(notes)) > 500 {
		return apperr.BadRequest("bad_notes", "备注不能超过 500 个字符")
	}
	return db.Tx(ctx, s.DB, func(tx *sql.Tx) error {
		var current string
		err := tx.QueryRowContext(ctx, `SELECT COALESCE(notes, '') FROM periods WHERE id = ?`, periodID).Scan(&current)
		if errors.Is(err, sql.ErrNoRows) {
			return apperr.NotFound("结算期")
		}
		if err != nil {
			return err
		}
		if current == notes {
			return nil // 和现在的一样
		}
		if _, err := tx.ExecContext(ctx, `UPDATE periods SET notes = NULLIF(?, '') WHERE id = ?`, notes, periodID); err != nil {
			return err
		}
		label, err := periodLabelIn(ctx, tx, periodID)
		if err != nil {
			return err
		}
		return s.audit(ctx, tx, "income.period_notes_set", periodTarget(periodID), map[string]any{"period": label, "notes": notes})
	})
}
