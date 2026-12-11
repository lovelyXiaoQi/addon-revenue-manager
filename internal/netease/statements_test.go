package netease

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
)

// fakeStatements 是照真机形状编的结算单列表（金额、编号都是编的）。
const fakeStatements = `{"count":4,"incomes":[
 {"_id":"0a1b2c3d4e5f60718293a4b5","data_month":"2026-10","platform":"pe","income":"225598.99","tax":"0.00","play_plan_income":"17800.00",
  "incentive_income":"1200.50","available_income":"225598.99","available_detail":[{"data_month":"2026-10","income":"225598.99"}],
  "total_diamond":61234567,"adjust_diamond":-120,"tech_service_fee":12.345,"total_usage_price":0.005,"op_time":"2026-11-10 08:00:00",
  "status":"applying","type":"company_owned"},
 {"_id":"0a1b2c3d4e5f60718293a4b6","data_month":"202609","platform":"pe","income":"0.00","tax":"0.00","play_plan_income":"0.00",
  "incentive_income":"0.00","available_income":"0.00","total_diamond":0,"adjust_diamond":0,"tech_service_fee":0,"total_usage_price":0,
  "op_time":"2026-10-10 08:00:00","status":"pay_success","type":"individual_withhold"},
 {"_id":"0a1b2c3d4e5f60718293a4b7","data_month":"2026-1","income":"17800.00","tax":"2848.00","status":"some_new_status","type":"x_type"},
 {"_id":"0a1b2c3d4e5f60718293a4b8","data_month":"2026-02","platform":"pe","income":"1,000.00"}
]}`

func TestParseStatementsRealShape(t *testing.T) {
	got, err := ParseStatements([]byte(fakeStatements), PlatformPE)
	if err != nil {
		t.Fatal(err)
	}
	if got.Count != 4 || got.Skipped != 1 || len(got.Statements) != 3 {
		t.Fatalf("%+v", got)
	}
	a := got.Statements[0]
	if a.ID != "0a1b2c3d4e5f60718293a4b5" || a.Month != "2026-10" || a.IncomeFen != 22559899 || a.TaxFen != 0 || a.PlayPlanFen != 1780000 ||
		a.IncentiveFen != 120050 || a.AvailableFen != 22559899 || a.TotalDiamond != 61234567 || a.AdjustDiamond != -120 ||
		a.TechServiceFeeFen != 1235 || a.TotalUsageFen != 1 || a.Status != "applying" || a.Type != "company_owned" ||
		a.OpTime != "2026-11-10 08:00:00" || a.Platform != "pe" {
		t.Fatalf("%+v", a)
	}
	if b := got.Statements[1]; b.Month != "2026-09" || b.IncomeFen != 0 || b.Status != "pay_success" || b.Type != "individual_withhold" {
		t.Fatalf("%+v", b)
	}
	// 不认识的状态、类型原样留着；没给的金额算 0；没有 platform 的照收。
	if c := got.Statements[2]; c.Month != "2026-01" || c.IncomeFen != 1780000 || c.TaxFen != 284800 || c.Status != "some_new_status" ||
		c.Type != "x_type" || c.PlayPlanFen != 0 || c.Platform != "" {
		t.Fatalf("%+v", c)
	}
}

// 金额字符串转分不丢精度：按十进制解析，不经过浮点。
func TestStatementFenPrecision(t *testing.T) {
	for in, want := range map[string]int64{`"225598.99"`: 22559899, `"0.00"`: 0, `"17800.00"`: 1780000, `"0.1"`: 10, `"-3.50"`: -350,
		`"92233720.37"`: 9223372037, `"0.005"`: 1, `"0.004"`: 0, `"-0.005"`: -1, `12.345`: 1235, `1e3`: 100000, `0.29`: 29,
		`null`: 0} {
		var f flex
		if err := f.UnmarshalJSON([]byte(in)); err != nil {
			t.Fatal(err)
		}
		if got, ok := fenOf(f); !ok || got != want {
			t.Errorf("%s → %d %v，want %d", in, got, ok, want)
		}
	}
	// 原文超过 32 个字符的不解析（超长的数字串解析很慢）；32 个字符以内的照常。
	if got, ok := fenOf(flex{kind: flexString, text: "0.000000000000000000000000000001"}); !ok || got != 0 {
		t.Errorf("32 个字符：%d %v", got, ok)
	}
	for _, in := range []string{`"1,000.00"`, `"abc"`, `""`, `"1e3"`, `"1/3"`, `true`, `{}`, `"1000000000.01"`, `"Infinity"`, `".5"`,
		`"0.0000000000000000000000000000001"`, `"` + strings.Repeat("9", 100000) + `"`, strings.Repeat("1", 40)} {
		var f flex
		_ = f.UnmarshalJSON([]byte(in))
		if got, ok := fenOf(f); ok {
			t.Errorf("%s 应解析不了，得到 %d", in, got)
		}
	}
}

