package submissions

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"arris/internal/apperr"
	"arris/internal/catalog"
	"arris/internal/db"
	"arris/internal/flow"
)

// r10 复查（b83）的两样：
//
//   - 平台自己认"写之后新出现的作品"：核对时（和写之前再查时）对每件读一次详情（一次最多 maxDetailReads 件，走账号的队列），拿
//     资源包的 md5、别的文件（宣传图、视频、封面、授权证明）的地址和这份提交的回执比：对得上（same）→ 不许再发、只能算成功并
//     选中它（或放弃）；读不到、没有可比的、比了都不同（unknown）→ 仍然挡着。same 分两种（b117，match_by）：有一个文件的地址
//     相同（url：地址是那一次上传独有的）→ 认出了那次建成的作品；只有资源包的 md5 相同（md5：有人在网易的网页上用同一个 zip
//     另建一件，md5 也一样）→ 可能是那次建成的，也可能是另建的，算成功并选中它要人确认在网页上看过（confirmed_platform_created）。"比了都不同就不是它"（different）靠的两个前提没在真机核实
//     （见 matchMD5Verified、matchURLVerified，r11 P1），这一版不下这个结论；平台自己发过的作品（别的提交落库了的编号）照样
//     直接算 different。认过的记在 submission_sends.match_cache，不再读。
//   - 账号名下"未了结的新建"（N4，表 uncertain_creates）：一份提交的新建写结果不明（或要排队确认）时记下它的基线和回执里认作品
//     用的；这份提交算成功时了结。之后同一个账号任何一份提交新建写之前（第一次写、再发都算），拿每条没了结的再查一遍列表：有不在
//     那份基线里、又不是平台自己发过的作品，认出来是它建成的（same）→ 这一次不写，这一份进入结果不明（r11 P2，见
//     accountRecheck）；认不出（unknown）→ 不写；认出来不是（different）→ 记进 excluded，不再读。撤销、放弃都不了结；认不出
//     的一直挡着时由人手动了结（r11 P3，send_uncertain.go）。

// matchMD5Verified、matchURLVerified：认作品时"不是它"（different）凭的两个前提核实了没有（r11 P1）。哪个关着就不拿哪一样判
// different；两个都关着时 different 一律当 unknown；两个都开着才要两样都比过、都不同。same 照认（任一样相同就是它，不靠前提）。
//   - md5：详情里资源包的 res_md5（res_info、cdn_info）就是上传的 zip 的 md5。
//   - 地址：详情里的图、视频、封面、授权证明、详情插图的地址就是回执里的 url（整串逐字相同）。
//
// 核实（b94 打开）：2026-12-10 测试提交（1 件作品）建成后第一时间与 65 分钟后各只读读回一次，两次逐行相同——
// res[0].res_info.res_md5 = 上传的资源包的 md5（= 资源包回执的 md5）；channel[].channel_url（6 个）、video_info_list[0].url 与
// cover、corp_proof_image、info 里的 <img src>（共 10 个地址）= 各自回执的 url，整串逐字相同；作品仍是 init、详情里没有 cdn_info。
// 没覆盖到的：提审、审核通过、上架之后这些值变不变（所以"不是它"只对此刻在作品列表里是 init 的新作品下，见 recognize）；上架后
// 多出来的 cdn_info.res_md5；只有一件作品的样本。详情里一个可比的地址都没有、或没有 res_md5 的（比如前置模组）照旧 unknown（两样
// 都要比过）。另有一条事实（2026-12-09）：公开主机的图片回执里的 md5 不是传出去那些字节的（文件服务器会重新处理图片）——认作品
// 只用资源包的 md5 和文件的地址，不用图片的 md5，也不靠"图片内容原样"。
var matchMD5Verified, matchURLVerified = true, true

// differentAllowed：这一版能不能下"不是它"（different）的结论（至少一样前提核实了）。平台自己发过的作品不在此列（总是 different）。
func differentAllowed() bool { return matchMD5Verified || matchURLVerified }

// same 是凭什么认出来的（CheckItem.MatchBy，b117）。
const (
	MatchByURL = "url" // 有一个文件的地址和回执一样（两样都中也写它）
	MatchByMD5 = "md5" // 只有资源包的 md5 一样
)

