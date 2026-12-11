package submissions

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

// day 是今天（北京日期，按测试时钟）往后 n 天那一天的 0 点。
func (e *env) day(n int) int64 { return dayBegin(e.clock.Now().Unix()) + int64(n)*daySeconds }

// seg 是从今天往后第 from 天到第 to 天（含）的一段折扣。
func (e *env) seg(from, to int, discount int) string {
	return fmt.Sprintf(`{"begin_at":%d,"end_at":%d,"discount":%d,"vip_discount":%d}`, e.day(from), e.day(to+1)-1, discount, discount)
}

func segs(list ...string) string { return "[" + strings.Join(list, ",") + "]" }

// 北京日期的日界：真机那一段（2024-01-31 0 点到 2024-03-01 23:59:59）正好落在日界上；测试时钟 1800000000 是北京 16 点。
func TestDiscountDayBounds(t *testing.T) {
	if !isDayBegin(1706630400) || !isDayEnd(1709308799) || isDayBegin(1706630401) || isDayEnd(1709308800) {
		t.Fatal("真机那一段")
	}
	if got := dayBegin(1_800_000_000); got != 1_800_000_000-16*3600 {
		t.Fatalf("今天 0 点：%d", got)
	}
	if got := dayBegin(1_800_000_000 - 16*3600 - 1); got != 1_800_000_000-16*3600-daySeconds {
		t.Fatalf("昨天 23:59:59 所在那天：%d", got)
	}
}

// 资料的 discount：保存时只查形状（400 bad_discount）；存成按 begin_at 排好的 [{begin_at, end_at, discount, vip_discount}]，
// vip_discount 没带时等于 discount；is_activity_discount 不让客户端填；最多 10 段；空数组照存，null 删掉这个键。
func TestDiscountShape(t *testing.T) {
	e := newEnv(t)
	sub := e.newDraft(e.owner, KindNew, 0)
	eleven := segs(slices.Repeat([]string{`{"begin_at":1,"end_at":2,"discount":60}`}, MaxDiscountSegments+1)...)
	for _, v := range []string{`"x"`, `{}`, `[1]`, `[null]`, `[{"begin_at":1,"end_at":2}]`, `[{"begin_at":"1","end_at":2,"discount":60}]`,
		`[{"begin_at":1.5,"end_at":2,"discount":60}]`, `[{"begin_at":1,"end_at":2,"discount":101}]`, `[{"begin_at":-1,"end_at":2,"discount":60}]`,
		`[{"begin_at":1,"end_at":2,"discount":60,"vip_discount":"60"}]`, `[{"begin_at":1,"end_at":2,"discount":60,"is_activity_discount":0}]`,
		eleven} {
		_, err := e.save(e.owner, sub.ID, rawPatch(FieldDiscount, v))
		wantCode(t, err, "bad_discount")
	}
	v := e.mustSave(e.owner, sub.ID, rawPatch(FieldDiscount,
		`[{"discount":80,"end_at":200,"begin_at":100},{"begin_at":0,"end_at":50,"discount":70,"vip_discount":70}]`))
	if got := string(v.Form[FieldDiscount]); got != `[{"begin_at":0,"end_at":50,"discount":70,"vip_discount":70},{"begin_at":100,"end_at":200,"discount":80,"vip_discount":80}]` {
		t.Fatalf("%s", got)
	}
	ten := segs(slices.Repeat([]string{`{"begin_at":1,"end_at":2,"discount":60}`}, MaxDiscountSegments)...)
	e.mustSave(e.owner, sub.ID, rawPatch(FieldDiscount, ten))
	if v = e.mustSave(e.owner, sub.ID, rawPatch(FieldDiscount, `[]`)); string(v.Form[FieldDiscount]) != `[]` {
		t.Fatalf("空数组：%s", v.Form[FieldDiscount])
	}
	if v = e.mustSave(e.owner, sub.ID, rawPatch(FieldDiscount, `null`)); v.Form[FieldDiscount] != nil {
		t.Fatalf("null：%s", v.Form)
	}
}

