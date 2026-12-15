package notify

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"arris/internal/apperr"
	"arris/internal/db"
)

// QQ 渠道（type = qq）。
//
// 真实探测里主动消息三次都是 40034105，被动回复都成功，所以 QQ 渠道的送达记录建出来就是先存着（held），不经过发送
// goroutine：由 QQ 的运行时（internal/qqchan）在群里有人 @机器人 时把它们合进回复里带出，或者在最近一小时有可用的回复锚点
// 时马上作为被动回复发出；运行时的设置里打开了主动发送、又没有可用的锚点时，它才试主动发送（同样经过下面的领取和记结果）。
// 这里提供它要的几样：
//
//   - 存着的通知排成 QQ 用的纯文本（QQText，qqtext.go：标题、件数、对象、状态、时间；不带链接、不带金额、网址去掉）；出口
//     再查一遍金额，还有的那一条不带出、记失败（HeldQQ）；
//   - 在运行时的事务里领取（ClaimQQ：在 notify_deliveries.qq_reply_id 记下占着它的回复；并发的两次领取拿不到同一条）、
//     成功后记已送达（DeliveredQQ，同一个事务里写回复的回执）、被明确拒绝时放回去（ReleaseQQ）、结果不明时记结果待核
//     （ReviewQQ：不再自动带出、不过期，等有 settings.notify 的人在设置页里处理，ResolveQQReview）、不能再试的记失败（FailQQ）、
//     要放回去而目标群已经换了的记过期（ExpireClaimedQQ）；
//   - 测试消息（TestChannel）问运行时（QQTest）：能主动发时真发一条固定的测试消息，不能时回答 passive_only；
//   - 存着的有效期是 QQHeldTTL（7 天，不是 DeliveryTTL）：没人 @ 的日子里不能把通知悄悄丢掉。
//
// QQ 渠道的凭据（AppID、AppSecret）在 qq_bot 表里（整个部署一个机器人），notify_channels.config_enc 对它是空的。
// 一个部署最多一个 QQ 渠道（对应唯一的目标群）。
//
// 机器人自己的问题（长连接进终态、凭据不对、目标群不可用、连续断线）由运行时通过 QQHealth 报来，种类 qq_down / qq_recovered，
// 只发到别的渠道，不发给 QQ 自己。

// ChannelQQ 是 QQ 机器人渠道。
const ChannelQQ = "qq"

// QQHeldTTL 是 QQ 渠道上存着的通知的有效期（从通知产生、或手动重发起算）。
const QQHeldTTL = 7 * 24 * time.Hour

// QQ 渠道送达记录的说明（note）。
const (
	noteQQHeld     = "等待群内 @机器人 时带出"
	noteQQReview   = "QQ 回复结果待核"
	noteQQExpired  = "超过 7 天未带出"
	noteQQReplaced = "QQ 目标群已更换，未带出"
)

// QQHealth 是 QQ 机器人此刻的问题（运行时给，Evaluate 每一轮问一次）。Enabled 为假（没配置、停用了）时没有问题，
// 也不发恢复：停用不产生故障告警。
type QQHealth struct {
	Enabled  bool
	Problems []QQProblem
}

// QQProblem 是一类问题。ID 固定（同一类问题的去重键）：QQProblemTerminal、QQProblemTarget、QQProblemOffline，运行时另有
// 4（主动发送开着、目标群未授权）、5（主动发送因为不认识的错误码暂停），见 internal/qqchan。
type QQProblem struct {
	ID      int64
	Problem string // 哪一类问题（固定的说法）
	Reason  string // 原因（本包或 qqbot 写好的说法、错误码；没有编号和原文）
	Since   int64  // 从什么时候开始（Unix 秒）
}

// QQ 机器人问题的类别（QQProblem.ID）。
const (
	QQProblemTerminal = 1 // 长连接进了终态（凭据不对、封禁、下线、意图无权限……），要人处理
	QQProblemTarget   = 2 // 目标群不可用（机器人不在群里、被禁言、被移出群）
	QQProblemOffline  = 3 // 长连接断开超过 2 分钟
)

