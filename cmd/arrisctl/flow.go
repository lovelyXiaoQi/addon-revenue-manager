package main

import (
	"context"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"arris/internal/client"
)

// 查流水（b121）：arrisctl flow daily / components。令牌要带"查询流水"（income.read）的范围，本人此刻要有看流水的权限；看得到的
// 组件同本人在平台网页上看到的。是订单数与钻石数，不是钱：结算、到账、打款在平台网页上看。

type flowArgs struct {
	from, to  string
	days      int
	component int64
	platform  string // 空：两个平台合计
	account   string // 名字或编号
}

// flowResult 是 --json 的回答：这次查的条件，加上平台给的列表（原样）。
type flowResult struct {
	From        string                 `json:"from"`
	To          string                 `json:"to"`
	Platform    string                 `json:"platform,omitempty"`
	ComponentID int64                  `json:"component_id,omitempty"`
	AccountID   int64                  `json:"account_id,omitempty"`
	Days        []client.FlowDay       `json:"days,omitempty"`
	Components  []client.FlowComponent `json:"components,omitempty"`
	Total       client.FlowTotals      `json:"total"`
}

func (a *app) today() time.Time {
	if a.now != nil {
		return a.now()
	}
	return time.Now()
}

func (a *app) flow(ctx context.Context, what string, f flowArgs, out func(any, func()) int) int {
	from, to, err := client.FlowRange(f.from, f.to, f.days, a.today())
	if err != nil {
		return a.usage(err.Error())
	}
	if f.platform != "" && f.platform != "pe" && f.platform != "pc" {
		return a.usage("--platform 是 pe（手机版）或 pc（电脑版），不给是两个平台合计")
	}
	if what == "components" && f.component != 0 {
		return a.usage("flow components 不按组件筛（要看一个组件每天的，用 flow daily --component）")
	}
	c, err := a.client()
	if err != nil {
		return a.fail(err)
	}
	q := client.FlowQuery{From: from, To: to, ComponentID: f.component, Platform: f.platform}
	if q.AccountID, err = c.FlowAccountID(ctx, f.account, q); err != nil {
		return a.fail(err)
	}
	r := flowResult{From: from, To: to, Platform: f.platform, ComponentID: f.component, AccountID: q.AccountID}
	switch what {
	case "daily":
		if r.Days, err = c.FlowDaily(ctx, q); err != nil {
			return a.fail(err)
		}
		for _, d := range r.Days {
			r.Total.Add(d.FlowTotals)
		}
		return out(r, func() { printFlowDaily(a.stdout, r) })
	case "components":
		if r.Components, err = c.FlowComponents(ctx, q); err != nil {
			return a.fail(err)
		}
		for _, it := range r.Components {
			r.Total.Add(it.Totals)
		}
		return out(r, func() { printFlowComponents(a.stdout, r) })
	}
	return a.usage("flow 后面是 daily 或 components")
}

// flowCols 是数字那几列的表头（同平台页面、导出的叫法）。
var flowCols = []string{"订单数", "退款单数", "总钻石", "退款钻石", "净钻石"}

func flowNums(t client.FlowTotals) []string {
	return []string{strconv.FormatInt(t.OrderCount, 10), strconv.FormatInt(t.RefundCount, 10), strconv.FormatInt(t.GrossDiamonds, 10),
		strconv.FormatInt(t.RefundDiamonds, 10), strconv.FormatInt(t.NetDiamonds, 10)}
}

func flowTitle(w io.Writer, r flowResult) {
	scope := "两个平台合计"
	switch r.Platform {
	case "pe":
		scope = "手机版"
	case "pc":
		scope = "电脑版"
	}
	fmt.Fprintf(w, "%s 至 %s（北京日期）  %s  单位：订单数、钻石数（不是钱）\n", r.From, r.To, scope)
}

func printFlowDaily(w io.Writer, r flowResult) {
	flowTitle(w, r)
	rows := [][]string{}
	for _, d := range r.Days {
		rows = append(rows, append([]string{d.Day}, flowNums(d.FlowTotals)...))
	}
	rows = append(rows, append([]string{"合计"}, flowNums(r.Total)...))
	printTable(w, append([]string{"日期"}, flowCols...), rows, 1)
}

func printFlowComponents(w io.Writer, r flowResult) {
	flowTitle(w, r)
	if len(r.Components) == 0 {
		fmt.Fprintln(w, "（这段时间看得到的组件里没有流水）")
		return
	}
	rows := [][]string{}
	for _, it := range r.Components {
		name := it.Name
		if name == "" {
			name = "作品 " + it.ItemID
		}
		rows = append(rows, append([]string{strconv.FormatInt(it.ComponentID, 10), name, it.AccountLabel}, flowNums(it.Totals)...))
	}
	rows = append(rows, append([]string{"", "合计", ""}, flowNums(r.Total)...))
	printTable(w, append([]string{"组件编号", "组件", "网易账号"}, flowCols...), rows, 3)
}

// printTable 打一张按显示宽度对齐的表：前 numFrom 列靠左，之后的（数字）靠右。
func printTable(w io.Writer, header []string, rows [][]string, numFrom int) {
	widths := make([]int, len(header))
	for i, h := range header {
		widths[i] = displayWidth(h)
	}
	for _, row := range rows {
		for i, cell := range row {
			widths[i] = max(widths[i], displayWidth(cell))
		}
	}
	line := func(cells []string) {
		parts := make([]string, len(cells))
		for i, cell := range cells {
			if i >= numFrom {
				parts[i] = strings.Repeat(" ", widths[i]-displayWidth(cell)) + cell
			} else {
				parts[i] = padRight(cell, widths[i])
			}
		}
		fmt.Fprintln(w, strings.TrimRight(strings.Join(parts, "  "), " "))
	}
	line(header)
	for _, row := range rows {
		line(row)
	}
}
