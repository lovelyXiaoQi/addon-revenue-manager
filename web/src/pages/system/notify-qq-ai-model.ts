/*
 * 通知设置里「模糊指令识别」那一块不涉及 React 的部分：各个代号的本地说法、运行状态的叫法、配置表单的检查和要提交的内容、
 * 启用不了的原因、DeepSeek 预设。node --test 可以直接加载（运行时只用相对路径 + .ts 导入）。
 */
import type { QqAi, QqAiInput, QqAiThinking, QqAiTokenParam } from '@/types/notify'

/** 与 components/app/status-tag 的 tone 相同（这里不能引用 .tsx）。 */
export type Tone = 'neutral' | 'ok' | 'warn' | 'bad'
export type Tag = { tone: Tone; label: string }

// ───────────────────────── 代号的说法 ─────────────────────────

/** 测试连接、调用失败、暂停和冷却原因的本地说法（不用上游的原文）。 */
export const AI_CODE_TEXT: Readonly<Record<string, string>> = {
  ok: '通过',
  bad_config: '地址不合规则',
  blocked_address: '地址被拦',
  redirect: '上游要求跳转',
  dns: '域名解析失败',
  tls: '证书或握手失败',
  unreachable: '连不上',
  timeout: '超时',
  auth: '鉴权失败',
  forbidden: '无权访问',
  billing: '账户欠费',
  model_not_found: '模型不存在',
  endpoint_or_model: '路径或模型不对',
  rate_limited: '限频',
  quota_or_rate_unknown: '额度或限频',
  overloaded: '服务过载',
  unsupported: '请求写法不受支持',
  upstream_error: '上游报错',
  bad_response: '回复无法解析',
  truncated: '输出截断',
  invalid_intent: '识别结果不对',
  key_unreadable: '密钥解不开',
  local_limit: '在途调用已满',
  circuit: '熔断',
}

/** 代号的说法；后端以后加的原样给出。 */
export function aiCodeText(code: string): string {
  return AI_CODE_TEXT[code] ?? code
}

const RUNTIME: Record<string, Tag> = {
  off: { tone: 'neutral', label: '不调用' },
  ok: { tone: 'ok', label: '正常' },
  paused: { tone: 'bad', label: '暂停' },
  cooldown: { tone: 'warn', label: '冷却' },
}

/** 运行状态的标签。 */
export function runtimeTag(state: string): Tag {
  return RUNTIME[state] ?? { tone: 'neutral', label: state }
}

export const THINKING_OPTIONS: readonly { value: QqAiThinking; label: string }[] = [
  { value: 'default', label: '服务默认' },
  { value: 'deepseek_disabled', label: 'DeepSeek · 停用思考' },
]

export const TOKEN_PARAM_OPTIONS: readonly { value: QqAiTokenParam; label: string }[] = [
  { value: 'max_tokens', label: 'max_tokens' },
  { value: 'max_completion_tokens', label: 'max_completion_tokens' },
]

export function thinkingLabel(value: string): string {
  return THINKING_OPTIONS.find((o) => o.value === value)?.label ?? value
}

/** DeepSeek 预设：只填服务地址和思考模式，模型 ID 由管理员填。 */
export const DEEPSEEK_PRESET = { baseUrl: 'https://api.deepseek.com', thinking: 'deepseek_disabled' } as const

// ───────────────────────── 配置齐没齐 ─────────────────────────

/** 调用要的三样：服务地址、API 密钥、模型 ID。 */
export type NeedField = 'base_url' | 'api_key' | 'model'

const NEED_LABEL: Record<NeedField, string> = { base_url: '地址', api_key: '密钥', model: '模型' }

/** 「没配置齐（缺地址、模型）」；都齐时为 null。启用和测试连接用同一句。 */
export function missingText(missing: readonly NeedField[]): string | null {
  return missing.length > 0 ? `没配置齐（缺${missing.map((f) => NEED_LABEL[f]).join('、')}）` : null
}

// ───────────────────────── 启用 ─────────────────────────

/**
 * 启用不了的原因：没配置齐（地址、密钥、模型缺哪个）、配置改过要重测、当前配置测试没通过、没测过。能启用时为 null。
 * 已经启用着的不用问（停用总是可以）。
 */
