package api

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"arris/internal/accounts"
	"arris/internal/apperr"
	"arris/internal/bjtime"
	"arris/internal/catalog"
	"arris/internal/flow"
	"arris/internal/iam"
)

// 接口组「拉取」：拉取计划的设置、各"组件 × 平台"的拉取状态、最近的拉取运行记录，以及由人发起的拉取：
//
//   - 立即拉取一个组件（POST /api/components/{id}/sync）：拉它要拉流水的各平台最近"回补天数"那么长的流水，
//     等拉完再回答；这个网易账号手上正有别的拉取时排在后面，等不及（syncWait）就先回答 202、转到后台继续；
//   - 立即拉取一批（POST /api/sync/run：全部，或某个网易账号）、重新拉取一个结算期（POST /api/periods/{id}/sync）：
//     可能要跑几分钟，发起后立刻回答 202，在后台跑，进度看 /api/sync/states、/api/sync/runs；
//   - 刷新一个网易账号的作品列表（POST /api/sync/accounts/{id}/listings）：同"立即拉取一个组件"，等完再回答；
//   - 补拉一个组件已经消失的平台（POST /api/components/{id}/sync-vanished）：作品从网易作品列表消失之后定时拉取不再拉它，
//     消失那天及之前的缺口拦着计算，这里按给的日期定向补拉（flow.Syncer.SyncVanished，每个只拉到它消失的那一天），
//     同"立即拉取一个组件"，等完再回答。
//
// 网易账号停用时回答 409 netease_unavailable；发现过另一个网易身份、还没核对成功的（accounts.Account.IdentityBlocked）
// 刷新作品列表、拉一个组件、拉一个账号、补拉都回答 409 netease_identity_mismatch，什么都不发起。
//
// 同一范围（同一个组件、同一个账号、同一个结算期、全部）的拉取在跑时再发起，回答 409 sync_running，不叠着跑；
// 范围不同的照常发起，同一个网易账号的请求由调度器排队。任务跟着服务走（见 jobs.go），发起人记进拉取记录。
// 正在跑的任务列在 GET /api/sync/jobs（结束了就不在列表里，结果看拉取记录和审计）。
//
// 调度器明说哪些账号因为不可用没拉（flow.Summary.Unavailable）：立即拉取一个组件时回答 409 netease_unavailable，
// 批量拉取记在审计详情里。
//
// 修改设置的审计（sync.settings_updated）由 flow 在同一个事务里写。定时拉取是系统的事，不记审计；由人发起的拉取
// 调度器不记，由这一层在拉完之后记一行（发起人、范围、结果摘要）：sync.component_synced（对象是组件 ID）、
// sync.all_synced、sync.account_synced（对象是账号名称）、sync.period_synced（对象是结算期 ID，结算期的
// "本期记录"列出它）、sync.listings_refreshed（对象是账号名称）。
const groupSync = "拉取"

// 由人发起的拉取的审计动作。
const (
	actionSyncComponent = "sync.component_synced"
	actionSyncAll       = "sync.all_synced"
	actionSyncAccount   = "sync.account_synced"
	actionSyncPeriod    = "sync.period_synced"
	actionSyncListings  = "sync.listings_refreshed"
	actionSyncVanished  = "sync.vanished_synced"
)

func (s *Server) routesSync(api huma.API) {
	huma.Register(api, s.op(huma.Operation{
		Method: http.MethodPost, Path: "/api/components/{component_id}/sync", Summary: "立即拉取一个组件", Tags: []string{groupSync},
		Description: "拉这个组件要拉流水的各平台（跳过拉取的、网易作品列表里看不到的不拉）最近「回补天数」那么长的流水，拉完再回答（200）。" +
			"这个网易账号手上正有别的拉取时排在后面；等了 90 秒还没拉完就回答 202，响应体是任务本身（同 POST /api/sync/run 的回答），" +
			"在后台接着拉，结果按任务编号查（GET /api/sync/jobs/{job_id}）。" +
			"账号停用、没登录、会话失效又没能自动重新登录时 409 netease_unavailable，detail 是原因；" +
			"账号发现过另一个网易身份、还没核对成功时 409 netease_identity_mismatch。" +
			"单个平台拉取失败（如网易给的订单数据有问题，netease_orders_invalid）记在 failed、errors 里，不是整个请求的错误。",
		Responses: okOrAccepted(api, componentSyncView{}, "拉完了"),
	}, need("sync.manage")), s.syncComponent)
	huma.Register(api, s.op(huma.Operation{
		Method: http.MethodPost, Path: "/api/components/{component_id}/sync-vanished", Summary: "补拉已消失的平台", Tags: []string{groupSync},
		Description: "这个组件已经从网易作品列表消失的平台（platform 不给时两个平台都看；跳过拉取的、按从未上架处理的不拉），按 from、to" +
			"（北京日期，含两端，最多 120 天）补拉，每个平台只拉到它消失的那一天（消失那天和之前还可能有销售，之后的不拉）。消失那天早于 from 的、" +
			"还在列表里的不拉，不算失败，total 为 0。拉完再回答（200），等了 90 秒还没完就回答 202 和任务本身。" +
			"账号停用时 409 netease_unavailable；账号发现过另一个网易身份、还没核对成功时 409 netease_identity_mismatch。" +
			"记审计 sync.vanished_synced（对象是组件 ID）。",
		Responses: okOrAccepted(api, componentSyncView{}, "拉完了"),
	}, need("sync.manage")), s.syncVanished)
	huma.Register(api, s.op(huma.Operation{
		Method: http.MethodPost, Path: "/api/sync/run", Summary: "立即拉取一批", Tags: []string{groupSync}, DefaultStatus: http.StatusAccepted,
		Description: "全部组件，或者只拉某个网易账号下的（account_id），最近「回补天数」那么长的流水。发起后立刻回答 202，在后台拉；" +
			"进度看拉取状态和拉取记录。同样的范围正在拉时 409 sync_running。给了 account_id 而这个账号发现过另一个网易身份、还没核对成功时 " +
			"409 netease_identity_mismatch；拉全部时这样的账号记在 unavailable 里。",
	}, need("sync.manage")), s.startSyncRun)
	huma.Register(api, s.op(huma.Operation{
		Method: http.MethodPost, Path: "/api/periods/{period_id}/sync", Summary: "重新拉取这一期", Tags: []string{groupSync},
		DefaultStatus: http.StatusAccepted,
		Description: "把这一期日期范围内（到今天为止）全部要拉流水的「组件 × 平台」从网易重新拉一遍。发起后立刻回答 202，在后台拉；" +
			"拉完后结算期的「本期记录」里多一条。已计算的「账号 × 平台」仍用定格的数字，要用新数字得重新计算。" +
			"这一期结束已经超过 60 天的，网易可能已经取不到那么早的订单，要在请求体里带 {\"confirm_old\": true} 才发起，" +
			"不带时回答 409 old_period_confirm。网易给的某一天订单比库里少时，保留库里的值、记成流水争议（GET /api/flow/disputes），" +
			"这一个「组件 × 平台」这次记成失败；同一次拉回来的别的日子照常保存。",
	}, need("sync.manage")), s.startPeriodSync)
	huma.Register(api, s.op(huma.Operation{
		Method: http.MethodPost, Path: "/api/sync/accounts/{account_id}/listings", Summary: "刷新作品列表", Tags: []string{groupSync},
		Description: "重新读取这个网易账号两个平台的作品列表并镜像进库：新作品成为组件，消失的记下消失时间。拉完再回答（200），" +
			"等了 90 秒还没完就回答 202，响应体是任务本身（同 POST /api/sync/run 的回答），在后台接着做，结果按任务编号查。" +
			"不受定时刷新间隔的限制，做完后定时那一路重新计时。" +
			"网易给的列表不完整（作品数不够它自己说的）时，拿到的照常新增、更新，没拿到的不标消失，回答 502 netease_list_incomplete，" +
			"拉取记录里记成失败。账号发现过另一个网易身份、还没核对成功时 409 netease_identity_mismatch，什么都不发起。",
		Responses: okOrAccepted(api, listingsRefreshView{}, "做完了"),
	}, need("sync.manage")), s.refreshAccountListings)
	huma.Register(api, s.op(huma.Operation{
		Method: http.MethodGet, Path: "/api/sync/jobs", Summary: "正在跑的后台拉取", Tags: []string{groupSync},
		Description: "由人发起、还没结束的拉取（一批、一个组件、刷新作品列表），先开始的在前。结束了就不在这里，" +
			"结果按任务编号查（GET /api/sync/jobs/{job_id}），也可以看拉取记录（/api/sync/runs，带着任务编号）和审计。" +
			"账号排队时还没有拉取记录，这里也看得到它。",
	}, need("sync.manage")), s.listSyncJobs)
	huma.Register(api, s.op(huma.Operation{
		Method: http.MethodGet, Path: "/api/sync/jobs/{job_id}", Summary: "一个后台拉取任务", Tags: []string{groupSync},
		Description: "按任务编号查一个由人发起的拉取：还在跑的（status 为 running），或者结束了的（finished，带结果摘要 result）。" +
			"结束了的任务只在内存里留 24 小时、最多 200 个，服务重启后就查不到了（拉取记录和审计还在）；查不到时 404 not_found。",
	}, need("sync.manage")), s.getSyncJob)
	huma.Register(api, s.op(huma.Operation{
		Method: http.MethodGet, Path: "/api/sync/settings", Summary: "拉取计划", Tags: []string{groupSync},
		Description: "总览要显示\"每多少分钟拉取一次\"，间隔不是敏感信息，所以任何完整会话都能读。" +
			"listings_fast 是此刻作品列表按 5 分钟加快刷新的账号和原因（有上架项在等网易出审核、自测的结果，或一小时内刚提审、申请自测过；" +
			"不看 listings_refresh_minutes）；只给有 sync.manage 的人，别的为空数组。",
	}, fullSession()), s.getSyncSettings)
	huma.Register(api, s.op(huma.Operation{
		Method: http.MethodPut, Path: "/api/sync/settings", Summary: "修改拉取计划", Tags: []string{groupSync},
		Description: "五项一起提交（只带这五项；回答里另有 listings_fast，同 GET）。范围：默认间隔 5–1440 分钟，回补 1–120 天、0–23 点，作品列表刷新 10–1440 分钟" +
			"（有结果要等的账号不受它限制，按 5 分钟刷新，见 GET 的 listings_fast）。" +
			"超出范围时 400，错误代号是 bad_ 加上出错的字段名：bad_default_interval_minutes、bad_backfill_days、" +
			"bad_backfill_hour、bad_listings_refresh_minutes（几项都不对时报字段顺序里的第一项）。",
	}, need("sync.manage")), s.putSyncSettings)
	huma.Register(api, s.op(huma.Operation{
		Method: http.MethodGet, Path: "/api/sync/states", Summary: "拉取状态", Tags: []string{groupSync},
		Description: "每个\"组件 × 平台\"一行（含跳过拉取的），按组件 id、手机版在前。从未拉过的时间是 0、日期是空字符串。" +
			"synced_from、synced_to 只是拉过的范围，中间可能有没拉全的日子；实际拉全了没有看 covered_through、recent_missing_days、recent_disputed_days" +
			"（最近 62 天，按流水算：一天结束以后拉过才算拉全）。",
	}, need("sync.manage")), s.listSyncStates)
	huma.Register(api, s.op(huma.Operation{
		Method: http.MethodGet, Path: "/api/sync/runs", Summary: "最近的拉取记录", Tags: []string{groupSync},
		Description: "新的在前。由人发起的带着发起人现在的显示名和后台任务的编号（job_id）。",
	}, need("sync.manage")), s.listSyncRuns)
}

