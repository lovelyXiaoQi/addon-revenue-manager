package api

import (
	"context"
	"net/http"
	"slices"
	"strings"

	"github.com/danielgtaylor/huma/v2"

	"arris/internal/notify"
)

// 接口组「通知」：通知的全局设置（安静时段、每日汇总）、渠道（飞书群机器人、QQ 机器人）的增删改和测试、
// 最近的通知和各渠道的送达情况、手动重发。全部要 settings.notify（特权节点，要双因素身份认证）。QQ 机器人本身（凭据、
// 目标群、状态）在 routes_notify_qq.go。
//
// QQ 渠道（type qq）：没有 Webhook 地址和签名密钥（机器人的凭据在 QQ 机器人的设置里）；机器人配置过、目标群已确认时才能建；
// 一个部署只有一个；通知先存着，在群里有人 @机器人 时的回复里带出（主动发送开着、目标群已授权时也主动发）。测试消息：主动发送
// 开着、能发（不在暂停、退避中）、目标群已授权时真发一条固定的测试消息（不带业务内容），别的时候回答能看出原因的代号。
//
// 渠道的 webhook 地址和签名密钥加密存库，任何响应里只有脱敏的样子（地址只留令牌的头尾几个字符，密钥只说有没有设）；
// 请求里的地址和密钥不进日志、审计和错误信息。修改渠道时地址、密钥不填（不传、null、空字符串）表示沿用原值，
// 去掉签名密钥用 remove_secret。设置和渠道改了马上生效。
//
// 新建渠道、删除渠道，以及真的改了接收地址、签名密钥、类别、启停的修改要身份确认（同 iam 里高危的管理操作）：
// 偷到的会话不能把通知改发到别处（会话过期之后还会一直漏）。检查在任何写入之前，没确认时回答 403 reauth_required、
// 什么都没改。只改名称、修改设置、测试消息、重发不要。
//
// 审计都由 internal/notify 写（对象、详情见那边的说明）：settings.notify_updated、settings.notify_channel_created、
// settings.notify_channel_updated、settings.notify_channel_deleted、settings.notify_channel_tested、settings.notify_resent。
//
// 通知的类别（渠道按它订阅）和种类都来自 internal/notify（notify.Categories()、kinds.go），取值是对外约定、只加不改。
// 类别：account、sync、period、payout、shares、review（作品审核）、listing、submission（上传审批）、announcement（平台公告）、
// mailbox（站内消息）、system、digest。上传审批的种类是 submission_pending、submission_approved、submission_returned、submission_sent。种类里作品审核的是 review_approved、review_rejected、review_system_offline，公告和站内消息的是
// announcement_new、mail_new，站内消息读取失败、恢复的是 mailbox_failed、mailbox_recovered（类别 system）。
const groupNotify = "通知"

