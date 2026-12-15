// Package perm 定义权限节点，以及"一组节点写法实际放行了什么"的解析规则。
//
// 节点是带点的字符串，例如 payments.view.all。角色和账号上保存的是"写法"：
//
//	payments.manage        单个节点
//	payments.*  /  *       通配
//	-payments.view.all     否定，优先级高于任何授予
//
// 账号的生效权限 = 所有角色的写法 + 单独加给账号的写法所匹配到的节点，
// 再去掉否定写法匹配到的部分。结果总是对照本包的登记表来算，
// 所以得到的是一个只含已知节点的集合，库里残留的旧写法不会放行任何东西。
//
// 以 .own / .all 结尾的节点是数据范围：.own 只到账号绑定的那个成员，.all 覆盖所有成员。例外是 uploads.view：
// .own 指自己建的提交，按账号、不按绑定的成员（见 byAccount）。
package perm

import (
	"encoding/json"
	"fmt"
	"math/bits"
	"regexp"
	"sort"
	"strings"
)

// Node 是登记表里的一个权限节点。
type Node struct {
	Key   string // 节点名，如 payments.manage
	Label string // 给人看的说明
	Group string // 后台里展示用的分组
	// Privileged 的节点能改钱、改账号或看审计。账号只要持有其中任何一个，就必须开启两步验证。
	Privileged bool
}

// Group 是后台里的一组节点。
type Group struct {
	Name  string
	Nodes []Node
}

// registry 是全部节点，顺序即后台里的展示顺序。只在这里增删；其余表都由它推出。
var registry = [...]Node{
	{Key: "balance.view.own", Label: "查看自己的应得、已付和结余", Group: "账目"},
	{Key: "balance.view.all", Label: "查看所有成员的应得、已付和结余", Group: "账目"},
	{Key: "payments.view.own", Label: "查看自己的打款记录", Group: "打款"},
	{Key: "payments.view.all", Label: "查看所有人的打款记录", Group: "打款"},
	{Key: "payments.manage", Label: "新增、删除打款记录", Group: "打款", Privileged: true},
	{Key: "income.view.own", Label: "查看自己有分成、负责或被授权的组件流水", Group: "流水与结算"},
	{Key: "income.view.all", Label: "查看全部流水，含各账号到账金额", Group: "流水与结算"},
	{Key: "income.manage", Label: "创建结算期、录入到账金额、计算分成", Group: "流水与结算", Privileged: true},
	{Key: "members.view", Label: "查看成员列表", Group: "成员与组件"},
	{Key: "members.manage", Label: "新增、修改成员", Group: "成员与组件", Privileged: true},
	{Key: "items.view", Label: "查看组件和分成比例", Group: "成员与组件"},
	{Key: "items.manage", Label: "登记组件、设置负责人和分成比例", Group: "成员与组件", Privileged: true},
	// 上传（二期）：.own 指自己建的提交（按账号，不按绑定的成员）。审批决定什么会以团队的名义传到网易，作品操作直接改
	// 网易上的作品：都是特权节点。works.operate 管发往网易（internal/submissions 的 send.go：预览、发送、确认、取消、核对、
	// 账号名下未了结的新建）和作品操作（internal/works：提审、撤回、挂到主包）。有它就是全部作品、全部网易账号——不看账号、
	// 组件范围（r11 L3）：别把它发给只该看部分组件的角色。
	{Key: "uploads.submit", Label: "准备和提交上传", Group: "上传"},
	{Key: "uploads.view.own", Label: "查看自己的提交", Group: "上传"},
	{Key: "uploads.view.all", Label: "查看全部提交", Group: "上传"},
	{Key: "uploads.review", Label: "审批提交", Group: "上传", Privileged: true},
	// uploads.review.own：提交人能批准自己的提交（只在同时有 uploads.review 时有意义；没有它的审批人只有在有审批权的有效账号
	// 只剩他一个时才能批自己的，见 internal/submissions 的 SelfApprovalAllowed）。不是 .own / .all 那种数据范围（没有 .all）。
	{Key: "uploads.review.own", Label: "批准自己的提交", Group: "上传", Privileged: true},
	{Key: "works.operate", Label: "提审、撤回、自测、上架、预约上架、改价", Group: "上传", Privileged: true},
	{Key: "promotions.view", Label: "查看各网易账号的推广位申请记录、资格和排期预演", Group: "上传"},
	{Key: "promotions.materials.own", Label: "维护自己负责的组件推广素材", Group: "上传"},
	{Key: "promotions.materials.all", Label: "维护全部推广素材和账号预演规则", Group: "上传"},
	{Key: "promotions.apply", Label: "核对图文、上传并申请单件推广位", Group: "上传", Privileged: true},
	{Key: "promotions.schedule", Label: "授权、暂停每周自动申请推广位", Group: "上传", Privileged: true},
	{Key: "sync.manage", Label: "设置拉取计划、手动拉取流水", Group: "系统", Privileged: true},
	{Key: "settings.netease", Label: "管理网易开发者账号", Group: "系统", Privileged: true},
	// 通知渠道的 webhook 地址和签名密钥是能往团队群里发消息的凭据，改了地址还能把通知（成员名、账号状态）引到别的群：
	// 同 settings.netease，要两步验证。
	{Key: "settings.notify", Label: "设置通知渠道，查看和重发通知", Group: "系统", Privileged: true},
	// 团队名称和图标（b150）：改了全站、飞书消息的标题、新绑定的验证器应用里显示的都跟着变（飞书群机器人的关键词校验按它），
	// 同 settings.notify，要两步验证。
	{Key: "settings.brand", Label: "设置团队名称和图标", Group: "系统", Privileged: true},
	{Key: "admin.users", Label: "管理账号：创建、重置密码、停用、分配角色", Group: "系统", Privileged: true},
	{Key: "admin.roles", Label: "管理角色和权限节点", Group: "系统", Privileged: true},
	{Key: "admin.audit", Label: "查看审计日志", Group: "系统", Privileged: true},
}

