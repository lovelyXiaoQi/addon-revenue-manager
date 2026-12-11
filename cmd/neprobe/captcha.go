package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"mime"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"arris/internal/netease"
)

// captchaServer 是登录模式遇到验证码时临时起的本机页面：只监听 127.0.0.1，父页面里放一个带 sandbox 的
// iframe 显示易盾验证码（netease.CaptchaFrame），验证码页用 postMessage 把结果传回父页面，父页面再
// 提交给 /submit。
//
// 防别的网页冒充提交：/submit 要带启动时随机生成、只嵌在父页面里的令牌（别的网站读不到本机页面的内容），
// 还要是同源的 JSON 请求；Host 必须是 127.0.0.1:端口（防 DNS 重绑定）；只认来自本机的连接。
type captchaServer struct {
	srv     *http.Server
	addr    string // 127.0.0.1:端口
	token   string
	timeout time.Duration

	mu       sync.Mutex
	round    int // 当前这道验证是第几次；0 表示还没有
	kind, id string
	answered bool
	results  chan captchaResult
}

type captchaResult struct {
	round    int
	validate string
}

const (
	maxSubmitBody  = 8 << 10
	maxValidateLen = 4096
)

func startCaptchaServer(timeout time.Duration) (*captchaServer, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("没能在本机开验证码页面：%w", err)
	}
	var buf [32]byte
	if _, err := rand.Read(buf[:]); err != nil {
		ln.Close()
		return nil, err
	}
	s := &captchaServer{addr: ln.Addr().String(), token: hex.EncodeToString(buf[:]), timeout: timeout, results: make(chan captchaResult, 1)}
	mux := http.NewServeMux()
	mux.HandleFunc("/", s.handlePage)
	mux.HandleFunc("/frame", s.handleFrame)
	mux.HandleFunc("/submit", s.handleSubmit)
	s.srv = &http.Server{Handler: s.guard(mux), ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 30 * time.Second}
	go s.srv.Serve(ln)
	return s, nil
}

// URL 是给负责人在浏览器里打开的地址。
func (s *captchaServer) URL() string { return "http://" + s.addr + "/" }

// Close 关掉页面服务。
func (s *captchaServer) Close() error {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	return s.srv.Shutdown(ctx)
}

// Ask 换上一道新的验证，等负责人在浏览器里做完、页面把结果交上来。ready（可为 nil）在页面准备好之后被调用。
// 超时、ctx 取消时返回错误。
func (s *captchaServer) Ask(ctx context.Context, kind, id string, round int, ready func(url string)) (string, error) {
	if _, _, err := netease.CaptchaFrame(kind, id); err != nil {
		return "", err
	}
	s.mu.Lock()
	s.round, s.kind, s.id, s.answered = round, kind, id, false
	s.mu.Unlock()
	select { // 清掉上一道题留下的结果
	case <-s.results:
	default:
	}
	if ready != nil {
		ready(s.URL())
	}
	timer := time.NewTimer(s.timeout)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-timer.C:
			return "", fmt.Errorf("等了 %s 没有收到验证结果", waitText(s.timeout))
		case r := <-s.results:
			if r.round == round {
				return r.validate, nil
			}
		}
	}
}

func waitText(d time.Duration) string {
	if d >= time.Minute && d%time.Minute == 0 {
		return fmt.Sprintf("%d 分钟", int(d/time.Minute))
	}
	return d.String()
}

// guard 是所有请求都要过的检查，以及都要带的响应头。
func (s *captchaServer) guard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host, _, _ := net.SplitHostPort(r.RemoteAddr)
		if ip := net.ParseIP(host); ip == nil || !ip.IsLoopback() {
			http.Error(w, "只接受这台电脑自己的请求", http.StatusForbidden)
			return
		}
		if r.Host != s.addr {
			// 别的网站把自己的域名解析到 127.0.0.1 时，浏览器发来的 Host 是它的域名。
			http.Error(w, "地址不对，请用命令行里给出的地址打开", http.StatusForbidden)
			return
		}
		h := w.Header()
		h.Set("Cache-Control", "no-store")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Cross-Origin-Resource-Policy", "same-origin")
		next.ServeHTTP(w, r)
	})
}

func (s *captchaServer) current() (round int, kind, id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.round, s.kind, s.id
}

// parentScript 是父页面的脚本：收验证码页的 postMessage，把结果连同令牌交给 /submit。
// 令牌和第几次验证放在 meta 里，脚本本身不变，CSP 的 hash 也就不变。
const parentScript = `
(() => {
  const meta = name => document.querySelector('meta[name="' + name + '"]').content
  const token = meta('neprobe-token')
  const round = Number(meta('neprobe-round'))
  const frame = document.getElementById('captcha')
  const status = document.getElementById('status')
  let sent = false
  window.addEventListener('message', event => {
    if (event.source !== frame.contentWindow) return
    const data = event.data
    if (!data || data.source !== 'netease-captcha') return
    if (data.type === 'ready') status.textContent = '请完成上面的验证。'
    else if (data.type === 'failed') status.textContent = '验证没有通过，请再试一次。'
    else if (data.type === 'error') status.textContent = '验证码加载失败：请检查网络后刷新本页面。'
    else if (data.type === 'validate' && typeof data.validate === 'string' && !sent) {
      sent = true
      status.textContent = '正在提交……'
      fetch('/submit', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ token, round, validate: data.validate }),
      }).then(r => {
        status.textContent = r.ok ? '已提交。请回到命令行窗口看结果，这个页面可以关掉了。' : '提交失败（HTTP ' + r.status + '），请回到命令行窗口看提示。'
      }, () => { status.textContent = '提交失败：neprobe 可能已经结束了。' })
    }
  })
})()
`

