import { createElement } from 'react'

/*
 * 审核意见的原文：只当纯文字显示（React 的文字节点，换行靠 white-space: pre-wrap 保留），不交给 HTML、Markdown 去渲染——后端去标签时
 * 会把转义字符解开，意见里的「<script>」「&lt;b&gt;」都是字面文字。不用 JSX、不用别名导入：node --test 能直接加载、渲染成字符串验证。
 */

const BASE = 'text-sm break-words whitespace-pre-wrap'

/** 一段审核意见（纯文字）；className 补上颜色、底色。 */
export function FeedbackText({ text, className = 'text-ink' }: { text: string; className?: string }) {
  return createElement('p', { className: `${BASE} ${className}` }, text)
}
