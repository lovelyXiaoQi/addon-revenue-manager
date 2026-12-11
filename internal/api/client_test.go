package api

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"arris/internal/clientdist"
	"arris/internal/iam"
)

// 命令行工具的版本与下载（GET /api/client/latest、GET /api/client/download/{name}）：会话和令牌（任何范围）都能取、没登录 401；
// 文件名白名单；没带客户端、文件缺了、和 SHA256SUMS 对不上时的回答（对不上的不给、记 ERROR）；Range、ETag；每人每分钟 6 次。

// clientsDir 放好四个客户端、SHA256SUMS、VERSION，返回目录和各文件的内容。
func clientsDir(t *testing.T) (string, map[string][]byte) {
	t.Helper()
	dir := t.TempDir()
	files := map[string][]byte{}
	var sums strings.Builder
	for i, n := range clientdist.Names {
		data := bytes.Repeat([]byte{byte('A' + i)}, 4096+i)
		files[n.Name] = data
		if err := os.WriteFile(filepath.Join(dir, n.Name), data, 0o644); err != nil {
			t.Fatal(err)
		}
		s := sha256.Sum256(data)
		sums.WriteString(hex.EncodeToString(s[:]) + "  " + n.Name + "\n")
	}
	_ = os.WriteFile(filepath.Join(dir, "SHA256SUMS"), []byte(sums.String()), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "VERSION"), []byte("20261210-0123456789ab\n"), 0o644)
	return dir, files
}

type clientLatest struct {
	Version string `json:"version"`
	Files   []struct {
		OS     string `json:"os"`
		Arch   string `json:"arch"`
		Name   string `json:"name"`
		Size   int64  `json:"size"`
		SHA256 string `json:"sha256"`
	} `json:"files"`
}

func TestClientLatestAndDownload(t *testing.T) {
	dir, files := clientsDir(t)
	h := newHarness(t, withDeps(func(d *Deps) { d.Clients = &clientdist.Store{Dir: dir} }))
	member := h.makeUser("walter", userOpts{roles: []string{"member"}, member: memberWalter})
	c := h.loggedIn(member)
	secret, _ := h.issueToken(member, "命令行", iam.ScopeUploadsRead)
	b := h.bearer(secret)

	h.client().get("/api/client/latest").wantError(http.StatusUnauthorized, "not_authenticated")
	h.client().get("/api/client/download/arrisctl-linux-amd64").wantError(http.StatusUnauthorized, "not_authenticated")
	var viaSession, viaToken clientLatest
	c.get("/api/client/latest").wantStatus(http.StatusOK).decode(&viaSession)
	b.get("/api/client/latest").wantStatus(http.StatusOK).decode(&viaToken)
	if viaSession.Version != "20261210-0123456789ab" || len(viaSession.Files) != 4 || len(viaToken.Files) != 4 {
		t.Fatalf("%+v %+v", viaSession, viaToken)
	}
	for i, f := range viaSession.Files {
		want := clientdist.Names[i]
		s := sha256.Sum256(files[want.Name])
		if f.Name != want.Name || f.OS != want.OS || f.Arch != want.Arch || f.Size != int64(len(files[want.Name])) ||
			f.SHA256 != hex.EncodeToString(s[:]) || f != viaToken.Files[i] {
			t.Fatalf("%+v", f)
		}
	}

	// 下载：会话和令牌都行；头齐全。
	for _, who := range []*client{c, b} {
		r := who.get("/api/client/download/arrisctl-linux-amd64").wantStatus(http.StatusOK)
		want := files["arrisctl-linux-amd64"]
		if !bytes.Equal(r.body, want) || r.header.Get("Content-Type") != "application/octet-stream" ||
			r.header.Get("X-Content-Type-Options") != "nosniff" || r.header.Get("Content-Length") != itoa(int64(len(want))) ||
			!strings.HasPrefix(r.header.Get("Content-Disposition"), `attachment; filename="arrisctl-linux-amd64"`) ||
			r.header.Get("ETag") != `"sha256-`+viaSession.Files[3].SHA256+`"` {
			t.Fatalf("%d %v", r.status, r.header)
		}
	}
	// Range、If-None-Match。
	etag := `"sha256-` + viaSession.Files[0].SHA256 + `"`
	r := c.get("/api/client/download/arrisctl-windows-amd64.exe", func(req *http.Request) { req.Header.Set("Range", "bytes=10-19") })
	if r.status != http.StatusPartialContent || !bytes.Equal(r.body, files["arrisctl-windows-amd64.exe"][10:20]) ||
		r.header.Get("Content-Range") != "bytes 10-19/4096" {
		t.Fatalf("Range：%d %v", r.status, r.header)
	}
	if r := c.get("/api/client/download/arrisctl-windows-amd64.exe", func(req *http.Request) { req.Header.Set("If-None-Match", etag) }); r.status != http.StatusNotModified {
		t.Fatalf("If-None-Match：%d", r.status)
	}

	// 文件名白名单：别的名字、大小写不同、带路径的一律 404（凭令牌来的、路径不规整的照令牌的规矩 403 token_not_allowed）。
	for _, bad := range []string{"..", "..%2fVERSION", "VERSION", "SHA256SUMS", "ARRISCTL-LINUX-AMD64", "arrisctl-linux-amd64x", "arrisctl-windows-amd64"} {
		if r := c.get("/api/client/download/" + bad); r.status != http.StatusNotFound {
			t.Fatalf("%q：%d %s", bad, r.status, r.body)
		}
		want := http.StatusNotFound
		if bad == ".." {
			want = http.StatusForbidden
		}
		if r := b.get("/api/client/download/" + bad); r.status != want {
			t.Fatalf("令牌 %q：%d %s", bad, r.status, r.body)
		}
	}
}

