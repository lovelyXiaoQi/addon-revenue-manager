package arrismcp

import (
	"context"
	"errors"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"arris/internal/client"
	"arris/internal/localpack"
)

// 查流水（b121）：flow_daily、flow_components，只读。令牌要带"查询流水"（income.read）的范围；没有时工具照常登记，调用时回清楚的
// 错误（同命令行的说法）。是订单数与钻石数，不是钱。
//
// b124：flow_daily 一次最多 flowDailyMaxDays 天（回答要压在 MaxAnswerBytes 以内），全是 0 的日子不逐天列、只给个数（zero_days）；
// flow_components 与命令行仍是 client.FlowMaxDays（366）天。

type flowIn struct {
	From        string `json:"from,omitempty" jsonschema:"开始日期（北京日期 YYYY-MM-DD，含）；和 to 一起给"`
	To          string `json:"to,omitempty" jsonschema:"结束日期（北京日期，含）；和 from 一起给。flow_daily 最多跨 92 天，flow_components 最多 366 天"`
	Days        int    `json:"days,omitempty" jsonschema:"到今天为止的 N 天（和 from / to 二选一；flow_daily 最多 92，flow_components 最多 366）；都不给是最近 7 天"`
	ComponentID int64  `json:"component_id,omitempty" jsonschema:"只看这个组件（平台的组件编号，flow_components 的 component_id）；flow_components 不接这个参数"`
	Platform    string `json:"platform,omitempty" jsonschema:"pe 只看手机版，pc 只看电脑版；不给是两个平台合计"`
	AccountID   int64  `json:"account_id,omitempty" jsonschema:"只看这个网易账号下的组件（flow_components 的 account_id）"`
}

const flowNote = "这是订单数与钻石数，不是钱：不要换算成收入、分成或到账；结算、到账、打款请用户在平台网页上看。"

// flowDailyNote 是 flow_daily 回答里的说明：多说一句全 0 的日子折起来了。
const flowDailyNote = "days 只列有订单或退款的日子；zero_days 是这段时间里全是 0 的天数，不逐天列。" + flowNote

// flowDailyMaxDays 是 flow_daily 一次最多查几天：92 天逐天列也压得进 MaxAnswerBytes（每天一百多字节）。
const flowDailyMaxDays = 92

const flowDailyTooLong = "flow_daily 一次最多 92 天：分段查，或用 flow_components 看这段时间的合计"

// flowNow 是"今天"（测试换掉）。
var flowNow = time.Now

// flowQuery 把参数换成查询条件；maxDays 是这个工具一次最多查几天。
func (s *Service) flowQuery(in flowIn, maxDays int) (client.FlowQuery, error) {
	from, to, err := client.FlowRangeWithin(in.From, in.To, in.Days, maxDays, flowNow())
	if err != nil {
		return client.FlowQuery{}, err
	}
	if in.Platform != "" && in.Platform != "pe" && in.Platform != "pc" {
		return client.FlowQuery{}, errors.New("platform 是 pe 或 pc，不给是两个平台合计")
	}
	return client.FlowQuery{From: from, To: to, ComponentID: in.ComponentID, Platform: in.Platform, AccountID: in.AccountID}, nil
}

func isZeroDay(d client.FlowDay) bool { return d.FlowTotals == client.FlowTotals{} }

func (s *Service) registerFlow(srv *mcp.Server) {
	need := "令牌要带『查询流水』的范围（没有时会说怎么办），看得到的组件和用户在平台网页上看到的一样。" + flowNote
	tool(srv, "flow_daily", "每天的流水", "某段时间每天的订单数、退款单数、总钻石、退款钻石、净钻石，可以只看一个组件、一个平台、一个网易账号。"+
		"一次最多 92 天（更长的分段查，或用 flow_components 看合计）；全是 0 的日子不逐天列，只给天数 zero_days。"+need,
		true, false, nil, func(ctx context.Context, _ *mcp.CallToolRequest, in flowIn) (*mcp.CallToolResult, any, error) {
			q, err := s.flowQuery(in, flowDailyMaxDays)
			if errors.Is(err, client.ErrFlowSpan) {
				return nil, nil, errors.New(flowDailyTooLong)
			}
			if err != nil {
				return nil, nil, err
			}
			c, err := s.client()
			if err != nil {
				return nil, nil, err
			}
			days, err := c.FlowDaily(ctx, q)
			if err != nil {
				return nil, nil, err
			}
			var total client.FlowTotals
			listed, zero := make([]client.FlowDay, 0, len(days)), 0
			for _, d := range days {
				total.Add(d.FlowTotals)
				if isZeroDay(d) {
					zero++
					continue
				}
				listed = append(listed, d)
			}
			out := struct {
				client.FlowQuery
				Days     []client.FlowDay  `json:"days"`
				ZeroDays int               `json:"zero_days"`
				Total    client.FlowTotals `json:"total"`
				Note     string            `json:"note"`
			}{q, listed, zero, total, flowDailyNote}
			v, err := fit(&out, nil)
			return nil, v, err
		})
	tool(srv, "flow_components", "各组件的流水", "某段时间每个看得到的组件的订单数与钻石数（各平台分列加合计，按净钻石从多到少；作品编号只给后 4 位），一次最多 366 天。"+need,
		true, false, nil, func(ctx context.Context, _ *mcp.CallToolRequest, in flowIn) (*mcp.CallToolResult, any, error) {
			if in.ComponentID != 0 {
				return nil, nil, errors.New("flow_components 不按组件筛：要看一个组件每天的，用 flow_daily 的 component_id")
			}
			q, err := s.flowQuery(in, client.FlowMaxDays)
			if err != nil {
				return nil, nil, err
			}
			c, err := s.client()
			if err != nil {
				return nil, nil, err
			}
			list, err := c.FlowComponents(ctx, q)
			if err != nil {
				return nil, nil, err
			}
			var total client.FlowTotals
			for i := range list {
				list[i].ItemID = localpack.MaskItemID(list[i].ItemID)
				total.Add(list[i].Totals)
			}
			out := struct {
				client.FlowQuery
				Components []client.FlowComponent `json:"components"`
				Total      client.FlowTotals      `json:"total"`
				Count      int                    `json:"components_total,omitempty"`
				Truncated  bool                   `json:"components_truncated,omitempty"`
				Note       string                 `json:"note"`
			}{FlowQuery: q, Components: list, Total: total, Note: flowNote}
			v, err := fit(&out, func() bool { return truncate(&out.Components, &out.Count, &out.Truncated) })
			return nil, v, err
		})
}
