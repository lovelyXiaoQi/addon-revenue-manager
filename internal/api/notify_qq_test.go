package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"testing"

	"arris/internal/notify"
	"arris/internal/qqbot"
	"arris/internal/qqchan"
)

// 通知设置里的 QQ 机器人。运行时是真的 qqchan.Runtime，只是不启动（不连腾讯），见 fakeQQRuntime。AppSecret、群编号都带
// SECRET 字样，断言它们不进回答、审计。

const (
	qqAppID     = "102000001"
	qqAppSecret = "QQ-APP-SECRET-0123"
	qqGroup     = "GROUP-SECRET-98765"
)

var qqViewKeys = []string{"configured", "app_id", "secret_set", "enabled", "running", "max_replies", "active_send", "updated_at",
	"channel_id", "connection", "gap", "sessions", "target", "anchor", "held", "review", "sending", "active", "grant", "panel", "last_error",
	"counts", "problems"}

func (e *adminEnv) qqView() qqView {
	e.t.Helper()
	var v qqView
	e.c.get("/api/notify/qq").wantStatus(http.StatusOK).decode(&v)
	return v
}

// saveQQ 保存一份机器人配置（e.c 已完成身份确认）。
func (e *adminEnv) saveQQ(body map[string]any) qqView {
	e.t.Helper()
	var v qqView
	e.c.do(http.MethodPut, "/api/notify/qq/bot", body).wantStatus(http.StatusOK).decode(&v)
	return v
}

// confirmQQTarget 直接把目标群记成已确认（群里"确认群 <码>"的流程在 internal/qqchan 里测）。
func (h *harness) confirmQQTarget() {
	h.t.Helper()
	if _, err := h.conn.Exec(`INSERT INTO qq_target (app_id, group_id, state, confirmed_at) VALUES (?, ?, 'confirmed', ?)`,
		qqAppID, qqGroup, h.clock.Now().Unix()); err != nil {
		h.t.Fatal(err)
	}
}

// 没配置过：状态接口照常回答，各项是"没有"；总览的待处理事项里没有 QQ 的条目。
func TestQQStatusWhenNotConfigured(t *testing.T) {
	e := newAdminEnv(t)
	r := e.c.get("/api/notify/qq").wantStatus(http.StatusOK)
	wantKeys(t, "QQ 机器人", r.body, qqViewKeys...)
	var raw map[string]json.RawMessage
	r.decode(&raw)
	wantKeys(t, "长连接", raw["connection"], "state", "reason", "close_code", "since", "next_attempt_at", "last_ready_at", "last_resumed_at",
		"last_ack_at", "ack_latency_ms")
	wantKeys(t, "会话配额", raw["sessions"], "remaining", "total", "reset_at")
	wantKeys(t, "目标群", raw["target"], "state", "group_tail", "confirmed_at", "problem", "problem_code", "problem_at")
	wantKeys(t, "主动发送", raw["active"], "state", "last_ok_at", "code", "at", "retry_at")
	wantKeys(t, "主动发言的授权", raw["grant"], "state", "checked_at", "denied_since", "queried_at", "queryable", "error")
	wantKeys(t, "只计数的消息", raw["counts"], "other_group", "c2c", "from_bot", "duplicate", "busy")
	v := e.qqView()
	if v.Configured || v.AppID != "" || v.SecretSet || v.Enabled || v.Running || v.ChannelID != nil || v.Connection.State != "offline" ||
		v.Target.State != "none" || v.Active.State != "off" || v.Anchor != nil || v.Gap != nil || v.LastError != nil ||
		v.Sessions.Remaining != nil || len(v.Problems) != 0 || v.Held != 0 || v.Review != 0 || v.Grant.State != "unknown" ||
		v.Grant.CheckedAt != nil || v.Grant.QueriedAt != nil || v.Grant.DeniedSince != nil || !v.Grant.Queryable || v.Sending != 0 {
		t.Fatalf("没配置：%+v", v)
	}
	var todos []todoView
	e.c.get("/api/overview/todos").wantStatus(http.StatusOK).decode(&todos)
	for _, td := range todos {
		if strings.HasPrefix(td.Kind, "qq_") {
			t.Fatalf("不该有 QQ 的条目：%+v", todos)
		}
	}
	e.c.post("/api/notify/qq/target-code", nil).wantError(http.StatusConflict, "qq_not_configured")
	e.c.post("/api/notify/qq/active/retry", nil).wantError(http.StatusConflict, "qq_not_configured")
	e.c.post("/api/notify/qq/reconnect", nil).wantStatus(http.StatusOK)
}

