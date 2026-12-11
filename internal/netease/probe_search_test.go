package netease

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

// 探测用的候选搜索：只认手机版、只认 item_name、pri_type、mc_status（不带分页参数），item_name 1–20 个字；data 原样返回。
func TestItemSearchRaw(t *testing.T) {
	var got *http.Request
	c, n := probeServer(t, func(w http.ResponseWriter, r *http.Request) {
		got = r
		_, _ = io.WriteString(w, `{"status":"ok","data":{"count":1,"item":[{"item_id":"1"}]}}`)
	})
	s, _ := SessionFromCookieHeader("NTES_SESS=abc")
	ctx := context.Background()
	for _, bad := range []struct {
		p Platform
		q url.Values
	}{
		{PlatformPC, url.Values{"item_name": {"前置"}}},
		{PlatformPE, url.Values{"start": {"0"}}},
		{PlatformPE, url.Values{"item_name": {"a", "b"}}},
		{PlatformPE, url.Values{"item_name": {strings.Repeat("字", 21)}}},
		{PlatformPE, url.Values{"item_name": {" "}}},
	} {
		if _, err := c.ItemSearchRaw(ctx, s, bad.p, bad.q); err == nil {
			t.Errorf("%v %v 认了", bad.p, bad.q)
		}
	}
	if *n != 0 {
		t.Fatalf("不合规的也发了 %d 个", *n)
	}
	data, err := c.ItemSearchRaw(ctx, s, PlatformPE, url.Values{"item_name": {"前置"}, "pri_type": {"9"}})
	if err != nil || string(data) != `{"count":1,"item":[{"item_id":"1"}]}` || got.Method != http.MethodGet ||
		got.URL.Path != "/items/categories/pe/" || got.URL.Query().Get("pri_type") != "9" || got.URL.Query().Get("item_name") != "前置" {
		t.Fatalf("%s %v %s %s", data, err, got.URL.Path, got.URL.RawQuery)
	}
}
