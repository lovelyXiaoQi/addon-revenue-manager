package notify

import (
	"regexp"
	"strings"
	"testing"
)

// b115：外发的正文（渠道消息、QQ 群里的文字、平台通知列表用的同一份）里 15 位以上的数字串只留后 4 位——副包少了、主包或副包变了的
// 说明里的作品编号，发现新作品的作品 ID，没有作品名时的"作品 …"，外部文字里碰巧有的。14 位以下、带分隔的不动。
func TestShortenIDs(t *testing.T) {
	for in, want := range map[string]string{
		"把 4600000000000003860 挂到主包之后": "把 …3860 挂到主包之后",
		"副包1（4600000000000000061，写之前是 online）、副包2（4600000000000000062，写之前不在作品列表里）": "副包1（…0061，写之前是 online）、副包2（…0062，写之前不在作品列表里）",
		"全角４６００００００００００００３８６０":                                                     "全角…３８６０",
		"十四位 12345678901234 不动":    "十四位 12345678901234 不动",
		"2026-12-10 05:34、¥*** 不动": "2026-12-10 05:34、¥*** 不动",
		"作品操作 12、记录 345":           "作品操作 12、记录 345",
	} {
		if got := shortenIDs(in); got != want {
			t.Errorf("shortenIDs(%q) = %q，want %q", in, got, want)
		}
	}
	long := regexp.MustCompile(`[0-9０-９]{15,}`)
	reason := "把 4600000000000003860 挂到主包之后，名单里原有的 1 件不见了：副包1（4600000000000000061，写之前是 online）（作品操作 12）"
	for _, n := range []Notification{
		{Kind: KindDLCSlavesMissing, Items: []Item{{AccountID: 1, AccountLabel: "账号 1", ComponentName: "青铜重工", ItemID: "4600000000000000050",
			Platform: "pe", OperationID: 12, ComponentID: 7, Reason: reason}}},
		{Kind: KindDLCRelatedChanged, Items: []Item{{AccountID: 1, ItemID: "4600000000000000050", Platform: "pe", OperationID: 12, ComponentID: 7,
			Reason: "把 4600000000000003860 挂到主包之后：副包1（4600000000000000061）的 status：online → reviewing（作品操作 12）"}}},
		{Kind: KindListingNew, Items: []Item{{AccountID: 1, AccountLabel: "账号 1", ComponentName: "齿轮工坊", ItemID: "4600000000000003860",
			Platform: "pe", Status: "online", NewComponent: true}}},
		{Kind: KindSyncRecovered, Items: []Item{{AccountID: 1, ItemID: "4600000000000003860", Platform: "pe"}}},
	} {
		m := Render(n, "https://x")
		text := strings.Join(m.Lines, "\n")
		qq := QQText(n)
		if long.MatchString(text) || long.MatchString(qq) || !strings.Contains(text, "…") || !strings.Contains(qq, "…") {
			t.Errorf("%s：消息 %q；QQ %q", n.Kind, text, qq)
		}
	}
	if got := strings.Join(Render(Notification{Kind: KindListingNew, Items: []Item{{AccountLabel: "账号 1", ComponentName: "齿轮工坊",
		ItemID: "4600000000000003860", Platform: "pe", Status: "online", NewComponent: true}}}, "").Lines, ""); !strings.Contains(got, "（作品 ID …3860）") {
		t.Errorf("发现新作品：%q", got)
	}
}
