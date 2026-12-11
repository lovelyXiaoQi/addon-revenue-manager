package netease

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"slices"
	"strings"
	"testing"
	"time"
)

const (
	testModHex = "c5a1d3b7e9f10235"
	testX0Hex  = "1234567"
)

// repeatedSquare 是最笨的算法：逐次平方取模，用来核对 Exp 分块的结果。
func repeatedSquare(xHex, modHex string, n int) string {
	m, _ := new(big.Int).SetString(modHex, 16)
	x, _ := new(big.Int).SetString(xHex, 16)
	for range n {
		x.Mul(x, x)
		x.Mod(x, m)
	}
	return x.Text(16)
}

type puzzleAnswer struct {
	Keys      []string
	Puzzle    json.RawMessage `json:"puzzle"`
	SpendTime int64           `json:"spendTime"`
	RunTimes  int64           `json:"runTimes"`
	Sid       json.RawMessage `json:"sid"`
	Args      string          `json:"args"`
	ArgsKeys  []string
	X         string
	T         int64
	Sign      json.Number
}

func solveForTest(t *testing.T, clock *fakeClock, info string) (*puzzleAnswer, error) {
	t.Helper()
	c := &Client{Now: clock.Now, Sleep: clock.Sleep}
	o, err := c.solvePuzzle(context.Background(), json.RawMessage(info))
	if err != nil || o == nil {
		return nil, err
	}
	raw, err := o.MarshalJSON()
	if err != nil {
		t.Fatal(err)
	}
	var a puzzleAnswer
	if err := json.Unmarshal(raw, &a); err != nil {
		t.Fatal(err)
	}
	a.Keys, _ = objectKeys(raw)
	a.ArgsKeys, _ = objectKeys([]byte(a.Args))
	var inner struct {
		X    string      `json:"x"`
		T    int64       `json:"t"`
		Sign json.Number `json:"sign"`
	}
	dec := json.NewDecoder(strings.NewReader(a.Args))
	dec.UseNumber()
	if err := dec.Decode(&inner); err != nil {
		t.Fatalf("args 不是 JSON：%q", a.Args)
	}
	a.X, a.T, a.Sign = inner.X, inner.T, inner.Sign
	return &a, nil
}

func puzzleInfo(t, minTime, maxTime string) string {
	return fmt.Sprintf(`{"sid":"sid-1","hashFunc":"VDF_FUNCTION","needCheck":true,"minTime":%s,"maxTime":%s,`+
		`"args":{"mod":"%s","x":"%s","t":%s,"puzzle":"puzzle-<1>"}}`, minTime, maxTime, testModHex, testX0Hex, t)
}

func TestPuzzleAnswerIsTheRepeatedSquare(t *testing.T) {
	clock := newFakeClock()
	a, err := solveForTest(t, clock, puzzleInfo("5000", "30", "2000"))
	if err != nil {
		t.Fatal(err)
	}
	// 36b9d7d243c81695 是用 Python 的 pow(x0, 1 << 5000, mod) 独立算出来的。
	if a.X != "36b9d7d243c81695" || a.X != repeatedSquare(testX0Hex, testModHex, 5000) {
		t.Fatalf("x = %s", a.X)
	}
	if a.RunTimes != 5000 || a.T != 5000 {
		t.Fatalf("runTimes=%d t=%d", a.RunTimes, a.T)
	}
	// 假时钟下计算不花时间：要睡满 minTime，spendTime 正好是 minTime。
	if a.SpendTime != 30 || !slices.Equal(clock.Sleeps(), []time.Duration{30 * time.Millisecond}) {
		t.Fatalf("spendTime=%d sleeps=%v", a.SpendTime, clock.Sleeps())
	}
	signed := "runTimes=5000&spendTime=30&t=5000&x=36b9d7d243c81695"
	if want := fmt.Sprint(murmur3([]byte(signed), 5000)); a.Sign.String() != want || want != "478967699" {
		t.Fatalf("sign=%s want %s（Python 算的是 478967699）", a.Sign, want)
	}
	if !slices.Equal(a.Keys, []string{"puzzle", "spendTime", "runTimes", "sid", "args"}) {
		t.Fatalf("字段顺序：%v", a.Keys)
	}
	if !slices.Equal(a.ArgsKeys, []string{"x", "t", "sign"}) {
		t.Fatalf("args 的字段顺序：%v", a.ArgsKeys)
	}
	if strings.Contains(a.Args, `"sign":"`) {
		t.Fatalf("sign 应是数字：%s", a.Args)
	}
	if string(a.Puzzle) != `"puzzle-<1>"` || string(a.Sid) != `"sid-1"` {
		t.Fatalf("puzzle=%s sid=%s", a.Puzzle, a.Sid)
	}
}

