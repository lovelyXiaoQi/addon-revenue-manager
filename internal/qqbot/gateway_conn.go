package qqbot

import (
	"context"
	"encoding/json"
	"log/slog"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
)

// wsConn 是一条连接：一个读泵（控制帧当场处理，分发帧进队列）、一个派发泵（按序交给 Handler、提交 s）、
// 主协程（等 Hello、鉴权、心跳、等上线）。旧连接的回执和定时器都在自己的 wsConn 里，不会串到新连接。
//
// 握手按阶段收：新建的会话（Identify）只有合法的 READY 算完成，收到 RESUMED 是协议错误；恢复的会话（Resume）只有
// RESUMED 算完成，收到 READY 是协议错误。新建会话的截止不被别的事件延长；恢复时 s 在往前走才续等，总共有上限。
type wsConn struct {
	s     *Stream
	p     connPlan
	conn  *websocket.Conn
	token string

	queue    chan frame    // 读泵 → 派发泵；满了就断开（之后从提交的 s 恢复），不随意推进游标
	hello    chan struct{} // 第一个 Hello 到了时关闭
	authDone chan struct{} // 鉴权（Identify / Resume）写成功时关闭：在这之前读泵停在第一个 Hello 之后；写失败时不关（连接以 done 结束）
	online   chan struct{} // READY / RESUMED 处理完时关闭
	progress chan struct{} // 恢复补发的 s 往前走了
	done     chan struct{} // 该结束了
	endOnce  sync.Once
	end      connEnd

	authSent   atomic.Bool // 这条连接（在收到 Hello 之后）发出的 Identify / Resume 已经写成功（关 authDone 之前置位）
	helloOnce  sync.Once
	onlineOnce sync.Once

	mu          sync.Mutex
	interval    time.Duration
	lastSeq     int64 // 收到过的最大的 s（心跳用；只增不减），和提交的 s（Resume 用）分开
	hasLastSeq  bool
	beatPending bool
	beatSent    time.Time
	isOnline    bool
	onlineAt    time.Time
}

func (c *wsConn) finish(e connEnd) {
	c.endOnce.Do(func() {
		c.end = e
		close(c.done)
	})
}

// markOnline 记下上线的时刻（在公布在线状态之前：稳定在线的计时从这里起）。
func (c *wsConn) markOnline(what string, at time.Time) {
	c.onlineOnce.Do(func() {
		c.mu.Lock()
		c.isOnline, c.onlineAt = true, at
		c.mu.Unlock()
		close(c.online)
		c.s.trace(Trace{Conn: c.p.gen, Kind: TraceOnline, Value: what})
	})
}

func (c *wsConn) onlineNow() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.isOnline
}

func (c *wsConn) run(ctx context.Context) {
	cctx, cancel := context.WithCancel(ctx)
	var rd, dp sync.WaitGroup
	rd.Add(1)
	go func() {
		defer rd.Done()
		c.readLoop(cctx)
	}()
	dp.Add(1)
	go func() {
		defer dp.Done()
		// Handler 用 Stream 的 ctx：连接断了，队列里已经收到的事件照样处理完（它们的 s 随之提交）；只有 Stop 时取消。
		c.dispatchLoop(ctx)
	}()
	c.drive(cctx)
	// 不发关闭帧：腾讯没写客户端发 1000 之后会话还能不能 Resume，按断网处理最稳。
	cancel()
	_ = c.conn.CloseNow()
	rd.Wait()
	dp.Wait()
}

