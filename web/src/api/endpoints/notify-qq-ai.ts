import { ApiError, apiFetch, withReauth } from '@/api/http'
import { sampleForbidden, sampleRequireStepUp, sampleResponse, sampleViewer, usesBackendAuth } from '@/api/sample'
import {
  QQ_AI_SCENARIOS,
  type QqAiScenario,
  bumpSampleQqAiRevision,
  sampleQqAi,
  sampleQqAiRecord,
  sampleQqAiScenario,
  sampleQqAiTestWait,
  saveSampleQqAi,
  setSampleQqAiScenario,
  testSampleQqAi,
} from '@/fixtures/notify-qq-ai'
import type { QqAi, QqAiInput, QqAiTestResult } from '@/types/notify'

/*
 * 通知设置里 QQ 机器人的模糊指令识别：每个函数对应 internal/api/routes_notify_qq_ai.go 里的一个接口，全部要 settings.notify。
 *
 * API 密钥只出现在保存的请求体里（调用方不把它放进任何缓存和状态）。保存、测试连接要身份确认：没确认时 403 reauth_required、
 * 什么都没变、没有出网，请求层弹出身份确认、确认后原样重发。
 *
 * 开发服务器上选了示例身份时改用示例数据（src/fixtures/notify-qq-ai.ts），分支写成 `if (import.meta.env.DEV && …)`，
 * 生产构建里连同示例数据被删掉。
 */

type Options = { signal?: AbortSignal }

/** GET /api/notify/qq/ai：配置、版本号、最近一次测试连接、运行状态、计数。 */
export async function fetchQqAi(options: Options = {}): Promise<QqAi> {
  if (import.meta.env.DEV && !usesBackendAuth()) {
    return sampleResponse(() => {
      requireNotify()
      return sampleQqAi()
    })
  }
  return apiFetch<QqAi>('/api/notify/qq/ai', { signal: options.signal })
}

/**
 * PUT /api/notify/qq/ai：带 expected_revision，其余不传是不改。回答同 GET。要身份确认。
 * 409 qq_ai_revision_conflict、qq_ai_untested、qq_ai_incomplete；400 bad_base_url、bad_model、bad_api_key、bad_thinking、
 * bad_token_param、bad_max_tokens、bad_timeout、qq_ai_key_required。
 */
export async function saveQqAi(input: QqAiInput): Promise<QqAi> {
  if (import.meta.env.DEV && !usesBackendAuth()) return withReauth(() => sampleResponse(() => sampleSave(input)))
  return apiFetch<QqAi>('/api/notify/qq/ai', { method: 'PUT', body: input })
}

/**
 * POST /api/notify/qq/ai/test：用保存着的那一版做一次测试连接，实际执行了的一律 200。要身份确认。
 * 409 qq_ai_revision_conflict、qq_ai_incomplete；429 qq_ai_test_limited（ApiError.retryAfter）。
 */
export async function testQqAi(expectedRevision: number): Promise<QqAiTestResult> {
  if (import.meta.env.DEV && !usesBackendAuth()) {
    return withReauth(async () => {
      // 身份确认、版本号这些本地拒绝马上回答；真的去连的那一下要一会儿
      const result = await sampleResponse(() => sampleTest(expectedRevision))
      await new Promise((resolve) => setTimeout(resolve, 900))
      return result
    })
  }
  return apiFetch<QqAiTestResult>('/api/notify/qq/ai/test', { method: 'POST', body: { expected_revision: expectedRevision } })
}

export type { QqAiScenario }

/** 示例模式下能切的几种状态和现在是哪一种；不是示例模式时为 null。 */
export function sampleQqAiScenarios(): { list: readonly { key: QqAiScenario; label: string }[]; current: QqAiScenario } | null {
  if (!import.meta.env.DEV || usesBackendAuth()) return null
  return { list: QQ_AI_SCENARIOS, current: sampleQqAiScenario() }
}

/** 示例模式下换一种状态。 */
export function switchSampleQqAi(scenario: QqAiScenario): void {
  if (!import.meta.env.DEV || usesBackendAuth()) return
  setSampleQqAiScenario(scenario)
}

/** 示例模式下模拟别处保存了一次（版本号往前推、页面不知道）。 */
export function bumpSampleQqAi(): void {
  if (!import.meta.env.DEV || usesBackendAuth()) return
  bumpSampleQqAiRevision()
}

// ───────────────────────── 示例数据 ─────────────────────────
/* 示例里也照服务端的规则拒绝，错误代号和说明与 internal/qqai 一致。 */

function requireNotify() {
  if (!sampleViewer().permissions.has('settings.notify')) sampleForbidden()
}

const bad = (code: string, message: string): never => {
  throw new ApiError(400, code, message)
}

const conflict = (code: string, message: string): never => {
  throw new ApiError(409, code, message)
}

/** 不会是公网服务的顶级域（同 qqai.reservedTLDs）。 */
const RESERVED = new Set(['localhost', 'local', 'internal', 'intranet', 'lan', 'home', 'corp', 'private', 'invalid', 'test', 'example', 'onion', 'arpa', 'localdomain'])
const LABEL = /^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$/
const SEGMENT = /^[A-Za-z0-9._~-]+$/

const fail = (reason: string) => bad('bad_base_url', reason)

