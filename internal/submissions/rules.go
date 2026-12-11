package submissions

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strings"

	"arris/internal/apperr"
)

// 提交审批还差什么（Blockers）：资料、文件齐不齐，宣传图合不合图位，资料的值合不合网易的选项，更新有没有动不该动的。
// 按看的这一刻的配置和现状算（checkRules）：配置、现状更新了，草稿的 blockers 跟着变；批准时不重查（见 Approve）。

// checkRules 是按此刻的配置和现状核对要用的（ruleBuilder 给出；只给草稿、已退回的，别的状态全是空的、什么都不查）。
type checkRules struct {
	slots    map[int]Slot // 此刻这个账号、平台的图位（图位配置 ready 时；nil 不查宣传图）
	required []Slot       // 新建作品必须有图的图位
	options  *FormOptions // 资料表单的选项（三样配置都 ready、并且这份提交 supported 时；nil 不查资料的值）
	base     Form         // update：比"改了没有"的依据（base.go 的 basisForm；读到过时，不含 info、item_name）
	facts    Form         // update：网易此刻的现状（最近一次读到的；"网易上是主包"这类事实看它）
	// baseUnread：update 的现状从来没读到过（还在读，或者读失败、没有任何一份快照）。baseFailed 是最近一次读失败的原因。
	baseUnread bool
	baseFailed string
	// baseTitle、baseInfoVisible：快照里的作品名、正文有没有可见文字（base 不为 nil 时才有意义）。
	baseTitle       string
	baseInfoVisible bool
	// now 是核对的这一刻（Unix 秒）：折扣的"今天"按它算。
	now int64
	// pc 是同步生成电脑版那一组要的（pc.go）。
	pc pcRules
	// dlc 是前置与主副包那一组要的候选（dlc.go）。
	dlc dlcRules
	// tagLimit 是模组标签最多几个（supported 时；配置没读到按 DefaultTagLimit）；0 不查。
	tagLimit int
}

// problem 是还差的一条：代号、归在 detail 的哪一段、这一段里的几项（段是 sectionNote 时是一句短话）。
type problem struct {
	code    string
	section int
	items   []string
}

// submission_incomplete 的 detail 分的段（见 errIncompleteSubmission）。
const (
	sectionUpload   = iota // 未上传：资源包、视频、视频封面、必填图位
	sectionMismatch        // 不符：宣传图和图位对不上、选的值不在网易的选项里、折扣（"折扣：最低 60"）
	sectionMissing         // 未填：作品名、详情、次类别……
	sectionNote            // 别的：各一句短话
)

