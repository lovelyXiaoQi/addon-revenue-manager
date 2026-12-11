package flow

import (
	"context"
	"errors"
	"fmt"
	"math/rand"
	"strings"
	"sync"
	"testing"
	"time"

	"arris/internal/bjtime"
	"arris/internal/catalog"
)

// 账本与流水的新发现 1、2、3（见下面各条）在流水这一侧的样子。复现测试原来断言的是
// 修之前的错误表现，这里改成断言修好之后的表现；随机性质测试原样保留。

func (fx *fixture) takeCallsReset() { fx.source.takeCalls() }

// links 是关联日在 [from, to] 里、还算数的关联日。
func (fx *fixture) links(from, to bjtime.Day) []DisputeLink {
	fx.t.Helper()
	out, err := OpenDisputeLinks(context.Background(), fx.conn, from, to)
	if err != nil {
		fx.t.Fatal(err)
	}
	return out
}

// 新发现 1：一笔订单从 11-20 挪到 11-22，调度器平时的节奏是 03:00 的短窗口（昨天、今天）先看到 11-22 变多（没有争议），
// 05:00 回补才看到 11-20 变少（争议）。11-22 照样挂成这批争议的关联日：old 是 11-20 上一次核对无误时 11-22 的值（还没有，0），
// new 是现在的 1 单。（修之前这批争议没有任何关联日。）
func TestScheduledMoveIsLinked(t *testing.T) {
	fx := newFixture(t)
	acct := fx.account("A", "ok")
	id := fx.listing(acct, "pe", "1")
	key := fmt.Sprintf("%d/pe/1", acct)
	old, moved := bjtime.Day("2026-11-20"), bjtime.Day("2026-11-22")
	fx.source.mu.Lock()
	fx.source.data[key] = map[bjtime.Day]Totals{old: tot(1, 100)}
	fx.source.mu.Unlock()
	fx.at("2026-11-21", 5, 0) // 当天第一次回补：11-20 存下 1 单，拉全
	if n, _, at := fx.dayRow(id, old); n != 1 || !CompleteDay(old, at) {
		t.Fatalf("准备：%d %d", n, at)
	}
	fx.source.mu.Lock()
	fx.source.data[key] = map[bjtime.Day]Totals{moved: tot(1, 100)}
	fx.source.mu.Unlock()
	fx.takeCallsReset()
	fx.at("2026-11-22", 3, 0) // 平时的短窗口：11-22 变多，没有争议
	if l := fx.links(moved, moved); len(l) != 0 {
		t.Fatalf("还没有争议时不挂：%+v", l)
	}
	fx.at("2026-11-22", 5, 0) // 回补：11-20 变少
	open := fx.disputes(DisputeFilter{OpenOnly: true})
	if len(open) != 1 || open[0].Day != old {
		t.Fatalf("应有 11-20 的争议：%+v", open)
	}
	links := fx.links(moved, moved)
	byBatch, err := DisputeLinksOf(context.Background(), fx.conn, open[0].Batch)
	if err != nil {
		t.Fatal(err)
	}
	if len(links) != 1 || links[0].Batch != open[0].Batch || links[0].OldOrderCount != 0 || links[0].NewOrderCount != 1 ||
		links[0].NewNetDiamonds != 100 || len(byBatch) != 1 || byBatch[0].Day != moved || fmt.Sprint(links[0].OpenDays) != "[2026-11-20]" {
		t.Fatalf("11-22 应是关联日：%+v %+v", links, byBatch)
	}
	// 采用上游的之后不再算数；行留在表里。
	if _, err := fx.store.ResolveDisputes(context.Background(), DisputeSelection{Batch: open[0].Batch}, ResolveAccept, nil); err != nil {
		t.Fatal(err)
	}
	if l := fx.links(moved, moved); len(l) != 0 {
		t.Fatalf("采用之后：%+v", l)
	}
}

