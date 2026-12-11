package localpack

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"arris/internal/client"
)

func unix(sec int64) time.Time { return time.Unix(sec, 0) }

// 问题的分组（问的顺序）。
const (
	GroupBasic  = "基本资料"
	GroupPrice  = "定价与折扣"
	GroupLabels = "标签与类别"
	GroupUpdate = "更新纪要"
	GroupPC     = "电脑版"
	GroupDLC    = "前置与主副包"
	GroupFiles  = "文件"
)

// Choice 是一个可选值。
type Choice struct {
	Value string `json:"value"`
	Label string `json:"label"`
}

// Question 是一项"还要问人的"：键、显示名、是否必填、可选值或限制、现有值、分组；Reason 是平台的 blockers 说的为什么。
type Question struct {
	Key      string          `json:"key"`
	Label    string          `json:"label"`
	Group    string          `json:"group"`
	Required bool            `json:"required"`
	Choices  []Choice        `json:"choices,omitempty"`
	Limit    string          `json:"limit,omitempty"`
	Current  json.RawMessage `json:"current,omitempty"`
	Reason   string          `json:"reason,omitempty"`
}

// blockerQuestion 是平台 blockers 代号（internal/submissions 的 rules.go）对应的问题。改平台的代号时这里要跟上
// （questions_test.go 从 rules.go 里把代号全找出来对）。
type blockerQuestion struct {
	key, label, group, reason string
}

var blockerQuestions = map[string]blockerQuestion{
	"item_name":       {"item_name", "作品名", GroupBasic, "没有作品名"},
	"info":            {"info", "详情", GroupBasic, "详情没有可见文字"},
	"package":         {"file:package", "资源包", GroupFiles, "新建作品要有资源包"},
	"video":           {"file:video", "视频和视频封面", GroupFiles, "钻石定价的新作品要视频和封面；两个要么都有、要么都没有"},
	"proof":           {"file:proof", "授权证明", GroupFiles, "非原创要授权证明"},
	"required_images": {"file:image", "必填的宣传图", GroupFiles, "新建作品有必填图位还没有图"},
	"image_slots":     {"file:image", "宣传图的图位", GroupFiles, "有宣传图和图位对不上（尺寸或图位已不在配置里）"},
	"base_unread":     {"base", "网易上的现状", GroupBasic, "平台还没读到网易上的现状：等一会儿再查（不用问人）"},
	"pri_type_locked": {"pri_type", "主类别", GroupLabels, "更新里不能改主类别"},
	"sub_type":        {"sub_type", "次类别", GroupLabels, "没选或不在选项里"},
	"mod_second_type": {"mod_second_type", "模组类别", GroupLabels, "没选或不在选项里"},
	"mod_version":     {"mod_version", "modAPI 版本", GroupLabels, "没选或不在选项里"},
	"labels":          {"label_type_list", "推荐标签", GroupLabels, "不在选项里、重复、某组没选或超过上限"},
	"tags":            {"tags", "模组标签", GroupLabels, "有重名的，或超过上限（tag_limit）"},
	"price":           {"price", "定价", GroupPrice, "没选定价方式，或价格和档位对不上"},
	"discount":        {"discount", "限时折扣", GroupPrice, "折扣不对（看平台的说明）"},
	"price_locked":    {"price", "定价", GroupPrice, "更新里不能改定价（改价另有接口）"},
	"no_change":       {"update_summary", "更新纪要", GroupUpdate, "没有任何改动"},
	"file_missing":    {"file:missing", "丢了的文件", GroupFiles, "有文件已经丢了：删掉或重新上传"},
	// 同步生成电脑版（internal/submissions 的 pc.go）。
	"pc_locked":          {"sync_pc", "同步生成电脑版", GroupPC, "网易上已经同步生成了电脑版，更新里不能关"},
	"pc_config":          {"sync_pc", "同步生成电脑版", GroupPC, "平台还没读到电脑版的表单配置：先不开，或者等一会儿再查"},
	"pc_not_allowed":     {"sync_pc", "同步生成电脑版", GroupPC, "网易说这件作品不能同步生成电脑版：关掉"},
	"pc_item_name":       {"pc_item_name", "电脑版名称", GroupPC, "没有电脑版名称"},
	"pc_sub_type":        {"pc_sub_type", "电脑版次类别", GroupPC, "没选或不在选项里"},
	"pc_tags":            {"pc_tags", "电脑版标签", GroupPC, "没选、不在选项里、重复或超过上限"},
	"pc_brief":           {"pc_brief", "电脑版简介", GroupPC, "没有电脑版简介"},
	"pc_info":            {"pc_info", "电脑版介绍", GroupPC, "电脑版介绍没有可见文字"},
	"pc_required_images": {"file:pc_image", "必填的电脑版宣传图", GroupPC, "有必填的电脑版图位还没有图"},
	"pc_image_slots":     {"file:pc_image", "电脑版宣传图的图位", GroupPC, "有电脑版宣传图和图位对不上"},
	// 前置组件与主包 / 副包（internal/submissions 的 dlc.go）。
	"dlc_type":              {"dlc_type", "主包 / 副包", GroupDLC, "主包那一侧这一版不能在这里设、不能改"},
	"dlc_master":            {"dlc_master", "主包", GroupDLC, "副包要指明主包（在 options.dlc_masters 里、不能是自己）"},
	"prerequisite_item_ids": {"prerequisite_item_ids", "前置组件", GroupDLC, "不在 options.prerequisites 里、是自己或超过上限"},
}

