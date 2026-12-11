package main

import (
	"archive/zip"
	"bytes"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"strconv"
	"strings"
	"time"

	"arris/internal/bjtime"
	"arris/internal/netease"
)

// ───── 写探测用的测试数据：图、压缩包、新建的正文、更新时去掉的只读键 ─────

const (
	writeInfoBase    = "<p>这是开发方的接口测试，不会上架。</p>"
	writeReviewNote  = "接口测试，稍后撤回"
	writePackName    = "arris-probe-pack.zip"
	writeW0ZipName   = "arris-probe-w0.zip"
	writeW0ImageName = "arris-probe-16.png"
)

// testFile 是工具自己生成的一个测试文件。
type testFile struct {
	name, contentType, fileType string
	secure                      bool
	data                        []byte
	what                        string // 报告里的说法
}

// solidPNG 是一张 w×h 的纯色 PNG（灰蓝色，一眼看得出不是作品图）。
func solidPNG(w, h int) []byte {
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	c := color.NRGBA{R: 0x5b, G: 0x6b, B: 0x8c, A: 0xff}
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetNRGBA(x, y, c)
		}
	}
	var buf bytes.Buffer
	_ = png.Encode(&buf, img)
	return buf.Bytes()
}

// zipOf 把几个文件打成 zip（固定的修改时间，同样的内容得到同样的字节）。
func zipOf(files [][2]string) []byte {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, f := range files {
		w, err := zw.CreateHeader(&zip.FileHeader{Name: f[0], Method: zip.Deflate, Modified: time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC)})
		if err == nil {
			_, _ = w.Write([]byte(f[1]))
		}
	}
	_ = zw.Close()
	return buf.Bytes()
}

// w0Zip 是 W0 传的几 KB 的 zip：一个说明这是测试的文本文件。
func w0Zip() []byte {
	text := "Arris 开发方的接口测试文件（W0：只传文件服务器，不属于任何作品）。\r\n" + strings.Repeat("arris probe test file. ", 120)
	return zipOf([][2]string{{"README-arris-probe.txt", text}})
}

// newUUID 是一个随机的 UUID v4。
func newUUID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:])
}

// behaviorPack 是一个最小的行为包 zip：ArrisProbe_BP/manifest.json（format_version 2、一个 data 模块）和一个说明文件。
// header、module 的 uuid 存在状态里，换包时同一个包把版本号加 1。
func behaviorPack(headerUUID, moduleUUID string, patch int) []byte {
	manifest := fmt.Sprintf(`{
  "format_version": 2,
  "header": {
    "name": "Arris 接口测试",
    "description": "开发方的接口测试，不会上架",
    "uuid": %q,
    "version": [1, 0, %d],
    "min_engine_version": [1, 18, 0]
  },
  "modules": [
    {"type": "data", "uuid": %q, "version": [1, 0, %d]}
  ]
}
`, headerUUID, patch, moduleUUID, patch)
	return zipOf([][2]string{{"ArrisProbe_BP/manifest.json", manifest},
		{"ArrisProbe_BP/README.txt", "Arris 开发方的接口测试行为包，不会上架。\r\n"}})
}

// writeTestName 是测试作品的名字："接口测试 请忽略 MMDD"（北京日期）。
func writeTestName(now time.Time) string {
	return "接口测试 请忽略 " + bjtime.Of(now).Start().Format("0102")
}

// writeTestNameFor 是角色 role 那件测试作品的名字：main 同 writeTestName，测试主包"接口测试主包 请忽略 MMDD"，第二件测试副包
// "接口测试副包二 请忽略 MMDD"。
func writeTestNameFor(role string, now time.Time) string {
	day := bjtime.Of(now).Start().Format("0102")
	switch role {
	case roleMaster:
		return "接口测试主包 请忽略 " + day
	case roleSlave2:
		return "接口测试副包二 请忽略 " + day
	}
	return writeTestName(now)
}

