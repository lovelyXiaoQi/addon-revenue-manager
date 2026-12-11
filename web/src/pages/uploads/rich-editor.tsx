import { cn } from 'cn'
import { Bold, ImagePlus, Italic, Underline } from 'lucide-react'
import { createElement, useEffect, useEffectEvent, useImperativeHandle, useRef } from 'react'
import type * as React from 'react'

import { Button } from '@/components/ui/button'
import { pastedHtml, parseRich, serializeRich, wrapParagraphs, type RichNode } from '@/lib/rich-text'

import { PreviewImage } from './preview-media'

/*
 * 详情：只有加粗、斜体、下划线、分段、换行、插图。
 *
 * - RichView：只读，把服务端过滤后的 HTML 经 lib/rich-text 收敛成树、画成 React 元素（不用 innerHTML）。只认 p、span、strong、
 *   em、u、br 和 arris-file:<编号> 的插图，插图的地址由页面按编号拼（取文件的接口）；更新类的提交另外认 external 里的那几个
 *   网易图片地址（现状正文里原有的图，直接显示；取不到时写「现状的图取不到」，版面不塌）。
 * - RichEditor：contenteditable，不引依赖。打开时把内容写成编辑框用的写法（插图换成取文件的地址并带上 data-file-id）；
 *   每次输入把编辑框里的 HTML 收敛、写回存的写法交给 onChange。粘贴时去掉格式（只留这几样，插图不要）；回车分段、
 *   Shift+回车换行；插图走上传（位置 detail_image），传完由页面调 insertImage 放到光标处。
 */

const VIEW_CLASS = 'min-w-0 text-sm/6 text-ink break-words [&_p]:my-2 [&_p:first-child]:mt-0 [&_p:last-child]:mb-0 [&_strong]:font-semibold [&_em]:italic [&_u]:underline'

const NO_EXTERNAL: ReadonlySet<string> = new Set()

function renderNodes(nodes: readonly RichNode[], imageUrl: (id: number) => string, linkImages: boolean): React.ReactNode[] {
  return nodes.map((n, i) => {
    switch (n.type) {
      case 'text':
        return n.text
      case 'br':
        return <br key={i} />
      case 'img': {
        const url = imageUrl(n.fileId)
        // 地址为空：文件已经清掉了（撤销之后），不去取
        if (!url) {
          return (
            <span key={i} className="my-1 inline-flex rounded-md border border-dashed border-line2 px-2 py-1 text-xs text-ink3">
              插图已清理
            </span>
          )
        }
        return (
          <PreviewImage
            key={i}
            src={url}
            loading="lazy"
            link={linkImages && url ? { label: `插图 ${n.fileId}，原尺寸` } : undefined}
            fallbackClassName="my-1 inline-flex"
            className="my-1 inline-block max-h-80 max-w-full rounded-md border border-line align-top"
          />
        )
      }
      case 'extimg':
        return (
          <PreviewImage
            key={i}
            src={n.src}
            loading="lazy"
            unavailable="现状的图取不到"
            fallbackClassName="my-1 inline-flex"
            className="my-1 inline-block max-h-80 max-w-full rounded-md border border-line align-top"
          />
        )
      case 'el':
        return createElement(n.tag, { key: i }, ...renderNodes(n.children, imageUrl, linkImages))
    }
  })
}

/** 只读的详情。external：认的网易图片地址（这份提交的现状正文里有的）。 */
export function RichView({ html, imageUrl, external = NO_EXTERNAL, className }: { html: string; imageUrl: (id: number) => string; external?: ReadonlySet<string>; className?: string }) {
  const nodes = parseRich(html, { external })
  if (nodes.length === 0) return <p className={cn('text-sm text-ink3', className)}>—</p>
  return <div className={cn(VIEW_CLASS, className)}>{renderNodes(nodes, imageUrl, true)}</div>
}

/** 页面从外面对编辑框做的事：把传完的插图放到光标处。 */
export type RichEditorHandle = { insertImage: (fileId: number) => void }

type RichEditorProps = {
  /** 打开时的内容（服务端存的写法）。换了 resetKey 才重新写进去（输入时不跟着重写，免得光标跳）。 */
  html: string
  resetKey: string
  imageUrl: (id: number) => string
  onChange: (html: string) => void
  /** 插图：选好图片之后交给页面上传；不能再插时（满了）为 null，按钮置灰。 */
  onPickImage: ((file: File) => void) | null
  labelledBy: string
  describedBy?: string
  invalid?: boolean
  /** 认的网易图片地址（更新类的提交，现状正文里原有的图）：编辑框里留着、存回去。 */
  external?: ReadonlySet<string>
  /** 格式工具条的可读名字（两个编辑框在同一页时分得开）。 */
  toolbarLabel?: string
  ref?: React.Ref<RichEditorHandle>
}

/** 编辑框里的内容写回存的写法（顶层不在段落里的收进段落）。 */
function stored(editor: HTMLElement, external: ReadonlySet<string>): string {
  return serializeRich(wrapParagraphs(parseRich(editor.innerHTML, { images: 'data-file-id', external })))
}

