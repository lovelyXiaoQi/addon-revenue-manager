package works

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"arris/internal/accounts"
	"arris/internal/apperr"
	"arris/internal/db"
	"arris/internal/netease"
	"arris/internal/submissions"
)

// b102：作品操作补齐——自测、取消自测、改价。
//
//   - 自测（self_test）：PUT items/categories/pe/{作品}/self-test-apply，正文 {"is_check_apply": false, "self_test_pass_check": 选的}
//     （mcdev_income resource_commands.dart L160-167 同；MCDevManager 只带 self_test_pass_check）。只对 init。发起时选 pass_check：
//     false 是机审自测、true 是免机审自测（两种叫法照 mcdev_income 的页面）。网易回要排队确认时照提审那一套（queue_confirm，人确认后
//     带 is_check_apply: true 再发，离第一次请求 3 分钟之后才能确认）。写完读列表：状态变成 self_test / self_test_prepare 才算生效。
//   - 取消自测（cancel_self_test）：PUT …/cancel_self_test，正文 {}（mcdev_income 发 {}；MCDevManager 不带正文）。对 self_test、
//     self_test_prepare（两份参考实现同）。写完读列表：回到 init 才算生效。
//   - 改价（change_price）：POST …/change_price，正文 {"price": 钻石数, "price_rank": 档位, "price_type": "diamond"}（两份参考实现
//     都是 POST，price_type 保持原来的）。只对已上架（online）、定价方式是钻石的作品；免费的不改、也不改成免费（price_type_fixed）。
//     档位要在表单配置的钻石档位里，发起时带的 confirm_price 要等于那一档的钻石数；一次只能调一档，并且下标、价格两种口径都相邻才算
//     （price_step_too_large，r19 H1）；有限时折扣、网易的折扣活动 / 促销申请（has_discount）、开了渠道价（has_channel_price）的不放行，
//     这几样的键没有、认不出也不放行（price_shape_unknown，r19 M3）；网易定价设置说改后 24 小时才能再改、30 天最多 3 次，平台自己做成的
//     按这两条挡（price_cooldown、price_quota，r19 M1）。写之前用的档位表要新（太旧现读一次），刚读的现价、要改成的都要对得上表
//     （price_table_mismatch，r19 M2）。写之前读列表和详情、按刚读到的再判断一次；写完读详情：三个价格字段都等于发出去的 → 生效，都还是
//     写之前的 → 结果不明（not_reflected），变成了别的值 → 结果不明（price_mismatch，读到的在 price_after）；状态和写之前不一样了标
//     status_changed（设置说改价免审核）。

// 这三种操作的种类。
const (
	KindSelfTest       = "self_test"
	KindCancelSelfTest = "cancel_self_test"
	KindChangePrice    = "change_price"
)

// SelfTestMode 是自测的一种（预览里给人选）。
type SelfTestMode struct {
	PassCheck bool   `json:"pass_check" doc:"发起时的 pass_check（正文的 self_test_pass_check）"`
	Label     string `json:"label" doc:"叫法（照 mcdev_income 的页面）"`
	Basis     string `json:"basis" doc:"叫法的出处"`
}

// selfTestModes 是自测的两种：叫法照参考实现的页面，平台不另作解释（两种的差别网易没说明、真机没试过）。
var selfTestModes = []SelfTestMode{
	{PassCheck: false, Label: "机审自测", Basis: "mcdev_income resource_workflow.dart L399「机审自测」（self_test_pass_check false）；MCDevManager 提交自测弹窗里不勾「免机审」"},
	{PassCheck: true, Label: "免机审自测", Basis: "mcdev_income resource_workflow.dart L400「免机审自测」（self_test_pass_check true）；MCDevManager 提交自测弹窗里勾「免机审」"},
}

func selfTestLabel(pass bool) string {
	if pass {
		return selfTestModes[1].Label
	}
	return selfTestModes[0].Label
}

// selfTestBody 是自测的正文（键按字典序）。
func selfTestBody(checkApply, passCheck bool) []byte {
	return []byte(fmt.Sprintf(`{"is_check_apply":%t,"self_test_pass_check":%t}`, checkApply, passCheck))
}

// PriceSet 是一件作品的定价（改价发出去的、写之前和写完读到的）。
type PriceSet struct {
	PriceType string `json:"price_type" doc:"定价方式原文（改价发出去的只有 diamond）"`
	Price     int64  `json:"price" doc:"钻石数"`
	PriceRank int64  `json:"price_rank" doc:"档位：定价设置里钻石档位数组的下标"`
}

func (p PriceSet) text() string {
	if p.PriceType != "diamond" {
		return fmt.Sprintf("%s %d（档位 %d）", p.PriceType, p.Price, p.PriceRank)
	}
	return fmt.Sprintf("%d 钻石（档位 %d）", p.Price, p.PriceRank)
}

