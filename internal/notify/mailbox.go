package notify

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"slices"
	"strconv"
	"time"
	"unicode/utf8"

	"arris/internal/accounts"
	"arris/internal/db"
	"arris/internal/flow"
	"arris/internal/netease"
)

// 站内消息和首页新闻：读网易的 goroutine（inboxLoop）定时看，新出现的记成通知，之后同别的通知一样合并、受间隔和安静时段
// 约束、按渠道发送。只读列表：站内消息永远不取正文（取了会被网易标成已读，那是账号主人在网页上要看的状态），
// NeteaseReader 里也没有取正文的办法。消息标题、新闻只进通知本身，不进日志和审计。

// NeteaseReader 是通知要从网易读的几样（*accounts.Manager 实现：同一个账号排队、限速，会话失效时按规则自动重新登录）。
// 账号不可用时返回包着 flow.ErrAccountUnavailable 的错误。
type NeteaseReader interface {
	ReviewFeedback(ctx context.Context, accountID int64, platform, itemID string) ([]netease.ReviewNote, error)
	ListMail(ctx context.Context, accountID int64, q netease.MailQuery) (*netease.MailPage, error)
	DeveloperNews(ctx context.Context, accountID int64) (*netease.NewsList, error)
}

// mailRoute 是一类站内消息怎么处理。
type mailRoute struct {
	kind   string // 记成哪一种通知；空 = 不推：照样记成看过的，之后也不会因为"没发过"再发
	across bool   // 群发的：几个账号收到的同一条只发一次（见 sameMail）
	why    string // 不推的理由（给改这张表的人看）
}

// mailRoutes 定哪一类站内消息推成什么、推不推（负责人 2026-12-08 定的；以后要改某一类推不推，只改这一处）。
// 不在表里的类别——网易以后加的——按 unknownMailRoute 推，免得悄悄漏掉。
var mailRoutes = map[string]mailRoute{
	netease.MailTypeSystemNotice:    {kind: KindAnnouncement, across: true}, // 公告
	netease.MailTypeImportantNotice: {kind: KindMailNew, across: true},
	netease.MailTypeIssueFeedback:   {kind: KindMailNew},
	netease.MailTypeIncomeNotice:    {kind: KindMailNew}, // 不带金额，多是"发票信息有误、要重新提交"这类提醒
	netease.MailTypeReviewNotice:    {why: "审核结果已按作品状态推送（「作品审核」），不重复发"},
	netease.MailTypeNotify:          {why: "多是推广位是否中标之类，网易自己会发短信"},
}

var unknownMailRoute = mailRoute{kind: KindMailNew}

// routeOf 按类别查 mailRoutes：先去掉首尾空白、统一成小写（见 mailTypeKey），网易给 Review_Notice 也照审核通知处理。
func routeOf(mailType string) mailRoute {
	if r, ok := mailRoutes[mailTypeKey(mailType)]; ok {
		return r
	}
	return unknownMailRoute
}

const (
	// mailPageSize、mailMaxPages：每个账号先看第一页 20 封；整页都是没见过的才往后翻，最多 5 页（100 封）。
	mailPageSize = 20
	mailMaxPages = 5
	// mailMaxAge：网易给的时间早于这么久之前的新消息只记下、不发——账号停用、登录失效了很久，回来时补看到的旧消息。
	mailMaxAge = 7 * 24 * time.Hour
	// mailSameWithin、mailSameFallback：认"别的账号上的同一条群发消息"的时间条件，见 sameMail。
	mailSameWithin   = time.Hour
	mailSameFallback = 3 * 24 * time.Hour
	// mailFailuresToReport：一个账号的站内消息连续读取失败这么多次（每 30 分钟一次，约 3 小时）才发 mailbox_failed。
	mailFailuresToReport = 6
	// mailFloodCount：一个账号一轮里没见过的消息达到这么多（整整一页），算反常，见 mailFlood。
	mailFloodCount = mailPageSize
	// maxStoredTitle：存进通知的标题、新闻摘要最多这么多字（消息里只排前 80 字）。
	maxStoredTitle = 200
	// newsSinceKey：settings 表里记着从什么时候开始看首页新闻；没有它时是第一次看，已有的只记下、不发。
	newsSinceKey = "notify.news_since"
)