// 反过来的顺序：先有争议（11-20 从 2 单变成 1 单），之后短窗口才看到 11-22 变多——争议挂着期间变多的日子也挂上；
// 再变多时 new 跟着变、old 不变；保留（裁决）之后不再算数。
func TestGrowthWhileDisputeOpenIsLinked(t *testing.T) {
	fx := newFixture(t)
	ctx := context.Background()
	id := fx.listing(fx.account("A", "ok"), "pe", "1")
	x, y := bjtime.Day("2026-11-20"), bjtime.Day("2026-11-22")
	fx.saveAt(id, x, y, map[bjtime.Day]Totals{x: tot(2, 200)}, afterDay(y, 1))
	if de := fx.saveAt(id, x, x, map[bjtime.Day]Totals{x: tot(1, 100)}, afterDay(y, 2)); de == nil {
		t.Fatal("11-20 应成争议")
	}
	if l := fx.links(y, y); len(l) != 0 {
		t.Fatalf("还没变多：%+v", l)
	}
	if de := fx.saveAt(id, y, y, map[bjtime.Day]Totals{y: tot(1, 100)}, afterDay(y, 3)); de != nil {
		t.Fatal(de)
	}
	if l := fx.links(y, y); len(l) != 1 || l[0].OldOrderCount != 0 || l[0].NewOrderCount != 1 {
		t.Fatalf("争议挂着期间变多：%+v", l)
	}
	fx.saveAt(id, y, y, map[bjtime.Day]Totals{y: tot(3, 300)}, afterDay(y, 4))
	if l := fx.links(y, y); len(l) != 1 || l[0].OldOrderCount != 0 || l[0].NewOrderCount != 3 || l[0].NewNetDiamonds != 300 {
		t.Fatalf("再变多：%+v", l)
	}
	// 没有争议的作品不记关联日，变多照样记下（之后有争议时用）。
	other := fx.listing(fx.account("B", "ok"), "pe", "2")
	fx.saveAt(other, y, y, map[bjtime.Day]Totals{y: tot(1, 10)}, afterDay(y, 5))
	var growth, links int
	if err := fx.conn.QueryRow(`SELECT (SELECT COUNT(*) FROM flow_growth WHERE listing_id = ?), (SELECT COUNT(*) FROM flow_dispute_links WHERE listing_id = ?)`,
		other, other).Scan(&growth, &links); err != nil || growth != 1 || links != 0 {
		t.Fatalf("没有争议的作品：growth %d links %d %v", growth, links, err)
	}
	open := fx.disputes(DisputeFilter{OpenOnly: true})
	fx.pulledToday()
	if _, err := fx.store.ResolveDisputesSeen(ctx, DisputeSelection{IDs: []int64{open[0].ID}}, map[int64]int64{open[0].ID: open[0].Version},
		ResolveKeep, nil); err != nil {
		t.Fatal(err)
	}
	if l := fx.links(y, y); len(l) != 0 {
		t.Fatalf("保留之后：%+v", l)
	}
}

// 新发现 3：关联日 Y 先是 5→6；之后 Y 自己变少成争议、被采用成 1；再拉一次（X 的争议还挂着）Y 从 1 变 2。修之前关联行被
// 改成 old=5、new=2，违反 CHECK，整次拉取失败、Y 的新流水存不进。现在按变多的记录重算：Y 现在不比那时多了，不再是关联日；
// 拉取照常保存。（Y 先单独拉过：X 的 5 单第一次被看到时 Y 已经是 5 单。）
func TestLinkNeverViolatesItsCheck(t *testing.T) {
	fx := newFixture(t)
	id := fx.listing(fx.account("A", "ok"), "pe", "1")
	x, y := bjtime.Day("2026-11-01"), bjtime.Day("2026-11-02")
	fx.saveAt(id, y, y, map[bjtime.Day]Totals{y: tot(5, 50)}, afterDay(y, 0))
	fx.saveAt(id, x, y, map[bjtime.Day]Totals{x: tot(5, 50), y: tot(5, 50)}, afterDay(y, 1))
	if de := fx.saveAt(id, x, y, map[bjtime.Day]Totals{x: tot(4, 40), y: tot(6, 60)}, afterDay(y, 2)); de == nil {
		t.Fatal("X 应成争议，Y 是关联日")
	}
	if l := fx.links(y, y); len(l) != 1 || l[0].OldOrderCount != 5 || l[0].NewOrderCount != 6 {
		t.Fatalf("%+v", l)
	}
	de := fx.saveAt(id, y, y, map[bjtime.Day]Totals{y: tot(1, 10)}, afterDay(y, 3))
	if de == nil {
		t.Fatal("Y 变少应成争议")
	}
	if _, err := fx.store.ResolveDisputes(context.Background(), DisputeSelection{Batch: de.Batch}, ResolveAccept, nil); err != nil {
		t.Fatal(err)
	}
	for i := 4; i < 8; i++ {
		err := fx.store.saveFetched(context.Background(), id, x, y, map[bjtime.Day]Totals{x: tot(4, 40), y: tot(2, 20)}, afterDay(y, i))
		var disputed *DisputeError
		if !errors.As(err, &disputed) || len(disputed.Days) != 1 || disputed.Days[0].Day != x {
			t.Fatalf("第 %d 次拉取：只有 X 的争议，别的照常保存：%v", i, err)
		}
	}
	if n, _, _ := fx.dayRow(id, y); n != 2 {
		t.Fatalf("Y 的新流水存进去了：%d", n)
	}
	if l := fx.links(y, y); len(l) != 0 {
		t.Fatalf("Y 不比那时多了：%+v", l)
	}
	var bad int
	if err := fx.conn.QueryRow(`SELECT COUNT(*) FROM flow_dispute_links WHERE new_order_count <= old_order_count`).Scan(&bad); err != nil || bad != 0 {
		t.Fatal(bad, err)
	}
	// 之后 Y 又涨过了那时的 5：重新挂上，old 仍是那时的 5。
	fx.saveAt(id, y, y, map[bjtime.Day]Totals{y: tot(7, 70)}, afterDay(y, 9))
	if l := fx.links(y, y); len(l) != 1 || l[0].OldOrderCount != 5 || l[0].NewOrderCount != 7 {
		t.Fatalf("%+v", l)
	}
}

// 评审原样的顺序（X、Y 第一次就在同一次拉取里存下，所以 Y 的基准是第一次之前的 0）：第 4 次起拉取照常保存、只报 X 的争议，
// Y 存成 2 单；关联行整行重算，不违反 CHECK。
func TestLinkUpsertReviewSequence(t *testing.T) {
	fx := newFixture(t)
	id := fx.listing(fx.account("A", "ok"), "pe", "1")
	x, y := bjtime.Day("2026-11-01"), bjtime.Day("2026-11-02")
	fx.saveAt(id, x, y, map[bjtime.Day]Totals{x: tot(5, 50), y: tot(5, 50)}, afterDay(y, 1))
	if de := fx.saveAt(id, x, y, map[bjtime.Day]Totals{x: tot(4, 40), y: tot(6, 60)}, afterDay(y, 2)); de == nil {
		t.Fatal("X 应成争议，Y 是关联日")
	}
	de := fx.saveAt(id, y, y, map[bjtime.Day]Totals{y: tot(1, 10)}, afterDay(y, 3))
	if de == nil {
		t.Fatal("Y 变少应成争议")
	}
	if _, err := fx.store.ResolveDisputes(context.Background(), DisputeSelection{Batch: de.Batch}, ResolveAccept, nil); err != nil {
		t.Fatal(err)
	}
	for i := 4; i < 8; i++ {
		err := fx.store.saveFetched(context.Background(), id, x, y, map[bjtime.Day]Totals{x: tot(4, 40), y: tot(2, 20)}, afterDay(y, i))
		var disputed *DisputeError
		if !errors.As(err, &disputed) || len(disputed.Days) != 1 || disputed.Days[0].Day != x {
			t.Fatalf("第 %d 次拉取：%v", i, err)
		}
	}
	links := fx.links(y, y)
	var bad int
	if err := fx.conn.QueryRow(`SELECT COUNT(*) FROM flow_dispute_links WHERE new_order_count <= old_order_count`).Scan(&bad); err != nil || bad != 0 {
		t.Fatal(bad, err)
	}
	if n, _, _ := fx.dayRow(id, y); n != 2 || len(links) != 1 || links[0].OldOrderCount != 0 || links[0].NewOrderCount != 2 {
		t.Fatalf("Y %d 单；关联日 %+v", n, links)
	}
}