// body 是改价的正文（键按字典序）。
func (p PriceSet) body() []byte {
	b, _ := json.Marshal(map[string]any{"price": p.Price, "price_rank": p.PriceRank, "price_type": p.PriceType})
	return b
}

func priceOf(n sql.NullString) *PriceSet {
	if !n.Valid {
		return nil
	}
	var p PriceSet
	if json.Unmarshal([]byte(n.String), &p) != nil {
		return nil
	}
	return &p
}

// priceText 是库里 price_* 列的写法；nil 时 NULL。
func priceText(p *PriceSet) any {
	if p == nil {
		return nil
	}
	b, _ := json.Marshal(p)
	return string(b)
}

// detailPrice 是详情里的定价（price_type、price、price_rank 都在、price、price_rank 是整数时）。
func detailPrice(d map[string]json.RawMessage) (*PriceSet, bool) {
	t := jsonString(d["price_type"])
	price, ok1 := jsonInt(d["price"])
	rank, ok2 := jsonInt(d["price_rank"])
	if t == "" || !ok1 || !ok2 {
		return nil, false
	}
	return &PriceSet{PriceType: t, Price: price, PriceRank: rank}, true
}

// activeDiscounts 是详情里还没结束的限时折扣有几段（end_at 不早于 now；还没开始的段也算，平台活动的折扣也算）。没有 discount 这个键、
// 不是数组时 ok 为假（r19 M3：没见过的形状不当成"没有折扣"）。真机的段（2026-12-10，data\neprobe-works-20261210-052316.txt）：
// {begin_at, discount, end_at, is_activity_discount, vip_discount}，begin_at、end_at 是 Unix 秒的数字；end_at 读不出的段算没结束。
func activeDiscounts(raw json.RawMessage, present bool, now int64) (int, bool) {
	t := strings.TrimSpace(string(raw))
	if !present || t == "" || t == "null" {
		return 0, false
	}
	var list []map[string]json.RawMessage
	if json.Unmarshal(raw, &list) != nil {
		return 0, false
	}
	n := 0
	for _, seg := range list {
		end, ok := jsonInt(seg["end_at"])
		if !ok || end >= now {
			n++
		}
	}
	return n, true
}

// promotionKey 是详情里网易自己的折扣活动、促销、联合活动的一个键（r19 M3、b114）。依据是 2026-12-10 用 neprobe 0.8.8 --works-price
// 只读的 5 件在架手机版 add-ons（data\neprobe-works-20261210-052316.txt）：discount_activity_status 5 件都是字符串 "init"，
// is_in_promotion_application 都是 false，is_joint_activity、activity_only 都是 false，pe_activity_coupon 都是空数组——这些就是
// "没有活动"的样子。只认这几个精确的写法（b117）：别的写法（空串、"0"、0、null、"false"……）都没见过，一律不放行。
//   - required：没有这个键算形状认不出（price_shape_unknown，不当成"没有活动"）；不是 required 的缺了不挡（老作品可能没有）。
//   - idle：这个值算"没有活动"（原文，JSON 写法）；不在里面的值算有活动（has_discount），对象、数组（list 为真时只认数组）认不出。
type promotionKey struct {
	name     string
	required bool
	list     bool // 值是数组：空数组算没有活动，不空的算有活动，不是数组（含 null）认不出
	idle     []string
}

var promotionKeys = []promotionKey{
	{name: "discount_activity_status", required: true, idle: []string{`"init"`}},
	{name: "is_in_promotion_application", required: true, idle: []string{"false"}},
	{name: "is_joint_activity", idle: []string{"false"}},
	{name: "activity_only", idle: []string{"false"}},
	{name: "pe_activity_coupon", list: true},
}

// state 看详情里这个键：idle 没有活动；ok 为假时形状认不出。
func (k promotionKey) state(raw json.RawMessage, present bool) (idle, ok bool) {
	t := strings.TrimSpace(string(raw))
	switch {
	case !present || t == "":
		return !k.required, !k.required
	case k.list:
		var items []json.RawMessage
		if !strings.HasPrefix(t, "[") || json.Unmarshal(raw, &items) != nil {
			return false, false // null 也认不出（真机是空数组）
		}
		return len(items) == 0, true
	case slices.Contains(k.idle, t):
		return true, true
	case strings.HasPrefix(t, "{") || strings.HasPrefix(t, "["):
		return false, false
	}
	return false, true
}

