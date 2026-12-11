package submissions

import (
	"slices"
	"testing"
)

// modAPI 版本给出去是新的在前（按数值比，3.10 在最上面）；认不出的排最后、保持原来的先后；校验"在不在选项里"不受影响。
func TestModVersionsNewestFirst(t *testing.T) {
	in := []string{"1.7", "2.10", "beta", "2.9", "3.9", "3.10", "x.1", "2.7", "3.10.1"}
	want := []string{"3.10.1", "3.10", "3.9", "2.10", "2.9", "2.7", "1.7", "beta", "x.1"}
	if got := newestFirst(in); !slices.Equal(got, want) {
		t.Fatalf("%v", got)
	}
	if in[0] != "1.7" {
		t.Fatal("改了配置里的那份")
	}
	e := newEnv(t)
	opts := readyOptions() // 2.7、2.10、3.9
	e.s.Forms = &fakeOptions{o: opts}
	sub := e.newDraft(e.owner, KindNew, 0)
	o, err := e.s.OptionsFor(e.ctx, &sub.Submission)
	if err != nil || !slices.Equal(o.ModVersions, []string{"3.9", "2.10", "2.7"}) {
		t.Fatalf("%v %v", o.ModVersions, err)
	}
	if v := e.mustSave(e.owner, sub.ID, rawPatch(FieldModVersion, `"2.10"`)); slices.Contains(v.Blockers, "mod_version") {
		t.Fatal("在选项里的被挡了")
	}
}