// drive 是主协程：等 Hello，发 Identify / Resume，按 Hello 给的周期心跳，等 READY / RESUMED。
func (c *wsConn) drive(ctx context.Context) {
	s := c.s
	hs := time.NewTimer(s.handshakeTimeout)
	defer hs.Stop()
	select {
	case <-c.hello:
	case <-c.done:
		return
	case <-ctx.Done():
		c.finish(connEnd{kind: endLocal, reason: "已停止"})
		return
	case <-hs.C:
		c.finish(connEnd{kind: endHandshakeTimeout, reason: "等 Hello 超时"})
		return
	}
	var payload []byte
	if r := c.p.resume; r != nil {
		payload = resumeFrame(c.token, r.SessionID, r.Seq)
	} else {
		payload = identifyFrame(c.token, c.p.intents)
	}
	// 写成功返回之后才算鉴权已发出。从第一个 Hello 到这次写返回，读泵不读：写还没完成（比如被对端卡住、对端一个字节
	// 都没收到）时对端提前发的 READY / RESUMED 留在连接里，写失败时连接就此结束、它们永远不会被处理，不会因此上线、
	// 公布恢复点。之所以不在读泵里按“收到时写返回了没有”判断：写其实已经交给系统、只是这边的协程还没走到置位那一行时，
	// 正常的 READY 也可能先被读到，机器一忙就会被误判成协议错误。
	//
	// 写失败时先记下结束、不关 authDone：读泵只能从 done 醒来，一帧都不再读。要是先放开读泵（关 authDone）再记结束，
	// 读泵会在这中间读到对端提前发的 READY，派发泵抢先以“鉴权之前收到了 READY”结束这条连接——那是协议错误，同一个
	// 协议错误连续几次就判终态停下，而写失败本该按断网重连。
	err := c.write(ctx, payload)
	if err != nil {
		c.finish(connEnd{kind: endNetwork, reason: "发送鉴权失败"})
		return
	}
	c.authSent.Store(true)
	close(c.authDone)
	authAt := time.Now()
	if r := c.p.resume; r != nil {
		s.trace(Trace{Conn: c.p.gen, Kind: TraceResume, Op: opResume, Seq: r.Seq, HasSeq: true})
	} else {
		s.trace(Trace{Conn: c.p.gen, Kind: TraceIdentify, Op: opIdentify, Value: strconv.FormatInt(int64(c.p.intents), 10)})
	}
	// 心跳从鉴权发出后开始，第一拍在一个完整周期处。
	hs.Reset(s.handshakeTimeout)
	hsC := hs.C
	beat := time.NewTimer(c.beatInterval())
	defer beat.Stop()
	online := c.online
	waiting := "等 READY 超时"
	if c.p.resume != nil {
		waiting = "等 RESUMED 超时"
	}
	limit := time.Duration(maxHandshakeFactor) * s.handshakeTimeout
	for {
		select {
		case <-c.done:
			return
		case <-ctx.Done():
			c.finish(connEnd{kind: endLocal, reason: "已停止"})
			return
		case <-online:
			online, hsC = nil, nil
			hs.Stop()
		case <-c.progress:
			// 只有恢复补发在往前走才续等，总共不超过 limit。
			if online != nil && c.p.resume != nil {
				if left := limit - time.Since(authAt); left > 0 {
					hs.Reset(min(s.handshakeTimeout, left))
				}
			}
		case <-hsC:
			c.finish(connEnd{kind: endHandshakeTimeout, reason: waiting})
			return
		case <-beat.C:
			if !c.beat(ctx) {
				return
			}
			beat.Reset(c.beatInterval())
		}
	}
}

func (c *wsConn) beatInterval() time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.interval
}

// beat 发一拍心跳。上一拍到现在还没有回执就判死（收到别的帧不能代替回执）。
func (c *wsConn) beat(ctx context.Context) bool {
	c.mu.Lock()
	if c.beatPending {
		c.mu.Unlock()
		c.finish(connEnd{kind: endNoAck, reason: "心跳没有回执"})
		return false
	}
	c.beatPending, c.beatSent = true, time.Now()
	seq, has := c.lastSeq, c.hasLastSeq
	c.mu.Unlock()
	if err := c.write(ctx, heartbeatFrame(seq, has)); err != nil {
		c.finish(connEnd{kind: endNetwork, reason: "发送心跳失败"})
		return false
	}
	v := "null"
	if has {
		v = strconv.FormatInt(seq, 10)
	}
	c.s.trace(Trace{Conn: c.p.gen, Kind: TraceHeartbeat, Op: opHeartbeat, Value: v})
	return true
}

func (c *wsConn) write(ctx context.Context, b []byte) error {
	wctx, cancel := context.WithTimeout(ctx, writeTimeout)
	defer cancel()
	return c.conn.Write(wctx, websocket.MessageText, b)
}