// okOrAccepted 是"拉完了回答 200（响应体 ok），等不及就回答 202（响应体是任务本身）"的两种响应在文档里的样子：
// 输出的 Body 是 any 时 Huma 推不出响应体，这里分别写上。
func okOrAccepted(api huma.API, ok any, okText string) map[string]*huma.Response {
	reg := api.OpenAPI().Components.Schemas
	media := func(v any) map[string]*huma.MediaType {
		return map[string]*huma.MediaType{"application/json": {Schema: reg.Schema(reflect.TypeOf(v), true, "")}}
	}
	return map[string]*huma.Response{
		"200": {Description: okText, Content: media(ok)},
		"202": {Description: "等不及，已转到后台：任务本身", Content: media(syncJobView{})},
	}
}

// syncStateView 是一个组件在一个平台上的拉取状态（web/src/types/flow.ts 的 SyncState）。0 / 空字符串 = 从未。
// 最后两项同 /api/sync/states：最近 62 天（flow.RecentDays）按流水实际拉全了的情况。
type syncStateView struct {
	ComponentID        int64  `json:"component_id"`
	Platform           string `json:"platform" enum:"pe,pc"`
	LastAttemptAt      int64  `json:"last_attempt_at"`
	LastSuccessAt      int64  `json:"last_success_at"`
	LastError          string `json:"last_error"`
	LastErrorCode      string `json:"last_error_code" doc:"last_error 的代号（同接口出错时的 code），界面按它分支：netease_orders_incomplete 网易给的订单不完整或自相矛盾、netease_orders_invalid 网易给的订单数值有问题、netease_error 网易出错或连不上（别的业务错误照它自己的 code）；没有错误、这个错误没有代号（平台的程序错误、比库里少的流水记成了争议）、拉取成功时 last_error 写着的「几天待核对」、或者是升级之前记下的错误时为空字符串"`
	Failures           int    `json:"failures" doc:"连续失败次数"`
	NextDueAt          int64  `json:"next_due_at"`
	SyncedFrom         string `json:"synced_from" doc:"已拉取过的最早日期（只说拉过，中间可能有没拉全的日子）"`
	SyncedTo           string `json:"synced_to" doc:"已拉取到的最新日期（不代表之前每天都拉全了）"`
	CoveredThrough     string `json:"covered_through" doc:"最近 62 天（含今天）里从第一天起连续拉全到的日期（有没裁决的争议的日子不打断它）；今天拉过就算到今天；第一天就没拉全的是空字符串"`
	RecentMissingDays  int    `json:"recent_missing_days" doc:"最近 62 天里（不含今天）没拉全的天数；有没裁决的流水争议的日子不算在里面（另见 recent_disputed_days）；0 = 没有缺口"`
	RecentDisputedDays int    `json:"recent_disputed_days" doc:"最近 62 天里（含今天）有没裁决的流水争议的天数：这些日子只能裁决（GET /api/flow/disputes），不算缺失"`
}

func toSyncStateView(componentID int64, platform string, st flow.State, cv flow.CoverageApart) syncStateView {
	return syncStateView{
		ComponentID: componentID, Platform: platform, LastAttemptAt: st.LastAttemptAt, LastSuccessAt: st.LastSuccessAt,
		LastError: st.LastError, LastErrorCode: st.LastErrorCode, Failures: st.Failures, NextDueAt: st.NextDueAt,
		SyncedFrom: string(st.SyncedFrom), SyncedTo: string(st.SyncedTo),
		CoveredThrough: string(cv.CoveredThrough), RecentMissingDays: cv.MissingDays, RecentDisputedDays: cv.DisputedDays,
	}
}

