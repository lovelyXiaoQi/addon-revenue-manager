package localpack

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"arris/internal/client"
)

// ───── 提交审批之后：状态的人话、发往网易的进度、下一步是谁的事 ─────
//
// 审批之后的事（发往网易、挂到主包、提审、上架、删除）都由有"作品操作"权限的人在平台网页上做、要身份确认；令牌做不了，
// 这里只把平台给的状态和 send（发往网易的状态，凭令牌能读）说成人话。

// stateTexts 是提交状态的人话。
var stateTexts = map[string]string{
	"draft":         "草稿",
	"pending":       "待审批",
	"returned":      "已退回",
	"approved":      "已批准",
	"cancelled":     "已撤销",
	"sending":       "发送中",
	"sent":          "已传到网易",
	"failed":        "发送失败",
	"unknown":       "发送结果不明",
	"confirm_queue": "等确认排队",
}

// phaseTexts 是发送中的阶段。
var phaseTexts = map[string]string{
	"uploading":       "传文件中",
	"awaiting_commit": "待确认",
	"committing":      "准备写作品",
	"writing":         "写作品中",
}

// resultTexts 是最近一次写作品（或准备步骤）的结果。
var resultTexts = map[string]string{
	"ok":       "成功",
	"rejected": "网易拒绝了",
	"no_login": "网易说账号没登录",
	"unknown":  "不知道网易生效没有",
	"queued":   "网易要求排队确认（生效与否不确定）",
	"not_sent": "这一次的请求没发出去",
	"failed":   "传文件、读现状这些准备步骤失败",
}

// errorWords 是 send.error_code 的短词（不认识的照原样写代号）。
var errorWords = map[string]string{
	"upload_rejected":             "文件被文件服务器拒收",
	"upload_failed":               "传文件没成",
	"file_missing":                "暂存的文件不在了",
	"file_changed":                "文件和入库时不一样了",
	"receipts_missing":            "缺回执",
	"receipts_stale":              "回执过期",
	"base_read_failed":            "读网易现状失败",
	"list_failed":                 "读作品列表失败",
	"list_incomplete":             "作品列表不完整",
	"body_failed":                 "拼不出要写的内容",
	"master_read_failed":          "读主包失败",
	"master_shape_unknown":        "主包的形状没见过",
	"dlc_roundtrip_unverified":    "主包 / 副包的更新写法没核实",
	"uncertain_create_unresolved": "账号名下有没了结的新建",
	"uncertain_create_found":      "认出了一件很可能是之前那次建成的作品：由发送的人在网页上核对后定结论",
	"new_items_found":             "作品列表里多出了作品",
	"item_created":                "作品已经建成",
	"baseline_missing":            "没有写之前的作品列表",
	"package_already_created":     "这个资源包已经建成过作品",
	"netease_rejected":            "网易拒绝",
	"netease_no_login":            "网易账号没登录",
	"netease_unavailable":         "网易账号此刻用不了（这一次没发出去）",
	"write_unknown":               "结果不明",
	"no_item_id":                  "网易没回作品编号",
	"interrupted":                 "服务在写的时候停了",
	"need_check_apply":            "网易要求排队确认",
}

// StateText 是提交此刻的状态（人话）：发送中带阶段；已撤销里分出"发送结果不明后放弃"。
func StateText(s *client.Submission) string {
	text := stateTexts[s.State]
	if text == "" {
		text = s.State // 新版平台加的状态：照原样
	}
	st := s.SendState()
	switch {
	case s.State == "sending" && st != nil && phaseTexts[st.Phase] != "":
		text += "：" + phaseTexts[st.Phase]
	case s.State == "cancelled" && st != nil && st.Abandoned:
		text += "：发送结果不明后放弃"
	}
	return text
}

// longDigits 是 15 位以上的连续数字（网易作品编号是 19 位）。
var longDigits = regexp.MustCompile(`[0-9]{15,}`)

