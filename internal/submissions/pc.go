package submissions

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"arris/internal/apperr"
	"arris/internal/submissions/filecheck"
)

// 同步生成电脑版（手机版 add-ons 的提交里的一组资料和图）：网易的手机版作品可以带 sync_pc_flag + sync_item_info 同步生成一件
// 电脑版作品（团队 22 件电脑版里 18 件是这样来的）。这一步只把资料和图收齐、校验、审批时看得到；往网易发（2.4）的写法没有
// 实证，见 store.go 包说明的 2.4 一节。
//
// 资料（平铺在 form 里，按键合并）：
//   - sync_pc        开关，真假值。新建、没同步过的更新：没有 = 关。更新、网易上已经同步的：没有 = 照网易上的（开着），明确
//     写了 false 才是要关（pc_locked）。没同步过的更新看作品列表里的 can_synchronize_pc（平台定时读列表时记在上架项上；
//     为假时开了是 pc_not_allowed；还没读到过时不挡）。
//   - pc_item_name   电脑版名称（sync_item_info.item_name），≤ MaxTitleRunes 个字（网易电脑版的上限没核实）。
//   - pc_sub_type    次类别（sync_item_info.sub_type），取 sub_type.pc["3"]（功能组件；pri_type 固定 3，不让人选）。
//   - pc_tags        标签（sync_item_info.tag），编号数组，取 tag.comp；1–PCTagLimit 个（上限没核实）。
//   - pc_brief       简介（sync_item_info.brief），纯文本 1–MaxPCBriefRunes 个字（上限没核实），只许换行这一种控制字符。
//   - pc_info        介绍（sync_item_info.info），HTML，过同一个过滤器（同 info；插图同样写 arris-file:<详情插图编号>）。
//   - available_scope（固定 client/server）、requirement、include_map、game_host 等不进资料。
//
// sync_pc 不是真时 pc_* 可以留着，不校验、不挡提交审批。手机版之外的提交（电脑版、别的主类别）这一组的键按不认识的处理
// （pcOff）。更新已经同步的作品只查改过的键（和网易现状一样的不按平台自定的上限、此刻的选项去挡；评审 r9 M2）。

// 资料里同步生成电脑版的键。
const (
	FieldSyncPC     = "sync_pc"
	FieldPCItemName = "pc_item_name"
	FieldPCSubType  = "pc_sub_type"
	FieldPCTags     = "pc_tags"
	FieldPCBrief    = "pc_brief"
	FieldPCInfo     = "pc_info"
)

const (
	// PCPriType 是同步出来的电脑版作品的主类别：功能组件（真机两件都是 3）。
	PCPriType = 3
	// PCTagLimit 是电脑版标签最多几个：参考实现里没有上限，网易也没给（item_tag_limit 是手机版推荐标签的），先定 3，没核实。
	PCTagLimit = 3
	// MaxPCBriefRunes 是电脑版简介最多几个字：没核实（真机两件 55、68 字）。
	MaxPCBriefRunes = 200
	maxPCTags       = 16 // pc_tags 形状上的上限（值的上限是 PCTagLimit）
)

// PCSlot 是一个电脑版宣传图图位。channel.comp 没有 required：参考实现（mcdev_income 的 resource_workflow.dart L340-351）只认
// required == 1 的为必填、因此一个都不必填；平台推定 7、9、10、11、12、14、29 必填、1001–1005 可选（RequiredInferred 为真）。
type PCSlot struct {
	ID               int    `json:"id"`
	Title            string `json:"title"`
	Width            int    `json:"width"`
	Height           int    `json:"height"`
	Required         bool   `json:"required" doc:"同步时新建作品要有图"`
	RequiredInferred bool   `json:"required_inferred" doc:"必填与否是平台推定的（网易的配置里没有 required）"`
}

