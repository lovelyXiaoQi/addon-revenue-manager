package api

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"arris/internal/accounts"
)

// 测试用的飞书凭据。都是编造的；它们绝不能出现在响应、审计和日志里（见 TestNotifySecretsNeverLeak）。
const (
	notifyToken   = "a1b2c3d4-0000-4e5f-8a9b-feedfacecafe"
	notifySecret  = "SeCrEt-Lantern-4471"
	notifySecret2 = "Other-Harbor-Secret-9902"
	notifyHook    = "https://open.feishu.cn/open-apis/bot/v2/hook/" + notifyToken
	notifyMasked  = "https://open.feishu.cn/open-apis/bot/v2/hook/a1b2…cafe"
)

func newChannelBody(name string) map[string]any {
	return map[string]any{"type": "feishu", "name": name, "webhook_url": notifyHook, "secret": notifySecret}
}

// createChannel 通过接口新建一个渠道，返回它的视图。
func (e *adminEnv) createChannel(name string) notifyChannelView {
	e.t.Helper()
	var v notifyChannelView
	e.c.post("/api/notify/channels", newChannelBody(name)).wantStatus(http.StatusOK).decode(&v)
	return v
}

func channelPath(id int64, rest ...string) string {
	return "/api/notify/channels/" + itoa(id) + strings.Join(rest, "")
}

// 设置：默认值和设置页要的两张表；五项一起改，只记改了的；一样的不写；范围不对说清是哪一项。
func TestNotifySettingsAPI(t *testing.T) {
	e := newAdminEnv(t)
	r := e.c.get("/api/notify/settings").wantStatus(http.StatusOK)
	wantKeys(t, "通知设置", r.body, "quiet_enabled", "quiet_from_hour", "quiet_to_hour", "digest_enabled", "digest_hour", "links_enabled",
		"categories", "channel_types")
	var v notifySettingsView
	r.decode(&v)
	if !v.QuietEnabled || v.QuietFromHour != 23 || v.QuietToHour != 8 || !v.DigestEnabled || v.DigestHour != 10 || v.LinksEnabled ||
		len(v.Categories) != 12 || v.Categories[0].Key != "account" || v.Categories[0].Label == "" || len(v.ChannelTypes) != 2 ||
		v.ChannelTypes[0].Type != "feishu" || v.ChannelTypes[1] != (notifyChannelTypeView{Type: "qq", Label: "QQ 机器人"}) {
		t.Fatalf("默认：%+v", v)
	}
	// 类别带着"新建渠道时默认订不订"：只有打款提醒不订。
	for _, c := range v.Categories {
		if c.Default != (c.Key != "payout") {
			t.Fatalf("类别 %s 的 default = %v", c.Key, c.Default)
		}
	}
	if !strings.Contains(string(r.body), `"default":false`) {
		t.Fatalf("类别里应有 default 字段：%s", r.body)
	}
	body := map[string]any{"quiet_enabled": true, "quiet_from_hour": 22, "quiet_to_hour": 7, "digest_enabled": false, "digest_hour": 9}
	e.c.do(http.MethodPut, "/api/notify/settings", body).wantStatus(http.StatusOK).decode(&v)
	if v.QuietFromHour != 22 || v.QuietToHour != 7 || v.DigestEnabled || v.DigestHour != 9 {
		t.Fatalf("改后：%+v", v)
	}
	e.wantAudit(e.admin, "settings.notify_updated", "", `{"digest_enabled":false,"digest_hour":9,"quiet_from_hour":22,"quiet_to_hour":7}`)
	e.c.do(http.MethodPut, "/api/notify/settings", body).wantStatus(http.StatusOK)
	if n := e.auditCount("settings.notify_updated"); n != 1 {
		t.Fatalf("一样的不写审计：%d", n)
	}
	body["quiet_from_hour"] = 24
	e.c.do(http.MethodPut, "/api/notify/settings", body).wantError(http.StatusBadRequest, "bad_quiet_hours")
	body["quiet_from_hour"], body["digest_hour"] = 22, -1
	e.c.do(http.MethodPut, "/api/notify/settings", body).wantError(http.StatusBadRequest, "bad_digest_hour")
	delete(body, "digest_hour")
	if d := e.c.do(http.MethodPut, "/api/notify/settings", body).wantError(http.StatusBadRequest, "invalid_input"); !strings.Contains(d.Detail,
		"每日汇总的时间（body.digest_hour）") {
		t.Fatalf("缺了哪一项：%s", d.Detail)
	}
}

