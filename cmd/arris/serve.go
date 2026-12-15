package main

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"arris/internal/accounts"
	"arris/internal/api"
	"arris/internal/catalog"
	"arris/internal/clientdist"
	"arris/internal/config"
	"arris/internal/db"
	"arris/internal/flow"
	"arris/internal/formconfig"
	"arris/internal/guard"
	"arris/internal/iam"
	"arris/internal/ledger"
	"arris/internal/netease"
	"arris/internal/notify"
	"arris/internal/pending"
	"arris/internal/promotions"
	"arris/internal/qqai"
	"arris/internal/qqchan"
	"arris/internal/qqcmd"
	"arris/internal/secret"
	"arris/internal/statements"
	"arris/internal/submissions"
	"arris/internal/works"
	"arris/web"
)

// http.Server 的超时。登录要算密码哈希（每个约 0.1–0.2 秒，同时只算 HashConcurrency 个），排队时可能要几秒；
// 网易账号的邮箱密码登录要做工作量证明、走好几步，一般十几秒；写超时从读完请求头算起、包含处理时间，给足余量。
// 立即拉取一个组件、刷新作品列表最多等 90 秒（api.Deps.SyncWait 的默认值），也在写超时之内。
const (
	readHeaderTimeout = 10 * time.Second
	readTimeout       = 30 * time.Second
	writeTimeout      = 2 * time.Minute
	idleTimeout       = 2 * time.Minute
	maxHeaderBytes    = 64 << 10
	shutdownTimeout   = 15 * time.Second
	pruneInterval     = 24 * time.Hour
)

// 后台定时任务的间隔。
const (
	// syncTick：定时拉取多久看一次有没有到期的"组件 × 平台"（各组件自己的拉取间隔最短 5 分钟，作品列表按拉取计划
	// 里的间隔刷新）。到期了才去调网易，没有网易账号时这一轮只读几次库。
	syncTick = time.Minute
	// keepAliveInterval：多久保活一次网易账号。要这么勤：定时拉取只拉会话正常的账号，失效、出错的账号只能靠保活
	// （或人工操作）恢复，存了密码的失效账号也只有保活会在冷却期过后去自动重新登录。会话正常、最近一小时调过网易的
	// 账号保活时不去打扰网易（accounts.DefaultKeepAliveIdle）。
	keepAliveInterval = 10 * time.Minute
	// baseScanEvery：读更新类提交的网易现状的后台多久看一次有没有要读的（建草稿、要求重读时会马上叫醒它，这只是兜底：
	// 上次退出时没读完的、叫醒时正好在读的）。
	baseScanEvery = time.Minute
	// challengePruneInterval：多久清一次过期的验证码挑战（它们拿着管理员输入的网易密码，5 分钟过期）。
	// 只在内存里操作，不碰库也不碰网易。
	challengePruneInterval = time.Minute
	// egressSwitchWindow：切换连网易的出口之后多久之内的会话失效、自动重新登录失败、保活失败在日志和审计里标上
	// egress_switched（换了出口地址，网易可能让会话失效）。
	egressSwitchWindow = 10 * time.Minute
)

// serve 读配置 → 打开已有的数据库（不存在就拒绝启动）并迁移 → 组装服务（含网易账号管理器、拉取调度器、通知）→ 监听 → 启动后台任务（定期清理、
// 定时拉取、网易账号保活、通知）→ 收到 SIGINT / SIGTERM（ctx 取消）时优雅退出：先停立即拉取的后台任务，再停 HTTP 服务，
// 再停定时任务，写完还没写的事件审计，停下通知（正在发的发完），最后关数据库。
func (a *app) serve(ctx context.Context, args []string) error {
	positional, err := parseArgs(a.newFlagSet("serve"), args)
	if err != nil {
		return err
	}
	if len(positional) != 0 {
		return errUsage
	}
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	return a.serveConfig(ctx, cfg, nil, nil)
}

