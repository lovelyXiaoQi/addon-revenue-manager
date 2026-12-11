package submissions

import (
	"strings"
	"testing"
)

// blocker_details：每个代号一句话，和提交审批失败时 409 的 detail 是同一份文字（同一段的名目、同样的短话）。
func TestBlockerDetailsMatchIncompleteDetail(t *testing.T) {
	e := newEnv(t)
	sub := e.newDraft(e.owner, KindNew, 0)
	v := e.mustSave(e.owner, sub.ID, rawPatch(FieldPriceType, `"gift"`, FieldIsOriginal, `false`))
	want := map[string]string{"item_name": "未填：作品名", "info": "未填：详情", "package": "未上传：资源包", "proof": "未上传：授权证明"}
	for code, text := range want {
		if v.BlockerDetails[code] != text {
			t.Errorf("%s = %q，want %q", code, v.BlockerDetails[code], text)
		}
	}
	if len(v.BlockerDetails) != len(v.Blockers) {
		t.Fatalf("%v %v", v.Blockers, v.BlockerDetails)
	}
	_, err := e.s.Submit(e.ctx, e.owner, sub.ID, v.Revision)
	detail := err.Error()
	for _, code := range v.Blockers {
		text := v.BlockerDetails[code]
		_, items, ok := strings.Cut(text, "：")
		if !ok {
			items = text
		}
		for _, item := range strings.Split(items, "、") {
			if !strings.Contains(detail, item) {
				t.Errorf("%s 的 %q 不在 409 的 detail 里：%s", code, item, detail)
			}
		}
	}
}
