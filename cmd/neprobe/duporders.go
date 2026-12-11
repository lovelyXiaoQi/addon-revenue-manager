package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"arris/internal/bjtime"
	"arris/internal/netease"
)

// ───────────────────────── 订单号重复的诊断（--dup-orders）─────────────────────────
//
// 平台拉流水时按订单的身份（订单号加付费类型）去重：同一个身份出现了不止一条、内容又不一样，就整次作废；内容一样的并成
// 一条，和网易说的总数比的是行数（internal/accounts 的 orderFetch、orderMerge）。这个诊断照平台的办法把指定作品一段时间的
// 订单原样取回（一个时段整段取，被截断或回复太大就拆开重取，和平台一样），看清楚重复的几条到底哪里一样、哪里不一样，再把
// 网易自己给的汇总（count、total_diamonds、total_points）和几种算法摆在一起。可以分几段时间各取一遍对照（--range）。只读：
// 只查作品列表和订单，不写任何东西。
//
// 脱敏：订单号、买家编号、昵称这类不写原值（需要分辨是不是同一个时写报告里才有意义的代号）；值是长串的只写长度；作品 ID
// 只留前后 4 位。收尾时把见过的原文在报告里再查一遍（脱敏复查），漏了的替换成 ***。

const (
	dupDefaultDays = 35
	dupMaxItems    = 10
	dupMaxRanges   = 3
	dupMaxListed   = 10 // 内容不同的订单号最多细列几个
	dupMaxDays     = 40 // 按北京日期的分布最多列几天
	dupMinInterval = time.Second
	dupMinWindow   = time.Minute // 同平台：拆到不足一分钟还被截断就不拆了
)

// 平台解析的订单字段（netease.Order 用到的）。
var dupParsedKeys = []string{"app_orderid", "point_type", "point", "refund_status", "ship_time"}

// dupDirectKeys 是不同时直接写出各行的值的键（付费类型、钻石数、退款状态、发货时间）。
var dupDirectKeys = map[string]bool{"point_type": true, "point": true, "refund_status": true, "ship_time": true}

// dupSensitiveKey 认出编号、人名一类的键：一律不写原值。
var dupSensitiveKey = regexp.MustCompile(`(?i)(orderid|order_id|order_no|orderno|uid|user|nick|name|phone|mobile|mail|account|_id$|^id$|ip$|addr|token|sign|serial|trade_no|tradeno)`)

// dupRange 是要取的一段北京日期（含两端）。
type dupRange struct{ from, to bjtime.Day }

func (rg dupRange) String() string {
	return fmt.Sprintf("%s 至 %s（%d 天）", rg.from, rg.to, rg.from.DaysUntil(rg.to)+1)
}

func (a *app) dupOrders(ctx context.Context, in *input, ids []string, ranges []dupRange, maxRequests int, dataDir string) int {
	client, pacer := a.pacedClient(maxRequests)
	r := &dupRun{a: a, c: client, s: in.session, pacer: pacer, red: newRedactor(), codes: map[string]map[string]string{}}
	for _, id := range ids {
		r.red.secret(id)
	}
	text := r.report(ctx, ids, ranges, in.describe)
	code := a.saveReport(text, dataDir, "dup-orders")
	a.keepSession(in, dataDir)
	return code
}

// pacedClient 是一个请求一个请求地发、相邻两个至少隔 1 秒、最多发 maxRequests 个的客户端（诊断用）。
func (a *app) pacedClient(maxRequests int) (*netease.Client, *pacedTransport) {
	client := a.newClient()
	base := http.RoundTripper(http.DefaultTransport)
	timeout := 30 * time.Second
	if client.HTTP != nil {
		if client.HTTP.Transport != nil {
			base = client.HTTP.Transport
		}
		timeout = client.HTTP.Timeout
	}
	sleep := client.Sleep
	if sleep == nil {
		sleep = func(ctx context.Context, d time.Duration) error {
			t := time.NewTimer(d)
			defer t.Stop()
			select {
			case <-t.C:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		}
	}
	// 发往文件服务器的（上传、试取）走平台同一条直连的路（netease.Client.FileHTTP），也算进这里的请求数和间隔。
	fileBase := http.RoundTripper(netease.DirectTransport())
	if client.FileHTTP != nil && client.FileHTTP.Transport != nil {
		fileBase = client.FileHTTP.Transport
	}
	pacer := &pacedTransport{base: splitTransport{api: base, file: fileBase}, min: dupMinInterval, max: maxRequests, sleep: sleep}
	client.HTTP = &http.Client{Transport: pacer, Timeout: timeout}
	client.FileHTTP = &http.Client{Transport: pacer}
	return client, pacer
}

// splitTransport 按主机分路：文件服务器（netease.FileHosts、它们的子域）走 file，别的走 api。
type splitTransport struct{ api, file http.RoundTripper }

func (t splitTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	host := r.URL.Hostname()
	for _, h := range netease.FileHosts {
		if host == h || strings.HasSuffix(host, "."+h) {
			return t.file.RoundTrip(r)
		}
	}
	return t.api.RoundTrip(r)
}

// keepSession：网易在检查中换了 Cookie 时，和平台一样把新的会话存下来。
func (a *app) keepSession(in *input, dataDir string) {
	if !in.session.Changed() {
		return
	}
	target := filepath.Join(dataDir, sessionFileName)
	if err := a.saveSession(in.session, target); err != nil {
		fmt.Fprintln(a.stderr, "网易在检查中更新了 Cookie，但新的会话没能保存："+err.Error())
	} else {
		fmt.Fprintf(a.stdout, "网易在检查中更新了 Cookie，新的会话已保存到 %s（里面是登录凭据，不要发给别人）。\n", target)
	}
}

// pacedTransport 让请求一个一个地发：相邻两个至少隔 min，总数到 max 就不再发（errBudget）。
type pacedTransport struct {
	base  http.RoundTripper
	min   time.Duration
	max   int
	sleep func(context.Context, time.Duration) error

	mu   sync.Mutex
	n    int
	last time.Time
	hit  bool // 到过上限
}

var errBudget = errors.New("请求数到了上限")

func (p *pacedTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.n >= p.max {
		p.hit = true
		return nil, errBudget
	}
	if !p.last.IsZero() {
		if wait := p.min - time.Since(p.last); wait > 0 {
			if err := p.sleep(req.Context(), wait); err != nil {
				return nil, err
			}
		}
	}
	p.n++
	p.last = time.Now()
	return p.base.RoundTrip(req)
}

func (p *pacedTransport) count() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.n
}

// dupRun 是一次诊断。
type dupRun struct {
	a     *app
	c     *netease.Client
	s     *netease.Session
	pacer *pacedTransport
	red   *redactor
	codes map[string]map[string]string // 键 → 原值 → 报告里的代号
}

// dupTarget 是要查的一个"作品 × 平台"。
type dupTarget struct {
	platform netease.Platform
	itemID   string
	status   string
}

