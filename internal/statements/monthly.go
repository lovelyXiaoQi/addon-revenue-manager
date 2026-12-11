package statements

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strconv"
	"time"

	"arris/internal/bjtime"
	"arris/internal/db"
)

// 每月等上个月的结算单（负责人 2026-12-10 定："到 10 号之后，每分钟读取，网易出现结算单后进行提醒"）：按"账号 × 平台"看，北京
// 时间每月 HuntFromDay 日 0 点起，这个"账号 × 平台"还在等（hunting）时，每一轮定时任务（一分钟一轮）都读一次；等到了就回到平常的
// MaxAge。读到时照常发"新结算单"的通知、按它填到账（同平常的读）。等到了是下面任一条：
//
//   - 库里出现了这个"账号 × 平台"月份是上个月的结算单；
//   - 在等的时候，网易列出的张数（含解析不了而跳过的）比上一次读的时候多了（r25 C1）：解析不了的、月份写成别的月的，库里不会有
//     上个月那一行，只认它会一直每分钟读到 15 日。这种停下来的记在设置表里（huntStoppedKey，只记这个月的），记一行 WARN，跳过的
//     张数照常在结算单读取情况（netease_statement_reads.skipped，页面上的"跳过"）里看得到。
//
// 几条保险（主会话加的，负责人可以改）：
//
//   - 最多到当月 HuntUntilDay 日 24 点：过了还没出现就回到 MaxAge，防止某个平台当月根本没有结算单时一直每分钟读；
//   - 读失败照常退避（RetryBase 起加倍），不每分钟撞一个出错的接口；账号不可用、正忙时照常跳过（定时任务那边的规矩），等的读在
//     账号管理器里最多排 HuntQueueLimit（StatementsQueueLimit），等不到这一轮就不读，不拖住这一轮后面的拉取；
//   - 这个"账号 × 平台"近 3 个月（上上个月、再往前两个月）一张结算单都没出过的不等（没有可等的，同样防止每分钟白读；r25 C1）。
//
// 没有变化的读不写审计、不记 INFO 日志（存结算单只在金额变了时记审计；读成功不记日志），只更新 netease_statement_reads；这些读
// 不标前台，在账号管理器里按后台排队，不抢人点的操作。
const (
	// HuntFromDay、HuntUntilDay：每月从哪天 0 点起、到哪天 24 点止等上个月的结算单（北京时间，含两端）。
	HuntFromDay  = 10
	HuntUntilDay = 15
	// HuntEvery：等的时候多久读一次。
	HuntEvery = time.Minute
	// HuntQueueLimit：等的那种读在账号管理器里最多排队多久（平常 6 小时一次的读是 flow.DefaultQueueLimit）。每分钟都读，碰上账号
	// 正忙时排满 90 秒会把这一轮后面的流水拉取拖住；等不到就这一轮不读，下一分钟再来。
	HuntQueueLimit = 10 * time.Second
	// huntLookback：前几个月出过结算单才等（上上个月往前数 huntLookback 个月，含上上个月）。
	huntLookback = 3
	// huntMinGap：离上次读成功至少隔这么久才算到时候。定时任务一分钟一轮，上一轮读完的时刻比这一轮开始晚几秒，按整 HuntEvery
	// 比就成了两分钟一次；按一半比，每一轮都读、同一分钟里不读两次。
	huntMinGap = HuntEvery / 2
	// huntStoppedKey：设置表里记"这个月因为列出的张数多了而不再等"的"账号 × 平台"（{"1/pe": "2026-11"}，只留在等的那个月的）。
	huntStoppedKey = "statements.hunt_stopped"
)

// huntMonth 是 now 这一刻在等哪个月的结算单（"2026-11"）：北京时间每月 HuntFromDay 日 0 点到 HuntUntilDay 日 24 点之间是上个月，
// 别的时候为空串。
func huntMonth(now time.Time) string {
	t := now.In(bjtime.Zone)
	if d := t.Day(); d < HuntFromDay || d > HuntUntilDay {
		return ""
	}
	return time.Date(t.Year(), t.Month()-1, 1, 0, 0, 0, 0, bjtime.Zone).Format("2006-01")
}

