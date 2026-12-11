package catalog

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strings"
	"time"

	"arris/internal/apperr"
	"arris/internal/bjtime"
	"arris/internal/db"
)

// Platform 取值。网易接口里端游的路径段是 comp，那是协议层的事；库里统一存 pe / pc。
const (
	PlatformPE = "pe"
	PlatformPC = "pc"
)

func ValidPlatform(p string) bool { return p == PlatformPE || p == PlatformPC }

func errBadPlatform() *apperr.Error {
	return apperr.BadRequest("bad_platform", "平台只能是 pe 或 pc")
}

// errNotOnPlatform：找不到组件在某个平台的那一行，也就是组件没有在这个平台上架过。
func errNotOnPlatform() *apperr.Error {
	return apperr.New(http.StatusNotFound, "not_found", "组件没有在这个平台上架")
}

// Listing 是组件在某个平台上的上架情况（listings 表的一行）。每个组件每个平台最多一行，由镜像自动维护、
// 从不删除，也不会换到别的组件；流水、拉取状态和结算定格都按它的 ID 记。界面上没有独立的"上架项"，
// 它只是组件的一个平台标签。
type Listing struct {
	ID           int64
	ComponentID  int64
	Platform     string
	ItemID       string // 这个平台上的作品自己的 ID，拉订单用它（同一件作品的电脑版和手机版是两个 ID）
	SkipSync     bool   // 这个平台不拉流水、不查缺口（免费作品、前置模组等）；库里已有的流水照常计入结算
	Status       string // 网易侧状态原文，如 online / reviewing
	PriceType    string
	Price        int64
	OnlineTime   string
	FirstSeenAt  int64
	LastSeenAt   int64
	MissingSince *int64 // 这个平台的作品列表里已经看不到它的起始时间；nil = 还在
	// EverListed：曾经确认上架过（见过 online 或非空的上架时间，或者库里有过它的订单）。永不回退，见 NeverListedWith。
	EverListed bool
	// ListedSeenDay：亲眼看见它从"从未上架"变成上架的那一天（北京日期）；没看见过（第一次见到就已经上架、
	// 0003 之前就上架了）是空串。只作记录，不参与上架下限（见 ListedFrom）。
	ListedSeenDay bjtime.Day
	// UnlistedSeenDay：最后一次在网易作品列表里看到它还是从未上架的那一天（北京日期，按开始取列表的时刻）；没看到过是空串。
	UnlistedSeenDay bjtime.Day
	// ListedFrom：上架下限（北京日期）。亲眼看见它从从未上架变成上架的那一次，定格成那时的 UnlistedSeenDay，之后永不改动；
	// 空串 = 没有下限（每天都要拉全）。见 flow.ListingStarts。
	ListedFrom bjtime.Day
	// AbsentCount：连续几次完整的作品列表里没有它；真的见到就清零，到 missingAfterAbsences 记消失。
	AbsentCount int
	// ApplyReviewTime：最近一次在网易作品列表里看到的提审时间原文（apply_review_time）；网易没给过时为空串。网易某一次没给
	// 时不清掉之前的（一轮审核的身份，见 internal/notify 的作品审核：有 → 没有 → 有同一个值不能算又审了一轮）。
	ApplyReviewTime string
}

const listingColumns = `l.id, l.component_id, l.platform, l.item_id, l.skip_sync,
	COALESCE(l.status, ''), COALESCE(l.price_type, ''), COALESCE(l.price, 0), COALESCE(l.online_time, ''),
	l.first_seen_at, l.last_seen_at, l.missing_since, l.ever_listed, COALESCE(l.listed_seen_day, ''), l.absent_count,
	COALESCE(l.unlisted_seen_day, ''), COALESCE(l.listed_from_day, ''), COALESCE(l.apply_review_time, '')`

