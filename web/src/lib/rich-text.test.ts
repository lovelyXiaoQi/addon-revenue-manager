import assert from 'node:assert/strict'
import { describe, test } from 'node:test'

import { decodeEntities, imageSources, parseImageRef, parseRich, pastedHtml, richHasText, richImageIds, serializeRich, wrapParagraphs } from './rich-text.ts'

/** 收敛之后再写回（存进资料的样子）。 */
const clean = (html: string, images: 'ref' | 'data-file-id' | 'none' = 'ref') => serializeRich(parseRich(html, { images }))

describe('详情 HTML：只留这几样', () => {
  test('服务端过滤过的原样不变', () => {
    const html = '<p>第一段<strong>加粗</strong>和<em>斜体</em><br>换行</p><p><span>二</span><img src="arris-file:12"></p>'
    assert.equal(clean(html), html)
  })

  test('b、i 换成 strong、em；div 换成 p；别的标签去掉、文字留下', () => {
    assert.equal(clean('<b>粗</b><i>斜</i>'), '<strong>粗</strong><em>斜</em>')
    assert.equal(clean('<div>一</div><div>二</div>'), '<p>一</p><p>二</p>')
    assert.equal(clean('<h1>标题</h1><a href="https://x.example">链接</a><table><tr><td>格</td></tr></table>'), '标题链接格')
  })

  test('脚本、样式这类连同内容去掉；注释、文档类型去掉', () => {
    assert.equal(clean('前<script>alert(1)</script>后'), '前后')
    assert.equal(clean('前<SCRIPT type="x">alert("</p>")</SCRIPT>后'), '前后')
    assert.equal(clean('<style>p{color:red}</style><p>字</p>'), '<p>字</p>')
    assert.equal(clean('<!DOCTYPE html><!-- 注释 <script> --><p>字</p>'), '<p>字</p>')
    assert.equal(clean('<svg><text>不显示</text></svg>字'), '字')
    assert.equal(clean('前<script>没有结束'), '前')
  })

  test('属性一律去掉：style、class、on*、href', () => {
    assert.equal(clean('<p style="color:red" class="x" onclick="alert(1)">字</p>'), '<p>字</p>')
    assert.equal(clean('<span onmouseover=alert(1)>字</span>'), '<span>字</span>')
    assert.equal(clean('<strong title=\'a"b\'>字</strong>'), '<strong>字</strong>')
  })

  test('img 只认 arris-file:<编号>：外部地址、data:、javascript:、编号不对的都去掉', () => {
    assert.equal(clean('<img src="arris-file:7" onerror="alert(1)" alt="x">'), '<img src="arris-file:7">')
    assert.equal(clean('<img src="https://evil.example/a.png">'), '')
    assert.equal(clean('<img src="data:image/png;base64,AAAA">'), '')
    assert.equal(clean('<img src="javascript:alert(1)">'), '')
    assert.equal(clean('<img src="arris-file:0">'), '')
    assert.equal(clean('<img src="arris-file:7x">'), '')
    assert.equal(clean('<img src="/api/submissions/1/files/7/content">'), '')
    assert.equal(clean('<img>'), '')
    assert.equal(parseImageRef(' ARRIS-FILE:42 '), 42)
    assert.equal(parseImageRef('arris-file:99999999999999999999'), null)
  })

  test('编辑框里的插图按 data-file-id 认，src（取文件的地址）不管；粘贴进来的插图一律不要', () => {
    const editor = '<p>字<img src="/api/submissions/3/files/8/content" data-file-id="8"></p>'
    assert.equal(clean(editor, 'data-file-id'), '<p>字<img src="arris-file:8"></p>')
    assert.equal(clean(editor, 'ref'), '<p>字</p>')
    assert.equal(clean('<img src="arris-file:8" data-file-id="8">', 'none'), '')
    assert.equal(clean('<img data-file-id="-1">', 'data-file-id'), '')
  })

  test('文字转义；字符引用解开后再转义回去，不会变成标签', () => {
    assert.equal(clean('a &lt;script&gt;alert(1)&lt;/script&gt; &amp; b'), 'a &lt;script&gt;alert(1)&lt;/script&gt; &amp; b')
    assert.equal(clean('1 < 2 > 0'), '1 &lt; 2 &gt; 0')
    assert.equal(clean('<p>a<</p>'), '<p>a&lt;</p>')
    assert.equal(decodeEntities('&amp;&lt;&gt;&quot;&#39;&#x4e2d;&nbsp;&unknown;'), `&<>"'中${String.fromCharCode(0xa0)}&unknown;`)
    assert.equal(decodeEntities('&#0;&#xD800;'), String.fromCharCode(0xfffd, 0xfffd))
  })

  test('嵌套、没闭合、错位的标签：输出总是闭合的；段落里不套段落', () => {
    assert.equal(clean('<p>一<strong>粗'), '<p>一<strong>粗</strong></p>')
    assert.equal(clean('<strong><em>字</strong>后</em>'), '<strong><em>字</em></strong>后')
    assert.equal(clean('<p>一<p>二</p>'), '<p>一</p><p>二</p>')
    assert.equal(clean('<p>一<div>二</div>三</p>'), '<p>一</p><p>二</p>三')
    assert.equal(clean('</p>字</strong>'), '字')
    const deep = '<span>'.repeat(100) + '字' + '</span>'.repeat(100)
    const out = clean(deep)
    assert.equal((out.match(/<span>/g) ?? []).length, 64)
    assert.ok(out.includes('字'))
  })

  test('可见文字、引用的插图', () => {
    assert.equal(richHasText(parseRich(`<p> <br>${String.fromCharCode(0x200b)}</p><img src="arris-file:3">`)), false)
    assert.equal(richHasText(parseRich('<p><strong>字</strong></p>')), true)
    assert.deepEqual(richImageIds(parseRich('<img src="arris-file:3"><p><img src="arris-file:5"><img src="arris-file:3"></p>')), [3, 5])
  })

  test('编辑框用的写法：插图换成取文件的地址并带上编号，存回去时还原', () => {
    const nodes = parseRich('<p>字<img src="arris-file:8"></p>')
    const editor = serializeRich(nodes, { imageSrc: (id) => `/api/submissions/3/files/${id}/content`, dataFileId: true })
    assert.equal(editor, '<p>字<img src="/api/submissions/3/files/8/content" data-file-id="8"></p>')
    assert.equal(clean(editor, 'data-file-id'), '<p>字<img src="arris-file:8"></p>')
  })

  test('粘贴：有 HTML 时只留这几样；纯文字按行换行、空行分段', () => {
    assert.equal(pastedHtml('<div style="font-size:30px"><b>粗</b> <a href="x">链</a></div><img src="arris-file:1">', ''), '<p><strong>粗</strong> 链</p>')
    assert.equal(pastedHtml(null, '一行\n两行'), '一行<br>两行')
    assert.equal(pastedHtml('', '一段\n\n二段 <b>'), '<p>一段</p><p>二段 &lt;b&gt;</p>')
  })
})

