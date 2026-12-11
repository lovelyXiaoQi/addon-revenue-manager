import { Check, Copy, Download } from 'lucide-react'
import { useEffect, useState } from 'react'
import type * as React from 'react'

import { errorMessage } from '@/api/http'
import { clientDownloadHref, useClientRelease } from '@/api/queries/client'
import { StateLine } from '@/components/app/empty-state'
import { Panel, PanelHeader } from '@/components/app/panel'
import { StatusTag } from '@/components/app/status-tag'
import { Button } from '@/components/ui/button'
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'
import { ToggleGroup, ToggleGroupItem } from '@/components/ui/toggle-group'
import type { ClientFile } from '@/types/client'

import { copyText } from '@/components/app/clipboard'
import { MCP_TOOLS, clientCommands, guessSystem, matchesSystem, orderFiles, systemLabel, type McpTool, type SystemGuess } from './client-model'

/*
 * 设置 · 工具「命令行工具」（访问令牌之下）：平台这一版带的 arrisctl——版本、四个系统的下载（浏览器所在的系统排第一、标出来）、
 * 每个文件的大小与 SHA-256，下面几行命令（登录、MCP 的配置、装技能说明、更新）。这一版没带时只写一行。
 */

type NavigatorUAData = { platform?: string; getHighEntropyValues?: (hints: string[]) => Promise<{ architecture?: string }> }

/** 浏览器所在的系统：先按 userAgent，能拿到高精度的芯片信息（Chromium）时再细分 macOS 的两种。 */
function useSystemGuess(): SystemGuess {
  const data = (navigator as Navigator & { userAgentData?: NavigatorUAData }).userAgentData
  const [arch, setArch] = useState('')
  useEffect(() => {
    let live = true
    data
      ?.getHighEntropyValues?.(['architecture'])
      .then((v) => {
        if (live) setArch(v.architecture ?? '')
      })
      .catch(() => {})
    return () => {
      live = false
    }
  }, [data])
  return guessSystem(navigator.userAgent, data?.platform ?? navigator.platform, arch)
}

/** 字节写成 MB（一位小数）；鼠标停上去看字节数。 */
const sizeText = (n: number) => (n >= 1024 * 1024 ? `${(n / 1024 / 1024).toFixed(1)} MB` : `${Math.max(1, Math.round(n / 1024))} KB`)

function CopyButton({ text, label }: { text: string; label: string }) {
  const [copied, setCopied] = useState(false)
  return (
    <Button
      size="icon-sm"
      variant="ghost"
      aria-label={`复制${label}`}
      className="shrink-0 text-ink3 hover:text-ink"
      onClick={async (event) => {
        setCopied(await copyText(text, event.currentTarget))
      }}
    >
      {copied ? <Check aria-hidden className="size-4 text-ok" /> : <Copy aria-hidden className="size-4" />}
    </Button>
  )
}

function FileRow({ file, mine }: { file: ClientFile; mine: boolean }) {
  return (
    <li className="flex flex-col gap-0.5 border-b border-line px-(--panel-x) py-2 last:border-b-0">
      <div className="flex min-w-0 flex-wrap items-center gap-x-3 gap-y-1">
        <a href={clientDownloadHref(file.name)} download={file.name} className="text-link inline-flex min-w-0 items-center gap-1.5 font-mono text-sm">
          <Download aria-hidden className="size-3.5 shrink-0" />
          <span className="truncate">{file.name}</span>
        </a>
        <span className="text-sm text-ink2">{systemLabel(file)}</span>
        {mine && <StatusTag tone="ok">本机系统</StatusTag>}
        <span className="ml-auto text-sm text-ink2 tabular-nums" title={`${file.size.toLocaleString('zh-CN')} 字节`}>
          {sizeText(file.size)}
        </span>
      </div>
      <div className="flex min-w-0 items-center gap-1">
        <code aria-label={`${file.name} 的 SHA-256`} className="min-w-0 font-mono text-xs break-all text-ink3 select-all">
          {`SHA-256 ${file.sha256}`}
        </code>
        <CopyButton text={file.sha256} label={`${file.name} 的 SHA-256`} />
      </div>
    </li>
  )
}

function Commands({ files, initial }: { files: readonly ClientFile[]; initial: ClientFile }) {
  const [name, setName] = useState(initial.name)
  const [tool, setTool] = useState<McpTool>('claude')
  const file = files.find((f) => f.name === name) ?? initial
  const lines = clientCommands(file, window.location.origin, tool)
  return (
    <div className="flex flex-col gap-2 border-t border-line px-(--panel-x) py-3">
      <div className="flex flex-wrap items-center gap-2">
        <Select<string> value={file.name} onValueChange={(next) => next && setName(next)}>
          <SelectTrigger aria-label="命令的系统" className="w-auto min-w-40">
            <SelectValue>{(v: string) => systemLabel(files.find((f) => f.name === v) ?? file)}</SelectValue>
          </SelectTrigger>
          <SelectContent>
            {files.map((f) => (
              <SelectItem key={f.name} value={f.name}>
                {systemLabel(f)}
              </SelectItem>
            ))}
          </SelectContent>
        </Select>
        <ToggleGroup<string> aria-label="MCP 的工具" size="sm" value={tool} onValueChange={(next) => next && setTool(next as McpTool)}>
          {MCP_TOOLS.map((t) => (
            <ToggleGroupItem key={t.value} value={t.value}>
              {t.label}
            </ToggleGroupItem>
          ))}
        </ToggleGroup>
      </div>
      <ul className="flex flex-col gap-1">
        {lines.map((l) => (
          <li key={l.key} className="flex min-w-0 items-center gap-1 rounded-md border border-line bg-bg pl-2.5">
            <code className="min-w-0 flex-1 py-1.5 font-mono text-xs break-all text-ink select-all">{l.line}</code>
            <CopyButton text={l.line} label="命令" />
          </li>
        ))}
      </ul>
    </div>
  )
}

export function ClientPanel() {
  const release = useClientRelease()
  const guess = useSystemGuess()
  let body: React.ReactNode
  if (release.isPending) body = <StateLine kind="loading">正在读取命令行工具…</StateLine>
  else if (release.isError) {
    body = (
      <StateLine
        kind="error"
        action={
          <Button size="sm" onClick={() => void release.refetch()}>
            重试
          </Button>
        }
      >
        {errorMessage(release.error, '读取失败')}
      </StateLine>
    )
  } else if (release.data.files.length === 0) body = <StateLine>这一版没有带命令行工具</StateLine>
  else {
    const files = orderFiles(release.data.files, guess)
    const first = files[0] as ClientFile
    body = (
      <>
        <ul aria-label="下载">
          {files.map((f) => (
            <FileRow key={f.name} file={f} mine={matchesSystem(f, guess)} />
          ))}
        </ul>
        <Commands key={first.name} files={files} initial={first} />
      </>
    )
  }
  return (
    <Panel>
      <PanelHeader title="命令行工具" description={release.data ? <span className="font-mono">{release.data.version}</span> : undefined} />
      {body}
    </Panel>
  )
}
