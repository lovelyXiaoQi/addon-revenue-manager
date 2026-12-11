package arrismcp

import (
	"encoding/json"
	"regexp"
	"strings"
	"testing"

	"arris/internal/client"
	"arris/internal/localpack"
)

// r17（评 71719f5）的复现改成断言：MCP 交给 AI 的 send 里，作品编号不管在哪——item_id 类的键、平台的说明 reason、网易的说法
// netease_msg、netease_errors 的键与文案、写成 JSON 数字的——都只留后 4 位；send_summary（SendLines）的"原因""网易的说法"
// "网易指出的字段"几行同样。别的键与值原样。
func TestMaskLeaks(t *testing.T) {
	const id = "4699000000000077777"
	raw := `{"item_id":"` + id + `","reason":"这个账号名下提交 3 有一次结果不明的新建没了结（记录 1），作品列表里的 ` + id +
		`（齿轮工坊）认不出是不是它建成的","error_code":"uncertain_create_unresolved","netease_msg":"作品 ` + id + ` 不存在",` +
		`"netease_errors":{"slave_list":{"0":["` + id + ` 不存在"]},"` + id + `":["x"]},"check":{"found":[{"item_id":"` + id + `","name":"x","match_reason":"m"}],` +
		`"uncertain_create":{"id":1}},"extra_number":` + id + `,"files_total":11,"short":"12345678901234"}`
	masked := string(maskWorkIDs(json.RawMessage(raw)))
	if strings.Contains(masked, id) || long19.MatchString(masked) {
		t.Fatalf("打码后还有整串编号：%s", masked)
	}
	for _, want := range []string{`"item_id":"…7777"`, `作品列表里的 …7777（齿轮工坊）`, `"netease_msg":"作品 …7777 不存在"`, `"…7777 不存在"`,
		`"…7777":["x"]`, `"extra_number":"…7777"`, `"files_total":11`, `"short":"12345678901234"`, `"uncertain_create":{"id":1}`} {
		if !strings.Contains(masked, want) {
			t.Errorf("打码后没有 %s：%s", want, masked)
		}
	}
	sub := client.Submission{State: "failed", Send: json.RawMessage(raw)}
	lines := localpack.SendLines(&sub)
	joined := strings.Join(lines, "\n")
	if strings.Contains(joined, id) || !strings.Contains(joined, "作品列表里的 …7777") || !strings.Contains(joined, "网易的说法：作品 …7777 不存在") ||
		!strings.Contains(joined, "网易指出的字段：…7777、slave_list") {
		t.Fatalf("send_summary：\n%s", joined)
	}
	if localpack.MaskItemID("…7777") != "…7777" || localpack.MaskLongNumbers("…7777") != "…7777" {
		t.Fatal("已经是后 4 位的不变")
	}
}

// idHeavySubmission 是一份到处带着作品编号的提交：顶层 item_id、审批意见、blocker 的说明、网易现状的出错说明、send 里；form 的
// dlc_master、prerequisite_item_ids 是要原样写回的整串（例外）。
const (
	formMaster  = "4699000000000088888"
	formPrereq  = "4699000000000099999"
	heavyItemID = "4699000000000011111"
)

var idHeavySubmission = `{"id":40,"kind":"update","state":"draft","item_id":"` + heavyItemID + `","title":"齿轮工坊","revision":6,"files":[],
	"blockers":["dlc_master"],"blocker_details":{"dlc_master":"主包 ` + heavyItemID + ` 不在可选的主包里"},"can":{"edit":true,"withdraw":true},
	"review_note":"和 ` + heavyItemID + ` 重了","base":{"status":"failed","error":"读 ` + heavyItemID + ` 失败"},
	"form":{"dlc_type":"slave","dlc_master":"` + formMaster + `","prerequisite_item_ids":["` + formPrereq + `"]},
	"send":{"item_id":"` + heavyItemID + `","reason":"` + heavyItemID + ` 结果不明"}}`

// 作品编号的打码在拼提交摘要的公共函数里：所有回提交摘要的工具（建草稿、改资料、重读现状、撤回、提交审批 / 撤销的确认摘要、查提交、
// 我的提交）的回答里都没有 15 位以上的数字串——form 里要原样写回的 dlc_master、prerequisite_item_ids 除外。
func TestEveryToolMasksWorkIDs(t *testing.T) {
	h := newHarness(t)
	cs := h.connect(versions[0], nil)
	createArgs := map[string]any{"account": "账号 1", "platform": "pe", "kind": "new", "confirmed_by_user": true,
		"fingerprint": fingerprint("账号 1", "pe", "new", "")}
	for _, tc := range []struct {
		tool string
		args map[string]any
	}{
		{"create_draft", createArgs},
		{"set_fields", map[string]any{"submission_id": 40, "fields": map[string]string{"item_name": "齿轮工坊"}}},
		{"refresh_base", map[string]any{"submission_id": 40}},
		{"withdraw", map[string]any{"submission_id": 40, "revision": 6}},
		{"submit_for_approval", map[string]any{"submission_id": 40, "confirmed_by_user": false}},
		{"cancel_submission", map[string]any{"submission_id": 40, "confirmed_by_user": false}},
		{"check_submission", map[string]any{"submission_id": 40}},
		{"list_submissions", map[string]any{}},
	} {
		res, text := call(t, cs, tc.tool, tc.args)
		if res.IsError {
			t.Fatalf("%s：%s", tc.tool, text)
		}
		if tc.tool != "list_submissions" && !strings.Contains(text, `"item_id":"…1111"`) {
			t.Errorf("%s 的回答里没有打码后的编号：%s", tc.tool, text)
		}
		rest := strings.NewReplacer(formMaster, "", formPrereq, "").Replace(text)
		if m := longNumber.FindString(rest); m != "" {
			t.Errorf("%s 的回答里有整串编号 %s：%s", tc.tool, m, text)
		}
		if tc.tool != "list_submissions" && (!strings.Contains(text, formMaster) || !strings.Contains(text, formPrereq)) {
			t.Errorf("%s：form 里要原样写回的编号该是整串：%s", tc.tool, text)
		}
	}
}

// longNumber 是 15 位以上的连续数字。
var longNumber = regexp.MustCompile(`[0-9]{15,}`)
