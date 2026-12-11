// Package clientdist 是平台带的命令行客户端（arrisctl）：发布包里的 clients/ 目录（装在 /opt/arris/releases/<版本>/clients/，
// 跟着版本目录走），里面四个系统的可执行文件、SHA256SUMS（sha256sum 的标准格式）和 VERSION。平台登录后可以下载
// （GET /api/client/latest、GET /api/client/download/{name}，见 internal/api/routes_client.go）。
//
//   - 只认 Names 里的四个文件名，不拼路径。
//   - 每个文件的 SHA-256 算一次（第一次用到时）记下来，和 SHA256SUMS 对：对不上的、SHA256SUMS 里没有的不提供下载，记一行 ERROR
//     （宁可不给，也不给错的）。之后文件的大小或修改时间变了（有人在外面换了它）就重算、重对。
//   - 目录不存在、是空的：如实说"这一版没有带客户端"（Files 为空）。
package clientdist

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// File 是一个客户端文件。
type File struct {
	OS     string // windows、darwin、linux
	Arch   string // amd64、arm64
	Name   string
	Size   int64
	SHA256 string // 小写十六进制
}

// Names 是认的文件名（顺序是给出的顺序），对应的系统和架构。别的名字一律不认。
var Names = []File{
	{OS: "windows", Arch: "amd64", Name: "arrisctl-windows-amd64.exe"},
	{OS: "darwin", Arch: "arm64", Name: "arrisctl-darwin-arm64"},
	{OS: "darwin", Arch: "amd64", Name: "arrisctl-darwin-amd64"},
	{OS: "linux", Arch: "amd64", Name: "arrisctl-linux-amd64"},
}

// NameFor 是 goos/goarch 的客户端文件名；不在 Names 里时为空串。
func NameFor(goos, goarch string) string {
	for _, f := range Names {
		if f.OS == goos && f.Arch == goarch {
			return f.Name
		}
	}
	return ""
}

// maxSums 是 SHA256SUMS、VERSION 最多读多少字节（几行字）。
const maxSums = 64 << 10

// Store 读一个 clients/ 目录。Dir 为空时没有客户端。Log 记摘要对不上之类（nil 不记）。可以被多个 goroutine 同时使用。
type Store struct {
	Dir string
	Log *slog.Logger
	// Fallback 是 VERSION 读不到时给的版本（平台自己的版本）。
	Fallback string

	mu      sync.Mutex
	loaded  bool
	version string
	files   []File
	stamp   map[string]fileStamp // 算摘要时各文件的大小和修改时间
}

type fileStamp struct {
	size int64
	mod  time.Time
}

// Manifest 是这一版带的客户端：版本和能下载的文件（按 Names 的顺序；没有时为空切片）。第一次调用时读目录、算摘要（之后用记下的）。
func (s *Store) Manifest() (string, []File) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.loadLocked()
	return s.version, append(make([]File, 0, len(s.files)), s.files...)
}

func (s *Store) logError(msg string, args ...any) {
	if s.Log != nil {
		s.Log.Error(msg, args...)
	}
}

func (s *Store) loadLocked() {
	if s.loaded {
		return
	}
	s.loaded, s.version, s.files, s.stamp = true, s.Fallback, []File{}, map[string]fileStamp{}
	if s.Dir == "" {
		return
	}
	if raw, err := readSmall(filepath.Join(s.Dir, "VERSION")); err == nil {
		if v := strings.TrimSpace(string(raw)); v != "" {
			s.version = v
		}
	}
	present := false
	for _, n := range Names {
		if _, err := os.Stat(filepath.Join(s.Dir, n.Name)); err == nil {
			present = true
		}
	}
	if !present {
		return // 这一版没有带客户端（目录不存在、或者里面没有这几个文件）
	}
	sums, err := readSums(filepath.Join(s.Dir, "SHA256SUMS"))
	if err != nil {
		s.logError("命令行客户端：读不了 SHA256SUMS，不提供下载", "dir", s.Dir, "error", err.Error())
		return
	}
	for _, n := range Names {
		f, ok := s.check(n, sums)
		if ok {
			s.files = append(s.files, f)
		}
	}
}

