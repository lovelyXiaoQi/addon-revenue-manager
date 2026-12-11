package formconfig

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"arris/internal/db/dbtest"
	"arris/internal/netease"
	"arris/internal/submissions"
)

// realChannels 是照 2026-12-09 真机报告第三节编的 channel（手机版、电脑版两组原样，公开配置）。
const realChannels = `{"pe":[{"height":558,"id":3,"required":1,"title":"迭代ICON","version":2,"vip_only":false,"width":992},
 {"height":1000,"id":5,"required":1,"title":"组件ICON","version":3,"vip_only":false,"width":1000},
 {"height":580,"id":6,"required":1,"title":"pos机","version":1,"vip_only":false,"width":900},
 {"height":200,"id":7,"required":0,"title":"封面图","version":1,"vip_only":true,"width":200},
 {"height":558,"id":1001,"title":"轮播图1","version":1,"width":992},{"height":558,"id":1002,"title":"轮播图2","version":1,"width":992},
 {"height":558,"id":1003,"title":"轮播图3","version":1,"width":992}],
"comp":[{"height":90,"id":7,"title":"好友动态","version":1,"vip_only":false,"width":160},
 {"height":300,"id":9,"title":"首页-轮播图","version":1,"vip_only":false,"width":1082},
 {"height":225,"id":1001,"title":"轮播图1","version":1,"width":400}],
"pe_multi":[{"height":558,"id":3,"required":1,"title":"迭代ICON","version":2,"vip_only":false,"width":992}]}`

type env struct {
	t     *testing.T
	ctx   context.Context
	conn  *sql.DB
	s     *Store
	now   time.Time
	mu    sync.Mutex
	reply func() (*netease.FormSettings, error)
	calls int
}

func newEnv(t *testing.T) *env {
	t.Helper()
	e := &env{t: t, ctx: context.Background(), conn: dbtest.New(t), now: time.Unix(1_800_000_000, 0)}
	if _, err := e.conn.Exec(`INSERT INTO netease_accounts (id, label, session_state, created_at, updated_at) VALUES (1, '账号 1', 'ok', 0, 0),
		(2, '账号 2', 'ok', 0, 0)`); err != nil {
		t.Fatal(err)
	}
	e.s = New(e.conn)
	e.s.Now = func() time.Time { return e.now }
	e.s.Fetch = func(ctx context.Context, accountID int64) (*netease.FormSettings, error) {
		e.mu.Lock()
		e.calls++
		reply := e.reply
		e.mu.Unlock()
		return reply()
	}
	e.serve(realChannels)
	return e
}

// 定价设置、默认标签表的原文（照真机的形状：item_price_rank 是 JSON 字符串、不按价格排；标签表有带空白的、重复的）。
const (
	realPrice = `{"name":"item_price_setting","setting":{"new_price_rank_switch":"1","adjust_price_tip":"<p>快速修改价格功能只能修改上架临近价格档位</p>","item_price_rank":` +
		`"[{\"price\": 300, \"can_use_discount\": 0, \"min_discount\": 100, \"min_diamond\": 300, \"contribution_class\": -1}, ` +
		`{\"price\": 600, \"can_use_discount\": 1, \"min_discount\": 60, \"min_diamond\": 360, \"contribution_class\": -1}, ` +
		`{\"price\": 1000, \"can_use_discount\": 1, \"min_discount\": 60, \"min_diamond\": 600, \"contribution_class\": -1}, ` +
		`{\"price\": 1300, \"can_use_discount\": 1, \"min_discount\": 60, \"min_diamond\": 780, \"contribution_class\": -1}]"}}`
	realTags = `{"tag_list":["生存","武器"," 极限真实","皮肤 ","  ","生存","幸运方块"]}`
)

