package netease

import (
	"context"
	"encoding/json"
	"math/big"
	"strconv"
	"strings"
	"time"
)

// powInfo 是 powGetP 回复里的 pVInfo：一道 VDF 题，要求把 x 对 mod 连续平方 t 次。数字字段有时是字符串。
type powInfo struct {
	Sid       json.RawMessage `json:"sid"`
	HashFunc  flex            `json:"hashFunc"`
	NeedCheck flex            `json:"needCheck"`
	MaxTime   flex            `json:"maxTime"`
	MinTime   flex            `json:"minTime"`
	Args      json.RawMessage `json:"args"`
}

type powArgs struct {
	Mod    flex            `json:"mod"`
	X      flex            `json:"x"`
	T      flex            `json:"t"`
	Puzzle json.RawMessage `json:"puzzle"`
}

const (
	// 每次用 Exp 连做这么多次平方，块与块之间检查超时和取消。
	powChunk = 20000
	// 防恶意参数的上限（取自 mcdev_income）：真题远小于这些。
	powMaxIterations = 5_000_000
	powMaxHexLen     = 1024
	powMaxFieldLen   = 4096
	powMaxTimeMs     = 10_000
	powHashFunc      = "VDF_FUNCTION"
)

// solvePuzzle 解 powGetP 给的工作量证明题，返回 l 请求里的 pVParam。
// 回复里没有题、网易也没要求校验（needCheck 不为真）时返回 nil，l 请求就不带 pVParam。
//
// 做法：先算满 t 次，再等到 minTime。登录页是“边等边接着算”，可在浏览器的速度下
// 只多算一点；服务器会拒绝明显多于浏览器能算的次数（ret 806），所以这里算满就停、睡够时间。
func (c *Client) solvePuzzle(ctx context.Context, raw json.RawMessage) (object, error) {
	if !isJSONObject(raw) {
		return nil, nil
	}
	var info powInfo
	if err := json.Unmarshal(raw, &info); err != nil {
		return nil, puzzleError("网易登录的安全验证参数无效")
	}
	if h := info.HashFunc.str(); h != "" && h != powHashFunc {
		return nil, puzzleError("网易登录要求暂不支持的安全验证（" + truncateRunes(h, 32) + "）")
	}
	if isJSONNull(info.Args) {
		if info.NeedCheck.truthy() {
			return nil, puzzleError("网易登录的安全验证参数缺失")
		}
		return nil, nil
	}
	if !isJSONObject(info.Args) {
		return nil, puzzleError("网易登录的安全验证参数无效")
	}
	var args powArgs
	if err := json.Unmarshal(info.Args, &args); err != nil {
		return nil, puzzleError("网易登录的安全验证参数无效")
	}

	modText, xText := hexText(args.Mod), hexText(args.X)
	puzzle, puzzleLen, okPuzzle := scalarField(args.Puzzle)
	sid, sidLen, okSid := scalarField(info.Sid)
	target, okT := args.T.integer()
	minMs, okMin := optionalMs(info.MinTime)
	maxMs, okMax := optionalMs(info.MaxTime)
	switch {
	case modText == "" || xText == "" || !args.T.present() || !okPuzzle || !okSid:
		return nil, puzzleError("网易登录的安全验证参数不完整")
	case len(modText) > powMaxHexLen || len(xText) > powMaxHexLen || puzzleLen > powMaxFieldLen || sidLen > powMaxFieldLen ||
		target > powMaxIterations || minMs > powMaxTimeMs || maxMs > powMaxTimeMs:
		return nil, puzzleError("网易登录的安全验证参数超出安全上限")
	}
	mod, okMod := parseHex(modText)
	x, okX := parseHex(xText)
	if !okMod || !okX || !okT || !okMin || !okMax || target < 0 || mod.Cmp(big.NewInt(1)) <= 0 {
		// mod ≤ 1 时 Exp 不取模（或恒为 0），不是一道正常的题。
		return nil, puzzleError("网易登录的安全验证参数无效")
	}

	start := c.now()
	elapsed := func() time.Duration { return c.now().Sub(start) }
	count := int64(0)
	if target > 0 {
		x.Mod(x, mod)
	}
	exp := new(big.Int)
	for count < target {
		step := min(target-count, powChunk)
		exp.Lsh(big.NewInt(1), uint(step))
		x.Exp(x, exp, mod)
		count += step
		if err := ctx.Err(); err != nil {
			return nil, &LoginError{Message: "网易登录的安全验证计算被中断", err: err}
		}
		if maxMs > 0 && elapsed() > time.Duration(maxMs)*time.Millisecond {
			break // 和 Python 一样：超时就交已经算到的结果
		}
	}
	if wait := time.Duration(minMs)*time.Millisecond - elapsed(); wait > 0 {
		if err := c.sleep(ctx, wait); err != nil {
			return nil, &LoginError{Message: "网易登录的安全验证计算被中断", err: err}
		}
	}
	spent := elapsed().Milliseconds()

	xHex := x.Text(16)
	n := strconv.FormatInt(count, 10)
	signed := "runTimes=" + n + "&spendTime=" + strconv.FormatInt(spent, 10) + "&t=" + n + "&x=" + escapeUnreserved(xHex)
	sign := murmur3([]byte(signed), uint32(count))
	// 登录页把 sign 当数字放进 args，args 本身又是一个 JSON 字符串。
	inner, err := object{{"x", xHex}, {"t", count}, {"sign", sign}}.MarshalJSON()
	if err != nil {
		return nil, &LoginError{Message: "网易登录的安全验证参数编码失败", err: err}
	}
	// 登录页提交前会去掉 maxTime、hashFunc，只留这五项，顺序照抄。
	return object{
		{"puzzle", puzzle},
		{"spendTime", spent},
		{"runTimes", count},
		{"sid", sid},
		{"args", string(inner)},
	}, nil
}

