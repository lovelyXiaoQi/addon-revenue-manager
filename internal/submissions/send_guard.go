package submissions

import (
	"bytes"
	"encoding/json"
	"fmt"
	"html"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"arris/internal/apperr"
	"arris/internal/catalog"
)

// 结果不明之后能不能再发（r10 评审 H1、L3，b78）。
//
// 新建：
//   - 作品编号一旦落库（网易回过 ok 带了编号、核对时算成功选中过）就是建成了：核对直接给出它，只能算成功；不再新建。
//   - 基线（submission_sends.items_before：写之前作品列表里全部作品的编号；names_before：其中同名的）只在"之前没有任何一次写
//     结果不明"时、写之前记一次，之后不覆盖。核对、再发之前都拿它找"写之后新出现的作品"：不在基线里的、建立时刻晚于第一次写
//     的，全部列给人看（同名的排前面）。
//   - 再发（resolve retry）四条都要满足：没有落库的作品编号；离最近一次结果不明的写过去至少 RetryWaitNew；那之后做过
//     RetryChecksNew 次相隔至少 RetryCheckGap、都没发现任何新作品的核对；请求里带 confirmed_not_on_netease: true。
//   - 真的写之前（不论是再发、取消之后重新发送还是失败之后再发）再查一遍：基线锁定时列表里有不在基线里的作品就不写，回到结果
//     不明（error_code new_items_found），核对结果里列出它们。
//
// 更新：核对时 item_version 涨了、发出去的值都在详情里——生效了，只能算成功；版本没变、发出去的值都没生效——没生效，等够
// RetryWaitUpdate、那之后核对过、带确认字段才能再发；介于两者之间（部分生效、版本读不出）只能算成功或人工处理。

const (
	// RetryWaitNew：新建结果不明之后，离那一次写至少过这么久才能再发（作品列表可能晚一阵才出现新作品）。
	RetryWaitNew = 30 * time.Minute
	// RetryWaitUpdate：更新结果不明之后，离那一次写至少过这么久才能再发。
	RetryWaitUpdate = 10 * time.Minute
	// RetryCheckGap：新建再发之前两次核对至少相隔多久。
	RetryCheckGap = 5 * time.Minute
	// RetryChecksNew：新建再发之前要几次有效的核对（等够 RetryWaitNew 之后做的、没发现任何新作品的）。
	RetryChecksNew = 2
	// maxCheckItems：核对结果里最多列几件新作品。
	maxCheckItems = 50
)

// retryWait 是这一类提交结果不明之后要等多久。
func retryWait(kind string) time.Duration {
	if kind == KindNew {
		return RetryWaitNew
	}
	return RetryWaitUpdate
}

// SendRetry 是此刻能不能"再发一次"（resolve retry）：只在结果不明、等确认排队时有（按此刻的时间算）。
type SendRetry struct {
	Allowed      bool   `json:"allowed" doc:"此刻带上 confirmed_not_on_netease: true 就能再发"`
	Blocked      string `json:"blocked" enum:"item_created,found_on_netease,list_incomplete,baseline_missing,retry_too_soon,checks_required,update_applied,update_partial,uncertain_create_found,same_work_claimed," doc:"不能再发的原因（第一条）：same_work_claimed 这一份的资源包已经由账号名下那次新建建成了作品（那一条认领了它）——只能放弃；uncertain_create_found 这份新建还没写过、写之前被账号名下那条未了结的新建挡住，最近一次核对还认得出那次建成的（或者有认不出的新作品）——算成功并选中它，或者定成另一件作品（different_work）；item_created 网易上已经建成（编号已落库），只能算成功；found_on_netease 最近一次核对发现了写之后新出现、没认出不是它的作品（match same / unknown）；list_incomplete 最近一次核对时作品列表不完整；baseline_missing 没有写之前的作品列表（升级之前发的），只能核对后算成功；retry_too_soon 离那一次写还不够久（见 wait_seconds）；checks_required 有效的核对次数不够（见 clean_checks、next_check_at）；update_applied 更新已经生效（版本涨了、值都在）；update_partial 部分生效或版本读不出；能再发时空串"`
	Reason       string `json:"reason" doc:"blocked 的一句话说明"`
	WaitUntil    int64  `json:"wait_until" doc:"最早能再发的时刻（离结果不明的那一次写 30 分钟，更新 10 分钟）"`
	WaitSeconds  int64  `json:"wait_seconds" doc:"离 wait_until 还有几秒（已经过了为 0）"`
	CleanChecks  int    `json:"clean_checks" doc:"已经做过几次有效的核对（等够时间之后做的、没发现新作品的；新建两次之间至少隔 5 分钟；更新是最近一次核对是否在等够时间之后）"`
	ChecksNeeded int    `json:"checks_needed" doc:"要几次有效的核对（新建 2，更新 1）"`
	NextCheckAt  int64  `json:"next_check_at" doc:"下一次核对最早什么时候做才算数（够了时为 0）"`
}

