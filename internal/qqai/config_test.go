package qqai

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"arris/internal/apperr"
	"arris/internal/secret"
)

func wantAppErr(t *testing.T, err error, status int, code string) {
	t.Helper()
	ae, ok := apperr.As(err)
	if !ok || ae.Status != status || ae.Code != code {
		t.Fatalf("应为 %d %s：%v", status, code, err)
	}
}

// auditRows 是某个动作的审计详情（旧的在前）。
func (e *env) auditRows(action string) []string {
	e.t.Helper()
	rows, err := e.conn.Query(`SELECT COALESCE(detail, '') FROM audit_log WHERE action = ? ORDER BY id`, action)
	if err != nil {
		e.t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var d string
		if err := rows.Scan(&d); err != nil {
			e.t.Fatal(err)
		}
		out = append(out, d)
	}
	return out
}

func (e *env) status() *Status {
	e.t.Helper()
	st, err := e.svc.Status(e.ctx)
	if err != nil {
		e.t.Fatal(err)
	}
	return st
}

// 保存：版本号对不上不写；第一次保存取默认值；密钥只说设没设，和地址一起封进密文；启用必须测试通过；改了模型配置自动停用、
// 要重新测；什么都没变时不写库、不写审计；审计里只有字段名。
func TestSaveRules(t *testing.T) {
	e := newEnv(t)
	st := e.status()
	if st.Configured || st.Revision != 0 || st.Enabled || st.HasAPIKey || st.Tested || st.LastTest != nil || st.Thinking != ThinkingDefault ||
		st.TokenParam != TokenParamMaxTokens || st.MaxTokens != 96 || st.TimeoutSeconds != 4 || st.Runtime.State != RuntimeOff {
		t.Fatalf("没配置：%+v", st)
	}
	err := e.svc.Save(e.ctx, Input{ExpectedRevision: 3, BaseURL: ptr(fakeBase)}, e.admin)
	wantAppErr(t, err, http.StatusConflict, "qq_ai_revision_conflict")
	if e.count(`SELECT COUNT(*) FROM qq_ai`) != 0 || e.count(`SELECT COUNT(*) FROM audit_log`) != 0 {
		t.Fatal("版本号对不上时不该写")
	}
	e.mustSave(Input{BaseURL: ptr(fakeBase + "/"), Model: ptr(testMod), APIKey: ptr(testKey)})
	st = e.status()
	if !st.Configured || st.Revision != 1 || st.BaseURL != fakeBase || st.Model != testMod || !st.HasAPIKey || st.Tested || st.Enabled {
		t.Fatalf("第一次保存：%+v", st)
	}
	if got := e.auditRows(ActionUpdated); len(got) != 1 || got[0] != `{"created":true,"fields":["base_url","model"],"revision":1}` {
		t.Fatalf("审计：%v", got)
	}
	if got := e.auditRows(ActionKeyReplaced); len(got) != 1 || got[0] != `{"revision":1}` {
		t.Fatalf("审计：%v", got)
	}
	var enc string
	if err := e.conn.QueryRow(`SELECT key_enc FROM qq_ai`).Scan(&enc); err != nil || strings.Contains(enc, testKey) {
		t.Fatalf("密文：%v", err)
	}
	raw, err := e.box.Decrypt(enc, PurposeKey)
	if err != nil || string(raw) != `{"base_url":"`+fakeBase+`","api_key":"`+testKey+`"}` {
		t.Fatalf("密文里应封着地址和密钥：%s %v", raw, err)
	}

	// 启用必须测试通过。
	wantAppErr(t, e.save(Input{Enabled: ptr(true)}), http.StatusConflict, "qq_ai_untested")
	e.model.answer(intentJSON("flow"))
	if res, err := e.svc.Test(e.ctx, 1, e.admin); err != nil || !res.OK || res.Code != CodeOK || res.Revision != 1 || res.UpstreamStatus != 200 {
		t.Fatalf("测试连接：%+v %v", res, err)
	}
	st = e.status()
	if !st.Tested || st.LastTest == nil || !st.LastTest.OK || !st.LastTest.Current || st.LastTest.Revision != 1 || st.Revision != 1 {
		t.Fatalf("测试之后（不改版本号）：%+v %+v", st, st.LastTest)
	}
	e.mustSave(Input{Enabled: ptr(true)})
	if st = e.status(); !st.Enabled || st.Revision != 2 || st.Runtime.State != RuntimeOK {
		t.Fatalf("启用：%+v", st)
	}
	if got := e.auditRows(ActionEnabled); len(got) != 1 || got[0] != `{"revision":2}` {
		t.Fatalf("审计：%v", got)
	}
	// 什么都没变：不写。
	before := e.count(`SELECT COUNT(*) FROM audit_log`)
	e.mustSave(Input{Enabled: ptr(true), BaseURL: ptr(fakeBase), Model: ptr(testMod), APIKey: ptr(testKey), MaxTokens: ptr(96)})
	if e.revision() != 2 || e.count(`SELECT COUNT(*) FROM audit_log`) != before {
		t.Fatal("没变就不该写")
	}

	// 改模型配置：自动停用，要重新测。同一个请求里要启用：409，什么都没改。
	wantAppErr(t, e.save(Input{Model: ptr("deepseek-pro"), Enabled: ptr(true)}), http.StatusConflict, "qq_ai_untested")
	if st = e.status(); st.Model != testMod || !st.Enabled {
		t.Fatalf("409 时不该改：%+v", st)
	}
	e.mustSave(Input{Model: ptr("deepseek-pro"), TimeoutSeconds: ptr(6), Thinking: ptr(ThinkingDeepSeekOff)})
	st = e.status()
	if st.Enabled || st.Tested || st.LastTest == nil || st.LastTest.Current || st.Runtime.State != RuntimeOff || st.Revision != 3 {
		t.Fatalf("改了模型配置：%+v", st)
	}
	if got := e.auditRows(ActionUpdated); got[len(got)-1] != `{"fields":["model","thinking","timeout_seconds"],"revision":3}` {
		t.Fatalf("审计：%v", got)
	}
	if got := e.auditRows(ActionDisabled); len(got) != 1 || got[0] != `{"reason":"config_changed","revision":3}` {
		t.Fatalf("审计：%v", got)
	}

	// 改地址：原来有密钥时必须重新给或者清掉；旧密钥不跟着去新地址。
	wantAppErr(t, e.save(Input{BaseURL: ptr("https://api.deepseek.com")}), http.StatusBadRequest, "qq_ai_key_required")
	wantAppErr(t, e.save(Input{APIKey: ptr(testKey), ClearAPIKey: true}), http.StatusBadRequest, "bad_api_key")
	e.mustSave(Input{BaseURL: ptr("https://api.deepseek.com"), ClearAPIKey: true})
	if st = e.status(); st.HasAPIKey || st.BaseURL != "https://api.deepseek.com" {
		t.Fatalf("改地址并清密钥：%+v", st)
	}
	if got := e.auditRows(ActionKeyCleared); len(got) != 1 {
		t.Fatalf("审计：%v", got)
	}
	wantAppErr(t, e.save(Input{Enabled: ptr(true)}), http.StatusConflict, "qq_ai_incomplete")
	e.mustSave(Input{BaseURL: ptr(fakeBase), APIKey: ptr(testKey + "2")}) // 没有旧密钥：改地址不用重填，这里顺便给了新的
	if st = e.status(); !st.HasAPIKey {
		t.Fatalf("新密钥：%+v", st)
	}

	// 输入不对：说清是哪一项，什么都不改。
	rev := e.revision()
	for _, c := range []struct {
		in   Input
		code string
	}{
		{Input{BaseURL: ptr("http://x.example.com")}, "bad_base_url"},
		{Input{Model: ptr("")}, "bad_model"},
		{Input{Model: ptr("有中文")}, "bad_model"},
		{Input{Model: ptr(strings.Repeat("m", MaxModelLen+1))}, "bad_model"},
		{Input{APIKey: ptr("")}, "bad_api_key"},
		{Input{APIKey: ptr("has space")}, "bad_api_key"},
		{Input{APIKey: ptr("密钥")}, "bad_api_key"},
		{Input{APIKey: ptr(strings.Repeat("k", MaxKeyLen+1))}, "bad_api_key"},
		{Input{MaxTokens: ptr(63)}, "bad_max_tokens"},
		{Input{MaxTokens: ptr(257)}, "bad_max_tokens"},
		{Input{TimeoutSeconds: ptr(0)}, "bad_timeout"},
		{Input{TimeoutSeconds: ptr(9)}, "bad_timeout"},
		{Input{Thinking: ptr("custom")}, "bad_thinking"},
		{Input{TokenParam: ptr("max_output_tokens")}, "bad_token_param"},
	} {
		wantAppErr(t, e.save(c.in), http.StatusBadRequest, c.code)
	}
	if e.revision() != rev {
		t.Fatal("输入不对时不该改")
	}
	for _, row := range append(append(e.auditRows(ActionUpdated), e.auditRows(ActionKeyReplaced)...), e.auditRows(ActionKeyCleared)...) {
		if strings.Contains(row, "MARKED") || strings.Contains(row, "example") || strings.Contains(row, "deepseek") {
			t.Fatalf("审计里不该有值：%s", row)
		}
	}
}