// serveConfig 是 serve 读完配置之后的部分（local 用它自己算的配置调它，见 local.go）。ready 不为 nil 时在开始监听之后调用；
// wrap 不为 nil 时包在平台的处理器外面（local 用它核对 Host，见 localhost.go）。
func (a *app) serveConfig(ctx context.Context, cfg config.Config, ready func(net.Addr), wrap func(http.Handler) http.Handler) error {
	log := slog.New(slog.NewTextHandler(a.stderr, nil))
	// 库里零星用默认日志的地方（slog.Default()、包级的 slog.Error 等，以及标准库 log 包）也进服务日志；serve 返回时换回原来的。
	prevLog := slog.Default()
	slog.SetDefault(log)
	defer slog.SetDefault(prevLog)
	if err := requireDatabase(ctx, cfg.DBPath()); err != nil {
		return err
	}
	conn, err := db.OpenExisting(cfg.DBPath())
	if err != nil {
		return err
	}
	defer conn.Close()
	if err := db.Migrate(ctx, conn); err != nil {
		return err
	}
	// 先开库再取密钥：要拿库里已有的密文核对手上的密钥（见 keycheck.go）。
	box, err := serverKeyForServe(ctx, cfg, conn, log)
	if err != nil {
		return err
	}
	svc := iam.New(conn, box, cfg, a.iamOptions...)
	cat, fl, led := businessServices(conn)
	// 上次进程被强杀、断电时留下的"进行中"的拉取记录：在任何拉取（定时的、接口发起的）开始之前收掉，
	// 不然它们永远显示"进行中"。只在 serve 里做：别的命令运行时服务可能正在跑。
	if n, err := fl.AbortUnfinishedRuns(ctx); err != nil {
		return fmt.Errorf("收尾上次没有结束的拉取记录: %w", err)
	} else if n > 0 {
		log.Warn("上次退出时有拉取没有结束，已标成中止", "runs", n)
	}

	// 网易账号管理器报告的系统事件（会话失效、自动重新登录、保活失败）写进审计；它在关数据库之前最后停。
	events := startEventAudit(conn, log)
	defer events.stop()
	mgr := accounts.New(conn, box, netease.NewClient())
	mgr.Log = log // 后台兜底接住的 panic；拉流水时并掉的重复行（INFO）
	netConn, err := startNeteaseConnection(ctx, conn, cfg, mgr, log)
	if err != nil {
		return err
	}
	if a.tuneAccounts != nil {
		a.tuneAccounts(mgr)
	}
	// 账号管理器就是调度器的流水来源。
	syncer := flow.NewSyncer(fl, cat, mgr, log)
	// 各账号的作品表单配置（宣传图图位从这里来）：定时任务刷新完作品列表后顺带读到期的（没读过、超过 24 小时），由账号管理器
	// 发请求；提交单按它查图位。
	forms := formconfig.New(conn)
	forms.Fetch = mgr.ReadFormConfig
	syncer.FormConfigs = forms

	// 通知：判断"要处理的事"用的是总览那一套（pending），发现的事落库后发到配置好的渠道。
	notes, err := newNotifier(conn, box, cfg, mgr, cat, fl, led, log)
	if err != nil {
		return err
	}
	if a.tuneNotify != nil {
		a.tuneNotify(notes)
	}
	// 账号管理器的事件既写审计、也交给通知（都只是排队，马上返回）；调度器碰到"空回复"也报给通知。
	mgr.OnEvent = func(e accounts.Event) {
		events.OnEvent(e)
		notes.AccountEvent(e)
	}
	syncer.OnEmptyReply = notes.EmptyReply
	// 网易结算单：定时任务读完表单配置后顺带读到期的（每个账号每 6 小时一次，两个平台），由账号管理器发请求；新出的交给通知
	// （不带金额），金额变了记系统审计。收益预估、结算期详情从这里读。
	stmts := statements.New(conn)
	stmts.Fetch = mgr.ReadStatements
	stmts.Notify = notes.StatementEvent
	stmts.Audit = api.AuditHook(stmts.Now)
	// 结算单存好之后按它填结算期的到账（没有的期建出来，不自动算分成）。填了不发通知（负责人 2026-12-10 定：结算期只提醒网易出了
	// 新的结算单，见 notify 的 spec.retired）；账本的 OnBankFilled 不接。
	stmts.AfterSave = func(ctx context.Context) error {
		_, err := led.FillFromStatements(ctx)
		return err
	}
	stmts.Log = log // 填到账失败只记日志，不算读失败
	syncer.Statements = stmts
	// QQ 机器人的模糊指令识别：同一个实例既接到群内指令上（字典认不出来的说法交给它），也给设置页的接口用（配置改了立刻生效）。
	ai := qqai.New(conn, box)
	if a.tuneQQAI != nil {
		a.tuneQQAI(ai)
	}
	qq := newQQ(conn, box, notes, cat, fl, led, mgr, ai, log, a.tuneQQ)
	// 提交单和文件暂存（数据目录下的 uploads，服务自己建）：开始接请求之前把上次异常退出留下的东西收拾干净。
	subs := newSubmissions(conn, cfg, notes)
	subs.Log = log // 读网易现状失败的 WARN 进服务统一的日志
	subs.Slots = forms
	subs.Forms = forms
	// 更新类的提交在网易上的现状：建草稿后由后台经账号管理器去读（startBackground 里的 baseLoop）。
	subs.Bases = mgr
	// 发往网易（2.4）：经账号管理器写（同账号排队、限速），新建成功的作品挂进组件（startBackground 里的 sendLoop 做）。
	subs.Sender, subs.Catalog = mgr, cat
	defer subs.Close()
	recoverUploads(ctx, subs, log)
	// 作品操作（2.5：提审、撤回提审、挂到主包）：经账号管理器写（同账号排队、限速）、读作品列表和详情；读到的列表镜像进上架项，
	// 之后叫通知马上对照一次（作品审核的通知、被驳回时取原因）。真的发在后台做（startBackground 里的 worksLoop）。挂到主包之后
	// 主包名下原有的副包少了发一条系统通知（dlc_slaves_missing）。
	ops := works.New(conn)
	ops.Writer, ops.Catalog, ops.Changed, ops.Log = mgr, cat, notes.ListingsChanged, log
	ops.Forms = forms  // 改价的钻石档位：和提交单共用表单配置（同一份缓存）
	ops.Feedback = mgr // 审核反馈（b106）：提审、撤回、自测写完之后读一次，作品页的刷新也走它
	ops.Audit = api.AuditHook(ops.Now)
	ops.Alert = func(ctx context.Context, a works.SlavesMissing) error {
		_, err := notes.Post(ctx, notify.KindDLCSlavesMissing, []notify.Item{slavesMissingItem(a)})
		return err
	}
	ops.AlertRelated = func(ctx context.Context, a works.RelatedChanged) error {
		_, err := notes.Post(ctx, notify.KindDLCRelatedChanged, []notify.Item{relatedChangedItem(a)})
		return err
	}

	files, closeFiles, err := frontendFiles(cfg, log)
	if err != nil {
		return err
	}
	defer closeFiles()
	clients := &clientdist.Store{Dir: clientsDir(cfg), Log: log, Fallback: version}
	go clients.Manifest() // 先把客户端的摘要算好（几十 MB），第一个来取的人不用等
	// 推广素材：接口和每天的定期清理（放掉旧版本的源图、删没人引用的宣传图）共用一个。
	promos := &promotions.Store{DB: cat.DB, Now: cat.Now, Audit: api.AuditHook(cat.Now)}
	srv, err := api.New(api.Deps{Config: cfg, IAM: svc, Catalog: cat, Flow: fl, Ledger: led, Accounts: mgr, Syncer: syncer,
		Notify: notes, QQ: qq, QQAI: ai, Submissions: subs, Works: ops, Statements: stmts, Promotions: promos, Connection: netConn, Clients: clients, Frontend: files,
		FrontendLive: cfg.FrontendDist != "", Logger: log, Version: version})
	if err != nil {
		return err
	}
	defer srv.Close()

	ln, err := net.Listen("tcp", cfg.Listen)
	if err != nil {
		return fmt.Errorf("监听 %s: %w", cfg.Listen, err)
	}
	bg := a.startBackground(ctx, svc, syncer, mgr, events, notes, qq, subs, ops, promos, log)
	bg.wg.Go(func() { srv.RunPromotionSchedule(ctx) })
	// 启动时按库里已有的结算单填一次到账（读结算单按"上次读成功 + 6 小时"，重启之后不一定马上读）：在后台跑，不挡启动。
	bg.wg.Go(func() { fillBankOnStart(ctx, led, log) })
	// stopWork 叫停所有后台的拉取并等它们结束。定时拉取和立即拉取的任务都要先取消、再等：同一个网易账号的拉取在
	// 调度器里排队（账号锁不理会取消），只取消一边，等的那一边可能要等另一边把整批跑完。可以重复调用。
	stopWork := func() {
		bg.cancel()
		srv.Close()
		bg.stop()
	}
	defer stopWork()

	var handler http.Handler = srv
	if wrap != nil {
		handler = wrap(srv)
	}
	httpServer := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: readHeaderTimeout,
		ReadTimeout:       readTimeout,
		WriteTimeout:      writeTimeout,
		IdleTimeout:       idleTimeout,
		MaxHeaderBytes:    maxHeaderBytes,
		ErrorLog:          slog.NewLogLogger(log.Handler(), slog.LevelWarn),
	}
	served := make(chan error, 1)
	go func() { served <- httpServer.Serve(ln) }()
	log.Info("已启动", "listen", ln.Addr().String(), "version", version, "data_dir", cfg.DataDir,
		"public_origin", cfg.PublicOrigin, "frontend", files != nil)
	if ready != nil {
		ready(ln.Addr())
	}
	if a.onListen != nil {
		a.onListen(ln.Addr())
	}

	select {
	case err := <-served:
		// 不是我们让它停的。
		stopWork()
		return fmt.Errorf("HTTP 服务意外退出: %w", err)
	case <-ctx.Done():
	}
	log.Info("正在退出")
	// 先叫停后台的拉取：还在等拉取结果的请求随之返回，HTTP 服务才能很快停下。
	bg.cancel()
	srv.Close()
	shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	err = httpServer.Shutdown(shutdownCtx)
	if serveErr := <-served; !errors.Is(serveErr, http.ErrServerClosed) {
		err = errors.Join(err, serveErr)
	}
	stopWork()
	if err != nil {
		return fmt.Errorf("退出时出错: %w", err)
	}
	log.Info("已退出")
	return nil
}