// effectiveChecks 数有效的核对：from 之后的、彼此相隔至少 RetryCheckGap 的（贪心），返回次数和最后一次的时刻。
func effectiveChecks(times []int64, from int64) (int, int64) {
	sorted := slices.Clone(times)
	slices.Sort(sorted)
	n, last := 0, int64(0)
	for _, t := range sorted {
		if t >= from && (n == 0 || t >= last+int64(RetryCheckGap/time.Second)) {
			n++
			last = t
		}
	}
	return n, last
}

func int64List(n json.RawMessage) []int64 {
	var out []int64
	_ = json.Unmarshal(n, &out)
	return out
}

// retryGate 算此刻能不能再发。r 不能为 nil。
func retryGate(sub *Submission, r *sendRow, now int64) *SendRetry {
	base := r.updatedAt
	switch {
	case r.uncertainAt.Valid:
		base = r.uncertainAt.Int64
	case r.lastWriteAt.Valid:
		base = r.lastWriteAt.Int64
	}
	g := &SendRetry{WaitUntil: base + int64(retryWait(sub.Kind)/time.Second)}
	g.WaitSeconds = max(0, g.WaitUntil-now)
	var chk *SendCheck
	if c := nullText(r.checkResult); c != "" {
		var x SendCheck
		if json.Unmarshal([]byte(c), &x) == nil {
			chk = &x
		}
	}
	block := func(code, reason string) *SendRetry {
		g.Blocked, g.Reason = code, reason
		return g
	}
	if sub.Kind == KindNew && foundBeforeWrite(r) {
		// 这一份还没写过、写之前被账号名下那条未了结的新建挡住（r11 P2）：自己没写过，不用等、不用有效核对；最近一次核对还认出
		// 那次建成的、或者有认不出的新作品时挡着（算成功并选中它，或者定成另一件作品）。真的写之前还会再查一遍。
		g.WaitUntil, g.WaitSeconds = now, 0
		switch {
		case chk != nil && chk.UncertainCreate != nil && chk.UncertainCreate.Claimed:
			return block("same_work_claimed", claimedText(*chk)+"：只能放弃")
		case chk == nil || len(blockingItems(chk.Found)) > 0:
			return block("uncertain_create_found", "账号名下那条未了结的新建在作品列表里还认得出（或者有认不出的新作品）：算成功并选中认出来的那件，"+
				"或者确认这是另一件作品")
		case chk.ListIncomplete:
			return block("list_incomplete", "最近一次核对时作品列表不完整（"+chk.ListProblem+"）：再核对一次")
		}
		g.Allowed = true
		return g
	}
	if sub.Kind == KindNew {
		g.ChecksNeeded = RetryChecksNew
		n, last := effectiveChecks(int64List(json.RawMessage(nullText(r.cleanChecks))), g.WaitUntil)
		g.CleanChecks = n
		switch {
		case n >= RetryChecksNew:
		case n == 0:
			g.NextCheckAt = g.WaitUntil
		default:
			g.NextCheckAt = last + int64(RetryCheckGap/time.Second)
		}
		switch {
		case r.itemID.Valid:
			return block("item_created", "网易上已经建成了这件作品（编号已落库）：只能算成功")
		case !r.itemsBefore.Valid:
			return block("baseline_missing", "没有记下写之前的作品列表：不能再建，只能核对后算成功")
		case chk != nil && len(blockingItems(chk.Found)) > 0:
			return block("found_on_netease", "最近一次核对发现了写之后新出现、没认出不是它的作品：先看是不是它")
		case chk != nil && chk.ListIncomplete:
			return block("list_incomplete", "最近一次核对时作品列表不完整（"+chk.ListProblem+"）：再核对一次")
		case g.WaitSeconds > 0:
			return block("retry_too_soon", fmt.Sprintf("离结果不明的那一次写不到 %d 分钟", int(RetryWaitNew/time.Minute)))
		case n < RetryChecksNew:
			return block("checks_required", fmt.Sprintf("等够时间之后要做 %d 次相隔至少 %d 分钟、都没发现新作品的核对（现在 %d 次）",
				RetryChecksNew, int(RetryCheckGap/time.Minute), n))
		}
		g.Allowed = true
		return g
	}
	g.ChecksNeeded = 1
	if chk != nil && chk.CheckedAt >= g.WaitUntil {
		g.CleanChecks = 1
	} else if chk == nil || chk.CheckedAt < g.WaitUntil {
		g.NextCheckAt = g.WaitUntil
	}
	switch {
	case chk != nil && chk.Outcome == CheckApplied:
		return block("update_applied", "网易上的版本涨了、发出去的值都在：已经生效，只能算成功")
	case chk != nil && chk.Outcome == CheckPartial:
		return block("update_partial", "部分生效（或版本读不出）：只能算成功，别的改动在网页上补")
	case g.WaitSeconds > 0:
		return block("retry_too_soon", fmt.Sprintf("离结果不明的那一次写不到 %d 分钟", int(RetryWaitUpdate/time.Minute)))
	case g.CleanChecks == 0:
		return block("checks_required", "等够时间之后再核对一次")
	}
	g.Allowed = true
	return g
}

