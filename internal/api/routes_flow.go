package api

import (
	"bytes"
	"context"
	"encoding/csv"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/danielgtaylor/huma/v2"

	"arris/internal/bjtime"
	"arris/internal/catalog"
	"arris/internal/db"
	"arris/internal/flow"
	"arris/internal/iam"
	"arris/internal/ledger"
)

// 接口组「流水」：按天的序列、一段日期内按组件的合计、导出 CSV。三个接口用同样的筛选条件，
// 选中的是"能看的组件 × 要拉流水的平台"：
//
//   - income.view.all 看全部组件；只有 income.view.own 的只看与自己有关的组件（catalog.VisibleComponentIDs：
//     绑定的成员今天有分成的、负责的、单独授权给这个账号的），没绑定成员也没有授权的什么都看不到；
//   - 指定了看不到的组件、不存在的组件、不存在的账号，都和"选中了但没有流水"一样回答（全 0 的序列、空列表、
//     只有表头的 CSV），不报错——靠响应的不同试探不出某个组件是否存在；
//   - 跳过拉取的平台不列（三个接口的合计因此对得上）。结算期里它库里已有的流水照常计入，在结算期详情里看。
//
// 这几个接口只给出组件、平台、钻石和订单数，不带任何成员的分成比例或金额。
const groupFlow = "流水"

// maxFlowDays 是一次查询最多跨几天（含两端）：一整年（闰年 366 天）。按天的序列、导出的行数都随它增长。
const maxFlowDays = 366

func (s *Server) routesFlow(api huma.API) {
	huma.Register(api, s.op(huma.Operation{
		Method: http.MethodGet, Path: "/api/flow/daily", Summary: "按天的流水", Tags: []string{groupFlow},
		Description: "[from, to] 每天一项，没有数据的日子补 0。不给 component_id 是能看的全部组件；不给 platform 是两个平台合计。" +
			"个人访问令牌带 income.read（查询流水）也能查，看得到的组件同本人在网页上看到的。",
	}, needScope("income.view").viaToken(iam.ScopeIncomeRead)), s.flowDaily)
	huma.Register(api, s.op(huma.Operation{
		Method: http.MethodGet, Path: "/api/flow/components", Summary: "按组件的流水合计", Tags: []string{groupFlow},
		Description: "每个能看的组件在这段时间的流水：各平台分列（带拉取状态）加合计，按净钻石从多到少。" +
			"跳过拉取的平台不列，所有平台都跳过拉取的组件不返回。合计越界时 422 amount_overflow。" +
			"个人访问令牌带 income.read（查询流水）也能查，看得到的组件同本人在网页上看到的；" +
			"令牌身份的回答里 sync.last_error 是空字符串（拉取出错的原文不交给令牌），只留 last_error_code，别的同会话。",
	}, needScope("income.view").viaToken(iam.ScopeIncomeRead)), s.flowComponents)
	huma.Register(api, s.op(huma.Operation{
		Method: http.MethodGet, Path: "/api/flow/export", Summary: "导出流水（CSV）", Tags: []string{groupFlow},
		Description: "每个\"组件 × 平台\"每天一行（只含有数字的日子），按日期、账号、组件排列；「作品 ID」是这个平台上的作品自己的 ID。" +
			"UTF-8 带 BOM，Excel 能直接打开。",
	}, needScope("income.view")), s.flowExport)
}

// flowQueryInput 是三个流水接口共同的筛选条件。日期格式由 Huma 校验（400 invalid_input），先后和跨度在 flowRange 里查。
type flowQueryInput struct {
	From        string `query:"from" required:"true" format:"date" doc:"开始日期（北京日期 YYYY-MM-DD，含）"`
	To          string `query:"to" required:"true" format:"date" doc:"结束日期（含），与开始日期最多跨 366 天"`
	ComponentID int64  `query:"component_id" minimum:"1" doc:"只看这个组件"`
	Platform    string `query:"platform" enum:"pe,pc" doc:"只看这个平台；不传是两个平台合计"`
	AccountID   int64  `query:"account_id" minimum:"1" doc:"只看这个网易账号下的组件"`
}