// requireDatabase 确认 path 处有一个这个平台的库，serve 才打开它（部署脚本和平台之间的约定）：库不存在时不自己建一个
// 空库启动——新库由 arris init（安装脚本）或 arris user create（本机建第一个管理员）建；也不接受结构版本是 0 的库
// （空文件，或者不是这个平台的库），照常迁移它就成了一个新建的空库，原来该在这里的数据悄悄没了；不是这个平台的库
// （db.Identify）也不打开。只读地看，不建文件、不写库文件。
func requireDatabase(ctx context.Context, path string) error {
	v, err := identifyFile(ctx, path)
	if err != nil {
		return err
	}
	if v == 0 {
		return fmt.Errorf("数据库 %s 的结构版本是 0（空文件，或者不是这个平台的数据库），没有启动", path)
	}
	return nil
}

// newNotifier 组装通知：判断要处理的事用账号管理器和三个业务服务（与总览的待处理事项同一套），审核原因、站内消息、
// 首页新闻也经账号管理器读（只读），审计接 HTTP 层的回调，消息里的链接用平台对外的地址。ARRIS_FEISHU_TEST_BASE
// （只用于测试）只能是本机地址，设了就醒目地告警。
func newNotifier(conn *sql.DB, box *secret.Box, cfg config.Config, mgr *accounts.Manager, cat *catalog.Store, fl *flow.Store,
	led *ledger.Service, log *slog.Logger) (*notify.Service, error) {
	notes := notify.New(conn, box, &pending.Finder{Netease: mgr, Catalog: cat, Flow: fl, Ledger: led})
	notes.Netease = mgr
	notes.Log = log
	notes.Audit = api.AuditHook(notes.Now)
	notes.PublicOrigin = cfg.PublicOrigin
	if cfg.FeishuTestBase != "" {
		base, err := notify.CheckTestBase(cfg.FeishuTestBase)
		if err != nil {
			return nil, fmt.Errorf("环境变量 ARRIS_FEISHU_TEST_BASE %v（它只用于测试）", err)
		}
		notes.FeishuTestBase = base
		log.Warn("通知发往飞书的请求都改发到本机的测试地址（ARRIS_FEISHU_TEST_BASE）；正式运行时不要设置它", "base", base)
	}
	return notes, nil
}