// retryError 是 resolve retry 被挡住时的错误（409，代号同 SendRetry.Blocked）。
func retryError(g *SendRetry) error {
	if g.Blocked == "retry_too_soon" {
		return &RetryError{After: time.Duration(g.WaitSeconds) * time.Second, app: apperr.New(http.StatusConflict, g.Blocked, g.Reason)}
	}
	return apperr.New(http.StatusConflict, g.Blocked, g.Reason)
}

// ───── 作品列表里新出现的作品 ─────

// 核对结果（SendCheck.Outcome）。
const (
	CheckCreated    = "created"     // 新建：作品编号已经落库
	CheckMatched    = "matched"     // 新建：平台认出来列表里有一件就是这次建成的
	CheckFound      = "found"       // 新建：列表里有写之后新出现的作品
	CheckNone       = "none"        // 新建：没有任何新作品
	CheckApplied    = "applied"     // 更新：版本涨了、发出去的值都在
	CheckNotApplied = "not_applied" // 更新：版本没变、发出去的值都没生效
	CheckPartial    = "partial"     // 更新：介于两者之间，或版本读不出
)

// normName 是比作品名用的写法：HTML 实体解开、全角 ASCII 和全角空格换成半角、各种空白并成一个空格、去掉首尾空白、小写。
func normName(s string) string {
	s = html.UnescapeString(s)
	var b strings.Builder
	for _, r := range s {
		switch {
		case r == 0x3000:
			r = ' '
		case r >= 0xFF01 && r <= 0xFF5E:
			r -= 0xFEE0
		}
		if unicode.IsSpace(r) {
			r = ' '
		}
		b.WriteRune(unicode.ToLower(r))
	}
	return strings.Join(strings.Fields(b.String()), " ")
}

// parseCreateTime 读作品列表里的 create_time（真机是 RFC 3339 带微秒和时区；也认"年-月-日 时:分:秒"，按北京时间）。
func parseCreateTime(s string) (int64, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, false
	}
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t.Unix(), true
	}
	if t, err := time.ParseInLocation("2006-01-02 15:04:05", s, time.FixedZone("CST", 8*3600)); err == nil {
		return t.Unix(), true
	}
	return 0, false
}

