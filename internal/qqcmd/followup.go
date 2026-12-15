package qqcmd

import (
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// 追问（第二版）：同一个人（机器人、场景、群、发送者都相同）5 分钟内的上一条指令，只记它的结构——种类、组件的平台内部编号
// （不记名字）、时间段的 token 本身（last_week 记 last_week，不换成日期）、按天、前 N、排法、状态；那次的回复是组件重名的短选项
// 时同时记下那几个选项的编号。不记原话，不进库、不进日志，重启就没了。从最近一次执行成功（含回了重名短选项）算起 5 分钟有效；
// 最多 maxFollowups 个人，超了先丢最旧的。
//
// 两种用法：
//   - 字典层，不调识别器：上一条回的是重名短选项，这个人只发「1」「2」「3」或「第 N 个」，就选中对应的组件，照原指令执行；
//   - 交给识别器：字典认不出、要问识别器时，把这个人的上一条一起给它（组件换成名字，此刻看不到的去掉）。
//
// 别人的上一条绝不会被用到，换了群也不会。每次执行照旧按发问人此刻的权限重新校验。

const (
	// FollowupTTL：上一条记多久（从最近一次执行成功算起）。
	FollowupTTL = 5 * time.Minute
	// maxFollowups：最多记多少个人的上一条。
	maxFollowups = 512
)

// followup 是一个人的上一条。
type followup struct {
	cmd       Command // 执行成功的那条（组件已经换成 "#编号"，见 component；回了重名短选项的组件为空）
	component int64   // 那条只认出一个组件时它的编号；0 = 没有组件
	choices   []int64 // 回的是重名短选项时那几个组件的编号（依次是 1、2、3）
	at        time.Time
}

type followups struct {
	mu sync.Mutex
	m  map[string]followup
}

func newFollowups() *followups { return &followups{m: map[string]followup{}} }

// followupKey 是一个人：机器人、场景、群、发送者。匿名编号只在内存里，不写日志。
func followupKey(m Message) string {
	return m.AppID + "\x00" + m.Scene + "\x00" + m.GroupID + "\x00" + m.SenderID
}

// get 是这个人此刻还有效的上一条。
func (f *followups) get(key string, now time.Time) (followup, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	e, ok := f.m[key]
	if !ok || now.Sub(e.at) >= FollowupTTL || now.Before(e.at.Add(-FollowupTTL)) {
		return followup{}, false
	}
	return e, true
}

// put 记下这个人的上一条（替换原来的）。满了先清过期的，还满就丢最旧的。
func (f *followups) put(key string, e followup) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.m[key]; !ok && len(f.m) >= maxFollowups {
		for k, old := range f.m {
			if e.at.Sub(old.at) >= FollowupTTL {
				delete(f.m, k)
			}
		}
		for len(f.m) >= maxFollowups {
			oldest := ""
			for k, old := range f.m {
				if oldest == "" || old.at.Before(f.m[oldest].at) {
					oldest = k
				}
			}
			delete(f.m, oldest)
		}
	}
	f.m[key] = e
}

// remember 在一条指令执行成功（或回了重名短选项）之后记下它。帮助、绑定不记。
func (f *followups) remember(m Message, cmd Command, r ran) {
	if cmd.Kind == KindHelp || cmd.Kind == KindBind || (r.outcome != OutcomeOK && r.outcome != OutcomeAmbiguous) {
		return
	}
	// 账号流水只在本地处理。清掉上次的组件选项，也不把账号名留给识别器。
	if cmd.Kind == KindAccount {
		f.mu.Lock()
		delete(f.m, followupKey(m))
		f.mu.Unlock()
		return
	}
	e := followup{cmd: cmd, component: r.component, choices: r.choices, at: m.At}
	switch {
	case r.component != 0:
		e.cmd.Component = "#" + strconv.FormatInt(r.component, 10)
	case len(r.choices) > 0:
		e.cmd.Component = "" // 重名短选项：组件只靠 choices 里的编号，不留用户打的名字
	}
	f.put(followupKey(m), e)
}

// pickRe 是选短选项的说法：「1」「2」「3」「第 2 个」「第二个」（全角数字也算，空白不计）。
var pickRe = regexp.MustCompile(`^第?([1-9]|[一二三四五六七八九])个?$`)

// pickIndex 认一句选短选项的话，返回选的是第几个（从 1 起）。
func pickIndex(text string) (int, bool) {
	s := foldSpanText(strings.Trim(strings.TrimSpace(text), "。.！!"))
	m := pickRe.FindStringSubmatch(s)
	if m == nil {
		return 0, false
	}
	return number(m[1])
}

// pickProblem 是选了一个不存在的序号时的回复。
func pickProblem(n int) string {
	return "没有这个序号，回「1」到「" + strconv.Itoa(n) + "」选一个"
}