// Questions 把表单配置的选项、资料里已有的值、提交的 blockers（和平台给的每个代号的一句话 details）变成"要问的项"。kind 是
// new / update：更新的资料里没有的键是"照网易上的"，不问；blockers 指到的总问，Reason 先用平台的那句话。
func Questions(cfg *client.FormConfig, form map[string]json.RawMessage, blockers []string, details map[string]string, kind string) []Question {
	var out []Question
	seen := map[string]int{}
	add := func(q Question) {
		if i, ok := seen[q.Key]; ok {
			if q.Reason != "" {
				out[i].Reason = q.Reason
				out[i].Required = true
			}
			return
		}
		q.Current = form[q.Key]
		seen[q.Key] = len(out)
		out = append(out, q)
	}
	var o *client.FormOptions
	if cfg != nil {
		o = cfg.Options
	}
	need := func(key string) bool { _, ok := form[key]; return kind != "update" && !ok }
	if need("item_name") {
		add(Question{Key: "item_name", Label: "作品名", Group: GroupBasic, Required: true, Limit: "1–60 个字"})
	}
	if need("info") {
		add(Question{Key: "info", Label: "详情", Group: GroupBasic, Required: true, Limit: "简介.md / 简介.txt 转成 HTML；要有可见文字"})
	}
	if need("is_original") {
		add(Question{Key: "is_original", Label: "是否原创", Group: GroupBasic, Choices: []Choice{{"true", "原创"}, {"false", "非原创（要授权证明）"}}})
	}
	if o != nil && o.Supported {
		if need("price_type") {
			add(Question{Key: "price", Label: "定价", Group: GroupPrice, Required: true, Choices: priceChoices(o)})
		}
		if kind != "update" {
			add(Question{Key: "discount", Label: "限时折扣", Group: GroupPrice, Limit: fmt.Sprintf(
				"可选；人话写法 2026-12-20~2026-12-26 85，几段用分号隔开；北京时间整天、开始不早于今天，折扣 ≥ 该档最低折扣、≤ %d", o.Discount.Max)})
		}
		pick := func(key, label string, items []client.IDTitle) {
			if need(key) {
				q := Question{Key: key, Label: label, Group: GroupLabels, Required: true}
				for _, it := range items {
					q.Choices = append(q.Choices, Choice{fmt.Sprint(it.ID), it.Title})
				}
				add(q)
			}
		}
		pick("sub_type", "次类别", o.SubTypes)
		pick("mod_second_type", "模组类别", o.ModSecondTypes)
		if need("mod_version") {
			q := Question{Key: "mod_version", Label: "modAPI 版本", Group: GroupLabels, Required: true}
			for _, v := range o.ModVersions {
				q.Choices = append(q.Choices, Choice{v, v})
			}
			add(q)
		}
		if need("label_type_list") {
			q := Question{Key: "label_type_list", Label: "推荐标签", Group: GroupLabels, Required: true,
				Limit: fmt.Sprintf("玩法、主题各至少 1 个，合计 ≤ %d", o.LabelLimit)}
			for _, g := range o.LabelGroups {
				for _, it := range g.Items {
					q.Choices = append(q.Choices, Choice{fmt.Sprint(it.ID), g.Title + "：" + it.Title})
				}
			}
			add(q)
		}
		if need("tags") {
			limit := tagLimitOf(o) // 老的服务端没给 tag_limit：按 3（网易的表单配置现在是 3）
			q := Question{Key: "tags", Label: "模组标签", Group: GroupLabels,
				Limit: fmt.Sprintf("可选，最多 %d 个（问用户时就只取 %d 个：多了网易只留其中几个）；默认标签表里的或自己写，不能重名", limit, limit)}
			for _, t := range o.Tags {
				q.Choices = append(q.Choices, Choice{t, t})
			}
			add(q)
		}
	}
	// 资料里（清单、草稿）的模组标签已经超过上限：本地就提示（平台保存不拦、提交审批前才挡）。没读到选项时按 3。
	if w := TagWarning(form["tags"], o); w != "" {
		add(Question{Key: "tags", Label: "模组标签", Group: GroupLabels, Required: true, Reason: w})
	}
	if o != nil && o.Supported {
		dlcQuestions(o, form, kind, add)
	}
	if o != nil && o.PC != nil && o.Supported {
		pcQuestions(o.PC, form, kind, add)
	}
	if kind == "update" {
		if _, ok := form["update_summary"]; !ok {
			add(Question{Key: "update_summary", Label: "更新纪要", Group: GroupUpdate, Required: true, Limit: "≤ 200 字，不能有空白字符"})
		}
	}
	for _, b := range blockers {
		if bq, ok := blockerQuestions[b]; ok {
			reason := bq.reason
			if d := details[b]; d != "" {
				reason = d
			}
			add(Question{Key: bq.key, Label: bq.label, Group: bq.group, Required: true, Reason: reason})
		} else {
			add(Question{Key: "blocker:" + b, Label: b, Group: GroupBasic, Required: true, Reason: "平台说还差 " + b + "（这个版本的客户端不认识，去网页看）"})
		}
	}
	order := map[string]int{GroupBasic: 0, GroupPrice: 1, GroupLabels: 2, GroupDLC: 3, GroupPC: 4, GroupUpdate: 5, GroupFiles: 6}
	sortStable(out, func(a, b Question) bool { return order[a.Group] < order[b.Group] })
	return out
}