// dupLeaf 是取到的一段：时段、网易说的总数和两个汇总（原文）、原样的行。
type dupLeaf struct {
	start, end      time.Time
	count           int64
	countKnown      bool
	diamonds, point json.RawMessage // total_diamonds、total_points 的原文；没有这个字段时为 nil
	rows            []map[string]json.RawMessage
	note            string
}

// dupFetch 是一个"作品 × 平台"取数的结果。
type dupFetch struct {
	top        int64 // 整段那次网易说的总数；-1 = 不知道（回复太大、没给）
	requests   int
	leaves     []dupLeaf
	problem    string
	splitCount int
}

func (r *dupRun) report(ctx context.Context, ids []string, ranges []dupRange, input string) string {
	w := &textWriter{}
	w.line(0, fmt.Sprintf("输入：%s", input))
	if len(ranges) == 1 {
		w.line(0, fmt.Sprintf("时段（北京日期）：%s。和平台拉流水一样整段取，被截断或回复太大就拆开重取。", ranges[0]))
	} else {
		var names []string
		for _, rg := range ranges {
			names = append(names, rg.String())
		}
		w.line(0, fmt.Sprintf("时段（北京日期）：分 %d 段各取一遍——%s。每段都和平台拉流水一样整段取，被截断或回复太大就拆开重取；最后对照各段。",
			len(ranges), strings.Join(names, "、")))
	}
	w.line(0, "只读：只查了作品列表和订单。订单号、买家编号、昵称不写原值（写的是只在这份报告里有意义的代号），长串只写长度。")

	lists := map[netease.Platform]*netease.ItemList{}
	listProblem := map[netease.Platform]string{}
	for _, p := range []netease.Platform{netease.PlatformPE, netease.PlatformPC} {
		fmt.Fprintf(r.a.stderr, "  读取%s的作品列表……\n", platformText(p))
		list, err := r.c.ListItems(ctx, r.s, p)
		if err != nil {
			listProblem[p] = r.errText(err)
			continue
		}
		for _, it := range list.Items {
			r.red.secret(it.Name)
			r.red.secret(it.ItemID)
		}
		lists[p] = &list
	}
	for _, p := range []netease.Platform{netease.PlatformPE, netease.PlatformPC} {
		switch {
		case listProblem[p] != "":
			w.line(0, fmt.Sprintf("%s的作品列表没拿到：%s", platformText(p), listProblem[p]))
		case !lists[p].Complete:
			w.line(0, fmt.Sprintf("%s的作品列表不完整（%s），下面按拿到的找。", platformText(p), r.red.show(oneLine(lists[p].Problem))))
		}
	}

	for i, id := range ids {
		w.blank()
		w.line(0, fmt.Sprintf("%s、作品 %s", chineseNumber(i+1), maskID(id)))
		targets := findTargets(id, lists)
		if len(targets) == 0 {
			w.line(1, "两个平台的作品列表里都没有这个作品（也没有指向它的电脑版），没查。")
			continue
		}
		for j, t := range targets {
			w.line(1, fmt.Sprintf("%d. %s（作品 %s，列表里的状态 %s）", j+1, platformText(t.platform), maskID(t.itemID), r.red.show(shortOr(t.status, "（空）"))))
			var stats []*dupStats
			for _, rg := range ranges {
				if len(ranges) > 1 {
					w.line(2, "时段 "+rg.String()+"：")
					w.base = 1
				}
				fmt.Fprintf(r.a.stderr, "  取%s作品 %s %s 至 %s 的订单……\n", platformText(t.platform), maskID(t.itemID), rg.from, rg.to)
				f := r.fetch(ctx, t, rg.from.Start(), rg.to.End())
				st := r.describe(w, f)
				w.base = 0
				st.rg = rg
				stats = append(stats, st)
			}
			if len(ranges) > 1 {
				r.compare(w, stats)
			}
		}
	}
	w.blank()
	w.line(0, fmt.Sprintf("请求：一共 %d 个（相邻两个至少隔 1 秒）。", r.pacer.count()))
	text := w.String()
	scrubbed, n, checked := r.red.scrub(text)
	if n > 0 {
		scrubbed += fmt.Sprintf("脱敏复查：在报告里发现 %d 处疑似敏感内容（检查了 %d 个原文），已经替换成 ***。这说明工具本身有缺陷，请告诉开发方（报告仍然可以发）。\n", n, checked)
	} else {
		scrubbed += fmt.Sprintf("脱敏复查：检查了 %d 个原文（订单号、买家编号、昵称、作品名、长串等），报告里一处也没有出现。\n", checked)
	}
	return scrubbed
}

// findTargets 找出作品 id 在架的平台：手机版列表里作品 ID 就是它的；电脑版列表里作品 ID 是它、或者指向它（relate_item_id）
// 的；给的是电脑版的 ID 时，它指向的手机版那件也算。
func findTargets(id string, lists map[netease.Platform]*netease.ItemList) []dupTarget {
	var out []dupTarget
	seen := map[string]bool{}
	add := func(p netease.Platform, it netease.Item) {
		key := string(p) + "/" + it.ItemID
		if !seen[key] {
			seen[key] = true
			out = append(out, dupTarget{platform: p, itemID: it.ItemID, status: it.Status})
		}
	}
	peID := id
	if pc := lists[netease.PlatformPC]; pc != nil {
		for _, it := range pc.Items {
			if it.ItemID == id && it.RelateItemID != "" {
				peID = it.RelateItemID
			}
		}
	}
	if pe := lists[netease.PlatformPE]; pe != nil {
		for _, it := range pe.Items {
			if it.ItemID == id || it.ItemID == peID {
				add(netease.PlatformPE, it)
			}
		}
	}
	if pc := lists[netease.PlatformPC]; pc != nil {
		for _, it := range pc.Items {
			if it.ItemID == id || (it.RelateItemID != "" && (it.RelateItemID == id || it.RelateItemID == peID)) {
				add(netease.PlatformPC, it)
			}
		}
	}
	return out
}