// hasChannelPrice：详情里开了渠道价——other_channel_price 有值、不是 0，或者没有 other_channel_price 而 channel_price_rank 有值、
// 不是负数（mcdev_income 在账号能设渠道价时带这两个键）。两个键都没有就是没开：2026-12-10 读的 5 件在架手机版 add-ons 都没有这两个键
// （data\neprobe-works-20261210-052316.txt），它们在别处的真实形状没见过，见未核实。
func hasChannelPrice(d map[string]json.RawMessage) bool {
	other, hasOther := d["other_channel_price"]
	if hasOther && !emptyJSON(other) {
		n, ok := jsonInt(other)
		return !ok || n != 0
	}
	if rank, ok := d["channel_price_rank"]; ok && !emptyJSON(rank) {
		n, ok := jsonInt(rank)
		return !ok || n >= 0
	}
	return false
}

// rankPrice 是档位表里档位 rank 的钻石数。
func rankPrice(ranks []submissions.PriceRankOption, rank int64) (int64, bool) {
	for _, r := range ranks {
		if int64(r.Rank) == rank {
			return r.Price, true
		}
	}
	return 0, false
}

// adjacentRanks：档位 cur、want 两种口径都相邻（r19 H1）——下标差 1，并且按钻石数排好之后紧挨着（中间没有别的档；同价的不算相邻）。
// 网易的定价设置只说"快速改价只能改到相邻的价格档位"，按下标还是按价格没核实；真机的档位表不是按价格排的（300、600、1000、2000、
// 5000、10000、20000、1300、1600、3000、4000，见 internal/netease/formsettings.go），只按下标算会把 20000 → 1300 当成一档。平台取交集。
func adjacentRanks(ranks []submissions.PriceRankOption, cur, want int64) bool {
	if want-cur != 1 && cur-want != 1 {
		return false
	}
	pc, ok1 := rankPrice(ranks, cur)
	pw, ok2 := rankPrice(ranks, want)
	if !ok1 || !ok2 || pc == pw {
		return false
	}
	lo, hi := min(pc, pw), max(pc, pw)
	for _, r := range ranks {
		if r.Price > lo && r.Price < hi {
			return false
		}
	}
	return true
}

// priceChoices 是现在档位 cur 能改成的（两种口径都相邻的），按钻石数从低到高。
func priceChoices(ranks []submissions.PriceRankOption, cur int64) []PriceSet {
	out := []PriceSet{}
	for _, r := range ranks {
		if adjacentRanks(ranks, cur, int64(r.Rank)) {
			out = append(out, PriceSet{PriceType: "diamond", Price: r.Price, PriceRank: int64(r.Rank)})
		}
	}
	slices.SortFunc(out, func(a, b PriceSet) int { return int(a.Price - b.Price) })
	return out
}

// priceStepBlockers 是现价 cur → 要改成 want 的档位判断（ranks 是档位表）：现价在表里对不上（price_table_mismatch：现价的钻石数不是表里
// 那一档的，表旧了或档位的含义不是以为的那样，"相邻"和"这一档多少钱"都不可信）；同档同价（price_unchanged）；两种口径不都相邻
// （price_step_too_large）。
func priceStepBlockers(cur, want *PriceSet, ranks []submissions.PriceRankOption) []Blocker {
	if cur == nil || want == nil || cur.PriceType != "diamond" {
		return nil
	}
	if p, ok := rankPrice(ranks, cur.PriceRank); !ok || p != cur.Price {
		text := fmt.Sprintf("现价 %s 和平台的档位表对不上（表里没有档位 %d）", cur.text(), cur.PriceRank)
		if ok {
			text = fmt.Sprintf("现价 %s 和平台的档位表对不上（表里档位 %d 是 %d 钻石）", cur.text(), cur.PriceRank, p)
		}
		return []Blocker{{Code: "price_table_mismatch", Detail: text + "：档位表可能旧了，不改价"}}
	}
	if want.PriceRank == cur.PriceRank && want.Price == cur.Price {
		return []Blocker{{Code: "price_unchanged", Detail: "现价就是 " + cur.text() + "：不用改"}}
	}
	if !adjacentRanks(ranks, cur.PriceRank, want.PriceRank) {
		return []Blocker{{Code: "price_step_too_large", Detail: fmt.Sprintf("一次只能调一档：现在是 %s，要改成 %s——这两档按价格 / 按档位不都相邻"+
			"（平台只放行两种口径都相邻的）", cur.text(), want.text())}}
	}
	return nil
}

