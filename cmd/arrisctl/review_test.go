package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"arris/internal/localpack"
)

// 评审 L5：mcp config 的四种输出里没有令牌明文、没有 ARRIS_URL；一行命令里的 ${ARRIS_TOKEN} 都在单引号里（shell 不展开），
// 路径带单引号、$ 也照样不展开。
func TestMCPConfigNoExpansion(t *testing.T) {
	var out, errb bytes.Buffer
	a := &app{stdout: &out, stderr: &errb, getenv: func(k string) string {
		return map[string]string{"ARRIS_TOKEN": secret, "ARRIS_URL": "https://arris.example"}[k]
	}}
	root := `D:/素材/it's $HOME`
	for _, target := range []string{"claude", "codex", "gemini", "vscode"} {
		out.Reset()
		if code := a.run(context.Background(), []string{"mcp", "config", target, "--root", root}); code != 0 {
			t.Fatalf("%s：%d %s", target, code, errb.String())
		}
		text := out.String()
		if strings.Contains(text, secret) || strings.Contains(text, "ARRIS_URL") || strings.Contains(text, "arris.example") {
			t.Fatalf("%s：%s", target, text)
		}
		for _, line := range strings.Split(text, "\n") {
			if !strings.HasPrefix(line, "claude mcp add") {
				continue
			}
			if !strings.Contains(line, `--env 'ARRIS_TOKEN=${ARRIS_TOKEN}'`) || strings.Count(line, "${ARRIS_TOKEN}") != 1 {
				t.Fatalf("令牌引用没在单引号里：%s", line)
			}
			if !strings.Contains(line, `'D:/素材/it'\''s $HOME'`) && !strings.Contains(line, `'D:/素材/it''s $HOME'`) {
				t.Fatalf("根目录没有按单引号转义：%s", line)
			}
		}
	}
}

// 评审 L6：技能要写进去的目录（或中间某一级）是目录联接、符号链接时拒绝，链接指向的地方一个文件都没写。
func TestSkillInstallRefusesLinks(t *testing.T) {
	var out, errb bytes.Buffer
	a := &app{stdout: &out, stderr: &errb, getenv: func(string) string { return "" }}
	base, outside := t.TempDir(), t.TempDir()
	link := filepath.Join(base, "arris-upload")
	made := false
	if runtime.GOOS == "windows" {
		made = exec.Command("cmd", "/c", "mklink", "/J", link, outside).Run() == nil
	}
	if !made && os.Symlink(outside, link) != nil {
		t.Skip("这台机器建不了目录联接，也建不了符号链接")
	}
	if code := a.run(context.Background(), []string{"skill", "install", "--dir", base}); code == 0 {
		t.Fatalf("往链接里写了：%s", out.String())
	}
	if !strings.Contains(errb.String(), "符号链接或目录联接") {
		t.Fatalf("%s", errb.String())
	}
	if entries, _ := os.ReadDir(outside); len(entries) != 0 {
		t.Fatalf("链接指向的目录里有了 %d 个东西", len(entries))
	}
	// 目录是真的、里面的 SKILL.md 是指向别处的链接：同样拒绝，不覆盖链接指向的文件。
	base2 := t.TempDir()
	victim := filepath.Join(outside, "victim.md")
	if err := os.WriteFile(victim, []byte("别动我"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(base2, "arris-upload"), 0o755); err != nil {
		t.Fatal(err)
	}
	if os.Symlink(victim, filepath.Join(base2, "arris-upload", "SKILL.md")) == nil {
		errb.Reset()
		if code := a.run(context.Background(), []string{"skill", "install", "--dir", base2}); code == 0 {
			t.Fatal("往文件链接里写了")
		}
		if b, _ := os.ReadFile(victim); string(b) != "别动我" {
			t.Fatal("链接指向的文件被改了")
		}
	}
}

// 命令行打印未归类的文件有上限，写明一共几个。
func TestPrintScanCapsUnclassified(t *testing.T) {
	res := &localpack.ScanResult{}
	for i := 0; i < 5000; i++ {
		res.Unclassified = append(res.Unclassified, localpack.Skipped{Path: fmt.Sprintf("杂项/%04d.bin", i), Reason: "认不出用途"})
	}
	var out bytes.Buffer
	printScan(&out, &localpack.ScanReport{ScanResult: res})
	text := out.String()
	if n := strings.Count(text, "认不出用途"); n != 50 {
		t.Fatalf("列了 %d 个", n)
	}
	if !strings.Contains(text, "未归类的一共 5000 个，只列了前 50 个") {
		t.Fatal(text)
	}
}
