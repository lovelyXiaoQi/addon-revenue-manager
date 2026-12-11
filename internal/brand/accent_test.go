package brand

import (
	"context"
	"strings"
	"testing"

	"arris/internal/db"
	"arris/internal/db/dbtest"
)

// b160：界面主色只认 "" 和 "#RRGGBB"（大小写都收，换成小写）；三位的、没有 # 的、不是十六进制的、带空白的都不收。
func TestCheckAccent(t *testing.T) {
	for in, want := range map[string]string{"": "", "#3b82f6": "#3b82f6", "#3B82F6": "#3b82f6", "#AbCdEf": "#abcdef", "#000000": "#000000"} {
		if got, problem := CheckAccent(in); got != want || problem != "" {
			t.Errorf("%q：%q %q", in, got, problem)
		}
	}
	for _, in := range []string{"#abc", "abcdef", "#abcdeg", " #abcdef", "#abcdef ", "#abcdef\n", "\t", " ", "#abcdef0", "##abcde",
		"#ａｂｃｄｅｆ", "粉", "pink", "rgb(1,2,3)"} {
		if got, problem := CheckAccent(in); got != "" || !strings.Contains(problem, "# 加 6 位十六进制") {
			t.Errorf("%q：%q %q", in, got, problem)
		}
	}
}

// b160：Store 的主色：没设过是 ""；改了以后 Info 里有，名称、图标的修改不动它；和现在一样时不写审计。
func TestStoreAccent(t *testing.T) {
	ctx := context.Background()
	conn := dbtest.New(t)
	var audits []string
	s := &Store{DB: conn, Audit: func(_ context.Context, _ db.Querier, action, _ string, detail any) error {
		d := detail.(map[string]any)
		audits = append(audits, action+" "+d["from"].(string)+"→"+d["to"].(string))
		return nil
	}}
	if info, _ := s.Info(ctx); info.Accent != "" {
		t.Fatalf("没设过：%+v", info)
	}
	if info, err := s.SetAccent(ctx, "", 0); err != nil || info.Accent != "" || len(audits) != 0 {
		t.Fatalf("没设过时恢复默认：%+v %v %v", info, err, audits)
	}
	if _, err := s.SetAccent(ctx, "#abc", 0); err == nil {
		t.Fatal("三位的不收")
	}
	if info, err := s.SetAccent(ctx, "#B04AA6", 0); err != nil || info.Accent != "#b04aa6" {
		t.Fatalf("%+v %v", info, err)
	}
	if info, err := s.SetName(ctx, "星河", 0); err != nil || info.Accent != "#b04aa6" {
		t.Fatalf("改名不动主色：%+v %v", info, err)
	}
	if info, err := s.RemoveIcon(ctx, 0); err != nil || info.Accent != "#b04aa6" {
		t.Fatalf("删图标不动主色：%+v %v", info, err)
	}
	if _, err := s.SetAccent(ctx, "#b04aa6", 0); err != nil {
		t.Fatal(err)
	}
	if info, err := s.SetAccent(ctx, "", 0); err != nil || info.Accent != "" || info.Name != "星河" {
		t.Fatalf("回到默认：%+v %v", info, err)
	}
	if got := strings.Join(audits, "；"); got != "settings.brand_accent_updated →#b04aa6；settings.brand_updated →星河；"+
		"settings.brand_accent_updated #b04aa6→" {
		t.Fatalf("审计：%s", got)
	}
}
