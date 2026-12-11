package netease

import (
	"context"
	"encoding/json"
	"errors"
	"math/big"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"
)

// ───── 结算单（收益预估用，见 internal/statements）─────
//
// 只读结算单列表 GET incomes/?platform=pe|pc（电脑版是 pc，不是 comp；路径要带尾斜杠，不带的网易回 308）。结算单详情
// incomes/{id}（回复里有银行卡号、真实姓名）和申请结算 incomes/apply（写操作）不读、不调，这里也不要加。

// statementsLimit 是结算单列表回复的大小上限（真机 48 张，十几 KB）。
const statementsLimit = 2 << 20

// MaxStatements 是一次最多认几张结算单（一个账号一个平台一个月一张，600 张是 50 年）：多出来的不解析，算跳过。
const MaxStatements = 600

// maxStatementFen 是一项金额的上限（绝对值，分）：10 亿元，再大只能是格式不对。
const maxStatementFen = 100_000_000_000

// maxStatementText 是编号、状态、类型、op_time 原文最多几个字节。
const maxStatementText = 64

// maxAmountText 是一项金额的原文最多几个字符：再长的直接算坏的，不去解析（超长的数字串解析起来很慢，回复最大 2 MiB）。
const maxAmountText = 32

// Statement 是一张结算单（列表里的一项）。金额一律是整数分：字符串型的（两位小数的元）按十进制解析，数字型的
// （tech_service_fee、total_usage_price）四舍五入到分（恰好一半时远离 0），都不经过浮点。没给、给的是 null 的金额算 0。
type Statement struct {
	ID       string // 网易的编号（_id）
	Month    string // data_month 规整成 YYYY-MM（"2026-10"、"202610"、"2026-1" 都认）
	Platform string // 回复里的 platform 原文（可能为空）

	IncomeFen         int64 // income：税前收益（含激励收益，真机核实过）
	TaxFen            int64 // tax
	PlayPlanFen       int64 // play_plan_income：畅玩计划收益
	IncentiveFen      int64 // incentive_income：激励收益
	AvailableFen      int64 // available_income
	TechServiceFeeFen int64 // tech_service_fee
	TotalUsageFen     int64 // total_usage_price
	TotalDiamond      int64 // total_diamond
	AdjustDiamond     int64 // adjust_diamond

	Status string // 原文：init、applying、pay_success、pay_fail、fail、need_modify……不认识的原样留着
	Type   string // 原文：company_owned、individual_withhold、individual_owned……
	OpTime string // op_time 原文
}

// StatementList 是读到的一个平台的结算单。Listed 是网易这次列出的张数（含解析不了的）；Skipped 是其中解析不了而跳过的张数
// （编号、月份、金额不对的，同一个编号重复出现的后几张，平台不对的，超过 MaxStatements 张的）。Count 是网易说的张数（没给时
// 为 -1）。
type StatementList struct {
	Statements []Statement
	Skipped    int
	Listed     int
	Count      int64
}

// Incomplete 报告网易这次是不是没列全：说的张数比列出的多（超过 MaxStatements 的部分不算，这里本来就只要那么多）。没列全的
// 一份不能拿来判断哪些结算单是新出的、哪些已经不在了。
func (l *StatementList) Incomplete() bool {
	return l.Count >= 0 && int64(l.Listed) < min(l.Count, MaxStatements)
}

// Statements 读账号在平台 p 上的结算单列表：GET incomes/?platform=pe|pc&start=0&span=600。回复超过 2 MiB 时报错（错误链里有
// ErrResponseTooLarge）；整份的格式不对（data 不是对象、incomes 不是数组、列出了却一张都解析不了）是格式错误。
func (c *Client) Statements(ctx context.Context, s *Session, p Platform) (*StatementList, error) {
	if p != PlatformPE && p != PlatformPC {
		return nil, errors.New("平台只能是 pe 或 pc")
	}
	data, err := c.apiGetLimit(ctx, s, "incomes/", "platform="+string(p)+"&start=0&span="+strconv.Itoa(MaxStatements), statementsLimit)
	if err != nil {
		return nil, err
	}
	return ParseStatements(data, p)
}