/** 收进段落之后再写回。 */
const wrap = (html: string) => serializeRich(wrapParagraphs(parseRich(html)))

describe('详情 HTML：顶层收进段落', () => {
  test('空编辑框里直接打的第一行（真后端联调时存下来的样子）收进段落，后面的段落不动', () => {
    assert.equal(
      wrap('第一段：<strong>加粗的字</strong>，<em>斜体的字</em><p>第二段，下面是插图：</p><p><img src="arris-file:1"><br></p>'),
      '<p>第一段：<strong>加粗的字</strong>，<em>斜体的字</em></p><p>第二段，下面是插图：</p><p><img src="arris-file:1"><br></p>',
    )
  })

  test('段落之间、最后的零散内容各自成段；只有空白的那一截丢掉；本来就规整的原样', () => {
    assert.equal(wrap('<p>一</p>二<br>三<p>四</p><img src="arris-file:2">'), '<p>一</p><p>二<br>三</p><p>四</p><p><img src="arris-file:2"></p>')
    assert.equal(wrap('<p>一</p>  <p>二</p>'), '<p>一</p><p>二</p>')
    assert.equal(wrap('<p>一</p><p>二</p>'), '<p>一</p><p>二</p>')
    assert.equal(wrap(''), '')
  })
})

describe('详情 HTML：下划线、网易现状里原有的图', () => {
  const IMG = 'https://x19.fp.ps.netease.com/file/5f0e?fop=a&b=1'

  test('u 留着（网易的网页编辑器认）', () => {
    assert.equal(clean('<p><u>下划线</u>和<strong><u>粗下划线</u></strong></p>'), '<p><u>下划线</u>和<strong><u>粗下划线</u></strong></p>')
  })

  test('外部图片地址只认给定的那几个（逐字相同），别的照旧去掉；粘贴的一律不要', () => {
    const allowed = new Set([IMG])
    const html = `<p>一<img src="${IMG.replace('&', '&amp;')}"><img src="https://x19.fp.ps.netease.com/other.png"><img src="arris-file:3"></p>`
    assert.equal(serializeRich(parseRich(html, { external: allowed })), `<p>一<img src="${IMG.replace('&', '&amp;')}"><img src="arris-file:3"></p>`)
    assert.equal(serializeRich(parseRich(html)), '<p>一<img src="arris-file:3"></p>')
    // 编辑框里：认 data-file-id 和给定的外部地址
    const editing = `<p><img src="/api/submissions/1/files/3/content" data-file-id="3"><img src="${IMG}"></p>`
    assert.equal(serializeRich(parseRich(editing, { images: 'data-file-id', external: allowed })), `<p><img src="arris-file:3"><img src="${IMG.replace('&', '&amp;')}"></p>`)
    assert.equal(parseRich(editing, { images: 'none', external: allowed }).length, 1)
    assert.equal(pastedHtml(`<img src="${IMG}">文字`, ''), '文字')
    // 外部的图不算这份提交的详情插图
    assert.deepEqual(richImageIds(parseRich(html, { external: allowed })), [3])
  })

  test('一段 HTML 里 img 的 src（解开字符引用，去重）', () => {
    assert.deepEqual(imageSources(`<p><img src="${IMG.replace('&', '&amp;')}"><img alt=x src='${IMG}'><img src="arris-file:2"><img></p>`), [IMG, 'arris-file:2'])
    assert.deepEqual(imageSources('没有图'), [])
  })
})