func scanListing(row interface{ Scan(...any) error }) (*Listing, error) {
	var l Listing
	var missing sql.NullInt64
	var seen, unlisted, from string
	err := row.Scan(&l.ID, &l.ComponentID, &l.Platform, &l.ItemID, &l.SkipSync,
		&l.Status, &l.PriceType, &l.Price, &l.OnlineTime, &l.FirstSeenAt, &l.LastSeenAt, &missing,
		&l.EverListed, &seen, &l.AbsentCount, &unlisted, &from, &l.ApplyReviewTime)
	if err != nil {
		return nil, err
	}
	l.MissingSince = ptrInt(missing)
	l.ListedSeenDay = bjtime.Day(seen)
	l.UnlistedSeenDay = bjtime.Day(unlisted)
	l.ListedFrom = bjtime.Day(from)
	return &l, nil
}

// missingAfterAbsences：连续这么多次完整的作品列表里都没有，才记消失。一次回复里少了几件，可能是网易那边的毛病；
// 记成消失之后调度器就不再拉它，代价比多等一轮大。
const missingAfterAbsences = 2

// absenceGap：两次缺席之间至少隔这么久才算第二次（r15 F1）。
const absenceGap = 10 * time.Minute

// queryListings 按附加条件（以 " AND ..." 开头，可用 l. 和 c. 两个别名）取 listing，
// 按账号、组件排好，同一组件手机版在前（'pe' > 'pc'，所以平台倒序）。
func (s *Store) queryListings(ctx context.Context, where string, args ...any) ([]Listing, error) {
	return s.queryListingsIn(ctx, s.DB, where, args...)
}