// realOptions 是照真机编的 mc_consts 里资料表单要的几样（sub_type.pe["2"] 带两个 vip_only，mod_second_type 不按编号排）。
const realOptions = `"sub_type":{"pe":{"2":[{"id":6,"title":"玩法拓展"},{"id":7,"title":"原创道具"},` +
	`{"id":19,"title":"特效粒子","vip_only":true},{"id":20,"title":"特色生物","vip_only":true},{"id":24,"title":"YSM/CSM"}],` +
	`"1":[{"id":1,"title":"闯关解密"}]},"pc":{"3":[{"id":15,"title":"工具类"}]}},` +
	`"mod_second_type":{"2":[{"id":201,"title":"武器装备"},{"id":208,"title":"大型玩法"},{"id":202,"title":"物品道具"}]},` +
	`"label_type":{"2":[{"id":201,"title":"古代"},{"id":209,"title":"原生"}],"1":[{"id":101,"title":"生存"},{"id":106,"title":"建造"}]},` +
	`"mod_version":["2.7","2.10","3.9"],` +
	`"price_type":[{"id":"diamond","min":10,"step":10,"title":"钻石"},{"id":"free","max":0,"min":0,"step":10,"title":"免费"},` +
	`{"id":"gift","max":0,"min":0,"step":10,"title":"承接礼包"}]`

// serve 让网易接下来给这份 channel（整份配置另带资料表单的选项）和真机形状的定价设置、默认标签表。
func (e *env) serve(channels string) {
	e.t.Helper()
	e.serveAll(`{"item_tag_limit":3,`+realOptions+`,"channel":`+channels+`}`, realPrice, realTags)
}

func (e *env) serveAll(consts, price, tags string) {
	e.t.Helper()
	c, err := netease.ParseFormConfig(json.RawMessage(consts))
	if err != nil {
		e.t.Fatal(err)
	}
	p, err := netease.ParsePriceSetting(json.RawMessage(price))
	if err != nil {
		e.t.Fatal(err)
	}
	tg, err := netease.ParseItemTags(json.RawMessage(tags))
	if err != nil {
		e.t.Fatal(err)
	}
	e.mu.Lock()
	e.reply = func() (*netease.FormSettings, error) {
		return &netease.FormSettings{Consts: c, Price: p, Tags: tg}, nil
	}
	e.mu.Unlock()
}

func (e *env) fail(err error) {
	e.mu.Lock()
	e.reply = func() (*netease.FormSettings, error) { return nil, err }
	e.mu.Unlock()
}

func (e *env) due(d time.Duration) bool {
	e.t.Helper()
	ok, err := e.s.FormConfigDue(e.ctx, 1, e.now.Add(d))
	if err != nil {
		e.t.Fatal(err)
	}
	return ok
}

func (e *env) row() string {
	e.t.Helper()
	var s string
	if err := e.conn.QueryRow(`SELECT COALESCE(sha256, '-') || '|' || COALESCE(fetched_at, '-') || '|' || COALESCE(changed_at, '-') || '|' ||
		failures || '|' || COALESCE(last_error, '-') || '|' || COALESCE(last_error_at, '-') FROM netease_form_configs WHERE account_id = 1`).
		Scan(&s); err != nil {
		e.t.Fatal(err)
	}
	return s
}

func (e *env) slots(platform string) submissions.SlotSet {
	e.t.Helper()
	set, err := e.s.Slots(e.ctx, 1, platform)
	if err != nil {
		e.t.Fatal(err)
	}
	return set
}

func slotsText(set submissions.SlotSet) string {
	var parts []string
	for _, sl := range set.Slots {
		parts = append(parts, fmt.Sprintf("%d %s %d×%d %t", sl.ID, sl.Title, sl.Width, sl.Height, sl.Required))
	}
	return set.Status + "：" + strings.Join(parts, "；")
}

