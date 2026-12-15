package perm

import (
	"encoding/json"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"
)

func set(patterns ...string) Set { return Resolve(patterns) }

func id(n int64) *int64 { return &n }

// 登记表就是和产品约定好的那张表：节点名、说明、分组、是否需要两步验证，一项都不能悄悄变。
func TestRegistryMatchesTheAgreedTable(t *testing.T) {
	want := []Node{
		{"balance.view.own", "查看自己的应得、已付和结余", "账目", false},
		{"balance.view.all", "查看所有成员的应得、已付和结余", "账目", false},
		{"payments.view.own", "查看自己的打款记录", "打款", false},
		{"payments.view.all", "查看所有人的打款记录", "打款", false},
		{"payments.manage", "新增、删除打款记录", "打款", true},
		{"income.view.own", "查看自己有分成、负责或被授权的组件流水", "流水与结算", false},
		{"income.view.all", "查看全部流水，含各账号到账金额", "流水与结算", false},
		{"income.manage", "创建结算期、录入到账金额、计算分成", "流水与结算", true},
		{"members.view", "查看成员列表", "成员与组件", false},
		{"members.manage", "新增、修改成员", "成员与组件", true},
		{"items.view", "查看组件和分成比例", "成员与组件", false},
		{"items.manage", "登记组件、设置负责人和分成比例", "成员与组件", true},
		{"uploads.submit", "准备和提交上传", "上传", false},
		{"uploads.view.own", "查看自己的提交", "上传", false},
		{"uploads.view.all", "查看全部提交", "上传", false},
		{"uploads.review", "审批提交", "上传", true},
		{"uploads.review.own", "批准自己的提交", "上传", true},
		{"works.operate", "提审、撤回、自测、上架、预约上架、改价", "上传", true},
		{"promotions.view", "查看各网易账号的推广位申请记录、资格和排期预演", "上传", false},
		{"promotions.materials.own", "维护自己负责的组件推广素材", "上传", false},
		{"promotions.materials.all", "维护全部推广素材和账号预演规则", "上传", false},
		{"promotions.apply", "核对图文、上传并申请单件推广位", "上传", true},
		{"promotions.schedule", "授权、暂停每周自动申请推广位", "上传", true},
		{"sync.manage", "设置拉取计划、手动拉取流水", "系统", true},
		{"settings.netease", "管理网易开发者账号", "系统", true},
		{"settings.notify", "设置通知渠道，查看和重发通知", "系统", true},
		{"settings.brand", "设置团队名称和图标", "系统", true},
		{"admin.users", "管理账号：创建、重置密码、停用、分配角色", "系统", true},
		{"admin.roles", "管理角色和权限节点", "系统", true},
		{"admin.audit", "查看审计日志", "系统", true},
	}
	if got := Nodes(); !reflect.DeepEqual(got, want) {
		t.Fatalf("登记表与约定不符:\n got %+v\nwant %+v", got, want)
	}

	keys := Keys()
	if len(keys) != len(want) {
		t.Fatalf("Keys() 有 %d 个, want %d", len(keys), len(want))
	}
	for i, k := range keys {
		if k != want[i].Key {
			t.Fatalf("Keys()[%d] = %q, want %q", i, k, want[i].Key)
		}
		if !Known(k) {
			t.Fatalf("Known(%q) = false", k)
		}
	}
	if Known("payments.view") || Known("*") || Known("") {
		t.Fatal("Known 应只认登记过的完整节点名")
	}
	if got := All().Len(); got != len(want) {
		t.Fatalf("All().Len() = %d, want %d", got, len(want))
	}
}

func TestNodesReturnsACopy(t *testing.T) {
	nodes := Nodes()
	nodes[0].Key = "tampered"
	nodes[0].Privileged = true
	if Nodes()[0].Key != "balance.view.own" || Nodes()[0].Privileged {
		t.Fatal("改 Nodes() 的返回值不应影响登记表")
	}
	keys := Keys()
	keys[0] = "tampered"
	if Keys()[0] != "balance.view.own" {
		t.Fatal("改 Keys() 的返回值不应影响登记表")
	}
}

func TestGroupsKeepRegistryOrder(t *testing.T) {
	groups := Groups()
	var names []string
	total := 0
	for _, g := range groups {
		names = append(names, g.Name)
		total += len(g.Nodes)
		for _, n := range g.Nodes {
			if n.Group != g.Name {
				t.Fatalf("节点 %s 被归到了 %s", n.Key, g.Name)
			}
		}
	}
	if want := []string{"账目", "打款", "流水与结算", "成员与组件", "上传", "系统"}; !reflect.DeepEqual(names, want) {
		t.Fatalf("分组顺序 = %v, want %v", names, want)
	}
	if total != len(Nodes()) {
		t.Fatalf("分组里共有 %d 个节点, want %d", total, len(Nodes()))
	}
	if got := groups[5].Nodes[0].Key; got != "sync.manage" {
		t.Fatalf("「系统」组的第一个节点 = %q, want sync.manage", got)
	}
}

