package netease

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"
)

// sessionCookieName 是开发者平台认的登录 Cookie。
const sessionCookieName = "NTES_SESS"

// pastedCookieDomain 是粘贴进来的 Cookie 统一挂的域：开发者平台和登录服务都在 163.com 下。
const pastedCookieDomain = ".163.com"

type cookie struct {
	Name  string `json:"name"`
	Value string `json:"value"`
	// Domain 沿用 cookiejar 的写法：".163.com" 表示该域及其子域；不带点表示只发给这一台主机（host-only）。
	Domain  string `json:"domain"`
	Path    string `json:"path"`
	Expires int64  `json:"expires"` // Unix 秒；0 表示会话 Cookie（浏览器关掉就没了）
	Secure  bool   `json:"secure"`
}

func (c cookie) expired(now int64) bool { return c.Expires != 0 && c.Expires <= now }

func (c cookie) sameKey(o cookie) bool {
	return c.Name == o.Name && c.Domain == o.Domain && c.Path == o.Path
}

// Session 是一个网易账号的 Cookie 罐，按浏览器的规则（RFC 6265）收下 Set-Cookie、按域和路径带出 Cookie。
//
// 它的内容等同于账号的登录凭据：要持久化请用 MarshalJSON 并加密保存。
// String、GoString、LogValue 只显示 Cookie 的个数，打印或写日志不会泄露 Cookie 的值。
// 可以被多个 goroutine 同时使用。
type Session struct {
	mu      sync.Mutex
	cookies []cookie
	changed bool
}

// Changed 报告自上次 ResetChanged（或解码、新建）以来罐里的 Cookie 有没有变：新增、改值、
// 改过期时间、删除（包括发请求前清掉已过期的）都算。变了就该把会话重新存一次。
func (s *Session) Changed() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.changed
}

// ResetChanged 在调用方把会话存好之后调用。
func (s *Session) ResetChanged() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.changed = false
}

// Has 报告罐里有没有叫 name 且值不为空的 Cookie（不论域和路径，也不看是否已过期）。
func (s *Session) Has(name string) bool {
	return s.value(name) != ""
}

// Persistent 返回“设备 Cookie”：带过期时间、浏览器关掉后还会留着的那些，NTES_SESS 除外。
// 下次登录时把它们带上，网易会把这次登录当成同一台设备回来，少出验证码；
// 旧的 NTES_SESS 绝不带——只有本次登录新种下的才算登录成功。
func (s *Session) Persistent() *Session {
	out := &Session{}
	if s == nil {
		return out
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, c := range s.cookies {
		if c.Expires != 0 && c.Name != sessionCookieName {
			out.cookies = append(out.cookies, c)
		}
	}
	return out
}

type sessionJSON struct {
	Cookies []cookie `json:"cookies"`
}

// MarshalJSON 输出 {"cookies":[{name,value,domain,path,expires,secure}]}。输出里有 Cookie 的值，要加密保存。
func (s *Session) MarshalJSON() ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	list := s.cookies
	if list == nil {
		list = []cookie{}
	}
	return json.Marshal(sessionJSON{Cookies: list})
}

