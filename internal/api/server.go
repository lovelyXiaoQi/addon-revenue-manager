// Package api 是 HTTP 层：把请求翻译成对业务包的调用，再把结果和错误写回去。
//
// 文件分工：
//
//   - server.go     依赖（Deps）、组装（New）、中间件链、接口与前端的分流、接口组清单；
//   - middleware.go 请求日志、panic 恢复、请求体上限、来访 IP、来源检查、登录检查、CSRF 检查；
//   - access.go     接口的访问要求（public / signedIn / fullSession / need / needAny / needScope）和 s.op；
//   - context.go    请求状态：当前用户（principalOf）、来访端（clientOf）、数据范围（scopeOf）；
//   - errors.go     统一错误格式 {"code", "detail"}，改写 Huma 自带的错误；
//   - cookie.go     会话 Cookie 的写入、更换、清除；
//   - security.go   安全响应头（及按路由覆盖）、来源检查、来访 IP；
//   - frontend.go   前端文件与登录页隔离；
//   - nullable.go   修改请求里能区分"没传 / null / 值"的字段；
//   - audit_hook.go 交给业务包的审计回调（AuditHook），以及这一层自己写审计用的 record；
//   - tokens.go     个人访问令牌：认令牌、接口白名单（tokenWhitelist）、认错的限次；管理接口在 routes_tokens.go；
//   - services.go   网易账号管理器、拉取调度器、通知、QQ 机器人的运行时在这一层的接口（AccountService、SyncService、
//     NotifyService、QQService）；
//   - jobs.go       请求之外跑的拉取任务（立即拉取、刷新作品列表）：同一范围只跑一个，跟着服务退出；
//   - lookup.go     拼响应用的网易账号信息，以及按结算期读审计（审计包没有按对象读的方法）；
//   - routes_qq.go  本人的 QQ 绑定（QQ 群内查询的身份，internal/qqcmd）；
//   - routes_notify_qq.go  通知设置里的 QQ 机器人（internal/qqchan）；
//   - routes_notify_qq_ai.go  QQ 机器人的模糊指令识别（internal/qqai）；
//   - routes_*.go   接口组，每组一个文件。
//
// 加一组接口：新建 routes_xxx.go，写一个 (s *Server) routesXxx(api huma.API) 方法，在里面用
// huma.Register(api, s.op(操作, 访问要求), 处理函数) 登记；再把它加进 registerRoutes 的清单；
// 用到新的业务服务就在 Deps 里加一个字段。处理函数直接返回业务包的错误即可。
// 写操作的审计不用在处理函数里写：业务包在自己的事务里调用 AuditHook，操作人取自请求的 ctx。
// 例外是网易账号的操作和立即拉取：账号管理器、调度器不写审计，由处理函数在操作之后用 s.record 写。
package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"path"
	"reflect"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"

	"arris/internal/accounts"
	"arris/internal/bjtime"
	"arris/internal/brand"
	"arris/internal/catalog"
	"arris/internal/clientdist"
	"arris/internal/config"
	"arris/internal/flow"
	"arris/internal/iam"
	"arris/internal/ledger"
	"arris/internal/promotions"
	"arris/internal/qqcmd"
	"arris/internal/statements"
	"arris/internal/submissions"
	"arris/internal/works"
)

// maxBodyBytes 是普通 JSON 的请求体上限。传一片、推广素材单独限大小。
const maxBodyBytes = 1 << 20

func bodyLimit(r *http.Request) int64 {
	if isChunkUpload(r) {
		return chunkBodyLimit
	}
	if r.Method == http.MethodPut {
		if rest, ok := strings.CutPrefix(r.URL.EscapedPath(), "/api/promotions/"); ok {
			if a, c, ok := strings.Cut(rest, "/materials/"); ok && a != "" && c != "" && !strings.Contains(a+c, "/") {
				return promotionBodyLimit
			}
		}
	}
	return maxBodyBytes
}