// 第一次读、24 小时内不重读、过期重读；内容没变时不重写原文；变了换新的。图位：手机版用 channel.pe、电脑版用 channel.comp，
// 不给只有 VIP 能用的，required 照配置（没有这个键、是 0 的为假），按编号排。
func TestReadAndSlots(t *testing.T) {
	e := newEnv(t)
	if set := e.slots("pe"); set.Status != submissions.SlotsPending || len(set.Slots) != 0 || set.FetchedAt != nil {
		t.Fatalf("还没读：%+v", set)
	}
	if !e.due(0) {
		t.Fatal("没读过：要读")
	}
	if err := e.s.RefreshFormConfig(e.ctx, 1); err != nil {
		t.Fatal(err)
	}
	set := e.slots("pe")
	if got := slotsText(set); got != "ready：3 迭代ICON 992×558 true；5 组件ICON 1000×1000 true；6 pos机 900×580 true；"+
		"1001 轮播图1 992×558 false；1002 轮播图2 992×558 false；1003 轮播图3 992×558 false" || *set.FetchedAt != e.now.Unix() {
		t.Fatalf("手机版：%s", got)
	}
	if got := slotsText(e.slots("pc")); got != "ready：7 好友动态 160×90 false；9 首页-轮播图 1082×300 false；1001 轮播图1 400×225 false" {
		t.Fatalf("电脑版：%s", got)
	}
	first := e.row()
	var raw string
	var price, tags string
	if err := e.conn.QueryRow(`SELECT raw, price_raw, tags_raw FROM netease_form_configs WHERE account_id = 1`).Scan(&raw, &price, &tags); err != nil ||
		!strings.Contains(raw, `"item_tag_limit":3`) || price != realPrice || tags != realTags {
		t.Fatalf("三样原文整份存着：%s %v", raw, err)
	}
	if e.due(24*time.Hour - time.Second) {
		t.Fatal("24 小时内不重读")
	}
	if !e.due(24 * time.Hour) {
		t.Fatal("过了 24 小时要读")
	}

	// 24 小时后再读，内容没变：只更新读到的时刻。
	e.now = e.now.Add(24 * time.Hour)
	if err := e.s.RefreshFormConfig(e.ctx, 1); err != nil {
		t.Fatal(err)
	}
	sha := strings.Split(first, "|")[0]
	if got := e.row(); got != fmt.Sprintf("%s|%d|%d|0|-|-", sha, e.now.Unix(), e.now.Add(-24*time.Hour).Unix()) {
		t.Fatalf("内容没变：%s（之前 %s）", got, first)
	}

	// 内容变了：换新的，图位跟着变（缓存不能还给旧的）。
	e.now = e.now.Add(24 * time.Hour)
	e.serve(`{"pe":[{"id":3,"title":"迭代ICON","width":1000,"height":500}]}`)
	if err := e.s.RefreshFormConfig(e.ctx, 1); err != nil {
		t.Fatal(err)
	}
	if got := e.row(); strings.HasPrefix(got, sha) || !strings.Contains(got, fmt.Sprintf("|%d|%d|0|", e.now.Unix(), e.now.Unix())) {
		t.Fatalf("内容变了：%s", got)
	}
	if got := slotsText(e.slots("pe")); got != "ready：3 迭代ICON 1000×500 false" {
		t.Fatalf("新的图位：%s", got)
	}
	if got := slotsText(e.slots("pc")); got != "ready：" {
		t.Fatalf("没有 comp 这一组：%s", got)
	}
	// 另一个 Store（重启后）从库里读、自己解析。
	other := New(e.conn)
	if set, err := other.Slots(e.ctx, 1, "pe"); err != nil || slotsText(set) != "ready：3 迭代ICON 1000×500 false" {
		t.Fatalf("重启后：%+v %v", set, err)
	}
	if set, _ := other.Slots(e.ctx, 2, "pe"); set.Status != submissions.SlotsPending {
		t.Fatalf("别的账号：%+v", set)
	}
}

