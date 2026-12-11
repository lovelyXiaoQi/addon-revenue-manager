/*
 * 提交的「详情」：一段只有加粗、斜体、下划线、分段、换行、插图的 HTML（网易的网页编辑器认 p、span、img、br、strong、em、u）。
 * 服务端保存时已经过滤过（internal/submissions 的 sanitize.go）；前端显示、编辑、粘贴时再守一道，都经过这里的纯函数：
 *
 * - parseRich：把任意 HTML 收敛成一棵只有这几种节点的树。b、i 换成 strong、em；div 换成 p（编辑框里回车产生的）；
 *   script、style 这类连同内容去掉；别的元素去掉标签、留下里面的文字；属性一律不要。img 认的来源：
 *   显示服务端的内容时认平台内部的写法 arris-file:<文件编号>，编辑框里认 data-file-id，粘贴进来的一律不要；另外，调用方
 *   给了 external（这份提交的网易现状正文里出现过的网易图片地址）时，src 逐字在里面的也认（显示、编辑框都认，粘贴的不认）——
 *   只放开这几个地址，不放开整个主机（同服务端的 sanitize.go）；
 * - serializeRich：树写回 HTML（存进资料的就是它：img 写成 arris-file:<编号>），文字只转义 & < >；
 * - 显示时由页面把树画成 React 元素（不用 innerHTML），插图的地址由页面按编号拼。
 *
 * 不依赖 DOM，node --test 直接测。
 */

export type RichTag = 'p' | 'span' | 'strong' | 'em' | 'u'

/** img：这份提交的详情插图（文件编号）；extimg：网易现状正文里原有的图（地址）。 */
export type RichNode =
  | { type: 'text'; text: string }
  | { type: 'br' }
  | { type: 'img'; fileId: number }
  | { type: 'extimg'; src: string }
  | { type: 'el'; tag: RichTag; children: RichNode[] }

/** 详情里引用这份提交自己的详情插图的写法（同服务端的 ImageRefPrefix）。 */
export const IMAGE_REF_PREFIX = 'arris-file:'

/** arris-file:<正整数> 里的编号；别的写法（外部地址、data:、javascript:……）为 null。 */
export function parseImageRef(src: string): number | null {
  const m = /^arris-file:([1-9]\d{0,17})$/i.exec(src.trim())
  if (!m?.[1]) return null
  const id = Number(m[1])
  return Number.isSafeInteger(id) ? id : null
}

export function imageRef(id: number): string {
  return `${IMAGE_REF_PREFIX}${id}`
}

/** img 认哪一种来源：ref 服务端存的 arris-file:<编号>；data-file-id 编辑框里的；none 一律不要（粘贴进来的）。 */
export type ImageSource = 'ref' | 'data-file-id' | 'none'

/** 嵌套超过这么多层的元素去掉标签、只留文字（同服务端）。 */
const MAX_DEPTH = 64

const KEPT: Readonly<Record<string, RichTag>> = { p: 'p', div: 'p', span: 'span', strong: 'strong', b: 'strong', em: 'em', i: 'em', u: 'u' }

/** 连同里面的内容一起去掉的元素（里面的文字不是给人看的）。 */
const DROPPED = new Set([
  'script',
  'style',
  'template',
  'iframe',
  'object',
  'embed',
  'noscript',
  'noembed',
  'noframes',
  'textarea',
  'title',
  'xmp',
  'select',
  'head',
  'svg',
  'math',
  'applet',
  'audio',
  'video',
  'canvas',
  'form',
  'button',
  'plaintext',
])

/** 没有结束标签的元素。 */
const VOID = new Set(['br', 'img', 'hr', 'input', 'meta', 'link', 'wbr', 'area', 'base', 'col', 'source', 'track', 'param', 'embed'])

// 几个看不见的字符按编码拼出来（源码里不放这些字符本身）。
const NBSP = String.fromCharCode(0xa0)
const REPLACEMENT = String.fromCharCode(0xfffd)
/** 可见的字：不是空白，也不是零宽空格、方向控制符这类看不见的格式字符。 */
const INVISIBLE_RANGES: readonly [number, number][] = [
  [0x200b, 0x200f],
  [0x2028, 0x202f],
  [0x2060, 0x206f],
  [0xfeff, 0xfeff],
]
const VISIBLE = new RegExp(`[^\\s${INVISIBLE_RANGES.map(([a, b]) => `${String.fromCharCode(a)}-${String.fromCharCode(b)}`).join('')}]`)

const NAMED: Readonly<Record<string, string>> = { amp: '&', lt: '<', gt: '>', quot: '"', apos: "'", nbsp: NBSP }

