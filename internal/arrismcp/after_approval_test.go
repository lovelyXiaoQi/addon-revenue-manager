package arrismcp

import (
	"context"
	"regexp"
	"strings"
	"testing"
)

// long19 是 19 位的数字（网易作品编号的长度）。
var long19 = regexp.MustCompile(`[0-9]{19}`)

// sentSubmission 是已传到网易、主包没挂的提交（send 的形状同 internal/submissions 的 SendView）。
const sentSubmission = `{"id":24,"kind":"new","state":"sent","title":"齿轮工坊","revision":8,"files":[],"blockers":[],"can":{},
	"send":{"files_total":11,"files_done":11,"result":"ok","item_id":"4692000000000003860","item_status":"init","dlc_not_sent":true,
		"check":{"kind":"new","outcome":"matched","found":[{"item_id":"4692000000000003860","name":"齿轮工坊","match":"same"},
			{"item_id":"4692000000000001111","name":"别的","match":"unknown"}],
			"uncertain_create":{"id":3,"item_name":"齿轮工坊","matched_item_id":"4692000000000002222"}},"listing_id":5}}`

// updateSubmission 是更新类的提交（顶层的 item_id 是那件作品的编号）。
const updateSubmission = `{"id":30,"kind":"update","state":"approved","item_id":"4620000000000001375","title":"核心前置库","revision":3,"files":[],"blockers":[],"can":{}}`

// 审批之后：check_submission 给状态的人话、发往网易的几行（作品编号只留后 4 位）、下一步是谁的事、send 原文，不列要问的项；
// list_submissions 每项有人话和下一步；set_fields 的模组标签超过上限给 warnings；工具描述与 instructions 写明发往网易、挂到主包、
// 提审、上架、删除不在能力之内。
func TestAfterApproval(t *testing.T) {
	h := newHarness(t)
	cs := h.connect(versions[0], nil)
	_, text := call(t, cs, "check_submission", map[string]any{"submission_id": 24})
	for _, want := range []string{`"state_text":"已传到网易"`, `"next_step":"等有权限的人在网页上先挂到主包、再提审"`, `网易作品：…3860（init）`,
		`主包未挂：由有权限的人在作品操作里挂`, `"send":{`, `"questions":[]`} {
		if !strings.Contains(text, want) {
			t.Errorf("check_submission 里没有 %s：%s", want, text)
		}
	}
	// 网易作品编号只留后 4 位：send 原文里的 item_id、check.found[].item_id、matched_item_id 都打码，别的键原样。
	for _, want := range []string{`"item_id":"…3860"`, `"item_id":"…1111"`, `"matched_item_id":"…2222"`, `"listing_id":5`, `"match":"same"`} {
		if !strings.Contains(text, want) {
			t.Errorf("check_submission 的 send 里没有 %s：%s", want, text)
		}
	}
	if long19.MatchString(text) {
		t.Fatalf("check_submission 给出了完整的作品编号：%s", text)
	}
	_, text = call(t, cs, "list_submissions", map[string]any{})
	if !strings.Contains(text, `"state_text":"已传到网易"`) || !strings.Contains(text, `"next_step"`) || strings.Contains(text, `"send_summary"`) ||
		!strings.Contains(text, `"item_id":"…1375"`) || long19.MatchString(text) {
		t.Fatalf("list_submissions：%s", text)
	}
	if maskWorkIDs([]byte(`{"item_id":`)) != nil || maskWorkIDs(nil) != nil {
		t.Fatal("认不出的 send 不给原文")
	}
	_, text = call(t, cs, "set_fields", map[string]any{"submission_id": 29,
		"fields": map[string]string{"tags": `[{"name":"a"},{"name":"b"},{"name":"c"},{"name":"d"}]`}})
	if !strings.Contains(text, `"warnings":["模组标签有 4 个，最多 3 个`) {
		t.Fatalf("set_fields：%s", text)
	}
	list, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	desc := map[string]string{}
	for _, tl := range list.Tools {
		desc[tl.Name] = tl.Description
	}
	for _, name := range []string{"check_submission", "list_submissions"} {
		if !strings.Contains(desc[name], "发往网易、挂到主包、提审、上架、删除") || !strings.Contains(desc[name], "不要建议用户把令牌用于这些") {
			t.Errorf("%s 的描述：%s", name, desc[name])
		}
	}
	if !strings.Contains(desc["set_fields"], "tag_limit") || !strings.Contains(desc["set_fields"], "平台只记下来") || !strings.Contains(desc["set_fields"], "主包必须已上架") {
		t.Errorf("set_fields 的描述：%s", desc["set_fields"])
	}
	if !strings.Contains(desc["check_submission"], "send_summary") || !strings.Contains(desc["check_submission"], "next_step") {
		t.Errorf("check_submission 的描述：%s", desc["check_submission"])
	}
	ir := cs.InitializeResult()
	for _, want := range []string{"审批之后", "不向用户要动态验证码", "不建议绕过审批", "也不建议用户把令牌用于这些"} {
		if ir == nil || !strings.Contains(ir.Instructions, want) {
			t.Errorf("instructions 里没有 %q", want)
		}
	}
}
