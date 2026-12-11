package qqchan

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"

	"arris/internal/apperr"
	"arris/internal/audit"
	"arris/internal/db"
	"arris/internal/notify"
	"arris/internal/qqbot"
)

// ───────────────────────── 机器人的配置 ─────────────────────────

// BotConfig 是机器人的配置（给设置页看）：AppSecret 只说设没设。
type BotConfig struct {
	AppID      string
	SecretSet  bool
	Enabled    bool
	MaxReplies int  // 每条 @ 最多用几个回复序号
	ActiveSend bool // 主动发送（默认关）
	UpdatedAt  int64
}

// BotInput 是保存机器人配置的参数。Secret 为空表示沿用原来的（新配置、换 AppID 时必填）；指针为 nil 的项不改
// （新配置时取默认：停用、DefaultMaxReplies、主动发送开——目标群未授权时不会去试，见 grant.go）。
type BotInput struct {
	AppID      string
	Secret     string
	Enabled    *bool
	MaxReplies *int
	ActiveSend *bool
}

// Actor 是在网页上发起操作的人（审计用）。
type Actor struct {
	UserID   int64
	Username string
	IP       string
}

// 审计动作。
const (
	ActionBotUpdated        = "settings.notify_qq_bot_updated"
	ActionTargetCodeCreated = "settings.notify_qq_target_code_created"
	ActionTargetConfirmed   = "qq.target_confirmed"
)

var appIDPattern = regexp.MustCompile(`^[0-9]{1,20}$`)

// Config 返回机器人的配置；没配置过时为 nil。
func (r *Runtime) Config(ctx context.Context) (*BotConfig, error) {
	cfg, _, err := r.loadBot(ctx)
	return cfg, err
}

// loadBot 读配置并解开 AppSecret（解不开、被清掉时 secretText 为空，SecretSet 为假）。
func (r *Runtime) loadBot(ctx context.Context) (*BotConfig, string, error) {
	var cfg BotConfig
	var enc sql.NullString
	err := r.d.DB.QueryRowContext(ctx, `SELECT app_id, secret_enc, enabled, max_replies, active_send, updated_at FROM qq_bot WHERE id = 1`).
		Scan(&cfg.AppID, &enc, &cfg.Enabled, &cfg.MaxReplies, &cfg.ActiveSend, &cfg.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, "", nil
	}
	if err != nil {
		return nil, "", err
	}
	cfg.MaxReplies = max(cfg.MaxReplies, MinMaxReplies) // 早先存的 1、2（下限提到 3 之前）按 3 用
	var secretText string
	if enc.Valid {
		if raw, err := r.d.Box.Decrypt(enc.String, notify.PurposeChannel); err == nil {
			secretText = string(raw)
		}
	}
	cfg.SecretSet = secretText != ""
	return &cfg, secretText, nil
}

