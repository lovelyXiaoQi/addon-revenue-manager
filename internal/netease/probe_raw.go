package netease

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
)

// 给探测工具（cmd/neprobe 的 --works）用的只读函数：只发 GET，回复的 data 原样返回、不解析。平台的业务路径不用它们——
// 以后要用哪个接口，按探测工具核实过的形状另写解析。作品 ID 进路径前照 validItemID 检查；请求头、错误、回复大小的
// 上限同 apiGet。返回的原文里有作品名、地址、编号这些：调用方不能把它们原样写进日志、报告。

// RawItemList 是作品列表一次请求的原样：网易说的总数，和每一行的原文（键 → JSON 原文，一个键都不少）。
type RawItemList struct {
	Count      int64 // 网易说的作品数；CountKnown 为假时是 0
	CountKnown bool  // 给了不小于 0 的整数
	Rows       []map[string]json.RawMessage
}

// ItemListRaw 取一个平台的作品列表，每一行原样返回。只发一次请求（start=0、span=114514，和 ListItems 的第一页同一个
// 写法，实测一次就全给了），不翻页：行数比总数少时由调用方说明。data 不是对象、item 不是对象的数组（总数为 0 时的
// null 除外）时报格式错误。
func (c *Client) ItemListRaw(ctx context.Context, s *Session, p Platform) (*RawItemList, error) {
	seg, ok := p.segment()
	if !ok {
		return nil, errors.New("平台只能是 pe 或 pc")
	}
	data, err := c.apiGet(ctx, s, "items/categories/"+seg+"/", fmt.Sprintf("start=0&span=%d&sort=create_time&order=ASC", itemsSpan))
	if err != nil {
		return nil, err
	}
	var d struct {
		Count flex            `json:"count"`
		Item  json.RawMessage `json:"item"`
	}
	if !isJSONObject(data) || json.Unmarshal(data, &d) != nil {
		return nil, formatError("作品列表")
	}
	out := &RawItemList{Rows: []map[string]json.RawMessage{}}
	if n, ok := d.Count.integer(); ok && n >= 0 {
		out.Count, out.CountKnown = n, true
	}
	if isJSONNull(d.Item) {
		if out.CountKnown && out.Count == 0 {
			return out, nil
		}
		return nil, formatError("作品列表")
	}
	var rows []json.RawMessage
	if err := json.Unmarshal(d.Item, &rows); err != nil {
		return nil, formatError("作品列表")
	}
	for _, raw := range rows {
		var row map[string]json.RawMessage
		if !isJSONObject(raw) || json.Unmarshal(raw, &row) != nil {
			return nil, formatError("作品列表")
		}
		out.Rows = append(out.Rows, row)
	}
	return out, nil
}

// ItemDetailRaw 取一个作品的详情：GET items/categories/{段}/{作品ID}（不带尾斜杠，两份参考实现一致），返回回复的 data 原文
// （参考实现说 data 就是作品对象，也见过再包一层 item、detail、data 的写法，这里不管，原样给）。
func (c *Client) ItemDetailRaw(ctx context.Context, s *Session, p Platform, itemID string) (json.RawMessage, error) {
	path, err := itemPath(p, itemID, "")
	if err != nil {
		return nil, err
	}
	return c.apiGet(ctx, s, path, "")
}

// ItemFeedbackRaw 取一个作品的审核反馈，和 ReviewFeedback 是同一个请求（GET items/categories/{段}/{作品ID}/feedback），
// 但不解析、不丢掉空的条目，返回回复的 data 原文：探测工具要看到 data 本来的形状和每一条的原样。
func (c *Client) ItemFeedbackRaw(ctx context.Context, s *Session, p Platform, itemID string) (json.RawMessage, error) {
	path, err := itemPath(p, itemID, "/feedback")
	if err != nil {
		return nil, err
	}
	return c.apiGetLimit(ctx, s, path, "", smallBodyLimit)
}

// UserInfoRaw 取账号信息 users/me，返回回复的 data 原文（同 UserInfo 的请求）。里面有用户编号、昵称、银行卡号这些。
func (c *Client) UserInfoRaw(ctx context.Context, s *Session) (json.RawMessage, error) {
	return c.apiGetLimit(ctx, s, "users/me", "", smallBodyLimit)
}

// McConstsRaw 取作品表单的配置 GET items/mc_consts（slash 为真时带尾斜杠，探测两种写法是不是都行），返回 data 原文。
// 这是网易给所有开发者的公开配置（分类、图位、定价范围、版本、标签……）。
func (c *Client) McConstsRaw(ctx context.Context, s *Session, slash bool) (json.RawMessage, error) {
	path := "items/mc_consts"
	if slash {
		path += "/"
	}
	return c.apiGet(ctx, s, path, "")
}