// priceBlockers 是改价写之前（或预览时）按刚读的列表状态、详情判断的；返回读到的现价（读不出时 nil）。want 是要改成的（预览没选
// 档位时 nil），ranks 是档位表（写之前是刚核对过新旧的那一份）。
func priceBlockers(status string, d map[string]json.RawMessage, want *PriceSet, ranks []submissions.PriceRankOption, now int64) (*PriceSet, []Blocker) {
	var out []Blocker
	add := func(code, detail string) { out = append(out, Blocker{Code: code, Detail: detail}) }
	if status != netease.ItemStatusOnline {
		add("status_not_allowed", fmt.Sprintf("网易上是「%s」：改价只对「%s」的作品", statusLabel(status), statusLabel(netease.ItemStatusOnline)))
	}
	cur, ok := detailPrice(d)
	switch {
	case !ok:
		add("price_shape_unknown", "详情里的定价读不出（price_type "+shortJSON(d["price_type"])+"、price "+shortJSON(d["price"])+"、price_rank "+
			shortJSON(d["price_rank"])+"）")
	case cur.PriceType != "diamond":
		add("price_type_fixed", "网易上的定价方式是「"+cur.PriceType+"」：只改钻石定价的档位，免费的不改价，也不改成免费")
	}
	raw, present := d["discount"]
	if n, ok := activeDiscounts(raw, present, now); !ok {
		add("price_shape_unknown", "详情里的限时折扣读不出（discount "+shortJSON(raw)+"）：不当成没有折扣")
	} else if n > 0 {
		add("has_discount", fmt.Sprintf("这件作品有 %d 段还没结束的限时折扣：这一版不改价（折扣跟着价格怎么变没见过）", n))
	}
	for _, k := range promotionKeys {
		raw, present := d[k.name]
		switch idle, ok := k.state(raw, present); {
		case !ok:
			add("price_shape_unknown", "详情里的 "+k.name+" 认不出（"+shortJSON(raw)+"）：不当成没有活动")
		case !idle:
			add("has_discount", "详情里的 "+k.name+" 是 "+shortJSON(raw)+"：网易自己的折扣活动、促销、联合活动期间不改价（会怎样没见过）")
		}
	}
	if hasChannelPrice(d) {
		add("has_channel_price", "这件作品开了渠道价（other_channel_price / channel_price_rank）：这一版不改价")
	}
	out = append(out, priceStepBlockers(cur, want, ranks)...)
	return cur, out
}

// priceTableBlocker 是这个账号的钻石档位表（表单配置）还没读到、没有档位时的 blocker price_options_unavailable；读到了 nil。
func (s *Store) priceTableBlocker(ctx context.Context, accountID int64) (*Blocker, error) {
	o, err := s.forms().FormOptions(ctx, accountID)
	if err != nil {
		return nil, err
	}
	if o.Status != submissions.SlotsReady || len(o.PriceRanks) == 0 {
		return &Blocker{Code: "price_options_unavailable", Detail: "这个网易账号的定价档位（表单配置）还没读到：等平台读到之后再改价"}, nil
	}
	return nil, nil
}

// priceWanted 把改价请求里的档位 rank、确认的钻石数 confirm 换成要发的定价：档位要在这个账号表单配置的钻石档位里（400 bad_price），
// confirm 要等于那一档的钻石数（400 bad_confirm_price；needConfirm 为假时——预览——可以不带）；校验同提交资料的定价
// （submissions.PriceProblem）。配置还没读到、没有钻石档位时给 blocker price_options_unavailable（want 为 nil）。ranks 是能选的档位。
func (s *Store) priceWanted(ctx context.Context, accountID int64, rank, confirm *int64, needConfirm bool) (*PriceSet, []submissions.PriceRankOption,
	*Blocker, error) {
	if b, err := s.priceTableBlocker(ctx, accountID); err != nil || b != nil {
		return nil, nil, b, err
	}
	o, err := s.forms().FormOptions(ctx, accountID)
	if err != nil {
		return nil, nil, nil, err
	}
	if rank == nil {
		if needConfirm {
			return nil, nil, nil, apperr.BadRequest("bad_price", "改价要带 price_rank（新的钻石档位）")
		}
		return nil, o.PriceRanks, nil, nil
	}
	var hit *submissions.PriceRankOption
	for i := range o.PriceRanks {
		if int64(o.PriceRanks[i].Rank) == *rank {
			hit = &o.PriceRanks[i]
		}
	}
	if hit == nil {
		return nil, nil, nil, apperr.BadRequest("bad_price", fmt.Sprintf("没有档位 %d：钻石定价的档位见预览的 price_ranks", *rank))
	}
	switch {
	case confirm == nil && needConfirm:
		return nil, nil, nil, apperr.BadRequest("bad_confirm_price", "改价要带 confirm_price（新价的钻石数）")
	case confirm != nil && *confirm != hit.Price:
		return nil, nil, nil, apperr.BadRequest("bad_confirm_price", fmt.Sprintf("confirm_price 是 %d，档位 %d 是 %d 钻石：看清档位再确认", *confirm, hit.Rank, hit.Price))
	}
	if p := submissions.PriceProblem("diamond", hit.Price, *rank, &o); p != "" {
		return nil, nil, nil, apperr.BadRequest("bad_price", p)
	}
	return &PriceSet{PriceType: "diamond", Price: hit.Price, PriceRank: *rank}, o.PriceRanks, nil, nil
}