// 提交审批时查折扣（blockers 的 discount，归"不符"那一段）：每条规则的边界；配置没读到时不查；options.discount 给出全局限制。
func TestDiscountRules(t *testing.T) {
	e := newEnv(t)
	opts := readyOptions()
	// 第三档：价格不是整百，折后价向下取整（1001 × 65% = 650.65 → 650）。
	opts.PriceRanks = append(opts.PriceRanks, PriceRankOption{Rank: 2, Price: 1001, MinDiamond: 650, CanUseDiscount: true, MinDiscount: 60})
	src := &fakeOptions{o: opts}
	e.s.Forms = src
	sub := e.newDraft(e.owner, KindNew, 0)
	e.mustUpload(e.owner, sub.ID, RolePackage, nil, "包.zip", zipBytes(t, map[string]string{"a": "1"}))
	e.mustUpload(e.owner, sub.ID, RoleVideo, nil, "v.mp4", mp4Bytes(defaultMP4()))
	e.mustUpload(e.owner, sub.ID, RoleVideoCover, nil, "c.png", pngBytes(t, VideoCoverWidth, VideoCoverHeight))
	e.mustSave(e.owner, sub.ID, rawPatch(FieldItemName, `"齿轮工坊"`, FieldInfo, `"<p>介绍</p>"`, FieldSubType, `6`, FieldModSecondType, `202`,
		FieldModVersion, `"2.7"`, FieldLabels, `[106,209]`, FieldPriceType, `"diamond"`, FieldPrice, `600`, FieldPriceRank, `1`))
	check := func(discount, want string) {
		t.Helper()
		v := e.mustSave(e.owner, sub.ID, rawPatch(FieldDiscount, discount))
		if want == "" {
			if len(v.Blockers) != 0 {
				t.Fatalf("%s：%v", discount, v.Blockers)
			}
			return
		}
		if !slices.Equal(v.Blockers, []string{"discount"}) {
			t.Fatalf("%s：%v", discount, v.Blockers)
		}
		_, err := e.s.Submit(e.ctx, e.owner, sub.ID, v.Revision)
		wantCode(t, err, "submission_incomplete")
		if err.Error() != "不符："+want {
			t.Fatalf("%s：%v，want 不符：%s", discount, err, want)
		}
	}
	at := func(begin, end int64, discount, vip int) string {
		return fmt.Sprintf(`[{"begin_at":%d,"end_at":%d,"discount":%d,"vip_discount":%d}]`, begin, end, discount, vip)
	}
	// 折扣的范围：[该档的 min_discount, 99]。
	check(segs(e.seg(0, 6, 60)), "")
	check(segs(e.seg(0, 6, 59)), "折扣：最低 60")
	check(segs(e.seg(0, 6, 99)), "")
	check(segs(e.seg(0, 6, 100)), "折扣：最高 99")
	check(`[]`, "")
	check(at(e.day(0), e.day(7)-1, 70, 80), "折扣：会员折扣要与折扣相同")
	// 起止：北京日期的 0 点和 23:59:59、开始不晚于结束、不能已经结束、新加的一段不能从过去开始；正好是今天那一天可以。
	check(at(e.day(0)+1, e.day(7)-1, 70, 70), "折扣：起止不是整天（北京时间）")
	check(at(e.day(0), e.day(7), 70, 70), "折扣：起止不是整天（北京时间）")
	check(at(e.day(0)-8*3600, e.day(7)-8*3600-1, 70, 70), "折扣：起止不是整天（北京时间）") // UTC 的日界不算
	check(at(e.day(2), e.day(2)-1, 70, 70), "折扣：开始晚于结束")
	check(segs(e.seg(-3, -1, 60)), "折扣：已经结束")
	check(segs(e.seg(-1, 3, 60)), "折扣：开始早于今天")
	check(segs(e.seg(0, 0, 60)), "")
	// 几段：互不重叠（首尾相接可以）；几条一起说。
	check(segs(e.seg(0, 2, 60), e.seg(2, 4, 70)), "折扣：时间重叠")
	check(segs(e.seg(0, 1, 60), e.seg(2, 3, 70)), "")
	check(segs(e.seg(5, 9, 60), e.seg(0, 20, 70)), "折扣：时间重叠")
	check(segs(e.seg(0, 2, 59), e.seg(1, 3, 70)), "折扣：最低 60，时间重叠")
	// 折后价不能低于该档的 min_diamond（向下取整之后比）。
	e.mustSave(e.owner, sub.ID, rawPatch(FieldPrice, `1001`, FieldPriceRank, `2`))
	check(segs(e.seg(0, 6, 65)), "")
	check(segs(e.seg(0, 6, 64)), "折扣：折后最低 650 钻石")
	// 不能打折的档、免费带了折扣。
	e.mustSave(e.owner, sub.ID, rawPatch(FieldPrice, `300`, FieldPriceRank, `0`))
	check(segs(e.seg(0, 6, 90)), "折扣：这一档不能打折")
	e.mustSave(e.owner, sub.ID, rawPatch(FieldPriceType, `"free"`, FieldPrice, `0`, FieldPriceRank, `null`))
	check(segs(e.seg(0, 6, 90)), "折扣：免费不能打折")
	// 代号排在 price 后面；detail 里"不符"在前、短话在后。
	v := e.mustSave(e.owner, sub.ID, rawPatch(FieldPrice, `10`))
	if !slices.Equal(v.Blockers, []string{"price", "discount"}) {
		t.Fatalf("%v", v.Blockers)
	}
	if _, err := e.s.Submit(e.ctx, e.owner, sub.ID, v.Revision); err == nil || err.Error() != "不符：折扣：免费不能打折；免费的价格要是 0" {
		t.Fatalf("%v", err)
	}
	// 钻石但档位没选：price 挡着，折扣不另说。
	v = e.mustSave(e.owner, sub.ID, rawPatch(FieldPriceType, `"diamond"`, FieldPrice, `600`))
	if !slices.Equal(v.Blockers, []string{"price"}) {
		t.Fatalf("没选档位：%v", v.Blockers)
	}
	// options.discount：全局限制，配置没读到时也给；配置没读到时不查。
	o, err := e.s.OptionsFor(e.ctx, &v.Submission)
	if err != nil || o.Discount != (DiscountLimits{Max: 99, MaxSegments: MaxDiscountSegments, UTCOffset: 28800, TodayBeginAt: e.day(0)}) {
		t.Fatalf("%+v %v", o.Discount, err)
	}
	src.put(emptyOptions(SlotsFailed))
	e.mustSave(e.owner, sub.ID, rawPatch(FieldPriceRank, `1`, FieldDiscount, segs(e.seg(-3, -1, 10))))
	if v = e.get(e.owner, sub.ID); len(v.Blockers) != 0 {
		t.Fatalf("配置没读到：%v", v.Blockers)
	}
	if o, _ = e.s.OptionsFor(e.ctx, &v.Submission); o.Discount.Max != 99 || o.Discount.TodayBeginAt != e.day(0) {
		t.Fatalf("%+v", o.Discount)
	}
	// 过了北京时间的午夜："今天"跟着变。
	src.put(opts)
	e.mustSave(e.owner, sub.ID, rawPatch(FieldDiscount, segs(e.seg(0, 0, 60))))
	e.clock.Advance(8*time.Hour + time.Second)
	if v = e.get(e.owner, sub.ID); !slices.Equal(v.Blockers, []string{"discount"}) {
		t.Fatalf("昨天的一段：%v", v.Blockers)
	}
}