// newQQ 组装 QQ 机器人：群内指令（qqcmd，查询用账本、流水、目录、网易账号列表，"程序错误"一类取通知的 Faults，字典认不出来的
// 说法交给模糊指令识别 ai）和运行时（qqchan），并把运行时接到通知上（在通知启动之前）。运行时到 startBackground 里才启动；
// 没配置、停用时它自己不连。模糊指令识别停用、没配置、没测试通过时不出网，按不认识回答。
func newQQ(conn *sql.DB, box *secret.Box, notes *notify.Service, cat *catalog.Store, fl *flow.Store, led *ledger.Service,
	mgr *accounts.Manager, ai *qqai.Service, log *slog.Logger, tune func(*qqchan.Deps)) *qqchan.Runtime {
	cmds := qqcmd.New(qqcmd.Deps{DB: conn, Box: box, Catalog: cat, Flow: fl, Ledger: led, Netease: mgr, Faults: notes.Faults,
		Recognizer: ai})
	d := qqchan.Deps{DB: conn, Box: box, Notify: notes, Commands: cmds, Log: log}
	if tune != nil {
		tune(&d)
	}
	qq := qqchan.New(d)
	qq.WireNotify(notes)
	return qq
}

// background 是 serve 的后台定时任务：定期清理、定时拉取、网易账号保活、通知、QQ 机器人。
type background struct {
	cancel context.CancelFunc
	wg     sync.WaitGroup
	events *eventAudit
	notes  *notify.Service
	qq     *qqchan.Runtime
	log    *slog.Logger
	once   sync.Once
}