// 密钥封着的地址和现在的地址对不上（密文被错配）、服务器密钥换过：都当没有密钥；测试连接回 key_unreadable，不出网。
func TestKeyBoundToItsAddress(t *testing.T) {
	e := newEnv(t)
	e.mustSave(Input{BaseURL: ptr(fakeBase), Model: ptr(testMod), APIKey: ptr(testKey)})
	other, err := e.svc.seal("https://api.other.example.com", testKey)
	if err != nil {
		t.Fatal(err)
	}
	e.exec(`UPDATE qq_ai SET key_enc = ?`, other)
	if st := e.status(); st.HasAPIKey {
		t.Fatalf("地址对不上：%+v", st)
	}
	e.model.answer(intentJSON("flow"))
	res, err := e.svc.Test(e.ctx, e.revision(), e.admin)
	if err != nil || res.OK || res.Code != CodeKeyUnreadable || e.model.calls.Load() != 0 {
		t.Fatalf("%+v %v，请求 %d", res, err, e.model.calls.Load())
	}
	wrong, _ := secret.New("another-server-key-0123456789")
	sealedWrong, _ := (&Service{box: wrong}).seal(fakeBase, testKey)
	e.exec(`UPDATE qq_ai SET key_enc = ?`, sealedWrong)
	if st := e.status(); st.HasAPIKey {
		t.Fatalf("服务器密钥换过：%+v", st)
	}
}

