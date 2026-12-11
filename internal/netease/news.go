package netease

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
)

// 开发者平台首页的“新闻”：公告、活动、功能上新，每条链到 mc.163.com 上的一篇文章。
//
// 出处只有一份，而且不是代码：mcdev_income 的 docs/api_endpoints.json（一次浏览器抓包整理出来的接口表）里
// GET square/news/ 的回复样本——data.count 和 data.data[]，每条有 title、content（一句话摘要）、link，没有编号；
// 抓包时没带任何查询参数，count 和条数一样（都是 5），看不出翻页的写法。没有参考实现在代码里用它，探测工具会核对。

// NewsItem 是一条新闻。
type NewsItem struct {
	Title   string
	Summary string // content：一句话摘要
	Link    string // 文章地址（http 或 https）
}

// Key 是去重用的键：文章地址；没有地址时用标题。
func (n NewsItem) Key() string {
	if n.Link != "" {
		return n.Link
	}
	return "title:" + n.Title
}

// NewsList 是首页的新闻列表。
type NewsList struct {
	Items    []NewsItem
	Total    int64 // data.count；HasTotal 为假时网易没给
	HasTotal bool
	// Skipped 是因为地址不是 http(s) 网址而跳过的条数（不在 Items 里）。
	Skipped int
}

// DeveloperNews 取开发者平台首页的新闻（GET square/news/，抓包里就是这么写的：带尾斜杠、不带参数）。
// 地址不是 http(s) 网址的那一条跳过（记在 Skipped），别的照常给：一条坏地址不能让整张列表作废。
// 条目既没有标题也没有地址、字段类型不对、列表缺失（而 count 不是 0）时报错。
func (c *Client) DeveloperNews(ctx context.Context, s *Session) (*NewsList, error) {
	data, err := c.apiGetLimit(ctx, s, "square/news/", "", smallBodyLimit)
	if err != nil {
		return nil, err
	}
	return decodeNews(data)
}

func decodeNews(data json.RawMessage) (*NewsList, error) {
	var d struct {
		Data  json.RawMessage `json:"data"`
		Count flex            `json:"count"`
	}
	if !isJSONObject(data) || json.Unmarshal(data, &d) != nil {
		return nil, formatError("新闻列表")
	}
	out := &NewsList{Items: []NewsItem{}}
	var ok bool
	if out.Total, out.HasTotal, ok = d.Count.optionalCount(); !ok {
		return nil, formatError("新闻列表")
	}
	if isJSONNull(d.Data) {
		if out.HasTotal && out.Total == 0 {
			return out, nil
		}
		return nil, formatError("新闻列表")
	}
	var list []json.RawMessage
	if json.Unmarshal(d.Data, &list) != nil {
		return nil, formatError("新闻列表")
	}
	for i, raw := range list {
		n, problem := decodeNewsItem(raw)
		switch {
		case problem == badNewsLink:
			out.Skipped++
			continue
		case problem != "":
			return nil, &APIError{HTTPStatus: http.StatusOK, Message: fmt.Sprintf("网易返回的第 %d 条新闻%s", i+1, problem)}
		}
		out.Items = append(out.Items, n)
	}
	return out, nil
}

// badNewsLink 是"地址不是网址"这一种问题：只跳过那一条。
const badNewsLink = "的 link 不是网址"

func decodeNewsItem(raw json.RawMessage) (n NewsItem, problem string) {
	var w struct {
		Title   flex `json:"title"`
		Content flex `json:"content"`
		Link    flex `json:"link"`
	}
	if !isJSONObject(raw) || json.Unmarshal(raw, &w) != nil {
		return n, "不是对象"
	}
	for _, f := range []struct {
		name string
		in   flex
		out  *string
	}{{"title", w.Title, &n.Title}, {"content", w.Content, &n.Summary}, {"link", w.Link, &n.Link}} {
		text, ok := f.in.scalar()
		if !ok {
			return NewsItem{}, "的 " + f.name + " 格式不对"
		}
		*f.out = strings.TrimSpace(text)
	}
	switch {
	case n.Title == "" && n.Link == "":
		return NewsItem{}, "既没有 title 也没有 link"
	case n.Link != "" && !webURL(n.Link):
		// 地址会被放进通知里让人点：只认网址，免得 javascript: 之类的东西混进去。
		return NewsItem{}, badNewsLink
	}
	return n, ""
}

// webURL 报告 s 是不是 http(s) 网址。
func webURL(s string) bool {
	u, err := url.Parse(s)
	return err == nil && (u.Scheme == "https" || u.Scheme == "http") && u.Host != ""
}