// PCOptions 是选项里电脑版这一块。
type PCOptions struct {
	Status           string    `json:"status" enum:"ready,pending,failed" doc:"ready：电脑版一侧（channel.comp、tag.comp、sub_type.pc[\"3\"]）都读到了；pending 还没读到（这时不能开同步）；failed 读失败过"`
	PriType          int       `json:"pri_type" doc:"电脑版的主类别：固定 3（功能组件），不让人选"`
	SubTypes         []IDTitle `json:"sub_types" doc:"次类别（sub_type.pc[\"3\"]），原样的先后"`
	Tags             []IDTitle `json:"tags" doc:"标签（tag.comp），原样的先后"`
	TagLimit         int       `json:"tag_limit" doc:"标签最多几个（没核实，先定 3）"`
	Slots            []PCSlot  `json:"slots" doc:"电脑版宣传图图位（channel.comp，不含只有 VIP 能用的），按编号"`
	BriefLimit       int       `json:"brief_limit" doc:"简介最多几个字（没核实）"`
	NameLimit        int       `json:"name_limit" doc:"名称最多几个字（同手机版作品名；网易电脑版的上限没核实）"`
	CanEnable        bool      `json:"can_enable" doc:"这份提交能不能开同步：新建恒真；更新看网易现状（列表行的 can_synchronize_pc，读不到时真）"`
	LockedOn         bool      `json:"locked_on" doc:"更新：网易上已经同步，恒开、不能关"`
	DisabledReason   string    `json:"disabled_reason,omitempty" enum:"pc_not_allowed,pc_config" doc:"can_enable 为假的原因代号"`
	TagLimitInferred bool      `json:"tag_limit_inferred" doc:"tag_limit、brief_limit 是平台定的（没核实）"`
}

// emptyPCOptions 是电脑版一侧还没读到时的那一块。
func emptyPCOptions(status string) *PCOptions {
	return &PCOptions{Status: status, PriType: PCPriType, SubTypes: []IDTitle{}, Tags: []IDTitle{}, TagLimit: PCTagLimit, Slots: []PCSlot{},
		BriefLimit: MaxPCBriefRunes, NameLimit: MaxTitleRunes, TagLimitInferred: true}
}

// EmptyPCOptions 是给 OptionSource 的实现用的。
func EmptyPCOptions(status string) *PCOptions { return emptyPCOptions(status) }

// InferPCRequired：电脑版图位必填与否的推定（channel.comp 没有 required）：轮播图 1001–1005 可选，别的必填。
func InferPCRequired(id int) bool { return id < 1001 || id > 1005 }

// pcKey：电脑版这一组的键。
func pcKey(k string) bool {
	switch k {
	case FieldSyncPC, FieldPCItemName, FieldPCSubType, FieldPCTags, FieldPCBrief, FieldPCInfo:
		return true
	}
	return false
}

// pcOff：电脑版这一组对这份资料不适用——平台已知、又不是手机版 add-ons（和 supported 一个口径）。这时这一组的键按不认识
// 的处理：原样保留、不查、不预填、不算改动、不出 pc_* 的 blockers（b65 定的）。platform 为空（只有测试）不按平台区分。
func pcOff(platform string, f Form) bool { return platform != "" && !supportedForm(platform, f) }

// syncOn：资料里 sync_pc 是真。
func syncOn(f Form) bool { return string(f[FieldSyncPC]) == "true" }

// pcFor 是一份提交此刻的电脑版那一块（已读到的配置上加 can_enable、locked_on）；不是手机版 add-ons 时为 nil。
func pcFor(o FormOptions, sub *Submission, base *baseState) *PCOptions {
	if !supported(sub) {
		return nil
	}
	pc := o.PC
	if pc == nil {
		pc = emptyPCOptions(SlotsPending)
	}
	cp := *pc
	cp.CanEnable = cp.Status == SlotsReady
	if !cp.CanEnable {
		cp.DisabledReason = "pc_config"
	}
	if sub.Kind == KindUpdate && base != nil && base.read {
		switch {
		case base.pcSynced():
			cp.LockedOn, cp.CanEnable, cp.DisabledReason = true, true, ""
		case base.canSyncPC != nil && !*base.canSyncPC:
			cp.CanEnable, cp.DisabledReason = false, "pc_not_allowed"
		}
	}
	return &cp
}

