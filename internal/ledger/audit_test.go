package ledger

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"testing"

	"arris/internal/db"
)

// auditRecorder 当作审计回调：记下每次调用（详情转成 JSON），确认是在事务里调用的，可以让它返回错误。
type auditRecorder struct {
	t     *testing.T
	calls []string // "动作|对象|详情"
	fail  error
}

func (r *auditRecorder) hook(_ context.Context, q db.Querier, action, target string, detail any) error {
	r.t.Helper()
	if _, ok := q.(*sql.Tx); !ok {
		r.t.Errorf("%s：审计回调应在修改的事务里调用，拿到的是 %T", action, q)
	}
	raw, err := json.Marshal(detail)
	if err != nil {
		r.t.Fatal(err)
	}
	r.calls = append(r.calls, action+"|"+target+"|"+string(raw))
	return r.fail
}

// want 断言恰好调用了一次。
func (r *auditRecorder) want(call string) {
	r.t.Helper()
	calls := r.calls
	r.calls = nil
	if len(calls) != 1 || calls[0] != call {
		r.t.Fatalf("审计调用 = %v\nwant 一次 %s", calls, call)
	}
}

func (r *auditRecorder) wantNone(what string) {
	r.t.Helper()
	if len(r.calls) != 0 {
		r.t.Fatalf("%s不该记审计：%v", what, r.calls)
	}
}

var errAuditDown = errors.New("审计写不进去")

// ids 把 "{账号 1}"、"{甲}"、"{period}" 这样的占位换成 world 里的 ID。
func (w *world) ids(s string) string {
	var pairs []string
	for name, id := range w.account {
		pairs = append(pairs, "{"+name+"}", strconv.FormatInt(id, 10))
	}
	for name, id := range w.member {
		pairs = append(pairs, "{"+name+"}", strconv.FormatInt(id, 10))
	}
	pairs = append(pairs, "{period}", strconv.FormatInt(w.period.ID, 10))
	return strings.NewReplacer(pairs...).Replace(s)
}