// fetch 照平台的办法取 [start, end] 的订单：整段取；网易说的总数比给的行多（截断）或者回复太大，就拆开重取（跨了北京日界
// 在日界处拆，否则在中点附近的整秒处拆；不足一分钟不再拆）。没有被截断的那几段的行就是全部。
func (r *dupRun) fetch(ctx context.Context, t dupTarget, start, end time.Time) *dupFetch {
	f := &dupFetch{top: -1}
	first := true
	var get func(start, end time.Time)
	get = func(start, end time.Time) {
		if f.problem != "" {
			return
		}
		f.requests++
		raw, err := r.c.ItemOrdersRaw(ctx, r.s, t.platform, t.itemID, start, end)
		tooLarge := errors.Is(err, netease.ErrResponseTooLarge)
		if err != nil && !tooLarge {
			f.problem = r.errText(err)
			return
		}
		if first {
			first = false
			if err == nil && raw.CountKnown {
				f.top = raw.Count
			}
		}
		if err == nil {
			for _, row := range raw.Rows {
				r.red.row(row)
			}
			truncated := raw.CountKnown && int64(len(raw.Rows)) < raw.Count && len(raw.Rows) > 0
			if !truncated {
				leaf := dupLeaf{start: start, end: end, count: raw.Count, countKnown: raw.CountKnown, rows: raw.Rows,
					diamonds: raw.TotalDiamonds, point: raw.TotalPoints}
				switch {
				case !raw.CountKnown:
					leaf.note = "网易没给总数"
				case len(raw.Rows) == 0 && raw.Count > 0:
					leaf.note = fmt.Sprintf("网易说有 %d 条，却一条也没给", raw.Count)
				}
				f.leaves = append(f.leaves, leaf)
				return
			}
		}
		leftEnd, rightStart, ok := splitWindow(start, end)
		if !ok {
			leaf := dupLeaf{start: start, end: end, note: "拆到不足一分钟仍被截断"}
			if err == nil {
				leaf.count, leaf.countKnown, leaf.rows, leaf.diamonds, leaf.point = raw.Count, raw.CountKnown, raw.Rows, raw.TotalDiamonds,
					raw.TotalPoints
			}
			f.leaves = append(f.leaves, leaf)
			return
		}
		f.splitCount++
		get(start, leftEnd)
		get(rightStart, end)
	}
	get(start, end)
	return f
}

// splitWindow 同平台（internal/accounts）的拆法：跨了北京日界就在中间那个日界拆；同一天里在中点附近的整秒处拆；
// 不足一分钟不拆。前一段到 x.999 秒，后一段从下一毫秒开始。
func splitWindow(start, end time.Time) (leftEnd, rightStart time.Time, ok bool) {
	first, last := bjtime.Of(start), bjtime.Of(end)
	if first < last {
		cut := first.AddDays((first.DaysUntil(last) + 1) / 2).Start()
		return cut.Add(-time.Millisecond), cut, true
	}
	if end.Sub(start) < dupMinWindow {
		return time.Time{}, time.Time{}, false
	}
	cut := start.Add(end.Sub(start) / 2).Truncate(time.Second)
	if !cut.After(start) {
		cut = start.Truncate(time.Second).Add(time.Second)
	}
	if cut.After(end) {
		return time.Time{}, time.Time{}, false
	}
	return cut.Add(-time.Millisecond), cut, true
}

// dupGroup 是同一个订单号的几行。
type dupGroup struct {
	id     string
	rows   []map[string]json.RawMessage
	leaves map[int]bool // 来自哪几段回复
}

// dupStats 是一个"作品 × 平台"一段时间的几个数，各时段对照用（compare）。
type dupStats struct {
	rg       dupRange
	ok       bool   // 取到了
	problem  string // 没取到的原因
	rows     int
	upstream string // 网易说的总数（写法同报告里的）
	keys     int    // 不重复的（订单号，付费类型）
	idDups   int    // 按身份出现不止一次的
	fourSame int    // 其中按平台的四项相同的
	rawSame  int    // 其中原始行逐键相同的
}

// dupIdentity 是平台认的同一个身份（订单号，付费类型）的几行。
type dupIdentity struct {
	id, pointType string
	rows          []map[string]json.RawMessage
	leaves        map[int]bool
}

func (r *dupRun) describe(w *textWriter, f *dupFetch) *dupStats {
	st := &dupStats{}
	if f.problem != "" && len(f.leaves) == 0 {
		w.line(2, "没取到："+f.problem)
		st.problem = f.problem
		return st
	}
	st.ok = true
	var rows int
	var leafCount int64
	allKnown := true
	for _, l := range f.leaves {
		rows += len(l.rows)
		leafCount += l.count
		allKnown = allKnown && l.countKnown
	}
	how := fmt.Sprintf("%d 次请求", f.requests)
	if f.splitCount > 0 {
		how += fmt.Sprintf("，拆成了 %d 段", len(f.leaves))
	} else {
		how += "，没有拆开"
	}
	w.line(2, "取数："+how+"。")
	if f.problem != "" {
		w.line(2, "中途出错，下面只是已经取到的部分："+f.problem)
	}
	for _, l := range f.leaves {
		if l.note != "" {
			w.line(2, fmt.Sprintf("注意：%s 至 %s 这一段%s。", bjText(l.start), bjText(l.end), l.note))
		}
	}
	total := "不知道"
	switch {
	case f.top >= 0 && f.splitCount == 0:
		total = strconv.FormatInt(f.top, 10)
	case f.top >= 0:
		total = fmt.Sprintf("整段说 %d 条（给的不够，拆开了）", f.top)
		if allKnown {
			total += fmt.Sprintf("，拆开后各段说的合计 %d 条", leafCount)
		}
	case allKnown && len(f.leaves) > 0:
		total = fmt.Sprintf("整段没给（回复太大），拆开后各段说的合计 %d 条", leafCount)
	}

	groups := map[string]*dupGroup{}
	idents := map[string]*dupIdentity{}
	var order, identOrder []string
	noID := 0
	types := map[string]map[string]bool{}
	for li, l := range f.leaves {
		for _, row := range l.rows {
			for k, v := range row {
				if types[k] == nil {
					types[k] = map[string]bool{}
				}
				types[k][jsonType(v)] = true
			}
			id := orderID(row["app_orderid"])
			if id == "" {
				noID++
				continue
			}
			g := groups[id]
			if g == nil {
				g = &dupGroup{id: id, leaves: map[int]bool{}}
				groups[id] = g
				order = append(order, id)
			}
			g.rows = append(g.rows, row)
			g.leaves[li] = true
			pt := valueText(row["point_type"], hasKey(row, "point_type"))
			key := id + "\x00" + pt
			d := idents[key]
			if d == nil {
				d = &dupIdentity{id: id, pointType: pt, leaves: map[int]bool{}}
				idents[key] = d
				identOrder = append(identOrder, key)
			}
			d.rows = append(d.rows, row)
			d.leaves[li] = true
		}
	}
	var same, diff []*dupGroup
	for _, id := range order {
		g := groups[id]
		if len(g.rows) < 2 {
			continue
		}
		if identicalRows(g.rows) {
			same = append(same, g)
		} else {
			diff = append(diff, g)
		}
	}
	var identDups []*dupIdentity
	for _, k := range identOrder {
		if len(idents[k].rows) > 1 {
			identDups = append(identDups, idents[k])
		}
	}
	st.rows, st.upstream, st.keys = rows, total, len(idents)
	w.line(2, fmt.Sprintf("行数 %d；网易说的总数 %s；不重复的订单号 %d 个，不重复的（订单号，付费类型）%d 个；没有订单号的行 %d。", rows, total,
		len(groups), len(idents), noID))
	w.line(2, fmt.Sprintf("出现不止一次的订单号 %d 个：原始行逐键完全相同的 %d 个，有不同的 %d 个。", len(same)+len(diff), len(same), len(diff)))
	if n := crossLeaf(same) + crossLeaf(diff); n > 0 {
		w.line(2, fmt.Sprintf("（其中 %d 个的几行来自拆开的不同几段。）", n))
	}
	r.identities(w, identDups, st)

	// 原始行有不同的订单号：只按平台的四项相同的身份重复（上一节已经逐键列过）不再列。
	var listed []*dupGroup
	for _, g := range diff {
		if !onlyFourSameDup(g.rows) {
			listed = append(listed, g)
		}
	}
	if len(listed) > 0 {
		w.line(2, fmt.Sprintf("别的原始行有不同的订单号（一笔订单几种付费类型、同一身份内容不一致等；共 %d 个，列前 %d 个）：", len(listed),
			min(len(listed), dupMaxListed)))
		for _, g := range listed[:min(len(listed), dupMaxListed)] {
			r.groupKeys(w, 3, g.id, g.rows, len(g.leaves) > 1)
		}
		r.summary(w, listed, len(same))
	}
	r.totals(w, f, idents, identOrder)

	var unparsed []string
	for k := range types {
		if !slices.Contains(dupParsedKeys, k) {
			unparsed = append(unparsed, k)
		}
	}
	sort.Strings(unparsed)
	if len(unparsed) == 0 {
		w.line(2, "平台没解析的键：没有（原始行里只有平台用到的那几个键）。")
	} else {
		var parts []string
		for _, k := range unparsed {
			parts = append(parts, r.red.show(k)+"（"+strings.Join(sortedKeys(types[k]), "、")+"）")
		}
		w.line(2, "平台没解析的键（原始行里出现过）："+strings.Join(parts, "，")+"。")
	}
	return st
}