func flowRange(fromText, toText string) (bjtime.Day, bjtime.Day, error) {
	from, err := bjtime.Parse(fromText)
	if err != nil {
		return "", "", errInvalidParam("query.from")
	}
	to, err := bjtime.Parse(toText)
	if err != nil {
		return "", "", errInvalidParam("query.to")
	}
	if from > to {
		return "", "", errInvalidInput("开始日期不能晚于结束日期")
	}
	if from.DaysUntil(to)+1 > maxFlowDays {
		return "", "", errInvalidInput("日期范围不能超过 " + strconv.Itoa(maxFlowDays) + " 天")
	}
	return from, to, nil
}

// flowSelection 是一次流水查询选中的组件：按组件 id 排好，每个组件的 Platforms 只剩选中的平台（手机版在前）。
type flowSelection struct {
	from, to   bjtime.Day
	components []catalog.Component
}

func (sel *flowSelection) listingIDs() []int64 {
	var ids []int64
	for _, c := range sel.components {
		for _, l := range c.Platforms {
			ids = append(ids, l.ID)
		}
	}
	return ids
}

// visibleComponents 返回当前用户能看流水的组件；nil 表示全部（income.view.all）。
func (s *Server) visibleComponents(ctx context.Context) (map[int64]bool, error) {
	return s.visibleComponentsIn(ctx, s.deps.Catalog.DB)
}

// visibleComponentsIn 同 visibleComponents，在 q（例如一个回答的只读事务）里读。
func (s *Server) visibleComponentsIn(ctx context.Context, q db.Querier) (map[int64]bool, error) {
	if scopeOf(ctx, "income.view").All {
		return nil, nil
	}
	p := principalOf(ctx)
	return s.deps.Catalog.VisibleComponentIDsIn(ctx, q, p.UserID, boundMember(p), s.today())
}

// selectFlow 按筛选条件和数据范围选出组件和平台。查询次数与组件个数无关（可见范围 1–3 次，组件 2 次）。
func (s *Server) selectFlow(ctx context.Context, q *flowQueryInput) (*flowSelection, error) {
	from, to, err := flowRange(q.From, q.To)
	if err != nil {
		return nil, err
	}
	sel := &flowSelection{from: from, to: to}
	visible, err := s.visibleComponents(ctx)
	if err != nil {
		return nil, err
	}
	if visible != nil && len(visible) == 0 {
		return sel, nil
	}
	components, err := s.deps.Catalog.ListComponents(ctx)
	if err != nil {
		return nil, err
	}
	for _, c := range components {
		if (visible != nil && !visible[c.ID]) || (q.ComponentID != 0 && c.ID != q.ComponentID) ||
			(q.AccountID != 0 && c.AccountID != q.AccountID) {
			continue
		}
		var platforms []catalog.Listing
		for _, l := range c.Platforms {
			if !l.SkipSync && (q.Platform == "" || l.Platform == q.Platform) {
				platforms = append(platforms, l)
			}
		}
		if len(platforms) == 0 {
			continue
		}
		c.Platforms = platforms
		sel.components = append(sel.components, c)
	}
	return sel, nil
}

// totalsView 是一段时间内付费钻石订单的汇总（web/src/types/flow.ts 的 Totals）。
type totalsView struct {
	OrderCount     int64 `json:"order_count" doc:"订单数，含已退款的"`
	RefundCount    int64 `json:"refund_count"`
	GrossDiamonds  int64 `json:"gross_diamonds" doc:"含已退款的"`
	RefundDiamonds int64 `json:"refund_diamonds"`
	NetDiamonds    int64 `json:"net_diamonds" doc:"gross − refund"`
}

func toTotalsView(t flow.Totals) totalsView {
	return totalsView{OrderCount: t.OrderCount, RefundCount: t.RefundCount, GrossDiamonds: t.GrossDiamonds,
		RefundDiamonds: t.RefundDiamonds, NetDiamonds: t.NetDiamonds}
}

// dayPointView 是每日序列里的一天（web/src/types/flow.ts 的 DayPoint）。
type dayPointView struct {
	Day            string `json:"day"`
	OrderCount     int64  `json:"order_count"`
	RefundCount    int64  `json:"refund_count"`
	GrossDiamonds  int64  `json:"gross_diamonds"`
	RefundDiamonds int64  `json:"refund_diamonds"`
	NetDiamonds    int64  `json:"net_diamonds"`
}