// findPCSlot 在这个账号此刻的电脑版图位里找 slot：known 为假是电脑版一侧还没读到（这时不收电脑版宣传图）。
func (s *Store) findPCSlot(ctx context.Context, accountID int64, slot int) (sl PCSlot, known, found bool, available string, err error) {
	o, err := s.optionSource().FormOptions(ctx, accountID)
	if err != nil || o.Status != SlotsReady || o.PC == nil || o.PC.Status != SlotsReady {
		return PCSlot{}, false, false, "", err
	}
	var ids []string
	for _, x := range o.PC.Slots {
		ids = append(ids, strconv.Itoa(x.ID))
		if x.ID == slot {
			sl, found = x, true
		}
	}
	return sl, true, found, strings.Join(ids, "、"), nil
}

// checkPCSlot：电脑版宣传图建会话前先看图位：电脑版一侧还没读到 409 pc_config；没有这个图位 400 bad_slot。
func (s *Store) checkPCSlot(ctx context.Context, a Actor, submissionID int64, slot int) error {
	sub, err := load(ctx, s.DB, submissionID)
	if err != nil || !a.sees(sub.CreatedBy) || !owns(a, sub.CreatedBy) {
		return nil
	}
	if !supported(sub) {
		return apperr.BadRequest("bad_role", "只有手机版 add-ons 的提交能传电脑版宣传图")
	}
	_, known, found, available, err := s.findPCSlot(ctx, sub.AccountID, slot)
	switch {
	case err != nil:
		return err
	case !known:
		return apperr.New(http.StatusConflict, "pc_config", "电脑版的图位配置还没读到")
	case !found:
		return apperr.BadRequest("bad_slot", fmt.Sprintf("电脑版没有图位 %d（%s）", slot, available))
	}
	return nil
}

// pcSlotCheck 是电脑版宣传图进门检查要对的图位（filecheck.SlotCheck）。
func (s *Store) pcSlotCheck(ctx context.Context, sub *Submission, slot int) (filecheck.SlotCheck, error) {
	sl, known, found, available, err := s.findPCSlot(ctx, sub.AccountID, slot)
	if err != nil {
		return filecheck.SlotCheck{}, err
	}
	return filecheck.SlotCheck{Known: known, Found: found, Width: sl.Width, Height: sl.Height,
		Label: "电脑版" + filecheck.SlotLabel(sl.ID, sl.Title), Missing: fmt.Sprintf("电脑版没有图位 %d（%s）", slot, available)}, nil
}

// normalizePCKey 检查、规整电脑版这一组的键（pc_info 在 normalizeForm 里同 info 一起过滤）；不是这一组的 ok 为假。
func normalizePCKey(key string, raw json.RawMessage) (json.RawMessage, bool, error) {
	code := "bad_" + key
	switch key {
	case FieldSyncPC:
		var b bool
		if json.Unmarshal(raw, &b) != nil {
			return nil, true, errForm(code, "同步生成电脑版要是真假值")
		}
		return json.RawMessage(strconv.FormatBool(b)), true, nil
	case FieldPCItemName:
		var s string
		if json.Unmarshal(raw, &s) != nil {
			return nil, true, errForm(code, "电脑版名称要是文字")
		}
		s = strings.TrimSpace(s)
		if hasControl(s) || hasBidi(s) || utf8.RuneCountInString(s) > MaxTitleRunes {
			return nil, true, errForm(code, "电脑版名称不能有控制字符、双向文字格式符，不能超过 %d 个字", MaxTitleRunes)
		}
		return encodeString(s), true, nil
	case FieldPCSubType:
		n, ok := jsonInt(raw)
		if !ok || n < 0 || n > maxFormID {
			return nil, true, errForm(code, "电脑版次类别要是整数（0–%d）", maxFormID)
		}
		return json.RawMessage(strconv.FormatInt(n, 10)), true, nil
	case FieldPCTags:
		var list []json.RawMessage
		if json.Unmarshal(raw, &list) != nil || len(list) > maxPCTags {
			return nil, true, errForm(code, "电脑版标签要是整数数组，最多 %d 个", maxPCTags)
		}
		parts := make([]string, 0, len(list))
		for _, v := range list {
			n, ok := jsonInt(v)
			if !ok || n < 0 || n > maxFormID {
				return nil, true, errForm(code, "电脑版标签要是整数数组（每个 0–%d）", maxFormID)
			}
			parts = append(parts, strconv.FormatInt(n, 10))
		}
		return json.RawMessage("[" + strings.Join(parts, ",") + "]"), true, nil
	case FieldPCBrief:
		var s string
		if json.Unmarshal(raw, &s) != nil {
			return nil, true, errForm(code, "电脑版简介要是文字")
		}
		s = normalizeNewlines(s) // Windows 上的文本带 \r\n
		if hasControl(strings.ReplaceAll(s, "\n", "")) || hasBidi(s) || utf8.RuneCountInString(s) > MaxPCBriefRunes {
			return nil, true, errForm(code, "电脑版简介不能超过 %d 个字，除了换行不能有控制字符、双向文字格式符", MaxPCBriefRunes)
		}
		return encodeString(s), true, nil
	}
	return nil, false, nil
}