// syncView 是组件在平台 l 上的拉取状态：跳过拉取的平台为 nil；从未拉过的是全 0（最近 62 天全缺）。
// coverage 是 recentCoverage 取来的。
func syncView(componentID int64, l catalog.Listing, states map[int64]flow.State, coverage map[int64]flow.CoverageApart) *syncStateView {
	if l.SkipSync {
		return nil
	}
	v := toSyncStateView(componentID, l.Platform, states[l.ID], coverage[l.ID])
	return &v
}

// recentCoverage 一次取出这些组件各平台最近 62 天的覆盖情况（flow.RecentCoverageDisputesApart：有没裁决的争议的日子只算
// 争议、不算缺失；按日期索引读这段日子的流水行，
// 代价与组件个数无关，约为"全部 listing × 62 行"）。
func (s *Server) recentCoverage(ctx context.Context, components ...catalog.Component) (map[int64]flow.CoverageApart, error) {
	var ids []int64
	for _, c := range components {
		for _, p := range c.Platforms {
			ids = append(ids, p.ID)
		}
	}
	if len(ids) == 0 {
		return map[int64]flow.CoverageApart{}, nil
	}
	return s.deps.Flow.RecentCoverageDisputesApart(ctx, ids, s.today())
}

// syncSettingsView 是拉取计划的全局设置（web/src/types/flow.ts 的 FlowSettings）。
type syncSettingsView struct {
	Enabled                bool `json:"enabled" doc:"关掉后只响应手动拉取"`
	DefaultIntervalMinutes int  `json:"default_interval_minutes" doc:"没有单独设置的组件多久拉一次（分钟）"`
	BackfillDays           int  `json:"backfill_days" doc:"每日回补重拉最近多少天（修正退款）"`
	BackfillHour           int  `json:"backfill_hour" doc:"每天几点（北京时间）之后回补"`
	ListingsRefreshMinutes int  `json:"listings_refresh_minutes" doc:"多久刷新一次各账号的作品列表（分钟）。有结果要等的账号（有上架项在审核准备中、审核中、自测准备中，或一小时内刚提审、申请自测过）不看它，按 5 分钟刷新（见 listings_fast）"`
}

// syncSettingsOut 是拉取计划的回答：设置，加上此刻作品列表加快刷新的账号。
type syncSettingsOut struct {
	syncSettingsView
	ListingsFast []listingsFastView `json:"listings_fast" doc:"此刻作品列表按 5 分钟加快刷新的账号（flow.ListingsFastAt），按账号编号；只给有 sync.manage 的人，别的为空数组"`
}

// listingsFastView 是一个此刻作品列表加快刷新的账号（flow.ListingsFast）。
type listingsFastView struct {
	AccountID    int64    `json:"account_id"`
	EveryMinutes int      `json:"every_minutes" doc:"此刻按几分钟刷新（5）；刷新失败时照常退避，不按它"`
	Reasons      []string `json:"reasons" doc:"为什么加快，按下面的顺序：awaiting_result 有上架项在等网易出结果（审核准备中、审核中、自测准备中；自测中不算）；recent_operation 一小时内平台自己提审、申请自测过（网易接受了或结果不明）；recent_apply_review 镜像到的提审时间（apply_review_time）在一小时内（在网易网页上提审的也算）"`
	Awaiting     int      `json:"awaiting" doc:"在等网易出结果的上架项件数"`
	Until        *int64   `json:"until" doc:"只因刚提审、申请自测而加快时，加快到什么时候（Unix 秒）；有在等结果的上架项时为 null（等到结果出来）"`
}

func toSyncSettingsView(st flow.Settings) syncSettingsView {
	return syncSettingsView{
		Enabled: st.Enabled, DefaultIntervalMinutes: st.DefaultIntervalMinutes, BackfillDays: st.BackfillDays,
		BackfillHour: st.BackfillHour, ListingsRefreshMinutes: st.ListingsRefreshMinutes,
	}
}

// syncSettingsOutOf 拼拉取计划的回答；有 sync.manage 的人另带此刻加快刷新的账号。
func (s *Server) syncSettingsOutOf(ctx context.Context, st flow.Settings) (syncSettingsOut, error) {
	out := syncSettingsOut{syncSettingsView: toSyncSettingsView(st), ListingsFast: []listingsFastView{}}
	if !principalOf(ctx).Has("sync.manage") {
		return out, nil
	}
	fast, err := s.deps.Flow.ListingsFastAt(ctx, s.now())
	if err != nil {
		return out, err
	}
	for _, f := range fast {
		v := listingsFastView{AccountID: f.AccountID, EveryMinutes: int(flow.ListingsFastEvery / time.Minute), Reasons: []string{},
			Awaiting: f.Awaiting}
		if f.Awaiting > 0 {
			v.Reasons = append(v.Reasons, "awaiting_result")
		}
		if f.RecentOperation {
			v.Reasons = append(v.Reasons, "recent_operation")
		}
		if f.RecentApplyReview {
			v.Reasons = append(v.Reasons, "recent_apply_review")
		}
		if f.Until != 0 {
			until := f.Until
			v.Until = &until
		}
		out.ListingsFast = append(out.ListingsFast, v)
	}
	slices.SortFunc(out.ListingsFast, func(a, b listingsFastView) int { return cmp.Compare(a.AccountID, b.AccountID) })
	return out, nil
}

func (s *Server) getSyncSettings(ctx context.Context, _ *struct{}) (*body[syncSettingsOut], error) {
	st, err := s.deps.Flow.LoadSettings(ctx)
	if err != nil {
		return nil, err
	}
	out, err := s.syncSettingsOutOf(ctx, st)
	if err != nil {
		return nil, err
	}
	return respond(out), nil
}

type syncSettingsInput struct {
	Body syncSettingsView
}

func (s *Server) putSyncSettings(ctx context.Context, in *syncSettingsInput) (*body[syncSettingsOut], error) {
	st := flow.Settings{
		Enabled: in.Body.Enabled, DefaultIntervalMinutes: in.Body.DefaultIntervalMinutes, BackfillDays: in.Body.BackfillDays,
		BackfillHour: in.Body.BackfillHour, ListingsRefreshMinutes: in.Body.ListingsRefreshMinutes,
	}
	by := principalOf(ctx).UserID
	if err := s.deps.Flow.SaveSettings(ctx, st, &by); err != nil {
		return nil, err
	}
	out, err := s.syncSettingsOutOf(ctx, st)
	if err != nil {
		return nil, err
	}
	return respond(out), nil
}