// isChunkUpload：是不是"传一片"（PUT /api/uploads/{upload_id}，只有一段编号）。
func isChunkUpload(r *http.Request) bool {
	if r.Method != http.MethodPut {
		return false
	}
	rest, ok := strings.CutPrefix(r.URL.EscapedPath(), "/api/uploads/")
	return ok && rest != "" && !strings.Contains(rest, "/")
}

// rawRoute 登记一个不经过 Huma 的接口（传一片要边读请求体边写盘，取文件要支持 Range）：访问要求照 s.op 的规则检查（在读
// 请求体之前），处理函数返回的错误照统一格式写（已经开始写响应时只记日志）。接口文档用 OpenAPI().AddOperation 补上。
func (s *Server) rawRoute(op huma.Operation, r rule, h func(w http.ResponseWriter, req *http.Request) error) {
	if err := r.validate(); err != nil || r.public {
		panic(fmt.Sprintf("api: 接口 %s %s: 访问要求不对（%v）", op.Method, op.Path, err))
	}
	if op.OperationID == "" {
		op.OperationID = operationID(op.Method, op.Path)
	}
	if op.Description != "" {
		op.Description += "\n\n"
	}
	op.Description += r.describe()
	s.noteTokenRoute(op.Method, op.Path, r)
	if op.Responses == nil {
		op.Responses = map[string]*huma.Response{"200": {Description: "成功"}}
	}
	s.api.OpenAPI().AddOperation(&op)
	s.apiMux.HandleFunc(op.Method+" "+op.Path, func(w http.ResponseWriter, req *http.Request) {
		ctx := req.Context()
		p := principalOf(ctx)
		if p == nil {
			writeError(w, errNotLoggedIn())
			return
		}
		if err := r.check(p); err != nil {
			writeError(w, toHTTPError(ctx, err))
			return
		}
		if err := h(w, req); err != nil {
			if st := stateOf(ctx); st.response != nil && st.response.status != 0 {
				st.fail(err)
				return
			}
			writeError(w, toHTTPError(ctx, err))
		}
	})
}