// 测试连接：版本号、配置齐不齐在本地先拦（不出网、不算次数）；用保存着的配置做一次合成补全，请求和运行时同一个样子；结果
// 只给本地的代号；同一个管理员 10 分钟最多 3 次；测试失败不撤销之前通过的那次（已经启用的不停用）。
func TestTestConnection(t *testing.T) {
	e := newEnv(t)
	wantAppErr(t, func() error { _, err := e.svc.Test(e.ctx, 0, e.admin); return err }(), http.StatusConflict, "qq_ai_incomplete")
	e.mustSave(Input{BaseURL: ptr(fakeBase), Model: ptr(testMod)})
	wantAppErr(t, func() error { _, err := e.svc.Test(e.ctx, 1, e.admin); return err }(), http.StatusConflict, "qq_ai_incomplete")
	e.mustSave(Input{APIKey: ptr(testKey), Thinking: ptr(ThinkingDeepSeekOff), TokenParam: ptr(TokenParamMaxCompletionTokens),
		MaxTokens: ptr(80)})
	wantAppErr(t, func() error { _, err := e.svc.Test(e.ctx, 1, e.admin); return err }(), http.StatusConflict, "qq_ai_revision_conflict")
	if e.model.calls.Load() != 0 {
		t.Fatal("本地拦下的不该出网")
	}

	e.model.answer(intentJSON("flow"))
	res, err := e.svc.Test(e.ctx, 2, e.admin)
	if err != nil || !res.OK {
		t.Fatalf("%+v %v", res, err)
	}
	req := e.model.lastRequest()
	if req.Method != http.MethodPost || req.URL.Path != fakePath || req.URL.RawQuery != "" || req.Header.Get("Authorization") != "Bearer "+testKey ||
		req.Header.Get("Accept-Encoding") != "" || req.Host != fakeHost {
		t.Fatalf("请求：%s %s %v", req.Method, req.URL, req.Header)
	}
	var body map[string]json.RawMessage
	if err := json.Unmarshal(e.model.last(), &body); err != nil {
		t.Fatal(err)
	}
	if keys := sortedKeys(body); keys != "max_completion_tokens,messages,model,stream,thinking" {
		t.Fatalf("请求体的键：%s", keys)
	}
	if string(body["thinking"]) != `{"type":"disabled"}` || string(body["max_completion_tokens"]) != "80" || string(body["stream"]) != "false" {
		t.Fatalf("请求体：%s", e.model.last())
	}
	var msgs []chatMessage
	_ = json.Unmarshal(body["messages"], &msgs)
	if len(msgs) != 2 || msgs[0].Role != "system" || msgs[0].Content != SystemPrompt || msgs[1].Role != "user" ||
		msgs[1].Content != `{"today":"2026-12-08","weekday":"周二","text":"今天一共卖了几单","components":[]}` {
		t.Fatalf("消息：%+v", msgs)
	}
	e.mustSave(Input{Enabled: ptr(true)})

	// 各种不对的结果：只有本地代号；失败不撤销之前通过的那次。
	for _, c := range []struct {
		handler func(w http.ResponseWriter, r *http.Request, body []byte)
		code    string
		status  int
	}{
		{func(w http.ResponseWriter, _ *http.Request, _ []byte) { writeCompletion(w, intentJSON("none"), "stop") }, CodeInvalidIntent, 200},
		{func(w http.ResponseWriter, _ *http.Request, _ []byte) {
			writeCompletion(w, "```json\n"+intentJSON("flow")+"\n```", "stop")
		}, CodeBadResponse, 200},
		{func(w http.ResponseWriter, _ *http.Request, _ []byte) { writeCompletion(w, `{"intent":"to`, "length") }, CodeTruncated, 200},
		{func(w http.ResponseWriter, _ *http.Request, _ []byte) {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":{"message":"Incorrect API key provided: ` + testKey + `"}}`))
		}, CodeAuth, 401},
	} {
		e.svc.tests = map[int64][]time.Time{}
		e.model.set(c.handler)
		res, err := e.svc.Test(e.ctx, e.revision(), e.admin)
		if err != nil || res.OK || res.Code != c.code || res.UpstreamStatus != c.status {
			t.Fatalf("%s：%+v %v", c.code, res, err)
		}
		if st := e.status(); !st.Enabled || !st.Tested || st.LastTest.OK || st.LastTest.Code != c.code {
			t.Fatalf("%s 之后：%+v %+v", c.code, st, st.LastTest)
		}
	}
	// 鉴权失败让运行时暂停；之后测试通过就恢复。
	if st := e.status(); st.Runtime.State != RuntimePaused || st.Runtime.Code != CodeAuth {
		t.Fatalf("运行时：%+v", st.Runtime)
	}
	e.svc.tests = map[int64][]time.Time{}
	e.model.answer(intentJSON("flow"))
	if res, _ := e.svc.Test(e.ctx, e.revision(), e.admin); !res.OK {
		t.Fatalf("%+v", res)
	}
	if st := e.status(); st.Runtime.State != RuntimeOK {
		t.Fatalf("测试通过后应恢复：%+v", st.Runtime)
	}
	rows := e.auditRows(ActionTested)
	var last map[string]any
	if err := json.Unmarshal([]byte(rows[len(rows)-1]), &last); err != nil || last["code"] != "ok" || last["upstream_status"] != float64(200) {
		t.Fatalf("审计：%v", rows)
	}
	for _, row := range rows {
		if strings.Contains(row, "MARKED") || strings.Contains(row, "Incorrect") {
			t.Fatalf("审计里不该有上游的原文：%s", row)
		}
	}

	// 同一个管理员 10 分钟最多 3 次；别人不受影响；过了窗口又能测。
	e.svc.tests = map[int64][]time.Time{}
	for range TestsPerAdmin {
		if _, err := e.svc.Test(e.ctx, e.revision(), e.admin); err != nil {
			t.Fatal(err)
		}
		e.clock.Advance(time.Minute)
	}
	calls := e.model.calls.Load()
	_, err = e.svc.Test(e.ctx, e.revision(), e.admin)
	wantAppErr(t, err, http.StatusTooManyRequests, "qq_ai_test_limited")
	var re *RetryError
	if !errors.As(err, &re) || re.RetryAfterSeconds() != 7*60 || e.model.calls.Load() != calls {
		t.Fatalf("限次：%v", err)
	}
	e.exec(`INSERT INTO users (id, username, display_name, password_hash, created_at, updated_at) VALUES (900, 'other', 'O', 'h', 0, 0)`)
	if _, err := e.svc.Test(e.ctx, e.revision(), Actor{UserID: 900, Username: "other"}); err != nil {
		t.Fatalf("别的管理员：%v", err)
	}
	e.clock.Advance(7 * time.Minute)
	if _, err := e.svc.Test(e.ctx, e.revision(), e.admin); err != nil {
		t.Fatalf("过了窗口：%v", err)
	}
}

// 测试期间配置换了代：结果不记到新配置上（审计照记）。
func TestTestResultOfAnOldProfileIsNotStored(t *testing.T) {
	e := newEnv(t)
	e.mustSave(Input{BaseURL: ptr(fakeBase), Model: ptr(testMod), APIKey: ptr(testKey)})
	e.model.set(func(w http.ResponseWriter, _ *http.Request, _ []byte) {
		e.exec(`UPDATE qq_ai SET profile = profile + 1, revision = revision + 1`)
		writeCompletion(w, intentJSON("flow"), "stop")
	})
	res, err := e.svc.Test(e.ctx, 1, e.admin)
	if err != nil || !res.OK {
		t.Fatalf("%+v %v", res, err)
	}
	if st := e.status(); st.Tested || st.LastTest != nil {
		t.Fatalf("不该记到新配置上：%+v", st)
	}
	if len(e.auditRows(ActionTested)) != 1 {
		t.Fatal("审计照记")
	}
}

func sortedKeys(m map[string]json.RawMessage) string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	for i := range keys {
		for j := i + 1; j < len(keys); j++ {
			if keys[j] < keys[i] {
				keys[i], keys[j] = keys[j], keys[i]
			}
		}
	}
	return strings.Join(keys, ",")
}