// groupKeys 逐键写出同一个订单号的几行哪些键相同、哪些不同。
func (r *dupRun) groupKeys(w *textWriter, indent int, id string, rows []map[string]json.RawMessage, crossLeaves bool) {
	where := "同一次回复里"
	if crossLeaves {
		where = "来自拆开的不同几段"
	}
	w.line(indent, fmt.Sprintf("订单 %s：%d 行（%s）", r.code("app_orderid", id), len(rows), where))
	for _, k := range rowKeys(rows) {
		w.line(indent+1, r.red.show(k)+"："+r.keyText(k, rows))
	}
}

// platformFacts 是平台比同一身份的几行时看的：归到的北京日期（发货时间认不出的按原文）、钻石数、退不退款（付费类型就是身份
// 的一部分）。
func platformFacts(row map[string]json.RawMessage) string {
	day := "?" + valueText(row["ship_time"], hasKey(row, "ship_time"))
	if t, ok := shipTime(row["ship_time"]); ok {
		day = string(bjtime.Of(t))
	}
	point := canonical(row["point"])
	if n, ok := jsonInt(row["point"]); ok {
		point = strconv.FormatInt(n, 10)
	}
	refund := valueText(row["refund_status"], hasKey(row, "refund_status"))
	refunded := refund == netease.RefundStatusDone || refund == netease.RefundStatusPending
	return day + "\x00" + point + "\x00" + strconv.FormatBool(refunded)
}

func fourSame(rows []map[string]json.RawMessage) bool {
	first := platformFacts(rows[0])
	for _, row := range rows[1:] {
		if platformFacts(row) != first {
			return false
		}
	}
	return true
}

// onlyFourSameDup：同一个订单号的几行只有一种付费类型、按平台的四项相同——就是一个身份重复了。
func onlyFourSameDup(rows []map[string]json.RawMessage) bool {
	pt := canonical(rows[0]["point_type"])
	for _, row := range rows[1:] {
		if canonical(row["point_type"]) != pt {
			return false
		}
	}
	return fourSame(rows)
}

// identities 是按平台的身份（订单号，付费类型）出现不止一次的那些：平台把四项相同的并成一条、只算一次，网易的 count 把它们
// 都算上，平台拿行数和 count 比，对得上。写出它们是不是逐键相同、重复的倍数、北京日期、付费类型、钻石数的分布和与作品价格的
// 关系。
func (r *dupRun) identities(w *textWriter, dups []*dupIdentity, st *dupStats) {
	if len(dups) == 0 {
		w.line(2, "按平台的身份（订单号，付费类型）出现不止一次的：没有。")
		return
	}
	extra := 0
	var four, conflict []*dupIdentity
	rawSame := 0
	var fourDiffer []*dupIdentity
	for _, d := range dups {
		extra += len(d.rows) - 1
		if !fourSame(d.rows) {
			conflict = append(conflict, d)
			continue
		}
		four = append(four, d)
		if identicalRows(d.rows) {
			rawSame++
		} else {
			fourDiffer = append(fourDiffer, d)
		}
	}
	st.idDups, st.fourSame, st.rawSame = len(dups), len(four), rawSame
	w.line(2, fmt.Sprintf("按平台的身份（订单号，付费类型）出现不止一次的 %d 个（多出 %d 行）：", len(dups), extra))
	w.line(3, fmt.Sprintf("按平台比的四项（北京日期、付费类型、钻石数、退不退款）相同的 %d 个——平台把每个并成一条、只算一次，网易的总数按行算，"+
		"平台拿行数和总数比，对得上；四项不同的 %d 个——平台会判内容不一致、整次作废。", len(four), len(conflict)))
	if len(four) == 0 {
		return
	}
	w.line(3, fmt.Sprintf("四项相同的里，原始行逐键相同的 %d 个，别的键有不同的 %d 个。", rawSame, len(fourDiffer)))
	mult := map[int]int{}
	for _, d := range four {
		mult[len(d.rows)]++
	}
	var ms []int
	for k := range mult {
		ms = append(ms, k)
	}
	slices.Sort(ms)
	var parts []string
	for _, k := range ms {
		parts = append(parts, fmt.Sprintf("%d 行的 %d 个", k, mult[k]))
	}
	w.line(3, "重复的倍数（四项相同的）："+strings.Join(parts, "，")+"。")

	days, ptypes, points := map[string]int{}, map[string]int{}, map[string]int{}
	var priceSum, priceTimes, priceOther, priceNone int
	for _, d := range four {
		row := d.rows[0]
		day := "发货时间认不出"
		if t, ok := shipTime(row["ship_time"]); ok {
			day = string(bjtime.Of(t))
		}
		days[day]++
		ptypes[d.pointType]++
		p, pOK := jsonInt(row["point"])
		points[valueText(row["point"], hasKey(row, "point"))]++
		price, ok := jsonInt(row["price"])
		switch {
		case !ok || !pOK:
			priceNone++
		case p*int64(len(d.rows)) == price:
			priceSum++
		case p == price:
			priceTimes++
		default:
			priceOther++
		}
	}
	dayKeys := make([]string, 0, len(days))
	for k := range days {
		dayKeys = append(dayKeys, k)
	}
	slices.Sort(dayKeys)
	parts = parts[:0]
	for i, k := range dayKeys {
		if i == dupMaxDays {
			parts = append(parts, fmt.Sprintf("等 %d 天", len(dayKeys)))
			break
		}
		parts = append(parts, fmt.Sprintf("%s %d 个", r.red.show(k), days[k]))
	}
	w.line(3, fmt.Sprintf("按北京日期（四项相同的，共 %d 天）：%s。", len(dayKeys), strings.Join(parts, "，")))
	parts = parts[:0]
	for _, k := range sortedByCount(ptypes) {
		parts = append(parts, fmt.Sprintf("%s %d 个", r.red.show(k), ptypes[k]))
	}
	w.line(3, "按付费类型（四项相同的）："+strings.Join(parts, "，")+"。")
	parts = parts[:0]
	for _, k := range sortedByCount(points) {
		parts = append(parts, fmt.Sprintf("每行 %s 的 %d 个", r.red.show(k), points[k]))
	}
	w.line(3, "钻石数（四项相同的，同一身份各行一样）："+strings.Join(parts, "，")+"。")
	w.line(3, fmt.Sprintf("和作品价格比（价格取原始行里的 price；四项相同的）：各行之和等于价格的 %d 个（一份拆成了几行），每行都等于价格、"+
		"和是价格乘行数的 %d 个（同一份给了几遍，或者一笔买了几份），别的 %d 个，没有价格或钻石数不是整数的 %d 个。", priceSum, priceTimes,
		priceOther, priceNone))
	if len(fourDiffer) > 0 {
		w.line(3, fmt.Sprintf("四项相同、别的键有不同的（共 %d 个，列前 %d 个）：", len(fourDiffer), min(len(fourDiffer), dupMaxListed)))
		for _, d := range fourDiffer[:min(len(fourDiffer), dupMaxListed)] {
			r.groupKeys(w, 4, d.id, d.rows, len(d.leaves) > 1)
		}
	}
}

