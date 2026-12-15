package api

import (
	"context"

	"arris/internal/accounts"
	"arris/internal/bjtime"
	"arris/internal/catalog"
	"arris/internal/db"
	"arris/internal/flow"
	"arris/internal/notify"
	"arris/internal/promotions"
	"arris/internal/qqchan"
)

// 这一层通过下面几个接口使用网易账号管理器、拉取调度器和通知：cmd/arris 传真的（*accounts.Manager、*flow.Syncer、
// *notify.Service），测试里换成假的，这一层的测试因此不用假装网易、不用真的往飞书发消息。方法的含义、返回的错误代号
// 见 internal/accounts、internal/flow、internal/notify 里对应方法的注释；返回的 *apperr.Error 原样转给前端。

// AccountService 是网易账号管理器（*accounts.Manager）的方法。
type AccountService interface {
	// List 按排序号、id 返回全部账号（含停用的），只有安全视图：脱敏邮箱、是否保存了密码、状态，没有密码和 Cookie。
	List(ctx context.Context) ([]accounts.Account, error)
	// ListIn 同 List，在 q（一个回答的只读事务）里读。
	ListIn(ctx context.Context, q db.Querier) ([]accounts.Account, error)
	Get(ctx context.Context, id int64) (*accounts.Account, error)
	Create(ctx context.Context, label string, sortOrder int64) (*accounts.Account, error)
	Update(ctx context.Context, id int64, p accounts.AccountPatch) (*accounts.Account, error)

	// LoginWith、Relogin、AnswerChallenge 返回非 nil 的 *Challenge 表示网易要人工过验证码，(nil, nil) 表示已经登录好；
	// 网易拒绝登录时错误链里有 *accounts.LoginFailedError（带网易的 ret）。LoginWith、ImportCookieWith 是换凭据的入口：
	// 账号已有作品而网易身份还没记下、原来的会话又核对不了时回答 409 netease_identity_unverified，除非
	// opts.SameAccount（人明确确认是同一个网易账号）。起没起作用由实现填进 ctx 里的 accounts.SwapReport（AnswerChallenge
	// 接着一次带 SameAccount 发起的登录时也填），这一层按它写审计。
	LoginWith(ctx context.Context, id int64, email, password string, savePassword bool, userID int64,
		opts accounts.SwapOptions) (*accounts.Challenge, error)
	Relogin(ctx context.Context, id, userID int64) (*accounts.Challenge, error)
	AnswerChallenge(ctx context.Context, challengeID, validate string, userID int64) (*accounts.Challenge, error)
	// LookupChallenge 返回 userID 发起的、还没过期的挑战，不作废它。
	LookupChallenge(challengeID string, userID int64) (*accounts.Challenge, bool)

	ImportCookieWith(ctx context.Context, id int64, raw string, opts accounts.SwapOptions) (*accounts.Account, error)
	ClearCredentials(ctx context.Context, id int64) (*accounts.Account, error)
	Check(ctx context.Context, id int64) (*accounts.Account, error)
	promotions.Gateway
}

// SyncService 是拉取调度器（*flow.Syncer）的方法。两个方法都要等这个网易账号手上正在跑的拉取结束才开始
// （同一个账号同一时间只跑一批），所以这一层不在请求里直接等它们，见 jobs.go。
type SyncService interface {
	// SyncNow 立即拉取 f 选中的"组件 × 平台"在 [from, to] 的流水；by 是发起人，记进拉取记录。
	SyncNow(ctx context.Context, f flow.Filter, from, to bjtime.Day, by *int64) (flow.Summary, error)
	// SyncVanished 对 f 选中的、已经从网易作品列表消失的"组件 × 平台"按日期补拉，每个只拉到它消失的那一天为止。
	SyncVanished(ctx context.Context, f flow.Filter, from, to bjtime.Day, by *int64) (flow.Summary, error)
	// RefreshListings 重新读取一个网易账号两个平台的作品列表并镜像进库。
	RefreshListings(ctx context.Context, accountID int64, by *int64) (catalog.MirrorResult, error)
}

// NotifyService 是通知（*notify.Service）的方法。设置、渠道、重发的审计由它在自己的事务里写（操作人取自 ctx，见
// AuditHook），测试渠道的审计在发完之后写。
type NotifyService interface {
	Settings(ctx context.Context) (notify.Settings, error)
	SaveSettings(ctx context.Context, st notify.Settings, by *int64) error
	Channels(ctx context.Context) ([]notify.Channel, error)
	CreateChannel(ctx context.Context, in notify.ChannelInput) (*notify.Channel, error)
	UpdateChannel(ctx context.Context, id int64, p notify.ChannelPatch) (*notify.Channel, error)
	DeleteChannel(ctx context.Context, id int64) error
	// TestChannel 往渠道发一条测试消息、等它发完；发送的结果（成功或原因）在返回值里，error 只是渠道不存在、库出错。
	TestChannel(ctx context.Context, id int64, sender string) (notify.TestResult, error)
	Notifications(ctx context.Context, f notify.ListFilter) (*notify.Page, error)
	Resend(ctx context.Context, notificationID, channelID int64) (*notify.Record, error)
	// Pending 列出排着的通知（已经发现、还没建成通知的事），只读。
	Pending(ctx context.Context) ([]notify.PendingGroup, error)
	// Faults 列出通知后台连续出了程序错误的处理（总览的待处理事项用），只读、只在内存里。
	Faults() []notify.Fault
	// ResolveQQReview 处理 QQ 渠道上一条结果待核的送达记录：delivered 为真记成已送达，为假放回去、下一次有人 @ 时再带出。
	ResolveQQReview(ctx context.Context, channelID, notificationID int64, delivered bool) error
}

// QQService 是 QQ 机器人的运行时（*qqchan.Runtime）的方法：机器人的配置、重连、群确认码、主动发送的重试、指令面板的同步、
// 状态和问题。审计（settings.notify_qq_bot_updated、settings.notify_qq_target_code_created、settings.notify_qq_active_retried、
// settings.notify_qq_panel_synced）由它在自己的事务里写，操作人是 qqchan.Actor。
type QQService interface {
	Config(ctx context.Context) (*qqchan.BotConfig, error)
	SaveConfig(ctx context.Context, in qqchan.BotInput, actor qqchan.Actor) (*qqchan.BotConfig, error)
	Reload(ctx context.Context) error
	NewTargetCode(ctx context.Context, actor qqchan.Actor) (*qqchan.TargetCode, error)
	RetryActive(ctx context.Context, actor qqchan.Actor) error
	// SyncPanel 马上同步一次指令面板，做完再返回（腾讯那边的失败在 Status 的 Panel 里，不是错误）。
	SyncPanel(ctx context.Context, actor qqchan.Actor) error
	Status(ctx context.Context) (*qqchan.Status, error)
	// Problems 是机器人现在的问题（长连接终态、目标群不可用或被移出、断开超过 2 分钟）；没配置、停用了时为空。
	Problems() []qqchan.Problem
}

var (
	_ AccountService = (*accounts.Manager)(nil)
	_ SyncService    = (*flow.Syncer)(nil)
	_ NotifyService  = (*notify.Service)(nil)
	_ QQService      = (*qqchan.Runtime)(nil)
)