func TestPuzzleAcceptsNumbersAsStrings(t *testing.T) {
	a, err := solveForTest(t, newFakeClock(), `{"sid":7,"minTime":"30","maxTime":"2000",`+
		`"args":{"mod":"0XC5A1D3B7E9F10235","x":" 0x1234567 ","t":"5000","puzzle":12}}`)
	if err != nil {
		t.Fatal(err)
	}
	if a.X != "36b9d7d243c81695" || a.SpendTime != 30 {
		t.Fatalf("x=%s spendTime=%d", a.X, a.SpendTime)
	}
	// sid、puzzle 是数字就原样回数字
	if string(a.Sid) != "7" || string(a.Puzzle) != "12" {
		t.Fatalf("sid=%s puzzle=%s", a.Sid, a.Puzzle)
	}
}

func TestPuzzleWithoutTimesDoesNotSleep(t *testing.T) {
	clock := newFakeClock()
	a, err := solveForTest(t, clock, `{"sid":"s","args":{"mod":"c5a1d3b7e9f10235","x":"1234567","t":50,"puzzle":"p"}}`)
	if err != nil {
		t.Fatal(err)
	}
	if a.SpendTime != 0 || len(clock.Sleeps()) != 0 || a.X != repeatedSquare(testX0Hex, testModHex, 50) {
		t.Fatalf("spendTime=%d sleeps=%v x=%s", a.SpendTime, clock.Sleeps(), a.X)
	}
	// 已经超过 minTime 就不睡
	clock = newFakeClock()
	clock.step = 40 * time.Millisecond
	if _, err := solveForTest(t, clock, puzzleInfo("50", "30", "0")); err != nil {
		t.Fatal(err)
	}
	if len(clock.Sleeps()) != 0 {
		t.Fatalf("不该睡：%v", clock.Sleeps())
	}
}

func TestPuzzleStopsAtMaxTime(t *testing.T) {
	clock := newFakeClock()
	clock.step = time.Millisecond // 每读一次时间过去 1 毫秒：第三块算完时已超过 maxTime=2
	a, err := solveForTest(t, clock, puzzleInfo("100000", "0", "2"))
	if err != nil {
		t.Fatal(err)
	}
	if a.RunTimes != 3*powChunk || a.T != a.RunTimes {
		t.Fatalf("runTimes=%d t=%d", a.RunTimes, a.T)
	}
	if a.X != repeatedSquare(testX0Hex, testModHex, 3*powChunk) {
		t.Fatal("提前停下时的 x 不对")
	}
	signed := fmt.Sprintf("runTimes=%d&spendTime=%d&t=%d&x=%s", a.RunTimes, a.SpendTime, a.RunTimes, a.X)
	if a.Sign.String() != fmt.Sprint(murmur3([]byte(signed), uint32(a.RunTimes))) {
		t.Fatal("sign 应按实际次数和 spendTime 算")
	}
}

func TestPuzzleZeroIterationsAndLargeX(t *testing.T) {
	a, err := solveForTest(t, newFakeClock(), `{"sid":"s","args":{"mod":"c5a1d3b7e9f10235","x":"ABCDEF","t":0,"puzzle":"p"}}`)
	if err != nil {
		t.Fatal(err)
	}
	if a.RunTimes != 0 || a.X != "abcdef" {
		t.Fatalf("runTimes=%d x=%s", a.RunTimes, a.X)
	}
	// x 比模数还大：结果和逐次平方取模一致
	big := "ffffffffffffffffffffffffffff"
	a, err = solveForTest(t, newFakeClock(), `{"sid":"s","args":{"mod":"c5a1d3b7e9f10235","x":"`+big+`","t":3,"puzzle":"p"}}`)
	if err != nil {
		t.Fatal(err)
	}
	if a.X != repeatedSquare(big, testModHex, 3) {
		t.Fatalf("x=%s", a.X)
	}
}

