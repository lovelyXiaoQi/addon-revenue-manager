package qqai

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"arris/internal/apperr"
	"arris/internal/audit"
	"arris/internal/bjtime"
	"arris/internal/db"
	"arris/internal/qqcmd"
)

// UnavailableError 是识别器此刻用不了（暂停、冷却、熔断、在途占满、这一次调用失败）：错误链里有
// qqcmd.ErrRecognizerUnavailable，指令层据此回"识别暂不可用"。文字里只有代号。
type UnavailableError struct {
	Code string
}

func (e *UnavailableError) Error() string { return "模糊识别暂不可用（" + e.Code + "）" }
func (e *UnavailableError) Unwrap() error { return qqcmd.ErrRecognizerUnavailable }

func unavailable(code string) error { return &UnavailableError{Code: code} }

// Active 实现 qqcmd.RecognizerActivity：只读一列（启用）。库的约束保证启用着的配置地址、模型、密钥都在，并且当前这份配置测试
// 通过，所以停用、没配置齐、没测过的都是假，指令层据此不为识别器查可见组件。读库出错时回真：交给 Recognize 照常报错。
// 密钥解不开这种少见的情形这里看不出来，由 Recognize 按没认出来回。
func (s *Service) Active(ctx context.Context) bool {
	var enabled bool
	err := s.db.QueryRowContext(ctx, `SELECT enabled FROM qq_ai WHERE id = 1`).Scan(&enabled)
	if errors.Is(err, sql.ErrNoRows) {
		return false
	}
	return err != nil || enabled
}

// Recognize 实现 qqcmd.Recognizer。停用、没配置齐、当前配置没测过时直接回没认出来，不出网；本地先拦的也一样。
// 暂停、冷却、熔断、在途占满、调用失败（超时、连不上、上游报错、回复看不懂）时回 UnavailableError。
// 模型回 none、正文不合规则、序号不在清单里、指令层的校验不过：没认出来。
func (s *Service) Recognize(ctx context.Context, in qqcmd.RecognizeInput) (qqcmd.Command, bool, error) {
	r, err := load(ctx, s.db)
	if err != nil {
		return qqcmd.Command{}, false, err
	}
	key, ks := s.key(r)
	if !r.usable(ks) {
		return qqcmd.Command{}, false, nil
	}
	clean, rule := screen(in.Text)
	if rule != "" {
		s.count(func(c *Counts) { c.Filtered++ })
		return qqcmd.Command{}, false, nil
	}
	in.Text = clean
	body, names, err := buildRequest(r, in, pickNames(in.Components))
	if err != nil {
		return qqcmd.Command{}, false, err
	}
	if ctx.Err() != nil {
		s.count(func(c *Counts) { c.Unavailable++ })
		return qqcmd.Command{}, false, unavailable(CodeTimeout)
	}
	release, code := s.acquire(r.profile, s.Now())
	if code != "" {
		s.count(func(c *Counts) { c.Unavailable++ })
		return qqcmd.Command{}, false, unavailable(code)
	}
	o := s.call(ctx, r, key, body)
	release()
	s.settle(r.profile, o, s.Now())
	if o.failed() {
		s.count(func(c *Counts) { c.Calls++; c.Failed++ })
		return qqcmd.Command{}, false, unavailable(o.code)
	}
	// 调用期间配置换了代或者停用了：结果属于旧配置，不用。
	if cur, err := load(ctx, s.db); err != nil || cur.profile != r.profile || !cur.enabled {
		s.count(func(c *Counts) { c.Calls++; c.Unrecognized++ })
		return qqcmd.Command{}, false, err
	}
	cmd, reason := interpret(o, names, in.Today)
	ok := reason == ""
	s.count(func(c *Counts) {
		c.Calls++
		if ok {
			c.Recognized++
		} else {
			c.Unrecognized++
		}
	})
	return cmd, ok, nil
}

// interpret 把一个 choice 变成指令：正常说完（finish_reason 是 stop）、没有工具调用和拒答、正文合规则、不是 none、时间认得、
// 序号在清单里、过得了指令层的校验。没认出来时 reason 是拒收的原因（只给抽测看）。
func interpret(o outcome, names []string, today bjtime.Day) (qqcmd.Command, string) {
	switch {
	case o.finish != "stop":
		return qqcmd.Command{}, rejectUnfinished
	case o.toolCalls:
		return qqcmd.Command{}, rejectToolCall
	case o.tooLong:
		return qqcmd.Command{}, rejectTooLong
	}
	rep, reason := parseReply(o.content)
	if reason != "" {
		return qqcmd.Command{}, reason
	}
	return rep.command(names, today)
}

// ───────────────────────── 抽测（arris qq-ai-try） ─────────────────────────

