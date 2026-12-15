package main

import (
	"net/url"
	"os"
	"strings"
	"testing"
)

func TestPromotionsReadOnlyReport(t *testing.T) {
	tr := newTestRun(t)
	tr.write(t, cookieFileName, "NTES_SESS=SESS-SECRET-1")
	tr.fake.custom = func(path string, q url.Values) (string, bool) {
		switch path {
		case "/users/me":
			return "", false
		case "/promotion-banner/setting/":
			return `{"status":"ok","data":{"user":{"limit":{"pe_apply":false}}}}`, true
		case "/setting/common/":
			if q.Get("name") != "promotion_banner_instruction" {
				t.Error(q)
			}
			return `{"status":"ok","data":{"setting":{"apply_tip":"SECRET{{position}}"}}}`, true
		case "/promotion-banner/pe/can_apply/":
			return `{"status":"ok","data":{"permit":{"1797782400":true},"reason":{"1797782400":"SECRET"}}}`, true
		case "/promotion-banner/positions/":
			return `{"status":"ok","data":{"positions":[{"id":6}]}}`, true
		case "/promotion-banner/user-applications/":
			if q.Get("platform") == "pc" {
				return `{"status":"ok","data":{"count":0,"applications":[]}}`, true
			}
			return `{"status":"ok","data":{"count":1,"applications":[{"application_id":"appSECRET","item_id":4668510487232153601,"position_id":6,"start_time":1797782400,"apply_time":1796800000,"status":"SECRET","item_name":"SECRET"}]}}`, true
		case "/items/categories/pe/":
			return `{"status":"ok","data":{"count":1,"item":[{"item_id":"4668510487232153601","item_name":"SECRET","reject_reason":"SECRET"}]}}`, true
		default:
			t.Error("额外请求", path)
			return "", false
		}
	}
	if code := tr.run(t, "--promotions"); code != exitOK {
		t.Fatal(code, tr.stderr)
	}
	if len(tr.fake.methods) != 8 || len(tr.reports(t)) != 1 {
		t.Fatal(tr.fake.paths, tr.stdout, tr.stderr)
	}
	for _, m := range tr.fake.methods {
		if m != "GET" {
			t.Errorf("请求方式 %v", m)
		}
	}
	raw, err := os.ReadFile(tr.reports(t)[0])
	if err != nil {
		t.Fatal(err)
	}
	assertNoSecrets(t, string(raw)+tr.stdout.String()+tr.stderr.String(), testUserID)
	for _, want := range []string{"手机版 1，电脑版 0", "手机版资源中心 1 条", "未知 1", "受限 1 件", "2026-12-21", "已申请 1，预计剩余 4", "未发现手机版账号申请限制", "近期申请提示模板可读取", "请求 8 次"} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("缺 %q：%s", want, raw)
		}
	}
}

func TestPromotionsExclusive(t *testing.T) {
	for _, flag := range []string{"--works", "--incomes", "--file-token"} {
		tr := newTestRun(t)
		if code := tr.run(t, "--promotions", flag); code != exitUsage || len(tr.fake.paths) != 0 || !strings.Contains(tr.stderr.String(), "--promotions") {
			t.Error(code, tr.stderr)
		}
	}
}