// Deps 是 HTTP 层用到的全部依赖，由 cmd/arris 组装好传给 New；测试里换成测试用的实例。
// 加业务接口时，用到新的服务就在这里加字段，处理函数里用 s.deps.Xxx（例如结算期接口用 s.deps.Ledger）。
type Deps struct {
	Config config.Config
	IAM    *iam.Service
	// 业务服务。三个都必须有，并且都接上了审计回调（Audit 字段，用 AuditHook 生成），New 会检查：
	// 由人发起的修改要和它的审计行在同一个事务里，漏接了就会悄悄不记审计。
	// 组件服务的时钟（Catalog.Now）也是这一层判断"今天"用的时钟。
	Catalog *catalog.Store
	Flow    *flow.Store
	Ledger  *ledger.Service
	// Accounts 是网易账号管理器，Syncer 是拉取调度器，Notify 是通知（正式运行时是 *accounts.Manager、*flow.Syncer、
	// *notify.Service）。都必须有。
	Accounts AccountService
	Syncer   SyncService
	Notify   NotifyService
	// QQ 是 QQ 机器人的运行时（正式运行时是 *qqchan.Runtime）：通知设置里的 QQ 机器人、总览的待处理事项用。必须有（没配置
	// 机器人时它自己不连，接口照常回答"未配置"）。
	QQ QQService
	// QQBindings 是 QQ 群内查询的绑定存取（本人的 QQ 绑定接口用）；nil 时用账号服务的库（IAM.DB）、服务器密钥（IAM.Box）和
	// 这一层的时钟。
	QQBindings *qqcmd.Bindings
	// QQAI 是 QQ 机器人的模糊指令识别（正式运行时是 *qqai.Service，和接到群内指令上的识别器是同一个）。nil 时它的接口回答 503。
	QQAI QQAIService
	// Submissions 是提交单和文件暂存（二期的上传与审批）。必须有，并且接上了审计回调（Audit）。
	Submissions *submissions.Store
	// Works 是作品操作（二期 2.5：提审、撤回提审）。nil 时用组件服务的库和时钟新建一个（接上审计回调，不接网易：写操作回
	// sender_unavailable）；给了的要接上审计回调。
	Works *works.Store
	// Statements 是网易结算单和收益预估的设定（正式运行时由 cmd/arris 接上后台读取和通知）。nil 时用组件服务的库和时钟新建一个
	// （接上审计回调，不读网易）；给了的要接上审计回调。
	Statements *statements.Store
	// Brand 是团队名称和图标（b150）。nil 时用组件服务的库和时钟新建一个（接上审计回调）；给了的要接上审计回调。
	Brand *brand.Store
	// Promotions 使用组件库的同一份数据库，授权和版本更新在同一事务内核对。
	Promotions *promotions.Store
	// Connection 是连网易的设置（出口、请求间隔）接到运行中的出口和账号管理器上的那一处（正式运行时由 cmd/arris 接上真的出口、
	// 账号管理器）。nil 时新建一个不配置中转、不连外网的（见 defaultConnection）；给了的要接上审计回调。
	Connection *accounts.Connection
	// Clients 是这一版带的命令行客户端（发布包的 clients/）。nil 时没有（GET /api/client/latest 回空的 files）。
	Clients *clientdist.Store
	// SyncWait 是"立即拉取一个组件""刷新作品列表"最多等多久再回答，过了就转到后台；0 = 90 秒。
	SyncWait time.Duration
	// WriteBurst、WriteRefill 是按会话的写请求限速（见 ratelimit.go）：桶的大小、每秒补几个；0 = 默认（30、1）。
	// AccountWriteBurst、AccountWriteRefill 是按账号的；0 = 默认（60、1）。
	WriteBurst         int
	WriteRefill        float64
	AccountWriteBurst  int
	AccountWriteRefill float64
	// Frontend 是前端构建产物的根目录（index.html、login.html、assets/、.vite/manifest.json）。
	// nil 表示不提供前端文件、只有接口（例如没构建前端的开发环境）。
	Frontend fs.FS
	// FrontendLive 为真时每个请求都从 Frontend 重新读两个页面和清单（ARRIS_FRONTEND_DIST 模式：换了前端不用重启）。
	FrontendLive bool
	// Logger 写请求日志和服务器内部错误的真实原因。nil 时不写。
	Logger *slog.Logger
	// Version 写进 OpenAPI 文档。
	Version string
}

// Server 是组装好的整个处理链：中间件、接口（Huma 接在标准库的 ServeMux 上）、前端文件，
// 以及请求之外跑的拉取任务（jobs）。服务退出前调用 Close。
type Server struct {
	deps     Deps
	log      *slog.Logger
	api      huma.API
	apiMux   *http.ServeMux
	frontend *Frontend
	// public 是不需要登录的接口（"方法 路径"），登记接口时由 public() 收集；optional 是其中带着有效会话时照常加载的
	// （optionalSession()）。
	public   map[string]bool
	optional map[string]bool
	handler  http.Handler
	jobs     *jobs
	syncWait time.Duration
	// writes 是写请求的限速，按会话（或访问令牌）、按账号（见 ratelimit.go）。
	writes *writeLimiter
	// tokenRoutes 是个人访问令牌能打的接口："方法 路径模板" → 要的范围（空串 = 只接令牌、任何范围），登记接口时由
	// viaToken / tokenOnlyRule 收集，New 核对它和 tokenWhitelist 一致（见 tokens.go）。tokenReads 是令牌读请求的限速（按令牌），
	// tokenFails 是认令牌失败的限次（按来访地址）。
	tokenRoutes map[string]string
	tokenReads  *keyLimiter[int64]
	tokenFails  *keyLimiter[string]
	// reads 是几个算起来贵的只读接口的按人限速（见 readLimiter）；results 是它们算好的结果的缓存（见 resultCache）。
	reads   *readLimiter
	results resultCache
	// connTests 是测连网易的出口的按人限速（见 routes_netease_conn.go）。
	connTests *keyLimiter[int64]
	// 推广位一次要翻两端的多页申请记录，同一网易账号的查询共用限额。
	promotionReads  *keyLimiter[promotionRevision]
	promotionChecks *keyLimiter[int64]
	promotionSender *promotions.Sender
	promotionCache  recentPromotions
	promotionOrder  promotionReadOrder
	// clientDownloads 是下载命令行工具的按人限速（见 routes_client.go）。
	clientDownloads *keyLimiter[int64]
	// proxyWarn 控制"受信代理没带来访地址"的告警频率（见 identifyClient）。
	proxyWarn *proxyWarning
	// chunkIdle、downloadIdle 是传一片、取文件按最低速率判死的期限（submissions.ChunkIdle、DownloadIdle；测试里调小）。
	chunkIdle    time.Duration
	downloadIdle time.Duration
}

