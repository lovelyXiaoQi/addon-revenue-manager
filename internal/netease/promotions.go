package netease

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"arris/internal/bjtime"
)

// 推广页只需要日历、申请记录和可选作品。申请接口即使带 is_check=false 也会写入，查询绝不能调用。
type PromotionWeek struct {
	Start  int64  `json:"start_time"`
	Permit bool   `json:"permit"`
	Reason string `json:"reason"`
	Recent *bool  `json:"recent_records" nullable:"true"`
}

// PromotionApplication 仅保留列表用的字段，申请文案、图片地址及其他账号资料不出协议层。
type PromotionApplication struct {
	ID         string   `json:"application_id"`
	Platform   Platform `json:"platform"`
	ItemID     string   `json:"item_id"`
	Name       string   `json:"item_name"`
	PositionID string   `json:"position_id"`
	Position   string   `json:"position_name"`
	Start      int64    `json:"start_time"`
	Applied    int64    `json:"apply_time"`
	Status     string   `json:"status"`
}

type PromotionItem struct {
	ItemID       string `json:"item_id"`
	Name         string `json:"item_name"`
	Status       string `json:"status"`
	RejectReason string `json:"reject_reason"`
}

func promotionText(f flex) string {
	if f.kind != flexString {
		return ""
	}
	return truncateRunes(RedactEmails(strings.Join(strings.Fields(f.str()), " ")), 300)
}

func promotionTime(n int64) bool {
	// 只认 Unix 秒，避免把毫秒当成未来的档期。
	return n > 0 && n < 1e10
}

func (c *Client) PromotionWeeks(ctx context.Context, s *Session) ([]PromotionWeek, error) {
	data, err := c.apiGetLimit(ctx, s, "promotion-banner/pe/can_apply/", "", smallBodyLimit)
	if err != nil {
		return nil, err
	}
	var d struct {
		Permit map[string]flex `json:"permit"`
		Reason map[string]flex `json:"reason"`
		Recent map[string]flex `json:"recent_records"`
	}
	if json.Unmarshal(data, &d) != nil || d.Permit == nil || len(d.Permit) > 52 {
		return nil, formatError("推广位申请日历")
	}
	out := make([]PromotionWeek, 0, len(d.Permit))
	for k, v := range d.Permit {
		n, err := strconv.ParseInt(k, 10, 64)
		permit := optionalBool(v)
		start := time.Unix(n, 0).In(bjtime.Zone)
		if err != nil || !promotionTime(n) || strconv.FormatInt(n, 10) != k || start.Weekday() != time.Monday || bjtime.Of(start).Start().Unix() != n || permit == nil {
			return nil, formatError("推广位可申请周")
		}
		out = append(out, PromotionWeek{n, *permit, promotionText(d.Reason[k]), optionalBool(d.Recent[k])})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Start < out[j].Start })
	return out, nil
}

// PE 资源中心的普通申请位置为 6。positions 同时返回其它位置，不用其 count 作为可申请名额。
func (c *Client) PromotionResourcePosition(ctx context.Context, s *Session) (bool, error) {
	data, err := c.apiGetLimit(ctx, s, "promotion-banner/positions/", "", smallBodyLimit)
	if err != nil {
		return false, err
	}
	var d struct {
		Positions []struct {
			ID flex `json:"id"`
		} `json:"positions"`
	}
	if json.Unmarshal(data, &d) != nil || d.Positions == nil {
		return false, formatError("推广位置")
	}
	for _, p := range d.Positions {
		if p.ID.str() == "6" {
			return true, nil
		}
	}
	return false, nil
}

// 分页的计数和行都要有。缺一页不能推算为没有申请。每次只读一页，下一页重新经过账号的队列。
type PromotionPage[T any] struct {
	Count int64
	Rows  []T
}

func promotionRows(data json.RawMessage, key string) (int64, []map[string]flex, error) {
	var d map[string]json.RawMessage
	var count flex
	if json.Unmarshal(data, &d) != nil || json.Unmarshal(d["count"], &count) != nil {
		return 0, nil, formatError("推广位列表")
	}
	n, ok := count.integer()
	var rows []map[string]flex
	if !ok || n < 0 || json.Unmarshal(d[key], &rows) != nil || (n != 0 && rows == nil) || int64(len(rows)) > n {
		return 0, nil, formatError("推广位列表")
	}
	return n, rows, nil
}

var promotionID = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,100}$`)

func (c *Client) PromotionApplications(ctx context.Context, s *Session, p Platform, start int) (PromotionPage[PromotionApplication], error) {
	var out PromotionPage[PromotionApplication]
	if p != PlatformPE && p != PlatformPC || start < 0 {
		return out, fmt.Errorf("推广位申请列表参数不对")
	}
	// 申请列表的电脑版参数是 pc，和普通作品列表路径里的 comp 不同。
	q := url.Values{"platform": {string(p)}, "type": {"apply"}, "start": {strconv.Itoa(start)}, "span": {"100"}}
	data, err := c.apiGet(ctx, s, "promotion-banner/user-applications/", q.Encode())
	if err != nil {
		return out, err
	}
	n, rows, err := promotionRows(data, "applications")
	if err != nil {
		return out, err
	}
	out.Count = n
	for _, r := range rows {
		id, _ := r["application_id"].scalar()
		itemID := relateItemID(r["item_id"])
		positionID := relateItemID(r["position_id"])
		st, at := r["start_time"].intOr0(), r["apply_time"].intOr0()
		if !promotionID.MatchString(id) || !promotionTime(st) || !promotionTime(at) {
			return PromotionPage[PromotionApplication]{}, formatError("推广位申请记录")
		}
		out.Rows = append(out.Rows, PromotionApplication{ID: id, Platform: p, ItemID: itemID, Name: promotionText(r["item_name"]),
			PositionID: positionID, Position: promotionText(r["position_name"]), Start: st, Applied: at, Status: promotionText(r["status"])})
	}
	return out, nil
}

func (c *Client) PromotionItems(ctx context.Context, s *Session, start int) (PromotionPage[PromotionItem], error) {
	var out PromotionPage[PromotionItem]
	if start < 0 {
		return out, fmt.Errorf("推广位组件列表起点不对")
	}
	q := url.Values{"scene": {"promotion_banner"}, "special_promotion": {"false"}, "start": {strconv.Itoa(start)}, "span": {"100"}, "item_name": {""}}
	data, err := c.apiGet(ctx, s, "items/categories/pe/", q.Encode())
	if err != nil {
		return out, err
	}
	n, rows, err := promotionRows(data, "item")
	if err != nil {
		return out, err
	}
	out.Count = n
	for _, r := range rows {
		id := relateItemID(r["item_id"])
		if id == "" {
			return PromotionPage[PromotionItem]{}, formatError("推广位组件")
		}
		item := PromotionItem{ItemID: id, Name: promotionText(r["item_name"]), Status: promotionText(r["status"]), RejectReason: promotionText(r["reject_reason"])}
		if r["reject_reason"].kind != flexString {
			item.RejectReason = "资格信息不完整"
		}
		out.Rows = append(out.Rows, item)
	}
	return out, nil
}
