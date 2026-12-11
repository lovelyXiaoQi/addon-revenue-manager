package netease

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
)

// 作品状态：作品列表里每件作品的 status（catalog 原样存进 listings.status）。审核通过、不通过都体现在它上面，
// 网易没有单独的“审核记录”接口（三份参考实现里都没有）；不通过的原因在审核反馈里（ReviewFeedback）。
//
// 出处：MCDevManager 的 data/consts/enums/WorkItemEnum.kt（WorkItemStatusEnum，连同每种状态下网页给的操作），
// mcdev_income 的 lib/models/resource_workflow.dart（resourceStatusLabels、resourceActions）。前九个两份都有；
// online_preparing、system_offline 只有 MCDevManager 有，appoint_online 只有 mcdev_income 有。
// 2026-12 负责人的探测报告里实际见过的：online、init、self_test、reviewing、reject、accept。负责人确认：已上架的作品
// 提交更新被驳回时，作品列表里显示的也是 reject（status 跟的多半是最近一次提交）。item_real_status 的含义没有定论，
// 本包不用它。
const (
	ItemStatusInit            = "init"              // 待提交审核（新建的，或者改过还没提交的）
	ItemStatusPreparing       = "preparing"         // 审核准备中（提交之后、进审核之前；这时可以撤销审核）
	ItemStatusReviewing       = "reviewing"         // 审核中
	ItemStatusAccept          = "accept"            // 审核通过，等开发者上架（网页上这时有“上架”“定时上架”）
	ItemStatusReject          = "reject"            // 审核未通过（驳回）；网页上这时有“查看反馈”
	ItemStatusOnline          = "online"            // 已上架
	ItemStatusOffline         = "offline"           // 已下架
	ItemStatusSelfTest        = "self_test"         // 自测中（机审、免机审两种自测都是它）
	ItemStatusSelfTestPrepare = "self_test_prepare" // 自测准备中
	ItemStatusOnlinePreparing = "online_preparing"  // 上架准备中
	ItemStatusSystemOffline   = "system_offline"    // 系统下架；网页上这时有“查看反馈”
	ItemStatusAppointOnline   = "appoint_online"    // 定时上架：定了时间、还没到
)

// ItemStatusLabel 返回作品状态的中文说法（取两份参考实现的界面文案）；不认识的返回空串——调用方原样显示，
// 不要去猜它是“通过”还是“不通过”。
func ItemStatusLabel(status string) string {
	switch status {
	case ItemStatusInit:
		return "待提交审核"
	case ItemStatusPreparing:
		return "审核准备中"
	case ItemStatusReviewing:
		return "审核中"
	case ItemStatusAccept:
		return "审核通过，待上架"
	case ItemStatusReject:
		return "审核未通过"
	case ItemStatusOnline:
		return "已上架"
	case ItemStatusOffline:
		return "已下架"
	case ItemStatusSelfTest:
		return "自测中"
	case ItemStatusSelfTestPrepare:
		return "自测准备中"
	case ItemStatusOnlinePreparing:
		return "上架准备中"
	case ItemStatusSystemOffline:
		return "系统下架"
	case ItemStatusAppointOnline:
		return "定时上架"
	}
	return ""
}

// ReviewNote 是作品审核反馈里的一条：审核意见、驳回原因、打包错误。
type ReviewNote struct {
	HTML          string    // rich_feedback：带格式的意见（HTML 原文）
	Text          string    // feedback：纯文字的意见
	Content       string    // content：mcdev_income 兼容的另一种写法
	OpTimeRaw     string    // op_time 原文：审核操作的时间
	OpTime        time.Time // OpTimeOK 为假时无意义
	OpTimeOK      bool
	PackErrorCode int64 // pack_error_code：打包错误码，0 表示没有
}

// Body 返回意见原文：rich_feedback、feedback、content 里第一个不是空白的（两份参考实现都按这个顺序取）。
// 可能是 HTML，拿去发消息之前要去掉标签。
func (n ReviewNote) Body() string {
	for _, s := range []string{n.HTML, n.Text, n.Content} {
		if strings.TrimSpace(s) != "" {
			return s
		}
	}
	return ""
}

func (n ReviewNote) empty() bool {
	return n.Body() == "" && strings.TrimSpace(n.OpTimeRaw) == "" && n.PackErrorCode == 0
}

