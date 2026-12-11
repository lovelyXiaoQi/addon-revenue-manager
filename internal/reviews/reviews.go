// Package reviews 记平台观察到的作品审核（b106，二期"查看审核状态和审核意见"）：每一轮审核（同一个 apply_review_time 是同一轮）
// 读到的结果——状态、审核反馈的 op_time、打包错误码 pack_error_code、审核意见原文。
//
// 网易的审核反馈（GET items/categories/{pe|pc}/{作品}/feedback）只留最新的一次，不是历史；列表行的 apply_review_time 变了才是"又提审了
// 一轮"的可靠信号（真机上 reject → 审核中 → reject 可以在十秒内走完）。所以历史由平台自己攒：每次读到反馈
// （通知取驳回原因的那条路、人点的刷新、提审 / 撤回 / 自测写完之后安排的那一次）就按这件作品此刻的 apply_review_time 记一笔——同一轮的
// 结果变了（审核中 → 驳回）更新那一行、留着第一次和最后一次看到的时刻；新的一轮新开一行。反馈的 op_time 早于这一轮的提审时刻的，
// 是上一轮的反馈（刚提审、网易还没出新的结果）：这一轮只记状态，不拿旧的意见充数。
//
// 同一轮里的意见只会从空变成有（r20 R1）：通知那条路按库里记的 apply_review_time 记，碰上"驳回 → 秒级再提审 → 又驳回"时库里的还是
// 上一轮的。这一轮已经有了意见、又读到一条不同的（意见或打包错误码不同）、op_time 更晚的，就当是新的一轮：另开一行，标识用这条反馈的
// op_time 原文、标成推断的（inferred），上一轮的意见不动；不比那一行晚的（或认不出先后的）不改那一行的意见。之后按这一轮真正的提审
// 时刻读到同一条反馈时，那一行换成真正的提审时刻、不再是推断的。
//
// 轮次可能对不准的两种情形（r21，意见本身都不丢）：
//   - 平台从没看到上一轮的结果（那一行还没有意见），又按过期的提审时刻读到新一轮的意见：照"从空变成有"记进上一轮那一行；之后按
//     新一轮真正的提审时刻读到同一条反馈时，新一轮新开一行，上一轮那一行的意见清回空（b117：同一条反馈只属于不早于它的那一轮）。
//     在那之前，上一轮那一行暂时挂着新一轮的意见。
//   - 三轮在平台两次读之间走完：第三轮的意见先按第一轮（过期）推断一行，之后按第二轮（也过期）读到时，推断的那一行会被当成第二轮、
//     换成第二轮的提审时刻——标错一轮。要等读到第三轮真正的提审时刻才会再分开：第三轮另开一行，挂在第二轮那一行的意见搬过去（这一次
//     读到的意见是空的就用原来记的，b119），第二轮那一行清回空。
//
// 意见原文是网易给作者看的文字：只存库，只经需要权限的接口给出（works.operate、组件的负责人；别人只知道"有审核意见"），不进日志、
// 不进审计详情。从未提审的作品读反馈是 404：只记"读过、网易说没有"（review_reads.outcome none），不开行。
package reviews

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/net/html"

	"arris/internal/db"
	"arris/internal/netease"
)

// 来源：这一笔是从哪里读到的。
const (
	SourceNotify    = "notify"    // 通知取驳回、系统下架的原因时顺带存的
	SourceRefresh   = "refresh"   // 人在作品页点的刷新
	SourceOperation = "operation" // 提审、撤回提审、自测、取消自测写完之后安排的那一次
)

// 读网易的结果（review_reads.outcome）。
const (
	OutcomeOK     = "ok"     // 读到了反馈
	OutcomeNone   = "none"   // 网易说没有（404：从未提审）
	OutcomeFailed = "failed" // 没读成（网易出错、账号用不了……）
)

const (
	// MaxFeedbackBytes：存下的意见原文最多这么多字节（截在字的边界上）。
	MaxFeedbackBytes = 64 << 10
	// MaxPrevious：接口里"之前各轮"最多给几轮。
	MaxPrevious = 20
	// MaxFeedbackRunes：接口给的意见（纯文字）最多几个字。
	MaxFeedbackRunes = 5000
)

