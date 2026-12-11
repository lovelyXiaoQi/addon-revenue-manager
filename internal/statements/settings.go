package statements

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"arris/internal/apperr"
	"arris/internal/bjtime"
	"arris/internal/db"
	"arris/internal/estimate"
	"arris/internal/ledger"
)

// 结算单的"月"对哪段日子（Settings.Window）。真机上两种都没完全对上（9 月期差 0.9%，10 月期差 7.3%），所以做成一处可改的设定，
// 结算单列表的对照把两种都给出来。
const (
	// WindowPeriod：M 月的结算单对 M 月结算期（上月结算日的次日到本月结算日，ledger.PeriodRange）。默认。
	WindowPeriod = "period"
	// WindowNatural：M 月的结算单对 M 月 1 日到月末（自然月）。
	WindowNatural = "natural"
)

// SettingsKey 是收益预估的设定在 settings 表里的键。
const SettingsKey = "estimate"

// Settings 是收益预估的设定（存在 settings 表的 estimate 一项，JSON）。
type Settings struct {
	// Window 是结算单的月份对哪段日子：WindowPeriod 或 WindowNatural。反推生态费率时按它取那个月的流水。
	Window string `json:"window"`
	// EcoPPM 是管理员手动设的生态费率（百万分之，0 ≤ 值 < 1000000）；nil = 自动（反推，反推不出来时 30%）。
	EcoPPM *int64 `json:"eco_ppm"`
}

// DefaultSettings 是还没设过时的设定：时间窗按结算期，费率自动。
func DefaultSettings() Settings { return Settings{Window: WindowPeriod} }

// Validate 检查设定：时间窗不认识 400 bad_window；费率不在 0–999999（百万分之）400 bad_eco_rate。
func (st Settings) Validate() error {
	if st.Window != WindowPeriod && st.Window != WindowNatural {
		return apperr.BadRequest("bad_window", "结算单月份的时间窗只能是 period（结算期）或 natural（自然月）")
	}
	if st.EcoPPM != nil && (*st.EcoPPM < 0 || *st.EcoPPM >= estimate.PPM) {
		return apperr.BadRequest("bad_eco_rate", "生态费率应在 0 到 1 之间（不含 1）")
	}
	return nil
}

// LoadSettingsIn 在 q（库或调用方的事务）里读设定；没设过、存的读不懂时是默认值。
func LoadSettingsIn(ctx context.Context, q db.Querier) (Settings, error) {
	st := DefaultSettings()
	var raw string
	err := q.QueryRowContext(ctx, `SELECT value FROM settings WHERE key = ?`, SettingsKey).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return st, nil
	}
	if err != nil {
		return st, err
	}
	if json.Unmarshal([]byte(raw), &st) != nil || st.Validate() != nil {
		return DefaultSettings(), nil
	}
	return st, nil
}

// SaveSettings 把设定整份换成 st（见 UpdateSettings）。
func (s *Store) SaveSettings(ctx context.Context, st Settings, by *int64) error {
	_, err := s.UpdateSettings(ctx, func(cur *Settings) { *cur = st }, by)
	return err
}

// UpdateSettings 在一个事务里读出现在的设定、交给 change 改、检查、写回，返回改后的设定：两个人同时各改一项时不会互相覆盖。
// 审计动作是 income.estimate_settings_updated，详情是改了的项和新的值（window、eco_rate_ppm：百万分之，null 是自动）。和现在的
// 完全一样时什么都不写、不记审计。
func (s *Store) UpdateSettings(ctx context.Context, change func(*Settings), by *int64) (Settings, error) {
	var out Settings
	err := db.Tx(ctx, s.DB, func(tx *sql.Tx) error {
		prev, err := LoadSettingsIn(ctx, tx)
		if err != nil {
			return err
		}
		st := prev
		if prev.EcoPPM != nil {
			v := *prev.EcoPPM
			st.EcoPPM = &v
		}
		change(&st)
		if err := st.Validate(); err != nil {
			return err
		}
		out = st
		raw, err := json.Marshal(st)
		if err != nil {
			return err
		}
		changes := map[string]any{}
		if prev.Window != st.Window {
			changes["window"] = st.Window
		}
		if !samePPM(prev.EcoPPM, st.EcoPPM) {
			changes["eco_rate_ppm"] = st.EcoPPM
		}
		if len(changes) == 0 {
			return nil
		}
		var user sql.NullInt64
		if by != nil {
			user = sql.NullInt64{Int64: *by, Valid: true}
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO settings (key, value, updated_at, updated_by) VALUES (?, ?, ?, ?)
			ON CONFLICT (key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at, updated_by = excluded.updated_by`,
			SettingsKey, string(raw), s.now().Unix(), user); err != nil {
			return err
		}
		return s.audit(ctx, tx, "income.estimate_settings_updated", "", changes)
	})
	if err != nil {
		return Settings{}, err
	}
	return out, nil
}

func samePPM(a, b *int64) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

// MonthRange 是结算单的月份 month（YYYY-MM）在时间窗 window 下对的那段日子（北京日期，含两端）。
func MonthRange(month, window string) (from, to bjtime.Day, err error) {
	t, err := time.Parse("2006-01", month)
	if err != nil {
		return "", "", fmt.Errorf("月份 %q 格式不对", month)
	}
	y, m := t.Year(), int(t.Month())
	switch window {
	case WindowPeriod:
		from, to = ledger.PeriodRange(y, m)
	case WindowNatural:
		from = bjtime.Date(y, time.Month(m), 1)
		to = bjtime.Date(y, time.Month(m)+1, 0)
	default:
		return "", "", fmt.Errorf("时间窗 %q 不认识", window)
	}
	return from, to, nil
}

// PrevMonth 是 month（YYYY-MM）往前 n 个月。
func PrevMonth(month string, n int) string {
	t, err := time.Parse("2006-01", month)
	if err != nil {
		return ""
	}
	return t.AddDate(0, -n, 0).Format("2006-01")
}