// New 组装处理链。前端文件不完整（缺少 index.html、login.html 或 Vite 清单）时报错。
func New(d Deps) (*Server, error) {
	if d.IAM == nil {
		return nil, errors.New("api: 缺少账号服务（Deps.IAM）")
	}
	if d.Catalog == nil || d.Flow == nil || d.Ledger == nil {
		return nil, errors.New("api: 缺少业务服务（Deps.Catalog、Deps.Flow、Deps.Ledger）")
	}
	if d.Catalog.Audit == nil || d.Flow.Audit == nil || d.Ledger.Audit == nil {
		return nil, errors.New("api: 业务服务没有接上审计回调（用 api.AuditHook 设置各自的 Audit）")
	}
	if d.Accounts == nil || d.Syncer == nil {
		return nil, errors.New("api: 缺少网易账号管理器（Deps.Accounts）或拉取调度器（Deps.Syncer）")
	}
	if d.Notify == nil {
		return nil, errors.New("api: 缺少通知（Deps.Notify）")
	}
	if d.QQ == nil {
		return nil, errors.New("api: 缺少 QQ 机器人的运行时（Deps.QQ）")
	}
	if d.Submissions == nil || d.Submissions.Audit == nil || d.Submissions.Gate == nil || d.Submissions.Downloads == nil {
		return nil, errors.New("api: 缺少提交单（Deps.Submissions），或者它没有接上审计回调、分片和下载的并发上限")
	}
	if d.Works == nil {
		d.Works = works.New(d.Catalog.DB)
		d.Works.Now, d.Works.Catalog, d.Works.Audit = d.Catalog.Now, d.Catalog, AuditHook(d.Catalog.Now)
	}
	if d.Works.Audit == nil {
		return nil, errors.New("api: 作品操作（Deps.Works）没有接上审计回调")
	}
	if d.Statements == nil {
		d.Statements = statements.New(d.Catalog.DB)
		d.Statements.Now = d.Catalog.Now
		d.Statements.Audit = AuditHook(d.Catalog.Now)
	}
	if d.Statements.Audit == nil {
		return nil, errors.New("api: 结算单（Deps.Statements）没有接上审计回调")
	}
	if d.Brand == nil {
		d.Brand = &brand.Store{DB: d.Catalog.DB, Now: d.Catalog.Now, Audit: AuditHook(d.Catalog.Now)}
	}
	if d.Promotions == nil {
		d.Promotions = &promotions.Store{DB: d.Catalog.DB, Now: d.Catalog.Now, Audit: AuditHook(d.Catalog.Now)}
	}
	if d.Promotions.DB != d.Catalog.DB || d.Promotions.Now == nil || d.Promotions.Audit == nil {
		return nil, errors.New("api: 推广素材（Deps.Promotions）缺少组件库、时钟或审计回调")
	}
	if d.Brand.Audit == nil || d.Brand.DB == nil {
		return nil, errors.New("api: 团队名称和图标（Deps.Brand）缺少库或审计回调")
	}
	brand.DefaultIcon() // 默认图标在启动时画好
	if d.Connection == nil {
		d.Connection = defaultConnection(d)
	}
	if d.Clients == nil {
		d.Clients = &clientdist.Store{Fallback: d.Version}
	}
	if d.Clients.Log == nil {
		d.Clients.Log = d.Logger
	}
	if d.Connection.Audit == nil || d.Connection.Egress == nil || d.Connection.DB == nil {
		return nil, errors.New("api: 连网易的设置（Deps.Connection）缺少库、出口或审计回调")
	}
	log := d.Logger
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	s := &Server{deps: d, log: log, apiMux: http.NewServeMux(), public: map[string]bool{}, optional: map[string]bool{},
		syncWait: d.SyncWait, writes: newWriteLimiter(d.IAM.Now, d.WriteBurst, d.WriteRefill, d.AccountWriteBurst, d.AccountWriteRefill),
		reads:           newReadLimiter(d.IAM.Now),
		connTests:       newKeyLimiter[int64](d.IAM.Now, bucketSpec{burst: egressTestBurst, refill: egressTestRefill}, tokenLimiterKeys),
		promotionReads:  newKeyLimiter[promotionRevision](d.IAM.Now, bucketSpec{burst: 2, refill: 1.0 / 30}, tokenLimiterKeys),
		promotionChecks: newKeyLimiter[int64](d.IAM.Now, bucketSpec{burst: 3, refill: 1.0 / 15}, tokenLimiterKeys),
		tokenRoutes:     map[string]string{},
		tokenReads:      newKeyLimiter[int64](d.IAM.Now, bucketSpec{burst: tokenReadBurst, refill: tokenReadRefill}, tokenLimiterKeys),
		tokenFails:      newKeyLimiter[string](d.IAM.Now, bucketSpec{burst: tokenFailBurst, refill: tokenFailRefill}, tokenLimiterKeys),
		proxyWarn:       &proxyWarning{}, chunkIdle: submissions.ChunkIdle, downloadIdle: submissions.DownloadIdle}
	s.clientDownloads = newKeyLimiter[int64](d.IAM.Now, bucketSpec{burst: clientDownloadBurst, refill: clientDownloadRefill}, tokenLimiterKeys)
	s.jobs = newJobs(log, s.now)
	if s.syncWait <= 0 {
		s.syncWait = defaultSyncWait
	}
	s.api = humago.New(s.apiMux, humaConfig(d.Version))
	s.registerRoutes(s.api)
	if err := s.checkTokenWhitelist(); err != nil {
		return nil, err
	}
	if d.Config.EnableDocs {
		// 只给登录了的人看（不是 public），没开文档时这个地址就是 404。
		s.apiMux.HandleFunc("GET /api/openapi.json", s.serveOpenAPI)
	}
	if d.Frontend != nil {
		fe, err := NewFrontend(d.Frontend, s.frontendSession)
		if err != nil {
			return nil, err
		}
		fe.Live = d.FrontendLive
		s.frontend = fe
	}
	s.promotionSender = promotions.NewSender(d.Promotions, log)
	if err := s.promotionSender.Recover(context.Background()); err != nil {
		s.promotionSender.Close()
		return nil, fmt.Errorf("恢复单件推广位进度: %w", err)
	}
	s.handler = s.chain(http.HandlerFunc(s.route))
	return s, nil
}