// TryResult 是抽测的一条：本地先拦了的（没调用）、调用失败的代号、认出来的指令（解析之后的结构，不是模型原文）、没认出来的原因。
type TryResult struct {
	Local      bool          // 本地先拦了，没调用
	Code       string        // 调用的结果：CodeOK 拿到了一个回答（认没认出来看 Recognized）；否则是失败的代号
	Status     int           // 上游的 HTTP 状态码；0 = 没拿到
	Recognized bool          // 认出了一条指令（none、不合规则的为假）
	Command    qqcmd.Command // Recognized 时：认出来的指令（组件是清单里的名字）
	Reject     string        // CodeOK 却没认出来时的原因："none"（模型回的就是 none），别的是不合规则的那一处（bad_range 这类代号）
	Elapsed    time.Duration // 调用耗时（本地先拦的为 0）
}

// TryHost 核对抽测要用的配置（只读）：地址、模型、密钥都在、密钥解得开、当前这份配置测试连接通过过（启没启用不管）。返回基础地址
// 的主机名（只打印它）；不齐时的错误说清缺什么（不带地址、密钥）。
func (s *Service) TryHost(ctx context.Context) (string, error) {
	r, err := load(ctx, s.db)
	if err != nil {
		return "", err
	}
	_, ks := s.key(r)
	var missing []string
	switch {
	case !r.exists:
		return "", errors.New("模糊指令识别还没配置（通知设置里填服务地址、API 密钥、模型）")
	case r.base == "":
		missing = append(missing, "服务地址")
	}
	if r.model == "" {
		missing = append(missing, "模型")
	}
	switch ks {
	case keyNone:
		missing = append(missing, "API 密钥")
	case keyUnreadable:
		missing = append(missing, "API 密钥（解不开：服务器密钥换过，或地址改过）")
	}
	if len(missing) > 0 {
		return "", errors.New("模糊指令识别的配置缺：" + strings.Join(missing, "、"))
	}
	if !r.tested() {
		return "", errors.New("模糊指令识别当前的配置还没通过测试连接（通知设置里点「测试连接」）")
	}
	return hostOf(r.base), nil
}

// hostOf 是基础地址的主机名。
func hostOf(base string) string {
	host := strings.TrimPrefix(base, "https://")
	if i := strings.IndexByte(host, '/'); i >= 0 {
		host = host[:i]
	}
	return host
}

// Try 用保存着的配置问一次（同运行时的本地先拦、请求、出站检查、严格校验），不看启没启用、不占在途名额、不改运行状态（暂停、
// 冷却、熔断、计数）、不写库。配置不齐时同 TryHost 的错误。
func (s *Service) Try(ctx context.Context, in qqcmd.RecognizeInput) (TryResult, error) {
	if _, err := s.TryHost(ctx); err != nil {
		return TryResult{}, err
	}
	r, err := load(ctx, s.db)
	if err != nil {
		return TryResult{}, err
	}
	key, _ := s.key(r)
	clean, rule := screen(in.Text)
	if rule != "" {
		return TryResult{Local: true}, nil
	}
	in.Text = clean
	body, names, err := buildRequest(r, in, pickNames(in.Components))
	if err != nil {
		return TryResult{}, err
	}
	o := s.call(ctx, r, key, body)
	res := TryResult{Code: o.code, Status: o.status, Elapsed: o.elapsed}
	if o.failed() {
		if o.code == codeCanceled {
			res.Code = CodeTimeout
		}
		return res, nil
	}
	res.Command, res.Reject = interpret(o, names, in.Today)
	res.Recognized = res.Reject == ""
	return res, nil
}

// Pausing：这个代号（和上游的 HTTP 状态码）是运行时会暂停调用的那一类（鉴权、欠费、无权、模型或路径不对、地址被挡、要求跳转、
// 回了流式）。抽测遇到它就停。
func Pausing(code string, status int) bool {
	return classify(outcome{code: code, status: status}) == classPause
}

// ───────────────────────── 测试连接 ─────────────────────────

// TestResult 是一次实际执行了的测试连接。
type TestResult struct {
	OK             bool
	Code           string // Code* 之一
	UpstreamStatus int    // 上游的 HTTP 状态码；0 = 没拿到
	ElapsedMS      int64
	Revision       int64 // 测的是哪个版本的配置
}

// RetryError 是测试连接被限次拒绝（429 qq_ai_test_limited）：错误链里有 *apperr.Error，RetryAfter 是多久之后可以再试。
type RetryError struct {
	RetryAfter time.Duration
	app        *apperr.Error
}

func (e *RetryError) Error() string { return e.app.Message }
func (e *RetryError) Unwrap() error { return e.app }

// RetryAfterSeconds 是向上取整的秒数，至少 1。
func (e *RetryError) RetryAfterSeconds() int64 {
	return max(int64((e.RetryAfter+time.Second-1)/time.Second), 1)
}

// GetHeaders 让 HTTP 层（Huma 的 HeadersError）在响应上带 Retry-After。
func (e *RetryError) GetHeaders() http.Header {
	h := http.Header{}
	h.Set("Retry-After", strconv.FormatInt(e.RetryAfterSeconds(), 10))
	return h
}

