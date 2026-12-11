package netease

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// 站内消息：开发者平台网页右上角的“邮件”（团队说的“邮箱信息”就是它）。
//
// 出处：MCDevManager 的 data/api/MailboxApi.kt、data/vo/netease/mailbox/*.kt、ui/pages/mailbox/MailboxContract.kt；
// mcdev_income 的 lib/services/dashboard_api.dart、lib/models/dashboard.dart、docs/dashboard_mail.md（它说 2026-09
// 对照网页脚本、用真实会话核对过响应结构）。两份一致的部分：
//
//   - GET mailbox/unread/count：data.count 是未读数（抓包样本也是 {"count":0}）；
//   - GET mailbox/?start=&span=，可选 mail_type（只要一类）、have_read、title：data.mail 是这一页，data.count 是
//     符合条件的总数，data.unread_count 是未读数；每封有 _id、title、mail_type、have_read、time；
//   - GET mailbox/{_id} 取正文，同时网易把这封标成已读（两份都这么说）。本包不提供：平台不该替人把消息标成已读。
//
// 分歧：路径 mcdev_income 带尾斜杠（mailbox/），MCDevManager 不带（mailbox）而且多传一个 initLoad；跟核对过的
// mcdev_income。
//
// 2026-12-08 负责人用真实账号跑探测核对过：mailbox/ 能用；每封就是上面五个字段，_id 是 24 位十六进制，time 形如
// 2026-11-19T02:00:00.123456+00:00（带微秒、UTC）；start、span 起作用，翻过头给空列表；第一页从新到旧（但唯一一封
// 未读的也排在最前，分不清是不是"未读优先"，所以别依赖顺序）。按 mail_type 筛时只给这一类，但 count 仍是全部消息的
// 总数；mail_counts 是各类别的消息数（各项加起来正好是 count）。

// 站内消息的类别（mail_type）。前五个两份参考实现都有（MCDevManager 的 MailCountsVO 对着回复里的 mail_counts 写的），
// income_notice 只有 mcdev_income 有。
const (
	MailTypeSystemNotice    = "system_notice"    // MCDevManager 叫“系统通知”，mcdev_income 叫“公告”
	MailTypeImportantNotice = "important_notice" // 重要通知
	MailTypeReviewNotice    = "review_notice"    // 审核通知
	MailTypeIncomeNotice    = "income_notice"    // 收益通知
	MailTypeIssueFeedback   = "issue_feedback"   // 问题反馈
	MailTypeNotify          = "notify"           // MCDevManager 叫“提醒”，mcdev_income 叫“其他通知”
)

// MailTypeLabel 返回站内消息类别的中文说法；不认识的返回空串（调用方原样显示）。
func MailTypeLabel(mailType string) string {
	switch mailType {
	case MailTypeSystemNotice:
		return "系统通知（公告）"
	case MailTypeImportantNotice:
		return "重要通知"
	case MailTypeReviewNotice:
		return "审核通知"
	case MailTypeIncomeNotice:
		return "收益通知"
	case MailTypeIssueFeedback:
		return "问题反馈"
	case MailTypeNotify:
		return "提醒"
	}
	return ""
}

const (
	mailboxPath     = "mailbox/"
	defaultMailSpan = 20  // MCDevManager：“与后端默认 span 对齐”
	maxMailSpan     = 100 // mcdev_income 不让超过 100
)

// MailQuery 是取一页站内消息的条件。
type MailQuery struct {
	Start int    // 从第几封开始（0 起）
	Span  int    // 这一页要几封，1～100；0 表示 20
	Type  string // 只要这一类（如 review_notice）；空表示全部
}

