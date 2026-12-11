package notify

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"arris/internal/apperr"
	"arris/internal/bjtime"
	"arris/internal/brand"
	"arris/internal/db"
)

// ───────────────────────── 全局设置 ─────────────────────────

// Settings 是通知的全局设置（settings 表的 notify 键）。时间都是北京时间的整点。
type Settings struct {
	// QuietEnabled：安静时段里不往外发，攒到时段结束再发（手动重发、测试消息不受影响）。
	QuietEnabled  bool `json:"quiet_enabled"`
	QuietFromHour int  `json:"quiet_from_hour"` // 从几点开始（含）
	QuietToHour   int  `json:"quiet_to_hour"`   // 到几点结束（不含）；比开始早表示跨过午夜
	// DigestEnabled：每天 DigestHour 点之后发一次每日汇总（只在有提醒过、还没处理的事时才发）。
	DigestEnabled bool `json:"digest_enabled"`
	DigestHour    int  `json:"digest_hour"`
}

// DefaultSettings：夜里 23 点到早上 8 点安静；每天 10 点汇总。
func DefaultSettings() Settings {
	return Settings{QuietEnabled: true, QuietFromHour: 23, QuietToHour: 8, DigestEnabled: true, DigestHour: 10}
}

// Validate 检查各项的范围。错误代号：bad_quiet_hours、bad_digest_hour。
func (st Settings) Validate() error {
	switch {
	case st.QuietFromHour < 0 || st.QuietFromHour > 23 || st.QuietToHour < 0 || st.QuietToHour > 23:
		return apperr.BadRequest("bad_quiet_hours", "安静时段的开始、结束应为 0 到 23 点")
	case st.QuietEnabled && st.QuietFromHour == st.QuietToHour:
		return apperr.BadRequest("bad_quiet_hours", "安静时段的开始和结束不能是同一个钟点")
	case st.DigestHour < 0 || st.DigestHour > 23:
		return apperr.BadRequest("bad_digest_hour", "每日汇总的时间应为 0 到 23 点")
	}
	return nil
}

// InQuiet：now 在安静时段里（QQ 的运行时据此不在安静时段里主动带出存着的通知）。
func (st Settings) InQuiet(now time.Time) bool {
	_, in := st.quietUntil(now)
	return in
}

// quietUntil：now 在安静时段里时，返回这一段结束的时间。
func (st Settings) quietUntil(now time.Time) (time.Time, bool) {
	if !st.QuietEnabled || st.QuietFromHour == st.QuietToHour {
		return time.Time{}, false
	}
	bj := now.In(bjtime.Zone)
	h := bj.Hour()
	var in bool
	if st.QuietFromHour < st.QuietToHour {
		in = h >= st.QuietFromHour && h < st.QuietToHour
	} else {
		in = h >= st.QuietFromHour || h < st.QuietToHour
	}
	if !in {
		return time.Time{}, false
	}
	end := time.Date(bj.Year(), bj.Month(), bj.Day(), st.QuietToHour, 0, 0, 0, bjtime.Zone)
	if !end.After(bj) {
		end = end.AddDate(0, 0, 1)
	}
	return end, true
}

const (
	settingsKey     = "notify"
	watchSinceKey   = "notify.watch_since" // 开始比较作品列表的时间：在它之前就有的作品不算"新发现"
	digestDayKey    = "notify.digest_day"  // 最近一次发每日汇总（或者看过、没什么可汇总）的北京日期
	settingsMaxJSON = 4096
)

func getSetting(ctx context.Context, q db.Querier, key string) (string, bool, error) {
	var value string
	err := q.QueryRowContext(ctx, `SELECT value FROM settings WHERE key = ?`, key).Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	return value, err == nil, err
}

func putSetting(ctx context.Context, q db.Querier, key, value string, at int64, by *int64) error {
	var user sql.NullInt64
	if by != nil {
		user = sql.NullInt64{Int64: *by, Valid: true}
	}
	_, err := q.ExecContext(ctx,
		`INSERT INTO settings (key, value, updated_at, updated_by) VALUES (?, ?, ?, ?)
		 ON CONFLICT (key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at, updated_by = excluded.updated_by`,
		key, value, at, user)
	return err
}

func loadSettingsIn(ctx context.Context, q db.Querier) (Settings, error) {
	st := DefaultSettings()
	raw, ok, err := getSetting(ctx, q, settingsKey)
	if err != nil || !ok {
		return st, err
	}
	// 以默认值为底解码：以后新增的字段在旧数据里缺失时取默认值；坏了的按默认值。
	if len(raw) > settingsMaxJSON || json.Unmarshal([]byte(raw), &st) != nil || st.Validate() != nil {
		return DefaultSettings(), nil
	}
	return st, nil
}

// Settings 返回现在的全局设置（没设过时是默认值）。
func (s *Service) Settings(ctx context.Context) (Settings, error) { return loadSettingsIn(ctx, s.DB) }

// SaveSettings 保存全局设置，马上生效。审计动作 settings.notify_updated，详情是改了的项和新值；和现在的完全一样时
// 什么都不写、不记审计。by 是操作人（记在 settings.updated_by）。
func (s *Service) SaveSettings(ctx context.Context, st Settings, by *int64) error {
	if err := st.Validate(); err != nil {
		return err
	}
	raw, err := json.Marshal(st)
	if err != nil {
		return err
	}
	return db.Tx(ctx, s.DB, func(tx *sql.Tx) error {
		prev, err := loadSettingsIn(ctx, tx)
		if err != nil {
			return err
		}
		changes := map[string]any{}
		if prev.QuietEnabled != st.QuietEnabled {
			changes["quiet_enabled"] = st.QuietEnabled
		}
		if prev.QuietFromHour != st.QuietFromHour {
			changes["quiet_from_hour"] = st.QuietFromHour
		}
		if prev.QuietToHour != st.QuietToHour {
			changes["quiet_to_hour"] = st.QuietToHour
		}
		if prev.DigestEnabled != st.DigestEnabled {
			changes["digest_enabled"] = st.DigestEnabled
		}
		if prev.DigestHour != st.DigestHour {
			changes["digest_hour"] = st.DigestHour
		}
		if len(changes) == 0 {
			return nil
		}
		if err := putSetting(ctx, tx, settingsKey, string(raw), s.now().Unix(), by); err != nil {
			return err
		}
		return s.audit(ctx, tx, ActionSettings, "", changes)
	})
}

