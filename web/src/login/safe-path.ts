/*
 * 本站地址的校验：从外面拿到的地址（登录页的 ?next=、路由 state 里记下的来处）交给 location.replace
 * 或路由跳转之前都要过这一关。登录页和应用共用，放在 src/login 下（登录页只能引用这里和基础控件）。
 * 纯函数，node --test 直接加载。
 *
 * 只保证一件事：返回的值是本站的「路径 + 查询 + 片段」，浏览器拿它跳转一定还在本站。
 * 判断的对象是最终交出去的那个值，不是原始输入：URL 解析会去掉 . 和 .. 段（%2e 的写法也算）、
 * 把 \ 当成 /，所以原始字符串的开头没问题，规范化之后却可能变成 //evil.example——这是协议相对地址，
 * 会跳到别的站。拿不准就返回 null，调用方退回首页。
 */

/** 太长的不要：应用自己生成的地址远到不了这个长度。 */
const MAX_LENGTH = 2048

/** 解析用的基准地址，只用来看结果还在不在同一个来源；.invalid 保证不会是真实的站。 */
const BASE = 'http://same-origin.invalid'
const RECHECK = 'http://recheck.invalid'

/**
 * 只认可打印的 ASCII，不含空格和反斜杠。浏览器给的地址（location.pathname、search、hash）
 * 本来就是编码过的；控制字符会被 URL 解析悄悄去掉（/\t/evil 就成了 //evil），反斜杠会被当成 /，一律不认。
 */
function isPlainAscii(value: string): boolean {
  for (let i = 0; i < value.length; i++) {
    const code = value.charCodeAt(i)
    if (code <= 0x20 || code >= 0x7f || code === 0x5c) return false
  }
  return true
}

/** 一个 / 开头、紧接着不是第二个 /：浏览器把它当成本站的路径，不会去解析主机名。 */
function isPathAbsolute(value: string): boolean {
  return value.startsWith('/') && !value.startsWith('//')
}

function pathOf(url: URL): string {
  return `${url.pathname}${url.search}${url.hash}`
}

/**
 * 原样可以交给 location.replace 的本站地址（已经规范化），或者 null。
 *
 * 1. 原始输入：非空、不太长、只有可打印 ASCII（没有空白、控制字符、反斜杠）、一个 / 开头。
 * 2. 按浏览器的规则解析（去掉 . 和 .. 段），来源不能变。
 * 3. 对要交出去的结果再查一遍：仍然是一个 / 开头、只有可打印 ASCII；
 *    换一个基准地址再解析一次，来源不变、结果也不变（浏览器拿到它不会再规范化出别的东西）。
 */
export function sameOriginPath(raw: string): string | null {
  if (raw.length === 0 || raw.length > MAX_LENGTH || !isPlainAscii(raw) || !isPathAbsolute(raw)) return null
  let url: URL
  try {
    url = new URL(raw, `${BASE}/`)
  } catch {
    return null
  }
  if (url.origin !== BASE) return null
  const out = pathOf(url)
  if (out.length > MAX_LENGTH || !isPlainAscii(out) || !isPathAbsolute(out)) return null
  let again: URL
  try {
    again = new URL(out, `${RECHECK}/login.html?next=x`)
  } catch {
    return null
  }
  if (again.origin !== RECHECK || pathOf(again) !== out) return null
  return out
}

/** 地址的路径部分（不含查询和片段），解码后转小写；解码失败（坏的 % 编码）返回 null。比较页面用。 */
export function normalizedPathname(path: string): string | null {
  const pathname = path.split(/[?#]/, 1)[0] ?? ''
  try {
    return decodeURIComponent(pathname).toLowerCase()
  } catch {
    return null
  }
}
