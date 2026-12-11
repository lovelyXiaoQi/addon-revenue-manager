package netease

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"testing"
)

// 回复的样子照 mcdev_income 抓包记下的样本（内容是编的）：data.count 和 data.data[]，每条 title、content、link。
func TestDeveloperNews(t *testing.T) {
	f, c, _ := newFakeNetEase(t)
	f.on("/square/news/", reply(`{"status":"ok","data":{"count":3,"data":[
		{"content":"示例摘要一","link":"https://mc.163.com/developer_cn/news/example-1.html","title":"示例公告一"},
		{"content":"","link":" https://mc.163.com/developer_cn/news/example-2.html ","title":"示例公告二"},
		{"title":"只有标题的公告"}
	]}}`))
	news, err := c.DeveloperNews(context.Background(), loggedIn(t))
	if err != nil {
		t.Fatal(err)
	}
	want := []NewsItem{
		{Title: "示例公告一", Summary: "示例摘要一", Link: "https://mc.163.com/developer_cn/news/example-1.html"},
		{Title: "示例公告二", Link: "https://mc.163.com/developer_cn/news/example-2.html"},
		{Title: "只有标题的公告"},
	}
	if !reflect.DeepEqual(news.Items, want) || news.Total != 3 || !news.HasTotal {
		t.Fatalf("%+v", news)
	}
	// 去重用文章地址；没有地址的用标题
	if news.Items[0].Key() != "https://mc.163.com/developer_cn/news/example-1.html" || news.Items[2].Key() != "title:只有标题的公告" {
		t.Fatalf("%q %q", news.Items[0].Key(), news.Items[2].Key())
	}
	call := f.find("/square/news/")[0]
	if call.Method != http.MethodGet || call.Query != "" || call.Header.Get("Referer") != "https://mcdev.webapp.163.com/" {
		t.Fatalf("%+v", call)
	}
}

func TestDeveloperNewsEmpty(t *testing.T) {
	for _, data := range []string{`{"count":0,"data":[]}`, `{"count":0}`, `{"count":"0","data":null}`, `{"data":[]}`} {
		news, err := decodeNews([]byte(data))
		if err != nil || news.Items == nil || len(news.Items) != 0 {
			t.Errorf("%s: %+v %v", data, news, err)
		}
	}
}

func TestDeveloperNewsFormat(t *testing.T) {
	const bad = "网易返回的新闻列表格式不对"
	cases := []struct{ data, err string }{
		{`[]`, bad},
		{`{"count":2}`, bad}, // 有新闻却没给列表
		{`{"count":1,"data":{}}`, bad},
		{`{"count":"x","data":[]}`, bad},
		{`{"data":["x"]}`, "网易返回的第 1 条新闻不是对象"},
		{`{"data":[{"title":"a"},{"title":{"zh":"b"}}]}`, "网易返回的第 2 条新闻的 title 格式不对"},
		{`{"data":[{"title":"a","content":["x"]}]}`, "网易返回的第 1 条新闻的 content 格式不对"},
		{`{"data":[{"title":"a","link":true}]}`, "网易返回的第 1 条新闻的 link 格式不对"},
		{`{"data":[{"content":"只有摘要"}]}`, "网易返回的第 1 条新闻既没有 title 也没有 link"},
	}
	for _, tc := range cases {
		news, err := decodeNews([]byte(tc.data))
		if ae := asAPIError(t, err); news != nil || ae.Error() != tc.err || ae.HTTPStatus != http.StatusOK {
			t.Errorf("%s: %v %q", tc.data, news, ae.Error())
		}
	}
}

// 补审 E：地址不是网址的那一条跳过（记个数），别的照常给，整张列表不作废。
func TestDeveloperNewsSkipsBadLinks(t *testing.T) {
	news, err := decodeNews([]byte(`{"count":5,"data":[{"title":"好的","link":"https://mc.163.com/news/1.html"},
		{"title":"a","link":"javascript:alert(1)"},{"title":"b","link":"mc.163.com/news"},{"title":"c","link":"https://"},
		{"title":"没有地址"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	want := []NewsItem{{Title: "好的", Link: "https://mc.163.com/news/1.html"}, {Title: "没有地址"}}
	if !reflect.DeepEqual(news.Items, want) || news.Skipped != 3 || news.Total != 5 {
		t.Fatalf("%+v", news)
	}
}

func TestDeveloperNewsNotLoggedIn(t *testing.T) {
	for _, a := range []answer{reply(`{"status":"no_login"}`), {status: http.StatusUnauthorized}} {
		f, c, _ := newFakeNetEase(t)
		f.on("/square/news/", a)
		if _, err := c.DeveloperNews(context.Background(), loggedIn(t)); !errors.Is(err, ErrNotLoggedIn) {
			t.Errorf("%v", err)
		}
	}
	if _, err := (&Client{}).DeveloperNews(context.Background(), nil); !errors.Is(err, ErrNotLoggedIn) {
		t.Fatal(err)
	}
}
