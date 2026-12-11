package qqbot

import (
	"encoding/json"
	"math/rand/v2"
	"reflect"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

// 规格第 2、6 节的完整帧（照抄，都能独立送进解码器）。
var specFrames = map[string]string{
	"A1":  `{"op":10,"d":{"heartbeat_interval":45000}}`,
	"A3":  `{"op":0,"s":1,"t":"READY","d":{"version":1,"session_id":"session-A","user":{"id":"bot-1","username":"测试机器人","bot":true},"shard":[0,1]}}`,
	"A4":  `{"op":0,"id":"evt-2","s":2,"t":"GROUP_AT_MESSAGE_CREATE","d":{"id":"msg-2","group_openid":"g1","author":{"member_openid":"u1","id":"u1"},"content":" /今日流水 ","timestamp":"2026-12-08T09:00:00+08:00","message_type":0}}`,
	"ACK": `{"op":11}`,
	"R7":  `{"op":7}`,
	"B3":  `{"op":0,"s":3,"t":"GROUP_MSG_REJECT","id":"evt-3","d":{"group_openid":"g1","op_member_openid":"u1","timestamp":1796691600}}`,
	"B4":  `{"op":0,"s":4,"t":"RESUMED","d":""}`,
	"I9f": `{"op":9,"d":false}`,
	"I9t": `{"op":9,"d":true}`,
	"gm":  `{"op":0,"id":"ev-gm","s":11,"t":"GROUP_AT_MESSAGE_CREATE","d":{"id":"mg11","author":{"id":"u11","member_openid":"u11","member_role":"member","member_nickname":"测试员","username":"测试","bot":false},"group_openid":"g1","content":" /今日流水 ","timestamp":"2026-12-08T09:00:00+08:00","message_type":0,"message_scene":{"source":"default","ext":["msg_idx=idx11"]}}}`,
	"cm":  `{"op":0,"id":"ev-cm","s":12,"t":"C2C_MESSAGE_CREATE","d":{"id":"mc12","author":{"id":"p12","user_openid":"p12","username":"","union_openid":"","bot":false},"content":"/帮助","timestamp":"2026-12-08T09:01:00+08:00","message_type":0,"message_scene":{"source":"default","ext":["msg_idx=idx12"]}}}`,
	"ga":  `{"op":0,"id":"ev-ga","s":13,"t":"GROUP_ADD_ROBOT","d":{"timestamp":1796691600,"group_openid":"g1","op_member_openid":"u1"}}`,
	"gd":  `{"op":0,"id":"ev-gd","s":14,"t":"GROUP_DEL_ROBOT","d":{"timestamp":1796691660,"group_openid":"g1","op_member_openid":"u2","union_group_openid":"ug1"}}`,
	"gr":  `{"op":0,"id":"ev-gr","s":15,"t":"GROUP_MSG_RECEIVE","d":{"timestamp":1796691720,"group_openid":"g1","op_member_openid":"u1"}}`,
	"gx":  `{"op":0,"id":"ev-gx","s":16,"t":"GROUP_MSG_REJECT","d":{"timestamp":1796691780,"group_openid":"g1","op_member_openid":"u1"}}`,
	"fa":  `{"op":0,"id":"ev-fa","s":17,"t":"FRIEND_ADD","d":{"timestamp":1796691800,"openid":"p1","scene":2003,"scene_param":"source-A","short_code":"demo-code","author":{"union_openid":"up1"}}}`,
	"fd":  `{"op":0,"id":"ev-fd","s":18,"t":"FRIEND_DEL","d":{"timestamp":1796691810,"openid":"p1"}}`,
	"cr":  `{"op":0,"id":"ev-cr","s":19,"t":"C2C_MSG_RECEIVE","d":{"timestamp":1796691820,"openid":"p1"}}`,
	"cx":  `{"op":0,"id":"ev-cx","s":20,"t":"C2C_MSG_REJECT","d":{"timestamp":1796691830,"openid":"p1"}}`,
	"ix1": `{"op":0,"id":"INTERACTION_CREATE:ix21","s":21,"t":"INTERACTION_CREATE","d":{"id":"ix21","type":11,"scene":"group","chat_type":1,"timestamp":"2026-12-08T09:10:00+08:00","group_openid":"g1","group_member_openid":"u1","data":{"type":11,"resolved":{"button_id":"today","button_data":"today"}},"version":1,"application_id":"10001"}}`,
	"ix2": `{"op":0,"id":"INTERACTION_CREATE:ix22","s":22,"t":"INTERACTION_CREATE","d":{"id":"ix22","type":11,"scene":"c2c","chat_type":2,"timestamp":"2026-12-08T09:11:00+08:00","user_openid":"p1","data":{"type":11,"resolved":{"button_id":"help","button_data":"help"}},"version":1,"application_id":"10001"}}`,
}

var testNow = time.Date(2026, 12, 8, 1, 30, 0, 0, time.UTC)

func mustEvent(t *testing.T, key string) *Event {
	t.Helper()
	f, ok := parseFrame([]byte(specFrames[key]))
	if !ok || f.Op != 0 {
		t.Fatalf("%s 解不开", key)
	}
	ev := parseEvent(f, testNow)
	if len(ev.Problems) != 0 {
		t.Errorf("%s：%v", key, ev.Problems)
	}
	return ev
}

func TestControlFrames(t *testing.T) {
	for key, op := range map[string]int{"A1": 10, "ACK": 11, "R7": 7, "I9f": 9, "I9t": 9} {
		f, ok := parseFrame([]byte(specFrames[key]))
		if !ok || f.Op != op || f.HasS {
			t.Errorf("%s：%+v", key, f)
		}
	}
	if f, _ := parseFrame([]byte(specFrames["I9t"])); boolField(f.D) != "true" {
		t.Error("op 9 true")
	}
	for _, bad := range []string{``, `[]`, `{"op":"0"}`, `{"op":1.5}`, `{"d":1}`, `{"op":-1}`, `{"op":0`, `null`} {
		if _, ok := parseFrame([]byte(bad)); ok {
			t.Errorf("%q 应解不开", bad)
		}
	}
	// s：缺失、null、字符串、小数都当没有（不能当 0 覆盖恢复点）
	for _, raw := range []string{`{"op":0}`, `{"op":0,"s":null}`, `{"op":0,"s":"3"}`, `{"op":0,"s":3.0}`, `{"op":0,"s":-2}`} {
		if f, ok := parseFrame([]byte(raw)); !ok || f.HasS {
			t.Errorf("%s：%+v", raw, f)
		}
	}
	if f, _ := parseFrame([]byte(`{"op":0,"s":0}`)); !f.HasS || f.S != 0 {
		t.Error("s=0 是存在的")
	}
	if string(heartbeatFrame(0, false)) != `{"op":1,"d":null}` || string(heartbeatFrame(2, true)) != `{"op":1,"d":2}` {
		t.Error("心跳帧")
	}
	var id map[string]any
	_ = json.Unmarshal(identifyFrame("TOK", IntentGroupAndC2C|IntentInteraction), &id)
	if !sameJSON(string(identifyFrame("TOK", IntentGroupAndC2C|IntentInteraction)), `{"op":2,"d":{"token":"QQBot TOK","intents":100663296,"shard":[0,1]}}`) {
		t.Errorf("%v", id)
	}
	if !sameJSON(string(resumeFrame("TOK", "session-A", 2)), `{"op":6,"d":{"token":"QQBot TOK","session_id":"session-A","seq":2}}`) {
		t.Error("resume")
	}
}

func TestSpecEventExamples(t *testing.T) {
	ev := mustEvent(t, "A3")
	if r := ev.Ready; r == nil || r.SessionID != "session-A" || r.Version != 1 || r.BotID != "bot-1" || !r.Bot || r.Shard != [2]int{0, 1} {
		t.Errorf("READY：%+v", r)
	}
	if ev := mustEvent(t, "B4"); ev.Type != EventResumed || ev.Seq != 4 {
		t.Errorf("RESUMED：%+v", ev)
	}

	ev = mustEvent(t, "gm")
	m := ev.Message
	if m == nil || m.Scene != SceneGroup || m.ID != "mg11" || m.GroupOpenID != "g1" || m.SenderID() != "u11" || m.Author.MemberRole != "member" ||
		m.Author.MemberNickname != "测试员" || m.Content != " /今日流水 " || m.MsgIdx != "idx11" || m.Source != "default" ||
		!m.HasMessageType || m.MessageType != 0 || m.MsgSeqKind != "" || ev.ID != "ev-gm" {
		t.Fatalf("群消息：%+v", m)
	}
	if !m.Timestamp.Equal(time.Date(2026, 12, 8, 1, 0, 0, 0, time.UTC)) {
		t.Errorf("时间：%v", m.Timestamp)
	}
	a, ok := ev.ReplyAnchor()
	if !ok || a.Target != "g1" || a.MsgID != "mg11" || a.EventID != "ev-gm" || a.MaxReplies != 5 || a.Estimated ||
		!a.Deadline.Equal(m.Timestamp.Add(time.Hour)) {
		t.Errorf("锚点：%+v", a)
	}
	if msg := a.Message("好", 2); msg.ReplyTo != "mg11" || msg.Seq != 2 {
		t.Errorf("%+v", msg)
	}
	if !a.Expired(m.Timestamp.Add(time.Hour), 1) || a.Expired(m.Timestamp.Add(59*time.Minute), 5) || !a.Expired(m.Timestamp, 6) {
		t.Error("时效、次数")
	}
	if m.Key() == "" || ev.Key() == "" || m.Key() == ev.Key() {
		t.Error("去重键")
	}

	ev = mustEvent(t, "cm")
	m = ev.Message
	if m == nil || m.Scene != SceneC2C || m.Target() != "p12" || m.SenderID() != "p12" || m.MsgIdx != "idx12" || m.Content != "/帮助" {
		t.Fatalf("单聊：%+v", m)
	}
	if a, ok := ev.ReplyAnchor(); !ok || a.MaxReplies != 4 || a.Target != "p12" {
		t.Errorf("%+v", a)
	}

	for key, want := range map[string]GroupEvent{
		"ga": {GroupOpenID: "g1", OpMemberOpenID: "u1", Timestamp: time.Unix(1796691600, 0)},
		"gd": {GroupOpenID: "g1", OpMemberOpenID: "u2", UnionGroupOpenID: "ug1", Timestamp: time.Unix(1796691660, 0)},
		"gr": {GroupOpenID: "g1", OpMemberOpenID: "u1", Timestamp: time.Unix(1796691720, 0)},
		"gx": {GroupOpenID: "g1", OpMemberOpenID: "u1", Timestamp: time.Unix(1796691780, 0)},
		"B3": {GroupOpenID: "g1", OpMemberOpenID: "u1", Timestamp: time.Unix(1796691600, 0)},
	} {
		if ev := mustEvent(t, key); ev.Group == nil || !reflect.DeepEqual(*ev.Group, want) {
			t.Errorf("%s：%+v", key, ev.Group)
		}
	}
	fa := mustEvent(t, "fa").Friend
	if fa == nil || fa.OpenID != "p1" || fa.Scene != 2003 || !fa.HasScene || fa.SceneParam != "source-A" || fa.ShortCode != "demo-code" || fa.UnionOpenID != "up1" {
		t.Errorf("FRIEND_ADD：%+v", fa)
	}
	for _, key := range []string{"fd", "cr", "cx"} {
		if fe := mustEvent(t, key).Friend; fe == nil || fe.OpenID != "p1" || fe.Timestamp.IsZero() || fe.HasScene {
			t.Errorf("%s：%+v", key, fe)
		}
	}
	ix := mustEvent(t, "ix1")
	if in := ix.Interaction; in == nil || in.ID != "ix21" || ix.ID != "INTERACTION_CREATE:ix21" || !in.NeedsAck() || !in.SceneConsistent() ||
		in.GroupMemberOpenID != "u1" || in.ButtonData != "today" || in.DataType != 11 || in.ApplicationID != "10001" {
		t.Errorf("按钮：%+v", in)
	}
	if in := mustEvent(t, "ix2").Interaction; in == nil || in.UserOpenID != "p1" || in.Scene != "c2c" || !in.SceneConsistent() {
		t.Errorf("%+v", in)
	}
	if (&Interaction{Scene: "group", ChatType: 2, HasChatType: true}).SceneConsistent() {
		t.Error("场景冲突")
	}
}

func TestMessageExtrasAndTolerance(t *testing.T) {
	raw := `{"op":0,"s":5,"t":"GROUP_AT_MESSAGE_CREATE","d":{"id":"m","group_openid":"g","author":{"member_openid":"u","id":"u"},"content":"x",` +
		`"timestamp":"2026-12-08T09:00:00.5+08:00","message_type":103,"msg_seq":7,"extra":true,` +
		`"message_scene":{"source":"default","ext":["msg_idx=a=b","ref_msg_idx=REF","auth_token=SECRET-AUTH","bad"]},` +
		`"attachments":[{"url":"https://x/y.png","filename":"y.png","content_type":"image/png","size":10,"width":2,"height":3},"oops"],` +
		`"mentions":[{"member_openid":"u2","scope":"single","bot":false,"is_you":false}],` +
		`"ark_data":{"prompt":"p","ark_type":"t","fields":{"title":"T","n":1}},` +
		`"msg_elements":[{"msg_idx":"e1","message_type":0,"content":"引用","msg_elements":[{"content":"更深"}]}]}}`
	f, _ := parseFrame([]byte(raw))
	ev := parseEvent(f, testNow)
	m := ev.Message
	if m.MsgIdx != "a=b" || m.RefMsgIdx != "REF" || m.MessageType != 103 || m.MsgSeq != "7" || m.MsgSeqKind != "number" {
		t.Errorf("%+v", m)
	}
	if strings.Contains(strings.Join(m.ExtKeys, ","), "SECRET") || !strings.Contains(strings.Join(m.ExtKeys, ","), "auth_token") {
		t.Errorf("auth_token 的值要丢掉：%v", m.ExtKeys)
	}
	if len(m.Attachments) != 1 || m.Attachments[0].Height != 3 || len(m.Mentions) != 1 || m.Mentions[0].Scope != "single" ||
		m.Ark == nil || m.Ark.Fields["title"] != "T" || len(m.Elements) != 1 || len(m.Elements[0].Elements) != 1 {
		t.Errorf("%+v", m)
	}
	if len(ev.Problems) != 1 || !strings.Contains(ev.Problems[0], "attachments") {
		t.Errorf("%v", ev.Problems)
	}
	// 缺 d.id：不能回复
	f, _ = parseFrame([]byte(`{"op":0,"t":"GROUP_AT_MESSAGE_CREATE","d":{"group_openid":"g","author":{"member_openid":"u"},"content":"x"}}`))
	ev = parseEvent(f, testNow)
	if _, ok := ev.ReplyAnchor(); ok || ev.Message.Key() != "" || ev.Key() != "" {
		t.Error("缺 d.id 不回复")
	}
	// 缺时间：按收到的时刻，标出是估计的
	f, _ = parseFrame([]byte(`{"op":0,"t":"C2C_MESSAGE_CREATE","d":{"id":"m","author":{"user_openid":"p"},"content":""}}`))
	ev = parseEvent(f, testNow)
	if a, ok := ev.ReplyAnchor(); !ok || !a.Estimated || !a.Deadline.Equal(testNow.Add(time.Hour)) {
		t.Errorf("%+v", a)
	}
	// 编号里有控制字符、斜杠后的路径注入
	f, _ = parseFrame([]byte(`{"op":0,"t":"GROUP_AT_MESSAGE_CREATE","id":"a\nb","d":{"id":"x y","group_openid":"g","author":{"member_openid":"u"},"content":"","timestamp":"2026-12-08T09:00:00+08:00"}}`))
	ev = parseEvent(f, testNow)
	if ev.ID != "" || ev.Message.ID != "" || len(ev.Problems) != 3 {
		t.Errorf("%+v %v", ev, ev.Problems)
	}
}

func TestFields(t *testing.T) {
	fs := Fields(json.RawMessage(specFrames["gm"]))
	text := FormatFields(fs)
	for _, want := range []string{"d.author.member_nickname:string", "d.message_scene.ext[]:string", "d.message_type:int", "op:int", "s:int"} {
		if !strings.Contains(text, want) {
			t.Errorf("缺 %s：%s", want, text)
		}
	}
	for _, leak := range []string{"测试员", "u11", "mg11", "idx11", "今日流水"} {
		if strings.Contains(text, leak) {
			t.Errorf("结构里不该有取值 %s", leak)
		}
	}
	for _, f := range fs {
		if f.Path == "d.content" && f.Len != 7 {
			t.Errorf("长度按字数：%+v", f)
		}
	}
	if got := FormatFields(Fields(json.RawMessage(`{"中文键":1,"a b":2,"ok_1":1.5}`))); got != ".:object, ?:int, ok_1:number" {
		t.Errorf("%s", got)
	}
	if got := Fields(json.RawMessage(`{`)); got[0].Type != "invalid" {
		t.Errorf("%v", got)
	}
}

// ───────────────────────── 随机输入 ─────────────────────────

func ru(c rune) string { return string(c) }

var oddPieces = []string{ru(0x23a), ru(0x1f600), ru(0x202e), ru(0xfeff), ru(0xfffd), "\x00", "\n", string([]byte{0xff}),
	string([]byte{0xe2, 0x80}), `\ud800`, `\u0000`, "齿轮", "=", "msg_idx="}

func randomFrom(r *rand.Rand, pieces []string, n int) string {
	var b strings.Builder
	for range r.IntN(n + 1) {
		b.WriteString(pieces[r.IntN(len(pieces))])
	}
	return b.String()
}

func randomJSONValue(r *rand.Rand) any {
	switch r.IntN(9) {
	case 0:
		return nil
	case 1:
		return r.IntN(2) == 0
	case 2:
		return []any{1.5, -1, 1e300, 0, 99999999999999999999.0}[r.IntN(5)]
	case 3:
		return []any{}
	case 4:
		return map[string]any{}
	case 5:
		return json.Number([]string{"1e400", "-0", "12345678901234567890", "3", "-9223372036854775809"}[r.IntN(5)])
	default:
		return randomFrom(r, append([]string{"g1", "u1", "2026-12-08T09:00:00+08:00", "msg_idx=1", " ", ""}, oddPieces...), 3)
	}
}

func mutate(r *rand.Rand, v any, depth int) any {
	if depth > 5 {
		return v
	}
	switch x := v.(type) {
	case map[string]any:
		for k, child := range x {
			switch r.IntN(8) {
			case 0:
				x[k] = randomJSONValue(r)
			case 1:
				delete(x, k)
			default:
				x[k] = mutate(r, child, depth+1)
			}
		}
		if r.IntN(6) == 0 {
			x[randomFrom(r, []string{"id", "s", "t", "op", "d", "author", "ext", "x", "中"}, 1)] = randomJSONValue(r)
		}
	case []any:
		for i := range x {
			if r.IntN(5) == 0 {
				x[i] = randomJSONValue(r)
			} else {
				x[i] = mutate(r, x[i], depth+1)
			}
		}
		if r.IntN(4) == 0 && len(x) > 0 {
			x = append(x, x[0])
		}
		return x
	}
	return v
}

func mutated(t *testing.T, r *rand.Rand, sample string, n int) [][]byte {
	t.Helper()
	out := [][]byte{[]byte(sample)}
	for range n {
		if r.IntN(4) == 0 {
			b := []byte(sample)
			for range 1 + r.IntN(4) {
				switch i := r.IntN(len(b)); r.IntN(3) {
				case 0:
					b[i] = byte(r.IntN(256))
				case 1:
					b = append(b[:i], b[i+1:]...)
				default:
					b = append(b[:i], append([]byte(oddPieces[r.IntN(len(oddPieces))]), b[i:]...)...)
				}
			}
			out = append(out, b)
			continue
		}
		dec := json.NewDecoder(strings.NewReader(sample))
		dec.UseNumber()
		var v any
		if err := dec.Decode(&v); err != nil {
			t.Fatal(err)
		}
		raw, err := json.Marshal(mutate(r, v, 0))
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, raw)
	}
	return out
}

