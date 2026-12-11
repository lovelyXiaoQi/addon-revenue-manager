package ledger

// 跨版本对拍用的随机场景（扣除项评审 r6 的对拍）：同一份随机数据在两个版本上各算一遍，把定格的三张表逐列导出，比较输出文件逐字节
// 一致。没有扣除项时新版的结果要和加扣除项之前一分不差。这个文件只用两版都有的公开接口，可以原样拷进加扣除项之前那一版的 internal/ledger 下跑：
//
//	LEDGER_DUMP_OUT=输出文件 LEDGER_DUMP_SEEDS=种子个数 go test -run TestScenarioDump ./internal/ledger/
//
// 场景：3 个账号、每个 2–5 件作品（只有手机版、只有电脑版或两个平台都有）、5 个成员；fromYear-01 到 toYear-12 每期写流水（有 0、
// 负的、极大的）、随机改比例（有的在结算日之后才生效）、随机录到账（有不录的、0、1–3 分、极大的）、计算；最后对一些期改到账、清到账。
// 平时跑的性质测试在 scenario_invariants_test.go。

import (
	"context"
	"database/sql"
	"fmt"
	"math/rand/v2"
	"os"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"arris/internal/bjtime"
	"arris/internal/catalog"
	"arris/internal/db"
	"arris/internal/db/dbtest"
	"arris/internal/flow"
)

