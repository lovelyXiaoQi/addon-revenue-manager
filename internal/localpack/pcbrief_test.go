package localpack

import (
	"encoding/json"
	"strings"
	"testing"

	"arris/internal/client"
)

// 评审 r9 L5：pc_brief 认 @文件（按纯文本读，\r\n、\r 规整成 \n，去掉首尾空白）；纯文本键（更新纪要、审核备注、电脑版简介）
// 直接写的值也规整换行、一律当文字；文件读不到就报错，不会把文件名当简介存进去。
func TestBuildFormPCBriefFromFile(t *testing.T) {
	dir := tree(t, map[string][]byte{"简介-电脑版.txt": []byte("\r\n  第一行\r\n第二行\r第三行  \r\n")})
	sub := &client.Submission{}
	form, err := buildForm(sub, SetParams{Dir: dir, Fields: map[string]string{
		"pc_brief": "@简介-电脑版.txt", "update_summary": "修了\r\n", "review_note": "看\r这里", "item_name": "123"}})
	if err != nil {
		t.Fatal(err)
	}
	str := func(k string) string {
		var s string
		if json.Unmarshal(form[k], &s) != nil {
			t.Fatalf("%s 不是文字：%s", k, form[k])
		}
		return s
	}
	if str("pc_brief") != "第一行\n第二行\n第三行" || str("update_summary") != "修了\n" || str("review_note") != "看\n这里" || str("item_name") != "123" {
		t.Fatalf("%q %q %q %q", str("pc_brief"), str("update_summary"), str("review_note"), str("item_name"))
	}
	if form, err = buildForm(sub, SetParams{Dir: dir, Fields: map[string]string{"pc_brief": "null", "update_summary": "123"}}); err != nil ||
		string(form["pc_brief"]) != "null" || string(form["update_summary"]) != `"123"` {
		t.Fatalf("%s %s %v", form["pc_brief"], form["update_summary"], err)
	}
	if _, err := buildForm(sub, SetParams{Dir: dir, Fields: map[string]string{"pc_brief": "@没有这个.txt"}}); err == nil {
		t.Fatal("读不到的文件应报错")
	}
}

// scan 找到的电脑版简介、介绍文件当"要问的项"的现有值（写成 @路径）；清单里写了的照清单；有问题的文件不算。
func TestFolderDefaults(t *testing.T) {
	qs := []Question{{Key: "pc_brief"}, {Key: "pc_info", Current: json.RawMessage(`"@清单里的.md"`)}, {Key: "info"}}
	folderDefaults(qs, []ScanFile{{Path: "简介-电脑版.txt", Role: RolePCBrief}, {Path: "介绍-电脑版.md", Role: RolePCIntro},
		{Path: "简介.md", Role: RoleIntro}})
	if string(qs[0].Current) != `"@简介-电脑版.txt"` || string(qs[1].Current) != `"@清单里的.md"` || qs[2].Current != nil {
		t.Fatalf("%s %s %s", qs[0].Current, qs[1].Current, qs[2].Current)
	}
	qs = []Question{{Key: "pc_brief"}}
	folderDefaults(qs, []ScanFile{{Path: "brief-pc.txt", Role: RolePCBrief, Problem: "太大"}})
	if qs[0].Current != nil || !strings.HasPrefix(RolePCBrief, "pc_") {
		t.Fatalf("有问题的文件不算：%s", qs[0].Current)
	}
}
