package flow

import (
	"cmp"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"arris/internal/apperr"
	"arris/internal/bjtime"
	"arris/internal/db"
)

// 这个文件是流水争议：重拉时网易给的某一天比库里少（开头一段变成零单、整段为空、某天订单数变少）。订单不会因为退款而
// 消失（退款的订单还在，只是多了退款），少了要么是这次没拿全，要么是网易改了数据——分不清，所以：
//
//   - 库里的值保留，这一天记成没拉全（flow_daily.fetched_at 清成 0，见 CompleteDay），在 flow_disputes 记一条争议；
//     同一次拉回来的没有争议的日子照常保存；这次拉取算失败（*DisputeError）。
//   - 争议等人裁决（ResolveDisputes）：保留库里的（这一天重新算拉全；网易以后还给同一个值不再报、也不覆盖，给了别的
//     值再报）；或者采用上游的（写进上游的值和它的取数时刻）。同一次拉取里的争议可以整组裁决：一笔订单从 B 天挪到
//     C 天时，C 天的增加已经照常写进去了，B 天的减少要采用才不会重复计入。
//   - 没裁决之前网易又给了不少于库里的数：照常写进流水，这一条自动了结（superseded）；又给了以前否掉过的值：这一条的
//     候选过时了，同样系统了结，库里的值不动。
//   - 每条争议带版本（上游候选值每变一次、这批的关联日每变一次加一）：裁决时带上看到的版本（ResolveDisputesSeen），不一样就整组不做。
//   - 关联日（OpenDisputeLinks）：一笔订单从 X 天挪到 Y 天时，Y 天的变多和 X 天的变少常常不在同一次拉取里（平时的短窗口
//     先看到 Y 天变多，回补才看到 X 天变少）。所以每一次变多都记下来（flow_growth：什么时候、从多少涨到多少），X 天成了
//     争议时，同一个"组件 × 平台"在 X 天库里那个值第一次被看到（flow_daily.seen_since，记在 flow_disputes.old_seen_since）
//     之后变多过的日子都挂成这批争议的关联日，带"那个时刻的值"和"现在的值"；争议挂着期间别的日子再变多的也挂上（见
//     relink）。关联日只在它的批次还有没裁决的争议时算数；关联日变了（新挂上、量变了、不再是），这批没裁决的争议版本加一。
//   - 产生争议的那次拉取窗口没到今天（已消失的：消失那天）的，调度器在同一次任务里接着把这个"组件 × 平台"拉到那一天
//     （Syncer.pullOne），变少和变多一起看见。"保留库里的"之前，争议日的后一天到这个"组件 × 平台"能拉到的最后一天（今天；
//     已消失的是消失那天）每一天都要在候选值那一次或之后取过数（见 keepBlockers），否则 409 keep_needs_pull，说明里分开写
//     差什么、哪几天没重新拉过；"采用上游的"不受限。sync_state.reached_today_at（0013）不再用。
//   - 相邻日不可信（DisputeUntrusted）：同一段零单回复里有一天的上游值被"保留库里的"否掉过，这段回复仍然不可信，这一段里
//     没拉全的日子不写；它们记成争议（库里没有的 Dispute.StoredMissing），由人看过上游给的值后"采用上游的"一次了结。
//
// 短窗口的拉取（只拉昨天和今天）碰不到更早的争议日，它成功了也不清掉它们，拉取状态里"最近的错误"照样写着还有几天
// 待核对（见 openDisputeNote）。

// 争议的种类（flow_disputes.kind）。
const (
	DisputeLeadZero = "lead_zero" // 开头一段变成零单
	DisputeEmpty    = "empty"     // 整段为空
	DisputeShrunk   = "shrunk"    // 某天订单数变少
	// DisputeUntrusted：这一天没拉全，上游这次给了值，但同一段零单回复里有一天的上游值被裁决"保留库里的"否掉过，这段回复
	// 不可信、没写进去。只能裁决"采用上游的"。
	DisputeUntrusted = "untrusted"
)

// GrowthRetention 是变多的记录（flow_growth）保留多久：要覆盖一次最长的回补（120 天）加一个结算期——争议日上一次核对无误
// 的时刻最早可能这么久以前。更早的变多查不到，那样的争议少挂几个关联日。清理和拉取记录一起做（PruneRuns）。
const GrowthRetention = 150 * 24 * time.Hour

// 裁决（flow_disputes.resolution）。
const (
	ResolveKeep       = "keep"       // 保留库里的
	ResolveAccept     = "accept"     // 采用上游的
	ResolveSuperseded = "superseded" // 没裁决之前，上游又给了不少于库里的数（系统了结，没有裁决人）
)

// DisputedDay 是一次拉取里有争议的一天：库里和上游这次的订单数。
type DisputedDay struct {
	Day           bjtime.Day
	Kind          string
	Stored        int64 // 库里的订单数
	Upstream      int64 // 上游这次给的订单数
	StoredMissing bool  // 库里没有这一天（DisputeUntrusted）
}

// DisputeError：这次拉回来的流水里有几天比库里少，这几天保留库里的值、记成争议（同一次拉回来的别的日子已经存了）。
type DisputeError struct {
	Days []DisputedDay // 从早到晚
	// Batch 是第一天争议所在的批次（flow_disputes.batch），整组裁决用：新记的争议是这次拉取的编号，同一天已有没裁决的
	// 争议的沿用它原来的批次（批次的成员不因重拉而变）。
	Batch string

	// 开头一段零单（整段为空时就是整段）里有争议时：那一段的起止和库里那一段原有的订单数（给通知用，见 emptyReply）。
	leadFrom, leadTo bjtime.Day
	leadOrders       int64
}

func (e *DisputeError) Error() string {
	const show = 3
	var parts []string
	for i, d := range e.Days {
		if i == show {
			parts = append(parts, fmt.Sprintf("等 %d 天", len(e.Days)))
			break
		}
		switch {
		case d.Kind == DisputeUntrusted && d.StoredMissing:
			parts = append(parts, fmt.Sprintf("%s 库里没有、上游 %d 单（相邻日的上游值被否过，未采信）", d.Day, d.Upstream))
		case d.Kind == DisputeUntrusted:
			parts = append(parts, fmt.Sprintf("%s 没拉全、上游 %d 单（相邻日的上游值被否过，未采信）", d.Day, d.Upstream))
		default:
			parts = append(parts, fmt.Sprintf("%s 库里 %d 单、上游 %d 单", d.Day, d.Stored, d.Upstream))
		}
	}
	return strings.Join(parts, "；") + "，已记为待核对"
}

// emptyReply 是开头一段零单（或整段为空）里有争议时，通知要的样子（见 Syncer.OnEmptyReply）：那一段的起止、库里那一段原有
// 的订单数；没有时 ok 为假。
func (e *DisputeError) emptyReply() (from, to bjtime.Day, orders int64, ok bool) {
	return e.leadFrom, e.leadTo, e.leadOrders, e.leadFrom != ""
}

// newBatch 是一次拉取的编号：16 位十六进制。
func newBatch() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

type storedDay struct {
	Totals
	fetchedAt int64
	seenSince int64 // flow_daily.seen_since：这个订单数第一次被看到的时刻；0 = 不明
}