// 新发现 2：11-09 没拉到（账号掉线），11-10 库里 1 单；上游之后丢了那一单（11-09～11-10 都是 0），管理员保留 11-10。之后调度器补
// 缺口的窗口一定含 11-10，回复整段不可信、不写——修之前就此无声地永远补不上。现在下一次拉取把 11-09 记成相邻日不可信的争议
// （库里没有、上游 0 单），拉取记成失败（不是无事发生）；采用上游的之后 11-09 拉全，之后不再问。
func TestKeptLeadNeighborBecomesADispute(t *testing.T) {
	fx := newFixture(t)
	acct := fx.account("A", "ok")
	id := fx.listing(acct, "pe", "1")
	key := fmt.Sprintf("%d/pe/1", acct)
	gap, kept := bjtime.Day("2026-11-09"), bjtime.Day("2026-11-10")
	// 回补窗口（60 天）以内只有 11-09 没拉到。
	for _, d := range bjtime.Range("2026-09-01", "2026-11-20") {
		if d == gap {
			continue
		}
		v := Totals{}
		if d == kept {
			v = tot(1, 100)
		}
		fx.saveAt(id, d, d, map[bjtime.Day]Totals{d: v}, afterDay(d, 1))
	}
	fx.source.mu.Lock()
	fx.source.data[key] = map[bjtime.Day]Totals{"2026-11-21": tot(2, 200)}
	fx.source.mu.Unlock()
	fx.at("2026-11-21", 3, 0)
	open := fx.disputes(DisputeFilter{OpenOnly: true})
	if len(open) != 1 || open[0].Day != kept {
		t.Fatalf("11-10 应成争议：%+v", open)
	}
	fx.pulledToday()
	if _, err := fx.store.ResolveDisputes(context.Background(), DisputeSelection{IDs: []int64{open[0].ID}}, ResolveKeep, nil); err != nil {
		t.Fatal(err)
	}
	fx.at("2026-11-21", 9, 0)
	open = fx.disputes(DisputeFilter{OpenOnly: true})
	st := fx.state(id)
	if len(open) != 1 || open[0].Day != gap || open[0].Kind != DisputeUntrusted || !open[0].StoredMissing || open[0].Upstream != (Totals{}) ||
		st.Failures == 0 || !strings.Contains(st.LastError, "库里没有、上游 0 单") {
		t.Fatalf("11-09 应成相邻日不可信的争议、拉取记失败：%+v %+v", open, st)
	}
	if _, err := fx.store.ResolveDisputesSeen(context.Background(), DisputeSelection{IDs: []int64{open[0].ID}},
		map[int64]int64{open[0].ID: open[0].Version}, ResolveAccept, nil); err != nil {
		t.Fatal(err)
	}
	if got := fx.incompleteDays(id, "2026-11-01", "2026-11-20"); len(got) != 0 {
		t.Fatalf("采用之后拉全：%v", got)
	}
	for day := 22; day <= 24; day++ {
		for _, h := range []int{3, 5, 9} {
			fx.at(fmt.Sprintf("2026-11-%02d", day), h, 0)
		}
	}
	if open := fx.disputes(DisputeFilter{OpenOnly: true}); len(open) != 0 {
		t.Fatalf("之后不再问：%+v", open)
	}
	if n, _, at := fx.dayRow(id, kept); n != 1 || !CompleteDay(kept, at) {
		t.Fatalf("11-10 保留着、拉全：%d %d", n, at)
	}
}

// 相邻日不可信只在"这一段只因为否掉过的值而不可信"时记：这一段里有新的变少时等那条争议的裁决，不另记；没过完的日子不记；
// 库里已经拉全了的日子不记。
func TestUntrustedOnlyForSettledMissingDays(t *testing.T) {
	fx := newFixture(t)
	id := fx.listing(fx.account("A", "ok"), "pe", "1")
	a, b, c := bjtime.Day("2026-11-01"), bjtime.Day("2026-11-02"), bjtime.Day("2026-11-03")
	fx.saveAt(id, b, c, map[bjtime.Day]Totals{b: tot(1, 10), c: tot(2, 20)}, afterDay(c, 1))
	// 新的变少（b、c 都变成 0）：a 不另记，等 b、c 的争议。
	de := fx.saveAt(id, a, c, nil, afterDay(c, 2))
	if de == nil || len(de.Days) != 2 || de.Days[0].Kind == DisputeUntrusted {
		t.Fatalf("%+v", de)
	}
	fx.pulledToday()
	if _, err := fx.store.ResolveDisputes(context.Background(), DisputeSelection{ListingID: id}, ResolveKeep, nil); err != nil {
		t.Fatal(err)
	}
	// 开始取数还在 a 当天：a 没过完，不记。
	if de := fx.saveAt(id, a, c, nil, a.Start().Add(time.Hour).Unix()); de != nil {
		t.Fatalf("没过完的不记：%+v", de)
	}
	de = fx.saveAt(id, a, c, nil, afterDay(c, 3))
	if de == nil || len(de.Days) != 1 || de.Days[0].Day != a || de.Days[0].Kind != DisputeUntrusted {
		t.Fatalf("%+v", de)
	}
	// 同样的回复再来：同一条（版本不变），不再多记。
	de = fx.saveAt(id, a, c, nil, afterDay(c, 4))
	open := fx.disputes(DisputeFilter{OpenOnly: true})
	if de == nil || len(open) != 1 || open[0].Version != 1 {
		t.Fatalf("%+v %+v", de, open)
	}
	// 后来有一次可信的回复（不含被保留的日子）写进了 a：那一条系统了结。
	if de := fx.saveAt(id, a, a, map[bjtime.Day]Totals{a: tot(3, 30)}, afterDay(c, 5)); de != nil {
		t.Fatal(de)
	}
	if open := fx.disputes(DisputeFilter{OpenOnly: true}); len(open) != 0 {
		t.Fatalf("%+v", open)
	}
}