// MaskLongNumbers 把文字里 15 位以上的连续数字打成只留后 4 位（"…3860"）：平台、网易的说明里会拼着作品编号。
func MaskLongNumbers(s string) string { return longDigits.ReplaceAllStringFunc(s, MaskItemID) }

// MaskItemID 是作品编号只留后 4 位（"…3860"）；已经是后 4 位的不变。
func MaskItemID(id string) string {
	if r := []rune(id); len(r) > 4 {
		return "…" + string(r[len(r)-4:])
	}
	return id
}

func bjClock(sec int64) string {
	return time.Unix(sec, 0).In(time.FixedZone("CST", 8*3600)).Format("01-02 15:04")
}

// SendLines 把 send 说成几行（没发过时 nil）：阶段、文件进度、结果、失败 / 被拒的原因（网易指出的字段名）、建成的作品、主包没挂、
// 待确认时回执的有效时刻、放弃。作品编号（含拼在说明文字里的 15 位以上的数字）只留后 4 位。只有网易明确拒绝（rejected）才说得上
// "什么都没建"；结果不明、排队、放弃都不下"没生效 / 没建"的结论（AI 照着说会让用户另建一份，就是第二件）。
func SendLines(s *client.Submission) []string {
	st := s.SendState()
	if st == nil {
		return nil
	}
	var out []string
	if t := phaseTexts[st.Phase]; t != "" {
		out = append(out, "阶段："+t)
	}
	if st.FilesTotal > 0 {
		line := fmt.Sprintf("文件：传好 %d/%d", st.FilesDone, st.FilesTotal)
		if c := st.Current; c != nil && c.Name != "" {
			line += fmt.Sprintf("（正在传 %s，%d/%d 字节）", c.Name, c.Sent, c.Size)
		}
		out = append(out, line)
	}
	if t := resultTexts[st.Result]; t != "" {
		out = append(out, "结果："+t)
	} else if st.Result != "" {
		out = append(out, "结果："+st.Result)
	}
	if st.ErrorCode != "" || st.Reason != "" {
		word := errorWords[st.ErrorCode]
		if word == "" {
			word = st.ErrorCode
		}
		switch {
		case st.Reason == "":
			out = append(out, "原因："+word)
		case word == "" || strings.Contains(st.Reason, word):
			out = append(out, "原因："+st.Reason) // 平台的说明已经说了
		default:
			out = append(out, "原因："+word+"："+st.Reason)
		}
	}
	if st.NeteaseStatus != "" || st.NeteaseMsg != "" {
		out = append(out, "网易的说法："+strings.TrimSpace(st.NeteaseStatus+" "+st.NeteaseMsg))
	}
	if fields := neteaseFields(st.NeteaseErrors); len(fields) > 0 {
		out = append(out, "网易指出的字段："+strings.Join(fields, "、"))
	}
	if st.QueueLength != nil {
		out = append(out, fmt.Sprintf("网易给的排队长度：%d", *st.QueueLength))
	}
	if st.ItemID != "" {
		line := "网易作品：" + MaskItemID(st.ItemID)
		if st.ItemStatus != "" {
			line += "（" + st.ItemStatus + "）"
		}
		out = append(out, line)
	}
	if st.FinishedAt != nil && *st.FinishedAt > 0 {
		out = append(out, "传到网易的时刻："+bjClock(*st.FinishedAt)+"（北京时间）")
	}
	if st.DLCNotSent {
		out = append(out, "主包未挂：由有权限的人在作品操作里挂")
	}
	if st.Phase == "awaiting_commit" && st.ReceiptsValidUntil != nil {
		out = append(out, "回执有效到："+bjClock(*st.ReceiptsValidUntil)+"（北京时间；过了要重新发往网易、重传文件）")
	}
	if st.Abandoned {
		if s.Kind == "update" {
			out = append(out, "发送结果不明后放弃：平台不再往网易写；之前那次更新有没有在网易上生效不确定（由有权限的人在网易的网页上核对）")
		} else {
			out = append(out, "发送结果不明后放弃：平台不再往网易写；之前那次有没有在网易上建成不确定（由有权限的人在网易的网页上核对）")
		}
	}
	// 平台的说明、网易的说法、网易指出的字段里会拼着作品编号：一律只留后 4 位（终端里的人话、MCP 的 send_summary 都是这几行）。
	for i := range out {
		out[i] = MaskLongNumbers(out[i])
	}
	return out
}