// ReviewFeedback 取一个作品的审核反馈（网页上的“查看反馈”）：GET items/categories/{段}/{作品ID}/feedback，不带尾斜杠
// （两份参考实现一致）。只读：mcdev_income 用真实账号只读核对过。
//
// 回复的写法两份参考实现认的不一样：MCDevManager（data/api/ResourceApi.kt，只用于手机版）认 data 是一个对象
// {feedback, op_time, rich_feedback}；mcdev_income（lib/services/mcdev_api.dart 的 fetchResourceFeedbacks，两个平台
// 都用）还认 data 是带 feedbacks 数组的对象、或者直接是数组，每条另外可能有 content、pack_error_code。这里都认。
// 没有反馈时（data 是 null、空对象，或者每条都是空的）返回空切片；条目不是对象、字段类型不对时报错。
//
// 2026-12-08 实测（手机版）：被驳回的作品 data 是一个对象 {feedback, op_time, pack_error_code, rich_feedback}，有意见原文，
// op_time 形如 2026-11-19T02:00:00.123456+00:00；审核通过、等上架的作品也是这个对象，只是意见是空的。电脑版还没见过被驳回的。
func (c *Client) ReviewFeedback(ctx context.Context, s *Session, p Platform, itemID string) ([]ReviewNote, error) {
	seg, ok := p.segment()
	if !ok {
		return nil, errors.New("平台只能是 pe 或 pc")
	}
	if !validItemID(itemID) {
		return nil, errors.New("作品 ID 格式不对")
	}
	data, err := c.apiGetLimit(ctx, s, "items/categories/"+seg+"/"+itemID+"/feedback", "", smallBodyLimit)
	if err != nil {
		return nil, err
	}
	return decodeReviewFeedback(data)
}

type wireReviewNote struct {
	RichFeedback  flex `json:"rich_feedback"`
	Feedback      flex `json:"feedback"`
	Content       flex `json:"content"`
	OpTime        flex `json:"op_time"`
	PackErrorCode flex `json:"pack_error_code"`
}

// feedbackEntries 把审核反馈的 data 拆成一条条（还没解析）：对象（带 feedbacks 数组的取数组）、数组、null。
// ok 为假表示 data 不是这几种写法。
func feedbackEntries(data json.RawMessage) (entries []json.RawMessage, fromList, ok bool) {
	if isJSONNull(data) {
		return nil, false, true
	}
	switch jsonKind(data) {
	case kindObject:
		var o map[string]json.RawMessage
		if json.Unmarshal(data, &o) != nil {
			return nil, false, false
		}
		if list, has := o["feedbacks"]; has && !isJSONNull(list) {
			if jsonKind(list) != kindArray || json.Unmarshal(list, &entries) != nil {
				return nil, false, false
			}
			return entries, true, true
		}
		return []json.RawMessage{data}, false, true
	case kindArray:
		if json.Unmarshal(data, &entries) != nil {
			return nil, false, false
		}
		return entries, false, true
	}
	return nil, false, false
}

func decodeReviewFeedback(data json.RawMessage) ([]ReviewNote, error) {
	entries, _, ok := feedbackEntries(data)
	if !ok {
		return nil, formatError("审核反馈")
	}
	notes := []ReviewNote{}
	for i, raw := range entries {
		var w wireReviewNote
		if !isJSONObject(raw) || json.Unmarshal(raw, &w) != nil {
			return nil, &APIError{HTTPStatus: http.StatusOK, Message: fmt.Sprintf("网易返回的第 %d 条审核反馈不是对象", i+1)}
		}
		n, problem := w.note()
		if problem != "" {
			return nil, &APIError{HTTPStatus: http.StatusOK, Message: fmt.Sprintf("网易返回的第 %d 条审核反馈%s", i+1, problem)}
		}
		if !n.empty() {
			notes = append(notes, n)
		}
	}
	return notes, nil
}

// note 转换一条反馈；problem 非空时说明哪里不对。
func (w wireReviewNote) note() (n ReviewNote, problem string) {
	for _, f := range []struct {
		name string
		in   flex
		out  *string
	}{
		{"rich_feedback", w.RichFeedback, &n.HTML}, {"feedback", w.Feedback, &n.Text},
		{"content", w.Content, &n.Content}, {"op_time", w.OpTime, &n.OpTimeRaw},
	} {
		text, ok := f.in.scalar()
		if !ok {
			return ReviewNote{}, "的 " + f.name + " 格式不对"
		}
		*f.out = text
	}
	n.OpTime, n.OpTimeOK = parseLooseTime(n.OpTimeRaw)
	if w.PackErrorCode.kind != flexMissing && w.PackErrorCode.kind != flexNull {
		code, ok := w.PackErrorCode.integer()
		if !ok {
			return ReviewNote{}, "的 pack_error_code 不是整数"
		}
		n.PackErrorCode = code
	}
	return n, ""
}
