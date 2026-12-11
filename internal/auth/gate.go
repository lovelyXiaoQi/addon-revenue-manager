package auth

import "sync"

// MaxHashesPerAccount 是一个账号同时在算（含排队）的密码哈希最多几个。正常人同时只会有一次登录或一次重新验证
// （双击、两个标签页同时提交也就两个）；多出来的直接回答正忙，不排队，也就占不了别人的队和计算名额
// （复查时一个账号用 4 个已识别设备的标记各 5 个并发，别人用陌生设备登录全是"正忙"）。
const MaxHashesPerAccount = 2

// KeyGate 限制同一个键（账号）同时进行中的事最多几个，在内存里计数（重启清零，本来就只管"正在进行的"）。
type KeyGate struct {
	max int
	mu  sync.Mutex
	n   map[string]int
}

// NewKeyGate 创建一个每个键最多 max 个的闸门；max 小于 1 时按 1 处理。
func NewKeyGate(max int) *KeyGate {
	if max < 1 {
		max = 1
	}
	return &KeyGate{max: max, n: map[string]int{}}
}

// Enter 给 key 占一个位置：满了返回 ok = false；占到了返回 leave，用完必须调用一次（多调用无害）。
func (g *KeyGate) Enter(key string) (leave func(), ok bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.n[key] >= g.max {
		return nil, false
	}
	g.n[key]++
	var once sync.Once
	return func() {
		once.Do(func() {
			g.mu.Lock()
			defer g.mu.Unlock()
			if g.n[key] <= 1 {
				delete(g.n, key)
			} else {
				g.n[key]--
			}
		})
	}, true
}