// neteaseFields 是网易 errors 里指出的字段名（只要名字，文案在 --json 的 send 里）。
func neteaseFields(raw json.RawMessage) []string {
	var m map[string]json.RawMessage
	if len(raw) == 0 || json.Unmarshal(raw, &m) != nil {
		return nil
	}
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

// NextStep 是"下一步是谁的事、在哪做"的一句话（状态不认识时空串）。发往网易、挂到主包、提审、上架都只能由有"作品操作"权限的人在
// 平台网页上做，令牌（这个工具）做不了。
func NextStep(s *client.Submission) string {
	st := s.SendState()
	withdraw := ""
	if s.Can["withdraw"] {
		withdraw = "；你也可以把它撤回到草稿修改"
	}
	switch s.State {
	case "draft":
		return "提交人把还差的补齐、传齐文件后提交审批"
	case "pending":
		return "等有审批权限的人在网页上审批"
	case "returned":
		return "提交人按审批意见改好后再提交审批"
	case "approved":
		return "等有『作品操作』权限的人在网页上发往网易"
	case "sending":
		if st != nil && st.Phase == "awaiting_commit" {
			return "文件已传完，等发送的人在网页上确认写作品"
		}
		return "平台正在发往网易，过一会儿再查"
	case "sent":
		if st != nil && st.DLCNotSent {
			return "等有权限的人在网页上先挂到主包、再提审"
		}
		return "等有权限的人在网页上提审（设了主包的先挂到主包）；审核通过后上架"
	case "failed":
		return "由发送的人在网页上处理（看原因再发）" + withdraw
	case "unknown":
		return "由发送的人在网页上核对网易、定结论；核对清楚之前不要另建一份同样的提交" + withdraw
	case "confirm_queue":
		return "网易要求排队确认：生效与否不确定，由发送的人在网页上核对后定结论；核对清楚之前不要另建一份同样的提交" + withdraw
	case "cancelled":
		if st != nil && st.Abandoned {
			if s.Kind == "update" {
				return "已结束（发送结果不明后放弃：之前那次更新有没有在网易上生效不确定）；要再改这件作品前，先让有权限的人在网易的网页上看它现在的样子"
			}
			return "已结束（发送结果不明后放弃：之前那次有没有在网易上建成不确定）；要重新做这件作品前，先让有权限的人确认网易上没有它"
		}
		return "已结束"
	}
	return ""
}

// defaultTagLimit：老的服务端没给 tag_limit 时按 3（网易的表单配置现在是 3）。
const defaultTagLimit = 3

func tagLimitOf(o *client.FormOptions) int {
	if o != nil && o.TagLimit > 0 {
		return o.TagLimit
	}
	return defaultTagLimit
}

// TagWarning：资料里的模组标签（tags，JSON 数组）超过上限时的提示；没超、不是数组时空串。平台保存不拦、提交审批前才挡（多了
// 网易不报错、只留其中几个），所以在本地就说：问用户留哪几个。
func TagWarning(tags json.RawMessage, o *client.FormOptions) string {
	var list []json.RawMessage
	if len(tags) == 0 || json.Unmarshal(tags, &list) != nil {
		return ""
	}
	limit := tagLimitOf(o)
	if len(list) <= limit {
		return ""
	}
	return fmt.Sprintf("模组标签有 %d 个，最多 %d 个（多了网易不报错、只留其中几个；提交审批前会被挡）：问用户留哪 %d 个", len(list), limit, limit)
}
