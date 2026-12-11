package iam

import (
	"context"
	"database/sql"
	"time"

	"arris/internal/audit"
	"arris/internal/db"
)

// 登录失败的审计量大、价值随时间下降，保留 90 天。
const failedLoginAuditRetention = 90 * 24 * time.Hour

// 成功登录的审计每次一行（不合并：同一个出口后面的手机、电脑各有各的时间），保留 180 天：比登录失败的长，够查半年里
// 谁什么时候从哪里登录过；行数有上限（每个账号每 10 分钟最多 20 次成功）。其余审计长期保留。
const loginAuditRetention = 180 * 24 * time.Hour

// PruneStats 是一次定期清理删掉的条数。
type PruneStats struct {
	Sessions      int64 // 已过期（绝对或空闲）的会话
	Devices       int64 // 过期的"已识别设备"标记
	LoginAttempts int64 // 30 天前的登录记录（成功的 1 天前）
	FailedLogins  int64 // 90 天前的 auth.login_failed 审计
	Logins        int64 // 180 天前的 auth.login 审计
}

// Prune 定期清理：过期会话、过期的已识别设备标记、过期的登录记录、90 天前的登录失败审计、180 天前的登录审计。
// 启动时跑一次，之后每天一次即可。
func (s *Service) Prune(ctx context.Context) (PruneStats, error) {
	var st PruneStats
	err := db.Tx(ctx, s.DB, func(tx *sql.Tx) error {
		var err error
		if st.Sessions, err = s.Sessions.Prune(ctx, tx); err != nil {
			return err
		}
		if st.Devices, err = s.Devices.Prune(ctx, tx); err != nil {
			return err
		}
		if st.LoginAttempts, err = s.Throttle.Prune(ctx, tx); err != nil {
			return err
		}
		if st.FailedLogins, err = audit.Prune(ctx, tx, "auth.login_failed", s.Now().Add(-failedLoginAuditRetention)); err != nil {
			return err
		}
		st.Logins, err = audit.Prune(ctx, tx, "auth.login", s.Now().Add(-loginAuditRetention))
		return err
	})
	if err != nil {
		return PruneStats{}, err
	}
	return st, nil
}