// queryListingsIn 与 queryListings 相同，只是在 q（例如调用方的事务）里查。
func (s *Store) queryListingsIn(ctx context.Context, q db.Querier, where string, args ...any) ([]Listing, error) {
	rows, err := q.QueryContext(ctx,
		`SELECT `+listingColumns+` FROM listings l JOIN components c ON c.id = l.component_id
		 WHERE 1 = 1`+where+` ORDER BY c.account_id, l.component_id, l.platform DESC`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Listing
	for rows.Next() {
		l, err := scanListing(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *l)
	}
	return out, rows.Err()
}

// RemoteItem 是从网易作品列表里读到的一项。字段和顺序与 netease.Item 完全相同，可以直接类型转换。
type RemoteItem struct {
	ItemID     string
	Name       string
	Status     string
	PriceType  string
	Price      int64
	OnlineTime string
	// RelateItemID：电脑版作品对应的手机版作品 ID（网易作品列表里的 relate_item_id），空串表示没有。
	// 同一件作品在电脑版上是另一个作品 ID，镜像时靠它把电脑版并入手机版那件的组件；手机版作品的这个字段不用。
	RelateItemID string
	// ApplyReviewTime：最近一次提审的时刻，网易给的原文（apply_review_time）；空串表示这一次没给（镜像时保留之前记下的）。
	ApplyReviewTime string
	// SyncPC、CanSyncPC：作品列表里的 sync_pc_flag、can_synchronize_pc（同步生成电脑版）；nil 表示这一次没给（镜像时保留
	// 之前记下的）。读提交的网易现状时从 listings 取（详情里没有 can_synchronize_pc）。
	SyncPC    *bool
	CanSyncPC *bool
	// PriType：作品列表里的 pri_type（主类别）；nil 表示这一次没给（镜像时保留之前记下的）。提交的选项里"能选的前置组件、主包"
	// 按它挑。
	PriType *int64
	// CreateTime：作品列表里的 create_time 原文（不入库；核对"结果不明"的新建时用）。
	CreateTime string
	// AppointOnlineTime：作品列表里的 appoint_online_time 原文（网易上实际的预约上架时刻）：镜像时记进 listings.appoint_online_time
	// （空串记成 NULL = 没有预约，b103）；作品操作"预约上架"核对时也用。
	AppointOnlineTime string
}

// Ensured 是 EnsureListing 的结果。
type Ensured struct {
	ComponentID  int64
	ListingID    int64
	NewComponent bool // 这次新建了组件
	NewListing   bool // 这次新建了 listing（这件作品第一次出现在这个平台上）
	Renamed      bool // 网易侧改了名，组件名跟着改了
	// Mismatched：这件作品没有落在按关联字段推出来的组件里——它的 listing 早已在别的组件里（listing 不换组件，
	// 原样保留），或者推出来的组件在这个平台已经有别的作品、它只好按自己的作品 ID 自成一个组件。
	Mismatched bool
}

// EnsureListing 确保作品 item 在 platform 上的 listing 和它所属的组件都存在，在调用方的事务 tx 里执行。
//
// 组件的主 ID：手机版作品是它自己的 item_id；电脑版作品带 RelateItemID 时是 RelateItemID（并入手机版那件的
// 组件；那件还没镜像进来就先把组件建出来，主 ID 取 RelateItemID，等它出现时自然对上），不带时是它自己的
// item_id（只在电脑版上架；两个平台用同一个 item_id 的也因此合成一个组件）。
//
// 先按"账号 + 平台 + 这件作品自己的 item_id"找已有的 listing：
//
//   - 找到了：它留在现在的组件里（listing 不换组件，它身上挂着流水历史和结算记录），用 item 更新网易侧信息
//     （状态、价格、上架时间），记下这次看到的时间，清掉消失时间。它所在的组件与按主 ID 推出来的不一样时，
//     Mismatched 为真。
//   - 没找到：按主 ID 找到或新建组件（新建时名字取 item.Name），在它下面新建 listing。那个组件在这个平台已经
//     有别的作品时（两件电脑版作品指向同一件手机版作品），这件按自己的 item_id 自成一个组件，Mismatched
//     为真；那个组件在这个平台也已有别的作品（作品列表自相矛盾）时返回错误。
//
// 组件名跟随网易，以手机版为准：手机版作品总会更新组件名；电脑版作品只在组件没有还在列表里的手机版时才更新
// （两个平台名字不同时，不会每次刷新来回改）。item.Name 为空时不拿它覆盖。
//
// 它只处理这一件作品，不会把同账号同平台的其它 listing 记为消失——那要拿到完整列表才能判断，是
// MirrorListings 的事——所以也适合只有零散作品的场景：一件作品同时有手机版 ID 和电脑版 ID 时，调用
// EnsureListing(pe, {ItemID: 手机版 ID}) 和 EnsureListing(pc, {ItemID: 电脑版 ID, RelateItemID: 手机版 ID})，
// 两条就在同一个组件下，先后顺序不影响结果。重复调用是幂等的；负责人、拉取间隔、备注、
// 分成比例和 skip_sync 都不会被改动。
func (s *Store) EnsureListing(ctx context.Context, tx *sql.Tx, accountID int64, platform string, item RemoteItem) (Ensured, error) {
	if !ValidPlatform(platform) {
		return Ensured{}, errBadPlatform()
	}
	return s.ensureListing(ctx, tx, accountID, platform, item, s.now(), "")
}

// ensureListing 是 EnsureListing 的实现；now 由调用方给，一次镜像里的所有改动用同一个时间。observed 是这一项来自网易作品
// 列表时、开始取列表那一刻的北京日期（只有它能确认"那时还没上架"、定格上架下限）；不是网易作品列表给的（EnsureListing，
// 例如测试里直接登记）为空串。
func (s *Store) ensureListing(ctx context.Context, tx *sql.Tx, accountID int64, platform string, item RemoteItem, now int64,
	observed bjtime.Day) (Ensured, error) {
	var res Ensured
	itemID := strings.TrimSpace(item.ItemID)
	if itemID == "" {
		return res, apperr.BadRequest("bad_item_id", "作品 ID 不能为空")
	}
	name := strings.TrimSpace(item.Name)
	mainID := itemID
	if relate := strings.TrimSpace(item.RelateItemID); platform == PlatformPC && relate != "" {
		mainID = relate
	}

	// 这一次看到它是不是上架的样子：状态 online 或有上架时间。看到过一次就记进 ever_listed，永不回退。
	listedNow := !NeverListed(item.Status, item.OnlineTime)
	// 网易作品列表里它还是从未上架的样子：记下这一天（unlisted_seen_day，换成这一次的；时钟回拨时宁可早）。
	var unlistedDay sql.NullString
	if observed != "" && !listedNow {
		unlistedDay = sql.NullString{String: string(observed), Valid: true}
	}
	var everListed bool
	var prevStatus, prevOnline string
	err := tx.QueryRowContext(ctx,
		`SELECT id, component_id, ever_listed, COALESCE(status, ''), COALESCE(online_time, '') FROM listings
		 WHERE account_id = ? AND platform = ? AND item_id = ?`,
		accountID, platform, itemID).Scan(&res.ListingID, &res.ComponentID, &everListed, &prevStatus, &prevOnline)
	switch {
	case err == nil:
		// 上一次看到时还是从未上架、这一次上架了：亲眼看见了转变，记下这一天（北京日期，只记第一次）；网易作品列表里看见的，
		// 把上架下限定格成最后一次确认它还没上架的那一天（之前没确认过的不定，没有下限）。下限定了就不再改。
		var seenDay sql.NullString
		freeze := false
		if listedNow && NeverListedWith(everListed, prevStatus, prevOnline) {
			seenDay = sql.NullString{String: string(bjtime.Of(time.Unix(now, 0))), Valid: true}
			freeze = observed != ""
		}
		if everListed {
			unlistedDay = sql.NullString{} // 上过架的不再确认"没上架"
		}
		// status_at：状态变了才换成这一次的时刻（总览的待处理"审核通过多久还没上架"用，b97）；没变就原样（空着的也空着，r17 P1：
		// 第一次看到时已经是这个状态的，不知道是什么时候变的）。
		if _, err := tx.ExecContext(ctx,
			`UPDATE listings SET status = NULLIF(?, ''), price_type = NULLIF(?, ''), price = ?, online_time = NULLIF(?, ''),
			        status_at = CASE WHEN COALESCE(status, '') = ? THEN status_at ELSE ? END,
			        appoint_online_time = NULLIF(?, ''),
			        last_seen_at = ?, missing_since = NULL, absent_count = 0, absent_at = NULL, ever_listed = MAX(ever_listed, ?),
			        listed_seen_day = COALESCE(listed_seen_day, ?),
			        listed_from_day = CASE WHEN ? AND listed_from_day IS NULL THEN unlisted_seen_day ELSE listed_from_day END,
			        unlisted_seen_day = COALESCE(?, unlisted_seen_day),
			        apply_review_time = COALESCE(?, apply_review_time),
			        sync_pc_flag = COALESCE(?, sync_pc_flag), can_sync_pc = COALESCE(?, can_sync_pc), pri_type = COALESCE(?, pri_type)
			 WHERE id = ?`,
			item.Status, item.PriceType, item.Price, item.OnlineTime, item.Status, now, strings.TrimSpace(item.AppointOnlineTime), now,
			listedNow, seenDay, freeze, unlistedDay,
			applyReview(item.ApplyReviewTime), flag(item.SyncPC), flag(item.CanSyncPC), item.PriType, res.ListingID); err != nil {
			return res, err
		}
		var expected int64
		err := tx.QueryRowContext(ctx,
			`SELECT id FROM components WHERE account_id = ? AND item_id = ?`, accountID, mainID).Scan(&expected)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return res, err
		}
		res.Mismatched = expected != res.ComponentID
	case errors.Is(err, sql.ErrNoRows):
		component, created, err := componentFor(ctx, tx, accountID, mainID, name, now)
		if err != nil {
			return res, err
		}
		taken, err := platformTaken(ctx, tx, component, platform)
		if err != nil {
			return res, err
		}
		if taken && mainID != itemID {
			// 推出来的组件在这个平台已经有别的作品：不挤掉它，这件按自己的作品 ID 自成一个组件。
			res.Mismatched = true
			if component, created, err = componentFor(ctx, tx, accountID, itemID, name, now); err != nil {
				return res, err
			}
			if taken, err = platformTaken(ctx, tx, component, platform); err != nil {
				return res, err
			}
		}
		if taken {
			return res, apperr.New(http.StatusConflict, "item_conflict",
				"网易作品列表自相矛盾：作品 "+itemID+" 要归入的组件在这个平台已经有别的作品")
		}
		// 第一次见到就已经上架的：只记"曾经上架过"，不记看见转变的那一天（没看见，它之前的日子照常要拉）。
		// 第一次见到时还没上架、来自网易作品列表的：记下确认没上架的那一天。
		r, err := tx.ExecContext(ctx,
			`INSERT INTO listings (component_id, account_id, platform, item_id, status, price_type, price, online_time,
			                       first_seen_at, last_seen_at, ever_listed, unlisted_seen_day, apply_review_time, sync_pc_flag,
			                       can_sync_pc, pri_type, appoint_online_time)
			 VALUES (?, ?, ?, ?, NULLIF(?, ''), NULLIF(?, ''), ?, NULLIF(?, ''), ?, ?, ?, ?, ?, ?, ?, ?, NULLIF(?, ''))`,
			component, accountID, platform, itemID, item.Status, item.PriceType, item.Price, item.OnlineTime, now, now, listedNow,
			unlistedDay, applyReview(item.ApplyReviewTime), flag(item.SyncPC), flag(item.CanSyncPC), item.PriType, strings.TrimSpace(item.AppointOnlineTime))
		if err != nil {
			return res, err
		}
		res.ListingID, _ = r.LastInsertId()
		res.ComponentID, res.NewComponent, res.NewListing = component, created, true
	default:
		return res, err
	}
	if !res.NewComponent {
		if res.Renamed, err = followName(ctx, tx, res.ComponentID, platform, name, now); err != nil {
			return res, err
		}
	}
	return res, nil
}