// syncStateRow 是拉取状态页的一行：一个"组件 × 平台"的拉取状态（SyncState 的全部字段），
// 带上组件名、这个平台上的作品 ID、账号和这个平台的设置。
type syncStateRow struct {
	ComponentID   int64  `json:"component_id"`
	ComponentName string `json:"component_name"`
	ItemID        string `json:"item_id" doc:"这个平台上的作品自己的 ID（拿去网易查这一行用它）：电脑版的和手机版的不同"`
	AccountID     int64  `json:"account_id"`
	Platform      string `json:"platform" enum:"pe,pc"`
	SkipSync      bool   `json:"skip_sync" doc:"这个平台设成了跳过拉取"`
	MissingSince  *int64 `json:"missing_since" doc:"网易作品列表里已经看不到它的起始时间；null = 还在（看不到的不再拉取）"`
	NeverListed   bool   `json:"never_listed" doc:"这个平台从未上架（同组件列表的 platforms[].never_listed）"`
	LastAttemptAt int64  `json:"last_attempt_at"`
	LastSuccessAt int64  `json:"last_success_at"`
	LastError     string `json:"last_error"`
	LastErrorCode string `json:"last_error_code" doc:"last_error 的代号（同接口出错时的 code），界面按它分支：netease_orders_incomplete 网易给的订单不完整或自相矛盾、netease_orders_invalid 网易给的订单数值有问题、netease_error 网易出错或连不上（别的业务错误照它自己的 code）；没有错误、这个错误没有代号（平台的程序错误、比库里少的流水记成了争议）、拉取成功时 last_error 写着的「几天待核对」、或者是升级之前记下的错误时为空字符串"`
	Failures      int    `json:"failures" doc:"连续失败次数"`
	NextDueAt     int64  `json:"next_due_at"`
	SyncedFrom    string `json:"synced_from" doc:"拉过的最早日期（只说拉过，中间可能有没拉全的日子）"`
	SyncedTo      string `json:"synced_to" doc:"拉过的最晚日期（今天拉过一次就是今天，不代表之前每天都拉全了）"`
	// 最近 62 天（flow.RecentDays）按流水实际拉全了的情况。
	CoveredThrough     string `json:"covered_through" doc:"最近 62 天（含今天）里从第一天起连续拉全到的日期（有没裁决的争议的日子不打断它）；今天拉过就算到今天；第一天就没拉全的是空字符串"`
	RecentMissingDays  int    `json:"recent_missing_days" doc:"最近 62 天里（不含今天）没拉全的天数；有没裁决的流水争议的日子不算在里面（另见 recent_disputed_days）；0 = 没有缺口"`
	RecentDisputedDays int    `json:"recent_disputed_days" doc:"最近 62 天里（含今天）有没裁决的流水争议的天数：这些日子只能裁决（GET /api/flow/disputes），不算缺失"`
}

func (s *Server) listSyncStates(ctx context.Context, _ *struct{}) (*body[[]syncStateRow], error) {
	components, err := s.deps.Catalog.ListComponents(ctx)
	if err != nil {
		return nil, err
	}
	states, err := s.deps.Flow.States(ctx)
	if err != nil {
		return nil, err
	}
	var ids []int64
	for _, c := range components {
		for _, p := range c.Platforms {
			ids = append(ids, p.ID)
		}
	}
	coverage, err := s.deps.Flow.RecentCoverageDisputesApart(ctx, ids, s.today())
	if err != nil {
		return nil, err
	}
	out := []syncStateRow{}
	for _, c := range components {
		for _, p := range c.Platforms {
			st, cv := states[p.ID], coverage[p.ID]
			out = append(out, syncStateRow{
				ComponentID: c.ID, ComponentName: c.Name, ItemID: p.ItemID, AccountID: c.AccountID, Platform: p.Platform,
				SkipSync: p.SkipSync, MissingSince: p.MissingSince, NeverListed: p.NeverListed(),
				LastAttemptAt: st.LastAttemptAt, LastSuccessAt: st.LastSuccessAt, LastError: st.LastError, LastErrorCode: st.LastErrorCode,
				Failures: st.Failures, NextDueAt: st.NextDueAt, SyncedFrom: string(st.SyncedFrom), SyncedTo: string(st.SyncedTo),
				CoveredThrough: string(cv.CoveredThrough), RecentMissingDays: cv.MissingDays, RecentDisputedDays: cv.DisputedDays,
			})
		}
	}
	return respond(out), nil
}

type syncRunsInput struct {
	Limit int `query:"limit" minimum:"1" maximum:"200" default:"50" doc:"最多返回几条，1–200，默认 50"`
}

// syncRunView 是一次拉取的记录。
type syncRunView struct {
	ID                 int64   `json:"id"`
	Kind               string  `json:"kind" enum:"schedule,backfill,manual,listings" doc:"schedule 定时、backfill 每日回补、manual 手动、listings 刷新作品列表"`
	AccountID          *int64  `json:"account_id" doc:"哪个网易账号；null = 不限账号"`
	RequestedBy        *int64  `json:"requested_by" doc:"手动发起的账号 id；null = 系统，或发起的账号已删除（见 requested_by_deleted）"`
	RequestedByName    *string `json:"requested_by_name" doc:"发起人现在的显示名；requested_by 为 null 时为 null"`
	RequestedByDeleted bool    `json:"requested_by_deleted" doc:"发起人的账号已删除（requested_by 为 null）：界面显示「已删除的账号」（迁移 0027 之后删的才有）；系统发起的为 false"`
	JobID              *string `json:"job_id" doc:"由人发起的拉取所属的后台任务编号（GET /api/sync/jobs/{job_id}）；定时的、每日回补的为 null"`
	StartedAt          int64   `json:"started_at"`
	FinishedAt         *int64  `json:"finished_at" doc:"null = 还在跑"`
	Total              int     `json:"total"`
	Succeeded          int     `json:"succeeded"`
	Failed             int     `json:"failed"`
	Error              string  `json:"error" doc:"有代表性的一条错误；没有时为空字符串"`
}

// nonEmpty 把"空串表示没有"的值转成可空的值。
func nonEmpty(v string) *string {
	if v == "" {
		return nil
	}
	return &v
}

// nonZero 把"0 表示没有"的值转成可空的值。
func nonZero(v int64) *int64 {
	if v == 0 {
		return nil
	}
	return &v
}

func (s *Server) listSyncRuns(ctx context.Context, in *syncRunsInput) (*body[[]syncRunView], error) {
	runs, err := s.deps.Flow.RecentRuns(ctx, in.Limit)
	if err != nil {
		return nil, err
	}
	out := make([]syncRunView, 0, len(runs))
	for _, r := range runs {
		v := syncRunView{
			ID: r.ID, Kind: r.Kind, AccountID: nonZero(r.AccountID), RequestedBy: nonZero(r.RequestedBy), JobID: nonEmpty(r.JobID),
			StartedAt: r.StartedAt, FinishedAt: nonZero(r.FinishedAt), Total: r.Total, Succeeded: r.Succeeded,
			Failed: r.Failed, Error: r.Error, RequestedByDeleted: r.RequestedByDeleted,
		}
		if v.RequestedBy != nil {
			name := r.RequestedByName
			v.RequestedByName = &name
		}
		out = append(out, v)
	}
	return respond(out), nil
}

// ───────────────────────── 由人发起的拉取 ─────────────────────────

// errNeteaseUnavailable 与账号管理器说"账号不可用"时的回答相同（409 netease_unavailable，detail 是原因）。
func errNeteaseUnavailable(reason string) error {
	return apperr.New(http.StatusConflict, "netease_unavailable", reason)
}

// errAccountDisabled：停用的账号调度器根本不会去拉（连拉取记录都没有），先在这里说清楚。文案同账号管理器。
func errAccountDisabled() error { return errNeteaseUnavailable("网易账号已停用") }

// errIdentityBlocked：账号发现过另一个网易身份、还没用记下的身份核对成功（accounts.Account.IdentityBlocked），取数暂停。
// 代号、文案同账号管理器。
func errIdentityBlocked() error {
	return apperr.New(http.StatusConflict, "netease_identity_mismatch", "网易身份与这个账号记录的不一致，取数已暂停")
}

// fetchable 是由人发起取数之前对账号的检查：停用的、取数暂停的直接回答，不发起。
func fetchable(a *accounts.Account) error {
	switch {
	case !a.IsActive:
		return errAccountDisabled()
	case a.IdentityBlocked:
		return errIdentityBlocked()
	}
	return nil
}