const (
	qqMaxLines     = 8
	qqMaxLineRunes = 120
)

// urlLike 是文字里的网址：带协议的、www. 开头的、"域名/路径"形式的。QQ 群里会把它们变成能点的链接，首版不带链接。
var urlLike = regexp.MustCompile(`(?i)(?:[a-z][a-z0-9+.-]*://|www\.)[^\s，。、；！？）)】」』]*|\b[a-z0-9-]+(?:\.[a-z0-9-]+)*\.(?:com|cn|net|org|io|top|xyz|me|cc|co|info|site|app|dev)\b(?:/[^\s，。、；！？）)】」』]*)?`)

// QQAccountLabel 用在群内查询。账号名还要能当查询参数，含网址、金额或邮箱时留空，由调用方改用编号。
func QQAccountLabel(label string) string {
	s := clean(label, 0)
	if urlLike.MatchString(s) || qqAmount(s) || scrubExternal(s) != s {
		return ""
	}
	return strings.ReplaceAll(s, "@", "＠")
}

// qqLine 是 QQ 文本里的一行：clean（一行、去控制和格式字符、尖括号换全角）、网址去掉、金额和邮箱打码、@ 换全角、截短。
func qqLine(s string, max int) string {
	// 先去网址再打码：去掉网址后两边的字可能拼成新的金额样式（"1 网址 元"），打码要在最后看一遍。
	s = urlLike.ReplaceAllString(clean(s, 0), " ")
	s = scrubExternal(s)
	s = strings.ReplaceAll(s, "@", "＠")
	s = strings.Join(strings.Fields(s), " ")
	if utf8.RuneCountInString(s) > max {
		s = string([]rune(s)[:max-1]) + "…"
	}
	return s
}

// QQChannel 是部署里唯一的 QQ 渠道。没有时 ok 为假。
func QQChannel(ctx context.Context, q db.Querier) (id int64, active, ok bool, err error) {
	err = q.QueryRowContext(ctx, `SELECT id, is_active FROM notify_channels WHERE type = ? ORDER BY id LIMIT 1`, ChannelQQ).Scan(&id, &active)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, false, nil
	}
	return id, active, err == nil, err
}

// HeldQQ 是 QQ 渠道上一条可以带出的通知：没过期、没被占、不是待核。
type HeldQQ struct {
	NotificationID int64
	CreatedAt      int64
	Text           string // QQText
}

// HeldQQ 返回渠道 channelID 上此刻（now）可以带出的通知，旧的在前，最多 limit 条（1–100）。渠道停用时没有。放在领取的
// 同一个事务里调，领取（ClaimQQ）用同一个 now。
//
// 出口的兜底：排好的文字里还有疑似金额（见 qqtext.go）的那一条不带出，记失败、写明原因（q 是写事务时当场记；正常走不到）。
// 不再往外发的种类（spec.retired）不带出：启动时已经记成过期（retireLeftovers），这里再挡一道。
func (s *Service) HeldQQ(ctx context.Context, q db.Querier, channelID int64, limit int, now time.Time) ([]HeldQQ, error) {
	if limit < 1 || limit > maxPageSize {
		limit = maxPageSize
	}
	list, err := s.loadNotifications(ctx, q,
		`SELECT n.id, n.kind, n.category, n.audience, n.payload, n.created_at
		 FROM notify_deliveries d JOIN notifications n ON n.id = d.notification_id JOIN notify_channels c ON c.id = d.channel_id
		 WHERE d.channel_id = ? AND c.type = ? AND c.is_active = 1 AND d.status = 'held' AND d.qq_reply_id IS NULL
		   AND d.needs_review = 0 AND d.expires_at > ? AND n.audience = ?
		 ORDER BY n.created_at, n.id LIMIT ?`, channelID, ChannelQQ, now.Unix(), AudienceGroup, limit)
	if err != nil {
		return nil, err
	}
	out := make([]HeldQQ, 0, len(list))
	for _, n := range list {
		if Retired(n.Kind) {
			continue
		}
		text := QQText(n)
		if qqAmount(text) {
			if _, err := q.ExecContext(ctx,
				`UPDATE notify_deliveries SET status = 'failed', attempts = attempts + 1, last_attempt_at = ?, last_error = ?, note = ?
				 WHERE notification_id = ? AND channel_id = ? AND status = 'held' AND qq_reply_id IS NULL`,
				now.Unix(), reasonQQAmount, noteNoRetry, n.ID, channelID); err != nil {
				return nil, err
			}
			continue
		}
		out = append(out, HeldQQ{NotificationID: n.ID, CreatedAt: n.CreatedAt, Text: text})
	}
	return out, nil
}