// startBackground 启动后台定时任务，它们随 ctx 取消或 stop 一起退出。启动时先清理一次；定时拉取的第一轮、
// 第一次保活、通知的第一次对照都马上开始（在各自的 goroutine 里，不耽误服务启动）。QQ 机器人在通知之后启动：
// 按库里的配置连长连接（没配置、停用、终态时不连）；启动出错、出程序错误只记日志，服务照常运行。
func (a *app) startBackground(ctx context.Context, svc *iam.Service, syncer *flow.Syncer, mgr *accounts.Manager,
	events *eventAudit, notes *notify.Service, qq *qqchan.Runtime, subs *submissions.Store, ops *works.Store, promos *promotions.Store,
	log *slog.Logger) *background {
	loops, cancel := context.WithCancel(ctx)
	b := &background{cancel: cancel, events: events, notes: notes, qq: qq, log: log}
	prune(loops, svc, syncer.Store, notes, subs, promos, log)
	b.wg.Go(func() { pruneDaily(loops, svc, syncer.Store, notes, subs, promos, log) })
	tick := cmp.Or(a.syncTick, syncTick)
	every := cmp.Or(a.keepAliveEvery, keepAliveInterval)
	b.wg.Go(func() { syncer.Loop(loops, tick) })
	b.wg.Go(func() { baseLoop(loops, subs, cmp.Or(a.baseScanEvery, baseScanEvery), log) })
	b.wg.Go(func() { sendLoop(loops, subs, cmp.Or(a.baseScanEvery, baseScanEvery), log) })
	b.wg.Go(func() { worksLoop(loops, ops, cmp.Or(a.baseScanEvery, baseScanEvery), log) })
	b.wg.Go(func() {
		keepAliveLoop(loops, mgr.KeepAlive, func(ctx context.Context) { events.noteHealthy(ctx, mgr.List) }, every, log)
	})
	b.wg.Go(func() {
		tickLoop(loops, challengePruneInterval, "清理安全验证", log, func() { mgr.PruneChallenges() })
	})
	notes.Start(loops)
	log.Info("定时拉取已启动", "every", tick.String())
	log.Info("网易账号保活已启动", "every", every.String())
	log.Info("通知已启动")
	var g guard.Guard
	g.Run(log, "启动 QQ 机器人", func() {
		if err := qq.Start(loops); err != nil {
			log.Error("QQ 机器人没能启动", "error", err.Error())
			return
		}
		log.Info("QQ 机器人已启动")
	})
	return b
}

// clientsDir 是平台带的命令行客户端所在的目录：ARRIS_CLIENTS_DIR，或者自己的可执行文件（解开链接）所在目录下的 clients/。
// 取不到可执行文件的位置时为空（没有客户端）。
func clientsDir(cfg config.Config) string {
	if cfg.ClientsDir != "" {
		return cfg.ClientsDir
	}
	exe, err := os.Executable()
	if err != nil {
		return ""
	}
	if real, err := filepath.EvalSymlinks(exe); err == nil {
		exe = real
	}
	return filepath.Join(filepath.Dir(exe), "clients")
}

// startNeteaseConnection 给账号管理器的网易客户端接上出口（直连 / 经中转，cfg.NeteaseRelay 是中转地址），读出存着的连网易的
// 设置（出口、请求间隔）应用上。在 tuneAccounts 之前调用：测试换掉的客户端、去掉的限速不会被这里盖回去。存着的是经中转、而这次
// 没配置中转时按直连跑、记一条错误日志，不拒绝启动（拉取照常，只是走直连）。
func startNeteaseConnection(ctx context.Context, conn *sql.DB, cfg config.Config, mgr *accounts.Manager, log *slog.Logger) (*accounts.Connection, error) {
	egress := netease.NewEgress(cfg.NeteaseRelay)
	mgr.Client.HTTP.Transport = egress
	mgr.EgressSwitched = func() bool { return egress.SwitchedWithin(egressSwitchWindow) }
	c := &accounts.Connection{DB: conn, Egress: egress, Limits: mgr, Audit: api.AuditHook(time.Now)}
	st, err := c.Start(ctx)
	switch {
	case errors.Is(err, netease.ErrRelayNotConfigured):
		log.Error("连网易的设置是经中转，但这次没有配置中转地址（ARRIS_NETEASE_RELAY）：按直连", "min_interval_ms", st.MinIntervalMS)
	case err != nil:
		return nil, fmt.Errorf("读连网易的设置: %w", err)
	default:
		log.Info("连网易", "egress", st.Egress, "relay", egress.RelayAddr(), "min_interval_ms", st.MinIntervalMS)
	}
	return c, nil
}

// fillBankOnStart 按库里已有的网易结算单填一次结算期的到账（ledger.Service.FillFromStatements）。平时它挂在读完一个平台的
// 结算单之后（statements.Store.AfterSave），而结算单按"上次读成功 + 6 小时"读、启动时不一定读：升级、重启之后库里已经有能用的
// 结算单，不必等下一次读。它是幂等的（算过的、手动录的、已经是它的都不动），重复启动不会重复填；填了不发通知（见上面
// AfterSave 那一段）。出错只记一行日志，不影响启动（同读完结算单之后的填）。
func fillBankOnStart(ctx context.Context, led *ledger.Service, log *slog.Logger) {
	var g guard.Guard
	g.Run(log, "启动时按结算单填到账", func() {
		n, err := led.FillFromStatements(ctx)
		if err != nil {
			if ctx.Err() == nil {
				log.Error("启动时按结算单填到账失败，下次读到结算单时再填", "error", err)
			}
			return
		}
		log.Info("启动时按结算单填到账", "rows", n)
	})
}