// 渠道：新建、列表、修改、删除。凭据只给脱敏的样子；不填沿用原值；去掉签名密钥；只记真的变了的；审计里是脱敏的。
func TestNotifyChannelsAPI(t *testing.T) {
	e := newAdminEnv(t)
	if r := e.c.get("/api/notify/channels").wantStatus(http.StatusOK); string(r.body) != "[]\n" {
		t.Fatalf("没有渠道时是空数组：%s", r.body)
	}
	r := e.c.post("/api/notify/channels", map[string]any{"type": "feishu", "name": " 团队群 ", "webhook_url": notifyHook,
		"secret": notifySecret, "categories": []string{"sync", "account"}}).wantStatus(http.StatusOK)
	wantKeys(t, "通知渠道", r.body, "id", "type", "name", "is_active", "categories", "webhook", "secret_set", "config_error",
		"last_sent_at", "last_error", "last_error_at", "created_at", "updated_at")
	var c notifyChannelView
	r.decode(&c)
	if c.Name != "团队群" || c.Type != "feishu" || !c.IsActive || strings.Join(c.Categories, ",") != "account,sync" ||
		c.Webhook != notifyMasked || !c.SecretSet || c.ConfigError != "" || c.LastSentAt != nil || c.CreatedAt != e.clock.Now().Unix() {
		t.Fatalf("新建：%+v", c)
	}
	e.wantAudit(e.admin, "settings.notify_channel_created", "团队群", fmt.Sprintf(
		`{"categories":["account","sync"],"channel_id":%d,"is_active":true,"secret_set":true,"type":"feishu","webhook":"%s"}`, c.ID, notifyMasked))

	// 地址、密钥不传、null、空字符串：沿用原值；什么都没变就不写审计。
	for _, body := range []any{map[string]any{}, map[string]any{"webhook_url": nil, "secret": nil}, map[string]any{"webhook_url": "", "secret": ""},
		map[string]any{"name": "团队群"}} {
		e.c.patch(channelPath(c.ID), body).wantStatus(http.StatusOK).decode(&c)
		if c.Webhook != notifyMasked || !c.SecretSet {
			t.Fatalf("沿用原值：%+v", c)
		}
	}
	if n := e.auditCount("settings.notify_channel_updated"); n != 0 {
		t.Fatalf("没变化不写审计：%d", n)
	}
	e.c.patch(channelPath(c.ID), map[string]any{"secret": notifySecret2}).wantStatus(http.StatusOK)
	e.wantAudit(e.admin, "settings.notify_channel_updated", "团队群", fmt.Sprintf(`{"channel_id":%d,"secret":"changed"}`, c.ID))
	e.c.patch(channelPath(c.ID), map[string]any{"remove_secret": true}).wantStatus(http.StatusOK).decode(&c)
	if c.SecretSet {
		t.Fatal("去掉了签名密钥")
	}
	e.wantAudit(e.admin, "settings.notify_channel_updated", "团队群", fmt.Sprintf(`{"channel_id":%d,"secret":"removed"}`, c.ID))
	e.c.patch(channelPath(c.ID), map[string]any{"name": "飞书群", "is_active": false, "categories": []string{"digest"},
		"webhook_url": "https://open.larksuite.com/open-apis/bot/v2/hook/0f0f0f0f-aaaa-bbbb-cccc-ddddeeeeffff"}).wantStatus(http.StatusOK).decode(&c)
	if c.Name != "飞书群" || c.IsActive || strings.Join(c.Categories, ",") != "digest" ||
		c.Webhook != "https://open.larksuite.com/open-apis/bot/v2/hook/0f0f…ffff" {
		t.Fatalf("改后：%+v", c)
	}
	e.wantAudit(e.admin, "settings.notify_channel_updated", "团队群", fmt.Sprintf(
		`{"categories":["digest"],"channel_id":%d,"is_active":false,"name":"飞书群","webhook":"https://open.larksuite.com/open-apis/bot/v2/hook/0f0f…ffff"}`,
		c.ID))
	var list []notifyChannelView
	e.c.get("/api/notify/channels").wantStatus(http.StatusOK).decode(&list)
	if len(list) != 1 || list[0].ID != c.ID || list[0].Name != "飞书群" {
		t.Fatalf("列表：%+v", list)
	}

	// 参数不对：说清楚是哪里不对，不回显地址和密钥。
	for code, body := range map[string]map[string]any{
		"bad_webhook_url": {"type": "feishu", "name": "x", "webhook_url": "http://open.feishu.cn/open-apis/bot/v2/hook/" + notifyToken},
		"bad_type":        {"type": "qq", "name": "x", "webhook_url": notifyHook},
		"bad_name":        {"type": "feishu", "name": "", "webhook_url": notifyHook},
		"name_exists":     {"type": "feishu", "name": "飞书群", "webhook_url": notifyHook},
		"bad_categories":  {"type": "feishu", "name": "x", "webhook_url": notifyHook, "categories": []string{"money"}},
		"bad_secret":      {"type": "feishu", "name": "x", "webhook_url": notifyHook, "secret": "带 空格 " + notifySecret},
	} {
		e.c.post("/api/notify/channels", body).wantError(http.StatusBadRequest, code)
	}
	for _, bad := range []string{"https://10.0.0.1/open-apis/bot/v2/hook/" + notifyToken, "https://u:p@open.feishu.cn/open-apis/bot/v2/hook/" + notifyToken,
		"https://hooks.example.com/open-apis/bot/v2/hook/" + notifyToken, "https://open.feishu.cn:8443/open-apis/bot/v2/hook/" + notifyToken} {
		d := e.c.patch(channelPath(c.ID), map[string]any{"webhook_url": bad}).wantError(http.StatusBadRequest, "bad_webhook_url")
		if strings.Contains(d.Detail, notifyToken) {
			t.Fatalf("错误说明里不该有令牌：%s", d.Detail)
		}
	}
	e.c.patch(channelPath(c.ID), map[string]any{"secret": notifySecret, "remove_secret": true}).wantError(http.StatusBadRequest, "invalid_input")
	e.c.patch(channelPath(9999), map[string]any{"name": "x"}).wantError(http.StatusNotFound, "not_found")

	e.c.delete(channelPath(c.ID)).wantStatus(http.StatusNoContent)
	e.wantAudit(e.admin, "settings.notify_channel_deleted", "飞书群", fmt.Sprintf(`{"channel_id":%d,"type":"feishu"}`, c.ID))
	e.c.delete(channelPath(c.ID)).wantError(http.StatusNotFound, "not_found")
}

