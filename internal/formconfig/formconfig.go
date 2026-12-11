// Package formconfig 存各网易账号的资料表单要的公开配置——作品表单配置（网易的 mc_consts：类别、宣传图图位、版本、推荐标签、
// 定价方式……，网页的作品表单照它画）、定价设置（item_price_setting：钻石定价的档位）、默认标签表（item-tag）——由定时任务
// 在后台读（实现 flow.FormConfigs），给提交单出宣传图图位（实现 submissions.SlotSource）和资料表单的选项（实现
// submissions.OptionSource）。
//
// # 什么时候读
//
// 定时任务每一轮（cmd/arris 的 syncTick，一分钟）在刷新完作品列表之后，对每个启用中、会话正常、这时没有别的拉取在跑的
// 账号问 FormConfigDue：库里没有、三样没存齐（上一版升上来的只有 mc_consts）、或者上次读成功已经超过 MaxAge（24 小时）的，
// 读一次（RefreshFormConfig）。三样在同一次读取里读齐，任何一样失败整次算失败：记下连续失败的次数，过 RetryBase（10 分钟）
// 再试，连续失败时逐次加倍，最长 RetryMax（6 小时）；进度存在库里，重启后照旧退避；已经存着的旧配置照旧能用。读由账号管理器发
// （accounts.Manager.ReadFormConfig：同账号串行、限速、会话失效的处理同别的读操作），每个账号最多等
// flow.DefaultFormConfigTimeout（15 秒），超时按读失败记、照常退避。不在用户的请求里等网易：还没读到时提交单照"不知道
// 图位""不查资料的值"处理。管理员手动"刷新作品列表"不顺带读。
//
// 拉取计划关掉时定时任务整个不跑，也就不读（同作品列表）。
//
// # 存
//
// netease_form_configs（迁移 0016、0017）一个账号一行：最近一次读成功的三样原文（raw、price_raw、tags_raw）、三样合在一起的
// SHA-256、读到的时刻；内容没变时只更新读到的时刻，不重写原文。原文里别的字段这一版不用，留着以后用。
package formconfig

import (
	"cmp"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"arris/internal/catalog"
	"arris/internal/netease"
	"arris/internal/submissions"
)

const (
	// MaxAge：读成功之后过这么久再读。配置是网易给所有开发者的公开配置，很少变。
	MaxAge = 24 * time.Hour
	// RetryBase、RetryMax：读失败后隔多久再试；连续失败时逐次加倍，最长 RetryMax。
	RetryBase = 10 * time.Minute
	RetryMax  = 6 * time.Hour
	// maxErrorRunes：记进库的失败说明最多这么多字。
	maxErrorRunes = 300
)

// FetchFunc 读一个账号的三样配置（accounts.Manager.ReadFormConfig）。
type FetchFunc func(ctx context.Context, accountID int64) (*netease.FormSettings, error)

// Store 是各账号的表单配置。用 New 创建，导出的字段在第一次使用之前设好。可以被多个 goroutine 同时使用。
type Store struct {
	DB    *sql.DB
	Now   func() time.Time
	Fetch FetchFunc // 没设时 RefreshFormConfig 报错

	mu    sync.Mutex
	cache map[int64]parsed // 账号 → 解析过的配置（按库里的 sha256 认是不是同一份）
}

// parsed 是一个账号解析过的配置。哪一样解析不了（或者没存）就是 nil。
type parsed struct {
	sha    string
	consts *netease.FormConfig
	price  *netease.PriceSetting
	tags   *netease.ItemTags
}

// New 返回一个 Store。
func New(conn *sql.DB) *Store {
	return &Store{DB: conn, Now: time.Now, cache: map[int64]parsed{}}
}

func (s *Store) now() time.Time {
	if s.Now == nil {
		return time.Now()
	}
	return s.Now()
}