const (
	ownSuffix = ".own"
	allSuffix = ".all"
)

// family 是一对数据范围节点（base.own / base.all）在集合里的位置。
type family struct {
	base     string
	own, all uint64
	// perAccount：.own 按账号（自己建的），不按绑定的成员——换了绑定的成员，看到的东西不变，Uncovered 不按成员比。
	perAccount bool
}

// byAccount 是 .own 按账号、不按绑定成员的节点族：uploads.view.own 是"查看自己的提交"（submissions 按 created_by 判断）。
var byAccount = map[string]bool{"uploads.view": true}

// 以下几张表在包初始化时由 registry 推出，之后只读。
var (
	bitOf          = buildBitOf()          // 节点名 → 它在 Set 里的那一位
	allBits        = buildAllBits()        // 全部节点
	privilegedBits = buildPrivilegedBits() // 需要两步验证的节点
	families       = buildFamilies()       // 同时有 .own 和 .all 的节点族，按名称排序
	sortedKeys     = buildSortedKeys()     // 节点名，按字母序
)

func buildBitOf() map[string]uint64 {
	if len(registry) > 64 {
		panic("perm: 节点超过 64 个，Set 的位图装不下了")
	}
	m := make(map[string]uint64, len(registry))
	for i, n := range registry {
		if !keyRe.MatchString(n.Key) {
			panic("perm: 节点名格式不对: " + n.Key)
		}
		if _, dup := m[n.Key]; dup {
			panic("perm: 节点重复登记: " + n.Key)
		}
		m[n.Key] = 1 << uint(i)
	}
	return m
}

func buildAllBits() uint64 {
	var b uint64
	for _, bit := range bitOf {
		b |= bit
	}
	return b
}

func buildPrivilegedBits() uint64 {
	var b uint64
	for _, n := range registry {
		if n.Privileged {
			b |= bitOf[n.Key]
		}
	}
	return b
}

func buildFamilies() []family {
	var out []family
	for _, n := range registry {
		base, ok := strings.CutSuffix(n.Key, ownSuffix)
		if !ok {
			continue
		}
		if all, ok := bitOf[base+allSuffix]; ok {
			out = append(out, family{base: base, own: bitOf[n.Key], all: all, perAccount: byAccount[base]})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].base < out[j].base })
	return out
}

func buildSortedKeys() []string {
	keys := make([]string, 0, len(registry))
	for _, n := range registry {
		keys = append(keys, n.Key)
	}
	sort.Strings(keys)
	return keys
}

// Nodes 按展示顺序返回全部节点（副本，改它不影响登记表）。
func Nodes() []Node {
	return append([]Node(nil), registry[:]...)
}

// Keys 按展示顺序返回全部节点名。
func Keys() []string {
	keys := make([]string, 0, len(registry))
	for _, n := range registry {
		keys = append(keys, n.Key)
	}
	return keys
}