func priceChoices(o *client.FormOptions) []Choice {
	out := []Choice{{"free", "免费"}}
	for _, r := range o.PriceRanks {
		d := "不能打折"
		if r.CanUseDiscount {
			d = fmt.Sprintf("能打折，最低 %d，折后不低于 %d", r.MinDiscount, r.MinDiamond)
		}
		out = append(out, Choice{fmt.Sprintf("diamond:%d", r.Rank), fmt.Sprintf("钻石 %d（%s）", r.Price, d)})
	}
	return out
}

func sortStable[T any](s []T, less func(a, b T) bool) {
	for i := 1; i < len(s); i++ {
		for j := i; j > 0 && less(s[j], s[j-1]); j-- {
			s[j], s[j-1] = s[j-1], s[j]
		}
	}
}

// dlcQuestions 是"前置与主副包"这一组（要先问用户：是不是某个主包的副包、有没有前置）：新建总问；更新的资料里有了（网易现状
// 预填的）不问，除非 blockers 指到。是副包时再问主包（可选值是同一个账号在架的 add-ons）；前置组件的可选值是同一个账号在架的
// 前置模组。
func dlcQuestions(o *client.FormOptions, form map[string]json.RawMessage, kind string, add func(Question)) {
	need := func(k string) bool { _, ok := form[k]; return kind != "update" || !ok }
	if need("dlc_type") {
		add(Question{Key: "dlc_type", Label: "主包 / 副包", Group: GroupDLC, Choices: []Choice{{"off", "不设"}, {"slave", "是某个主包的副包"}},
			Limit: "是不是某个主包的副包（要先问用户）。设成副包平台只记下来：作品建成后由有权限的人在网页上挂到主包，主包必须已上架；主包那一侧这一版不在这里设"})
	}
	var t string
	_ = json.Unmarshal(form["dlc_type"], &t)
	if t == "slave" && need("dlc_master") {
		q := Question{Key: "dlc_master", Label: "主包", Group: GroupDLC, Required: true,
			Limit: "主包的作品编号（同一个网易账号在架的 add-ons）；作品建成后由有权限的人挂上"}
		for _, w := range o.DLCMasters {
			q.Choices = append(q.Choices, Choice{w.ItemID, w.Name})
		}
		add(q)
	}
	if need("prerequisite_item_ids") {
		q := Question{Key: "prerequisite_item_ids", Label: "前置组件", Group: GroupDLC,
			Limit: fmt.Sprintf("有没有前置（要先问用户）；作品编号，最多 %d 个（同一个网易账号在架的前置模组）", max(o.PrerequisiteLimit, 1))}
		for _, w := range o.Prerequisites {
			q.Choices = append(q.Choices, Choice{w.ItemID, w.Name})
		}
		add(q)
	}
}

