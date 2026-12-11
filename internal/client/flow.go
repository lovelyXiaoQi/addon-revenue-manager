package client

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// 查流水（b121）：GET /api/flow/daily、/api/flow/components（形状见 internal/api 的 routes_flow.go）。令牌要带 income.read（查询
// 流水），本人此刻要有 income.view.own 或 income.view.all；看得到的组件同本人在平台网页上看到的。只有订单数和钻石数，不是钱。

// 令牌范围的展示名（同 internal/iam 的 tokenScopes）：whoami 显示用；不认识的照原样。
var scopeLabels = map[string]string{"uploads.read": "查看提交", "uploads.write": "准备和提交上传", "income.read": "查询流水"}

// ScopeLabel 是范围的展示名加代号，如"查询流水（income.read）"。
func ScopeLabel(key string) string {
	if l, ok := scopeLabels[key]; ok {
		return l + "（" + key + "）"
	}
	return key
}

// FlowMaxDays 是一次最多查几天（含两端；同平台的 maxFlowDays）。
const FlowMaxDays = 366

// FlowDefaultDays 是不给日期时查最近几天（到今天，含）。
const FlowDefaultDays = 7

// FlowQuery 是两个流水接口的筛选条件。From、To 是北京日期 YYYY-MM-DD（含两端）。
type FlowQuery struct {
	From        string `json:"from"`
	To          string `json:"to"`
	ComponentID int64  `json:"component_id,omitempty"`
	Platform    string `json:"platform,omitempty"`
	AccountID   int64  `json:"account_id,omitempty"`
}

func (q FlowQuery) values() url.Values {
	v := url.Values{"from": {q.From}, "to": {q.To}}
	if q.ComponentID > 0 {
		v.Set("component_id", strconv.FormatInt(q.ComponentID, 10))
	}
	if q.Platform != "" {
		v.Set("platform", q.Platform)
	}
	if q.AccountID > 0 {
		v.Set("account_id", strconv.FormatInt(q.AccountID, 10))
	}
	return v
}

// beijing 是北京时间（不依赖本机的时区库）。
var beijing = time.FixedZone("CST", 8*3600)

// ErrFlowSpan 是日期跨度超了上限（errors.Is 认得出；说法里写着上限）：调用方可以换成自己的说法（MCP 的 flow_daily 就是）。
var ErrFlowSpan = errors.New("flow span too long")

type flowSpanError struct{ msg string }

func (e flowSpanError) Error() string        { return e.msg }
func (e flowSpanError) Is(target error) bool { return target == ErrFlowSpan }

// FlowRange 把命令行 / 工具的日期参数换成 [from, to]：from、to 都给（北京日期 YYYY-MM-DD，from 不晚于 to）；或者只给 days（到今天
// 为止的 N 天）；都不给是最近 FlowDefaultDays 天。跨度超过 FlowMaxDays 天在本地就报错，不发请求。now 是此刻。
func FlowRange(from, to string, days int, now time.Time) (string, string, error) {
	return FlowRangeWithin(from, to, days, FlowMaxDays, now)
}

// FlowRangeWithin 同 FlowRange，跨度上限是 maxDays（不超过 FlowMaxDays、不少于 FlowDefaultDays）；超了的错误 errors.Is ErrFlowSpan。
func FlowRangeWithin(from, to string, days, maxDays int, now time.Time) (string, string, error) {
	today := now.In(beijing).Format(time.DateOnly)
	switch {
	case days < 0:
		return "", "", errors.New("--days 要是正数")
	case days > 0 && (from != "" || to != ""):
		return "", "", errors.New("--days 和 --from / --to 只能给一种")
	case days == 0 && from == "" && to == "":
		days = FlowDefaultDays
	case days == 0 && (from == "" || to == ""):
		return "", "", errors.New("--from 和 --to 要一起给（北京日期 YYYY-MM-DD）")
	}
	if days > 0 {
		if days > maxDays {
			return "", "", flowSpanError{fmt.Sprintf("一次最多查 %d 天", maxDays)}
		}
		t, _ := time.ParseInLocation(time.DateOnly, today, beijing)
		return t.AddDate(0, 0, -(days - 1)).Format(time.DateOnly), today, nil
	}
	f, err1 := time.ParseInLocation(time.DateOnly, from, beijing)
	t, err2 := time.ParseInLocation(time.DateOnly, to, beijing)
	switch {
	case err1 != nil || err2 != nil:
		return "", "", errors.New("日期写成北京日期 YYYY-MM-DD，如 2026-12-01")
	case f.After(t):
		return "", "", errors.New("开始日期不能晚于结束日期")
	case int(t.Sub(f).Hours()/24)+1 > maxDays:
		return "", "", flowSpanError{fmt.Sprintf("日期范围不能超过 %d 天", maxDays)}
	}
	return from, to, nil
}