// 保存机器人：要身份确认（没确认时什么都没写）；AppSecret 只说设没设、不进回答和审计；不带 AppSecret 沿用；换 AppID 必须给
// AppSecret；参数不对说清是哪一项。
func TestQQBotSave(t *testing.T) {
	e := newAdminEnv(t)
	fresh := e.loggedIn(e.admin)
	body := map[string]any{"app_id": qqAppID, "app_secret": qqAppSecret, "enabled": true}
	fresh.do(http.MethodPut, "/api/notify/qq/bot", body).wantError(http.StatusForbidden, "reauth_required")
	if n := e.count(`SELECT COUNT(*) FROM qq_bot`); n != 0 {
		t.Fatalf("没确认时不该写：%d", n)
	}
	r := e.c.do(http.MethodPut, "/api/notify/qq/bot", body).wantStatus(http.StatusOK)
	if strings.Contains(string(r.body), qqAppSecret) {
		t.Fatalf("回答里不该有 AppSecret：%s", r.body)
	}
	var v qqView
	r.decode(&v)
	// 第一次保存、没说主动发送：默认开（目标群未授权时不会去试）
	if !v.Configured || v.AppID != qqAppID || !v.SecretSet || !v.Enabled || v.MaxReplies != qqchan.DefaultMaxReplies || !v.ActiveSend ||
		v.UpdatedAt == nil || v.Active.State != "unknown" {
		t.Fatalf("保存后：%+v", v)
	}
	e.wantAudit(e.admin, qqchan.ActionBotUpdated, "", `{"active_send":true,"created":true,"enabled":true,"max_replies":5}`)

	// 不带 AppSecret：沿用；只改了序号上限和主动发送。
	v = e.saveQQ(map[string]any{"app_id": qqAppID, "max_replies": 8, "active_send": true})
	if !v.SecretSet || v.MaxReplies != 8 || !v.ActiveSend || !v.Enabled || v.Active.State != "unknown" {
		t.Fatalf("沿用 AppSecret：%+v", v)
	}
	for _, c := range []struct {
		body map[string]any
		code string
	}{
		{map[string]any{"app_id": "102000002"}, "bad_secret"}, // 换 AppID 没给 AppSecret
		{map[string]any{"app_id": "abc", "app_secret": qqAppSecret}, "bad_app_id"},
		{map[string]any{"app_id": qqAppID, "app_secret": "有中文"}, "bad_secret"},
		{map[string]any{"app_id": qqAppID, "max_replies": 51}, "bad_max_replies"},
		{map[string]any{"app_id": qqAppID, "max_replies": 0}, "bad_max_replies"},
		{map[string]any{"app_id": qqAppID, "max_replies": 2}, "bad_max_replies"}, // 下限 3
	} {
		e.c.do(http.MethodPut, "/api/notify/qq/bot", c.body).wantError(http.StatusBadRequest, c.code)
	}
	if n := e.count(`SELECT COUNT(*) FROM qq_bot WHERE app_id = ? AND max_replies = 8`, qqAppID); n != 1 {
		t.Fatal("参数不对时不该改")
	}
	// 没有目标群：授权是不明、查得了
	if v := e.qqView(); v.Grant.State != "unknown" || !v.Grant.Queryable {
		t.Fatalf("%+v", v.Grant)
	}
	// AppSecret 解不开（服务器密钥换过）：和被清掉一样，必须给新的
	e.exec(`UPDATE qq_bot SET secret_enc = 'not-decryptable'`)
	if v := e.qqView(); v.SecretSet {
		t.Fatal("解不开时 secret_set 应为 false")
	}
	e.c.do(http.MethodPut, "/api/notify/qq/bot", map[string]any{"app_id": qqAppID, "max_replies": 9}).wantError(http.StatusBadRequest, "bad_secret")
	if v := e.saveQQ(map[string]any{"app_id": qqAppID, "app_secret": qqAppSecret, "max_replies": 9}); !v.SecretSet || v.MaxReplies != 9 {
		t.Fatalf("%+v", v)
	}
	for _, row := range e.auditOf("frank", qqchan.ActionBotUpdated) {
		if strings.Contains(row.Detail, qqAppSecret) || strings.Contains(row.Detail, qqAppID) {
			t.Fatalf("审计详情里不该有 AppID、AppSecret：%s", row.Detail)
		}
	}
}