// baseLoop 读更新类的提交在网易上的现状（submissions.RunBaseReads）：一开始读一轮，之后建了草稿、要求了重读（BaseKick）就读，
// 另外每 every 看一次（上次退出时没读完的、叫醒时正在读的）。直到 ctx 结束；正在读的那件随之放下，下次启动再读。兜底同
// tickLoop。
func baseLoop(ctx context.Context, subs *submissions.Store, every time.Duration, log *slog.Logger) {
	var g guard.Guard
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		g.Run(log, "读取提交的网易现状", func() {
			if _, err := subs.RunBaseReads(ctx); err != nil && ctx.Err() == nil {
				log.Error("读取提交的网易现状出错", "error", err)
			}
		})
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-subs.BaseKick():
		}
	}
}

// sendLoop 做发往网易的后台任务（submissions.RunSends）：一开始做一轮（顺带把上次退出时停在写作品的记成结果不明），之后发送、
// 确认、确认排队了（SendKick）就做，另外每 every 看一次。直到 ctx 结束，再等正在做的任务停下（正在写的作品请求等它回来）。
func sendLoop(ctx context.Context, subs *submissions.Store, every time.Duration, log *slog.Logger) {
	var g guard.Guard
	t := time.NewTicker(every)
	defer t.Stop()
	defer subs.WaitSends()
	for {
		g.Run(log, "发往网易", func() {
			if _, err := subs.RunSends(ctx); err != nil && ctx.Err() == nil {
				log.Error("发往网易的后台出错", "error", err)
			}
		})
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-subs.SendKick():
		}
	}
}

// slavesMissingItem 是"主包名下的副包少了"那条通知的内容：作品是主包，原因写挂的是哪件、少了几件（列出前 10 件的名字、编号和
// 写之前的状态）、哪一次操作。
func slavesMissingItem(a works.SlavesMissing) notify.Item {
	parts := make([]string, 0, len(a.Missing))
	for i, m := range a.Missing {
		if i == 10 {
			parts = append(parts, fmt.Sprintf("等 %d 件", len(a.Missing)))
			break
		}
		state := "写之前不在作品列表里"
		if m.InList {
			state = "写之前是 " + m.Status
		}
		parts = append(parts, fmt.Sprintf("%s（%s，%s）", m.ItemName, m.ItemID, state))
	}
	return notify.Item{AccountID: a.AccountID, AccountLabel: a.AccountLabel, ComponentName: a.MasterName, ItemID: a.MasterItemID,
		ComponentID: a.ComponentID, OperationID: a.OperationID, OpKind: works.KindAttachMaster, Operation: works.KindAttachMaster,
		Platform: "pe", Reason: fmt.Sprintf("把 %s 挂到主包之后，名单里原有的 %d 件不见了：%s（作品操作 %d）。平台没有自动补，到网易开发者平台核对",
			a.ItemID, len(a.Missing), strings.Join(parts, "、"), a.OperationID)}
}

// relatedChangedItem 是"挂到主包之后主包或副包变了"那条通知的内容：作品是主包，原因写挂的是哪件、哪几件的什么变了（前 10 项）、
// 哪一次操作。
func relatedChangedItem(a works.RelatedChanged) notify.Item {
	parts := make([]string, 0, len(a.Changed))
	for i, c := range a.Changed {
		if i == 10 {
			parts = append(parts, fmt.Sprintf("等 %d 项", len(a.Changed)))
			break
		}
		parts = append(parts, fmt.Sprintf("%s（%s）的 %s：%s → %s", c.ItemName, c.ItemID, c.Key, c.Before, c.After))
	}
	return notify.Item{AccountID: a.AccountID, AccountLabel: a.AccountLabel, ComponentName: a.MasterName, ItemID: a.MasterItemID,
		ComponentID: a.ComponentID, OperationID: a.OperationID, OpKind: works.KindAttachMaster, Operation: works.KindAttachMaster,
		Platform: "pe", Reason: fmt.Sprintf("把 %s 挂到主包之后：%s（作品操作 %d）。到网易开发者平台看主包和副包是不是被重新送审了",
			a.ItemID, strings.Join(parts, "；"), a.OperationID)}
}

// worksLoop 做作品操作的后台（works.Run）：一开始做一轮（顺带把上次退出时停在 writing 的记成结果不明），之后发起、确认排队了
// （Kick）就做，另外每 every 看一次。直到 ctx 结束（正在写的请求不跟着取消，等它回来、收尾）。
func worksLoop(ctx context.Context, ops *works.Store, every time.Duration, log *slog.Logger) {
	var g guard.Guard
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		g.Run(log, "作品操作", func() {
			if _, err := ops.Run(ctx); err != nil && ctx.Err() == nil {
				log.Error("作品操作的后台出错", "error", err)
			}
		})
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-ops.Kick():
		}
	}
}

