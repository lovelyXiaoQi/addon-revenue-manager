package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"path"
	"strings"
	"sync"
	"time"
)

// Frontend 提供编译好的前端文件，并保证没登录的浏览器只拿得到登录页。
//
// 没有会话时：任何地址都返回登录页，应用自己的脚本和样式（里面写着每个页面和功能的名字）也一样——和不存在的地址
// 回应完全相同，看不出哪些文件存在；只有登录页用到的那几个文件能取到。有会话时：真实存在的文件原样返回，其余地址返回 index.html，
// 这样 /payments 这类前端路由刷新后还在。/api 下的地址不归它管（服务器在前面就分走了），万一走到这里也只回 404。
//
// Live 为真时（ARRIS_FRONTEND_DIST 开发、联调模式：前端目录在盘上，重新构建会换掉它）每个请求都重新读两个页面和清单，换了
// 前端不用重启；读不全（构建到一半）时用上一次读全的。编译进程序的那份不变，只在创建时读一次。
type Frontend struct {
	files      fs.FS
	hasSession func(*http.Request) bool
	Live       bool

	mu    sync.RWMutex
	pages frontendPages
}

// frontendPages 是从前端目录读出来的两个页面和登录页能取的文件。
type frontendPages struct {
	index  []byte
	login  []byte
	public map[string]bool // 登录页及其依赖
}

type manifestChunk struct {
	File           string   `json:"file"`
	CSS            []string `json:"css"`
	Assets         []string `json:"assets"`
	Imports        []string `json:"imports"`
	DynamicImports []string `json:"dynamicImports"`
}

// NewFrontend 读取 files（前端构建产物的根目录）。缺少 index.html、login.html 或 Vite 清单时报错。
func NewFrontend(files fs.FS, hasSession func(*http.Request) bool) (*Frontend, error) {
	pages, err := loadFrontendPages(files)
	if err != nil {
		return nil, err
	}
	return &Frontend{files: files, hasSession: hasSession, pages: pages}, nil
}

// current 是这一次请求用的页面：Live 时重新读一遍（读不全就用上一次的）。
func (f *Frontend) current() frontendPages {
	if f.Live {
		if fresh, err := loadFrontendPages(f.files); err == nil {
			f.mu.Lock()
			f.pages = fresh
			f.mu.Unlock()
			return fresh
		}
	}
	f.mu.RLock()
	defer f.mu.RUnlock()
	return f.pages
}

func loadFrontendPages(files fs.FS) (frontendPages, error) {
	index, err := fs.ReadFile(files, "index.html")
	if err != nil {
		return frontendPages{}, fmt.Errorf("前端文件不完整，缺少 index.html: %w", err)
	}
	login, err := fs.ReadFile(files, "login.html")
	if err != nil {
		return frontendPages{}, fmt.Errorf("前端文件不完整，缺少 login.html: %w", err)
	}
	raw, err := fs.ReadFile(files, ".vite/manifest.json")
	if err != nil {
		return frontendPages{}, fmt.Errorf("前端文件不完整，缺少 .vite/manifest.json（构建时要打开 manifest）: %w", err)
	}
	var manifest map[string]manifestChunk
	if err := json.Unmarshal(raw, &manifest); err != nil {
		return frontendPages{}, fmt.Errorf("解析前端清单: %w", err)
	}
	if _, ok := manifest["login.html"]; !ok {
		return frontendPages{}, errors.New("前端清单里没有 login.html 这个入口")
	}
	// 从登录页入口出发，把它加载的脚本、样式和静态资源都算作"公开"。按需加载的块（dynamicImports）
	// 也是登录页自己会去取的，一并算上，否则登录页用了懒加载就会在没登录时 404。
	public := map[string]bool{}
	seen := map[string]bool{}
	pending := []string{"login.html"}
	for len(pending) > 0 {
		key := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		if seen[key] {
			continue
		}
		seen[key] = true
		chunk, ok := manifest[key]
		if !ok {
			continue
		}
		public[chunk.File] = true
		for _, f := range chunk.CSS {
			public[f] = true
		}
		for _, f := range chunk.Assets {
			public[f] = true
		}
		pending = append(pending, chunk.Imports...)
		pending = append(pending, chunk.DynamicImports...)
	}
	delete(public, "login.html")
	delete(public, "index.html")
	return frontendPages{index: index, login: login, public: public}, nil
}