// Blockers 是提交审批还差的（代号，前端按它在对应的地方标出来）：
//
//   - item_name：没有作品名；
//   - info：详情没有可见文字；
//     （更新类的资料里没有这两个键是"照网易上的"：有现状快照时按快照里的作品名、正文判断。）
//   - package：新建作品没有资源包；
//   - video：视频、视频封面——新建作品定价是钻石（付费）时两个都要有；免费、还没选定价方式、更新已有上架项不要求（更新没传的
//     沿用网易上的）；不论哪种，只传了其中一个都不行（要么都有，要么都没有）。只看资料里的 price_type，不依赖网易的配置；
//   - proof：授权证明——资料里 is_original 明确是 false（非原创）时要有：新建作品一律要；更新已有上架项只有这次从原创改成非原创
//     （现状里是 true 或没有）才要，本来就是非原创的沿用网易上的。原创、没填都不要求（留着的证明文件不挡）；
//   - required_images：新建作品有必填的宣传图图位还没有图（rules.required：图位配置读到了时配置里标了必填的那些；更新已有
//     上架项、配置还没读到或读失败时为空，不查——没换的图沿用网易上已有的，没读到时由审批的人把关）；
//   - image_slots：有宣传图和此刻的图位配置对不上——图位已不在配置里，或者宽高和图位的不一样（复查 N6：配置读到之前传的
//     图不按图位查，配置变了之后传过的图也不再查；新建、更新都查。rules.slots 为 nil——配置还没读到或读失败——时不查）；
//   - base_unread：更新类的提交，网易上的现状从来没读到过（评审 M1：没有现状就没法核对"不能改的"，提交之后也不再核对；
//     读到过一次之后，即使后来重读失败，照旧用那一份）；
//   - pri_type_locked：更新改了主类别（和网易现状不一样）；
//   - sub_type、mod_second_type、mod_version：没选，或者不在选项里；
//   - labels：推荐标签有不在选项里的、重复的，某一组一个都没选，合计超过上限；
//   - tags：模组标签有重名的；
//   - price：新建作品没选定价方式、定价方式不是免费或钻石、免费的价格不是 0 或带了档位、钻石的档位不对或价格和档位对不上；
//   - discount：限时折扣不对——不是钻石定价、所选档位不能打折、折扣超出 [该档的 min_discount, 99]、折后价低于该档的
//     min_diamond、vip_discount 和 discount 不同、起止不是北京日期的整天、开始晚于结束、已经结束、开始早于今天、几段重叠（见
//     discount.go 的 discountProblems）；
//   - price_locked：更新改了定价（price_type、price、price_rank 和网易现状不一样）——改价另有接口（2.5），不走更新；折扣不在
//     里面：更新里可以加、改、去掉折扣；
//   - no_change：更新已有上架项，却没有传任何文件、资料里平台认识的键也和基准一样（建草稿时的资料，预填过的是预填后的，见
//     base.go；只算认识的键，见 changeDigest）；
//   - file_missing：有文件已经不在了（启动时发现丢了的），要删掉或重新上传。
//
// 资料的值（sub_type 到 discount）只在 rules.options 不为空时查：三样配置都读到了、这份提交 supported（手机版 add-ons）。配置
// 没读到、不支持的平台和类别都不查（由审批的人把关；界面写明）。新建作品这几样都要有（tags 可以没有）；更新已有上架项资料里
// 没有的键是"照网易上的"，有的键只查改了的（和现状一样的不查：网易上本来就是这样的值，也许是这个账号才能选的）。两个
// "不能改"（*_locked）只在有现状快照时查，和资料的选项无关。
func Blockers(sub *Submission, files []File, rules checkRules) []string {
	ps := problems(sub, files, rules)
	out := make([]string, 0, len(ps))
	for _, p := range ps {
		out = append(out, p.code)
	}
	return out
}

// BlockerDetails 是 blockers 每个代号的一句话，和提交审批失败时 409 的 detail 用同一份文字：归在"未上传""不符""未填"三段的
// 写成"未上传：资源包、视频"这样（只列这个代号的项），短话照原样。给命令行、AI 工具在问人之前说清哪里不对。
func BlockerDetails(sub *Submission, files []File, rules checkRules) map[string]string {
	_, details := blockersOf(problems(sub, files, rules))
	return details
}

// blockersOf 是一组 problem 的代号（先后照旧）和每个代号的一句话。
func blockersOf(ps []problem) ([]string, map[string]string) {
	codes := make([]string, 0, len(ps))
	details := make(map[string]string, len(ps))
	names := map[int]string{sectionUpload: "未上传：", sectionMismatch: "不符：", sectionMissing: "未填："}
	for _, p := range ps {
		text := strings.Join(p.items, "；")
		if n, ok := names[p.section]; ok {
			text = n + joinLabels(p.items)
		}
		if old, ok := details[p.code]; ok {
			text = old + "；" + text
		} else {
			codes = append(codes, p.code)
		}
		details[p.code] = text
	}
	return codes, details
}