export function enableBlock(ai: Pick<QqAi, 'base_url' | 'model' | 'has_api_key' | 'tested' | 'last_test'>): string | null {
  const missing: NeedField[] = []
  if (!ai.base_url) missing.push('base_url')
  if (!ai.has_api_key) missing.push('api_key')
  if (!ai.model) missing.push('model')
  const text = missingText(missing)
  if (text) return text
  if (ai.tested) return null
  if (!ai.last_test) return '没测过'
  if (!ai.last_test.current) return '配置改过，要重测'
  return '测试未通过'
}

// ───────────────────────── 配置表单 ─────────────────────────

export type AiForm = {
  baseUrl: string
  model: string
  thinking: QqAiThinking
  tokenParam: QqAiTokenParam
  maxTokens: string
  timeout: string
  /** 清除 API 密钥（和新密钥互斥）。 */
  clearKey: boolean
}

/** API 密钥只在提交时从输入框读，这里是读到的值（不放进 React 状态）。 */
export type AiField = 'base_url' | 'api_key' | 'model' | 'max_tokens' | 'timeout'
export type AiFormProblem = { field: AiField | null; message: string }

export function aiFormInitial(ai: Pick<QqAi, 'base_url' | 'model' | 'thinking' | 'token_param' | 'max_tokens' | 'timeout_seconds'>): AiForm {
  return {
    baseUrl: ai.base_url,
    model: ai.model,
    thinking: ai.thinking,
    tokenParam: ai.token_param,
    maxTokens: String(ai.max_tokens),
    timeout: String(ai.timeout_seconds),
    clearKey: false,
  }
}

/**
 * 别处改过之后（定时刷新、版本冲突重新取到的）表单的样子：动过的项留着填的，没动过的换成新的配置。
 */
export function rebaseForm(latest: Parameters<typeof aiFormInitial>[0], form: AiForm, edited: ReadonlySet<keyof AiForm>): AiForm {
  const next = aiFormInitial(latest)
  for (const key of edited) (next as Record<keyof AiForm, unknown>)[key] = form[key]
  return next
}

/**
 * 地址的粗略规整（只为判断改没改：小写的 scheme 和主机、去掉 :443 和末尾的 /）；合不合规则以服务端为准。
 */
export function roughBaseUrl(raw: string): string {
  const s = raw.trim().replace(/\/+$/, '')
  const m = /^([a-z][a-z0-9+.-]*):\/\/([^/]*)(.*)$/i.exec(s)
  if (!m) return s
  const host = (m[2] ?? '').toLowerCase().replace(/:443$/, '')
  return `${(m[1] ?? '').toLowerCase()}://${host}${m[3] ?? ''}`
}

/** 服务地址改了没有（按粗略规整比较）。 */
export function baseChanged(form: Pick<AiForm, 'baseUrl'>, ai: Pick<QqAi, 'base_url'>): boolean {
  return roughBaseUrl(form.baseUrl) !== ai.base_url
}

const MODEL = /^[A-Za-z0-9._/:-]{1,160}$/
const KEY = /^[!-~]{1,2048}$/
const INT = /^\d+$/

/**
 * 发出去之前能查出来的问题（说法同 internal/qqai）。地址只查几条明显的（https、? #、完整的操作路径），其余以服务端为准。
 * 改了地址而原来有密钥时，要么填新密钥、要么勾清除。
 */