// recognized 是一串 found 里平台认出来的（same）该怎么选（b119）：
//   - 有凭文件地址认出来的（url）：就是它——只能选它（不给 item_id 就是它），不用人确认；同一次里只凭 md5 认出来的那几件不能选
//     （那次写只建成一件，地址对上的才是）。有几件 url 的（没见过）取 found 里的第一件。
//   - 没有 url、只凭 md5 的：一件时就是它（要人确认）；几件时要人用 item_id 指明是其中哪一件（也要确认）。
type recognized struct {
	url int   // 凭地址认出来的那一件在 found 里的下标；没有时 -1
	md5 []int // 只凭 md5 认出来的那几件的下标（有 url 时它们不能选）
}

func recognizedOf(found []CheckItem) recognized {
	r := recognized{url: -1}
	for i, it := range found {
		switch {
		case it.Match != MatchSame:
		case it.MatchBy == MatchByMD5:
			r.md5 = append(r.md5, i)
		case r.url < 0:
			r.url = i
		}
	}
	return r
}

// any：认出了至少一件。
func (r recognized) any() bool { return r.url >= 0 || len(r.md5) > 0 }

// sole 是不用人指明就是它的那一件的下标（url 的那件；没有时只有一件 md5 的那件）；要人指明、没有认出来的 -1。
func (r recognized) sole() int {
	switch {
	case r.url >= 0:
		return r.url
	case len(r.md5) == 1:
		return r.md5[0]
	}
	return -1
}

// md5IDs 是只凭 md5 认出来的那几件的编号。
func (r recognized) md5IDs(found []CheckItem) []string {
	out := make([]string, 0, len(r.md5))
	for _, i := range r.md5 {
		out = append(out, found[i].ItemID)
	}
	return out
}

// pick 是选中的那一件（itemID 为空时不用指明就是它的那一件）在 found 里的下标：凭地址认出来的只能选它；只凭 md5 的要是其中之一，
// 几件时要指明（400 item_id_required）。what 是这件事的说法（"这次建成的"、"那次建成的"）。
func (r recognized) pick(found []CheckItem, itemID, what string) (int, error) {
	if r.url >= 0 {
		it := found[r.url]
		if itemID != "" && itemID != it.ItemID {
			return -1, apperr.BadRequest("bad_item_id", "凭文件的地址认出来"+what+"是作品 "+it.ItemID+"：只能选它（item_id 不给，或者给它）；"+
				"只凭资源包 md5 认出来的不能选")
		}
		return r.url, nil
	}
	ids := r.md5IDs(found)
	if itemID == "" {
		if len(r.md5) > 1 {
			return -1, apperr.BadRequest("item_id_required", fmt.Sprintf("只凭资源包的 md5 认出来的有 %d 件（%s）：可能都是有人用同一个资源包另建的，"+
				"也可能其中一件是%s——在网易的网页上看过之后用 item_id 指明是哪一件", len(ids), joinIDs(ids), what))
		}
		return r.md5[0], nil
	}
	for _, i := range r.md5 {
		if found[i].ItemID == itemID {
			return i, nil
		}
	}
	return -1, apperr.BadRequest("bad_item_id", "平台只凭资源包 md5 认出来的是 "+joinIDs(ids)+"：item_id 要是其中之一")
}

// 认作品的结果（CheckItem.Match）。
const (
	MatchSame      = "same"
	MatchDifferent = "different"
	MatchUnknown   = "unknown"
	// maxDetailReads：一次核对（或写之前再查）最多读几件作品的详情。
	maxDetailReads = 10
)

// receiptMarks 是一份提交的回执里拿来认作品的：资源包的 md5、别的文件的地址。
type receiptMarks struct {
	MD5s []string `json:"package_md5"`
	URLs []string `json:"urls"`
}

// matchResult 是认过的一件（match_cache 的值）。By 是 same 凭什么认出来的（b117 之前记下的没有，按说明的文字补）。
type matchResult struct {
	Match string `json:"match"`
	Why   string `json:"why"`
	By    string `json:"by,omitempty"`
}