// 测试消息：等发完把结果原样回答（成功，或失败的代号和原因）；发送人写进消息；签名验得过；审计记下结果。
func TestNotifyTestMessageAPI(t *testing.T) {
	e := newAdminEnv(t)
	c := e.createChannel("团队群")
	var res notifyTestView
	r := e.c.post(channelPath(c.ID, "/test"), nil).wantStatus(http.StatusOK)
	wantKeys(t, "测试结果", r.body, "ok", "code", "error", "retryable")
	r.decode(&res)
	if !res.OK || res.Code != "" || res.Error != "" {
		t.Fatalf("成功：%+v", res)
	}
	e.wantAudit(e.admin, "settings.notify_channel_tested", "团队群", fmt.Sprintf(`{"channel_id":%d,"ok":true}`, c.ID))
	if calls := e.notes.takeTests(); len(calls) != 1 || calls[0].channelID != c.ID || calls[0].sender != "frank" {
		t.Fatalf("发送人：%+v", calls)
	}
	bodies, paths := e.notes.feishu.received()
	if len(bodies) != 1 || paths[0] != "/open-apis/bot/v2/hook/"+notifyToken {
		t.Fatalf("假飞书收到：%v %v", bodies, paths)
	}
	var sent struct {
		Timestamp string `json:"timestamp"`
		Sign      string `json:"sign"`
	}
	if err := json.Unmarshal([]byte(bodies[0]), &sent); err != nil {
		t.Fatal(err)
	}
	mac := hmac.New(sha256.New, []byte(sent.Timestamp+"\n"+notifySecret))
	if sent.Timestamp != itoa(e.clock.Now().Unix()) || sent.Sign != base64.StdEncoding.EncodeToString(mac.Sum(nil)) {
		t.Fatalf("签名：%+v", sent)
	}
	if !strings.Contains(bodies[0], "发送人：frank") || !strings.Contains(bodies[0], "组件管理平台｜测试消息") {
		t.Fatalf("消息：%s", bodies[0])
	}

	e.notes.feishu.answer(http.StatusOK, `{"code":19024,"msg":"Key Words Not Found"}`)
	e.c.post(channelPath(c.ID, "/test"), nil).wantStatus(http.StatusOK).decode(&res)
	if res.OK || res.Code != "keyword_mismatch" || res.Retryable || !strings.Contains(res.Error, "必须设成「组件管理平台」") {
		t.Fatalf("失败：%+v", res)
	}
	e.wantAudit(e.admin, "settings.notify_channel_tested", "团队群", fmt.Sprintf(
		`{"channel_id":%d,"code":"keyword_mismatch","error":%q,"ok":false}`, c.ID, res.Error))
	e.notes.feishu.answer(http.StatusBadGateway, `bad gateway`)
	e.c.post(channelPath(c.ID, "/test"), nil).wantStatus(http.StatusOK).decode(&res)
	if res.OK || res.Code != "http_status" || !res.Retryable {
		t.Fatalf("飞书出错：%+v", res)
	}
	e.c.post(channelPath(9999, "/test"), nil).wantError(http.StatusNotFound, "not_found")
}

