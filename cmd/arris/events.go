package main

import (
	"context"
	"database/sql"
	"log/slog"
	"sync"
	"time"

	"arris/internal/accounts"
	"arris/internal/audit"
	"arris/internal/guard"
)

// eventQueueSize 是还没写进审计的事件最多排多少条。事件很少（每个账号每 10 分钟最多一两条），排满几乎不可能。
const eventQueueSize = 256

// eventAudit 把网易账号管理器报告的、系统自己发现或做的事（发现会话失效、自动重新登录成功或失败、保活失败）
// 写进审计，按系统操作记（用户名 system、来源 server）：动作是 netease.<种类>（如 netease.session_expired），
// 对象是账号名称，详情是事件本身（种类、账号 id、名称、说明、网易的 ret 和验证码种类、时间；没有密码、Cookie、
// 完整邮箱）。同一个事件也交给通知（serve 里把 accounts.Manager.OnEvent 接到这里和 notify.Service.AccountEvent 两处），
// 通知按自己的规则去重，不受这里"保活失败只记第一次"的影响。
//
// 账号管理器在触发事件的 goroutine 里同步调用 OnEvent，可能好几个 goroutine 同时调，要尽快返回：OnEvent 只把
// 事件放进队列，由一个 goroutine 依次写库；队列满了就丢掉这一条并记日志。
//
// 保活失败（keepalive_failed）每一轮保活都会报：网易连不上时每个账号每 10 分钟一次。所以同一个账号同一个原因
// 只记第一次，直到这个账号的会话恢复正常（每轮保活之后看一眼账号列表，见 noteHealthy）或者它报了别的事件
// （会话失效、重新登录……），之后再出同样的错才再记。原因变了的照记。
type eventAudit struct {
	conn  *sql.DB
	log   *slog.Logger
	queue chan eventItem
	quit  chan struct{}
	done  chan struct{}
	once  sync.Once

	// reported 只在写入的 goroutine 里读写：账号 → 这次出问题以来已经记过的保活失败原因。
	reported map[int64]map[string]bool
	// guards：写某一条时 panic 了（兜底，见 internal/guard），这一条不记，接着写下一条。
	guards guard.Guard
}

// eventItem 是队列里的一项：一个事件，或者（event 为 nil 时）"这些账号的会话正常了"。
type eventItem struct {
	event   *accounts.Event
	healthy []int64
}

func newEventAudit(conn *sql.DB, log *slog.Logger) *eventAudit {
	return &eventAudit{conn: conn, log: log, queue: make(chan eventItem, eventQueueSize), quit: make(chan struct{}),
		done: make(chan struct{}), reported: map[int64]map[string]bool{}}
}

// startEventAudit 返回开始工作的 eventAudit：在 serve 让账号管理器干活之前调用，退出时 stop。
func startEventAudit(conn *sql.DB, log *slog.Logger) *eventAudit {
	a := newEventAudit(conn, log)
	go a.run()
	return a
}

// OnEvent 交给 accounts.Manager.OnEvent：只排进队列，马上返回。
func (a *eventAudit) OnEvent(e accounts.Event) {
	select {
	case a.queue <- eventItem{event: &e}:
	default:
		a.log.Warn("网易账号的事件太多，这一条没有记进审计", "kind", e.Kind, "account", e.AccountID, "message", e.Message)
	}
}

// noteHealthy 看一眼账号列表，把会话正常的账号排进队列（排在这一轮保活报的事件后面）：它们之后的保活失败要重新记。
func (a *eventAudit) noteHealthy(ctx context.Context, list func(context.Context) ([]accounts.Account, error)) {
	all, err := list(ctx)
	if err != nil {
		if ctx.Err() == nil {
			a.log.Error("读取网易账号列表出错", "error", err.Error())
		}
		return
	}
	ok := []int64{}
	for _, acct := range all {
		if acct.SessionState == accounts.StateOK {
			ok = append(ok, acct.ID)
		}
	}
	select {
	case a.queue <- eventItem{healthy: ok}:
	default: // 队列满了：下一轮再说
	}
}

func (a *eventAudit) run() {
	defer close(a.done)
	handle := func(it eventItem) { a.guards.Run(a.log, "记网易账号事件", func() { a.handle(it) }) }
	for {
		select {
		case it := <-a.queue:
			handle(it)
		case <-a.quit:
			for { // 写完已经在队列里的
				select {
				case it := <-a.queue:
					handle(it)
				default:
					return
				}
			}
		}
	}
}

// stop 写完队列里已有的事件后停下（之后再来的不会记）。可以重复调用。
func (a *eventAudit) stop() {
	a.once.Do(func() { close(a.quit) })
	<-a.done
}

func (a *eventAudit) handle(it eventItem) {
	if it.event == nil {
		for _, id := range it.healthy {
			delete(a.reported, id)
		}
		return
	}
	e := *it.event
	if e.Kind == accounts.EventKeepAliveFailed {
		seen := a.reported[e.AccountID]
		if seen[e.Message] {
			return // 这次出问题以来记过同样的原因了
		}
		if seen == nil {
			seen = map[string]bool{}
			a.reported[e.AccountID] = seen
		}
		seen[e.Message] = true
	} else {
		delete(a.reported, e.AccountID) // 账号的状态变了：之后的保活失败重新算
	}
	level := slog.LevelWarn
	if e.Kind == accounts.EventAutoRelogin {
		level = slog.LevelInfo
	}
	attrs := []any{"kind", e.Kind, "account", e.AccountID, "label", e.Label, "message", e.Message}
	if e.EgressSwitched {
		attrs = append(attrs, "egress_switched", true) // 出口刚切换过（10 分钟内）
	}
	a.log.Log(context.Background(), level, "网易账号事件", attrs...)
	at := time.Unix(e.At, 0)
	if e.At == 0 {
		at = time.Now()
	}
	if err := audit.Record(context.Background(), a.conn, audit.System("netease."+e.Kind, e.Label, e, at)); err != nil {
		a.log.Error("网易账号事件没能记进审计", "kind", e.Kind, "account", e.AccountID, "error", err.Error())
	}
}