// mailAccount 是 notify_mail_accounts 的一行。
type mailAccount struct {
	baselineAt   sql.NullInt64
	checkedAt    sql.NullInt64
	failures     int
	lastError    string
	failingSince sql.NullInt64
}

func loadMailAccounts(ctx context.Context, q db.Querier) (map[int64]mailAccount, error) {
	rows, err := q.QueryContext(ctx,
		`SELECT account_id, baseline_at, checked_at, failures, last_error, failing_since FROM notify_mail_accounts`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]mailAccount{}
	for rows.Next() {
		var id int64
		var m mailAccount
		var lastError sql.NullString
		if err := rows.Scan(&id, &m.baselineAt, &m.checkedAt, &m.failures, &lastError, &m.failingSince); err != nil {
			return nil, err
		}
		m.lastError = lastError.String
		out[id] = m
	}
	return out, rows.Err()
}

// mailRead 是一轮里读一个账号的结果。
type mailRead struct {
	account     accounts.Account
	baseline    bool          // 这个账号第一次看：看到的只记下
	prevChecked sql.NullInt64 // 上一次成功看过的时间（notify_mail_accounts.checked_at）
	mails       []mailItem    // 这一轮看到的（去掉了翻页时重复的）
	err         error         // 网易出错、回复格式不对、读的时候出了程序错误：算一次失败
	skipped     bool          // 账号不可用（或者读库出错）：这一轮跳过，不算失败
}

// mailItem 是看到的一封消息。没见过的那些，记下、发通知要用的东西在事务外面先算好（prep）：处理外部文字的代码
// 不在事务里跑，某一封出了问题只丢那一封。
type mailItem struct {
	mail   netease.Mail
	known  bool     // 以前看到过：只更新 last_seen_at
	prep   mailPrep // known 为假时才有
	broken bool     // 整理它时出了程序错误（见 guard）：只记下编号、不发，下一轮不会再碰它
}

// mailPrep 是一封新消息记下、发通知要用的东西。
type mailPrep struct {
	dedupe sql.NullString // 群发类别的去重摘要（见 mailDedupeKey）
	title  string         // 存进通知的标题（原文，最多 maxStoredTitle 字）
}

// prepareMail 算好一封新消息要存的东西。标题先打码（邮箱、金额）再截断：先截断的话，截在邮箱中间的那一半认不出来。
func prepareMail(m netease.Mail) mailPrep {
	var p mailPrep
	if routeOf(m.Type).across {
		p.dedupe = sql.NullString{String: mailDedupeKey(m), Valid: true}
	}
	p.title = truncateRunes(scrubExternal(m.Title), maxStoredTitle)
	return p
}

// errMailProgram：读一个账号的站内消息时出了程序错误（panic，详情在日志里）。算一次读取失败。
var errMailProgram = errors.New("程序错误（见服务日志）")