// 争议的版本核对在并发下：候选值 3（版本 1）挂着，同时一边重拉成 4（版本 2），一边按看到的版本 1 采用。不论谁先，采用
// 成功时写进去的一定是 3，没成功时是 dispute_changed 且库里不动；最后库里的值等于按提交顺序最后被接受的值。（评审原样。）
func TestSeenResolveRacesPull(t *testing.T) {
	fx := newFixture(t)
	id := fx.listing(fx.account("A", "ok"), "pe", "1")
	base := bjtime.Day("2026-09-01")
	for i := 0; i < 60; i++ {
		d := base.AddDays(i)
		fx.saveAt(id, d, d, map[bjtime.Day]Totals{d: tot(10, 100)}, afterDay(d, 1))
		fx.saveAt(id, d, d, map[bjtime.Day]Totals{d: tot(3, 30)}, afterDay(d, 2))
		shown := fx.disputes(DisputeFilter{OpenOnly: true})
		if len(shown) != 1 || shown[0].Version != 1 {
			t.Fatalf("%+v", shown)
		}
		start := make(chan struct{})
		var wg sync.WaitGroup
		var pullErr, resErr error
		var res []DisputeResolution
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			pullErr = fx.store.saveFetched(context.Background(), id, d, d, map[bjtime.Day]Totals{d: tot(4, 40)}, afterDay(d, 3))
		}()
		delay := time.Duration(i%3) * 2 * time.Millisecond
		go func() {
			defer wg.Done()
			<-start
			time.Sleep(delay)
			res, resErr = fx.store.ResolveDisputesSeen(context.Background(), DisputeSelection{IDs: []int64{shown[0].ID}},
				map[int64]int64{shown[0].ID: 1}, ResolveAccept, nil)
		}()
		close(start)
		wg.Wait()
		var de *DisputeError
		if pullErr != nil && !errors.As(pullErr, &de) {
			t.Fatal(pullErr)
		}
		n, _, _ := fx.dayRow(id, d)
		open := fx.disputes(DisputeFilter{OpenOnly: true})
		switch {
		case resErr == nil:
			if len(res) != 1 || res[0].After.OrderCount != 3 || n != 4 || len(open) != 0 || pullErr != nil {
				t.Fatalf("i=%d 采用在前：%+v n=%d open=%d pull=%v", i, res, n, len(open), pullErr)
			}
		case codeOf(resErr) == "dispute_changed":
			var ch *DisputesChangedError
			if !errors.As(resErr, &ch) || len(ch.Current) != 1 || ch.Current[0].Version != 2 || ch.Current[0].Upstream.OrderCount != 4 ||
				n != 10 || len(open) != 1 || open[0].Version != 2 {
				t.Fatalf("i=%d 重拉在前：%+v n=%d open=%+v", i, ch, n, open)
			}
			fx.pulledToday()
			if _, err := fx.store.ResolveDisputes(context.Background(), DisputeSelection{ListingID: id}, ResolveKeep, nil); err != nil {
				t.Fatal(err)
			}
		default:
			t.Fatalf("i=%d %v", i, resErr)
		}
	}
}

// 多天窗口的随机"拉取 / 保留 / 采用（带版本）/ 用过期版本采用"（评审的性质测试，修之前 seed 11 因关联日的 CHECK 整次失败）：
// 上游每天至少 1 单，模型按规则逐天推演。每一步核对：库里的值等于最后被接受的值；有没裁决的争议 ⇔ 取数时刻为 0；过期版本的
// 裁决一律 dispute_changed 且什么都不改；拉取只会成功或返回争议；关联日都挂在有过争议的批次上、new > old。
func TestRandomMultiDayDisputes(t *testing.T) {
	for seed := int64(1); seed <= 12; seed++ {
		t.Run(fmt.Sprint(seed), func(t *testing.T) { randomMultiDay(t, seed) })
	}
}