// pcQuestions 是"电脑版"这一组：开不开同步（先问）；开着时问名称、次类别、标签、简介、介绍和电脑版宣传图。
func pcQuestions(pc *client.PCOptions, form map[string]json.RawMessage, kind string, add func(Question)) {
	q := Question{Key: "sync_pc", Label: "同步生成电脑版", Group: GroupPC, Choices: []Choice{{"true", "同步生成电脑版"}, {"false", "不同步"}}}
	switch {
	case pc.LockedOn:
		q.Limit = "网易上已经同步，更新里不能关"
	case !pc.CanEnable:
		q.Limit = "这份提交现在不能开（" + pc.DisabledReason + "）"
	default:
		q.Limit = "要不要同步生成一件电脑版的功能组件（要先问用户）"
	}
	add(q)
	if string(form["sync_pc"]) != "true" {
		return
	}
	need := func(k string) bool { _, ok := form[k]; return !ok || kind != "update" }
	if need("pc_item_name") {
		add(Question{Key: "pc_item_name", Label: "电脑版名称", Group: GroupPC, Required: true, Limit: fmt.Sprintf("1–%d 个字（网易的上限没核实）；默认用手机版作品名，问用户要不要改", pc.NameLimit)})
	}
	if need("pc_sub_type") {
		c := Question{Key: "pc_sub_type", Label: "电脑版次类别", Group: GroupPC, Required: true, Limit: "功能组件下的次类别"}
		for _, it := range pc.SubTypes {
			c.Choices = append(c.Choices, Choice{fmt.Sprint(it.ID), it.Title})
		}
		add(c)
	}
	if need("pc_tags") {
		c := Question{Key: "pc_tags", Label: "电脑版标签", Group: GroupPC, Required: true, Limit: fmt.Sprintf("1–%d 个（上限没核实），如 [88,110]", pc.TagLimit)}
		for _, it := range pc.Tags {
			c.Choices = append(c.Choices, Choice{fmt.Sprint(it.ID), it.Title})
		}
		add(c)
	}
	if need("pc_brief") {
		add(Question{Key: "pc_brief", Label: "电脑版简介", Group: GroupPC, Required: true, Limit: fmt.Sprintf("纯文本 1–%d 个字（上限没核实）；简介-电脑版.txt", pc.BriefLimit)})
	}
	if need("pc_info") {
		add(Question{Key: "pc_info", Label: "电脑版介绍", Group: GroupPC, Required: true, Limit: "介绍-电脑版.md；没有时问用户能不能用手机版的简介.md"})
	}
	var req []string
	for _, s := range pc.Slots {
		if s.Required {
			req = append(req, fmt.Sprintf("%d %s %d×%d", s.ID, s.Title, s.Width, s.Height))
		}
	}
	add(Question{Key: "file:pc_image", Label: "电脑版宣传图", Group: GroupPC, Required: kind != "update",
		Limit: "放在 宣传图-电脑版/；必填（平台推定的）：" + strings.Join(req, "、")})
}