// check 算一个文件的摘要和 SHA256SUMS 对，记下大小和修改时间。文件不在的不提供、不记 ERROR（这一版没带它）。
func (s *Store) check(n File, sums map[string]string) (File, bool) {
	p := filepath.Join(s.Dir, n.Name)
	st, err := os.Stat(p)
	if errors.Is(err, fs.ErrNotExist) {
		return File{}, false
	}
	if err != nil || !st.Mode().IsRegular() {
		s.logError("命令行客户端：读不了，不提供下载", "file", n.Name, "error", fmt.Sprint(err))
		return File{}, false
	}
	want, listed := sums[n.Name]
	if !listed {
		s.logError("命令行客户端：SHA256SUMS 里没有它，不提供下载", "file", n.Name)
		return File{}, false
	}
	got, size, err := hashFile(p)
	if err != nil {
		s.logError("命令行客户端：读不了，不提供下载", "file", n.Name, "error", err.Error())
		return File{}, false
	}
	if got != want {
		s.logError("命令行客户端：和 SHA256SUMS 对不上，不提供下载", "file", n.Name, "sha256", got, "sha256sums", want)
		return File{}, false
	}
	s.stamp[n.Name] = fileStamp{size: size, mod: st.ModTime()}
	n.Size, n.SHA256 = size, got
	return n, true
}

// Open 打开能下载的文件 name（只认 Names 里的、摘要对得上的）。文件在算过摘要之后被换过（大小或修改时间变了）就重算、重对，
// 对不上就不给（记 ERROR）。返回的文件由调用方关。
func (s *Store) Open(name string) (*os.File, File, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.loadLocked()
	idx := -1
	for i, f := range s.files {
		if f.Name == name {
			idx = i
		}
	}
	if idx < 0 {
		return nil, File{}, false
	}
	meta := s.files[idx]
	fh, err := os.Open(filepath.Join(s.Dir, name))
	if err != nil {
		s.logError("命令行客户端：打不开", "file", name, "error", err.Error())
		return nil, File{}, false
	}
	st, err := fh.Stat()
	if err == nil && st.Size() == s.stamp[name].size && st.ModTime().Equal(s.stamp[name].mod) {
		return fh, meta, true
	}
	fh.Close()
	// 被换过：重读 SHA256SUMS、重算这一个。
	sums, err := readSums(filepath.Join(s.Dir, "SHA256SUMS"))
	if err == nil {
		if f, ok := s.check(Names[nameIndex(name)], sums); ok {
			s.files[idx] = f
			if fh, err := os.Open(filepath.Join(s.Dir, name)); err == nil {
				return fh, f, true
			}
		}
	} else {
		s.logError("命令行客户端：读不了 SHA256SUMS，不提供下载", "dir", s.Dir, "error", err.Error())
	}
	s.files = append(s.files[:idx], s.files[idx+1:]...)
	return nil, File{}, false
}

func nameIndex(name string) int {
	for i, n := range Names {
		if n.Name == name {
			return i
		}
	}
	return -1
}

func readSmall(p string) ([]byte, error) {
	f, err := os.Open(p)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(io.LimitReader(f, maxSums))
}

// readSums 读 sha256sum 的标准格式："<64 位十六进制>  <文件名>"（二进制模式的 "*文件名" 也认）。格式不对的行不认。
func readSums(p string) (map[string]string, error) {
	raw, err := readSmall(p)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	sc := bufio.NewScanner(strings.NewReader(string(raw)))
	for sc.Scan() {
		line := strings.TrimRight(sc.Text(), "\r")
		sum, name, ok := strings.Cut(line, " ")
		if !ok || len(sum) != 64 {
			continue
		}
		if _, err := hex.DecodeString(sum); err != nil {
			continue
		}
		name = strings.TrimPrefix(strings.TrimPrefix(name, " "), "*")
		out[name] = strings.ToLower(sum)
	}
	return out, nil
}

func hashFile(p string) (string, int64, error) {
	f, err := os.Open(p)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}