// ParseStatements 解析结算单列表的 data 原文。宽容：单张坏的跳过并计数；data 不是对象、incomes 不在或不是数组、列出了却一张
// 都解析不了，才算格式错误。p 是读的平台：单张的 platform 给了而不是它的跳过。
func ParseStatements(data json.RawMessage, p Platform) (*StatementList, error) {
	var d struct {
		Count   flex            `json:"count"`
		Incomes json.RawMessage `json:"incomes"`
	}
	if !isJSONObject(data) || json.Unmarshal(data, &d) != nil {
		return nil, formatError("结算单列表")
	}
	out := &StatementList{Statements: []Statement{}, Count: -1}
	if n, has, ok := d.Count.optionalCount(); ok && has {
		out.Count = n
	}
	if isJSONNull(d.Incomes) && out.Count == 0 {
		return out, nil
	}
	var list []json.RawMessage
	if len(d.Incomes) == 0 || json.Unmarshal(d.Incomes, &list) != nil {
		return nil, formatError("结算单列表")
	}
	out.Listed = len(list)
	seen := map[string]bool{}
	for i, raw := range list {
		if i >= MaxStatements {
			out.Skipped += len(list) - i
			break
		}
		st, ok := parseStatement(raw)
		if !ok || seen[st.ID] || (st.Platform != "" && st.Platform != string(p)) {
			out.Skipped++
			continue
		}
		seen[st.ID] = true
		out.Statements = append(out.Statements, st)
	}
	if len(out.Statements) == 0 && len(list) > 0 {
		return nil, formatError("结算单列表")
	}
	return out, nil
}

type wireStatement struct {
	ID             flex `json:"_id"`
	DataMonth      flex `json:"data_month"`
	Platform       flex `json:"platform"`
	Income         flex `json:"income"`
	Tax            flex `json:"tax"`
	PlayPlan       flex `json:"play_plan_income"`
	Incentive      flex `json:"incentive_income"`
	Available      flex `json:"available_income"`
	TechServiceFee flex `json:"tech_service_fee"`
	TotalUsage     flex `json:"total_usage_price"`
	TotalDiamond   flex `json:"total_diamond"`
	AdjustDiamond  flex `json:"adjust_diamond"`
	Status         flex `json:"status"`
	Type           flex `json:"type"`
	OpTime         flex `json:"op_time"`
}

// statementIDRe 是网易编号的写法（真机是 24 位十六进制）：只认字母、数字、下划线、连字符。
var statementIDRe = regexp.MustCompile(`^[0-9A-Za-z_-]{1,64}$`)

// parseStatement 解析一张。编号、月份不对，税前收益没给或解析不了，别的金额、钻石数给了却解析不了，都算坏的。
func parseStatement(raw json.RawMessage) (Statement, bool) {
	var w wireStatement
	if !isJSONObject(raw) || json.Unmarshal(raw, &w) != nil {
		return Statement{}, false
	}
	var st Statement
	id, ok := w.ID.scalar()
	if st.ID = strings.TrimSpace(id); !ok || !statementIDRe.MatchString(st.ID) {
		return Statement{}, false
	}
	if st.Month, ok = NormalizeMonth(w.DataMonth.str()); !ok || (w.DataMonth.kind != flexString && w.DataMonth.kind != flexNumber) {
		return Statement{}, false
	}
	if w.Income.kind != flexString && w.Income.kind != flexNumber {
		return Statement{}, false
	}
	for _, f := range []struct {
		v   flex
		dst *int64
	}{{w.Income, &st.IncomeFen}, {w.Tax, &st.TaxFen}, {w.PlayPlan, &st.PlayPlanFen}, {w.Incentive, &st.IncentiveFen},
		{w.Available, &st.AvailableFen}, {w.TechServiceFee, &st.TechServiceFeeFen}, {w.TotalUsage, &st.TotalUsageFen}} {
		if *f.dst, ok = fenOf(f.v); !ok {
			return Statement{}, false
		}
	}
	for _, f := range []struct {
		v   flex
		dst *int64
	}{{w.TotalDiamond, &st.TotalDiamond}, {w.AdjustDiamond, &st.AdjustDiamond}} {
		if f.v.kind == flexMissing || f.v.kind == flexNull {
			continue
		}
		n, isInt := f.v.integer()
		if !isInt || n > maxStatementFen || n < -maxStatementFen {
			return Statement{}, false
		}
		*f.dst = n
	}
	st.Platform = statementText(w.Platform)
	st.Status = statementText(w.Status)
	st.Type = statementText(w.Type)
	st.OpTime = statementText(w.OpTime)
	return st, true
}

