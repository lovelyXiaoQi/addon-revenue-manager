package notify

import (
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"arris/internal/bjtime"
	"arris/internal/netease"
)

// Message 是一条通知排好的样子，与渠道无关：渠道再按自己的格式发（飞书是富文本；以后 QQ 是文字或 Markdown，
// 那时由 QQ 渠道自己转义 Markdown 的符号）。里面的外部文字都已清理（见 clean），没有任何金额。
//
// 只写事实（什么对象、什么状态、什么时候、多少），不写"该做的：……"这类指导语、不解释原因（CONTRIBUTING「界面和
// 给人看的文字」）；要做的事在平台页面上有入口，Link 指过去。
type Message struct {
	Title  string   // 一句话说是什么事，如"网易账号登录已失效"；品牌前缀由渠道自己加
	Lines  []string // 每件事一行
	Action string   // 整条消息末尾的一行（一条消息只出现一次）：现在只有网易结算单（statementAction）有，别的为空
	Link   string   // 平台里对应页面的完整地址；没有配置平台对外的地址时为空
}

// maxLines：一条消息最多列这么多件事，多出来的只说个数（飞书一条消息的请求体不能超过 20 KB）。
const maxLines = 20

// statementAction 是网易结算单那条消息末尾的一行：出了新的结算单要做的两件事（负责人 2026-12-10 定："QQ 机器人提醒开票和
// 录入新结算期即可"）。所有渠道都带，一条消息只出现一次。
const statementAction = "开票；录入新结算期"