// reasonQQAmount 是出口的兜底拦下一条时记的原因。
const reasonQQAmount = "QQ 文字里有疑似金额，没有发出"

// QQReviewCount 是 QQ 渠道上结果待核的送达记录条数（同 CountHeldQQ 的 review；没有 QQ 渠道时为 0）。群里的"待处理事项"用。
func QQReviewCount(ctx context.Context, q db.Querier) (int, error) {
	var n int
	err := q.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM notify_deliveries d JOIN notify_channels c ON c.id = d.channel_id
		 WHERE c.type = ? AND d.needs_review = 1 AND d.status = 'held'`, ChannelQQ).Scan(&n)
	return n, err
}

// CountHeldQQ 是渠道上可以带出的通知条数（同 HeldQQ 的条件）和待核的条数。
func (s *Service) CountHeldQQ(ctx context.Context, q db.Querier, channelID int64) (held, review int, err error) {
	err = q.QueryRowContext(ctx,
		`SELECT COALESCE(SUM(d.status = 'held' AND d.qq_reply_id IS NULL AND d.needs_review = 0 AND d.expires_at > ?), 0),
		        COALESCE(SUM(d.needs_review = 1 AND d.status = 'held'), 0)
		 FROM notify_deliveries d JOIN notify_channels c ON c.id = d.channel_id
		 WHERE d.channel_id = ? AND c.type = ?`, s.now().Unix(), channelID, ChannelQQ).Scan(&held, &review)
	return held, review, err
}

// ClaimQQ 在事务 tx 里把这些通知记成被回复 replyID 占着。必须在 now 这一刻都还能带出（同 HeldQQ 的条件；用取它们时的
// 同一个 now，跨秒碰上到期的那一秒也不会领不到），否则返回错误、调用方回滚。
func (s *Service) ClaimQQ(ctx context.Context, tx *sql.Tx, channelID, replyID int64, ids []int64, now time.Time) error {
	for _, id := range ids {
		res, err := tx.ExecContext(ctx,
			`UPDATE notify_deliveries SET qq_reply_id = ?, last_attempt_at = ?
			 WHERE notification_id = ? AND channel_id = ? AND status = 'held' AND qq_reply_id IS NULL AND needs_review = 0 AND expires_at > ?`,
			replyID, now.Unix(), id, channelID, now.Unix())
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil || n != 1 {
			return fmt.Errorf("notify: 通知 %d 已不能带出", id)
		}
	}
	return nil
}

// DeliveredQQ 在事务 tx 里把回复 replyID 占着的通知记成已送达（回复有了成功的回执），说明里写是哪一条回复带出的。
// 返回记了几条。
func (s *Service) DeliveredQQ(ctx context.Context, tx *sql.Tx, replyID int64) (int64, error) {
	now := s.now().Unix()
	res, err := tx.ExecContext(ctx,
		`UPDATE notify_deliveries SET status = 'sent', sent_at = ?, attempts = attempts + 1, last_error = NULL, provider_code = NULL,
		        note = ?, manual = 0
		 WHERE qq_reply_id = ? AND status = 'held' AND needs_review = 0`, now, "在 QQ 回复 #"+strconv.FormatInt(replyID, 10)+" 中带出", replyID)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// ReleaseQQ 在事务 tx 里把回复 replyID 占着的通知放回去（回复被明确拒绝：锚点过期、限频、目标群不可用……）：下一次
// 有人 @ 时再带。已经过期的记过期。reason 是给人看的原因，code 是腾讯的错误码（0 = 没有）。
func (s *Service) ReleaseQQ(ctx context.Context, tx *sql.Tx, replyID int64, reason string, code int64) error {
	now := s.now().Unix()
	_, err := tx.ExecContext(ctx,
		`UPDATE notify_deliveries SET qq_reply_id = NULL, attempts = attempts + 1, last_error = ?, provider_code = ?,
		        status = CASE WHEN expires_at <= ? THEN 'expired' ELSE 'held' END,
		        note = CASE WHEN expires_at <= ? THEN ? ELSE ? END
		 WHERE qq_reply_id = ? AND status = 'held' AND needs_review = 0`,
		reason, nullCode(code), now, now, noteQQExpired, noteQQHeld, replyID)
	return err
}

// ReviewQQ 在事务 tx 里把回复 replyID 占着的通知记成结果待核（发出去了却没拿到回执、重复序号又没有成功的回执）：
// 不再自动带出、不过期，等人在设置页处理（ResolveQQReview）。
func (s *Service) ReviewQQ(ctx context.Context, tx *sql.Tx, replyID int64, reason string, code int64) error {
	_, err := tx.ExecContext(ctx,
		`UPDATE notify_deliveries SET needs_review = 1, attempts = attempts + 1, last_error = ?, provider_code = ?, note = ?
		 WHERE qq_reply_id = ? AND status = 'held' AND needs_review = 0`, reason, nullCode(code), noteQQReview, replyID)
	return err
}

// FailQQ 在事务 tx 里把回复 replyID 占着的通知记成失败、不再自动重试（内容被拒、腾讯回了不认识的错误码）。可以手动重发
// （重发后回到存着的状态）。
func (s *Service) FailQQ(ctx context.Context, tx *sql.Tx, replyID int64, reason string, code int64) error {
	_, err := tx.ExecContext(ctx,
		`UPDATE notify_deliveries SET status = 'failed', attempts = attempts + 1, last_error = ?, provider_code = ?, note = ?
		 WHERE qq_reply_id = ? AND status = 'held' AND needs_review = 0`, reason, nullCode(code), noteNoRetry, replyID)
	return err
}

// ExpireClaimedQQ 在事务 tx 里把回复 replyID 占着的通知记成过期：这条回复要放回去，但它发往的群已经不是目标群了（换了
// 目标群、换了机器人），旧群的积压不转到新的群。
func (s *Service) ExpireClaimedQQ(ctx context.Context, tx *sql.Tx, replyID int64, reason string, code int64) error {
	_, err := tx.ExecContext(ctx,
		`UPDATE notify_deliveries SET status = 'expired', qq_reply_id = NULL, attempts = attempts + 1, last_error = ?, provider_code = ?, note = ?
		 WHERE qq_reply_id = ? AND status = 'held' AND needs_review = 0`, reason, nullCode(code), noteQQReplaced, replyID)
	return err
}

// ExpireQQHeld 在事务 tx 里把 QQ 渠道上还存着、没被占、不是待核的通知记成过期（目标群换成了别的群、换了机器人：旧积压
// 不转到新的群）。返回记了几条。
func (s *Service) ExpireQQHeld(ctx context.Context, tx *sql.Tx) (int64, error) {
	res, err := tx.ExecContext(ctx,
		`UPDATE notify_deliveries SET status = 'expired', note = ?
		 WHERE status = 'held' AND qq_reply_id IS NULL AND needs_review = 0
		   AND channel_id IN (SELECT id FROM notify_channels WHERE type = ?)`, noteQQReplaced, ChannelQQ)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// ReleaseOrphanQQ 在事务 tx 里放回占着它的回复已经不在了的通知（换机器人时回复记录被删掉）。
func ReleaseOrphanQQ(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx,
		`UPDATE notify_deliveries SET qq_reply_id = NULL
		 WHERE qq_reply_id IS NOT NULL AND status = 'held' AND needs_review = 0
		   AND qq_reply_id NOT IN (SELECT id FROM qq_replies)`)
	return err
}

func nullCode(code int64) sql.NullInt64 {
	return sql.NullInt64{Int64: code, Valid: code != 0}
}

// ActionQQReviewResolved 是处理 QQ 结果待核记录的审计动作。
const ActionQQReviewResolved = "settings.notify_qq_review_resolved"

// ResolveQQReview 处理 QQ 渠道上一条结果待核的送达记录（有 settings.notify 的人在设置页上核实之后）：delivered 为真
// 记成已送达；为假放回去（存着，有效期重新算 QQHeldTTL），下一次有人 @ 时再带出。审计 ActionQQReviewResolved（对象是
// 通知编号）。错误：404 not_found（没有这条待核记录）。
func (s *Service) ResolveQQReview(ctx context.Context, channelID, notificationID int64, delivered bool) error {
	now := s.now().Unix()
	return db.Tx(ctx, s.DB, func(tx *sql.Tx) error {
		var res sql.Result
		var err error
		if delivered {
			res, err = tx.ExecContext(ctx,
				`UPDATE notify_deliveries SET status = 'sent', sent_at = ?, needs_review = 0, note = '核实后记为已送达'
				 WHERE notification_id = ? AND channel_id = ? AND needs_review = 1 AND status = 'held'`, now, notificationID, channelID)
		} else {
			res, err = tx.ExecContext(ctx,
				`UPDATE notify_deliveries SET needs_review = 0, qq_reply_id = NULL, expires_at = ?, manual = 1, note = '核实后重新带出'
				 WHERE notification_id = ? AND channel_id = ? AND needs_review = 1 AND status = 'held'`,
				now+int64(QQHeldTTL/time.Second), notificationID, channelID)
		}
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil || n != 1 {
			if err != nil {
				return err
			}
			return apperr.NotFound("待核的送达记录")
		}
		return s.audit(ctx, tx, ActionQQReviewResolved, strconv.FormatInt(notificationID, 10),
			map[string]any{"notification_id": notificationID, "channel_id": channelID, "delivered": delivered})
	})
}

// Post 发一条单次的通知（不经过去重表）：落库，给现在启用、订了这一类的渠道建送达记录，叫发送的 goroutine 和 QQ 的
// 运行时马上看一眼。给别的包报事、测试用。kind 必须是认识的种类。
func (s *Service) Post(ctx context.Context, kind string, items []Item) (int64, error) {
	if _, ok := specs[kind]; !ok || kind == KindDigest {
		return 0, apperr.BadRequest("bad_kind", "未知通知种类")
	}
	var id int64
	err := db.Tx(ctx, s.DB, func(tx *sql.Tx) error {
		var err error
		id, err = s.createNotification(ctx, tx, kind, items, s.now().Unix())
		return err
	})
	if err != nil {
		return 0, err
	}
	s.wakeDispatcher()
	return id, nil
}

// qqOnlyElsewhere：这几种只发到别的渠道（QQ 机器人自己的问题，不发给 QQ 自己）。
func qqOnlyElsewhere(kind string) bool { return kind == KindQQDown || kind == KindQQRecovered }

// errQQPassiveOnly 是 QQ 渠道主动发送（测试消息、万一被发送 goroutine 取到）时的结果。
func errQQPassiveOnly() *SendError {
	return &SendError{Code: "passive_only", Reason: "QQ 渠道只在群里有人 @机器人 时回复", Hold: true}
}

// QQPassiveOnly 是 QQ 渠道此刻不能主动发（主动发送关着、目标群没有授权或不明、机器人不在线……）时测试消息的结果
// （代号 passive_only）。给 QQTest 用。
func QQPassiveOnly() *SendError { return errQQPassiveOnly() }

// qqSender 是 QQ 渠道的 Sender：这里不发（主动发送也由 QQ 的运行时做），一律先存着。正常情况下 QQ 的送达记录不会进发送队列。
type qqSender struct{}

func (qqSender) Send(context.Context, Message, string) error { return errQQPassiveOnly() }
func (qqSender) Supports(audience string) bool               { return audience == AudienceGroup }

// QQChannelAutoName 是确认目标群时自动建的 QQ 渠道的名字；和已有的渠道重名时依次试"QQ 群 2""QQ 群 3"……
const QQChannelAutoName = "QQ 群"

// 自动建的 QQ 渠道在审计详情 auto 里的值：什么时候建的。
const (
	QQChannelAutoSource     = "qq_target_confirmed" // 群里确认目标群的那一刻
	QQChannelBackfillSource = "startup_backfill"    // 服务启动时补建（每个部署一次，见 BackfillQQChannel）
)

// EnsureQQChannel 在事务 tx 里保证有一个 QQ 渠道。internal/qqchan 在群里确认目标群的那一刻调（source 是 QQChannelAutoSource），
// 每个部署启动时补建的那一次也走这里（BackfillQQChannel）；别的时候不建：管理员特意删掉的渠道不会自己长回来。已经有了（不管
// 启用没有）：不动它，返回它的编号和启用与否，created 为假。没有：建一个——启用、默认类别（DefaultCategories，同手动新建时
// 预先勾选的）、名字 QQChannelAutoName（重名时加序号），补上最近 24 小时里没有任何渠道收到的通知（先存着），审计
// ActionChannelCreated（详情同手动新建，另有 auto: source）。事务提交之后由调用方叫运行时看一眼（不用叫发送的 goroutine：
// QQ 的送达都是先存着）。
func (s *Service) EnsureQQChannel(ctx context.Context, tx *sql.Tx, source string) (id int64, active, created bool, err error) {
	if id, active, ok, err := QQChannel(ctx, tx); err != nil || ok {
		return id, active, false, err
	}
	cats := DefaultCategories()
	now := s.now().Unix()
	name := QQChannelAutoName
	for i := 1; ; i++ {
		if i > 1 {
			name = QQChannelAutoName + " " + strconv.Itoa(i)
		}
		var taken bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM notify_channels WHERE name = ?)`, name).Scan(&taken); err != nil {
			return 0, false, false, err
		}
		if !taken {
			break
		}
		if i >= 100 {
			return 0, false, false, errors.New("notify: 自动建 QQ 渠道时找不到没用过的名字")
		}
	}
	res, err := tx.ExecContext(ctx,
		`INSERT INTO notify_channels (type, name, is_active, categories, config_enc, created_at, updated_at) VALUES (?, ?, 1, ?, NULL, ?, ?)`,
		ChannelQQ, name, storedCategories(cats), now, now)
	if err != nil {
		return 0, false, false, err
	}
	if id, err = res.LastInsertId(); err != nil {
		return 0, false, false, err
	}
	if err := attachOrphans(ctx, tx, id, ChannelQQ, cats, now); err != nil {
		return 0, false, false, err
	}
	if err := s.audit(ctx, tx, ActionChannelCreated, name, map[string]any{"channel_id": id, "type": ChannelQQ, "is_active": true,
		"categories": cats, "auto": source}); err != nil {
		return 0, false, false, err
	}
	return id, true, true, nil
}

