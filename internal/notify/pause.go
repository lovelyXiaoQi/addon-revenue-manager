package notify

import (
	"context"
	"database/sql"
	"encoding/json"
	"slices"
	"time"
)

// 停用很久的账号重新启用：停用期间网易作品列表不刷新，库里的作品状态停在停用那天；重新启用后第一次刷新，攒了几天、
// 几周的状态变化一下子都冒出来，按"刚刚变了"发出去会误导人。所以停用超过 pausedLong 的账号重新启用后，它的作品
// 在重新启用之后第一次刷新带来的状态差异（作品状态变了、审核结果）只记下、不发；之后的变化照常发。新发现的作品、
// 第一次上架的照常发（要人去设负责人和分成比例）。
//
// 记在 notify_conditions 里（不在 specs 里，发通知、排着的通知、每日汇总都不看它们）：
//
//   - account_paused:<账号>：通知看到这个账号停用了，first_seen_at 是第一次看到停用的时间；
//   - account_resumed:<账号>：停用够久之后重新启用了，first_seen_at 是重新启用（通知看到）的时间，payload 记着已经
//     刷新过、记下了的作品（listing id）。账号的作品都记下了（从作品列表消失的不算），或者过了 resumeQuietMax，删掉。

const (
	// pausedLong：账号停用超过这么久再启用，才按上面的规矩只记不发。
	pausedLong = 24 * time.Hour
	// resumeQuietMax：重新启用后最多这么久只记不发：作品列表一直刷新不下来时，不能永远不发。
	resumeQuietMax = 24 * time.Hour

	kindPaused  = "account_paused"
	kindResumed = "account_resumed"
)

// resumeMark 是一个停用很久后重新启用、还在"只记不发"的账号。
type resumeMark struct {
	key     string
	since   int64          // 重新启用的时间
	settled map[int64]bool // 重新启用之后刷新过、已经记下了的作品（listing id）
	dirty   bool
}

type resumedPayload struct {
	Settled []int64 `json:"settled"`
}

// trackPauses 在事务 tx 里更新各账号的停用记录，返回现在"重新启用后只记不发"的账号（键是账号 id）。
func trackPauses(ctx context.Context, tx *sql.Tx, w *world, conds map[string]*condRow) (map[int64]*resumeMark, error) {
	quiet := map[int64]*resumeMark{}
	exec := func(query string, args ...any) error {
		_, err := tx.ExecContext(ctx, query, args...)
		return err
	}
	for id, a := range w.accounts {
		pk, rk := condKey(kindPaused, id), condKey(kindResumed, id)
		paused, resumed := conds[pk], conds[rk]
		switch {
		case !a.IsActive:
			if paused == nil {
				if err := exec(`INSERT INTO notify_conditions (key, kind, payload, first_seen_at, last_seen_at, ready_at)
					VALUES (?, ?, '{}', ?, ?, 0) ON CONFLICT (key) DO NOTHING`, pk, kindPaused, w.now, w.now); err != nil {
					return nil, err
				}
			}
			if resumed != nil {
				if err := exec(`DELETE FROM notify_conditions WHERE key = ?`, rk); err != nil {
					return nil, err
				}
			}
		case paused != nil:
			if err := exec(`DELETE FROM notify_conditions WHERE key = ?`, pk); err != nil {
				return nil, err
			}
			if w.now-paused.firstSeen < int64(pausedLong/time.Second) {
				continue
			}
			if err := exec(`INSERT INTO notify_conditions (key, kind, payload, first_seen_at, last_seen_at, ready_at)
				VALUES (?, ?, '{"settled":[]}', ?, ?, 0)
				ON CONFLICT (key) DO UPDATE SET payload = excluded.payload, first_seen_at = excluded.first_seen_at,
				    last_seen_at = excluded.last_seen_at`, rk, kindResumed, w.now, w.now); err != nil {
				return nil, err
			}
			quiet[id] = &resumeMark{key: rk, since: w.now, settled: map[int64]bool{}}
		case resumed != nil:
			if w.now-resumed.firstSeen >= int64(resumeQuietMax/time.Second) {
				if err := exec(`DELETE FROM notify_conditions WHERE key = ?`, rk); err != nil {
					return nil, err
				}
				continue
			}
			var p resumedPayload
			_ = json.Unmarshal([]byte(resumed.payload), &p) // 坏了的当作什么都还没记下
			m := &resumeMark{key: rk, since: resumed.firstSeen, settled: map[int64]bool{}}
			for _, l := range p.Settled {
				m.settled[l] = true
			}
			quiet[id] = m
		}
	}
	// 账号删掉了的记录跟着删。
	for key, c := range conds {
		if c.kind != kindPaused && c.kind != kindResumed {
			continue
		}
		if _, ok := w.accounts[subjectID(key)]; !ok {
			if err := exec(`DELETE FROM notify_conditions WHERE key = ?`, key); err != nil {
				return nil, err
			}
		}
	}
	return quiet, nil
}

// silent 判断账号 m 的作品 l 这一轮的状态差异是不是只记不发（m 为 nil 时不是）：还没记下过的都是；重新启用之后刷新
// 过的（last_seen_at 不早于重新启用的时间）这一轮记下，之后的变化照常发。
func (m *resumeMark) silent(listingID, lastSeenAt int64) bool {
	if m == nil || m.settled[listingID] {
		return false
	}
	if lastSeenAt >= m.since {
		m.settled[listingID], m.dirty = true, true
	}
	return true
}

// finishPauses 在 diffListings 之后收尾：账号的作品（从作品列表消失的不算）都记下了的，删掉记录；否则存下记到了哪里。
func finishPauses(ctx context.Context, tx *sql.Tx, w *world, quiet map[int64]*resumeMark) error {
	for id, m := range quiet {
		done := true
		for i := range w.components {
			c := &w.components[i]
			if c.AccountID != id {
				continue
			}
			for _, l := range c.Platforms {
				if l.MissingSince == nil && !m.settled[l.ID] {
					done = false
				}
			}
		}
		if done {
			if _, err := tx.ExecContext(ctx, `DELETE FROM notify_conditions WHERE key = ?`, m.key); err != nil {
				return err
			}
			continue
		}
		if !m.dirty {
			continue
		}
		ids := make([]int64, 0, len(m.settled))
		for l := range m.settled {
			ids = append(ids, l)
		}
		slices.Sort(ids)
		raw, err := json.Marshal(resumedPayload{Settled: ids})
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE notify_conditions SET payload = ?, last_seen_at = ? WHERE key = ?`, string(raw), w.now,
			m.key); err != nil {
			return err
		}
	}
	return nil
}