// Render 把一条通知排成 Message。origin 是平台对外的地址（config.PublicOrigin，如 https://arris.example.com），
// 为空时不带链接。不认识的种类照样排出一条（标题说明种类），不会出错。
func Render(n Notification, origin string) Message {
	var m Message
	var path string
	items := n.Items
	line := func(it Item) string { return itemLine(n.Kind, it) }
	switch n.Kind {
	case KindAccountExpired:
		m.Title = "网易账号登录已失效"
		path = "/system/accounts"
	case KindAccountReloginFailed:
		m.Title = "网易账号自动重新登录失败"
		path = "/system/accounts"
	case KindAccountError:
		m.Title = "网易账号检查出错"
		path = "/system/accounts"
	case KindAccountRecovered:
		m.Title = "网易账号恢复正常"
		path = "/system/accounts"
	case KindSyncFailed:
		m.Title = "流水拉取连续失败"
		path = "/system/sync"
	case KindSyncRecovered:
		m.Title = "流水拉取恢复正常"
		path = "/system/sync"
	case KindBankMissing:
		m.Title = "结算期到账未录入"
		path = "/periods"
		if id := samePeriod(items); id != 0 {
			path = "/periods/" + strconv.FormatInt(id, 10)
		}
	case KindStatementNew:
		m.Title = "网易结算单"
		m.Action = statementAction
		path = "/periods"
	case KindBankFilled:
		m.Title = "到账已按网易结算单填入"
		path = "/periods"
		if id := samePeriod(items); id != 0 {
			path = "/periods/" + strconv.FormatInt(id, 10)
		}
	case KindPayoutDue:
		m.Title = "打款提醒"
		path = "/payments"
	case KindSharesMissing:
		m.Title = "有流水的组件没有分成比例"
		path = componentsPath(items)
	case KindListingNew:
		m.Title = "发现新作品"
		path = componentsPath(items)
	case KindListingStatus:
		m.Title = "作品状态变化"
		path = componentsPath(items)
	case KindReviewApproved:
		m.Title = "作品审核通过"
		path = componentsPath(items)
	case KindReviewRejected:
		m.Title = "作品审核未通过"
		path = componentsPath(items)
	case KindReviewSystemOffline:
		m.Title = "作品被网易系统下架"
		path = componentsPath(items)
	case KindSubmissionPending:
		m.Title = "新的待审批提交"
		path = submissionsPath(items)
	case KindSubmissionApproved:
		m.Title = "提交已批准"
		path = submissionsPath(items)
	case KindSubmissionReturned:
		m.Title = "提交已退回"
		path = submissionsPath(items)
	case KindSubmissionSent:
		m.Title = "提交已传到网易"
		path = submissionsPath(items)
	case KindAnnouncement:
		m.Title = "网易平台公告"
	case KindMailNew:
		m.Title = "网易站内消息"
	case KindMailboxFailed:
		m.Title = "站内消息连续读取失败"
	case KindMailboxRecovered:
		m.Title = "站内消息读取恢复正常"
	case KindMailboxFlood:
		m.Title = "站内消息数量异常"
	case KindProgramFault:
		m.Title = "通知后台处理程序错误"
	case KindDLCSlavesMissing:
		m.Title = "主包名下的副包少了"
		path = operationPath(items)
	case KindDLCRelatedChanged:
		m.Title = "挂到主包之后主包或副包变了"
		path = operationPath(items)
	case KindSendUnknown:
		m.Title = "发往网易结果不明"
		path = submissionsPath(items)
	case KindSendFailed:
		m.Title = "发往网易失败"
		path = submissionsPath(items)
	case KindSendCommitWaiting:
		m.Title = "文件已传完，待确认"
		path = submissionsPath(items)
	case KindUncertainCreateOpen:
		m.Title = "网易账号名下有未了结的新建"
		path = uncertainPath(items)
	case KindWorkOpUnknown:
		m.Title = "作品操作结果不明"
		path = operationPath(items)
	case KindQQDown:
		m.Title = "QQ 机器人异常"
		path = "/system/notify"
	case KindQQRecovered:
		m.Title = "QQ 机器人恢复正常"
		path = "/system/notify"
	case KindListingMissing:
		m.Title = "作品从网易作品列表消失"
		path = componentsPath(items)
	case KindListingBack:
		m.Title = "作品重新出现在网易作品列表"
		path = componentsPath(items)
	case KindRefreshFailed:
		m.Title = "作品列表连续刷新失败"
		path = "/system/sync"
	case KindRefreshRecovered:
		m.Title = "作品列表刷新恢复正常"
		path = "/system/sync"
	case KindEmptyReply:
		m.Title = "网易返回空流水，未覆盖已有数据"
		path = "/system/sync"
	case KindDigest:
		m.Title = "每日待处理汇总"
		path = "/"
		line = func(it Item) string {
			// 汇总里统一在末尾写"从哪天起"（第一次发现的日期），不用各种事自己那一行里的时间。
			since := it.Since
			it.Since = 0
			text := "【" + specs[it.Kind].label + "】" + itemLine(it.Kind, it)
			if since > 0 {
				text += "（" + time.Unix(since, 0).In(bjtime.Zone).Format("01-02") + " 起）"
			}
			return text
		}
	default:
		m.Title = "通知（" + clean(n.Kind, 32) + "）"
	}
	if len(items) > 1 {
		m.Title += fmt.Sprintf("（共 %d 件）", len(items))
	}
	for i, it := range items {
		if i == maxLines-1 && len(items) > maxLines {
			m.Lines = append(m.Lines, fmt.Sprintf("……另有 %d 件", len(items)-i))
			break
		}
		m.Lines = append(m.Lines, shortenIDs(line(it)))
	}
	if origin != "" && path != "" {
		m.Link = origin + path
	}
	return m
}

// testMessage 是测试渠道时发的那一条。
func testMessage(channelName, sender, origin string) Message {
	m := Message{
		Title: "测试消息",
		Lines: []string{"渠道：" + clean(channelName, 32)},
	}
	if s := clean(sender, 32); s != "" {
		m.Lines = append(m.Lines, "发送人："+s)
	}
	if origin != "" {
		m.Link = origin + "/system/notify"
	}
	return m
}

