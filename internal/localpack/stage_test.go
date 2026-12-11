package localpack

import (
	"encoding/json"
	"strings"
	"testing"

	"arris/internal/client"
)

// 模组标签超过上限在本地就提示：清单（scan 时还没连平台，按 3）、带着选项（按 tag_limit）；没超、不是数组的不提示。
func TestTagWarning(t *testing.T) {
	five := json.RawMessage(`[{"name":"a"},{"name":"b"},{"name":"c"},{"name":"d"},{"name":"e"}]`)
	if w := TagWarning(five, nil); !strings.Contains(w, "有 5 个，最多 3 个") || !strings.Contains(w, "问用户留哪 3 个") {
		t.Fatal(w)
	}
	if w := TagWarning(five, &client.FormOptions{TagLimit: 5}); w != "" {
		t.Fatal(w)
	}
	if TagWarning(json.RawMessage(`"x"`), nil) != "" || TagWarning(nil, nil) != "" {
		t.Fatal("不是数组的不提示")
	}
	// scan：清单里的 tags 超了，没连平台（没有选项）也列成要问的项。
	qs := Questions(nil, map[string]json.RawMessage{"tags": five}, nil, nil, "new")
	found := false
	for _, q := range qs {
		if q.Key == "tags" && q.Required && strings.Contains(q.Reason, "最多 3 个") {
			found = true
		}
	}
	if !found {
		t.Fatalf("%+v", qs)
	}
	// 问副包时说清楚：平台只记下来，建成后由有权限的人挂；主包必须已上架。
	cfg := &client.FormConfig{Options: &client.FormOptions{Supported: true}}
	for _, q := range Questions(cfg, map[string]json.RawMessage{"dlc_type": json.RawMessage(`"slave"`)}, nil, nil, "new") {
		if q.Key == "dlc_type" && !strings.Contains(q.Limit, "平台只记下来") || q.Key == "dlc_master" && !strings.Contains(q.Limit, "建成后") {
			t.Fatalf("%+v", q)
		}
		if q.Key == "tags" && !strings.Contains(q.Limit, "最多 3 个") {
			t.Fatalf("%+v", q)
		}
	}
}

// 下一步：撤回的说法以平台的 can.withdraw 为准；不认识的状态照原样写、不编下一步。
func TestNextStepFollowsCan(t *testing.T) {
	failed := &client.Submission{State: "failed", Send: json.RawMessage(`{"result":"rejected"}`)}
	if s := NextStep(failed); strings.Contains(s, "撤回") {
		t.Fatal(s)
	}
	failed.Can = map[string]bool{"withdraw": true}
	if s := NextStep(failed); !strings.Contains(s, "撤回到草稿") {
		t.Fatal(s)
	}
	odd := &client.Submission{State: "something_new"}
	if StateText(odd) != "something_new" || NextStep(odd) != "" || SendLines(odd) != nil {
		t.Fatal("不认识的状态")
	}
	if MaskItemID("4692000000000003860") != "…3860" || MaskItemID("123") != "123" {
		t.Fatal("作品编号只留后 4 位")
	}
}