export function RichEditor({ html, resetKey, imageUrl, onChange, onPickImage, labelledBy, describedBy, invalid, external = NO_EXTERNAL, toolbarLabel = '详情的格式', ref }: RichEditorProps) {
  const editorRef = useRef<HTMLDivElement>(null)
  const fileRef = useRef<HTMLInputElement>(null)
  /** 插图要放的位置（点「插图」时光标在哪）。 */
  const caret = useRef<Range | null>(null)
  // 换了 resetKey 才把内容重新写进编辑框（输入时不跟着重写，免得光标跳）
  const load = useEffectEvent((key: string) => {
    const editor = editorRef.current
    if (!editor) return
    editor.dataset.loaded = key
    editor.innerHTML = serializeRich(parseRich(html, { external }), { imageSrc: imageUrl, dataFileId: true })
  })
  useEffect(() => load(resetKey), [resetKey])

  const emit = () => {
    const editor = editorRef.current
    if (editor) onChange(stored(editor, external))
  }

  const rememberCaret = () => {
    const editor = editorRef.current
    const selection = window.getSelection()
    if (!editor || !selection || selection.rangeCount === 0) return
    const range = selection.getRangeAt(0)
    if (editor.contains(range.commonAncestorContainer)) caret.current = range.cloneRange()
  }

  useImperativeHandle(ref, () => ({
    insertImage: (fileId: number) => {
      const editor = editorRef.current
      if (!editor) return
      const img = document.createElement('img')
      img.src = imageUrl(fileId)
      img.dataset.fileId = String(fileId)
      const range = caret.current && editor.contains(caret.current.commonAncestorContainer) ? caret.current : null
      if (range) {
        range.collapse(false)
        range.insertNode(img)
        range.setStartAfter(img)
        caret.current = range
      } else {
        // 光标不在编辑框里：放到最后一段的末尾（没有段落时新起一段）
        const last = editor.lastElementChild
        if (last && last.tagName === 'P') last.append(img)
        else {
          const p = document.createElement('p')
          p.append(img)
          editor.append(p)
        }
      }
      onChange(stored(editor, external))
    },
  }), [external, imageUrl, onChange])

  const command = (name: 'bold' | 'italic' | 'underline') => {
    editorRef.current?.focus()
    // 浏览器自带的格式命令：加粗、斜体、下划线（写出 b / strong、i / em、u，收敛时统一成 strong、em、u）
    document.execCommand('styleWithCSS', false, 'false')
    document.execCommand(name)
    emit()
  }

  const paste = (event: React.ClipboardEvent<HTMLDivElement>) => {
    event.preventDefault()
    const data = event.clipboardData
    const insert = pastedHtml(data.getData('text/html') || null, data.getData('text/plain'))
    if (insert) document.execCommand('insertHTML', false, insert)
    emit()
  }

  return (
    <div className={cn('flex min-w-0 flex-col rounded-md border bg-surf', invalid ? 'border-bad' : 'border-line2 focus-within:border-acc')}>
      <div role="toolbar" aria-label={toolbarLabel} className="flex flex-wrap items-center gap-1 border-b border-line px-1.5 py-1">
        <Button size="icon-sm" variant="ghost" aria-label="加粗" title="加粗（Ctrl+B）" onMouseDown={(e) => e.preventDefault()} onClick={() => command('bold')}>
          <Bold aria-hidden />
        </Button>
        <Button size="icon-sm" variant="ghost" aria-label="斜体" title="斜体（Ctrl+I）" onMouseDown={(e) => e.preventDefault()} onClick={() => command('italic')}>
          <Italic aria-hidden />
        </Button>
        <Button size="icon-sm" variant="ghost" aria-label="下划线" title="下划线（Ctrl+U）" onMouseDown={(e) => e.preventDefault()} onClick={() => command('underline')}>
          <Underline aria-hidden />
        </Button>
        <Button
          size="xs"
          variant="ghost"
          disabled={onPickImage === null}
          onMouseDown={(e) => e.preventDefault()}
          onClick={() => {
            rememberCaret()
            fileRef.current?.click()
          }}
        >
          <ImagePlus aria-hidden className="size-4" />
          插图
        </Button>
        <input
          ref={fileRef}
          type="file"
          accept=".png,.jpg,.jpeg"
          className="hidden"
          tabIndex={-1}
          aria-hidden
          onChange={(event) => {
            const file = event.target.files?.[0]
            event.target.value = ''
            if (file && onPickImage) onPickImage(file)
          }}
        />
      </div>
      <div
        ref={editorRef}
        // contenteditable 换不成 textarea（要加粗、斜体、插图）：读屏按多行文本框读它
        // oxlint-disable-next-line jsx-a11y/prefer-tag-over-role
        role="textbox"
        tabIndex={0}
        aria-multiline="true"
        aria-labelledby={labelledBy}
        aria-describedby={describedBy}
        aria-invalid={invalid || undefined}
        contentEditable
        suppressContentEditableWarning
        spellCheck={false}
        onFocus={() => document.execCommand('defaultParagraphSeparator', false, 'p')}
        onInput={emit}
        onPaste={paste}
        onKeyUp={rememberCaret}
        onMouseUp={rememberCaret}
        onBlur={rememberCaret}
        onDrop={(event) => event.preventDefault()}
        className={cn(VIEW_CLASS, 'min-h-40 px-3 py-2 outline-none [&_img]:my-1 [&_img]:inline-block [&_img]:max-h-80 [&_img]:max-w-full [&_img]:rounded-md [&_img]:border [&_img]:border-line')}
      />
    </div>
  )
}