func (q MailQuery) rawQuery() (string, error) {
	span := q.Span
	if span == 0 {
		span = defaultMailSpan
	}
	switch {
	case q.Start < 0:
		return "", errors.New("站内消息的起始位置不能是负数")
	case span < 1 || span > maxMailSpan:
		return "", errors.New("站内消息每页只能取 1～100 封")
	case q.Type != "" && !validMailType(q.Type):
		return "", errors.New("站内消息的类别格式不对")
	}
	query := fmt.Sprintf("start=%d&span=%d", q.Start, span)
	if q.Type != "" {
		query += "&mail_type=" + q.Type
	}
	return query, nil
}

// validMailType：类别会原样放进查询串，只认小写字母、数字和下划线。
func validMailType(t string) bool {
	if t == "" || len(t) > 32 {
		return false
	}
	for i := 0; i < len(t); i++ {
		b := t[i]
		if !('a' <= b && b <= 'z' || '0' <= b && b <= '9' || b == '_') {
			return false
		}
	}
	return true
}

// validMailID：消息编号用来去重，以后也可能放进路径（mailbox/{_id}），和 mcdev_income 一样只认字母、数字、_ 和 -。
func validMailID(id string) bool {
	if id == "" || len(id) > 64 {
		return false
	}
	for i := 0; i < len(id); i++ {
		b := id[i]
		if !('a' <= b && b <= 'z' || 'A' <= b && b <= 'Z' || '0' <= b && b <= '9' || b == '_' || b == '-') {
			return false
		}
	}
	return true
}

// Mail 是列表里的一封站内消息：只有标题，没有正文。
type Mail struct {
	ID      string    // _id：网易给每封消息的编号，用来去重
	Title   string    // 原文，可能带作品名
	Type    string    // mail_type 原文，见 MailTypeLabel
	Read    bool      // have_read：在网页上打开过；网易没给时当作没读
	TimeRaw string    // time 原文
	Time    time.Time // TimeOK 为假时无意义
	TimeOK  bool
}

// MailPage 是一页站内消息。
type MailPage struct {
	Mails []Mail
	// Total 是 data.count：全部站内消息的总数（HasTotal 为假时网易没给）。实测按类别筛选（MailQuery.Type）时它不随筛选变，
	// 不能当"这一类有多少"用；按类别翻页要翻到给了空页为止。
	Total     int64
	HasTotal  bool
	Unread    int64 // data.unread_count：未读数；HasUnread 为假时网易没给
	HasUnread bool
}

// ListMail 取一页站内消息。只读：只取列表不会改变已读状态（mcdev_income 的文档这样说，它用真实账号试过）。
//
// 消息缺 _id（去重要靠它）、字段类型不对、列表缺失（而 count 不是 0）时报错，不交出残缺的一页；time 解析不了不算错，
// TimeOK 为假、原文在 TimeRaw。翻页由调用方按 Start 自己翻，给了空页（或不满一页）就是到头了；不筛类别时也可以对照
// Total。别依赖顺序：实测是从新到旧，但没法排除"未读优先"。
func (c *Client) ListMail(ctx context.Context, s *Session, q MailQuery) (*MailPage, error) {
	query, err := q.rawQuery()
	if err != nil {
		return nil, err
	}
	data, err := c.apiGetLimit(ctx, s, mailboxPath, query, smallBodyLimit)
	if err != nil {
		return nil, err
	}
	return decodeMailPage(data)
}

// MailUnreadCount 返回未读的站内消息数（GET mailbox/unread/count）。
func (c *Client) MailUnreadCount(ctx context.Context, s *Session) (int64, error) {
	data, err := c.apiGetLimit(ctx, s, "mailbox/unread/count", "", smallBodyLimit)
	if err != nil {
		return 0, err
	}
	var d struct {
		Count flex `json:"count"`
	}
	if !isJSONObject(data) || json.Unmarshal(data, &d) != nil {
		return 0, formatError("未读消息数")
	}
	n, has, ok := d.Count.optionalCount()
	if !has || !ok {
		return 0, formatError("未读消息数")
	}
	return n, nil
}

type wireMail struct {
	ID       flex `json:"_id"`
	Title    flex `json:"title"`
	Type     flex `json:"mail_type"`
	HaveRead flex `json:"have_read"`
	Time     flex `json:"time"`
}

