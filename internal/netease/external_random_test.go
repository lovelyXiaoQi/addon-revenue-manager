package netease

import (
	"encoding/json"
	"math/rand/v2"
	"strings"
	"testing"
	"unicode/utf8"
)

// 网易回复里的外部文字和结构，用随机生成的输入跑几万次：解析站内消息、审核反馈、新闻、不确定格式的时间、给邮箱打码，
// 任何输入都不 panic；解析成功时交出来的东西满足各自声称的条件。随机种子固定，失败时打出输入。

func ru(c rune) string { return string(c) }

// oddPieces：小写后字节数会变的字符、多字节字符、改变方向的字符、控制字符、非法的 UTF-8。
var oddPieces = []string{ru(0x23a), ru(0x130), ru(0x212a), ru(0x17f), ru(0x1f600), ru(0x202e), ru(0xfeff), ru(0xfffd), "\x00",
	"\n", string([]byte{0xff}), string([]byte{0xe2, 0x80}), "齿轮"}

func randomFrom(r *rand.Rand, pieces []string, maxPieces int) string {
	var b strings.Builder
	for range r.IntN(maxPieces + 1) {
		b.WriteString(pieces[r.IntN(len(pieces))])
	}
	return b.String()
}

func mustNotPanic(t *testing.T, what string, input any, fn func()) {
	t.Helper()
	defer func() {
		if p := recover(); p != nil {
			t.Fatalf("%s 在输入 %q 上 panic：%v", what, input, p)
		}
	}()
	fn()
}

func TestParseLooseTimeOnRandomInput(t *testing.T) {
	r := rand.New(rand.NewPCG(20261208, 11))
	pieces := append([]string{"2026", "-", "11", "19", "T", " ", ":", "02", "00", ".", "123456", "+00:00", "+08", "+0800", "Z", "z",
		"1763520000", "1763520000123", "99999999999999999999", "-1", "e5", "0x1f", ru(0x660), "２０２６", "."}, oddPieces...)
	for range 30000 {
		in := randomFrom(r, pieces, 8)
		mustNotPanic(t, "parseLooseTime", in, func() { parseLooseTime(in) })
	}
}

// 任何输入都不 panic、不切坏字符；打完码以后（归一之后）再也认不出邮箱（补审 C 的性质）。
func TestRedactEmailsOnRandomInput(t *testing.T) {
	r := rand.New(rand.NewPCG(20261208, 12))
	pieces := append([]string{"a", "Z", "0", ".", "_", "%", "+", "-", "@", "%40", "%4", "example", ".com", ".cn", " ", "someone",
		ru(0xff20), ru(0xfe6b), ru(0xff41), ru(0xff0e), ru(0x3002), "&#64;", "&#x40;", "&#46;", "&commat;", "&period;", "&#64", "&#",
		"&", ";", ru(0x200b), ru(0x200d), ru(0xad), "*", "***"}, oddPieces...)
	for i := range 40000 {
		in := randomFrom(r, pieces, 14)
		var out string
		mustNotPanic(t, "RedactEmails", in, func() { out = RedactEmails(in) })
		if utf8.ValidString(in) && !utf8.ValidString(out) {
			t.Fatalf("第 %d 次 RedactEmails(%q) = %q：切坏了字符", i, in, out)
		}
		if LooksLikeEmail(out) {
			t.Fatalf("第 %d 次 RedactEmails(%q) = %q：打完码还认得出邮箱", i, in, out)
		}
		if again := RedactEmails(out); again != out {
			t.Fatalf("第 %d 次 RedactEmails(%q) = %q，再打一遍又变了：%q", i, in, out, again)
		}
	}
}

// randomJSONValue 是一个随机的 JSON 值，换掉回复里原来的值：类型不对的、超大的数、怪字符。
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
		return json.Number([]string{"1e400", "-0", "12345678901234567890", "3"}[r.IntN(4)])
	default:
		return randomFrom(r, append([]string{"6750a1b2c3d4e5f601234567", "https://mc.163.com/a.html", "javascript:x", "<p>", "true",
			"1", "2026-12-08T02:00:00.123456+00:00", " ", ""}, oddPieces...), 3)
	}
}

// mutate 随机改一份解析好的 JSON：换掉一些值、删掉一些字段、加上不认识的字段、把数组里的元素换掉。
func mutate(r *rand.Rand, v any, depth int) any {
	if depth > 4 {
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
			x[randomFrom(r, []string{"_id", "title", "mail", "data", "count", "feedbacks", "x", "link"}, 1)] = randomJSONValue(r)
		}
	case []any:
		for i := range x {
			if r.IntN(6) == 0 {
				x[i] = randomJSONValue(r)
			} else {
				x[i] = mutate(r, x[i], depth+1)
			}
		}
		if r.IntN(5) == 0 && len(x) > 0 {
			x = append(x, x[0])
		}
		return x
	}
	return v
}

// mutatedBodies 由一份样本造出很多份随机改过的回复：结构上改，也有逐字节乱改（多半不是合法的 JSON）。
func mutatedBodies(t *testing.T, r *rand.Rand, sample string, n int) []json.RawMessage {
	t.Helper()
	out := []json.RawMessage{json.RawMessage(sample)}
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
		var v any
		dec := json.NewDecoder(strings.NewReader(sample))
		dec.UseNumber()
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

func TestDecodersOnRandomReplies(t *testing.T) {
	r := rand.New(rand.NewPCG(20261208, 13))
	mails := `{"count":2,"unread_count":1,"mail":[{"_id":"6750a1b2c3d4e5f601234567","title":"系统维护公告","mail_type":"system_notice",` +
		`"have_read":false,"time":"2026-12-08T02:00:00.123456+00:00"},{"_id":"6750a1b2c3d4e5f601234568","title":"审核通过",` +
		`"mail_type":"review_notice","have_read":true,"time":1763520000}],"mail_counts":{"notify":1}}`
	for _, body := range mutatedBodies(t, r, mails, 6000) {
		var page *MailPage
		var err error
		mustNotPanic(t, "decodeMailPage", string(body), func() { page, err = decodeMailPage(body) })
		if err != nil {
			continue
		}
		for _, m := range page.Mails {
			if !validMailID(m.ID) {
				t.Fatalf("交出了编号不合格的消息 %q：%s", m.ID, body)
			}
		}
		if page.Total < 0 || page.Unread < 0 {
			t.Fatalf("负数：%+v：%s", page, body)
		}
	}

	feedback := `{"feedback":"图标不清晰","op_time":"2026-11-19T02:00:00.123456+00:00","pack_error_code":41,"rich_feedback":"<p>图标</p>",` +
		`"feedbacks":[{"content":"乙","pack_error_code":"12"},{"feedback":"丙","op_time":1763520000}]}`
	for _, body := range mutatedBodies(t, r, feedback, 6000) {
		mustNotPanic(t, "decodeReviewFeedback", string(body), func() { _, _ = decodeReviewFeedback(body) })
	}

	news := `{"count":2,"data":[{"title":"开发者大会","content":"摘要","link":"https://mc.163.com/news/1.html"},` +
		`{"title":"第二条","content":"","link":""}]}`
	for _, body := range mutatedBodies(t, r, news, 6000) {
		var list *NewsList
		var err error
		mustNotPanic(t, "decodeNews", string(body), func() { list, err = decodeNews(body) })
		if err != nil {
			continue
		}
		for _, n := range list.Items {
			if (n.Title == "" && n.Link == "") || (n.Link != "" && !webURL(n.Link)) {
				t.Fatalf("交出了不合格的新闻 %+v：%s", n, body)
			}
		}
	}
}