// maxApplyReview 同 netease.MaxApplyReviewTime（库里的列限 64 个字符）。
const maxApplyReview = 64

// applyReview 是写进库的提审时间：原文照存；空的、太长的（不是网易作品列表给的、绕过了解析的）写 NULL——更新时 NULL 表示
// 保留之前记下的。
func applyReview(raw string) sql.NullString {
	if strings.TrimSpace(raw) == "" || len(raw) > maxApplyReview {
		return sql.NullString{}
	}
	return sql.NullString{String: raw, Valid: true}
}

// flag 是一个可以没有的真假值存进库的写法：nil 为 NULL（UPDATE 里配 COALESCE 保留之前的），否则 0 / 1。
func flag(b *bool) sql.NullInt64 {
	if b == nil {
		return sql.NullInt64{}
	}
	if *b {
		return sql.NullInt64{Int64: 1, Valid: true}
	}
	return sql.NullInt64{Int64: 0, Valid: true}
}

// componentFor 按（账号, 主 ID）找组件，没有就新建（名字取 name）。
func componentFor(ctx context.Context, tx *sql.Tx, accountID int64, mainID, name string, now int64) (id int64, created bool, err error) {
	err = tx.QueryRowContext(ctx,
		`SELECT id FROM components WHERE account_id = ? AND item_id = ?`, accountID, mainID).Scan(&id)
	if !errors.Is(err, sql.ErrNoRows) {
		return id, false, err
	}
	r, err := tx.ExecContext(ctx,
		`INSERT INTO components (account_id, item_id, name, created_at, updated_at) VALUES (?, ?, ?, ?, ?)`,
		accountID, mainID, name, now, now)
	if err != nil {
		return 0, false, err
	}
	id, _ = r.LastInsertId()
	return id, true, nil
}