func errPeriodNotStarted() error {
	return apperr.BadRequest("period_not_started", "这一期还没开始，没有流水可拉")
}

// oldPeriodDays：结算期结束超过这么多天，重新拉取要明确确认（网易保留多久以前的订单没人知道）。
const oldPeriodDays = 60

// errOldPeriodConfirm 的说明是给人看的（界面原样显示），只写事实，不写请求参数（参数在接口文档里）。
func errOldPeriodConfirm(end bjtime.Day, days int) error {
	return apperr.New(http.StatusConflict, "old_period_confirm", fmt.Sprintf(
		"这一期 %s 结束，已经过去 %d 天。网易给的某一天订单比库里少时，保留库里的值，记成流水争议。", end, days))
}

// periodSyncInput 是重新拉取一个结算期的请求：请求体可以不带。
type periodSyncInput struct {
	PeriodID int64 `path:"period_id"`
	Body     *struct {
		ConfirmOld bool `json:"confirm_old,omitempty" doc:"结算期结束超过 60 天时必须为 true 才发起"`
	}
}

// recentDays 是"最近一段"日期：今天往前"回补天数"那么长（含今天），同调度器手动拉取不给日期时的默认值。
func (s *Server) recentDays(ctx context.Context) (from, to bjtime.Day, err error) {
	st, err := s.deps.Flow.LoadSettings(ctx)
	if err != nil {
		return "", "", err
	}
	to = s.today()
	return to.AddDays(-(st.BackfillDays - 1)), to, nil
}

// syncResult 是一次立即拉取（SyncNow）的结果。aborted：服务退出、任务被取消，没拉完——调度器说的
// （Summary.Aborted），或者还没开始拉就因为取消出错了。
type syncResult struct {
	sum     flow.Summary
	err     error
	aborted bool
}

// runSync 以 p 的名义跑一次 SyncNow：p 记进拉取记录的"谁发起的"。调度器里出了程序错误（panic）时就地接住、按"服务器
// 内部错误"收尾（只记位置和堆栈，不记 panic 的值），调用方照常写审计：本期记录里看得到这一次。
func (s *Server) runSync(ctx context.Context, p *iam.Principal, f flow.Filter, from, to bjtime.Day) syncResult {
	return s.runSyncWith(ctx, p, f, from, to, false)
}

// runSyncWith 同 runSync；vanished 为真时补拉已经从网易作品列表消失的（SyncVanished）。
func (s *Server) runSyncWith(ctx context.Context, p *iam.Principal, f flow.Filter, from, to bjtime.Day, vanished bool) (r syncResult) {
	defer func() {
		if v := recover(); v != nil {
			s.jobs.guards.Report(s.log, "由人发起的拉取", v)
			r = syncResult{err: errInternal()}
		}
	}()
	by := p.UserID
	pull := s.deps.Syncer.SyncNow
	if vanished {
		pull = s.deps.Syncer.SyncVanished
	}
	sum, err := pull(ctx, f, from, to, &by)
	return syncResult{sum: sum, err: err, aborted: sum.Aborted || (err != nil && ctx.Err() != nil)}
}

// publicMessage 是能写进审计详情、给人看的出错原因：业务错误的说明；别的（数据库出错……）只说"服务器内部错误"，
// 真实原因只进日志。
func publicMessage(err error) string {
	if ae, ok := apperr.As(err); ok {
		return ae.Message
	}
	return errInternal().Detail
}

// publicCode 是 publicMessage 那条说明的代号：业务错误的 code，别的是 internal。
func publicCode(err error) string {
	if ae, ok := apperr.As(err); ok {
		return ae.Code
	}
	return "internal"
}

// unavailableDetail 是审计详情里的"因为不可用没拉的账号"：账号 id、名称（取不到时为空串）、原因、没拉的个数；
// 同样的内容也给任务的结果摘要（syncUnavailableView）。
func (s *Server) unavailableDetail(ctx context.Context, list []flow.UnavailableAccount) ([]map[string]any, []syncUnavailableView) {
	labels := map[int64]string{}
	if dir, err := s.accountDirectory(ctx); err == nil {
		labels = dir.labels
	}
	out := make([]map[string]any, 0, len(list))
	views := make([]syncUnavailableView, 0, len(list))
	for _, u := range list {
		out = append(out, map[string]any{"account_id": u.AccountID, "label": labels[u.AccountID], "reason": u.Reason, "skipped": u.Skipped})
		views = append(views, syncUnavailableView{AccountID: u.AccountID, AccountLabel: labels[u.AccountID], Reason: u.Reason, Skipped: u.Skipped})
	}
	return out, views
}

// finishSync 在一次由人发起的拉取结束后，以发起人 p 的名义写审计（谁、什么范围、结果摘要，因为账号不可用没拉的
// 账号也写上），并写日志：出错是 ERROR；有失败、有账号没拉、被取消是 WARN（被取消不是出错）；都成功是 INFO。
// 返回任务的结果摘要。
func (s *Server) finishSync(ctx context.Context, p *iam.Principal, action, target string, detail map[string]any, from, to bjtime.Day, r syncResult) *syncJobResultView {
	keep := context.WithoutCancel(ctx)
	result := &syncJobResultView{Total: r.sum.Total, Succeeded: r.sum.Succeeded, Failed: r.sum.Failed, Errors: r.sum.Errors,
		Aborted: r.aborted, RunIDs: r.sum.RunIDs}
	detail["from"], detail["to"] = string(from), string(to)
	detail["total"], detail["succeeded"], detail["failed"] = r.sum.Total, r.sum.Succeeded, r.sum.Failed
	if len(r.sum.Errors) > 0 {
		detail["errors"] = r.sum.Errors
	}
	if len(r.sum.Unavailable) > 0 {
		detail["unavailable"], result.Unavailable = s.unavailableDetail(keep, r.sum.Unavailable)
	}
	if r.aborted {
		detail["aborted"] = true
	}
	if r.sum.Total > 0 && len(r.sum.RunIDs) == 0 && !r.aborted && r.err == nil {
		// 拉取记录都没写成（数据库出错）：错误文字是数据库的，不放进结果摘要（同立即拉取一个组件的 500）。
		result.Errors, result.Error, result.ErrorCode = nil, errInternal().Detail, "internal"
	}
	attrs := []any{"action", action, "target", target, "from", string(from), "to", string(to), "user_id", p.UserID,
		"total", r.sum.Total, "succeeded", r.sum.Succeeded, "failed", r.sum.Failed}
	switch {
	case r.err != nil && !r.aborted:
		detail["error"] = publicMessage(r.err)
		result.Error, result.ErrorCode = publicMessage(r.err), publicCode(r.err)
		s.log.Error("拉取出错", append(attrs, "error", r.err.Error())...)
	case r.aborted || r.sum.Failed > 0 || len(r.sum.Errors) > 0 || len(r.sum.Unavailable) > 0:
		s.log.Warn("拉取没有全部成功", append(attrs, "aborted", r.aborted, "unavailable", len(r.sum.Unavailable),
			"errors", strings.Join(r.sum.Errors, "；"))...)
	default:
		s.log.Info("拉取完成", attrs...)
	}
	if err := s.record(ctx, p, action, target, detail); err != nil {
		s.log.Error("记录拉取的审计出错", "action", action, "target", target, "error", err.Error())
	}
	return result
}