func TestScopedFamilies(t *testing.T) {
	want := []string{"balance.view", "income.view", "payments.view", "promotions.materials", "uploads.view"}
	if got := ScopedFamilies(); !reflect.DeepEqual(got, want) {
		t.Fatalf("ScopedFamilies() = %v, want %v", got, want)
	}
}

func TestResolve(t *testing.T) {
	everything := Keys()
	sort.Strings(everything)

	cases := []struct {
		name     string
		patterns []string
		want     []string
	}{
		{"没有写法", nil, nil},
		{"单个节点", []string{"items.view"}, []string{"items.view"}},
		{"通配加否定", []string{"payments.*", "-payments.manage", "items.view"},
			[]string{"items.view", "payments.view.all", "payments.view.own"}},
		{"星号是全部", []string{"*"}, everything},
		{"未知节点不放行任何东西", []string{"nonexistent.node"}, nil},
		{"通配必须按整段匹配", []string{"pay.*", "payment.*", "payments.view"}, nil},
		{"中间层通配", []string{"balance.view.*"}, []string{"balance.view.all", "balance.view.own"}},
		{"all 自动带出 own", []string{"payments.view.all"}, []string{"payments.view.all", "payments.view.own"}},
		{"own 不会带出 all", []string{"payments.view.own"}, []string{"payments.view.own"}},
		{"否定 all 后 own 也不再带出", []string{"payments.view.all", "-payments.view.all"}, nil},
		{"否定 all 但单独给了 own", []string{"payments.view.all", "-payments.view.all", "payments.view.own"},
			[]string{"payments.view.own"}},
		{"否定 own 时 all 不带出 own", []string{"payments.view.all", "-payments.view.own"},
			[]string{"payments.view.all"}},
		{"通配给出的 own 不受否定 all 影响", []string{"payments.*", "-payments.view.all"},
			[]string{"payments.manage", "payments.view.own"}},
		{"否定与顺序无关", []string{"-admin.*", "*", "admin.users"}, without(everything, "admin.")},
		{"否定通配压过精确授予", []string{"admin.users", "-admin.*"}, nil},
		{"否定全部", []string{"*", "-*"}, nil},
		{"只有否定", []string{"-payments.manage"}, nil},
		{"不合规的写法被忽略", []string{"", "-", "--payments.manage", ".*", "Payments.manage", "items.view"},
			[]string{"items.view"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := Resolve(c.patterns).Keys()
			want := c.want
			if want == nil {
				want = []string{}
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("Resolve(%v)\n got %v\nwant %v", c.patterns, got, want)
			}
		})
	}

	if Resolve([]string{"*"}) != All() {
		t.Fatal("Resolve(*) 应等于 All()")
	}
	if set("*", "-admin.*").Has("admin.users") {
		t.Fatal("否定应当压过通配")
	}
}

// without 返回 keys 里不以 prefix 开头的那些。
func without(keys []string, prefix string) []string {
	var out []string
	for _, k := range keys {
		if !strings.HasPrefix(k, prefix) {
			out = append(out, k)
		}
	}
	return out
}

// 迁移脚本里的默认角色都应当解析成预期的节点；登记表改名而迁移没跟上时这里会报错。
func TestDefaultRolesResolveAsDocumented(t *testing.T) {
	roles := map[string]struct {
		patterns []string
		want     []string
		need2FA  bool
	}{
		"admin": {[]string{"*"}, Keys(), true},
		"finance": {
			[]string{"balance.view.all", "payments.view.all", "payments.manage", "income.view.all",
				"income.manage", "sync.manage", "members.view", "items.view", "settings.netease"},
			[]string{"balance.view.all", "balance.view.own", "payments.view.all", "payments.view.own",
				"payments.manage", "income.view.all", "income.view.own", "income.manage", "sync.manage",
				"members.view", "items.view", "settings.netease"},
			true,
		},
		// 0015 给「成员」加了准备、提交和看自己的提交。
		"member": {
			[]string{"balance.view.own", "payments.view.own", "income.view.own", "uploads.submit", "uploads.view.own"},
			[]string{"balance.view.own", "payments.view.own", "income.view.own", "uploads.submit", "uploads.view.own"},
			false,
		},
		"viewer": {
			[]string{"balance.view.all", "payments.view.all", "income.view.all", "members.view", "items.view"},
			[]string{"balance.view.all", "balance.view.own", "payments.view.all", "payments.view.own",
				"income.view.all", "income.view.own", "members.view", "items.view"},
			false,
		},
		"visitor": {[]string{"income.view.own"}, []string{"income.view.own"}, false},
	}
	for name, r := range roles {
		for _, p := range r.patterns {
			if got, err := Normalize(p); err != nil || got != p {
				t.Errorf("%s: Normalize(%q) = %q, %v", name, p, got, err)
			}
		}
		got := Resolve(r.patterns)
		want := append([]string(nil), r.want...)
		sort.Strings(want)
		if !reflect.DeepEqual(got.Keys(), want) {
			t.Errorf("%s 解析为 %v, want %v", name, got.Keys(), want)
		}
		if Requires2FA(got) != r.need2FA {
			t.Errorf("%s: Requires2FA = %v, want %v", name, Requires2FA(got), r.need2FA)
		}
	}
}

