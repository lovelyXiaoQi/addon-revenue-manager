package netease

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strings"
	"time"

	"arris/internal/bjtime"
)

// 订单里的取值。只有付费钻石订单算流水；退款中的和已退款的一样算退款。
const (
	PointTypePaid       = "付费钻石"
	RefundStatusDone    = "已退款"
	RefundStatusPending = "退款中"
)

// Orders 是一个作品一段时间内的订单。
type Orders struct {
	Count int64 // 网易说的订单总数；CountKnown 为假时是 0，没有意义
	// CountKnown：网易给了总数，并且是不小于 0 的整数。没给、给的不是整数、是负数时为假——那样既看不出列表被截断了没有，
	// 也分不清"确实没有订单"和"不知道有没有"，调用方不能把这次的结果当成完整的。
	CountKnown    bool
	TotalDiamonds int64
	TotalPoints   int64
	Orders        []Order
}

// Truncated 报告网易是否截断了订单列表（拿到的条数少于 Count）。截断时按天的汇总会少算，
// 调用方应把时间段拆小重拉。总数不明（CountKnown 为假）时它说明不了什么，调用方要先看 CountKnown。
func (o *Orders) Truncated() bool { return int64(len(o.Orders)) < o.Count }

// Order 是一条订单里用得上的部分。买家 ID 不保存；订单号只在一次拉取里用来去重、核对条数，不存库。
type Order struct {
	OrderID      string    // 订单号（回复里的 app_orderid，字符串或数字的原文）；没有时为空串
	ShipTime     time.Time // 发货时间；ShipTimeOK 为假时无意义
	ShipTimeOK   bool
	ShipTimeRaw  string // 网易给的原文
	Point        int64  // 钻石数
	PointType    string // 只有“付费钻石”算流水
	RefundStatus string
}

// Paid 报告这是不是付费钻石订单。
func (o Order) Paid() bool { return o.PointType == PointTypePaid }

// Refunded 报告这笔订单是否已退款或正在退款。
func (o Order) Refunded() bool {
	return o.RefundStatus == RefundStatusDone || o.RefundStatus == RefundStatusPending
}

type wireOrder struct {
	OrderID      flex `json:"app_orderid"`
	Point        flex `json:"point"`
	PointType    flex `json:"point_type"`
	RefundStatus flex `json:"refund_status"`
	ShipTime     flex `json:"ship_time"`
}

// decodeOrders 解析订单接口的 data。
//
// 检查：每条订单都要有 point_type，付费订单还要有 refund_status（可以是 null）和整数的 point——
// 缺了或不对就整批报错，宁可这次拉取失败，也不能把流水悄悄少算。其余字段宽松。总数（count）不合用时照样解析，
// 由 CountKnown 告诉调用方（诊断工具也用这个函数，要能看到这样的回复长什么样）。
func decodeOrders(data json.RawMessage) (*Orders, error) {
	var d struct {
		Count         flex            `json:"count"`
		TotalDiamonds flex            `json:"total_diamonds"`
		TotalPoints   flex            `json:"total_points"`
		Orders        json.RawMessage `json:"orders"`
	}
	if !isJSONObject(data) || json.Unmarshal(data, &d) != nil {
		return nil, formatError("订单列表")
	}
	out := &Orders{
		TotalDiamonds: d.TotalDiamonds.intOr0(),
		TotalPoints:   d.TotalPoints.intOr0(),
		Orders:        []Order{},
	}
	if n, ok := d.Count.integer(); ok && n >= 0 {
		out.Count, out.CountKnown = n, true
	}
	if isJSONNull(d.Orders) {
		if out.CountKnown && out.Count == 0 {
			return out, nil
		}
		return nil, formatError("订单列表")
	}
	var list []wireOrder
	if err := json.Unmarshal(d.Orders, &list); err != nil {
		return nil, formatError("订单列表")
	}
	for i, w := range list {
		o, problem := w.order()
		if problem != "" {
			return nil, &APIError{HTTPStatus: http.StatusOK, Message: fmt.Sprintf("网易返回的第 %d 条订单%s", i+1, problem)}
		}
		out.Orders = append(out.Orders, o)
	}
	return out, nil
}

