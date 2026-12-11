import assert from 'node:assert/strict'
import { describe, test } from 'node:test'

import type { ClientFile } from '@/types/client'

import { MCP_TOOLS, clientCommands, guessSystem, orderFiles, systemLabel } from './client-model.ts'

const file = (os: ClientFile['os'], arch: ClientFile['arch'], name: string): ClientFile => ({ os, arch, name, size: 1, sha256: '0'.repeat(64) })

/** 服务端的顺序：windows/amd64、darwin/arm64、darwin/amd64、linux/amd64。 */
const FILES = [
  file('windows', 'amd64', 'arrisctl-windows-amd64.exe'),
  file('darwin', 'arm64', 'arrisctl-darwin-arm64'),
  file('darwin', 'amd64', 'arrisctl-darwin-amd64'),
  file('linux', 'amd64', 'arrisctl-linux-amd64'),
]

const UA = {
  windows: 'Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/140.0 Safari/537.36',
  mac: 'Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.0 Safari/605.1.15',
  linux: 'Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/140.0 Safari/537.36',
  iphone: 'Mozilla/5.0 (iPhone; CPU iPhone OS 18_0 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.0 Mobile/15E148 Safari/604.1',
}

describe('命令行工具', () => {
  test('认系统：macOS 的芯片要看高精度信息，拿不到时两个都算', () => {
    assert.deepEqual(guessSystem(UA.windows), { os: 'windows', arch: 'amd64' })
    assert.deepEqual(guessSystem(UA.mac), { os: 'darwin', arch: null })
    assert.deepEqual(guessSystem(UA.mac, 'macOS', 'arm'), { os: 'darwin', arch: 'arm64' })
    assert.deepEqual(guessSystem(UA.mac, 'macOS', 'x86'), { os: 'darwin', arch: 'amd64' })
    assert.deepEqual(guessSystem(UA.linux), { os: 'linux', arch: 'amd64' })
    assert.equal(guessSystem(UA.iphone), null)
  })

  test('本机的排第一，其余照服务端的顺序', () => {
    const names = (guess: Parameters<typeof orderFiles>[1]) => orderFiles(FILES, guess).map((f) => f.name)
    assert.deepEqual(names(guessSystem(UA.linux)), ['arrisctl-linux-amd64', 'arrisctl-windows-amd64.exe', 'arrisctl-darwin-arm64', 'arrisctl-darwin-amd64'])
    assert.deepEqual(names(guessSystem(UA.mac, 'macOS', 'x86')), ['arrisctl-darwin-amd64', 'arrisctl-windows-amd64.exe', 'arrisctl-darwin-arm64', 'arrisctl-linux-amd64'])
    assert.deepEqual(names(guessSystem(UA.mac)), ['arrisctl-darwin-arm64', 'arrisctl-darwin-amd64', 'arrisctl-windows-amd64.exe', 'arrisctl-linux-amd64'])
    assert.deepEqual(names(null), FILES.map((f) => f.name))
    assert.deepEqual(FILES.map(systemLabel), ['Windows x64', 'macOS Apple 芯片', 'macOS Intel', 'Linux x64'])
  })

  test('命令：Windows PowerShell 带 &；macOS、Linux 先 chmod +x；平台地址是当前页面的 origin', () => {
    const origin = 'https://arris.example.cn'
    assert.deepEqual(
      clientCommands(FILES[0] as ClientFile, origin, 'claude').map((c) => c.line),
      [
        '& ".\\arrisctl-windows-amd64.exe" login --url https://arris.example.cn',
        '& ".\\arrisctl-windows-amd64.exe" mcp config claude',
        '& ".\\arrisctl-windows-amd64.exe" skill install',
        '& ".\\arrisctl-windows-amd64.exe" update',
      ],
    )
    assert.deepEqual(
      clientCommands(FILES[1] as ClientFile, origin, 'vscode').map((c) => c.line),
      [
        'chmod +x ./arrisctl-darwin-arm64 && ./arrisctl-darwin-arm64 login --url https://arris.example.cn',
        './arrisctl-darwin-arm64 mcp config vscode',
        './arrisctl-darwin-arm64 skill install',
        './arrisctl-darwin-arm64 update',
      ],
    )
    assert.deepEqual(
      MCP_TOOLS.map((t) => t.value),
      ['claude', 'codex', 'gemini', 'vscode'],
    )
  })
})