// SaveConfig 保存机器人的配置。AppID、AppSecret、启用改了才按新的配置重连（Reload：每次重连都是一次拨号，本地每小时最多 6 次）；
// 序号上限、主动发送就地生效（刚打开主动发送时马上看一眼有没有要发的）。填的 AppSecret 和原来的一样不算改。换了 AppID：旧机器人的
// 目标群、确认码、回复锚点、发送账本、长连接的记账和恢复点都作废，QQ 渠道上还存着的通知记过期（不转给新的机器人），qq_bindings
// 里旧 AppID 的绑定自然不再命中。原来的 AppSecret 解不开（服务器密钥换过）和被清掉一样：必须给新的。
// 审计 ActionBotUpdated（详情只有改了什么：AppID 换没换、AppSecret 换没换、启用、序号上限；没有 AppID 和 AppSecret 本身）。
// 错误：400 bad_app_id、bad_secret、bad_max_replies。
func (r *Runtime) SaveConfig(ctx context.Context, in BotInput, actor Actor) (*BotConfig, error) {
	appID := strings.TrimSpace(in.AppID)
	if !appIDPattern.MatchString(appID) {
		return nil, apperr.BadRequest("bad_app_id", "AppID 应为数字")
	}
	secretText := strings.TrimSpace(in.Secret)
	if secretText != "" && (len(secretText) > 128 || strings.IndexFunc(secretText, func(c rune) bool { return c > unicode.MaxASCII || !unicode.IsPrint(c) || c == ' ' }) >= 0) {
		return nil, apperr.BadRequest("bad_secret", "AppSecret 应为 1–128 个可见的 ASCII 字符")
	}
	if in.MaxReplies != nil && (*in.MaxReplies < MinMaxReplies || *in.MaxReplies > MaxMaxReplies) {
		return nil, apperr.BadRequest("bad_max_replies", "每条 @ 的回复条数应为 3–50")
	}
	var sealed string
	if secretText != "" {
		var err error
		if sealed, err = r.d.Box.Encrypt([]byte(secretText), notify.PurposeChannel); err != nil {
			return nil, err
		}
	}
	now := r.now()
	changed, relink, activeOn := false, false, false
	err := db.Tx(ctx, r.d.DB, func(tx *sql.Tx) error {
		changed, relink, activeOn = false, false, false
		var oldApp string
		var oldEnc sql.NullString
		var oldEnabled, oldActive bool
		var oldMax int
		err := tx.QueryRowContext(ctx, `SELECT app_id, secret_enc, enabled, max_replies, active_send FROM qq_bot WHERE id = 1`).
			Scan(&oldApp, &oldEnc, &oldEnabled, &oldMax, &oldActive)
		exists := err == nil
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if !exists {
			oldMax, oldActive = DefaultMaxReplies, true // 第一次保存的默认值（已有的行不动）
		}
		oldMax = max(oldMax, MinMaxReplies) // 早先存的 1、2 按 3 用；这次保存顺手写成 3
		appChanged := exists && oldApp != appID
		oldSecret, oldUsable := "", false
		if oldEnc.Valid {
			if raw, err := r.d.Box.Decrypt(oldEnc.String, notify.PurposeChannel); err == nil && len(raw) > 0 {
				oldSecret, oldUsable = string(raw), true
			}
		}
		if sealed == "" && (!exists || appChanged || !oldUsable) {
			return apperr.BadRequest("bad_secret", "须填写 AppSecret")
		}
		secretChanged := sealed != "" && (!oldUsable || oldSecret != secretText)
		enabled, maxReplies, active := oldEnabled, oldMax, oldActive
		if in.Enabled != nil {
			enabled = *in.Enabled
		}
		if in.ActiveSend != nil {
			active = *in.ActiveSend
		}
		if in.MaxReplies != nil {
			maxReplies = *in.MaxReplies
		}
		enc := oldEnc
		if secretChanged {
			enc = sql.NullString{String: sealed, Valid: true}
		}
		detail := map[string]any{}
		if !exists {
			detail["created"] = true
		}
		if appChanged {
			detail["app_id_changed"] = true
		}
		if secretChanged && exists {
			detail["secret"] = "changed"
		}
		if !exists || enabled != oldEnabled {
			detail["enabled"] = enabled
		}
		if !exists || maxReplies != oldMax {
			detail["max_replies"] = maxReplies
		}
		if !exists || active != oldActive {
			detail["active_send"] = active
		}
		if len(detail) == 0 {
			return nil
		}
		changed = true
		relink = !exists || appChanged || secretChanged || enabled != oldEnabled
		activeOn = active && !oldActive
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO qq_bot (id, app_id, secret_enc, enabled, max_replies, active_send, updated_at, updated_by) VALUES (1, ?, ?, ?, ?, ?, ?, ?)
			 ON CONFLICT (id) DO UPDATE SET app_id = excluded.app_id, secret_enc = excluded.secret_enc, enabled = excluded.enabled,
			   max_replies = excluded.max_replies, active_send = excluded.active_send, updated_at = excluded.updated_at,
			   updated_by = excluded.updated_by`,
			appID, enc, enabled, maxReplies, active, now.Unix(), nullUser(actor.UserID)); err != nil {
			return err
		}
		if appChanged || (active && !oldActive) {
			// 换了机器人、刚打开主动发送：主动发送的状态从头算（还没试过）。
			if _, err := tx.ExecContext(ctx, `UPDATE qq_bot SET active_state = 'unknown', active_code = NULL, active_at = NULL,
				active_ok_at = NULL, active_retry_at = NULL WHERE id = 1`); err != nil {
				return err
			}
		}
		if appChanged {
			if err := r.forgetApp(ctx, tx, oldApp); err != nil {
				return err
			}
		}
		uid := actor.UserID
		return audit.Record(ctx, tx, audit.Entry{UserID: nullable(uid), Username: actor.Username, Action: ActionBotUpdated,
			Detail: detail, IP: actor.IP, At: now})
	})
	if err != nil {
		return nil, err
	}
	switch {
	case relink:
		if err := r.Reload(ctx); err != nil {
			return nil, err
		}
	case changed:
		r.applyInPlace(ctx, appID, activeOn)
	}
	return r.Config(ctx)
}

// applyInPlace 让不用重连的设置马上生效：序号上限给当前连接（之后的 @ 按新的上限记锚点、带出）；刚打开主动发送时看一眼。
func (r *Runtime) applyInPlace(ctx context.Context, appID string, activeOn bool) {
	cfg, _, err := r.loadBot(ctx)
	if err != nil || cfg == nil {
		return
	}
	if l := r.current(); l != nil && l.appID == appID {
		l.maxReplies.Store(int64(cfg.MaxReplies))
	}
	if activeOn {
		r.mu.Lock()
		r.activeFaults = 0
		r.mu.Unlock()
		r.Wake()
	}
}

// forgetApp 在事务里作废旧机器人的一切：目标群、确认码、去重记录、锚点和发送账本（含主动消息的）、长连接的记账和恢复点、
// 指令面板的同步记录（腾讯那边的面板不删：换回这个机器人时按备注接管）；QQ 渠道上正被旧回复占着的通知放回去；旧机器人有过
// 目标群时，再连同存着的一起记过期（旧积压不转到别的群）。
func (r *Runtime) forgetApp(ctx context.Context, tx *sql.Tx, appID string) error {
	var hadTarget bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM qq_target WHERE app_id = ?)`, appID).Scan(&hadTarget); err != nil {
		return err
	}
	for _, q := range []string{
		`DELETE FROM qq_target WHERE app_id = ?`,
		`DELETE FROM qq_target_codes WHERE app_id = ?`,
		`DELETE FROM qq_inbox WHERE app_id = ?`,
		`DELETE FROM qq_anchors WHERE app_id = ?`,
		`DELETE FROM qq_replies WHERE app_id = ?`,
		`DELETE FROM qq_gateway WHERE app_id = ?`,
		`DELETE FROM qq_panel WHERE app_id = ?`,
	} {
		if _, err := tx.ExecContext(ctx, q, appID); err != nil {
			return err
		}
	}
	if err := notify.ReleaseOrphanQQ(ctx, tx); err != nil {
		return err
	}
	if !hadTarget {
		return nil // 旧机器人还没有过目标群：存着的通知留给新机器人的第一个目标群
	}
	_, err := r.d.Notify.ExpireQQHeld(ctx, tx)
	return err
}

func nullUser(id int64) sql.NullInt64 { return sql.NullInt64{Int64: id, Valid: id != 0} }

func nullable(id int64) *int64 {
	if id == 0 {
		return nil
	}
	return &id
}

// ───────────────────────── 长连接的记账、恢复点、终态 ─────────────────────────

// quotaStore 是存在库里的会话记账（qqbot.QuotaStore）：进程重启后接着用，不会重启一次就把配额从头算。
type quotaStore struct {
	db    *sql.DB
	appID string
}

func (q *quotaStore) UpdateQuota(ctx context.Context, fn func(l *qqbot.QuotaLedger) error) error {
	return db.Tx(ctx, q.db, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `INSERT INTO qq_gateway (app_id, updated_at) VALUES (?, 0) ON CONFLICT (app_id) DO NOTHING`, q.appID); err != nil {
			return err
		}
		var raw string
		if err := tx.QueryRowContext(ctx, `SELECT quota FROM qq_gateway WHERE app_id = ?`, q.appID).Scan(&raw); err != nil {
			return err
		}
		var l qqbot.QuotaLedger
		if json.Unmarshal([]byte(raw), &l) != nil {
			l = qqbot.QuotaLedger{} // 坏了的从头记（腾讯下一次取样会给出真的剩余）
		}
		if err := fn(&l); err != nil {
			return err
		}
		out, err := json.Marshal(l)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE qq_gateway SET quota = ? WHERE app_id = ?`, string(out), q.appID)
		return err
	})
}

// gatewayRow 是 qq_gateway 里这个机器人的一行。
type gatewayRow struct {
	point      *qqbot.ResumePoint
	pointAt    int64
	gap        *qqbot.Gap
	terminal   string
	terminalAt time.Time
	quota      qqbot.QuotaLedger
}

func (r *Runtime) loadGateway(ctx context.Context, appID string) (gatewayRow, error) {
	var g gatewayRow
	var quota string
	var enc sql.NullString
	var seq, intents, pointAt, gapFrom, gapTo, termAt sql.NullInt64
	var term sql.NullString
	err := r.d.DB.QueryRowContext(ctx,
		`SELECT quota, session_enc, seq, intents, point_at, gap_from, gap_to, terminal, terminal_at FROM qq_gateway WHERE app_id = ?`, appID).
		Scan(&quota, &enc, &seq, &intents, &pointAt, &gapFrom, &gapTo, &term, &termAt)
	if errors.Is(err, sql.ErrNoRows) {
		return g, nil
	}
	if err != nil {
		return g, err
	}
	_ = json.Unmarshal([]byte(quota), &g.quota)
	g.pointAt = pointAt.Int64
	if enc.Valid && seq.Valid && seq.Int64 > 0 {
		if session, err := r.d.Box.Decrypt(enc.String, PurposeSession); err == nil && len(session) > 0 {
			g.point = &qqbot.ResumePoint{AppID: appID, SessionID: string(session), Seq: seq.Int64, Intents: qqbot.Intent(intents.Int64),
				Shard: [2]int{0, 1}, At: time.Unix(pointAt.Int64, 0)}
		}
	}
	if gapFrom.Valid && gapTo.Valid {
		g.gap = &qqbot.Gap{From: time.Unix(gapFrom.Int64, 0), To: time.Unix(gapTo.Int64, 0)}
	}
	if term.Valid {
		g.terminal, g.terminalAt = term.String, time.Unix(termAt.Int64, 0)
	}
	return g, nil
}

// savePoint 在事务里存恢复点（处理事件的那个事务：事件处理完和恢复点一起提交）。session_id 加密；同一个会话只加密一次。
func (r *Runtime) savePoint(ctx context.Context, q db.Querier, appID, session string, seq int64, at time.Time) error {
	if session == "" || seq <= 0 {
		return nil
	}
	r.mu.Lock()
	enc := ""
	if r.sealed.session == session {
		enc = r.sealed.enc
	}
	r.mu.Unlock()
	if enc == "" {
		var err error
		if enc, err = r.d.Box.Encrypt([]byte(session), PurposeSession); err != nil {
			return err
		}
		r.mu.Lock()
		r.sealed = sealedSession{session: session, enc: enc}
		r.mu.Unlock()
	}
	_, err := q.ExecContext(ctx,
		`INSERT INTO qq_gateway (app_id, session_enc, seq, intents, point_at, updated_at) VALUES (?, ?, ?, ?, ?, ?)
		 ON CONFLICT (app_id) DO UPDATE SET session_enc = excluded.session_enc, seq = excluded.seq, intents = excluded.intents,
		   point_at = excluded.point_at, updated_at = excluded.updated_at`,
		appID, enc, seq, int64(qqbot.IntentGroupAndC2C), at.Unix(), at.Unix())
	return err
}

func (r *Runtime) saveGap(appID string, gap qqbot.Gap) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := r.d.DB.ExecContext(ctx,
		`INSERT INTO qq_gateway (app_id, gap_from, gap_to, updated_at) VALUES (?, ?, ?, ?)
		 ON CONFLICT (app_id) DO UPDATE SET gap_from = excluded.gap_from, gap_to = excluded.gap_to, updated_at = excluded.updated_at`,
		appID, gap.From.Unix(), gap.To.Unix(), r.now().Unix()); err != nil {
		r.d.Log.Warn("QQ：记可能漏收的时段出错", "err", err)
	}
}

func (r *Runtime) saveTerminal(appID, reason string, code int64, at time.Time) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := r.d.DB.ExecContext(ctx,
		`INSERT INTO qq_gateway (app_id, terminal, terminal_code, terminal_at, updated_at) VALUES (?, ?, ?, ?, ?)
		 ON CONFLICT (app_id) DO UPDATE SET terminal = excluded.terminal, terminal_code = excluded.terminal_code,
		   terminal_at = excluded.terminal_at, updated_at = excluded.updated_at`,
		appID, reason, sql.NullInt64{Int64: code, Valid: code != 0}, at.Unix(), at.Unix()); err != nil {
		r.d.Log.Warn("QQ：记长连接的终态出错", "err", err)
	}
}

// clearTerminal 清掉库里记着的终态（Reload：管理员处理好了、改了凭据）。在 termMu 里把 termLink 置空：之后才到的旧连接的
// 终态（迟到的 401、回调另起的写库 goroutine）核对不上，不再写进库。
func (r *Runtime) clearTerminal(ctx context.Context, appID string) error {
	r.termMu.Lock()
	defer r.termMu.Unlock()
	r.mu.Lock()
	r.termLink = nil
	r.mu.Unlock()
	_, err := r.d.DB.ExecContext(ctx,
		`UPDATE qq_gateway SET terminal = NULL, terminal_code = NULL, terminal_at = NULL WHERE app_id = ?`, appID)
	return err
}

// persistTerminal 把连接 l 的终态写进库：只在它还是 termLink 时（中间没有 Reload 清过终态）。
func (r *Runtime) persistTerminal(l *link, reason string, code int64, at time.Time) {
	r.termMu.Lock()
	defer r.termMu.Unlock()
	r.mu.Lock()
	ok := r.termLink == l
	r.mu.Unlock()
	if ok {
		r.saveTerminal(l.appID, reason, code, at)
	}
}

// terminate 是发送、查询时腾讯说凭据不对（换过一次凭证还不行）、机器人被封禁或下线：l 还是当前连接时记成终态（要人处理，
// Reload 才清）、断开长连接；l 已经不是当前连接（重连过了）时这是旧连接迟到的结果，不记。
func (r *Runtime) terminate(l *link, reason string, code int64) {
	now := r.now()
	r.mu.Lock()
	mine := r.cur == l
	if mine {
		r.cur, r.termLink = nil, l
		r.status = qqbot.Status{State: qqbot.StateTerminal, Reason: reason, Since: now, SessionsRemaining: -1}
	}
	r.mu.Unlock()
	if !mine {
		r.d.Log.Info("QQ：旧连接上的凭据或机器人状态的错误，不记终态", "code", code)
		return
	}
	r.persistTerminal(l, reason, code, now)
	if l.stream != nil {
		l.stream.Stop()
	}
	r.d.Log.Warn("QQ：发送时腾讯回了凭据或机器人状态的错误，停止", "code", code)
}

// ───────────────────────── 入站去重 ─────────────────────────

// seen 在事务里记下收到了这条 @（按 d.id）；已经记过时返回假。
func seen(ctx context.Context, tx *sql.Tx, appID, msgID string, at time.Time) (bool, error) {
	res, err := tx.ExecContext(ctx, `INSERT INTO qq_inbox (app_id, msg_id, seen_at) VALUES (?, ?, ?) ON CONFLICT DO NOTHING`, appID, msgID, at.Unix())
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

// prune 清掉过期的去重记录、锚点（连同发送账本）、主动消息的发送账本、群确认码（保留 AnchorRetention，够排查用）。还在发出中的、
// 还占着通知（含结果待核的）的不删。
func (r *Runtime) prune(ctx context.Context) error {
	now := r.now()
	for _, p := range []struct {
		q  string
		at int64
	}{
		{`DELETE FROM qq_inbox WHERE seen_at < ?`, now.Add(-InboxRetention).Unix()},
		{`DELETE FROM qq_anchors WHERE created_at < ? AND NOT EXISTS
		    (SELECT 1 FROM qq_replies p WHERE p.anchor_id = qq_anchors.id AND p.status = 'sending')
		  AND NOT EXISTS (SELECT 1 FROM qq_replies p JOIN notify_deliveries d ON d.qq_reply_id = p.id
		    WHERE p.anchor_id = qq_anchors.id AND d.status = 'held')`, now.Add(-AnchorRetention).Unix()},
		{`DELETE FROM qq_replies WHERE anchor_id IS NULL AND status <> 'sending' AND updated_at < ?
		  AND NOT EXISTS (SELECT 1 FROM notify_deliveries d WHERE d.qq_reply_id = qq_replies.id AND d.status = 'held')`,
			now.Add(-AnchorRetention).Unix()},
		{`DELETE FROM qq_target_codes WHERE expires_at <= ?`, now.Unix()},
	} {
		if _, err := r.d.DB.ExecContext(ctx, p.q, p.at); err != nil {
			return err
		}
	}
	return nil
}

func (r *Runtime) janitorLoop(ctx context.Context) {
	t := time.NewTicker(janitorEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			r.safe("清理", func() {
				if err := r.prune(ctx); err != nil && ctx.Err() == nil {
					r.d.Log.Warn("QQ：清理出错", "err", err)
				}
			})
		}
	}
}

// errNotConfigured：机器人还没配置。
func errNotConfigured() error {
	return apperr.New(http.StatusConflict, "qq_not_configured", "未配置 QQ 机器人")
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }
