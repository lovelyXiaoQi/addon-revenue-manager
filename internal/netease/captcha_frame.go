package netease

import (
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"strings"
)

// captchaShim：不透明来源的页面没有存储，读写 document.cookie 会抛错，而易盾的脚本两样都要用，
// 所以给它内存里的替身。
const captchaShim = `
(() => {
  const memory = () => {
    const items = new Map()
    return {
      getItem: k => (items.has(String(k)) ? items.get(String(k)) : null),
      setItem: (k, v) => { items.set(String(k), String(v)) },
      removeItem: k => { items.delete(String(k)) },
      clear: () => items.clear(),
      key: i => [...items.keys()][i] ?? null,
      get length() { return items.size },
    }
  }
  for (const name of ['localStorage', 'sessionStorage']) {
    try { void window[name].length } catch { Object.defineProperty(window, name, { configurable: true, value: memory() }) }
  }
  let jar = ''
  try { void document.cookie } catch {
    Object.defineProperty(document, 'cookie', {
      configurable: true,
      get: () => jar,
      set: value => {
        const pair = String(value).split(';')[0]
        const name = pair.split('=')[0]
        jar = jar.split('; ').filter(c => c && c.split('=')[0] !== name).concat(pair).join('; ')
      },
    })
  }
})()
`

// captchaInitTemplate 是初始化易盾的脚本：kind 和 id 不从 location.search 读，
// 而是校验过后直接写进脚本（脚本的 hash 随之变化，CSP 按实际输出计算）。
const captchaInitTemplate = `
(() => {
  const kind = '{{KIND}}'
  const smart = kind === 'smart'
  const send = message => parent.postMessage(Object.assign({ source: 'netease-captcha' }, message), '*')
  if (typeof window.initNECaptcha !== 'function') return send({ type: 'error' })
  const config = {
    captchaId: '{{ID}}',
    element: smart ? '#trigger' : '#captcha',
    mode: smart ? 'bind' : 'embed',
    width: 320,
    protocol: 'https',
    // The servers NetEase's own login page points the widget at.
    apiServer: ['webzjcaptcha.reg.163.com', 'c.dun.163yun.com'],
    staticServer: ['cstaticdun.126.net'],
    wmServerConfig: { configServer: 'webzjac.reg.163.com', apiServer: 'webzjac.reg.163.com', staticServer: 'acstatic-dun.126.net' },
    timeout: 20000,
    feedbackEnable: false,
    onVerify: (err, data) => send(err || !data || !data.validate ? { type: 'failed' } : { type: 'validate', validate: data.validate }),
  }
  if (!smart) config.captchaType = kind === 'slide' ? 2 : 3
  window.initNECaptcha(config, instance => {
    send({ type: 'ready' })
    if (smart) instance.verify()
  }, () => send({ type: 'error' }))
})()
`

const (
	captchaStaticHosts = "https://cstaticdun.126.net https://cstaticdun1.126.net"
	captchaAPIHosts    = "https://webzjcaptcha.reg.163.com https://c.dun.163yun.com https://webzjac.reg.163.com"
)