// itemLine 是一件事在消息里的那一行。
func itemLine(kind string, it Item) string {
	switch kind {
	case KindAccountExpired, KindAccountReloginFailed:
		return accountName(it) + "：" + orText(clean(it.Reason, 160), "网易登录已失效") + paren(clock(it.Since))
	case KindAccountError:
		text := accountName(it) + "：" + orText(clean(it.Reason, 160), "检查出错")
		if c := clock(it.Since); c != "" {
			text += "（从 " + c + " 起）"
		}
		return text
	case KindAccountRecovered:
		return accountName(it) + "：登录正常"
	case KindSyncFailed:
		text := where(it) + "：连续失败 " + strconv.Itoa(it.Failures) + " 次"
		if r := clean(it.Reason, 160); r != "" {
			text += "，最近一次：" + r
		}
		return text
	case KindSyncRecovered:
		return where(it) + "：拉取恢复正常"
	case KindBankMissing:
		labels := make([]string, 0, len(it.AccountLabels))
		for _, l := range it.AccountLabels {
			labels = append(labels, clean(l, 40))
		}
		text := clean(it.PeriodLabel, 16)
		if it.PeriodStart != "" && it.PeriodEnd != "" {
			text += "（" + clean(it.PeriodStart, 10) + " 至 " + clean(it.PeriodEnd, 10) + "）"
		}
		return text + "：" + strings.Join(labels, "、") + " 有流水、未录入到账"
	case KindBankFilled:
		// 不带任何金额。
		head := orText(clean(it.PeriodLabel, 16), "新") + " 结算期"
		if it.NewPeriod {
			head += "已新建，"
		} else {
			head += "的"
		}
		return head + "到账已按网易结算单填入（" + accountName(it) + " · " + platformName(it.Platform) + "）"
	case KindStatementNew:
		// 不带任何金额（群里不发金额是既定规矩，别的渠道也一样）。
		return "网易已出 " + orText(clean(it.PeriodLabel, 16), "新") + " 的结算单（" + accountName(it) + " · " + platformName(it.Platform) + "）"
	case KindPayoutDue:
		text := orText(clean(it.MemberName, 40), "成员 "+strconv.FormatInt(it.MemberID, 10))
		if it.CycleDays > 0 {
			text += "：打款周期 " + strconv.FormatInt(it.CycleDays, 10) + " 天，"
		} else {
			text += "："
		}
		if it.LastPayment == "" {
			return text + "未打过款"
		}
		text += "上次打款 " + clean(it.LastPayment, 10) + "，截止 " + clean(it.Deadline, 10)
		if it.DaysLeft != nil {
			switch d := *it.DaysLeft; {
			case d < 0:
				text += "（已超过 " + strconv.Itoa(-d) + " 天）"
			case d == 0:
				text += "（今天截止）"
			default:
				text += "（还有 " + strconv.Itoa(d) + " 天）"
			}
		}
		return text
	case KindSharesMissing:
		return componentName(it) + paren(clean(it.AccountLabel, 32))
	case KindListingNew:
		head := accountPrefix(it)
		detail := platformName(it.Platform)
		if id := clean(it.ItemID, 32); id != "" {
			detail += "（作品 ID " + id + "）"
		}
		detail += "，状态：" + statusText(it.Status)
		if it.Free {
			detail += "，免费"
		}
		if it.NewComponent {
			return head + "新组件「" + componentName(it) + "」，" + detail
		}
		return head + "「" + componentName(it) + "」新上架了" + detail
	case KindListingStatus:
		fromTo := statusText(it.StatusFrom) + " → " + statusText(it.Status)
		if c := changeText(it.StatusFrom, it.Status); c != "" {
			return where(it) + "：" + c + "（" + fromTo + "）"
		}
		return where(it) + "：" + fromTo
	case KindReviewApproved:
		return where(it) + "：" + statusText(it.StatusFrom) + " → " + statusText(it.Status)
	case KindReviewRejected, KindReviewSystemOffline:
		return where(it) + "：" + statusText(it.StatusFrom) + " → " + statusText(it.Status) + reasonText(it)
	case KindAnnouncement:
		return announcementLine(it)
	case KindMailNew:
		return mailLine(it)
	case KindMailboxFailed:
		text := accountName(it) + "：连续 " + strconv.Itoa(it.Failures) + " 次读取失败"
		if c := clock(it.Since); c != "" {
			text += "（从 " + c + " 起）"
		}
		if r := clean(it.Reason, 160); r != "" {
			text += "，最近一次：" + r
		}
		return text
	case KindMailboxRecovered:
		return accountName(it) + "：站内消息读取恢复正常"
	case KindMailboxFlood:
		return accountName(it) + "：一轮读到 " + strconv.Itoa(it.MailCount) + " 封未见过的消息，未逐条发送" + paren(clean(it.Reason, 60))
	case KindDLCSlavesMissing:
		return where(it) + "：" + orText(clean(scrubExternal(it.Reason), 600), "挂到主包之后原有的副包不见了")
	case KindDLCRelatedChanged:
		return where(it) + "：" + orText(clean(scrubExternal(it.Reason), 600), "挂到主包之后主包或原有副包的状态变了")
	case KindProgramFault:
		text := orText(clean(it.Reason, 40), "后台处理") + "：连续 " + strconv.Itoa(it.Failures) + " 次"
		if c := clock(it.Since); c != "" {
			text += "（从 " + c + " 起）"
		}
		return text
	case KindQQDown:
		text := orText(clean(it.Problem, 32), "QQ 机器人")
		if r := clean(it.Reason, 160); r != "" {
			text += "：" + r
		}
		if c := clock(it.Since); c != "" {
			text += "（从 " + c + " 起）"
		}
		return text
	case KindQQRecovered:
		return orText(clean(it.Problem, 32), "QQ 机器人") + "：已恢复"
	case KindListingMissing:
		text := where(it) + "："
		if c := clock(it.Since); c != "" {
			text += "从 " + c + " 起"
		}
		return text + "不在作品列表中"
	case KindListingBack:
		return where(it) + "：重新出现在作品列表中"
	case KindRefreshFailed:
		text := accountName(it) + "：连续 " + strconv.Itoa(it.Failures) + " 次刷新失败"
		if c := clock(it.Since); c != "" {
			text += "（从 " + c + " 起）"
		}
		if r := clean(it.Reason, 160); r != "" {
			text += "，最近一次：" + r
		}
		return text
	case KindRefreshRecovered:
		return accountName(it) + "：作品列表刷新恢复正常"
	case KindEmptyReply:
		return where(it) + "：" + clean(it.From, 10) + " 至 " + clean(it.To, 10) + " 网易返回 0 单，库里 " +
			strconv.FormatInt(it.Orders, 10) + " 单"
	case KindSubmissionPending, KindSubmissionApproved, KindSubmissionReturned, KindSubmissionSent:
		return submissionLine(kind, it)
	case KindSendUnknown, KindSendFailed, KindSendCommitWaiting:
		return sendLine(kind, it)
	case KindUncertainCreateOpen:
		text := accountName(it) + "：未了结的新建 " + strconv.Itoa(max(it.Count, 1)) + " 条"
		if name := clean(it.Title, 40); name != "" {
			text += "，最早「" + name + "」"
		}
		if c := clock(it.Since); c != "" {
			text += "（" + c + "）"
		}
		return text
	case KindWorkOpUnknown:
		text := where(it) + "：" + opKindText(orText(it.OpKind, it.Operation))
		if it.OperationID > 0 {
			text += "（作品操作 #" + strconv.FormatInt(it.OperationID, 10) + "）"
		}
		text += "结果不明"
		if c := opCodeText(it.Code); c != "" {
			text += "，" + c
		}
		if c := clock(it.Since); c != "" {
			text += "（" + c + "）"
		}
		return text
	}
	return where(it)
}