// totals 把网易自己给的汇总（count、total_diamonds、total_points；拆开取时各段相加）和几种算法摆在一起，写出对得上哪一种。
func (r *dupRun) totals(w *textWriter, f *dupFetch, idents map[string]*dupIdentity, order []string) {
	type sum struct {
		v       int64
		missing int    // 没给的段数
		bad     string // 格式不认识的写法（只记第一个）
	}
	var count, diamonds, points sum
	for _, l := range f.leaves {
		if l.countKnown {
			count.v += l.count
		} else {
			count.missing++
		}
		for _, x := range []struct {
			raw json.RawMessage
			s   *sum
		}{{l.diamonds, &diamonds}, {l.point, &points}} {
			switch n, ok := jsonInt(x.raw); {
			case x.raw == nil:
				x.s.missing++
			case ok:
				x.s.v += n
			default:
				x.s.missing++
				if x.s.bad == "" {
					x.s.bad = jsonType(x.raw)
				}
			}
		}
	}
	var rows, keys, allSum, keySum, paidAll, paidKey, netAll, netKey int64
	for _, k := range order {
		d := idents[k]
		keys++
		for i, row := range d.rows {
			p, _ := jsonInt(row["point"])
			refund := valueText(row["refund_status"], hasKey(row, "refund_status"))
			paid := d.pointType == netease.PointTypePaid
			net := paid && refund != netease.RefundStatusDone && refund != netease.RefundStatusPending
			rows++
			allSum += p
			if paid {
				paidAll += p
			}
			if net {
				netAll += p
			}
			if i == 0 {
				keySum += p
				if paid {
					paidKey += p
				}
				if net {
					netKey += p
				}
			}
		}
	}
	w.line(2, "网易的汇总和我们算的：")
	upstream := func(name string, s sum) string {
		n := len(f.leaves)
		switch {
		case n == 0:
			return name + " 没取到"
		case s.missing == n && s.bad != "":
			return fmt.Sprintf("%s 格式不认识（%s）", name, s.bad)
		case s.missing == n:
			return name + " 回复里没有"
		case s.missing > 0:
			return fmt.Sprintf("%s %s（有 %d 段没给或格式不认识，只加了别的段）", name, r.red.show(strconv.FormatInt(s.v, 10)), s.missing)
		}
		return name + " " + r.red.show(strconv.FormatInt(s.v, 10))
	}
	how := "网易给的"
	if len(f.leaves) > 1 {
		how = fmt.Sprintf("网易给的（拆成 %d 段，各段回复里的数相加）", len(f.leaves))
	}
	w.line(3, how+"："+upstream("count", count)+"，"+upstream("total_diamonds", diamonds)+"，"+upstream("total_points", points)+"。")
	num := func(n int64) string { return r.red.show(strconv.FormatInt(n, 10)) }
	ours := []struct {
		name string
		v    int64
	}{
		{"行数", rows}, {"去重后的条数", keys},
		{"全部行之和", allSum}, {"去重后之和", keySum},
		{"付费钻石全部行之和", paidAll}, {"付费钻石去重后之和", paidKey},
		{"付费钻石不含退款全部行之和", netAll}, {"付费钻石不含退款去重后之和", netKey},
	}
	if rows == 0 {
		return
	}
	var parts []string
	for _, o := range ours {
		parts = append(parts, o.name+" "+num(o.v))
	}
	w.line(3, "我们算的（这一时段的全部行，拆开的各段合在一起；去重按平台的身份——订单号加付费类型，跨段的也算重复；之和是 point 的和；"+
		"不含退款是不算退款中、已退款的）："+strings.Join(parts, "，")+"。")
	match := func(name string, s sum) string {
		if s.missing == len(f.leaves) {
			return ""
		}
		var eq []string
		for _, o := range ours {
			if o.v == s.v {
				eq = append(eq, o.name)
			}
		}
		if len(eq) == 0 {
			return name + " 哪一种都对不上"
		}
		return name + " = " + strings.Join(eq, "、")
	}
	var m []string
	for _, x := range []string{match("count", count), match("total_diamonds", diamonds), match("total_points", points)} {
		if x != "" {
			m = append(m, x)
		}
	}
	if len(m) > 0 {
		w.line(3, "对照："+strings.Join(m, "；")+"。")
	}
}

// compare 对照一个"作品 × 平台"的几段时间。
func (r *dupRun) compare(w *textWriter, stats []*dupStats) {
	w.line(2, "各时段对照：")
	for _, st := range stats {
		if !st.ok {
			w.line(3, fmt.Sprintf("%s：没取到（%s）。", st.rg, st.problem))
			continue
		}
		w.line(3, fmt.Sprintf("%s：行数 %d，网易说的总数 %s，不重复的（订单号，付费类型）%d 个，按身份重复的 %d 个（四项相同的 %d 个，其中逐键相同的 %d 个）。",
			st.rg, st.rows, st.upstream, st.keys, st.idDups, st.fourSame, st.rawSame))
	}
}

