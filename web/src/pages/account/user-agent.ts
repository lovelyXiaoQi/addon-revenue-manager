/*
 * 把浏览器标识（User-Agent）说成人话，给「我的登录」用：「Windows 上的 Edge」「iPhone 上的微信」。
 * 只用来帮人认出是哪台设备，不追求精确；认不出的不把整串标识甩出来。
 *
 * 判断顺序有讲究：国内常见的应用内浏览器和套壳浏览器的标识里同时带着 Chrome、Safari，要先认它们；
 * Edge、Opera 也带着 Chrome；iPhone 上的 Chrome、Firefox、Edge 分别写作 CriOS、FxiOS、EdgiOS；
 * 鸿蒙的标识里可能还带着 Android。
 *
 * 本文件没有运行时依赖，node --test 可以直接加载。
 */

const BROWSERS: readonly [RegExp, string][] = [
  [/wxwork\//i, '企业微信'],
  [/MicroMessenger\//i, '微信'],
  [/DingTalk\//i, '钉钉'],
  [/Lark\/|Feishu\//i, '飞书'],
  [/\bQQ\/\d/, 'QQ'],
  [/M?QQBrowser\//i, 'QQ 浏览器'],
  [/UCBrowser\/|UCWEB/i, 'UC 浏览器'],
  [/Quark\//i, '夸克'],
  [/baiduboxapp|BaiduBrowser|BIDUBrowser/i, '百度'],
  [/360SE|360EE|QihooBrowser|QHBrowser/i, '360 浏览器'],
  [/MetaSr|SogouMobileBrowser/i, '搜狗浏览器'],
  [/HuaweiBrowser\//i, '华为浏览器'],
  [/MiuiBrowser\//i, '小米浏览器'],
  [/SamsungBrowser\//i, '三星浏览器'],
  [/Edg(?:e|A|iOS)?\//, 'Edge'],
  [/OPR\/|OPT\/|Opera/, 'Opera'],
  [/Vivaldi\//, 'Vivaldi'],
  [/Firefox\/|FxiOS\//, 'Firefox'],
  [/CriOS\/|Chrome\//, 'Chrome'],
  [/Version\/[\d.]+.*Safari\/|Mobile\/\w+ Safari/, 'Safari'],
]

const SYSTEMS: readonly [RegExp, string][] = [
  [/Windows/, 'Windows'],
  [/iPhone/, 'iPhone'],
  [/iPad/, 'iPad'],
  [/iPod/, 'iPod'],
  [/HarmonyOS|OpenHarmony/i, '鸿蒙'],
  [/Android/, 'Android'],
  [/CrOS/, 'ChromeOS'],
  [/Macintosh|Mac OS X/, 'Mac'],
  [/Linux/, 'Linux'],
]

function find(table: readonly [RegExp, string][], ua: string): string | null {
  for (const [pattern, name] of table) if (pattern.test(ua)) return name
  return null
}

/** 不是浏览器（curl、脚本）时的第一个产品名，如 curl、python-requests；最多 24 个字符。 */
function clientName(ua: string): string | null {
  const token = /^([A-Za-z][\w.-]*)\//.exec(ua.trim())?.[1]
  if (!token || token === 'Mozilla') return null
  return token.slice(0, 24)
}

const isLatin = (ch: string | undefined) => ch !== undefined && /[A-Za-z0-9]/.test(ch)

/** 把几段文字连起来，只在西文和中文相接的地方加空格：「Windows 上的 Edge」「鸿蒙上的华为浏览器」。 */
export function joinMixed(...parts: string[]): string {
  let out = ''
  for (const part of parts) {
    if (out !== '' && part !== '' && isLatin(out.at(-1)) !== isLatin(part[0])) out += ' '
    out += part
  }
  return out
}

export function describeUserAgent(userAgent: string): string {
  const ua = userAgent.trim()
  if (ua === '') return '未知设备'
  const browser = find(BROWSERS, ua)
  const system = find(SYSTEMS, ua)
  if (system) return joinMixed(system, '上的', browser ?? '浏览器')
  if (browser) return browser
  const client = clientName(ua)
  return client ? `其他程序（${client}）` : '未知设备'
}