func randomMultiDay(t *testing.T, seed int64) {
	fx := newFixture(t)
	id := fx.listing(fx.account("A", "ok"), "pe", "1")
	rng := rand.New(rand.NewSource(seed))
	days := bjtime.Range("2026-11-01", "2026-11-05")
	type dayModel struct {
		has      bool
		current  Totals
		pending  bool
		proposed Totals
		rejected map[Totals]bool
	}
	model := map[bjtime.Day]*dayModel{}
	for _, d := range days {
		model[d] = &dayModel{rejected: map[Totals]bool{}}
	}
	clock := int64(0)
	for step := 0; step < 400; step++ {
		clock++
		switch r := rng.Intn(10); {
		case r < 6:
			i := rng.Intn(len(days))
			j := i + rng.Intn(len(days)-i)
			from, to := days[i], days[j]
			reply := map[bjtime.Day]Totals{}
			for _, d := range bjtime.Range(from, to) {
				n := int64(1 + rng.Intn(5))
				reply[d] = tot(n, n*int64(1+rng.Intn(3)))
			}
			err := fx.store.saveFetched(context.Background(), id, from, to, reply, afterDay(to, int(clock)))
			var de *DisputeError
			if err != nil && !errors.As(err, &de) {
				t.Fatalf("step %d: %v", step, err)
			}
			for _, d := range bjtime.Range(from, to) {
				m, v := model[d], reply[d]
				switch {
				case m.has && v.OrderCount < m.current.OrderCount && m.rejected[v]:
					m.pending = false
				case m.has && v.OrderCount < m.current.OrderCount:
					m.pending, m.proposed = true, v
				default:
					m.has, m.current, m.pending = true, v, false
				}
			}
		case r < 9:
			open := fx.disputes(DisputeFilter{OpenOnly: true})
			if len(open) == 0 {
				continue
			}
			d := open[rng.Intn(len(open))]
			dec := ResolveKeep
			if rng.Intn(2) == 0 {
				dec = ResolveAccept
			}
			stale := rng.Intn(4) == 0
			v := d.Version
			if stale {
				v++
			}
			// 争议日之后到今天有没有在候选值之后都拉过（刚整段拉过 / 今天还没拉过）。
			pulled := rng.Intn(2) == 0
			if pulled {
				fx.pulledToday()
			} else if _, err := fx.conn.Exec(`DELETE FROM flow_daily WHERE day = ?`, string(bjtime.Of(fx.now))); err != nil {
				t.Fatal(err)
			}
			before, _, _ := fx.dayRow(id, d.Day)
			_, err := fx.store.ResolveDisputesSeen(context.Background(), DisputeSelection{IDs: []int64{d.ID}}, map[int64]int64{d.ID: v}, dec, nil)
			if stale || (dec == ResolveKeep && !pulled) {
				want := "dispute_changed"
				if !stale {
					want = "keep_needs_pull"
				}
				if codeOf(err) != want {
					t.Fatalf("step %d 应是 %s：%v", step, want, err)
				}
				if after, _, _ := fx.dayRow(id, d.Day); after != before {
					t.Fatalf("step %d %s 改了库：%d→%d", step, want, before, after)
				}
				continue
			}
			if err != nil {
				t.Fatalf("step %d: %v", step, err)
			}
			m := model[d.Day]
			if m.proposed != d.Upstream {
				t.Fatalf("step %d 列表里的候选和模型不一致：%+v %+v", step, m.proposed, d.Upstream)
			}
			if dec == ResolveAccept {
				m.current = m.proposed
			} else {
				m.rejected[m.proposed] = true
			}
			m.pending = false
		default:
			open := fx.disputes(DisputeFilter{OpenOnly: true})
			if len(open) == 0 {
				continue
			}
			b := open[rng.Intn(len(open))].Batch
			seen := map[int64]int64{}
			for _, d := range open {
				if d.Batch == b {
					seen[d.ID] = d.Version
				}
			}
			rs, err := fx.store.ResolveDisputesSeen(context.Background(), DisputeSelection{Batch: b}, seen, ResolveAccept, nil)
			if err != nil {
				t.Fatalf("step %d: %v", step, err)
			}
			for _, r := range rs {
				model[r.Day].current, model[r.Day].pending = r.Upstream, false
			}
		}
		for _, d := range days {
			m := model[d]
			if !m.has {
				continue
			}
			n, net, at := fx.dayRow(id, d)
			if n != m.current.OrderCount || net != m.current.NetDiamonds || m.pending != (at == 0) {
				t.Fatalf("step %d day %s: db=%d/%d/%d model=%+v pending=%v", step, d, n, net, at, m.current, m.pending)
			}
		}
		var bad int
		if err := fx.conn.QueryRow(`SELECT COUNT(*) FROM flow_dispute_links k WHERE k.new_order_count <= k.old_order_count
			OR NOT EXISTS (SELECT 1 FROM flow_disputes d WHERE d.batch = k.batch)`).Scan(&bad); err != nil || bad != 0 {
			t.Fatalf("step %d 关联日：%d %v", step, bad, err)
		}
	}
}