// summary 是内容不同的订单号的汇总。
func (r *dupRun) summary(w *textWriter, diff []*dupGroup, same int) {
	w.line(2, "汇总（上面这些订单号）：")
	mixed := 0
	for _, g := range diff {
		if mixedPayment(g.rows) {
			mixed++
		}
	}
	w.line(3, fmt.Sprintf("重复的订单号里只差付费类型和钻石数的（一笔订单用几种钻石付，平台按订单号加付费类型各算一行）%d 个，不是的 %d 个"+
		"（其中内容完全相同的 %d 个）。", mixed, len(diff)+same-mixed, same))
	counts := map[string]int{}
	crossDay, shipDiff := 0, 0
	type pointSplit struct {
		code      string
		vals      []string
		sum, maxv int64
	}
	var points []pointSplit
	sumIsMax := 0
	refundCombos := map[string]int{}
	for _, g := range diff {
		for _, k := range rowKeys(g.rows) {
			if !sameKey(k, g.rows) {
				counts[k]++
			}
		}
		if !sameKey("ship_time", g.rows) {
			shipDiff++
			days := map[string]bool{}
			for _, row := range g.rows {
				if t, ok := shipTime(row["ship_time"]); ok {
					days[string(bjtime.Of(t))] = true
				}
			}
			if len(days) > 1 {
				crossDay++
			}
		}
		if !sameKey("point", g.rows) {
			ps := pointSplit{code: r.code("app_orderid", g.id)}
			for _, row := range g.rows {
				n, ok := jsonInt(row["point"])
				ps.vals = append(ps.vals, r.red.show(valueText(row["point"], hasKey(row, "point"))))
				if ok {
					ps.sum += n
					ps.maxv = max(ps.maxv, n)
				}
			}
			if ps.sum == ps.maxv {
				sumIsMax++
			}
			points = append(points, ps)
		}
		if !sameKey("refund_status", g.rows) {
			var vals []string
			for _, row := range g.rows {
				vals = append(vals, valueText(row["refund_status"], hasKey(row, "refund_status")))
			}
			slices.SortFunc(vals, placeholderFirst)
			vals = slices.Compact(vals)
			refundCombos[strings.Join(vals, " + ")]++
		}
	}
	var keyParts []string
	for _, k := range sortedByCount(counts) {
		keyParts = append(keyParts, fmt.Sprintf("%s %d", r.red.show(k), counts[k]))
	}
	w.line(3, "各键在几个订单号上不同："+strings.Join(keyParts, "，")+"。")
	w.line(3, fmt.Sprintf("发货时间不同的 %d 个，其中跨了北京日界的 %d 个。", shipDiff, crossDay))
	if len(points) == 0 {
		w.line(3, "钻石数不同的：没有。")
	} else {
		w.line(3, fmt.Sprintf("钻石数不同的 %d 个（各行之和等于其中最大值、也就是别的行都是 0 的 %d 个）：", len(points), sumIsMax))
		for _, ps := range points[:min(len(points), dupMaxListed)] {
			w.line(4, fmt.Sprintf("订单 %s：各行 %s，和 %d，最大 %d", ps.code, strings.Join(ps.vals, "、"), ps.sum, ps.maxv))
		}
		if len(points) > dupMaxListed {
			w.line(4, fmt.Sprintf("另有 %d 个没列。", len(points)-dupMaxListed))
		}
	}
	if len(refundCombos) == 0 {
		w.line(3, "退款状态不同的：没有。")
	} else {
		var parts []string
		for _, c := range sortedByCount(refundCombos) {
			parts = append(parts, fmt.Sprintf("%s %d 个", r.red.show(c), refundCombos[c]))
		}
		w.line(3, "退款状态不同的取值组合："+strings.Join(parts, "，")+"。")
	}
}

// keyText 是一个键在同号几行里的样子：相同的写"相同"；不同的，付费类型、钻石数、退款状态、发货时间（到秒）和短数字、
// 短枚举式文字写出各行的值，编号人名一类写代号，别的写长度。
func (r *dupRun) keyText(k string, rows []map[string]json.RawMessage) string {
	if sameKey(k, rows) {
		return "相同"
	}
	var vals []string
	switch {
	case k == "app_orderid":
		// 订单号按值是同一个（这一组就是按它分的），只是写法不一样。
		for _, row := range rows {
			vals = append(vals, jsonType(row[k]))
		}
		return "写法不同（" + strings.Join(vals, " / ") + "）"
	case dupSensitiveKey.MatchString(k):
		for _, row := range rows {
			if !hasKey(row, k) {
				vals = append(vals, "（缺）")
				continue
			}
			vals = append(vals, r.code(k, string(bytes.TrimSpace(row[k]))))
		}
		return "不同（代号 " + strings.Join(vals, " / ") + "）"
	case k == "ship_time":
		for _, row := range rows {
			if !hasKey(row, k) {
				vals = append(vals, "（缺）")
			} else if t, ok := shipTime(row[k]); ok {
				vals = append(vals, r.red.show(t.In(bjtime.Zone).Format("2006-01-02 15:04:05")))
			} else {
				vals = append(vals, r.red.show(valueText(row[k], true)))
			}
		}
		return "不同（" + strings.Join(vals, " / ") + "）"
	case dupDirectKeys[k] || allShort(k, rows):
		for _, row := range rows {
			vals = append(vals, r.red.show(valueText(row[k], hasKey(row, k))))
		}
		return "不同（" + strings.Join(vals, " / ") + "）"
	}
	for _, row := range rows {
		if !hasKey(row, k) {
			vals = append(vals, "缺")
			continue
		}
		vals = append(vals, strconv.Itoa(valueLen(row[k])))
	}
	return "不同（长度 " + strings.Join(vals, " / ") + "）"
}

// code 是 key 的原值 v 在这份报告里的代号（订单号是 #1、#2、…，别的键是 A、B、…；同一个键同一个值同一个代号）。
func (r *dupRun) code(key, v string) string {
	m := r.codes[key]
	if m == nil {
		m = map[string]string{}
		r.codes[key] = m
	}
	if c, ok := m[v]; ok {
		return c
	}
	c := letterCode(len(m))
	if key == "app_orderid" {
		c = "#" + strconv.Itoa(len(m)+1)
	}
	m[v] = c
	return c
}

func letterCode(i int) string {
	const letters = "ABCDEFGHIJKLMNOPQRSTUVWXYZ"
	if i < len(letters) {
		return string(letters[i])
	}
	return "#" + strconv.Itoa(i+1)
}

// errText 是出错的原因，只用不带原文的说法（不带网址、作品 ID、网易给的说明）。
func (r *dupRun) errText(err error) string { return probeErrText(err, r.pacer, r.red) }

