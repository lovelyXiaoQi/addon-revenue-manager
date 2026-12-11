package localpack

import (
	"encoding/json"
	"slices"
	"testing"

	"arris/internal/client"
)

// 素材目录里的电脑版图、简介、介绍：按电脑版的图位表对（和手机版的图位分开），尺寸不对的说清楚，开着同步时查必填；"电脑版"一组问题。
func TestScanPC(t *testing.T) {
	dir := tree(t, map[string][]byte{"宣传图-电脑版/好友动态.png": pngOf(t, 160, 90), "images-pc/1001.png": pngOf(t, 10, 10),
		"宣传图/7.png": pngOf(t, 200, 200), "简介-电脑版.txt": []byte("电脑版简介"), "info-pc.md": []byte("**介绍**")})
	pcSlots := []client.PCSlot{{ID: 7, Title: "好友动态", Width: 160, Height: 90, Required: true}, {ID: 9, Title: "首页-轮播图", Width: 1082, Height: 300, Required: true},
		{ID: 1001, Title: "轮播图1", Width: 400, Height: 225}}
	res, err := Scan(dir, ScanOptions{Slots: []client.Slot{{ID: 7, Title: "封面图", Width: 200, Height: 200}}, SlotsKnown: true, PCSlots: pcSlots, SyncPC: true})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]ScanFile{}
	for _, f := range res.Files {
		got[f.Path] = f
	}
	if f := got["宣传图-电脑版/好友动态.png"]; f.Role != "pc_image" || f.Slot == nil || *f.Slot != 7 || f.Problem != "" {
		t.Fatalf("电脑版图：%+v", f)
	}
	if f := got["宣传图/7.png"]; f.Role != "image" || f.Slot == nil || *f.Slot != 7 {
		t.Fatalf("手机版的 7：%+v", f)
	}
	if f := got["images-pc/1001.png"]; f.Problem != "电脑版图位 1001（轮播图1）要 400×225，传的是 10×10" {
		t.Fatalf("尺寸：%q", f.Problem)
	}
	if got["简介-电脑版.txt"].Role != RolePCBrief || got["info-pc.md"].Role != RolePCIntro || got["简介-电脑版.txt"].Uploadable() {
		t.Fatalf("%+v", got)
	}
	if !slices.Contains(res.Missing, "电脑版宣传图 9 首页-轮播图（1082×300）") {
		t.Fatalf("缺：%v", res.Missing)
	}
	if res, _ := Scan(dir, ScanOptions{PCSlots: pcSlots}); slices.Contains(res.Missing, "电脑版宣传图 9 首页-轮播图（1082×300）") {
		t.Fatal("没开同步也要电脑版的图")
	}
	cfg := &client.FormConfig{Options: &client.FormOptions{Supported: true, PC: &client.PCOptions{Status: "ready", CanEnable: true, TagLimit: 3,
		SubTypes: []client.IDTitle{{ID: 35, Title: "农业类"}}, Tags: []client.IDTitle{{ID: 88, Title: "休闲"}}, Slots: pcSlots}}}
	keys := func(qs []Question) []string {
		var out []string
		for _, q := range qs {
			if q.Group == GroupPC {
				out = append(out, q.Key)
			}
		}
		return out
	}
	if k := keys(Questions(cfg, map[string]json.RawMessage{}, nil, nil, "new")); !slices.Equal(k, []string{"sync_pc"}) {
		t.Fatalf("没开：%v", k)
	}
	on := map[string]json.RawMessage{"sync_pc": json.RawMessage("true")}
	if k := keys(Questions(cfg, on, []string{"pc_tags"}, map[string]string{"pc_tags": "不符：电脑版标签"}, "new")); !slices.Equal(k,
		[]string{"sync_pc", "pc_item_name", "pc_sub_type", "pc_tags", "pc_brief", "pc_info", "file:pc_image"}) {
		t.Fatalf("开着：%v", k)
	}
}
