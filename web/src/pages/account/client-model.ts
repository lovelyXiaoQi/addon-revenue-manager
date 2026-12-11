/*
 * 设置 · 工具「命令行工具」：认浏览器所在的系统、排文件、拼命令。node --test 直接加载（只有类型导入）。
 */
import type { ClientArch, ClientFile, ClientOS } from '@/types/client'

/** 浏览器所在的系统；arch 为 null 是认不出（macOS 上没有高精度的平台信息时）。手机、认不出的系统为 null。 */
export type SystemGuess = { os: ClientOS; arch: ClientArch | null } | null

/**
 * 从 navigator 认系统：platform 是 userAgentData.platform（或 navigator.platform），arch 是 userAgentData 的高精度
 * architecture（'arm'、'x86'，拿不到时为空）。Windows、Linux 按 x64 算。
 */
export function guessSystem(userAgent: string, platform = '', arch = ''): SystemGuess {
  const text = `${platform} ${userAgent}`.toLowerCase()
  if (/android|iphone|ipad|ipod|mobile/.test(text)) return null
  if (/win/.test(text)) return { os: 'windows', arch: 'amd64' }
  if (/mac/.test(text)) return { os: 'darwin', arch: arch === 'arm' ? 'arm64' : arch === 'x86' ? 'amd64' : null }
  if (/linux|x11|cros/.test(text)) return arch === 'arm' ? { os: 'linux', arch: 'arm64' } : { os: 'linux', arch: 'amd64' }
  return null
}

/** 这个文件对得上浏览器的系统。 */
export function matchesSystem(file: Pick<ClientFile, 'os' | 'arch'>, guess: SystemGuess): boolean {
  return guess !== null && file.os === guess.os && (guess.arch === null || file.arch === guess.arch)
}

/** 对得上的排在前面，其余照服务端的顺序。 */
export function orderFiles<T extends Pick<ClientFile, 'os' | 'arch'>>(files: readonly T[], guess: SystemGuess): T[] {
  return [...files.filter((f) => matchesSystem(f, guess)), ...files.filter((f) => !matchesSystem(f, guess))]
}

const ARCH_LABEL: Record<ClientArch, string> = { amd64: 'x64', arm64: 'ARM64' }

/** 系统的叫法：Windows x64、macOS Apple 芯片、macOS Intel、Linux x64。 */
export function systemLabel(file: Pick<ClientFile, 'os' | 'arch'>): string {
  if (file.os === 'darwin') return file.arch === 'arm64' ? 'macOS Apple 芯片' : 'macOS Intel'
  return `${file.os === 'windows' ? 'Windows' : 'Linux'} ${ARCH_LABEL[file.arch]}`
}

export type McpTool = 'claude' | 'codex' | 'gemini' | 'vscode'

/** arrisctl mcp config 认的工具（第一版支持的四个）。 */
export const MCP_TOOLS: readonly { value: McpTool; label: string }[] = [
  { value: 'claude', label: 'Claude Code' },
  { value: 'codex', label: 'Codex CLI' },
  { value: 'gemini', label: 'Gemini CLI' },
  { value: 'vscode', label: 'VS Code' },
]

/**
 * 下载的文件放在当前目录时的几行命令：登录（Windows PowerShell 要带 &；macOS、Linux 先 chmod +x）、MCP 的配置、装技能说明、
 * 以后跟着平台更新。origin 是平台地址（当前页面的 origin）。
 */
export function clientCommands(file: Pick<ClientFile, 'os' | 'name'>, origin: string, tool: McpTool): { key: string; line: string }[] {
  const run = file.os === 'windows' ? `& ".\\${file.name}"` : `./${file.name}`
  const login = file.os === 'windows' ? `${run} login --url ${origin}` : `chmod +x ${run} && ${run} login --url ${origin}`
  return [
    { key: 'login', line: login },
    { key: 'mcp', line: `${run} mcp config ${tool}` },
    { key: 'skill', line: `${run} skill install` },
    { key: 'update', line: `${run} update` },
  ]
}