// 读失败：记下次数和说明，10、20、40 分钟……最长 6 小时后再试；还没成功过时图位是 failed，成功过的配置照旧能用；成功后清零。
// 服务退出时被取消的不记。
func TestFailureBackoff(t *testing.T) {
	e := newEnv(t)
	e.fail(errors.New("网易开发者平台请求失败（HTTP 502）"))
	start := e.now
	if err := e.s.RefreshFormConfig(e.ctx, 1); err == nil {
		t.Fatal("应当失败")
	}
	if got := e.row(); got != fmt.Sprintf("-|-|-|1|网易开发者平台请求失败（HTTP 502）|%d", start.Unix()) {
		t.Fatalf("%s", got)
	}
	if set := e.slots("pe"); set.Status != submissions.SlotsFailed || len(set.Slots) != 0 {
		t.Fatalf("%+v", set)
	}
	if e.due(10*time.Minute-time.Second) || !e.due(10*time.Minute) {
		t.Fatal("第一次失败后 10 分钟再试")
	}
	for i, wait := range []time.Duration{20 * time.Minute, 40 * time.Minute, 80 * time.Minute, 160 * time.Minute, 320 * time.Minute, 6 * time.Hour, 6 * time.Hour} {
		e.now = e.now.Add(time.Hour) // 失败的时刻往后挪：退避从最近一次失败算
		if err := e.s.RefreshFormConfig(e.ctx, 1); err == nil {
			t.Fatal("应当失败")
		}
		if e.due(wait-time.Second) || !e.due(wait) {
			t.Fatalf("第 %d 次失败后应等 %s", i+2, wait)
		}
	}

	// 被取消（服务退出）：不记。
	before := e.row()
	ctx, cancel := context.WithCancel(e.ctx)
	cancel()
	e.fail(context.Canceled)
	if err := e.s.RefreshFormConfig(ctx, 1); err == nil || e.row() != before {
		t.Fatalf("取消的不记：%v %s", err, e.row())
	}

	// 成功：清零。之后再失败，已有的配置照旧能用。
	e.serve(realChannels)
	if err := e.s.RefreshFormConfig(e.ctx, 1); err != nil {
		t.Fatal(err)
	}
	if got := e.row(); !strings.Contains(got, "|0|-|-") {
		t.Fatalf("成功后清零：%s", got)
	}
	e.now = e.now.Add(25 * time.Hour)
	e.fail(errors.New(strings.Repeat("长", 400)))
	if err := e.s.RefreshFormConfig(e.ctx, 1); err == nil {
		t.Fatal("应当失败")
	}
	if set := e.slots("pe"); set.Status != submissions.SlotsReady || len(set.Slots) != 6 {
		t.Fatalf("读失败时用存着的：%+v", set)
	}
	var msg string
	if err := e.conn.QueryRow(`SELECT last_error FROM netease_form_configs WHERE account_id = 1`).Scan(&msg); err != nil ||
		len([]rune(msg)) != maxErrorRunes+1 {
		t.Fatalf("说明截短：%d %v", len([]rune(msg)), err)
	}
	if e.due(10*time.Minute-time.Second) || !e.due(10*time.Minute) {
		t.Fatal("成功过之后又失败：从 10 分钟起退避")
	}
}

// 提示（复查）：Slots 每次先只查 SHA-256 和时刻，缓存里就是这一份时不读原文——这里把库里的原文改坏、SHA-256 不变，照样从
// 缓存给；重启后（没有缓存）才读原文，解析不了按 failed。
func TestSlotsUseCacheWithoutReadingRaw(t *testing.T) {
	e := newEnv(t)
	if err := e.s.RefreshFormConfig(e.ctx, 1); err != nil {
		t.Fatal(err)
	}
	before := slotsText(e.slots("pe"))
	if _, err := e.conn.Exec(`UPDATE netease_form_configs SET raw = '{"x":1}' WHERE account_id = 1`); err != nil {
		t.Fatal(err)
	}
	if got := slotsText(e.slots("pe")); got != before || !strings.HasPrefix(got, "ready：3 迭代ICON") {
		t.Fatalf("缓存命中时不读原文：%s", got)
	}
	other := New(e.conn)
	for i := 0; i < 2; i++ {
		if set, err := other.Slots(e.ctx, 1, "pe"); err != nil || set.Status != submissions.SlotsFailed {
			t.Fatalf("重启后读原文：%+v %v", set, err)
		}
	}
}

// 定时任务给每个账号的期限到了（网易卡住）：按读失败记"读取超时"、照常退避。
func TestRefreshTimeoutCountsAsFailure(t *testing.T) {
	e := newEnv(t)
	e.s.Fetch = func(ctx context.Context, accountID int64) (*netease.FormSettings, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	ctx, cancel := context.WithTimeout(e.ctx, 20*time.Millisecond)
	defer cancel()
	if err := e.s.RefreshFormConfig(ctx, 1); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("%v", err)
	}
	if got := e.row(); got != fmt.Sprintf("-|-|-|1|读取超时|%d", e.now.Unix()) {
		t.Fatalf("%s", got)
	}
	if e.due(10*time.Minute-time.Second) || !e.due(10*time.Minute) {
		t.Fatal("超时之后照常退避")
	}
}

// 存着的原文解析不了（接口变了、程序改了）：按读失败处理，不报错。
func TestUnparsableStoredConfig(t *testing.T) {
	e := newEnv(t)
	if _, err := e.conn.Exec(`INSERT INTO netease_form_configs (account_id, raw, sha256, fetched_at, changed_at) VALUES (1, '{"x":1}', ?, 1, 1)`,
		strings.Repeat("a", 64)); err != nil {
		t.Fatal(err)
	}
	if set := e.slots("pe"); set.Status != submissions.SlotsFailed {
		t.Fatalf("%+v", set)
	}
}

