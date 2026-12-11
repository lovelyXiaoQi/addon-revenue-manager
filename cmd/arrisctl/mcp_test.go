package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// 起真的子进程：stdout 的每一行都是合法的 JSON-RPC 消息；关掉 stdin 进程退出；stderr 里没有令牌。没给根目录拒绝启动。
func TestMCPSubprocess(t *testing.T) {
	if testing.Short() {
		t.Skip("要编译")
	}
	exe := filepath.Join(t.TempDir(), "arrisctl.exe")
	if out, err := exec.Command("go", "build", "-o", exe, ".").CombinedOutput(); err != nil {
		t.Fatalf("编译：%v\n%s", err, out)
	}
	env := append(os.Environ(), "ARRIS_URL=https://arris.invalid", "ARRIS_TOKEN="+secret, "ARRIS_ROOTS=", "APPDATA="+t.TempDir(),
		"XDG_CONFIG_HOME="+t.TempDir(), "LOCALAPPDATA="+t.TempDir())
	norm := exec.Command(exe, "mcp")
	norm.Env = env
	var nerr bytes.Buffer
	norm.Stderr = &nerr
	if err := norm.Run(); err == nil || !strings.Contains(nerr.String(), "--root") {
		t.Fatalf("没给根目录也启动了：%v %s", err, nerr.String())
	}
	cmd := exec.Command(exe, "mcp", "--root", t.TempDir(), "--debug")
	cmd.Env = env
	stdin, _ := cmd.StdinPipe()
	stdout, _ := cmd.StdoutPipe()
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	msgs := []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"t","version":"1"}}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"scan_folder","arguments":{"dir":"../.."}}}`,
	}
	for _, m := range msgs {
		_, _ = io.WriteString(stdin, m+"\n")
	}
	sc := bufio.NewScanner(stdout)
	sc.Buffer(make([]byte, 1<<20), 1<<22)
	got := map[float64]map[string]any{}
	for len(got) < 3 && sc.Scan() {
		var m map[string]any
		if err := json.Unmarshal(sc.Bytes(), &m); err != nil || m["jsonrpc"] != "2.0" {
			t.Fatalf("stdout 上不是 JSON-RPC：%s", sc.Text())
		}
		if id, ok := m["id"].(float64); ok {
			got[id] = m
		}
	}
	if res, _ := got[3]["result"].(map[string]any); res == nil || res["isError"] != true {
		t.Fatalf("根外的目录没拒：%v", got[3])
	}
	_ = stdin.Close()
	done := make(chan error, 1)
	go func() { _, _ = io.Copy(io.Discard, stdout); done <- cmd.Wait() }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		_ = cmd.Process.Kill()
		t.Fatal("关掉 stdin 之后没退出")
	}
	if strings.Contains(stderr.String(), "MCP-SUB") || strings.Contains(stderr.String(), secret) {
		t.Fatalf("stderr 里有令牌：%s", stderr.String())
	}
}

// mcp config 只打印、没有令牌明文；skill install 只写指定的目录、内容和内嵌的一样，--dry-run 不写。
func TestMCPConfigAndSkillInstall(t *testing.T) {
	var out, errb bytes.Buffer
	a := &app{stdout: &out, stderr: &errb, getenv: func(k string) string { return map[string]string{"ARRIS_TOKEN": secret}[k] }}
	for _, target := range []string{"claude", "codex", "gemini", "vscode"} {
		out.Reset()
		if code := a.run(context.Background(), []string{"mcp", "config", target, "--root", "D:/素材"}); code != 0 {
			t.Fatalf("%s：%d %s", target, code, errb.String())
		}
		if strings.Contains(out.String(), secret) || !strings.Contains(out.String(), "ARRIS_TOKEN") || !strings.Contains(out.String(), "素材") {
			t.Fatalf("%s：%s", target, out.String())
		}
	}
	if !strings.Contains(func() string {
		out.Reset()
		a.run(context.Background(), []string{"mcp", "config", "gemini"})
		return out.String()
	}(), `"ARRIS_TOKEN": "$ARRIS_TOKEN"`) {
		t.Fatal("gemini 的 env 没显式写 ARRIS_TOKEN")
	}
	dir := t.TempDir()
	if code := a.run(context.Background(), []string{"skill", "install", "--dir", dir, "--dry-run"}); code != 0 {
		t.Fatal(errb.String())
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Fatal("--dry-run 也写了")
	}
	if code := a.run(context.Background(), []string{"skill", "install", "--dir", dir}); code != 0 {
		t.Fatal(errb.String())
	}
	files, _ := skillFiles()
	if len(files) < 6 {
		t.Fatalf("内嵌的技能文件 %d 个", len(files))
	}
	for rel, want := range files {
		got, err := os.ReadFile(filepath.Join(dir, "arris-upload", filepath.FromSlash(rel)))
		if err != nil || !bytes.Equal(got, want) {
			t.Fatalf("%s 不一样：%v", rel, err)
		}
	}
	out.Reset()
	a.run(context.Background(), []string{"skill", "install", "--dir", dir})
	if strings.Contains(out.String(), "写了") || !strings.Contains(out.String(), "一样，不动") {
		t.Fatalf("第二次：%s", out.String())
	}
	skill := string(files["SKILL.md"])
	if !strings.HasPrefix(skill, "---\nname: arris-upload\ndescription: ") || strings.Count(skill, "\n") > 500 {
		t.Fatal("SKILL.md 的头不对或太长")
	}
}