// CaptchaFrame 生成显示易盾验证码的页面（放在设置对话框的 iframe 里）和这个页面专用的 CSP。
// kind 是 CaptchaRequiredError.Kind，captchaID 是它的 CaptchaID（32 位小写十六进制）。
//
// 易盾的脚本要 eval 和一批网易的主机，全站的 CSP 理所当然不给，所以它单独一页：这里的 CSP（加上
// iframe 的 sandbox 属性）让它处在不透明来源里，读不到本站的 Cookie、存储和页面，只能用 postMessage
// 把结果传回父页面：{source: 'netease-captcha', type: 'ready'|'validate'|'failed'|'error', validate?}，
// 目标写 '*'——父页面由 frame-ancestors 'self' 保证是本站。挑战已经不在了的时候给的是 CaptchaExpiredFrame，
// 它送的是 type: 'expired'。
//
// HTTP 层要用返回的 csp 替换全站默认的 Content-Security-Policy，并加上 X-Frame-Options: SAMEORIGIN、
// Cache-Control: no-store、Content-Type: text/html; charset=utf-8。
func CaptchaFrame(kind, captchaID string) (html []byte, csp string, err error) {
	switch kind {
	case CaptchaSlide, CaptchaClick, CaptchaSmart:
	default:
		return nil, "", errors.New("安全验证类型不对")
	}
	if !isCaptchaID(captchaID) {
		return nil, "", errors.New("安全验证 ID 格式不对")
	}
	initScript := strings.NewReplacer("{{KIND}}", kind, "{{ID}}", captchaID).Replace(captchaInitTemplate)
	page := `<!doctype html>
<html lang="zh-CN">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<style>html, body { margin: 0; background: transparent; }</style>
</head>
<body>
<div id="captcha"></div>
<button id="trigger" type="button" hidden></button>
<script>` + captchaShim + `</script>
<script src="https://cstaticdun.126.net/load.min.js"></script>
<script>` + initScript + `</script>
</body>
</html>
`
	csp = strings.Join([]string{
		"default-src 'none'",
		"script-src " + scriptHash(captchaShim) + " " + scriptHash(initScript) + " 'unsafe-eval' " +
			captchaStaticHosts + " " + captchaAPIHosts + " https://acstatic-dun.126.net",
		"style-src 'unsafe-inline' " + captchaStaticHosts,
		"img-src data: https://necaptcha.nosdn.127.net " + captchaStaticHosts,
		"font-src " + captchaStaticHosts,
		"connect-src " + captchaAPIHosts,
		"base-uri 'none'",
		"form-action 'none'",
		"frame-ancestors 'self'",
		// 即使有人单独打开这一页（不在对话框的 sandbox iframe 里），它也处在不透明来源里。
		"sandbox allow-scripts",
	}, "; ")
	return []byte(page), csp, nil
}

// captchaExpiredScript 告诉父页面这道验证已经不在了（消息的格式同验证码页，多一种类型 expired）。
const captchaExpiredScript = `parent.postMessage({ source: 'netease-captcha', type: 'expired' }, '*')`

// CaptchaExpiredFrame 是挑战不存在、已过期或不是自己发起的时候验证码页给的那一页：很小的一页 HTML，上面一句
// "安全验证已过期"，并用与验证码页相同的方式通知父页面：{source: 'netease-captcha', type: 'expired'}。
// 内容是固定的，三种情况一字不差（试探不出别人的挑战）。
//
// 它的 CSP 比验证码页紧得多：只放行这一段内联脚本（按哈希），不加载任何东西（没有外部脚本、样式、图片、字体、
// 连接），不许表单、不许改 base，只能被本站页面嵌入（frame-ancestors 'self'），单独打开也处在不透明来源里
// （sandbox allow-scripts）。HTTP 层的用法同 CaptchaFrame：替换全站默认的 Content-Security-Policy，加上
// X-Frame-Options: SAMEORIGIN、Cache-Control: no-store、Content-Type: text/html; charset=utf-8。
func CaptchaExpiredFrame() (html []byte, csp string) {
	page := `<!doctype html>
<html lang="zh-CN">
<head>
<meta charset="utf-8">
<title>安全验证已过期</title>
</head>
<body>
<p>安全验证已过期</p>
<script>` + captchaExpiredScript + `</script>
</body>
</html>
`
	csp = strings.Join([]string{
		"default-src 'none'",
		"script-src " + scriptHash(captchaExpiredScript),
		"base-uri 'none'",
		"form-action 'none'",
		"frame-ancestors 'self'",
		"sandbox allow-scripts",
	}, "; ")
	return []byte(page), csp
}

// scriptHash 是 CSP 里放行一段内联脚本用的 'sha256-…'。
func scriptHash(script string) string {
	sum := sha256.Sum256([]byte(script))
	return "'sha256-" + base64.StdEncoding.EncodeToString(sum[:]) + "'"
}

// isCaptchaID：易盾的 id 是 32 位小写十六进制（大写不认）。它会被写进脚本，所以校验要严。
func isCaptchaID(id string) bool {
	if len(id) != 32 {
		return false
	}
	for i := 0; i < len(id); i++ {
		if c := id[i]; !('0' <= c && c <= '9' || 'a' <= c && c <= 'f') {
			return false
		}
	}
	return true
}