// sendLine 是发往网易停下来的一行："「齿轮工坊」（账号 1）：发往网易失败（netease_rejected），网易指出的字段：item_name"。
func sendLine(kind string, it Item) string {
	name := clean(it.ComponentName, 40)
	if name == "" {
		name = clean(it.Title, 40)
	}
	if name == "" {
		name = "提交 #" + strconv.FormatInt(it.SubmissionID, 10)
	}
	text := "「" + name + "」" + paren(clean(it.AccountLabel, 32)) + "："
	switch kind {
	case KindSendUnknown:
		text += "结果不明"
		if c := clock(it.Since); c != "" {
			text += "（" + c + "）"
		}
	case KindSendFailed:
		text += "发送失败" + paren(codeText(it.Code))
		var fields []string
		for _, f := range it.Fields {
			if f = codeText(f); f != "" {
				fields = append(fields, f)
			}
			if len(fields) == 8 {
				break
			}
		}
		if len(fields) > 0 {
			text += "，网易指出的字段：" + strings.Join(fields, "、")
		}
	case KindSendCommitWaiting:
		text += "文件已传完，待确认"
		if c := clock(it.ValidUntil); c != "" {
			text += "，回执 " + c + " 前有效"
		}
	}
	return text
}

// codeText 是平台的代号、网易的字段名：字母或下划线开头，只有字母、数字、下划线，最多 48 个字符（不是这个样子的不写；r17 P2：
// 纯数字的——作品编号、下标——不写）。
func codeText(s string) string {
	if s == "" || len(s) > 48 {
		return ""
	}
	for i, r := range s {
		letter := r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r == '_'
		if !letter && (i == 0 || r < '0' || r > '9') {
			return ""
		}
	}
	return s
}