// 上架下限的性质测试（评审原样）：随机生成"从未上架 → 审核中 → 上架 → 下架 → 再上架"的时间线、每天的销售和不定时的作品列表，
// 定格的下限从不晚于第一笔销售的日子、定格以后不变。
func TestListingBoundNeverAfterFirstSale(t *testing.T) {
	for seed := int64(1); seed <= 300; seed++ {
		listingBoundCase(t, seed)
	}
}

func listingBoundCase(t *testing.T, seed int64) {
	t.Helper()
	fx := newFixture(t)
	acct := fx.account("A", "ok")
	rng := rand.New(rand.NewSource(seed))
	start := bjtime.Day("2026-10-01")
	listAt := rng.Intn(40)
	listMinute := rng.Intn(24 * 60)
	delistAt, relistAt := -1, -1
	if rng.Intn(2) == 0 {
		delistAt = listAt + 1 + rng.Intn(10)
		if rng.Intn(2) == 0 {
			relistAt = delistAt + 1 + rng.Intn(10)
		}
	}
	listedAt := func(dayIdx, minute int) (bool, string) {
		t0 := dayIdx*1440 + minute
		on := t0 >= listAt*1440+listMinute
		if delistAt >= 0 && t0 >= delistAt*1440 {
			on = relistAt >= 0 && t0 >= relistAt*1440
		}
		ever := t0 >= listAt*1440+listMinute
		online := ""
		if ever {
			online = start.AddDays(listAt).String() + " 10:00:00"
			if relistAt >= 0 && t0 >= relistAt*1440 {
				online = start.AddDays(relistAt).String() + " 10:00:00"
			}
		}
		return on, online
	}
	firstSale := ""
	disabledFrom, disabledTo := -1, -1
	if rng.Intn(3) == 0 {
		disabledFrom = rng.Intn(50)
		disabledTo = disabledFrom + rng.Intn(10)
	}
	var frozen bjtime.Day
	for dayIdx := 0; dayIdx < 60; dayIdx++ {
		d := start.AddDays(dayIdx)
		if on, _ := listedAt(dayIdx, 1439); on && firstSale == "" && rng.Intn(2) == 0 {
			firstSale = string(d)
		}
		if dayIdx >= disabledFrom && dayIdx <= disabledTo {
			continue
		}
		for k := rng.Intn(3); k > 0; k-- {
			minute := rng.Intn(1440)
			gen := d.Start().Add(time.Duration(minute) * time.Minute)
			startedAt := gen.Add(-time.Duration(rng.Intn(180)) * time.Second)
			on, online := listedAt(dayIdx, minute)
			status := "reviewing"
			switch {
			case on:
				status = "online"
			case online != "":
				status = "offline"
			}
			fx.now = gen.Add(30 * time.Second)
			var err error
			items := []catalog.RemoteItem{{ItemID: "1", Name: "x", Status: status, OnlineTime: online}}
			switch rng.Intn(4) {
			case 0:
				_, err = fx.cat.MirrorListingsAt(context.Background(), acct, "pe", nil, startedAt.Unix())
			case 1:
				_, err = fx.cat.MirrorPartialAt(context.Background(), acct, "pe", items, startedAt.Unix())
			default:
				_, err = fx.cat.MirrorListingsAt(context.Background(), acct, "pe", items, startedAt.Unix())
			}
			if err != nil {
				t.Fatal(err)
			}
			var from string
			if err := fx.conn.QueryRow(`SELECT COALESCE(MAX(listed_from_day), '') FROM listings WHERE item_id = '1'`).Scan(&from); err != nil {
				t.Fatal(err)
			}
			if frozen != "" && bjtime.Day(from) != frozen {
				t.Fatalf("seed %d：下限变了 %s → %s", seed, frozen, from)
			}
			frozen = bjtime.Day(from)
		}
	}
	if frozen != "" && firstSale != "" && string(frozen) > firstSale {
		t.Fatalf("seed %d：下限 %s 晚于第一笔销售 %s（上架在第 %d 天 %d 分）", seed, frozen, firstSale, listAt, listMinute)
	}
}

