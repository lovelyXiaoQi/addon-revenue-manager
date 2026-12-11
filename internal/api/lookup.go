package api

import (
	"context"
	"strconv"

	"arris/internal/accounts"
	"arris/internal/audit"
	"arris/internal/db"
)

// 拼响应时要用的两样别处的数据：
//
//   - 网易账号的名字、顺序、脱敏邮箱、是否停用：取自账号管理器的 List（一次查询，只有安全视图）。
//   - 结算期的"本期记录"要按"这个结算期"读审计表：交给 audit.RelatedTo（"几种动作 + 对象"的组合，一次查询，
//     带操作人现在的显示名）。

// accountDirectory 是网易账号在拼响应时要用的信息，键都是账号 id。没有凭据，只有安全视图里的东西。
type accountDirectory struct {
	labels   map[int64]string // 平台里的名字，如"账号 1"
	order    map[int64]int    // 平台里的排列顺序（按排序号、id）
	emails   map[int64]string // 脱敏的登录邮箱；没用邮箱登录过的为空串
	inactive map[int64]bool   // 停用了的：不再定时拉取，它下面的拉取状态不再变化
}

func (s *Server) accountDirectory(ctx context.Context) (*accountDirectory, error) {
	list, err := s.deps.Accounts.List(ctx)
	if err != nil {
		return nil, err
	}
	return directoryOf(list), nil
}

// accountDirectoryIn 同 accountDirectory，在 q（例如一个回答的只读事务）里读。
func (s *Server) accountDirectoryIn(ctx context.Context, q db.Querier) (*accountDirectory, error) {
	list, err := s.deps.Accounts.ListIn(ctx, q)
	if err != nil {
		return nil, err
	}
	return directoryOf(list), nil
}

func directoryOf(list []accounts.Account) *accountDirectory {
	d := &accountDirectory{labels: map[int64]string{}, order: map[int64]int{}, emails: map[int64]string{}, inactive: map[int64]bool{}}
	for i, a := range list {
		d.labels[a.ID] = a.Label
		d.order[a.ID] = i
		d.emails[a.ID] = a.EmailMasked
		if !a.IsActive {
			d.inactive[a.ID] = true
		}
	}
	return d
}

// periodAuditRow 是审计表里关于某个结算期的一行。
type periodAuditRow struct {
	ID          int64
	At          int64
	Action      string
	Detail      string // JSON；没有详情时为空串
	UserID      *int64
	Username    string
	DisplayName string // 操作人现在的显示名；账号已删除时为空串
	UserDeleted bool   // 操作人的账号已删除（迁移 0027 之后删的）
}

// 结算期的审计动作（ledger 写的）。新建结算期的审计对象是 "2026-11" 这样的名字，其余是结算期 ID。
// "重新拉取这一期"（actionSyncPeriod，这一层写的）的对象也是结算期 ID。
const (
	actionPeriodCreated = "income.period_created"
	actionBankSet       = "income.bank_amounts_set"
	actionCalculated    = "income.calculated"
	actionNotesSet      = "income.period_notes_set"
)

// periodAuditRows 返回结算期 periodID（名字是 label）的审计记录，新的在前（按记录时间、id），最多 limit 条。
func (s *Server) periodAuditRows(ctx context.Context, periodID int64, label string, limit int) ([]periodAuditRow, error) {
	items, err := audit.RelatedTo(ctx, s.deps.Ledger.DB, []audit.Match{
		{Actions: []string{actionBankSet, actionCalculated, actionNotesSet, actionSyncPeriod}, Target: strconv.FormatInt(periodID, 10)},
		{Actions: []string{actionPeriodCreated}, Target: label},
	}, limit)
	if err != nil {
		return nil, err
	}
	out := make([]periodAuditRow, 0, len(items))
	for _, it := range items {
		r := periodAuditRow{ID: it.ID, At: it.CreatedAt, Action: it.Action, UserID: it.UserID, DisplayName: it.DisplayName,
			UserDeleted: it.UserDeleted}
		if it.Detail != nil {
			r.Detail = *it.Detail
		}
		if it.Username != nil {
			r.Username = *it.Username
		}
		out = append(out, r)
	}
	return out, nil
}