// UnmarshalJSON 读回 MarshalJSON 的输出，并把 Changed 清零。
func (s *Session) UnmarshalJSON(b []byte) error {
	var v sessionJSON
	if err := json.Unmarshal(b, &v); err != nil {
		return errors.New("网易会话数据格式不对")
	}
	for i, c := range v.Cookies {
		if !validCookie(c) {
			return fmt.Errorf("网易会话数据里第 %d 个 Cookie 无效", i+1)
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cookies = v.Cookies
	s.changed = false
	return nil
}

func (s *Session) count() int {
	if s == nil {
		return 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.cookies)
}

// String 只显示 Cookie 的个数。
func (s *Session) String() string {
	return fmt.Sprintf("网易会话（%d 个 Cookie）", s.count())
}

// GoString 让 %#v 也只显示个数。
func (s *Session) GoString() string {
	return fmt.Sprintf("&netease.Session{%d cookies}", s.count())
}

// LogValue（slog.LogValuer）让 slog 只记个数。
func (s *Session) LogValue() slog.Value {
	return slog.GroupValue(slog.Int("cookies", s.count()))
}

// value 返回第一个叫 name 且值不为空的 Cookie 的值。
func (s *Session) value(name string) string {
	if s == nil {
		return ""
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, c := range s.cookies {
		if c.Name == name && c.Value != "" {
			return c.Value
		}
	}
	return ""
}

// header 返回发往 u 的请求该带的 Cookie 头；顺带清掉已过期的 Cookie。
// u 是网易的真实地址（见 Client.route），不是测试服务器的地址。
func (s *Session) header(u *url.URL, now time.Time) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.purgeLocked(now.Unix())
	host := canonicalHost(u)
	path := requestPath(u)
	https := strings.EqualFold(u.Scheme, "https")
	var matched []cookie
	for _, c := range s.cookies {
		if domainMatch(c.Domain, host) && pathMatch(c.Path, path) && (!c.Secure || https) {
			matched = append(matched, c)
		}
	}
	// RFC 6265 §5.4：路径长的在前，同样长的按创建先后。
	slices.SortStableFunc(matched, func(a, b cookie) int { return len(b.Path) - len(a.Path) })
	parts := make([]string, len(matched))
	for i, c := range matched {
		parts[i] = c.Name + "=" + c.Value
	}
	return strings.Join(parts, "; ")
}

func (s *Session) purgeLocked(now int64) {
	kept := s.cookies[:0]
	for _, c := range s.cookies {
		if c.expired(now) {
			s.changed = true
			continue
		}
		kept = append(kept, c)
	}
	clear(s.cookies[len(kept):])
	s.cookies = kept
}

// store 按浏览器的规则收下响应里的 Set-Cookie。u 同 header。
func (s *Session) store(u *url.URL, h http.Header, now time.Time) {
	lines := h.Values("Set-Cookie")
	if len(lines) == 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, line := range lines {
		hc, err := http.ParseSetCookie(line)
		if err != nil {
			continue
		}
		c, remove, ok := fromSetCookie(hc, u, now)
		if !ok {
			continue
		}
		if remove {
			s.removeLocked(c)
		} else {
			s.putLocked(c)
		}
	}
}

// putLocked 存一个 Cookie：同名同域同路径的原位替换（保留原来的先后次序），否则追加。
func (s *Session) putLocked(c cookie) {
	for i := range s.cookies {
		if s.cookies[i].sameKey(c) {
			if s.cookies[i] != c {
				s.cookies[i] = c
				s.changed = true
			}
			return
		}
	}
	s.cookies = append(s.cookies, c)
	s.changed = true
}

func (s *Session) removeLocked(c cookie) {
	for i := range s.cookies {
		if s.cookies[i].sameKey(c) {
			s.cookies = slices.Delete(s.cookies, i, i+1)
			s.changed = true
			return
		}
	}
}

// fromSetCookie 把一行 Set-Cookie 换成罐里的 Cookie（RFC 6265 §5.3 的简化版，不查公共后缀表）。
// remove 为真表示这行是在删除同名 Cookie（Max-Age<=0 或 Expires 已过）；ok 为假表示这行要忽略。
func fromSetCookie(hc *http.Cookie, u *url.URL, now time.Time) (c cookie, remove, ok bool) {
	host := canonicalHost(u)
	c = cookie{Name: hc.Name, Value: hc.Value, Secure: hc.Secure}
	if hc.Quoted {
		// net/http 去掉了值两边的引号；浏览器会原样带回带引号的值。
		c.Value = `"` + c.Value + `"`
	}

	domain := strings.ToLower(strings.TrimPrefix(hc.Domain, "."))
	switch {
	case domain == "":
		c.Domain = host // 没写 Domain：只发给这台主机
	case !strings.Contains(domain, ".") || !(host == domain || strings.HasSuffix(host, "."+domain)):
		// 不许给别人的域或顶级域（"com"）种 Cookie。
		return c, false, false
	default:
		c.Domain = "." + domain
	}

	if strings.HasPrefix(hc.Path, "/") {
		c.Path = hc.Path
	} else {
		c.Path = defaultPath(requestPath(u))
	}

	switch {
	case hc.MaxAge < 0: // net/http 把 Max-Age=0 和负数都记成 -1
		return c, true, true
	case hc.MaxAge > 0:
		c.Expires = now.Unix() + int64(hc.MaxAge)
	default:
		exp := hc.Expires
		if exp.IsZero() && hc.RawExpires != "" {
			exp = parseCookieDate(hc.RawExpires)
		}
		if !exp.IsZero() {
			if !exp.After(now) {
				return c, true, true
			}
			c.Expires = exp.Unix()
		}
	}
	if !validCookie(c) {
		return c, false, false
	}
	return c, false, true
}

// parseCookieDate 补上 net/http 不认的几种 Expires 写法（两位年份、RFC 850、asctime、一位数的日）。
// 解析不了就当会话 Cookie，和浏览器忽略坏 Expires 的做法一致。
func parseCookieDate(s string) time.Time {
	for _, layout := range []string{
		"Mon, 02-Jan-06 15:04:05 MST",
		"Monday, 02-Jan-06 15:04:05 MST",
		"Mon, 2 Jan 2006 15:04:05 MST",
		"Mon, 2-Jan-2006 15:04:05 MST",
		time.ANSIC,
	} {
		if t, err := time.Parse(layout, strings.TrimSpace(s)); err == nil {
			return t.UTC()
		}
	}
	return time.Time{}
}

func canonicalHost(u *url.URL) string {
	return strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
}

func requestPath(u *url.URL) string {
	if p := u.EscapedPath(); p != "" {
		return p
	}
	return "/"
}

// defaultPath 是 RFC 6265 §5.1.4 的默认路径：请求路径去掉最后一段。
func defaultPath(p string) string {
	if !strings.HasPrefix(p, "/") {
		return "/"
	}
	i := strings.LastIndexByte(p, '/')
	if i == 0 {
		return "/"
	}
	return p[:i]
}

func domainMatch(cookieDomain, host string) bool {
	if d, ok := strings.CutPrefix(cookieDomain, "."); ok {
		return host == d || strings.HasSuffix(host, "."+d)
	}
	return host == cookieDomain
}

// pathMatch 是 RFC 6265 §5.1.4 的路径匹配。
func pathMatch(cookiePath, reqPath string) bool {
	if cookiePath == reqPath {
		return true
	}
	if !strings.HasPrefix(reqPath, cookiePath) {
		return false
	}
	return strings.HasSuffix(cookiePath, "/") || reqPath[len(cookiePath)] == '/'
}

// validCookie 防止坏数据（尤其是含分号、换行的值）被拼进 Cookie 请求头。
func validCookie(c cookie) bool {
	if !isToken(c.Name) || !validCookieValue(c.Value) || c.Expires < 0 {
		return false
	}
	d := strings.TrimPrefix(c.Domain, ".")
	if d == "" {
		return false
	}
	for i := 0; i < len(d); i++ {
		b := d[i]
		if !('a' <= b && b <= 'z' || '0' <= b && b <= '9' || b == '-' || b == '.') {
			return false
		}
	}
	if !strings.HasPrefix(c.Path, "/") {
		return false
	}
	for i := 0; i < len(c.Path); i++ {
		if b := c.Path[i]; b <= ' ' || b >= 0x7f || b == ';' {
			return false
		}
	}
	return true
}

func validCookieValue(v string) bool {
	for i := 0; i < len(v); i++ {
		if b := v[i]; b < ' ' || b >= 0x7f || b == ';' {
			return false
		}
	}
	return true
}

// isToken 判断 RFC 7230 的 token（Cookie 名的合法字符）。
func isToken(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		b := s[i]
		switch {
		case 'a' <= b && b <= 'z', 'A' <= b && b <= 'Z', '0' <= b && b <= '9':
		case strings.IndexByte("!#$%&'*+-.^_`|~", b) >= 0:
		default:
			return false
		}
	}
	return true
}

// ───────────────────────── 粘贴的 Cookie ─────────────────────────

const maxPastedCookie = 16 << 10

// SessionFromCookieHeader 把管理员从浏览器里复制来的 Cookie 变成会话。认这几种写法：
//
//   - 请求头的值："NTES_SESS=…; P_INFO=…"，可以带 "Cookie:" 前缀；
//   - 一行或多行 "Set-Cookie: NTES_SESS=…; Domain=…; Path=/"（Domain、Path、Expires 等属性会跳过）；
//   - 只有 NTES_SESS 的值本身（不含分号和空白，"=" 只能出现在末尾当填充）。
//
// 所有 Cookie 都挂在 .163.com、路径 /、不过期。错误信息里不会出现粘贴的内容。
func SessionFromCookieHeader(header string) (*Session, error) {
	if len(header) > maxPastedCookie {
		return nil, errors.New("粘贴的 Cookie 太长")
	}
	s := &Session{}
	seen := map[string]bool{}
	for _, line := range strings.FieldsFunc(header, func(r rune) bool { return r == '\n' || r == '\r' }) {
		line = trimHeaderName(strings.TrimSpace(line))
		for _, part := range strings.Split(line, ";") {
			name, value, ok := strings.Cut(strings.TrimSpace(part), "=")
			if !ok {
				continue // HttpOnly、Secure 这类不带值的属性
			}
			name, value = strings.TrimSpace(name), strings.TrimSpace(value)
			if name == "" || isCookieAttribute(name) || seen[name] {
				continue
			}
			if !isToken(name) || !validCookieValue(value) {
				if name == sessionCookieName {
					return nil, errors.New("Cookie 里的 NTES_SESS 格式不对")
				}
				continue
			}
			seen[name] = true // 同名的只认第一个：请求头里路径更具体的排在前面
			s.cookies = append(s.cookies, cookie{Name: name, Value: value, Domain: pastedCookieDomain, Path: "/"})
		}
	}
	if s.Has(sessionCookieName) {
		return s, nil
	}
	if bare := strings.TrimSpace(header); isBareToken(bare) {
		return &Session{cookies: []cookie{{Name: sessionCookieName, Value: bare, Domain: pastedCookieDomain, Path: "/"}}}, nil
	}
	return nil, errors.New("Cookie 里没有 NTES_SESS")
}

func trimHeaderName(line string) string {
	for _, prefix := range []string{"set-cookie:", "cookie:"} {
		if len(line) >= len(prefix) && strings.EqualFold(line[:len(prefix)], prefix) {
			return strings.TrimSpace(line[len(prefix):])
		}
	}
	return line
}

func isCookieAttribute(name string) bool {
	switch strings.ToLower(name) {
	case "domain", "path", "expires", "max-age", "httponly", "secure", "samesite",
		"priority", "partitioned", "comment", "version":
		return true
	}
	return false
}

// isBareToken：整串只是一个 Cookie 值——没有分号和空白，"=" 只出现在末尾（base64 填充）。
func isBareToken(s string) bool {
	body := strings.TrimRight(s, "=")
	if body == "" || strings.Contains(body, "=") || strings.ContainsAny(s, "; \t") {
		return false
	}
	return validCookieValue(s)
}