func problems(sub *Submission, files []File, rules checkRules) []problem {
	out := []problem{}
	add := func(code string, section int, items ...string) {
		out = append(out, problem{code: code, section: section, items: items})
	}
	// 更新类的资料里没有 item_name、info 这个键是"照网易上的"：有现状快照时按快照里的判断（键在、值是空的照旧挡）。
	_, hasName := sub.Form[FieldItemName]
	_, hasInfo := sub.Form[FieldInfo]
	keepBase := sub.Kind == KindUpdate && rules.base != nil
	if sub.Title == "" && !(keepBase && !hasName && rules.baseTitle != "") {
		add("item_name", sectionMissing, fieldLabels[FieldItemName])
	}
	if !infoVisible(sub.Form) && !(keepBase && !hasInfo && rules.baseInfoVisible) {
		add("info", sectionMissing, fieldLabels[FieldInfo])
	}
	live, missing := 0, false
	has := map[string]bool{}
	for _, f := range files {
		if !f.Live() {
			missing = true
			continue
		}
		live++
		has[f.Role] = true
	}
	if sub.Kind == KindNew && !has[RolePackage] {
		add("package", sectionUpload, "资源包")
	}
	if lack := missingVideo(sub, has[RoleVideo], has[RoleVideoCover]); len(lack) > 0 {
		add("video", sectionUpload, lack...)
	}
	if needsProof(sub, rules) && !has[RoleProof] {
		add("proof", sectionUpload, "授权证明")
	}
	if m := missingImages(files, rules.required); len(m) > 0 {
		names := make([]string, 0, len(m))
		for _, sl := range m {
			names = append(names, slotTitle(sl.ID, sl.Title))
		}
		add("required_images", sectionUpload, names...)
	}
	if m := mismatchedImages(files, rules); len(m) > 0 {
		items := make([]string, 0, len(m))
		for _, x := range m {
			items = append(items, x.text())
		}
		add("image_slots", sectionMismatch, items...)
	}
	out = append(out, formProblems(sub, rules)...)
	out = append(out, dlcProblems(sub, rules)...)
	out = append(out, pcProblems(sub, files, rules)...)
	if sub.Kind == KindUpdate && live == 0 && unchangedForm(sub) {
		add("no_change", sectionNote, "没有改动")
	}
	if missing {
		add("file_missing", sectionNote, "有文件已经丢了，删掉或重新上传")
	}
	return out
}

// missingVideo 是缺的视频、视频封面（见 Blockers 的 video）：只传了其中一个时是另一个；新建作品、钻石定价、都没传时是两个。
func missingVideo(sub *Submission, video, cover bool) []string {
	switch {
	case video && !cover:
		return []string{"视频封面"}
	case cover && !video:
		return []string{"视频"}
	case !video && sub.Kind == KindNew && sub.Form.str(FieldPriceType) == "diamond":
		return []string{"视频", "视频封面"}
	}
	return nil
}

// needsProof：要不要授权证明（见 Blockers 的 proof）。资料里 is_original 明确是 false 时：新建作品要；更新已有上架项只有这次
// 从原创改成非原创（现状里是 true 或没有）才要，本来就是非原创的沿用网易上的；现状没读到时不在这里查（base_unread 先挡）。
// is_original 是 true、没填时不要（留着的证明文件不挡，往网易传时不带，见 store.go 包说明的 2.4 一节）。
func needsProof(sub *Submission, rules checkRules) bool {
	raw, ok := sub.Form[FieldIsOriginal]
	if !ok || string(raw) != "false" {
		return false
	}
	if sub.Kind == KindNew {
		return true
	}
	return rules.base != nil && string(rules.base[FieldIsOriginal]) != "false"
}

// errIncompleteSubmission 是 409 submission_incomplete。detail 只列名目，分三段，没有的段不写，后面跟各条说不清的短话，例如：
//
//	未上传：资源包、视频、组件ICON、pos机；不符：组件ICON 992×558（应为 1000×1000）、图位 1005 已不在配置里；未填：作品名、详情、
//	次类别、模组类别、modAPI 版本、推荐标签、定价
//	未填：详情；更新里不能改定价；网易上的现状还没读到
//
// 负责人的要求：把用户当作专业的人，只说提交时还有哪些没上传、哪些不符、哪些没填，不加补语。
func errIncompleteSubmission(ps []problem) error {
	names := map[int]string{sectionUpload: "未上传：", sectionMismatch: "不符：", sectionMissing: "未填："}
	var parts []string
	for _, sec := range []int{sectionUpload, sectionMismatch, sectionMissing} {
		var items []string
		for _, p := range ps {
			if p.section == sec {
				items = append(items, p.items...)
			}
		}
		if len(items) > 0 {
			parts = append(parts, names[sec]+joinLabels(items))
		}
	}
	for _, p := range ps {
		if p.section == sectionNote {
			parts = append(parts, p.items...)
		}
	}
	return apperr.New(http.StatusConflict, "submission_incomplete", strings.Join(parts, "；"))
}