// priceStartBlockers 是发起改价时按平台记的判断（不读网易）：平台记的价格对得上档位表里某一档时，同档（price_unchanged）、两种口径
// 不都相邻（price_step_too_large）。后台写之前按刚读的详情、核对过新旧的档位表再判断一次。
func priceStartBlockers(l *listingRow, want *PriceSet, ranks []submissions.PriceRankOption) []Blocker {
	if want == nil || l.priceType != "diamond" {
		return nil
	}
	for _, r := range ranks {
		if r.Price == l.price {
			return priceStepBlockers(&PriceSet{PriceType: "diamond", Price: r.Price, PriceRank: int64(r.Rank)}, want, ranks)
		}
	}
	return nil
}

// 网易定价设置里的改价规矩（2026-12-10 neprobe 0.8.8 --works-price 读到的定价设置原文，data\neprobe-works-20261210-052316.txt；
// 2026-12-09 的只读核实 R5 也读到过）：adjust_price_tip「快速修改价格功能只能修改上架临近
// 价格档位，并免除审核，修改调整后24小时后才可以再次修改」，price_rank_change_cd_count "3"、price_rank_change_cd_day "30"，看着是
// 30 天最多 3 次。平台只数得到自己做成的改价：在网易网页上改的不知道，网易拒绝时原文照给。
const (
	PriceCooldown    = 24 * time.Hour
	PriceQuota       = 3
	PriceQuotaWindow = 30 * 24 * time.Hour
	// PriceTableMaxAge：档位表（表单配置）比这更旧就在写之前现读一次（r19 M2）。
	PriceTableMaxAge = 24 * time.Hour
)

// PriceRules 是预览里给人看的改价规矩和这件作品平台记得的改价。
type PriceRules struct {
	CooldownHours    int    `json:"cooldown_hours" doc:"改后多少小时才能再改（网易定价设置的说法：24）"`
	Quota            int    `json:"quota" doc:"quota_days 天里最多改几次（网易定价设置：3）"`
	QuotaDays        int    `json:"quota_days" doc:"30"`
	LastChangedAt    *int64 `json:"last_changed_at" doc:"平台记得的上一次做成的改价的时刻（那次写的时刻）；没有时 null。在网易网页上改的平台不知道"`
	Changes30d       int    `json:"changes_30d" doc:"近 30 天平台做成了几次改价"`
	NextAllowedAt    *int64 `json:"next_allowed_at" doc:"按平台记得的，最早什么时候可以再改；此刻就能改时 null"`
	Warning          string `json:"warning" doc:"给人看的一句：改价后至少 24 小时不能改回"`
	Basis            string `json:"basis" doc:"规矩的出处"`
	PlatformOnlyNote string `json:"platform_only_note" doc:"只数得到平台做成的改价的说明"`
	// AdjustTip：b114。
	AdjustTip string `json:"adjust_tip" doc:"网易定价设置里 adjust_price_tip 的要点（去掉 HTML 的纯文字，最多 200 字），页面原样给人看；表单配置没读到时空串"`
}

// priceHistory 是作品 listingID 平台做成的改价（done）的时刻（那次写的时刻），新的在前；self 不算。
func priceHistory(ctx context.Context, q db.Querier, listingID, self int64) ([]int64, error) {
	rows, err := q.QueryContext(ctx, `SELECT COALESCE(written_at, finished_at, updated_at) FROM work_operations
		WHERE listing_id = ? AND kind = 'change_price' AND state = 'done' AND id <> ? ORDER BY 1 DESC`, listingID, self)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var at int64
		if err := rows.Scan(&at); err != nil {
			return nil, err
		}
		out = append(out, at)
	}
	return out, rows.Err()
}