// recentMonths 是等 month 时看"近来出过"的那几个月：month 之前的 huntLookback 个月（等 2026-11 时是 2026-08 到 2026-10）。
func recentMonths(month string) []string {
	t, err := time.ParseInLocation("2006-01", month, bjtime.Zone)
	if err != nil {
		return nil
	}
	out := make([]string, 0, huntLookback)
	for i := 1; i <= huntLookback; i++ {
		out = append(out, t.AddDate(0, -i, 0).Format("2006-01"))
	}
	return out
}

// hunting 报告"账号 × 平台"此刻在等上个月的结算单（见文件开头）：在等的日子里，库里还没有那个月的，近 3 个月出过结算单，这个月也
// 没有因为列出的张数多了而停下来。
func hunting(ctx context.Context, q db.Querier, accountID int64, platform string, now time.Time) (bool, error) {
	month := huntMonth(now)
	if month == "" {
		return false, nil
	}
	recent := recentMonths(month)
	var arrived, ever bool
	err := q.QueryRowContext(ctx, `SELECT
			EXISTS (SELECT 1 FROM netease_statements WHERE account_id = ?1 AND platform = ?2 AND month = ?3),
			EXISTS (SELECT 1 FROM netease_statements WHERE account_id = ?1 AND platform = ?2 AND month IN (?4, ?5, ?6))`,
		accountID, platform, month, recent[0], recent[1], recent[2]).Scan(&arrived, &ever)
	if err != nil || arrived || !ever {
		return false, err
	}
	stopped, err := loadHuntStopped(ctx, q)
	if err != nil {
		return false, err
	}
	return stopped[huntStopKey(accountID, platform)] != month, nil
}

func huntStopKey(accountID int64, platform string) string {
	return strconv.FormatInt(accountID, 10) + "/" + platform
}

// loadHuntStopped 读 huntStoppedKey（没有时是空的）。
func loadHuntStopped(ctx context.Context, q db.Querier) (map[string]string, error) {
	var raw string
	err := q.QueryRowContext(ctx, `SELECT value FROM settings WHERE key = ?`, huntStoppedKey).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return map[string]string{}, nil
	}
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	if json.Unmarshal([]byte(raw), &out) != nil {
		return map[string]string{}, nil // 坏了就当没有：最多多读几分钟
	}
	return out, nil
}

// stopHunting 记下"账号 × 平台"这个月（month）不再等，别的月份的旧记号一并清掉。
func stopHunting(ctx context.Context, tx *sql.Tx, accountID int64, platform, month string, now int64) error {
	stopped, err := loadHuntStopped(ctx, tx)
	if err != nil {
		return err
	}
	for k, m := range stopped {
		if m != month {
			delete(stopped, k)
		}
	}
	stopped[huntStopKey(accountID, platform)] = month
	raw, err := json.Marshal(stopped)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO settings (key, value, updated_at) VALUES (?, ?, ?)
		ON CONFLICT (key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`, huntStoppedKey, string(raw), now)
	return err
}

// listedBefore 是"账号 × 平台"上一次读成功时网易列出的张数：那次还列着的（last_seen_at 不早于 last_ok_at）加上跳过的。
func listedBefore(ctx context.Context, tx *sql.Tx, accountID int64, platform string, r *readState, skipped int) (int, error) {
	if r == nil || !r.lastOK.Valid {
		return 0, nil
	}
	var n int
	err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM netease_statements WHERE account_id = ? AND platform = ? AND last_seen_at >= ?`,
		accountID, platform, r.lastOK.Int64).Scan(&n)
	return n + skipped, err
}

// StatementsQueueLimit 是这一轮读账号 accountID 的结算单时在账号管理器里最多排队多久（flow 的定时任务问）：要读的平台都是在等
// 上个月的那种读时是 HuntQueueLimit；有平常的读（6 小时一次、失败后重试、没读过）时为 0，按 flow.DefaultQueueLimit。
func (s *Store) StatementsQueueLimit(ctx context.Context, accountID int64, now time.Time) (time.Duration, error) {
	hunted := false
	for _, p := range Platforms {
		r, err := loadRead(ctx, s.DB, accountID, p)
		if err != nil {
			return 0, err
		}
		hunt, err := hunting(ctx, s.DB, accountID, p, now)
		if err != nil {
			return 0, err
		}
		if !r.due(now, hunt) {
			continue
		}
		if !hunt || r.due(now, false) {
			return 0, nil // 平常也到期了（6 小时到了、失败后重试、没读过）：照平常排
		}
		hunted = true
	}
	if !hunted {
		return 0, nil
	}
	return HuntQueueLimit, nil
}