func (s *Server) flowDaily(ctx context.Context, in *flowQueryInput) (*body[[]dayPointView], error) {
	sel, err := s.selectFlow(ctx, in)
	if err != nil {
		return nil, err
	}
	points, err := s.deps.Flow.Daily(ctx, sel.listingIDs(), sel.from, sel.to)
	if err != nil {
		return nil, err
	}
	out := make([]dayPointView, 0, len(points))
	for _, p := range points {
		out = append(out, dayPointView{Day: string(p.Day), OrderCount: p.OrderCount, RefundCount: p.RefundCount,
			GrossDiamonds: p.GrossDiamonds, RefundDiamonds: p.RefundDiamonds, NetDiamonds: p.NetDiamonds})
	}
	return respond(out), nil
}

// platformFlowView、componentFlowView 是 web/src/types/flow.ts 的 PlatformFlow、ComponentFlow，
// ComponentFlow 多一个 item_id（作品名为空时界面退回显示它）。
type platformFlowView struct {
	Platform string         `json:"platform" enum:"pe,pc"`
	Totals   totalsView     `json:"totals"`
	Sync     *syncStateView `json:"sync" doc:"这个平台的拉取状态"`
}

type componentFlowView struct {
	ComponentID  int64              `json:"component_id"`
	Name         string             `json:"name"`
	ItemID       string             `json:"item_id"`
	AccountID    int64              `json:"account_id"`
	AccountLabel string             `json:"account_label"`
	Platforms    []platformFlowView `json:"platforms" doc:"只含要拉流水的平台，手机版在前"`
	Totals       totalsView         `json:"totals" doc:"各平台合计"`
	HasShares    bool               `json:"has_shares" doc:"这段时间的最后一天有生效的分成比例；没有的话它的流水对应的到账留在公账"`
}

func (s *Server) flowComponents(ctx context.Context, in *flowQueryInput) (*body[[]componentFlowView], error) {
	sel, err := s.selectFlow(ctx, in)
	if err != nil {
		return nil, err
	}
	out := make([]componentFlowView, 0, len(sel.components))
	if len(sel.components) == 0 {
		return respond(out), nil
	}
	sums, err := s.deps.Flow.SumByListing(ctx, s.deps.Flow.DB, sel.from, sel.to)
	if err != nil {
		return nil, err
	}
	shares, err := s.deps.Catalog.AllSharesOn(ctx, s.deps.Catalog.DB, sel.to)
	if err != nil {
		return nil, err
	}
	states, err := s.deps.Flow.States(ctx)
	if err != nil {
		return nil, err
	}
	coverage, err := s.recentCoverage(ctx, sel.components...)
	if err != nil {
		return nil, err
	}
	dir, err := s.accountDirectory(ctx)
	if err != nil {
		return nil, err
	}
	// 令牌身份（b124）：拉取出错的原文（网易回的说明、平台的程序错误）不交给长期凭据 / AI，置空；代号 last_error_code 留着。
	// 会话身份照旧。按天的接口只有日期和数字，没有这类原文。
	viaToken := principalOf(ctx).TokenID != 0
	for _, c := range sel.components {
		v := componentFlowView{
			ComponentID: c.ID, Name: c.Name, ItemID: c.ItemID, AccountID: c.AccountID, AccountLabel: dir.labels[c.AccountID],
			Platforms: make([]platformFlowView, 0, len(c.Platforms)),
			HasShares: shares[c.ID] != nil && len(shares[c.ID].Entries) > 0,
		}
		var total flow.Totals
		for _, l := range c.Platforms {
			t := sums[l.ID]
			var ok bool
			if total, ok = ledger.AddTotalsChecked(total, t); !ok {
				return nil, ledger.ErrOverflow()
			}
			sv := syncView(c.ID, l, states, coverage)
			if viaToken && sv != nil {
				sv.LastError = ""
			}
			v.Platforms = append(v.Platforms, platformFlowView{Platform: l.Platform, Totals: toTotalsView(t), Sync: sv})
		}
		v.Totals = toTotalsView(total)
		out = append(out, v)
	}
	// 组件已按 id 排好；稳定排序后净钻石相同的仍按 id。
	sort.SliceStable(out, func(i, j int) bool { return out[i].Totals.NetDiamonds > out[j].Totals.NetDiamonds })
	return respond(out), nil
}

// csvOut 是导出的文件。
type csvOut struct {
	ContentType        string `header:"Content-Type"`
	ContentDisposition string `header:"Content-Disposition"`
	Body               []byte
}