// jobView 是一个任务在 GET /api/sync/jobs 里的样子的公共部分：发起人。范围、日期由调用方填，编号、状态、开始时间
// 由 jobs.start 填。
func jobView(p *iam.Principal) syncJobView {
	return syncJobView{RequestedBy: p.UserID, RequestedByName: p.DisplayName}
}

// componentSyncView 是立即拉取一个组件的结果（web/src/types/components.ts 的 ComponentSyncResult），多一个 done。
type componentSyncView struct {
	Done      bool     `json:"done" doc:"拉完了（200 时总是 true；等不及时回答的是 202 和任务本身）"`
	Total     int      `json:"total" doc:"要拉的「组件 × 平台」个数（跳过拉取的、网易作品列表里看不到的平台不拉）"`
	Succeeded int      `json:"succeeded"`
	Failed    int      `json:"failed"`
	Errors    []string `json:"errors" doc:"失败的原因，最多一条有代表性的；没有时是空数组"`
}

// componentSyncOut：200 时 Body 是 componentSyncView，202 时是 syncJobView（任务本身）。文档里的两种响应体见 okOrAccepted。
type componentSyncOut struct {
	Status int
	Body   any
}

func (s *Server) syncComponent(ctx context.Context, in *componentIDInput) (*componentSyncOut, error) {
	c, err := s.deps.Catalog.GetComponent(ctx, in.ComponentID)
	if err != nil {
		return nil, err
	}
	acct, err := s.deps.Accounts.Get(ctx, c.AccountID)
	if err != nil {
		return nil, err
	}
	if err := fetchable(acct); err != nil {
		return nil, err
	}
	from, to, err := s.recentDays(ctx)
	if err != nil {
		return nil, err
	}
	return s.runComponentJob(ctx, c, flow.Filter{ComponentID: c.ID}, from, to, false, actionSyncComponent,
		map[string]any{"component_id": c.ID, "account_id": c.AccountID})
}

type syncVanishedInput struct {
	ComponentID int64 `path:"component_id"`
	Body        struct {
		Platform string `json:"platform,omitempty" enum:"pe,pc" doc:"只补拉这个平台；不给时两个平台都看"`
		From     string `json:"from" format:"date" doc:"从这一天起（北京日期，含）"`
		To       string `json:"to" format:"date" doc:"到这一天（含）；每个平台另外只拉到它消失的那一天"`
	}
}

// maxVanishedDays 是一次补拉最多几天（同回补天数的上限）。
const maxVanishedDays = 120

func (s *Server) syncVanished(ctx context.Context, in *syncVanishedInput) (*componentSyncOut, error) {
	from, err := bjtime.Parse(in.Body.From)
	if err != nil {
		return nil, errInvalidParam("body.from")
	}
	to, err := bjtime.Parse(in.Body.To)
	if err != nil {
		return nil, errInvalidParam("body.to")
	}
	if from > to || from.DaysUntil(to) >= maxVanishedDays {
		return nil, errInvalidInput(fmt.Sprintf("日期要从早到晚，最多 %d 天", maxVanishedDays))
	}
	c, err := s.deps.Catalog.GetComponent(ctx, in.ComponentID)
	if err != nil {
		return nil, err
	}
	acct, err := s.deps.Accounts.Get(ctx, c.AccountID)
	if err != nil {
		return nil, err
	}
	if err := fetchable(acct); err != nil {
		return nil, err
	}
	f := flow.Filter{ComponentID: c.ID}
	if in.Body.Platform != "" {
		for _, l := range c.Platforms {
			if l.Platform == in.Body.Platform {
				f.ListingIDs = []int64{l.ID}
			}
		}
		if len(f.ListingIDs) == 0 {
			return nil, apperr.NotFound("这个平台上的作品")
		}
	}
	detail := map[string]any{"component_id": c.ID, "account_id": c.AccountID}
	if in.Body.Platform != "" {
		detail["platform"] = in.Body.Platform
	}
	return s.runComponentJob(ctx, c, f, from, to, true, actionSyncVanished, detail)
}

// runComponentJob 以一个组件为范围（和立即拉取这个组件同一个范围，不叠着跑）发起拉取：vanished 为真时补拉已经消失的
// （SyncVanished），否则拉还在列表里的（SyncNow）。拉完再回答；等不及（syncWait）就回答 202 和任务本身。
func (s *Server) runComponentJob(ctx context.Context, c *catalog.Component, f flow.Filter, from, to bjtime.Day, vanished bool,
	action string, detail map[string]any) (*componentSyncOut, error) {
	p := principalOf(ctx)
	target := strconv.FormatInt(c.ID, 10)
	view := jobView(p)
	view.Scope, view.ComponentID, view.AccountID, view.From, view.To = "component", &c.ID, &c.AccountID, string(from), string(to)
	view.ComponentName, view.ComponentItemID = &c.Name, &c.ItemID
	results := make(chan syncResult, 1)
	started, err := s.jobs.start("component:"+target, view, func(jctx context.Context) *syncJobResultView {
		r := s.runSyncWith(jctx, p, f, from, to, vanished)
		result := s.finishSync(jctx, p, action, target, detail, from, to, r)
		results <- r
		return result
	})
	if err != nil {
		return nil, err
	}
	r, done, err := await(ctx, results, s.syncWait)
	switch {
	case err != nil:
		return nil, err
	case !done:
		return &componentSyncOut{Status: http.StatusAccepted, Body: started}, nil
	case r.aborted:
		return nil, errShuttingDown()
	case r.err != nil:
		return nil, r.err
	case len(r.sum.Unavailable) > 0:
		// 调度器说这个账号不可用（没登录、会话失效又没能自动重新登录）：前端直接显示原因。
		return nil, errNeteaseUnavailable(r.sum.Unavailable[0].Reason)
	}
	if r.sum.Total > 0 && len(r.sum.RunIDs) == 0 {
		// 拉取记录都没写成（数据库出错）：错误文字是数据库的，不给前端。
		return nil, errors.New("立即拉取：" + strings.Join(r.sum.Errors, "；"))
	}
	errs := r.sum.Errors
	if errs == nil {
		errs = []string{}
	}
	return &componentSyncOut{Status: http.StatusOK, Body: componentSyncView{
		Done: true, Total: r.sum.Total, Succeeded: r.sum.Succeeded, Failed: r.sum.Failed, Errors: errs,
	}}, nil
}

type syncRunInput struct {
	Body *struct {
		AccountID *int64 `json:"account_id,omitempty" nullable:"true" doc:"只拉这个网易账号下的组件；不传、null 或者没有请求体是全部账号"`
	}
}

// 任务的状态。
const (
	jobRunning  = "running"
	jobFinished = "finished"
)