// qqBackfillKey 是 settings 表里"启动时补建 QQ 渠道已经做过了"的记号（值是做的时刻和建没建）。有了它，之后的启动都不再补建。
const qqBackfillKey = "notify.qq_channel_backfilled"

// BackfillQQChannel 是每个部署一次的补建：目标群是在"确认时自动建 QQ 渠道"之前确认的部署，可能确认了却一直没有 QQ 渠道。
// 没有记号时，在一个事务里：eligible（调用方看目标群：当前机器人的目标群已确认）为真、又没有 QQ 渠道时照 EnsureQQChannel
// 建一个（审计详情 auto: QQChannelBackfillSource）；不管建没建都写上记号。事务失败时什么都不留（没有记号，下次启动再试）。
// 有记号时什么都不做（done 为真）。
func (s *Service) BackfillQQChannel(ctx context.Context, eligible func(tx *sql.Tx) (bool, error)) (created, done bool, err error) {
	now := s.now().Unix()
	err = db.Tx(ctx, s.DB, func(tx *sql.Tx) error {
		created, done = false, false
		if _, marked, err := getSetting(ctx, tx, qqBackfillKey); err != nil || marked {
			done = marked
			return err
		}
		ok, err := eligible(tx)
		if err != nil {
			return err
		}
		if ok {
			if _, _, created, err = s.EnsureQQChannel(ctx, tx, QQChannelBackfillSource); err != nil {
				return err
			}
		}
		return putJSONSetting(ctx, tx, qqBackfillKey, map[string]any{"at": now, "created": created}, now)
	})
	if err != nil {
		return false, false, err
	}
	return created, done, nil
}