// 生成群确认码：要身份确认；机器人停用时不生成（码不可能被确认）；明文只在这一次回答里，带剩余秒数；审计里没有码。
func TestQQTargetCode(t *testing.T) {
	e := newAdminEnv(t)
	e.saveQQ(map[string]any{"app_id": qqAppID, "app_secret": qqAppSecret})
	e.c.post("/api/notify/qq/target-code", nil).wantError(http.StatusConflict, "qq_not_running")
	e.saveQQ(map[string]any{"app_id": qqAppID, "enabled": true})
	e.loggedIn(e.admin).post("/api/notify/qq/target-code", nil).wantError(http.StatusForbidden, "reauth_required")
	if n := e.count(`SELECT COUNT(*) FROM qq_target_codes`); n != 0 {
		t.Fatalf("没确认时不该生成：%d", n)
	}
	r := e.c.post("/api/notify/qq/target-code", nil).wantStatus(http.StatusOK)
	wantKeys(t, "群确认码", r.body, "code", "expires_at", "expires_in")
	var code qqTargetCodeView
	r.decode(&code)
	if !regexp.MustCompile(`^[0-9]{8}$`).MatchString(code.Code) || code.ExpiresIn != int64(qqchan.TargetCodeTTL.Seconds()) ||
		code.ExpiresAt != e.clock.Now().Unix()+code.ExpiresIn {
		t.Fatalf("%+v", code)
	}
	rows := e.auditOf("frank", qqchan.ActionTargetCodeCreated)
	if len(rows) != 1 || strings.Contains(rows[0].Detail, code.Code) {
		t.Fatalf("审计：%+v", rows)
	}
	if strings.Contains(string(e.c.get("/api/notify/qq").wantStatus(http.StatusOK).body), code.Code) {
		t.Fatal("状态里不该有确认码")
	}
}