func TestNormalizeMonth(t *testing.T) {
	for in, want := range map[string]string{"2026-10": "2026-10", "202610": "2026-10", "2026-1": "2026-01", " 2026-09 ": "2026-09",
		"202601": "2026-01"} {
		if got, ok := NormalizeMonth(in); !ok || got != want {
			t.Errorf("%q → %q %v", in, got, ok)
		}
	}
	for _, in := range []string{"2026-13", "2026-00", "1999-12", "26-10", "2026/10", "", "2026-100", "abcd-10"} {
		if got, ok := NormalizeMonth(in); ok {
			t.Errorf("%q 应不认，得到 %q", in, got)
		}
	}
}

// 坏的单张跳过并计数：编号、月份不对，税前收益没给，金额写法不对，重复的编号，平台不对，超过上限的；整份坏了才报错。
func TestParseStatementsSkipsBadOnes(t *testing.T) {
	data := `{"incomes":[
	 {"_id":"a1","data_month":"2026-10","income":"1.00"},
	 {"_id":"a1","data_month":"2026-11","income":"2.00"},
	 {"_id":"bad id!","data_month":"2026-10","income":"1.00"},
	 {"_id":"a2","data_month":"2026-13","income":"1.00"},
	 {"_id":"a3","data_month":"2026-10"},
	 {"_id":"a4","data_month":"2026-10","income":"1.00","tax":"x"},
	 {"_id":"a5","data_month":"2026-10","income":"1.00","total_diamond":"1.5"},
	 {"_id":"a6","data_month":"2026-10","income":"1.00","platform":"pc"},
	 {"_id":"a7","data_month":"2026-10","income":"1.00","status":"bad\nstatus","op_time":"` + strings.Repeat("长", 40) + `"},
	 "not an object",
	 {"_id":12345,"data_month":202611,"income":3}
	]}`
	got, err := ParseStatements([]byte(data), PlatformPE)
	if err != nil {
		t.Fatal(err)
	}
	if got.Skipped != 8 || len(got.Statements) != 3 || got.Count != -1 {
		t.Fatalf("%+v", got)
	}
	if s := got.Statements[1]; s.ID != "a7" || s.Status != "" || len(s.OpTime) > maxStatementText || !strings.HasPrefix(s.OpTime, "长") {
		t.Fatalf("%+v", s)
	}
	if s := got.Statements[2]; s.ID != "12345" || s.Month != "2026-11" || s.IncomeFen != 300 {
		t.Fatalf("%+v", s)
	}
	for _, bad := range []string{`[]`, `{"incomes":{}}`, `{"count":3}`, `{"incomes":[{"_id":"x"}]}`, `"x"`} {
		if _, err := ParseStatements([]byte(bad), PlatformPE); err == nil {
			t.Errorf("%s 应报格式错误", bad)
		}
	}
	if got, err := ParseStatements([]byte(`{"count":0,"incomes":null}`), PlatformPE); err != nil || len(got.Statements) != 0 {
		t.Fatalf("%+v %v", got, err)
	}
	if got, err := ParseStatements([]byte(`{"count":0,"incomes":[]}`), PlatformPE); err != nil || len(got.Statements) != 0 || got.Count != 0 ||
		got.Incomplete() {
		t.Fatalf("%+v %v", got, err)
	}
	// 网易说有 48 张、列出的少：没列全（坏的单张也算列出了）。
	if got, err := ParseStatements([]byte(`{"count":48,"incomes":[]}`), PlatformPE); err != nil || !got.Incomplete() || got.Listed != 0 {
		t.Fatalf("%+v %v", got, err)
	}
	if got, err := ParseStatements([]byte(`{"count":2,"incomes":[{"_id":"a1","data_month":"2026-10","income":"1.00"},"bad"]}`), PlatformPE); err != nil ||
		got.Incomplete() || got.Listed != 2 || got.Skipped != 1 {
		t.Fatalf("%+v %v", got, err)
	}
	if got, err := ParseStatements([]byte(`{"incomes":[]}`), PlatformPE); err != nil || got.Incomplete() {
		t.Fatalf("没给总数不算没列全：%+v %v", got, err)
	}
	var many strings.Builder
	many.WriteString(`{"incomes":[`)
	for i := range MaxStatements + 5 {
		if i > 0 {
			many.WriteString(",")
		}
		many.WriteString(`{"_id":"id` + itoaTest(i) + `","data_month":"2026-10","income":"1.00"}`)
	}
	many.WriteString(`]}`)
	if got, err := ParseStatements([]byte(many.String()), PlatformPE); err != nil || len(got.Statements) != MaxStatements || got.Skipped != 5 {
		t.Fatalf("%d %d %v", len(got.Statements), got.Skipped, err)
	}
}