func (s *Server) routesNotify(api huma.API) {
	manage := need("settings.notify")
	huma.Register(api, s.op(huma.Operation{
		Method: http.MethodGet, Path: "/api/notify/settings", Summary: "通知设置", Tags: []string{groupNotify},
		Description: "安静时段、每日汇总，以及设置页要列的全部通知类别和渠道种类。",
	}, manage), s.getNotifySettings)
	huma.Register(api, s.op(huma.Operation{
		Method: http.MethodPut, Path: "/api/notify/settings", Summary: "修改通知设置", Tags: []string{groupNotify},
		Description: "五项一起提交，马上生效。钟点都是北京时间 0–23；安静时段开着时开始和结束不能相同。" +
			"超出范围时 400 bad_quiet_hours、bad_digest_hour。",
	}, manage), s.putNotifySettings)
	huma.Register(api, s.op(huma.Operation{
		Method: http.MethodGet, Path: "/api/notify/channels", Summary: "通知渠道列表", Tags: []string{groupNotify},
		Description: "全部渠道（含停用的），按 id。凭据只有脱敏的样子。",
	}, manage), s.listNotifyChannels)
	huma.Register(api, s.op(huma.Operation{
		Method: http.MethodPost, Path: "/api/notify/channels", Summary: "新建通知渠道", Tags: []string{groupNotify},
		Description: "type 是 feishu（飞书群机器人）或 qq（QQ 机器人）。飞书：Webhook 地址只能是 https://open.feishu.cn 或 " +
			"https://open.larksuite.com 下的 /open-apis/bot/v2/hook/…，不能带端口、用户名密码、? 或 #；机器人开了签名校验就填签名密钥。" +
			"QQ：不填 webhook_url、secret；要先在 QQ 机器人里保存配置、确认目标群；一个部署只有一个（群里确认目标群时没有 QQ 渠道会" +
			"自动建一个，管理员删掉之后才需要这里手动建）。" +
			"不传 categories 是默认的那几类（GET /api/notify/settings 的 categories 里 default 为 true 的，不含打款提醒），" +
			"不传 is_active 是启用。启用的渠道会补发最近 24 小时里没有任何渠道收到的通知（QQ 渠道上先存着）。" +
			"要身份确认。错误：403 reauth_required；400 bad_type（种类不对，或 QQ 渠道带了地址、密钥）、bad_name、name_exists、" +
			"bad_categories、bad_webhook_url、bad_secret；409（QQ，按这个先后）qq_channel_exists、qq_not_configured、qq_target_unconfirmed。",
	}, manage), s.createNotifyChannel)
	huma.Register(api, s.op(huma.Operation{
		Method: http.MethodPatch, Path: "/api/notify/channels/{channel_id}", Summary: "修改通知渠道", Tags: []string{groupNotify},
		Description: "只改带了的项；webhook_url、secret 不传、null 或空字符串都是沿用原值，remove_secret 为 true 是去掉签名密钥。" +
			"什么都没变时不写审计。停用改启用、多订了类别时，补发最近 24 小时里没有任何渠道收到的通知。" +
			"带了新的 webhook_url 或 secret、remove_secret（设过签名密钥时）、categories 或 is_active 和现在的不一样时要身份确认；" +
			"只改名称不要。QQ 渠道不能带 webhook_url、secret、remove_secret（400 bad_type）。" +
			"错误：403 reauth_required；404 not_found；400 bad_type、bad_name、name_exists、bad_categories、bad_webhook_url、" +
			"bad_secret、invalid_input。",
	}, manage), s.updateNotifyChannel)
	huma.Register(api, s.op(huma.Operation{
		Method: http.MethodDelete, Path: "/api/notify/channels/{channel_id}", Summary: "删除通知渠道", Tags: []string{groupNotify},
		Description: "连同它的送达记录一起删掉（通知本身还在）。要身份确认（403 reauth_required）。",
	}, manage), s.deleteNotifyChannel)
	huma.Register(api, s.op(huma.Operation{
		Method: http.MethodPost, Path: "/api/notify/channels/{channel_id}/test", Summary: "发测试消息", Tags: []string{groupNotify},
		Description: "往这个渠道发一条测试消息（停用的也能测），等发完再回答：ok 为 true 是对方确认收到了；为 false 时 error 是原因，" +
			"code 是代号（bad_config、network、timeout、redirect、too_large、bad_response、http_status、rate_limited、sign_mismatch、" +
			"ip_not_allowed、keyword_mismatch、bad_request、rejected；QQ 渠道：主动发送开着而且能发、长连接在线、目标群已确认、这次运行" +
			"查到过授权结果而且已授权机器人主动发言（GET /api/notify/qq 的 grant 是 allowed）时真发一条固定的测试消息「通知渠道测试消息」，" +
			"结果照实回答（腾讯拒绝时 rejected，原因里有错误码；network、timeout、http_status、rate_limited 同上，主动消息每分钟最多 10 条）；" +
			"不真发时：主动发送关着、目标群未授权、长连接没连上、没有目标群是 passive_only（只在群里有人 @机器人 时回复）；还没查到目标群的" +
			"授权结果是 grant_unchecked（retryable）；主动发送暂停中（active.state 是 restricted）是 active_paused；退避中（backoff，" +
			"还没到 retry_at）是 active_backoff（retryable））。测试消息不落库，不受安静时段影响。最多等十几秒。",
	}, manage), s.testNotifyChannel)
	huma.Register(api, s.op(huma.Operation{
		Method: http.MethodGet, Path: "/api/notify/notifications", Summary: "最近的通知", Tags: []string{groupNotify},
		Description: "新的在前，带排好的文字、结构化的内容和各渠道的送达情况。next_before_id 不为 null 时还有更早的，把它作为下一页的 " +
			"before_id；total 是符合筛选条件的总条数（不看 before_id）。failed=true 只看有渠道发送失败或过期没发出去的" +
			"（和 channel_id 一起用时只看这个渠道的）；review=true 只看 QQ 渠道上有结果待核的送达记录的（同样可以和 channel_id 一起用）。" +
			"参数不对时 400 invalid_input、bad_category、bad_kind。",
	}, manage), s.listNotifications)
	huma.Register(api, s.op(huma.Operation{
		Method: http.MethodGet, Path: "/api/notify/pending", Summary: "排着的通知", Tags: []string{groupNotify},
		Description: "已经发现、还没建成通知的事（在「最近的通知」里还看不到），按种类合在一起，预计先发的在前：同一种通知 30 分钟内" +
			"只发一条（cooldown）、最早的那件要等 1 分钟合并（gather）、状态型的事要持续一阵才算数（confirm）、被驳回的作品在等原因" +
			"（reason）。带预计几点建成通知（send_at，对照每分钟一次，实际可能晚一点）、几点送到渠道（deliver_at，安静时段里推迟到" +
			"时段结束）和排好的文字（同「最近的通知」，不带金额）。只读。",
	}, manage), s.listPendingNotifications)
	huma.Register(api, s.op(huma.Operation{
		Method: http.MethodPost, Path: "/api/notify/notifications/{notification_id}/resend", Summary: "重发通知", Tags: []string{groupNotify},
		Description: "把这条通知在发送失败（failed）或过期没发出去（expired）的渠道上重新排队，马上发（不等安静时段）。" +
			"请求体可以带 channel_id 只重发那一个渠道，不带是全部这样的（停用的渠道不算）。只排队、不等发完，回答的是排队后的样子；" +
			"结果过一会儿再看。错误：404 not_found；409 channel_disabled、nothing_to_resend、kind_retired（到账未录入、到账已按结算单填入这两种已不再往外发）。",
	}, manage), s.resendNotification)
}