// 状态的投影：目标群只给末 4 位；主动发送受限后重试回到 unknown、记审计；手动重连。
func TestQQStatusProjectionAndActions(t *testing.T) {
	e := newAdminEnv(t)
	e.saveQQ(map[string]any{"app_id": qqAppID, "app_secret": qqAppSecret, "enabled": true, "active_send": true})
	e.confirmQQTarget()
	e.exec(`UPDATE qq_bot SET active_state = 'restricted', active_code = 40034105, active_at = ?`, e.clock.Now().Unix())
	r := e.c.get("/api/notify/qq").wantStatus(http.StatusOK)
	if strings.Contains(string(r.body), qqGroup) || strings.Contains(string(r.body), "GROUP-SECRET") {
		t.Fatalf("回答里不该有群编号：%s", r.body)
	}
	var v qqView
	r.decode(&v)
	if v.Target.State != "confirmed" || v.Target.GroupTail != "8765" || v.Target.ConfirmedAt == nil || v.Active.State != "restricted" ||
		v.Active.Code == nil || *v.Active.Code != 40034105 || v.Active.At == nil {
		t.Fatalf("%+v", v)
	}
	e.c.post("/api/notify/qq/active/retry", nil).wantStatus(http.StatusOK).decode(&v)
	if v.Active.State != "unknown" || e.auditCount(qqchan.ActionActiveRetried) != 1 {
		t.Fatalf("重试主动发送：%+v", v.Active)
	}
	// 不在受限、超频时重试什么都不改，不写审计。
	e.c.post("/api/notify/qq/active/retry", nil).wantStatus(http.StatusOK)
	if e.auditCount(qqchan.ActionActiveRetried) != 1 {
		t.Fatal("没改就不该写审计")
	}
	e.c.post("/api/notify/qq/reconnect", nil).wantStatus(http.StatusOK)
	if e.qq.reloads != 1 {
		t.Fatalf("重连：%d", e.qq.reloads)
	}
	// 已在线、没有终态：重连什么都不做
	e.qq.setLive(qqbot.StateOnline)
	if v := e.c.post("/api/notify/qq/reconnect", nil).wantStatus(http.StatusOK); v == nil || e.qq.reloads != 1 {
		t.Fatalf("在线时不该重连：%d", e.qq.reloads)
	}
	// 终态（库里记着）：照常重连
	e.exec(`INSERT INTO qq_gateway (app_id, terminal, terminal_at, updated_at) VALUES (?, '关闭码 4915', 1, 1)`, qqAppID)
	e.qq.setLive("")
	e.c.post("/api/notify/qq/reconnect", nil).wantStatus(http.StatusOK)
	if e.qq.reloads != 2 {
		t.Fatalf("终态时该重连：%d", e.qq.reloads)
	}
}

// QQ 渠道：机器人没配置、目标群没确认时不能建；确认之后能建、只能有一个；没有 Webhook 和签名密钥；测试消息回 passive_only；
// 设置里的渠道种类有 qq。
func TestQQChannel(t *testing.T) {
	e := newAdminEnv(t)
	body := map[string]any{"type": "qq", "name": "QQ 群"}
	e.c.post("/api/notify/channels", body).wantError(http.StatusConflict, "qq_not_configured")
	e.saveQQ(map[string]any{"app_id": qqAppID, "app_secret": qqAppSecret, "enabled": true})
	e.c.post("/api/notify/channels", body).wantError(http.StatusConflict, "qq_target_unconfirmed")
	e.loggedIn(e.admin).post("/api/notify/channels", body).wantError(http.StatusForbidden, "reauth_required")
	e.confirmQQTarget()
	e.c.post("/api/notify/channels", map[string]any{"type": "qq", "name": "带地址", "webhook_url": "https://open.feishu.cn/open-apis/bot/v2/hook/x"}).
		wantError(http.StatusBadRequest, "bad_type")
	var c notifyChannelView
	e.c.post("/api/notify/channels", body).wantStatus(http.StatusOK).decode(&c)
	if c.Type != "qq" || c.Webhook != "" || c.SecretSet || c.ConfigError != "" || !c.IsActive {
		t.Fatalf("%+v", c)
	}
	e.c.post("/api/notify/channels", map[string]any{"type": "qq", "name": "第二个"}).wantError(http.StatusConflict, "qq_channel_exists")
	// 已经有 QQ 渠道时先回 qq_channel_exists（目标群被移出了也是）
	e.exec(`UPDATE qq_target SET state = 'removed'`)
	e.c.post("/api/notify/channels", map[string]any{"type": "qq", "name": "第二个"}).wantError(http.StatusConflict, "qq_channel_exists")
	e.exec(`UPDATE qq_target SET state = 'confirmed'`)
	// 飞书照旧要地址。
	e.c.post("/api/notify/channels", map[string]any{"type": "feishu", "name": "飞书"}).wantError(http.StatusBadRequest, "bad_webhook_url")
	e.c.do(http.MethodPatch, channelPath(c.ID), map[string]any{"secret": "abc"}).wantError(http.StatusBadRequest, "bad_type")
	var res notifyTestView
	e.c.post(channelPath(c.ID, "/test"), nil).wantStatus(http.StatusOK).decode(&res)
	if res.OK || res.Code != "passive_only" {
		t.Fatalf("测试消息：%+v", res)
	}
	if v := e.qqView(); v.ChannelID == nil || *v.ChannelID != c.ID {
		t.Fatalf("状态里的渠道：%+v", v.ChannelID)
	}
}

