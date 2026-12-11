package main

import (
	"encoding/json"
	"fmt"
	"io"
	"math/rand/v2"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"arris/internal/qqbot"
)

// 报告是从腾讯给的事件里算出来的：几千份随机改过的事件（字段缺失、类型不对、怪字符、不认识的类型）送进去，
// 写报告不 panic，报告是合法的 UTF-8，事件里的原文一处也不出现。随机种子固定，失败时打出输入。

var oddPieces = []string{string(rune(0x202e)), string(rune(0xfeff)), "\x00", "\n", "|", string([]byte{0xff}), `\ud800`, "齿轮", "=", "msg_idx=", "😀"}

func randomPiece(r *rand.Rand, n int) string {
	var b strings.Builder
	for range r.IntN(n + 1) {
		b.WriteString(oddPieces[r.IntN(len(oddPieces))])
	}
	return b.String()
}

func randomValue(r *rand.Rand) any {
	switch r.IntN(8) {
	case 0:
		return nil
	case 1:
		return r.IntN(2) == 0
	case 2:
		return []any{1.5, -1, 1e300, 0}[r.IntN(4)]
	case 3:
		return []any{}
	case 4:
		return map[string]any{"x": 1}
	case 5:
		return json.Number("12345678901234567890")
	}
	return "SECRET-" + randomPiece(r, 3)
}

func mutateValue(r *rand.Rand, v any, depth int) any {
	if depth > 5 {
		return v
	}
	switch x := v.(type) {
	case map[string]any:
		for k, child := range x {
			switch r.IntN(7) {
			case 0:
				x[k] = randomValue(r)
			case 1:
				delete(x, k)
			default:
				x[k] = mutateValue(r, child, depth+1)
			}
		}
		if r.IntN(5) == 0 {
			x[[]string{"extra", "中文键", "a b", "msg_seq", "attachments"}[r.IntN(5)]] = randomValue(r)
		}
	case []any:
		for i := range x {
			x[i] = mutateValue(r, x[i], depth+1)
		}
	case string:
		if r.IntN(4) == 0 {
			return x + randomPiece(r, 2)
		}
	}
	return v
}

var eventSamples = []string{
	`{"op":0,"id":"EVENT-ID-SECRET-1","s":2,"t":"GROUP_AT_MESSAGE_CREATE","d":{"id":"MSG-ID-SECRET-1","group_openid":"GROUP-OPENID-SECRET-1","author":{"id":"MEMBER-OPENID-SECRET-1","member_openid":"MEMBER-OPENID-SECRET-1","member_nickname":"昵称张三丰"},"content":"今天的流水是多少","timestamp":"2026-12-08T09:00:00+08:00","message_type":0,"message_scene":{"source":"default","ext":["msg_idx=IDX-SECRET-1"]}}}`,
	`{"op":0,"id":"EVENT-ID-SECRET-2","s":3,"t":"GROUP_MSG_REJECT","d":{"group_openid":"GROUP-OPENID-SECRET-1","op_member_openid":"MEMBER-OPENID-SECRET-1","timestamp":1796691600}}`,
	`{"op":0,"s":1,"t":"READY","d":{"version":1,"session_id":"SESSION-SECRET-1","user":{"id":"BOT-ID-SECRET","username":"机器人XYZ","bot":true},"shard":[0,1]}}`,
	`{"op":0,"s":4,"t":"RESUMED","d":""}`,
	`{"op":0,"id":"EVENT-ID-SECRET-3","s":5,"t":"SOMETHING_SECRET_NEW","d":{"a":"SECRET-VALUE-XYZ"}}`,
}