// PollMail 看一轮各账号的站内消息（启用、登录正常的账号；读网易的 goroutine 每 MailEvery 调一次，测试里直接调）。
//
// 只取列表：第一页 20 封，整页都是没见过的才往后翻，最多 5 页。看到的记下编号（notify_mail_seen：重启后不重发）；
// 新的按 mailRoutes 记成通知（马上可以发）。账号第一次看——新加的、头一回启用的——时已有的只记下、不发，只翻第一页。
// 账号不可用（停用、登录失效、等着过验证码……）时跳过它、不算失败；网易出错、回复格式不对算一次失败，连续
// mailFailuresToReport 次时发 mailbox_failed（Evaluate 里判断），成功一次清零。网易的请求在事务外面做，
// 一轮看完再在一个事务里记下。
func (s *Service) PollMail(ctx context.Context) {
	if s.Netease == nil {
		return
	}
	s.pollMu.Lock()
	defer s.pollMu.Unlock()
	list, err := s.Finder.Netease.List(ctx)
	if err != nil {
		if ctx.Err() == nil {
			s.logs.error(s.log(), "mail", "通知：读取网易账号出错，这一轮不看站内消息", err)
		}
		return
	}
	states, err := loadMailAccounts(ctx, s.DB)
	if err != nil {
		if ctx.Err() == nil {
			s.logs.error(s.log(), "mail", "通知：读取站内消息的进度出错，这一轮不看", err)
		}
		return
	}
	var reads []mailRead
	for _, a := range list {
		if !a.IsActive || a.SessionState != accounts.StateOK {
			continue
		}
		st, ok := states[a.ID]
		baseline := !ok || !st.baselineAt.Valid
		var r mailRead
		// 兜底：读这个账号时 panic 了，按读取失败算（连续失败够了会发 mailbox_failed），别的账号照常。
		if !s.guard("读一个账号的站内消息", func() { r = s.readMailbox(ctx, a, baseline) }) {
			r = mailRead{account: a, err: errMailProgram}
		}
		r.prevChecked = st.checkedAt
		if ctx.Err() != nil {
			return // 退出：这一轮不记，下次启动重看
		}
		reads = append(reads, r)
	}
	if len(reads) == 0 {
		return
	}
	created := 0
	err = db.Tx(ctx, s.DB, func(tx *sql.Tx) error {
		var err error
		created, err = s.recordMail(ctx, tx, reads)
		return err
	})
	if err != nil {
		if ctx.Err() == nil {
			s.logs.error(s.log(), "mail", "通知：记下站内消息出错", err)
		}
		return
	}
	for _, r := range reads {
		if r.err != nil && ctx.Err() == nil {
			s.logs.error(s.log(), "mail:"+strconv.FormatInt(r.account.ID, 10), "通知：读取站内消息失败", r.err)
		}
	}
	if created > 0 {
		s.kickWatcher()
	}
}

// readMailbox 读一个账号的站内消息列表（见 PollMail）。
func (s *Service) readMailbox(ctx context.Context, a accounts.Account, baseline bool) mailRead {
	r := mailRead{account: a, baseline: baseline}
	got := map[string]bool{}
	for page := range mailMaxPages {
		p, err := s.Netease.ListMail(ctx, a.ID, netease.MailQuery{Start: page * mailPageSize, Span: mailPageSize})
		if err != nil {
			// 中途失败的整个作废：只记下前几页的话，下一轮第一页都见过了就不再往后翻，后面的会漏掉。
			r.mails = nil
			if errors.Is(err, flow.ErrAccountUnavailable) {
				r.skipped = true
			} else {
				r.err = err
			}
			return r
		}
		ids := make([]string, 0, len(p.Mails))
		for _, m := range p.Mails {
			ids = append(ids, m.ID)
		}
		known, err := knownMail(ctx, s.DB, a.ID, ids)
		if err != nil {
			if ctx.Err() == nil {
				s.logs.error(s.log(), "mail", "通知：读取看到过的站内消息出错", err)
			}
			return mailRead{account: a, skipped: true}
		}
		fresh := 0
		for _, m := range p.Mails {
			if got[m.ID] {
				continue
			}
			got[m.ID] = true
			it := mailItem{mail: m, known: known[m.ID]}
			if !it.known {
				fresh++
				// 兜底：整理这一封时 panic 了，只记下它的编号、不发（不能让它每一轮再崩一次），别的照常。
				prepare := s.mailPrepFor
				if prepare == nil {
					prepare = prepareMail
				}
				if !s.guard("整理一封站内消息", func() { it.prep = prepare(m) }) {
					it.prep, it.broken = mailPrep{}, true
				}
			}
			r.mails = append(r.mails, it)
		}
		if baseline || len(p.Mails) < mailPageSize || fresh < len(p.Mails) {
			break
		}
	}
	return r
}

// knownMail 返回 ids 里哪些是这个账号上看到过的。
func knownMail(ctx context.Context, q db.Querier, accountID int64, ids []string) (map[string]bool, error) {
	out := map[string]bool{}
	if len(ids) == 0 {
		return out, nil
	}
	args := []any{accountID}
	for _, id := range ids {
		args = append(args, id)
	}
	rows, err := q.QueryContext(ctx,
		`SELECT mail_id FROM notify_mail_seen WHERE account_id = ? AND mail_id IN (`+placeholders(len(ids))+`)`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out[id] = true
	}
	return out, rows.Err()
}