// readLoop 是读泵。读消息不设单独的超时：coder/websocket 取消读的 ctx 会直接关掉连接，活性靠心跳回执判断。
func (c *wsConn) readLoop(ctx context.Context) {
	defer close(c.queue)
	s := c.s
	helloSeen := false
	for {
		typ, data, err := c.conn.Read(ctx)
		if err != nil {
			c.finish(readEnd(ctx, err))
			return
		}
		f, ok := parseFrame(data)
		if typ != websocket.MessageText || !ok {
			s.trace(Trace{Conn: c.p.gen, Kind: TraceBadFrame, Bytes: len(data)})
			c.finish(connEnd{kind: endBadFrame, reason: "收到解不开的帧"})
			return
		}
		advanced := false
		if f.HasS {
			c.mu.Lock()
			if !c.hasLastSeq || f.S > c.lastSeq {
				c.lastSeq, c.hasLastSeq, advanced = f.S, true, true
			}
			c.mu.Unlock()
		}
		switch f.Op {
		case opDispatch:
			f.preAuth = !c.authSent.Load()
			s.trace(Trace{Conn: c.p.gen, Kind: TraceDispatch, Op: f.Op, Type: traceType(f.T), Seq: f.S, HasSeq: f.HasS, Bytes: f.Size})
			select {
			case c.queue <- f:
			default:
				c.finish(connEnd{kind: endQueueFull, reason: "事件处理跟不上"})
				return
			}
			if advanced {
				select {
				case c.progress <- struct{}{}:
				default:
				}
			}
		case opHello:
			if !c.onHello(f) {
				return
			}
			if !helloSeen {
				helloSeen = true
				// 等鉴权写成功再读下一帧（见 drive）：之后读到的都在鉴权写成功之后。写失败时 authDone 不关，只会从 done 醒来。
				select {
				case <-c.authDone:
				case <-c.done:
					return
				case <-ctx.Done():
					c.finish(connEnd{kind: endLocal, reason: "已停止"})
					return
				}
			}
		case opHeartbeatAck:
			c.onAck()
		case opReconnect:
			s.trace(c.control(TraceReconnect, f, ""))
			c.finish(connEnd{kind: endReconnect, reason: "腾讯要求重连（op 7）"})
			return
		case opInvalidSession:
			v := boolField(f.D)
			s.trace(c.control(TraceInvalidSession, f, v))
			c.finish(connEnd{kind: endInvalidSession, resumable: v == "true", reason: "会话失效（op 9，d=" + v + "）"})
			return
		case opHeartbeat:
			// 文档把 op 1 列为双向，但没给腾讯主动发的示例和应答契约：记下来，照常按周期心跳，不立刻回（免得回环）。
			s.trace(c.control(TraceServerHeartbeat, f, ""))
		default:
			s.trace(c.control(TraceUnknownOp, f, ""))
		}
	}
}

// control 是控制帧的 Trace：d 只记类型和数量（shapeOf），不记键名和取值。
func (c *wsConn) control(kind TraceKind, f frame, value string) Trace {
	return Trace{Conn: c.p.gen, Kind: kind, Op: f.Op, Seq: f.S, HasSeq: f.HasS, Value: value, Bytes: f.Size, Shape: shapeOf(f.D)}
}

// onHello 取心跳周期。第二个 Hello 只换周期（下一拍起用），不重新鉴权（一条连接只发一次 2 或 6）。
func (c *wsConn) onHello(f frame) bool {
	ms, ok := int64(0), false
	if o, isObj := asObject(f.D); isObj {
		ms, ok = jsonInt(o["heartbeat_interval"])
	}
	if !ok || ms <= 0 {
		c.s.trace(c.control(TraceHello, f, "invalid"))
		c.finish(connEnd{kind: endProtocol, reason: "Hello 里没有心跳周期"})
		return false
	}
	given := time.Duration(min(ms, int64(maxHeartbeat/time.Millisecond))) * time.Millisecond
	iv := max(given, c.s.minBeat) // 比下限还短时按下限（太密会触发 4008）
	c.mu.Lock()
	again := c.interval != 0
	c.interval = iv
	c.mu.Unlock()
	t := Trace{Conn: c.p.gen, Kind: TraceHello, Op: f.Op, Bytes: f.Size, Shape: "heartbeat_interval:int", Latency: given}
	if again {
		t.Value = "again"
	}
	c.s.trace(t)
	c.helloOnce.Do(func() { close(c.hello) })
	return true
}