// platformTaken：组件在这个平台是不是已经有一行了（每个组件每个平台最多一行）。
func platformTaken(ctx context.Context, tx *sql.Tx, componentID int64, platform string) (bool, error) {
	return exists(ctx, tx, `SELECT 1 FROM listings WHERE component_id = ? AND platform = ?`, componentID, platform)
}

// followName 让组件名跟随网易侧的作品名，以手机版为准：手机版作品总会更新；电脑版作品只在组件没有还在列表里的
// 手机版时才更新。name 为空时不覆盖（空名字多半是数据缺失）。返回是否改了名。
func followName(ctx context.Context, tx *sql.Tx, componentID int64, platform, name string, now int64) (bool, error) {
	if name == "" {
		return false, nil
	}
	if platform != PlatformPE {
		hasPE, err := exists(ctx, tx,
			`SELECT 1 FROM listings WHERE component_id = ? AND platform = 'pe' AND missing_since IS NULL`, componentID)
		if err != nil || hasPE {
			return false, err
		}
	}
	r, err := tx.ExecContext(ctx,
		`UPDATE components SET name = ?, updated_at = ? WHERE id = ? AND name <> ?`, name, now, componentID, name)
	if err != nil {
		return false, err
	}
	n, _ := r.RowsAffected()
	return n > 0, nil
}