// by 是 same 凭什么认出来的；b117 之前记下的没有这一项，按说明的文字补（matchMarks 写的两种说法）。
func (c matchResult) by() string {
	if c.Match != MatchSame || c.By != "" {
		return c.By
	}
	if strings.Contains(c.Why, "地址") {
		return MatchByURL
	}
	return MatchByMD5
}

// marksOf 是提交 id 的回执里认作品用的（资源包回执里的 md5，别的回执里的 url）。
func marksOf(ctx context.Context, q db.Querier, id int64) (receiptMarks, error) {
	m := receiptMarks{MD5s: []string{}, URLs: []string{}}
	rows, err := q.QueryContext(ctx, `SELECT f.role, r.body, COALESCE(r.url, '') FROM submission_receipts r
		JOIN submission_files f ON f.id = r.file_id WHERE r.submission_id = ? ORDER BY r.file_id`, id)
	if err != nil {
		return m, err
	}
	defer rows.Close()
	for rows.Next() {
		var role, body, url string
		if err := rows.Scan(&role, &body, &url); err != nil {
			return m, err
		}
		if role == RolePackage {
			if sum := strings.ToLower(receiptMD5(body)); sum != "" && !slices.Contains(m.MD5s, sum) {
				m.MD5s = append(m.MD5s, sum)
			}
			continue
		}
		if url != "" && !slices.Contains(m.URLs, url) {
			m.URLs = append(m.URLs, url)
		}
	}
	return m, rows.Err()
}

// detailMarks 是一件作品详情里认作品用的：资源包的 md5（res[].res_info.res_md5、res[].cdn_info.res_md5），文件的地址
// （channel[].channel_url、video_info_list[].url / cover、corp_proof_image）。
func detailMarks(raw json.RawMessage) (md5s, urls []string) {
	var d struct {
		Res []struct {
			ResInfo struct {
				MD5 string `json:"res_md5"`
			} `json:"res_info"`
			CDNInfo struct {
				MD5 string `json:"res_md5"`
			} `json:"cdn_info"`
		} `json:"res"`
		Channel []struct {
			URL json.RawMessage `json:"channel_url"`
		} `json:"channel"`
		Videos []struct {
			URL   json.RawMessage `json:"url"`
			Cover json.RawMessage `json:"cover"`
		} `json:"video_info_list"`
		Proof json.RawMessage `json:"corp_proof_image"`
	}
	_ = json.Unmarshal(raw, &d)
	addURL := func(v json.RawMessage) {
		var s string
		if json.Unmarshal(v, &s) == nil && s != "" {
			urls = append(urls, s)
		}
	}
	for _, r := range d.Res {
		for _, sum := range []string{r.ResInfo.MD5, r.CDNInfo.MD5} {
			if sum = strings.ToLower(strings.TrimSpace(sum)); sum != "" {
				md5s = append(md5s, sum)
			}
		}
	}
	for _, c := range d.Channel {
		addURL(c.URL)
	}
	for _, v := range d.Videos {
		addURL(v.URL)
		addURL(v.Cover)
	}
	addURL(d.Proof)
	return md5s, urls
}

func short(s string) string {
	if len(s) <= 8 {
		return s
	}
	return s[:8] + "…"
}

// matchMarks 认一件作品的详情是不是这份提交建成的。
func matchMarks(m receiptMarks, raw json.RawMessage) (string, string) {
	match, why, _ := matchMarksBy(m, raw)
	return match, why
}