// Observation 是一次读到的。
type Observation struct {
	ListingID       int64
	Status          string // 此刻作品列表里的状态
	ApplyReviewTime string // 此刻列表行的 apply_review_time 原文（这一轮的标识）；没有时空串
	Notes           []netease.ReviewNote
	NotFound        bool // 网易回 404：从未提审
	Failed          bool // 没读成（只记读的时刻和结果）
	Source          string
	Now             int64
}

// ListingOf 是作品（网易账号、平台、作品编号）在平台里的上架项和平台记的状态、apply_review_time；没有时 ok 为假。
func ListingOf(ctx context.Context, q db.Querier, accountID int64, platform, itemID string) (id int64, status, applyReview string, ok bool, err error) {
	err = q.QueryRowContext(ctx, `SELECT id, COALESCE(status, ''), COALESCE(apply_review_time, '') FROM listings
		WHERE account_id = ? AND platform = ? AND item_id = ?`, accountID, platform, itemID).Scan(&id, &status, &applyReview)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, "", "", false, nil
	}
	return id, status, applyReview, err == nil, err
}

// pick 是这一次的那条反馈：时间最晚的（都没有时间时取第一条）；没有反馈时 ok 为假。
func pick(notes []netease.ReviewNote) (netease.ReviewNote, bool) {
	var best netease.ReviewNote
	found := false
	for _, n := range notes {
		if !found || (n.OpTimeOK && (!best.OpTimeOK || n.OpTime.After(best.OpTime))) {
			best, found = n, true
		}
	}
	return best, found
}

// truncBytes 把 s 截到最多 n 个字节，不切在一个字的中间。
func truncBytes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// Record 记下一次读到的（在一个事务里）：review_reads 记读的时刻和结果；读到了反馈的按 apply_review_time 找这一轮——有就更新结果、
// 最后一次看到的时刻，没有就新开一行。
func Record(ctx context.Context, conn *sql.DB, o Observation) error {
	return db.Tx(ctx, conn, func(tx *sql.Tx) error { return RecordIn(ctx, tx, o) })
}