// ───────────────────────── 设置 ─────────────────────────

type notifyCategoryView struct {
	Key         string `json:"key" doc:"渠道订阅时用的键"`
	Label       string `json:"label"`
	Description string `json:"description"`
	Default     bool   `json:"default" doc:"新建渠道不指定类别时订不订它（打款提醒不订）；新建渠道的表单按它预先勾选"`
}

type notifyChannelTypeView struct {
	Type  string `json:"type"`
	Label string `json:"label"`
}

// notifySettingsView 是通知的全局设置，带上设置页要用的两张表。
type notifySettingsView struct {
	QuietEnabled  bool `json:"quiet_enabled" doc:"安静时段：这期间不往外发，攒到时段结束再发（手动重发、测试消息不受影响）"`
	QuietFromHour int  `json:"quiet_from_hour" doc:"安静时段从几点开始（北京时间，含）"`
	QuietToHour   int  `json:"quiet_to_hour" doc:"到几点结束（不含）；比开始早表示跨过午夜"`
	DigestEnabled bool `json:"digest_enabled" doc:"每日汇总：每天一条，列出提醒过、还没处理的事；没有就不发"`
	DigestHour    int  `json:"digest_hour" doc:"每天几点之后发每日汇总（北京时间）"`
	// LinksEnabled：服务配置了对外地址（ARRIS_PUBLIC_ORIGIN）时消息里带平台的链接。
	LinksEnabled bool                    `json:"links_enabled" doc:"消息里带不带平台的链接（服务配置了对外地址才带）"`
	Categories   []notifyCategoryView    `json:"categories" doc:"全部通知类别，按设置页里的顺序"`
	ChannelTypes []notifyChannelTypeView `json:"channel_types" doc:"能配置的渠道种类"`
}

func (s *Server) notifySettingsBody(st notify.Settings) *body[notifySettingsView] {
	v := notifySettingsView{QuietEnabled: st.QuietEnabled, QuietFromHour: st.QuietFromHour, QuietToHour: st.QuietToHour,
		DigestEnabled: st.DigestEnabled, DigestHour: st.DigestHour, LinksEnabled: s.deps.Config.PublicOrigin != ""}
	for _, c := range notify.Categories() {
		v.Categories = append(v.Categories, notifyCategoryView{Key: c.Key, Label: c.Label, Description: c.Description, Default: c.Default})
	}
	for _, t := range notify.ChannelTypes() {
		v.ChannelTypes = append(v.ChannelTypes, notifyChannelTypeView{Type: t.Type, Label: t.Label})
	}
	return respond(v)
}