// 明确列出用到的类型，不依赖操作系统的 MIME 表（Windows 上那张表来自注册表，不可靠）。
var contentTypes = map[string]string{
	".html":  "text/html; charset=utf-8",
	".js":    "text/javascript; charset=utf-8",
	".mjs":   "text/javascript; charset=utf-8",
	".css":   "text/css; charset=utf-8",
	".json":  "application/json",
	".svg":   "image/svg+xml",
	".png":   "image/png",
	".jpg":   "image/jpeg",
	".jpeg":  "image/jpeg",
	".gif":   "image/gif",
	".webp":  "image/webp",
	".avif":  "image/avif",
	".ico":   "image/x-icon",
	".woff2": "font/woff2",
	".woff":  "font/woff",
	".ttf":   "font/ttf",
	".otf":   "font/otf",
	".txt":   "text/plain; charset=utf-8",
	".map":   "application/json",
}

func (f *Frontend) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}
	pages := f.current()
	name := strings.TrimPrefix(path.Clean("/"+r.URL.Path), "/")
	if name == "api" || strings.HasPrefix(name, "api/") {
		writeError(w, errNoSuchAPI())
		return
	}
	for _, part := range strings.Split(name, "/") {
		if strings.HasPrefix(part, ".") {
			http.NotFound(w, r) // 例如 .vite/manifest.json：它列着每一个源文件
			return
		}
	}
	// 两个页面只按会话决定给哪个。比较时不分大小写：开发时用的目录在 Windows 上不分大小写，
	// /INDEX.HTML 也能取到 index.html 这个文件。
	if name != "" && !strings.EqualFold(name, "index.html") && !strings.EqualFold(name, "login.html") {
		if info, err := fs.Stat(f.files, name); err == nil && info.Mode().IsRegular() {
			// 没有会话时，存在但不公开的文件和不存在的地址一样给登录页：以前回 404，从回应上就分得出哪些文件存在。
			if pages.public[name] || f.hasSession(r) {
				f.serveFile(w, r, name, info.ModTime(), pages.public[name])
				return
			}
		}
	}
	// 同一个地址，有没有会话返回的内容不同，所以绝不能缓存。
	page := pages.login
	if f.hasSession(r) {
		page = pages.index
	}
	w.Header().Set("Content-Type", contentTypes[".html"])
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	if r.Method == http.MethodGet {
		_, _ = w.Write(page)
	}
}

// serveFile 返回一个文件。调用方已经确认它是公开的，或者请求带着会话。
func (f *Frontend) serveFile(w http.ResponseWriter, r *http.Request, name string, modTime time.Time, isPublic bool) {
	// 只有文件名带哈希的构建产物（assets/ 下）才能长期缓存；favicon 这类固定名字的文件短一些。
	cache := "max-age=3600"
	if strings.HasPrefix(name, "assets/") {
		cache = "max-age=31536000, immutable"
	}
	if isPublic {
		cache = "public, " + cache
	} else {
		cache = "private, " + cache
	}
	file, err := f.files.Open(name)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer file.Close()
	contentType, ok := contentTypes[strings.ToLower(path.Ext(name))]
	if !ok {
		contentType = "application/octet-stream"
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Cache-Control", cache)
	if seeker, ok := file.(io.ReadSeeker); ok {
		http.ServeContent(w, r, "", modTime, seeker)
		return
	}
	w.WriteHeader(http.StatusOK)
	if r.Method == http.MethodGet {
		_, _ = io.Copy(w, file)
	}
}