// defaultDropKeys 是更新时另外默认去掉的键（不是只读元数据，但原样发回过不了网易的校验）：
//   - dlc_info：2026-12-09 真机，详情读回来的 dlc_info.master、dlc_info.slave_list 是 null，原样发回被拒（HTTP 200、
//     status "params error"、errors {"dlc_info": {"master": ["Field may not be null."], "slave_list": [...]}}），作品没被改动。
var defaultDropKeys = netease.ItemUpdateDropKeys

// writeInfoUpdated、writeInfoBad 是 update-info、bad-request 写的详情；writeInfoKeep、writeInfoDrop 是 dlc-keep 两种写法改的那一句。
const (
	writeInfoUpdated = writeInfoBase + "<p>接口测试：只改了这一句。</p>"
	writeInfoBad     = writeInfoBase + "<p><b>接口测试：故意带 b 标签</b></p>"
	writeInfoKeep    = writeInfoBase + "<p>接口测试：副包改一句（dlc_info 原样带回）。</p>"
	writeInfoDrop    = writeInfoBase + "<p>接口测试：副包改一句（不带 dlc_info）。</p>"
)

// ownTexts 是工具自己写进网易的测试文字：网易的回复里出现它们（详情读回来的 info、作品名……）不是敏感内容，复查时放行。
func ownTexts(st *writeState) []string {
	out := []string{writeInfoBase, writeInfoUpdated, writeInfoBad, writeInfoKeep, writeInfoDrop, writeReviewNote, writePackName}
	for _, role := range workRoles {
		if w := st.work(role, false); w != nil && w.TestName != "" {
			out = append(out, w.TestName, w.TestName+"付费备注")
		}
	}
	return out
}

// readOnlyKeys 是更新时从详情里去掉的只读元数据（netease.ItemReadOnlyKeys，平台的发送用同一份）；别的键（含不认识的）原样发回。
var readOnlyKeys = netease.ItemReadOnlyKeys

// createChoice 是新建正文里从 mc_consts 现读现选的几样；dry-run 和报告的正文示例里是占位的文字。
type createChoice struct {
	subType, modSecondType, modVersion, labels any
	channels                                   []channelChoice
}

type channelChoice struct {
	id      int
	version any
}

// leanCreateBody 是"精简"的新建正文：只带业务上有意义的键（mcdev_income 的做法）。免费作品：price 0、price_rank −4（参考实现
// 的值，没核实）、不带 discount（折扣只有钻石二档以上能设，见 internal/submissions 的 discount.go）；原创，不带授权证明。
func leanCreateBody(name string, ch createChoice, pack any, images map[int]any) map[string]any {
	channels := []any{}
	for _, c := range ch.channels {
		channels = append(channels, map[string]any{"channel_id": c.id, "channel_url": images[c.id], "version": c.version})
	}
	return map[string]any{
		"item_id": "", "item_name": name, "info": writeInfoBase,
		"pri_type": 2, "sub_type": ch.subType, "mod_second_type": ch.modSecondType, "mod_version": ch.modVersion, "mc_version": []any{},
		"label_type_list": ch.labels, "tags": []any{},
		"price_type": "free", "price": 0, "price_rank": -4,
		"is_original": true, "update_summary": "", "charge_type": "worlds", "charge_desc": name + "付费备注",
		"res":             []any{map[string]any{"res_url": pack, "res_name": writePackName, "mc_version": []any{}, "add_version": true}},
		"channel":         channels,
		"video_info_list": []any{},
		"is_check_apply":  false,
	}
}