func (s *Server) getNotifySettings(ctx context.Context, _ *struct{}) (*body[notifySettingsView], error) {
	st, err := s.deps.Notify.Settings(ctx)
	if err != nil {
		return nil, err
	}
	return s.notifySettingsBody(st), nil
}

type notifySettingsInput struct {
	Body struct {
		QuietEnabled  bool `json:"quiet_enabled"`
		QuietFromHour int  `json:"quiet_from_hour"`
		QuietToHour   int  `json:"quiet_to_hour"`
		DigestEnabled bool `json:"digest_enabled"`
		DigestHour    int  `json:"digest_hour"`
	}
}

func (s *Server) putNotifySettings(ctx context.Context, in *notifySettingsInput) (*body[notifySettingsView], error) {
	by := principalOf(ctx).UserID
	st := notify.Settings{QuietEnabled: in.Body.QuietEnabled, QuietFromHour: in.Body.QuietFromHour, QuietToHour: in.Body.QuietToHour,
		DigestEnabled: in.Body.DigestEnabled, DigestHour: in.Body.DigestHour}
	if err := s.deps.Notify.SaveSettings(ctx, st, &by); err != nil {
		return nil, err
	}
	return s.getNotifySettings(ctx, nil)
}

// ───────────────────────── 渠道 ─────────────────────────

// notifyChannelView 是一个通知渠道（web 端设置页用）。凭据只有脱敏的样子。
type notifyChannelView struct {
	ID          int64    `json:"id"`
	Type        string   `json:"type" enum:"feishu,qq" doc:"渠道种类：feishu（飞书群机器人）、qq（QQ 机器人）"`
	Name        string   `json:"name"`
	IsActive    bool     `json:"is_active" doc:"false = 停用：不发，已经排着的等它重新启用或过期"`
	Categories  []string `json:"categories" doc:"订了哪几类通知（类别的键，见 GET /api/notify/settings 的 categories）"`
	Webhook     string   `json:"webhook" doc:"脱敏的 Webhook 地址（令牌只留头尾几个字符）；没有配置或解不开时、QQ 渠道为空字符串"`
	SecretSet   bool     `json:"secret_set" doc:"设了签名密钥"`
	ConfigError string   `json:"config_error" doc:"保存的配置用不了的原因（例如服务器密钥换过、解不开了）；正常时为空字符串"`
	LastSentAt  *int64   `json:"last_sent_at" doc:"最近一次成功发出的时间"`
	LastError   string   `json:"last_error" doc:"比最近一次成功更晚的那次失败的原因；没有时为空字符串"`
	LastErrorAt *int64   `json:"last_error_at"`
	CreatedAt   int64    `json:"created_at"`
	UpdatedAt   int64    `json:"updated_at"`
}

func toNotifyChannelView(c notify.Channel) notifyChannelView {
	return notifyChannelView{ID: c.ID, Type: c.Type, Name: c.Name, IsActive: c.IsActive, Categories: c.Categories, Webhook: c.Webhook,
		SecretSet: c.SecretSet, ConfigError: c.ConfigError, LastSentAt: nonZero(c.LastSentAt), LastError: c.LastError,
		LastErrorAt: nonZero(c.LastErrorAt), CreatedAt: c.CreatedAt, UpdatedAt: c.UpdatedAt}
}

func (s *Server) listNotifyChannels(ctx context.Context, _ *struct{}) (*body[[]notifyChannelView], error) {
	list, err := s.deps.Notify.Channels(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]notifyChannelView, 0, len(list))
	for _, c := range list {
		out = append(out, toNotifyChannelView(c))
	}
	return respond(out), nil
}

// webhookURLInput、channelSecretInput 是渠道输入里的 Webhook 地址和签名密钥。长度上限取 internal/notify 检查用的常量
// （notify.MaxWebhookLen、notify.MaxSecretLen），接口说明和实际规则不各写一份数字。
type (
	webhookURLInput    string
	channelSecretInput string
)

