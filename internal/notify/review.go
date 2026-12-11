package notify

import (
	"context"
	"errors"
	"html"
	"strconv"
	"strings"

	"arris/internal/flow"
	"arris/internal/netease"
)

// 作品审核的原因：作品被驳回（reject）、被系统下架（system_offline）时，通知带上网易审核反馈里的意见。
//
// diffListings 在事务里记下这件事时先不让它发（ready_at 定在 ReasonWait 之后），叫读网易的 goroutine 来取（fillReasons）：
// 取网易在事务外面做，每件最多等 ReasonTimeout；取到了把意见（去掉 HTML 标签，邮箱、金额打码，最多 maxStoredReason 字）
// 写进这件事，取不到（网易出错、超时、回复格式不对、账号不可用）就不带原因；两种都让它马上可以发，照常合并、照常受间隔
// 和安静时段的约束。读网易的 goroutine 没在跑、太忙时，到了 ReasonWait 也照样不带原因发出去——原因只是锦上添花，
// 不能卡住通知。
// 取某一件时 panic 了也按取不到算（见 guard）。意见原文只进通知本身，不进日志和审计。

// maxStoredReason：存进通知的审核意见最多这么多字（消息里只排前 200 字，见 reasonText）。
const maxStoredReason = 1000

// maxReasonsPerRound：一轮最多给这么多件取原因（每件一个网易请求），剩下的下一轮再取，到时候没取到的不带原因发。
const maxReasonsPerRound = 20

type reasonRow struct {
	key     string
	payload string
}

// fillReasons 给等着取原因的"审核未通过""系统下架"取原因，取到、取不到都让它马上可以发。
func (s *Service) fillReasons(ctx context.Context) {
	if s.Netease == nil {
		return
	}
	rows, err := s.DB.QueryContext(ctx,
		`SELECT key, payload FROM notify_conditions
		 WHERE kind IN (?, ?) AND notified_at IS NULL AND ready_at > ?
		 ORDER BY first_seen_at, key LIMIT ?`,
		KindReviewRejected, KindReviewSystemOffline, s.now().Unix(), maxReasonsPerRound)
	if err != nil {
		if ctx.Err() == nil {
			s.logs.error(s.log(), "reasons", "通知：读取等着取原因的审核结果出错", err)
		}
		return
	}
	var todo []reasonRow
	for rows.Next() {
		var r reasonRow
		if err := rows.Scan(&r.key, &r.payload); err != nil {
			rows.Close()
			s.logs.error(s.log(), "reasons", "通知：读取等着取原因的审核结果出错", err)
			return
		}
		todo = append(todo, r)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		s.logs.error(s.log(), "reasons", "通知：读取等着取原因的审核结果出错", err)
		return
	}
	filled := 0
	for _, r := range todo {
		if ctx.Err() != nil {
			return // 退出：留着，下次启动接着取
		}
		it, err := decodeItem(r.payload)
		if err == nil {
			got := it
			// 兜底：取这一件时 panic（网易那边来的文字触发了 bug）就按"取不到"算——不带原因、马上可以发，
			// 不会每一轮再取、再崩一次。
			if !s.guard("取一件作品的审核原因", func() { got = s.withReason(ctx, it) }) {
				got = it
			}
			it = got
			if ctx.Err() != nil {
				return
			}
		}
		payload := r.payload
		if err == nil {
			if payload, err = encodeItem(it); err != nil {
				payload = r.payload
			}
		}
		// 只在这件事还是取原因之前的样子时才改：这期间它又变了（又被驳回一次），新的那件自己会再取。
		res, err := s.DB.ExecContext(ctx,
			`UPDATE notify_conditions SET payload = ?, ready_at = ? WHERE key = ? AND notified_at IS NULL AND payload = ?`,
			payload, s.now().Unix(), r.key, r.payload)
		if err != nil {
			if ctx.Err() == nil {
				s.logs.error(s.log(), "reasons", "通知：记下审核原因出错", err)
			}
			continue
		}
		if n, _ := res.RowsAffected(); n > 0 {
			filled++
		}
	}
	if filled > 0 {
		s.kickWatcher()
	}
}

// withReason 取作品的审核反馈，把最近的一条意见写进 it；取不到时原样返回（通知里请人到开发者平台看）。
func (s *Service) withReason(ctx context.Context, it Item) Item {
	// 超时从轮到这个网易账号起算：前台（有人在发往网易、做作品操作）忙时排队的时间不算（flow.WithCallTimeout）。原因按条串行地取，
	// 每条最多排队 flow.DefaultQueueLimit（90 秒）：前台一直忙时，一批审核结果的通知可能晚几分钟才发（排不上的不带原因发）——
	// 可以接受，通知不是秒级的事。
	cctx, cancel := flow.WithCallTimeout(ctx, s.reasonTimeout())
	defer cancel()
	notes, err := s.Netease.ReviewFeedback(cctx, it.AccountID, it.Platform, it.ItemID)
	if err != nil {
		// 账号不可用时有账号那几种通知；账号正忙（排队超过上限）不算出错；别的（网易出错、超时、格式不对）记一行日志（不含意见
		// 原文）。都不带原因发。
		if ctx.Err() == nil && !errors.Is(err, flow.ErrAccountUnavailable) && !errors.Is(err, flow.ErrAccountBusy) {
			s.logs.error(s.log(), "reason:"+strconv.FormatInt(it.AccountID, 10), "通知：取作品的审核反馈失败，这次不带原因", err)
		}
		return it
	}
	s.keepReview(ctx, it, notes) // b106：顺带存进作品的审核历史
	n, ok := latestNote(notes)
	if !ok {
		return it
	}
	// 先打码（邮箱、金额）再截断：先截断的话，截在邮箱中间的那一半认不出来。
	it.Reason = clean(scrubExternal(plainText(n.Body(), 0)), maxStoredReason)
	it.ReviewCode = n.PackErrorCode
	if n.OpTimeOK {
		it.ReasonAt = n.OpTime.Unix()
	}
	return it
}