func TestScope(t *testing.T) {
	cases := []struct {
		patterns []string
		base     string
		want     string
	}{
		{[]string{"balance.view.own"}, "balance.view", ScopeOwn},
		{[]string{"balance.view.*"}, "balance.view", ScopeAll},
		{[]string{"balance.view.all"}, "balance.view", ScopeAll},
		{nil, "balance.view", ScopeNone},
		{[]string{"payments.view.all"}, "balance.view", ScopeNone},
		{[]string{"payments.view.all", "-payments.view.all"}, "payments.view", ScopeNone},
		{[]string{"payments.view.all", "-payments.view.all", "payments.view.own"}, "payments.view", ScopeOwn},
		{[]string{"*"}, "members", ScopeNone}, // 不是数据范围节点族
		{[]string{"*"}, "", ScopeNone},
	}
	for _, c := range cases {
		s := Resolve(c.patterns)
		if got := Scope(s, c.base); got != c.want {
			t.Errorf("Scope(%v, %q) = %q, want %q", c.patterns, c.base, got, c.want)
		}
		if got := s.Scope(c.base); got != c.want {
			t.Errorf("Set.Scope(%v, %q) = %q, want %q", c.patterns, c.base, got, c.want)
		}
	}
	if ScopeAll != "all" || ScopeOwn != "own" || ScopeNone != "" {
		t.Fatal("范围常量的取值是对外约定，不能改")
	}
}

func TestNormalizeAcceptsValidPatterns(t *testing.T) {
	cases := map[string]string{
		"payments.manage":        "payments.manage",
		"  payments.manage \t\n": "payments.manage",
		"*":                      "*",
		"-*":                     "-*",
		"payments.*":             "payments.*",
		"-payments.*":            "-payments.*",
		"balance.view.*":         "balance.view.*",
		"-payments.view.all":     "-payments.view.all",
		" -admin.audit ":         "-admin.audit",
		"settings.netease":       "settings.netease",
		"sync.*":                 "sync.*",
		"　income.view.own\n":     "income.view.own", // 全角空格也算空白
	}
	for raw, want := range cases {
		got, err := Normalize(raw)
		if err != nil || got != want {
			t.Errorf("Normalize(%q) = %q, %v; want %q", raw, got, err, want)
		}
	}
}

func TestNormalizeRejectsBadPatterns(t *testing.T) {
	const badFormat, noMatch = "权限节点格式不对：", "没有匹配任何已知权限的节点："
	cases := []struct{ raw, wantPrefix string }{
		{"", badFormat},
		{"   ", badFormat},
		{"Admin.users", badFormat},
		{"payments..view", badFormat},
		{"--payments.manage", badFormat},
		{"pay*", badFormat},
		{"payments.", badFormat},
		{".payments", badFormat},
		{"*.manage", badFormat},
		{"payments.*.all", badFormat},
		{"payments.manage,items.view", badFormat},
		{"payments manage", badFormat},
		{"- payments.manage", badFormat},
		{"payments.manage2", badFormat},
		{"打款.管理", badFormat},
		{"payments.manage\nitems.view", badFormat},
		{"foo.bar", noMatch},
		{"foo", noMatch},
		{"-foo.*", noMatch},
		{"pay.*", noMatch},
		{"payments.view", noMatch}, // 族名本身不是节点
		{"payments.view.all.extra", noMatch},
		{"admin.users.*", noMatch},
	}
	for _, c := range cases {
		got, err := Normalize(c.raw)
		if err == nil {
			t.Errorf("Normalize(%q) = %q, 应当报错", c.raw, got)
			continue
		}
		if want := c.wantPrefix + c.raw; err.Error() != want {
			t.Errorf("Normalize(%q) 的说明 = %q, want %q", c.raw, err.Error(), want)
		}
		if got != "" {
			t.Errorf("Normalize(%q) 出错时不应返回写法, got %q", c.raw, got)
		}
	}
}