// tickLoop 每隔 every 调一次 fn，直到 ctx 结束。兜底（见 internal/guard）：某一次 panic 了记一行（where 说是哪个
// 定时任务），下一次照常。
func tickLoop(ctx context.Context, every time.Duration, where string, log *slog.Logger, fn func()) {
	var g guard.Guard
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			g.Run(log, where, fn)
		}
	}
}

// stop 取消后台任务并等它们结束，然后停下 QQ 机器人（断开长连接，正在发的那一条回复发完、记下结果），写完还没写的
// 事件审计，最后停下通知（正在发的那一条发完、记下结果；还没轮到的留在库里，下次启动接着发）。QQ 机器人用到通知，
// 所以在通知之前停。可以重复调用；只取消、不等用 b.cancel()。
func (b *background) stop() {
	b.once.Do(func() {
		b.cancel()
		b.wg.Wait()
		var g guard.Guard
		g.Run(b.log, "停下 QQ 机器人", b.qq.Stop)
		b.events.stop()
		b.notes.Stop()
	})
}

// keepAliveLoop 马上调一次 keep（网易账号保活），之后每隔 every 一次，直到 ctx 结束；每一轮之后调 after。
// keep 只在读账号列表、写库出错时报错（网易那边的问题由账号管理器记到账号上、通过事件报告），出错只记日志。
// 兜底（见 internal/guard）：某一轮 panic 了记一行，下一轮照常（账号管理器自己已经把每个账号的 panic 按检查出错记下）。
func keepAliveLoop(ctx context.Context, keep func(context.Context) error, after func(context.Context), every time.Duration,
	log *slog.Logger) {
	var g guard.Guard
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		var err error
		g.Run(log, "网易账号保活", func() { err = keep(ctx) })
		if err != nil && ctx.Err() == nil {
			log.Error("网易账号保活出错", "error", err.Error())
		}
		if after != nil && ctx.Err() == nil {
			g.Run(log, "保活之后看一眼账号列表", func() { after(ctx) })
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// businessServices 组装业务服务（组件、流水、账本），并接上审计回调：由人发起的修改和它的审计行
// 在同一个事务里提交，操作人取自请求（见 api.AuditHook）。每个回调用各自服务的时钟。
func businessServices(conn *sql.DB) (*catalog.Store, *flow.Store, *ledger.Service) {
	cat := catalog.New(conn)
	cat.Audit = api.AuditHook(cat.Now)
	fl := flow.NewStore(conn)
	fl.Audit = api.AuditHook(fl.Now)
	led := ledger.NewService(conn, cat, fl)
	led.Audit = api.AuditHook(led.Now)
	return cat, fl, led
}

// frontendFiles 找前端文件：设置了 ARRIS_FRONTEND_DIST 就读那个目录（开发时覆盖编译进去的那份），
// 打不开就报错；否则用编译进程序的（带 embedweb 标签构建时）。都没有时返回 nil，服务只提供接口。
// 目录用 os.Root 打开（符号链接指不到目录外面去），退出时用返回的 close 释放。
func frontendFiles(cfg config.Config, log *slog.Logger) (fs.FS, func(), error) {
	if cfg.FrontendDist != "" {
		root, err := os.OpenRoot(cfg.FrontendDist)
		if err != nil {
			return nil, nil, fmt.Errorf("打开前端目录 %s: %w", cfg.FrontendDist, err)
		}
		return root.FS(), func() { _ = root.Close() }, nil
	}
	files, err := web.Dist()
	if err != nil {
		log.Warn("没有前端文件，只提供接口", "reason", err.Error())
		return nil, func() {}, nil
	}
	return files, func() {}, nil
}

// syncRunRetention：拉取记录（sync_runs）保留多久。拉取记录页只看最近 200 条（一两天的量），用不着这么久；
// 留这么久是为了结算期详情的"本期记录"：里面那条"最近一次定时拉取"是从拉取记录推出来的（api.latestAutoSync），
// 一期最后一次相关的定时拉取最晚在结算日后"回补天数 − 1"天（回补天数最多 120）。留 400 天，过去一年里结束的每一期
// （年终结算要回看一整年）都还看得到这一条。按默认的拉取计划（30 分钟拉一次、作品列表 15 分钟刷新一次、
// 每天回补一次），每个网易账号每天约 145 条（定时拉取 48、作品列表 96、回补 1），3 个账号 400 天约 17 万行、十来 MB。
const syncRunRetention = 400 * 24 * time.Hour

// newSubmissions 组装提交单和文件暂存：暂存目录是数据目录下的 uploads（第一次用到时建，权限 0700），审计接 HTTP 层的
// 回调，上传审批的通知交给通知（在提交单改状态的事务里记下）。
func newSubmissions(conn *sql.DB, cfg config.Config, notes *notify.Service) *submissions.Store {
	subs := submissions.New(conn, filepath.Join(cfg.DataDir, "uploads"))
	subs.Audit = api.AuditHook(subs.Now)
	subs.Notify = notes.SubmissionEvent
	return subs
}

// recoverUploads 在开始接请求之前收拾上次异常退出留下的上传（submissions.Store.Recover）。出错只记日志：上传用不了，
// 别的照常。
func recoverUploads(ctx context.Context, subs *submissions.Store, log *slog.Logger) {
	var g guard.Guard
	g.Run(log, "收拾上传", func() {
		st, err := subs.Recover(ctx)
		if err != nil {
			log.Error("收拾上次留下的上传出错", "error", err.Error())
			return
		}
		if st != (submissions.RecoverStats{}) {
			log.Warn("收拾了上次留下的上传", "orphan_files", st.OrphanFiles, "orphan_temps", st.OrphanTemps,
				"broken_sessions", st.BrokenSessions, "trimmed_sessions", st.TrimmedSessions, "missing_files", st.MissingFiles)
		}
	})
}

// prune 清理过期会话、过期的已识别设备标记、30 天前的登录记录、90 天前的登录失败审计（iam.Service.Prune），
// 400 天前的拉取记录，90 天前的通知（notify.Retention，送达记录跟着删），180 天没再看到的站内消息、首页新闻的
// 去重记录（notify.SeenRetention），过期的上传会话（连同临时文件）和撤销满 14 天的提交的文件（submissions.Store.Prune），
// 推广素材里被新版本取代满 30 天的旧版本的源图和没人引用的宣传图（promotions.Store.PruneImages）。
// 一项出错不耽误另一项；某一项 panic 了（兜底，见 internal/guard）也一样，记一行 ERROR，别的照常清。
func prune(ctx context.Context, svc *iam.Service, fl *flow.Store, notes *notify.Service, subs *submissions.Store, promos *promotions.Store,
	log *slog.Logger) {
	var g guard.Guard
	var done []any
	part := func(name string, fn func() ([]any, error)) {
		var vals []any
		var err error
		if !g.Run(log, "定期清理 "+name, func() { vals, err = fn() }) {
			return
		}
		if err != nil {
			if ctx.Err() == nil {
				log.Error("定期清理失败", "part", name, "error", err.Error())
			}
			return
		}
		done = append(done, vals...)
	}
	part("iam", func() ([]any, error) {
		st, err := svc.Prune(ctx)
		return []any{"sessions", st.Sessions, "devices", st.Devices, "login_attempts", st.LoginAttempts,
			"failed_login_audits", st.FailedLogins}, err
	})
	part("sync_runs", func() ([]any, error) {
		n, err := fl.PruneRuns(ctx, syncRunRetention)
		return []any{"sync_runs", n}, err
	})
	part("notifications", func() ([]any, error) {
		st, err := notes.Prune(ctx)
		return []any{"notifications", st.Notifications, "mail_seen", st.MailSeen, "news_seen", st.NewsSeen}, err
	})
	part("uploads", func() ([]any, error) {
		st, err := subs.Prune(ctx)
		return []any{"upload_sessions", st.ExpiredSessions, "purged_submissions", st.Submissions, "purged_files", st.Files}, err
	})
	part("promotion_images", func() ([]any, error) {
		st, err := promos.PruneImages(ctx)
		return []any{"promotion_sources_released", st.Released, "promotion_images", st.Deleted}, err
	})
	if len(done) > 0 {
		log.Info("定期清理", done...)
	}
}

// pruneDaily 每天清理一次，直到 ctx 取消。过期的上传会话另外每 submissions.SessionPruneEvery（一小时）收一次：它们的临时文件在
// 被收走之前照样占着盘（评审 M2），等一天太久。同一个循环里按小时走，满一天做一次完整的清理。
func pruneDaily(ctx context.Context, svc *iam.Service, fl *flow.Store, notes *notify.Service, subs *submissions.Store,
	promos *promotions.Store, log *slog.Logger) {
	t := time.NewTicker(submissions.SessionPruneEvery)
	defer t.Stop()
	perDay := max(int(pruneInterval/submissions.SessionPruneEvery), 1)
	for tick := 1; ; tick++ {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if tick%perDay == 0 {
				prune(ctx, svc, fl, notes, subs, promos, log)
				continue
			}
			pruneUploadSessions(ctx, subs, log)
		}
	}
}

// pruneUploadSessions 收走过期的上传会话（每小时一次的那一项）；收走了才记一行。
func pruneUploadSessions(ctx context.Context, subs *submissions.Store, log *slog.Logger) {
	var g guard.Guard
	g.Run(log, "定期清理 upload_sessions", func() {
		n, err := subs.PruneSessions(ctx)
		if err != nil && ctx.Err() == nil {
			log.Error("定期清理失败", "part", "upload_sessions", "error", err.Error())
		}
		if n > 0 {
			log.Info("定期清理", "upload_sessions", n)
		}
	})
}