export function aiFormProblem(form: AiForm, key: string, ai: Pick<QqAi, 'base_url' | 'model' | 'has_api_key'>): AiFormProblem | null {
  const base = form.baseUrl.trim()
  if (base === '' && ai.base_url !== '') return { field: 'base_url', message: '服务地址为空' }
  if (base !== '') {
    if (!/^https:\/\//i.test(base)) return { field: 'base_url', message: '服务地址须为 https' }
    if (/[?#]/.test(base)) return { field: 'base_url', message: '服务地址不能带 ? 或 #' }
    if (/\/chat\/completions\/*$/i.test(base)) return { field: 'base_url', message: '填基础地址，不带 /chat/completions' }
  }
  if (key !== '' && !KEY.test(key)) return { field: 'api_key', message: 'API 密钥应为 1–2048 个可见 ASCII 字符' }
  if (key !== '' && base === '') return { field: 'base_url', message: '须填写服务地址' }
  if (key === '' && !form.clearKey && ai.has_api_key && base !== '' && baseChanged(form, ai)) {
    return { field: 'api_key', message: '改服务地址须重新填写 API 密钥' }
  }
  const model = form.model.trim()
  if ((model !== '' || ai.model !== '') && !MODEL.test(model)) return { field: 'model', message: '模型 ID 应为 1–160 个字母、数字或 . _ - / :' }
  const max = Number(form.maxTokens.trim())
  if (!INT.test(form.maxTokens.trim()) || max < 64 || max > 256) return { field: 'max_tokens', message: '输出上限应为 64–256' }
  const timeout = Number(form.timeout.trim())
  if (!INT.test(form.timeout.trim()) || timeout < 1 || timeout > 8) return { field: 'timeout', message: '超时应为 1–8 秒' }
  return null
}

/**
 * 要提交的内容：只带改了的项（没变的不传是不改），带上看到的版本号。地址没填过、这次也空着的不传。
 * 什么都没改时返回 null（不发请求）；还没保存过时总要发一次（建出这份配置）。
 */
export function aiInput(
  form: AiForm,
  key: string,
  ai: Pick<QqAi, 'configured' | 'revision' | 'base_url' | 'model' | 'thinking' | 'token_param' | 'max_tokens' | 'timeout_seconds' | 'has_api_key'>,
): QqAiInput | null {
  const input: QqAiInput = { expected_revision: ai.revision }
  const base = form.baseUrl.trim()
  if (base !== '' && baseChanged(form, ai)) input.base_url = base
  const model = form.model.trim()
  if (model !== '' && model !== ai.model) input.model = model
  if (form.thinking !== ai.thinking) input.thinking = form.thinking
  if (form.tokenParam !== ai.token_param) input.token_param = form.tokenParam
  const max = Number(form.maxTokens.trim())
  if (max !== ai.max_tokens) input.max_tokens = max
  const timeout = Number(form.timeout.trim())
  if (timeout !== ai.timeout_seconds) input.timeout_seconds = timeout
  if (key !== '') input.api_key = key
  else if (form.clearKey && ai.has_api_key) input.clear_api_key = true
  if (Object.keys(input).length === 1 && ai.configured) return null
  return input
}

/**
 * 照表单（存下之后的样子）测试连接还缺哪几样：服务地址、API 密钥（已设置而没勾清除，或这次填了）、模型 ID。
 * 缺着时测试按钮不可用（服务端会 409 qq_ai_incomplete）；保存不受它限制，可以只存一部分。
 */
export function testMissing(form: Pick<AiForm, 'baseUrl' | 'model' | 'clearKey'>, keyFilled: boolean, ai: Pick<QqAi, 'has_api_key'>): NeedField[] {
  const missing: NeedField[] = []
  if (form.baseUrl.trim() === '') missing.push('base_url')
  if (!keyFilled && (!ai.has_api_key || form.clearKey)) missing.push('api_key')
  if (form.model.trim() === '') missing.push('model')
  return missing
}

/** 表单里有没有没保存的改动（填了密钥、勾了清除也算）。 */
export function aiDirty(form: AiForm, keyFilled: boolean, ai: Parameters<typeof aiInput>[2]): boolean {
  return keyFilled || aiInput(form, '', { ...ai, configured: true }) !== null
}

/** 服务端的错误落到哪个框；其余（版本冲突、没配置齐……）写在按钮上面。 */
export function aiErrorField(code: string): AiField | null {
  switch (code) {
    case 'bad_base_url':
      return 'base_url'
    case 'bad_api_key':
    case 'qq_ai_key_required':
      return 'api_key'
    case 'bad_model':
      return 'model'
    case 'bad_max_tokens':
      return 'max_tokens'
    case 'bad_timeout':
      return 'timeout'
    default:
      return null
  }
}

/** 版本号对不上（别处改过）：重新取配置，表单里填的留着。 */
export const REVISION_CONFLICT = 'qq_ai_revision_conflict'

/** 测试连接被限次时，本机时钟上的可以再测的时刻（毫秒）。 */
export function retryDeadline(retryAfter: number | null, nowMs: number): number {
  return nowMs + Math.max(1, retryAfter ?? 60) * 1000
}

/** 计数的一行：「调用 12 · 认出 9 · 没认出 2 · 失败 1 · 本地拦下 3 · 不可用 0」。 */
export function countsLine(c: QqAi['counts']): string {
  return [
    `调用 ${c.calls}`,
    `认出 ${c.recognized}`,
    `没认出 ${c.unrecognized}`,
    `失败 ${c.failed}`,
    `本地拦下 ${c.filtered}`,
    `不可用 ${c.unavailable}`,
  ].join(' · ')
}
