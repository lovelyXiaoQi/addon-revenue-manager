package accounts

import (
	"net/http"
	"reflect"
	"strings"
	"testing"
)

func TestCreateListUpdate(t *testing.T) {
	h := newHarness(t)
	ctx := h.ctx

	list, err := h.m.List(ctx)
	if err != nil || list == nil || len(list) != 0 {
		t.Fatalf("没有账号时应是空切片：%v %v", list, err)
	}

	a2, err := h.m.Create(ctx, "  账号 2 ", 2)
	if err != nil {
		t.Fatal(err)
	}
	want := Account{ID: a2.ID, Label: "账号 2", SessionState: StateNone, IsActive: true, SortOrder: 2}
	if !reflect.DeepEqual(*a2, want) {
		t.Fatalf("新账号：%+v", a2)
	}
	a1, err := h.m.Create(ctx, "账号 1", 1)
	if err != nil {
		t.Fatal(err)
	}
	list, err = h.m.List(ctx)
	if err != nil || len(list) != 2 || list[0].ID != a1.ID || list[1].ID != a2.ID {
		t.Fatalf("应按排序号排：%+v %v", list, err)
	}

	if _, err := h.m.Create(ctx, "账号 1", 0); codeOf(t, err) != "label_exists" {
		t.Fatalf("重名：%v", err)
	}
	for _, bad := range []string{"", "   ", strings.Repeat("长", 33), "a\nb", "a\tb"} {
		if _, err := h.m.Create(ctx, bad, 0); codeOf(t, err) != "bad_label" {
			t.Fatalf("%q：%v", bad, err)
		}
	}
	if _, err := h.m.Create(ctx, strings.Repeat("长", 32), 0); err != nil {
		t.Fatalf("32 个字符可以：%v", err)
	}

	// 改名撞名、改名、排序、停用
	taken := "账号 1"
	if _, err := h.m.Update(ctx, a2.ID, AccountPatch{Label: &taken}); codeOf(t, err) != "label_exists" {
		t.Fatalf("改名撞名：%v", err)
	}
	label, order, off := " 备用 ", int64(-5), false
	got, err := h.m.Update(ctx, a2.ID, AccountPatch{Label: &label, SortOrder: &order, IsActive: &off})
	if err != nil || got.Label != "备用" || got.SortOrder != -5 || got.IsActive {
		t.Fatalf("%+v %v", got, err)
	}
	on := true
	got, err = h.m.Update(ctx, a2.ID, AccountPatch{IsActive: &on})
	if err != nil || got.Label != "备用" || got.SortOrder != -5 || !got.IsActive {
		t.Fatalf("只改启用，其余不变：%+v %v", got, err)
	}
	bad := "a\x00"
	if _, err := h.m.Update(ctx, a2.ID, AccountPatch{Label: &bad}); codeOf(t, err) != "bad_label" {
		t.Fatalf("%v", err)
	}

	// 不存在的账号
	if _, err := h.m.Get(ctx, 999); codeOf(t, err) != "not_found" || statusOf(t, err) != http.StatusNotFound {
		t.Fatalf("%v", err)
	}
	if _, err := h.m.Update(ctx, 999, AccountPatch{IsActive: &on}); codeOf(t, err) != "not_found" {
		t.Fatalf("%v", err)
	}
	for name, call := range map[string]func() error{
		"Login":            func() error { _, err := h.m.Login(ctx, 999, testEmail, testPassword, true, 1); return err },
		"Relogin":          func() error { _, err := h.m.Relogin(ctx, 999, 1); return err },
		"ImportCookie":     func() error { _, err := h.m.ImportCookie(ctx, 999, "NTES_SESS=x"); return err },
		"ClearCredentials": func() error { _, err := h.m.ClearCredentials(ctx, 999); return err },
		"Check":            func() error { _, err := h.m.Check(ctx, 999); return err },
	} {
		if err := call(); codeOf(t, err) != "not_found" {
			t.Errorf("%s：%v", name, err)
		}
	}
	if len(h.f.allCalls()) != 0 {
		t.Fatalf("不存在的账号不该调网易：%v", h.f.names())
	}
	// 编造的 id 不在内存里留下状态
	h.m.mu.Lock()
	_, kept := h.m.states[999]
	h.m.mu.Unlock()
	if kept {
		t.Fatal("不存在的账号不该在内存里建状态")
	}
}

func TestMaskEmail(t *testing.T) {
	cases := map[string]string{
		"mod.maker@example.net": "mo***@example.net", // @ 前超过 3 个字符：留前 2 个
		"wxyz@q.test":           "wx***@q.test",
		"xyz@example.net":       "x***@example.net", // 不超过 3 个：留第 1 个
		"q@example.net":         "q***@example.net",
		"@example.net":          "***@example.net",
		"开发者账号@example.net":     "开发***@example.net", // 按字符算，不按字节
		"noat":                  "no***",
		"":                      "",
	}
	for in, want := range cases {
		if got := maskEmail(in); got != want {
			t.Errorf("%q → %q，应为 %q", in, got, want)
		}
	}
}
