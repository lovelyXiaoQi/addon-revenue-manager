package statements

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"arris/internal/flow"
	"arris/internal/netease"
)

// 读结算单的超时从轮到网易账号起算（flow.WithCallTimeout，账号管理器排队时调 flow.EnterQueue）：排队超过上限算账号正忙，不记
// 失败、不退避；轮到以后到了超时照旧按"读取超时"记。Fetch 学账号管理器：先排队，再发。真时间。
func TestRefreshBusyIsNotAFailure(t *testing.T) {
	e := newEnv(t)
	queueFor := time.Duration(0)
	e.s.Fetch = func(ctx context.Context, accountID int64, platform string, withPay bool) (*netease.StatementList, error) {
		leave := flow.EnterQueue(ctx)
		select {
		case <-ctx.Done(): // 一直没轮到
			leave()
			return nil, fmt.Errorf("%w：排队等这个账号超过了上限", flow.ErrAccountBusy)
		case <-time.After(queueFor):
		}
		leave()
		<-ctx.Done() // 轮到了，网易一直不回
		return nil, ctx.Err()
	}

	// 排队超过上限：不记失败，还是到期的（下一轮再来）。
	queueFor = time.Hour
	ctx, cancel := flow.WithCallLimits(e.ctx, time.Minute, 30*time.Millisecond)
	defer cancel()
	if err := e.s.RefreshStatements(ctx, 1); !errors.Is(err, flow.ErrAccountBusy) {
		t.Fatalf("%v", err)
	}
	if states, err := ReadStatesIn(e.ctx, e.conn); err != nil || len(states) != 0 {
		t.Fatalf("正忙不记失败：%+v %v", states, err)
	}
	if !e.due(1) {
		t.Fatal("正忙以后照旧到期")
	}

	// 排了 100 毫秒、超时 50 毫秒：排队不算，轮到以后 50 毫秒按"读取超时"记。
	queueFor = 100 * time.Millisecond
	ctx2, cancel2 := flow.WithCallLimits(e.ctx, 50*time.Millisecond, time.Minute)
	defer cancel2()
	start := time.Now()
	if err := e.s.RefreshStatements(ctx2, 1); !errors.Is(err, context.DeadlineExceeded) || time.Since(start) < 140*time.Millisecond {
		t.Fatalf("%v（%v）", err, time.Since(start))
	}
	if states, _ := ReadStatesIn(e.ctx, e.conn); len(states) == 0 || states[0].Failures != 1 || states[0].LastError != "读取超时" {
		t.Fatalf("%+v", states)
	}
}
