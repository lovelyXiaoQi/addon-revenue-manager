package catalog

import (
	"context"
	"strconv"

	"arris/internal/db"
)

// AuditFunc 记一行审计日志。实现由 HTTP 层提供（internal/api 的 AuditHook），操作人、来源和时间由它决定，
// 本包不依赖 internal/audit。
//
// 由人发起的写操作（成员、组件设置、分成比例）在自己的事务里、写成功之后调用它恰好一次，q 就是这个事务：
// 审计行和它记录的修改一起提交、一起回滚；它返回错误时整个操作失败，什么都不改。
// 镜像作品列表这类系统自己做的事不调用它。
//
// action 形如 items.updated；target 是操作对象（成员名称、组件 ID）；detail 是能转成 JSON 的"改了什么"。
type AuditFunc func(ctx context.Context, q db.Querier, action, target string, detail any) error

// audit 调用审计回调；没设置回调时什么都不做。
func (s *Store) audit(ctx context.Context, q db.Querier, action, target string, detail any) error {
	if s.Audit == nil {
		return nil
	}
	return s.Audit(ctx, q, action, target, detail)
}

// componentTarget 是组件相关审计的操作对象：组件 ID（作品名可能为空，不同账号下还可能重名）。
func componentTarget(id int64) string { return strconv.FormatInt(id, 10) }

// ratioDetail 是审计详情里的一位成员的比例。
func ratioDetail(memberID int64, bps int) map[string]any {
	return map[string]any{"member_id": memberID, "ratio_bps": bps}
}