// syncJobView 是一个后台拉取任务：发起一批拉取时 202 的响应体（立即拉取一个组件、刷新作品列表等不及时的 202 也是它），
// GET /api/sync/jobs 列出的一项，也是 GET /api/sync/jobs/{job_id} 的回答。
type syncJobView struct {
	ID              string             `json:"id" doc:"任务编号（16 位十六进制）。拉取记录里的 job_id 就是它；GET /api/sync/jobs/{job_id} 查它的状态和结果"`
	Status          string             `json:"status" enum:"running,finished" doc:"running 还在跑（含排队等账号空出来）、finished 已结束（结果在 result）"`
	Scope           string             `json:"scope" enum:"all,account,period,component,listings" doc:"all 全部、account 某个网易账号、period 某个结算期、component 一个组件、listings 刷新一个账号的作品列表"`
	AccountID       *int64             `json:"account_id" doc:"scope 为 account、listings 时是哪个网易账号；component 时是组件所属的账号；否则为 null"`
	PeriodID        *int64             `json:"period_id" doc:"scope 为 period 时是哪个结算期，否则为 null"`
	PeriodLabel     *string            `json:"period_label" doc:"scope 为 period 时是结算期的名字，如 2026-11；否则为 null"`
	ComponentID     *int64             `json:"component_id" doc:"scope 为 component 时是哪个组件，否则为 null"`
	ComponentName   *string            `json:"component_name" doc:"scope 为 component 时是组件名（发起时的；可能为空字符串，界面退回显示 component_item_id）；否则为 null"`
	ComponentItemID *string            `json:"component_item_id" doc:"scope 为 component 时是组件的主 ID；否则为 null"`
	From            string             `json:"from" doc:"拉哪段日期（北京日期，含两端）；刷新作品列表没有日期，为空字符串"`
	To              string             `json:"to"`
	StartedAt       int64              `json:"started_at" doc:"发起的时间"`
	FinishedAt      *int64             `json:"finished_at" doc:"结束的时间；还在跑时为 null"`
	RequestedBy     int64              `json:"requested_by" doc:"发起人的账号 id"`
	RequestedByName string             `json:"requested_by_name" doc:"发起人发起时的显示名"`
	Result          *syncJobResultView `json:"result" doc:"结束以后的结果摘要；还在跑时为 null"`
}

// syncJobResultView 是一个任务结束以后的结果摘要。
type syncJobResultView struct {
	Total       int                   `json:"total" doc:"要拉的「组件 × 平台」个数；刷新作品列表是读了几个平台的列表"`
	Succeeded   int                   `json:"succeeded"`
	Failed      int                   `json:"failed"`
	Skipped     int                   `json:"skipped" doc:"没拉的个数（total − succeeded − failed）：账号不可用的（见 unavailable）、被中止时剩下的"`
	Unavailable []syncUnavailableView `json:"unavailable" doc:"因为账号不可用没拉的：账号、原因、没拉的个数；没有时为空数组"`
	Errors      []string              `json:"errors" doc:"失败、没拉的原因（每个账号最多一条有代表性的）；没有时为空数组"`
	Aborted     bool                  `json:"aborted" doc:"服务退出、任务被取消，没做完（已经做了的算数）"`
	Error       string                `json:"error" doc:"整个任务没能做下去的原因（业务错误的说明；别的只说「服务器内部错误」）；没有时为空字符串"`
	ErrorCode   string                `json:"error_code" doc:"error 的代号（同接口出错时的 code，如 netease_list_incomplete 网易作品列表不完整、netease_orders_invalid 网易给的订单数据有问题（502）、netease_error 网易出错、internal 服务器内部错误）；error 为空时为空字符串。界面按它分支，不要按 error 的文字"`
	RunIDs      []int64               `json:"run_ids" doc:"这个任务写下的拉取记录（/api/sync/runs 的 id）；没有时为空数组"`
	Listings    *listingsResultView   `json:"listings" doc:"刷新作品列表的结果（两个平台合计）；别的任务为 null"`
}

// normalize 补齐派生的数字和空数组（JSON 里是 []，不是 null）。
func (r *syncJobResultView) normalize() {
	r.Skipped = max(r.Total-r.Succeeded-r.Failed, 0)
	if r.Unavailable == nil {
		r.Unavailable = []syncUnavailableView{}
	}
	if r.Errors == nil {
		r.Errors = []string{}
	}
	if r.RunIDs == nil {
		r.RunIDs = []int64{}
	}
}

// syncUnavailableView 是因为不可用没拉的一个网易账号。
type syncUnavailableView struct {
	AccountID    int64  `json:"account_id"`
	AccountLabel string `json:"account_label" doc:"账号在平台里的名字；账号已删除时为空字符串"`
	Reason       string `json:"reason" doc:"不可用的原因，如「网易账号还没有登录」"`
	Skipped      int    `json:"skipped" doc:"这个账号下没拉的「组件 × 平台」个数"`
}

// listingsResultView 是刷新作品列表的镜像结果（catalog.MirrorResult，两个平台合计）。
type listingsResultView struct {
	NewComponents int `json:"new_components" doc:"新发现的组件"`
	Added         int `json:"added" doc:"作品新出现在某个平台上的（含新组件的）"`
	Updated       int `json:"updated" doc:"已经在列表里、刷新了网易侧信息的（含消失后又出现的）"`
	Renamed       int `json:"renamed" doc:"网易侧改了名、组件名跟着改了的"`
	Missing       int `json:"missing" doc:"这次起从网易作品列表里消失的"`
	Unseen        int `json:"unseen" doc:"这次完整的列表里没有、还没记消失的（连续两次完整的列表里都没有才记消失）"`
	Mismatched    int `json:"mismatched" doc:"没能按关联字段（relate_item_id）并入对应组件的电脑版作品"`
}

func (s *Server) listSyncJobs(context.Context, *struct{}) (*body[[]syncJobView], error) {
	return respond(s.jobs.list()), nil
}

type syncJobIDInput struct {
	JobID string `path:"job_id" maxLength:"64" doc:"任务编号"`
}

func (s *Server) getSyncJob(_ context.Context, in *syncJobIDInput) (*body[syncJobView], error) {
	v, ok := s.jobs.get(in.JobID)
	if !ok {
		return nil, apperr.NotFound("拉取任务")
	}
	return respond(v), nil
}

// batch 是一批在后台跑的拉取：范围（key，同一范围同一时间只有一个）、选中的"组件 × 平台"、审计的动作、对象和详情。
type batch struct {
	key            string
	filter         flow.Filter
	action, target string
	detail         map[string]any
	view           syncJobView
}

func (s *Server) startSyncRun(ctx context.Context, in *syncRunInput) (*body[syncJobView], error) {
	from, to, err := s.recentDays(ctx)
	if err != nil {
		return nil, err
	}
	if in.Body == nil || in.Body.AccountID == nil {
		return s.startBatch(ctx, batch{key: "all", action: actionSyncAll, detail: map[string]any{}, view: syncJobView{Scope: "all"}}, from, to)
	}
	acct, err := s.deps.Accounts.Get(ctx, *in.Body.AccountID)
	if err != nil {
		return nil, err
	}
	if err := fetchable(acct); err != nil {
		return nil, err
	}
	id := acct.ID
	return s.startBatch(ctx, batch{
		key: "account:" + strconv.FormatInt(id, 10), filter: flow.Filter{AccountID: id}, action: actionSyncAccount, target: acct.Label,
		detail: map[string]any{"account_id": id}, view: syncJobView{Scope: "account", AccountID: &id},
	}, from, to)
}

// startPeriodSync 重新拉取结算期的日期范围；还没过完的结算期只拉到今天（以后的日子没有流水，拉了反而会把
// "已拉取到"记成将来的日期）。
func (s *Server) startPeriodSync(ctx context.Context, in *periodSyncInput) (*body[syncJobView], error) {
	p, err := s.deps.Ledger.GetPeriod(ctx, in.PeriodID)
	if err != nil {
		return nil, err
	}
	today := s.today()
	if p.StartDay > today {
		return nil, errPeriodNotStarted()
	}
	if days := p.EndDay.DaysUntil(today); days > oldPeriodDays && (in.Body == nil || !in.Body.ConfirmOld) {
		return nil, errOldPeriodConfirm(p.EndDay, days)
	}
	id, label := p.ID, p.Label()
	return s.startBatch(ctx, batch{
		key: "period:" + strconv.FormatInt(id, 10), action: actionSyncPeriod, target: strconv.FormatInt(id, 10),
		detail: map[string]any{"period": label}, view: syncJobView{Scope: "period", PeriodID: &id, PeriodLabel: &label},
	}, p.StartDay, min(p.EndDay, today))
}