// fullCreateDefaults 是"照网页示例的全量默认值"（MCDevManager 的 WorkCreateDTO 照网页新建示例发的那一大串）：
// --body full 时并进精简正文（精简正文里有的键以精简的为准）。
func fullCreateDefaults() map[string]any {
	empty := func() []any { return []any{} }
	m := map[string]any{
		"online_platform": empty(), "rarity": 0, "multi_tags": "", "mod_id": 0, "trial_duration": 0, "ios_price": 0, "ios_price_type": "",
		"ios_jelly_id": "", "android_price": 0, "android_price_type": "", "adv_obtain_num": 0, "pe_game_introduction": "", "game_host": "",
		"pure": false, "java_version": "", "activity_desc": "", "claim_item_enabled": false, "dyeing_relation": map[string]any{},
		"subject_id": nil, "is_ea": 0, "achievement_enabled": 0, "achievement_configs": empty(), "achievement_background_url": "",
		"season_begin": 0, "lottery_id": 0, "exchange_currency": 0, "exchange_currency_type": "ordinary", "decompose_currency": 0,
		"decompose_currency_type": "ordinary", "persona_mtypeid": 0, "persona_stypeid": 0, "dyeing": "", "weak_offline_reason": "",
		"running_status": "normal", "white_list": empty(), "silent_white_list": empty(), "joint_activity_detail": map[string]any{},
		"joint_activity_name": "", "joint_activity_tag": empty(), "collection_id": 0, "collection_name": "", "pe_is_add_play_plan": false,
		"vanity_number": "", "normal_number": "", "remove_domain_server_reason": "", "tags": empty(), "guide_list": empty(),
		"brief": "", "tag": empty(), "sync_pc_flag": false, "is_domain_server_item": 0, "prerequisite_item_ids": empty(),
		"prerequisite_items": empty(), "pre_review_video": "{}", "item_version": "0.1",
	}
	for _, k := range []string{"pe_item_id", "pe_emotes_id", "pe_mc_item_id", "pe_home_cash", "pe_frame_id", "pe_furniture_id",
		"pe_six_month_vip_id", "pe_passport_ten_id", "pe_user_background_id", "pe_activity_coupon", "pe_chat_bubble_id",
		"pe_one_month_vip_id", "pe_lottery_chance"} {
		m[k] = empty()
	}
	for _, k := range []string{"is_sync", "vip_only", "is_season_mod", "activity_only", "is_spigot", "is_lottery_reward", "is_persona",
		"is_recommend", "need_method_uuid", "need_behaviour_uuid", "dyeing_origin", "is_vip_benefit", "is_test_server", "is_access_by_uid",
		"is_can_comment", "weak_offline", "is_quick_upload", "is_joint_activity", "is_official_item", "main_city", "lobby_commercialize"} {
		m[k] = false
	}
	return m
}

// ───── JSON 原文的形状（报告用：不写值）─────

// jsonKind 是一个 JSON 值的类型的中文说法。
func jsonKind(raw json.RawMessage) string { return jsonType(raw) }

// objectShape 是一个 JSON 对象原文的键（原来的先后）和各键的类型；不是对象时说是什么。
func objectShape(text string) string {
	raw := json.RawMessage(text)
	if jsonType(raw) != "对象" {
		return "不是 JSON 对象（" + jsonKind(raw) + "）"
	}
	dec := json.NewDecoder(strings.NewReader(text))
	_, _ = dec.Token()
	var parts []string
	for dec.More() {
		t, err := dec.Token()
		if err != nil {
			break
		}
		k, _ := t.(string)
		var v json.RawMessage
		if dec.Decode(&v) != nil {
			break
		}
		parts = append(parts, k+"（"+jsonKind(v)+"）")
	}
	return "键 " + strconv.Itoa(len(parts)) + " 个：" + strings.Join(parts, "、")
}

// separators 数 JSON 原文里（字符串外面）冒号、逗号后面跟不跟空格。
func separators(text string) (colonSpace, colonTight, commaSpace, commaTight int, other bool) {
	in, esc := false, false
	for i := 0; i < len(text); i++ {
		ch := text[i]
		switch {
		case in:
			switch {
			case esc:
				esc = false
			case ch == '\\':
				esc = true
			case ch == '"':
				in = false
			}
		case ch == '"':
			in = true
		case ch == ':' || ch == ',':
			space := i+1 < len(text) && text[i+1] == ' '
			switch {
			case ch == ':' && space:
				colonSpace++
			case ch == ':':
				colonTight++
			case space:
				commaSpace++
			default:
				commaTight++
			}
		case ch == '\n' || ch == '\t' || ch == '\r':
			other = true
		}
	}
	return
}