func scriptHash(script string) string {
	sum := sha256.Sum256([]byte(script))
	return "'sha256-" + base64.StdEncoding.EncodeToString(sum[:]) + "'"
}

var parentCSP = strings.Join([]string{
	"default-src 'none'",
	"script-src " + scriptHash(parentScript),
	"style-src 'unsafe-inline'",
	"frame-src 'self'",
	"connect-src 'self'",
	"base-uri 'none'",
	"form-action 'none'",
	"frame-ancestors 'none'",
}, "; ")

func kindName(kind string) string {
	switch kind {
	case netease.CaptchaSlide:
		return "滑块验证"
	case netease.CaptchaClick:
		return "点选验证"
	case netease.CaptchaSmart:
		return "智能验证"
	}
	return "验证"
}

func (s *captchaServer) handlePage(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "不支持这种请求", http.StatusMethodNotAllowed)
		return
	}
	round, kind, _ := s.current()
	h := w.Header()
	h.Set("Content-Security-Policy", parentCSP)
	h.Set("X-Frame-Options", "DENY")
	h.Set("Content-Type", "text/html; charset=utf-8")
	if round == 0 {
		io.WriteString(w, `<!doctype html><meta charset="utf-8"><title>neprobe</title><p>现在没有待完成的验证。</p>`)
		return
	}
	page := `<!doctype html>
<html lang="zh-CN">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<meta name="neprobe-token" content="` + s.token + `">
<meta name="neprobe-round" content="` + strconv.Itoa(round) + `">
<title>网易登录验证（neprobe）</title>
<style>body{font-family:system-ui,sans-serif;max-width:42rem;margin:2rem auto;padding:0 1rem;line-height:1.7}iframe{border:1px solid #ddd;width:360px;height:440px}#status{font-weight:600}</style>
</head>
<body>
<h1>网易登录验证</h1>
<p>网易要求先过一道` + html.EscapeString(kindName(kind)) + `（第 ` + strconv.Itoa(round) + ` 次）。请在下面完成，结果会自动交给命令行里的 neprobe。</p>
<iframe id="captcha" sandbox="allow-scripts" src="/frame?round=` + strconv.Itoa(round) + `" title="网易验证码"></iframe>
<p id="status">正在加载验证码……</p>
<script>` + parentScript + `</script>
</body>
</html>
`
	io.WriteString(w, page)
}

func (s *captchaServer) handleFrame(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "不支持这种请求", http.StatusMethodNotAllowed)
		return
	}
	round, kind, id := s.current()
	if round == 0 || r.URL.Query().Get("round") != strconv.Itoa(round) {
		http.Error(w, "这道验证已经过期，请刷新页面", http.StatusConflict)
		return
	}
	page, csp, err := netease.CaptchaFrame(kind, id)
	if err != nil {
		http.Error(w, "验证码参数不对", http.StatusInternalServerError)
		return
	}
	h := w.Header()
	h.Set("Content-Security-Policy", csp)
	h.Set("X-Frame-Options", "SAMEORIGIN")
	h.Set("Content-Type", "text/html; charset=utf-8")
	w.Write(page)
}

func (s *captchaServer) handleSubmit(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "不支持这种请求", http.StatusMethodNotAllowed)
		return
	}
	// 浏览器发跨站请求时一定带 Origin；同源的 fetch 也带。别的网页发来的一律不收。
	if origin := r.Header.Get("Origin"); origin != "" && origin != "http://"+s.addr {
		http.Error(w, "不接受别的网页提交", http.StatusForbidden)
		return
	}
	if site := r.Header.Get("Sec-Fetch-Site"); site != "" && site != "same-origin" {
		http.Error(w, "不接受别的网页提交", http.StatusForbidden)
		return
	}
	// 只收 JSON：跨站的 JSON 请求要先预检，而这里不回 CORS 头，浏览器就不会把它发出来。
	if mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || mt != "application/json" {
		http.Error(w, "格式不对", http.StatusUnsupportedMediaType)
		return
	}
	var body struct {
		Token    string `json:"token"`
		Round    int    `json:"round"`
		Validate string `json:"validate"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, maxSubmitBody)).Decode(&body); err != nil {
		http.Error(w, "格式不对", http.StatusBadRequest)
		return
	}
	if subtle.ConstantTimeCompare([]byte(body.Token), []byte(s.token)) != 1 {
		http.Error(w, "令牌不对", http.StatusForbidden)
		return
	}
	validate := strings.TrimSpace(body.Validate)
	if validate == "" || len(validate) > maxValidateLen {
		http.Error(w, "验证结果不对", http.StatusBadRequest)
		return
	}
	s.mu.Lock()
	stale := body.Round != s.round || s.round == 0 || s.answered
	if !stale {
		s.answered = true
	}
	s.mu.Unlock()
	if stale {
		http.Error(w, "这道验证已经过期或已经交过了，请回到命令行窗口看提示", http.StatusConflict)
		return
	}
	select {
	case s.results <- captchaResult{round: body.Round, validate: validate}:
	default:
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	io.WriteString(w, "已收到")
}
