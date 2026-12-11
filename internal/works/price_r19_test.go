package works

// r19 评审（评 384a8e0，"评审九"）对改价的几条（b108）。复现搬自 r19 的探针，断言改成正确的行为。

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"arris/internal/submissions"
)

// mutForms 是可以中途换档位表、改读到的时刻的表单配置；refreshable 为真时还能现读（RefreshFormConfig：读到的时刻变成 now）。
type mutForms struct {
	mu          sync.Mutex
	prices      []int64
	fetchedAt   int64
	refreshable bool
	refreshFail bool
	refreshes   int
	now         func() time.Time
}

func (f *mutForms) FormOptions(context.Context, int64) (submissions.FormOptions, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	o := submissions.EmptyOptions(submissions.SlotsReady)
	at := f.fetchedAt
	o.FetchedAt = &at
	for i, p := range f.prices {
		o.PriceRanks = append(o.PriceRanks, submissions.PriceRankOption{Rank: i, Price: p})
	}
	return o, nil
}

func (f *mutForms) set(p ...int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.prices = p
}

// refreshingForms 在 mutForms 上加 RefreshFormConfig。
type refreshingForms struct{ *mutForms }

func (f refreshingForms) RefreshFormConfig(context.Context, int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.refreshes++
	if f.refreshFail {
		return errors.New("网易返回错误（HTTP 502）")
	}
	f.fetchedAt = f.now().Unix()
	return nil
}

// realTable 是真机的档位表（internal/netease/formsettings.go 的注释：不按价格排）。
var realTable = []int64{300, 600, 1000, 2000, 5000, 10000, 20000, 1300, 1600, 3000, 4000}

func realEnv(t *testing.T, price, rank int64) (*env, *mutForms) {
	t.Helper()
	e := priceEnv(t)
	f := &mutForms{prices: realTable, fetchedAt: e.clock.Now().Unix()}
	e.s.Forms = f
	e.exec(`UPDATE listings SET price = ? WHERE id = 1`, price)
	e.ne.detail[item1] = priceDetail(price, rank, "")
	return e, f
}

// H1（原 TestR19RealTableAdjacency）：只放行下标、价格两种口径都相邻的档。真机的表里 20000（档位 6）只能到 10000；1000（档位 2）
// 只能到 600；2000（档位 3）哪儿也去不了；1300（档位 7）只能到 1600。20000 → 1300 发起时就挡（平台记的现价对得上），平台记的对不上
// 时后台按刚读的详情挡，都不发。
func TestPriceRealTableAdjacency(t *testing.T) {
	for _, c := range []struct {
		price, rank int64
		want        string
	}{{20000, 6, "10000"}, {1000, 2, "600"}, {2000, 3, ""}, {1300, 7, "1600"}, {300, 0, "600"}, {3000, 9, "4000"}, {1600, 8, "1300"}} {
		e, _ := realEnv(t, c.price, c.rank)
		p, err := e.s.Preview(e.ctx, e.op, 1, StartInput{Kind: KindChangePrice})
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, ch := range p.PriceChoices {
			got = append(got, itoa(ch.Price))
		}
		if strings.Join(got, ",") != c.want {
			t.Errorf("现价 %d（档位 %d）：能改成 %v，want %s", c.price, c.rank, got, c.want)
		}
	}
	e, _ := realEnv(t, 20000, 6)
	_, err := e.s.Start(e.ctx, e.op, 1, StartInput{Kind: KindChangePrice, PriceRank: i64(7), ConfirmPrice: i64(1300)})
	wantBlocked(t, err, "price_step_too_large")
	e.exec(`UPDATE listings SET price = 0 WHERE id = 1`) // 平台记的现价对不上档位表：发起时不挡，后台按详情挡
	v, err := e.s.Start(e.ctx, e.op, 1, StartInput{Kind: KindChangePrice, PriceRank: i64(7), ConfirmPrice: i64(1300)})
	if err != nil {
		t.Fatal(err)
	}
	e.run()
	if v = e.get(1, v.ID); v.State != StateFailed || v.ErrorCode != "price_step_too_large" || !strings.Contains(v.Reason, "按价格 / 按档位不都相邻") ||
		len(e.ne.writes) != 0 {
		t.Fatalf("20000 → 1300：%s %s %q", v.State, v.ErrorCode, v.Reason)
	}
	e2, _ := realEnv(t, 10000, 5)
	v, err = e2.s.Start(e2.ctx, e2.op, 1, StartInput{Kind: KindChangePrice, PriceRank: i64(6), ConfirmPrice: i64(20000)})
	if err != nil {
		t.Fatal(err)
	}
	e2.run()
	if v = e2.get(1, v.ID); v.State != StateDone {
		t.Fatalf("10000 → 20000：%s %s %q", v.State, v.ErrorCode, v.Reason)
	}
}