// recordMail 在事务 tx 里记下一轮读到的：看到的消息、各账号的进度，新的该推的记成通知。返回记了几件通知。
func (s *Service) recordMail(ctx context.Context, tx *sql.Tx, reads []mailRead) (int, error) {
	now := s.now().Unix()
	created := 0
	for _, r := range reads {
		a := r.account
		switch {
		case r.skipped:
			continue
		case r.err != nil:
			_, err := tx.ExecContext(ctx,
				`INSERT INTO notify_mail_accounts (account_id, failures, last_error, failing_since) VALUES (?, 1, ?, ?)
				 ON CONFLICT (account_id) DO UPDATE SET failures = failures + 1, last_error = excluded.last_error,
				     failing_since = COALESCE(failing_since, excluded.failing_since)`,
				a.ID, truncateRunes(r.err.Error(), 300), now)
			if err != nil {
				return 0, err
			}
			continue
		}
		flood, err := mailFlood(ctx, tx, r)
		if err != nil {
			return 0, err
		}
		for _, it := range r.mails {
			n, err := s.recordOneMail(ctx, tx, a, it, r.baseline || flood.count > 0, now)
			if err != nil {
				return 0, err
			}
			created += n
		}
		if flood.count > 0 {
			it := Item{AccountID: a.ID, AccountLabel: a.Label, MailCount: flood.count, Reason: flood.reason}
			if err := putSuppressed(ctx, tx, condKey(KindMailboxFlood, a.ID), KindMailboxFlood, it, now); err != nil {
				return 0, err
			}
			created++
		}
		_, err = tx.ExecContext(ctx,
			`INSERT INTO notify_mail_accounts (account_id, baseline_at, checked_at, failures) VALUES (?, ?, ?, 0)
			 ON CONFLICT (account_id) DO UPDATE SET baseline_at = COALESCE(baseline_at, excluded.baseline_at),
			     checked_at = excluded.checked_at, failures = 0, last_error = NULL, failing_since = NULL`,
			a.ID, now, now)
		if err != nil {
			return 0, err
		}
	}
	return created, nil
}

// floodResult 是一轮里一个账号的新消息算不算反常（count 为 0 时不算）。
type floodResult struct {
	count  int    // 这一轮没见过的消息数
	reason string // 为什么算反常；数量太多时为空
}