// row 是库里一个账号的那一行，不含原文（原文最多几 MiB，只在缓存里没有这一份时才读，见 parsed）。sha 不为空时 mc_consts 的
// 原文也在；complete 是另外两样也存着。
type row struct {
	sha         sql.NullString
	complete    bool
	fetchedAt   sql.NullInt64
	failures    int
	lastErrorAt sql.NullInt64
}

func (s *Store) load(ctx context.Context, accountID int64) (*row, error) {
	var r row
	err := s.DB.QueryRowContext(ctx, `SELECT sha256, price_raw IS NOT NULL AND tags_raw IS NOT NULL, fetched_at, failures, last_error_at
		FROM netease_form_configs WHERE account_id = ?`, accountID).Scan(&r.sha, &r.complete, &r.fetchedAt, &r.failures, &r.lastErrorAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &r, nil
}

// FormConfigDue 报告账号 accountID 的表单配置这时要不要读（实现 flow.FormConfigs）：库里没有的要读；上次失败了的，失败之后
// 过了退避的时间才读；上次成功了的，三样没存齐（上一版升上来的）马上读，存齐了的过了 MaxAge 才读。
func (s *Store) FormConfigDue(ctx context.Context, accountID int64, now time.Time) (bool, error) {
	r, err := s.load(ctx, accountID)
	if err != nil || r == nil {
		return r == nil && err == nil, err
	}
	if r.failures > 0 {
		return now.Unix()-r.lastErrorAt.Int64 >= int64(retryAfter(r.failures)/time.Second), nil
	}
	return !r.complete || !r.fetchedAt.Valid || now.Unix()-r.fetchedAt.Int64 >= int64(MaxAge/time.Second), nil
}

// retryAfter 是连续失败 failures 次之后隔多久再试。
func retryAfter(failures int) time.Duration {
	d := RetryBase
	for i := 1; i < failures && d < RetryMax; i++ {
		d *= 2
	}
	return min(d, RetryMax)
}

// RefreshFormConfig 读一次账号 accountID 的三样配置并存下（实现 flow.FormConfigs）：成功时内容变了才重写、清掉失败；失败时
// （三样里任何一样）连续失败的次数加 1、记下说明和时刻，原来存着的配置照旧能用。调用方取消（服务退出）时什么都不记；ctx
// 到了期限（定时任务给每个账号的超时）按失败记（"读取超时"），照常退避。返回读的错误。
func (s *Store) RefreshFormConfig(ctx context.Context, accountID int64) error {
	if s.Fetch == nil {
		return errors.New("formconfig: 没有设置 Fetch")
	}
	got, err := s.Fetch(ctx, accountID)
	if err == nil && (got == nil || got.Consts == nil || got.Price == nil || got.Tags == nil) {
		err = errors.New("formconfig: 三样配置没读齐")
	}
	if err != nil {
		if errors.Is(ctx.Err(), context.Canceled) {
			return err
		}
		failure := err
		if ctx.Err() != nil {
			failure = errors.New("读取超时")
		}
		if nerr := s.noteFailure(context.WithoutCancel(ctx), accountID, failure); nerr != nil {
			return errors.Join(err, nerr)
		}
		return err
	}
	return s.save(context.WithoutCancel(ctx), accountID, got)
}

// bundleDigest 是三样原文合在一起的 SHA-256（各自带长度，拼不出同一串）。
func bundleDigest(consts, price, tags []byte) string {
	h := sha256.New()
	fmt.Fprintf(h, "arris-form-settings-v1\n%d:", len(consts))
	h.Write(consts)
	fmt.Fprintf(h, "\n%d:", len(price))
	h.Write(price)
	fmt.Fprintf(h, "\n%d:", len(tags))
	h.Write(tags)
	return hex.EncodeToString(h.Sum(nil))
}

func (s *Store) save(ctx context.Context, accountID int64, got *netease.FormSettings) error {
	sha := bundleDigest(got.Consts.Raw, got.Price.Raw, got.Tags.Raw)
	now := s.now().Unix()
	_, err := s.DB.ExecContext(ctx, `INSERT INTO netease_form_configs (account_id, raw, price_raw, tags_raw, sha256, fetched_at, changed_at,
			failures)
		VALUES (?, ?, ?, ?, ?, ?, ?, 0)
		ON CONFLICT (account_id) DO UPDATE SET
			raw = CASE WHEN sha256 IS excluded.sha256 THEN raw ELSE excluded.raw END,
			price_raw = CASE WHEN sha256 IS excluded.sha256 THEN price_raw ELSE excluded.price_raw END,
			tags_raw = CASE WHEN sha256 IS excluded.sha256 THEN tags_raw ELSE excluded.tags_raw END,
			changed_at = CASE WHEN sha256 IS excluded.sha256 THEN changed_at ELSE excluded.changed_at END,
			sha256 = excluded.sha256, fetched_at = excluded.fetched_at,
			failures = 0, last_error = NULL, last_error_at = NULL`,
		accountID, string(got.Consts.Raw), string(got.Price.Raw), string(got.Tags.Raw), sha, now, now)
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.cache[accountID] = parsed{sha: sha, consts: got.Consts, price: got.Price, tags: got.Tags}
	s.mu.Unlock()
	return nil
}

func (s *Store) noteFailure(ctx context.Context, accountID int64, failure error) error {
	msg := strings.TrimSpace(failure.Error())
	if utf8.RuneCountInString(msg) > maxErrorRunes {
		msg = string([]rune(msg)[:maxErrorRunes]) + "…"
	}
	_, err := s.DB.ExecContext(ctx, `INSERT INTO netease_form_configs (account_id, failures, last_error, last_error_at) VALUES (?, 1, ?, ?)
		ON CONFLICT (account_id) DO UPDATE SET failures = failures + 1, last_error = excluded.last_error,
			last_error_at = excluded.last_error_at`, accountID, msg, s.now().Unix())
	return err
}

// Slots 给出账号 accountID 在平台 platform 上的宣传图图位（实现 submissions.SlotSource）：手机版（pe）用配置里的
// channel.pe，电脑版（pc）用 channel.comp。只有 VIP 能用的图位（vip_only）这一版不给：账号是不是 VIP 还不知道怎么判断。
// Required 照配置里的 required（真机只有手机版那组带：3、5、6 是 1；没有这个键、是 0 的为假）。
//
// 还没读成功过时状态是 submissions.SlotsPending（从没失败过）或 SlotsFailed（失败过），不给图位；存着的原文解析不了（接口
// 变了、程序改了）时按 SlotsFailed。只要 mc_consts 在就给（不等另外两样）。图位的个数、编号、宽高、名字长度在解析时已经挡过
// （netease.ParseFormConfig 的上限，复查 N5）。每次先只查 SHA-256 和时刻，缓存里就是这一份时不读原文（详情、建宣传图会话
// 都要问）。
func (s *Store) Slots(ctx context.Context, accountID int64, platform string) (submissions.SlotSet, error) {
	r, err := s.load(ctx, accountID)
	if err != nil {
		return submissions.SlotSet{}, err
	}
	switch {
	case r == nil || (!r.sha.Valid && r.failures == 0):
		return submissions.SlotSet{Status: submissions.SlotsPending}, nil
	case !r.sha.Valid:
		return submissions.SlotSet{Status: submissions.SlotsFailed}, nil
	}
	p, err := s.parsed(ctx, accountID, r.sha.String)
	if err != nil {
		return submissions.SlotSet{}, err
	}
	if p.consts == nil {
		return submissions.SlotSet{Status: submissions.SlotsFailed}, nil
	}
	group := "pe"
	if platform == catalog.PlatformPC {
		group = "comp"
	}
	slots := []submissions.Slot{}
	for _, sl := range p.consts.Channels[group] {
		if sl.VIPOnly {
			continue
		}
		slots = append(slots, submissions.Slot{ID: sl.ID, Title: sl.Title, Width: sl.Width, Height: sl.Height, Required: sl.Required,
			Version: sl.Version})
	}
	slices.SortFunc(slots, func(a, b submissions.Slot) int { return a.ID - b.ID })
	at := r.fetchedAt.Int64
	return submissions.SlotSet{Status: submissions.SlotsReady, Slots: slots, FetchedAt: &at}, nil
}

// addonsGroup 是选项里手机版 add-ons 的那一组（主类别的字符串）。
var addonsGroup = strconv.Itoa(submissions.AddonsPriType)

// FormOptions 给出账号 accountID 的资料表单选项（实现 submissions.OptionSource；只给手机版 add-ons 的，supported 由提交单定）：
//
//   - sub_types：mc_consts.sub_type.pe["2"]，不含 vip_only 的；mod_second_types：mod_second_type["2"]（vip_only 的也不给）；
//   - mod_versions、label_limit（item_tag_limit）：原样；label_groups：label_type 按组号排，组名见 submissions.LabelGroupTitle；
//   - tag_limit：模组标签最多几个，也取 item_tag_limit（真机 2026-12-10：发了 5 个 tags 网易只留 3 个）；没有时
//     submissions.DefaultTagLimit；
//   - tags：默认标签表；price_types：price_type 里的 free、diamond；
//   - price_ranks：定价档位里能用的，按价格升序（同价按档位），rank 是原数组的下标。
//
// 三样都存着、都解析得了才是 ready；还没读成功过是 pending（从没失败过）或 failed（失败过）；上一版升上来、只有 mc_consts 的
// 照"还没读齐"算（有失败记录时 failed）；存着的原文解析不了按 failed。
func (s *Store) FormOptions(ctx context.Context, accountID int64) (submissions.FormOptions, error) {
	r, err := s.load(ctx, accountID)
	if err != nil {
		return submissions.FormOptions{}, err
	}
	notReady := func() submissions.FormOptions {
		if r == nil || r.failures == 0 {
			return submissions.EmptyOptions(submissions.SlotsPending)
		}
		return submissions.EmptyOptions(submissions.SlotsFailed)
	}
	if r == nil || !r.sha.Valid || !r.complete {
		return notReady(), nil
	}
	p, err := s.parsed(ctx, accountID, r.sha.String)
	if err != nil {
		return submissions.FormOptions{}, err
	}
	if p.consts == nil || p.price == nil || p.tags == nil {
		return submissions.EmptyOptions(submissions.SlotsFailed), nil
	}
	out := submissions.EmptyOptions(submissions.SlotsReady)
	at := r.fetchedAt.Int64
	out.FetchedAt = &at
	idTitles := func(list []netease.FormOption) []submissions.IDTitle {
		items := []submissions.IDTitle{}
		for _, o := range list {
			if !o.VIPOnly {
				items = append(items, submissions.IDTitle{ID: o.ID, Title: o.Title})
			}
		}
		return items
	}
	out.SubTypes = idTitles(p.consts.SubTypes[addonsGroup])
	out.ModSecondTypes = idTitles(p.consts.ModSecondTypes[addonsGroup])
	out.ModVersions = append(out.ModVersions, p.consts.ModVersions...)
	var groups []int
	for key := range p.consts.LabelTypes {
		if g, err := strconv.Atoi(key); err == nil && g > 0 && strconv.Itoa(g) == key {
			groups = append(groups, g)
		}
	}
	slices.Sort(groups)
	for _, g := range groups {
		out.LabelGroups = append(out.LabelGroups, submissions.LabelGroup{Group: g, Title: submissions.LabelGroupTitle(g),
			Items: idTitles(p.consts.LabelTypes[strconv.Itoa(g)])})
	}
	out.LabelLimit = p.consts.ItemTagLimit
	if p.consts.ItemTagLimit > 0 {
		out.TagLimit = p.consts.ItemTagLimit
	}
	out.Tags = append(out.Tags, p.tags.Tags...)
	for _, pt := range p.consts.PriceTypes {
		if pt.ID == "free" || pt.ID == "diamond" {
			out.PriceTypes = append(out.PriceTypes, submissions.PriceTypeOption{ID: pt.ID, Title: pt.Title})
		}
	}
	for _, rk := range p.price.Ranks {
		if rk.Valid {
			out.PriceRanks = append(out.PriceRanks, submissions.PriceRankOption{Rank: rk.Rank, Price: rk.Price, MinDiamond: rk.MinDiamond,
				CanUseDiscount: rk.CanUseDiscount, MinDiscount: rk.MinDiscount})
		}
	}
	slices.SortStableFunc(out.PriceRanks, func(a, b submissions.PriceRankOption) int { return cmp.Compare(a.Price, b.Price) })
	out.PriceAdjustTip = p.price.AdjustTip
	out.PC = pcOptions(p.consts, idTitles)
	return out, nil
}

// parsed 取账号的配置解析结果：缓存里的就是库里这一份（sha256 是 sha）就用缓存、不读原文；不然从库里读原文重新解析
// （读到的已经换了一份也照样用它，按它自己的 sha256 记进缓存）。哪一样没存、解析不了就是 nil（也记进缓存，同一份不再反复
// 读原文）。
func (s *Store) parsed(ctx context.Context, accountID int64, sha string) (parsed, error) {
	s.mu.Lock()
	c, ok := s.cache[accountID]
	s.mu.Unlock()
	if ok && c.sha == sha {
		return c, nil
	}
	var raw, price, tags, cur sql.NullString
	err := s.DB.QueryRowContext(ctx, `SELECT raw, price_raw, tags_raw, sha256 FROM netease_form_configs WHERE account_id = ?`, accountID).
		Scan(&raw, &price, &tags, &cur)
	if errors.Is(err, sql.ErrNoRows) {
		return parsed{}, nil
	}
	if err != nil {
		return parsed{}, err
	}
	out := parsed{sha: cur.String}
	if raw.Valid {
		if v, err := netease.ParseFormConfig([]byte(raw.String)); err == nil {
			out.consts = v
		}
	}
	if price.Valid {
		if v, err := netease.ParsePriceSetting([]byte(price.String)); err == nil {
			out.price = v
		}
	}
	if tags.Valid {
		if v, err := netease.ParseItemTags([]byte(tags.String)); err == nil {
			out.tags = v
		}
	}
	if cur.Valid {
		s.mu.Lock()
		s.cache[accountID] = out
		s.mu.Unlock()
	}
	return out, nil
}

// pcOptions 是选项里电脑版这一块（同步生成电脑版）：图位 channel.comp（不含 VIP 的；没有 required，必填按
// submissions.InferPCRequired 推定）、次类别 sub_type.pc["3"]（功能组件）、标签 tag.comp。三样里有没读到的（升级前读到的配置
// 在下一次读到之前也是这样）时状态是 pending。
func pcOptions(c *netease.FormConfig, idTitles func([]netease.FormOption) []submissions.IDTitle) *submissions.PCOptions {
	slots := []submissions.PCSlot{}
	for _, sl := range c.Channels["comp"] {
		if !sl.VIPOnly {
			slots = append(slots, submissions.PCSlot{ID: sl.ID, Title: sl.Title, Width: sl.Width, Height: sl.Height,
				Required: submissions.InferPCRequired(sl.ID), RequiredInferred: true})
		}
	}
	subs := idTitles(c.PCSubTypes[strconv.Itoa(submissions.PCPriType)])
	tags := idTitles(c.PCTags)
	if len(slots) == 0 || len(subs) == 0 || len(tags) == 0 {
		return submissions.EmptyPCOptions(submissions.SlotsPending)
	}
	pc := submissions.EmptyPCOptions(submissions.SlotsReady)
	pc.SubTypes, pc.Tags, pc.Slots = subs, tags, slots
	return pc
}
