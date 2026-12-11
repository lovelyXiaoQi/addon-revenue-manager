package arrismcp

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"arris/internal/client"
	"arris/internal/localpack"
)

// b121：flow_daily、flow_components 两个只读工具——标了 readOnlyHint；作品编号只留后 4 位；默认最近 7 天；令牌没有范围时工具照常
// 登记，调用时回清楚的错误（同命令行的说法）。
// b124：flow_daily 一次最多 92 天（92 天每天都有数也压得进回答上限；93 天在本地就报错、不发请求），全是 0 的日子折成 zero_days；
// flow_components 仍是 366 天。
func TestFlowTools(t *testing.T) {
	deny := ""
	busy := false // 每天都有数（而且数大）：测 92 天逐天列的大小
	var seen []string
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.URL.Path+"?"+r.URL.RawQuery)
		if deny != "" {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"code":"` + deny + `","detail":"不行"}`))
			return
		}
		switch r.URL.Path {
		case "/api/flow/daily":
			// 同平台：[from, to] 每天一项，没有数据的日子是 0。
			from, _ := time.Parse(time.DateOnly, r.URL.Query().Get("from"))
			to, _ := time.Parse(time.DateOnly, r.URL.Query().Get("to"))
			var days []client.FlowDay
			for d := from; !d.After(to); d = d.AddDate(0, 0, 1) {
				day := client.FlowDay{Day: d.Format(time.DateOnly)}
				switch {
				case busy:
					day.FlowTotals = client.FlowTotals{OrderCount: 123456, RefundCount: 1234, GrossDiamonds: 987654321, RefundDiamonds: 1234567, NetDiamonds: 986419754}
				case day.Day == "2026-12-08":
					day.FlowTotals = client.FlowTotals{OrderCount: 3, RefundCount: 1, GrossDiamonds: 900, RefundDiamonds: 300, NetDiamonds: 600}
				case day.Day == "2026-12-10":
					day.FlowTotals = client.FlowTotals{OrderCount: 12, GrossDiamonds: 3600, NetDiamonds: 3600}
				}
				days = append(days, day)
			}
			_ = json.NewEncoder(w).Encode(days)
		case "/api/flow/components":
			_, _ = w.Write([]byte(`[{"component_id":7,"name":"齿轮工坊","item_id":"4692000000000003860","account_id":1,"account_label":"主账号","platforms":[],
				"totals":{"order_count":12,"refund_count":0,"gross_diamonds":3600,"refund_diamonds":0,"net_diamonds":3600},"has_shares":true}]`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(ts.Close)
	old := flowNow
	flowNow = func() time.Time { return time.Date(2026, 12, 9, 17, 30, 0, 0, time.UTC) } // 北京时间 12-10 01:30
	t.Cleanup(func() { flowNow = old })
	h := &harness{t: t, root: t.TempDir(), http: ts.Client()}
	h.creds = func() (localpack.Creds, error) { return localpack.Creds{URL: ts.URL, Token: secret}, nil }
	cs := h.connect(versions[0], nil)
	list, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	found := 0
	for _, tl := range list.Tools {
		if tl.Name == "flow_daily" || tl.Name == "flow_components" {
			found++
			if tl.Annotations == nil || !tl.Annotations.ReadOnlyHint || !strings.Contains(tl.Description, "不是钱") {
				t.Errorf("%s：%+v", tl.Name, tl.Annotations)
			}
			if want := map[string]string{"flow_daily": "最多 92 天", "flow_components": "最多 366 天"}[tl.Name]; !strings.Contains(tl.Description, want) {
				t.Errorf("%s 的说明里要写明%s：%s", tl.Name, want, tl.Description)
			}
			if raw, _ := json.Marshal(tl.InputSchema); !strings.Contains(string(raw), "flow_daily 最多跨 92 天") {
				t.Errorf("%s 的参数说明里要写明 flow_daily 最多 92 天：%s", tl.Name, raw)
			}
		}
	}
	if found != 2 {
		t.Fatalf("工具：%d", found)
	}

	type dailyOut struct {
		From, To string
		Days     []client.FlowDay  `json:"days"`
		ZeroDays *int              `json:"zero_days"`
		Total    client.FlowTotals `json:"total"`
		Note     string            `json:"note"`
	}
	daily := func(args map[string]any) (dailyOut, string) {
		t.Helper()
		res, text := call(t, cs, "flow_daily", args)
		var out dailyOut
		if res.IsError || json.Unmarshal([]byte(text), &out) != nil {
			t.Fatalf("flow_daily %v：%s", args, text)
		}
		return out, text
	}

	// 默认最近 7 天：两天有数逐天列，另外 5 天全 0 只给个数。
	out, text := daily(map[string]any{})
	if seen[0] != "/api/flow/daily?from=2026-12-04&to=2026-12-10" || len(out.Days) != 2 || out.Days[0].Day != "2026-12-08" ||
		out.Days[1].Day != "2026-12-10" || out.ZeroDays == nil || *out.ZeroDays != 5 || out.Total.NetDiamonds != 4200 ||
		!strings.Contains(out.Note, "不是钱") || !strings.Contains(out.Note, "zero_days") {
		t.Fatalf("flow_daily 默认：%s %v", text, seen)
	}
	// 一天都没有数：days 是空列表（不是 null），zero_days 是天数。
	if out, text = daily(map[string]any{"from": "2026-11-01", "to": "2026-11-30"}); out.Days == nil || len(out.Days) != 0 ||
		*out.ZeroDays != 30 || !strings.Contains(text, `"days":[]`) {
		t.Fatalf("全 0：%s", text)
	}

	// 92 天、每天都有数：照常逐天列（压得进回答上限）。
	busy = true
	if out, text = daily(map[string]any{"from": "2026-09-10", "to": "2026-12-10"}); len(out.Days) != 92 || *out.ZeroDays != 0 ||
		out.Total.OrderCount != 92*123456 || len(text) > MaxAnswerBytes {
		t.Fatalf("92 天：%d 天、%d 字节", len(out.Days), len(text))
	}
	if out, _ = daily(map[string]any{"days": 92}); out.From != "2026-09-10" || len(out.Days) != 92 {
		t.Fatalf("days 92：%+v", out.From)
	}
	busy = false

	// 93 天（from / to 或 days）、跨一年多：在本地就报错，说的是 flow_daily 自己的上限和办法，不发请求。
	before := len(seen)
	for _, args := range []map[string]any{{"from": "2026-09-09", "to": "2026-12-10"}, {"days": 93}, {"from": "2025-01-01", "to": "2026-12-10"}, {"days": 400}} {
		res, text := call(t, cs, "flow_daily", args)
		if !res.IsError || !strings.Contains(text, "flow_daily 一次最多 92 天：分段查，或用 flow_components 看这段时间的合计") ||
			strings.Contains(text, "366") || strings.Contains(text, "form_options") {
			t.Fatalf("flow_daily %v：%s", args, text)
		}
	}
	if len(seen) != before {
		t.Fatalf("超了上限不该发请求：%v", seen[before:])
	}

	// flow_components：366 天照常，367 天报平台同样的上限；作品编号只留后 4 位。
	res, text := call(t, cs, "flow_components", map[string]any{"from": "2025-12-10", "to": "2026-12-10", "platform": "pe"})
	if res.IsError || !strings.Contains(seen[len(seen)-1], "from=2025-12-10") || strings.Contains(text, "4692000000000003860") ||
		!strings.Contains(text, "…3860") || !strings.Contains(text, `"component_id":7`) {
		t.Fatalf("flow_components 366 天：%s", text)
	}
	if res, text = call(t, cs, "flow_components", map[string]any{"from": "2025-12-09", "to": "2026-12-10"}); !res.IsError || !strings.Contains(text, "不能超过 366 天") {
		t.Fatalf("flow_components 367 天：%s", text)
	}

	deny = "token_not_allowed"
	if res, text = call(t, cs, "flow_components", map[string]any{}); !res.IsError || !strings.Contains(text, "没有『查询流水』的范围") {
		t.Fatalf("没有范围：%s", text)
	}
}

// b124：回答太大时的说法不点名别的工具；form_options 换成它自己的办法（part）。
func TestTooBigWording(t *testing.T) {
	big := strings.Repeat("字", MaxAnswerBytes)
	_, err := fit(big, nil)
	if err == nil || strings.Contains(err.Error(), "form_options") || strings.Contains(err.Error(), "list_submissions") {
		t.Fatalf("通用的说法：%v", err)
	}
	if e := tooBigHint(err, "用 part 分开要"); e == nil || !strings.Contains(e.Error(), "用 part 分开要") {
		t.Fatalf("form_options 的说法：%v", e)
	}
	if e := tooBigHint(fmt.Errorf("别的错"), "用 part 分开要"); e.Error() != "别的错" {
		t.Fatalf("别的错误原样：%v", e)
	}
	if e := tooBigHint(nil, "x"); e != nil {
		t.Fatalf("没有错误：%v", e)
	}
}