// 更新：现状里的折扣（不含平台活动的段）预填进资料；price_locked 不锁折扣——只加、改、去掉折扣都放行；网易上已有、原样没动
// 的那段（哪怕已经结束）不查；改网易上已有那段的折扣、结束日期时开始日可以在过去；平台活动的段只读、另给（activity_discounts）。
func TestDiscountUpdate(t *testing.T) {
	e := newEnv(t)
	e.manualBases = true
	fb := &fakeBases{}
	past := `{"begin_at":1706630400,"end_at":1709308799,"discount":60,"vip_discount":60}`
	act := fmt.Sprintf(`{"begin_at":"%d","end_at":%d,"discount":80,"vip_discount":75,"is_activity_discount":1}`, e.day(10), e.day(15)-1)
	detail := strings.Replace(realDetail("名字"), `"price":300,"price_rank":0`,
		`"price":600,"price_rank":1,"discount":[`+act+`,`+strings.Replace(past, `}`, `,"is_activity_discount":0}`, 1)+`,{"begin_at":"x"}]`, 1)
	fb.set(item1, detail, nil)
	e.s.Bases = fb
	e.s.Forms = &fakeOptions{o: readyOptions()}
	upd := e.newDraft(e.owner, KindUpdate, 1)
	e.runBases()
	b := e.base(upd.ID)
	wantBase := "[" + past + "]"
	if got := string((*b.Form)[FieldDiscount]); got != wantBase || !slices.Equal(b.Truncated, []string{FieldDiscount}) {
		t.Fatalf("base.form.discount：%s %v", got, b.Truncated)
	}
	if len(b.ActivityDiscounts) != 1 || b.ActivityDiscounts[0] != (BaseDiscount{BeginAt: e.day(10), EndAt: e.day(15) - 1, Discount: 80, VipDiscount: 75,
		IsActivityDiscount: 1}) {
		t.Fatalf("活动折扣：%+v", b.ActivityDiscounts)
	}
	v := e.get(e.owner, upd.ID)
	if got := string(v.Form[FieldDiscount]); got != wantBase || !slices.Equal(v.Blockers, []string{"no_change"}) {
		t.Fatalf("预填：%s %v", got, v.Blockers)
	}
	// 加一段：放行（已经结束的那段是网易上原样的，不查；price_locked 不锁折扣）。
	if v = e.mustSave(e.owner, upd.ID, rawPatch(FieldDiscount, segs(past, e.seg(0, 6, 80)))); len(v.Blockers) != 0 {
		t.Fatalf("加一段：%v", v.Blockers)
	}
	// 新加的那段和网易上已有的那段重叠：挡。
	if v = e.mustSave(e.owner, upd.ID, rawPatch(FieldDiscount, segs(past, fmt.Sprintf(`{"begin_at":%d,"end_at":%d,"discount":70}`,
		dayBegin(1709308799), e.day(3)-1)))); !slices.Equal(v.Blockers, []string{"discount"}) {
		t.Fatalf("和已有的重叠：%v", v.Blockers)
	}
	// 改网易上那段的结束日期和折扣（开始日照旧在过去）：放行。
	if v = e.mustSave(e.owner, upd.ID, rawPatch(FieldDiscount, fmt.Sprintf(`[{"begin_at":1706630400,"end_at":%d,"discount":70}]`, e.day(7)-1))); len(v.Blockers) != 0 {
		t.Fatalf("改已有的那段：%v", v.Blockers)
	}
	// 新加一段从昨天开始：挡。
	v = e.mustSave(e.owner, upd.ID, rawPatch(FieldDiscount, segs(e.seg(-1, 3, 70))))
	if !slices.Equal(v.Blockers, []string{"discount"}) {
		t.Fatalf("从昨天开始：%v", v.Blockers)
	}
	if _, err := e.s.Submit(e.ctx, e.owner, upd.ID, v.Revision); err == nil || err.Error() != "不符：折扣：开始早于今天" {
		t.Fatalf("%v", err)
	}
	// 去掉全部：放行。
	if v = e.mustSave(e.owner, upd.ID, rawPatch(FieldDiscount, `[]`)); len(v.Blockers) != 0 {
		t.Fatalf("去掉：%v", v.Blockers)
	}
	// 和现状一样：没有改动。
	if v = e.mustSave(e.owner, upd.ID, rawPatch(FieldDiscount, wantBase)); !slices.Equal(v.Blockers, []string{"no_change"}) {
		t.Fatalf("原样：%v", v.Blockers)
	}
	// 改了价格：price_locked（折扣没动，不查）。
	if v = e.mustSave(e.owner, upd.ID, rawPatch(FieldPrice, `1000`)); !slices.Equal(v.Blockers, []string{"price_locked"}) {
		t.Fatalf("改价格：%v", v.Blockers)
	}
	// 网易上是不能打折的档（300）：更新里加折扣挡；现状里没有 discount 时不预填这个键。
	e.exec(`UPDATE submissions SET state = 'cancelled', ended_at = 1 WHERE id = ?`, upd.ID)
	e.clock.Advance(BaseReuseWithin + time.Second)
	fb.set(item1, realDetail("名字"), nil)
	upd2 := e.newDraft(e.owner, KindUpdate, 1)
	e.runBases()
	v = e.get(e.owner, upd2.ID)
	if _, has := v.Form[FieldDiscount]; has || len(e.base(upd2.ID).ActivityDiscounts) != 0 {
		t.Fatalf("没有折扣：%s", v.Form)
	}
	v = e.mustSave(e.owner, upd2.ID, rawPatch(FieldDiscount, segs(e.seg(0, 6, 90))))
	if _, err := e.s.Submit(e.ctx, e.owner, upd2.ID, v.Revision); err == nil || err.Error() != "不符：折扣：这一档不能打折" {
		t.Fatalf("%v", err)
	}
}
