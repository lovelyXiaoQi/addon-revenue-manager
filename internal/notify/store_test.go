package notify

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"arris/internal/apperr"
)

func wantCode(t *testing.T, err error, code string) {
	t.Helper()
	ae, ok := apperr.As(err)
	if !ok || ae.Code != code {
		t.Fatalf("错误：%v，want %s", err, code)
	}
}

// 渠道的凭据加密存库，看到的只有脱敏的样子；不填沿用原值；只记真的变了的；审计里没有地址和密钥的全文。
func TestChannelCredentialsAreSealedAndMasked(t *testing.T) {
	e := newEnv(t)
	c, err := e.svc.CreateChannel(e.ctx, ChannelInput{Type: ChannelFeishu, Name: " 团队群 ", WebhookURL: testHook, Secret: testSecret,
		Categories: &[]string{CategorySync, CategoryAccount, CategoryAccount}})
	if err != nil {
		t.Fatal(err)
	}
	if c.Name != "团队群" || !c.IsActive || strings.Join(c.Categories, ",") != "account,sync" || !c.SecretSet ||
		c.Webhook != "https://open.feishu.cn/open-apis/bot/v2/hook/7f3c…5e6f" || c.ConfigError != "" {
		t.Fatalf("新建：%+v", c)
	}
	var enc string
	if err := e.conn.QueryRow(`SELECT config_enc FROM notify_channels WHERE id = ?`, c.ID).Scan(&enc); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(enc, "v1:") || strings.Contains(enc, testToken) || strings.Contains(enc, testSecret) {
		t.Fatalf("应加密存库：%s", enc)
	}

	// 不填：沿用原值，什么都没变就不写审计。
	audits := e.count(`SELECT COUNT(*) FROM audit_log`)
	if c, err = e.svc.UpdateChannel(e.ctx, c.ID, ChannelPatch{Name: ptr("团队群"), WebhookURL: " ", Secret: ""}); err != nil {
		t.Fatal(err)
	}
	if !c.SecretSet || e.count(`SELECT COUNT(*) FROM audit_log`) != audits {
		t.Fatalf("没变化：%+v", c)
	}
	// 换密钥、去掉密钥、换地址、改名、停用、改类别：各记各的。
	if _, err = e.svc.UpdateChannel(e.ctx, c.ID, ChannelPatch{Secret: "Another-Secret-9876"}); err != nil {
		t.Fatal(err)
	}
	if _, err = e.svc.UpdateChannel(e.ctx, c.ID, ChannelPatch{RemoveSecret: true}); err != nil {
		t.Fatal(err)
	}
	newHook := "https://open.larksuite.com/open-apis/bot/v2/hook/0000aaaa-1111-bbbb-2222-cccc3333dddd"
	c, err = e.svc.UpdateChannel(e.ctx, c.ID, ChannelPatch{WebhookURL: newHook, Name: ptr("飞书大群"), IsActive: ptr(false),
		Categories: &[]string{CategoryDigest}})
	if err != nil {
		t.Fatal(err)
	}
	if c.SecretSet || c.IsActive || c.Name != "飞书大群" || c.Webhook != "https://open.larksuite.com/open-apis/bot/v2/hook/0000…dddd" {
		t.Fatalf("修改后：%+v", c)
	}
	rows, err := e.conn.Query(`SELECT action, COALESCE(target, ''), COALESCE(detail, '') FROM audit_log ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	var lines []string
	for rows.Next() {
		var a, target, d string
		if err := rows.Scan(&a, &target, &d); err != nil {
			t.Fatal(err)
		}
		lines = append(lines, a+" "+target+" "+d)
	}
	rows.Close()
	want := []string{
		`settings.notify_channel_created 团队群 {"categories":["account","sync"],"channel_id":1,"is_active":true,"secret_set":true,"type":"feishu","webhook":"https://open.feishu.cn/open-apis/bot/v2/hook/7f3c…5e6f"}`,
		`settings.notify_channel_updated 团队群 {"channel_id":1,"secret":"changed"}`,
		`settings.notify_channel_updated 团队群 {"channel_id":1,"secret":"removed"}`,
		`settings.notify_channel_updated 团队群 {"categories":["digest"],"channel_id":1,"is_active":false,"name":"飞书大群","webhook":"https://open.larksuite.com/open-apis/bot/v2/hook/0000…dddd"}`,
	}
	if strings.Join(lines, "\n") != strings.Join(want, "\n") {
		t.Fatalf("审计：\n%s\nwant\n%s", strings.Join(lines, "\n"), strings.Join(want, "\n"))
	}
	for _, secret := range []string{testToken, testSecret, "Another-Secret-9876", "0000aaaa-1111-bbbb-2222-cccc3333dddd"} {
		if all := strings.Join(lines, "\n") + e.logs.String(); strings.Contains(all, secret) {
			t.Fatalf("审计或日志里出现了 %q", secret)
		}
	}

	if err := e.svc.DeleteChannel(e.ctx, c.ID); err != nil {
		t.Fatal(err)
	}
	wantCode(t, e.svc.DeleteChannel(e.ctx, c.ID), "not_found")
	if _, err := e.svc.UpdateChannel(e.ctx, c.ID, ChannelPatch{IsActive: ptr(true)}); err == nil {
		t.Fatal("删掉的渠道改不了")
	}
	if e.count(`SELECT COUNT(*) FROM audit_log WHERE action = 'settings.notify_channel_deleted' AND target = '飞书大群'`) != 1 {
		t.Fatal("删除的审计")
	}
}

// 新建、修改渠道的参数检查。
func TestChannelValidation(t *testing.T) {
	e := newEnv(t)
	base := func() ChannelInput { return ChannelInput{Type: ChannelFeishu, Name: "团队群", WebhookURL: testHook} }
	for code, in := range map[string]ChannelInput{
		"bad_type":        {Type: "qq", Name: "x", WebhookURL: testHook},
		"bad_name":        {Type: ChannelFeishu, Name: " ", WebhookURL: testHook},
		"bad_webhook_url": {Type: ChannelFeishu, Name: "x", WebhookURL: "http://10.0.0.1/open-apis/bot/v2/hook/" + testToken},
		"bad_secret":      {Type: ChannelFeishu, Name: "x", WebhookURL: testHook, Secret: "带 空格"},
		"bad_categories":  {Type: ChannelFeishu, Name: "x", WebhookURL: testHook, Categories: &[]string{"nope"}},
	} {
		_, err := e.svc.CreateChannel(e.ctx, in)
		wantCode(t, err, code)
	}
	_, err := e.svc.CreateChannel(e.ctx, ChannelInput{Type: ChannelFeishu, Name: "x", WebhookURL: testHook, Categories: &[]string{}})
	wantCode(t, err, "bad_categories")
	c, err := e.svc.CreateChannel(e.ctx, base())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(c.Categories, ",") != strings.Join(DefaultCategories(), ",") || slices.Contains(c.Categories, CategoryPayout) ||
		len(c.Categories) != len(allCategories())-1 || c.SecretSet {
		t.Fatalf("默认的类别（不含打款提醒）、没有签名密钥：%+v", c)
	}
	_, err = e.svc.CreateChannel(e.ctx, base())
	wantCode(t, err, "name_exists")
	_, err = e.svc.UpdateChannel(e.ctx, c.ID, ChannelPatch{Secret: testSecret, RemoveSecret: true})
	wantCode(t, err, "invalid_input")
	_, err = e.svc.UpdateChannel(e.ctx, c.ID, ChannelPatch{WebhookURL: "https://evil.example.com/open-apis/bot/v2/hook/" + testToken})
	wantCode(t, err, "bad_webhook_url")
	if e.count(`SELECT COUNT(*) FROM audit_log WHERE action LIKE 'settings.notify_%'`) != 1 {
		t.Fatal("出错的不该写审计")
	}
}

// 服务器密钥换过（库里的配置解不开）：渠道列表照样看得到、说清楚，发送失败、说清楚；重新填地址就好。
func TestChannelWithAnUnreadableConfig(t *testing.T) {
	e := newEnv(t)
	ch := e.channel("团队群")
	e.exec(`UPDATE notify_channels SET config_enc = 'v1:garbage' WHERE id = ?`, ch)
	c, err := e.svc.Channel(e.ctx, ch)
	if err != nil || c.Webhook != "" || c.ConfigError != "渠道凭据无法用当前服务器密钥解密" {
		t.Fatalf("%+v %v", c, err)
	}
	res, err := e.svc.TestChannel(e.ctx, ch, "frank")
	if err != nil || res.OK || res.Code != "bad_config" || res.Retryable {
		t.Fatalf("%+v %v", res, err)
	}
	_, err = e.svc.UpdateChannel(e.ctx, ch, ChannelPatch{Secret: testSecret})
	wantCode(t, err, "bad_webhook_url") // 只换密钥不够：地址也要重新填
	if c, err = e.svc.UpdateChannel(e.ctx, ch, ChannelPatch{WebhookURL: testHook, Secret: testSecret}); err != nil || c.ConfigError != "" {
		t.Fatalf("%+v %v", c, err)
	}
	if res, _ := e.svc.TestChannel(e.ctx, ch, "frank"); !res.OK {
		t.Fatalf("%+v", res)
	}
	// 被 reset-encrypted 清掉了（NULL）。
	e.exec(`UPDATE notify_channels SET config_enc = NULL WHERE id = ?`, ch)
	if c, _ := e.svc.Channel(e.ctx, ch); c.ConfigError != "未配置 Webhook 地址" {
		t.Fatalf("%+v", c)
	}
}

// 全局设置：默认值、范围检查、只记改了的、和现在一样不写。
func TestSettings(t *testing.T) {
	e := newEnv(t)
	st, err := e.svc.Settings(e.ctx)
	if err != nil || st != DefaultSettings() {
		t.Fatalf("%+v %v", st, err)
	}
	for code, bad := range map[string]Settings{
		"bad_quiet_hours": {QuietEnabled: true, QuietFromHour: 24, QuietToHour: 8, DigestHour: 10},
		"bad_digest_hour": {QuietFromHour: 23, QuietToHour: 8, DigestHour: -1},
	} {
		wantCode(t, e.svc.SaveSettings(e.ctx, bad, nil), code)
	}
	wantCode(t, e.svc.SaveSettings(e.ctx, Settings{QuietEnabled: true, QuietFromHour: 8, QuietToHour: 8}, nil), "bad_quiet_hours")
	if err := e.svc.SaveSettings(e.ctx, DefaultSettings(), nil); err != nil || e.count(`SELECT COUNT(*) FROM audit_log`) != 0 {
		t.Fatalf("和现在一样：不写 %v", err)
	}
	next := Settings{QuietEnabled: true, QuietFromHour: 22, QuietToHour: 7, DigestEnabled: false, DigestHour: 10}
	if err := e.svc.SaveSettings(e.ctx, next, nil); err != nil {
		t.Fatal(err)
	}
	var detail string
	if err := e.conn.QueryRow(`SELECT detail FROM audit_log WHERE action = 'settings.notify_updated'`).Scan(&detail); err != nil ||
		detail != `{"digest_enabled":false,"quiet_from_hour":22,"quiet_to_hour":7}` {
		t.Fatalf("%s %v", detail, err)
	}
	if st, _ := e.svc.Settings(e.ctx); st != next {
		t.Fatalf("%+v", st)
	}
	// 跨午夜和不跨午夜的安静时段。
	at := func(h int) time.Time { return time.Date(2027, 1, 15, h, 30, 0, 0, time.FixedZone("BJ", 8*3600)) }
	for h, want := range map[int]bool{21: false, 22: true, 23: true, 0: true, 6: true, 7: false, 12: false} {
		if _, in := next.quietUntil(at(h)); in != want {
			t.Errorf("%d 点：%v", h, in)
		}
	}
	day := Settings{QuietEnabled: true, QuietFromHour: 12, QuietToHour: 14}
	if end, in := day.quietUntil(at(12)); !in || end.Hour() != 14 {
		t.Fatalf("%v %v", end, in)
	}
}

// 通知列表：按类别、种类、渠道、是否失败筛；翻页；参数检查。
func TestNotificationListFilters(t *testing.T) {
	e := newEnv(t)
	a := e.channel("甲群")
	b := e.channel("乙群", CategorySync)
	n1 := e.notifyNow(KindAccountExpired, Item{AccountLabel: "账号 1"})
	n2 := e.notifyNow(KindSyncFailed, Item{ComponentName: "齿轮工坊"})
	n3 := e.notifyNow(KindSyncFailed, Item{ComponentName: "旅行背包"})
	e.exec(`UPDATE notify_deliveries SET status = 'failed', last_error = 'x' WHERE notification_id = ? AND channel_id = ?`, n2, b)
	e.exec(`UPDATE notify_deliveries SET status = 'expired' WHERE notification_id = ? AND channel_id = ?`, n3, a)
	ids := func(f ListFilter) string {
		t.Helper()
		p, err := e.svc.Notifications(e.ctx, f)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, r := range p.Items {
			out = append(out, string(rune('0'+r.ID)))
		}
		return strings.Join(out, ",")
	}
	for name, c := range map[string]struct {
		f    ListFilter
		want string
	}{
		"全部":       {ListFilter{}, "3,2,1"},
		"类别":       {ListFilter{Category: CategorySync}, "3,2"},
		"种类":       {ListFilter{Kind: KindAccountExpired}, "1"},
		"渠道":       {ListFilter{ChannelID: b}, "3,2"},
		"失败":       {ListFilter{Failed: true}, "3,2"},
		"某个渠道上失败的": {ListFilter{ChannelID: a, Failed: true}, "3"},
	} {
		if got := ids(c.f); got != c.want {
			t.Errorf("%s：%s, want %s", name, got, c.want)
		}
	}
	p, err := e.svc.Notifications(e.ctx, ListFilter{Limit: 2})
	if err != nil || len(p.Items) != 2 || p.NextBeforeID == nil || *p.NextBeforeID != n2 || p.Total != 3 {
		t.Fatalf("第一页：%+v %v", p, err)
	}
	p, err = e.svc.Notifications(e.ctx, ListFilter{Limit: 2, BeforeID: *p.NextBeforeID})
	if err != nil || len(p.Items) != 1 || p.Items[0].ID != n1 || p.NextBeforeID != nil || p.Total != 3 {
		t.Fatalf("第二页：%+v %v", p, err)
	}
	r := p.Items[0]
	if len(r.Deliveries) != 1 || r.Deliveries[0].ChannelName != "甲群" || r.Deliveries[0].Status != "pending" ||
		r.Message.Title != "网易账号登录已失效" || r.Category != CategoryAccount || r.Audience != AudienceGroup {
		t.Fatalf("内容：%+v", r)
	}
	for code, f := range map[string]ListFilter{"invalid_input": {Limit: 101}, "bad_category": {Category: "x"}, "bad_kind": {Kind: "x"}} {
		_, err := e.svc.Notifications(e.ctx, f)
		wantCode(t, err, code)
	}
	if _, err := e.svc.Notifications(e.ctx, ListFilter{BeforeID: -1}); err == nil {
		t.Fatal("负数的翻页位置")
	}
	raw, _ := json.Marshal(r.Items)
	if string(raw) != `[{"account_label":"账号 1"}]` {
		t.Fatalf("内容只带用到的字段：%s", raw)
	}
}

// 手动重发：只重发失败、过期的；可以只发一个渠道；停用的渠道不行；没东西可重发时说清楚。
func TestResend(t *testing.T) {
	e := newEnv(t)
	a := e.channel("甲群")
	b := e.channel("乙群")
	id := e.notifyNow(KindSyncFailed, Item{ComponentName: "齿轮工坊"})
	_, err := e.svc.Resend(e.ctx, id, 0)
	wantCode(t, err, "nothing_to_resend") // 都还在等着发
	_, err = e.svc.Resend(e.ctx, 999, 0)
	wantCode(t, err, "not_found")
	e.exec(`UPDATE notify_deliveries SET status = 'failed', attempts = 6, last_error = 'x' WHERE notification_id = ?`, id)
	if _, err := e.svc.UpdateChannel(e.ctx, b, ChannelPatch{IsActive: ptr(false)}); err != nil {
		t.Fatal(err)
	}
	_, err = e.svc.Resend(e.ctx, id, b)
	wantCode(t, err, "channel_disabled")
	_, err = e.svc.Resend(e.ctx, id, 12345)
	wantCode(t, err, "not_found")
	r, err := e.svc.Resend(e.ctx, id, 0) // 全部：停用的乙群不算
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range r.Deliveries {
		switch d.ChannelID {
		case a:
			if d.Status != "pending" || d.Attempts != 0 || !d.Manual || d.NextAttemptAt != e.clock.Now().Unix() ||
				d.ExpiresAt != e.clock.Now().Add(DeliveryTTL).Unix() {
				t.Fatalf("甲群：%+v", d)
			}
		case b:
			if d.Status != "failed" {
				t.Fatalf("乙群：%+v", d)
			}
		}
	}
	var detail string
	if err := e.conn.QueryRow(`SELECT detail FROM audit_log WHERE action = 'settings.notify_resent'`).Scan(&detail); err != nil ||
		!strings.Contains(detail, `"channel_ids":[1]`) || !strings.Contains(detail, `"kind":"sync_failed"`) {
		t.Fatalf("%s %v", detail, err)
	}
	_, err = e.svc.Resend(e.ctx, id, a)
	wantCode(t, err, "nothing_to_resend")
}

// 定期清理：90 天前的通知连同送达记录删掉。
func TestPrune(t *testing.T) {
	e := newEnv(t)
	ch := e.channel("团队群")
	old := e.notifyNow(KindSyncFailed, Item{ComponentName: "旧"})
	e.clock.Advance(Retention + time.Hour)
	fresh := e.notifyNow(KindSyncFailed, Item{ComponentName: "新"})
	st, err := e.svc.Prune(e.ctx)
	if err != nil || st.Notifications != 1 {
		t.Fatalf("%+v %v", st, err)
	}
	if e.count(`SELECT COUNT(*) FROM notify_deliveries WHERE notification_id = ?`, old) != 0 ||
		e.count(`SELECT COUNT(*) FROM notify_deliveries WHERE notification_id = ? AND channel_id = ?`, fresh, ch) != 1 {
		t.Fatal("送达记录跟着删")
	}
}

// 测试消息失败的说明只给事实（什么失败了、对方的代号），和送达记录的 last_error 同一句；能不能过一会儿再试看 Retryable，
// 不在文字里教人怎么办。
func TestTestMessageFailuresSpeakForTests(t *testing.T) {
	e := newEnv(t)
	ch := e.channel("团队群")
	for _, c := range []struct {
		status    int
		body      string
		code      string
		retryable bool
		want      string
	}{
		{200, `{"code":11232,"msg":"frequency limited"}`, "rate_limited", true, "飞书限流（飞书 11232）"},
		{503, `{}`, "http_status", true, "飞书服务出错（HTTP 503）"},
		{200, `{"code":19024,"msg":"Key Words Not Found"}`, "keyword_mismatch", false, "关键词校验未通过（飞书 19024），关键词必须设成「组件管理平台」"},
		{200, `{"code":19022,"msg":"Ip Not Allowed"}`, "ip_not_allowed", false, "出口 IP 不在白名单（飞书 19022）"},
	} {
		e.feishu.reply(c.status, c.body)
		res, err := e.svc.TestChannel(e.ctx, ch, "frank")
		if err != nil || res.OK || res.Code != c.code || res.Retryable != c.retryable || res.Error != c.want {
			t.Errorf("%s：%+v %v", c.body, res, err)
		}
		for _, guidance := range []string{"请", "稍后", "推荐", "建议"} {
			if strings.Contains(res.Error, guidance) {
				t.Errorf("%s：只给事实，不该有 %q：%q", c.body, guidance, res.Error)
			}
		}
	}
}

// 订了全部类别的渠道，以后新加的类别也收（库里存 ["*"]，接口给展开的清单）；订了具体几类的不收新类别；特意去掉一类
// 再加回来，又是"全部"；库里的清单里有已经不存在的类别时不算、不显示。不指定类别新建的是默认的那几类（具体的清单）。
func TestChannelSubscribedToAllGetsFutureCategories(t *testing.T) {
	e := newEnv(t)
	all := e.channel("全部", allCategories()...)
	some := e.channel("部分", CategoryAccount, CategorySync)
	byDefault := e.channel("默认")
	raw := func(id int64) string {
		var s string
		if err := e.conn.QueryRow(`SELECT categories FROM notify_channels WHERE id = ?`, id).Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	if raw(all) != `["*"]` || raw(some) != `["account","sync"]` || strings.Contains(raw(byDefault), "payout") || raw(byDefault) == `["*"]` {
		t.Fatalf("%s %s %s", raw(all), raw(some), raw(byDefault))
	}
	// 以后加了一个类别
	saved := categories
	categories = append(append([]Category(nil), categories...), Category{"future", "以后的类别", "测试用", true})
	defer func() { categories = saved }()
	if c, err := e.svc.Channel(e.ctx, all); err != nil || !slices.Contains(c.Categories, "future") || len(c.Categories) != len(categories) {
		t.Fatalf("订了全部的收新类别：%+v %v", c, err)
	}
	if c, _ := e.svc.Channel(e.ctx, some); slices.Contains(c.Categories, "future") {
		t.Fatalf("订了具体几类的不收：%+v", c)
	}
	categories = saved
	// 去掉一类、再加回来：又是全部
	keys := allCategories()
	if _, err := e.svc.UpdateChannel(e.ctx, all, ChannelPatch{Categories: &[]string{CategoryAccount}}); err != nil {
		t.Fatal(err)
	}
	if raw(all) != `["account"]` {
		t.Fatal(raw(all))
	}
	if _, err := e.svc.UpdateChannel(e.ctx, all, ChannelPatch{Categories: &keys}); err != nil || raw(all) != `["*"]` {
		t.Fatalf("%s %v", raw(all), err)
	}
	// 库里有已经不存在的类别（改了名、删了）：不算、不显示
	e.exec(`UPDATE notify_channels SET categories = '["account","gone_category"]' WHERE id = ?`, some)
	if c, _ := e.svc.Channel(e.ctx, some); strings.Join(c.Categories, ",") != "account" {
		t.Fatalf("%+v", c.Categories)
	}
}