// pcRules 是核对电脑版这一组要的（ruleBuilder 给出；baseOn、base、baseInfo 只对手机版 add-ons 的更新给）。
type pcRules struct {
	options  *PCOptions     // 此刻的电脑版那一块（nil：不是手机版 add-ons，或者资料表单配置没读到——不查值）
	baseOn   bool           // 更新：网易上已经同步
	base     Form           // 更新：网易现状里的资料（pc_info 除外，见 baseInfo）
	baseInfo sql.NullString // 更新：网易现状里的电脑版介绍（过滤后的）
}

// pcFields 是电脑版这一组里 sync_pc 以外的键（查"改没改"用）。
var pcFields = []string{FieldPCItemName, FieldPCSubType, FieldPCTags, FieldPCBrief, FieldPCInfo}

// pcProblems 是电脑版这一组的问题（开着同步时；Blockers 的 pc_* 代号，排在 price_locked 之后、no_change 之前）。
//
// 更新、网易上已经同步的（followBase）：资料里没有 sync_pc 是"照网易上的"（开着），明确写了 false 才是 pc_locked；各键只查
// 资料里有、并且和网易现状不一样的（没有的照网易上的）；什么都没改、也没传电脑版宣传图时整组不查（b65 之前建的草稿重读现状后
// 不多出阻塞）；必填的电脑版图位不查（同手机版：更新不要求必填图位，网易上已有的照旧用）。
func pcProblems(sub *Submission, files []File, r checkRules) []problem {
	var out []problem
	add := func(code string, section int, items ...string) {
		out = append(out, problem{code: code, section: section, items: items})
	}
	f := sub.Form
	if pcOff(sub.Platform, f) {
		return nil
	}
	update := sub.Kind == KindUpdate
	followBase := update && r.pc.baseOn
	_, explicit := f[FieldSyncPC]
	if followBase && explicit && !syncOn(f) {
		add("pc_locked", sectionNote, "网易上已经同步生成了电脑版，更新里不能关")
		return out
	}
	o := r.pc.options
	if o == nil || !syncOn(f) && !followBase {
		return out
	}
	need := func(k string) bool {
		if !followBase {
			return true
		}
		v, ok := f[k]
		switch {
		case !ok:
			return false
		case k == FieldPCInfo:
			return !r.pc.baseInfo.Valid || f.str(k) != r.pc.baseInfo.String
		}
		return !sameValue(v, r.pc.base[k])
	}
	var live []File
	for _, file := range files {
		if file.Role == RolePCImage && file.Slot != nil && file.Live() {
			live = append(live, file)
		}
	}
	if followBase && len(live) == 0 && !slices.ContainsFunc(pcFields, need) {
		return out
	}
	switch {
	case o.Status != SlotsReady:
		add("pc_config", sectionNote, "电脑版的表单配置还没读到")
		return out
	case !o.CanEnable && !o.LockedOn:
		add("pc_not_allowed", sectionNote, "网易说这件作品不能同步生成电脑版")
		return out
	}
	if need(FieldPCItemName) && strings.TrimSpace(f.str(FieldPCItemName)) == "" {
		add("pc_item_name", sectionMissing, "电脑版名称")
	}
	if need(FieldPCSubType) {
		n, ok := f.integer(FieldPCSubType)
		switch {
		case !ok:
			add("pc_sub_type", sectionMissing, "电脑版次类别")
		case !slices.ContainsFunc(o.SubTypes, func(it IDTitle) bool { return int64(it.ID) == n }):
			add("pc_sub_type", sectionMismatch, "电脑版次类别")
		}
	}
	if need(FieldPCTags) {
		ids, ok := f.ints(FieldPCTags)
		seen := map[int64]bool{}
		bad := false
		for _, id := range ids {
			bad = bad || seen[id] || !slices.ContainsFunc(o.Tags, func(it IDTitle) bool { return int64(it.ID) == id })
			seen[id] = true
		}
		switch {
		case !ok || len(ids) == 0:
			add("pc_tags", sectionMissing, "电脑版标签")
		case bad:
			add("pc_tags", sectionMismatch, "电脑版标签")
		case len(ids) > o.TagLimit:
			add("pc_tags", sectionNote, fmt.Sprintf("电脑版标签最多 %d 个", o.TagLimit))
		}
	}
	if need(FieldPCBrief) && strings.TrimSpace(f.str(FieldPCBrief)) == "" {
		add("pc_brief", sectionMissing, "电脑版简介")
	}
	if need(FieldPCInfo) && !sanitizeInfo(f.str(FieldPCInfo), nil, nil).Visible {
		add("pc_info", sectionMissing, "电脑版介绍")
	}
	have := map[int]bool{}
	slots := map[int]PCSlot{}
	for _, sl := range o.Slots {
		slots[sl.ID] = sl
	}
	var mismatch []string
	for _, file := range live {
		have[*file.Slot] = true
		var img imageMeta
		_ = json.Unmarshal(file.Meta, &img)
		sl, ok := slots[*file.Slot]
		switch {
		case !ok:
			mismatch = append(mismatch, fmt.Sprintf("电脑版图位 %d 已不在配置里", *file.Slot))
		case img.Width != sl.Width || img.Height != sl.Height:
			mismatch = append(mismatch, fmt.Sprintf("电脑版%s %d×%d（应为 %d×%d）", filecheck.SlotLabel(sl.ID, sl.Title), img.Width, img.Height, sl.Width, sl.Height))
		}
	}
	var lack []string
	for _, sl := range o.Slots {
		if sl.Required && !have[sl.ID] && !followBase {
			lack = append(lack, "电脑版"+slotTitle(sl.ID, sl.Title))
		}
	}
	if len(lack) > 0 {
		add("pc_required_images", sectionUpload, lack...)
	}
	if len(mismatch) > 0 {
		add("pc_image_slots", sectionMismatch, mismatch...)
	}
	return out
}

