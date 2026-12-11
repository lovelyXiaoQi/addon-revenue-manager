package ledger

import (
	"context"
	"testing"

	"arris/internal/catalog"
)

func (w *world) deactivate(name string) {
	w.t.Helper()
	off := false
	if _, err := w.cat.UpdateMember(context.Background(), w.member[name], catalog.MemberPatch{IsActive: &off}); err != nil {
		w.t.Fatal(err)
	}
}

func balanceOf(list []Balance, id int64) (Balance, bool) {
	for _, b := range list {
		if b.MemberID == id {
			return b, true
		}
	}
	return Balance{}, false
}

// 停用的成员不从账上消失：结余不为 0、或者还在某个组件今天生效的比例里的，照样在"全部成员"的结余里（标着停用），
// 列表的应得合计等于实际分出去的钱。（审阅报告 F4：修之前停用的成员整个不列，丙分到的 20,000 分不见了。）
func TestInactiveMembersStayOnTheBooks(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	w.deactivate("丙")                // 还在齿轮工坊的比例里，算完以后还欠着他钱
	w.setBank("账号 1", "pc", 100_000) // 甲 40,000、乙 40,000、丙 20,000
	res, err := w.svc.Calculate(ctx, w.period.ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	all, err := w.svc.Balances(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	var listed int64
	for _, b := range all {
		listed += b.EarnedFen
	}
	if listed != res.DistributableFen {
		t.Fatalf("列表里的应得合计 %d ≠ 分出去的 %d", listed, res.DistributableFen)
	}
	if b, ok := balanceOf(all, w.member["丙"]); !ok || b.IsActive || b.BalanceFen != 20_000 || !b.InCurrentShares {
		t.Fatalf("丙：%+v", b)
	}

	// 付清以后：结余为 0，但还在比例里，照样列出。
	if _, err := w.svc.CreatePayment(ctx, PaymentInput{MemberID: w.member["丙"], AmountFen: 20_000, PaymentDate: "2026-12-01"}, nil); err != nil {
		t.Fatal(err)
	}
	all, _ = w.svc.Balances(ctx, 0)
	if b, ok := balanceOf(all, w.member["丙"]); !ok || b.BalanceFen != 0 || !b.InCurrentShares {
		t.Fatalf("付清了但还在分成里：%+v", b)
	}

	// 停用、没有余额、也不在任何生效的比例里：不列。丁在田园厨房、星辉矿业、方块家具的比例里，先把这些比例都换掉。
	for _, c := range []string{"账号 2/田园厨房", "账号 3/星辉矿业", "账号 3/方块家具"} {
		if _, err := w.cat.SetShares(ctx, w.component[c], "2026-12-01", []catalog.ShareInput{{MemberID: w.member["甲"], RatioBps: 10000}}, "", nil); err != nil {
			t.Fatal(err)
		}
	}
	w.deactivate("丁")
	all, _ = w.svc.Balances(ctx, 0)
	if _, ok := balanceOf(all, w.member["丁"]); ok {
		t.Fatalf("丁不该列出：%+v", all)
	}
	if b, ok := balanceOf(all, w.member["甲"]); !ok || !b.IsActive || !b.InCurrentShares {
		t.Fatalf("甲：%+v", b)
	}
}
