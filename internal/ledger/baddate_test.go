package ledger

import (
	"context"
	"testing"
)

// execUnchecked 绕过检查约束写一行（模拟约束加上之前的老库、手工改库），在单独一个连接上做。
func (w *world) execUnchecked(query string, args ...any) {
	w.t.Helper()
	ctx := context.Background()
	c, err := w.conn.Conn(ctx)
	if err != nil {
		w.t.Fatal(err)
	}
	defer c.Close()
	if _, err := c.ExecContext(ctx, `PRAGMA ignore_check_constraints = ON`); err != nil {
		w.t.Fatal(err)
	}
	defer c.ExecContext(ctx, `PRAGMA ignore_check_constraints = OFF`)
	if _, err := c.ExecContext(ctx, query, args...); err != nil {
		w.t.Fatal(err)
	}
}

// 库里有格式不对的日期时：读出来要用它算日子的地方报错，不崩。（审阅报告 F5：修之前结余接口直接 panic。）
func TestMalformedStoredDatesReturnErrors(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	w.execUnchecked(`INSERT INTO payments (member_id, amount_fen, payment_date, created_at) VALUES (?, 1, '2026/12/1', 0)`, w.member["甲"])
	func() {
		defer func() {
			if r := recover(); r != nil {
				t.Fatalf("结余 panic：%v", r)
			}
		}()
		if _, err := w.svc.Balances(ctx, 0); err == nil {
			t.Fatal("打款日期格式不对应报错")
		}
	}()
	w.execUnchecked(`UPDATE periods SET end_day = '2026-11-31' WHERE id = ?`, w.period.ID)
	if _, err := w.svc.GetPeriod(ctx, w.period.ID); err == nil {
		t.Fatal("结算期日期格式不对应报错")
	}
	if _, err := w.svc.Detail(ctx, w.period.ID); err == nil {
		t.Fatal("详情应报错，不崩")
	}
}
