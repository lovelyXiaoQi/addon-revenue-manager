package notify

import (
	"context"
	"strings"

	"arris/internal/db"
)

// noteRetired 是不再往外发的种类（spec.retired）排着没发的送达记录收掉时写的说明。
const noteRetired = "这种通知已不再发送"

// retireLeftovers 收掉不再往外发的种类（spec.retired）升级前留下的东西：notify_conditions 里记着的（状态型的事、还没发的单次的事）
// 删掉——不发、不发恢复、不进每日汇总；已经写成通知、还没发出去的送达记录（等着发的 pending、QQ 存着的 held）记成过期、写明原因。
// 正被一条 QQ 回复占着的、结果待核的不动：它们已经在路上，结果由回复、人的核实说了算。通知本身留着，历史照旧看得到。
//
// 服务启动时（Start）先做一次，之后每一轮对照（apply）、每一次发送前（dispatchDue）都再做一次：没有东西可收时只是两条落空的语句。
func retireLeftovers(ctx context.Context, q db.Querier) error {
	kinds := retiredKinds()
	if len(kinds) == 0 {
		return nil
	}
	args := make([]any, len(kinds))
	for i, k := range kinds {
		args[i] = k
	}
	marks := strings.TrimSuffix(strings.Repeat("?, ", len(kinds)), ", ")
	if _, err := q.ExecContext(ctx, `DELETE FROM notify_conditions WHERE kind IN (`+marks+`)`, args...); err != nil {
		return err
	}
	_, err := q.ExecContext(ctx, `UPDATE notify_deliveries SET status = 'expired', note = ?
		WHERE status IN ('pending', 'held') AND qq_reply_id IS NULL AND needs_review = 0
		  AND notification_id IN (SELECT id FROM notifications WHERE kind IN (`+marks+`))`, append([]any{noteRetired}, args...)...)
	return err
}