func TestPeriodWritesAreAudited(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	rec := &auditRecorder{t: t}
	w.svc.Audit = rec.hook

	p, err := w.svc.CreatePeriod(ctx, 2026, 12, nil)
	if err != nil {
		t.Fatal(err)
	}
	rec.want(`income.period_created|2026-12|{"end_day":"2026-12-22","start_day":"2026-11-22"}`)
	if p.ID == 0 || p.Label() != "2026-12" || p.EndDay != "2026-12-22" {
		t.Fatalf("返回值不变：%+v", p)
	}

	// 录到账金额：记"账号 × 平台"、原来和现在的金额。
	w.setBank("账号 1", "pe", 663_432)
	rec.want(w.ids(`income.bank_amounts_set|{period}|{"account_id":{账号 1},"amount_fen":663432,"period":"2026-11","platform":"pe","previous_fen":null}`))
	w.setBank("账号 1", "pc", 136_224)
	rec.want(w.ids(`income.bank_amounts_set|{period}|{"account_id":{账号 1},"amount_fen":136224,"period":"2026-11","platform":"pc","previous_fen":null}`))

	// 计算：合计和各成员的应得（与 TestComponentOnBothPlatformsSharesOneSetOfRatios 的数字相同）。
	if _, err := w.svc.Calculate(ctx, w.period.ID, nil); err != nil {
		t.Fatal(err)
	}
	rec.want(w.ids(`income.calculated|{period}|{"company_fen":25740,"distributable_fen":773916,` +
		`"members":[{"earned_fen":309566,"member_id":{甲}},{"earned_fen":309567,"member_id":{乙}},{"earned_fen":154783,"member_id":{丙}}],` +
		`"period":"2026-11","rows":2}`))

	// 改已经算过的到账：按定格的数据重新分配，审计里有新的合计和各成员的应得；金额没变时什么都不记；
	// 清除到账金额记 null，并标出作废了已算好的分成。
	w.setBank("账号 1", "pc", 100_000)
	rec.want(w.ids(`income.bank_amounts_set|{period}|{"account_id":{账号 1},"amount_fen":100000,"company_fen":0,"distributable_fen":100000,` +
		`"members":[{"earned_fen":40000,"member_id":{甲}},{"earned_fen":40000,"member_id":{乙}},{"earned_fen":20000,"member_id":{丙}}],` +
		`"period":"2026-11","platform":"pc","previous_fen":136224,"redistributed":true}`))
	w.setBank("账号 1", "pc", 100_000)
	rec.wantNone("金额没变")
	if err := w.svc.SetBankAmount(ctx, w.period.ID, w.account["账号 1"], "pc", nil, nil); err != nil {
		t.Fatal(err)
	}
	rec.want(w.ids(`income.bank_amounts_set|{period}|{"account_id":{账号 1},"amount_fen":null,"calculation_cleared":true,"period":"2026-11","platform":"pc","previous_fen":100000}`))

	if err := w.svc.SetNotes(ctx, w.period.ID, "账号 3 下月补录"); err != nil {
		t.Fatal(err)
	}
	rec.want(w.ids(`income.period_notes_set|{period}|{"notes":"账号 3 下月补录","period":"2026-11"}`))
	// 备注和现在的一样：不写、不记审计（不存在的结算期照样 404，见下）。
	if err := w.svc.SetNotes(ctx, w.period.ID, "账号 3 下月补录"); err != nil {
		t.Fatal(err)
	}
	rec.wantNone("备注没变")
	if got, _ := w.svc.GetPeriod(ctx, w.period.ID); got.Notes != "账号 3 下月补录" {
		t.Fatalf("备注：%q", got.Notes)
	}
	if err := w.svc.SetNotes(ctx, w.period.ID, ""); err != nil {
		t.Fatal(err)
	}
	rec.want(w.ids(`income.period_notes_set|{period}|{"notes":"","period":"2026-11"}`))
	if err := w.svc.SetNotes(ctx, w.period.ID, ""); err != nil { // 本来就没有备注
		t.Fatal(err)
	}
	rec.wantNone("备注本来就是空的")
	if err := w.svc.SetNotes(ctx, w.period.ID, "账号 3 下月补录"); err != nil {
		t.Fatal(err)
	}
	rec.want(w.ids(`income.period_notes_set|{period}|{"notes":"账号 3 下月补录","period":"2026-11"}`))

	// 被拒绝的、只读的都不调用。
	if _, err := w.svc.CreatePeriod(ctx, 2026, 12, nil); err == nil {
		t.Fatal("重复的结算期")
	}
	if err := w.svc.SetBankAmount(ctx, 404, w.account["账号 1"], "pe", p64(1), nil); err == nil {
		t.Fatal("结算期不存在")
	}
	if err := w.svc.SetNotes(ctx, 404, "x"); err == nil {
		t.Fatal("结算期不存在")
	}
	if _, err := w.svc.Calculate(ctx, p.ID, nil); err == nil {
		t.Fatal("没录到账金额")
	}
	if _, err := w.svc.Detail(ctx, w.period.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := w.svc.Balances(ctx, 0); err != nil {
		t.Fatal(err)
	}
	rec.wantNone("被拒绝的修改和查询")
}

func TestPeriodWritesRollBackWhenAuditFails(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	w.setBank("账号 1", "pc", 136_224)
	if _, err := w.svc.Calculate(ctx, w.period.ID, nil); err != nil {
		t.Fatal(err)
	}
	before := w.detail()
	rec := &auditRecorder{t: t, fail: errAuditDown}
	w.svc.Audit = rec.hook

	if _, err := w.svc.CreatePeriod(ctx, 2027, 1, nil); !errors.Is(err, errAuditDown) {
		t.Fatalf("回调的错误应原样返回：%v", err)
	}
	if n := countRows(t, w.conn, `SELECT COUNT(*) FROM periods`); n != 1 {
		t.Fatalf("审计失败时不该建出结算期：%d", n)
	}
	if err := w.svc.SetBankAmount(ctx, w.period.ID, w.account["账号 1"], "pc", p64(1), nil); !errors.Is(err, errAuditDown) {
		t.Fatalf("%v", err)
	}
	w.setBankDirect(t, "账号 2", "pe", 528_561) // 不经回调，给下面的计算一行新的到账
	if _, err := w.svc.Calculate(ctx, w.period.ID, nil); !errors.Is(err, errAuditDown) {
		t.Fatalf("%v", err)
	}
	if err := w.svc.SetNotes(ctx, w.period.ID, "改了"); !errors.Is(err, errAuditDown) {
		t.Fatalf("%v", err)
	}
	after := w.detail()
	pcBefore, pcAfter := w.row(before, "账号 1", "pc"), w.row(after, "账号 1", "pc")
	if *pcAfter.BankAmountFen != 136_224 || !pcAfter.Calculated() || *pcAfter.DistributableFen != *pcBefore.DistributableFen {
		t.Fatalf("审计失败时到账和已算好的分成不该被动：%+v", pcAfter)
	}
	if a2 := w.row(after, "账号 2", "pe"); a2.Calculated() {
		t.Fatalf("审计失败时计算应回滚：%+v", a2)
	}
	if after.Period.Notes != "" || len(after.MemberShares) != len(before.MemberShares) {
		t.Fatalf("备注和应得不该变：%+v", after)
	}
}

// setBankDirect 不经过服务（也就不经过审计回调）直接录一笔到账，给回滚测试准备数据。
func (w *world) setBankDirect(t *testing.T, account, platform string, fen int64) {
	t.Helper()
	if _, err := w.conn.Exec(`INSERT INTO period_accounts (period_id, account_id, platform, bank_amount_fen) VALUES (?, ?, ?, ?)`,
		w.period.ID, w.account[account], platform, fen); err != nil {
		t.Fatal(err)
	}
}

func countRows(t *testing.T, conn *sql.DB, query string, args ...any) int {
	t.Helper()
	var n int
	if err := conn.QueryRow(query, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestPaymentWritesAreAudited(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	rec := &auditRecorder{t: t}
	w.svc.Audit = rec.hook

	p, err := w.svc.CreatePayment(ctx, PaymentInput{MemberID: w.member["甲"], AmountFen: 10_000, PostTaxFen: p64(9_000),
		PaymentDate: "2026-11-25", Notes: " 十一月 "}, nil)
	if err != nil {
		t.Fatal(err)
	}
	id := strconv.FormatInt(p.ID, 10)
	rec.want(w.ids(`payments.created|甲|{"amount_fen":10000,"id":` + id + `,"member_id":{甲},"payment_date":"2026-11-25","post_tax_fen":9000}`))
	if p.MemberName != "甲" || p.Notes != "十一月" {
		t.Fatalf("返回值不变：%+v", p)
	}

	deleted, err := w.svc.DeletePayment(ctx, p.ID)
	if err != nil || deleted.AmountFen != 10_000 {
		t.Fatalf("%+v, %v", deleted, err)
	}
	rec.want(w.ids(`payments.deleted|甲|{"amount_fen":10000,"id":` + id + `,"member_id":{甲},"notes":"十一月","payment_date":"2026-11-25","post_tax_fen":9000}`))

	// 被拒绝的不调用。
	if _, err := w.svc.CreatePayment(ctx, PaymentInput{MemberID: 404, AmountFen: 1, PaymentDate: "2026-11-25"}, nil); err == nil {
		t.Fatal("成员不存在")
	}
	if _, err := w.svc.DeletePayment(ctx, p.ID); err == nil {
		t.Fatal("重复删除")
	}
	if _, _, err := w.svc.ListPayments(ctx, PaymentFilter{}); err != nil {
		t.Fatal(err)
	}
	rec.wantNone("被拒绝的修改和查询")

	// 回调出错：回滚。
	kept, err := w.svc.CreatePayment(ctx, PaymentInput{MemberID: w.member["乙"], AmountFen: 500, PaymentDate: "2026-12-01"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	rec.calls = nil
	rec.fail = errAuditDown
	if _, err := w.svc.CreatePayment(ctx, PaymentInput{MemberID: w.member["乙"], AmountFen: 700, PaymentDate: "2026-12-02"}, nil); !errors.Is(err, errAuditDown) {
		t.Fatalf("%v", err)
	}
	if _, err := w.svc.DeletePayment(ctx, kept.ID); !errors.Is(err, errAuditDown) {
		t.Fatalf("%v", err)
	}
	list, total, err := w.svc.ListPayments(ctx, PaymentFilter{})
	if err != nil || total != 1 || list[0].ID != kept.ID {
		t.Fatalf("审计失败时打款记录不该变：%+v, %v", list, err)
	}
}