// MirrorResult 说明一次镜像带来了什么变化。
type MirrorResult struct {
	NewComponents int // 新建的组件
	Added         int // 作品新出现在这个平台上（新建了 listing）
	Updated       int // 已在这个平台上的，刷新了网易侧信息（含消失后重新出现的）
	Renamed       int // 网易侧改了名、组件名跟着改了的
	Missing       int // 这次起记成从这个平台的作品列表里消失的（连续两次完整的列表里都没有，见 MirrorListings）
	Unseen        int // 这次完整的列表里没有、还没到记消失的次数的：先不记消失，下一次还没有才记
	Mismatched    int // 没有落在按关联字段推出来的组件里的（见 Ensured.Mismatched），每次镜像都会重新数
}

// MirrorListings 用网易返回的某账号某平台的完整作品列表刷新组件和它们在这个平台的上架情况：每件作品按
// EnsureListing 的规则找到或新建 listing 和组件（电脑版作品按 relate_item_id 并入手机版那件的组件）；
// 这个账号这个平台上之前还在的 listing，连续 missingAfterAbsences（2）次完整的列表里都没有，才记下消失时间（记成
// 这一次），重新出现时清掉。只有一次没看到的（Unseen）照常拉流水。"连续几次没看到"记在每个上架项自己身上
// （listings.absent_count），真的见到——哪怕是在不完整的列表（MirrorPartial）里——就清零；不靠时钟比先后，同一秒
// 来两次列表、时钟回拨都不会多记或少记。这一次的时刻记进 item_list_checks（见 CompleteListTimes）。
// 什么都不删除：历史流水和结算记录还挂在它们上面。整个过程在一个事务里。
//
// 开始取这份列表的时刻不知道，按现在算；知道的用 MirrorListingsAt。
func (s *Store) MirrorListings(ctx context.Context, accountID int64, platform string, items []RemoteItem) (MirrorResult, error) {
	return s.mirror(ctx, accountID, platform, items, true, 0)
}

// MirrorListingsAt 同 MirrorListings，startedAt 是开始取这份列表第一页的时刻（Unix 秒）：记进 item_list_checks 的"拿到完整
// 列表的时刻"、还没上架的作品"确认没上架的那一天"都按它——列表是在这之后的某一刻生成的，23:59:59 开始取、过了零点才
// 拿到的，不能算作零点以后的列表。startedAt 为 0 时同 MirrorListings。
func (s *Store) MirrorListingsAt(ctx context.Context, accountID int64, platform string, items []RemoteItem, startedAt int64) (MirrorResult, error) {
	return s.mirror(ctx, accountID, platform, items, true, startedAt)
}

// MirrorPartial 与 MirrorListings 相同，只是 items 不是完整的列表（网易只给了一部分）：拿到的照常新增、更新，
// 但不把任何作品标成消失——没拿到不等于下架了。
func (s *Store) MirrorPartial(ctx context.Context, accountID int64, platform string, items []RemoteItem) (MirrorResult, error) {
	return s.mirror(ctx, accountID, platform, items, false, 0)
}

// MirrorPartialAt 同 MirrorPartial，startedAt 同 MirrorListingsAt。
func (s *Store) MirrorPartialAt(ctx context.Context, accountID int64, platform string, items []RemoteItem, startedAt int64) (MirrorResult, error) {
	return s.mirror(ctx, accountID, platform, items, false, startedAt)
}

