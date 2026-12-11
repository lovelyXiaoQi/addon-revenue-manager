package catalog

import (
	"regexp"
	"strconv"
	"strings"
	"time"

	"arris/internal/bjtime"
)

// 这个文件是作品"上没上过架""免不免费"的判断，全平台只此一处：拉不拉流水（flow）、算不算缺（flow、ledger）、
// 催不催（pending、notify）都用它；前端 web/src/lib/listing.ts 是同一条规则，两边要一起改。
//
//   - 一个平台从未上架：没有"曾经确认上架过"的记录（listings.ever_listed），并且 online_time 是空的（NULL、空串、全是
//     空白），并且 status 不是 online。真实数据里没有 online_time 的正是没上过架的作品（待提交、审核中、驳回、审核通过
//     还没上架、机审自测……）。网易的 status、online_time 每次刷新都会被覆盖成最新值，不能代表历史：见过一次 online
//     或非空的上架时间、或者库里有过它的订单（flow 写流水时记上），ever_listed 就永久为真，之后网易把时间清空也不再算
//     从未上架。
//   - 一个组件从未上架：它的每个平台都从未上架（一个平台都没有的不算）。
//   - 一个平台免费：price_type 是 free。
//
// Go 的判断和拼进 SQL 的表达式（NeverListedSQL、FreeSQL）由测试逐个值对照，保证是同一个意思。
//
// 这里的判断只看网易作品列表里的字段，不看流水。用它决定"拉不拉、查不查缺口"的地方另加一道保险：库里有过订单的平台
// 不按从未上架处理，照常拉、照常检查（万一网易在下架时清空了上架时间，卖过的作品不能因此停拉——退款还会变）。保险在
// flow.NeverListedUnsoldSQL（拉取的选择、清失败、覆盖检查、ledger 的流水检查）和 pending.PulledSold（拉取失败的提醒）；
// 界面上"从未上架"的徽标照这里的规则，前端不用变。

// blank 是判断 online_time"全是空白"时去掉的字符：与 JavaScript 的 String.prototype.trim 去掉的完全相同（前端用它），
// 不用 strings.TrimSpace（它多认 U+0085、少认 U+FEFF）。
var blank = string([]rune{
	0x09, 0x0a, 0x0b, 0x0c, 0x0d, 0x20, 0xa0, 0x1680, 0x2000, 0x2001, 0x2002, 0x2003, 0x2004, 0x2005, 0x2006, 0x2007, 0x2008,
	0x2009, 0x200a, 0x2028, 0x2029, 0x202f, 0x205f, 0x3000, 0xfeff,
})

// blankSQL 是 blank 在 SQLite 里的写法：char(9, 10, …)。SQLite 的 trim(X, Y) 按字符（含多字节的）去掉 Y 里的每一个。
var blankSQL = func() string {
	codes := make([]string, 0, len(blank))
	for _, r := range blank {
		codes = append(codes, strconv.Itoa(int(r)))
	}
	return "char(" + strings.Join(codes, ", ") + ")"
}()

// StatusOnline 是网易作品列表里"已上架"的状态原文（同 netease.ItemStatusOnline；catalog 不依赖协议包）。
const StatusOnline = "online"

// PriceFree 是网易作品列表里"免费"的 price_type 原文。
const PriceFree = "free"

// NeverListed 只看作品列表现在的字段：网易状态是 status、上架时间原文是 onlineTime 的平台像不像从未上架（与前端
// web/src/lib/listing.ts 同一条规则）。不看历史；要判断一个上架项是不是从未上架，用 NeverListedWith 或 Listing.NeverListed。
func NeverListed(status, onlineTime string) bool {
	return strings.Trim(onlineTime, blank) == "" && status != StatusOnline
}

// NeverListedWith 报告平台是不是从未上架：everListed 是"曾经确认上架过"（listings.ever_listed），规则见文件开头。
func NeverListedWith(everListed bool, status, onlineTime string) bool {
	return !everListed && NeverListed(status, onlineTime)
}

// Free 报告 price_type 原文是 priceType 的平台是不是免费的。
func Free(priceType string) bool { return priceType == PriceFree }

// NeverListed 报告组件在这个平台上是不是从未上架（带着"曾经确认上架过"的历史，见 NeverListedWith）。
func (l Listing) NeverListed() bool { return NeverListedWith(l.EverListed, l.Status, l.OnlineTime) }