// FlowTotals 是一段时间内付费钻石订单的汇总。
type FlowTotals struct {
	OrderCount     int64 `json:"order_count"`
	RefundCount    int64 `json:"refund_count"`
	GrossDiamonds  int64 `json:"gross_diamonds"`
	RefundDiamonds int64 `json:"refund_diamonds"`
	NetDiamonds    int64 `json:"net_diamonds"`
}

// Add 累加（合计行用）。
func (t *FlowTotals) Add(o FlowTotals) {
	t.OrderCount += o.OrderCount
	t.RefundCount += o.RefundCount
	t.GrossDiamonds += o.GrossDiamonds
	t.RefundDiamonds += o.RefundDiamonds
	t.NetDiamonds += o.NetDiamonds
}

// FlowDay 是按天的一天。
type FlowDay struct {
	Day string `json:"day"`
	FlowTotals
}

// FlowPlatform 是一个组件在一个平台上的合计。
type FlowPlatform struct {
	Platform string     `json:"platform"`
	Totals   FlowTotals `json:"totals"`
}

// FlowComponent 是按组件的一项。
type FlowComponent struct {
	ComponentID  int64          `json:"component_id"`
	Name         string         `json:"name"`
	ItemID       string         `json:"item_id"`
	AccountID    int64          `json:"account_id"`
	AccountLabel string         `json:"account_label"`
	Platforms    []FlowPlatform `json:"platforms"`
	Totals       FlowTotals     `json:"totals"`
}

// FlowDaily 是 GET /api/flow/daily：[from, to] 每天一项（没有数据的日子是 0）。
func (c *Client) FlowDaily(ctx context.Context, q FlowQuery) ([]FlowDay, error) {
	var out []FlowDay
	err := c.do(ctx, http.MethodGet, "/api/flow/daily", q.values(), nil, &out) // 先发再取 out（return 里先求值的 out 还是 nil）
	return out, flowError(err)
}

// FlowComponents 是 GET /api/flow/components：每个看得到的组件这段时间的合计，按净钻石从多到少。
func (c *Client) FlowComponents(ctx context.Context, q FlowQuery) ([]FlowComponent, error) {
	var out []FlowComponent
	err := c.do(ctx, http.MethodGet, "/api/flow/components", q.values(), nil, &out) // 先发再取 out（return 里先求值的 out 还是 nil）
	return out, flowError(err)
}

// 查流水被拒的两种说法（命令行和 MCP 工具共用）。
const (
	FlowNoScope      = "这个令牌没有『查询流水』的范围（token_not_allowed）：在平台的「设置 · 工具」里新建一个带这个范围的令牌，再 arrisctl login"
	FlowNoPermission = "你此刻没有查看流水的权限（forbidden：要 income.view.own 或 income.view.all）：请管理员在平台上给你开；令牌不用重建"
)

// FlowDenied 是查流水被拒（令牌没有这个范围，或者本人此刻没有权限）。Cause 是平台原来的错误。
type FlowDenied struct {
	Message string
	Cause   *APIError
}

func (e *FlowDenied) Error() string { return e.Message }

// flowError 把查流水的 403 换成说清是哪一种、怎么办的错误；别的原样。
func flowError(err error) error {
	var ae *APIError
	if !errors.As(err, &ae) || ae.Status != http.StatusForbidden {
		return err
	}
	switch ae.Code {
	case "token_not_allowed":
		return &FlowDenied{Message: FlowNoScope, Cause: ae}
	case "forbidden":
		return &FlowDenied{Message: FlowNoPermission, Cause: ae}
	}
	return err
}

// FlowAccountID 把 --account 换成账号编号：数字照用；名字从这段时间按组件的结果里认（看得到的组件所在的账号）。
func (c *Client) FlowAccountID(ctx context.Context, name string, q FlowQuery) (int64, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return 0, nil
	}
	if n, err := strconv.ParseInt(name, 10, 64); err == nil && n > 0 {
		return n, nil
	}
	q.AccountID, q.ComponentID = 0, 0
	list, err := c.FlowComponents(ctx, q)
	if err != nil {
		return 0, err
	}
	for _, it := range list {
		if it.AccountLabel == name {
			return it.AccountID, nil
		}
	}
	return 0, fmt.Errorf("这段时间看得到的组件里没有账号 %q 下的（写账号名或编号）", name)
}