// 最近的通知：排好的文字、结构化的内容、各渠道的送达情况；按类别、种类、渠道、是否失败筛；翻页；手动重发。
func TestNotificationsAPI(t *testing.T) {
	e := newAdminEnv(t)
	a := e.createChannel("甲群")
	var b notifyChannelView
	e.c.post("/api/notify/channels", map[string]any{"type": "feishu", "name": "乙群", "webhook_url": notifyHook,
		"categories": []string{"account"}}).wantStatus(http.StatusOK).decode(&b)

	// 一件真的事：网易账号登录失效（账号管理器报告了会话失效，马上算确认了），等满合并的 1 分钟后发出。
	acct := e.addAccount("账号 1", 0)
	e.setAccount(acct, "session_state = 'expired', last_error = '网易登录已失效，请重新登录或导入 Cookie', last_error_at = ?", e.clock.Now().Unix())
	e.notes.AccountEvent(accounts.Event{Kind: accounts.EventSessionExpired, AccountID: acct, Label: "账号 1"})
	if err := e.notes.Evaluate(e.ctx); err != nil {
		t.Fatal(err)
	}
	e.clock.Advance(time.Minute)
	if err := e.notes.Evaluate(e.ctx); err != nil {
		t.Fatal(err)
	}
	e.notes.DeliverDue(e.ctx)
	// 再造两条：拉取失败（甲群发送失败、乙群没订这一类），结算期（甲群过期没发出去）。
	sync := e.addNotification("sync_failed", "sync", `{"items":[{"component_id":5,"component_name":"齿轮工坊","platform":"pe","failures":3}]}`)
	e.addDelivery(sync, a.ID, "failed", "飞书说消息里没有机器人设置的关键词")
	bank := e.addNotification("bank_missing", "period", `{"items":[{"period_id":2,"period_label":"2026-12","account_labels":["账号 1"]}]}`)
	e.addDelivery(bank, a.ID, "expired", "")

	r := e.c.get("/api/notify/notifications").wantStatus(http.StatusOK)
	var page notificationPageView
	r.decode(&page)
	if page.Total != 3 || len(page.Items) != 3 || page.NextBeforeID != nil {
		t.Fatalf("列表：%s", r.body)
	}
	first := page.Items[2]
	var raw struct {
		Items []json.RawMessage `json:"items"`
	}
	r.decode(&raw)
	wantKeys(t, "通知", raw.Items[2], "id", "kind", "category", "audience", "created_at", "title", "lines", "action", "link", "items",
		"deliveries", "waiting_for_channel")
	if first.Kind != "account_expired" || first.Category != "account" || first.Audience != "group" || first.Title != "网易账号登录已失效" ||
		len(first.Lines) != 1 || !strings.HasPrefix(first.Lines[0], "账号 1：网易登录已失效") || first.Link != "" ||
		len(first.Items) != 1 || first.Items[0].AccountID != acct || len(first.Deliveries) != 2 {
		t.Fatalf("账号失效那条：%+v", first)
	}
	for _, d := range first.Deliveries {
		if d.Status != "sent" || d.SentAt == nil || d.Attempts != 1 || d.ChannelType != "feishu" {
			t.Fatalf("送达：%+v", d)
		}
	}
	var dRaw struct {
		Items []struct {
			Deliveries []json.RawMessage `json:"deliveries"`
		} `json:"items"`
	}
	r.decode(&dRaw)
	wantKeys(t, "送达情况", dRaw.Items[2].Deliveries[0], "channel_id", "channel_name", "channel_type", "status", "attempts",
		"next_attempt_at", "last_attempt_at", "sent_at", "expires_at", "last_error", "note", "manual", "needs_review", "provider_code",
		"qq_reply_id")
	if bodies, _ := e.notes.feishu.received(); len(bodies) != 2 || !strings.Contains(bodies[0], "网易账号登录已失效") {
		t.Fatalf("两个群各收到一条：%v", bodies)
	}

	ids := func(query string) string {
		t.Helper()
		var p notificationPageView
		e.c.get("/api/notify/notifications" + query).wantStatus(http.StatusOK).decode(&p)
		var out []string
		for _, n := range p.Items {
			out = append(out, n.Kind)
		}
		return strings.Join(out, ",")
	}
	for query, want := range map[string]string{
		"?category=sync":                        "sync_failed",
		"?kind=bank_missing":                    "bank_missing",
		"?channel_id=" + itoa(b.ID):             "account_expired",
		"?failed=true":                          "bank_missing,sync_failed",
		"?failed=true&channel_id=" + itoa(b.ID): "",
		"?limit=1":                              "bank_missing",
	} {
		if got := ids(query); got != want {
			t.Errorf("%s：%s, want %s", query, got, want)
		}
	}
	e.c.get("/api/notify/notifications?limit=1").decode(&page)
	if page.NextBeforeID == nil || *page.NextBeforeID != bank || page.Total != 3 {
		t.Fatalf("翻页：%+v", page)
	}
	if got := ids("?limit=1&before_id=" + itoa(bank)); got != "sync_failed" {
		t.Fatalf("第二页：%s", got)
	}
	e.c.get("/api/notify/notifications?limit=500").wantError(http.StatusBadRequest, "invalid_input")
	e.c.get("/api/notify/notifications?category=money").wantError(http.StatusBadRequest, "bad_category")
	e.c.get("/api/notify/notifications?kind=nope").wantError(http.StatusBadRequest, "bad_kind")

	// 手动重发：失败的重新排队，马上发；没有可重发的说清楚。
	var n notificationView
	e.c.post("/api/notify/notifications/"+itoa(sync)+"/resend", nil).wantStatus(http.StatusOK).decode(&n)
	if len(n.Deliveries) != 1 || n.Deliveries[0].Status != "pending" || !n.Deliveries[0].Manual || n.Deliveries[0].Attempts != 0 {
		t.Fatalf("重发：%+v", n.Deliveries)
	}
	e.wantAudit(e.admin, "settings.notify_resent", itoa(sync), fmt.Sprintf(`{"channel_ids":[%d],"kind":"sync_failed","notification_id":%d}`,
		a.ID, sync))
	e.c.post("/api/notify/notifications/"+itoa(sync)+"/resend", nil).wantError(http.StatusConflict, "nothing_to_resend")
	// 到账未录入这种已不再往外发（只留历史）：重发拒绝。
	e.c.post("/api/notify/notifications/"+itoa(bank)+"/resend", nil).wantError(http.StatusConflict, "kind_retired")
	shares := e.addNotification("shares_missing", "shares", `{"items":[{"component_id":5,"component_name":"齿轮工坊"}]}`)
	e.addDelivery(shares, a.ID, "expired", "")
	e.c.patch(channelPath(a.ID), map[string]any{"is_active": false}).wantStatus(http.StatusOK)
	e.c.post("/api/notify/notifications/"+itoa(shares)+"/resend", map[string]any{"channel_id": a.ID}).
		wantError(http.StatusConflict, "channel_disabled")
	e.c.post("/api/notify/notifications/9999/resend", nil).wantError(http.StatusNotFound, "not_found")
}