// 这一版没带客户端（目录不存在、没有配置）：files 是空数组，版本是平台的；下载 404。
func TestClientNotBundled(t *testing.T) {
	for _, store := range []*clientdist.Store{nil, {Dir: filepath.Join(t.TempDir(), "没有"), Fallback: "平台的版本"}} {
		h := newHarness(t, withDeps(func(d *Deps) { d.Clients = store; d.Version = "平台的版本" }))
		c := h.loggedIn(h.makeUser("walter", userOpts{roles: []string{"member"}, member: memberWalter}))
		r := c.get("/api/client/latest").wantStatus(http.StatusOK)
		if string(r.body) != `{"version":"平台的版本","files":[]}`+"\n" {
			t.Fatalf("%s", r.body)
		}
		c.get("/api/client/download/arrisctl-linux-amd64").wantError(http.StatusNotFound, "not_found")
	}
}

// 和 SHA256SUMS 对不上、文件缺了：对不上的不列、不给下载，服务日志记 ERROR；缺的不列（不记 ERROR）；别的照常。
func TestClientMismatchNotServed(t *testing.T) {
	dir, _ := clientsDir(t)
	_ = os.WriteFile(filepath.Join(dir, "arrisctl-darwin-arm64"), []byte("被换过的"), 0o644)
	_ = os.Remove(filepath.Join(dir, "arrisctl-darwin-amd64"))
	h := newHarness(t, withDeps(func(d *Deps) { d.Clients = &clientdist.Store{Dir: dir} }))
	c := h.loggedIn(h.makeUser("walter", userOpts{roles: []string{"member"}, member: memberWalter}))
	var got clientLatest
	c.get("/api/client/latest").wantStatus(http.StatusOK).decode(&got)
	if len(got.Files) != 2 || got.Files[0].Name != "arrisctl-windows-amd64.exe" || got.Files[1].Name != "arrisctl-linux-amd64" {
		t.Fatalf("%+v", got)
	}
	c.get("/api/client/download/arrisctl-darwin-arm64").wantError(http.StatusNotFound, "not_found")
	c.get("/api/client/download/arrisctl-darwin-amd64").wantError(http.StatusNotFound, "not_found")
	logs := h.logs.String()
	if strings.Count(logs, "level=ERROR") != 1 || !strings.Contains(logs, "file=arrisctl-darwin-arm64") {
		t.Fatalf("%s", logs)
	}
}

// 下载每人每分钟 6 次：第 7 次 429 rate_limited（带 retry_after），别人不受影响；过 10 秒补一次。latest 不限。
func TestClientDownloadRateLimit(t *testing.T) {
	dir, _ := clientsDir(t)
	h := newHarness(t, withDeps(func(d *Deps) { d.Clients = &clientdist.Store{Dir: dir} }))
	c := h.loggedIn(h.makeUser("walter", userOpts{roles: []string{"member"}, member: memberWalter}))
	other := h.loggedIn(h.makeUser("sm", userOpts{roles: []string{"member"}, member: memberSM}))
	for range 6 {
		c.get("/api/client/download/arrisctl-linux-amd64").wantStatus(http.StatusOK)
	}
	c.get("/api/client/download/arrisctl-linux-amd64").wantError(http.StatusTooManyRequests, "rate_limited")
	other.get("/api/client/download/arrisctl-linux-amd64").wantStatus(http.StatusOK)
	for range 10 {
		c.get("/api/client/latest").wantStatus(http.StatusOK)
	}
	h.clock.Advance(10 * time.Second)
	c.get("/api/client/download/arrisctl-linux-amd64").wantStatus(http.StatusOK)
	c.get("/api/client/download/arrisctl-linux-amd64").wantError(http.StatusTooManyRequests, "rate_limited")
}