func (webhookURLInput) TransformSchema(_ huma.Registry, s *huma.Schema) *huma.Schema {
	n := notify.MaxWebhookLen
	s.MaxLength = &n
	return s
}

func (channelSecretInput) TransformSchema(_ huma.Registry, s *huma.Schema) *huma.Schema {
	n := notify.MaxSecretLen
	s.MaxLength = &n
	return s
}

type createNotifyChannelInput struct {
	Body struct {
		Type       string             `json:"type" enum:"feishu,qq" doc:"渠道种类：feishu（飞书群机器人）、qq（QQ 机器人）"`
		Name       string             `json:"name" doc:"1–32 个字符、一行，不能和已有的重名"`
		IsActive   *bool              `json:"is_active,omitempty" nullable:"true" doc:"不传或 null 是启用"`
		Categories *[]string          `json:"categories,omitempty" nullable:"true" doc:"订哪几类通知；不传或 null 是默认的那几类（类别的 default 为 true 的，不含打款提醒）"`
		WebhookURL webhookURLInput    `json:"webhook_url,omitempty" doc:"飞书：群机器人的 Webhook 地址（必填）。QQ 渠道不填。不会出现在任何响应、日志和审计里"`
		Secret     channelSecretInput `json:"secret,omitempty" doc:"飞书：签名密钥（机器人开了签名校验时填），可见 ASCII 字符。QQ 渠道不填。不会出现在任何响应、日志和审计里"`
	}
}

func (s *Server) createNotifyChannel(ctx context.Context, in *createNotifyChannelInput) (*body[notifyChannelView], error) {
	if err := s.requireStepUp(ctx); err != nil {
		return nil, err
	}
	// QQ 渠道带了地址、密钥的由 notify 回答 400 bad_type；别的先看机器人配置过、目标群确认了没有。
	if in.Body.Type == notify.ChannelQQ && in.Body.WebhookURL == "" && in.Body.Secret == "" {
		if err := s.checkQQChannelReady(ctx); err != nil {
			return nil, err
		}
	}
	c, err := s.deps.Notify.CreateChannel(ctx, notify.ChannelInput{Type: in.Body.Type, Name: in.Body.Name, IsActive: in.Body.IsActive,
		Categories: in.Body.Categories, WebhookURL: string(in.Body.WebhookURL), Secret: string(in.Body.Secret)})
	if err != nil {
		return nil, err
	}
	return respond(toNotifyChannelView(*c)), nil
}

type notifyChannelIDInput struct {
	ChannelID int64 `path:"channel_id"`
}

type updateNotifyChannelInput struct {
	ChannelID int64 `path:"channel_id"`
	Body      struct {
		Name         *string             `json:"name,omitempty" nullable:"true" doc:"新名称；不传或 null 是不改"`
		IsActive     *bool               `json:"is_active,omitempty" nullable:"true" doc:"false 停用、true 启用；不传或 null 是不改"`
		Categories   *[]string           `json:"categories,omitempty" nullable:"true" doc:"订哪几类通知；不传或 null 是不改"`
		WebhookURL   *webhookURLInput    `json:"webhook_url,omitempty" nullable:"true" doc:"新的 Webhook 地址；不传、null、空字符串都是沿用原值"`
		Secret       *channelSecretInput `json:"secret,omitempty" nullable:"true" doc:"新的签名密钥，可见 ASCII 字符；不传、null、空字符串都是沿用原值"`
		RemoveSecret bool                `json:"remove_secret,omitempty" doc:"true：去掉签名密钥（机器人关了签名校验时）"`
	}
}

func deref[T ~string](p *T) string {
	if p == nil {
		return ""
	}
	return string(*p)
}

func (s *Server) updateNotifyChannel(ctx context.Context, in *updateNotifyChannelInput) (*body[notifyChannelView], error) {
	risky, err := s.channelPatchIsRisky(ctx, in)
	if err != nil {
		return nil, err
	}
	if risky {
		if err := s.requireStepUp(ctx); err != nil {
			return nil, err
		}
	}
	c, err := s.deps.Notify.UpdateChannel(ctx, in.ChannelID, notify.ChannelPatch{Name: in.Body.Name, IsActive: in.Body.IsActive,
		Categories: in.Body.Categories, WebhookURL: deref(in.Body.WebhookURL), Secret: deref(in.Body.Secret),
		RemoveSecret: in.Body.RemoveSecret})
	if err != nil {
		return nil, err
	}
	return respond(toNotifyChannelView(*c)), nil
}

