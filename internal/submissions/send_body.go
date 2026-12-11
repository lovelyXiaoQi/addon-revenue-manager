package submissions

import (
	"bytes"
	"encoding/json"
	"fmt"
	"html"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"arris/internal/netease"
)

// 发往网易的正文（2.4）。新建照 2026-12-09 真机 W1 通过的精简正文的键；更新是整份往返（最新详情去掉只读的键、dlc_info、为空
// 的 pri_effect_type / sub_effect_type，只合进这份提交相对于网易现状快照改过的键，文件换成新回执）。预览和真的发出去用同一段
// 代码：预览里回执的位置是占位的文字，别的值照实（发送测试逐项对照）。
//
// 没有实证的写法都在 sendUnverified 里（预览里列出来；store.go 的 2.4 备忘、交付说明里同一份）。

// 更新时从详情里去掉的键：只读的元数据、原样发回过不了校验的 dlc_info（netease 包里那几张表，W1 核实过），再加上详情里要是有的
// is_check_apply（末尾按这一次的另写）；为空时去掉的 pri_effect_type、sub_effect_type。
var (
	updateReadOnlyKeys = netease.ItemReadOnlyKeys
	updateDropKeys     = append(append([]string{}, netease.ItemUpdateDropKeys...), "is_check_apply")
	updateDropIfEmpty  = netease.ItemUpdateDropIfEmpty
)

// sendFormKeys 是更新时会从资料合进正文的键（平台认识的、能改的；定价、主类别更新里不能改——price_locked、pri_type_locked
// 挡在提交审批之前，这里也不合）。审核备注（review_note）是提审（2.5）用的，不进更新的正文。
var sendFormKeys = []string{FieldItemName, FieldInfo, FieldUpdateSummary, FieldSubType, FieldModSecondType, FieldModVersion, FieldLabels,
	FieldTags, FieldDiscount, FieldIsOriginal}

// sendFile 是要传到网易文件服务器的一个文件：它的用途决定 file_type、secure。
type sendFile struct {
	File
	FileType string
	Secure   bool
}

// fileTypeOf 是一种用途传网易时的 file_type、secure。资源包 zip_package + secure（W1 真机核实；表单配置里手机版 add-ons 各
// 次类别的 fp_type 都是 zip_package）；宣传图 image（W1 核实）；视频 video、视频封面 / 授权证明 / 详情插图 image，都是
// secure=false（参考实现的写法，没核实）。
func fileTypeOf(role string) (string, bool) {
	switch role {
	case RolePackage:
		return "zip_package", true
	case RoleVideo:
		return "video", false
	}
	return "image", false
}

// detailRefRe 认出过滤后的详情里对详情插图的引用（sanitize.go 写出来的样子）。
var detailRefRe = regexp.MustCompile(`src="` + regexp.QuoteMeta(ImageRefPrefix) + `([0-9]+)"`)