// unchangedForm：资料和建草稿时（预填后）比没改。电脑版这一组不适用的提交（pcOff）不算这一组的键；b65 到 b66 之间建的这类
// 草稿，基准摘要里还算着当时预填进去的 sync_pc、pc_*——按当时的算法（认识的键全算）再比一次，一样也是没改。
func unchangedForm(sub *Submission) bool {
	if changeDigest(sub.Form, sub.Platform) == sub.InitialDigest {
		return true
	}
	return pcOff(sub.Platform, sub.Form) && changeDigest(sub.Form, "") == sub.InitialDigest
}

// formProblems 是资料的值不合规的那几条（见 Blockers）。没填的归"未填"，选的值不在网易的选项里的归"不符"，别的各一句短话。
func formProblems(sub *Submission, r checkRules) []problem {
	var out []problem
	f := sub.Form
	update := sub.Kind == KindUpdate
	add := func(code string, section int, items ...string) {
		out = append(out, problem{code: code, section: section, items: items})
	}
	present := func(k string) bool { _, ok := f[k]; return ok }
	// need：这个键要不要查。新建的都查；更新的只查资料里有、并且和现状不一样的（没有现状时有的都查）。
	need := func(k string) bool {
		if !update {
			return true
		}
		if !present(k) {
			return false
		}
		return r.base == nil || !sameValue(f[k], r.base[k])
	}
	if update && r.baseUnread {
		if r.baseFailed != "" {
			add("base_unread", sectionNote, "网易上的现状读取失败，请重新读取")
		} else {
			add("base_unread", sectionNote, "网易上的现状还没读到")
		}
	}
	if update && r.base != nil && present(FieldPriType) && !sameValue(f[FieldPriType], r.base[FieldPriType]) {
		add("pri_type_locked", sectionNote, "更新里不能改主类别")
	}
	// 模组标签的个数（真机 2026-12-10：多了网易不报错、只留其中几个）：配置没读到时也按 DefaultTagLimit 查。保存不拦。
	if r.tagLimit > 0 && need(FieldTags) && present(FieldTags) {
		if tags, ok := f.tags(); ok && len(tags) > r.tagLimit {
			add("tags", sectionNote, fmt.Sprintf("模组标签最多 %d 个", r.tagLimit))
		}
	}
	if o := r.options; o != nil {
		choice := func(key, code string, ok func() bool) {
			switch {
			case !need(key):
			case !present(key):
				add(code, sectionMissing, fieldLabels[key])
			case !ok():
				add(code, sectionMismatch, fieldLabels[key])
			}
		}
		inItems := func(key string, items []IDTitle) func() bool {
			return func() bool {
				n, ok := f.integer(key)
				for _, it := range items {
					if ok && int64(it.ID) == n {
						return true
					}
				}
				return false
			}
		}
		if len(o.SubTypes) > 0 {
			choice(FieldSubType, "sub_type", inItems(FieldSubType, o.SubTypes))
		}
		if len(o.ModSecondTypes) > 0 {
			choice(FieldModSecondType, "mod_second_type", inItems(FieldModSecondType, o.ModSecondTypes))
		}
		if len(o.ModVersions) > 0 {
			choice(FieldModVersion, "mod_version", func() bool { return containsString(o.ModVersions, f.str(FieldModVersion)) })
		}
		if len(o.LabelGroups) > 0 && need(FieldLabels) {
			if !present(FieldLabels) {
				add("labels", sectionMissing, fieldLabels[FieldLabels])
			} else if msg := labelProblem(f, o); msg != "" {
				add("labels", sectionNote, "推荐标签："+msg)
			}
		}
		if need(FieldTags) && present(FieldTags) {
			if tags, ok := f.tags(); !ok {
				add("tags", sectionMismatch, fieldLabels[FieldTags])
			} else if dup := duplicateTags(tags); len(dup) > 0 {
				add("tags", sectionNote, "模组标签重名："+joinLabels(dup))
			}
		}
		if !update {
			if !present(FieldPriceType) {
				add("price", sectionMissing, "定价")
			} else if msg := priceProblem(f, o); msg != "" {
				add("price", sectionNote, msg)
			}
		}
		if need(FieldDiscount) && present(FieldDiscount) {
			if _, ok := f.discounts(); !ok {
				add("discount", sectionMismatch, fieldLabels[FieldDiscount])
			} else if msgs := discountProblems(f, r, update, o); len(msgs) > 0 {
				add("discount", sectionMismatch, discountText(msgs))
			}
		}
	}
	if update && r.base != nil {
		for _, k := range []string{FieldPriceType, FieldPrice, FieldPriceRank} {
			if present(k) && !sameValue(f[k], r.base[k]) {
				add("price_locked", sectionNote, "更新里不能改定价")
				break
			}
		}
	}
	return out
}