// priceRules 按平台记得的改价算规矩（r19 M1）：24 小时内做成过 → price_cooldown；近 30 天做成了 3 次 → price_quota；都带最早可以再改的
// 时刻。
func priceRules(ctx context.Context, q db.Querier, listingID, self, now int64) (*PriceRules, []Blocker, error) {
	times, err := priceHistory(ctx, q, listingID, self)
	if err != nil {
		return nil, nil, err
	}
	r := &PriceRules{CooldownHours: int(PriceCooldown / time.Hour), Quota: PriceQuota, QuotaDays: int(PriceQuotaWindow / (24 * time.Hour)),
		Warning:          "改价后至少 24 小时不能改回（网易的定价设置：改后 24 小时才能再改，30 天最多 3 次）",
		Basis:            "网易的定价设置（2026-12-10 只读核实）：adjust_price_tip「快速修改价格功能只能修改上架临近价格档位，并免除审核，修改调整后24小时后才可以再次修改」，price_rank_change_cd_count 3、price_rank_change_cd_day 30",
		PlatformOnlyNote: "平台只数得到自己做成的改价；在网易网页上改的不知道，网易拒绝时原文照给"}
	var out []Blocker
	var next int64
	if len(times) > 0 {
		last := times[0]
		r.LastChangedAt = &last
		if until := last + int64(PriceCooldown/time.Second); now < until {
			next = until
			out = append(out, Blocker{Code: "price_cooldown", Detail: fmt.Sprintf("平台 %s 做成过一次改价：网易的定价设置说改后 24 小时才能再改，最早 %s",
				bjClock(last), bjClock(until))})
		}
	}
	window := now - int64(PriceQuotaWindow/time.Second)
	for _, at := range times {
		if at > window {
			r.Changes30d++
		}
	}
	if r.Changes30d >= PriceQuota {
		until := times[PriceQuota-1] + int64(PriceQuotaWindow/time.Second)
		next = max(next, until)
		out = append(out, Blocker{Code: "price_quota", Detail: fmt.Sprintf("近 30 天平台做成了 %d 次改价：网易的定价设置说 30 天最多 %d 次，最早 %s",
			r.Changes30d, PriceQuota, bjClock(until))})
	}
	if next > 0 {
		r.NextAllowedAt = &next
	}
	return r, out, nil
}

// bjClock 是北京时间的"MM-DD HH:MM"。
func bjClock(ts int64) string { return time.Unix(ts, 0).In(bj).Format("01-02 15:04") }

// formRefresher 是能现读一次表单配置的（formconfig.Store）。
type formRefresher interface {
	RefreshFormConfig(ctx context.Context, accountID int64) error
}

// freshPriceTable 是改价写之前用的档位表（r19 M2）：缓存的比 PriceTableMaxAge 旧（或者不知道什么时候读的）就现读一次（读请求，前台）；
// 读不到、还是没有档位 → blocker price_options_unavailable。
func (s *Store) freshPriceTable(ctx context.Context, accountID int64) ([]submissions.PriceRankOption, *Blocker) {
	unavailable := func(why string) *Blocker {
		return &Blocker{Code: "price_options_unavailable", Detail: "定价档位（表单配置）" + why + "：确认不了档位表，不改价"}
	}
	forms := s.forms()
	o, err := forms.FormOptions(ctx, accountID)
	if err != nil {
		return nil, unavailable("读不出（" + err.Error() + "）")
	}
	fresh := o.Status == submissions.SlotsReady && len(o.PriceRanks) > 0 && o.FetchedAt != nil &&
		s.now()-*o.FetchedAt <= int64(PriceTableMaxAge/time.Second)
	if fresh {
		return o.PriceRanks, nil
	}
	rf, ok := forms.(formRefresher)
	if !ok {
		return nil, unavailable("太旧了、平台这里现读不了")
	}
	if err := rf.RefreshFormConfig(accounts.Foreground(ctx), accountID); err != nil {
		return nil, unavailable("太旧了，现读一次没读成（" + err.Error() + "）")
	}
	if o, err = forms.FormOptions(ctx, accountID); err != nil || o.Status != submissions.SlotsReady || len(o.PriceRanks) == 0 {
		return nil, unavailable("现读之后还是没有")
	}
	return o.PriceRanks, nil
}

// 改价核对：价格对不上的说明开头（price_mismatch）。
const priceMismatchPrefix = "价格对不上："

// judgePrice 是改价写完（或核对时）按详情判断：三个价格字段都等于发出去的 → effective；都还是写之前的 → not_effective；别的
// unclear（price_mismatch）。
func judgePrice(o *opRow, after *PriceSet) (string, string) {
	want, before := priceOf(o.priceNew), priceOf(o.priceBefore)
	switch {
	case after == nil:
		return OutcomeUnclear, "详情里的定价读不出"
	case want != nil && *after == *want:
		return OutcomeEffective, "定价是 " + after.text()
	case before != nil && *after == *before:
		return OutcomeNotEffective, "定价还是 " + after.text()
	}
	text := priceMismatchPrefix + "读到 " + after.text()
	if want != nil {
		text += "，发出去的是 " + want.text()
	}
	return OutcomeUnclear, text
}

// readPrice 读这件作品的详情里的定价（改价写完、核对时）。
func (s *Store) readPrice(ctx context.Context, o *opRow) (*PriceSet, error) {
	raw, err := s.readDetail(ctx, o.accountID, o.platform, o.itemID)
	if err != nil {
		return nil, err
	}
	d, ok := jsonObject(raw)
	if !ok {
		return nil, nil
	}
	p, _ := detailPrice(d)
	return p, nil
}