// registerRoutes 是全部接口组的清单。加一组接口就在这里加一行。
func (s *Server) registerRoutes(api huma.API) {
	s.routesSystem(api)
	s.routesAuth(api)
	s.routesAdmin(api)
	s.routesMembers(api)
	s.routesComponents(api)
	s.routesFlow(api)
	s.routesDisputes(api)
	s.routesSync(api)
	s.routesPeriods(api)
	s.routesEstimate(api)
	s.routesPayments(api)
	s.routesBalances(api)
	s.routesSettlements(api)
	s.routesOverview(api)
	s.routesNetease(api)
	s.routesNeteaseConnection(api)
	s.routesNotify(api)
	s.routesNotifyQQ(api)
	s.routesNotifyQQAI(api)
	s.routesQQ(api)
	s.routesSubmissions(api)
	s.routesWorks(api)
	s.routesReviews(api)
	s.routesPromotions(api)
	s.routesTokens(api)
	s.routesClient(api)
	s.routesBrand(api)
}

// now 是这一层的时钟，取组件服务的时钟（Catalog.Now）：这一层自己写的审计、拉取任务的开始时间都用它。
func (s *Server) now() time.Time { return s.deps.Catalog.Now() }

// today 是今天的北京日期，取组件服务的时钟：只有"看自己的"的人能看到哪些组件、组件当前生效的比例都按它算。
func (s *Server) today() bjtime.Day { return bjtime.Of(s.now()) }

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.handler.ServeHTTP(w, r)
}

