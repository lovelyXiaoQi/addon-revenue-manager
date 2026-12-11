package notify

import (
	"encoding/json"
	"strconv"
	"strings"
)

// 一条通知的内容分两层：Item 是结构化的"这是什么事、关于谁"（存进库、接口原样给出、以后的 QQ 渠道照样用）；
// Message 是排好的、与渠道无关的文字（Render 生成）；各渠道再按自己的格式发出去（飞书是富文本）。

// 通知发给谁。
const (
	// AudienceGroup：团队群。群里的通知不带任何金额（应得、结余、打款金额）。
	AudienceGroup = "group"
	// audienceMemberPrefix + 成员 id：只发给这一位成员（以后的 QQ 单聊）。只有能单独发给某个人的渠道才收；
	// 这一轮还没有这样的通知。
	audienceMemberPrefix = "member:"
)

// MemberAudience 是"只发给成员 memberID"的收件人。
func MemberAudience(memberID int64) string {
	return audienceMemberPrefix + strconv.FormatInt(memberID, 10)
}

// IsMemberAudience 判断收件人是不是某一位成员（而不是群）。
func IsMemberAudience(audience string) bool { return strings.HasPrefix(audience, audienceMemberPrefix) }

// Item 是一件事的结构化内容：这是什么事、关于谁。各字段按种类取用，用不到的是零值、在 JSON 里不出现：
//
//   - account_*：account_id、account_label、reason（账号最近的错误）、since（出错的时间）、has_password；
//   - sync_failed / sync_recovered：component_*、item_id、platform、account_*、failures、reason（最近一次失败的原因）、since；
//   - bank_missing（不再产生，历史记录里有）：period_*（含起止日期）、account_labels（还没录到账的"账号 × 平台"）；
//   - payout_due：member_id、member_name、cycle_days、last_payment（从未打款时为空）、deadline、days_left；
//   - shares_missing：component_*、account_*；
//   - listing_new：component_*、item_id、platform、account_*、status（网易的状态原文）、new_component（整个组件是新的）、
//     free（这个平台免费）；
//   - listing_status：同上，status_from → status；
//   - review_approved / review_rejected / review_system_offline：同 listing_status；被驳回、系统下架的还有 reason
//     （网易审核反馈里的意见，去掉了 HTML 标签；取不到时没有）、reason_at（反馈里的时间）、review_code（打包错误码）；
//   - listing_missing / listing_back：component_*、item_id、platform、account_*、since（消失的时间）；
//   - announcement_new：站内消息里的系统通知是 mail_type、mail_title、mail_time、mail_accounts（收到它的账号）和
//     account_*（第一个收到的账号）；首页新闻是 news_title、news_summary、news_link；
//   - mail_new：account_*、mail_type、mail_title、mail_time、mail_accounts（推哪几类见 mailbox.go 的 mailRoutes）；
//   - listings_refresh_* / mailbox_failed / mailbox_recovered：account_*、failures、reason、since；
//   - mailbox_flood：account_*、mail_count（这一轮没见过的消息数）、reason（为什么算反常，没有时是数量太多）；
//   - program_fault：reason（哪一处后台处理）、failures（连续几次）、since（第一次的时间）；
//   - dlc_related_changed：同 dlc_slaves_missing，reason 是挂的是哪件、哪几件的什么变了（前后值）、哪一次作品操作；
//   - dlc_slaves_missing：account_*、component_name（主包的作品名）、item_id（主包）、platform、reason（挂的是哪件、少了哪几件、
//     哪一次作品操作）；
//   - qq_down / qq_recovered：problem（哪一类问题）、reason、since；
//   - flow_empty_reply：component_*、item_id、platform、account_*、from、to（被挡下的那段日期）、orders（库里这几天原有的单数）；
//   - submission_pending / submission_approved / submission_returned / submission_sent（上传审批）：submission_id、submission_kind、title
//     （作品名）、component_*（update 时的组件名）、account_*、platform、submitter（提交人）；退回的还有 note（审批意见）；
//   - send_unknown / send_failed / send_commit_waiting：submission_id、submission_kind、title、component_*（update 时）、account_*、
//     platform、since（进入这个状态的时刻）；失败的还有 code（error_code）和网易明确拒绝时的 fields（网易指出的字段名，不带文案）；
//     等确认的还有 valid_until（回执有效时刻）；
//   - uncertain_create_open：account_*、count（名下几条）、title（最早那一条的作品名）、submission_id（最早那一条的）、since；
//   - work_op_unknown：component_*、platform、account_*、op_kind（作品操作的种类；旧名 operation 照旧给）、operation_id、code（error_code）、
//     since；
//   - dlc_slaves_missing / dlc_related_changed 另有 component_id（挂的那件作品所在的组件）、operation_id（那次挂到主包），链接用；
//   - digest：每一项是一件还没处理的事，kind 是它原来的种类，since 是第一次发现的时间，其余同那一种。
//
// 外部来的文字（网易的作品名、状态、错误说明、消息标题、新闻，管理员起的名字）存在这里，排版时才清理（见 clean）；
// 新接进群的那几样（站内消息标题、审核意见、新闻）存之前已经给邮箱、金额打了码（见 scrubExternal），审核意见还去掉了
// HTML 标签。没有任何金额。
type Item struct {
	Kind string `json:"kind,omitempty" doc:"每日汇总里的一项：它原来的种类"`

	AccountID     int64  `json:"account_id,omitempty"`
	AccountLabel  string `json:"account_label,omitempty" doc:"网易账号在平台里的名字"`
	ComponentID   int64  `json:"component_id,omitempty"`
	ComponentName string `json:"component_name,omitempty" doc:"网易侧的作品名（原文）"`
	ItemID        string `json:"item_id,omitempty" doc:"这个平台上的作品自己的 ID"`
	Platform      string `json:"platform,omitempty" enum:"pe,pc"`
	PeriodID      int64  `json:"period_id,omitempty"`
	PeriodLabel   string `json:"period_label,omitempty" doc:"如 2026-11"`
	PeriodStart   string `json:"period_start,omitempty"`
	PeriodEnd     string `json:"period_end,omitempty" doc:"结算日"`
	NewPeriod     bool   `json:"new_period,omitempty" doc:"到账已按结算单填入时：这一期是这次按结算单新建出来的"`
	MemberID      int64  `json:"member_id,omitempty"`
	MemberName    string `json:"member_name,omitempty"`

	Reason        string   `json:"reason,omitempty" doc:"原因（网易、系统给的原文；审核意见的邮箱、金额已打码）；后台程序错误时是哪一处"`
	HasPassword   bool     `json:"has_password,omitempty" doc:"网易账号保存了密码（能自动重新登录）"`
	Failures      int      `json:"failures,omitempty" doc:"连续失败的次数"`
	Since         int64    `json:"since,omitempty" doc:"从什么时候开始（Unix 秒）"`
	Status        string   `json:"status,omitempty" doc:"网易侧的作品状态（原文）；状态变化时是变成的那个"`
	StatusFrom    string   `json:"status_from,omitempty" doc:"状态变化时：原来的状态（原文）"`
	NewComponent  bool     `json:"new_component,omitempty" doc:"发现新作品时：整个组件都是新的（而不是已有组件新上架了一个平台）"`
	Free          bool     `json:"free,omitempty" doc:"发现新作品时：这个平台是免费的（price_type 是 free）"`
	AccountLabels []string `json:"account_labels,omitempty" doc:"还没录入到账的「账号 × 平台」"`
	CycleDays     int64    `json:"cycle_days,omitempty" doc:"打款周期（天）"`
	LastPayment   string   `json:"last_payment,omitempty" doc:"上次打款日；从未打款时不出现"`
	Deadline      string   `json:"deadline,omitempty" doc:"打款截止日；从未打款时不出现"`
	DaysLeft      *int     `json:"days_left,omitempty" doc:"离截止还有几天，已经超过时为负；从未打款时不出现"`
	From          string   `json:"from,omitempty" doc:"空回复：被挡下的那段日期的第一天"`
	To            string   `json:"to,omitempty" doc:"空回复：被挡下的那段日期的最后一天"`
	Orders        int64    `json:"orders,omitempty" doc:"空回复：库里那几天原有的订单数"`

	ReasonAt     int64    `json:"reason_at,omitempty" doc:"作品审核：网易审核反馈里的时间（Unix 秒）；没有时不出现"`
	ReviewCode   int64    `json:"review_code,omitempty" doc:"作品审核：审核反馈里的打包错误码（pack_error_code）；没有时不出现"`
	MailType     string   `json:"mail_type,omitempty" doc:"站内消息的类别（网易的写法去掉首尾空白、小写，如 system_notice、important_notice、income_notice）"`
	MailTitle    string   `json:"mail_title,omitempty" doc:"站内消息的标题（邮箱、金额已打码）"`
	MailCount    int      `json:"mail_count,omitempty" doc:"站内消息数量异常时：这一轮没见过的消息数"`
	MailTime     int64    `json:"mail_time,omitempty" doc:"站内消息：网易给的发送时间（Unix 秒）；解析不了时不出现"`
	MailAccounts []string `json:"mail_accounts,omitempty" doc:"站内消息：收到它的账号（几个账号收到同一条时合成一项）"`
	NewsTitle    string   `json:"news_title,omitempty" doc:"首页新闻的标题（邮箱、金额已打码）"`
	NewsSummary  string   `json:"news_summary,omitempty" doc:"首页新闻的一句话摘要（邮箱、金额已打码）"`
	NewsLink     string   `json:"news_link,omitempty" doc:"首页新闻的文章地址：只留 https、网易主机（163.com、netease.com）的，别的不出现"`

	Problem string `json:"problem,omitempty" doc:"QQ 机器人：哪一类问题（长连接终态、目标群不可用、长连接断开超过 2 分钟）"`

	SubmissionID   int64  `json:"submission_id,omitempty" doc:"上传审批：提交编号"`
	SubmissionKind string `json:"submission_kind,omitempty" doc:"上传审批：new 新建作品、update 更新已有上架项"`
	Title          string `json:"title,omitempty" doc:"上传审批：作品名"`
	Submitter      string `json:"submitter,omitempty" doc:"上传审批：提交人的显示名"`
	Note           string `json:"note,omitempty" doc:"上传审批：退回时的审批意见"`

	Code        string   `json:"code,omitempty" doc:"发往网易失败、作品操作结果不明：平台的代号（error_code）"`
	Fields      []string `json:"fields,omitempty" doc:"发往网易失败、网易明确拒绝时：网易指出的字段名（不带网易的文案）"`
	ValidUntil  int64    `json:"valid_until,omitempty" doc:"文件传完等确认：回执在这之前确认有效（Unix 秒）"`
	Count       int      `json:"count,omitempty" doc:"未了结的新建：这个账号名下几条"`
	Operation   string   `json:"operation,omitempty" doc:"作品操作的种类（同 op_kind，留着给已有的读法；以 op_kind 为准）"`
	OpKind      string   `json:"op_kind,omitempty" doc:"作品操作的种类（apply_review、attach_master、online……；和总览待处理的 op_kind 同名，b110）"`
	OperationID int64    `json:"operation_id,omitempty" doc:"作品操作的编号"`
}

// Notification 是一条通知：一种事，同类的几件合并在 Items 里。
type Notification struct {
	ID        int64
	Kind      string
	Category  string
	Audience  string
	Items     []Item
	CreatedAt int64
}

// payloadDoc 是 notifications.payload 的格式。外面包一层，以后要加别的内容（比如只给某个人看的部分）不用改旧数据。
type payloadDoc struct {
	Items []Item `json:"items"`
}

func encodePayload(items []Item) (string, error) {
	raw, err := json.Marshal(payloadDoc{Items: items})
	return string(raw), err
}

func decodePayload(raw string) ([]Item, error) {
	var doc payloadDoc
	if err := json.Unmarshal([]byte(raw), &doc); err != nil {
		return nil, err
	}
	return doc.Items, nil
}

func encodeItem(it Item) (string, error) {
	raw, err := json.Marshal(it)
	return string(raw), err
}

func decodeItem(raw string) (Item, error) {
	var it Item
	err := json.Unmarshal([]byte(raw), &it)
	return it, err
}