// channelPatchIsRisky 判断这次修改是不是改到了"发给谁、发不发"：带了新的 Webhook 地址或签名密钥（库里的是密文，
// 这一层比不了新旧是否相同，带了就算）、要去掉已经设了的签名密钥、类别或启停和现在的不一样。只改名称不算。
// 渠道不存在时为假（随后 UpdateChannel 回答 404）。只读。
func (s *Server) channelPatchIsRisky(ctx context.Context, in *updateNotifyChannelInput) (bool, error) {
	if strings.TrimSpace(deref(in.Body.WebhookURL)) != "" || strings.TrimSpace(deref(in.Body.Secret)) != "" {
		return true, nil
	}
	if !in.Body.RemoveSecret && in.Body.IsActive == nil && in.Body.Categories == nil {
		return false, nil
	}
	list, err := s.deps.Notify.Channels(ctx)
	if err != nil {
		return false, err
	}
	i := slices.IndexFunc(list, func(c notify.Channel) bool { return c.ID == in.ChannelID })
	if i < 0 {
		return false, nil
	}
	cur := list[i]
	switch {
	case in.Body.RemoveSecret && (cur.SecretSet || cur.ConfigError != ""):
		return true, nil
	case in.Body.IsActive != nil && *in.Body.IsActive != cur.IsActive:
		return true, nil
	case in.Body.Categories != nil && !sameStringSet(*in.Body.Categories, cur.Categories):
		return true, nil
	}
	return false, nil
}

// sameStringSet 判断 a、b 去重之后是不是同一组字符串（不看顺序）。原样比较、不做规整：写法不同的一律算变了。
func sameStringSet(a, b []string) bool {
	norm := func(v []string) []string {
		out := slices.Clone(v)
		slices.Sort(out)
		return slices.Compact(out)
	}
	return slices.Equal(norm(a), norm(b))
}

// deleteNotifyChannel 成功时没有响应体（204）。要身份确认。
func (s *Server) deleteNotifyChannel(ctx context.Context, in *notifyChannelIDInput) (*struct{}, error) {
	if err := s.requireStepUp(ctx); err != nil {
		return nil, err
	}
	if err := s.deps.Notify.DeleteChannel(ctx, in.ChannelID); err != nil {
		return nil, err
	}
	return nil, nil
}

// notifyTestView 是一次测试发送的结果。
type notifyTestView struct {
	OK        bool   `json:"ok" doc:"对方确认收到了"`
	Code      string `json:"code" doc:"失败时的代号；成功时为空字符串"`
	Error     string `json:"error" doc:"失败时给人看的原因（说清怎么办）；成功时为空字符串"`
	Retryable bool   `json:"retryable" doc:"失败时：过一会儿再试可能就好了（网络、超时、限频）"`
}

func (s *Server) testNotifyChannel(ctx context.Context, in *notifyChannelIDInput) (*body[notifyTestView], error) {
	res, err := s.deps.Notify.TestChannel(ctx, in.ChannelID, principalOf(ctx).DisplayName)
	if err != nil {
		return nil, err
	}
	return respond(notifyTestView{OK: res.OK, Code: res.Code, Error: res.Error, Retryable: res.Retryable}), nil
}

// ───────────────────────── 通知和送达记录 ─────────────────────────