// Close 停下单件推广位操作和拉取任务，等待保存进度与审计。之后发起任务回答 503。
// 服务退出时在关数据库之前调用，可以重复调用。
func (s *Server) Close() {
	s.promotionSender.Close()
	s.jobs.close()
}

// chain 套上中间件。请求从外到内依次经过：请求日志 → 安全响应头 → panic 恢复 → 请求体上限 →
// 来访 IP → 来源检查（写请求）→ 登录检查（/api 下；带个人访问令牌的认令牌、按白名单放行，见 tokens.go）→ 请求限速（写请求
// 按会话或令牌、按账号；令牌的读请求按令牌）→ CSRF 检查（会话的写请求；令牌不过）→ 路由。
func (s *Server) chain(h http.Handler) http.Handler {
	h = s.checkCSRF(h)
	h = s.limitWrites(h)
	h = s.requireLogin(h)
	h = s.checkOrigin(h)
	h = s.identifyClient(h)
	h = limitBody(h, bodyLimit)
	h = s.recoverPanic(h)
	h = securityHeaders(h, s.deps.Config.CookieSecure)
	return s.logRequests(h)
}

// route 把 /api 下的请求交给接口，其余交给前端文件。
func (s *Server) route(w http.ResponseWriter, r *http.Request) {
	if isAPIPath(r.URL.Path) {
		s.serveAPI(w, r)
		return
	}
	if s.frontend == nil {
		http.NotFound(w, r)
		return
	}
	s.serveFrontend(w, r)
}

// serveAPI 分发接口请求。没有这个接口时回答 404，路径对但方法不对时回答 405（带 Allow），都是统一的错误格式。
// 到这里的请求已经登录（公开接口除外），所以 404 和 405 不会泄露给没登录的人。
func (s *Server) serveAPI(w http.ResponseWriter, r *http.Request) {
	// ServeMux 对 /api//x、/api/./x 这类写法会重定向到规整的路径；接口不需要这种宽容，直接 404。
	if p := r.URL.EscapedPath(); path.Clean(p) != p {
		writeError(w, errNoSuchAPI())
		return
	}
	if _, pattern := s.apiMux.Handler(r); pattern == "" {
		if allow := s.allowedMethods(r); allow != "" {
			w.Header().Set("Allow", allow)
			writeError(w, errMethodNotAllowed())
			return
		}
		writeError(w, errNoSuchAPI())
		return
	}
	// 必须经过 ServeMux.ServeHTTP：路径参数（r.PathValue）是它填进去的。
	s.apiMux.ServeHTTP(w, r)
}

// allowedMethods 在 ServeMux 找不到处理函数时，看它是不是要回答 405；是就返回它给的 Allow 头。
func (s *Server) allowedMethods(r *http.Request) string {
	h, _ := s.apiMux.Handler(r)
	probe := &probeWriter{header: http.Header{}}
	h.ServeHTTP(probe, r)
	if probe.status == http.StatusMethodNotAllowed {
		return probe.header.Get("Allow")
	}
	return ""
}

// probeWriter 接住 ServeMux 自带的 404/405 响应，只看状态码和 Allow 头。
type probeWriter struct {
	header http.Header
	status int
}

func (p *probeWriter) Header() http.Header         { return p.header }
func (p *probeWriter) Write(b []byte) (int, error) { return len(b), nil }
func (p *probeWriter) WriteHeader(code int)        { p.status = code }