// Test 用保存着的配置做一次极小的合成补全（同一个系统提示、同一条请求、校验和出站检查），必须得到预期的那条指令
// （{"intent":"flow"} 或 {"intent":"flow","range":"today"}）。测试不发 QQ 消息、不占运行时的在途名额，可以测停用着的配置。
//
// 本地拒绝（什么都不发、不记结果）：版本号对不上 409 qq_ai_revision_conflict；地址、密钥、模型没填 409 qq_ai_incomplete；
// 同一个管理员 10 分钟里超过 3 次 429 qq_ai_test_limited（带多久之后再试）。实际执行了的（包括密钥解不开、没有出网的
// key_unreadable）记进库里（配置在测试期间换了代的不记）和审计；通过了，这份模型配置就可以启用，运行时的暂停、冷却、熔断清掉；
// 鉴权、欠费这类失败让运行时也暂停。
func (s *Service) Test(ctx context.Context, expectedRevision int64, actor Actor) (*TestResult, error) {
	r, err := load(ctx, s.db)
	if err != nil {
		return nil, err
	}
	if expectedRevision != r.revision {
		return nil, errConflict("未测试")
	}
	key, ks := s.key(r)
	if !r.exists || r.base == "" || r.model == "" || ks == keyNone {
		return nil, errIncomplete()
	}
	if wait, ok := s.takeTest(actor.UserID, s.Now()); !ok {
		return nil, &RetryError{RetryAfter: wait, app: apperr.New(http.StatusTooManyRequests, "qq_ai_test_limited", "测试连接过于频繁")}
	}
	res := &TestResult{Revision: r.revision}
	var o outcome
	if ks == keyUnreadable {
		o = outcome{code: CodeKeyUnreadable}
	} else {
		body, _, err := buildRequest(r, qqcmd.RecognizeInput{Text: testText, Today: bjtime.Of(s.Now())}, nil)
		if err != nil {
			return nil, err
		}
		o = s.call(ctx, r, key, body)
	}
	res.Code, res.UpstreamStatus, res.ElapsedMS = testCode(o, bjtime.Of(s.Now())), o.status, o.elapsed.Milliseconds()
	res.OK = res.Code == CodeOK
	now := s.Now()
	if res.OK {
		s.recover(r.profile)
	} else if classify(o) == classPause {
		s.settle(r.profile, o, now)
	}
	err = db.Tx(ctx, s.db, func(tx *sql.Tx) error {
		cur, err := load(ctx, tx)
		if err != nil {
			return err
		}
		if cur.exists && cur.profile == r.profile {
			passed := cur.passed
			if res.OK {
				passed = sql.NullInt64{Int64: r.profile, Valid: true}
			}
			if _, err := tx.ExecContext(ctx, `UPDATE qq_ai SET test_at = ?, test_ok = ?, test_code = ?, test_status = ?, test_elapsed_ms = ?,
				test_revision = ?, test_profile = ?, passed_profile = ? WHERE id = 1`, now.Unix(), res.OK, res.Code,
				sql.NullInt64{Int64: int64(res.UpstreamStatus), Valid: res.UpstreamStatus != 0}, res.ElapsedMS, r.revision, r.profile,
				passed); err != nil {
				return err
			}
		}
		detail := map[string]any{"code": res.Code, "revision": r.revision, "elapsed_ms": res.ElapsedMS}
		if res.UpstreamStatus != 0 {
			detail["upstream_status"] = res.UpstreamStatus
		}
		return audit.Record(ctx, tx, audit.Entry{UserID: nullable(actor.UserID), Username: actor.Username, Action: ActionTested,
			Detail: detail, IP: actor.IP, At: now})
	})
	if err != nil {
		return nil, err
	}
	return res, nil
}

// testCode 是测试连接的结果代号：没拿到 choice 时是那个失败的代号；拿到了：没说完是 truncated，工具调用、正文不合规则是
// bad_response，合规则却不是预期的那条指令（今天的流水：intent 是 flow，range 不写或者是今天——token today，或者运行时同样认作
// 今天的说法，别的都不写）是 invalid_intent。
func testCode(o outcome, today bjtime.Day) string {
	switch {
	case o.failed():
		if o.code == codeCanceled {
			return CodeTimeout
		}
		return o.code
	case o.finish == "length":
		return CodeTruncated
	case o.finish != "stop" || o.toolCalls || o.tooLong:
		return CodeBadResponse
	}
	cmd, reason := interpret(o, nil, today)
	switch reason {
	case "":
		if cmd != (qqcmd.Command{Kind: qqcmd.KindFlow, Span: qqcmd.SpanToday}) {
			return CodeInvalidIntent
		}
		return CodeOK
	case rejectNone:
		return CodeInvalidIntent
	}
	return CodeBadResponse
}