// notifyDeliveryView 是一条通知在一个渠道上的送达情况。
type notifyDeliveryView struct {
	ChannelID     int64  `json:"channel_id"`
	ChannelName   string `json:"channel_name"`
	ChannelType   string `json:"channel_type"`
	Status        string `json:"status" enum:"pending,sending,sent,failed,held,expired" doc:"pending 等着发（含等重试、安静时段推迟）；sending 正在发；sent 对方确认收到了；failed 不再自动重试（可以手动重发）；held 渠道现在发不出去、先存着等机会带出（QQ 渠道：等群里有人 @机器人；needs_review 为 true 时是结果待核）；expired 过期没发出去"`
	Attempts      int    `json:"attempts" doc:"发了几次（手动重发后从 0 算起）"`
	NextAttemptAt *int64 `json:"next_attempt_at" doc:"pending 时：什么时候发（或再试）"`
	LastAttemptAt *int64 `json:"last_attempt_at"`
	SentAt        *int64 `json:"sent_at"`
	ExpiresAt     int64  `json:"expires_at" doc:"过了这个时间还没发出去就不发了"`
	LastError     string `json:"last_error" doc:"最近一次失败的原因；没有时为空字符串"`
	Note          string `json:"note" doc:"现在的情况（安静时段推迟到几点、手动重发……）；没有时为空字符串"`
	Manual        bool   `json:"manual" doc:"有人手动重发、还没发出去（不等安静时段）"`
	NeedsReview   bool   `json:"needs_review" doc:"QQ 渠道：结果待核（回复发出去了却没拿到回执；不再自动带出、不过期），要人核实后处理（POST /api/notify/qq/reviews/{notification_id}）；别的渠道总是 false"`
	ProviderCode  *int64 `json:"provider_code" doc:"QQ 渠道：腾讯最近一次给的错误码；没有时为 null"`
	QQReplyID     *int64 `json:"qq_reply_id" doc:"QQ 渠道：带出它的（status 为 sent）或正占着它的（status 为 held）那条 QQ 回复的编号，同 note 里「在 QQ 回复 #N 中带出」的 N；没有时为 null"`
}

// notificationView 是一条通知：排好的文字（渠道发出去时还会加上品牌前缀）、结构化的内容、各渠道的送达情况。
type notificationView struct {
	ID         int64                `json:"id"`
	Kind       string               `json:"kind" doc:"通知的种类，如 account_expired、sync_failed、review_rejected、mail_new（全部取值见 internal/notify 的 kinds.go）"`
	Category   string               `json:"category" doc:"类别的键"`
	Audience   string               `json:"audience" doc:"发给谁：group = 团队群"`
	CreatedAt  int64                `json:"created_at"`
	Title      string               `json:"title"`
	Lines      []string             `json:"lines" doc:"正文，每件事一行"`
	Action     string               `json:"action" doc:"现在该做什么；没有时为空字符串"`
	Link       string               `json:"link" doc:"平台里对应页面的完整地址；没有配置对外地址时为空字符串"`
	Items      []notify.Item        `json:"items" doc:"结构化的内容：合并在这条里的每一件事（各种类用哪些字段见 internal/notify 的 content.go）"`
	Deliveries []notifyDeliveryView `json:"deliveries" doc:"各渠道的送达情况；发通知时没有任何渠道可发的为空数组"`
	// WaitingForChannel：没有任何渠道可发、还在 24 小时之内，这期间配上订这一类的渠道会补发过去。
	WaitingForChannel bool `json:"waiting_for_channel" doc:"发通知时没有渠道可发，24 小时之内配上（或启用）订这一类的渠道会补发过去"`
}

func toNotificationView(r notify.Record) notificationView {
	v := notificationView{ID: r.ID, Kind: r.Kind, Category: r.Category, Audience: r.Audience, CreatedAt: r.CreatedAt,
		Title: r.Message.Title, Lines: r.Message.Lines, Action: r.Message.Action, Link: r.Message.Link, Items: r.Items,
		Deliveries: make([]notifyDeliveryView, 0, len(r.Deliveries)), WaitingForChannel: r.WaitingForChannel}
	if v.Lines == nil {
		v.Lines = []string{}
	}
	if v.Items == nil {
		v.Items = []notify.Item{}
	}
	for _, d := range r.Deliveries {
		v.Deliveries = append(v.Deliveries, notifyDeliveryView{ChannelID: d.ChannelID, ChannelName: d.ChannelName,
			ChannelType: d.ChannelType, Status: d.Status, Attempts: d.Attempts, NextAttemptAt: nonZero(d.NextAttemptAt),
			LastAttemptAt: nonZero(d.LastAttemptAt), SentAt: nonZero(d.SentAt), ExpiresAt: d.ExpiresAt, LastError: d.LastError,
			Note: d.Note, Manual: d.Manual, NeedsReview: d.NeedsReview, ProviderCode: nonZero(d.ProviderCode), QQReplyID: nonZero(d.QQReplyID)})
	}
	return v
}