// webhook 的地址、令牌和签名密钥不进任何响应、审计、日志——哪怕请求格式不对、地址不合要求、发送失败。
func TestNotifySecretsNeverLeak(t *testing.T) {
	e := newAdminEnv(t)
	var bodies []string
	keep := func(r *response) *response {
		bodies = append(bodies, string(r.body))
		return r
	}
	c := e.createChannel("团队群")
	keep(e.c.get("/api/notify/channels"))
	keep(e.c.patch(channelPath(c.ID), map[string]any{"secret": notifySecret2}))
	keep(e.c.patch(channelPath(c.ID), map[string]any{"webhook_url": notifyHook, "secret": notifySecret}))
	keep(e.c.post(channelPath(c.ID, "/test"), nil))
	e.notes.feishu.answer(http.StatusOK, `{"code":19021,"msg":"sign match fail"}`)
	keep(e.c.post(channelPath(c.ID, "/test"), nil))
	// 格式不对、不合要求的请求。
	keep(e.c.post("/api/notify/channels", `{"type": "feishu", "name": "x", "webhook_url": "`+notifyHook+`", "secret": 7}`))
	keep(e.c.post("/api/notify/channels", `{"type": "feishu", "name": "x", "webhook_url": "`+notifyHook+`", "secret": "`+notifySecret+`", "extra": 1}`))
	keep(e.c.post("/api/notify/channels", map[string]any{"type": "feishu", "name": "x", "webhook_url": "http://open.feishu.cn/open-apis/bot/v2/hook/" + notifyToken,
		"secret": notifySecret}))
	keep(e.c.post("/api/notify/channels", map[string]any{"type": "feishu", "name": "x", "webhook_url": notifyHook + "?secret=" + notifySecret}))
	keep(e.c.post("/api/notify/channels", map[string]any{"type": "feishu", "name": "x", "webhook_url": strings.Repeat(notifyHook, 50)}))
	keep(e.c.patch(channelPath(c.ID), map[string]any{"secret": "空 格" + notifySecret2}))
	keep(e.c.get("/api/notify/notifications"))
	if !strings.Contains(strings.Join(bodies, "\n"), notifyMasked) {
		t.Fatal("测试本身有问题：响应里应有脱敏的地址")
	}
	var audits []string
	rows, err := e.conn.Query(`SELECT action || ' ' || COALESCE(target, '') || ' ' || COALESCE(detail, '') FROM audit_log`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}
		audits = append(audits, s)
	}
	rows.Close()
	if len(audits) < 4 {
		t.Fatalf("测试本身有问题：审计太少 %v", audits)
	}
	var stored string
	if err := e.conn.QueryRow(`SELECT config_enc FROM notify_channels WHERE id = ?`, c.ID).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	for name, text := range map[string]string{"审计": strings.Join(audits, "\n"), "日志": e.logs.String(), "响应": strings.Join(bodies, "\n"),
		"库里的密文": stored} {
		for _, secret := range []string{notifyToken, notifySecret, notifySecret2} {
			if strings.Contains(text, secret) {
				t.Fatalf("%s里出现了 %q：\n%s", name, secret, text)
			}
		}
	}
}