// selfTestEffect 是自测、取消自测的 effect：拿第一次发之前读到的状态和此刻的比。
//   - 自测：状态变成 self_test / self_test_prepare → 生效；还是写之前的 → 没生效；别的看不出来。
//   - 取消自测：状态回到 init → 生效；还是写之前的 → 没生效；别的看不出来。
func selfTestEffect(kind, before, status string) (string, string, bool) {
	switch kind {
	case KindSelfTest:
		switch status {
		case netease.ItemStatusSelfTest, netease.ItemStatusSelfTestPrepare:
			return OutcomeEffective, "状态从「" + statusLabel(before) + "」变成了「" + statusLabel(status) + "」", true
		case before:
			return OutcomeNotEffective, "状态还是「" + statusLabel(status) + "」", true
		}
	case KindCancelSelfTest:
		switch status {
		case netease.ItemStatusInit:
			return OutcomeEffective, "状态从「" + statusLabel(before) + "」回到了「" + statusLabel(status) + "」", true
		case before:
			return OutcomeNotEffective, "状态还是「" + statusLabel(status) + "」", true
		}
	default:
		return "", "", false
	}
	return OutcomeUnclear, "状态从「" + statusLabel(before) + "」变成了「" + statusLabel(status) + "」：看不出来", true
}