type notificationPageView struct {
	Items        []notificationView `json:"items"`
	NextBeforeID *int64             `json:"next_before_id" doc:"不为 null 时还有更早的，把它作为下一页的 before_id"`
	Total        int64              `json:"total" doc:"符合筛选条件的总条数（不看 before_id）"`
}

type listNotificationsInput struct {
	Limit     int    `query:"limit" doc:"每页条数，1–100，默认 20"`
	BeforeID  int64  `query:"before_id" doc:"只看 id 比它小的（翻页游标）"`
	Category  string `query:"category" maxLength:"32" doc:"只看这一类"`
	Kind      string `query:"kind" maxLength:"64" doc:"只看这一种"`
	ChannelID int64  `query:"channel_id" doc:"只看发往这个渠道的"`
	Failed    bool   `query:"failed" doc:"true：只看有渠道发送失败或过期没发出去的"`
	Review    bool   `query:"review" doc:"true：只看 QQ 渠道上有结果待核的送达记录的"`
}

func (s *Server) listNotifications(ctx context.Context, in *listNotificationsInput) (*body[notificationPageView], error) {
	page, err := s.deps.Notify.Notifications(ctx, notify.ListFilter{Limit: in.Limit, BeforeID: in.BeforeID, Category: in.Category,
		Kind: in.Kind, ChannelID: in.ChannelID, Failed: in.Failed, Review: in.Review})
	if err != nil {
		return nil, err
	}
	out := notificationPageView{Items: make([]notificationView, 0, len(page.Items)), NextBeforeID: page.NextBeforeID, Total: page.Total}
	for _, r := range page.Items {
		out.Items = append(out.Items, toNotificationView(r))
	}
	return respond(out), nil
}

type resendNotificationInput struct {
	NotificationID int64 `path:"notification_id"`
	Body           *struct {
		ChannelID int64 `json:"channel_id,omitempty" doc:"只重发这个渠道；不传或 0 是全部发送失败、过期的渠道"`
	}
}

func (s *Server) resendNotification(ctx context.Context, in *resendNotificationInput) (*body[notificationView], error) {
	var channelID int64
	if in.Body != nil {
		channelID = in.Body.ChannelID
	}
	r, err := s.deps.Notify.Resend(ctx, in.NotificationID, channelID)
	if err != nil {
		return nil, err
	}
	return respond(toNotificationView(*r)), nil
}

// ───────────────────────── 排着的通知 ─────────────────────────

// pendingNotificationView 是排着的同一种通知（notify.PendingGroup）。
type pendingNotificationView struct {
	Kind      string   `json:"kind" doc:"通知的种类"`
	Category  string   `json:"category" doc:"类别的键"`
	Count     int      `json:"count" doc:"攒着几件"`
	Waiting   string   `json:"waiting" enum:"confirm,reason,gather,cooldown" doc:"因为什么在等：confirm 要持续一阵才算数、reason 被驳回的在等取原因、gather 等一会儿合并同种的事、cooldown 同一种 30 分钟内只发一条"`
	Note      string   `json:"note" doc:"给人看的说明（因为什么、几点发、安静时段几点送到）"`
	SendAt    int64    `json:"send_at" doc:"预计什么时候建成通知（Unix 秒；对照每分钟一次，实际可能晚一点）"`
	DeliverAt int64    `json:"deliver_at" doc:"预计什么时候送到渠道：安静时段里推迟到时段结束，否则同 send_at"`
	Title     string   `json:"title" doc:"排好的标题（同「最近的通知」）"`
	Lines     []string `json:"lines" doc:"排好的正文，每件事一行（最多 20 行，其余说个数）"`
	Action    string   `json:"action" doc:"现在该做什么；没有时为空字符串"`
}

func (s *Server) listPendingNotifications(ctx context.Context, _ *struct{}) (*body[[]pendingNotificationView], error) {
	list, err := s.deps.Notify.Pending(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]pendingNotificationView, 0, len(list))
	for _, g := range list {
		lines := g.Message.Lines
		if lines == nil {
			lines = []string{}
		}
		out = append(out, pendingNotificationView{Kind: g.Kind, Category: g.Category, Count: g.Count, Waiting: g.Waiting,
			Note: g.Note, SendAt: g.SendAt, DeliverAt: g.DeliverAt, Title: g.Message.Title, Lines: lines, Action: g.Message.Action})
	}
	return respond(out), nil
}