// mailFlood 判断这一轮读到的新消息是不是多得反常——网易的消息编号不稳定时，看过的消息换了编号又出现，全被当成新的；
// 反常时这一轮的新消息只记下、不发，另发一条 mailbox_flood（同一个账号 suppressFor 之内一条）。两种情况算反常：
//
//   - 没见过的有整整一页（mailFloodCount）那么多：正常时 30 分钟里来不了这么多；
//   - 上一次成功看时列表里有消息，这一轮却一封都没认出来、又有没见过的：消息不会自己消失，是编号变了。
//
// 账号第一次看（baseline）时本来就只记下，不算。
func mailFlood(ctx context.Context, tx *sql.Tx, r mailRead) (floodResult, error) {
	if r.baseline {
		return floodResult{}, nil
	}
	fresh, known := 0, 0
	for _, it := range r.mails {
		if it.known {
			known++
		} else {
			fresh++
		}
	}
	switch {
	case fresh == 0:
		return floodResult{}, nil
	case fresh >= mailFloodCount:
		return floodResult{count: fresh}, nil
	case known > 0 || !r.prevChecked.Valid:
		return floodResult{}, nil
	}
	var before int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM notify_mail_seen WHERE account_id = ? AND last_seen_at >= ?`,
		r.account.ID, r.prevChecked.Int64).Scan(&before); err != nil {
		return floodResult{}, err
	}
	if before == 0 {
		return floodResult{}, nil
	}
	return floodResult{count: fresh, reason: "上一轮的 " + strconv.Itoa(before) + " 封都不在列表里"}, nil
}

// recordOneMail 记下账号 a 上看到的一封消息（item）；是新的、该推的，记成一件通知，返回 1。处理外部文字的部分
// 已经在事务外面做完了（item.prep），这里只有读写库。
//
// 只记下、不发的：quiet（账号第一次看时已有的、一轮里多得反常的）；mailRoutes 里不推的类别；网易给的时间早于
// mailMaxAge 之前的；整理时出了程序错误的（broken）。这些也记成看过的，之后不会因为"没发过"再发。群发的类别（across）
// 先看别的账号上是不是已经有同一条记成了通知（mergeSameMail）：还没发出去的，把这个账号添进那一件；已经发出去了的，
// 这一封照样另发一件（补审 D：不能悄悄丢掉）。
func (s *Service) recordOneMail(ctx context.Context, tx *sql.Tx, a accounts.Account, item mailItem, quiet bool, now int64) (int, error) {
	m := item.mail
	if item.known {
		_, err := tx.ExecContext(ctx, `UPDATE notify_mail_seen SET last_seen_at = ? WHERE account_id = ? AND mail_id = ?`, now, a.ID, m.ID)
		return 0, err
	}
	route := routeOf(m.Type)
	dedupe := item.prep.dedupe
	var mailTime sql.NullInt64
	if m.TimeOK {
		mailTime = sql.NullInt64{Int64: m.Time.Unix(), Valid: true}
	}
	res, err := tx.ExecContext(ctx,
		`INSERT INTO notify_mail_seen (account_id, mail_id, dedupe_key, mail_time, first_seen_at, last_seen_at) VALUES (?, ?, ?, ?, ?, ?)
		 ON CONFLICT (account_id, mail_id) DO NOTHING`,
		a.ID, m.ID, dedupe, mailTime, now, now)
	if err != nil {
		return 0, err
	}
	if n, err := res.RowsAffected(); err != nil {
		return 0, err
	} else if n == 0 { // 读的时候还没见过、现在有了（不会发生：看站内消息不并发）——当见过的
		_, err = tx.ExecContext(ctx, `UPDATE notify_mail_seen SET last_seen_at = ? WHERE account_id = ? AND mail_id = ?`, now, a.ID, m.ID)
		return 0, err
	}
	if item.broken || quiet || route.kind == "" || (mailTime.Valid && mailTime.Int64 < now-int64(mailMaxAge/time.Second)) {
		return 0, nil
	}
	if route.across && !dedupe.Valid {
		return 0, nil // 不会发生：群发类别的摘要在 prepareMail 里算好了
	}
	label := orText(a.Label, "网易账号 "+strconv.FormatInt(a.ID, 10))
	if route.across {
		merged, err := mergeSameMail(ctx, tx, route.kind, dedupe.String, a.ID, mailTime, label, now)
		if err != nil {
			return 0, err
		}
		if merged {
			return 0, nil
		}
	}
	it := Item{AccountID: a.ID, AccountLabel: a.Label, MailType: mailTypeKey(m.Type), MailTitle: item.prep.title, MailAccounts: []string{label}}
	if mailTime.Valid {
		it.MailTime = mailTime.Int64
	}
	if err := putOccurrenceKey(ctx, tx, mailCondKey(route.kind, a.ID, m.ID), route.kind, it, now, now); err != nil {
		return 0, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE notify_mail_seen SET announced = 1 WHERE account_id = ? AND mail_id = ?`, a.ID, m.ID); err != nil {
		return 0, err
	}
	return 1, nil
}

// mailCondKey 是一封站内消息记成的那件通知在 notify_conditions 里的键。
func mailCondKey(kind string, accountID int64, mailID string) string {
	return kind + ":" + strconv.FormatInt(accountID, 10) + ":" + mailID
}

// mailDedupeKey 是群发消息的摘要：类别（mailTypeKey）和整理过的标题（clean：控制字符、连续空白都统一了）的 SHA-256。
// 库里只存摘要。
func mailDedupeKey(m netease.Mail) string {
	sum := sha256.Sum256([]byte(mailTypeKey(m.Type) + "\n" + clean(m.Title, 0)))
	return hex.EncodeToString(sum[:])
}