// ───────────────────────── 渠道 ─────────────────────────

// channelConfig 是渠道的凭据，整个 JSON 用服务器密钥加密后存在 notify_channels.config_enc。
type channelConfig struct {
	WebhookURL string `json:"webhook_url"`
	Secret     string `json:"secret,omitempty"`
}

type channelRow struct {
	id         int64
	typ        string
	name       string
	active     bool
	categories []string
	configEnc  sql.NullString
	createdAt  int64
	updatedAt  int64
}

const channelColumns = `id, type, name, is_active, categories, config_enc, created_at, updated_at`

func scanChannel(row interface{ Scan(...any) error }) (*channelRow, error) {
	var c channelRow
	var cats string
	if err := row.Scan(&c.id, &c.typ, &c.name, &c.active, &cats, &c.configEnc, &c.createdAt, &c.updatedAt); err != nil {
		return nil, err
	}
	var stored []string
	if json.Unmarshal([]byte(cats), &stored) != nil {
		stored = nil
	}
	c.categories = expandCategories(stored)
	return &c, nil
}

func (c *channelRow) subscribes(category string) bool { return slices.Contains(c.categories, category) }

// allCategoriesMark 是库里"订了全部类别"的写法（notify_channels.categories 存 ["*"]）：全部就是全部，以后新加的类别也收。
// 接口、审计里给的仍是展开后的清单。
const allCategoriesMark = "*"

// storedCategories 是渠道订的类别在库里的写法：订满了现在的全部类别时存 ["*"]（以后新加的也收），否则存具体的清单。
// 有人特意去掉一类、之后又加回来，加回来那一刻又是"全部"——以后新加的类别也会收到；不想收以后的，就留一类不勾。
func storedCategories(cats []string) string {
	if len(cats) == len(categories) {
		raw, _ := json.Marshal([]string{allCategoriesMark})
		return string(raw)
	}
	raw, _ := json.Marshal(cats)
	return string(raw)
}

// expandCategories 把库里的写法展开成现在的类别清单（按设置页里的顺序）：["*"] 是现在的全部；具体的清单里已经不存在的
// 类别（以后要是改了名、删了）不算，不收也不显示。
func expandCategories(stored []string) []string {
	if slices.Contains(stored, allCategoriesMark) {
		return allCategories()
	}
	out := []string{}
	for _, c := range categories {
		if slices.Contains(stored, c.Key) {
			out = append(out, c.Key)
		}
	}
	return out
}

// supports：这种渠道能不能发给这个收件人。飞书群机器人只能发到群里。
func channelSupports(typ, audience string) bool {
	return (typ == ChannelFeishu || typ == ChannelQQ) && audience == AudienceGroup
}

func errChannelNotFound() error { return apperr.NotFound("通知渠道") }