// decodeMailPage 解析站内消息列表的 data。
func decodeMailPage(data json.RawMessage) (*MailPage, error) {
	var d struct {
		Mail   json.RawMessage `json:"mail"`
		Count  flex            `json:"count"`
		Unread flex            `json:"unread_count"`
	}
	if !isJSONObject(data) || json.Unmarshal(data, &d) != nil {
		return nil, formatError("站内消息列表")
	}
	page := &MailPage{Mails: []Mail{}}
	var okTotal, okUnread bool
	page.Total, page.HasTotal, okTotal = d.Count.optionalCount()
	page.Unread, page.HasUnread, okUnread = d.Unread.optionalCount()
	if !okTotal || !okUnread {
		return nil, formatError("站内消息列表")
	}
	if isJSONNull(d.Mail) {
		// 和作品列表一样：有消息却没给列表，不能当成空的。
		if page.HasTotal && page.Total == 0 {
			return page, nil
		}
		return nil, formatError("站内消息列表")
	}
	var list []json.RawMessage
	if json.Unmarshal(d.Mail, &list) != nil {
		return nil, formatError("站内消息列表")
	}
	for i, raw := range list {
		m, problem := decodeMail(raw)
		if problem != "" {
			return nil, &APIError{HTTPStatus: http.StatusOK, Message: fmt.Sprintf("网易返回的第 %d 封站内消息%s", i+1, problem)}
		}
		page.Mails = append(page.Mails, m)
	}
	return page, nil
}

// decodeMail 转换一封消息；problem 非空时说明哪里不对。
func decodeMail(raw json.RawMessage) (m Mail, problem string) {
	var w wireMail
	if !isJSONObject(raw) || json.Unmarshal(raw, &w) != nil {
		return m, "不是对象"
	}
	id, ok := w.ID.scalar()
	id = strings.TrimSpace(id)
	switch {
	case !ok || (id != "" && !validMailID(id)):
		return m, "的 _id 格式不对"
	case id == "":
		return m, "缺少 _id"
	}
	m.ID = id
	for _, f := range []struct {
		name string
		in   flex
		out  *string
	}{{"title", w.Title, &m.Title}, {"mail_type", w.Type, &m.Type}, {"time", w.Time, &m.TimeRaw}} {
		if *f.out, ok = f.in.scalar(); !ok {
			return Mail{}, "的 " + f.name + " 格式不对"
		}
	}
	if m.Read, ok = w.HaveRead.boolean(); !ok {
		return Mail{}, "的 have_read 不是真假值"
	}
	m.Time, m.TimeOK = parseLooseTime(m.TimeRaw)
	return m, ""
}

// parseLooseTime 解析网易各处格式不确定的时间（站内消息的 time、审核反馈的 op_time）：Unix 秒或毫秒（数字，或者
// 写成字符串的数字，秒可以带小数），或者 parseShipTime 认的写法（不带时区的按北京时间）。早于 2001 年的“秒数”
// 不认：那多半是别的数（比如 20261101 这样的日期），不是时间戳。
func parseLooseTime(text string) (time.Time, bool) {
	text = strings.TrimSpace(text)
	if text == "" {
		return time.Time{}, false
	}
	whole, frac, hasFrac := strings.Cut(text, ".")
	if !isDigits(whole) || (hasFrac && !isDigits(frac)) {
		return parseShipTime(text)
	}
	n, err := strconv.ParseInt(whole, 10, 64)
	switch {
	case err != nil || n < 1e9:
		return time.Time{}, false
	case n >= 1e12: // 毫秒
		if hasFrac {
			return time.Time{}, false
		}
		return time.UnixMilli(n), true
	}
	var nanos int64
	if hasFrac {
		nanos, _ = strconv.ParseInt((frac + "000000000")[:9], 10, 64)
	}
	return time.Unix(n, nanos), true
}
