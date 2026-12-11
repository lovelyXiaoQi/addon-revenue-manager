package netease

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"strings"
)

// ItemSearchRaw 是探测工具（cmd/neprobe 的 --works --works-dlc）用的只读搜索：GET items/categories/pe/?<query>，回复的 data
// 原样返回、不解析。前置组件、主包的候选搜索（?pri_type=9&item_name=…、?item_name=…&mc_status=1）在参考实现里有、
// 没有真机实证，先看形状。只认手机版；query 的键只能是 item_name、pri_type、mc_status（不带分页参数：看默认回多少），
// item_name 1–20 个字。平台的业务路径不用它。
func (c *Client) ItemSearchRaw(ctx context.Context, s *Session, p Platform, query url.Values) (json.RawMessage, error) {
	if p != PlatformPE {
		return nil, errors.New("搜索只认手机版")
	}
	for k, vs := range query {
		switch {
		case k != "item_name" && k != "pri_type" && k != "mc_status":
			return nil, errors.New("搜索只认 item_name、pri_type、mc_status")
		case len(vs) != 1:
			return nil, errors.New("每个参数只能给一个值")
		case k == "item_name" && (strings.TrimSpace(vs[0]) == "" || len([]rune(vs[0])) > 20):
			return nil, errors.New("item_name 要是 1–20 个字")
		}
	}
	return c.apiGetLimit(ctx, s, "items/categories/pe/", query.Encode(), smallBodyLimit)
}