// saveFetched 保存从网易拉回来的 [from, to] 的流水；startedAt 是开始向网易取这批数的时刻（Unix 秒），记进 fetched_at
// ——一天拉全了没有按它判断（CompleteDay），不按写库的时刻：23:59:58 发出、00:00:01 才写进库的，看不到 23:59:59 的订单。
//
// 逐天和库里比：订单数比库里少的（开头一段变成零单、整段为空、某天变少，同一套规则）保留库里的值、记成争议、算没拉全，
// 返回 *DisputeError。这一天已经有没裁决的争议的，更新它的上游值（值变了版本加一），它所属的批次不变。别的日子照常覆盖
// （订单数一样或更多的；退款不减少订单数；库里原来就没有订单的日子，这次是 0 也照常存 0），没裁决的争议随之了结
// （superseded）。都在一个事务里。
//
// 上游这次给的正好是以前裁决"保留库里的"时否掉的那个值：不报、不覆盖，库里的值不动，这一天按这次的取数时刻重新判断
// 拉全（裁决仍然有效，覆盖的事实来自这次拉取——当天裁决保留、之后上游一直给那个值的，过了零点再拉一次就算拉全）；这一天
// 还挂着的争议（候选值是别的）过时了，系统了结。
//
// 开头一段零单里库里有订单的（不论是新的争议还是否掉过的值），这段回复不可信：这一段里别的日子不写——库里本来没有的
// 不写成 0（写了就成了"拉全了、没有订单"，那几天真有订单也再查不出来），库里原有的、过完了却没拉全的 0 单也不刷新取数
// 时刻（别的 0 单——已经拉全的、还没过完的——和这次回的一样，只把取数时刻往后刷新：这次看过它）。这一段里有新的
// （或候选值变了的）变少时，等那条争议的裁决（采用了，下一次这一段就可信了）；只因为否掉过的值而不可信时，这一段里没拉全、
// 已经过完的日子记成 DisputeUntrusted 争议（单独一个批次）：不然它们永远补不上，又没有可裁决的东西。
//
// 订单数比库里多（照常写入了）的日子记进变多的记录（flow_growth）；最后按变多的记录重新算这个"组件 × 平台"上没裁决的
// 争议的关联日（relink）。写入的日子订单数变了的，seen_since 记成这次的取数时刻；没变的不动。
//
// 相邻日不可信（DisputeUntrusted）不记在上架下限判为免查的日子上（ListingStarts：从未上架的、下限之前的）：那些天本来
// 不用拉全。
func (s *Store) saveFetched(ctx context.Context, listingID int64, from, to bjtime.Day, days map[bjtime.Day]Totals, startedAt int64) error {
	if from > to {
		return errors.New("flow: 日期区间颠倒")
	}
	leadEnd := to // 开头一段零单的最后一天；整段都没有订单时就是整段
	empty := true
	for _, d := range bjtime.Range(from, to) {
		if days[d].OrderCount > 0 {
			leadEnd, empty = d.AddDays(-1), false
			break
		}
	}
	batch := newBatch()
	var disputed *DisputeError
	err := db.Tx(ctx, s.DB, func(tx *sql.Tx) error {
		disputed = nil // 事务重试时从头算
		now := s.Now().Unix()
		stored, err := loadStoredDays(ctx, tx, listingID, from, to)
		if err != nil {
			return err
		}
		open, rejected, err := loadDisputeState(ctx, tx, listingID, from, to)
		if err != nil {
			return err
		}
		// 开头一段零单里库里有没有订单（suspicious：这段回复不可信），有没有新的争议（leadDisputed：给通知用）。
		var leadOrders int64
		leadSuspicious, leadDisputed := false, false
		for _, d := range bjtime.Range(from, min(leadEnd, to)) {
			if old, has := stored[d]; has {
				leadOrders += old.OrderCount
				if old.OrderCount > 0 {
					leadSuspicious = true
					if !rejected[d][days[d]] {
						leadDisputed = true
					}
				}
			}
		}
		upsert, err := tx.PrepareContext(ctx, upsertDaySQL)
		if err != nil {
			return err
		}
		defer upsert.Close()
		supersede := func(id int64) error {
			_, err := tx.ExecContext(ctx, `UPDATE flow_disputes SET resolution = ?, resolved_at = ?, last_seen_at = ? WHERE id = ?`,
				ResolveSuperseded, now, now, id)
			return err
		}
		type grownDay struct {
			day      bjtime.Day
			old, new Totals
		}
		var grown []grownDay
		untrustedBatch := ""
		var starts *ListingStart // 上架下限，记相邻日不可信之前才读
		exempt := func(d bjtime.Day) (bool, error) {
			if starts == nil {
				m, err := ListingStarts(ctx, tx, []int64{listingID}, from.AddDays(-1))
				if err != nil {
					return false, err
				}
				st := m[listingID]
				starts = &st
			}
			return starts.exempt(d), nil
		}
		noteDispute := func(d bjtime.Day, kind, b string, stored, upstream int64, missing bool) {
			if disputed == nil {
				disputed = &DisputeError{Batch: b}
			}
			disputed.Days = append(disputed.Days, DisputedDay{Day: d, Kind: kind, Stored: stored, Upstream: upstream, StoredMissing: missing})
		}
		for _, d := range bjtime.Range(from, to) {
			t := days[d]
			old, has := stored[d]
			o, isOpen := open[d]
			if has && t.OrderCount < old.OrderCount {
				if rejected[d][t] {
					// 否掉过的值：库里的不动，按这次的取数时刻重新判断拉全；还挂着的争议过时了。
					if _, err := tx.ExecContext(ctx, `UPDATE flow_daily SET fetched_at = MAX(fetched_at, ?) WHERE listing_id = ? AND day = ?`,
						startedAt, listingID, string(d)); err != nil {
						return err
					}
					if isOpen {
						if err := supersede(o.id); err != nil {
							return err
						}
					}
					continue
				}
				kind := DisputeShrunk
				switch {
				case empty:
					kind = DisputeEmpty
				case d <= leadEnd:
					kind = DisputeLeadZero
				}
				if isOpen {
					// 同一天已有没裁决的争议：更新上游值（变了就加版本），批次不变。
					bump := 0
					if o.upstream != t {
						bump = 1
					}
					_, err = tx.ExecContext(ctx,
						`UPDATE flow_disputes SET kind = ?, new_order_count = ?, new_refund_count = ?, new_gross_diamonds = ?,
						        new_refund_diamonds = ?, new_net_diamonds = ?, new_fetched_at = ?, last_seen_at = ?, version = version + ?
						 WHERE id = ?`,
						kind, t.OrderCount, t.RefundCount, t.GrossDiamonds, t.RefundDiamonds, t.NetDiamonds, startedAt, now, bump, o.id)
				} else {
					_, err = tx.ExecContext(ctx,
						`INSERT INTO flow_disputes (listing_id, day, kind, batch, old_order_count, old_refund_count, old_gross_diamonds,
						     old_refund_diamonds, old_net_diamonds, old_fetched_at, old_seen_since, new_order_count, new_refund_count,
						     new_gross_diamonds, new_refund_diamonds, new_net_diamonds, new_fetched_at, first_seen_at, last_seen_at)
						 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
						listingID, string(d), kind, batch, old.OrderCount, old.RefundCount, old.GrossDiamonds, old.RefundDiamonds,
						old.NetDiamonds, old.fetchedAt, old.seenSince, t.OrderCount, t.RefundCount, t.GrossDiamonds, t.RefundDiamonds,
						t.NetDiamonds, startedAt, now, now)
				}
				if err != nil {
					return err
				}
				if _, err := tx.ExecContext(ctx, `UPDATE flow_daily SET fetched_at = 0 WHERE listing_id = ? AND day = ?`,
					listingID, string(d)); err != nil {
					return err
				}
				b := batch
				if isOpen {
					b = o.batch // 第一天争议所在的批次
				}
				noteDispute(d, kind, b, old.OrderCount, t.OrderCount, false)
				continue
			}
			if leadSuspicious && d <= leadEnd {
				// 开头一段零单不可信：这段里别的日子不写（见函数说明）。只因为否掉过的值而不可信时，没拉全、已经过完的日子记成
				// 相邻日不可信的争议。
				if has && (CompleteDay(d, old.fetchedAt) || !CompleteDay(d, startedAt)) {
					// 库里有、拉全没拉全不因这次而变的（已经拉全的；这次开始时还没过完的，比如今天）——这一段里只会是 0 单，和这次
					// 回的一样：值不动，取数时刻往后刷新，这次看过它（保留之前的检查按各天的取数时刻，见 keepBlockers）。过完了却
					// 没拉全的不刷新：不能凭这段回复算拉全。
					if _, err := tx.ExecContext(ctx, `UPDATE flow_daily SET fetched_at = MAX(fetched_at, ?) WHERE listing_id = ? AND day = ?`,
						startedAt, listingID, string(d)); err != nil {
						return err
					}
					continue
				}
				if leadDisputed || !CompleteDay(d, startedAt) {
					continue
				}
				if skip, err := exempt(d); err != nil {
					return err
				} else if skip {
					continue
				}
				if isOpen {
					bump := 0
					if o.upstream != t {
						bump = 1
					}
					if _, err := tx.ExecContext(ctx,
						`UPDATE flow_disputes SET new_order_count = ?, new_refund_count = ?, new_gross_diamonds = ?, new_refund_diamonds = ?,
						        new_net_diamonds = ?, new_fetched_at = ?, last_seen_at = ?, version = version + ?
						 WHERE id = ?`,
						t.OrderCount, t.RefundCount, t.GrossDiamonds, t.RefundDiamonds, t.NetDiamonds, startedAt, now, bump, o.id); err != nil {
						return err
					}
					noteDispute(d, DisputeUntrusted, o.batch, old.OrderCount, t.OrderCount, !has)
					continue
				}
				if untrustedBatch == "" {
					untrustedBatch = newBatch()
				}
				if _, err := tx.ExecContext(ctx,
					`INSERT INTO flow_disputes (listing_id, day, kind, batch, stored, old_order_count, old_refund_count, old_gross_diamonds,
					     old_refund_diamonds, old_net_diamonds, old_fetched_at, old_seen_since, new_order_count, new_refund_count,
					     new_gross_diamonds, new_refund_diamonds, new_net_diamonds, new_fetched_at, first_seen_at, last_seen_at)
					 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
					listingID, string(d), DisputeUntrusted, untrustedBatch, has, old.OrderCount, old.RefundCount, old.GrossDiamonds,
					old.RefundDiamonds, old.NetDiamonds, old.fetchedAt, old.seenSince, t.OrderCount, t.RefundCount, t.GrossDiamonds,
					t.RefundDiamonds, t.NetDiamonds, startedAt, now, now); err != nil {
					return err
				}
				noteDispute(d, DisputeUntrusted, untrustedBatch, old.OrderCount, t.OrderCount, !has)
				continue
			}
			if isOpen {
				// 没裁决之前上游又给了不少于库里的数：照常写进流水，这一条自动了结。
				if err := supersede(o.id); err != nil {
					return err
				}
			}
			if t.OrderCount > old.OrderCount { // 库里没有这一天时 old 是零值
				grown = append(grown, grownDay{d, old.Totals, t})
			}
			if _, err := upsert.ExecContext(ctx, listingID, string(d),
				t.OrderCount, t.RefundCount, t.GrossDiamonds, t.RefundDiamonds, t.NetDiamonds, startedAt, startedAt); err != nil {
				return err
			}
		}
		for _, g := range grown {
			// 同一个取数时刻同一天只记一次（同一次拉取不会写两遍；万一重放了同一次，第一次的为准）。
			if _, err := tx.ExecContext(ctx,
				`INSERT INTO flow_growth (listing_id, day, at, old_order_count, old_net_diamonds, new_order_count, new_net_diamonds)
				 VALUES (?, ?, ?, ?, ?, ?, ?) ON CONFLICT DO NOTHING`,
				listingID, string(g.day), startedAt, g.old.OrderCount, g.old.NetDiamonds, g.new.OrderCount, g.new.NetDiamonds); err != nil {
				return err
			}
		}
		if err := relink(ctx, tx, listingID, now, batch); err != nil {
			return err
		}
		if disputed != nil && leadDisputed {
			disputed.leadFrom, disputed.leadTo, disputed.leadOrders = from, min(leadEnd, to), leadOrders
		}
		return markSold(ctx, tx, listingID, days)
	})
	if err != nil {
		return err
	}
	if disputed != nil {
		return disputed
	}
	return nil
}

// upsertDaySQL 写一天的流水（没有就新建）：订单数变了的，seen_since 记成这次给的（取数开始的时刻）；没变的不动。
const upsertDaySQL = `INSERT INTO flow_daily (listing_id, day, order_count, refund_count, gross_diamonds, refund_diamonds, net_diamonds,
                                fetched_at, seen_since)
	 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
	 ON CONFLICT (listing_id, day) DO UPDATE SET order_count = excluded.order_count, refund_count = excluded.refund_count,
	     gross_diamonds = excluded.gross_diamonds, refund_diamonds = excluded.refund_diamonds,
	     net_diamonds = excluded.net_diamonds, fetched_at = excluded.fetched_at,
	     seen_since = CASE WHEN flow_daily.order_count = excluded.order_count THEN flow_daily.seen_since ELSE excluded.seen_since END`

// relink 按变多的记录（flow_growth）重新算 listing 上每一批还有没裁决的变少争议的批次的关联日（同一个"组件 × 平台"的）：
//
//   - 批次的基准时刻 T 是这一批在 listing 上各条争议（含已经裁决了的：批次的成员不变，T 不因裁决了一部分而后移）的
//     old_seen_since 里最早的（争议日库里那个值第一次被看到的时刻，值没变的重拉不推后它；0 = 不明，那就看全部保留着的记录）；
//   - T 及以后变多过的日子（不含这一批的争议日）是关联日（取数时刻只到秒：和 T 同一秒开始的拉取分不清先后，按可能挪过来算）：
//     old_* 是 T 那个时刻的值（T 及以后第一次变多之前的值），new_* 是现在流水里的值；现在不比那时多了（之后又变少、被裁决
//     成更少）的不再是关联日，删掉那一行。
//   - 关联日有了变化（新挂上、量变了、不再是）的批次，这一批在 listing 上没裁决的争议版本加一：看过的人没看到这个变化，按
//     版本裁决（ResolveDisputesSeen）时会被挡下（dispute_changed）。fresh 是这一次拉取新记的批次（还没人看过），不加。
//
// 关联日的每一行都整行写（old、new 一起），不会出现 new ≤ old 的行（表上的 CHECK）。不是从变多的记录来的旧行（0012 之前
// 记的）不动。listing 上没有没裁决的变少争议时只有一次查询（走没裁决的争议的部分索引）。在保存流水、裁决的同一个事务里调。
func relink(ctx context.Context, tx *sql.Tx, listingID, now int64, fresh string) error {
	rows, err := tx.QueryContext(ctx,
		`SELECT DISTINCT batch FROM flow_disputes WHERE listing_id = ? AND resolution IS NULL AND kind <> ? ORDER BY batch`,
		listingID, DisputeUntrusted)
	if err != nil {
		return err
	}
	var order []string
	for rows.Next() {
		var b string
		if err := rows.Scan(&b); err != nil {
			rows.Close()
			return err
		}
		order = append(order, b)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for _, b := range order {
		since, days, err := batchBasis(ctx, tx, b, listingID)
		if err != nil {
			return err
		}
		base, err := growthSince(ctx, tx, listingID, since)
		if err != nil {
			return err
		}
		have, err := batchLinkValues(ctx, tx, b, listingID)
		if err != nil {
			return err
		}
		changed := false
		for day, was := range base {
			if days[day] {
				continue
			}
			var cur Totals
			err := tx.QueryRowContext(ctx, `SELECT order_count, net_diamonds FROM flow_daily WHERE listing_id = ? AND day = ?`,
				listingID, string(day)).Scan(&cur.OrderCount, &cur.NetDiamonds)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return err
			}
			prev, had := have[day]
			if cur.OrderCount <= was.OrderCount {
				if had {
					if _, err := tx.ExecContext(ctx, `DELETE FROM flow_dispute_links WHERE batch = ? AND listing_id = ? AND day = ?`,
						b, listingID, string(day)); err != nil {
						return err
					}
					changed = true
				}
				continue
			}
			next := linkValues{was.OrderCount, was.NetDiamonds, cur.OrderCount, cur.NetDiamonds}
			if had && prev == next {
				continue
			}
			if _, err := tx.ExecContext(ctx,
				`INSERT INTO flow_dispute_links (batch, listing_id, day, old_order_count, old_net_diamonds, new_order_count,
				                                 new_net_diamonds, created_at)
				 VALUES (?, ?, ?, ?, ?, ?, ?, ?)
				 ON CONFLICT (batch, listing_id, day) DO UPDATE SET old_order_count = excluded.old_order_count,
				     old_net_diamonds = excluded.old_net_diamonds, new_order_count = excluded.new_order_count,
				     new_net_diamonds = excluded.new_net_diamonds`,
				b, listingID, string(day), next.oldOrders, next.oldNet, next.newOrders, next.newNet, now); err != nil {
				return err
			}
			changed = true
		}
		if changed && b != fresh {
			if _, err := tx.ExecContext(ctx,
				`UPDATE flow_disputes SET version = version + 1 WHERE batch = ? AND listing_id = ? AND resolution IS NULL`,
				b, listingID); err != nil {
				return err
			}
		}
	}
	return nil
}

// batchBasis 是批次 b 在 listing 上各条争议（含已经裁决了的）的 old_seen_since 里最早的，和它们的日子。
func batchBasis(ctx context.Context, tx *sql.Tx, b string, listingID int64) (int64, map[bjtime.Day]bool, error) {
	rows, err := tx.QueryContext(ctx, `SELECT day, old_seen_since FROM flow_disputes WHERE batch = ? AND listing_id = ?`, b, listingID)
	if err != nil {
		return 0, nil, err
	}
	defer rows.Close()
	days := map[bjtime.Day]bool{}
	var since int64
	first := true
	for rows.Next() {
		var day string
		var at int64
		if err := rows.Scan(&day, &at); err != nil {
			return 0, nil, err
		}
		if first || at < since {
			since, first = at, false
		}
		days[bjtime.Day(day)] = true
	}
	return since, days, rows.Err()
}

// linkValues 是一个关联日的量：那个时刻和现在的订单数、净钻石。
type linkValues struct{ oldOrders, oldNet, newOrders, newNet int64 }

// batchLinkValues 是批次 b 在 listing 上现有的关联日。
func batchLinkValues(ctx context.Context, tx *sql.Tx, b string, listingID int64) (map[bjtime.Day]linkValues, error) {
	rows, err := tx.QueryContext(ctx,
		`SELECT day, old_order_count, old_net_diamonds, new_order_count, new_net_diamonds FROM flow_dispute_links
		 WHERE batch = ? AND listing_id = ?`, b, listingID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[bjtime.Day]linkValues{}
	for rows.Next() {
		var day string
		var v linkValues
		if err := rows.Scan(&day, &v.oldOrders, &v.oldNet, &v.newOrders, &v.newNet); err != nil {
			return nil, err
		}
		out[bjtime.Day(day)] = v
	}
	return out, rows.Err()
}

// growthSince 是 listing 在 since 及以后变多过的日子，各自在 since 那个时刻的值（since 及以后第一次变多之前的值）。
func growthSince(ctx context.Context, q db.Querier, listingID, since int64) (map[bjtime.Day]Totals, error) {
	rows, err := q.QueryContext(ctx,
		`SELECT day, old_order_count, old_net_diamonds FROM flow_growth WHERE listing_id = ? AND at >= ? ORDER BY at, day`,
		listingID, since)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[bjtime.Day]Totals{}
	for rows.Next() {
		var day string
		var t Totals
		if err := rows.Scan(&day, &t.OrderCount, &t.NetDiamonds); err != nil {
			return nil, err
		}
		if _, ok := out[bjtime.Day(day)]; !ok {
			out[bjtime.Day(day)] = t
		}
	}
	return out, rows.Err()
}

// loadStoredDays 读 listing 在 [from, to] 里库里有的日行。
func loadStoredDays(ctx context.Context, q db.Querier, listingID int64, from, to bjtime.Day) (map[bjtime.Day]storedDay, error) {
	rows, err := q.QueryContext(ctx,
		`SELECT day, order_count, refund_count, gross_diamonds, refund_diamonds, net_diamonds, fetched_at, seen_since
		 FROM flow_daily WHERE listing_id = ? AND day >= ? AND day <= ?`, listingID, string(from), string(to))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[bjtime.Day]storedDay)
	for rows.Next() {
		var day string
		var d storedDay
		if err := rows.Scan(&day, &d.OrderCount, &d.RefundCount, &d.GrossDiamonds, &d.RefundDiamonds, &d.NetDiamonds, &d.fetchedAt,
			&d.seenSince); err != nil {
			return nil, err
		}
		out[bjtime.Day(day)] = d
	}
	return out, rows.Err()
}

// openDispute 是一天还没裁决的争议：编号、批次、上游现在的候选值。
type openDispute struct {
	id       int64
	batch    string
	upstream Totals
}

// loadDisputeState 读 listing 在 [from, to] 里没裁决的争议（日子 → 那一条），和裁决"保留库里的"时否掉的上游值（日子 →
// 值的集合）。
func loadDisputeState(ctx context.Context, q db.Querier, listingID int64, from, to bjtime.Day) (map[bjtime.Day]openDispute, map[bjtime.Day]map[Totals]bool, error) {
	rows, err := q.QueryContext(ctx,
		`SELECT id, day, batch, COALESCE(resolution, ''), new_order_count, new_refund_count, new_gross_diamonds, new_refund_diamonds,
		        new_net_diamonds
		 FROM flow_disputes WHERE listing_id = ? AND day >= ? AND day <= ? AND (resolution IS NULL OR resolution = ?)`,
		listingID, string(from), string(to), ResolveKeep)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	open := make(map[bjtime.Day]openDispute)
	rejected := make(map[bjtime.Day]map[Totals]bool)
	for rows.Next() {
		var o openDispute
		var day, resolution string
		var t Totals
		if err := rows.Scan(&o.id, &day, &o.batch, &resolution, &t.OrderCount, &t.RefundCount, &t.GrossDiamonds, &t.RefundDiamonds,
			&t.NetDiamonds); err != nil {
			return nil, nil, err
		}
		d := bjtime.Day(day)
		if resolution == "" {
			o.upstream = t
			open[d] = o
			continue
		}
		if rejected[d] == nil {
			rejected[d] = make(map[Totals]bool)
		}
		rejected[d][t] = true
	}
	return open, rejected, rows.Err()
}

// openDisputeNote 是 listing 还没裁决的争议的一句话（"2 天待核对（最早 2026-11-01）"）；没有时为空串。拉取成功时写进
// 拉取状态的"最近的错误"：短窗口成功不能让人看不出还有争议。
func (s *Store) openDisputeNote(ctx context.Context, listingID int64) (string, error) {
	var n int
	var first sql.NullString
	if err := s.DB.QueryRowContext(ctx, `SELECT COUNT(*), MIN(day) FROM flow_disputes WHERE listing_id = ? AND resolution IS NULL`,
		listingID).Scan(&n, &first); err != nil {
		return "", err
	}
	if n == 0 {
		return "", nil
	}
	return fmt.Sprintf("%d 天待核对（最早 %s）", n, first.String), nil
}

// ───────────────────────── 列出与裁决 ─────────────────────────

// Dispute 是一条流水争议（flow_disputes 的一行，带上它的账号、平台、组件）。
type Dispute struct {
	ID          int64
	ListingID   int64
	ComponentID int64
	AccountID   int64
	Platform    string
	Day         bjtime.Day
	Kind        string // DisputeLeadZero / DisputeEmpty / DisputeShrunk / DisputeUntrusted
	Batch       string // 属于哪一次拉取（同一次的可以整组裁决）；重拉不改它
	// StoredMissing：库里没有这一天（只有 DisputeUntrusted 会这样；Stored 是零值、StoredAt 是 0）。
	StoredMissing bool
	Version       int64  // 上游候选值、这批的关联日每变一次加一；裁决时核对（ResolveDisputesSeen）
	Stored        Totals // 库里的值
	StoredAt      int64  // 库里那一行原来的取数时刻
	Upstream      Totals // 上游最近一次给的值
	UpstreamAt    int64  // 上游那一次的取数开始时刻
	FirstSeenAt   int64
	LastSeenAt    int64
	Resolution    string // 空 = 没裁决；ResolveKeep / ResolveAccept / ResolveSuperseded
	ResolvedBy    *int64 // 裁决人；系统了结的、没裁决的、裁决人的账号已删除的为 nil
	ResolvedAt    int64  // 0 = 没裁决
	// ResolvedByDeleted：裁决人的账号已删除（ResolvedBy 随之为 nil）。
	ResolvedByDeleted bool
}

// DisputeFilter 筛争议；零值是全部（含已裁决的）。给了几样就同时满足几样。
type DisputeFilter struct {
	From, To   bjtime.Day // 争议日在这段里（含两端；比如一个结算期的起止）；空 = 不限
	AccountID  int64
	Platform   string
	ListingIDs []int64
	Batch      string // 只要这个批次的
	OpenOnly   bool   // 只要没裁决的
}

const disputeColumns = `d.id, d.listing_id, l.component_id, c.account_id, l.platform, d.day, d.kind, d.batch, d.version, d.stored = 0,
	d.old_order_count, d.old_refund_count, d.old_gross_diamonds, d.old_refund_diamonds, d.old_net_diamonds, d.old_fetched_at,
	d.new_order_count, d.new_refund_count, d.new_gross_diamonds, d.new_refund_diamonds, d.new_net_diamonds, d.new_fetched_at,
	d.first_seen_at, d.last_seen_at, COALESCE(d.resolution, ''), d.resolved_by, COALESCE(d.resolved_at, 0), d.resolved_by_deleted`

const disputeFrom = ` FROM flow_disputes d JOIN listings l ON l.id = d.listing_id JOIN components c ON c.id = l.component_id`

func scanDisputes(rows *sql.Rows) ([]Dispute, error) {
	defer rows.Close()
	var out []Dispute
	for rows.Next() {
		var d Dispute
		var day string
		var by sql.NullInt64
		if err := rows.Scan(&d.ID, &d.ListingID, &d.ComponentID, &d.AccountID, &d.Platform, &day, &d.Kind, &d.Batch, &d.Version, &d.StoredMissing,
			&d.Stored.OrderCount, &d.Stored.RefundCount, &d.Stored.GrossDiamonds, &d.Stored.RefundDiamonds, &d.Stored.NetDiamonds,
			&d.StoredAt, &d.Upstream.OrderCount, &d.Upstream.RefundCount, &d.Upstream.GrossDiamonds, &d.Upstream.RefundDiamonds,
			&d.Upstream.NetDiamonds, &d.UpstreamAt, &d.FirstSeenAt, &d.LastSeenAt, &d.Resolution, &by, &d.ResolvedAt,
			&d.ResolvedByDeleted); err != nil {
			return nil, err
		}
		d.Day = bjtime.Day(day)
		if by.Valid {
			v := by.Int64
			d.ResolvedBy = &v
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// Disputes 列出流水争议，按账号、平台（手机版在前）、上架项、日期排。
func (s *Store) Disputes(ctx context.Context, f DisputeFilter) ([]Dispute, error) {
	return DisputesIn(ctx, s.DB, f)
}

// DisputesIn 同 Store.Disputes，在 q（调用方的事务）里查。
func DisputesIn(ctx context.Context, q db.Querier, f DisputeFilter) ([]Dispute, error) {
	where, args := ` WHERE 1 = 1`, []any{}
	if f.OpenOnly {
		where += ` AND d.resolution IS NULL`
	}
	if f.From != "" {
		where += ` AND d.day >= ?`
		args = append(args, string(f.From))
	}
	if f.To != "" {
		where += ` AND d.day <= ?`
		args = append(args, string(f.To))
	}
	if f.AccountID != 0 {
		where += ` AND c.account_id = ?`
		args = append(args, f.AccountID)
	}
	if f.Platform != "" {
		where += ` AND l.platform = ?`
		args = append(args, f.Platform)
	}
	if len(f.ListingIDs) > 0 {
		where += ` AND d.listing_id IN (` + placeholders(len(f.ListingIDs)) + `)`
		for _, id := range f.ListingIDs {
			args = append(args, id)
		}
	}
	if f.Batch != "" {
		where += ` AND d.batch = ?`
		args = append(args, f.Batch)
	}
	rows, err := q.QueryContext(ctx, `SELECT `+disputeColumns+disputeFrom+where+
		` ORDER BY c.account_id, l.platform DESC, d.listing_id, d.day, d.id`, args...)
	if err != nil {
		return nil, err
	}
	return scanDisputes(rows)
}

// DisputeSelection 选要整组裁决的争议（只裁决没裁决的）：给 IDs，或者给 Batch（同一次拉取的全部），或者给 ListingID；
// 至少要给其中一样。From、To 限定争议日（含两端），和别的一起给；给了几样就同时满足几样（取交集）。
type DisputeSelection struct {
	IDs       []int64
	Batch     string
	ListingID int64
	From, To  bjtime.Day
}

// DisputeResolution 是裁决了的一条争议：裁决之后的样子，和那一天的流水裁决前后的值（调用方写审计用）。
type DisputeResolution struct {
	Dispute
	Before, After                 Totals
	BeforeAt, AfterAt             int64 // 那一天流水的取数时刻，裁决前后
	CompleteBefore, CompleteAfter bool  // 裁决前、后那一天算不算拉全（CompleteDay）
}

// DisputesChangedError：调用方看到的那一组争议在这之后变了（有的上游候选值变了、有的已经了结、选中的多了或少了），整组
// 没有裁决。Current 是选中的、现在还没裁决的各条（可能为空）。错误链里有 409 dispute_changed。
type DisputesChangedError struct {
	Current []Dispute
	app     *apperr.Error
}

func (e *DisputesChangedError) Error() string { return e.app.Message }
func (e *DisputesChangedError) Unwrap() error { return e.app }

func errDisputesChanged(current []Dispute) error {
	return &DisputesChangedError{Current: current,
		app: apperr.New(http.StatusConflict, "dispute_changed", "选中的流水争议已有变化，未裁决")}
}

// 保留之前还差的那一步（KeepBlocker.Reason）。
const (
	BlockedToday    = "today"            // 还没拉到今天：先拉一次（立即拉取这个组件）
	BlockedVanished = "vanished"         // 已经从作品列表消失：先补拉到消失那天（Through）
	BlockedAccount  = "account_disabled" // 所属网易账号已停用：拉不了，先启用、拉完
	BlockedSkip     = "skip_sync"        // 这个平台设了跳过拉取：拉不了，先取消跳过、拉完
)

// KeepBlocker 是选中的一条争议保留之前还差的那一步：Reason（Blocked*）；Through 是要拉到的那一天（今天；已消失的是消失
// 那天）；From、To 是争议日之后到 Through 里还没在候选值那一次或之后取过数的头一天和最后一天。
type KeepBlocker struct {
	Dispute
	Reason   string
	Through  bjtime.Day
	From, To bjtime.Day
}

// KeepNeedsPullError：选中的争议里有的，争议日之后到所在"组件 × 平台"能拉到的最后一天还有日子没在候选值那一次或之后取过数，
// 不能保留（见 ResolveDisputesSeenIn）。Blockers 是这几条，按"组件 × 平台"、日子。错误链里有 409 keep_needs_pull。
type KeepNeedsPullError struct {
	Blockers []KeepBlocker
	app      *apperr.Error
}

func (e *KeepNeedsPullError) Error() string { return e.app.Message }
func (e *KeepNeedsPullError) Unwrap() error { return e.app }

// Describe 是给人看的说明：按原因分开写（还没拉到今天的、已消失要补拉到哪天的——每个消失那天一句、账号已停用的、设了跳过
// 拉取的），每句列出 label 给的那几条，多了只列前几条；还没拉到今天的、已消失的，每条后面写哪几天没重新拉过。label 为 nil
// 时只写日子。
func (e *KeepNeedsPullError) Describe(label func(Dispute) string) string {
	if label == nil {
		label = func(d Dispute) string { return string(d.Day) }
	}
	type group struct {
		head  string
		items []string
	}
	var order []string
	groups := map[string]*group{}
	for _, b := range e.Blockers {
		key, head := b.Reason, ""
		item := label(b.Dispute)
		switch b.Reason {
		case BlockedVanished:
			key = b.Reason + string(b.Through)
			head = "已消失，先补拉到 " + string(b.Through) + " 再保留"
			item += missingText(b)
		case BlockedAccount:
			head = "账号已停用，启用并拉完再保留"
		case BlockedSkip:
			head = "已设跳过拉取，取消跳过并拉完再保留"
		default:
			head = "先拉到今天再保留"
			item += missingText(b)
		}
		g := groups[key]
		if g == nil {
			g = &group{head: head}
			groups[key] = g
			order = append(order, key)
		}
		g.items = append(g.items, item)
	}
	rank := func(key string) int {
		switch {
		case key == BlockedToday:
			return 0
		case strings.HasPrefix(key, BlockedVanished):
			return 1
		case key == BlockedAccount:
			return 2
		}
		return 3
	}
	slices.SortStableFunc(order, func(x, y string) int { return cmp.Or(cmp.Compare(rank(x), rank(y)), cmp.Compare(x, y)) })
	const show = 5
	var parts []string
	for _, key := range order {
		g := groups[key]
		items := g.items
		if len(items) > show {
			items = append(items[:show:show], fmt.Sprintf("等 %d 条", len(g.items)))
		}
		parts = append(parts, g.head+"："+strings.Join(items, "、"))
	}
	return strings.Join(parts, "；")
}

// missingText 是"（2026-11-22 至 2026-12-08 没重新拉过）"，只有一天时只写那一天。
func missingText(b KeepBlocker) string {
	if b.From == b.To {
		return "（" + string(b.From) + " 没重新拉过）"
	}
	return "（" + string(b.From) + " 至 " + string(b.To) + " 没重新拉过）"
}

func errKeepNeedsPull(list []KeepBlocker) error {
	e := &KeepNeedsPullError{Blockers: list}
	e.app = apperr.New(http.StatusConflict, "keep_needs_pull", e.Describe(nil))
	return e
}

// keepBlockers 是 list 里保留之前还差一步的那几条。满足的条件：从争议日的后一天，到所在"组件 × 平台"能拉到的最后一天——
// 还在作品列表里的是今天（裁决这一天，北京日期：今天这一天本身也要在候选值之后、今天取过），已经从作品列表消失的是消失那天
// （消失之后不会再有销售）——每一天都在候选值那一次（UpstreamAt）或之后取过数：库里那一行的取数时刻（flow_daily.fetched_at），
// 或者那天挂着的争议的候选值那一次（new_fetched_at，有争议的那一行取数时刻是 0）。上架下限判为免查的日子（ListingStarts）
// 不算。只看"拉到过今天"不够：长窗口一直拉不下来、短窗口照常成功时，争议日之后的那几天一直没被重新看过，挪过去的变多也就
// 一直看不见。
//
// 不满足的，按拉不了的原因（账号已停用、设了跳过拉取）、已消失、还没拉到今天分开，带上没重新拉过的头尾两天。
func (s *Store) keepBlockers(ctx context.Context, tx *sql.Tx, list []Dispute) ([]KeepBlocker, error) {
	today := bjtime.Of(s.Now())
	type state struct {
		missingSince int64
		skip, active bool
	}
	states := map[int64]state{}
	var out []KeepBlocker
	for _, d := range list {
		st, ok := states[d.ListingID]
		if !ok {
			if err := tx.QueryRowContext(ctx,
				`SELECT COALESCE(l.missing_since, 0), l.skip_sync, a.is_active
				 FROM listings l JOIN netease_accounts a ON a.id = l.account_id WHERE l.id = ?`, d.ListingID).Scan(
				&st.missingSince, &st.skip, &st.active); err != nil {
				return nil, err
			}
			states[d.ListingID] = st
		}
		through := today
		if st.missingSince != 0 {
			through = min(today, bjtime.Of(time.Unix(st.missingSince, 0)))
		}
		from, to, err := unseenSince(ctx, tx, d.ListingID, d.Day.AddDays(1), through, d.UpstreamAt)
		if err != nil {
			return nil, err
		}
		if from == "" {
			continue
		}
		b := KeepBlocker{Dispute: d, Reason: BlockedToday, Through: through, From: from, To: to}
		switch {
		case !st.active:
			b.Reason = BlockedAccount
		case st.skip:
			b.Reason = BlockedSkip
		case st.missingSince != 0:
			b.Reason = BlockedVanished
		}
		out = append(out, b)
	}
	return out, nil
}

// unseenSince 是 listing 在 [from, to] 里没在 since 或之后取过数的日子（上架下限判为免查的不算）的头一天和最后一天；都取过
// （或者 from 晚于 to）时为空。取数的时刻见 keepBlockers。
func unseenSince(ctx context.Context, tx *sql.Tx, listingID int64, from, to bjtime.Day, since int64) (first, last bjtime.Day, err error) {
	if from > to {
		return "", "", nil
	}
	seen := map[bjtime.Day]int64{}
	rows, err := tx.QueryContext(ctx,
		`SELECT day, fetched_at FROM flow_daily WHERE listing_id = ? AND day >= ? AND day <= ?
		 UNION ALL
		 SELECT day, new_fetched_at FROM flow_disputes WHERE listing_id = ? AND resolution IS NULL AND day >= ? AND day <= ?`,
		listingID, string(from), string(to), listingID, string(from), string(to))
	if err != nil {
		return "", "", err
	}
	for rows.Next() {
		var day string
		var at int64
		if err := rows.Scan(&day, &at); err != nil {
			rows.Close()
			return "", "", err
		}
		seen[bjtime.Day(day)] = max(seen[bjtime.Day(day)], at)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return "", "", err
	}
	if err := rows.Close(); err != nil {
		return "", "", err
	}
	starts, err := ListingStarts(ctx, tx, []int64{listingID}, from.AddDays(-1))
	if err != nil {
		return "", "", err
	}
	start := starts[listingID]
	for _, d := range bjtime.Range(from, to) {
		if start.exempt(d) || (seen[d] != 0 && seen[d] >= since) {
			continue
		}
		if first == "" {
			first = d
		}
		last = d
	}
	return first, last, nil
}

// ResolveDisputes 在一个事务里整组裁决 sel 选中的、还没裁决的争议，decision 是 ResolveKeep 或 ResolveAccept，by 是操作人：
//
//   - ResolveKeep（保留库里的）：流水不变，这一天按"库里原来的取数时刻"和"上游那次的取数时刻"里较晚的那个重新判断拉全
//     （CompleteDay）；上游这个值记成否掉的，以后再给同一个值不报、不覆盖；
//   - ResolveAccept（采用上游的）：写进上游的值和它的取数时刻。
//
// 相邻日不可信的争议（DisputeUntrusted）只能 ResolveAccept：库里没有可保留的（或者只有没拉全的一行），"保留"了就永远没拉全。
// 选中的里面有它而裁决是 ResolveKeep 时整组不做（400 bad_decision）。
//
// ResolveKeep 之前，选中的每一条：争议日的后一天到所在"组件 × 平台"能拉到的最后一天（今天；已经消失的是消失那天），每一天
// 都要在它的候选值那一次（UpstreamAt）或之后取过数（见 keepBlockers）。订单从这一天挪到了别的日子时，那边的变多要先被看见、
// 挂成关联日，再由人决定；不然保留之后两边都算。没有时整组不做（409 keep_needs_pull，*KeepNeedsPullError 带着是哪几条、
// 各差什么：还没拉到今天、已消失要补拉到哪天、账号已停用、设了跳过拉取，以及哪几天没重新拉过）。ResolveAccept 不受限
// （采用之后这一天变少，不会两边都算）。裁决之后按变多的记录重新算这些"组件 × 平台"的关联日（见 relink）。
//
// 返回每一条的前后值（本包不记审计）。不核对版本：裁决的是此刻的候选值，调用方看到的可能已经变了——给人用的裁决用
// ResolveDisputesSeen。要和审计一起提交的，用 ResolveDisputesIn / ResolveDisputesSeenIn 在调用方的事务里做。错误：
// 400 bad_decision、400 bad_selection（什么都没选、日期颠倒）、404 not_found（选中的没有待裁决的）、409 keep_needs_pull。
func (s *Store) ResolveDisputes(ctx context.Context, sel DisputeSelection, decision string, by *int64) ([]DisputeResolution, error) {
	return s.ResolveDisputesSeen(ctx, sel, nil, decision, by)
}

// ResolveDisputesSeen 同 ResolveDisputes，另外核对调用方看到的版本：seen 是调用方预览时看到的每一条（编号 → Version）。
// 选中的、现在还没裁决的各条要和 seen 一条不差（编号一样、版本一样），否则整组不做，返回 *DisputesChangedError（409
// dispute_changed，带着现在的各条）。seen 为 nil 时不核对。
func (s *Store) ResolveDisputesSeen(ctx context.Context, sel DisputeSelection, seen map[int64]int64, decision string, by *int64) ([]DisputeResolution, error) {
	var out []DisputeResolution
	err := db.Tx(ctx, s.DB, func(tx *sql.Tx) error {
		var err error
		out, err = s.ResolveDisputesSeenIn(ctx, tx, sel, seen, decision, by)
		return err
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// ResolveDisputesIn 同 ResolveDisputes，只是在调用方的事务 tx 里做、不提交：调用方在同一个事务里写审计，审计写不成时
// 裁决跟着回滚（账务类的改动不能"生效了却没有审计"）。
func (s *Store) ResolveDisputesIn(ctx context.Context, tx *sql.Tx, sel DisputeSelection, decision string, by *int64) ([]DisputeResolution, error) {
	return s.ResolveDisputesSeenIn(ctx, tx, sel, nil, decision, by)
}

// ResolveDisputesSeenIn 同 ResolveDisputesSeen，在调用方的事务 tx 里做、不提交。
func (s *Store) ResolveDisputesSeenIn(ctx context.Context, tx *sql.Tx, sel DisputeSelection, seen map[int64]int64, decision string,
	by *int64) ([]DisputeResolution, error) {
	if decision != ResolveKeep && decision != ResolveAccept {
		return nil, apperr.BadRequest("bad_decision", "裁决只能是保留库里的（keep）或采用上游的（accept）")
	}
	if len(sel.IDs) == 0 && sel.Batch == "" && sel.ListingID == 0 {
		return nil, apperr.BadRequest("bad_selection", "没有选要裁决的争议")
	}
	if sel.From != "" && sel.To != "" && sel.From > sel.To {
		return nil, apperr.BadRequest("bad_selection", "开始日期晚于结束日期")
	}
	where, args := ` WHERE d.resolution IS NULL`, []any{}
	if len(sel.IDs) > 0 {
		where += ` AND d.id IN (` + placeholders(len(sel.IDs)) + `)`
		for _, id := range sel.IDs {
			args = append(args, id)
		}
	}
	if sel.Batch != "" {
		where += ` AND d.batch = ?`
		args = append(args, sel.Batch)
	}
	if sel.ListingID != 0 {
		where += ` AND d.listing_id = ?`
		args = append(args, sel.ListingID)
	}
	if sel.From != "" {
		where += ` AND d.day >= ?`
		args = append(args, string(sel.From))
	}
	if sel.To != "" {
		where += ` AND d.day <= ?`
		args = append(args, string(sel.To))
	}
	now := s.Now().Unix()
	rows, err := tx.QueryContext(ctx, `SELECT `+disputeColumns+disputeFrom+where+` ORDER BY d.listing_id, d.day, d.id`, args...)
	if err != nil {
		return nil, err
	}
	list, err := scanDisputes(rows)
	if err != nil {
		return nil, err
	}
	if seen != nil {
		same := len(list) == len(seen)
		for _, d := range list {
			if v, ok := seen[d.ID]; !ok || v != d.Version {
				same = false
			}
		}
		if !same {
			return nil, errDisputesChanged(list)
		}
	}
	if len(list) == 0 {
		return nil, apperr.NotFound("待裁决的流水争议")
	}
	if decision == ResolveKeep {
		for _, d := range list {
			if d.Kind == DisputeUntrusted {
				return nil, apperr.BadRequest("bad_decision", "选中的里有相邻日不可信的争议（"+string(d.Day)+"），只能采用上游的")
			}
		}
		blocked, err := s.keepBlockers(ctx, tx, list)
		if err != nil {
			return nil, err
		}
		if len(blocked) > 0 {
			return nil, errKeepNeedsPull(blocked)
		}
	}
	var out []DisputeResolution
	listings := map[int64]bool{}
	for _, d := range list {
		r := DisputeResolution{Dispute: d}
		err := tx.QueryRowContext(ctx,
			`SELECT order_count, refund_count, gross_diamonds, refund_diamonds, net_diamonds, fetched_at
			 FROM flow_daily WHERE listing_id = ? AND day = ?`, d.ListingID, string(d.Day)).Scan(
			&r.Before.OrderCount, &r.Before.RefundCount, &r.Before.GrossDiamonds, &r.Before.RefundDiamonds,
			&r.Before.NetDiamonds, &r.BeforeAt)
		if err != nil && !(errors.Is(err, sql.ErrNoRows) && d.StoredMissing) {
			return nil, err
		}
		r.After, r.AfterAt = r.Before, max(d.StoredAt, d.UpstreamAt)
		if decision == ResolveAccept {
			r.After, r.AfterAt = d.Upstream, d.UpstreamAt
		}
		// 采用上游的：这个值最早在这条争议产生时看到（候选值后来变过的，那时看到的是别的值——宁可偏早）。
		if _, err := tx.ExecContext(ctx, upsertDaySQL, d.ListingID, string(d.Day), r.After.OrderCount, r.After.RefundCount,
			r.After.GrossDiamonds, r.After.RefundDiamonds, r.After.NetDiamonds, r.AfterAt, min(d.FirstSeenAt, d.UpstreamAt)); err != nil {
			return nil, err
		}
		listings[d.ListingID] = true
		if _, err := tx.ExecContext(ctx, `UPDATE flow_disputes SET resolution = ?, resolved_by = ?, resolved_at = ? WHERE id = ?`,
			decision, nullID(by), now, d.ID); err != nil {
			return nil, err
		}
		r.Resolution, r.ResolvedBy, r.ResolvedAt = decision, by, now
		r.CompleteBefore, r.CompleteAfter = CompleteDay(d.Day, r.BeforeAt), CompleteDay(d.Day, r.AfterAt)
		out = append(out, r)
	}
	for id := range listings {
		if err := relink(ctx, tx, id, now, ""); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func nullID(id *int64) sql.NullInt64 {
	if id == nil {
		return sql.NullInt64{}
	}
	return sql.NullInt64{Int64: *id, Valid: true}
}

// ───────────────────────── 关联日 ─────────────────────────

// DisputeLink 是一批争议的一个关联日：同一次拉取里订单数比库里多、照常写进了流水的一天（见 saveFetched）。
type DisputeLink struct {
	Batch     string
	ListingID int64
	Day       bjtime.Day
	// Old 是这一天在这批争议的日子上一次核对无误之后第一次变多之前的订单数和净钻石，New 是此刻库里的（见 relink）。
	OldOrderCount, OldNetDiamonds int64
	NewOrderCount, NewNetDiamonds int64
	CreatedAt                     int64
	// OpenDays 是这个批次里现在还没裁决的争议日，从早到晚；Open 是同样的那几条（编号、日子、版本）。
	OpenDays []bjtime.Day
	Open     []LinkDispute
}

// LinkDispute 是关联日所属批次里一条还没裁决的争议。
type LinkDispute struct {
	ID      int64
	Day     bjtime.Day
	Version int64
}

// OpenDisputeLinks 返回关联日在 [from, to] 里（含两端）、所属批次还有没裁决的争议的关联日，按上架项、日子排；没有时为空。
// 一笔订单从旧期最后一天挪到新期第一天时，旧期那天成了争议（保留着原值）、新期那天已经照常写进了多出来的一单：这批争议
// 裁决之前，关联日所在的结算期也会多算一次。q 可以是调用方的事务。
func OpenDisputeLinks(ctx context.Context, q db.Querier, from, to bjtime.Day) ([]DisputeLink, error) {
	return queryLinks(ctx, q, `k.day >= ? AND k.day <= ?`, string(from), string(to))
}

// DisputeLinksOf 返回批次 batch 的关联日（不论日子在哪一期），批次里没有没裁决的争议时为空：争议日所在的结算期用它说明
// 多出来的那几单记在了哪一天。q 可以是调用方的事务。
func DisputeLinksOf(ctx context.Context, q db.Querier, batch string) ([]DisputeLink, error) {
	return queryLinks(ctx, q, `k.batch = ?`, batch)
}

// queryLinks 按条件 where（用别名 k）取所属批次还有没裁决的争议的关联日，带上各批次还没裁决的争议日。
func queryLinks(ctx context.Context, q db.Querier, where string, args ...any) ([]DisputeLink, error) {
	rows, err := q.QueryContext(ctx,
		`SELECT k.batch, k.listing_id, k.day, k.old_order_count, k.old_net_diamonds, k.new_order_count, k.new_net_diamonds, k.created_at
		 FROM flow_dispute_links k
		 WHERE `+where+`
		   AND EXISTS (SELECT 1 FROM flow_disputes d WHERE d.batch = k.batch AND d.resolution IS NULL)
		 ORDER BY k.listing_id, k.day, k.batch`, args...)
	if err != nil {
		return nil, err
	}
	var out []DisputeLink
	for rows.Next() {
		var k DisputeLink
		var day string
		if err := rows.Scan(&k.Batch, &k.ListingID, &day, &k.OldOrderCount, &k.OldNetDiamonds, &k.NewOrderCount, &k.NewNetDiamonds,
			&k.CreatedAt); err != nil {
			rows.Close()
			return nil, err
		}
		k.Day = bjtime.Day(day)
		out = append(out, k)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	open := map[string][]LinkDispute{}
	for i := range out {
		b := out[i].Batch
		if _, ok := open[b]; !ok {
			list, err := openBatchDisputes(ctx, q, b)
			if err != nil {
				return nil, err
			}
			open[b] = list
		}
		out[i].Open = open[b]
		for _, d := range open[b] {
			out[i].OpenDays = append(out[i].OpenDays, d.Day)
		}
	}
	return out, nil
}

// openBatchDisputes 是批次 batch 里还没裁决的争议（编号、日子、版本），按日子、编号。
func openBatchDisputes(ctx context.Context, q db.Querier, batch string) ([]LinkDispute, error) {
	rows, err := q.QueryContext(ctx, `SELECT id, day, version FROM flow_disputes WHERE batch = ? AND resolution IS NULL ORDER BY day, id`, batch)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []LinkDispute
	for rows.Next() {
		var d LinkDispute
		var day string
		if err := rows.Scan(&d.ID, &day, &d.Version); err != nil {
			return nil, err
		}
		d.Day = bjtime.Day(day)
		out = append(out, d)
	}
	return out, rows.Err()
}
