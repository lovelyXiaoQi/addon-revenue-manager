package qqai

import (
	"net/http"
	"time"
)

// 运行状态（Runtime.State）。
const (
	RuntimeOff      = "off"      // 停用、没配置齐、当前配置没测过：不调用，按没认出来回
	RuntimeOK       = "ok"       // 正常
	RuntimePaused   = "paused"   // 暂停：Code 是原因（auth、billing……），直到配置变了或者测试连接成功
	RuntimeCooldown = "cooldown" // 冷却到 Until：Code 是 429 的原因（rate_limited、overloaded、quota_or_rate_unknown）或 circuit（熔断）
)

// CodeCircuit 是熔断（连续超时、连不上、5xx）时运行状态的代号。
const CodeCircuit = "circuit"

// Runtime 是此刻的运行状态。
type Runtime struct {
	State string
	Code  string    // paused、cooldown 的原因
	Since time.Time // 进入 paused、cooldown 的时刻
	Until time.Time // cooldown 到什么时候
	// LastFailure、LastFailureAt：这份模型配置最近一次调用失败的代号和时刻（没有时为空）。
	LastFailure   string
	LastFailureAt time.Time
}

// Counts 是这次运行以来的计数（只在内存里，重启从零数起）。Calls = Recognized + Unrecognized + Failed：真的发出去的调用；
// Filtered 是本地先拦掉、没调用的；Unavailable 是暂停、冷却、熔断、在途占满而没调用的。测试连接不算在内。
type Counts struct {
	Calls        int64
	Recognized   int64
	Unrecognized int64
	Failed       int64
	Filtered     int64
	Unavailable  int64
}

// runtimeState 是一份模型配置（profile）的运行状态；配置换代就从头开始。
type runtimeState struct {
	profile   int64
	pauseCode string
	pauseAt   time.Time
	coolCode  string
	coolAt    time.Time
	coolUntil time.Time
	fails     []time.Time // 连续的、算熔断的失败
	openAt    time.Time
	openUntil time.Time // 熔断到什么时候；零 = 没熔断
	probing   bool      // 熔断到点后放出去试的那一个请求还没回来
	lastCode  string
	lastAt    time.Time
}

// class 是一次调用的结果对运行状态的影响。
type class int

const (
	classOK       class = iota // 拿到了一个能读的回复（认没认出来都算）：熔断恢复
	classPause                 // 暂停这份配置
	classCooldown              // 429：冷却
	classCircuit               // 超时、连不上、5xx、回复看不懂：算熔断
	classOther                 // 别的失败（400 之类，多半是这一句的问题）：不熔断、不暂停
	classNone                  // 自己取消的：不算
)

// 400、413、422（unsupported）不暂停也不算熔断：它可能是这一句话的问题（比如上游的内容审核），暂停的话群里任何一个人
// 都能用一句话把这项功能停掉；配置本身不被接受的，测试连接时就过不了、启用不了。回了流式（200 的 unsupported）是配置的问题：暂停。
func classify(o outcome) class {
	switch {
	case o.code == CodeOK:
		return classOK
	case o.status == http.StatusTooManyRequests && o.code != CodeBilling:
		return classCooldown
	case o.code == CodeUnsupported && o.status == http.StatusOK:
		return classPause
	}
	switch o.code {
	case CodeAuth, CodeForbidden, CodeBilling, CodeModelNotFound, CodeEndpointOrModel, CodeBlockedAddress, CodeRedirect, CodeKeyUnreadable:
		return classPause
	case CodeTimeout, CodeUnreachable, CodeDNS, CodeTLS, CodeUpstreamError, CodeOverloaded, CodeBadResponse:
		return classCircuit
	case codeCanceled:
		return classNone
	}
	return classOther
}

// syncProfile 在配置换代时把运行状态清零。调用方持有 mu。
func (s *Service) syncProfile(profile int64) {
	if s.rt.profile != profile {
		s.rt = runtimeState{profile: profile}
	}
}