// 结果待核：送达记录带出 needs_review、腾讯的错误码；review=true 筛得出；状态和总览里有条数；记已送达之后清掉，再处理一次 404；
// 允许重发的放回去存着。
func TestQQReviewResolution(t *testing.T) {
	e := newAdminEnv(t)
	e.saveQQ(map[string]any{"app_id": qqAppID, "app_secret": qqAppSecret, "enabled": true})
	e.confirmQQTarget()
	var c notifyChannelView
	e.c.post("/api/notify/channels", map[string]any{"type": "qq", "name": "QQ 群"}).wantStatus(http.StatusOK).decode(&c)
	payload := `{"items":[{"component_id":5,"component_name":"齿轮工坊","platform":"pe","failures":3}]}`
	sent, back := e.addNotification("sync_failed", "sync", payload), e.addNotification("sync_failed", "sync", payload)
	other := e.addNotification("sync_failed", "sync", payload)
	for _, id := range []int64{sent, back, other} {
		e.exec(`INSERT INTO notify_deliveries (notification_id, channel_id, status, note, expires_at) VALUES (?, ?, 'held', '', ?)`,
			id, c.ID, e.clock.Now().Unix()+3600)
	}
	e.exec(`UPDATE notify_deliveries SET needs_review = 1, provider_code = 40054005, last_error = '结果不明', note = 'QQ 回复结果待核'
		WHERE notification_id IN (?, ?)`, sent, back)

	var page notificationPageView
	e.c.get("/api/notify/notifications?review=true").wantStatus(http.StatusOK).decode(&page)
	if page.Total != 2 || len(page.Items) != 2 || len(page.Items[0].Deliveries) != 1 {
		t.Fatalf("待核的：%+v", page)
	}
	d := page.Items[0].Deliveries[0]
	if !d.NeedsReview || d.ProviderCode == nil || *d.ProviderCode != 40054005 || d.Status != "held" || d.QQReplyID != nil {
		t.Fatalf("送达记录：%+v", d)
	}
	r := e.c.get("/api/notify/notifications?channel_id=" + itoa(c.ID))
	var all struct {
		Items []struct {
			Deliveries []json.RawMessage `json:"deliveries"`
		} `json:"items"`
	}
	r.wantStatus(http.StatusOK).decode(&all)
	wantKeys(t, "送达记录", all.Items[0].Deliveries[0], "channel_id", "channel_name", "channel_type", "status", "attempts",
		"next_attempt_at", "last_attempt_at", "sent_at", "expires_at", "last_error", "note", "manual", "needs_review", "provider_code",
		"qq_reply_id")
	if v := e.qqView(); v.Review != 2 || v.Held != 1 {
		t.Fatalf("状态：held %d review %d", v.Held, v.Review)
	}
	var todos []todoView
	e.c.get("/api/overview/todos").wantStatus(http.StatusOK).decode(&todos)
	if n := len(todos); n != 1 || todos[0].Kind != "qq_review" || todos[0].Count != 2 || todos[0].ChannelID != c.ID {
		t.Fatalf("待处理事项：%+v", todos)
	}

	e.c.post("/api/notify/qq/reviews/"+itoa(sent), map[string]any{"delivered": true}).wantStatus(http.StatusNoContent)
	e.c.post("/api/notify/qq/reviews/"+itoa(back), map[string]any{"delivered": false}).wantStatus(http.StatusNoContent)
	e.c.post("/api/notify/qq/reviews/"+itoa(sent), map[string]any{"delivered": true}).wantError(http.StatusNotFound, "not_found")
	e.c.post("/api/notify/qq/reviews/"+itoa(other), map[string]any{"delivered": true}).wantError(http.StatusNotFound, "not_found")
	if st := e.deliveryStatus(sent, c.ID); st != "sent/0" {
		t.Fatalf("记已送达：%s", st)
	}
	if st := e.deliveryStatus(back, c.ID); st != "held/0" {
		t.Fatalf("放回去：%s", st)
	}
	if n := e.auditCount(notify.ActionQQReviewResolved); n != 2 {
		t.Fatalf("审计：%d", n)
	}
	e.c.get("/api/overview/todos").wantStatus(http.StatusOK).decode(&todos)
	if len(todos) != 0 {
		t.Fatalf("处理完之后：%+v", todos)
	}
}