func (c *wsConn) onAck() {
	c.mu.Lock()
	if !c.beatPending {
		c.mu.Unlock()
		c.s.trace(Trace{Conn: c.p.gen, Kind: TraceAck, Op: opHeartbeatAck, Value: "unexpected"})
		return
	}
	rtt := time.Since(c.beatSent)
	c.beatPending = false
	c.mu.Unlock()
	now := c.s.now()
	c.s.count(func(st *Status) { st.LastAck, st.AckLatency = now, rtt })
	c.s.trace(Trace{Conn: c.p.gen, Kind: TraceAck, Op: opHeartbeatAck, Latency: rtt})
}

func readEnd(ctx context.Context, err error) connEnd {
	if ctx.Err() != nil {
		return connEnd{kind: endLocal, reason: "已停止"}
	}
	if code := websocket.CloseStatus(err); code != -1 {
		return connEnd{kind: endClosed, code: int(code), reason: "腾讯关闭了连接"}
	}
	return connEnd{kind: endNetwork, reason: "连接断了"}
}

// dispatchLoop 是派发泵：按收到的次序处理，一条处理完（提交了 s）才处理下一条。
func (c *wsConn) dispatchLoop(ctx context.Context) {
	failed := false
	for f := range c.queue {
		if failed || ctx.Err() != nil {
			continue // 不处理、不提交：恢复后腾讯会补发
		}
		if !c.s.dispatch(ctx, c, f) {
			failed = true
		}
	}
}

// dispatch 处理一条分发帧。返回 false 时这条没提交，连接要断开。
func (s *Stream) dispatch(ctx context.Context, c *wsConn, f frame) bool {
	now := s.now()
	var ev *Event
	if !s.g.Run(s.opts.Logger, "qqbot.parseEvent", func() { ev = parseEvent(f, now) }) {
		// 解析出了程序错误（坏输入）：隔离这一条（算已消费），不让坏包挡住后面的事件。
		s.count(func(st *Status) { st.Isolated++ })
		s.trace(Trace{Conn: c.p.gen, Kind: TraceHandlerPanic, Type: traceType(f.T), Seq: f.S, HasSeq: f.HasS, Value: "parse"})
		s.commit(f, "", now)
		return true
	}
	ev.AppID = s.c.appID
	switch {
	case f.preAuth && (ev.Type == EventReady || ev.Type == EventResumed):
		c.finish(connEnd{kind: endProtocol, reason: "鉴权之前收到了 " + ev.Type})
		return false
	case ev.Type == EventReady:
		return s.onReady(ctx, c, f, ev, now)
	case ev.Type == EventResumed:
		return s.onResumed(ctx, c, f, ev, now)
	case f.preAuth || c.p.resume == nil && !c.onlineNow():
		// 握手没走完：鉴权之前，或新建会话的 READY 之前。不交给 Handler、不提交（还没有会话）；恢复时鉴权之后的补发照常交。
		s.count(func(st *Status) { st.Early++ })
		s.trace(Trace{Conn: c.p.gen, Kind: TraceEarly, Type: traceType(f.T), Seq: f.S, HasSeq: f.HasS})
		return true
	}
	s.mu.Lock()
	ev.Session = s.point.SessionID
	kind := ""
	if f.HasS && s.point.SessionID != "" && f.S <= s.point.Seq {
		// 同一会话里不大于已提交的 s：同一个事件（事件键一样）是重复，不再交出；别的是倒退，照样交出但不提交。
		if key := ev.Key(); key != "" && s.recent[f.S] == key {
			kind = "duplicate"
		} else {
			kind = "regression"
		}
	}
	s.mu.Unlock()
	switch {
	case kind == "duplicate":
		s.count(func(st *Status) { st.Duplicates++ })
		s.trace(Trace{Conn: c.p.gen, Kind: TraceDuplicate, Type: traceType(f.T), Seq: f.S, HasSeq: true})
		return true
	case kind == "regression":
		s.count(func(st *Status) { st.Regressions++ })
		s.trace(Trace{Conn: c.p.gen, Kind: TraceRegression, Type: traceType(f.T), Seq: f.S, HasSeq: true})
	case !f.HasS:
		s.count(func(st *Status) { st.NoSeq++ })
	}
	err, panicked := s.callHandler(ctx, ev)
	switch {
	case panicked:
		// 业务处理 panic：这一条隔离（算已提交，Status.Isolated 可见），别让它每次重连都再崩一次。
		s.count(func(st *Status) { st.Isolated++ })
		s.trace(Trace{Conn: c.p.gen, Kind: TraceHandlerPanic, Type: traceType(f.T), Seq: f.S, HasSeq: f.HasS, Value: "handler"})
	case err != nil:
		c.finish(connEnd{kind: endHandler, reason: "处理事件失败"})
		return false
	}
	if kind == "" {
		s.commit(f, ev.Key(), now)
	}
	return true
}