// mergeSameMail 找别的账号上已经记成通知、还没发出去的同一条群发消息，把账号 label 添进那一件，返回 true；没有这样的
// （没有同一条，或者同一条都已经发出去了）返回 false，调用方另发一件。"同一条"：类别、整理过的标题都一样
// （dedupe_key），并且两边都有网易给的时间时相差不到 mailSameWithin（同一次群发的时间只差几秒）；有一边没有时间时，
// 那一封是 mailSameFallback 之内第一次看到的。
//
// 认错的后果：两条不同的公告恰好同类、同标题、同一个小时发出（或者时间解析不了、三天内先后发出），前一条还没发出去时
// 后一条并进前一条（列出的账号多一个）；前一条已经发出去了就另发。反过来，同一条群发在两个账号上的时间相差超过一小时，
// 或者另一个账号晚一轮才看到（前一条已经发出去了），会发两次。
func mergeSameMail(ctx context.Context, tx *sql.Tx, kind, key string, accountID int64, mailTime sql.NullInt64, label string,
	now int64) (bool, error) {
	rows, err := tx.QueryContext(ctx,
		`SELECT account_id, mail_id, mail_time, first_seen_at FROM notify_mail_seen
		 WHERE dedupe_key = ? AND announced = 1 AND account_id != ? ORDER BY first_seen_at, account_id, mail_id`,
		key, accountID)
	if err != nil {
		return false, err
	}
	var candidates []string
	for rows.Next() {
		var acct, first int64
		var id string
		var at sql.NullInt64
		if err := rows.Scan(&acct, &id, &at, &first); err != nil {
			rows.Close()
			return false, err
		}
		var same bool
		if mailTime.Valid && at.Valid {
			d := mailTime.Int64 - at.Int64
			same = d <= int64(mailSameWithin/time.Second) && -d <= int64(mailSameWithin/time.Second)
		} else {
			same = first >= now-int64(mailSameFallback/time.Second)
		}
		if same {
			candidates = append(candidates, mailCondKey(kind, acct, id))
		}
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return false, err
	}
	for _, c := range candidates {
		if ok, err := addMailAccount(ctx, tx, c, label, now); err != nil || ok {
			return ok, err
		}
	}
	return false, nil
}

// addMailAccount 把账号 label 添进还没发出去的那件通知，返回 true；那一件已经发出去了（不在状态表里了）返回 false。
func addMailAccount(ctx context.Context, tx *sql.Tx, key, label string, now int64) (bool, error) {
	var payload string
	err := tx.QueryRowContext(ctx, `SELECT payload FROM notify_conditions WHERE key = ? AND notified_at IS NULL`, key).Scan(&payload)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	it, err := decodeItem(payload)
	if err != nil || slices.Contains(it.MailAccounts, label) {
		return true, nil
	}
	it.MailAccounts = append(it.MailAccounts, label)
	raw, err := encodeItem(it)
	if err != nil {
		return false, err
	}
	_, err = tx.ExecContext(ctx, `UPDATE notify_conditions SET payload = ?, last_seen_at = ? WHERE key = ?`, raw, now, key)
	return err == nil, err
}