// matchMarksBy 同 matchMarks，另给出 same 凭什么认出来的（MatchByURL、MatchByMD5；不是 same 时空串）。地址先比：两样都中算 url。
func matchMarksBy(m receiptMarks, raw json.RawMessage) (string, string, string) {
	md5s, urls := detailMarks(raw)
	for _, u := range m.URLs {
		if slices.Contains(urls, u) {
			return MatchSame, "有一个文件的地址和这份提交的回执一样", MatchByURL
		}
	}
	for _, sum := range m.MD5s {
		if slices.Contains(md5s, sum) {
			return MatchSame, "只有资源包的 md5 和这份提交传的一样（文件的地址一个都不同）：可能是那次建成的，也可能是有人用同一个资源包另建的", MatchByMD5
		}
	}
	// "不是它"只凭核实了的前提（matchMD5Verified、matchURLVerified）：都核实了要两样都比过、都不同；只核实了一样就只凭那一样。
	md5Diff := len(m.MD5s) > 0 && len(md5s) > 0
	urlDiff := len(m.URLs) > 0 && len(urls) > 0
	md5Text := fmt.Sprintf("资源包的 md5 不同（这份提交 %s，它 %s）", short(firstOf(m.MD5s)), short(firstOf(md5s)))
	switch {
	case matchMD5Verified && matchURLVerified && md5Diff && urlDiff:
		return MatchDifferent, md5Text + "，文件的地址也没有一个相同", ""
	case matchMD5Verified && !matchURLVerified && md5Diff:
		return MatchDifferent, md5Text, ""
	case matchURLVerified && !matchMD5Verified && urlDiff:
		return MatchDifferent, "文件的地址没有一个相同", ""
	case !differentAllowed() && (md5Diff || urlDiff):
		return MatchUnknown, "资源包的 md5、文件的地址没有相同的；这一版只认“就是它”：md5 / 地址的对应关系还没在真机核实，不凭不同就排除", ""
	}
	return MatchUnknown, "没有可比的（资源包的 md5、文件的地址有一样两边没都有）", ""
}

func firstOf(list []string) string {
	if len(list) == 0 {
		return ""
	}
	return list[0]
}

// knownItems 是平台自己发过的作品（别的提交落库了的编号）→ 提交编号；except 是不算的那份提交。
func knownItems(ctx context.Context, q db.Querier, except int64) (map[string]int64, error) {
	rows, err := q.QueryContext(ctx, `SELECT item_id, submission_id FROM submission_sends WHERE item_id IS NOT NULL AND submission_id <> ?`, except)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int64{}
	for rows.Next() {
		var item string
		var sub int64
		if err := rows.Scan(&item, &sub); err != nil {
			return nil, err
		}
		out[item] = sub
	}
	return out, rows.Err()
}

func parseCache(n sql.NullString) map[string]matchResult {
	out := map[string]matchResult{}
	if n.Valid {
		_ = json.Unmarshal([]byte(n.String), &out)
	}
	return out
}

// recognize 给 items 填上 Match、MatchReason：平台自己发过的是 different；认过的照 cache；别的读详情（budget 是还能读几件），
// 认出来的（same、different）记进 cache。details 不为 nil 时记下读过详情的那几件里资源包的 md5（作品编号 → md5）。
func (s *Store) recognize(ctx context.Context, accountID int64, platform string, items []CheckItem, marks receiptMarks,
	cache map[string]matchResult, known map[string]int64, budget *int, details map[string][]string) {
	for i := range items {
		it := &items[i]
		if sub, ok := known[it.ItemID]; ok {
			it.Match, it.MatchReason = MatchDifferent, fmt.Sprintf("平台发过的作品（提交 %d）", sub)
			continue
		}
		// 认过的照旧（"不是它"只在这一版还能下这个结论时照旧：开关关着时记下的 different 不算，重新读）。
		if c, ok := cache[it.ItemID]; ok && (c.Match == MatchSame || differentAllowed()) {
			it.Match, it.MatchReason, it.MatchBy = c.Match, c.Why, c.by()
			sameNameNotDifferent(it)
			continue
		}
		switch {
		case s.Bases == nil:
			it.Match, it.MatchReason = MatchUnknown, "服务没有接上网易，没读详情"
			continue
		case *budget <= 0:
			it.Match, it.MatchReason = MatchUnknown, fmt.Sprintf("这一次没读它的详情（一次最多读 %d 件）", maxDetailReads)
			continue
		}
		*budget--
		raw, err := s.Bases.ReadItemDetail(ctx, accountID, platform, it.ItemID)
		if err != nil {
			it.Match, it.MatchReason = MatchUnknown, "读它的详情失败："+err.Error()
			continue
		}
		it.Match, it.MatchReason, it.MatchBy = matchMarksBy(marks, raw)
		if it.Match == MatchDifferent && it.Status != "init" {
			// 提审 / 上架之后详情里的 md5、地址变不变没看过：不是 init 的不下"不是它"的结论（b94）。
			it.Match, it.MatchReason = MatchUnknown, it.MatchReason+"；但它此刻不是待提交审核（"+it.Status+"）：提审、上架之后这些值变不变没核实，不凭不同就排除"
		}
		sameNameNotDifferent(it)
		if details != nil {
			details[it.ItemID], _ = detailMarks(raw)
		}
		if it.Match != MatchUnknown {
			cache[it.ItemID] = matchResult{Match: it.Match, Why: it.MatchReason, By: it.MatchBy}
		}
	}
}