// onReady：新建的会话。Handler 成功之后才把它公布成恢复点、标在线、填 Gap；失败时什么都不改（下次重新 Identify）。
// 同一会话的 READY 再来一次是重复（不倒回游标）；已上线的连接上另一个会话的 READY 是协议错误。
// 恢复时腾讯回的是新会话的 READY：按“会话被换了”处理——旧会话最后提交之后的事件可能漏收（记进 Gap），接受新会话；
// 不拿旧会话反复重试（两个官方 SDK 都这样宽容；腾讯会不会这样回要实测）。
func (s *Stream) onReady(ctx context.Context, c *wsConn, f frame, ev *Event, now time.Time) bool {
	if ev.Ready == nil || ev.Ready.SessionID == "" {
		c.finish(connEnd{kind: endProtocol, reason: "READY 里没有 session_id"})
		return false
	}
	if c.onlineNow() {
		s.mu.Lock()
		same := s.point.SessionID == ev.Ready.SessionID
		s.mu.Unlock()
		if same {
			s.count(func(st *Status) { st.Duplicates++ })
			s.trace(Trace{Conn: c.p.gen, Kind: TraceDuplicate, Type: EventReady, Seq: f.S, HasSeq: f.HasS})
			return true
		}
		c.finish(connEnd{kind: endProtocol, reason: "同一条连接收到第二个 READY"})
		return false
	}
	s.mu.Lock()
	gapFrom := s.pendingGap
	if c.p.resume != nil && gapFrom.IsZero() && s.point.SessionID != ev.Ready.SessionID {
		gapFrom = s.point.At
		if gapFrom.IsZero() {
			gapFrom = now
		}
		s.pendingGap = gapFrom // Handler 失败时留着，下一个处理成功的 READY 再填 Gap
	}
	s.mu.Unlock()
	if !gapFrom.IsZero() {
		ev.Ready.Replaced, ev.Ready.GapFrom = true, gapFrom
	}
	ev.Session = ev.Ready.SessionID
	if err, panicked := s.callHandler(ctx, ev); err != nil || panicked {
		c.finish(connEnd{kind: endHandler, reason: "处理 READY 失败"})
		return false
	}
	seq := int64(0)
	if f.HasS {
		seq = f.S
	}
	s.mu.Lock()
	// 新会话：旧会话和旧 seq 一起换掉。
	s.point = ResumePoint{AppID: s.c.appID, SessionID: ev.Ready.SessionID, Seq: seq, Intents: c.p.intents, Shard: defaultShard, At: now}
	s.recent, s.recentSeqs = nil, nil
	if !gapFrom.IsZero() {
		s.status.Gap = &Gap{From: gapFrom, To: now}
		s.pendingGap = time.Time{}
	}
	s.mu.Unlock()
	c.markOnline("ready", now)
	s.update(func(st *Status) { st.State, st.Reason, st.CloseCode, st.LastReady = StateOnline, "", 0, now })
	s.log(slog.LevelInfo, "QQ 长连接在线（新会话）", "conn", c.p.gen)
	return true
}