func TestPuzzleSkippedOrRejected(t *testing.T) {
	// 没有题：不带 pVParam
	for _, info := range []string{
		``, `null`, `[]`, `"x"`,
		`{}`,
		`{"needCheck":false}`,
		`{"needCheck":"0","hashFunc":"VDF_FUNCTION"}`,
		`{"args":null}`,
	} {
		o, err := solveForTest(t, newFakeClock(), info)
		if err != nil || o != nil {
			t.Errorf("%s: 应省略 pVParam，得到 %+v, %v", info, o, err)
		}
	}

	long := strings.Repeat("a", 4097)
	hex1025 := strings.Repeat("f", 1025)
	const (
		missing  = "网易登录的安全验证参数缺失"
		partial  = "网易登录的安全验证参数不完整"
		invalid  = "网易登录的安全验证参数无效"
		tooLarge = "网易登录的安全验证参数超出安全上限"
	)
	bad := []struct{ name, info, want string }{
		{"要求校验却没有题", `{"needCheck":true}`, missing},
		{"不认识的算法", `{"hashFunc":"SHA256","args":{"mod":"c5","x":"1","t":1,"puzzle":"p"},"sid":"s"}`, "网易登录要求暂不支持的安全验证（SHA256）"},
		{"args 不是对象", `{"sid":"s","args":"x"}`, invalid},
		{"缺 puzzle", `{"sid":"s","args":{"mod":"c5","x":"1","t":1}}`, partial},
		{"缺 sid", `{"args":{"mod":"c5","x":"1","t":1,"puzzle":"p"}}`, partial},
		{"缺 t", `{"sid":"s","args":{"mod":"c5","x":"1","puzzle":"p"}}`, partial},
		{"缺 mod", `{"sid":"s","args":{"x":"1","t":1,"puzzle":"p"}}`, partial},
		{"sid 是对象", `{"sid":{},"args":{"mod":"c5","x":"1","t":1,"puzzle":"p"}}`, partial},
		{"t 不是整数", `{"sid":"s","args":{"mod":"c5","x":"1","t":"1.5","puzzle":"p"}}`, invalid},
		{"t 为负", `{"sid":"s","args":{"mod":"c5","x":"1","t":-1,"puzzle":"p"}}`, invalid},
		{"mod 为 1", `{"sid":"s","args":{"mod":"1","x":"1","t":1,"puzzle":"p"}}`, invalid},
		{"mod 为 0", `{"sid":"s","args":{"mod":"0","x":"1","t":1,"puzzle":"p"}}`, invalid},
		{"mod 不是十六进制", `{"sid":"s","args":{"mod":"xyz","x":"1","t":1,"puzzle":"p"}}`, invalid},
		{"x 为负", `{"sid":"s","args":{"mod":"c5","x":"-1","t":1,"puzzle":"p"}}`, invalid},
		{"minTime 为负", `{"sid":"s","minTime":-1,"args":{"mod":"c5","x":"1","t":1,"puzzle":"p"}}`, invalid},
		{"minTime 不是数", `{"sid":"s","minTime":"abc","args":{"mod":"c5","x":"1","t":1,"puzzle":"p"}}`, invalid},
		{"t 太大", `{"sid":"s","args":{"mod":"c5","x":"1","t":5000001,"puzzle":"p"}}`, tooLarge},
		{"x 太长", `{"sid":"s","args":{"mod":"c5","x":"` + hex1025 + `","t":1,"puzzle":"p"}}`, tooLarge},
		{"mod 太长", `{"sid":"s","args":{"mod":"` + hex1025 + `","x":"1","t":1,"puzzle":"p"}}`, tooLarge},
		{"puzzle 太长", `{"sid":"s","args":{"mod":"c5","x":"1","t":1,"puzzle":"` + long + `"}}`, tooLarge},
		{"sid 太长", `{"sid":"` + long + `","args":{"mod":"c5","x":"1","t":1,"puzzle":"p"}}`, tooLarge},
		{"minTime 太长", `{"sid":"s","minTime":10001,"args":{"mod":"c5","x":"1","t":1,"puzzle":"p"}}`, tooLarge},
		{"maxTime 太长", `{"sid":"s","maxTime":10001,"args":{"mod":"c5","x":"1","t":1,"puzzle":"p"}}`, tooLarge},
	}
	for _, c := range bad {
		_, err := solveForTest(t, newFakeClock(), c.info)
		var le *LoginError
		if !errors.As(err, &le) || le.Ret != 0 || le.Message != c.want {
			t.Errorf("%s: 应报 %q，得到 %v", c.name, c.want, err)
		}
	}
	// 上限本身是允许的
	ok := `{"sid":"s","minTime":10000,"maxTime":10000,"args":{"mod":"c5","x":"1","t":1,"puzzle":"p"}}`
	if _, err := solveForTest(t, newFakeClock(), ok); err != nil {
		t.Fatalf("上限值应允许：%v", err)
	}
}

func TestPuzzleHonoursCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	clock := newFakeClock()
	c := &Client{Now: clock.Now, Sleep: clock.Sleep}
	_, err := c.solvePuzzle(ctx, json.RawMessage(puzzleInfo("100000", "0", "0")))
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("应可被取消：%v", err)
	}
	// 睡眠中被取消也一样
	_, err = c.solvePuzzle(ctx, json.RawMessage(puzzleInfo("0", "500", "0")))
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("睡眠应可被取消：%v", err)
	}
}

func TestEscapeUnreserved(t *testing.T) {
	if got := escapeUnreserved("aZ09-._~ /&=中"); got != "aZ09-._~%20%2F%26%3D%E4%B8%AD" {
		t.Fatalf("got %s", got)
	}
}