// latestNote 挑出要放进通知的那条反馈：有意见或打包错误码的里面，时间最晚的（都没有时间时取第一条）。
func latestNote(notes []netease.ReviewNote) (netease.ReviewNote, bool) {
	var best netease.ReviewNote
	found := false
	for _, n := range notes {
		if strings.TrimSpace(n.Body()) == "" && n.PackErrorCode == 0 {
			continue
		}
		if !found || (n.OpTimeOK && (!best.OpTimeOK || n.OpTime.After(best.OpTime))) {
			best, found = n, true
		}
	}
	return best, found
}

// blockTags 是换行类的 HTML 标签：去掉时留一个空格，免得前后两段文字粘在一起。别的标签（b、span……）直接去掉。
var blockTags = map[string]bool{"p": true, "br": true, "div": true, "li": true, "ul": true, "ol": true, "tr": true, "td": true,
	"th": true, "table": true, "h1": true, "h2": true, "h3": true, "h4": true, "h5": true, "h6": true, "hr": true, "blockquote": true}

// plainText 把审核意见（可能是 HTML）变成一行普通文字：去掉标签（script、style 连里面的内容一起去掉），换行类的标签
// 变成空格，解开 &lt; 这类转义，再经过 clean（控制字符、连续空白、改变方向的字符、尖括号），超过 max 字截断。
// 只求可读，不是 HTML 解析器：结果只当普通文字用。
//
// 所有下标都在 s 本身上算、拿去切 s 本身：不能在 strings.ToLower 之后的文字上找位置再切原文——有的字符小写之后
// 字节数会变（Ⱥ 由 2 字节变 3 字节、İ 由 2 字节变 1 字节），下标对不上，变长的还会越界 panic。标签名的大小写只按
// ASCII 比较（asciiLower、endTag）。
func plainText(s string, max int) string {
	var b strings.Builder
	for s != "" {
		i := strings.IndexByte(s, '<')
		if i < 0 {
			b.WriteString(s)
			break
		}
		b.WriteString(s[:i])
		s = s[i:]
		end := strings.IndexByte(s, '>')
		if end < 0 { // 没有闭合的 "<"：当普通文字
			b.WriteString(s)
			break
		}
		inner := s[1:end]
		name := tagName(inner)
		s = s[end+1:]
		if (name == "script" || name == "style") && !strings.HasPrefix(strings.TrimSpace(inner), "/") {
			// 连内容一起跳过，到结束标签之后；没有结束标签就丢掉后面的全部。只有结束标签的（</script>）不跳。
			if j := endTag(s, name); j >= 0 {
				s = s[j:]
				if k := strings.IndexByte(s, '>'); k >= 0 {
					s = s[k+1:]
				} else {
					s = ""
				}
			} else {
				s = ""
			}
		}
		if blockTags[name] {
			b.WriteByte(' ')
		}
	}
	return clean(html.UnescapeString(b.String()), max)
}

// tagName 是标签里的名字（ASCII 字母变小写，别的字符原样；不含 /）："/P class=x" → "p"。
func tagName(inner string) string {
	inner = strings.TrimLeft(strings.TrimSpace(inner), "/")
	if i := strings.IndexFunc(inner, func(r rune) bool { return r == ' ' || r == '/' || r == '\t' || r == '\n' || r == '\r' }); i >= 0 {
		inner = inner[:i]
	}
	return asciiLower(inner)
}

// asciiLower 只把 ASCII 的大写字母变小写，别的字节原样（长度、位置都不变）。
func asciiLower(s string) string {
	var b []byte
	for i := 0; i < len(s); i++ {
		if c := s[i]; 'A' <= c && c <= 'Z' {
			if b == nil {
				b = []byte(s)
			}
			b[i] = c + 'a' - 'A'
		}
	}
	if b == nil {
		return s
	}
	return string(b)
}

// endTag 返回 s 里第一个结束标签 </name 的位置（name 后面是 >、/、空白或文字结尾；name 是小写 ASCII），找不到返回 -1。
// 大小写只按 ASCII 比较，返回的是 s 本身的字节下标。
func endTag(s, name string) int {
	pat := "</" + name
	for from := 0; from < len(s); {
		j := indexFoldASCII(s[from:], pat)
		if j < 0 {
			return -1
		}
		j += from
		if k := j + len(pat); k == len(s) || strings.IndexByte(">/ \t\n\r\f", s[k]) >= 0 {
			return j
		}
		from = j + 1
	}
	return -1
}

// indexFoldASCII 返回 s 里第一处和 sub（小写 ASCII）只差 ASCII 大小写的位置，找不到返回 -1。sub 全是 ASCII，
// 所以找到的位置一定落在一个字符的开头（多字节字符的每个字节都 ≥ 0x80，不会和 ASCII 相等）。
func indexFoldASCII(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		match := true
		for j := 0; j < len(sub); j++ {
			c := s[i+j]
			if 'A' <= c && c <= 'Z' {
				c += 'a' - 'A'
			}
			if c != sub[j] {
				match = false
				break
			}
		}
		if match {
			return i
		}
	}
	return -1
}