// PollNews 看一次开发者平台首页的新闻（读网易的 goroutine 每 NewsEvery 调一次，测试里直接调）：全平台一样，用第一个
// 启用、登录正常、能用的账号取。按文章地址去重（notify_news_seen 里存地址的摘要），再按标题去重（同一个表里另存
// 标题的摘要）：网易给的地址带着会变的参数时，地址每次都是新的，标题见过的不再发。第一次看时已有的只记下、不发。
// 新的记成 announcement_new：标题、摘要打了码（邮箱、金额，见 scrubExternal）再存，排版时清理；地址只留 https、
// 网易主机的。地址不是网址的那一条网易那边就跳过了（netease.NewsList.Skipped），不影响别的。取不到只记日志（同样的错
// 一小时一行），下次再取：新闻不急，站内消息里的系统通知也会说公告。
func (s *Service) PollNews(ctx context.Context) {
	if s.Netease == nil {
		return
	}
	s.pollMu.Lock()
	defer s.pollMu.Unlock()
	list, err := s.Finder.Netease.List(ctx)
	if err != nil {
		if ctx.Err() == nil {
			s.logs.error(s.log(), "news", "通知：读取网易账号出错，这一次不看首页新闻", err)
		}
		return
	}
	var news *netease.NewsList
	for _, a := range list {
		if !a.IsActive || a.SessionState != accounts.StateOK {
			continue
		}
		var got *netease.NewsList
		var err error
		if !s.guard("取首页新闻", func() { got, err = s.Netease.DeveloperNews(ctx, a.ID) }) {
			return // 兜底：panic 了这一次不看，到点再来（日志由 guard 记）
		}
		if errors.Is(err, flow.ErrAccountUnavailable) {
			continue
		}
		if err != nil {
			if ctx.Err() == nil {
				s.logs.error(s.log(), "news", "通知：取开发者平台首页的新闻失败", err)
			}
			return
		}
		news = got
		break
	}
	if news == nil {
		return
	}
	// 处理外部文字的部分在事务外面先做；某一条出了程序错误只记下它的键、不发（下一次不会再碰它）。
	type newsEntry struct {
		key      string // 地址（没有地址时是标题）的摘要
		titleKey string // 标题的摘要；没有标题、整理出错时为空
		item     Item
		broken   bool
	}
	var entries []newsEntry
	for _, n := range news.Items {
		sum := sha256.Sum256([]byte(n.Key()))
		e := newsEntry{key: hex.EncodeToString(sum[:])}
		if !s.guard("整理一条首页新闻", func() {
			e.item = Item{NewsTitle: truncateRunes(scrubExternal(n.Title), maxStoredTitle),
				NewsSummary: truncateRunes(scrubExternal(n.Summary), maxStoredTitle), NewsLink: newsLink(n.Link)}
			if t := clean(n.Title, 0); t != "" {
				sum := sha256.Sum256([]byte("news-title\n" + t))
				e.titleKey = hex.EncodeToString(sum[:])
			}
		}) {
			e.item, e.titleKey, e.broken = Item{}, "", true
		}
		entries = append(entries, e)
	}
	created := 0
	err = db.Tx(ctx, s.DB, func(tx *sql.Tx) error {
		created = 0
		now := s.now().Unix()
		_, started, err := getSetting(ctx, tx, newsSinceKey)
		if err != nil {
			return err
		}
		for _, e := range entries {
			added, err := seeNews(ctx, tx, e.key, now)
			if err != nil {
				return err
			}
			titleAdded := true
			if e.titleKey != "" {
				if titleAdded, err = seeNews(ctx, tx, e.titleKey, now); err != nil {
					return err
				}
			}
			// 地址见过的不发；地址没见过、标题见过的（地址里的参数变了）也不发。
			if !added || !titleAdded || !started || e.broken {
				continue
			}
			if err := putOccurrenceKey(ctx, tx, KindAnnouncement+":news:"+e.key[:16], KindAnnouncement, e.item, now, now); err != nil {
				return err
			}
			created++
		}
		if !started {
			return putJSONSetting(ctx, tx, newsSinceKey, now, now)
		}
		return nil
	})
	if err != nil {
		if ctx.Err() == nil {
			s.logs.error(s.log(), "news", "通知：记下首页新闻出错", err)
		}
		return
	}
	if created > 0 {
		s.kickWatcher()
	}
}

// seeNews 在 notify_news_seen 里记下看到了 key（新的插入、见过的更新 last_seen_at），返回它是不是第一次看到。
func seeNews(ctx context.Context, tx *sql.Tx, key string, now int64) (bool, error) {
	res, err := tx.ExecContext(ctx,
		`INSERT INTO notify_news_seen (key, first_seen_at, last_seen_at) VALUES (?, ?, ?) ON CONFLICT (key) DO NOTHING`, key, now, now)
	if err != nil {
		return false, err
	}
	added, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	if added > 0 {
		return true, nil
	}
	_, err = tx.ExecContext(ctx, `UPDATE notify_news_seen SET last_seen_at = ? WHERE key = ?`, now, key)
	return false, err
}

// truncateRunes 把 s 截到最多 n 个字（原样，不清理）。
func truncateRunes(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n])
}