// M2（原 TestR19TableMismatch、TestR19TableChangedAfterStart）：刚读的详情里现价不是档位表里那一档的钻石数 → price_table_mismatch；
// 发起之后表变了，以真发时的表为准，发起时确认的钻石数对不上 → price_table_mismatch。都不发。
func TestPriceTableMismatch(t *testing.T) {
	e := priceEnv(t)
	e.exec(`UPDATE listings SET price = 500 WHERE id = 1`)
	e.ne.detail[item1] = priceDetail(500, 1, "") // 缓存的表里档位 1 是 600
	p, err := e.s.Preview(e.ctx, e.op, 1, StartInput{Kind: KindChangePrice, PriceRank: i64(2)})
	if err != nil || !hasBlocker(p.Blockers, "price_table_mismatch") || len(p.PriceChoices) != 0 {
		t.Fatalf("预览：%v %+v %+v", err, p.Blockers, p.PriceChoices)
	}
	v, _ := e.s.Start(e.ctx, e.op, 1, StartInput{Kind: KindChangePrice, PriceRank: i64(1), ConfirmPrice: i64(600)})
	e.run()
	if v = e.get(1, v.ID); v.State != StateFailed || v.ErrorCode != "price_table_mismatch" || len(e.ne.writes) != 0 {
		t.Fatalf("同档不同价：%s %s %q", v.State, v.ErrorCode, v.Reason)
	}

	e2 := priceEnv(t)
	f := &mutForms{prices: []int64{300, 600, 1000, 2000}, fetchedAt: e2.clock.Now().Unix()}
	e2.s.Forms = f
	v, err = e2.s.Start(e2.ctx, e2.op, 1, StartInput{Kind: KindChangePrice, PriceRank: i64(2), ConfirmPrice: i64(1000)})
	if err != nil {
		t.Fatal(err)
	}
	f.set(300, 600, 1200, 2000)
	e2.run()
	if v = e2.get(1, v.ID); v.State != StateFailed || v.ErrorCode != "price_table_mismatch" || !strings.Contains(v.Reason, "档位 2 是 1200") ||
		len(e2.ne.writes) != 0 {
		t.Fatalf("发起之后表变了：%s %s %q", v.State, v.ErrorCode, v.Reason)
	}
}

// M2：档位表超过 24 小时没读成：写之前现读一次（读到了照常发）；现读不了、读失败 → price_options_unavailable，不发。
func TestPriceTableStale(t *testing.T) {
	for name, c := range map[string]struct {
		refreshable, fail bool
		state, code       string
		refreshes         int
	}{
		"现读成了": {true, false, StateDone, "", 1},
		"现读失败": {true, true, StateFailed, "price_options_unavailable", 1},
		"现读不了": {false, false, StateFailed, "price_options_unavailable", 0},
	} {
		e := priceEnv(t)
		f := &mutForms{prices: []int64{300, 600, 1000, 2000}, fetchedAt: e.clock.Now().Add(-25 * time.Hour).Unix(), refreshFail: c.fail,
			now: e.clock.Now}
		if c.refreshable {
			e.s.Forms = refreshingForms{f}
		} else {
			e.s.Forms = f
		}
		v, err := e.s.Start(e.ctx, e.op, 1, StartInput{Kind: KindChangePrice, PriceRank: i64(2), ConfirmPrice: i64(1000)})
		if err != nil {
			t.Fatalf("%s 发起：%v", name, err)
		}
		e.run()
		if v = e.get(1, v.ID); v.State != c.state || v.ErrorCode != c.code || f.refreshes != c.refreshes {
			t.Errorf("%s：%s %s %q 现读 %d 次", name, v.State, v.ErrorCode, v.Reason, f.refreshes)
		}
	}
}