// onResumed：恢复的会话补发完了。Handler 成功之后才提交它的 s、标在线；新建的会话收到 RESUMED 是协议错误。
func (s *Stream) onResumed(ctx context.Context, c *wsConn, f frame, ev *Event, now time.Time) bool {
	if c.p.resume == nil {
		c.finish(connEnd{kind: endProtocol, reason: "新建的会话收到了 RESUMED"})
		return false
	}
	if c.onlineNow() {
		s.count(func(st *Status) { st.Duplicates++ })
		s.trace(Trace{Conn: c.p.gen, Kind: TraceDuplicate, Type: EventResumed, Seq: f.S, HasSeq: f.HasS})
		return true
	}
	s.mu.Lock()
	ev.Session = s.point.SessionID
	s.mu.Unlock()
	if err, panicked := s.callHandler(ctx, ev); err != nil || panicked {
		c.finish(connEnd{kind: endHandler, reason: "处理 RESUMED 失败"})
		return false
	}
	s.commit(f, "", now)
	c.markOnline("resumed", now)
	s.update(func(st *Status) { st.State, st.Reason, st.CloseCode, st.LastResumed = StateOnline, "", 0, now })
	s.log(slog.LevelInfo, "QQ 长连接在线（已恢复）", "conn", c.p.gen)
	return true
}

// callHandler 调 Handler（guard 兜底，记下这是回调）。
func (s *Stream) callHandler(ctx context.Context, ev *Event) (err error, panicked bool) {
	ok := s.g.Run(s.opts.Logger, "qqbot.Handler", func() { s.callback(func() { err = s.opts.Handler(ctx, ev) }) })
	return err, !ok
}

// commit 推进已提交的 s（只增不减；还没有会话时不记），并记下这个 s 的事件键。
func (s *Stream) commit(f frame, key string, now time.Time) {
	if !f.HasS {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.point.SessionID == "" || f.S <= s.point.Seq {
		return
	}
	s.point.Seq, s.point.At = f.S, now
	if key == "" {
		return
	}
	if s.recent == nil {
		s.recent = map[int64]string{}
	}
	s.recent[f.S] = key
	s.recentSeqs = append(s.recentSeqs, f.S)
	if len(s.recentSeqs) > recentKeys {
		delete(s.recent, s.recentSeqs[0])
		s.recentSeqs = s.recentSeqs[1:]
	}
}

// ───────────────────────── 发出去的帧 ─────────────────────────

// heartbeatFrame：没收到过 s 时 d 必须是 JSON null（不能省略，也不能填 0）。
func heartbeatFrame(seq int64, has bool) []byte {
	if !has {
		return []byte(`{"op":1,"d":null}`)
	}
	return []byte(`{"op":1,"d":` + strconv.FormatInt(seq, 10) + `}`)
}

// identifyFrame：token 是 "QQBot " + 调用凭证（官方 Identify 表格）；properties 没有实际作用，照官方 Node SDK 省略
// （不上传主机名、用户名）。
func identifyFrame(token string, intents Intent) []byte {
	type identifyD struct {
		Token   string `json:"token"`
		Intents Intent `json:"intents"`
		Shard   [2]int `json:"shard"`
	}
	b, _ := json.Marshal(struct {
		Op int       `json:"op"`
		D  identifyD `json:"d"`
	}{opIdentify, identifyD{"QQBot " + token, intents, defaultShard}})
	return b
}

// resumeFrame：token 的写法和 Identify 一样带 QQBot 前缀（官方 Node SDK 也这样；botgo 的 Resume 放裸 token，
// 列入实测 P02，不自动换着试）。
func resumeFrame(token, sessionID string, seq int64) []byte {
	type resumeD struct {
		Token     string `json:"token"`
		SessionID string `json:"session_id"`
		Seq       int64  `json:"seq"`
	}
	b, _ := json.Marshal(struct {
		Op int     `json:"op"`
		D  resumeD `json:"d"`
	}{opResume, resumeD{"QQBot " + token, sessionID, seq}})
	return b
}
