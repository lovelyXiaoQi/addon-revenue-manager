package api

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"arris/internal/apperr"
	"arris/internal/netease"
	"arris/internal/promotions"
)

// 推广位查询权限覆盖所有开发者，和管理网易账号分开。不开放给个人访问令牌。
func (s *Server) routesPromotions(api huma.API) {
	op := func(path, summary, description string) huma.Operation {
		return s.op(huma.Operation{Method: http.MethodGet, Path: path, Summary: summary, Description: description, Tags: []string{"推广位"}}, need("promotions.view"))
	}
	huma.Register(api, s.op(huma.Operation{Method: http.MethodGet, Path: "/api/promotions/accounts", Summary: "推广位查询账号",
		Description: "仅返回启用的网易账号编号与名称。只有负责人素材权限的用户只见自己负责的手机版组件所属的账号。", Tags: []string{"推广位"}},
		needAnyOrScope([]string{"promotions.view"}, "promotions.materials")), s.promotionAccounts)
	huma.Register(api, op("/api/promotions/{account_id}", "推广位申请记录、资格与排期预演", "实时读取一个开发者两端的普通申请记录、手机版资源中心的展示周和组件资格。申请编号和作品编号均为字符串。remaining 按展示周跨端估算，特殊档期归属未知时为 null。近期记录是提示，不代表名额。preview 按本地素材和账号规则预演各展示周，不返回图文内容，不上传或提交。每个账号最多突发两次，每 30 秒恢复一次，新受理的申请核实后刷新查询额度。"), s.getPromotions)
	s.routesPromotionMaterials(api)
	s.routesPromotionApplications(api)
	s.routesPromotionSchedule(api)
}

func (s *Server) promotionAccounts(ctx context.Context, _ *struct{}) (*body[[]promotions.Account], error) {
	e := promotionEditor(ctx)
	out, err := s.deps.Promotions.Accounts(ctx, e.All || principalOf(ctx).Has("promotions.view"), e.MemberID)
	if err != nil {
		return nil, err
	}
	return respond(out), nil
}

type promotionInput struct {
	AccountID int64 `path:"account_id" minimum:"1"`
}

type promotionSnapshotInput struct {
	AccountID int64 `path:"account_id" minimum:"1"`
	Recent    bool  `query:"prefer_recent" doc:"页面切换时可复用 30 秒以内的同账号完整查询，仍按当前本地规则重算"`
}

// 已核实的新申请会立即改变记录和余量。只在回读成功后给新一版记录单独的读取额度。
type promotionRevision struct {
	account, accepted int64
}

type promotionView struct {
	AccountID int64                 `json:"account_id"`
	FetchedAt int64                 `json:"fetched_at" doc:"读取完成的 Unix 秒"`
	Preview   promotions.PreviewSet `json:"preview"`
	promotions.Snapshot
}

// 只缓存完整的只读原始快照。不能缓存含素材版本的排期，也不能把它用于授权或真正的发送。
type recentPromotions struct {
	mu        sync.Mutex
	byAccount map[int64]recentPromotion
}
type recentPromotion struct {
	revision promotionRevision
	identity string
	login    int64
	at       time.Time
	data     *promotions.Snapshot
}

// promotionReadOrder 给每个账号读网易的请求按开始的先后排号（同一个进程里递增，重启从零开始也没关系）。读完写结果（待更正、
// 缓存）时在同一把锁里比较：比这个账号已经写下结果的那次开始得早的，就不写了——它读到的网易状态更旧，晚完成也不能覆盖。
type promotionReadOrder struct {
	mu      sync.Mutex
	issued  map[int64]uint64 // 每个账号发出去的最大号
	written map[int64]uint64 // 每个账号已经写下结果的那次的号
}

// take 在读网易之前取号。
func (o *promotionReadOrder) take(account int64) uint64 {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.issued == nil {
		o.issued, o.written = map[int64]uint64{}, map[int64]uint64{}
	}
	o.issued[account]++
	return o.issued[account]
}

// settle 在锁里比较：ticket 比这个账号已经写下结果的旧，返回 false、不调用 write；否则调用 write。ok 为真（这次读成功了）
// 时记下 ticket；读失败的不占位置，不挡开始得更早、后来读成功的那次。
func (o *promotionReadOrder) settle(account int64, ticket uint64, ok bool, write func()) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	if ticket < o.written[account] {
		return false
	}
	write()
	if ok {
		o.written[account] = ticket
	}
	return true
}