func itoaTest(i int) string {
	const digits = "0123456789"
	if i < 10 {
		return digits[i : i+1]
	}
	return itoaTest(i/10) + digits[i%10:i%10+1]
}

// 请求：GET incomes/（带尾斜杠），platform 是 pe / pc（不是 comp）；回复太大报错；平台不对不发请求。
func TestStatementsRequest(t *testing.T) {
	f, c, _ := newFakeNetEase(t)
	ctx, s := context.Background(), loggedIn(t)
	f.on("/incomes/", reply(`{"status":"ok","data":`+fakeStatements+`}`))
	got, err := c.Statements(ctx, s, PlatformPE)
	if err != nil || len(got.Statements) != 3 {
		t.Fatalf("%+v %v", got, err)
	}
	if _, err := c.Statements(ctx, s, PlatformPC); err != nil {
		t.Fatal(err)
	}
	calls := f.find("/incomes/")
	if len(calls) != 2 || calls[0].Method != http.MethodGet || calls[0].Query != "platform=pe&start=0&span=600" ||
		calls[1].Query != "platform=pc&start=0&span=600" {
		t.Fatalf("%+v", calls)
	}
	if len(f.find("/incomes")) != 0 {
		t.Fatalf("不带尾斜杠的路径不该请求：%v", f.names())
	}
	f.on("/incomes/", reply(`{"status":"ok","data":{"incomes":[],"x":"`+strings.Repeat("a", 2<<20)+`"}}`))
	if _, err := c.Statements(ctx, s, PlatformPE); !errors.Is(err, ErrResponseTooLarge) {
		t.Fatalf("回复太大：%v", err)
	}
	if _, err := c.Statements(ctx, s, Platform("comp")); err == nil {
		t.Fatal("平台不对应报错")
	}
}

// users/me 多取一个 pay_type（只认文字）。
func TestUserInfoPayType(t *testing.T) {
	f, c, _ := newFakeNetEase(t)
	ctx, s := context.Background(), loggedIn(t)
	f.on("/users/me", reply(`{"status":"ok","data":{"user_id":"123","nickname":"n","pay_type":"company_owned","card_no":"6222","real_name":"x"}}`))
	info, err := c.UserInfo(ctx, s)
	if err != nil || info.PayType != "company_owned" {
		t.Fatalf("%+v %v", info, err)
	}
	for _, v := range []string{`1`, `null`, `{}`, `"bad\ntype"`, `"` + strings.Repeat("a", 65) + `"`} {
		f.on("/users/me", reply(`{"status":"ok","data":{"user_id":"123","pay_type":`+v+`}}`))
		if info, err := c.UserInfo(ctx, s); err != nil || info.PayType != "" {
			t.Errorf("%s → %+v %v", v, info, err)
		}
	}
}