// separatorText 是分隔符写法的一句话：`": "` 还是 `":"`、`", "` 还是 `","`。
func separatorText(text string) string {
	cs, ct, ms, mt, other := separators(text)
	s := fmt.Sprintf(`冒号后有空格 %d 处、没有 %d 处；逗号后有空格 %d 处、没有 %d 处`, cs, ct, ms, mt)
	switch {
	case cs > 0 && ct == 0 && ms > 0 && mt == 0:
		s += `（像 Python json.dumps 的默认写法 ": "、", "）`
	case cs == 0 && ms == 0:
		s += `（紧凑写法 ":"、","）`
	default:
		s += "（两种混着）"
	}
	if other {
		s += "；有换行或制表符"
	}
	return s
}

// respaced 是 body 的另一种写法（body-rewrite 用）：原来带空格的去掉所有字符串外的空白（紧凑），原来紧凑的在冒号、逗号后面
// 各加一个空格（Python 默认写法）。字符串、数字原样，不重新编码。
func respaced(text string) string {
	var compact bytes.Buffer
	if json.Compact(&compact, []byte(text)) == nil && compact.String() != text {
		return compact.String()
	}
	var b strings.Builder
	in, esc := false, false
	for i := 0; i < len(text); i++ {
		ch := text[i]
		b.WriteByte(ch)
		switch {
		case in:
			switch {
			case esc:
				esc = false
			case ch == '\\':
				esc = true
			case ch == '"':
				in = false
			}
		case ch == '"':
			in = true
		case ch == ':' || ch == ',':
			b.WriteByte(' ')
		}
	}
	return b.String()
}

// topKeys 是一个 JSON 对象的顶层键（原来的先后）；不是对象时为空。
func topKeys(raw []byte) []string {
	dec := json.NewDecoder(bytes.NewReader(raw))
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return nil
	}
	var keys []string
	for dec.More() {
		t, err := dec.Token()
		if err != nil {
			return keys
		}
		k, _ := t.(string)
		keys = append(keys, k)
		var skip json.RawMessage
		if dec.Decode(&skip) != nil {
			return keys
		}
	}
	return keys
}

// emptyKeys 是一个 JSON 对象里值为空的顶层键，按种类（null、空串、空数组、空对象）分开，各自照原来的先后。
func emptyKeys(raw []byte) [][2]string {
	dec := json.NewDecoder(bytes.NewReader(raw))
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return nil
	}
	groups := map[string][]string{}
	for dec.More() {
		t, err := dec.Token()
		if err != nil {
			break
		}
		k, _ := t.(string)
		var v json.RawMessage
		if dec.Decode(&v) != nil {
			break
		}
		switch string(bytes.TrimSpace(v)) {
		case "null":
			groups["null"] = append(groups["null"], k)
		case `""`:
			groups["空串"] = append(groups["空串"], k)
		}
		if t := jsonType(v); t == "数组" || t == "对象" {
			var list []json.RawMessage
			var obj map[string]json.RawMessage
			if t == "数组" && json.Unmarshal(v, &list) == nil && len(list) == 0 {
				groups["空数组"] = append(groups["空数组"], k)
			}
			if t == "对象" && json.Unmarshal(v, &obj) == nil && len(obj) == 0 {
				groups["空对象"] = append(groups["空对象"], k)
			}
		}
	}
	var out [][2]string
	for _, name := range []string{"null", "空串", "空数组", "空对象"} {
		if len(groups[name]) > 0 {
			out = append(out, [2]string{name, strings.Join(groups[name], "、")})
		}
	}
	return out
}