func (c *recentPromotions) lookup(key recentPromotion, now time.Time) *recentPromotion {
	c.mu.Lock()
	defer c.mu.Unlock()
	v, ok := c.byAccount[key.revision.account]
	if !ok || v.identity != key.identity || v.login != key.login || v.revision != key.revision ||
		now.Before(v.at) || now.Sub(v.at) >= 30*time.Second {
		return nil
	}
	return &v
}
func (c *recentPromotions) put(v recentPromotion) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.byAccount == nil {
		c.byAccount = map[int64]recentPromotion{}
	}
	for id, cached := range c.byAccount {
		if v.at.Sub(cached.at) >= 30*time.Second {
			delete(c.byAccount, id)
		}
	}
	if v.data == nil {
		delete(c.byAccount, v.revision.account)
		return
	}
	c.byAccount[v.revision.account] = v
}

func (s *Server) getPromotions(ctx context.Context, in *promotionSnapshotInput) (*body[promotionView], error) {
	a, err := s.deps.Accounts.Get(ctx, in.AccountID)
	if err != nil {
		return nil, err
	}
	if !a.IsActive {
		return nil, apperr.New(http.StatusConflict, "netease_unavailable", "网易账号已停用")
	}
	last := recentPromotion{revision: promotionRevision{account: in.AccountID}}
	if err := s.deps.Promotions.DB.QueryRowContext(ctx,
		`SELECT COALESCE(netease_user_id,''),COALESCE(last_login_at,0),(SELECT COUNT(*) FROM promotion_applications WHERE account_id=? AND state='done')
		 FROM netease_accounts WHERE id=?`, in.AccountID, in.AccountID).Scan(&last.identity, &last.login, &last.revision.accepted); err != nil {
		return nil, err
	}
	if in.Recent && !a.IdentityBlocked && a.SessionState != "expired" && last.identity != "" {
		if cached := s.promotionCache.lookup(last, s.now()); cached != nil {
			return s.promotionResult(ctx, in.AccountID, cached.data, cached.at)
		}
	}
	if ok, wait := s.promotionReads.take(last.revision); !ok {
		return nil, errRateLimited(wait)
	}
	// 在 HTTP 写超时前结束；未读全的记录不能参与名额计算。
	ctx, cancel := context.WithTimeout(ctx, 100*time.Second)
	defer cancel()
	ticket := s.promotionOrder.take(in.AccountID)
	result, err := s.deps.Accounts.ReadPromotions(ctx, in.AccountID)
	last.at = s.now()
	if err == nil {
		last.data = result
	}
	// 同一账号几个人几乎同时刷新时，按读取开始的先后：开始得晚的已经写下了，开始得早、完成得晚的这次就不写（它读到的更旧）。
	// 这次的结果照样返回给这次的请求。
	s.promotionOrder.settle(in.AccountID, ticket, err == nil, func() {
		if err == nil {
			// 完整读到的记录：记下网易要求更正的那些（总览的待处理、侧栏角标用）。记不下只记日志，这次查询照样返回。
			if err := s.deps.Promotions.NoteCorrections(ctx, in.AccountID, result.Applications); err != nil {
				s.log.Error("记下推广位的待更正出错", "account", in.AccountID, "error", err.Error())
			}
		}
		s.promotionCache.put(last)
	})
	if err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return nil, apperr.New(http.StatusGatewayTimeout, "promotion_timeout", "推广位查询超时，记录未读全")
		}
		return nil, err
	}
	return s.promotionResult(ctx, in.AccountID, result, last.at)
}

func (s *Server) promotionResult(ctx context.Context, account int64, result *promotions.Snapshot, at time.Time) (*body[promotionView], error) {
	preview, err := s.deps.Promotions.Preview(ctx, account, result, s.now())
	if err != nil {
		return nil, err
	}
	// 只有完整读取成功后才返回快照，空列表始终按数组序列化。
	snapshot := *result
	if snapshot.Applications == nil {
		snapshot.Applications = []netease.PromotionApplication{}
	}
	if snapshot.Items == nil {
		snapshot.Items = []netease.PromotionItem{}
	}
	if snapshot.Weeks == nil {
		snapshot.Weeks = []promotions.Week{}
	}
	return respond(promotionView{AccountID: account, FetchedAt: at.Unix(), Preview: preview, Snapshot: snapshot}), nil
}
