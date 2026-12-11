package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

// flowPlatform 是只认 token-info 和两个流水接口的假平台；deny 不为空时流水接口回这个 403 的代号；seen 记下流水接口收到的查询串。
func flowPlatform(t *testing.T, deny *string, seen *[]string) *httptest.Server {
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+secret {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/api/flow/") {
			*seen = append(*seen, r.URL.Path+"?"+r.URL.RawQuery)
			if *deny != "" {
				w.WriteHeader(http.StatusForbidden)
				_, _ = w.Write([]byte(`{"code":"` + *deny + `","detail":"不行"}`))
				return
			}
		}
		switch r.URL.Path {
		case "/api/auth/token-info":
			_, _ = w.Write([]byte(`{"name":"查流水","prefix":"arris_pa","effective_scopes":["uploads.read","uploads.write","income.read"],"username":"walter","display_name":"小明"}`))
		case "/api/flow/daily":
			_, _ = w.Write([]byte(`[{"day":"2026-12-08","order_count":3,"refund_count":1,"gross_diamonds":900,"refund_diamonds":300,"net_diamonds":600},
				{"day":"2026-12-09","order_count":0,"refund_count":0,"gross_diamonds":0,"refund_diamonds":0,"net_diamonds":0},
				{"day":"2026-12-10","order_count":12,"refund_count":0,"gross_diamonds":3600,"refund_diamonds":0,"net_diamonds":3600}]`))
		case "/api/flow/components":
			_, _ = w.Write([]byte(`[{"component_id":7,"name":"齿轮工坊","item_id":"4692000000000003860","account_id":1,"account_label":"主账号",
				"platforms":[{"platform":"pe","totals":{"order_count":15,"refund_count":1,"gross_diamonds":4500,"refund_diamonds":300,"net_diamonds":4200}}],
				"totals":{"order_count":15,"refund_count":1,"gross_diamonds":4500,"refund_diamonds":300,"net_diamonds":4200},"has_shares":true},
				{"component_id":9,"name":"旅行背包","item_id":"4692000000000003861","account_id":2,"account_label":"副账号",
				"platforms":[],"totals":{"order_count":0,"refund_count":0,"gross_diamonds":0,"refund_diamonds":0,"net_diamonds":0},"has_shares":false}]`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(ts.Close)
	return ts
}

// b121：arrisctl flow daily / components——日期的换算（默认最近 7 天、--days）、超跨度在本地就报（不发请求）、表格（表头用平台的叫法、
// 末尾合计）与 --json、--account 写名字时从按组件的结果里认；令牌没有范围、本人没有权限时说清是哪一种。whoami 显示范围的展示名。
func TestFlowCommands(t *testing.T) {
	deny := ""
	var seen []string
	ts := flowPlatform(t, &deny, &seen)
	var out, errb bytes.Buffer
	a := &app{stdout: &out, stderr: &errb, credDir: t.TempDir(), taskDir: t.TempDir(), httpc: ts.Client(), isTerminal: func() bool { return false },
		getenv: func(k string) string { return map[string]string{"ARRIS_URL": ts.URL, "ARRIS_TOKEN": secret}[k] },
		now:    func() time.Time { return time.Date(2026, 12, 9, 17, 30, 0, 0, time.UTC) }} // 北京时间 12-10
	run := func(want int, args ...string) string {
		t.Helper()
		out.Reset()
		errb.Reset()
		if code := a.run(context.Background(), args); code != want {
			t.Fatalf("%v：%d %s", args, code, errb.String())
		}
		if os.Getenv("ARRISCTL_DUMP") != "" {
			t.Logf("$ arrisctl %s\n%s%s", strings.Join(args, " "), out.String(), errb.String())
		}
		return out.String() + errb.String()
	}

	got := run(0, "flow", "daily")
	if seen[0] != "/api/flow/daily?from=2026-12-04&to=2026-12-10" {
		t.Fatalf("默认最近 7 天：%v", seen)
	}
	for _, w := range []string{"2026-12-04 至 2026-12-10（北京日期）  两个平台合计  单位：订单数、钻石数（不是钱）", "日期        订单数  退款单数  总钻石  退款钻石  净钻石",
		"2026-12-08       3         1     900       300     600", "合计            15         1    4500       300    4200"} {
		if !strings.Contains(got, w) {
			t.Errorf("表里没有 %q：\n%s", w, got)
		}
	}
	seen = nil
	got = run(0, "flow", "daily", "--days", "30", "--platform", "pe", "--component", "7", "--json")
	var r struct {
		From, To string
		Days     []map[string]any
		Total    map[string]int64
	}
	if err := json.Unmarshal([]byte(got), &r); err != nil || r.From != "2026-11-11" || r.To != "2026-12-10" || len(r.Days) != 3 || r.Total["net_diamonds"] != 4200 ||
		seen[0] != "/api/flow/daily?component_id=7&from=2026-11-11&platform=pe&to=2026-12-10" {
		t.Fatalf("--json：%v %s %v", err, got, seen)
	}
	seen = nil
	got = run(0, "flow", "components", "--from", "2026-12-01", "--to", "2026-12-10", "--account", "副账号")
	if len(seen) != 2 || !strings.HasSuffix(seen[1], "account_id=2&from=2026-12-01&to=2026-12-10") {
		t.Fatalf("--account 写名字：%v", seen)
	}
	for _, w := range []string{"组件编号  组件      网易账号  订单数", "7         齿轮工坊  主账号        15", "          合计", "4200"} {
		if !strings.Contains(got, w) {
			t.Errorf("按组件的表里没有 %q：\n%s", w, got)
		}
	}
	// 超跨度、写法不对：本地就报，不发请求。
	seen = nil
	if got = run(2, "flow", "daily", "--from", "2025-01-01", "--to", "2026-12-10"); !strings.Contains(got, "不能超过 366 天") || len(seen) != 0 {
		t.Fatalf("超跨度：%s %v", got, seen)
	}
	// 没有范围、没有权限：说清是哪一种。
	deny = "token_not_allowed"
	if got = run(1, "flow", "daily"); !strings.Contains(got, "没有『查询流水』的范围") || !strings.Contains(got, "arrisctl login") ||
		strings.Contains(got, secret) {
		t.Fatalf("没有范围：%s", got)
	}
	deny = "forbidden"
	if got = run(1, "flow", "components"); !strings.Contains(got, "没有查看流水的权限") || !strings.Contains(got, "令牌不用重建") {
		t.Fatalf("没有权限：%s", got)
	}
	deny = ""
	if got = run(0, "whoami"); !strings.Contains(got, "范围 查看提交（uploads.read）、准备和提交上传（uploads.write）、查询流水（income.read）") {
		t.Fatalf("whoami：%s", got)
	}
	if got = run(0, "help"); !strings.Contains(got, "arrisctl flow daily") || !strings.Contains(got, "arrisctl flow components") {
		t.Fatalf("help：%s", got)
	}
}