func TestReportOnRandomEvents(t *testing.T) {
	r := rand.New(rand.NewPCG(20261208, 41))
	now := time.Now()
	for i := range 400 {
		f := newFlow(&app{stderr: io.Discard}, &report{}, nil, defaultTiming(), flowOptions{}, 20)
		f.group, f.operator = "GROUP-OPENID-SECRET-1", "MEMBER-OPENID-SECRET-1"
		names := []string{"A1", "A2", "A3", "A4", "B", "C", "D"}
		k := 0
		var inputs []string
		for range 12 {
			var v any
			dec := json.NewDecoder(strings.NewReader(eventSamples[r.IntN(len(eventSamples))]))
			dec.UseNumber()
			if err := dec.Decode(&v); err != nil {
				t.Fatal(err)
			}
			raw, _ := json.Marshal(mutateValue(r, v, 0))
			inputs = append(inputs, string(raw))
			ev, ok := qqbot.ParseDispatch(raw, now)
			if !ok {
				continue
			}
			before := len(f.events)
			f.onEvent(1+r.IntN(2), ev)
			if len(f.events) == before {
				continue // 没留存：只计数
			}
			g := f.events[len(f.events)-1]
			if ev.Message != nil && k < len(names) {
				f.msgs[names[k]] = g
				k++
			}
			if ev.Group != nil && r.IntN(2) == 0 {
				f.switches = append(f.switches, g)
			}
			// trace 的取值由 qqbot 给（固定的几种），这里随机挑；不是外部文字
			f.onTrace(1+r.IntN(2), qqbot.Trace{Conn: r.IntN(3), Kind: []qqbot.TraceKind{qqbot.TraceDial, qqbot.TraceHello, qqbot.TraceAck,
				qqbot.TraceClosed, qqbot.TraceInvalidSession, qqbot.TraceHeartbeat, qqbot.TraceOnline}[r.IntN(7)],
				Value: []string{"identify", "resume", "true", "false", "缺失", "object", "null", "5", "心跳没有回执", "unexpected"}[r.IntN(10)],
				Code:  []int{0, 4009, 4014, 4321}[r.IntN(4)], Latency: time.Duration(r.IntN(100)) * time.Millisecond,
				At: now.Add(time.Duration(r.IntN(1000)) * time.Millisecond)})
		}
		var text string
		func() {
			defer func() {
				if p := recover(); p != nil {
					t.Fatalf("第 %d 组 panic：%v\n%s", i, p, strings.Join(inputs, "\n"))
				}
			}()
			f.build()
			text = f.r.text(now)
		}()
		secrets := make([]string, 0, len(f.secrets))
		for s := range f.secrets {
			secrets = append(secrets, s)
		}
		clean, _ := scrub(text, secrets)
		if !utf8.ValidString(clean) {
			t.Fatalf("第 %d 组：报告不是合法的 UTF-8", i)
		}
		// 报告只写结构：样本里的原文（带 SECRET 的编号、昵称、消息）一处也不该出现在复查之前的报告里
		for _, s := range []string{"SECRET-", "昵称张三丰", "今天的流水", "机器人XYZ"} {
			if strings.Contains(text, s) {
				t.Fatalf("第 %d 组：报告里出现了 %q\n%s\n输入：\n%s", i, s, text, strings.Join(inputs, "\n"))
			}
		}
	}
}

func TestTextHelpersOnRandomInput(t *testing.T) {
	r := rand.New(rand.NewPCG(20261208, 42))
	pieces := append([]string{`{`, `}`, `"`, `:`, `""`, `null`, `1`, `[`, `]`, "A_B", "READY"}, oddPieces...)
	for range 20000 {
		var b strings.Builder
		for range r.IntN(10) {
			b.WriteString(pieces[r.IntN(len(pieces))])
		}
		in := b.String()
		hasCode(in, "123456")
		for _, out := range []string{describeRaw(json.RawMessage(in)), gatewayLabel("wss://" + in), hostLabel(in), fmt.Sprint(same(in, "x"))} {
			if !utf8.ValidString(out) {
				t.Fatalf("%q → %q", in, out)
			}
		}
		if out, _ := scrub(in+"tail", []string{in}); in != "" && len(in) >= 3 && strings.Contains(out, in) && !strings.Contains("***", in) {
			t.Fatalf("scrub(%q) 没换干净：%q", in, out)
		}
	}
}