// allStringsValid 检查结构体里所有字符串都是合法的 UTF-8。
func allStringsValid(v reflect.Value) bool {
	switch v.Kind() {
	case reflect.String:
		return utf8.ValidString(v.String())
	case reflect.Pointer, reflect.Interface:
		return v.IsNil() || allStringsValid(v.Elem())
	case reflect.Struct:
		if v.Type() == reflect.TypeOf(time.Time{}) {
			return true
		}
		for i := range v.NumField() {
			if v.Type().Field(i).Name == "Raw" {
				continue // 原文
			}
			if !allStringsValid(v.Field(i)) {
				return false
			}
		}
	case reflect.Slice, reflect.Array:
		if v.Type().Elem().Kind() == reflect.Uint8 {
			return true
		}
		for i := range v.Len() {
			if !allStringsValid(v.Index(i)) {
				return false
			}
		}
	case reflect.Map:
		for _, k := range v.MapKeys() {
			if !allStringsValid(k) || !allStringsValid(v.MapIndex(k)) {
				return false
			}
		}
	}
	return true
}

// 外部给的帧：几万份随机改过的样本送进解析，任何输入都不 panic，交出来的字符串都是合法 UTF-8，编号满足 validID。
func TestParsersOnRandomInput(t *testing.T) {
	r := rand.New(rand.NewPCG(20261208, 31))
	for _, k := range sortedKeys(specFrames) {
		for _, body := range mutated(t, r, specFrames[k], 1500) {
			func() {
				defer func() {
					if p := recover(); p != nil {
						t.Fatalf("在 %q 上 panic：%v", body, p)
					}
				}()
				f, ok := parseFrame(body)
				Fields(body)
				if !ok {
					return
				}
				boolField(f.D)
				ev := parseEvent(f, testNow)
				if !allStringsValid(reflect.ValueOf(ev)) {
					t.Fatalf("交出了不合法的 UTF-8：%q", body)
				}
				if ev.ID != "" && !validID(ev.ID) || ev.Message != nil && ev.Message.ID != "" && !validID(ev.Message.ID) {
					t.Fatalf("编号不合格：%q", body)
				}
				if len(ev.Problems) > maxProblems {
					t.Fatalf("问题太多：%d", len(ev.Problems))
				}
				ev.ReplyAnchor()
				ev.Key()
				if ev.Interaction != nil {
					ev.Interaction.SceneConsistent()
				}
			}()
		}
	}
}

func TestFieldsAndExtOnRandomText(t *testing.T) {
	r := rand.New(rand.NewPCG(20261208, 32))
	pieces := append([]string{`{`, `}`, `[`, `]`, `"`, `:`, `,`, `"k"`, `1`, `1e9`, `true`, `null`, `"中文"`}, oddPieces...)
	for range 30000 {
		in := randomFrom(r, pieces, 14)
		fs := Fields(json.RawMessage(in))
		for _, f := range fs {
			if !utf8.ValidString(f.Path) || strings.ContainsAny(f.Path, "\n\x00") {
				t.Fatalf("路径不干净：%q ← %q", f.Path, in)
			}
		}
		k, v := splitExt(in)
		if !utf8.ValidString(k) || !utf8.ValidString(v) || (k != "" && !validKey(k)) {
			t.Fatalf("splitExt(%q) = %q, %q", in, k, v)
		}
	}
}

func sortedKeys(m map[string]string) []string {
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
	return keys
}