var settingName = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)

// SettingRaw 取一项公开设置 GET setting/common/?name={name}（如 item_price_setting、async_wait_queue_setting），返回 data 原文。
func (c *Client) SettingRaw(ctx context.Context, s *Session, name string) (json.RawMessage, error) {
	if !settingName.MatchString(name) {
		return nil, errors.New("设置名只能是小写字母、数字和下划线")
	}
	return c.apiGetLimit(ctx, s, "setting/common/", "name="+name, smallBodyLimit)
}

// ItemTagRaw 取默认标签 GET item-tag/，返回 data 原文。要带尾斜杠：不带的回 308（2026-12-09 实测，同 mc_consts）。
func (c *Client) ItemTagRaw(ctx context.Context, s *Session) (json.RawMessage, error) {
	return c.apiGetLimit(ctx, s, "item-tag/", "", smallBodyLimit)
}

var fileTypeName = regexp.MustCompile(`^[a-z0-9_]{1,32}$`)

// FileTokenRaw 要一个上传凭证 GET filepicker/file_token?file_type={fileType}&secure={true|false}，返回 data 原文。只是让网易
// 签发凭证：不传文件、不改任何作品。返回的凭证（Policy <签名>:<base64>）是能拿去上传的东西，调用方不能把它写进日志、报告。
func (c *Client) FileTokenRaw(ctx context.Context, s *Session, fileType string, secure bool) (json.RawMessage, error) {
	if !fileTypeName.MatchString(fileType) {
		return nil, errors.New("file_type 只能是小写字母、数字和下划线")
	}
	return c.apiGetLimit(ctx, s, "filepicker/file_token", "file_type="+fileType+"&secure="+strconv.FormatBool(secure), smallBodyLimit)
}

// itemPath 是 items/categories/{段}/{作品ID}{suffix}。
func itemPath(p Platform, itemID, suffix string) (string, error) {
	seg, ok := p.segment()
	if !ok {
		return "", errors.New("平台只能是 pe 或 pc")
	}
	if !validItemID(itemID) {
		return "", errors.New("作品 ID 格式不对")
	}
	return "items/categories/" + seg + "/" + itemID + suffix, nil
}

// ───── 收益（cmd/neprobe 的 --incomes）─────
//
// 只读：结算单列表、激励金明细、商品化模组概况、数据分析概览。结算单详情 incomes/{id}（回复里有银行卡号、真实姓名）和
// 申请结算 incomes/apply（写操作）不在这里，也不要加。slash 为真时路径带尾斜杠（不带的回 308 时探测工具再试一次）。

// IncomesRaw 取一个平台的结算单列表 GET incomes?platform={pe|pc}&start=0&span=1000（电脑版是 pc，不是 comp），返回 data 原文。
func (c *Client) IncomesRaw(ctx context.Context, s *Session, platform string, slash bool) (json.RawMessage, error) {
	if platform != "pe" && platform != "pc" {
		return nil, errors.New("结算单的平台只能是 pe 或 pc")
	}
	return c.apiGetLimit(ctx, s, slashed("incomes", slash), "platform="+platform+"&start=0&span=1000", smallBodyLimit)
}

// IncentiveFundRaw 取激励金明细 GET incentive_fund/detail?platform={pe|pc}&start=0&span=1000，返回 data 原文。
func (c *Client) IncentiveFundRaw(ctx context.Context, s *Session, platform string, slash bool) (json.RawMessage, error) {
	if platform != "pe" && platform != "pc" {
		return nil, errors.New("激励金明细的平台只能是 pe 或 pc")
	}
	return c.apiGetLimit(ctx, s, slashed("incentive_fund/detail", slash), "platform="+platform+"&start=0&span=1000", smallBodyLimit)
}

// GoodsSummaryRaw 取手机版商品化模组的概况 GET goods/pe/summary，返回 data 原文。
func (c *Client) GoodsSummaryRaw(ctx context.Context, s *Session, slash bool) (json.RawMessage, error) {
	return c.apiGetLimit(ctx, s, slashed("goods/pe/summary", slash), "", smallBodyLimit)
}

// OverviewRaw 取数据分析的概览 GET data_analysis/overview，返回 data 原文。
func (c *Client) OverviewRaw(ctx context.Context, s *Session, slash bool) (json.RawMessage, error) {
	return c.apiGetLimit(ctx, s, slashed("data_analysis/overview", slash), "", smallBodyLimit)
}

func slashed(path string, slash bool) string {
	if slash {
		return path + "/"
	}
	return path
}