func TestScenarioDump(t *testing.T) {
	out := os.Getenv("LEDGER_DUMP_OUT")
	if out == "" {
		t.Skip("LEDGER_DUMP_OUT 没设")
	}
	seeds, _ := strconv.Atoi(os.Getenv("LEDGER_DUMP_SEEDS"))
	if seeds == 0 {
		seeds = 3
	}
	var all []string
	rows := 0
	for seed := 1; seed <= seeds; seed++ {
		_, lines, n := runScenario(t, uint64(seed), 2016, 2026)
		all = append(all, lines...)
		rows += n
	}
	if err := os.WriteFile(out, []byte(strings.Join(all, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Logf("%d 个种子，算了 %d 个「账号 × 平台」行，导出 %d 行", seeds, rows, len(all))
}

// runScenario 跑一个种子的场景，返回库、导出的行（排好序）和算了几个"账号 × 平台"行。
func runScenario(t *testing.T, seed uint64, fromYear, toYear int) (*sql.DB, []string, int) {
	ctx := context.Background()
	rng := rand.New(rand.NewPCG(seed, seed*7919+1))
	conn := dbtest.New(t)
	now := bjtime.MustParse(fmt.Sprintf("%04d-03-01", toYear+1)).Start().Add(10 * time.Hour)
	clock := func() time.Time { return now }
	cat := catalog.New(conn)
	cat.Now = clock
	fl := flow.NewStore(conn)
	fl.Now = clock
	svc := NewService(conn, cat, fl)
	svc.Now = clock

	var accounts []int64
	for i := 0; i < 3; i++ {
		res, err := conn.Exec(`INSERT INTO netease_accounts (label, session_state, sort_order, created_at, updated_at) VALUES (?, 'ok', ?, 0, 0)`,
			fmt.Sprintf("账号 %d", i+1), i)
		if err != nil {
			t.Fatal(err)
		}
		id, _ := res.LastInsertId()
		accounts = append(accounts, id)
	}
	var members []int64
	for i := 0; i < 5; i++ {
		cyc := int64(15)
		m, err := cat.CreateMember(ctx, fmt.Sprintf("成员%d", i+1), &cyc)
		if err != nil {
			t.Fatal(err)
		}
		members = append(members, m.ID)
	}
	type lst struct {
		id, comp int64
	}
	var listings []lst
	var comps []int64
	n := 0
	for ai, a := range accounts {
		for c := 0; c < 2+rng.IntN(4); c++ {
			n++
			main := fmt.Sprintf("46%017d", n)
			plats := [][]string{{"pe"}, {"pc"}, {"pe", "pc"}}[rng.IntN(3)]
			var comp int64
			for _, p := range plats {
				item := catalog.RemoteItem{ItemID: main, Name: fmt.Sprintf("作品%d-%d", ai, c), Status: "online", OnlineTime: "2014-01-01 10:00:00"}
				if p == "pc" {
					item.ItemID, item.RelateItemID = "469"+main[3:], main
					if len(plats) == 1 {
						item.RelateItemID = ""
					}
				}
				var got catalog.Ensured
				if err := db.Tx(ctx, conn, func(tx *sql.Tx) error {
					var err error
					got, err = cat.EnsureListing(ctx, tx, a, p, item)
					return err
				}); err != nil {
					t.Fatal(err)
				}
				comp = got.ComponentID
				listings = append(listings, lst{got.ListingID, got.ComponentID})
			}
			comps = append(comps, comp)
		}
	}
	randShares := func() []catalog.ShareInput {
		k := 1 + rng.IntN(4)
		perm := rng.Perm(len(members))[:k]
		left := 10000
		var out []catalog.ShareInput
		for i, p := range perm {
			bps := left
			if i < k-1 {
				bps = 1 + rng.IntN(left-(k-1-i))
			}
			left -= bps
			out = append(out, catalog.ShareInput{MemberID: members[p], RatioBps: bps})
		}
		return out
	}
	randNet := func() (int64, int64) {
		switch rng.IntN(8) {
		case 0:
			return 0, 0
		case 1:
			return int64(rng.IntN(5)), 0
		case 2:
			g := rng.Int64N(1000)
			return g, g + rng.Int64N(50) // 负的
		case 3:
			return rng.Int64N(100_000_000), 0
		}
		g := rng.Int64N(3_000_000)
		return g, rng.Int64N(g/10 + 1)
	}
	randBank := func() *int64 {
		var v int64
		switch rng.IntN(9) {
		case 0:
			return nil
		case 1:
			v = 0
		case 2:
			v = 1 + rng.Int64N(3)
		case 3:
			v = rng.Int64N(99_000_000_000)
		default:
			v = rng.Int64N(20_000_000)
		}
		return &v
	}
	var periods []int64
	calcRows := 0
	for y := fromYear; y <= toYear; y++ {
		for m := 1; m <= 12; m++ {
			start, end := PeriodRange(y, m)
			for _, c := range comps {
				if rng.IntN(5) == 0 {
					day := start
					if rng.IntN(3) == 0 {
						day = end.AddDays(1) // 结算日之后生效：不该影响这一期
					}
					if rng.IntN(6) == 0 {
						continue
					}
					if _, err := cat.SetShares(ctx, c, day, randShares(), "", nil); err != nil {
						t.Fatal(err)
					}
				}
			}
			for _, l := range listings {
				g, r := randNet()
				days := map[bjtime.Day]flow.Totals{start.AddDays(rng.IntN(5)): {OrderCount: 3, GrossDiamonds: g, RefundDiamonds: r,
					NetDiamonds: g - r, RefundCount: map[bool]int64{true: 1}[r > 0]}}
				if err := fl.SaveRange(ctx, l.id, start, end, days); err != nil {
					t.Fatal(err)
				}
			}
			p, err := svc.CreatePeriod(ctx, y, m, nil)
			if err != nil {
				t.Fatal(err)
			}
			periods = append(periods, p.ID)
			for _, a := range accounts {
				for _, pl := range []string{"pe", "pc"} {
					if b := randBank(); b != nil {
						if err := svc.SetBankAmount(ctx, p.ID, a, pl, b, nil); err != nil {
							t.Fatal(err)
						}
					}
				}
			}
			res, err := svc.CalculateWith(ctx, p.ID, CalcOptions{AcceptIncomplete: true})
			if err != nil {
				if !strings.Contains(err.Error(), "请先录入到账") {
					t.Fatalf("%d-%02d：%v", y, m, err)
				}
			} else {
				calcRows += res.Rows
			}
		}
	}
	// 算过之后改到账（重新分配）、清除到账。
	for _, pid := range periods {
		switch rng.IntN(5) {
		case 0, 1:
			a, pl := accounts[rng.IntN(3)], []string{"pe", "pc"}[rng.IntN(2)]
			if b := randBank(); b != nil {
				_ = svc.SetBankAmount(ctx, pid, a, pl, b, nil)
			}
		case 2:
			_ = svc.SetBankAmount(ctx, pid, accounts[rng.IntN(3)], []string{"pe", "pc"}[rng.IntN(2)], nil, nil)
		}
	}
	var lines []string
	q := func(prefix, query string) {
		rows, err := conn.Query(query)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		cols, _ := rows.Columns()
		for rows.Next() {
			vals := make([]sql.NullInt64, len(cols))
			ptrs := make([]any, len(cols))
			for i := range vals {
				ptrs[i] = &vals[i]
			}
			if err := rows.Scan(ptrs...); err != nil {
				t.Fatal(err)
			}
			var b strings.Builder
			fmt.Fprintf(&b, "s%d %s", seed, prefix)
			for i, v := range vals {
				if v.Valid {
					fmt.Fprintf(&b, " %s=%d", cols[i], v.Int64)
				} else {
					fmt.Fprintf(&b, " %s=null", cols[i])
				}
			}
			lines = append(lines, b.String())
		}
	}
	q("acct", `SELECT period_id, account_id, CASE platform WHEN 'pe' THEN 1 ELSE 2 END AS plat, bank_amount_fen, total_diamonds,
		registered_diamonds, distributable_fen, company_fen, calculated_at IS NOT NULL AS calc FROM period_accounts
		ORDER BY period_id, account_id, platform`)
	q("rec", `SELECT period_id, listing_id, order_count, refund_count, gross_diamonds, refund_diamonds, net_diamonds, earned_fen
		FROM period_records ORDER BY period_id, listing_id`)
	q("share", `SELECT period_id, member_id, account_id, CASE platform WHEN 'pe' THEN 1 ELSE 2 END AS plat, listing_id, component_id,
		ratio_bps, earned_fen FROM period_shares ORDER BY period_id, account_id, platform, listing_id, member_id`)
	sort.Strings(lines)
	return conn, lines, calcRows
}