// labelProblem 是选了推荐标签、但选得不对的地方（没有时为空），一句短话的后半（前面是"推荐标签："）：不在选项里的、重复的、
// 某一组一个都没选、合计超过上限。
func labelProblem(f Form, o *FormOptions) string {
	ids, ok := f.ints(FieldLabels)
	if !ok {
		return "不对"
	}
	group := map[int64]int{}
	for _, g := range o.LabelGroups {
		for _, it := range g.Items {
			group[int64(it.ID)] = g.Group
		}
	}
	var msgs []string
	seen, count := map[int64]bool{}, map[int]int{}
	dup, unknown := false, false
	for _, id := range ids {
		if seen[id] {
			dup = true
			continue
		}
		seen[id] = true
		g, ok := group[id]
		if !ok {
			unknown = true
			continue
		}
		count[g]++
	}
	if unknown {
		msgs = append(msgs, "有不在选项里的")
	}
	if dup {
		msgs = append(msgs, "有重复")
	}
	for _, g := range o.LabelGroups {
		// 只有玩法（1）、主题（2）两组要求至少选 1 个（评审 P3：网易以后加的组可选，不因此挡住所有提交）。
		if (g.Group == 1 || g.Group == 2) && len(g.Items) > 0 && count[g.Group] == 0 {
			title := g.Title
			if title == "" {
				title = fmt.Sprintf("第 %d 组", g.Group)
			}
			msgs = append(msgs, title+"至少选 1 个")
		}
	}
	if o.LabelLimit > 0 && len(seen) > o.LabelLimit {
		msgs = append(msgs, fmt.Sprintf("最多 %d 个", o.LabelLimit))
	}
	if len(msgs) == 0 {
		return ""
	}
	return strings.Join(msgs, "、")
}

// PriceProblem 同提交资料的定价那一条（priceProblem）：定价方式 priceType、价格 price、档位 rank 在这个账号的表单选项 o 里对不对
// （作品操作的改价复用，b102）；没问题时空串。
func PriceProblem(priceType string, price, rank int64, o *FormOptions) string {
	t, _ := json.Marshal(priceType)
	p, _ := json.Marshal(price)
	r, _ := json.Marshal(rank)
	return priceProblem(Form{FieldPriceType: t, FieldPrice: p, FieldPriceRank: r}, o)
}

// priceProblem 是新建作品选了定价方式、但定价不对的地方（没有时为空），一句短话。
func priceProblem(f Form, o *FormOptions) string {
	switch f.str(FieldPriceType) {
	case "free":
		if p, ok := f[FieldPrice]; ok {
			if n, ok := jsonInt(p); !ok || n != 0 {
				return "免费的价格要是 0"
			}
		}
		// 免费不带档位（评审 L4）。往网易传时免费对应什么值（参考实现里 price_rank 是 −4，没核实）由 2.4 定。
		if _, ok := f[FieldPriceRank]; ok {
			return "免费不选档位"
		}
	case "diamond":
		if len(o.PriceRanks) == 0 {
			return ""
		}
		rank, ok := f.integer(FieldPriceRank)
		var hit *PriceRankOption
		for i := range o.PriceRanks {
			if ok && int64(o.PriceRanks[i].Rank) == rank {
				hit = &o.PriceRanks[i]
			}
		}
		if hit == nil {
			return "钻石定价没选档位"
		}
		if p, ok := f.integer(FieldPrice); !ok || p != hit.Price {
			return fmt.Sprintf("价格和档位不一致（档位 %d 是 %d）", hit.Rank, hit.Price)
		}
	default:
		return "定价方式只能是免费或钻石"
	}
	return ""
}