func optionsOf(t *testing.T, s *Store, account int64) submissions.FormOptions {
	t.Helper()
	o, err := s.FormOptions(context.Background(), account)
	if err != nil {
		t.Fatal(err)
	}
	return o
}

// 资料表单的选项：次类别不含 vip_only 的；二级类别、版本照原样的先后；推荐标签按组号排、带组名；默认标签表去掉首尾空白、去重；
// 定价方式只给 free、diamond；档位按价格升序、rank 是原数组的下标。没读到时 pending、各列表是空数组。
func TestFormOptions(t *testing.T) {
	e := newEnv(t)
	if o := optionsOf(t, e.s, 1); o.Status != submissions.SlotsPending || o.SubTypes == nil || len(o.SubTypes) != 0 || o.PriceRanks == nil {
		t.Fatalf("还没读：%+v", o)
	}
	if err := e.s.RefreshFormConfig(e.ctx, 1); err != nil {
		t.Fatal(err)
	}
	o := optionsOf(t, e.s, 1)
	if o.Status != submissions.SlotsReady || o.FetchedAt == nil || *o.FetchedAt != e.now.Unix() {
		t.Fatalf("%+v", o)
	}
	ids := func(list []submissions.IDTitle) (out []int) {
		for _, x := range list {
			out = append(out, x.ID)
		}
		return out
	}
	if got := ids(o.SubTypes); !slices.Equal(got, []int{6, 7, 24}) || o.SubTypes[2].Title != "YSM/CSM" {
		t.Fatalf("次类别：%+v", o.SubTypes)
	}
	if got := ids(o.ModSecondTypes); !slices.Equal(got, []int{201, 208, 202}) {
		t.Fatalf("二级类别：%v", got)
	}
	if !slices.Equal(o.ModVersions, []string{"2.7", "2.10", "3.9"}) || o.LabelLimit != 3 || o.TagLimit != 3 {
		t.Fatalf("%v %d %d", o.ModVersions, o.LabelLimit, o.TagLimit)
	}
	if len(o.LabelGroups) != 2 || o.LabelGroups[0].Group != 1 || o.LabelGroups[0].Title != "玩法" || !slices.Equal(ids(o.LabelGroups[0].Items), []int{101, 106}) ||
		o.LabelGroups[1].Group != 2 || o.LabelGroups[1].Title != "主题" || !slices.Equal(ids(o.LabelGroups[1].Items), []int{201, 209}) {
		t.Fatalf("推荐标签：%+v", o.LabelGroups)
	}
	if !slices.Equal(o.Tags, []string{"生存", "武器", "极限真实", "皮肤", "幸运方块"}) {
		t.Fatalf("默认标签：%v", o.Tags)
	}
	if len(o.PriceTypes) != 2 || o.PriceTypes[0] != (submissions.PriceTypeOption{ID: "diamond", Title: "钻石"}) || o.PriceTypes[1].ID != "free" {
		t.Fatalf("定价方式：%+v", o.PriceTypes)
	}
	var ranks []string
	for _, r := range o.PriceRanks {
		ranks = append(ranks, fmt.Sprintf("%d:%d", r.Rank, r.Price))
	}
	if strings.Join(ranks, " ") != "0:300 1:600 2:1000 3:1300" || o.PriceRanks[1] != (submissions.PriceRankOption{Rank: 1, Price: 600,
		MinDiamond: 360, CanUseDiscount: true, MinDiscount: 60}) || o.PriceAdjustTip != "<p>快速修改价格功能只能修改上架临近价格档位</p>" {
		t.Fatalf("档位：%v %+v %q", ranks, o.PriceRanks, o.PriceAdjustTip)
	}
	// 档位不按价格排时照价格排、rank 照原下标。
	e.now = e.now.Add(25 * time.Hour)
	e.serveAll(`{"channel":{}}`, `{"setting":{"item_price_rank":[{"price":1000},{"price":300},"坏的",{"price":600}]}}`, realTags)
	if err := e.s.RefreshFormConfig(e.ctx, 1); err != nil {
		t.Fatal(err)
	}
	ranks = nil
	for _, r := range optionsOf(t, e.s, 1).PriceRanks {
		ranks = append(ranks, fmt.Sprintf("%d:%d", r.Rank, r.Price))
	}
	if strings.Join(ranks, " ") != "1:300 3:600 0:1000" {
		t.Fatalf("档位：%v", ranks)
	}
	// 另一个 Store（重启后）从库里读三样、自己解析。
	if o := optionsOf(t, New(e.conn), 1); o.Status != submissions.SlotsReady || len(o.PriceRanks) != 3 || len(o.Tags) != 5 {
		t.Fatalf("重启后：%+v", o)
	}
}

