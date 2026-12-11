package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// 评审复查 L6 的尾巴：临时文件原来是固定的 <文件>.arrisctl-tmp，预先放好的同名链接会被顺着写。现在是随机名、O_EXCL 新建：放在
// 老名字上的硬链接（Windows 上建不了符号链接时用它演示同一写法）指向的文件一个字节都没变；写完不留临时文件。
func TestSkillInstallTempNotFollowed(t *testing.T) {
	var out, errb bytes.Buffer
	a := &app{stdout: &out, stderr: &errb, getenv: func(string) string { return "" }}
	base, outside := t.TempDir(), t.TempDir()
	victim := filepath.Join(outside, "victim.md")
	if err := os.WriteFile(victim, []byte("别动我"), 0o644); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(base, "arris-upload")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(victim, filepath.Join(dir, "SKILL.md.arrisctl-tmp")); err != nil {
		t.Skip("建不了硬链接：", err)
	}
	if code := a.run(context.Background(), []string{"skill", "install", "--dir", base}); code != 0 {
		t.Fatalf("%d %s", code, errb.String())
	}
	if b, _ := os.ReadFile(victim); string(b) != "别动我" {
		t.Fatal("链接指向的文件被改了")
	}
	if b, err := os.ReadFile(filepath.Join(dir, "SKILL.md")); err != nil || !strings.Contains(string(b), "arris-upload") {
		t.Fatalf("技能没写好：%v", err)
	}
	err := filepath.WalkDir(base, func(p string, d os.DirEntry, err error) error {
		if err == nil && strings.HasPrefix(d.Name(), ".arrisctl-") {
			t.Errorf("留下了临时文件 %s", p)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
