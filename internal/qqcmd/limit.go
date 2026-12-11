package qqcmd

import (
	"sync"
	"time"
)

// 限次和绑定码的常量都在这里。
const (
	// PerSenderPerMinute、PerGroupPerMinute：每个发送者、每个群每分钟最多处理几条（绑定以外的全部消息，含不认识的）。
	// 超了只回一次 TextRateLimited，之后静默到窗口里的旧记录过去。
	PerSenderPerMinute = 5
	PerGroupPerMinute  = 20
	rateWindow         = time.Minute

	// BindFailuresPerSender、BindFailuresPerBot：绑定码另计（不占上面两条），数的是没绑上的尝试（码不对、过期、用过、格式
	// 不对，码对了却冲突、账号不可用的也算）。每个发送者、
	// 每个机器人（不分群）10 分钟里最多失败这么多次；到了上限，这个发送者（或整个机器人）的绑定在窗口过去之前一律不受理——
	// 码对了也不受理。只回一次 TextBindLocked，之后静默。
	BindFailuresPerSender = 5
	BindFailuresPerBot    = 20
	bindWindow            = 10 * time.Minute

	// CodeDigits 是绑定码的位数（密码学随机数，均匀分布）；CodeTTL 是它的有效期。
	CodeDigits = 8
	CodeTTL    = 5 * time.Minute
)

// limitRule 是一个键在滑动窗口里最多几次。
type limitRule struct {
	key  string
	max  int
	span time.Duration
}

// window 是一个键在窗口里算数的那几次，和"满了以后回过一次短句没有"。
type window struct {
	hits   []time.Time // 从早到晚
	warned bool
}

// limits 是按键的滑动窗口计数，只在内存里（重启从零数起）。一个互斥锁管全部的键：几个键要一起判断、一起记。
type limits struct {
	mu   sync.Mutex
	keys map[string]*window
}

func newLimits() *limits { return &limits{keys: map[string]*window{}} }

// maxKeys：键多到这么多时顺手清一遍窗口已经空了的。
const maxKeys = 4096

// prune 去掉 w 里早于窗口的记录。
func (w *window) prune(now time.Time, span time.Duration) {
	cut := 0
	for cut < len(w.hits) && !w.hits[cut].After(now.Add(-span)) {
		cut++
	}
	w.hits = w.hits[cut:]
}

// take 在全部规则都还有余量时给每个键记一次，返回 ok；有一个键满了就一个都不记，返回 ok 为假，first 表示这是那个键满了
// 以后的第一次（要回一次短句；之后静默）。某个键又有余量了，它的"回过短句"清掉。
func (l *limits) take(now time.Time, rules ...limitRule) (ok, first bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.keys) > maxKeys {
		for k, w := range l.keys {
			if w.prune(now, bindWindow); len(w.hits) == 0 {
				delete(l.keys, k)
			}
		}
	}
	for _, r := range rules {
		w := l.keys[r.key]
		if w == nil {
			continue
		}
		w.prune(now, r.span)
		if len(w.hits) >= r.max {
			first = !w.warned
			w.warned = true
			return false, first
		}
	}
	for _, r := range rules {
		w := l.keys[r.key]
		if w == nil {
			w = &window{}
			l.keys[r.key] = w
		}
		w.warned = false
		w.hits = append(w.hits, now)
	}
	return true, false
}

// giveBack 撤掉 take 记下的那一次（每个键最近的一条 at）：绑定成功不算失败。
func (l *limits) giveBack(at time.Time, rules ...limitRule) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, r := range rules {
		w := l.keys[r.key]
		if w == nil {
			continue
		}
		for i := len(w.hits) - 1; i >= 0; i-- {
			if w.hits[i].Equal(at) {
				w.hits = append(w.hits[:i], w.hits[i+1:]...)
				break
			}
		}
	}
}

// 各条规则的键。匿名编号只在内存里，不写日志。
func senderRule(m Message) limitRule {
	return limitRule{key: "s\x00" + m.AppID + "\x00" + m.Scene + "\x00" + m.GroupID + "\x00" + m.SenderID, max: PerSenderPerMinute, span: rateWindow}
}

func groupRule(m Message) limitRule {
	return limitRule{key: "g\x00" + m.AppID + "\x00" + m.Scene + "\x00" + m.GroupID, max: PerGroupPerMinute, span: rateWindow}
}

func bindSenderRule(m Message) limitRule {
	return limitRule{key: "bs\x00" + m.AppID + "\x00" + m.Scene + "\x00" + m.GroupID + "\x00" + m.SenderID, max: BindFailuresPerSender, span: bindWindow}
}

func bindBotRule(m Message) limitRule {
	return limitRule{key: "bb\x00" + m.AppID, max: BindFailuresPerBot, span: bindWindow}
}