func TestRequires2FA(t *testing.T) {
	for _, n := range Nodes() {
		if got := Requires2FA(set(n.Key)); got != n.Privileged {
			t.Errorf("只持有 %s 时 Requires2FA = %v, want %v", n.Key, got, n.Privileged)
		}
	}
	if Requires2FA(Set{}) {
		t.Fatal("空集不需要两步验证")
	}
	if !Requires2FA(All()) {
		t.Fatal("全部权限需要两步验证")
	}
	if Requires2FA(set("*", "-payments.manage", "-income.manage", "-members.manage", "-items.manage",
		"-uploads.review", "-uploads.review.own", "-works.operate", "-promotions.apply", "-promotions.schedule", "-sync.*", "-settings.*", "-admin.*")) {
		t.Fatal("去掉所有敏感节点后不应再要求两步验证")
	}
}

func TestCovers(t *testing.T) {
	own := set("balance.view.own")
	all := set("balance.view.all")
	cases := []struct {
		name         string
		actor        Set
		actorMember  *int64
		target       Set
		targetMember *int64
		want         bool
	}{
		{"同一个成员的 own", own, id(1), own, id(1), true},
		{"own 不能指向别的成员", own, id(1), own, id(2), false},
		{"有 all 的人可以给任何成员 own", all, nil, own, id(2), true},
		{"有 all 的人绑定了别的成员也一样", all, id(1), own, id(2), true},
		{"操作人没绑定成员、只有 own，不能给绑定了成员的账号", own, nil, own, id(2), false},
		{"目标没绑定成员时 own 看不到数据，可以放行", own, id(1), own, nil, true},
		{"双方都没绑定成员", own, nil, own, nil, true},
		{"目标权限更多", own, id(1), all, id(1), false},
		{"目标有操作人没有的节点", set("admin.users"), nil, set("admin.users", "items.view"), nil, false},
		{"空目标总是被覆盖", Set{}, nil, Set{}, id(3), true},
		{"空操作人覆盖不了任何权限", Set{}, id(1), own, id(1), false},
		{"全部权限覆盖一切", All(), nil, All(), id(9), true},
		{"每个范围族分别判断：一族有 all、另一族只有 own",
			set("balance.view.all", "payments.view.own"), id(1),
			set("balance.view.own", "payments.view.own"), id(2), false},
		{"每个范围族分别判断：都有 all",
			set("balance.view.all", "payments.view.all"), id(1),
			set("balance.view.own", "payments.view.own"), id(2), true},
		{"目标自己是 all 时不看成员", set("income.view.all"), id(1), set("income.view.all"), id(2), true},
		{"非范围节点不看成员", set("items.view", "members.view"), id(1), set("items.view"), id(2), true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := Covers(c.actor, c.actorMember, c.target, c.targetMember); got != c.want {
				t.Fatalf("Covers = %v, want %v", got, c.want)
			}
			// Uncovered 和 Covers 说法一致。
			if gaps := Uncovered(c.actor, c.actorMember, c.target, c.targetMember); (len(gaps) == 0) != c.want {
				t.Fatalf("Uncovered = %v，与 Covers = %v 不一致", gaps, c.want)
			}
		})
	}
}

// 第 23 条：Uncovered 说清差在哪些节点上，按节点名排序；.own 指向别的成员的单独标出来。
func TestUncoveredNamesTheNodes(t *testing.T) {
	gaps := Uncovered(set("balance.view.own", "items.view"), id(1),
		set("balance.view.own", "payments.view.all", "admin.users", "items.view"), id(2))
	// .all 含着 .own（解析写法时一起展开），所以两个都列出来。
	want := []Gap{{Node: "admin.users"}, {Node: "balance.view.own", OtherMember: true}, {Node: "payments.view.all"},
		{Node: "payments.view.own"}}
	if !reflect.DeepEqual(gaps, want) {
		t.Fatalf("Uncovered = %+v, want %+v", gaps, want)
	}
	if gaps := Uncovered(All(), nil, All(), id(3)); len(gaps) != 0 {
		t.Fatalf("全部权限覆盖一切：%+v", gaps)
	}
}