// RawOrders 是订单接口回复的原样（ItemOrdersRaw）：网易说的总数，和每一条订单的原文（键 → JSON 原文，一个键都不少）。
// 里面有订单号、买家编号这些原文：调用方不能把它们原样写进日志、报告。
type RawOrders struct {
	Count      int64 // 网易说的订单总数；CountKnown 为假时是 0
	CountKnown bool  // 同 Orders.CountKnown
	// TotalDiamonds、TotalPoints 是回复里 total_diamonds、total_points 的原文；回复里没有这个字段时为 nil。
	TotalDiamonds, TotalPoints json.RawMessage
	Rows                       []map[string]json.RawMessage
}

// decodeRawOrders 解析订单接口的 data，每一条订单不转换、原样留着。总数的规矩同 decodeOrders。
func decodeRawOrders(data json.RawMessage) (*RawOrders, error) {
	var d struct {
		Count         flex            `json:"count"`
		TotalDiamonds json.RawMessage `json:"total_diamonds"`
		TotalPoints   json.RawMessage `json:"total_points"`
		Orders        json.RawMessage `json:"orders"`
	}
	if !isJSONObject(data) || json.Unmarshal(data, &d) != nil {
		return nil, formatError("订单列表")
	}
	out := &RawOrders{Rows: []map[string]json.RawMessage{}, TotalDiamonds: d.TotalDiamonds, TotalPoints: d.TotalPoints}
	if n, ok := d.Count.integer(); ok && n >= 0 {
		out.Count, out.CountKnown = n, true
	}
	if isJSONNull(d.Orders) {
		if out.CountKnown && out.Count == 0 {
			return out, nil
		}
		return nil, formatError("订单列表")
	}
	var rows []json.RawMessage
	if err := json.Unmarshal(d.Orders, &rows); err != nil {
		return nil, formatError("订单列表")
	}
	for _, raw := range rows {
		if !isJSONObject(raw) {
			return nil, formatError("订单列表")
		}
		var row map[string]json.RawMessage
		if err := json.Unmarshal(raw, &row); err != nil {
			return nil, formatError("订单列表")
		}
		out.Rows = append(out.Rows, row)
	}
	return out, nil
}

// order 转换一条订单；problem 非空时说明哪里不对。
func (w wireOrder) order() (o Order, problem string) {
	if !w.PointType.present() {
		return o, "缺少 point_type"
	}
	id, _ := w.OrderID.scalar()
	o = Order{OrderID: strings.TrimSpace(id), PointType: w.PointType.str(), RefundStatus: w.RefundStatus.str(),
		ShipTimeRaw: w.ShipTime.str()}
	o.ShipTime, o.ShipTimeOK = parseShipTime(o.ShipTimeRaw)
	if !o.Paid() {
		o.Point = w.Point.intOr0() // 不算流水，只是展示
		return o, ""
	}
	if !w.RefundStatus.present() {
		return o, "缺少 refund_status"
	}
	point, ok := w.Point.integer()
	if !ok {
		return o, "的 point 不是整数"
	}
	o.Point = point
	return o, ""
}