// detailRefs 是详情里引用的详情插图编号（按出现的先后，去重）。
func detailRefs(info string) []int64 {
	var out []int64
	for _, m := range detailRefRe.FindAllStringSubmatch(info, -1) {
		id, err := strconv.ParseInt(m[1], 10, 64)
		if err == nil && !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	return out
}

// original：资料里是否原创。新建作品没写时 ok 为假（发送前挡，见 sendBlockers）。
func original(f Form) (value, ok bool) {
	raw, has := f[FieldIsOriginal]
	if !has {
		return false, false
	}
	switch string(bytes.TrimSpace(raw)) {
	case "true":
		return true, true
	case "false":
		return false, true
	}
	return false, false
}

// sendFiles 是这一次要用到的文件（要传到网易的），按正文里的先后：资源包、宣传图（按图位）、视频、视频封面（新建时只在有视频
// 时：没有视频的封面不进正文，也就不传）、授权证明（只在非原创时）、详情里引用到的详情插图。电脑版宣传图不发（同步生成电脑版
// 这一版不发，见 sendBlockers）。只认还在的文件。
func sendFiles(sub *Submission, files []File) []sendFile {
	var pkg, video, cover, proof []File
	var images []File
	detail := map[int64]File{}
	for _, f := range files {
		if !f.Live() {
			continue
		}
		switch f.Role {
		case RolePackage:
			pkg = append(pkg, f)
		case RoleImage:
			images = append(images, f)
		case RoleVideo:
			video = append(video, f)
		case RoleVideoCover:
			cover = append(cover, f)
		case RoleProof:
			proof = append(proof, f)
		case RoleDetailImage:
			detail[f.ID] = f
		}
	}
	slices.SortFunc(images, func(a, b File) int { return *a.Slot - *b.Slot })
	if orig, ok := original(sub.Form); ok && orig || !ok {
		proof = nil
	}
	if sub.Kind == KindNew && len(video) == 0 {
		cover = nil
	}
	var all []File
	all = append(all, pkg...)
	all = append(all, images...)
	all = append(all, video...)
	all = append(all, cover...)
	all = append(all, proof...)
	for _, id := range detailRefs(sub.Form.str(FieldInfo)) {
		if f, ok := detail[id]; ok {
			all = append(all, f)
		}
	}
	out := make([]sendFile, 0, len(all))
	for _, f := range all {
		ft, secure := fileTypeOf(f.Role)
		out = append(out, sendFile{File: f, FileType: ft, Secure: secure})
	}
	return out
}

// receiptsOK：每个要用的文件都有对得上的回执（同一个文件、传的时候 SHA-256 一样）。
func receiptsOK(files []sendFile, receipts map[int64]storedReceipt) bool {
	for _, f := range files {
		if r, ok := receipts[f.ID]; !ok || r.SHA256 != f.SHA256 {
			return false
		}
	}
	return true
}

// ───── 拼正文 ─────

// bodyInput 是拼正文要的。
type bodyInput struct {
	sub      *Submission
	files    []sendFile
	receipts map[int64]storedReceipt
	// preview 为真：回执的位置写占位的文字（已传的写"已传"），别的值照实；为假时每个文件都要有回执。
	preview    bool
	slots      map[int]Slot // 这个账号手机版的图位（版本号）
	tagTable   map[string]bool
	checkApply bool
	// 更新：base 是要往返的那份详情（真的发：写之前刚读的最新详情；预览：最近一次读到的，没有时用审批时的快照），snapshot 是
	// 审批时的网易现状（资料的写法）——资料里和它不一样的键才是这份提交改的。
	base     json.RawMessage
	snapshot Form
	// works 是作品编号 → 名字（候选、现状里提到的主包 / 副包 / 前置组件）：拼 master、prerequisite_items 的名字用。
	works map[string]string
	// master 是设成副包时主包的现状（发送时读到的，dlc.go）；nil 是还没读（预览里写占位）或读不到（副包名单从空的开始）。
	master *dlcMasterInfo
}

// bodyOut 是拼好的正文和给人看的说明。
type bodyOut struct {
	Body    []byte
	Path    string
	Removed []string // 更新：从详情里去掉的键（详情里有的）
	Changed []string // 更新：改了的键（按字典序）
	Drifted []DriftKey
	// SentKeys：更新时从资料合进去的键和发出的值（核对"结果不明"时和网易的最新详情逐项比）。
	SentKeys    map[string]json.RawMessage
	BaseVersion string
	Unverified  []Unverified
}

// DriftKey 是审批之后网易那边又变了的一个键：审批时的快照里是 snapshot，最新详情里是 latest（资料的写法）。这份提交改了
// 它的（overwritten 为真）会盖掉网页上后来的改动。
type DriftKey struct {
	Key         string          `json:"key"`
	Snapshot    json.RawMessage `json:"snapshot" doc:"审批时网易上的值（资料的写法；没有时 null）"`
	Latest      json.RawMessage `json:"latest" doc:"最新详情里的值（资料的写法；没有时 null）"`
	Overwritten bool            `json:"overwritten" doc:"这份提交改了这个键：发出去会盖掉网易上后来的值"`
}

// Unverified 是一处没有实证的写法：怎么拼的、依据、真机上怎么看对不对。
type Unverified struct {
	Key   string `json:"key" doc:"正文里的键"`
	How   string `json:"how" doc:"这一版怎么拼的"`
	Basis string `json:"basis" doc:"依据（参考实现的哪一行、真机读回来的形状）"`
	Check string `json:"check" doc:"真机上怎么看对不对"`
}

// placeholder 是预览里回执的写法。
func placeholder(f sendFile, uploaded bool) map[string]string {
	what := fmt.Sprintf("文件 #%d（%s）", f.ID, f.Name)
	if uploaded {
		return map[string]string{"body": "<已传：" + what + "的回执原文>", "file_type": f.FileType, "sign": "<已传：签名>"}
	}
	return map[string]string{"body": "<回执原文：" + what + "，传完才有>", "file_type": f.FileType, "sign": "<签名>"}
}

// ref 是文件 f 在正文里的值：回执 {body, file_type, sign}（预览里是占位）。
func (in *bodyInput) ref(f sendFile) (any, error) {
	r, ok := in.receipts[f.ID]
	ok = ok && r.SHA256 == f.SHA256
	if in.preview {
		return placeholder(f, ok), nil
	}
	if !ok {
		return nil, fmt.Errorf("文件 #%d（%s）还没有传到网易", f.ID, f.Name)
	}
	return r.Receipt.Value(), nil
}

// url 是文件 f 传上去之后的地址（详情插图用）；预览里没传的是占位。地址只认 detailImageURLOK 的（r10 L4：传的时候就查过，
// 这里再挡一道）。
func (in *bodyInput) url(f sendFile) (string, error) {
	r, ok := in.receipts[f.ID]
	if ok && r.SHA256 == f.SHA256 && r.URL != "" {
		if !detailImageURLOK(r.URL) {
			return "", fmt.Errorf("详情插图 #%d（%s）的回执里的地址不在白名单里", f.ID, f.Name)
		}
		return r.URL, nil
	}
	if in.preview {
		return fmt.Sprintf("<回执里的 url：文件 #%d（%s）>", f.ID, f.Name), nil
	}
	return "", fmt.Errorf("详情插图 #%d（%s）的回执里没有 url", f.ID, f.Name)
}

// proofURL 是授权证明在正文里的值：回执里的地址字符串（真机 2026-12-10：发回执对象 {body, file_type, sign} 被拒
// 「corp_proof_image：URL格式错误」，MCDevManager 发的就是地址）；预览里没传的是占位。回执里没有地址（或不是 https）时拼不出
// 正文（发送记成 body_failed，不写）。
func (in *bodyInput) proofURL(f sendFile) (string, error) {
	r, ok := in.receipts[f.ID]
	ok = ok && r.SHA256 == f.SHA256
	switch {
	case ok && strings.HasPrefix(r.URL, "https://"):
		return r.URL, nil
	case in.preview && ok:
		return fmt.Sprintf("<授权证明的回执里没有地址：文件 #%d（%s），拼不出正文>", f.ID, f.Name), nil
	case in.preview:
		return fmt.Sprintf("<回执里的 url：文件 #%d（%s）>", f.ID, f.Name), nil
	case !ok:
		return "", fmt.Errorf("文件 #%d（%s）还没有传到网易", f.ID, f.Name)
	case r.URL == "":
		return "", fmt.Errorf("授权证明的回执里没有地址")
	}
	return "", fmt.Errorf("授权证明的回执里的地址不是 https")
}

// fsize 是视频的大小：回执里的 fsize（预览里没传的用文件本身的大小）。
func (in *bodyInput) fsize(f sendFile) int64 {
	if r, ok := in.receipts[f.ID]; ok && r.SHA256 == f.SHA256 && r.FSize > 0 {
		return r.FSize
	}
	return f.Size
}

func (in *bodyInput) byRole(role string) []sendFile {
	var out []sendFile
	for _, f := range in.files {
		if f.Role == role {
			out = append(out, f)
		}
	}
	return out
}

// info 是资料里的详情，详情插图的引用换成回执里的地址。
func (in *bodyInput) info() (string, error) {
	info := in.sub.Form.str(FieldInfo)
	byID := map[int64]sendFile{}
	for _, f := range in.byRole(RoleDetailImage) {
		byID[f.ID] = f
	}
	var firstErr error
	out := detailRefRe.ReplaceAllStringFunc(info, func(m string) string {
		id, _ := strconv.ParseInt(detailRefRe.FindStringSubmatch(m)[1], 10, 64)
		f, ok := byID[id]
		if !ok {
			if firstErr == nil {
				firstErr = fmt.Errorf("详情里引用的插图 #%d 不在了", id)
			}
			return m
		}
		u, err := in.url(f)
		if err != nil && firstErr == nil {
			firstErr = err
		}
		return `src="` + html.EscapeString(u) + `"`
	})
	return out, firstErr
}

// tags 是资料里的模组标签，source 按此刻的默认标签表重算（评审 P6）：网易现状里原有的照旧（baseTags），新加的在默认标签表
// 里的给 1、不在的给 0；默认标签表没读到时用存着的。
func (in *bodyInput) tags(baseTags map[string]int64) []Tag {
	tags, _ := in.sub.Form.tags()
	out := make([]Tag, 0, len(tags))
	for _, t := range tags {
		switch src, ok := baseTags[t.Name]; {
		case ok:
			t.Source = src
		case in.tagTable != nil && in.tagTable[t.Name]:
			t.Source = 1
		case in.tagTable != nil:
			t.Source = 0
		}
		out = append(out, t)
	}
	return out
}

// channelEntry 是一张宣传图在 channel 里的一项：{channel_id, channel_url: 回执, version: 配置里这个图位的版本}。
func (in *bodyInput) channelEntry(f sendFile) (map[string]any, error) {
	v, err := in.ref(f)
	if err != nil {
		return nil, err
	}
	return map[string]any{"channel_id": *f.Slot, "channel_url": v, "version": in.slots[*f.Slot].Version}, nil
}

// buildNewBody 是新建的正文（键照真机核实 W1 时通过的精简正文），值来自资料。
func buildNewBody(in *bodyInput) (*bodyOut, error) {
	f := in.sub.Form
	name := strings.TrimSpace(f.str(FieldItemName))
	info, err := in.info()
	if err != nil {
		return nil, err
	}
	raw := func(k string, def any) any {
		if v, ok := f[k]; ok {
			return v
		}
		return def
	}
	m := map[string]any{
		"item_id": "", "item_name": name, "info": info,
		"pri_type": AddonsPriType, "sub_type": raw(FieldSubType, nil), "mod_second_type": raw(FieldModSecondType, nil),
		"mod_version": raw(FieldModVersion, nil), "mc_version": []any{}, "label_type_list": raw(FieldLabels, []any{}),
		"tags": in.tags(nil), "update_summary": f.str(FieldUpdateSummary),
		"charge_type": "worlds", "charge_desc": name + "付费备注",
		"is_check_apply": in.checkApply,
	}
	orig, _ := original(f)
	m["is_original"] = orig
	if f.str(FieldPriceType) == "diamond" {
		m["price_type"], m["price"], m["price_rank"] = "diamond", raw(FieldPrice, 0), raw(FieldPriceRank, nil)
	} else {
		m["price_type"], m["price"], m["price_rank"] = "free", 0, -4 // W1 核实
	}
	res := []any{}
	for _, p := range in.byRole(RolePackage) {
		v, err := in.ref(p)
		if err != nil {
			return nil, err
		}
		res = append(res, map[string]any{"add_version": true, "mc_version": []any{}, "res_name": p.Name, "res_url": v})
	}
	m["res"] = res
	channels := []any{}
	for _, img := range in.byRole(RoleImage) {
		e, err := in.channelEntry(img)
		if err != nil {
			return nil, err
		}
		channels = append(channels, e)
	}
	m["channel"] = channels
	videos := []any{}
	if v, c := in.byRole(RoleVideo), in.byRole(RoleVideoCover); len(v) > 0 {
		entry, err := in.videoEntry(nil, &v[0], c)
		if err != nil {
			return nil, err
		}
		videos = append(videos, entry)
	}
	m["video_info_list"] = videos
	// 前置与主副包（dlc.go）：不设主副包时不发 dlc_info（W1 核实过）；设成副包的这一版也不发（dlcWriteVerified 关着，提示
	// dlc_not_sent）；前置组件两个键都带。
	if dlcWriteVerified && f.dlcType() == DLCSlave && f.str(FieldDLCMaster) != "" {
		m["dlc_info"] = in.slaveDLC("", "")
	}
	if ids, ok := f.prerequisites(); ok && len(ids) > 0 {
		m["prerequisite_items"], m["prerequisite_item_ids"] = in.prerequisiteItems(ids), ids
	}
	if !orig {
		if p := in.byRole(RoleProof); len(p) > 0 {
			v, err := in.proofURL(p[0])
			if err != nil {
				return nil, err
			}
			m["corp_proof_image"] = v
		}
	}
	body, err := encodeBody(m)
	if err != nil {
		return nil, err
	}
	return &bodyOut{Body: body, Path: netease.WriteItemPath(""), Unverified: append(in.unverified(m, false), in.dlcUnverified(m, false)...)}, nil
}

// videoEntry 是 video_info_list 的一项：{cover: 回执, size: 回执里的 fsize, url: 回执}；更新时 old 是原来的那一项（只换传了
// 的那一样）。
func (in *bodyInput) videoEntry(old map[string]json.RawMessage, video *sendFile, cover []sendFile) (map[string]any, error) {
	entry := map[string]any{}
	for k, v := range old {
		entry[k] = v
	}
	if video != nil {
		v, err := in.ref(*video)
		if err != nil {
			return nil, err
		}
		entry["url"], entry["size"] = v, in.fsize(*video)
	}
	if len(cover) > 0 {
		v, err := in.ref(cover[0])
		if err != nil {
			return nil, err
		}
		entry["cover"] = v
	}
	return entry, nil
}

// encodeBody 是发出去的正文：紧凑、不转义 <>&（详情是 HTML），map 的键按字典序（同 W1）。
func encodeBody(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}

// emptyJSON：null、空串、空数组、空对象。
func emptyJSON(raw json.RawMessage) bool {
	switch t := string(bytes.TrimSpace(raw)); t {
	case "", "null", `""`, "[]", "{}":
		return true
	default:
		var list []json.RawMessage
		var obj map[string]json.RawMessage
		return json.Unmarshal(raw, &list) == nil && len(list) == 0 || json.Unmarshal(raw, &obj) == nil && len(obj) == 0
	}
}

// orderedObject 是一个 JSON 对象原文的键（原来的先后）和值。
func orderedObject(raw json.RawMessage) ([]string, map[string]json.RawMessage, error) {
	var m map[string]json.RawMessage
	if !bytes.HasPrefix(bytes.TrimSpace(raw), []byte("{")) || json.Unmarshal(raw, &m) != nil {
		return nil, nil, fmt.Errorf("详情不是 JSON 对象")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	_, _ = dec.Token()
	var keys []string
	seen := map[string]bool{}
	for dec.More() {
		t, err := dec.Token()
		if err != nil {
			return nil, nil, err
		}
		k, _ := t.(string)
		var skip json.RawMessage
		if err := dec.Decode(&skip); err != nil {
			return nil, nil, err
		}
		if !seen[k] {
			seen[k] = true
			keys = append(keys, k)
		}
	}
	return keys, m, nil
}

// buildUpdateBody 是更新的正文：base（最新详情）整份往返——去掉只读的键、dlc_info、为空的 pri_effect_type /
// sub_effect_type，资料里相对于快照改过的键合进去（没改的照最新详情），换了的文件用新回执，不认识的键原样带回、照原来的先后，
// 末尾 is_check_apply。
//
// RoundTripDrop、RoundTripSyncInfo 是整份往返的"底"，和作品操作"挂到主包"（internal/works 的 attachBody）共用（r12 L4）。
func buildUpdateBody(in *bodyInput) (*bodyOut, error) {
	keys, base, err := orderedObject(in.base)
	if err != nil {
		return nil, err
	}
	out := &bodyOut{Path: netease.WriteItemPath(in.sub.ItemID), SentKeys: map[string]json.RawMessage{}}
	drop := RoundTripDrop(base)
	for _, k := range updateDropKeys {
		drop[k] = true
	}
	// 前置与主副包（dlc.go）：资料里改了主包 / 副包——设成副包的拼新的 dlc_info，从副包改成不设的把开关关掉（master、slave_list
	// 照最新详情带回）；没改、网易上已经是副包（主包）的原样带回；不设的照旧去掉。前置组件改了两个键都换。
	dlcChanges := map[string]any{}
	f0 := in.sub.Form
	latestDLC, _ := jsonObjectOf(base["dlc_info"])
	latestType := ""
	if latestDLC != nil {
		_ = json.Unmarshal(latestDLC["dlc_type"], &latestType)
	}
	changedKey := func(k string) bool {
		v, ok := f0[k]
		return ok && !sameValue(v, in.snapshot[k])
	}
	// 开关关着时主包 / 副包的改动不发（照"没改"的路：网易上是副包 / 主包的原样带回，不设的去掉），见 dlcWriteVerified。
	dlcChanged := dlcWriteVerified && (changedKey(FieldDLCType) || changedKey(FieldDLCMaster))
	keptDLC := false
	switch {
	case dlcChanged && f0.dlcType() == DLCSlave:
		selfName := strings.TrimSpace(f0.str(FieldItemName))
		if selfName == "" {
			_ = json.Unmarshal(base["item_name"], &selfName)
		}
		dlcChanges["dlc_info"] = in.slaveDLC(in.sub.ItemID, selfName)
	case dlcChanged && f0.dlcType() == DLCOff && latestDLC != nil && latestType != DLCOff:
		d := map[string]any{}
		for k, v := range latestDLC {
			d[k] = v
		}
		d["dlc_switch"], d["dlc_type"] = false, DLCOff
		dlcChanges["dlc_info"] = d
	case !dlcChanged && latestDLC != nil && latestType != "" && latestType != DLCOff:
		keptDLC = true
	}
	if _, ok := dlcChanges["dlc_info"]; ok || keptDLC {
		delete(drop, "dlc_info")
	}
	if dlcChanged {
		for _, k := range []string{FieldDLCType, FieldDLCMaster} {
			if v, ok := f0[k]; ok {
				out.SentKeys[k] = v
			}
		}
	}
	if changedKey(FieldPrerequisites) {
		ids, _ := f0.prerequisites()
		dlcChanges["prerequisite_items"], dlcChanges["prerequisite_item_ids"] = in.prerequisiteItems(ids), ids
		out.SentKeys[FieldPrerequisites] = f0[FieldPrerequisites]
	}
	for _, k := range keys {
		if drop[k] && k != "is_check_apply" {
			out.Removed = append(out.Removed, k)
		}
	}
	if v, ok := base["item_version"]; ok {
		var s string
		if json.Unmarshal(v, &s) == nil {
			out.BaseVersion = s
		}
	}
	changes := dlcChanges
	f := in.sub.Form
	var baseTags map[string]int64
	var latestTags []struct {
		Name   string          `json:"name"`
		Source json.RawMessage `json:"source"`
	}
	if json.Unmarshal(base[FieldTags], &latestTags) == nil {
		baseTags = map[string]int64{}
		for _, t := range latestTags {
			n, _ := looseInt(t.Source)
			baseTags[t.Name] = n
		}
	}
	for _, k := range sendFormKeys {
		v, has := f[k]
		if !has || k != FieldUpdateSummary && sameValue(v, in.snapshot[k]) {
			continue
		}
		var val any = v
		switch k {
		case FieldInfo:
			info, err := in.info()
			if err != nil {
				return nil, err
			}
			val = info
		case FieldTags:
			val = in.tags(baseTags)
		case FieldDiscount:
			val = mergeDiscount(f, base[FieldDiscount])
		}
		changes[k] = val
		enc, err := encodeBody(val)
		if err != nil {
			return nil, err
		}
		out.SentKeys[k] = enc
	}
	// 文件：换包（W1：去掉旧的 res_id、add_version true、别的键照旧）、换宣传图、视频、授权证明。
	if pkgs := in.byRole(RolePackage); len(pkgs) > 0 {
		var old []map[string]json.RawMessage
		_ = json.Unmarshal(base["res"], &old)
		v, err := in.ref(pkgs[0])
		if err != nil {
			return nil, err
		}
		entry := map[string]any{"mc_version": []any{}}
		if len(old) > 0 {
			for k, raw := range old[0] {
				entry[k] = raw
			}
		}
		delete(entry, "res_id")
		entry["res_url"], entry["res_name"], entry["add_version"] = v, pkgs[0].Name, true
		list := []any{entry}
		for _, e := range old[min(1, len(old)):] {
			list = append(list, e)
		}
		changes["res"] = list
	}
	if imgs := in.byRole(RoleImage); len(imgs) > 0 {
		var old []map[string]json.RawMessage
		_ = json.Unmarshal(base["channel"], &old)
		replaced := map[int]bool{}
		list := []any{}
		for _, e := range old {
			id, _ := looseInt(e["channel_id"])
			idx := slices.IndexFunc(imgs, func(f sendFile) bool { return int64(*f.Slot) == id })
			if idx < 0 {
				list = append(list, e)
				continue
			}
			entry, err := in.channelEntry(imgs[idx])
			if err != nil {
				return nil, err
			}
			replaced[*imgs[idx].Slot] = true
			list = append(list, entry)
		}
		for _, img := range imgs {
			if !replaced[*img.Slot] {
				entry, err := in.channelEntry(img)
				if err != nil {
					return nil, err
				}
				list = append(list, entry)
			}
		}
		changes["channel"] = list
	}
	if v, c := in.byRole(RoleVideo), in.byRole(RoleVideoCover); len(v) > 0 || len(c) > 0 {
		var old []map[string]json.RawMessage
		_ = json.Unmarshal(base["video_info_list"], &old)
		var first map[string]json.RawMessage
		if len(old) > 0 {
			first = old[0]
		}
		var video *sendFile
		if len(v) > 0 {
			video = &v[0]
		}
		entry, err := in.videoEntry(first, video, c)
		if err != nil {
			return nil, err
		}
		list := []any{entry}
		for _, e := range old[min(1, len(old)):] {
			list = append(list, e)
		}
		changes["video_info_list"] = list
	}
	if orig, ok := original(f); ok && !orig {
		if p := in.byRole(RoleProof); len(p) > 0 {
			v, err := in.proofURL(p[0])
			if err != nil {
				return nil, err
			}
			changes["corp_proof_image"] = v
		}
	}
	// 已经同步生成了电脑版、这次没改电脑版（改了的发送前就挡了，见 sendBlockers）：sync_item_info 原样带回，去掉值为 null 的键。
	if info, ok := RoundTripSyncInfo(base["sync_item_info"]); ok {
		changes["sync_item_info"] = info
	}
	for k := range changes {
		out.Changed = append(out.Changed, k)
	}
	sort.Strings(out.Changed)
	// 拼：原来的先后，去掉要去掉的，改的换成新值；原来没有的接在后面（按字典序）；末尾 is_check_apply。
	var b bytes.Buffer
	b.WriteByte('{')
	first := true
	put := func(k string, v []byte) {
		if !first {
			b.WriteByte(',')
		}
		first = false
		key, _ := json.Marshal(k)
		b.Write(key)
		b.WriteByte(':')
		b.Write(v)
	}
	done := map[string]bool{}
	for _, k := range keys {
		if drop[k] || done[k] {
			continue
		}
		done[k] = true
		if v, ok := changes[k]; ok {
			enc, err := encodeBody(v)
			if err != nil {
				return nil, err
			}
			put(k, enc)
			continue
		}
		put(k, base[k])
	}
	for _, k := range out.Changed {
		if !done[k] {
			enc, err := encodeBody(changes[k])
			if err != nil {
				return nil, err
			}
			put(k, enc)
		}
	}
	put("is_check_apply", []byte(strconv.FormatBool(in.checkApply)))
	b.WriteByte('}')
	out.Body = b.Bytes()
	all := map[string]any{}
	for k, v := range changes {
		all[k] = v
	}
	out.Unverified = append(in.unverified(all, true), in.dlcUnverified(all, keptDLC)...)
	out.Drifted = driftOf(in.snapshot, in.base, changes)
	return out, nil
}

// mergeDiscount 是更新时的 discount：资料里的每一段补上 is_activity_discount: 0，最新详情里平台活动的折扣（is_activity_discount
// 不为 0 的段）原样接在后面（store.go 的 2.4 备忘）。
func mergeDiscount(f Form, latest json.RawMessage) []any {
	out := []any{}
	own, _ := f.discounts()
	for _, d := range own {
		out = append(out, map[string]any{"begin_at": d.BeginAt, "end_at": d.EndAt, "discount": d.Discount, "vip_discount": d.VipDiscount,
			"is_activity_discount": 0})
	}
	var list []map[string]json.RawMessage
	if json.Unmarshal(latest, &list) == nil {
		for _, e := range list {
			if n, ok := looseInt(e["is_activity_discount"]); ok && n != 0 {
				out = append(out, e)
			}
		}
	}
	return out
}

// driftOf 是审批之后网易那边又变了的键：快照（资料的写法）和最新详情取出来的资料逐个比（prefillKeys 里的）。
func driftOf(snapshot Form, latest json.RawMessage, changes map[string]any) []DriftKey {
	snap, err := extractBase(latest, "pe")
	if err != nil {
		return nil
	}
	out := []DriftKey{}
	for _, k := range prefillKeys {
		if pcKey(k) {
			continue
		}
		a, b := snapshot[k], snap.form[k]
		if sameValue(a, b) {
			continue
		}
		_, overwritten := changes[k]
		out = append(out, DriftKey{Key: k, Snapshot: jsonOrNull(a), Latest: jsonOrNull(b), Overwritten: overwritten})
	}
	return out
}

func jsonOrNull(raw json.RawMessage) json.RawMessage {
	if len(bytes.TrimSpace(raw)) == 0 {
		return json.RawMessage("null")
	}
	return raw
}

// unverified 是正文里用到的、没有实证的写法（m 是新建的正文或更新改的键）。
func (in *bodyInput) unverified(m map[string]any, update bool) []Unverified {
	out := []Unverified{}
	add := func(u Unverified) { out = append(out, u) }
	// 新建的钻石定价、模组标签、视频、授权证明、详情插图真机核实过（2026-12-10 测试提交，见 store.go），不再列；更新时这几样
	// 换了的同样的写法没试过，照旧列出。
	const newVerified = "新建时同样的写法真机核实过（2026-12-10 测试提交：建成后读回来对得上）；更新时没试过"
	if !update {
		return out
	}
	if t, ok := m["tags"].([]Tag); ok && len(t) > 0 {
		add(Unverified{Key: "tags", How: "模组标签 [{name, source}]：网易现状里原有的照旧，默认标签表里的 source 1，别的 0",
			Basis: newVerified + "（读回来 source 都是 0）",
			Check: "更新成功后读详情的 tags：名字、个数对上"})
	}
	if v, ok := m["video_info_list"].([]any); ok && len(v) > 0 {
		add(Unverified{Key: "video_info_list", How: "换视频：第一项换成 {cover: 封面的回执, size: 视频回执里的 fsize, url: 视频的回执}，别的项照最新详情原样带回",
			Basis: newVerified,
			Check: "更新成功后读详情：video_info_list[0] 的 url、cover 是新的地址，size 等于文件大小；网页上能播"})
	}
	if _, ok := m["corp_proof_image"]; ok {
		add(Unverified{Key: "corp_proof_image", How: "授权证明：回执里的地址（字符串；传到公开主机，image、secure=false）",
			Basis: newVerified + "（发回执对象被拒：corp_proof_image：URL格式错误）",
			Check: "更新成功后读详情看 corp_proof_image 是不是新的地址"})
	}
	if len(in.byRole(RoleDetailImage)) > 0 {
		if _, ok := m["info"]; ok {
			add(Unverified{Key: "info", How: `详情插图先传到公开主机（image、secure=false），<img src> 换成回执里的 url，不带 data-fp-body / data-fp-sign`,
				Basis: newVerified,
				Check: "更新成功后读详情 info 里 img 的地址还在、网页上显示得出来"})
		}
	}
	if _, ok := m["channel"]; ok {
		add(Unverified{Key: "channel", How: "换宣传图：该图位那一项换成 {channel_id, channel_url: 回执, version: 配置里的版本}，别的图位照最新详情原样带回（地址字符串）",
			Basis: "新建时 W1 核实过回执写法；更新时换图没核实（W1 只换过包、改过详情）；MCDevManager WorkUpdateDTOs.kt L388-407 没换的发地址",
			Check: "读详情：换的图位地址变了、别的没变"})
	}
	if _, ok := m["sync_item_info"]; ok {
		add(Unverified{Key: "sync_item_info", How: "网易上已同步、这次没改电脑版：最新详情里的原样带回，去掉值为 null 的键",
			Basis: "只读核实过形状（neprobe 0.8.2 --works-sync）；没写过",
			Check: "更新成功后读详情：sync_pc_flag 仍是 true、sync_item_info 没变；被拒时看 errors 里的 sync_item_info"})
	}
	return out
}

// RoundTripDrop 是整份往返更新从最新详情 base 里去掉的键：只读的（netease.ItemReadOnlyKeys）、is_check_apply、值为空的
// pri_effect_type / sub_effect_type（netease.ItemUpdateDropIfEmpty）。2.4 的更新另外去掉 dlc_info 这类要重拼的键
// （updateDropKeys）。和作品操作"挂到主包"共用（r12 L4）。
func RoundTripDrop(base map[string]json.RawMessage) map[string]bool {
	drop := map[string]bool{"is_check_apply": true}
	for _, k := range updateReadOnlyKeys {
		drop[k] = true
	}
	for _, k := range updateDropIfEmpty {
		if v, ok := base[k]; ok && emptyJSON(v) {
			drop[k] = true
		}
	}
	return drop
}

// RoundTripSyncInfo 是 sync_item_info 原样带回的写法：去掉值为 null 的键（照原来的先后）。没有、为空、认不出、去掉之后和原文
// 一样时 ok 为假（照原文带回）。
func RoundTripSyncInfo(raw json.RawMessage) (json.RawMessage, bool) {
	if len(raw) == 0 || emptyJSON(raw) {
		return nil, false
	}
	ks, vals, err := orderedObject(raw)
	if err != nil {
		return nil, false
	}
	var b bytes.Buffer
	b.WriteByte('{')
	first := true
	for _, k := range ks {
		if string(bytes.TrimSpace(vals[k])) == "null" {
			continue
		}
		if !first {
			b.WriteByte(',')
		}
		first = false
		key, _ := json.Marshal(k)
		b.Write(key)
		b.WriteByte(':')
		b.Write(vals[k])
	}
	b.WriteByte('}')
	if b.String() == string(raw) {
		return nil, false
	}
	return json.RawMessage(b.Bytes()), true
}