/** 同 qqai.CanonicalBaseURL 的检查和规整（说明一致）。 */
function canonicalBase(raw: string): string {
  const s = raw.trim()
  if (s === '') return fail('服务地址为空')
  if (s.length > 512) return fail('服务地址超过 512 个字符')
  if (/[?#]/.test(s)) return fail('服务地址不能带 ? 或 #')
  if (s.includes('@')) return fail('服务地址不能含用户名或密码')
  if (/[%\\]/.test(s) || /[^!-~]/.test(s)) return fail('服务地址格式不对')
  const m = /^([a-z][a-z0-9+.-]*):\/\/([^/]*)(.*)$/i.exec(s)
  if (!m) return fail('服务地址格式不对')
  if ((m[1] ?? '').toLowerCase() !== 'https') return fail('服务地址须为 https')
  let host = (m[2] ?? '').toLowerCase()
  const port = /:(\d*)$/.exec(host)
  if (port) {
    if (port[1] !== '443') return fail('服务地址只能用 443 端口')
    host = host.slice(0, -port[0].length)
  }
  if (host.startsWith('[') || /^[\d.]+$/.test(host)) return fail('服务地址的主机须为域名')
  const labels = host.split('.')
  const tld = labels.at(-1) ?? ''
  if (host.length > 253 || labels.length < 2 || RESERVED.has(tld) || /^\d+$/.test(tld) || !labels.every((l) => LABEL.test(l))) {
    return fail('服务地址的主机须为公网域名')
  }
  const path = (m[3] ?? '').replace(/\/+$/, '')
  if (path !== '' && !path.slice(1).split('/').every((seg) => seg !== '.' && seg !== '..' && SEGMENT.test(seg))) return fail('服务地址的路径不对')
  if (/\/chat\/completions$/i.test(path)) return fail('填基础地址，不带 /chat/completions')
  return `https://${host}${path}`
}

/** 同 qqai.Service.Save 的检查。 */
function sampleSave(input: QqAiInput): QqAi {
  requireNotify()
  sampleRequireStepUp()
  const base = input.base_url === undefined ? undefined : canonicalBase(input.base_url)
  let model: string | undefined
  if (input.model !== undefined) {
    model = input.model.trim()
    if (!/^[A-Za-z0-9._/:-]{1,160}$/.test(model)) bad('bad_model', '模型 ID 应为 1–160 个字母、数字或 . _ - / :')
  }
  if (input.thinking !== undefined && input.thinking !== 'default' && input.thinking !== 'deepseek_disabled') {
    bad('bad_thinking', '思考模式只能是 default 或 deepseek_disabled')
  }
  if (input.token_param !== undefined && input.token_param !== 'max_tokens' && input.token_param !== 'max_completion_tokens') {
    bad('bad_token_param', '输出上限的参数只能是 max_tokens 或 max_completion_tokens')
  }
  if (input.max_tokens !== undefined && (input.max_tokens < 64 || input.max_tokens > 256)) bad('bad_max_tokens', '输出上限应为 64–256')
  if (input.timeout_seconds !== undefined && (input.timeout_seconds < 1 || input.timeout_seconds > 8)) bad('bad_timeout', '超时应为 1–8 秒')
  if (input.api_key !== undefined) {
    if (input.clear_api_key) bad('bad_api_key', 'api_key 和 clear_api_key 不能同时给')
    if (!/^[!-~]{1,2048}$/.test(input.api_key)) bad('bad_api_key', 'API 密钥应为 1–2048 个可见 ASCII 字符')
  }
  const old = sampleQqAiRecord()
  if (input.expected_revision !== old.revision) conflict('qq_ai_revision_conflict', '配置已有变化，未保存')
  const nextBase = base ?? old.base_url
  const nextModel = model ?? old.model
  const baseMoved = nextBase !== old.base_url
  if (input.api_key !== undefined && nextBase === '') bad('bad_base_url', '须填写服务地址')
  if (input.api_key === undefined && !input.clear_api_key && baseMoved && old.key !== null) {
    bad('qq_ai_key_required', '改服务地址须重新填写 API 密钥')
  }
  const nextKey = input.api_key ?? (input.clear_api_key || baseMoved ? null : old.key)
  const profileChanged =
    baseMoved ||
    nextModel !== old.model ||
    (input.thinking !== undefined && input.thinking !== sampleQqAi().thinking) ||
    (input.token_param !== undefined && input.token_param !== sampleQqAi().token_param) ||
    (input.max_tokens !== undefined && input.max_tokens !== sampleQqAi().max_tokens) ||
    (input.timeout_seconds !== undefined && input.timeout_seconds !== sampleQqAi().timeout_seconds) ||
    nextKey !== old.key
  const enabled = input.enabled ?? old.enabled
  if (enabled && (input.enabled !== undefined || !profileChanged)) {
    if (nextBase === '' || nextModel === '' || nextKey === null) conflict('qq_ai_incomplete', '服务地址、API 密钥或模型未填写')
    if (profileChanged || old.passed !== old.profile) conflict('qq_ai_untested', '当前配置未通过测试连接')
  }
  saveSampleQqAi(input, base, model)
  return sampleQqAi()
}

/** 同 qqai.Service.Test 的本地拒绝：版本号、没填齐、限次。 */
function sampleTest(expectedRevision: number): QqAiTestResult {
  requireNotify()
  sampleRequireStepUp()
  const r = sampleQqAiRecord()
  if (expectedRevision !== r.revision) conflict('qq_ai_revision_conflict', '配置已有变化，未测试')
  if (r.base_url === '' || r.model === '' || r.key === null) conflict('qq_ai_incomplete', '服务地址、API 密钥或模型未填写')
  const wait = sampleQqAiTestWait()
  if (wait !== null) throw new ApiError(429, 'qq_ai_test_limited', '测试连接过于频繁', wait)
  return testSampleQqAi()
}
