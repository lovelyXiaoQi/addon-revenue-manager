package api

import (
	"net/http"
	"testing"
	"time"

	"arris/internal/bjtime"
)

// 账本与流水第七轮落在接口层的样子：裁决"保留库里的"之前要拉到今天（409 keep_needs_pull），"采用上游的"不受限。

// pulledToday 同调度器刚把库里每个有没裁决争议的「组件 × 平台」从最早的争议日之后一直拉到今天（上游没变）：那些日子库里
// 有的行取数时刻刷新成此刻、没有的补一行 0 单，挂着的争议记成此刻又看到了一次候选值。
func (e *settleEnv) pulledToday() {
	e.t.Helper()
	now := e.clock.Now()
	rows, err := e.conn.Query(`SELECT listing_id, MIN(day) FROM flow_disputes WHERE resolution IS NULL GROUP BY listing_id`)
	if err != nil {
		e.t.Fatal(err)
	}
	first := map[int64]bjtime.Day{}
	for rows.Next() {
		var id int64
		var day string
		if err := rows.Scan(&id, &day); err != nil {
			e.t.Fatal(err)
		}
		first[id] = bjtime.Day(day)
	}
	rows.Close()
	for id, day := range first {
		for _, q := range []string{
			`UPDATE flow_daily SET fetched_at = MAX(fetched_at, ?) WHERE listing_id = ? AND day > ? AND fetched_at > 0`,
			`UPDATE flow_disputes SET new_fetched_at = MAX(new_fetched_at, ?) WHERE listing_id = ? AND resolution IS NULL AND day > ?`,
		} {
			if _, err := e.conn.Exec(q, now.Unix(), id, string(day)); err != nil {
				e.t.Fatal(err)
			}
		}
		for _, d := range bjtime.Range(day.AddDays(1), bjtime.Of(now)) {
			if _, err := e.conn.Exec(`INSERT INTO flow_daily (listing_id, day, order_count, refund_count, gross_diamonds, refund_diamonds,
				net_diamonds, fetched_at, seen_since) VALUES (?, ?, 0, 0, 0, 0, 0, ?, ?) ON CONFLICT DO NOTHING`, id, string(d), now.Unix(), now.Unix()); err != nil {
				e.t.Fatal(err)
			}
		}
	}
}

// 争议日之后的日子还没在候选值之后重新拉过："保留"回 409 keep_needs_pull，说明里是哪件作品、哪个平台、哪天、哪几天没重新
// 拉过，什么都没改、不记审计；"采用上游的"照常。拉过之后"保留"照常。
func TestKeepNeedsPullOverAPI(t *testing.T) {
	e := newSettleEnv(t)
	gear := e.dispute("账号 1/齿轮工坊", "pe", "2026-11-01", "b1", 1, 100)
	other := e.dispute("账号 1/没登记的作品", "pe", "2026-11-01", "b2", 0, 0)
	keep := map[string]any{"decision": "keep", "ids": []int64{gear}, "seen": []map[string]any{{"id": gear, "version": 1}}}
	got := e.c.post("/api/flow/disputes/resolve", keep).wantError(http.StatusConflict, "keep_needs_pull")
	if got.Detail != "先拉到今天再保留：齿轮工坊 手机版 2026-11-01（2026-11-23 至 2027-01-15 没重新拉过）" || e.auditCount(actionDisputesResolved) != 0 ||
		e.count(`SELECT COUNT(*) FROM flow_disputes WHERE resolution IS NULL`) != 2 {
		t.Fatalf("%s", got.Detail)
	}
	e.c.post("/api/flow/disputes/resolve", map[string]any{"decision": "accept", "ids": []int64{other},
		"seen": []map[string]any{{"id": other, "version": 1}}}).wantStatus(http.StatusOK)
	e.pulledToday()
	e.c.post("/api/flow/disputes/resolve", keep).wantStatus(http.StatusOK)
}

// 选中的几条各差的不一样：说明各归各——还没拉到今天的、已消失要先补拉到消失那天的、账号已停用的、设了跳过拉取的，每样一句，
// 写出作品、平台、日子；什么都没改。
func TestKeepNeedsPullSaysWhyOverAPI(t *testing.T) {
	e := newSettleEnv(t)
	gear := e.dispute("账号 1/齿轮工坊", "pe", "2026-11-01", "b1", 1, 100)
	gearPC := e.dispute("账号 1/齿轮工坊", "pc", "2026-11-01", "b2", 1, 100)
	skipped := e.dispute("账号 1/没登记的作品", "pe", "2026-11-01", "b3", 1, 100)
	off := e.dispute("账号 3/星辉矿业", "pe", "2026-11-01", "b4", 1, 100)
	vanish := bjtime.Day("2026-11-15").Start().Add(12 * time.Hour).Unix()
	pc := e.listingID(e.component["账号 1/齿轮工坊"], "pc")
	if _, err := e.conn.Exec(`UPDATE listings SET missing_since = ? WHERE id = ?`, vanish, pc); err != nil {
		t.Fatal(err)
	}
	// 电脑版的流水是争议的候选值之前拉的（11-02 至 11-15 没在那之后重新拉过）。
	if _, err := e.conn.Exec(`UPDATE flow_daily SET fetched_at = fetched_at - 3600 WHERE listing_id = ? AND fetched_at > 0`, pc); err != nil {
		t.Fatal(err)
	}
	if _, err := e.conn.Exec(`UPDATE listings SET skip_sync = 1 WHERE id = ?`, e.listingID(e.component["账号 1/没登记的作品"], "pe")); err != nil {
		t.Fatal(err)
	}
	if _, err := e.conn.Exec(`UPDATE netease_accounts SET is_active = 0 WHERE id = ?`, e.acct["账号 3"]); err != nil {
		t.Fatal(err)
	}
	ids := []int64{gear, gearPC, skipped, off}
	var seen []map[string]any
	for _, id := range ids {
		seen = append(seen, map[string]any{"id": id, "version": 1})
	}
	got := e.c.post("/api/flow/disputes/resolve", map[string]any{"decision": "keep", "ids": ids, "seen": seen}).
		wantError(http.StatusConflict, "keep_needs_pull")
	if got.Detail != "先拉到今天再保留：齿轮工坊 手机版 2026-11-01（2026-11-23 至 2027-01-15 没重新拉过）；"+
		"已消失，先补拉到 2026-11-15 再保留：齿轮工坊 电脑版 2026-11-01（2026-11-02 至 2026-11-15 没重新拉过）；"+
		"账号已停用，启用并拉完再保留：星辉矿业 手机版 2026-11-01；已设跳过拉取，取消跳过并拉完再保留：没登记的作品 手机版 2026-11-01" {
		t.Fatalf("%s", got.Detail)
	}
	if e.count(`SELECT COUNT(*) FROM flow_disputes WHERE resolution IS NULL`) != 4 || e.auditCount(actionDisputesResolved) != 0 {
		t.Fatal("什么都不改")
	}
}