func (h *harness) deliveryStatus(notificationID, channelID int64) string {
	h.t.Helper()
	var status string
	var review int
	if err := h.conn.QueryRow(`SELECT status, needs_review FROM notify_deliveries WHERE notification_id = ? AND channel_id = ?`,
		notificationID, channelID).Scan(&status, &review); err != nil {
		h.t.Fatal(err)
	}
	return fmt.Sprintf("%s/%d", status, review)
}

// 总览的待处理事项：QQ 机器人的问题每类一条（负责人不用飞书，这是机器人出问题时唯一看得到的地方），只给有 settings.notify 的人；
// 字段只有 kind、problem、reason、since。
func TestOverviewShowsQQProblems(t *testing.T) {
	e := newAdminEnv(t)
	e.qq.setProblems([]qqchan.Problem{
		{ID: notify.QQProblemTerminal, Problem: "长连接终态", Reason: "AppSecret 不对", Since: 1_799_999_000},
		{ID: notify.QQProblemTarget, Problem: "目标群不可用", Reason: "机器人不在群里（40054002）", Since: 1_799_999_100},
		{ID: notify.QQProblemOffline, Problem: "长连接断开超过 2 分钟", Reason: "", Since: 1_799_999_200},
		{ID: qqchan.ProblemProactiveDenied, Problem: "目标群未授权机器人主动发言", Since: 1_799_999_300},
		{ID: qqchan.ProblemActiveStopped, Problem: "主动发送因未识别的错误码暂停", Reason: "错误码 40034999", Since: 1_799_999_400},
	})
	r := e.c.get("/api/overview/todos").wantStatus(http.StatusOK)
	var raw []json.RawMessage
	r.decode(&raw)
	if len(raw) != 5 || !strings.Contains(string(raw[2]), `"reason":""`) {
		t.Fatalf("%s", r.body)
	}
	for _, item := range raw {
		wantKeys(t, "QQ 机器人的问题", item, "kind", "problem", "reason", "since")
	}
	var todos []todoView
	r.decode(&todos)
	want := []todoView{
		{Kind: "qq_problem", Problem: "terminal", Reason: "AppSecret 不对", Since: 1_799_999_000},
		{Kind: "qq_problem", Problem: "target", Reason: "机器人不在群里（40054002）", Since: 1_799_999_100},
		{Kind: "qq_problem", Problem: "offline", Since: 1_799_999_200},
		{Kind: "qq_problem", Problem: "proactive_denied", Since: 1_799_999_300},
		{Kind: "qq_problem", Problem: "active_stopped", Reason: "错误码 40034999", Since: 1_799_999_400},
	}
	for i := range want {
		if todos[i].Kind != want[i].Kind || todos[i].Problem != want[i].Problem || todos[i].Reason != want[i].Reason || todos[i].Since != want[i].Since {
			t.Fatalf("第 %d 条：%+v", i, todos[i])
		}
	}
	// 状态接口里也有同样的五条。
	if v := e.qqView(); len(v.Problems) != 5 || v.Problems[0].Problem != "terminal" || v.Problems[3].Problem != "proactive_denied" ||
		v.Problems[4].Problem != "active_stopped" {
		t.Fatalf("%+v", v.Problems)
	}
	// 没有 settings.notify 的人看不到。
	other := e.loggedIn(e.makeUser("walter", userOpts{roles: []string{"member"}, member: memberWalter}))
	var theirs []todoView
	other.get("/api/overview/todos").wantStatus(http.StatusOK).decode(&theirs)
	for _, td := range theirs {
		if strings.HasPrefix(td.Kind, "qq_") {
			t.Fatalf("不该给没有 settings.notify 的人：%+v", theirs)
		}
	}
	other.get("/api/notify/qq").wantError(http.StatusForbidden, "forbidden")
}

