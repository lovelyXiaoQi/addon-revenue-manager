package clientdist

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type logBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *logBuf) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *logBuf) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func sum(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

// writeClients 放好四个文件、SHA256SUMS（标准格式）和 VERSION，返回各文件的内容。
func writeClients(t *testing.T, dir string) map[string][]byte {
	t.Helper()
	files := map[string][]byte{}
	var sums strings.Builder
	for i, n := range Names {
		data := bytes.Repeat([]byte{byte('a' + i)}, 1000+i)
		files[n.Name] = data
		if err := os.WriteFile(filepath.Join(dir, n.Name), data, 0o644); err != nil {
			t.Fatal(err)
		}
		sums.WriteString(sum(data) + "  " + n.Name + "\n")
	}
	_ = os.WriteFile(filepath.Join(dir, "SHA256SUMS"), []byte(sums.String()), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "VERSION"), []byte("20261210-0123456789ab\n"), 0o644)
	return files
}

func newStore(dir string) (*Store, *logBuf) {
	logs := &logBuf{}
	return &Store{Dir: dir, Fallback: "平台的版本", Log: slog.New(slog.NewTextHandler(logs, nil))}, logs
}

// 目录不存在、没有配置、只有 VERSION：没有客户端（files 为空），不报错；版本取 VERSION，读不到时取平台的。
func TestNoClients(t *testing.T) {
	for _, dir := range []string{"", filepath.Join(t.TempDir(), "没有")} {
		s, logs := newStore(dir)
		if v, files := s.Manifest(); v != "平台的版本" || files == nil || len(files) != 0 || logs.String() != "" {
			t.Fatalf("%q：%s %v %s", dir, v, files, logs.String())
		}
	}
	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, "VERSION"), []byte("v1\n"), 0o644)
	s, _ := newStore(dir)
	if v, files := s.Manifest(); v != "v1" || len(files) != 0 {
		t.Fatalf("%s %v", v, files)
	}
	if _, _, ok := s.Open("arrisctl-linux-amd64"); ok {
		t.Fatal("没带的不能下载")
	}
}

// 四个都在、摘要对得上：按固定顺序列出（大小、摘要）；能打开；别的名字一律不认。
func TestManifestAndOpen(t *testing.T) {
	dir := t.TempDir()
	files := writeClients(t, dir)
	s, logs := newStore(dir)
	v, got := s.Manifest()
	if v != "20261210-0123456789ab" || len(got) != 4 || logs.String() != "" {
		t.Fatalf("%s %+v %s", v, got, logs.String())
	}
	for i, f := range got {
		if f.Name != Names[i].Name || f.OS != Names[i].OS || f.Arch != Names[i].Arch || f.Size != int64(len(files[f.Name])) ||
			f.SHA256 != sum(files[f.Name]) {
			t.Fatalf("%+v", f)
		}
	}
	fh, f, ok := s.Open("arrisctl-darwin-arm64")
	if !ok || f.Name != "arrisctl-darwin-arm64" {
		t.Fatal("打不开")
	}
	data, _ := io.ReadAll(fh)
	fh.Close()
	if !bytes.Equal(data, files["arrisctl-darwin-arm64"]) {
		t.Fatal("内容不对")
	}
	for _, bad := range []string{"", "..", "../VERSION", "SHA256SUMS", "VERSION", "ARRISCTL-LINUX-AMD64", "arrisctl-linux-amd64/", "arrisctl-windows-amd64"} {
		if _, _, ok := s.Open(bad); ok {
			t.Fatalf("%q 不该认", bad)
		}
	}
	if NameFor("windows", "amd64") != "arrisctl-windows-amd64.exe" || NameFor("linux", "arm64") != "" {
		t.Fatal("NameFor")
	}
}

// 和 SHA256SUMS 对不上的、SHA256SUMS 里没有的：不列、不给下载，记 ERROR；别的照常。SHA256SUMS 读不了：一个都不给。
func TestMismatchNotOffered(t *testing.T) {
	dir := t.TempDir()
	writeClients(t, dir)
	_ = os.WriteFile(filepath.Join(dir, "arrisctl-linux-amd64"), []byte("被换过了"), 0o644)
	raw, _ := os.ReadFile(filepath.Join(dir, "SHA256SUMS"))
	var kept []string
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		if !strings.HasSuffix(line, "arrisctl-darwin-amd64") {
			kept = append(kept, line)
		}
	}
	_ = os.WriteFile(filepath.Join(dir, "SHA256SUMS"), []byte(strings.Join(kept, "\n")+"\n"), 0o644)
	s, logs := newStore(dir)
	_, got := s.Manifest()
	if len(got) != 2 || got[0].Name != "arrisctl-windows-amd64.exe" || got[1].Name != "arrisctl-darwin-arm64" {
		t.Fatalf("%+v", got)
	}
	out := logs.String()
	if strings.Count(out, "level=ERROR") != 2 || !strings.Contains(out, "file=arrisctl-linux-amd64") ||
		!strings.Contains(out, "file=arrisctl-darwin-amd64") {
		t.Fatalf("%s", out)
	}
	for _, n := range []string{"arrisctl-linux-amd64", "arrisctl-darwin-amd64"} {
		if _, _, ok := s.Open(n); ok {
			t.Fatalf("%s 不该给", n)
		}
	}

	dir2 := t.TempDir()
	writeClients(t, dir2)
	_ = os.Remove(filepath.Join(dir2, "SHA256SUMS"))
	s2, logs2 := newStore(dir2)
	if _, got := s2.Manifest(); len(got) != 0 || !strings.Contains(logs2.String(), "SHA256SUMS") {
		t.Fatalf("%+v %s", got, logs2.String())
	}
}

// 算过摘要之后文件被换了（大小或修改时间变了）：下载前重算、重对；对不上就不给（记 ERROR），之后 latest 里也不再列。
func TestReplacedAfterLoad(t *testing.T) {
	dir := t.TempDir()
	writeClients(t, dir)
	s, logs := newStore(dir)
	if _, got := s.Manifest(); len(got) != 4 {
		t.Fatal(got)
	}
	p := filepath.Join(dir, "arrisctl-windows-amd64.exe")
	_ = os.WriteFile(p, []byte("恶意的"), 0o644)
	later := time.Now().Add(time.Minute)
	_ = os.Chtimes(p, later, later)
	if _, _, ok := s.Open("arrisctl-windows-amd64.exe"); ok {
		t.Fatal("换过、对不上的不该给")
	}
	if !strings.Contains(logs.String(), "level=ERROR") {
		t.Fatal(logs.String())
	}
	if _, got := s.Manifest(); len(got) != 3 || got[0].Name == "arrisctl-windows-amd64.exe" {
		t.Fatalf("%+v", got)
	}
}

// SHA256SUMS 的写法：两个空格分开（标准）、二进制模式的 *、大写十六进制、Windows 换行都认；格式不对的行不认。
func TestReadSums(t *testing.T) {
	p := filepath.Join(t.TempDir(), "SHA256SUMS")
	a := strings.Repeat("ab", 32)
	_ = os.WriteFile(p, []byte(strings.ToUpper(a)+"  x\r\n"+a+" *y\n"+"zz  bad\n"+a[:60]+"  short\n"), 0o644)
	got, err := readSums(p)
	if err != nil || len(got) != 2 || got["x"] != a || got["y"] != a {
		t.Fatalf("%v %v", got, err)
	}
}