// Free 报告组件在这个平台上是不是免费的。
func (l Listing) Free() bool { return Free(l.PriceType) }

// NeverListed 报告组件是不是从未上架：每个平台都从未上架；一个平台都没有的不算。
func (c Component) NeverListed() bool {
	if len(c.Platforms) == 0 {
		return false
	}
	for _, l := range c.Platforms {
		if !l.NeverListed() {
			return false
		}
	}
	return true
}

var sqlAlias = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

func checkAlias(alias string) string {
	if !sqlAlias.MatchString(alias) {
		panic("catalog: listings 表的别名不对：" + strconv.Quote(alias))
	}
	return alias
}

// NeverListedSQL 是 NeverListedWith（Listing.NeverListed）拼进 SQL 的写法，用 listings 的 ever_listed、online_time、
// status：alias 是 listings 表在查询里的别名（如 "l"），结果是带括号的布尔表达式，可以直接放在 WHERE 里，前面加 NOT
// 就是"上过架的"。alias 只能是标识符，否则 panic（它来自代码，不来自外部输入）。
func NeverListedSQL(alias string) string {
	a := checkAlias(alias)
	return "(" + a + ".ever_listed = 0 AND trim(COALESCE(" + a + ".online_time, ''), " + blankSQL + ") = '' AND COALESCE(" + a +
		".status, '') <> '" + StatusOnline + "')"
}

// FreeSQL 是 Free 拼进 SQL 的写法，alias 同 NeverListedSQL。
func FreeSQL(alias string) string {
	return "(COALESCE(" + checkAlias(alias) + ".price_type, '') = '" + PriceFree + "')"
}

// onlineLayouts 是 online_time 可能的文字写法：网易回复里没写时区，按北京时间读。万一网易给的其实是 UTC，按北京时间读
// 出来的日子只会早不会晚（UTC 的 20:00 是北京次日 04:00），用它当"上架那天"只会多要求、不会漏掉要拉的日子。
var onlineLayouts = []string{"2006-01-02 15:04:05", "2006-01-02 15:04", "2006-01-02T15:04:05", "2006-01-02T15:04", "2006-01-02"}

// OnlineDay 把 listings.online_time 的原文换成上架那天的北京日期；认不出来（空的、格式不认识、时区偏移超出 ±14 小时
// 或不是整分钟、早于 2000 年、晚于 2100 年）时 ok 为假。认的写法：
//
//   - 文字的日期时间（"2026-01-02 10:00:00"、去掉秒的、只有日期的、中间是 T 的），没写时区的按北京时间；
//     带时区的（RFC 3339）按它写的时区——Go 的解析会接受 -24:00 这样不存在的偏移，这里先拦掉；
//   - Unix 时间戳：10 位数字是秒，13 位是毫秒（网易的作品列表里 online_time 有时是数字，协议层原样存成数字的文字）。
//
// 晚于今天的日子不该采信，用 OnlineDayAsOf。
func OnlineDay(onlineTime string) (bjtime.Day, bool) {
	s := strings.Trim(onlineTime, blank)
	if s == "" {
		return "", false
	}
	var t time.Time
	parsed := false
	if digits(s) {
		n, err := strconv.ParseInt(s, 10, 64)
		switch {
		case err != nil:
		case len(s) == 10:
			t, parsed = time.Unix(n, 0), true
		case len(s) == 13:
			t, parsed = time.UnixMilli(n), true
		}
	} else if v, err := time.Parse(time.RFC3339, s); err == nil {
		if _, offset := v.Zone(); offset < -14*3600 || offset > 14*3600 || offset%60 != 0 {
			return "", false
		}
		t, parsed = v, true
	} else {
		for _, layout := range onlineLayouts {
			if v, err := time.ParseInLocation(layout, s, bjtime.Zone); err == nil {
				t, parsed = v, true
				break
			}
		}
	}
	if !parsed {
		return "", false
	}
	day := bjtime.Of(t)
	if day < "2000-01-01" || day >= "2100-01-01" {
		return "", false
	}
	return day, true
}

// OnlineDayAsOf 同 OnlineDay，只是晚于 today 的日子不采信（ok 为假）：上架时间写在将来的，不能拿来说"那之前没有销售"。
func OnlineDayAsOf(onlineTime string, today bjtime.Day) (bjtime.Day, bool) {
	day, ok := OnlineDay(onlineTime)
	if !ok || day > today {
		return "", false
	}
	return day, true
}

func digits(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return s != ""
}