// Groups 把节点按分组归拢，分组和组内节点都保持登记顺序。
func Groups() []Group {
	var out []Group
	at := map[string]int{}
	for _, n := range registry {
		i, ok := at[n.Group]
		if !ok {
			i = len(out)
			at[n.Group] = i
			out = append(out, Group{Name: n.Group})
		}
		out[i].Nodes = append(out[i].Nodes, n)
	}
	return out
}

// Known 判断 key 是不是登记过的节点。HTTP 层声明接口需要哪个节点时用它防止写错名字。
func Known(key string) bool {
	_, ok := bitOf[key]
	return ok
}

// ScopedFamilies 返回同时有 .own 和 .all 两档的节点族，如 payments.view。
func ScopedFamilies() []string {
	out := make([]string, 0, len(families))
	for _, f := range families {
		out = append(out, f.base)
	}
	return out
}

// Set 是一组已登记的节点。值不可变，零值是空集，可以直接用 == 比较两个集合是否相同。
type Set struct{ bits uint64 }

// All 返回包含全部节点的集合。"拥有全部权限的账号"就是生效权限等于它的账号。
func All() Set { return Set{bits: allBits} }

// Has 判断集合里有没有 node。没登记过的名字一律没有。
func (s Set) Has(node string) bool {
	bit, ok := bitOf[node]
	return ok && s.bits&bit != 0
}

// HasAll 判断 nodes 是否全部都有；不传节点时为真。
func (s Set) HasAll(nodes ...string) bool {
	for _, n := range nodes {
		if !s.Has(n) {
			return false
		}
	}
	return true
}

// HasAny 判断 nodes 里是否至少有一个；不传节点时为假。
func (s Set) HasAny(nodes ...string) bool {
	for _, n := range nodes {
		if s.Has(n) {
			return true
		}
	}
	return false
}

// Contains 判断 other 是不是 s 的子集。
func (s Set) Contains(other Set) bool { return other.bits&^s.bits == 0 }

// Intersect 返回 s 和 other 都有的节点。
func (s Set) Intersect(other Set) Set { return Set{bits: s.bits & other.bits} }

// Of 返回由节点 nodes 组成的集合（只认登记过的节点名，不认写法：通配、否定都不算；没登记过的名字忽略）。
func Of(nodes ...string) Set {
	var b uint64
	for _, n := range nodes {
		b |= bitOf[n]
	}
	return Set{bits: b}
}

// IsEmpty 判断是否一个节点都没有。
func (s Set) IsEmpty() bool { return s.bits == 0 }

// Len 返回节点个数。
func (s Set) Len() int { return bits.OnesCount64(s.bits) }

// Keys 返回集合里的节点名，按字母序；空集返回长度为 0 的切片而不是 nil，转成 JSON 是 []。
func (s Set) Keys() []string {
	out := make([]string, 0, s.Len())
	for _, k := range sortedKeys {
		if s.bits&bitOf[k] != 0 {
			out = append(out, k)
		}
	}
	return out
}

// Scope 等同于包级函数 Scope(s, base)。
func (s Set) Scope(base string) string { return Scope(s, base) }

func (s Set) String() string { return "[" + strings.Join(s.Keys(), " ") + "]" }

// MarshalJSON 输出按字母序排好的节点名数组。
func (s Set) MarshalJSON() ([]byte, error) { return json.Marshal(s.Keys()) }

var (
	// keyRe 是节点名的形状；patternRe 在它之上允许开头的 - 和结尾的 .*，或单独一个 *。
	keyRe     = regexp.MustCompile(`^[a-z_]+(\.[a-z_]+)*$`)
	patternRe = regexp.MustCompile(`^-?(\*|[a-z_]+(\.[a-z_]+)*(\.\*)?)$`)
)

// matches 判断不带 - 的写法 pattern 是否匹配节点 node。
func matches(pattern, node string) bool {
	if pattern == "*" {
		return true
	}
	if strings.HasSuffix(pattern, ".*") {
		// 保留末尾的点再比前缀：payments.* 不应匹配到 paymentsx.view。
		return strings.HasPrefix(node, pattern[:len(pattern)-1])
	}
	return pattern == node
}

// matchBits 返回 pattern 匹配到的所有节点。
func matchBits(pattern string) uint64 {
	var b uint64
	for _, n := range registry {
		if matches(pattern, n.Key) {
			b |= bitOf[n.Key]
		}
	}
	return b
}

