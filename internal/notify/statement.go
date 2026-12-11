package notify

import (
	"context"

	"arris/internal/db"
	"arris/internal/statements"
)

// StatementEvent 交给结算单的后台读取（statements.Store.Notify）：在它存新结算单的同一个事务 q 里记下一件"网易出了新的结算单"
// 的事（单次的事，同"发现新作品"：等 Gather、两条之间隔 Cooldown，同一轮的几张合成一条）。只带账号、平台、月份，不带任何金额。
func (s *Service) StatementEvent(ctx context.Context, q db.Querier, e statements.Event) error {
	it := Item{AccountID: e.AccountID, AccountLabel: e.AccountLabel, Platform: e.Platform, PeriodLabel: e.Month}
	return putOccurrence(ctx, q, KindStatementNew, e.StatementID, it, s.now().Unix())
}