// NoActiveChannel：一个启用的通知渠道都没有，而 now 之前 DeliveryTTL 里产生过发给团队群的通知（通知在产生，却哪儿都发不
// 出去）。返回那段时间里产生的这种通知的条数；有启用的渠道、或者最近没有通知时为 0。总览的待处理事项用。
func NoActiveChannel(ctx context.Context, q db.Querier, now time.Time) (int, error) {
	var n int
	err := q.QueryRowContext(ctx,
		`SELECT CASE WHEN EXISTS (SELECT 1 FROM notify_channels WHERE is_active = 1) THEN 0
		        ELSE (SELECT COUNT(*) FROM notifications WHERE created_at > ? AND audience = ?) END`,
		now.Add(-DeliveryTTL).Unix(), AudienceGroup).Scan(&n)
	return n, err
}

// errQQChannelExists：一个部署只有一个 QQ 渠道。
func errQQChannelExists() error {
	return apperr.New(http.StatusConflict, "qq_channel_exists", "已有 QQ 渠道")
}

// createQQChannel 是 CreateChannel 的 QQ 那一支：只有名字、开关、类别；一个部署最多一个。
func (s *Service) createQQChannel(ctx context.Context, in ChannelInput) (*Channel, error) {
	if strings.TrimSpace(in.WebhookURL) != "" || strings.TrimSpace(in.Secret) != "" {
		return nil, apperr.BadRequest("bad_type", "QQ 渠道没有 Webhook 地址和签名密钥")
	}
	name, err := cleanChannelName(in.Name)
	if err != nil {
		return nil, err
	}
	cats := DefaultCategories()
	if in.Categories != nil {
		if cats, err = cleanCategories(*in.Categories); err != nil {
			return nil, err
		}
	}
	active := in.IsActive == nil || *in.IsActive
	rawCats := storedCategories(cats)
	now := s.now().Unix()
	var id int64
	err = db.Tx(ctx, s.DB, func(tx *sql.Tx) error {
		if _, _, exists, err := QQChannel(ctx, tx); err != nil {
			return err
		} else if exists {
			return errQQChannelExists()
		}
		res, err := tx.ExecContext(ctx,
			`INSERT INTO notify_channels (type, name, is_active, categories, config_enc, created_at, updated_at) VALUES (?, ?, ?, ?, NULL, ?, ?)`,
			ChannelQQ, name, active, rawCats, now, now)
		if isUniqueViolation(err) {
			return errNameExists()
		}
		if err != nil {
			return err
		}
		if id, err = res.LastInsertId(); err != nil {
			return err
		}
		if active {
			if err := attachOrphans(ctx, tx, id, ChannelQQ, cats, now); err != nil {
				return err
			}
		}
		return s.audit(ctx, tx, ActionChannelCreated, name, map[string]any{"channel_id": id, "type": ChannelQQ, "is_active": active,
			"categories": cats})
	})
	if err != nil {
		return nil, err
	}
	s.wakeDispatcher()
	return s.Channel(ctx, id)
}