// opKindText 是作品操作种类的说法；不认识的写"作品操作"。
func opKindText(kind string) string {
	switch kind {
	case "apply_review":
		return "提审"
	case "cancel_review":
		return "撤回审核"
	case "attach_master":
		return "挂到主包"
	case "delete":
		return "删除"
	case "online":
		return "上架"
	case "appoint_online":
		return "预约上架"
	case "cancel_appoint":
		return "取消预约"
	case "self_test":
		return "自测"
	case "cancel_self_test":
		return "取消自测"
	case "change_price":
		return "改价"
	}
	return "作品操作"
}

// opCodeText 是作品操作结果不明的代号的说法：单独标出的三种给中文，别的原样（只留代号的样子）。
func opCodeText(code string) string {
	switch code {
	case "slaves_missing":
		return "主包名下原有的副包少了"
	case "related_changed":
		return "主包或原有副包变了"
	case "unexpected_online":
		return "取消预约之后变成了已上架"
	case "price_mismatch":
		return "改价之后读到的价格和发出去的不一样"
	}
	return codeText(code)
}

// submissionNoteRunes：退回时群里只带审批意见的前这么多个字。
const submissionNoteRunes = 100

// submissionLine 是上传审批的一行，飞书和 QQ 一样只写组件名或作品名、谁提交的、结果，退回时带审批意见的前 100 个字：
// "「齿轮工坊」（小明提交）：已退回。意见：……"。
func submissionLine(kind string, it Item) string {
	name := clean(it.ComponentName, 40)
	if name == "" {
		name = clean(it.Title, 40)
	}
	if name == "" {
		name = "提交 #" + strconv.FormatInt(it.SubmissionID, 10)
	}
	text := "「" + name + "」"
	if who := clean(it.Submitter, 32); who != "" {
		text += "（" + who + "提交）"
	}
	switch kind {
	case KindSubmissionPending:
		return text + "：待审批"
	case KindSubmissionApproved:
		return text + "：已批准"
	case KindSubmissionSent:
		return text + "：已传到网易"
	}
	text += "：已退回"
	if note := []rune(clean(it.Note, 0)); len(note) > 0 {
		if len(note) > submissionNoteRunes {
			note = append(note[:submissionNoteRunes:submissionNoteRunes], '…')
		}
		text += "。意见：" + string(note)
	}
	return text
}

