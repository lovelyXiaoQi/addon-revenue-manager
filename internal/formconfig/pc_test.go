package formconfig

import (
	"testing"

	"arris/internal/netease"
	"arris/internal/submissions"
)

// 选项里电脑版这一块：三样都读到了是 ready，必填按推定（轮播图可选）并标明是推定的；缺一样（升级前读到的配置）是 pending。
func TestPCOptions(t *testing.T) {
	conv := func(list []netease.FormOption) []submissions.IDTitle {
		out := []submissions.IDTitle{}
		for _, o := range list {
			out = append(out, submissions.IDTitle{ID: o.ID, Title: o.Title})
		}
		return out
	}
	c, err := netease.ParseFormConfig([]byte(`{"channel":{"comp":[{"height":90,"id":7,"title":"好友动态","width":160},` +
		`{"height":225,"id":1001,"title":"轮播图1","width":400},{"height":10,"id":99,"title":"VIP","width":10,"vip_only":true}]},` +
		`"sub_type":{"pc":{"3":[{"id":35,"title":"农业类"}]}},"tag":{"comp":[{"id":88,"title":"休闲"}]}}`))
	if err != nil {
		t.Fatal(err)
	}
	pc := pcOptions(c, conv)
	if pc.Status != submissions.SlotsReady || len(pc.Slots) != 2 || !pc.Slots[0].Required || pc.Slots[1].Required || !pc.Slots[1].RequiredInferred ||
		pc.PriType != 3 || pc.TagLimit != submissions.PCTagLimit || len(pc.SubTypes) != 1 || len(pc.Tags) != 1 {
		t.Fatalf("%+v", pc)
	}
	c.PCTags = nil
	if pc := pcOptions(c, conv); pc.Status != submissions.SlotsPending || len(pc.Slots) != 0 {
		t.Fatalf("缺标签：%+v", pc)
	}
}