func (h *harness) exec(query string, args ...any) {
	h.t.Helper()
	if _, err := h.conn.Exec(query, args...); err != nil {
		h.t.Fatalf("%s：%v", query, err)
	}
}

// 一个启用的通知渠道都没有、最近 24 小时里却产生过通知：总览给有 settings.notify 的人一条 notify_no_channel（只有 kind、
// count）；QQ 已经报了没有 QQ 渠道、QQ 渠道停用时只列那一条；有了启用的渠道就没有。没有 settings.notify 的人看不到。
func TestOverviewNoActiveChannel(t *testing.T) {
	e := newAdminEnv(t)
	todos := func(c *client) ([]json.RawMessage, []todoView) {
		t.Helper()
		r := c.get("/api/overview/todos").wantStatus(http.StatusOK)
		var raw []json.RawMessage
		var list []todoView
		r.decode(&raw)
		r.decode(&list)
		return raw, list
	}
	if _, list := todos(e.c); len(list) != 0 {
		t.Fatalf("没有通知时不列：%+v", list)
	}
	e.addNotification("sync_failed", "sync", `{"items":[]}`)
	e.addNotification("sync_failed", "sync", `{"items":[]}`)
	raw, list := todos(e.c)
	if len(list) != 1 || list[0].Kind != "notify_no_channel" || list[0].Count != 2 {
		t.Fatalf("%+v", list)
	}
	wantKeys(t, "没有启用的通知渠道", raw[0], "kind", "count")
	other := e.loggedIn(e.makeUser("walter", userOpts{roles: []string{"member"}, member: memberWalter}))
	if _, theirs := todos(other); len(theirs) != 0 {
		t.Fatalf("没有 settings.notify 的人：%+v", theirs)
	}
	// QQ 那边更具体：只列 qq_problem
	for _, id := range []int64{qqchan.ProblemChannelMissing, qqchan.ProblemChannelDisabled} {
		e.qq.setProblems([]qqchan.Problem{{ID: id, Problem: "x", Since: 1}})
		if _, list := todos(e.c); len(list) != 1 || list[0].Kind != "qq_problem" {
			t.Fatalf("%d：%+v", id, list)
		}
	}
	e.qq.setProblems([]qqchan.Problem{})
	e.exec(`INSERT INTO notify_channels (type, name, is_active, categories, created_at, updated_at) VALUES ('qq', 'QQ 群', 1, '[]', 0, 0)`)
	if _, list := todos(e.c); len(list) != 0 {
		t.Fatalf("有启用的渠道之后：%+v", list)
	}
}

// QQ 状态和总览里两类新问题的代号：channel_missing（目标群已确认却没有 QQ 渠道）、channel_disabled（QQ 渠道停用了）。
func TestQQChannelProblemCodes(t *testing.T) {
	e := newAdminEnv(t)
	e.qq.setProblems([]qqchan.Problem{{ID: qqchan.ProblemChannelMissing, Problem: "没有 QQ 渠道，通知不会发到群里", Since: 5},
		{ID: qqchan.ProblemChannelDisabled, Problem: "QQ 渠道已停用，通知不会发到群里", Since: 6}})
	v := e.qqView()
	if len(v.Problems) != 2 || v.Problems[0].Problem != "channel_missing" || v.Problems[1].Problem != "channel_disabled" || v.Problems[0].Since != 5 {
		t.Fatalf("%+v", v.Problems)
	}
	var list []todoView
	e.c.get("/api/overview/todos").wantStatus(http.StatusOK).decode(&list)
	if len(list) != 2 || list[0].Problem != "channel_missing" || list[1].Problem != "channel_disabled" {
		t.Fatalf("%+v", list)
	}
}