// statementText 整理一段原文：只认字符串（数字取原文），去掉首尾空白；带控制字符的、不是合法 UTF-8 的当作空串，太长的截到
// maxStatementText 个字节以内（不截断半个字）。
func statementText(f flex) string {
	s, ok := f.scalar()
	if !ok {
		return ""
	}
	s = strings.TrimSpace(s)
	if !utf8.ValidString(s) || strings.ContainsFunc(s, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
		return ""
	}
	return truncateBytes(s, maxStatementText)
}

func truncateBytes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// decimalRe 是十进制写法：可以带正负号、小数点；字符串型的金额和数字型的都按它认（数字型的可以带指数）。
var (
	decimalRe  = regexp.MustCompile(`^[+-]?\d+(\.\d+)?$`)
	numericRe  = regexp.MustCompile(`^-?(\d+(\.\d+)?)([eE][+-]?\d{1,3})?$`)
	monthRe    = regexp.MustCompile(`^(\d{4})-?(\d{1,2})$`)
	hundredRat = big.NewRat(100, 1)
)

// fenOf 把一项金额（元）换成整数分：字符串按十进制解析（"225598.99" → 22559899），数字取原文同样解析；两位以上的小数四舍五入
// 到分（恰好一半时远离 0）。没给、null 算 0；空串、别的写法、原文超过 maxAmountText 个字符、超出上限的 ok 为假。
func fenOf(f flex) (int64, bool) {
	var text string
	switch f.kind {
	case flexMissing, flexNull:
		return 0, true
	}
	if len(f.text) > maxAmountText {
		return 0, false
	}
	switch f.kind {
	case flexString:
		text = strings.TrimSpace(f.text)
		if !decimalRe.MatchString(text) {
			return 0, false
		}
	case flexNumber:
		text = f.text
		if !numericRe.MatchString(text) {
			return 0, false
		}
	default:
		return 0, false
	}
	v, ok := new(big.Rat).SetString(text)
	if !ok {
		return 0, false
	}
	fen := roundRat(v.Mul(v, hundredRat))
	if fen == nil || !fen.IsInt64() || fen.Int64() > maxStatementFen || fen.Int64() < -maxStatementFen {
		return 0, false
	}
	return fen.Int64(), true
}

// roundRat 四舍五入到整数（恰好一半时远离 0）。
func roundRat(v *big.Rat) *big.Int {
	num, den := new(big.Int).Set(v.Num()), v.Denom()
	neg := num.Sign() < 0
	num.Abs(num)
	q, r := new(big.Int).QuoRem(num, den, new(big.Int))
	if r.Lsh(r, 1).Cmp(den) >= 0 {
		q.Add(q, big.NewInt(1))
	}
	if neg {
		q.Neg(q)
	}
	return q
}

// NormalizeMonth 把结算单的 data_month 规整成 YYYY-MM："2026-10"、"202610"、"2026-1" 都认；年在 2000–2100、月在 1–12。
func NormalizeMonth(s string) (string, bool) {
	m := monthRe.FindStringSubmatch(strings.TrimSpace(s))
	if m == nil {
		return "", false
	}
	year, _ := strconv.Atoi(m[1])
	month, _ := strconv.Atoi(m[2])
	if year < 2000 || year > 2100 || month < 1 || month > 12 {
		return "", false
	}
	return m[1] + "-" + twoDigits(month), true
}

func twoDigits(n int) string {
	if n < 10 {
		return "0" + strconv.Itoa(n)
	}
	return strconv.Itoa(n)
}