func loadChannel(ctx context.Context, q db.Querier, id int64) (*channelRow, error) {
	c, err := scanChannel(q.QueryRowContext(ctx, `SELECT `+channelColumns+` FROM notify_channels WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, errChannelNotFound()
	}
	return c, err
}

func (s *Service) sealConfig(cfg channelConfig) (string, error) {
	raw, err := json.Marshal(cfg)
	if err != nil {
		return "", err
	}
	return s.Box.Encrypt(raw, PurposeChannel)
}

func (s *Service) openConfig(token string) (*channelConfig, error) {
	raw, err := s.Box.Decrypt(token, PurposeChannel)
	if err != nil {
		return nil, err
	}
	var cfg channelConfig
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return nil, err
	}
	return &cfg, nil
}

// errNoConfig、errBadConfig 是渠道的凭据用不了时，发送失败的原因（也是渠道视图里的 ConfigError）。没有配置是
// 服务器密钥换过后被 reset-encrypted 清掉了。
func errNoConfig() *SendError {
	return &SendError{Code: "bad_config", Reason: "未配置 Webhook 地址"}
}

func errBadConfig() *SendError {
	return &SendError{Code: "bad_config", Reason: "渠道凭据无法用当前服务器密钥解密"}
}

// sender 按渠道保存的配置造一个 Sender。配置每次发送前都重新读、重新检查：改了设置马上生效，库里的地址被人改过
// 也发不到别处去。
func (s *Service) sender(ch *channelRow) (Sender, error) {
	if s.senderFor != nil {
		return s.senderFor(ch)
	}
	return s.configSender(ch)
}

// configSender 是 sender 的正式做法：解开保存的配置、检查，造出发往飞书的 Sender。
func (s *Service) configSender(ch *channelRow) (Sender, error) {
	if ch.typ == ChannelQQ {
		return qqSender{}, nil // 凭据在 qq_bot 表里，发送（被动回复、打开了的主动发送）都由 QQ 的运行时做
	}
	if !ch.configEnc.Valid {
		return nil, errNoConfig()
	}
	cfg, err := s.openConfig(ch.configEnc.String)
	if err != nil {
		return nil, errBadConfig()
	}
	switch ch.typ {
	case ChannelFeishu:
		canonical, token, err := parseFeishuWebhook(cfg.WebhookURL)
		if err != nil {
			return nil, &SendError{Code: "bad_config", Reason: "已保存的 Webhook 地址无效：" + err.Error()}
		}
		target := canonical
		if s.FeishuTestBase != "" {
			base, err := CheckTestBase(s.FeishuTestBase)
			if err != nil {
				return nil, &SendError{Code: "bad_config", Reason: "测试用飞书地址无效：" + err.Error()}
			}
			target = base + feishuHookPath + token
		}
		// 团队名称取库里此刻的值：每次发送前造一次 Sender，改了名称下一条就用新的。
		name, err := brand.Name(context.Background(), s.DB)
		if err != nil {
			return nil, err
		}
		return &feishuSender{token: token, secret: cfg.Secret, target: target, client: s.httpClient(), now: s.now, brand: name}, nil
	}
	return nil, &SendError{Code: "bad_config", Reason: "未知渠道种类"}
}

// Channel 是给界面看的渠道：凭据只有脱敏的样子。
type Channel struct {
	ID         int64
	Type       string
	Name       string
	IsActive   bool
	Categories []string
	// Webhook 是脱敏的地址（主机、路径照写，令牌只留头尾几个字符）；没有配置或解不开时为空。
	Webhook   string
	SecretSet bool
	// ConfigError 是保存的配置用不了的原因（没有配置、服务器密钥换过解不开）；正常时为空。
	ConfigError string
	// 最近的送达情况：上次成功发出的时间；比它晚的最近一次失败的原因和时间（没有时为空、0）。
	LastSentAt  int64
	LastError   string
	LastErrorAt int64
	CreatedAt   int64
	UpdatedAt   int64
}

func (s *Service) view(ctx context.Context, q db.Querier, c *channelRow) (*Channel, error) {
	v := &Channel{ID: c.id, Type: c.typ, Name: c.name, IsActive: c.active, Categories: c.categories, CreatedAt: c.createdAt,
		UpdatedAt: c.updatedAt}
	if v.Categories == nil {
		v.Categories = []string{}
	}
	switch {
	case c.typ == ChannelQQ:
		// QQ 渠道没有自己的凭据（机器人的凭据在 qq_bot 表里），机器人和目标群的状态看 QQ 的状态接口。
	case !c.configEnc.Valid:
		v.ConfigError = errNoConfig().Reason
	default:
		cfg, err := s.openConfig(c.configEnc.String)
		if err != nil {
			v.ConfigError = errBadConfig().Reason
			break
		}
		if canonical, _, err := parseFeishuWebhook(cfg.WebhookURL); err == nil {
			v.Webhook = maskFeishuWebhook(canonical)
		} else {
			v.ConfigError = "已保存的 Webhook 地址无效：" + err.Error()
		}
		v.SecretSet = cfg.Secret != ""
	}
	var lastSent sql.NullInt64
	if err := q.QueryRowContext(ctx, `SELECT MAX(sent_at) FROM notify_deliveries WHERE channel_id = ?`, c.id).Scan(&lastSent); err != nil {
		return nil, err
	}
	v.LastSentAt = lastSent.Int64
	var lastErr string
	var lastAt int64
	err := q.QueryRowContext(ctx,
		`SELECT last_error, last_attempt_at FROM notify_deliveries
		 WHERE channel_id = ? AND last_error IS NOT NULL AND last_attempt_at IS NOT NULL AND last_attempt_at >= ?
		 ORDER BY last_attempt_at DESC LIMIT 1`, c.id, v.LastSentAt).Scan(&lastErr, &lastAt)
	switch {
	case errors.Is(err, sql.ErrNoRows):
	case err != nil:
		return nil, err
	default:
		v.LastError, v.LastErrorAt = lastErr, lastAt
	}
	return v, nil
}

// Channels 按 id 返回全部渠道（含停用的）。
func (s *Service) Channels(ctx context.Context) ([]Channel, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT `+channelColumns+` FROM notify_channels ORDER BY id`)
	if err != nil {
		return nil, err
	}
	var list []*channelRow
	for rows.Next() {
		c, err := scanChannel(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		list = append(list, c)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()
	out := make([]Channel, 0, len(list))
	for _, c := range list {
		v, err := s.view(ctx, s.DB, c)
		if err != nil {
			return nil, err
		}
		out = append(out, *v)
	}
	return out, nil
}

// Channel 返回一个渠道；不存在时 404 not_found。
func (s *Service) Channel(ctx context.Context, id int64) (*Channel, error) {
	c, err := loadChannel(ctx, s.DB, id)
	if err != nil {
		return nil, err
	}
	return s.view(ctx, s.DB, c)
}

const maxChannelName = 32

func cleanChannelName(raw string) (string, error) {
	name := strings.TrimSpace(raw)
	if n := utf8.RuneCountInString(name); n < 1 || n > maxChannelName || strings.ContainsFunc(name, isControl) {
		return "", apperr.BadRequest("bad_name", "渠道名称应为 1–32 个字符、一行")
	}
	return name, nil
}

func isControl(r rune) bool { return r < 0x20 || r == 0x7f }

func cleanCategories(raw []string) ([]string, error) {
	seen := map[string]bool{}
	for _, c := range raw {
		if !ValidCategory(c) {
			return nil, apperr.BadRequest("bad_categories", "未知通知类别："+clean(c, 32))
		}
		seen[c] = true
	}
	if len(seen) == 0 {
		return nil, apperr.BadRequest("bad_categories", "至少选一类通知")
	}
	out := make([]string, 0, len(seen))
	for _, c := range categories { // 按设置页里的顺序存
		if seen[c.Key] {
			out = append(out, c.Key)
		}
	}
	return out, nil
}

func isUniqueViolation(err error) bool {
	return err != nil && strings.Contains(err.Error(), "UNIQUE constraint failed")
}

func errNameExists() error {
	return apperr.BadRequest("name_exists", "渠道名称已存在")
}

// ChannelInput 是新建渠道的参数。
type ChannelInput struct {
	Type       string
	Name       string
	IsActive   *bool     // nil = 启用
	Categories *[]string // nil = 默认的类别（DefaultCategories，不含打款提醒）
	WebhookURL string
	Secret     string // 签名密钥；空 = 不签名（群机器人没开签名校验时）
}

// CreateChannel 新建一个渠道，马上生效：启用的话，最近 24 小时里没有任何渠道收到的通知会补发到它上面。没有指定类别时
// 订 DefaultCategories（不含打款提醒）。
// 审计 settings.notify_channel_created（对象是渠道名称，详情里的地址是脱敏的、只说有没有签名密钥）。
// QQ 渠道（type qq）不填地址和密钥（机器人的凭据另存，见 qq.go），一个部署最多一个；补上的通知先存着。
// 错误：400 bad_type、bad_name、name_exists、bad_categories、bad_webhook_url、bad_secret；409 qq_channel_exists。
func (s *Service) CreateChannel(ctx context.Context, in ChannelInput) (*Channel, error) {
	if in.Type == ChannelQQ {
		return s.createQQChannel(ctx, in)
	}
	if in.Type != ChannelFeishu {
		return nil, apperr.BadRequest("bad_type", "渠道种类只能是 feishu 或 qq")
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
	canonical, _, err := parseFeishuWebhook(in.WebhookURL)
	if err != nil {
		return nil, err
	}
	cfg := channelConfig{WebhookURL: canonical}
	if strings.TrimSpace(in.Secret) != "" {
		if cfg.Secret, err = checkFeishuSecret(in.Secret); err != nil {
			return nil, err
		}
	}
	active := in.IsActive == nil || *in.IsActive
	sealed, err := s.sealConfig(cfg)
	if err != nil {
		return nil, err
	}
	rawCats := storedCategories(cats)
	now := s.now().Unix()
	var id int64
	err = db.Tx(ctx, s.DB, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx,
			`INSERT INTO notify_channels (type, name, is_active, categories, config_enc, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?)`,
			in.Type, name, active, rawCats, sealed, now, now)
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
			if err := attachOrphans(ctx, tx, id, in.Type, cats, now); err != nil {
				return err
			}
		}
		return s.audit(ctx, tx, ActionChannelCreated, name, map[string]any{"channel_id": id, "type": in.Type, "is_active": active,
			"categories": cats, "webhook": maskFeishuWebhook(canonical), "secret_set": cfg.Secret != ""})
	})
	if err != nil {
		return nil, err
	}
	s.wakeDispatcher()
	return s.Channel(ctx, id)
}

// ChannelPatch 是修改渠道的参数：指针为 nil、字符串为空的项不改（凭据"不填表示沿用原值"）。
type ChannelPatch struct {
	Name         *string
	IsActive     *bool
	Categories   *[]string
	WebhookURL   string // 空 = 沿用原来的地址
	Secret       string // 空 = 沿用原来的签名密钥
	RemoveSecret bool   // 去掉签名密钥（群机器人关了签名校验时）
}

// UpdateChannel 修改渠道，马上生效。只记真的变了的项：审计 settings.notify_channel_updated（对象是改名前的名称），
// 详情里换了地址只写新地址的脱敏样子，换了、去掉签名密钥只写 "changed" / "removed"；什么都没变就不写、不记审计。
// 停用改启用、或者多订了类别时，补发最近 24 小时里没有任何渠道收到的通知。
// 错误：404 not_found；400 bad_name、name_exists、bad_categories、bad_webhook_url、bad_secret、invalid_input。
func (s *Service) UpdateChannel(ctx context.Context, id int64, p ChannelPatch) (*Channel, error) {
	if p.RemoveSecret && strings.TrimSpace(p.Secret) != "" {
		return nil, apperr.BadRequest("invalid_input", "不能同时设置和去掉签名密钥")
	}
	var name string
	var err error
	if p.Name != nil {
		if name, err = cleanChannelName(*p.Name); err != nil {
			return nil, err
		}
	}
	var cats []string
	if p.Categories != nil {
		if cats, err = cleanCategories(*p.Categories); err != nil {
			return nil, err
		}
	}
	if strings.TrimSpace(p.WebhookURL) != "" || strings.TrimSpace(p.Secret) != "" || p.RemoveSecret {
		var typ string
		if err := s.DB.QueryRowContext(ctx, `SELECT type FROM notify_channels WHERE id = ?`, id).Scan(&typ); errors.Is(err, sql.ErrNoRows) {
			return nil, errChannelNotFound()
		} else if err != nil {
			return nil, err
		}
		if typ == ChannelQQ {
			return nil, apperr.BadRequest("bad_type", "QQ 渠道没有 Webhook 地址和签名密钥")
		}
	}
	var newURL, newSecret string
	if strings.TrimSpace(p.WebhookURL) != "" {
		if newURL, _, err = parseFeishuWebhook(p.WebhookURL); err != nil {
			return nil, err
		}
	}
	if strings.TrimSpace(p.Secret) != "" {
		if newSecret, err = checkFeishuSecret(p.Secret); err != nil {
			return nil, err
		}
	}
	now := s.now().Unix()
	changed := false
	err = db.Tx(ctx, s.DB, func(tx *sql.Tx) error {
		c, err := loadChannel(ctx, tx, id)
		if err != nil {
			return err
		}
		changes := map[string]any{"channel_id": id}
		next := *c
		if p.Name != nil && name != c.name {
			next.name, changes["name"] = name, name
		}
		if p.IsActive != nil && *p.IsActive != c.active {
			next.active, changes["is_active"] = *p.IsActive, *p.IsActive
		}
		if p.Categories != nil && !slices.Equal(cats, c.categories) {
			next.categories, changes["categories"] = cats, cats
		}
		if newURL != "" || newSecret != "" || p.RemoveSecret {
			// 原来的配置解不开（服务器密钥换过）或者被清掉了时，从空的配置算起：地址必须重新填。
			var cfg channelConfig
			if c.configEnc.Valid {
				if old, err := s.openConfig(c.configEnc.String); err == nil {
					cfg = *old
				}
			}
			before := cfg
			if newURL != "" {
				cfg.WebhookURL = newURL
			}
			switch {
			case p.RemoveSecret:
				cfg.Secret = ""
			case newSecret != "":
				cfg.Secret = newSecret
			}
			if cfg.WebhookURL == "" {
				return apperr.BadRequest("bad_webhook_url", "原 Webhook 地址无法解密，须同时填写地址")
			}
			if cfg != before {
				sealed, err := s.sealConfig(cfg)
				if err != nil {
					return err
				}
				next.configEnc = sql.NullString{String: sealed, Valid: true}
				if cfg.WebhookURL != before.WebhookURL {
					changes["webhook"] = maskFeishuWebhook(cfg.WebhookURL)
				}
				switch {
				case cfg.Secret == before.Secret:
				case cfg.Secret == "":
					changes["secret"] = "removed"
				default:
					changes["secret"] = "changed"
				}
			}
		}
		if len(changes) == 1 {
			return nil // 什么都没变
		}
		rawCats := storedCategories(next.categories)
		_, err = tx.ExecContext(ctx,
			`UPDATE notify_channels SET name = ?, is_active = ?, categories = ?, config_enc = ?, updated_at = ? WHERE id = ?`,
			next.name, next.active, rawCats, next.configEnc, now, id)
		if isUniqueViolation(err) {
			return errNameExists()
		}
		if err != nil {
			return err
		}
		widened := slices.ContainsFunc(next.categories, func(k string) bool { return !c.subscribes(k) })
		if next.active && (!c.active || widened) {
			if err := attachOrphans(ctx, tx, id, next.typ, next.categories, now); err != nil {
				return err
			}
		}
		changed = true
		return s.audit(ctx, tx, ActionChannelUpdated, c.name, changes)
	})
	if err != nil {
		return nil, err
	}
	if changed {
		s.wakeDispatcher()
	}
	return s.Channel(ctx, id)
}

// DeleteChannel 删除渠道和它的送达记录（通知本身留着）。审计 settings.notify_channel_deleted（对象是渠道名称）。
// 错误：404 not_found。
func (s *Service) DeleteChannel(ctx context.Context, id int64) error {
	return db.Tx(ctx, s.DB, func(tx *sql.Tx) error {
		c, err := loadChannel(ctx, tx, id)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM notify_channels WHERE id = ?`, id); err != nil {
			return err
		}
		return s.audit(ctx, tx, ActionChannelDeleted, c.name, map[string]any{"channel_id": id, "type": c.typ})
	})
}

// attachOrphans 给渠道补上最近 DeliveryTTL 里没有任何渠道收到的通知（发通知时还没有订了这一类的启用渠道），
// 只补这个渠道订了的类别、发得了的收件人；不再往外发的种类（spec.retired）不补。
func attachOrphans(ctx context.Context, tx *sql.Tx, channelID int64, typ string, cats []string, now int64) error {
	if len(cats) == 0 || !channelSupports(typ, AudienceGroup) {
		return nil
	}
	retired := retiredKinds()
	notRetired := ""
	if len(retired) > 0 {
		notRetired = ` AND n.kind NOT IN (` + placeholders(len(retired)) + `)`
	}
	if typ == ChannelQQ {
		// QQ：先存着（有效期从通知产生起 QQHeldTTL），QQ 机器人自己的问题不补给它。
		args := []any{channelID, noteQQHeld, int64(QQHeldTTL / time.Second), now - int64(DeliveryTTL/time.Second), AudienceGroup,
			KindQQDown, KindQQRecovered}
		for _, c := range cats {
			args = append(args, c)
		}
		for _, k := range retired {
			args = append(args, k)
		}
		_, err := tx.ExecContext(ctx,
			`INSERT INTO notify_deliveries (notification_id, channel_id, status, note, expires_at)
			 SELECT n.id, ?, 'held', ?, n.created_at + ? FROM notifications n
			 WHERE n.created_at > ? AND n.audience = ? AND n.kind NOT IN (?, ?) AND n.category IN (`+placeholders(len(cats))+`)`+notRetired+`
			   AND NOT EXISTS (SELECT 1 FROM notify_deliveries d WHERE d.notification_id = n.id)`, args...)
		return err
	}
	args := []any{channelID, now, int64(DeliveryTTL / time.Second), now - int64(DeliveryTTL/time.Second), AudienceGroup}
	for _, c := range cats {
		args = append(args, c)
	}
	for _, k := range retired {
		args = append(args, k)
	}
	_, err := tx.ExecContext(ctx,
		`INSERT INTO notify_deliveries (notification_id, channel_id, status, next_attempt_at, expires_at)
		 SELECT n.id, ?, 'pending', ?, n.created_at + ? FROM notifications n
		 WHERE n.created_at > ? AND n.audience = ? AND n.category IN (`+placeholders(len(cats))+`)`+notRetired+`
		   AND NOT EXISTS (SELECT 1 FROM notify_deliveries d WHERE d.notification_id = n.id)`, args...)
	return err
}

func placeholders(n int) string { return strings.TrimSuffix(strings.Repeat("?,", n), ",") }

// TestResult 是一次测试发送的结果。
type TestResult struct {
	OK        bool
	Code      string // 失败时：SendError.Code
	Error     string // 失败时：给人看的原因（同送达记录的 last_error）
	Retryable bool   // 失败时：过一会儿再试可能就好了（测试消息本身不会自动重试）
}

// TestChannel 往渠道发一条测试消息（停用的渠道也能测），等它发完，把结果原样回答：成功，或者失败的原因。
// 测试消息不落库，不受安静时段影响。sender 是操作人的名字（写进消息里）。
// 审计 settings.notify_channel_tested（对象是渠道名称，详情是结果）。错误：404 not_found。
func (s *Service) TestChannel(ctx context.Context, id int64, sender string) (TestResult, error) {
	c, err := loadChannel(ctx, s.DB, id)
	if err != nil {
		return TestResult{}, err
	}
	var sendErr error
	sctx, cancel := context.WithTimeout(ctx, s.sendTimeout()+5*time.Second)
	switch snd, err := s.sender(c); {
	case c.typ == ChannelQQ:
		// QQ：主动发送开着、目标群已授权时由运行时真发一条固定的测试消息（QQTest）；别的时候回答"只能被动"（passive_only）。
		sendErr = errQQPassiveOnly()
		if s.QQTest != nil {
			sendErr = s.QQTest(sctx)
		}
	case err != nil:
		sendErr = err
	default:
		sendErr = snd.Send(sctx, testMessage(c.name, sender, s.PublicOrigin), AudienceGroup)
	}
	cancel()
	res := TestResult{OK: sendErr == nil}
	detail := map[string]any{"channel_id": id, "ok": res.OK}
	if sendErr != nil {
		se := asSendError(sendErr)
		res.Code, res.Error, res.Retryable = se.Code, se.Reason, se.Retry
		detail["code"], detail["error"] = se.Code, res.Error
	}
	if err := s.audit(context.WithoutCancel(ctx), s.DB, ActionChannelTested, c.name, detail); err != nil {
		return TestResult{}, err
	}
	return res, nil
}

// ───────────────────────── 通知和送达记录 ─────────────────────────

// Delivery 是一条通知在一个渠道上的送达情况。
type Delivery struct {
	ChannelID     int64
	ChannelName   string
	ChannelType   string
	Status        string // pending / sending / sent / failed / held / expired（见 notify_deliveries 的说明）
	Attempts      int
	NextAttemptAt int64 // pending 时：什么时候发（或再试）
	LastAttemptAt int64
	SentAt        int64
	ExpiresAt     int64
	LastError     string
	Note          string
	Manual        bool
	// QQ 渠道：NeedsReview 为真是结果待核（回复发出去了却没拿到回执），要人核实（ResolveQQReview）；QQReplyID 是带出它的
	// （或正占着它的）那条 QQ 回复；ProviderCode 是腾讯最近一次给的错误码（0 = 没有）。
	NeedsReview  bool
	QQReplyID    int64
	ProviderCode int64
}

// Record 是一条通知连同它排好的样子、各渠道的送达情况。
type Record struct {
	Notification
	Message    Message
	Deliveries []Delivery
	// WaitingForChannel：发通知时没有任何渠道可发，而且还在 DeliveryTTL 之内——这期间配上（或启用）订了这一类的渠道，
	// 会补发过去。
	WaitingForChannel bool
}

// ListFilter 是通知列表的筛选和翻页条件，各条件同时满足。
type ListFilter struct {
	Limit     int    // 每页条数，1–100；0 = 20
	BeforeID  int64  // 只看 id 比它小的（翻页游标）；0 = 从最新的开始
	Category  string // 类别；空 = 不筛
	Kind      string // 种类；空 = 不筛
	ChannelID int64  // 只看发往这个渠道的；0 = 不筛
	Failed    bool   // 只看有渠道发送失败（failed）或过期没发出去（expired）的；和 ChannelID 一起用时只看这个渠道的
	Review    bool   // 只看有结果待核的送达记录（QQ，needs_review）的；和 ChannelID 一起用时只看这个渠道的
}

// Page 是一页通知。NextBeforeID 不为 nil 时还有更早的，把它作为下一页的 BeforeID；Total 是符合条件的总条数（不看 BeforeID）。
type Page struct {
	Items        []Record
	NextBeforeID *int64
	Total        int64
}

const (
	defaultPageSize = 20
	maxPageSize     = 100
)

// Notifications 按 id 从新到旧返回一页通知。参数不对时 400 invalid_input、bad_category、bad_kind。
func (s *Service) Notifications(ctx context.Context, f ListFilter) (*Page, error) {
	limit := f.Limit
	if limit == 0 {
		limit = defaultPageSize
	}
	if limit < 1 || limit > maxPageSize {
		return nil, apperr.BadRequest("invalid_input", "每页条数应在 1–100 之间")
	}
	if f.BeforeID < 0 || f.ChannelID < 0 {
		return nil, apperr.BadRequest("invalid_input", "翻页位置、渠道不能是负数")
	}
	if f.Category != "" && !ValidCategory(f.Category) {
		return nil, apperr.BadRequest("bad_category", "未知通知类别")
	}
	if _, ok := specs[f.Kind]; f.Kind != "" && !ok {
		return nil, apperr.BadRequest("bad_kind", "未知通知种类")
	}
	var where []string
	var args []any
	if f.Category != "" {
		where, args = append(where, "n.category = ?"), append(args, f.Category)
	}
	if f.Kind != "" {
		where, args = append(where, "n.kind = ?"), append(args, f.Kind)
	}
	switch {
	case f.ChannelID != 0 && f.Failed:
		where = append(where, "EXISTS (SELECT 1 FROM notify_deliveries d WHERE d.notification_id = n.id AND d.channel_id = ? AND d.status IN ('failed', 'expired'))")
		args = append(args, f.ChannelID)
	case f.ChannelID != 0:
		where = append(where, "EXISTS (SELECT 1 FROM notify_deliveries d WHERE d.notification_id = n.id AND d.channel_id = ?)")
		args = append(args, f.ChannelID)
	case f.Failed:
		where = append(where, "EXISTS (SELECT 1 FROM notify_deliveries d WHERE d.notification_id = n.id AND d.status IN ('failed', 'expired'))")
	}
	if f.Review {
		where = append(where, "EXISTS (SELECT 1 FROM notify_deliveries d WHERE d.notification_id = n.id AND d.needs_review = 1 AND d.status = 'held'"+
			" AND (? = 0 OR d.channel_id = ?))")
		args = append(args, f.ChannelID, f.ChannelID)
	}
	cond := ""
	if len(where) > 0 {
		cond = " WHERE " + strings.Join(where, " AND ")
	}
	page := &Page{Items: []Record{}}
	err := db.ReadTx(ctx, s.DB, func(tx *sql.Tx) error {
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM notifications n`+cond, args...).Scan(&page.Total); err != nil {
			return err
		}
		q, qargs := `SELECT n.id, n.kind, n.category, n.audience, n.payload, n.created_at FROM notifications n`+cond, args
		if f.BeforeID != 0 {
			if cond == "" {
				q += " WHERE n.id < ?"
			} else {
				q += " AND n.id < ?"
			}
			qargs = append(append([]any(nil), qargs...), f.BeforeID)
		}
		q += " ORDER BY n.id DESC LIMIT ?"
		qargs = append(qargs, limit+1)
		list, err := s.loadNotifications(ctx, tx, q, qargs...)
		if err != nil {
			return err
		}
		if len(list) > limit {
			list = list[:limit]
			next := list[limit-1].ID
			page.NextBeforeID = &next
		}
		page.Items, err = s.records(ctx, tx, list)
		return err
	})
	if err != nil {
		return nil, err
	}
	return page, nil
}