// M3（原 TestR19PromotionKeys）：网易的折扣活动 / 促销申请键不是闲着的值 → has_discount（说明里写读到的键和值）；没有 discount 键、
// 没有促销键、形状认不出 → price_shape_unknown。闲着只认真机见过的精确写法（b117：字符串 "init"、布尔 false）；以前兼容的空串、
// "0"、0、null、"false" 都不放行。
func TestPricePromotionKeys(t *testing.T) {
	idle := func(status, promo string) string {
		s := strings.Replace(priceDetail(600, 1, ""), `"discount_activity_status":"init"`, `"discount_activity_status":`+status, 1)
		return strings.Replace(s, `"is_in_promotion_application":false`, `"is_in_promotion_application":`+promo, 1)
	}
	for name, c := range map[string]struct {
		detail, code, text string
	}{
		"折扣活动中":             {idle(`"1"`, "false"), "has_discount", `discount_activity_status 是 "1"`},
		"促销申请中":             {idle(`""`, "true"), "has_discount", "is_in_promotion_application 是 true"},
		"没有 discount":       {strings.Replace(priceDetail(600, 1, ""), `"discount":[],`, ``, 1), "price_shape_unknown", "discount"},
		"discount 是 null":   {strings.Replace(priceDetail(600, 1, ""), `"discount":[]`, `"discount":null`, 1), "price_shape_unknown", "discount"},
		"没有活动键":             {strings.Replace(priceDetail(600, 1, ""), `"discount_activity_status":"init",`, ``, 1), "price_shape_unknown", "discount_activity_status"},
		"活动键是对象":            {idle(`{"a":1}`, "false"), "price_shape_unknown", "discount_activity_status"},
		"旧的兼容值：空串":          {idle(`""`, "false"), "has_discount", `discount_activity_status 是 ""`},
		"旧的兼容值：\"0\"":       {idle(`"0"`, "false"), "has_discount", `discount_activity_status 是 "0"`},
		"旧的兼容值：数字 0":        {idle(`0`, "false"), "has_discount", "discount_activity_status 是 0"},
		"旧的兼容值：null":        {idle(`null`, "false"), "has_discount", "discount_activity_status 是 null"},
		"旧的兼容值：false":       {idle(`false`, "false"), "has_discount", "discount_activity_status 是 false"},
		"促销键 null":          {idle(`"init"`, "null"), "has_discount", "is_in_promotion_application 是 null"},
		"促销键 0":             {idle(`"init"`, "0"), "has_discount", "is_in_promotion_application 是 0"},
		"促销键 \"false\"":     {idle(`"init"`, `"false"`), "has_discount", `is_in_promotion_application 是 "false"`},
		"真机的样子（init、false）": {idle(`"init"`, "false"), "", ""},
	} {
		e := priceEnv(t)
		v, err := e.s.Start(e.ctx, e.op, 1, StartInput{Kind: KindChangePrice, PriceRank: i64(2), ConfirmPrice: i64(1000)})
		if err != nil {
			t.Fatalf("%s 发起：%v", name, err)
		}
		e.ne.detail[item1] = c.detail
		e.run()
		v = e.get(1, v.ID)
		if c.code == "" {
			if v.State != StateDone {
				t.Errorf("%s：%s %s %q", name, v.State, v.ErrorCode, v.Reason)
			}
			continue
		}
		if v.State != StateFailed || v.ErrorCode != c.code || !strings.Contains(v.Reason, c.text) || len(e.ne.writes) != 0 {
			t.Errorf("%s：%s %s %q", name, v.State, v.ErrorCode, v.Reason)
		}
	}
}

// M1（原 TestR19SecondChangeWithin24h）：平台 24 小时内做成过改价 → price_cooldown（最早 24 小时之后）；近 30 天平台做成了 3 次 →
// price_quota。预览里给出规矩、上一次改价的时刻、近 30 天的次数、最早可以再改的时刻和"改价后至少 24 小时不能改回"。
func TestPriceCooldownQuota(t *testing.T) {
	e := priceEnv(t)
	p, _ := e.s.Preview(e.ctx, e.op, 1, StartInput{Kind: KindChangePrice})
	if p.PriceRules == nil || p.PriceRules.CooldownHours != 24 || p.PriceRules.Quota != 3 || p.PriceRules.QuotaDays != 30 ||
		p.PriceRules.LastChangedAt != nil || p.PriceRules.NextAllowedAt != nil || !strings.Contains(p.PriceRules.Warning, "24 小时不能改回") {
		t.Fatalf("规矩：%+v", p.PriceRules)
	}
	v, _ := e.s.Start(e.ctx, e.op, 1, StartInput{Kind: KindChangePrice, PriceRank: i64(2), ConfirmPrice: i64(1000)})
	e.run()
	if v = e.get(1, v.ID); v.State != StateDone {
		t.Fatalf("第一次：%+v", v)
	}
	written := *v.WrittenAt
	e.clock.Advance(time.Hour)
	_, err := e.s.Start(e.ctx, e.op, 1, StartInput{Kind: KindChangePrice, PriceRank: i64(1), ConfirmPrice: i64(600)})
	wantBlocked(t, err, "price_cooldown")
	p, _ = e.s.Preview(e.ctx, e.op, 1, StartInput{Kind: KindChangePrice})
	if p.PriceRules.LastChangedAt == nil || *p.PriceRules.LastChangedAt != written || p.PriceRules.Changes30d != 1 ||
		p.PriceRules.NextAllowedAt == nil || *p.PriceRules.NextAllowedAt != written+24*3600 || !hasBlocker(p.Blockers, "price_cooldown") {
		t.Fatalf("冷却中：%+v %+v", p.PriceRules, p.Blockers)
	}
	e.clock.Advance(24 * time.Hour)
	if _, err := e.s.Start(e.ctx, e.op, 1, StartInput{Kind: KindChangePrice, PriceRank: i64(1), ConfirmPrice: i64(600)}); err != nil {
		t.Fatalf("过了 24 小时：%v", err)
	}

	e2 := priceEnv(t)
	now := e2.clock.Now().Unix()
	for i, ago := range []int64{2, 10, 20} {
		e2.exec(`INSERT INTO work_operations (listing_id, account_id, platform, item_id, kind, state, written_at, created_at, updated_at)
			VALUES (1, 1, 'pe', ?, 'change_price', 'done', ?, 0, 0)`, item1, now-ago*24*3600)
		_ = i
	}
	_, err = e2.s.Start(e2.ctx, e2.op, 1, StartInput{Kind: KindChangePrice, PriceRank: i64(2), ConfirmPrice: i64(1000)})
	wantBlocked(t, err, "price_quota")
	p, _ = e2.s.Preview(e2.ctx, e2.op, 1, StartInput{Kind: KindChangePrice})
	if p.PriceRules.Changes30d != 3 || p.PriceRules.NextAllowedAt == nil || *p.PriceRules.NextAllowedAt != now-20*24*3600+30*24*3600 {
		t.Fatalf("次数：%+v", p.PriceRules)
	}
}

// 自测的确认排队：确认之前状态变了，说明里说"第一次自测申请可能已经生效"（提审时说"第一次提审"）。
func TestSelfTestConfirmWording(t *testing.T) {
	e := newEnv(t)
	e.ne.script = []string{"queue"}
	v := e.start(1, KindSelfTest, "")
	e.run()
	e.clock.Advance(ConfirmWait)
	if _, err := e.s.ConfirmQueue(e.ctx, e.op, 1, v.ID); err != nil {
		t.Fatal(err)
	}
	e.ne.set(item1, "self_test_prepare", "")
	e.run()
	if v = e.get(1, v.ID); v.ErrorCode != "changed_before_confirm" || !strings.Contains(v.Reason, "第一次自测申请可能已经生效") {
		t.Fatalf("%+v", v)
	}
}