// RecordIn 同 Record，在调用方的事务里。
func RecordIn(ctx context.Context, tx *sql.Tx, o Observation) error {
	outcome := OutcomeOK
	switch {
	case o.Failed:
		outcome = OutcomeFailed
	case o.NotFound:
		outcome = OutcomeNone
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO review_reads (listing_id, fetched_at, outcome) VALUES (?, ?, ?)
		ON CONFLICT (listing_id) DO UPDATE SET fetched_at = excluded.fetched_at, outcome = excluded.outcome`, o.ListingID, o.Now, outcome); err != nil {
		return err
	}
	if outcome != OutcomeOK {
		return nil
	}
	var opTime, feedback, opAt, code any
	var picked netease.ReviewNote
	fresh := false
	if n, ok := pick(o.Notes); ok && !staleNote(n, o.ApplyReviewTime) {
		picked, fresh = n, true
		if raw := strings.TrimSpace(n.OpTimeRaw); raw != "" {
			opTime = truncBytes(raw, 64)
		}
		if n.OpTimeOK {
			opAt = n.OpTime.Unix()
		}
		if n.PackErrorCode != 0 {
			code = n.PackErrorCode
		}
		if body := strings.TrimSpace(n.Body()); body != "" {
			feedback = truncBytes(body, MaxFeedbackBytes)
		}
	}
	status, round := truncBytes(o.Status, 64), truncBytes(o.ApplyReviewTime, 64)
	inferred := false
	if fresh {
		var err error
		if round, inferred, fresh, err = placeNote(ctx, tx, o.ListingID, round, picked, &feedback, &code); err != nil {
			return err
		}
	}
	// 这一次读到了这一轮的反馈（fresh）：四样照这一次的写（审核中的意见是空的，驳回之后有了）；没有（上一轮的、没给）：留着原来的。
	res, err := tx.ExecContext(ctx, `UPDATE review_rounds SET status = ?, source = ?, last_seen_at = ?,
		op_time = CASE WHEN ? THEN ? ELSE op_time END, op_at = CASE WHEN ? THEN ? ELSE op_at END,
		pack_error_code = CASE WHEN ? THEN ? ELSE pack_error_code END, feedback = CASE WHEN ? THEN ? ELSE feedback END
		WHERE listing_id = ? AND apply_review_time = ?`,
		status, o.Source, o.Now, fresh, opTime, fresh, opAt, fresh, code, fresh, feedback, o.ListingID, round)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n > 0 {
		return nil
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO review_rounds (listing_id, apply_review_time, status, op_time, op_at, pack_error_code, feedback, source,
		first_seen_at, last_seen_at, inferred) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		o.ListingID, round, status, opTime, opAt, code, feedback, o.Source, o.Now, o.Now, inferred)
	return err
}

// placeNote 定这一条（这一轮的）反馈记到哪一行（r20 R1）：返回那一行的标识、新开时是不是推断的、要不要照这一条改那一行的结果。
//   - round 那一行已经有意见，这一条的意见或打包错误码和它不同：这一条的 op_time 比那一行的晚（或那一行的认不出）→ 网易上又提审了一轮，
//     记到推断的一轮（标识是这一条的 op_time 原文）；不比它晚、这一条的 op_time 认不出 → 不改那一行的意见（fresh 为假，只记状态）。
//   - 要记到推断的一轮时，同一条反馈（op_time 原文相同）已经记在别的行里（推断过的，或已经认出了提审时刻的）：记到那一行。
//   - round 那一行还没有、同一条反馈记在一行推断的一轮里：那一轮就是 round（这条反馈不早于 round，调用方判断过）——换成 round、
//     不再是推断的；记在更早的一轮里（平台没看到那一轮的结果，r21）：那一行的意见清回空。
//   - round 那一行已经有、同一条反馈记在更晚的一轮里：记到更晚的那一行（r21）。
//
// 同一条反馈（op_time 原文相同）记到另一行、或从早一轮搬到这一轮时，这一次读到的意见、打包错误码是空的就用那一行原来记的（b119：
// 意见只会从空变成有、不丢）；读到的不空用读到的。feedback、code 是要写的值（会被改）。
func placeNote(ctx context.Context, tx *sql.Tx, listingID int64, round string, n netease.ReviewNote, feedback, code *any) (string, bool, bool, error) {
	var curFeedback sql.NullString
	var curCode, curOpAt sql.NullInt64
	err := tx.QueryRowContext(ctx, `SELECT feedback, pack_error_code, op_at FROM review_rounds WHERE listing_id = ? AND apply_review_time = ?`,
		listingID, round).Scan(&curFeedback, &curCode, &curOpAt)
	exists := err == nil
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return round, false, false, err
	}
	raw := truncBytes(strings.TrimSpace(n.OpTimeRaw), 64)
	inferred := false
	if exists && strings.TrimSpace(curFeedback.String) != "" && differs(curFeedback, curCode, *feedback, *code) {
		if !n.OpTimeOK || raw == "" || (curOpAt.Valid && n.OpTime.Unix() <= curOpAt.Int64) {
			return round, false, false, nil
		}
		inferred = true
	}
	if raw == "" {
		return round, false, true, nil
	}
	if exists && !inferred {
		// 同一条反馈已经记在更晚的一轮里（r21）：它属于那一轮，记到那一行，不再挂回这一轮。
		var later string
		err := tx.QueryRowContext(ctx, `SELECT apply_review_time FROM review_rounds WHERE listing_id = ? AND op_time = ? AND apply_review_time <> ?
			ORDER BY id DESC LIMIT 1`, listingID, raw, round).Scan(&later)
		switch {
		case err == nil && earlierRound(round, later):
			return later, false, true, carryNote(ctx, tx, listingID, later, feedback, code)
		case err != nil && !errors.Is(err, sql.ErrNoRows):
			return round, false, false, err
		}
		return round, false, true, nil
	}
	var otherKey string
	var otherInferred bool
	err = tx.QueryRowContext(ctx, `SELECT apply_review_time, inferred FROM review_rounds WHERE listing_id = ? AND op_time = ? AND apply_review_time <> ?
		ORDER BY inferred, id DESC LIMIT 1`, listingID, raw, round).Scan(&otherKey, &otherInferred)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		if inferred {
			return raw, true, true, nil
		}
		return round, false, true, nil
	case err != nil:
		return round, false, false, err
	case inferred:
		return otherKey, true, true, carryNote(ctx, tx, listingID, otherKey, feedback, code)
	case otherInferred && round != "":
		if err := carryNote(ctx, tx, listingID, otherKey, feedback, code); err != nil {
			return round, false, false, err
		}
		_, err = tx.ExecContext(ctx, `UPDATE review_rounds SET apply_review_time = ?, inferred = 0 WHERE listing_id = ? AND apply_review_time = ?`,
			round, listingID, otherKey)
		return round, false, true, err
	case round != "" && earlierRound(otherKey, round):
		// 同一条反馈记在更早的一轮里（平台没看到那一轮的结果，又按过期的提审时刻读到了这一轮的意见，r21）：它属于这一轮——搬过来
		// （b119：这一次读到的是空的就用那一行记的），那一行清回空。
		if err := carryNote(ctx, tx, listingID, otherKey, feedback, code); err != nil {
			return round, false, false, err
		}
		_, err = tx.ExecContext(ctx, `UPDATE review_rounds SET op_time = NULL, op_at = NULL, pack_error_code = NULL, feedback = NULL
			WHERE listing_id = ? AND apply_review_time = ?`, listingID, otherKey)
		return round, false, true, err
	}
	return round, false, true, nil
}

// carryNote：这一次读到的意见、打包错误码是空的（nil）时，换成 key 那一行原来记的（同一条反馈，b119）。
func carryNote(ctx context.Context, tx *sql.Tx, listingID int64, key string, feedback, code *any) error {
	if *feedback != nil && *code != nil {
		return nil
	}
	var f sql.NullString
	var c sql.NullInt64
	if err := tx.QueryRowContext(ctx, `SELECT feedback, pack_error_code FROM review_rounds WHERE listing_id = ? AND apply_review_time = ?`,
		listingID, key).Scan(&f, &c); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		return err
	}
	if *feedback == nil && f.Valid && strings.TrimSpace(f.String) != "" {
		*feedback = f.String
	}
	if *code == nil && c.Valid {
		*code = c.Int64
	}
	return nil
}

// earlierRound：提审时刻 a 早于 b（两样都认得出时）。
func earlierRound(a, b string) bool {
	ta, err1 := time.Parse(time.RFC3339Nano, strings.TrimSpace(a))
	tb, err2 := time.Parse(time.RFC3339Nano, strings.TrimSpace(b))
	return err1 == nil && err2 == nil && ta.Before(tb)
}

// differs：这一条的意见、打包错误码（feedback、code 是要写的值，没有时 nil）和那一行记的不同。
func differs(curFeedback sql.NullString, curCode sql.NullInt64, feedback, code any) bool {
	f, _ := feedback.(string)
	c, hasCode := code.(int64)
	return curFeedback.String != f || curCode.Valid != hasCode || (hasCode && curCode.Int64 != c)
}

// staleNote：反馈的 op_time 早于这一轮的提审时刻——是上一轮的反馈（刚提审，网易还没出新的结果）。两样有一样认不出时不算。
func staleNote(n netease.ReviewNote, applyReviewTime string) bool {
	if !n.OpTimeOK || strings.TrimSpace(applyReviewTime) == "" {
		return false
	}
	at, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(applyReviewTime))
	if err != nil {
		return false
	}
	return n.OpTime.Before(at)
}

// PlainText 把审核意见（可能是 HTML）变成给人看的纯文字：去掉标签（script、style 连里面的内容），换行类的标签变成换行，解开转义，
// 控制字符换成空格、连续的空白并起来，最多 max 个字（0 不限）。结果只当普通文字用。
func PlainText(s string, max int) string {
	z := html.NewTokenizer(strings.NewReader(s))
	var b strings.Builder
	skip := 0
	for {
		tt := z.Next()
		if tt == html.ErrorToken {
			break
		}
		switch tt {
		case html.TextToken:
			if skip == 0 {
				b.Write(z.Text())
			}
		case html.StartTagToken, html.EndTagToken, html.SelfClosingTagToken:
			name, _ := z.TagName()
			tag := string(bytes.ToLower(name))
			switch tag {
			case "script", "style":
				if tt == html.StartTagToken {
					skip++
				} else if tt == html.EndTagToken && skip > 0 {
					skip--
				}
			case "p", "br", "div", "li", "tr", "h1", "h2", "h3", "h4", "h5", "h6", "hr", "blockquote", "ul", "ol", "table":
				b.WriteByte('\n')
			}
		}
	}
	return tidy(b.String(), max)
}

// tidy：控制字符（换行除外）和看不见的格式字符去掉或换成空格，每一行里连续的空白并成一个，去掉空行和首尾空白，最多 max 个字。
func tidy(s string, max int) string {
	var lines []string
	for _, line := range strings.Split(s, "\n") {
		line = strings.Map(func(r rune) rune {
			switch {
			case r == '\t' || r == '\r' || r < 0x20 || r == 0x7f:
				return ' '
			case r == 0x200b || r == 0x200c || r == 0x200d || r == 0x2060 || r == 0xfeff || (r >= 0x202a && r <= 0x202e) || (r >= 0x2066 && r <= 0x2069):
				return -1
			}
			return r
		}, line)
		if line = strings.Join(strings.Fields(line), " "); line != "" {
			lines = append(lines, line)
		}
	}
	out := strings.Join(lines, "\n")
	if r := []rune(out); max > 0 && len(r) > max {
		out = string(r[:max]) + "…"
	}
	return out
}

// Round 是一轮审核的结果。
type Round struct {
	ApplyReviewTime string  `json:"apply_review_time" doc:"这一轮的提审时刻（列表行的 apply_review_time 原文，UTC）；没看到过时空串；inferred 为真时是推断出这一轮的那条反馈的 op_time 原文"`
	Status          string  `json:"status" doc:"最后一次看到时作品列表里的状态原文"`
	StatusLabel     string  `json:"status_label" doc:"状态的中文短词"`
	OpTime          string  `json:"op_time" doc:"审核反馈的 op_time 原文（这一轮最近一次审核动作的时刻）；没有时空串"`
	OpAt            *int64  `json:"op_at" doc:"op_time 换成的 Unix 秒；认不出时 null"`
	PackErrorCode   *int64  `json:"pack_error_code" doc:"打包错误码（机审驳回见过 41）；没有时 null"`
	HasFeedback     bool    `json:"has_feedback" doc:"这一轮有审核意见"`
	Feedback        *string `json:"feedback" doc:"审核意见（纯文字：去掉了 HTML 标签，最多 5000 字）；没有意见、或看的人无权看原文时 null（看 feedback_hidden）"`
	FeedbackHidden  bool    `json:"feedback_hidden" doc:"有审核意见，但看的人无权看原文（只有 works.operate、组件的负责人能看）"`
	Source          string  `json:"source" enum:"notify,refresh,operation" doc:"最后一次是从哪里读到的：notify 通知取驳回原因时顺带、refresh 人点的刷新、operation 提审 / 撤回 / 自测写完之后"`
	FirstSeenAt     int64   `json:"first_seen_at" doc:"平台第一次看到这一轮的时刻"`
	LastSeenAt      int64   `json:"last_seen_at" doc:"最后一次看到的时刻"`
	// Inferred：r20 R1。
	Inferred bool `json:"inferred" doc:"这一轮是推断的：读到的反馈和平台记的那一轮已有的意见不同、时刻更晚，是网易上又提审了一轮、平台还没读到新的提审时刻；这时 apply_review_time 是这条反馈的 op_time 原文，不是提审时刻。之后读到真正的提审时刻时换过来、变成 false。两种情形下轮次可能对不准（意见不丢）：平台没看到上一轮的结果时，新一轮的意见先挂在上一轮（读到新一轮真正的提审时刻后移过去）；三轮在两次读之间走完时，推断的一轮可能被标成中间那一轮的提审时刻"`
}

// View 是 GET /api/works/{listing_id}/review。
type View struct {
	ListingID       int64   `json:"listing_id"`
	Status          string  `json:"status" doc:"平台记的此刻的状态原文（最近一次读到的作品列表）；没读到过时空串"`
	StatusLabel     string  `json:"status_label" doc:"状态的中文短词"`
	ApplyReviewTime string  `json:"apply_review_time" doc:"平台记的最近一次提审的时刻（原文，UTC）；没有时空串"`
	Latest          *Round  `json:"latest" doc:"最近一轮的结果；平台还没读到过反馈时 null"`
	Previous        []Round `json:"previous" doc:"之前各轮，新的在前，最多 20 轮"`
	FetchedAt       *int64  `json:"fetched_at" doc:"最近一次读网易审核反馈的时刻；没读过时 null"`
	FetchOutcome    string  `json:"fetch_outcome" enum:"ok,none,failed," doc:"最近一次读的结果：ok 读到了、none 网易说没有（从未提审）、failed 没读成；没读过时空串"`
	CanViewFeedback bool    `json:"can_view_feedback" doc:"看的人能看意见原文（works.operate、组件的负责人）"`
}

// Brief 是作品操作列表里带的最近一轮的摘要。
type Brief struct {
	ApplyReviewTime string `json:"apply_review_time"`
	Status          string `json:"status"`
	StatusLabel     string `json:"status_label"`
	OpTime          string `json:"op_time"`
	OpAt            *int64 `json:"op_at"`
	PackErrorCode   *int64 `json:"pack_error_code"`
	HasFeedback     bool   `json:"has_feedback" doc:"有审核意见（原文在 GET …/review）"`
	LastSeenAt      int64  `json:"last_seen_at"`
	Inferred        bool   `json:"inferred" doc:"这一轮是推断的（apply_review_time 是反馈的 op_time 原文），同 GET …/review 的 latest.inferred"`
}

func label(status string) string {
	if status == "" {
		return "（没读到）"
	}
	if l := netease.ItemStatusLabel(status); l != "" {
		return l
	}
	return status
}

const roundColumns = `apply_review_time, status, COALESCE(op_time, ''), op_at, pack_error_code, feedback, source, first_seen_at, last_seen_at, inferred`

func scanRound(row interface{ Scan(...any) error }, show bool) (Round, error) {
	var r Round
	var opAt, code sql.NullInt64
	var feedback sql.NullString
	if err := row.Scan(&r.ApplyReviewTime, &r.Status, &r.OpTime, &opAt, &code, &feedback, &r.Source, &r.FirstSeenAt, &r.LastSeenAt, &r.Inferred); err != nil {
		return r, err
	}
	r.StatusLabel = label(r.Status)
	if opAt.Valid {
		v := opAt.Int64
		r.OpAt = &v
	}
	if code.Valid {
		v := code.Int64
		r.PackErrorCode = &v
	}
	r.HasFeedback = feedback.Valid && strings.TrimSpace(feedback.String) != ""
	if r.HasFeedback {
		if show {
			t := PlainText(feedback.String, MaxFeedbackRunes)
			r.Feedback = &t
		} else {
			r.FeedbackHidden = true
		}
	}
	return r, nil
}

// ErrNotFound：没有这个上架项。
var ErrNotFound = errors.New("没有这件作品")

// Get 是一件作品平台记的审核状态和各轮结果（只查库）；showFeedback 为假时不给意见原文。
func Get(ctx context.Context, q db.Querier, listingID int64, showFeedback bool) (*View, error) {
	v := &View{ListingID: listingID, Previous: []Round{}, CanViewFeedback: showFeedback}
	err := q.QueryRowContext(ctx, `SELECT COALESCE(status, ''), COALESCE(apply_review_time, '') FROM listings WHERE id = ?`, listingID).
		Scan(&v.Status, &v.ApplyReviewTime)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	v.StatusLabel = label(v.Status)
	var fetched sql.NullInt64
	var outcome sql.NullString
	err = q.QueryRowContext(ctx, `SELECT fetched_at, outcome FROM review_reads WHERE listing_id = ?`, listingID).Scan(&fetched, &outcome)
	switch {
	case err == nil:
		if fetched.Valid {
			t := fetched.Int64
			v.FetchedAt = &t
		}
		v.FetchOutcome = outcome.String
	case !errors.Is(err, sql.ErrNoRows):
		return nil, err
	}
	rows, err := q.QueryContext(ctx, `SELECT `+roundColumns+` FROM review_rounds WHERE listing_id = ? ORDER BY first_seen_at DESC, id DESC LIMIT ?`,
		listingID, MaxPrevious+1)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		r, err := scanRound(rows, showFeedback)
		if err != nil {
			return nil, err
		}
		if v.Latest == nil {
			v.Latest = &r
			continue
		}
		v.Previous = append(v.Previous, r)
	}
	return v, rows.Err()
}

// Latest 是一件作品最近一轮的摘要；没有时 nil。
func Latest(ctx context.Context, q db.Querier, listingID int64) (*Brief, error) {
	r, err := scanRound(q.QueryRowContext(ctx, `SELECT `+roundColumns+` FROM review_rounds WHERE listing_id = ? ORDER BY first_seen_at DESC, id DESC
		LIMIT 1`, listingID), false)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &Brief{ApplyReviewTime: r.ApplyReviewTime, Status: r.Status, StatusLabel: r.StatusLabel, OpTime: r.OpTime, OpAt: r.OpAt,
		PackErrorCode: r.PackErrorCode, HasFeedback: r.HasFeedback, LastSeenAt: r.LastSeenAt, Inferred: r.Inferred}, nil
}

// Schedule 安排一次读反馈（作品操作写到网易之后，works 的后台到点读）：at 是最早什么时候读。口径是"最后一次写之后 ReviewReadDelay
// 读一次"（b117）：已经安排了一次（不论到没到点，只要还没读掉），新排的更晚就换成新排的，更早的照旧不动——先撤回再提审、先提审再
// 撤回、要排队确认的提审在确认后再发，都以最后那次写为准，不会被前一次写排下的、早已到点的那一次在写完的同一轮里提前读掉。
func Schedule(ctx context.Context, q db.Querier, listingID, at int64) error {
	_, err := q.ExecContext(ctx, `INSERT INTO review_reads (listing_id, due_at) VALUES (?, ?)
		ON CONFLICT (listing_id) DO UPDATE SET due_at = CASE WHEN review_reads.due_at IS NULL OR review_reads.due_at < excluded.due_at
			THEN excluded.due_at ELSE review_reads.due_at END`, listingID, at)
	return err
}

// Due 是到点要读反馈的上架项（最多 limit 件，早的在前）。
func Due(ctx context.Context, q db.Querier, now int64, limit int) ([]int64, error) {
	rows, err := q.QueryContext(ctx, `SELECT listing_id FROM review_reads WHERE due_at IS NOT NULL AND due_at <= ? ORDER BY due_at, listing_id LIMIT ?`,
		now, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// Done 清掉一件读掉的那一次安排（读过了，或者不用读了）。只清读掉的那一次（b119）：before 是查到点时用的时刻，安排在它之后的
// （读的过程中同一件作品又写了、排了更晚的一次）留着。
func Done(ctx context.Context, q db.Querier, listingID, before int64) error {
	_, err := q.ExecContext(ctx, `UPDATE review_reads SET due_at = NULL WHERE listing_id = ? AND due_at <= ?`, listingID, before)
	return err
}