func containsString(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

func duplicateTags(tags []Tag) []string {
	seen, reported := map[string]bool{}, map[string]bool{}
	var out []string
	for _, t := range tags {
		if seen[t.Name] && !reported[t.Name] {
			reported[t.Name] = true
			out = append(out, t.Name)
		}
		seen[t.Name] = true
	}
	return out
}

// ───────────────────────── 图位 ─────────────────────────

// slotTitle 是图位在 submission_incomplete 里的写法：名字（没有名字时写"图位 编号"）。
func slotTitle(id int, title string) string {
	if title = strings.TrimSpace(title); title != "" {
		return title
	}
	return fmt.Sprintf("图位 %d", id)
}

// missingImages 是 required 里还没有图的图位（现有的、文件还在的宣传图才算有）。
func missingImages(files []File, required []Slot) []Slot {
	if len(required) == 0 {
		return nil
	}
	have := map[int]bool{}
	for _, f := range files {
		if f.Role == RoleImage && f.Slot != nil && f.Live() {
			have[*f.Slot] = true
		}
	}
	var out []Slot
	for _, sl := range required {
		if !have[sl.ID] {
			out = append(out, sl)
		}
	}
	return out
}

// slotRules 按一份图位配置和提交的种类填 slots、required：配置不是 ready 时什么都不查；必填图位只对新建作品。
func (r *checkRules) slotRules(set SlotSet, kind string) {
	if set.Status != SlotsReady {
		return
	}
	r.slots = make(map[int]Slot, len(set.Slots))
	for _, sl := range set.Slots {
		r.slots[sl.ID] = sl
		if sl.Required && kind == KindNew {
			r.required = append(r.required, sl)
		}
	}
}

// imageMismatch 是一张和此刻的图位配置对不上的宣传图。
type imageMismatch struct {
	Slot          int
	Width, Height int   // 这张图的宽高（meta 里的；读不出时为 0）
	Want          *Slot // 配置里的这个图位；配置里没有这个图位时为 nil
}

// text 是"不符"那一段里的一项："组件ICON 992×558（应为 1000×1000）""图位 1005 已不在配置里"。
func (m imageMismatch) text() string {
	if m.Want == nil {
		return fmt.Sprintf("图位 %d 已不在配置里", m.Slot)
	}
	have := "尺寸不明"
	if m.Width > 0 && m.Height > 0 {
		have = fmt.Sprintf("%d×%d", m.Width, m.Height)
	}
	return fmt.Sprintf("%s %s（应为 %d×%d）", slotTitle(m.Want.ID, m.Want.Title), have, m.Want.Width, m.Want.Height)
}

// mismatchedImages 是和 rules.slots 对不上的宣传图（文件还在的；按图位编号排）。rules.slots 为 nil 时为空。
func mismatchedImages(files []File, rules checkRules) []imageMismatch {
	if rules.slots == nil {
		return nil
	}
	var out []imageMismatch
	for _, f := range files {
		if f.Role != RoleImage || f.Slot == nil || !f.Live() {
			continue
		}
		var img imageMeta
		_ = json.Unmarshal(f.Meta, &img)
		sl, ok := rules.slots[*f.Slot]
		switch {
		case !ok:
			out = append(out, imageMismatch{Slot: *f.Slot, Width: img.Width, Height: img.Height})
		case img.Width != sl.Width || img.Height != sl.Height:
			out = append(out, imageMismatch{Slot: *f.Slot, Width: img.Width, Height: img.Height, Want: &sl})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Slot < out[j].Slot })
	return out
}

// ───────────────────────── 取配置和现状 ─────────────────────────

// ruleBuilder 给一批提交取 checkRules：同一个账号、平台的图位，同一个账号的选项只读一次；现状一次查完（preload）。读配置走
// 各自的来源（SlotSource、OptionSource 自己的连接），调用方不要在写事务里用它。
type ruleBuilder struct {
	s       *Store
	slots   map[slotKey]SlotSet
	options map[int64]FormOptions
	bases   map[int64]baseState
	dlc     map[int64]dlcRules
}

type slotKey struct {
	account  int64
	platform string
}

func (s *Store) newRuleBuilder() *ruleBuilder {
	return &ruleBuilder{s: s, slots: map[slotKey]SlotSet{}, options: map[int64]FormOptions{}, bases: map[int64]baseState{},
		dlc: map[int64]dlcRules{}}
}

// preload 一次查完这些提交里更新类的、草稿和已退回的现状快照。
func (b *ruleBuilder) preload(ctx context.Context, subs []*Submission) error {
	var ids []int64
	for _, sub := range subs {
		if sub.Kind == KindUpdate && editable(sub.State) {
			ids = append(ids, sub.ID)
		}
	}
	states, err := baseStates(ctx, b.s.DB, ids)
	if err != nil {
		return err
	}
	for id, st := range states {
		b.bases[id] = st
	}
	return nil
}

// rules 是一份提交此刻的 checkRules（草稿、已退回之外的状态是空的）。现状要先 preload。
func (b *ruleBuilder) rules(ctx context.Context, sub *Submission) (checkRules, error) {
	r := checkRules{now: b.s.now()}
	if !editable(sub.State) {
		return r, nil
	}
	k := slotKey{sub.AccountID, sub.Platform}
	set, ok := b.slots[k]
	if !ok {
		var err error
		if set, err = b.s.slotSource().Slots(ctx, sub.AccountID, sub.Platform); err != nil {
			return r, err
		}
		b.slots[k] = set
	}
	r.slotRules(set, sub.Kind)
	o, ok := b.options[sub.AccountID]
	if !ok {
		var err error
		if o, err = b.s.optionSource().FormOptions(ctx, sub.AccountID); err != nil {
			return r, err
		}
		b.options[sub.AccountID] = o
	}
	if o.Status == SlotsReady && supported(sub) {
		r.options = &o
	}
	if supported(sub) {
		r.tagLimit = tagLimitOf(o)
	}
	var st *baseState
	if sub.Kind == KindUpdate {
		bs := b.bases[sub.ID] // 没有现状那一行的（不该有）按没读到算
		st = &bs
		r.base, r.facts, r.baseUnread, r.baseFailed = bs.basis, bs.facts, !bs.read, bs.failed // 比"改了没有"用依据（base.go，r10 M3）
		r.baseTitle, r.baseInfoVisible = bs.title, bs.infoVisible
		if supported(sub) { // 电脑版的提交（同步出来的那件详情里同样是 sync_pc_flag: true）、别的主类别不看这一组
			r.pc.baseOn, r.pc.base, r.pc.baseInfo = bs.pcSynced(), bs.basis, bs.basisPCInfo
		}
	}
	if r.options != nil {
		r.pc.options = pcFor(o, sub, st)
	}
	if supported(sub) {
		d, ok := b.dlc[sub.AccountID]
		if !ok {
			prereqs, masters, err := workCandidates(ctx, b.s.DB, sub.AccountID)
			if err != nil {
				return r, err
			}
			d = dlcRulesOf(prereqs, masters)
			b.dlc[sub.AccountID] = d
		}
		r.dlc = d
	}
	return r, nil
}

// rulesFor 是一份提交此刻的 checkRules。
func (s *Store) rulesFor(ctx context.Context, sub *Submission) (checkRules, error) {
	b := s.newRuleBuilder()
	if err := b.preload(ctx, []*Submission{sub}); err != nil {
		return checkRules{}, err
	}
	return b.rules(ctx, sub)
}