func (s *Service) loadNotifications(ctx context.Context, q db.Querier, query string, args ...any) ([]Notification, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Notification
	for rows.Next() {
		var n Notification
		var payload string
		if err := rows.Scan(&n.ID, &n.Kind, &n.Category, &n.Audience, &payload, &n.CreatedAt); err != nil {
			return nil, err
		}
		if n.Items, err = decodePayload(payload); err != nil {
			return nil, fmt.Errorf("通知 %d 的内容格式不对: %w", n.ID, err)
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

// records 给一批通知配上排好的样子和各渠道的送达情况。
func (s *Service) records(ctx context.Context, q db.Querier, list []Notification) ([]Record, error) {
	out := make([]Record, 0, len(list))
	if len(list) == 0 {
		return out, nil
	}
	index := map[int64]int{}
	args := make([]any, 0, len(list))
	for i, n := range list {
		index[n.ID] = i
		args = append(args, n.ID)
		out = append(out, Record{Notification: n, Message: Render(n, s.PublicOrigin), Deliveries: []Delivery{}})
	}
	rows, err := q.QueryContext(ctx,
		`SELECT d.notification_id, d.channel_id, c.name, c.type, d.status, d.attempts, COALESCE(d.next_attempt_at, 0),
		        COALESCE(d.last_attempt_at, 0), COALESCE(d.sent_at, 0), d.expires_at, COALESCE(d.last_error, ''),
		        COALESCE(d.note, ''), d.manual, d.needs_review, COALESCE(d.qq_reply_id, 0), COALESCE(d.provider_code, 0)
		 FROM notify_deliveries d JOIN notify_channels c ON c.id = d.channel_id
		 WHERE d.notification_id IN (`+placeholders(len(args))+`) ORDER BY d.notification_id, d.channel_id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var nid int64
		var d Delivery
		if err := rows.Scan(&nid, &d.ChannelID, &d.ChannelName, &d.ChannelType, &d.Status, &d.Attempts, &d.NextAttemptAt,
			&d.LastAttemptAt, &d.SentAt, &d.ExpiresAt, &d.LastError, &d.Note, &d.Manual, &d.NeedsReview, &d.QQReplyID,
			&d.ProviderCode); err != nil {
			return nil, err
		}
		if i, ok := index[nid]; ok {
			out[i].Deliveries = append(out[i].Deliveries, d)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	cutoff := s.now().Add(-DeliveryTTL).Unix()
	for i := range out {
		out[i].WaitingForChannel = len(out[i].Deliveries) == 0 && out[i].CreatedAt > cutoff
	}
	return out, nil
}

// Record 返回一条通知（连同送达情况）；不存在时 404 not_found。
func (s *Service) Record(ctx context.Context, id int64) (*Record, error) {
	list, err := s.loadNotifications(ctx, s.DB,
		`SELECT n.id, n.kind, n.category, n.audience, n.payload, n.created_at FROM notifications n WHERE n.id = ?`, id)
	if err != nil {
		return nil, err
	}
	if len(list) == 0 {
		return nil, apperr.NotFound("通知")
	}
	recs, err := s.records(ctx, s.DB, list)
	if err != nil {
		return nil, err
	}
	return &recs[0], nil
}

// Resend 把一条通知在发送失败（failed）或过期没发出去（expired）的渠道上重新排进队列：马上发（不等安静时段），
// 重新算自动重试的次数和过期时间。channelID 为 0 时是全部这样的渠道（停用的渠道不算），否则只是这一个。
// 只排队、不等发完：结果看送达记录。审计 settings.notify_resent（对象是通知编号，详情带重发的渠道）。
// 错误：404 not_found（通知不存在；指定的渠道上没有这条通知）；409 channel_disabled（渠道停用了）；
// 409 nothing_to_resend（没有发送失败的渠道可重发）；409 kind_retired（这种通知已不再往外发，见 spec.retired）。
func (s *Service) Resend(ctx context.Context, notificationID, channelID int64) (*Record, error) {
	now := s.now().Unix()
	err := db.Tx(ctx, s.DB, func(tx *sql.Tx) error {
		var kind string
		err := tx.QueryRowContext(ctx, `SELECT kind FROM notifications WHERE id = ?`, notificationID).Scan(&kind)
		if errors.Is(err, sql.ErrNoRows) {
			return apperr.NotFound("通知")
		}
		if err != nil {
			return err
		}
		if Retired(kind) {
			return apperr.New(http.StatusConflict, "kind_retired", "这种通知已不再发送")
		}
		query := `SELECT d.channel_id, d.status, c.is_active, c.type FROM notify_deliveries d JOIN notify_channels c ON c.id = d.channel_id
		          WHERE d.notification_id = ?`
		args := []any{notificationID}
		if channelID != 0 {
			query += ` AND d.channel_id = ?`
			args = append(args, channelID)
		}
		rows, err := tx.QueryContext(ctx, query+` ORDER BY d.channel_id`, args...)
		if err != nil {
			return err
		}
		type target struct {
			id     int64
			status string
			active bool
			typ    string
		}
		var found []target
		for rows.Next() {
			var t target
			if err := rows.Scan(&t.id, &t.status, &t.active, &t.typ); err != nil {
				rows.Close()
				return err
			}
			found = append(found, t)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()
		if channelID != 0 && len(found) == 0 {
			return apperr.NotFound("这条通知在这个渠道上的送达记录")
		}
		var ids []int64
		qq := map[int64]bool{}
		for _, t := range found {
			if t.status != "failed" && t.status != "expired" {
				continue
			}
			if !t.active {
				if channelID != 0 {
					return apperr.New(http.StatusConflict, "channel_disabled", "渠道已停用")
				}
				continue
			}
			ids = append(ids, t.id)
			qq[t.id] = t.typ == ChannelQQ
		}
		if len(ids) == 0 {
			return apperr.New(http.StatusConflict, "nothing_to_resend", "没有发送失败或过期的渠道")
		}
		for _, id := range ids {
			if qq[id] {
				// QQ 只能被动：重发是重新存着，等下一次有人 @机器人 时带出。
				if _, err := tx.ExecContext(ctx,
					`UPDATE notify_deliveries SET status = 'held', attempts = 0, next_attempt_at = NULL, expires_at = ?, manual = 1,
					        qq_reply_id = NULL, needs_review = 0, note = '手动重发，等待群内 @机器人 时带出'
					 WHERE notification_id = ? AND channel_id = ?`,
					now+int64(QQHeldTTL/time.Second), notificationID, id); err != nil {
					return err
				}
				continue
			}
			if _, err := tx.ExecContext(ctx,
				`UPDATE notify_deliveries SET status = 'pending', attempts = 0, next_attempt_at = ?, expires_at = ?, manual = 1,
				        note = '手动重发' WHERE notification_id = ? AND channel_id = ?`,
				now, now+int64(DeliveryTTL/time.Second), notificationID, id); err != nil {
				return err
			}
		}
		return s.audit(ctx, tx, ActionResent, strconv.FormatInt(notificationID, 10),
			map[string]any{"notification_id": notificationID, "kind": kind, "channel_ids": ids})
	})
	if err != nil {
		return nil, err
	}
	s.wakeDispatcher()
	return s.Record(ctx, notificationID)
}

// HeldFor 返回渠道 channelID 上先存着（held）、还没过期的通知，旧的在前，最多 limit 条。给以后的 QQ 渠道用：
// 主动消息发不出去的先存着，等有人 @机器人 时在被动回复里带出，带出后调 MarkDelivered。
func (s *Service) HeldFor(ctx context.Context, channelID int64, limit int) ([]Notification, error) {
	if limit < 1 || limit > maxPageSize {
		limit = defaultPageSize
	}
	return s.loadNotifications(ctx, s.DB,
		`SELECT n.id, n.kind, n.category, n.audience, n.payload, n.created_at
		 FROM notify_deliveries d JOIN notifications n ON n.id = d.notification_id
		 WHERE d.channel_id = ? AND d.status = 'held' AND d.expires_at > ?
		 ORDER BY n.id LIMIT ?`, channelID, s.now().Unix(), limit)
}

// MarkDelivered 把渠道 channelID 上这些先存着（held）的通知记成已送达（被带出去了）。
func (s *Service) MarkDelivered(ctx context.Context, channelID int64, notificationIDs []int64) error {
	now := s.now().Unix()
	return db.Tx(ctx, s.DB, func(tx *sql.Tx) error {
		for _, id := range notificationIDs {
			if _, err := tx.ExecContext(ctx,
				`UPDATE notify_deliveries SET status = 'sent', sent_at = ?, note = '已在回复中带出'
				 WHERE notification_id = ? AND channel_id = ? AND status = 'held'`, now, id, channelID); err != nil {
				return err
			}
		}
		return nil
	})
}

// PruneStats 是一次清理删掉了多少。
type PruneStats struct {
	Notifications int64
	MailSeen      int64 // 看到过的站内消息的记录
	NewsSeen      int64 // 看到过的首页新闻的记录
}

// Prune 删掉 Retention 之前的通知（连同送达记录），和 SeenRetention 没在列表里看到过的站内消息、首页新闻的记录。
// 由 serve 的定期清理调用。
func (s *Service) Prune(ctx context.Context) (PruneStats, error) {
	var st PruneStats
	now := s.now()
	for _, p := range []struct {
		query string
		at    int64
		n     *int64
	}{
		{`DELETE FROM notifications WHERE created_at < ?`, now.Add(-Retention).Unix(), &st.Notifications},
		{`DELETE FROM notify_mail_seen WHERE last_seen_at < ?`, now.Add(-SeenRetention).Unix(), &st.MailSeen},
		{`DELETE FROM notify_news_seen WHERE last_seen_at < ?`, now.Add(-SeenRetention).Unix(), &st.NewsSeen},
	} {
		res, err := s.DB.ExecContext(ctx, p.query, p.at)
		if err != nil {
			return st, err
		}
		if *p.n, err = res.RowsAffected(); err != nil {
			return st, err
		}
	}
	return st, nil
}