// startBatch 在后台发起一批拉取，立刻回答任务本身。拉完（或服务退出被取消）后以发起人的名义记审计。
func (s *Server) startBatch(ctx context.Context, b batch, from, to bjtime.Day) (*body[syncJobView], error) {
	p := principalOf(ctx)
	view := jobView(p)
	view.Scope, view.AccountID, view.PeriodID, view.PeriodLabel = b.view.Scope, b.view.AccountID, b.view.PeriodID, b.view.PeriodLabel
	view.From, view.To = string(from), string(to)
	started, err := s.jobs.start(b.key, view, func(jctx context.Context) *syncJobResultView {
		s.log.Info("后台拉取开始", "scope", b.key, "job", flow.JobOf(jctx), "from", string(from), "to", string(to), "user_id", p.UserID)
		return s.finishSync(jctx, p, b.action, b.target, b.detail, from, to, s.runSync(jctx, p, b.filter, from, to))
	})
	if err != nil {
		return nil, err
	}
	return respond(started), nil
}

// listingsRefreshView 是刷新一个账号作品列表的结果（catalog.MirrorResult，两个平台合计）。
type listingsRefreshView struct {
	Done          bool `json:"done" doc:"做完了（200 时总是 true；等不及时回答的是 202 和任务本身）"`
	NewComponents int  `json:"new_components" doc:"新发现的组件"`
	Added         int  `json:"added" doc:"作品新出现在某个平台上的（含新组件的）"`
	Updated       int  `json:"updated" doc:"已经在列表里、刷新了网易侧信息的（含消失后又出现的）"`
	Renamed       int  `json:"renamed" doc:"网易侧改了名、组件名跟着改了的"`
	Missing       int  `json:"missing" doc:"这次起从网易作品列表里消失的"`
	Unseen        int  `json:"unseen" doc:"这次完整的列表里没有、还没记消失的（连续两次完整的列表里都没有才记消失）"`
	Mismatched    int  `json:"mismatched" doc:"没能按关联字段（relate_item_id）并入对应组件的电脑版作品"`
}

// listingsRefreshOut：200 时 Body 是 listingsRefreshView，202 时是 syncJobView（任务本身）。
type listingsRefreshOut struct {
	Status int
	Body   any
}

// refreshResult 是一次刷新作品列表的结果。aborted：服务退出、被取消了（已经镜像了的平台算数）。
type refreshResult struct {
	res     catalog.MirrorResult
	err     error
	aborted bool
}

func (s *Server) refreshAccountListings(ctx context.Context, in *neteaseAccountIDInput) (*listingsRefreshOut, error) {
	acct, err := s.deps.Accounts.Get(ctx, in.AccountID)
	if err != nil {
		return nil, err
	}
	if acct.IdentityBlocked {
		return nil, errIdentityBlocked()
	}
	p := principalOf(ctx)
	view := jobView(p)
	view.Scope, view.AccountID = "listings", &acct.ID
	results := make(chan refreshResult, 1)
	started, err := s.jobs.start("listings:"+strconv.FormatInt(acct.ID, 10), view, func(jctx context.Context) *syncJobResultView {
		by := p.UserID
		// 人点的「刷新作品列表」：读网易排在后台前面（accounts.Foreground）。
		res, err := s.deps.Syncer.RefreshListings(accounts.Foreground(jctx), acct.ID, &by)
		r := refreshResult{res: res, err: err, aborted: err != nil && jctx.Err() != nil}
		result := s.finishRefresh(jctx, p, acct.ID, acct.Label, r)
		results <- r
		return result
	})
	if err != nil {
		return nil, err
	}
	r, done, err := await(ctx, results, s.syncWait)
	switch {
	case err != nil:
		return nil, err
	case !done:
		return &listingsRefreshOut{Status: http.StatusAccepted, Body: started}, nil
	case r.aborted:
		return nil, errShuttingDown()
	case r.err != nil:
		return nil, r.err
	}
	return &listingsRefreshOut{Status: http.StatusOK, Body: listingsRefreshView{
		Done: true, NewComponents: r.res.NewComponents, Added: r.res.Added, Updated: r.res.Updated, Renamed: r.res.Renamed,
		Missing: r.res.Missing, Unseen: r.res.Unseen, Mismatched: r.res.Mismatched,
	}}, nil
}

// finishRefresh 在刷新作品列表结束后以发起人的名义写审计和日志，返回任务的结果摘要（读了几个平台、成败按这个任务
// 写下的拉取记录算）。一个平台失败不影响另一个，所以出错、被取消时详情里也有已经镜像了的部分。被取消（服务退出）的
// 记 aborted，不算出错。
func (s *Server) finishRefresh(ctx context.Context, p *iam.Principal, accountID int64, label string, r refreshResult) *syncJobResultView {
	res := r.res
	result := &syncJobResultView{Aborted: r.aborted, Listings: &listingsResultView{NewComponents: res.NewComponents,
		Added: res.Added, Updated: res.Updated, Renamed: res.Renamed, Missing: res.Missing, Unseen: res.Unseen, Mismatched: res.Mismatched}}
	detail := map[string]any{"account_id": accountID, "new_components": res.NewComponents, "added": res.Added,
		"updated": res.Updated, "renamed": res.Renamed, "missing": res.Missing, "unseen": res.Unseen, "mismatched": res.Mismatched}
	unavailable := false
	switch {
	case r.aborted:
		detail["aborted"] = true
		s.log.Warn("刷新作品列表被中止", "account", accountID, "user_id", p.UserID)
	case errors.Is(r.err, flow.ErrAccountUnavailable):
		// 同一批拉取：账号不可用记成"没拉"（unavailable），不算整个任务出错。
		unavailable = true
		detail["unavailable"] = []map[string]any{{"account_id": accountID, "label": label, "reason": publicMessage(r.err)}}
		s.log.Warn("刷新作品列表没做：网易账号不可用", "account", accountID, "user_id", p.UserID, "error", r.err.Error())
	case r.err != nil:
		detail["error"] = publicMessage(r.err)
		result.Error, result.ErrorCode = publicMessage(r.err), publicCode(r.err)
		s.log.Warn("刷新作品列表出错", "account", accountID, "user_id", p.UserID, "error", r.err.Error())
	default:
		s.log.Info("刷新作品列表完成", "account", accountID, "user_id", p.UserID, "new_components", res.NewComponents,
			"missing", res.Missing, "unseen", res.Unseen, "mismatched", res.Mismatched)
	}
	if err := s.record(ctx, p, actionSyncListings, label, detail); err != nil {
		s.log.Error("记录拉取的审计出错", "action", actionSyncListings, "target", label, "error", err.Error())
	}
	runs, err := s.deps.Flow.RunsOfJob(context.WithoutCancel(ctx), flow.JobOf(ctx))
	if err != nil {
		s.log.Error("读取任务的拉取记录出错", "job", flow.JobOf(ctx), "error", err.Error())
	}
	for _, run := range runs {
		result.RunIDs = append(result.RunIDs, run.ID)
		result.Total += run.Total
		result.Succeeded += run.Succeeded
		result.Failed += run.Failed
		if run.Error != "" && !r.aborted {
			result.Errors = append(result.Errors, run.Error)
		}
	}
	if unavailable {
		result.Unavailable = []syncUnavailableView{{AccountID: accountID, AccountLabel: label, Reason: publicMessage(r.err),
			Skipped: max(result.Total-result.Succeeded-result.Failed, 0)}}
	}
	return result
}