// parseShipTime 解析发货时间，认这些写法：
// 日期和时间之间用 T 或空格，可带小数秒，时区写 Z、+08:00、+0800、+08 或不写（不写按北京时间），也可以只有日期。
func parseShipTime(s string) (time.Time, bool) {
	s = strings.TrimSpace(s)
	if len(s) > 10 && s[10] == ' ' {
		s = s[:10] + "T" + s[11:]
	}
	// 秒后面的小数，time.Parse 在布局里没写时也接受。
	for _, layout := range []string{
		"2006-01-02T15:04:05Z07:00",
		"2006-01-02T15:04:05Z0700",
		"2006-01-02T15:04:05Z07",
		"2006-01-02T15:04:05",
		"2006-01-02T15:04Z07:00",
		"2006-01-02T15:04Z0700",
		"2006-01-02T15:04Z07",
		"2006-01-02T15:04",
		"2006-01-02",
	} {
		if t, err := time.ParseInLocation(layout, s, bjtime.Zone); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

// DayTotals 是一天里付费钻石订单的汇总。字段和顺序与 flow.Totals 完全相同，可以直接类型转换。
// Gross 含退款，Net = Gross − Refund。
type DayTotals struct {
	OrderCount     int64
	RefundCount    int64
	GrossDiamonds  int64
	RefundDiamonds int64
	NetDiamonds    int64
}

func (t *DayTotals) add(o Order) {
	t.OrderCount++
	t.GrossDiamonds += o.Point
	if o.Refunded() {
		t.RefundCount++
		t.RefundDiamonds += o.Point
	} else {
		t.NetDiamonds += o.Point
	}
}

// MaxOrderPoint 是一笔付费订单的钻石数上限（10^12，远超任何真实价格）：超过的、负数的，当成网易给的数据有问题，
// 整次不要（见 AggregateDailyChecked）。
const MaxOrderPoint int64 = 1_000_000_000_000

// AggregateDaily 按天汇总：只算付费钻石订单，按发货时间所在的北京日期归日。
// 发货时间解析不了的订单不进日表，单独计入 undated（算进总数、不进日表）。
// 不检查数值；拉取流水用 AggregateDailyChecked。
func AggregateDaily(orders []Order) (byDay map[bjtime.Day]DayTotals, undated DayTotals) {
	byDay = make(map[bjtime.Day]DayTotals)
	for _, o := range orders {
		if !o.Paid() {
			continue
		}
		if !o.ShipTimeOK {
			undated.add(o)
			continue
		}
		day := bjtime.Of(o.ShipTime)
		t := byDay[day]
		t.add(o)
		byDay[day] = t
	}
	return byDay, undated
}

// AggregateDailyChecked 同 AggregateDaily，先检查数值：付费订单的钻石数是负数或超过 MaxOrderPoint、某天（或 undated）的
// 合计超出 int64 时返回错误，结果作废。
func AggregateDailyChecked(orders []Order) (byDay map[bjtime.Day]DayTotals, undated DayTotals, err error) {
	byDay = make(map[bjtime.Day]DayTotals)
	for _, o := range orders {
		if !o.Paid() {
			continue
		}
		if o.Point < 0 || o.Point > MaxOrderPoint {
			return nil, DayTotals{}, fmt.Errorf("有一笔付费订单的钻石数是 %d", o.Point)
		}
		if !o.ShipTimeOK {
			if !undated.addChecked(o) {
				return nil, DayTotals{}, errors.New("付费订单的钻石合计超出范围")
			}
			continue
		}
		day := bjtime.Of(o.ShipTime)
		t := byDay[day]
		if !t.addChecked(o) {
			return nil, DayTotals{}, fmt.Errorf("%s 的付费订单钻石合计超出范围", day)
		}
		byDay[day] = t
	}
	return byDay, undated, nil
}

// addChecked 同 add，加越界时返回假（t 可能已经改了一部分，调用方整个作废）。
func (t *DayTotals) addChecked(o Order) bool {
	sum := func(a, b int64) (int64, bool) {
		if b > 0 && a > math.MaxInt64-b {
			return 0, false
		}
		return a + b, true
	}
	var ok bool
	if t.GrossDiamonds, ok = sum(t.GrossDiamonds, o.Point); !ok {
		return false
	}
	if o.Refunded() {
		t.RefundDiamonds, ok = sum(t.RefundDiamonds, o.Point)
		t.RefundCount++
	} else {
		t.NetDiamonds, ok = sum(t.NetDiamonds, o.Point)
	}
	t.OrderCount++
	return ok
}