// mirror 是 MirrorListings、MirrorPartial 的实现；complete 为假时不记消失。startedAt 是开始取列表的时刻（0 = 按现在）：
// 完整列表的时刻、确认没上架的日子按它；消失的时刻、最近看到的时刻按现在（写库的时刻，不早于列表生成的时刻）。
func (s *Store) mirror(ctx context.Context, accountID int64, platform string, items []RemoteItem, complete bool, startedAt int64) (MirrorResult, error) {
	var res MirrorResult
	if !ValidPlatform(platform) {
		return res, errBadPlatform()
	}
	now := s.now()
	if startedAt <= 0 || startedAt > now {
		startedAt = now
	}
	observed := bjtime.Of(time.Unix(startedAt, 0))
	err := db.Tx(ctx, s.DB, func(tx *sql.Tx) error {
		seen := make(map[string]bool, len(items))
		for _, it := range items {
			itemID := strings.TrimSpace(it.ItemID)
			if itemID == "" || seen[itemID] {
				continue
			}
			seen[itemID] = true
			it.ItemID = itemID
			e, err := s.ensureListing(ctx, tx, accountID, platform, it, now, observed)
			if err != nil {
				return err
			}
			if e.NewComponent {
				res.NewComponents++
			}
			if e.NewListing {
				res.Added++
			} else {
				res.Updated++
			}
			if e.Renamed {
				res.Renamed++
			}
			if e.Mismatched {
				res.Mismatched++
			}
		}
		if !complete {
			return nil
		}
		// 记下这一次完整的列表（只往后走）：计算分成前看结算期结束之后拿到过没有（见 CompleteListTimes）。
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO item_list_checks (account_id, platform, complete_at) VALUES (?, ?, ?)
			 ON CONFLICT (account_id, platform) DO UPDATE SET complete_at = MAX(complete_at, excluded.complete_at)`,
			accountID, platform, startedAt); err != nil {
			return err
		}
		// 之前还在、这次没出现的：连续缺席的次数加一，到 missingAfterAbsences 记消失。按这个平台上作品自己的 ID 比，
		// 只看这一个平台：作品只从电脑版下架时，手机版不受影响。
		// 两次缺席之间至少隔 absenceGap 才算第二次（r15 F1）：紧挨着的两次读不把网易一次瞬时的漏项凑成"连续两次"。
		rows, err := tx.QueryContext(ctx,
			`SELECT id, item_id, absent_count, absent_at FROM listings WHERE account_id = ? AND platform = ? AND missing_since IS NULL`,
			accountID, platform)
		if err != nil {
			return err
		}
		type absence struct {
			id    int64
			count int
			at    int64
		}
		var absent []absence
		for rows.Next() {
			var a absence
			var itemID string
			var at sql.NullInt64
			if err := rows.Scan(&a.id, &itemID, &a.count, &at); err != nil {
				rows.Close()
				return err
			}
			if !seen[itemID] {
				a.at = at.Int64
				if a.count == 0 || !at.Valid || now-at.Int64 >= int64(absenceGap/time.Second) {
					a.count++
					a.at = now
				}
				absent = append(absent, a)
			}
		}
		// 先看遍历本身有没有出错：漏读几行就会少记几个消失。
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		if err := rows.Close(); err != nil {
			return err
		}
		for _, a := range absent {
			var missing sql.NullInt64
			if a.count >= missingAfterAbsences {
				missing = sql.NullInt64{Int64: now, Valid: true}
				res.Missing++
			} else {
				res.Unseen++
			}
			if _, err := tx.ExecContext(ctx, `UPDATE listings SET absent_count = ?, absent_at = ?, missing_since = ? WHERE id = ?`,
				a.count, a.at, missing, a.id); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return MirrorResult{}, err
	}
	return res, nil
}

// MarkDeleted 把上架项 listingID 记成从网易的作品列表里消失了（at 起）：平台自己删掉了这件作品、又刚读过完整的列表确认它不在了
// （作品操作"删除"，b94），不等定时拉取连续缺席 missingAfterAbsences 次。已经记过消失的不改。
func (s *Store) MarkDeleted(ctx context.Context, listingID, at int64) error {
	_, err := s.DB.ExecContext(ctx, `UPDATE listings SET absent_count = MAX(absent_count, ?), missing_since = COALESCE(missing_since, ?) WHERE id = ?`,
		missingAfterAbsences, at, listingID)
	return err
}

// AccountPlatform 是一个"网易账号 × 平台"。
type AccountPlatform struct {
	AccountID int64
	Platform  string
}

// CompleteListTimes 返回各"账号 × 平台"最近一次拿到完整作品列表（MirrorListings）的时刻（Unix 秒，开始取第一页的时刻，见
// MirrorListingsAt）；从没拿到过的不在
// 结果里。q 可以是调用方的事务。只给计算分成前的检查用：结算期结束之后没拿到过完整列表的，可能有没发现的作品。
func CompleteListTimes(ctx context.Context, q db.Querier) (map[AccountPlatform]int64, error) {
	rows, err := q.QueryContext(ctx, `SELECT account_id, platform, complete_at FROM item_list_checks`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[AccountPlatform]int64)
	for rows.Next() {
		var k AccountPlatform
		var at int64
		if err := rows.Scan(&k.AccountID, &k.Platform, &at); err != nil {
			return nil, err
		}
		out[k] = at
	}
	return out, rows.Err()
}

// ListingFilter 的零值表示全部。
type ListingFilter struct {
	AccountID   int64
	ComponentID int64
	Platform    string
}

// ListListings 返回符合条件的 listing，按账号、组件排好，同一组件手机版在前。
// 列组件时用 ListComponents / GetComponent 就能带出各平台的上架情况，这里给按账号、按平台成批取的场合用。
func (s *Store) ListListings(ctx context.Context, f ListingFilter) ([]Listing, error) {
	var where string
	var args []any
	if f.AccountID != 0 {
		where += ` AND c.account_id = ?`
		args = append(args, f.AccountID)
	}
	if f.ComponentID != 0 {
		where += ` AND l.component_id = ?`
		args = append(args, f.ComponentID)
	}
	if f.Platform != "" {
		where += ` AND l.platform = ?`
		args = append(args, f.Platform)
	}
	return s.queryListings(ctx, where, args...)
}

func (s *Store) GetListing(ctx context.Context, id int64) (*Listing, error) {
	l, err := scanListing(s.DB.QueryRowContext(ctx, `SELECT `+listingColumns+` FROM listings l WHERE l.id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, errNotOnPlatform()
	}
	return l, err
}

// SetSkipSync 设置组件在某个平台上是否跳过流水拉取（免费作品、前置模组等没有流水的）。
// 跳过只影响拉取和缺口检查：库里已有的流水照常计入结算。镜像不会改动这个设置。审计动作是 items.skip_sync_set，target 是组件 ID。
// 本来就是这样（提交的和现在的一样）时什么都不写，不记审计。
func (s *Store) SetSkipSync(ctx context.Context, componentID int64, platform string, skip bool) error {
	if !ValidPlatform(platform) {
		return errBadPlatform()
	}
	return db.Tx(ctx, s.DB, func(tx *sql.Tx) error {
		var current bool
		err := tx.QueryRowContext(ctx, `SELECT skip_sync FROM listings WHERE component_id = ? AND platform = ?`,
			componentID, platform).Scan(&current)
		if errors.Is(err, sql.ErrNoRows) {
			ok, err := exists(ctx, tx, `SELECT 1 FROM components WHERE id = ?`, componentID)
			if err != nil {
				return err
			}
			if !ok {
				return apperr.NotFound("组件")
			}
			return errNotOnPlatform()
		}
		if err != nil {
			return err
		}
		if current == skip {
			return nil // 本来就是这样
		}
		if _, err := tx.ExecContext(ctx,
			`UPDATE listings SET skip_sync = ? WHERE component_id = ? AND platform = ?`, skip, componentID, platform); err != nil {
			return err
		}
		return s.audit(ctx, tx, "items.skip_sync_set", componentTarget(componentID),
			map[string]any{"platform": platform, "skip_sync": skip})
	})
}
