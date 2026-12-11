package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

// arrisctl update：和平台不一样就换成平台带的那一版（--check 只说一不一样）；只从登录的平台下载、不跟随跳转；核对大小和 SHA-256，
// 对不上不换、不留临时文件；Windows 上先把自己改名成 .old 再放新的，下次启动删掉；mcp 启动时版本不一样在 stderr 提示一行。

type fakeRelease struct {
	srv       *httptest.Server
	version   string
	files     map[string][]byte // 清单里的（名字 → 内容）
	serve     map[string][]byte // 下载时实际给的（没写的照清单）
	redirect  bool
	downloads atomic.Int32
}

func newFakeRelease(t *testing.T, version string, files map[string][]byte) *fakeRelease {
	f := &fakeRelease{version: version, files: files, serve: map[string][]byte{}}
	f.srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+secret {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch {
		case r.URL.Path == "/api/client/latest":
			type file struct {
				OS     string `json:"os"`
				Arch   string `json:"arch"`
				Name   string `json:"name"`
				Size   int    `json:"size"`
				SHA256 string `json:"sha256"`
			}
			out := struct {
				Version string `json:"version"`
				Files   []file `json:"files"`
			}{Version: f.version, Files: []file{}}
			for name, data := range f.files {
				s := sha256.Sum256(data)
				out.Files = append(out.Files, file{Name: name, Size: len(data), SHA256: hex.EncodeToString(s[:])})
			}
			_ = json.NewEncoder(w).Encode(out)
		case strings.HasPrefix(r.URL.Path, "/api/client/download/"):
			f.downloads.Add(1)
			if f.redirect {
				http.Redirect(w, r, "https://evil.example/x", http.StatusFound)
				return
			}
			name := strings.TrimPrefix(r.URL.Path, "/api/client/download/")
			data, ok := f.serve[name]
			if !ok {
				data = f.files[name]
			}
			w.Header().Set("Content-Type", "application/octet-stream")
			_, _ = w.Write(data)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(f.srv.Close)
	return f
}

// updateApp 是装在临时目录里的"自己"（内容 old），连 f 这个平台，系统是 goos/goarch。
func updateApp(t *testing.T, f *fakeRelease, goos string) (*app, string, *bytes.Buffer, *bytes.Buffer) {
	dir := t.TempDir()
	exe := filepath.Join(dir, "arrisctl")
	if err := os.WriteFile(exe, []byte("old"), 0o755); err != nil {
		t.Fatal(err)
	}
	var out, errb bytes.Buffer
	a := &app{stdout: &out, stderr: &errb, credDir: t.TempDir(), taskDir: t.TempDir(), httpc: f.srv.Client(),
		getenv: func(k string) string {
			return map[string]string{"ARRIS_URL": f.srv.URL, "ARRIS_TOKEN": secret}[k]
		},
		isTerminal: func() bool { return false }, exePath: func() (string, error) { return exe, nil }, goos: goos, goarch: "amd64"}
	return a, exe, &out, &errb
}

func entries(t *testing.T, dir string) []string {
	t.Helper()
	des, _ := os.ReadDir(dir)
	var out []string
	for _, d := range des {
		out = append(out, d.Name())
	}
	return out
}

func withVersion(t *testing.T, v string) {
	old := version
	version = v
	t.Cleanup(func() { version = old })
}

func TestUpdateReplacesWhenDifferent(t *testing.T) {
	withVersion(t, "v1.0.0-20261209-aaaaaaaaaaaa")
	f := newFakeRelease(t, "20261210-bbbbbbbbbbbb", map[string][]byte{"arrisctl-linux-amd64": []byte("new linux build")})
	a, exe, out, errb := updateApp(t, f, "linux")
	ctx := context.Background()

	// --check：只说不一样，不下载。
	if code := a.run(ctx, []string{"update", "--check"}); code != 0 || !strings.Contains(out.String(), "不一样") || f.downloads.Load() != 0 {
		t.Fatalf("%d %s %s", code, out.String(), errb.String())
	}
	out.Reset()
	if code := a.run(ctx, []string{"update", "--json"}); code != 0 {
		t.Fatalf("%d %s", code, errb.String())
	}
	var res updateResult
	if err := json.Unmarshal(out.Bytes(), &res); err != nil || !res.Updated || res.Same || res.File != "arrisctl-linux-amd64" {
		t.Fatalf("%+v %v", res, err)
	}
	if got, _ := os.ReadFile(exe); string(got) != "new linux build" {
		t.Fatalf("没换成：%q", got)
	}
	if st, _ := os.Stat(exe); st.Mode().Perm()&0o100 == 0 && st.Mode().Perm() != 0o666 {
		t.Fatalf("权限：%v", st.Mode())
	}
	if names := entries(t, filepath.Dir(exe)); len(names) != 1 {
		t.Fatalf("留下了别的文件：%v", names)
	}
	// 版本一样了：不再下载。
	withVersion(t, "20261210-bbbbbbbbbbbb")
	out.Reset()
	if code := a.run(ctx, []string{"update"}); code != 0 || !strings.Contains(out.String(), "一样") || f.downloads.Load() != 1 {
		t.Fatalf("%d %s", code, out.String())
	}
}

// Windows：正在运行的自己改名成 .old，新的放在原来的名字上；下次启动删掉 .old（还在跑的删不掉，就留着下次）。
func TestUpdateWindowsRenamesRunningExe(t *testing.T) {
	withVersion(t, "v1")
	f := newFakeRelease(t, "v2", map[string][]byte{"arrisctl-windows-amd64.exe": []byte("new windows build")})
	a, exe, _, errb := updateApp(t, f, "windows")
	if code := a.run(context.Background(), []string{"update"}); code != 0 {
		t.Fatalf("%d %s", code, errb.String())
	}
	if got, _ := os.ReadFile(exe); string(got) != "new windows build" {
		t.Fatalf("%q", got)
	}
	if got, _ := os.ReadFile(exe + ".old"); string(got) != "old" {
		t.Fatalf(".old：%q", got)
	}
	cleanupOld(exe)
	if names := entries(t, filepath.Dir(exe)); len(names) != 1 {
		t.Fatalf("%v", names)
	}
	// 放新的失败（临时文件不在了）：把原来的改回去。
	_ = os.WriteFile(exe, []byte("current"), 0o755)
	if err := swapExecutable(exe, exe+".missing", true); err == nil || !strings.Contains(err.Error(), "已恢复原样") {
		t.Fatalf("%v", err)
	}
	if got, _ := os.ReadFile(exe); string(got) != "current" {
		t.Fatalf("没恢复：%q", got)
	}
}

// 下载的和清单对不上（内容被换、少了几个字节）、平台回跳转：不换、不留临时文件，如实报错；平台没带、没有本机这个系统的：如实说。
func TestUpdateRefusesBadDownloads(t *testing.T) {
	withVersion(t, "v1")
	for what, tweak := range map[string]func(f *fakeRelease){
		"内容不对": func(f *fakeRelease) { f.serve["arrisctl-linux-amd64"] = []byte("NEW linux bui") },
		"少了":   func(f *fakeRelease) { f.serve["arrisctl-linux-amd64"] = []byte("new linux") },
		"跳转":   func(f *fakeRelease) { f.redirect = true },
	} {
		f := newFakeRelease(t, "v2", map[string][]byte{"arrisctl-linux-amd64": []byte("new linux bui")})
		tweak(f)
		a, exe, _, errb := updateApp(t, f, "linux")
		if code := a.run(context.Background(), []string{"update"}); code != 1 {
			t.Fatalf("%s：%d", what, code)
		}
		if got, _ := os.ReadFile(exe); string(got) != "old" {
			t.Fatalf("%s：换了 %q", what, got)
		}
		if names := entries(t, filepath.Dir(exe)); len(names) != 1 {
			t.Fatalf("%s：留下了 %v", what, names)
		}
		if what == "跳转" && !strings.Contains(errb.String(), "跳转") {
			t.Fatalf("%s", errb.String())
		}
		if what == "内容不对" && !strings.Contains(errb.String(), "SHA-256 对不上") {
			t.Fatalf("%s", errb.String())
		}
	}
	for goos, want := range map[string]string{"linux": "平台这一版没有带命令行工具", "freebsd": "平台没有带 freebsd/amd64 的命令行工具"} {
		files := map[string][]byte{}
		if goos == "freebsd" {
			files["arrisctl-linux-amd64"] = []byte("x")
		}
		f := newFakeRelease(t, "v2", files)
		a, exe, out, _ := updateApp(t, f, goos)
		if code := a.run(context.Background(), []string{"update"}); code != 1 || !strings.Contains(out.String(), want) {
			t.Fatalf("%s：%d %s", goos, code, out.String())
		}
		out.Reset()
		if code := a.run(context.Background(), []string{"update", "--check"}); code != 0 || !strings.Contains(out.String(), want) {
			t.Fatalf("%s --check：%d %s", goos, code, out.String())
		}
		if got, _ := os.ReadFile(exe); string(got) != "old" || f.downloads.Load() != 0 {
			t.Fatal("不该动")
		}
	}
}

// mcp 启动时的提示：版本和平台带的不一样说一行；一样、平台没带、取不到、开发版都不吭声。
func TestVersionNotice(t *testing.T) {
	files := map[string][]byte{"arrisctl-linux-amd64": []byte("x")}
	for _, tc := range []struct {
		local, platform string
		files           map[string][]byte
		want            bool
	}{
		{"v1", "v2", files, true},
		{"v2", "v2", files, false},
		{"v1", "v2", map[string][]byte{}, false},
		{"dev", "v2", files, false},
	} {
		withVersion(t, tc.local)
		f := newFakeRelease(t, tc.platform, tc.files)
		a, _, _, errb := updateApp(t, f, "linux")
		c, err := a.client()
		if err != nil {
			t.Fatal(err)
		}
		a.versionNotice(context.Background(), c)
		if got := strings.Contains(errb.String(), "arrisctl update"); got != tc.want {
			t.Fatalf("%+v：%q", tc, errb.String())
		}
	}
	// 取不到：不吭声。
	withVersion(t, "v1")
	f := newFakeRelease(t, "v2", files)
	a, _, _, errb := updateApp(t, f, "linux")
	c, _ := a.client()
	f.srv.Close()
	a.versionNotice(context.Background(), c)
	if errb.String() != "" {
		t.Fatalf("%q", errb.String())
	}
}