// serveFrontend 先判断会话（一次查库，结果给 Frontend 用），浏览器带着已失效的会话时顺手清掉 Cookie。
func (s *Server) serveFrontend(w http.ResponseWriter, r *http.Request) {
	st := stateOf(r.Context())
	if token := s.sessionToken(r); token != "" {
		ok, err := s.deps.IAM.SessionValid(r.Context(), token)
		switch {
		case err != nil:
			// 查不了会话时按没登录处理（只给登录页），原因写日志。
			st.fail(err)
		case ok:
			st.hasSession = true
		default:
			s.clearSessionCookie(w)
		}
	}
	s.frontend.ServeHTTP(w, r)
}

func (s *Server) frontendSession(r *http.Request) bool {
	return stateOf(r.Context()).hasSession
}

// serveOpenAPI 给接口文档。要完整会话（同 fullSession）：还没改初始密码、还没绑定两步验证的受限会话不给——
// 受限会话可能是临时密码被别人拿到了，文档列着每个接口和参数。
func (s *Server) serveOpenAPI(w http.ResponseWriter, r *http.Request) {
	p := principalOf(r.Context())
	if p == nil {
		writeError(w, errNotLoggedIn())
		return
	}
	if err := p.RequireFullSession(); err != nil {
		writeError(w, toHTTPError(r.Context(), err))
		return
	}
	b, err := json.Marshal(s.api.OpenAPI())
	if err != nil {
		writeError(w, toHTTPError(r.Context(), err))
		return
	}
	w.Header().Set("Content-Type", "application/openapi+json")
	_, _ = w.Write(b)
}

// humaConfig 是 Huma 的设置：OpenAPI 3.1，JSON。
func humaConfig(version string) huma.Config {
	cfg := huma.DefaultConfig("Arris 组件管理平台", version)
	// 不要文档界面和 /schemas；/api/openapi.json 由 serveOpenAPI 按配置提供。
	cfg.DocsPath = ""
	cfg.SchemasPath = ""
	cfg.OpenAPIPath = ""
	// 默认的 CreateHooks 会往每个响应体里加 $schema 字段、加 Link 头，前端不需要，也会改变响应的形状。
	cfg.CreateHooks = nil
	cfg.Components.Schemas = huma.NewMapRegistry("#/components/schemas/", schemaNamer)
	cfg.Info.Description = "错误的响应体是 {\"code\", \"detail\"}，code 是稳定的代号。要身份确认的操作没确认时回答 403 reauth_required：" +
		"这次请求和别的已登录请求一样更新了会话的最近活动时间（sessions 表），除此之外什么都没写——业务数据、审计、打款的请求编号、" +
		"网易和通知渠道都没动，确认之后原样重发不会重复生效。" +
		"带 Authorization: Bearer arris_pat_… 的请求按个人访问令牌处理：不能同时带会话 Cookie（400 ambiguous_credentials）；" +
		"令牌认不出来 401 token_invalid；只能打说明里写着\"个人访问令牌：要 … 范围\"的接口，别的一律 403 token_not_allowed；" +
		"不用 CSRF 令牌；要身份确认的操作一律 403 token_not_allowed。"
	return cfg
}

// schemaNamer 给 OpenAPI 里的结构体起名。Huma 默认只用类型名，不同包里的同名类型（业务包多了难免撞上）
// 会在启动时 panic；这里给本包以外的类型加上包名前缀，例如 iam.Me → IamMe、audit.Page → AuditPage。
func schemaNamer(t reflect.Type, hint string) string {
	name := huma.DefaultSchemaNamer(t, hint)
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if pkg := t.PkgPath(); t.Name() != "" && pkg != "" && pkg != reflect.TypeFor[Server]().PkgPath() {
		base := path.Base(pkg)
		return strings.ToUpper(base[:1]) + base[1:] + name
	}
	return name
}

// body 是只有响应体的输出。
type body[T any] struct {
	Body T
}

func respond[T any](v T) *body[T] { return &body[T]{Body: v} }

// okBody 是没有别的内容可返回时的响应体 {"ok": true}。
type okBody struct {
	OK bool `json:"ok"`
}

func okResponse() *body[okBody] { return respond(okBody{OK: true}) }