// 通知的接口都要 settings.notify（特权节点，要两步验证）；没有它的人在校验参数之前就是 403，也发不出测试消息。
func TestNotifyPermissions(t *testing.T) {
	e := newAdminEnv(t)
	c := e.createChannel("团队群")
	all := []struct {
		method, path string
		body         any
	}{
		{"GET", "/api/notify/settings", nil},
		{"PUT", "/api/notify/settings", map[string]any{"quiet_enabled": false}},
		{"GET", "/api/notify/channels", nil},
		{"POST", "/api/notify/channels", newChannelBody("x")},
		{"PATCH", channelPath(c.ID), map[string]any{"name": "x"}},
		{"DELETE", channelPath(c.ID), nil},
		{"POST", channelPath(c.ID, "/test"), nil},
		{"GET", "/api/notify/notifications", nil},
		{"GET", "/api/notify/pending", nil},
		{"POST", "/api/notify/notifications/1/resend", nil},
	}
	e.makeRole("ops", "sync.manage", "settings.netease")
	for _, u := range []*testUser{
		e.makeUser("viewer", userOpts{roles: []string{"viewer"}}),
		e.makeUser("ops", userOpts{roles: []string{"ops"}, totp: true}),
	} {
		cl := e.loggedIn(u)
		for _, req := range all {
			cl.do(req.method, req.path, req.body).wantError(http.StatusForbidden, "forbidden")
		}
	}
	if bodies, _ := e.notes.feishu.received(); len(bodies) != 0 || len(e.notes.takeTests()) != 0 {
		t.Fatal("没权限的请求不该发出测试消息")
	}
	e.makeRole("notify-only", "settings.notify")
	keeper := e.makeUser("keeper", userOpts{roles: []string{"notify-only"}, totp: true})
	kc := e.loggedIn(keeper)
	kc.get("/api/notify/channels").wantStatus(http.StatusOK)
	kc.post(channelPath(c.ID, "/test"), nil).wantStatus(http.StatusOK)
	e.wantAudit(keeper, "settings.notify_channel_tested", "团队群", fmt.Sprintf(`{"channel_id":%d,"ok":true}`, c.ID))
	noTOTP := e.loggedIn(e.makeUser("no-totp", userOpts{roles: []string{"notify-only"}}))
	noTOTP.get("/api/notify/channels").wantError(http.StatusForbidden, "totp_setup_required")
}

