package ledger

import (
	"math"
	"net/http"
	"strings"

	"arris/internal/apperr"
	"arris/internal/flow"
)

// 钻石、金额都是 int64。单笔有上限（到账、打款不到 10 亿元；单个"组件 × 平台"一期的流水由 SQLite 的 SUM 求和，越界时
// SQLite 自己报错），但把很多笔加在一起的地方（一个"账号 × 平台"的全部作品、全部结算期、全部打款）没有：加越界了会悄悄
// 回绕成负数，算出来的分成就是错的。这些地方一律用下面的检查，越界就整笔拒绝（errOverflow），不落库、不给出数字。

// addInt64 返回 a + b；越界时 ok 为假。
func addInt64(a, b int64) (sum int64, ok bool) {
	if (b > 0 && a > math.MaxInt64-b) || (b < 0 && a < math.MinInt64-b) {
		return 0, false
	}
	return a + b, true
}

// subInt64 返回 a − b；越界时 ok 为假。
func subInt64(a, b int64) (diff int64, ok bool) {
	if (b < 0 && a > math.MaxInt64+b) || (b > 0 && a < math.MinInt64+b) {
		return 0, false
	}
	return a - b, true
}

// checkedSum 累加一串 int64，记下中途有没有越界（越界以后的值不再可信）。
type checkedSum struct {
	v    int64
	over bool
}

func (c *checkedSum) add(n int64) {
	if c.over {
		return
	}
	if v, ok := addInt64(c.v, n); ok {
		c.v = v
	} else {
		c.over = true
	}
}

// addTotals 是 flow.Totals.Add 的检查版：任何一项越界时 ok 为假。
func addTotals(a, b flow.Totals) (flow.Totals, bool) {
	var out flow.Totals
	var ok [5]bool
	out.OrderCount, ok[0] = addInt64(a.OrderCount, b.OrderCount)
	out.RefundCount, ok[1] = addInt64(a.RefundCount, b.RefundCount)
	out.GrossDiamonds, ok[2] = addInt64(a.GrossDiamonds, b.GrossDiamonds)
	out.RefundDiamonds, ok[3] = addInt64(a.RefundDiamonds, b.RefundDiamonds)
	out.NetDiamonds, ok[4] = addInt64(a.NetDiamonds, b.NetDiamonds)
	return out, ok == [5]bool{true, true, true, true, true}
}

// errOverflow：钻石或金额的合计超出了能记的范围（422 amount_overflow）。只有数据出了大错（单笔上亿亿）才会碰到。
func errOverflow() *apperr.Error {
	return apperr.New(http.StatusUnprocessableEntity, "amount_overflow", "钻石或金额的合计超出范围")
}

// ErrOverflow 是 422 amount_overflow（钻石或金额的合计超出范围），给别的包在自己累加越界时回答同一个错误。
func ErrOverflow() error { return errOverflow() }

// AddChecked 返回 a + b；越界时 ok 为假（别的包累加钻石、金额时用，越界回答 ErrOverflow）。
func AddChecked(a, b int64) (sum int64, ok bool) { return addInt64(a, b) }

// AddTotalsChecked 是 flow.Totals.Add 的检查版：任何一项越界时 ok 为假。
func AddTotalsChecked(a, b flow.Totals) (flow.Totals, bool) { return addTotals(a, b) }

// IsSQLOverflow 报告 err 是不是 SQLite 求和越界（SUM 超出 64 位整数时 SQLite 报 "integer overflow"）。
func IsSQLOverflow(err error) bool {
	return err != nil && strings.Contains(err.Error(), "integer overflow")
}

// mapSQLOverflow 把 SQLite 求和越界换成 422 amount_overflow；别的错误原样返回。
func mapSQLOverflow(err error) error {
	if _, ok := apperr.As(err); !ok && IsSQLOverflow(err) {
		return errOverflow()
	}
	return err
}
