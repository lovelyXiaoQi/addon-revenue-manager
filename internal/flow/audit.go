package flow

import (
	"context"

	"arris/internal/db"
)

// AuditFunc 记一行审计日志。实现由 HTTP 层提供（internal/api 的 AuditHook），操作人、来源和时间由它决定，
// 本包不依赖 internal/audit。
//
// 由人发起的写操作（修改拉取设置）在自己的事务里、写成功之后调用它恰好一次，q 就是这个事务：
// 审计行和它记录的修改一起提交、一起回滚；它返回错误时整个操作失败，什么都不改。
// 系统自己做的事（定时拉取写入流水、拉取状态、拉取运行记录、回补日期）不调用它。
//
// action 形如 sync.settings_updated；target 是操作对象，可以为空；detail 是能转成 JSON 的"改了什么"。
type AuditFunc func(ctx context.Context, q db.Querier, action, target string, detail any) error

// audit 调用审计回调；没设置回调时什么都不做。
func (s *Store) audit(ctx context.Context, q db.Querier, action, target string, detail any) error {
	if s.Audit == nil {
		return nil
	}
	return s.Audit(ctx, q, action, target, detail)
}

// settingsChanges 列出 next 相对 prev 改了的字段（键与存储用的 JSON 字段名相同，值是新的值），给审计详情用。
func settingsChanges(prev, next Settings) map[string]any {
	out := map[string]any{}
	if prev.Enabled != next.Enabled {
		out["enabled"] = next.Enabled
	}
	if prev.DefaultIntervalMinutes != next.DefaultIntervalMinutes {
		out["default_interval_minutes"] = next.DefaultIntervalMinutes
	}
	if prev.BackfillDays != next.BackfillDays {
		out["backfill_days"] = next.BackfillDays
	}
	if prev.BackfillHour != next.BackfillHour {
		out["backfill_hour"] = next.BackfillHour
	}
	if prev.ListingsRefreshMinutes != next.ListingsRefreshMinutes {
		out["listings_refresh_minutes"] = next.ListingsRefreshMinutes
	}
	return out
}
