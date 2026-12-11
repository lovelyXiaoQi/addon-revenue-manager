package arrismcp

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// r8 评审第三部分的复现，断言改成修好之后的行为。

// confirmed_by_user 写成字符串、数字、null、不写：两代协议都在 schema 校验处被拒，什么都没做。
func TestConfirmTypesRejected(t *testing.T) {
	for _, v := range versions {
		h := newHarness(t)
		cs := h.connect(v, nil)
		for _, args := range []map[string]any{{"submission_id": 7, "confirmed_by_user": "true"}, {"submission_id": 7, "confirmed_by_user": 1},
			{"submission_id": 7}, {"submission_id": 7, "confirmed_by_user": nil}} {
			res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "cancel_submission", Arguments: args})
			if err == nil && !res.IsError {
				t.Fatalf("%s %v 没拒", v, args)
			}
		}
		if h.fake.submits.Load() != 0 {
			t.Fatal("执行了")
		}
	}
}

// 根目录：根外、上跳、另一个盘、根里指向外面的联接都拒；根本身是目录联接、或路径经过联接时，报"目录联接"而不是"不存在"。
func TestRootsAndJunctions(t *testing.T) {
	base := t.TempDir()
	real := filepath.Join(base, "real")
	_ = os.MkdirAll(filepath.Join(real, "素材"), 0o755)
	outside := filepath.Join(base, "outside")
	_ = os.MkdirAll(outside, 0o755)
	_, svc, err := New(Config{Roots: []string{real}, Version: "t"})
	if err != nil {
		t.Fatal(err)
	}
	if got, err := svc.dirIn(filepath.Join(real, "素材")); err != nil || !strings.HasSuffix(got, "素材") {
		t.Fatalf("根里的：%q %v", got, err)
	}
	for _, p := range []string{filepath.Join(real, "素材", "..", ".."), outside, real + string(filepath.Separator) + ".." + string(filepath.Separator) + "outside"} {
		if _, err := svc.dirIn(p); err == nil {
			t.Errorf("%q 没拒", p)
		}
	}
	if _, err := svc.dirIn(filepath.Join(real, "不存在")); err == nil || !strings.Contains(err.Error(), "不存在") {
		t.Fatalf("不存在的：%v", err)
	}
	if runtime.GOOS != "windows" {
		return
	}
	link := filepath.Join(base, "link")
	if exec.Command("cmd", "/c", "mklink", "/J", link, real).Run() != nil {
		t.Skip("建不了目录联接")
	}
	esc := filepath.Join(real, "逃出去")
	_ = exec.Command("cmd", "/c", "mklink", "/J", esc, outside).Run()
	if _, err := svc.dirIn(esc); err == nil {
		t.Error("根里指向外面的联接没拒")
	}
	if _, err := svc.dirIn(filepath.Join(link, "素材")); err == nil || !strings.Contains(err.Error(), "目录联接") {
		t.Errorf("经过联接的路径：%v", err)
	}
	if _, _, err := New(Config{Roots: []string{link}, Version: "t"}); err == nil || !strings.Contains(err.Error(), "目录联接") {
		t.Errorf("根是联接：%v", err)
	}
}