// Normalize 校验管理员填写的一条写法，返回去掉首尾空白后的结果。
// 出错时 err.Error() 是可以直接给人看的中文说明。
//
// 除了格式，还要求它至少匹配一个已知节点：拼错的节点名如果悄悄存进去，
// 管理员会以为授权（或否定）已经生效，实际上什么都没发生。
func Normalize(raw string) (string, error) {
	pattern := strings.TrimSpace(raw)
	if !patternRe.MatchString(pattern) {
		return "", fmt.Errorf("权限节点格式不对：%s", raw)
	}
	if matchBits(strings.TrimPrefix(pattern, "-")) == 0 {
		return "", fmt.Errorf("没有匹配任何已知权限的节点：%s", raw)
	}
	return pattern, nil
}

// Resolve 算出一组写法实际放行的节点。写法不必事先校验，匹配不到任何节点的会被忽略。
func Resolve(patterns []string) Set {
	var grant, deny uint64
	for _, p := range patterns {
		if body, negated := strings.CutPrefix(p, "-"); negated {
			deny |= matchBits(body)
		} else {
			grant |= matchBits(p)
		}
	}
	effective := grant &^ deny
	// 能看所有人的，自然也能看自己的。这一步放在否定之后，并且仍然尊重对 .own 的否定：
	// 角色只授予了 .all 的账号，加上 -payments.view.all 之后两档都没有了
	// （.own 不再由 .all 带出来），想保留"看自己的"得再明确授予 payments.view.own。
	for _, f := range families {
		if effective&f.all != 0 && deny&f.own == 0 {
			effective |= f.own
		}
	}
	return Set{bits: effective}
}

// 数据范围，Scope 的返回值。
const (
	ScopeNone = ""    // 这一类数据完全不能看
	ScopeOwn  = "own" // 只能看账号绑定成员的
	ScopeAll  = "all" // 可以看所有成员的
)

// Scope 返回集合在某个节点族（如 "payments.view"）上的数据范围：ScopeAll、ScopeOwn 或 ScopeNone。
func Scope(s Set, base string) string {
	switch {
	case s.Has(base + allSuffix):
		return ScopeAll
	case s.Has(base + ownSuffix):
		return ScopeOwn
	}
	return ScopeNone
}

// Requires2FA 判断持有这组权限的账号是否必须开启两步验证。
func Requires2FA(s Set) bool { return s.bits&privilegedBits != 0 }

// Covers 判断操作人是否已经能看到、做到目标账号能看到和做到的一切。
// "只能管理权限不多于自己的账号""不能授予自己没有的权限"都靠它判断。
// actorMember / targetMember 是各自绑定的成员，nil 表示没有绑定。
//
// 只比较节点集合是不够的：.own 节点通向的是"账号绑定的那个成员"的数据。
// 操作人自己只有 .own 时，只能在绑定同一个成员的账号上保留或授予这个 .own，
// 否则他就能建一个绑定别人的账号，再用它去看别人的账。
func Covers(actor Set, actorMember *int64, target Set, targetMember *int64) bool {
	return len(Uncovered(actor, actorMember, target, targetMember)) == 0
}

// Gap 是 Covers 不通过的一个原因。
type Gap struct {
	Node string
	// OtherMember 为真：操作人也有这个 .own 节点，但目标账号绑定的成员不是操作人绑定的那个，操作人又没有对应的 .all。
	OtherMember bool
}

// Uncovered 列出 Covers 不通过的原因，按节点名的字母序：目标有、操作人没有的节点；以及操作人只有 .own、
// 而目标的 .own 指向别的成员的节点（按账号的 .own，如 uploads.view.own，不按成员比）。全覆盖时返回空。
// 给错误文案说清"差在哪些节点上"。
func Uncovered(actor Set, actorMember *int64, target Set, targetMember *int64) []Gap {
	var gaps []Gap
	missing := Set{bits: target.bits &^ actor.bits}
	for _, k := range missing.Keys() {
		gaps = append(gaps, Gap{Node: k})
	}
	if targetMember == nil {
		// 没绑定成员的账号，.own 节点看不到任何数据。
		return gaps
	}
	for _, f := range families {
		if f.perAccount || target.bits&f.all != 0 || target.bits&f.own == 0 || actor.bits&f.own == 0 {
			continue // 按账号的族；目标在这一族上是 .all 或没有权限；操作人没有 .own 的已经列在上面了
		}
		if actor.bits&f.all == 0 && (actorMember == nil || *actorMember != *targetMember) {
			gaps = append(gaps, Gap{Node: f.base + ownSuffix, OtherMember: true})
		}
	}
	sort.SliceStable(gaps, func(i, j int) bool { return gaps[i].Node < gaps[j].Node })
	return gaps
}