// b139：uploads.view.own 按账号（自己建的提交），不按绑定的成员：目标绑别的成员不算差；按成员的照旧。
func TestUncoveredPerAccountOwn(t *testing.T) {
	actor := set("uploads.view.own", "balance.view.own")
	if gaps := Uncovered(actor, id(1), set("uploads.view.own"), id(2)); len(gaps) != 0 {
		t.Fatalf("uploads.view.own 不按成员比：%+v", gaps)
	}
	if gaps := Uncovered(actor, nil, set("uploads.view.own"), id(2)); len(gaps) != 0 {
		t.Fatalf("操作人没绑成员也一样：%+v", gaps)
	}
	gaps := Uncovered(actor, id(1), set("uploads.view.own", "balance.view.own"), id(2))
	if want := []Gap{{Node: "balance.view.own", OtherMember: true}}; !reflect.DeepEqual(gaps, want) {
		t.Fatalf("按成员的照旧：%+v", gaps)
	}
	if gaps := Uncovered(set("balance.view.own"), id(1), set("uploads.view.own"), id(1)); !reflect.DeepEqual(gaps, []Gap{{Node: "uploads.view.own"}}) {
		t.Fatalf("操作人没有的节点照样差：%+v", gaps)
	}
	for base := range byAccount {
		if !slices.Contains(ScopedFamilies(), base) {
			t.Fatalf("byAccount 里的 %s 不是一个 .own / .all 节点族", base)
		}
	}
}

func TestSetOperations(t *testing.T) {
	s := set("payments.*", "items.view")

	if !s.Has("payments.manage") || s.Has("admin.users") || s.Has("payments.*") || s.Has("") {
		t.Fatal("Has 只认集合里的完整节点名")
	}
	if !s.HasAll("payments.manage", "items.view") || s.HasAll("payments.manage", "admin.users") {
		t.Fatal("HasAll 判断有误")
	}
	if !s.HasAll() {
		t.Fatal("HasAll() 不带参数应为真")
	}
	if !s.HasAny("admin.users", "items.view") || s.HasAny("admin.users", "nonexistent") {
		t.Fatal("HasAny 判断有误")
	}
	if s.HasAny() {
		t.Fatal("HasAny() 不带参数应为假")
	}
	if got := s.Len(); got != 4 {
		t.Fatalf("Len() = %d, want 4", got)
	}
	if s.IsEmpty() || !(Set{}).IsEmpty() {
		t.Fatal("IsEmpty 判断有误")
	}
	if !All().Contains(s) || s.Contains(All()) || !s.Contains(Set{}) || !s.Contains(s) {
		t.Fatal("Contains 判断有误")
	}
	// 写法不同但放行的节点相同，就是同一个集合。
	if s != set("items.view", "payments.manage", "payments.view.all") {
		t.Fatal("相同的集合应当可以用 == 比较")
	}

	want := []string{"items.view", "payments.manage", "payments.view.all", "payments.view.own"}
	if got := s.Keys(); !reflect.DeepEqual(got, want) {
		t.Fatalf("Keys() = %v, want %v（按字母序）", got, want)
	}
	if got := s.String(); got != "[items.view payments.manage payments.view.all payments.view.own]" {
		t.Fatalf("String() = %q", got)
	}

	raw, err := json.Marshal(struct {
		Permissions Set `json:"permissions"`
		Empty       Set `json:"empty"`
	}{Permissions: s})
	if err != nil {
		t.Fatal(err)
	}
	wantJSON := `{"permissions":["items.view","payments.manage","payments.view.all","payments.view.own"],"empty":[]}`
	if string(raw) != wantJSON {
		t.Fatalf("JSON = %s\nwant   %s", raw, wantJSON)
	}
}

// Of 只认完整的节点名（通配、否定、没登记过的都不算）；Intersect 是交集（访问令牌借用本人权限时用）。
func TestOfAndIntersect(t *testing.T) {
	lend := Of("uploads.submit", "uploads.view.own", "uploads.*", "-admin.users", "nonexistent")
	if got := lend.Keys(); !reflect.DeepEqual(got, []string{"uploads.submit", "uploads.view.own"}) {
		t.Fatalf("Of = %v", got)
	}
	if got := All().Intersect(lend); got != lend {
		t.Fatalf("All ∩ lend = %v", got)
	}
	if got := set("uploads.submit", "admin.users").Intersect(lend).Keys(); !reflect.DeepEqual(got, []string{"uploads.submit"}) {
		t.Fatalf("交集 = %v", got)
	}
	if !set("admin.users").Intersect(lend).IsEmpty() || !(Set{}).Intersect(All()).IsEmpty() {
		t.Fatal("没有共同的节点时交集是空集")
	}
}
