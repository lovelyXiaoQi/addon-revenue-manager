package netease

import (
	"strconv"
	"strings"
	"testing"
)

// 表单配置里电脑版一侧：channel.comp（没有 required）、tag.comp（86 项，超过一组 64 项的上限也要全收）、sub_type.pc["3"]。
func TestParseFormConfigPCSide(t *testing.T) {
	var tags []string
	for i := 0; i < 86; i++ {
		tags = append(tags, `{"id":`+strconv.Itoa(86+i)+`,"title":"标签`+strconv.Itoa(i)+`"}`)
	}
	raw := `{"channel":{"pe":[],"comp":[{"height":90,"id":7,"title":"好友动态","version":1,"vip_only":false,"width":160},` +
		`{"height":225,"id":1001,"title":"轮播图1","version":1,"width":400}]},"sub_type":{"pe":{},"pc":{"3":[{"id":15,"title":"工具类",` +
		`"need_mod_id":true},{"id":35,"title":"农业类"}]}},"tag":{"comp":[` + strings.Join(tags, ",") + `]}}`
	c, err := ParseFormConfig([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Channels["comp"]) != 2 || c.Channels["comp"][0].ID != 7 || c.Channels["comp"][0].Width != 160 || c.Channels["comp"][0].Required {
		t.Fatalf("%+v", c.Channels["comp"])
	}
	if len(c.PCSubTypes["3"]) != 2 || c.PCSubTypes["3"][1].ID != 35 || len(c.PCTags) != 86 || c.PCTags[2].ID != 88 {
		t.Fatalf("%+v %d", c.PCSubTypes, len(c.PCTags))
	}
	old, err := ParseFormConfig([]byte(`{"channel":{"pe":[]}}`))
	if err != nil || len(old.PCTags) != 0 || len(old.PCSubTypes) != 0 {
		t.Fatalf("没有电脑版一侧：%+v %v", old, err)
	}
}