func probeErrText(err error, pacer *pacedTransport, red *redactor) string {
	var ae *netease.APIError
	switch {
	case errors.Is(err, errBudget) || pacer.hit:
		return fmt.Sprintf("请求数到了上限（%d 个，可以用 --max-requests 放大）", pacer.max)
	case errors.Is(err, context.Canceled):
		return "中途停止了"
	case errors.Is(err, netease.ErrNotLoggedIn):
		return "网易说未登录（Cookie 或会话失效了，请重新复制 Cookie，或运行 neprobe login）"
	case errors.As(err, &ae):
		s := fmt.Sprintf("网易返回错误（HTTP %d", ae.HTTPStatus)
		if ae.Status != "" && len(ae.Status) <= 32 {
			s += "，status=" + red.show(ae.Status)
		}
		return s + "）"
	}
	return "网络出错或回复认不出来，没拿到"
}

// ───── 行的比较和取值 ─────

func orderID(raw json.RawMessage) string {
	raw = bytes.TrimSpace(raw)
	switch jsonType(raw) {
	case "字符串":
		var s string
		_ = json.Unmarshal(raw, &s)
		return strings.TrimSpace(s)
	case "数字":
		return string(raw)
	}
	return ""
}

func hasKey(row map[string]json.RawMessage, k string) bool {
	_, ok := row[k]
	return ok
}

// canonical 是一个 JSON 值去掉多余空白之后的写法。
func canonical(raw json.RawMessage) string {
	var b bytes.Buffer
	if json.Compact(&b, raw) != nil {
		return string(raw)
	}
	return b.String()
}

func sameKey(k string, rows []map[string]json.RawMessage) bool {
	first, ok := rows[0][k]
	for _, row := range rows[1:] {
		v, has := row[k]
		if has != ok || (has && canonical(v) != canonical(first)) {
			return false
		}
	}
	return true
}

func identicalRows(rows []map[string]json.RawMessage) bool {
	for _, k := range rowKeys(rows) {
		if !sameKey(k, rows) {
			return false
		}
	}
	return true
}

// rowKeys 是几行里出现过的全部键：平台用到的几个在前，别的按名字排。
func rowKeys(rows []map[string]json.RawMessage) []string {
	seen := map[string]bool{}
	for _, row := range rows {
		for k := range row {
			seen[k] = true
		}
	}
	var out []string
	for _, k := range dupParsedKeys {
		if seen[k] {
			out = append(out, k)
			delete(seen, k)
		}
	}
	return append(out, sortedKeys(seen)...)
}

func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func sortedByCount(m map[string]int) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.SortFunc(out, func(a, b string) int { return cmp.Or(cmp.Compare(m[b], m[a]), cmp.Compare(a, b)) })
	return out
}

func jsonType(raw json.RawMessage) string {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return "空"
	}
	switch raw[0] {
	case '"':
		return "字符串"
	case '{':
		return "对象"
	case '[':
		return "数组"
	case 't', 'f':
		return "真假"
	case 'n':
		return "null"
	}
	return "数字"
}

func jsonInt(raw json.RawMessage) (int64, bool) {
	raw = bytes.TrimSpace(raw)
	if jsonType(raw) == "字符串" {
		var s string
		if json.Unmarshal(raw, &s) != nil {
			return 0, false
		}
		raw = json.RawMessage(strings.TrimSpace(s))
	}
	n, err := strconv.ParseInt(string(raw), 10, 64)
	return n, err == nil
}