// csvHeader 是导出文件的表头。
var csvHeader = []string{"日期", "网易账号", "组件", "作品 ID", "平台", "订单数", "退款单数", "总钻石", "退款钻石", "净钻石"}

func platformName(p string) string {
	if p == catalog.PlatformPC {
		return "电脑版"
	}
	return "手机版"
}

// csvText 防公式注入：以 = + - @ 开头的文本，表格软件会当成公式执行，前面加一个单引号让它只是文本。
// 全角的 ＝ ＋ － ＠ 有的表格软件（中文输入法下）也会转成半角当公式；以空白（空格、制表符、换行、全角空格等）
// 开头的，有的软件先去掉空白再看第一个字符：这些一并加单引号。作品名来自网易、账号名由管理员填写，都不可信。
// 数字列是这里生成的，不用处理。
func csvText(s string) string {
	if s == "" {
		return s
	}
	r, _ := utf8.DecodeRuneInString(s)
	if strings.ContainsRune("=+-@＝＋－＠", r) || unicode.IsSpace(r) {
		return "'" + s
	}
	return s
}

// csvItemID 写作品 ID：它是 19 位数字，Excel 会当成数字，只留 15 位有效数字并显示成科学计数法，
// 前面加一个制表符它就按文本原样显示（常见做法）。不是纯数字的（不该出现）按普通文本转义。
func csvItemID(id string) string {
	if id != "" && strings.Trim(id, "0123456789") == "" {
		return "\t" + id
	}
	return csvText(id)
}

func (s *Server) flowExport(ctx context.Context, in *flowQueryInput) (*csvOut, error) {
	sel, err := s.selectFlow(ctx, in)
	if err != nil {
		return nil, err
	}
	rows, err := s.deps.Flow.DailyRows(ctx, sel.listingIDs(), sel.from, sel.to)
	if err != nil {
		return nil, err
	}
	dir, err := s.accountDirectory(ctx)
	if err != nil {
		return nil, err
	}
	labels, accountOrder := dir.labels, dir.order
	// 每一行是一个"组件 × 平台"：作品 ID 写这个平台上的作品自己的 ID（拿去网易对账用它）。
	type target struct {
		component *catalog.Component
		platform  string
		itemID    string
	}
	targets := map[int64]target{}
	for i := range sel.components {
		c := &sel.components[i]
		for _, l := range c.Platforms {
			targets[l.ID] = target{c, l.Platform, l.ItemID}
		}
	}
	// 同一天里按账号（平台里的顺序）、组件 id、平台（手机版在前）排。
	sort.SliceStable(rows, func(i, j int) bool {
		a, b := rows[i], rows[j]
		if a.Day != b.Day {
			return a.Day < b.Day
		}
		ta, tb := targets[a.ListingID], targets[b.ListingID]
		if ta.component.AccountID != tb.component.AccountID {
			return accountOrder[ta.component.AccountID] < accountOrder[tb.component.AccountID]
		}
		if ta.component.ID != tb.component.ID {
			return ta.component.ID < tb.component.ID
		}
		return ta.platform > tb.platform
	})

	var buf bytes.Buffer
	// BOM：没有它，Excel 会按本地编码（GBK）打开 UTF-8 的 CSV，中文成乱码。
	buf.Write([]byte{0xEF, 0xBB, 0xBF})
	w := csv.NewWriter(&buf)
	w.UseCRLF = true
	_ = w.Write(csvHeader)
	num := func(n int64) string { return strconv.FormatInt(n, 10) }
	for _, r := range rows {
		t := targets[r.ListingID]
		_ = w.Write([]string{
			string(r.Day), csvText(labels[t.component.AccountID]), csvText(t.component.Name), csvItemID(t.itemID),
			platformName(t.platform), num(r.OrderCount), num(r.RefundCount), num(r.GrossDiamonds), num(r.RefundDiamonds),
			num(r.NetDiamonds),
		})
	}
	w.Flush()
	if err := w.Error(); err != nil {
		return nil, err
	}
	name := string(sel.from) + "_" + string(sel.to) + ".csv"
	return &csvOut{
		ContentType: "text/csv; charset=utf-8",
		// filename 给不认识 filename* 的客户端（只有 ASCII），filename* 是带中文的名字（RFC 6266）。
		ContentDisposition: `attachment; filename="flow_` + name + `"; filename*=UTF-8''` + url.PathEscape("流水_"+name),
		Body:               buf.Bytes(),
	}, nil
}