// extractPC 从网易的作品详情里取同步生成电脑版的那些：sync_pc_flag → 资料的 sync_pc；sync_item_info 的名称、次类别、标签、
// 简介、介绍（过滤后）→ pc_*（取不出、太长的记进 truncated）；它的 channel → extra.pc_images（不带 version 的旧图位 8、13、
// 16 照样带出，version 记 0）；relate_item_id → extra.pc_item_id；can_synchronize_pc（详情里有时）→ extra。
func extractPC(d map[string]json.RawMessage, out *baseSnapshot) {
	if b, ok := looseBool(d["sync_pc_flag"]); ok {
		out.form[FieldSyncPC] = json.RawMessage(strconv.FormatBool(b))
	}
	if b, ok := looseBool(d["can_synchronize_pc"]); ok {
		out.extra.CanSyncPC = &b
	}
	out.extra.PCItemID = relatedItem(d)
	var info map[string]json.RawMessage
	if !bytesObject(d["sync_item_info"]) || json.Unmarshal(d["sync_item_info"], &info) != nil {
		return
	}
	truncated := func(k string) { out.extra.Truncated = append(out.extra.Truncated, k) }
	text := func(k string) (string, bool) {
		var s string
		return s, json.Unmarshal(info[k], &s) == nil
	}
	if s, ok := text("item_name"); ok {
		s = strings.TrimSpace(s)
		clean := strings.TrimSpace(shortText(s, MaxTitleRunes))
		if clean != s {
			truncated(FieldPCItemName)
		}
		out.form.setStr(FieldPCItemName, clean)
	}
	if n, ok := looseInt(info["sub_type"]); ok && n >= 0 && n <= maxFormID {
		out.form[FieldPCSubType] = json.RawMessage(strconv.FormatInt(n, 10))
	}
	var tags []json.RawMessage
	if json.Unmarshal(info["tag"], &tags) == nil {
		parts := []string{}
		for _, t := range tags {
			if n, ok := looseInt(t); ok && n >= 0 && n <= maxFormID && len(parts) < maxPCTags {
				parts = append(parts, strconv.FormatInt(n, 10))
			} else {
				truncated(FieldPCTags)
			}
		}
		out.form[FieldPCTags] = json.RawMessage("[" + strings.Join(parts, ",") + "]")
	}
	if s, ok := text("brief"); ok {
		s = strings.Map(func(r rune) rune {
			if r == '\n' || r >= 0x20 && r != 0x7f {
				return r
			}
			return -1
		}, strings.ReplaceAll(s, "\r\n", "\n"))
		if utf8.RuneCountInString(s) > MaxPCBriefRunes {
			truncated(FieldPCBrief)
			s = string([]rune(s)[:MaxPCBriefRunes])
		}
		out.form.setStr(FieldPCBrief, s)
	}
	if s, ok := text("info"); ok {
		urls := infoImageURLs(s)
		out.infoImages = append(out.infoImages, urls...)
		if res := sanitizeInfo(s, nil, setOf(urls)); !res.Invalid && utf8.RuneCountInString(res.HTML) <= MaxInfoRunes {
			out.form.setStr(FieldPCInfo, res.HTML)
		} else {
			truncated(FieldPCInfo)
		}
	}
	var channels []json.RawMessage
	if json.Unmarshal(info["channel"], &channels) == nil {
		out.extra.PCImages = []BaseImage{}
		for _, e := range channels {
			var c struct {
				ID      json.RawMessage `json:"channel_id"`
				URL     json.RawMessage `json:"channel_url"`
				Version json.RawMessage `json:"version"`
			}
			if json.Unmarshal(e, &c) != nil || len(out.extra.PCImages) >= maxBaseImages {
				continue
			}
			id, ok := looseInt(c.ID)
			if !ok || id < 0 || id > maxSlotNumber {
				continue
			}
			version, _ := looseInt(c.Version)
			if version < 0 || version > maxSlotNumber {
				version = 0
			}
			out.extra.PCImages = append(out.extra.PCImages, BaseImage{Slot: int(id), URL: mediaURL(c.URL), Version: int(version)})
		}
		slices.SortStableFunc(out.extra.PCImages, func(a, b BaseImage) int { return a.Slot - b.Slot })
	}
}

// relatedItem 是详情里的 relate_item_id（19 位数字）：手机版那件指向同步出来的电脑版，电脑版那件指回手机版；不像作品 ID 时空串。
func relatedItem(d map[string]json.RawMessage) string {
	var rel string
	if json.Unmarshal(d["relate_item_id"], &rel) == nil && len(rel) == 19 && strings.Trim(rel, "0123456789") == "" {
		return rel
	}
	return ""
}

func bytesObject(raw json.RawMessage) bool {
	t := strings.TrimSpace(string(raw))
	return strings.HasPrefix(t, "{")
}
