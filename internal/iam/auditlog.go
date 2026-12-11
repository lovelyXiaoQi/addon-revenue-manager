package iam

import (
	"context"

	"arris/internal/audit"
)

// ListAudit 按条件翻看审计日志（新的在前）。需要 admin.audit。
// 与 audit.List 相同，只是先检查权限，HTTP 层用它就不会漏掉这一步。
//
// 错误：403 password_change_required / totp_setup_required / forbidden；400 invalid_input（每页条数不在 1–200、筛选条件超过 64 个字符）。
func (s *Service) ListAudit(ctx context.Context, actor *Principal, f audit.Filter) (*audit.Page, error) {
	if err := actor.Require("admin.audit"); err != nil {
		return nil, err
	}
	return audit.List(ctx, s.DB, f)
}