// acquire 看这份配置此刻能不能调用，能就占一个在途名额（用完调 release）；不能时返回原因的代号。
func (s *Service) acquire(profile int64, now time.Time) (release func(), code string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.syncProfile(profile)
	rt := &s.rt
	switch {
	case rt.pauseCode != "":
		return nil, rt.pauseCode
	case now.Before(rt.coolUntil):
		return nil, rt.coolCode
	}
	probe := false
	if !rt.openUntil.IsZero() {
		if now.Before(rt.openUntil) || rt.probing {
			return nil, CodeCircuit
		}
		probe = true
	}
	select {
	case s.slots <- struct{}{}:
	default:
		return nil, CodeLocalLimit
	}
	rt.probing = probe
	return func() { <-s.slots }, ""
}

// settle 按一次调用的结果改运行状态。配置在调用期间换了代的不算（结果属于旧配置）。
func (s *Service) settle(profile int64, o outcome, now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.rt.profile != profile {
		return
	}
	rt := &s.rt
	c := classify(o)
	if c != classOK && c != classNone {
		rt.lastCode, rt.lastAt = o.code, now
	}
	switch c {
	case classOK, classOther:
		rt.fails, rt.openAt, rt.openUntil, rt.probing = nil, time.Time{}, time.Time{}, false
	case classPause:
		rt.pauseCode, rt.pauseAt, rt.probing = o.code, now, false
	case classCooldown:
		rt.coolCode, rt.coolAt, rt.coolUntil = o.code, now, now.Add(o.retryAfter)
		rt.fails, rt.openAt, rt.openUntil, rt.probing = nil, time.Time{}, time.Time{}, false
	case classCircuit:
		if rt.probing {
			rt.fails, rt.openAt, rt.openUntil, rt.probing = nil, now, now.Add(circuitOpen), false
			return
		}
		keep := rt.fails[:0]
		for _, t := range rt.fails {
			if now.Sub(t) < circuitWindow {
				keep = append(keep, t)
			}
		}
		rt.fails = append(keep, now)
		if len(rt.fails) >= circuitFailures {
			rt.fails, rt.openAt, rt.openUntil = nil, now, now.Add(circuitOpen)
		}
	case classNone:
		rt.probing = false
	}
}

// recover 在测试连接成功后清掉这份配置的暂停、冷却、熔断。
func (s *Service) recover(profile int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.rt.profile == profile {
		s.rt = runtimeState{profile: profile, lastCode: s.rt.lastCode, lastAt: s.rt.lastAt}
	}
}

// runtime 是此刻的运行状态和计数。usable：配置启用了、齐了、测过。
func (s *Service) runtime(profile int64, usable bool, now time.Time) (Runtime, Counts) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.syncProfile(profile)
	rt := s.rt
	out := Runtime{State: RuntimeOK, LastFailure: rt.lastCode, LastFailureAt: rt.lastAt}
	switch {
	case !usable:
		out.State = RuntimeOff
	case rt.pauseCode != "":
		out.State, out.Code, out.Since = RuntimePaused, rt.pauseCode, rt.pauseAt
	case now.Before(rt.coolUntil):
		out.State, out.Code, out.Since, out.Until = RuntimeCooldown, rt.coolCode, rt.coolAt, rt.coolUntil
	case now.Before(rt.openUntil):
		out.State, out.Code, out.Since, out.Until = RuntimeCooldown, CodeCircuit, rt.openAt, rt.openUntil
	}
	return out, s.counts
}

// count 改计数。
func (s *Service) count(f func(*Counts)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f(&s.counts)
}

// takeTest 记一次测试连接（同一个管理员 testWindow 里最多 TestsPerAdmin 次）；到了上限返回还要等多久。
func (s *Service) takeTest(userID int64, now time.Time) (time.Duration, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var keep []time.Time
	for _, t := range s.tests[userID] {
		if now.Sub(t) < testWindow {
			keep = append(keep, t)
		}
	}
	if len(keep) >= TestsPerAdmin {
		s.tests[userID] = keep
		return keep[0].Add(testWindow).Sub(now), false
	}
	s.tests[userID] = append(keep, now)
	for id, list := range s.tests { // 顺手清掉早就过了窗口的人
		if len(list) > 0 && now.Sub(list[len(list)-1]) >= testWindow {
			delete(s.tests, id)
		}
	}
	return 0, true
}