func puzzleError(message string) *LoginError {
	return &LoginError{Message: message}
}

// hexText 取十六进制字段的文字，去掉空白和 0x 前缀（这几种写法都认）。
func hexText(f flex) string {
	s := strings.TrimSpace(f.str())
	if len(s) > 2 && (s[:2] == "0x" || s[:2] == "0X") {
		s = s[2:]
	}
	return s
}

// parseHex 解析十六进制的非负整数。
func parseHex(s string) (*big.Int, bool) {
	for i := 0; i < len(s); i++ {
		if !isHexDigit(s[i]) {
			return nil, false
		}
	}
	return new(big.Int).SetString(s, 16)
}

func isHexDigit(b byte) bool {
	return '0' <= b && b <= '9' || 'a' <= b && b <= 'f' || 'A' <= b && b <= 'F'
}

// optionalMs 读 minTime / maxTime：缺失或 null 当 0，否则必须是 0 以上的整数。
func optionalMs(f flex) (int64, bool) {
	if f.kind == flexMissing || f.kind == flexNull || (f.kind == flexString && strings.TrimSpace(f.text) == "") {
		return 0, true
	}
	v, ok := f.integer()
	return v, ok && v >= 0
}

// scalarField 取 sid、puzzle：原样回传网易给的值（类型也不变），只要求是字符串或数字。
// size 是字符串内容（或数字原文）的长度，供检查上限。
func scalarField(raw json.RawMessage) (value json.RawMessage, size int, ok bool) {
	if isJSONNull(raw) {
		return nil, 0, false
	}
	var f flex
	if err := json.Unmarshal(raw, &f); err != nil {
		return nil, 0, false
	}
	if f.kind != flexString && f.kind != flexNumber {
		return nil, 0, false
	}
	return raw, len(f.text), true
}

// escapeUnreserved 按 RFC 3986 编码：字母、数字和 -._~ 之外的字节都写成 %XX（与 Python 的 quote(v, safe='-_.~') 一致）。
func escapeUnreserved(s string) string {
	const hexDigits = "0123456789ABCDEF"
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' || strings.IndexByte("-._~", c) >= 0 {
			b.WriteByte(c)
			continue
		}
		b.WriteByte('%')
		b.WriteByte(hexDigits[c>>4])
		b.WriteByte(hexDigits[c&15])
	}
	return b.String()
}