// selfTestPriceUnverified 是这三种没有实证的写法。
func selfTestPriceUnverified(kind string, queue bool) []Unverified {
	switch kind {
	case KindSelfTest:
		out := []Unverified{{Key: "self-test-apply 的正文",
			How:   `PUT items/categories/pe/{作品}/self-test-apply，正文 {"is_check_apply": false, "self_test_pass_check": false（机审自测）/ true（免机审自测）}`,
			Basis: "mcdev_income resource_commands.dart L160-167（两个键都带）、resource_management_page.dart L290-294（免机审只带 self_test_pass_check）；MCDevManager ResourceApi.kt L77-81、ApplySelfTestDTO.kt（只带 self_test_pass_check，默认 false）；两份都只在 init 时给自测；真机没发过",
			Check: "发完读列表：状态变成 self_test（自测中）/ self_test_prepare（自测准备中）；详情的 item_real_status 是不是 100；被拒时看 errors"},
			{Key: "两种自测的差别",
				How:   "叫法照 mcdev_income 的页面（机审自测 / 免机审自测），平台不另作解释",
				Basis: "两份参考实现只有叫法和这一个布尔值，没有说明；网易的网页上怎么说没看过",
				Check: "第一次真自测时看网易网页上的说法，记进协议文档"}}
		if queue {
			out = append(out, Unverified{Key: "自测的确认排队（is_check_apply: true）",
				How:   "回复的 data 里 need_check_apply 为真就停在等确认排队；人确认之后同样的正文带 is_check_apply: true 再 PUT 一次（离第一次请求 3 分钟之后），再发之前先读列表，状态变了就不发、转成结果不明",
				Basis: "mcdev_income resource_commands.dart L160-178（自测带 is_check_apply、发完查排队 _checkQueue）；MCDevManager 不看；真机没遇到过",
				Check: "第一次遇到先别确认：先在网易的网页上看这件是不是已经在自测"})
		}
		return out
	case KindCancelSelfTest:
		return []Unverified{{Key: "cancel_self_test 的正文",
			How:   `PUT items/categories/pe/{作品}/cancel_self_test，正文 {}`,
			Basis: "mcdev_income mcdev_api.dart L333-350（changeResourceStatus：payload 为空时发 {}）；MCDevManager ResourceApi.kt L83-84（不带正文）；两份都在 self_test、self_test_prepare 时给取消；真机没发过",
			Check: "发完读列表：状态回到 init；被拒时看 errors"}}
	case KindChangePrice:
		return []Unverified{{Key: "change_price 的方法与正文",
			How:   `POST items/categories/pe/{作品}/change_price，正文 {"price": 钻石数, "price_rank": 档位, "price_type": "diamond"}`,
			Basis: "MCDevManager ResourceApi.kt L101-105、ChangePriceDTO.kt（POST，price、price_rank、price_type）、WorkManageViewModel.kt adjustPrice（只对已上架、不免费的，price_type 保持原来的）；mcdev_income resource_commands.dart _pricePayload、resource_api.dart resourcePostAction（POST，只对已上架、diamond / point 的）；真机没发过",
			Check: "发完读详情：price_type、price、price_rank 都是发出去的；状态变没变（改价要不要重新审核没见过）；被拒时看 errors"},
			{Key: "一次只能调一档（相邻的口径）",
				How:   "只放行两种口径都相邻的档：下标差 1，并且按钻石数排好之后紧挨着（中间没有别的档）；别的不发（price_step_too_large）。预览的 price_choices 只给这样的档",
				Basis: "网易的定价设置 adjust_price_tip「快速改价只能改到相邻的价格档位」，没说按下标还是按价格；真机的档位表不按价格排（300、600、1000、2000、5000、10000、20000、1300、1600、3000、4000），只按下标会把 20000 → 1300 当一档（r19 H1）；mcdev_income 按下标（ResourcePriceSettings.choices），MCDevManager 不限。两种口径都没核实，平台取交集",
				Check: "网易要是只按其中一种口径，以后放开另一种"},
			{Key: "档位表",
				How:   "写之前用的档位表要在 24 小时之内读到过，太旧就现读一次（读请求）；刚读的详情里现价要等于表里那一档的钻石数、要改成的那一档的钻石数要还是发起时确认的，对不上不发（price_table_mismatch）",
				Basis: "档位表是平台缓存的表单配置（internal/formconfig，24 小时读一次），不是刚读的（r19 M2）",
				Check: "遇到 price_table_mismatch 时看详情里的 price、price_rank 和定价设置的原文"},
			{Key: "限时折扣、折扣活动、促销、联合活动、渠道价",
				How:   "详情里没有 discount 键、或有还没结束的限时折扣（end_at 不早于此刻；还没开始的段也算）、discount_activity_status 不是字符串 \"init\"、is_in_promotion_application 不是布尔 false（这两个键没有、形状认不出也不发）、is_joint_activity / activity_only 不是布尔 false、pe_activity_coupon 不是空数组（这三个缺了不挡）——只认真机见过的这几个精确写法，别的写法（空串、\"0\"、0、null……）一律不发、开了渠道价（other_channel_price 不为 0，或 channel_price_rank 不为负；两个键都没有就是没开）的不改价",
				Basis: "2026-12-10 用 neprobe 0.8.8 --works-price 只读 5 件在架手机版 add-ons（data\\neprobe-works-20261210-052316.txt）：discount_activity_status 都是 \"init\"、is_in_promotion_application 都是 false、is_joint_activity 和 activity_only 都是 false、pe_activity_coupon 都是空数组、other_channel_price / channel_price_rank 都没有这个键；discount 是数组，一件有一段（begin_at / end_at 是 Unix 秒）。别的取值（活动进行中是什么样）没见过；两份参考实现改价时都不看这些",
				Check: "遇到挡住的作品时看详情里这几个键的原文"},
			{Key: "改价的冷却与次数",
				How:   "平台 24 小时内做成过改价的不发（price_cooldown），近 30 天平台已经做成 3 次的不发（price_quota），都带最早可以再改的时刻；在网易网页上改的平台不知道，网易拒绝时原文照给。写完读到的状态和写之前不一样时标 status_changed（设置说免审核）",
				Basis: "网易的定价设置（2026-12-10 neprobe 0.8.8 --works-price 读到的原文，data\\neprobe-works-20261210-052316.txt；2026-12-09 也读到过）：adjust_price_tip「快速修改价格功能只能修改上架临近价格档位，并免除审核，修改调整后24小时后才可以再次修改」，price_rank_change_cd_count \"3\"、price_rank_change_cd_day \"30\"——看着是 30 天最多 3 次，计数从什么时候起算没核实",
				Check: "第一次真改价时看网易的回复、改完的状态；改完 24 小时之内网页上的改价按钮是不是灰的"},
			{Key: "同步了电脑版的作品",
				How:   "照样只改手机版这一件；电脑版的价格跟不跟着变没见过",
				Basis: "两份参考实现改价都只发手机版的路径（mcdev_income 的 comp 另有一套，平台不做）",
				Check: "改完看电脑版那件的价格"}}
	}
	return nil
}

// selfTestPriceInput 检查自测、改价的输入（只有自测带 pass_check、只有改价带 price_rank / confirm_price：400）。
func selfTestPriceInput(in StartInput) error {
	if in.Kind != KindSelfTest && in.PassCheck {
		return apperr.BadRequest("bad_pass_check", "只有自测带 pass_check")
	}
	if in.Kind != KindChangePrice && (in.PriceRank != nil || in.ConfirmPrice != nil) {
		return apperr.BadRequest("bad_price", "只有改价带 price_rank、confirm_price")
	}
	return nil
}

// priceAudit 是审计详情里的定价（钻石数、档位；价格不是敏感信息）。
func priceAudit(detail map[string]any, key string, p *PriceSet) {
	if p != nil {
		detail[key] = map[string]any{"price_type": p.PriceType, "price": p.Price, "price_rank": p.PriceRank}
	}
}