// 一批两天的争议只裁决了其中一天：关联日仍然算数（OpenDays 只剩另一天）；另一天被上游恢复（系统了结）之后关联日不再算，
// 关联行留在表里但不再拦。（评审原样。）
func TestLinkStaysUntilWholeBatchSettles(t *testing.T) {
	fx := newFixture(t)
	ctx := context.Background()
	id := fx.listing(fx.account("A", "ok"), "pe", "1")
	a, b, c := bjtime.Day("2026-11-01"), bjtime.Day("2026-11-02"), bjtime.Day("2026-11-03")
	fx.saveAt(id, a, c, map[bjtime.Day]Totals{a: tot(2, 20), b: tot(2, 20), c: tot(1, 10)}, afterDay(c, 1))
	de := fx.saveAt(id, a, c, map[bjtime.Day]Totals{a: tot(1, 10), b: tot(1, 10), c: tot(3, 30)}, afterDay(c, 2))
	if de == nil || len(de.Days) != 2 {
		t.Fatalf("%+v", de)
	}
	open := fx.disputes(DisputeFilter{OpenOnly: true})
	fx.pulledToday()
	if _, err := fx.store.ResolveDisputesSeen(ctx, DisputeSelection{IDs: []int64{open[0].ID}}, map[int64]int64{open[0].ID: open[0].Version}, ResolveKeep, nil); err != nil {
		t.Fatal(err)
	}
	links := fx.links(c, c)
	if len(links) != 1 || fmt.Sprint(links[0].OpenDays) != "[2026-11-02]" {
		t.Fatalf("只裁决一天：%+v", links)
	}
	fx.saveAt(id, b, b, map[bjtime.Day]Totals{b: tot(2, 20)}, afterDay(c, 3))
	links = fx.links(c, c)
	var rows int
	if err := fx.conn.QueryRow(`SELECT COUNT(*) FROM flow_dispute_links`).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if len(links) != 0 || rows != 1 {
		t.Fatalf("%+v %d", links, rows)
	}
}

// 变多的记录和不再算数的关联日随拉取记录的清理一起清：超过 GrowthRetention 的变多记录删掉；批次还有没裁决的争议的关联日留着。
func TestPruneDropsOldGrowth(t *testing.T) {
	fx := newFixture(t)
	id := fx.listing(fx.account("A", "ok"), "pe", "1")
	a, b := bjtime.Day("2026-11-01"), bjtime.Day("2026-11-02")
	fx.now = time.Unix(afterDay(b, 1), 0)
	fx.saveAt(id, a, b, map[bjtime.Day]Totals{a: tot(2, 20)}, afterDay(b, 1))
	fx.now = time.Unix(afterDay(b, 2), 0)
	fx.saveAt(id, a, b, map[bjtime.Day]Totals{a: tot(1, 10), b: tot(1, 10)}, afterDay(b, 2))
	fx.now = b.Start().Add(GrowthRetention + 48*time.Hour)
	if _, err := fx.store.PruneRuns(context.Background(), time.Hour); err != nil {
		t.Fatal(err)
	}
	var growth, links int
	if err := fx.conn.QueryRow(`SELECT (SELECT COUNT(*) FROM flow_growth), (SELECT COUNT(*) FROM flow_dispute_links)`).Scan(&growth, &links); err != nil ||
		growth != 0 || links != 1 {
		t.Fatalf("growth %d links %d %v", growth, links, err)
	}
	fx.pulledToday()
	if _, err := fx.store.ResolveDisputes(context.Background(), DisputeSelection{ListingID: id}, ResolveKeep, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := fx.store.PruneRuns(context.Background(), time.Hour); err != nil {
		t.Fatal(err)
	}
	if err := fx.conn.QueryRow(`SELECT COUNT(*) FROM flow_dispute_links`).Scan(&links); err != nil || links != 0 {
		t.Fatalf("links %d %v", links, err)
	}
}