/** 文字里的字符引用：常见的几个命名的和数字的换成字符，别的原样留着。 */
export function decodeEntities(text: string): string {
  return text.replace(/&(#x[0-9a-f]{1,6}|#\d{1,7}|[a-z]{2,8});/gi, (all, body: string) => {
    if (body[0] === '#') {
      const code = body[1] === 'x' || body[1] === 'X' ? Number.parseInt(body.slice(2), 16) : Number.parseInt(body.slice(1), 10)
      if (!Number.isFinite(code) || code <= 0 || code > 0x10ffff || (code >= 0xd800 && code <= 0xdfff)) return REPLACEMENT
      return String.fromCodePoint(code)
    }
    return NAMED[body.toLowerCase()] ?? all
  })
}

type Tag = { name: string; closing: boolean; attrs: Map<string, string>; end: number }

/** 从 at（指向 <）读一个标签；读不成标签（< 后面不是字母或 /）时为 null。 */
function readTag(html: string, at: number): Tag | null {
  const m = /^<(\/?)([a-zA-Z][a-zA-Z0-9-]*)/.exec(html.slice(at, at + 64))
  if (!m?.[2]) return null
  let i = at + m[0].length
  // 找到这个标签的 >（引号里的 > 不算）
  let quote: string | null = null
  const start = i
  for (; i < html.length; i++) {
    const c = html[i]
    if (quote) {
      if (c === quote) quote = null
    } else if (c === '"' || c === "'") quote = c
    else if (c === '>') break
  }
  const attrText = html.slice(start, i)
  const attrs = new Map<string, string>()
  for (const a of attrText.matchAll(/([^\s"'>/=]+)(?:\s*=\s*(?:"([^"]*)"|'([^']*)'|([^\s"'=<>`]+)))?/g)) {
    const key = a[1]?.toLowerCase()
    if (key && !attrs.has(key)) attrs.set(key, decodeEntities(a[2] ?? a[3] ?? a[4] ?? ''))
  }
  return { name: m[2].toLowerCase(), closing: m[1] === '/', attrs, end: Math.min(i + 1, html.length) }
}

/** 一层打开的元素：留下的（node 有值）或去掉标签的（node 为 null，里面的东西归到外面最近的留下的元素）。 */
type Frame = { name: string; node: Extract<RichNode, { type: 'el' }> | null }

/** 把 HTML 收敛成只有 p、span、strong、em、u、br、img 的树（见文件开头）。external：认的外部图片地址（逐字相同）。 */
export function parseRich(html: string, options: { images?: ImageSource; external?: ReadonlySet<string> } = {}): RichNode[] {
  const images = options.images ?? 'ref'
  const root: RichNode[] = []
  const stack: Frame[] = []
  const container = (): RichNode[] => {
    for (let k = stack.length - 1; k >= 0; k--) {
      const node = stack[k]?.node
      if (node) return node.children
    }
    return root
  }
  const depth = () => stack.filter((f) => f.node).length
  const pushText = (raw: string) => {
    if (raw === '') return
    const text = decodeEntities(raw).replaceAll('\u0000', '')
    if (text === '') return
    const into = container()
    const last = into.at(-1)
    if (last?.type === 'text') last.text += text
    else into.push({ type: 'text', text })
  }
  const closeTo = (index: number) => {
    stack.length = index
  }

  let i = 0
  while (i < html.length) {
    const lt = html.indexOf('<', i)
    if (lt < 0) {
      pushText(html.slice(i))
      break
    }
    pushText(html.slice(i, lt))
    // 注释、<!DOCTYPE>、<?xml?>：去掉
    if (html.startsWith('<!--', lt)) {
      const end = html.indexOf('-->', lt + 4)
      i = end < 0 ? html.length : end + 3
      continue
    }
    if (html[lt + 1] === '!' || html[lt + 1] === '?') {
      const end = html.indexOf('>', lt)
      i = end < 0 ? html.length : end + 1
      continue
    }
    const tag = readTag(html, lt)
    if (!tag) {
      pushText('<')
      i = lt + 1
      continue
    }
    i = tag.end
    if (tag.closing) {
      for (let k = stack.length - 1; k >= 0; k--) {
        if (stack[k]?.name === tag.name) {
          closeTo(k)
          break
        }
      }
      continue
    }
    if (DROPPED.has(tag.name)) {
      // 连同内容去掉：跳到对应的结束标签之后（没有就到末尾）
      if (!VOID.has(tag.name)) {
        const closing = new RegExp(`</${tag.name}`, 'gi')
        closing.lastIndex = i
        const close = closing.exec(html)
        if (!close) i = html.length
        else {
          const end = html.indexOf('>', close.index)
          i = end < 0 ? html.length : end + 1
        }
      }
      continue
    }
    if (tag.name === 'br') {
      container().push({ type: 'br' })
      continue
    }
    if (tag.name === 'img') {
      const src = tag.attrs.get('src') ?? ''
      const id = images === 'ref' ? parseImageRef(src) : images === 'data-file-id' ? parseFileId(tag.attrs.get('data-file-id')) : null
      if (id !== null) container().push({ type: 'img', fileId: id })
      else if (images !== 'none' && options.external?.has(src)) container().push({ type: 'extimg', src })
      continue
    }
    if (VOID.has(tag.name)) continue
    const kept = KEPT[tag.name]
    if (kept === 'p') {
      // 段落里不能再套段落：先把打开着的段落关上
      for (let k = stack.length - 1; k >= 0; k--) {
        const node = stack[k]?.node
        if (node?.tag === 'p') {
          closeTo(k)
          break
        }
      }
    }
    if (kept && depth() < MAX_DEPTH) {
      const node: Extract<RichNode, { type: 'el' }> = { type: 'el', tag: kept, children: [] }
      container().push(node)
      stack.push({ name: tag.name, node })
    } else {
      stack.push({ name: tag.name, node: null })
    }
  }
  return root
}

/** 一段 HTML 里 img 的 src（解开字符引用后的原值，按出现的先后、去重）。拿网易现状正文里有哪些图用。 */
export function imageSources(html: string): string[] {
  const out: string[] = []
  for (let at = html.indexOf('<'); at >= 0; at = html.indexOf('<', at + 1)) {
    const tag = readTag(html, at)
    if (tag && !tag.closing && tag.name === 'img') {
      const src = tag.attrs.get('src')
      if (src && !out.includes(src)) out.push(src)
    }
  }
  return out
}

function parseFileId(raw: string | undefined): number | null {
  if (raw === undefined || !/^[1-9]\d{0,17}$/.test(raw.trim())) return null
  const id = Number(raw.trim())
  return Number.isSafeInteger(id) ? id : null
}

function escapeText(text: string): string {
  return text.replaceAll('&', '&amp;').replaceAll('<', '&lt;').replaceAll('>', '&gt;')
}

function escapeAttr(text: string): string {
  return escapeText(text).replaceAll('"', '&quot;')
}

/**
 * 树写回 HTML。默认 img 写成 arris-file:<编号>（存进资料的样子）；编辑框里用 imageSrc 换成取文件的地址并带上 data-file-id。
 */
export function serializeRich(nodes: readonly RichNode[], options: { imageSrc?: (id: number) => string; dataFileId?: boolean } = {}): string {
  let out = ''
  for (const n of nodes) {
    switch (n.type) {
      case 'text':
        out += escapeText(n.text)
        break
      case 'br':
        out += '<br>'
        break
      case 'img': {
        const src = options.imageSrc ? options.imageSrc(n.fileId) : imageRef(n.fileId)
        out += `<img src="${escapeAttr(src)}"${options.dataFileId ? ` data-file-id="${n.fileId}"` : ''}>`
        break
      }
      case 'extimg':
        out += `<img src="${escapeAttr(n.src)}">`
        break
      case 'el':
        out += `<${n.tag}>${serializeRich(n.children, options)}</${n.tag}>`
        break
    }
  }
  return out
}

/**
 * 顶层不在段落里的内容收进段落：编辑框是空的时候直接打字，第一行是光秃秃的文字（回车之后才有 p），存下来就成了
 * 「文字<p>…</p>」，第一段和后面几段的写法、间距都不一样。连着的几个不是 p 的顶层节点合成一段；只有空白的那一截丢掉。
 */
export function wrapParagraphs(nodes: readonly RichNode[]): RichNode[] {
  const out: RichNode[] = []
  let run: RichNode[] = []
  const flush = () => {
    const blank = run.every((n) => n.type === 'text' && n.text.trim() === '')
    if (!blank) out.push({ type: 'el', tag: 'p', children: run })
    run = []
  }
  for (const n of nodes) {
    if (n.type === 'el' && n.tag === 'p') {
      flush()
      out.push(n)
    } else run.push(n)
  }
  flush()
  return out
}

/** 有可见的文字（空白、看不见的格式字符不算；插图不算）——服务端提交审批时也这样查。 */
export function richHasText(nodes: readonly RichNode[]): boolean {
  return nodes.some((n) => (n.type === 'text' ? VISIBLE.test(n.text) : n.type === 'el' && richHasText(n.children)))
}

/** 引用了哪些插图（按出现的先后，不重复）。 */
export function richImageIds(nodes: readonly RichNode[]): number[] {
  const out: number[] = []
  const walk = (list: readonly RichNode[]) => {
    for (const n of list) {
      if (n.type === 'img' && !out.includes(n.fileId)) out.push(n.fileId)
      else if (n.type === 'el') walk(n.children)
    }
  }
  walk(nodes)
  return out
}

/** 粘贴：有 HTML 时收敛成这几样（插图不要）；只有纯文字时按行分开，空行之间分段。 */
export function pastedHtml(html: string | null, text: string): string {
  if (html !== null && html.trim() !== '') return serializeRich(parseRich(html, { images: 'none' }))
  const paragraphs = text.replaceAll('\r\n', '\n').split(/\n{2,}/)
  return paragraphs
    .map((p) => p.split('\n').map(escapeText).join('<br>'))
    .map((p) => (paragraphs.length > 1 ? `<p>${p}</p>` : p))
    .join('')
}