// 上一版升上来的行只有 mc_consts：图位照旧给，选项算"还没读齐"（pending），定时任务马上要读；读齐之后 ready。存着的定价设置
// 解析不了时选项是 failed、图位照旧。
func TestUpgradedRowAndBrokenParts(t *testing.T) {
	e := newEnv(t)
	if _, err := e.conn.Exec(`INSERT INTO netease_form_configs (account_id, raw, sha256, fetched_at, changed_at) VALUES (1, ?, ?, ?, ?)`,
		`{"channel":`+realChannels+`}`, strings.Repeat("b", 64), e.now.Unix(), e.now.Unix()); err != nil {
		t.Fatal(err)
	}
	if set := e.slots("pe"); set.Status != submissions.SlotsReady || len(set.Slots) != 6 {
		t.Fatalf("图位照旧：%+v", set)
	}
	if o := optionsOf(t, e.s, 1); o.Status != submissions.SlotsPending {
		t.Fatalf("选项：%+v", o)
	}
	if !e.due(time.Minute) {
		t.Fatal("没读齐的马上要读（不等 24 小时）")
	}
	if err := e.s.RefreshFormConfig(e.ctx, 1); err != nil {
		t.Fatal(err)
	}
	if o := optionsOf(t, e.s, 1); o.Status != submissions.SlotsReady || e.due(time.Hour) {
		t.Fatalf("读齐了：%+v", o)
	}
	// 没读齐、又失败了：failed，照常退避。
	if _, err := e.conn.Exec(`UPDATE netease_form_configs SET price_raw = NULL, tags_raw = NULL, failures = 1, last_error = 'x',
		last_error_at = ? WHERE account_id = 1`, e.now.Unix()); err != nil {
		t.Fatal(err)
	}
	if o := optionsOf(t, e.s, 1); o.Status != submissions.SlotsFailed {
		t.Fatalf("没读齐又失败：%+v", o)
	}
	if e.due(time.Minute) || !e.due(10*time.Minute) {
		t.Fatal("失败了照常退避")
	}
	// 存着的定价设置解析不了：选项 failed，图位照旧。
	if _, err := e.conn.Exec(`UPDATE netease_form_configs SET price_raw = '{"setting":{}}', tags_raw = '{"tag_list":[]}', sha256 = ?,
		failures = 0, last_error = NULL, last_error_at = NULL WHERE account_id = 1`, strings.Repeat("c", 64)); err != nil {
		t.Fatal(err)
	}
	if o := optionsOf(t, New(e.conn), 1); o.Status != submissions.SlotsFailed || len(o.SubTypes) != 0 {
		t.Fatalf("定价设置坏了：%+v", o)
	}
	if set, _ := New(e.conn).Slots(e.ctx, 1, "pe"); set.Status != submissions.SlotsReady {
		t.Fatalf("图位照旧：%+v", set)
	}
}

// 三样里有一样没读到（Fetch 给了不全的）：整次算失败、照旧退避，已经存着的三样照旧能用。
func TestPartialFetchIsAFailure(t *testing.T) {
	e := newEnv(t)
	if err := e.s.RefreshFormConfig(e.ctx, 1); err != nil {
		t.Fatal(err)
	}
	e.now = e.now.Add(25 * time.Hour)
	e.mu.Lock()
	e.reply = func() (*netease.FormSettings, error) {
		c, _ := netease.ParseFormConfig(json.RawMessage(`{"channel":{}}`))
		return &netease.FormSettings{Consts: c}, nil
	}
	e.mu.Unlock()
	if err := e.s.RefreshFormConfig(e.ctx, 1); err == nil {
		t.Fatal("没读齐应当失败")
	}
	if got := e.row(); !strings.Contains(got, "|1|formconfig: 三样配置没读齐|") {
		t.Fatalf("%s", got)
	}
	if o := optionsOf(t, e.s, 1); o.Status != submissions.SlotsReady || len(o.SubTypes) != 3 {
		t.Fatalf("旧的照旧能用：%+v", o)
	}
}