// newWorks 是作品列表里写之后新出现的作品：不在基线 before 里的，加上建立时刻晚于第一次写的；同名的排前面，再按建立时刻
// 从新到旧。
func newWorks(works []catalog.RemoteItem, before []string, firstWriteAt int64, name string) []CheckItem {
	return newWorksN(works, before, firstWriteAt, name, maxCheckItems)
}

// newWorksN 同 newWorks，最多 limit 件（0 不限：手动了结账号名下的新建时要列出全部）。
func newWorksN(works []catalog.RemoteItem, before []string, firstWriteAt int64, name string, limit int) []CheckItem {
	in := setOf(before)
	want := normName(name)
	type entry struct {
		item CheckItem
		at   int64
	}
	var list []entry
	for _, w := range works {
		at, ok := parseCreateTime(w.CreateTime)
		after := ok && firstWriteAt > 0 && at > firstWriteAt
		if in[w.ItemID] && !after {
			continue
		}
		list = append(list, entry{CheckItem{ItemID: w.ItemID, Name: w.Name, Status: w.Status, CreateTime: w.CreateTime,
			SameName: normName(w.Name) == want, AfterWrite: after}, at})
	}
	sort.SliceStable(list, func(i, j int) bool {
		a, b := list[i], list[j]
		if a.item.SameName != b.item.SameName {
			return a.item.SameName
		}
		if a.at != b.at {
			return a.at > b.at
		}
		return a.item.ItemID < b.item.ItemID
	})
	if limit <= 0 || limit > len(list) {
		limit = len(list)
	}
	out := make([]CheckItem, 0, limit)
	for _, e := range list[:limit] {
		out = append(out, e.item)
	}
	return out
}

// workIDs 是作品列表里全部作品的编号；sameName 是其中和 name 同名的。
func workIDs(works []catalog.RemoteItem, name string) (all, sameName []string) {
	want := normName(name)
	all, sameName = []string{}, []string{}
	for _, w := range works {
		all = append(all, w.ItemID)
		if normName(w.Name) == want {
			sameName = append(sameName, w.ItemID)
		}
	}
	return all, sameName
}

// replyItemID 取写作品回复里 data.item_id：19 位数字的字符串或数字（数字按原文取，不经过浮点）。
func replyItemID(raw json.RawMessage) string {
	raw = bytes.TrimSpace(raw)
	var s string
	if json.Unmarshal(raw, &s) != nil {
		s = string(raw)
	}
	s = strings.TrimSpace(s)
	if !validWorkID(s) {
		return ""
	}
	return s
}

// ───── 小工具 ─────

// detailImageURLOK：详情插图换成的地址（回执里的 url）只认 https、主机是 x19.fp.ps.netease.com 或以 .netease.com 结尾、不带端口和
// 用户名、没有空白和引号（r10 L4）。
func detailImageURLOK(u string) bool {
	if len(u) > maxMediaURLLength || strings.ContainsAny(u, " \t\r\n\"'<>\\") || hasControl(u) || !strings.HasPrefix(u, "https://") {
		return false
	}
	p, err := url.Parse(u)
	if err != nil || p.Scheme != "https" || p.User != nil || p.Port() != "" || p.Opaque != "" {
		return false
	}
	h := strings.ToLower(p.Hostname())
	return h == "x19.fp.ps.netease.com" || strings.HasSuffix(h, ".netease.com") && len(h) > len(".netease.com")
}

// truncUTF8 把 s 截到最多 n 个字节，不切在一个字的中间。
func truncUTF8(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

var longDigits = regexp.MustCompile(`[0-9]{8,}`)

// snippet 是一段 JSON 原文给人看的片段：截到 80 个字，长的数字串只留头尾 4 位。
func snippet(raw json.RawMessage) string {
	s := longDigits.ReplaceAllStringFunc(string(bytes.TrimSpace(raw)), func(d string) string { return d[:4] + "…" + d[len(d)-4:] })
	if s == "" {
		return "（没有）"
	}
	return shortText(s, 80)
}