// uncertainPath：说的都是同一个网易账号时链到上传页顶上那个入口（/uploads?uncertain_account=<账号编号>，有 works.operate 就进得去），
// 否则链到上传页（b110）。
func uncertainPath(items []Item) string {
	var id int64
	for _, it := range items {
		if it.AccountID == 0 || (id != 0 && it.AccountID != id) {
			return "/uploads"
		}
		id = it.AccountID
	}
	if id == 0 {
		return "/uploads"
	}
	return "/uploads?uncertain_account=" + strconv.FormatInt(id, 10)
}

// operationPath：作品操作那几种（work_op_unknown、dlc_*）链到作品所在组件的发布标签（/components/{id}?tab=release），说的是同一次
// 操作时再带锚点 #work-op-<操作编号>；不是同一个组件时链到组件列表（b110）。
func operationPath(items []Item) string {
	path := componentsPath(items)
	if path == "/components" {
		return path
	}
	path += "?tab=release"
	var op int64
	for _, it := range items {
		if it.OperationID == 0 || (op != 0 && it.OperationID != op) {
			return path
		}
		op = it.OperationID
	}
	if op == 0 {
		return path
	}
	return path + "#work-op-" + strconv.FormatInt(op, 10)
}

// submissionsPath：说的都是同一份提交时链到它（前端路由 /uploads/<编号>），否则链到提交列表。
func submissionsPath(items []Item) string {
	var id int64
	for _, it := range items {
		if it.SubmissionID == 0 || (id != 0 && it.SubmissionID != id) {
			return "/uploads"
		}
		id = it.SubmissionID
	}
	if id == 0 {
		return "/uploads"
	}
	return "/uploads/" + strconv.FormatInt(id, 10)
}

// statusText 是网易作品状态的说法：认识的（netease.ItemStatusLabel，取自两份参考实现的界面文案）给中文，别的原样显示、
// 标上"未识别"，不去猜它是"通过"还是"不通过"。
func statusText(raw string) string {
	s := clean(raw, 32)
	if s == "" {
		return "（没有状态）"
	}
	if label := netease.ItemStatusLabel(raw); label != "" {
		return label
	}
	return s + "（未识别）"
}

// inReview：提交审核之后、出结果之前的几个状态（审核准备中、自测准备中、自测中、审核中）。
func inReview(status string) bool {
	switch status {
	case netease.ItemStatusPreparing, netease.ItemStatusSelfTestPrepare, netease.ItemStatusSelfTest, netease.ItemStatusReviewing:
		return true
	}
	return false
}

// changeText 用一句话说清一次状态变化（审核结果以外的）是怎么回事，只说从两个状态看得出来的；看不出来（含不认识的
// 状态）时为空，消息里只写"原来 → 现在"。审核中直接变成已上架的，照实说"从审核中直接变成已上架"：可能是审核通过后自动上架，
// 也可能是已上架的作品撤回了更新的审核，两者从状态上分不出来。
func changeText(from, to string) string {
	if netease.ItemStatusLabel(from) == "" || netease.ItemStatusLabel(to) == "" {
		return ""
	}
	switch {
	case to == netease.ItemStatusOnline && inReview(from):
		return "从审核中直接变成已上架"
	case to == netease.ItemStatusOnline && (from == netease.ItemStatusOffline || from == netease.ItemStatusSystemOffline):
		return "重新上架"
	case to == netease.ItemStatusOnline:
		return "上架了"
	case to == netease.ItemStatusOffline:
		return "下架了"
	case to == netease.ItemStatusInit && inReview(from):
		return "撤回了审核"
	case inReview(to) && !inReview(from):
		return "提交了审核"
	case to == netease.ItemStatusAppointOnline:
		return "定了上架时间"
	}
	return ""
}