// addNotification 直接写一条通知（不经过发现的规则），返回编号。
func (h *harness) addNotification(kind, category, payload string) int64 {
	h.t.Helper()
	res, err := h.conn.Exec(`INSERT INTO notifications (kind, category, audience, payload, created_at) VALUES (?, ?, 'group', ?, ?)`,
		kind, category, payload, h.clock.Now().Unix())
	if err != nil {
		h.t.Fatal(err)
	}
	id, _ := res.LastInsertId()
	return id
}

func (h *harness) addDelivery(notificationID, channelID int64, status, lastError string) {
	h.t.Helper()
	now := h.clock.Now().Unix()
	if _, err := h.conn.Exec(`INSERT INTO notify_deliveries (notification_id, channel_id, status, attempts, next_attempt_at, last_attempt_at,
		last_error, expires_at) VALUES (?, ?, ?, 6, ?, ?, NULLIF(?, ''), ?)`, notificationID, channelID, status, now, now, lastError, now+86400); err != nil {
		h.t.Fatal(err)
	}
}

// 排着的通知：已经发现、还没建成通知的事按种类列出，带在等什么、预计几点发、排好的文字。
func TestPendingNotificationsAPI(t *testing.T) {
	e := newAdminEnv(t)
	var list []pendingNotificationView
	e.c.get("/api/notify/pending").wantStatus(http.StatusOK).decode(&list)
	if len(list) != 0 {
		t.Fatalf("%+v", list)
	}
	now := e.clock.Now().Unix()
	if _, err := e.conn.Exec(`INSERT INTO notify_conditions (key, kind, payload, first_seen_at, last_seen_at, ready_at) VALUES (?, ?, ?, ?, ?, ?)`,
		"listing_new:7", "listing_new", `{"component_id":3,"component_name":"旅行背包","platform":"pe","account_label":"账号 1","new_component":true}`,
		now, now, now); err != nil {
		t.Fatal(err)
	}
	r := e.c.get("/api/notify/pending").wantStatus(http.StatusOK)
	r.decode(&list)
	if len(list) != 1 || list[0].Kind != "listing_new" || list[0].Category != "listing" || list[0].Count != 1 || list[0].Waiting != "gather" ||
		list[0].SendAt != now+60 || list[0].DeliverAt < list[0].SendAt || list[0].Title != "发现新作品" ||
		!strings.Contains(strings.Join(list[0].Lines, ""), "旅行背包") || list[0].Note == "" {
		t.Fatalf("%s", r.body)
	}
}