// sameNameNotDifferent：和这一份（或那次新建）同名的（规整之后）不下"不是它"的结论，降成 unknown（r16 S1）——结果不明之后同一个
// 账号里新出现的同名作品几乎一定就是它自己，md5、地址都对不上只说明前提错了；网页上真有人建了一件同名的不相干作品，本来就该人看一眼。
// 平台自己发过的作品（known）不走这里。
func sameNameNotDifferent(it *CheckItem) {
	if it.Match == MatchDifferent && it.SameName {
		it.Match, it.MatchReason = MatchUnknown, it.MatchReason+"；但它和这一份同名：同名的不凭不同就排除"
	}
}

// blockingItems 是挡着的（不是"认出来不是它"的；没认过的旧结果也算）。
func blockingItems(items []CheckItem) []CheckItem {
	var out []CheckItem
	for _, it := range items {
		if it.Match != MatchDifferent {
			out = append(out, it)
		}
	}
	return out
}

// listProblem 是作品列表不完整的说明；完整时空串。
func listProblem(l flow.ItemList) string {
	if l.Complete {
		return ""
	}
	if l.Problem != "" {
		return "作品列表不完整：" + l.Problem
	}
	return fmt.Sprintf("作品列表不完整：网易说有 %d 件、读到 %d 件", l.Want, len(l.Items))
}

// saveCache 存下认过的（不随取消）。
func (s *Store) saveCache(ctx context.Context, id int64, cache map[string]matchResult) {
	if len(cache) == 0 {
		return
	}
	text, _ := json.Marshal(cache)
	_, _ = s.DB.ExecContext(context.WithoutCancel(ctx), `UPDATE submission_sends SET match_cache = ? WHERE submission_id = ?`, string(text), id)
}

// ───────────────────────── 账号名下未了结的新建 ─────────────────────────