// reasonText 是被驳回、被系统下架那一行末尾的原因："。原因（时间）：意见（打包错误码 41）"，意见最多 200 字；
// 取不到意见时只有打包错误码（有的话），都没有时为空。
func reasonText(it Item) string {
	code := ""
	if it.ReviewCode != 0 {
		code = "打包错误码 " + strconv.FormatInt(it.ReviewCode, 10)
	}
	r := clean(scrubExternal(it.Reason), 200)
	if r == "" {
		return paren(code)
	}
	head := "原因"
	if c := clock(it.ReasonAt); c != "" {
		head += "（" + c + "）"
	}
	return "。" + head + "：" + r + paren(code)
}

// mailWho 是收到这封站内消息的账号："账号 1"，几个账号收到同一条时"账号 1、账号 2"。
func mailWho(it Item) string {
	var names []string
	for _, l := range it.MailAccounts {
		if n := clean(l, 32); n != "" && !slices.Contains(names, n) {
			names = append(names, n)
		}
	}
	if len(names) == 0 {
		return accountName(it)
	}
	if len(names) > 5 {
		return strings.Join(names[:5], "、") + " 等 " + strconv.Itoa(len(names)) + " 个账号"
	}
	return strings.Join(names, "、")
}

// mailTypeText 是站内消息类别的说法（先按 mailTypeKey 统一写法）；不认识的原样显示、标上"未识别"。
func mailTypeText(mailType string) string {
	if label := netease.MailTypeLabel(mailTypeKey(mailType)); label != "" {
		return label
	}
	if t := clean(mailType, 32); t != "" {
		return t + "（未识别）"
	}
	return "没有类别"
}

// mailLine 是 mail_new 的一行：哪个账号、什么类别、标题（邮箱、金额打码）、网易给的时间。
func mailLine(it Item) string {
	text := mailWho(it) + "：【" + mailTypeText(it.MailType) + "】" + orText(clean(scrubExternal(it.MailTitle), 80), "（没有标题）")
	if c := clock(it.MailTime); c != "" {
		text += "（" + c + "）"
	}
	return text
}

// announcementLine 是 announcement_new 的一行：站内消息里的系统通知，或者首页新闻（带文章地址）。标题、摘要的邮箱、
// 金额打码。
func announcementLine(it Item) string {
	if it.NewsTitle != "" || it.NewsLink != "" {
		text := "【首页新闻】" + orText(clean(scrubExternal(it.NewsTitle), 80), "（没有标题）")
		if s := clean(scrubExternal(it.NewsSummary), 60); s != "" {
			text += "：" + s
		}
		if link := newsLink(it.NewsLink); link != "" {
			text += " " + link
		}
		return text
	}
	var tail []string
	if who := mailWho(it); who != "" {
		tail = append(tail, who)
	}
	if c := clock(it.MailTime); c != "" {
		tail = append(tail, c)
	}
	text := "【" + mailTypeText(it.MailType) + "】" + orText(clean(scrubExternal(it.MailTitle), 80), "（没有标题）")
	if len(tail) > 0 {
		text += "（" + strings.Join(tail, "，") + "）"
	}
	return text
}

// newsLink 只留能放心让人点的文章地址：https、网易的主机（163.com、netease.com 和它们的子域名）、没有用户名密码和端口、
// 不太长、只有网址里允许直接出现的字符（RFC 3986 的那些和 %；没有空白、尖括号、引号、非 ASCII 字符）。别的返回空串
// （消息里只写标题）。地址原样放进消息，不经过 clean，所以字符要卡严。
func newsLink(raw string) string {
	if raw == "" || len(raw) > 300 {
		return ""
	}
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		if !('a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' || strings.IndexByte("-._~:/?#[]@!$&'()*+,;=%", c) >= 0) {
			return ""
		}
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Port() != "" || u.Opaque != "" {
		return ""
	}
	host := strings.ToLower(u.Hostname())
	for _, d := range []string{"163.com", "netease.com"} {
		if host == d || strings.HasSuffix(host, "."+d) {
			return raw
		}
	}
	return ""
}