// b114：按 2026-12-10 读的 5 件在架作品（data\neprobe-works-20261210-052316.txt）定的"没有活动"——discount_activity_status 是 "init"、
// is_in_promotion_application、is_joint_activity、activity_only 是 false、pe_activity_coupon 是空数组——照常发；别的值不发
// （has_discount，说明里写是哪个键、什么值）；is_joint_activity、activity_only、pe_activity_coupon 缺了不挡；折扣段按真机的形状（begin_at /
// end_at 是 Unix 秒），还没开始的段也挡；两个渠道价的键都没有就是没开。
func TestPriceActivityKeysReal(t *testing.T) {
	base := priceDetail(600, 1, "")
	now := int64(1_800_000_000)
	for name, c := range map[string]struct {
		detail, code, text string
	}{
		"真机的样子":    {base, "", ""},
		"活动状态是别的":  {strings.Replace(base, `"discount_activity_status":"init"`, `"discount_activity_status":"running"`, 1), "has_discount", `discount_activity_status 是 "running"`},
		"联合活动":     {strings.Replace(base, `"is_joint_activity":false`, `"is_joint_activity":true`, 1), "has_discount", "is_joint_activity 是 true"},
		"只在活动里卖":   {strings.Replace(base, `"activity_only":false`, `"activity_only":true`, 1), "has_discount", "activity_only 是 true"},
		"有活动券":     {strings.Replace(base, `"pe_activity_coupon":[]`, `"pe_activity_coupon":[{"id":1}]`, 1), "has_discount", "pe_activity_coupon"},
		"活动券认不出":   {strings.Replace(base, `"pe_activity_coupon":[]`, `"pe_activity_coupon":"x"`, 1), "price_shape_unknown", "pe_activity_coupon"},
		"三个可选键都没有": {strings.NewReplacer(`"is_joint_activity":false,`, ``, `"activity_only":false,`, ``, `"pe_activity_coupon":[],`, ``).Replace(base), "", ""},
		// b117：可选键在的时候也只认真机见过的写法（布尔 false、空数组）。
		"联合活动键是 0":     {strings.Replace(base, `"is_joint_activity":false`, `"is_joint_activity":0`, 1), "has_discount", "is_joint_activity 是 0"},
		"只在活动里卖是 null": {strings.Replace(base, `"activity_only":false`, `"activity_only":null`, 1), "has_discount", "activity_only 是 null"},
		"活动券是 null":    {strings.Replace(base, `"pe_activity_coupon":[]`, `"pe_activity_coupon":null`, 1), "price_shape_unknown", "pe_activity_coupon"},
		"还没开始的折扣段": {strings.Replace(base, `"discount":[]`, `"discount":[{"begin_at":`+itoa(now+86400)+`,"discount":75,"end_at":`+itoa(now+2*86400)+
			`,"is_activity_discount":0,"vip_discount":75}]`, 1), "has_discount", "限时折扣"},
		"到 2030 年的折扣段": {strings.Replace(base, `"discount":[]`, `"discount":[{"begin_at":1790784000,"discount":75,"end_at":1919779199,"is_activity_discount":0,"vip_discount":75}]`, 1),
			"has_discount", "限时折扣"},
	} {
		if strings.Contains(c.detail, "other_channel_price") || strings.Contains(c.detail, "channel_price_rank") {
			t.Fatal("假详情里不该有渠道价的键（真机都没有）")
		}
		e := priceEnv(t)
		v, err := e.s.Start(e.ctx, e.op, 1, StartInput{Kind: KindChangePrice, PriceRank: i64(2), ConfirmPrice: i64(1000)})
		if err != nil {
			t.Fatalf("%s 发起：%v", name, err)
		}
		e.ne.detail[item1] = c.detail
		e.run()
		v = e.get(1, v.ID)
		if c.code == "" {
			if v.State != StateDone {
				t.Errorf("%s：%s %s %q", name, v.State, v.ErrorCode, v.Reason)
			}
			continue
		}
		if v.State != StateFailed || v.ErrorCode != c.code || !strings.Contains(v.Reason, c.text) || len(e.ne.writes) != 0 {
			t.Errorf("%s：%s %s %q", name, v.State, v.ErrorCode, v.Reason)
		}
	}
}

// b114：预览的 price_rules 带上网易定价设置里 adjust_price_tip 的要点（去掉 HTML 的纯文字，最多 200 字）。
func TestPriceRulesAdjustTip(t *testing.T) {
	e := priceEnv(t)
	e.s.Forms = fakeForms{ready: true, tip: "<p> 钻石组件：快速修改价格功能只能修改上架临近价格档位，并免除审核，修改调整后24小时后才可以再次修改，修改时需要满足价格档位要求，价格档位规则请看文档→<a href=\"https://example.invalid/doc.html\">《资源定价规则说明》</a>&nbsp; </p> <p> 绿宝石组件：快速面审改价支持调整为10~5000绿宝石，并免除审核，调整后24小时后可再次调整 </p>"}
	p, err := e.s.Preview(e.ctx, e.op, 1, StartInput{Kind: KindChangePrice})
	if err != nil || p.PriceRules == nil {
		t.Fatal(err)
	}
	tip := p.PriceRules.AdjustTip
	if !strings.HasPrefix(tip, "钻石组件：快速修改价格功能只能修改上架临近价格档位") || strings.ContainsAny(tip, "<>") || strings.Contains(tip, "href") ||
		len([]rune(tip)) > 201 || !strings.Contains(tip, "《资源定价规则说明》") {
		t.Fatalf("要点：%q", tip)
	}
	e.s.Forms = fakeForms{ready: true}
	if p, _ = e.s.Preview(e.ctx, e.op, 1, StartInput{Kind: KindChangePrice}); p.PriceRules.AdjustTip != "" {
		t.Fatalf("没有时空串：%q", p.PriceRules.AdjustTip)
	}
}
