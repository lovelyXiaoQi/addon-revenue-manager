package api

import (
	"context"
	"time"

	"arris/internal/audit"
	"arris/internal/db"
	"arris/internal/iam"
)

// AuditHook 返回交给业务包（catalog、flow、ledger）的审计回调，由 cmd/arris 组装服务时接上：
//
//	cat := catalog.New(conn)
//	cat.Audit = api.AuditHook(cat.Now)
//
// 业务包在自己的事务 q 里、写成功之后调用它；它在同一个事务里写一行审计，于是审计和修改一起提交、一起回滚：
//
//   - ctx 里有当前用户（请求过了登录检查）：记它的账号 id、用户名和来访 IP；
//   - 没有（以后的定时任务、后台操作）：按系统操作记（用户名 system、来源 server）。
//
// 时间取 now，也就是那个业务服务自己的时钟（nil 时用 time.Now）。返回值是不具名的函数类型，
// 可以直接赋给 catalog.AuditFunc、flow.AuditFunc、ledger.AuditFunc。
// 处理函数只要把请求的 ctx 原样传给业务包的方法，审计就会记在发起请求的人名下，不用自己再写。
func AuditHook(now func() time.Time) func(ctx context.Context, q db.Querier, action, target string, detail any) error {
	if now == nil {
		now = time.Now
	}
	return func(ctx context.Context, q db.Querier, action, target string, detail any) error {
		return audit.Record(ctx, q, auditEntryOf(principalOf(ctx), action, target, detail, now()))
	}
}

// auditEntryOf 是 p 做的一件事的审计条目：记它的账号 id、用户名和来访 IP（凭个人访问令牌来的另记 token_id，操作人仍是
// 令牌的主人）；p 为 nil 时按系统操作记。
func auditEntryOf(p *iam.Principal, action, target string, detail any, at time.Time) audit.Entry {
	if p == nil {
		return audit.System(action, target, detail, at)
	}
	uid := p.UserID
	e := audit.Entry{UserID: &uid, Username: p.Username, Action: action, Target: target, Detail: detail, IP: p.Client.IP, At: at}
	if p.TokenID != 0 {
		tid := p.TokenID
		e.TokenID, e.TokenName, e.TokenShown = &tid, p.TokenName, p.TokenShown
	}
	return e
}

// record 以 p 的名义写一行审计。网易账号的操作、立即拉取、刷新作品列表用它：账号管理器和调度器不写审计，
// 由这一层在操作之后写（时间取这一层的时钟）。操作已经生效了，所以不随请求或任务的取消而放弃。
// p 是在请求里取到的当前用户，后台任务结束时请求可能早就结束了，所以由调用方传进来，而不是从 ctx 里取。
func (s *Server) record(ctx context.Context, p *iam.Principal, action, target string, detail any) error {
	return audit.Record(context.WithoutCancel(ctx), s.deps.Catalog.DB, auditEntryOf(p, action, target, detail, s.now()))
}