func platformName(p string) string {
	switch p {
	case "pe":
		return "手机版"
	case "pc":
		return "电脑版"
	}
	return clean(p, 16)
}

func componentName(it Item) string {
	if name := clean(it.ComponentName, 40); name != "" {
		return name
	}
	if id := clean(it.ItemID, 32); id != "" {
		return "作品 " + id
	}
	return "组件 " + strconv.FormatInt(it.ComponentID, 10)
}

func accountName(it Item) string {
	return orText(clean(it.AccountLabel, 32), "网易账号 "+strconv.FormatInt(it.AccountID, 10))
}

// accountPrefix 是"账号 1："；没有账号名时为空。
func accountPrefix(it Item) string {
	if l := clean(it.AccountLabel, 32); l != "" {
		return l + "："
	}
	return ""
}

// where 是"齿轮工坊（手机版，账号 1）"：组件名，括号里是平台和账号（有的才写）。
func where(it Item) string {
	var parts []string
	if it.Platform != "" {
		parts = append(parts, platformName(it.Platform))
	}
	if l := clean(it.AccountLabel, 32); l != "" {
		parts = append(parts, l)
	}
	text := componentName(it)
	if len(parts) > 0 {
		text += "（" + strings.Join(parts, "，") + "）"
	}
	return text
}

func samePeriod(items []Item) int64 {
	var id int64
	for _, it := range items {
		if id != 0 && it.PeriodID != id {
			return 0
		}
		id = it.PeriodID
	}
	return id
}

// componentsPath：说的都是同一个组件时链到它的详情页，否则链到组件列表。
func componentsPath(items []Item) string {
	var id int64
	for _, it := range items {
		if it.ComponentID == 0 || (id != 0 && it.ComponentID != id) {
			return "/components"
		}
		id = it.ComponentID
	}
	if id == 0 {
		return "/components"
	}
	return "/components/" + strconv.FormatInt(id, 10)
}

// clock 是北京时间的"12-08 15:04"；ts 不是正数时为空。
func clock(ts int64) string {
	if ts <= 0 {
		return ""
	}
	return time.Unix(ts, 0).In(bjtime.Zone).Format("01-02 15:04")
}

func paren(s string) string {
	if s == "" {
		return ""
	}
	return "（" + s + "）"
}

func orText(s, fallback string) string {
	if s == "" {
		return fallback
	}
	return s
}

// clean 把外部来的文字（网易的作品名、状态、错误说明，管理员起的名字）整理成能放进消息里的一行、只当普通文字：
//
//   - 控制字符（含换行、制表）换成空格，连续的空白并成一个：一段文字不能在消息里伪造出新的一行；
//   - 看不见的格式字符（Unicode 的 Cf 类：改变文字方向的控制符、零宽空格和连接符、字节序标记、软连字符……）去掉：
//     不能让一段文字看起来像别的内容，也不能把关键词、邮箱拆开躲过检查；
//   - 尖括号换成全角的：飞书的文本里 <at user_id="all"></at> 会变成 @所有人，别的渠道也可能把尖括号当标记；
//   - 超过 max 个字截断，末尾加"…"。
func clean(s string, max int) string {
	var b strings.Builder
	space := false
	for _, r := range s {
		switch {
		case r == utf8.RuneError:
			continue
		case unicode.Is(unicode.Cf, r):
			continue
		case unicode.IsControl(r) || unicode.IsSpace(r):
			space = b.Len() > 0
			continue
		}
		if space {
			b.WriteByte(' ')
			space = false
		}
		switch r {
		case '<':
			r = '＜'
		case '>':
			r = '＞'
		}
		b.WriteRune(r)
	}
	out := b.String()
	if max > 0 && utf8.RuneCountInString(out) > max {
		out = string([]rune(out)[:max-1]) + "…"
	}
	return out
}
