// Package guard 是后台 goroutine 的兜底：处理某一件（一个账号、一个作品、一封消息、一条通知……）时 panic 了，接住，
// 记一行 ERROR，让调用方把这一件按失败处理，别的照常，整个服务不退出。
//
// 后台的定时拉取、保活、通知、清理都在自己的 goroutine 里跑，那里的 panic 没有人接（net/http 只接请求里的），一次就让
// 整个进程退出；systemd 拉起来以后又碰到同一件、又退出。处理网易回复、外部文字的代码最可能出这种事。
//
// 放在单独的包里：拉取（internal/flow）、账号（internal/accounts）、通知（internal/notify）、接口的后台任务
// （internal/api）和 serve 的定时任务（cmd/arris）都要用，规矩（日志里记什么、不记什么、怎么限频）只写一处；它只依赖
// 标准库，谁用都不会绕出循环引用。
//
// 日志里记 where（哪一处）、panic 的说明和堆栈。panic 的值本身可能带着外部文字（Cookie、邮箱、订单、网易回复的原文、
// 消息标题），所以不记它：是运行时错误（下标越界、空指针……）时记它的说明，那里面只有下标、类型这类东西；别的只记类型。
// 堆栈里只有函数名、文件行号和参数的机器字，不含文字内容。同一处、同样的说明一小时只记一次（同一件事每一轮都碰到时
// 不刷屏）。
//
// 兜底只是最后一道：调用方仍要决定 panic 了的那一件怎么算（多半是失败、走正常的失败处理和退避），不能悄悄当成功，
// 也不能让它下一轮马上再崩一次。
package guard

import (
	"fmt"
	"log/slog"
	"runtime"
	"runtime/debug"
	"sync"
	"time"
)

// Guard 记着哪一处、什么说明最近记过日志。零值可用；可以被多个 goroutine 同时使用。每个用它的服务各有一个
// （测试之间互不影响）。
type Guard struct {
	mu   sync.Mutex
	last map[string]time.Time // "哪一处\x00说明" → 上次记日志的时间
}

// maxMarks：记着的"哪一处、什么说明"超过这么多时，清掉一小时以前的（说明里带下标，种类可能越攒越多）。
const maxMarks = 1000

// Run 运行 fn；fn 里 panic 时接住、记日志（见包说明），返回 false。log 为 nil 时不记。
func (g *Guard) Run(log *slog.Logger, where string, fn func()) (ok bool) {
	defer func() {
		if p := recover(); p != nil {
			ok = false
			g.Report(log, where, p)
		}
	}()
	fn()
	return true
}

// Report 记下一次已经接住的 panic（在 defer 里 recover 之后调用：这时堆栈还没退，记下的是 panic 的地方）。
func (g *Guard) Report(log *slog.Logger, where string, p any) {
	text := Text(p)
	if log == nil || !g.Allow("panic:"+where, text) {
		return
	}
	log.Error("后台处理出了程序错误，这一件按失败处理", "where", where, "panic", text, "stack", string(debug.Stack()))
}

// Text 是 panic 的值能放进日志的部分：运行时错误的说明；别的只说类型。
func Text(p any) string {
	if e, ok := p.(runtime.Error); ok {
		return e.Error()
	}
	return fmt.Sprintf("%T（值可能带外部文字，不记）", p)
}

// Allow：key 这一处、text 这个说明一小时之内没记过，就记下这一次、返回 true（调用方这时才写日志）。
func (g *Guard) Allow(key, text string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	now := time.Now()
	if g.last == nil {
		g.last = map[string]time.Time{}
	}
	k := key + "\x00" + text
	if at, ok := g.last[k]; ok && now.Sub(at) < time.Hour {
		return false
	}
	if len(g.last) >= maxMarks {
		for old, at := range g.last {
			if now.Sub(at) >= time.Hour {
				delete(g.last, old)
			}
		}
	}
	g.last[k] = now
	return true
}