// shipTime 认发货时间（和平台一样：不带时区的按北京时间）。
func shipTime(raw json.RawMessage) (time.Time, bool) {
	var s string
	if json.Unmarshal(raw, &s) != nil {
		return time.Time{}, false
	}
	s = strings.TrimSpace(s)
	if len(s) > 10 && s[10] == ' ' {
		s = s[:10] + "T" + s[11:]
	}
	for _, layout := range []string{"2006-01-02T15:04:05Z07:00", "2006-01-02T15:04:05Z0700", "2006-01-02T15:04:05Z07", "2006-01-02T15:04:05",
		"2006-01-02T15:04Z07:00", "2006-01-02T15:04", "2006-01-02"} {
		if t, err := time.ParseInLocation(layout, s, bjtime.Zone); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

// valueText 是一个短取值写进报告的样子：字符串去掉引号（空的写"（空）"），数字、真假原样，null 写 null，缺了写"（缺）"。
func valueText(raw json.RawMessage, present bool) string {
	if !present {
		return "（缺）"
	}
	raw = bytes.TrimSpace(raw)
	if jsonType(raw) == "字符串" {
		var s string
		_ = json.Unmarshal(raw, &s)
		return shortOr(oneLine(s), "（空）")
	}
	return oneLine(canonical(raw))
}

// valueLen 是取值的长度（字符串按字数，别的按 JSON 原文的长度）。
func valueLen(raw json.RawMessage) int {
	raw = bytes.TrimSpace(raw)
	if jsonType(raw) == "字符串" {
		var s string
		_ = json.Unmarshal(raw, &s)
		return utf8.RuneCountInString(s)
	}
	return len(canonical(raw))
}

var longDigits = regexp.MustCompile(`[0-9]{5,}`)

// allShort：这个键在几行里的值都是短数字（不超过 4 位）、真假、null，或者短的枚举式文字（不超过 8 个字、没有 5 位以上
// 的数字串、不含 @、不像编号），而且键名不像编号、人名——这样的值可以直接写出来。
func allShort(k string, rows []map[string]json.RawMessage) bool {
	if dupSensitiveKey.MatchString(k) {
		return false
	}
	for _, row := range rows {
		raw, ok := row[k]
		if !ok {
			continue
		}
		raw = bytes.TrimSpace(raw)
		switch jsonType(raw) {
		case "真假", "null":
		case "数字":
			if len(strings.TrimLeft(string(raw), "-")) > 4 {
				return false
			}
		case "字符串":
			var s string
			_ = json.Unmarshal(raw, &s)
			if utf8.RuneCountInString(s) > 8 || longDigits.MatchString(s) || strings.Contains(s, "@") || idLike(s) {
				return false
			}
		default:
			return false
		}
	}
	return true
}

// placeholderFirst 排取值：（空）、（缺）、null 在前，别的按文字。
func placeholderFirst(a, b string) int {
	rank := func(s string) int {
		switch s {
		case "（空）", "（缺）", "null":
			return 0
		}
		return 1
	}
	return cmp.Or(cmp.Compare(rank(a), rank(b)), cmp.Compare(a, b))
}

// idLike：6 个字以上、字母和数字混着、数字有 3 个以上的，像编号。
func idLike(s string) bool {
	if utf8.RuneCountInString(s) < 6 {
		return false
	}
	digits, letters := 0, 0
	for _, r := range s {
		switch {
		case r >= '0' && r <= '9':
			digits++
		case (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z'):
			letters++
		}
	}
	return digits >= 3 && letters > 0
}

// mixedPayment：这几行只差付费类型和钻石数，并且付费类型各不相同（一笔订单用几种钻石付）。
func mixedPayment(rows []map[string]json.RawMessage) bool {
	types := map[string]bool{}
	for _, row := range rows {
		t := canonical(row["point_type"])
		if !hasKey(row, "point_type") || types[t] {
			return false
		}
		types[t] = true
	}
	for _, k := range rowKeys(rows) {
		if k != "point_type" && k != "point" && !sameKey(k, rows) {
			return false
		}
	}
	return true
}

func crossLeaf(groups []*dupGroup) int {
	n := 0
	for _, g := range groups {
		if len(g.leaves) > 1 {
			n++
		}
	}
	return n
}

// ───── 脱敏 ─────

// redactor 记下见过的原文（secret），和报告里有意写出来的取值（show）；scrub 把报告里还出现的原文替换成 ***。
type redactor struct {
	secrets map[string]bool
	allowed map[string]bool
}

func newRedactor() *redactor {
	return &redactor{secrets: map[string]bool{}, allowed: map[string]bool{}}
}

// secret 记下一个原文：太短的（不到 6 个字节或不到 4 个字）不算，免得把常见的字误伤。
func (r *redactor) secret(v string) {
	v = strings.TrimSpace(v)
	if len(v) < 6 || utf8.RuneCountInString(v) < 4 {
		return
	}
	r.secrets[v] = true
}

// row 记下一行订单里所有的字符串和数字原文（深入嵌套的对象、数组）。
func (r *redactor) row(row map[string]json.RawMessage) {
	for _, v := range row {
		r.leaves(v, 0)
	}
}

func (r *redactor) leaves(raw json.RawMessage, depth int) {
	if depth > 6 {
		return
	}
	raw = bytes.TrimSpace(raw)
	switch jsonType(raw) {
	case "字符串":
		var s string
		if json.Unmarshal(raw, &s) == nil && !enumCode.MatchString(s) && !publicValues[strings.TrimSpace(s)] {
			r.secret(s)
		}
	case "数字":
		r.secret(string(raw))
	case "对象":
		var o map[string]json.RawMessage
		if json.Unmarshal(raw, &o) == nil {
			for _, v := range o {
				r.leaves(v, depth+1)
			}
		}
	case "数组":
		var list []json.RawMessage
		if json.Unmarshal(raw, &list) == nil {
			for _, v := range list {
				r.leaves(v, depth+1)
			}
		}
	}
}

// enumCode 是小写英文的短代号（如 price_type 的 diamond）：是取值的枚举，不是个人信息，不当原文查——不然报告里的
// total_diamonds 这种字样会被误换成 ***。
var enumCode = regexp.MustCompile(`^[a-z][a-z0-9_]{0,15}$`)

// publicValues 是订单里公开的中文枚举取值：付费类型（point_type）和退款状态（refund_status）的名字，所有开发者看到的都一样，
// 不是个人信息，不当原文查——不然报告里"付费钻石全部行之和"这样的标签会被换成 ***（0.7.0 的毛病）。
var publicValues = map[string]bool{
	netease.PointTypePaid: true, "运营免费钻石": true, "免费积分": true,
	netease.RefundStatusDone: true, netease.RefundStatusPending: true,
}

// show 登记一个要写进报告的取值（放行），原样返回。
func (r *redactor) show(v string) string {
	r.allowed[v] = true
	return v
}

// scrub 把 text 里还出现的原文（没放行的）替换成 ***，返回替换后的文字、替换了几处、检查了几个原文。
func (r *redactor) scrub(text string) (string, int, int) {
	var list []string
	for v := range r.secrets {
		if !r.allowed[v] {
			list = append(list, v)
		}
	}
	slices.SortFunc(list, func(a, b string) int { return cmp.Or(cmp.Compare(len(b), len(a)), cmp.Compare(a, b)) })
	n := 0
	for _, v := range list {
		if c := strings.Count(text, v); c > 0 {
			n += c
			text = strings.ReplaceAll(text, v, "***")
		}
	}
	return text, n, len(list)
}

// ───── 文字 ─────

// textWriter 写报告。base 是整体再往里缩几级（分几段时段时，每段的内容缩进一级）。
type textWriter struct {
	b    strings.Builder
	base int
}

func (w *textWriter) line(indent int, s string) {
	w.b.WriteString(strings.Repeat("  ", indent+w.base))
	w.b.WriteString(s)
	w.b.WriteByte('\n')
}

func (w *textWriter) blank()         { w.b.WriteByte('\n') }
func (w *textWriter) String() string { return w.b.String() }

func platformText(p netease.Platform) string {
	if p == netease.PlatformPC {
		return "电脑版"
	}
	return "手机版"
}

// maskID 是作品 ID 只留前后各 4 位（同探测报告的规矩）。
func maskID(id string) string {
	switch {
	case !isDigits(id):
		return "（格式不对的 ID）"
	case len(id) < 12:
		return fmt.Sprintf("（%d 位的 ID）", len(id))
	}
	return id[:4] + "…" + id[len(id)-4:]
}

func bjText(t time.Time) string { return t.In(bjtime.Zone).Format("2006-01-02 15:04:05") }

func shortOr(s, empty string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return empty
	}
	if r := []rune(s); len(r) > 24 {
		return string(r[:24]) + "…"
	}
	return s
}

func oneLine(s string) string {
	return strings.Map(func(r rune) rune {
		if r == '\n' || r == '\r' || r == '\t' {
			return ' '
		}
		return r
	}, s)
}

func chineseNumber(n int) string {
	names := []string{"一", "二", "三", "四", "五", "六", "七", "八", "九", "十"}
	if n >= 1 && n <= len(names) {
		return names[n-1]
	}
	return strconv.Itoa(n)
}

// parseDupRange 认 --range 的写法"开始~结束"（北京日期，含两端；结束不写就是今天）。不对时 problem 说明原因。
func parseDupRange(s string, today bjtime.Day) (dupRange, string) {
	from, to, ok := strings.Cut(s, "~")
	if !ok {
		return dupRange{}, "少了 ~"
	}
	a, err := bjtime.Parse(strings.TrimSpace(from))
	if err != nil {
		return dupRange{}, "开始日期认不出"
	}
	b := today
	if strings.TrimSpace(to) != "" {
		if b, err = bjtime.Parse(strings.TrimSpace(to)); err != nil {
			return dupRange{}, "结束日期认不出"
		}
	}
	switch {
	case a > b:
		return dupRange{}, "开始日期晚于结束日期"
	case b > today:
		return dupRange{}, "结束日期晚于今天"
	case a.DaysUntil(b)+1 > 366:
		return dupRange{}, "一段最长 366 天"
	}
	return dupRange{from: a, to: b}, ""
}