// recordUncertainCreate 在提交 id 的新建写结果不明（或要排队确认）时记下账号名下未了结的新建（已经有一条没了结的就不再记）。
// 作品编号已经落库、没有基线的不记。
func recordUncertainCreate(ctx context.Context, tx *sql.Tx, id, now int64) error {
	var kind string
	var account int64
	var name sql.NullString
	err := tx.QueryRowContext(ctx, `SELECT kind, account_id, json_extract(form, '$.item_name') FROM submissions WHERE id = ?`, id).Scan(&kind,
		&account, &name)
	if err != nil || kind != KindNew {
		return err
	}
	var before sql.NullString
	var item sql.NullString
	var first, uncertain sql.NullInt64
	if err := tx.QueryRowContext(ctx, `SELECT items_before, item_id, first_write_at, uncertain_at FROM submission_sends WHERE submission_id = ?`,
		id).Scan(&before, &item, &first, &uncertain); err != nil {
		return err
	}
	if item.Valid || !before.Valid {
		return nil
	}
	marks, err := marksOf(ctx, tx, id)
	if err != nil {
		return err
	}
	text, _ := json.Marshal(marks)
	at := now
	if uncertain.Valid {
		at = uncertain.Int64
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO uncertain_creates (account_id, submission_id, item_name, items_before, first_write_at,
		uncertain_at, marks, created_at) SELECT ?, ?, ?, ?, ?, ?, ?, ?
		WHERE NOT EXISTS (SELECT 1 FROM uncertain_creates WHERE submission_id = ? AND resolved_at IS NULL)`,
		account, id, strings.TrimSpace(name.String), before.String, first, at, string(text), now, id)
	return err
}

// resolveCreates 了结提交 id 名下没了结的新建（这份提交算成功了，itemID 是建成的那件）。
func resolveCreates(ctx context.Context, q db.Querier, id int64, itemID string, now int64) error {
	_, err := q.ExecContext(ctx, `UPDATE uncertain_creates SET resolved_at = ?, resolution = 'sent', matched_item_id = NULLIF(?, '')
		WHERE submission_id = ? AND resolved_at IS NULL`, now, itemID, id)
	return err
}

type uncertainCreate struct {
	id           int64
	accountID    int64
	submissionID sql.NullInt64
	name         string
	before       []string
	firstWriteAt int64
	uncertainAt  int64
	createdAt    int64
	marks        receiptMarks
	excluded     []string
	resolvedAt   sql.NullInt64
	resolution   sql.NullString
	matchedItem  sql.NullString
	lastWriteAt  int64 // 那份提交最后一次写作品的时刻（r13 N4）；提交删了时 0
}

const uncertainColumns = `id, account_id, submission_id, item_name, items_before, COALESCE(first_write_at, 0), uncertain_at, created_at, marks,
	COALESCE(excluded, '[]'), resolved_at, resolution, matched_item_id,
	COALESCE((SELECT last_write_at FROM submission_sends x WHERE x.submission_id = uncertain_creates.submission_id), 0)`

func scanUncertain(row interface{ Scan(...any) error }) (*uncertainCreate, error) {
	var e uncertainCreate
	var before, marks, excluded string
	if err := row.Scan(&e.id, &e.accountID, &e.submissionID, &e.name, &before, &e.firstWriteAt, &e.uncertainAt, &e.createdAt, &marks, &excluded,
		&e.resolvedAt, &e.resolution, &e.matchedItem, &e.lastWriteAt); err != nil {
		return nil, err
	}
	_ = json.Unmarshal([]byte(before), &e.before)
	_ = json.Unmarshal([]byte(marks), &e.marks)
	_ = json.Unmarshal([]byte(excluded), &e.excluded)
	return &e, nil
}

// openCreates 是账号名下没了结的新建（except 那份提交自己的不算；0 是都算）。
func openCreates(ctx context.Context, q db.Querier, accountID, except int64) ([]*uncertainCreate, error) {
	rows, err := q.QueryContext(ctx, `SELECT `+uncertainColumns+` FROM uncertain_creates WHERE account_id = ? AND resolved_at IS NULL
		AND (submission_id IS NULL OR submission_id <> ?) ORDER BY id`, accountID, except)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*uncertainCreate
	for rows.Next() {
		e, err := scanUncertain(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// loadCreate 读一条（不存在时 nil）。
func loadCreate(ctx context.Context, q db.Querier, id int64) (*uncertainCreate, error) {
	e, err := scanUncertain(q.QueryRowContext(ctx, `SELECT `+uncertainColumns+` FROM uncertain_creates WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return e, err
}

// since 是这条的"那次写"：那份提交最后一次写作品的时刻（r13 N4：之后每次再写都往后推）；没有时是结果不明的那次写、第一次写。
func (e *uncertainCreate) since() int64 {
	return max(e.lastWriteAt, e.uncertainAt, e.firstWriteAt)
}

// first 是这条的第一次写（没记下时是结果不明的那次写）。
func (e *uncertainCreate) first() int64 {
	if e.firstWriteAt > 0 {
		return e.firstWriteAt
	}
	return e.uncertainAt
}

// candidates 是作品列表里这条的基线之后新出现的作品（limit 是最多几件，0 不限）；认出来不是它的（excluded）只在这一版还能下
// "不是它"的结论时去掉（开关关着时记下的不算）。
func (e *uncertainCreate) candidates(works []catalog.RemoteItem, limit int) []CheckItem {
	var out []CheckItem
	for _, it := range newWorksN(works, e.before, e.firstWriteAt, e.name, limit) {
		if !differentAllowed() || !slices.Contains(e.excluded, it.ItemID) {
			out = append(out, it)
		}
	}
	return out
}

// whoShort 同 who，提交写成"提交 #n "（给人看的一句话里用，后面直接接动词）。
func (e *uncertainCreate) whoShort() string {
	if e.submissionID.Valid {
		return fmt.Sprintf("提交 #%d ", e.submissionID.Int64)
	}
	return "一份已删除的提交"
}

func (e *uncertainCreate) who() string {
	if e.submissionID.Valid {
		return fmt.Sprintf("提交 %d", e.submissionID.Int64)
	}
	return "一份已删除的提交"
}

// UncertainRef 是核对结果里"挡住这一份的账号名下那条未了结的新建"（r11 P2）。
type UncertainRef struct {
	ID           int64  `json:"id" doc:"账号名下未了结的新建的编号（GET /api/netease/accounts/{account_id}/uncertain-creates 里的 id）"`
	SubmissionID *int64 `json:"submission_id" doc:"那次新建是哪份提交的；提交被永久删除后 null"`
	ItemName     string `json:"item_name" doc:"那次新建的作品名"`
	FirstWriteAt int64  `json:"first_write_at" doc:"那次新建第一次写的时刻"`
	Resolution   string `json:"resolution" enum:"sent,matched,not_created," doc:"那一条已经了结时怎么了结的；没了结时空串"`
	// Claimed：r13 N1。
	Claimed  bool `json:"claimed" doc:"那一条已经认领了作品（matched_item_id），而这一份的资源包和它一样：这个包已经建成了作品，再发被挡（same_work_claimed），出路只有放弃"`
	SameWork bool `json:"same_work" doc:"这一份的资源包和那次新建传的（或认出来的那件的）一样：就是同一件作品，只能算成功并选中它，不能定成另一件作品（different_work）"`
}

func (e *uncertainCreate) ref() *UncertainRef {
	return &UncertainRef{ID: e.id, SubmissionID: ptr(e.submissionID), ItemName: e.name, FirstWriteAt: e.since(), Resolution: nullText(e.resolution)}
}

// recheckHit 是账号名下没了结的新建挡住这一次写的那一条：uncertain_create_found（认出了那次建成的作品）或
// uncertain_create_unresolved（有认不出的新作品）。
type recheckHit struct {
	code, reason string
	create       *uncertainCreate
	found        []CheckItem
	sameWork     bool
}

// sameWork：这一份（sub）回执里资源包的 md5 和那次新建回执里的、或者认出来的那件详情里的一样——同一件作品。资源包回执的 md5
// 真机对得上传出去的字节，两份回执相同就是同一个 zip；详情那一侧不靠前提（相同就是相同）。
func sameWork(own receiptMarks, e *uncertainCreate, detailMD5s []string) bool {
	for _, sum := range own.MD5s {
		if slices.Contains(e.marks.MD5s, sum) || slices.Contains(detailMD5s, sum) {
			return true
		}
	}
	return false
}

// recheckCreate 拿一条没了结的新建对作品列表 works 认一遍（budget 是还能读几件详情）：返回基线之后新出现的作品（认过的）和
// 认出来是它建成的那一件的详情里资源包的 md5。认出来不是它的记进 excluded。
func (s *Store) recheckCreate(ctx context.Context, sub *Submission, e *uncertainCreate, works []catalog.RemoteItem,
	known map[string]int64, budget *int) ([]CheckItem, []string, error) {
	cands := e.candidates(works, maxCheckItems)
	if len(cands) == 0 {
		return cands, nil, nil
	}
	details := map[string][]string{}
	s.recognize(ctx, sub.AccountID, sub.Platform, cands, e.marks, map[string]matchResult{}, known, budget, details)
	changed := false
	var sameMD5s []string
	for _, c := range cands {
		switch c.Match {
		case MatchDifferent:
			if !slices.Contains(e.excluded, c.ItemID) {
				e.excluded, changed = append(e.excluded, c.ItemID), true
			}
		}
	}
	// 认出来的那一件（凭地址的先）详情里资源包的 md5（b119）。
	if i := recognizedOf(cands).sole(); i >= 0 {
		sameMD5s = append([]string{}, details[cands[i].ItemID]...)
	} else if rc := recognizedOf(cands); rc.any() {
		sameMD5s = append([]string{}, details[cands[rc.md5[0]].ItemID]...) // 几件只凭 md5 的：它们的 md5 都和那一次一样
	}
	if changed {
		text, _ := json.Marshal(e.excluded)
		if _, err := s.DB.ExecContext(context.WithoutCancel(ctx), `UPDATE uncertain_creates SET excluded = ? WHERE id = ?`, string(text), e.id); err != nil {
			return nil, nil, err
		}
	}
	return cands, sameMD5s, nil
}

// accountRecheck 是新建写之前、拿账号名下每条没了结的新建（sub 自己那份的除外）再查一遍作品列表 works（要是完整的）。返回挡住
// 这一次写的那一条（能写时 nil）：
//   - uncertain_create_found：基线之后新出现的作品里有一件认出来就是那次建成的（same）。不了结那一条、不放行这一份（r11 P2）：
//     这一份进入结果不明（见 stopFoundCreate），只能算成功并选中认出来的那件（同时了结那一条），或者由人确认"这是另一件作品"
//     （resolve different_work）才了结那一条、放行这一份；这一份的资源包和那次的一样（sameWork）就是同一件作品，只能选中它。
//   - uncertain_create_unresolved：有认不出的新作品（unknown）。
func (s *Store) accountRecheck(ctx context.Context, sub *Submission, works []catalog.RemoteItem) (*recheckHit, error) {
	entries, err := openCreates(ctx, s.DB, sub.AccountID, sub.ID)
	if err != nil || len(entries) == 0 {
		return nil, err
	}
	known, err := knownItems(ctx, s.DB, 0)
	if err != nil {
		return nil, err
	}
	own, err := marksOf(ctx, s.DB, sub.ID)
	if err != nil {
		return nil, err
	}
	budget := maxDetailReads
	for _, e := range entries {
		cands, sameMD5s, err := s.recheckCreate(ctx, sub, e, works, known, &budget)
		if err != nil {
			return nil, err
		}
		if rc := recognizedOf(cands); rc.any() {
			hit := &recheckHit{code: "uncertain_create_found", create: e, found: cands, sameWork: sameWork(own, e, sameMD5s)}
			var which string
			switch i := rc.sole(); {
			case rc.url >= 0:
				c := cands[i]
				which = fmt.Sprintf("认出了那次建成的作品：作品列表里的 %s（%s；%s）", c.ItemID, c.Name, c.MatchReason)
			case i >= 0:
				c := cands[i]
				which = fmt.Sprintf("认出了一件可能是那次建成的作品（只有资源包的 md5 一样，也可能是有人用同一个资源包另建的）：作品列表里的 %s（%s）",
					c.ItemID, c.Name)
			default:
				which = fmt.Sprintf("有 %d 件只凭资源包的 md5 认出来的作品（%s）：可能其中一件是那次建成的，也可能都是有人用同一个资源包另建的",
					len(rc.md5), joinIDs(rc.md5IDs(cands)))
			}
			hit.reason = fmt.Sprintf("这个账号名下%s有一次结果不明的新建（记录 %d），%s。这一份没有写。", e.who(), e.id, which)
			if hit.sameWork {
				hit.reason += "这一份的资源包和它一样，是同一件作品：只能算成功并选中它"
			} else {
				hit.reason += "这一份要是同一件作品，算成功并选中它；确认是另一件作品才能接着发"
			}
			return hit, nil
		}
		for _, c := range cands {
			if c.Match == MatchUnknown {
				return &recheckHit{code: "uncertain_create_unresolved", create: e, found: cands,
					reason: fmt.Sprintf("这个账号名下%s有一次结果不明的新建没了结（记录 %d），作品列表里的 %s（%s）认不出是不是它建成的（%s）："+
						"没有写；过一会儿再发，或者在网易账号的「未了结的新建」里处理", e.who(), e.id, c.ItemID, c.Name, c.MatchReason)}, nil
			}
		}
	}
	return nil, nil
}
