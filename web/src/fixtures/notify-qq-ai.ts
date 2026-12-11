import type { UnixSeconds } from '@/types/common'
import type { QqAi, QqAiInput, QqAiTestResult } from '@/types/notify'

/*
 * 通知设置里「模糊指令识别」的示例数据（开发服务器上选了示例身份时用）：没配置、配好没测、正常、暂停（鉴权失败）、冷却
 * 几种状态，设置页上可以切换。保存、测试的规则照 internal/qqai（config.go 的 Save、recognize.go 的 Test），错误代号和说明一致；
 * 规则的检查在 api/endpoints/notify-qq-ai.ts，这里只管状态。
 *
 * 示例里测试连接的结果按模型 ID 里带的代号挑（如 deepseek-chat-billing → 账户欠费），什么都不带的通过；「暂停」那种状态下
 * 测试仍是鉴权失败。同一个人 10 分钟最多测 3 次，再测回 429。
 */

export type QqAiScenario = 'none' | 'untested' | 'ok' | 'paused' | 'cooldown'

export const QQ_AI_SCENARIOS: readonly { key: QqAiScenario; label: string }[] = [
  { key: 'none', label: '没配置' },
  { key: 'untested', label: '配好没测' },
  { key: 'ok', label: '正常' },
  { key: 'paused', label: '暂停（鉴权失败）' },
  { key: 'cooldown', label: '冷却' },
]

const nowSec = (): UnixSeconds => Math.floor(Date.now() / 1000)

/** 示例里「保存」着的样子：密钥只在示例内存里；profile 是模型配置的代数（同后端）。 */
type AiRecord = {
  configured: boolean
  revision: number
  profile: number
  enabled: boolean
  base_url: string
  model: string
  thinking: QqAi['thinking']
  token_param: QqAi['token_param']
  max_tokens: number
  timeout_seconds: number
  key: string | null
  /** 测试通过的是哪一代。 */
  passed: number | null
  lastTest: (Omit<NonNullable<QqAi['last_test']>, 'current'> & { profile: number }) | null
  updated_at: UnixSeconds | null
  /** 暂停、冷却（没有时为 null：能用就正常，不能用就不调用）。 */
  hold: { state: 'paused' | 'cooldown'; code: string; since: UnixSeconds; until: UnixSeconds | null } | null
  lastFailure: { code: string; at: UnixSeconds } | null
  counts: QqAi['counts']
  /** 「暂停」那种状态下测试的结果。 */
  testCode: string | null
}

const ZERO = { calls: 0, recognized: 0, unrecognized: 0, failed: 0, filtered: 0, unavailable: 0 }

function blank(): AiRecord {
  return {
    configured: false,
    revision: 0,
    profile: 0,
    enabled: false,
    base_url: '',
    model: '',
    thinking: 'default',
    token_param: 'max_tokens',
    max_tokens: 96,
    timeout_seconds: 4,
    key: null,
    passed: null,
    lastTest: null,
    updated_at: null,
    hold: null,
    lastFailure: null,
    counts: { ...ZERO },
    testCode: null,
  }
}

function build(s: QqAiScenario): AiRecord {
  const now = nowSec()
  const configured: AiRecord = {
    ...blank(),
    configured: true,
    revision: 3,
    profile: 2,
    base_url: 'https://api.deepseek.com',
    model: 'deepseek-chat',
    thinking: 'deepseek_disabled',
    key: 'sample-api-key',
    updated_at: now - 2 * 86_400,
  }
  switch (s) {
    case 'none':
      return blank()
    case 'untested':
      return configured
    case 'ok':
      return {
        ...configured,
        revision: 4,
        enabled: true,
        passed: 2,
        lastTest: { at: now - 2 * 86_400 + 120, ok: true, code: 'ok', upstream_status: 200, elapsed_ms: 812, revision: 3, profile: 2 },
        lastFailure: { code: 'timeout', at: now - 5 * 3600 },
        counts: { calls: 23, recognized: 18, unrecognized: 4, failed: 1, filtered: 3, unavailable: 0 },
      }
    case 'paused':
      return {
        ...configured,
        revision: 4,
        enabled: true,
        passed: 2,
        lastTest: { at: now - 6 * 86_400, ok: true, code: 'ok', upstream_status: 200, elapsed_ms: 905, revision: 3, profile: 2 },
        hold: { state: 'paused', code: 'auth', since: now - 40 * 60, until: null },
        lastFailure: { code: 'auth', at: now - 40 * 60 },
        counts: { calls: 9, recognized: 6, unrecognized: 2, failed: 1, filtered: 1, unavailable: 4 },
        testCode: 'auth',
      }
    case 'cooldown':
      return {
        ...configured,
        revision: 4,
        enabled: true,
        passed: 2,
        lastTest: { at: now - 3 * 86_400, ok: true, code: 'ok', upstream_status: 200, elapsed_ms: 760, revision: 3, profile: 2 },
        hold: { state: 'cooldown', code: 'rate_limited', since: now - 50, until: now + 70 },
        lastFailure: { code: 'rate_limited', at: now - 50 },
        counts: { calls: 41, recognized: 33, unrecognized: 5, failed: 3, filtered: 2, unavailable: 6 },
      }
  }
}

let scenario: QqAiScenario = 'untested'
let state: AiRecord = build('untested')
/** 测试连接的时刻（毫秒），算限次用。 */
let tests: number[] = []

export function sampleQqAiScenario(): QqAiScenario {
  return scenario
}

export function setSampleQqAiScenario(s: QqAiScenario): void {
  scenario = s
  state = build(s)
  tests = []
}

/** 别处改了一次（只把版本号往前推，模拟另一个管理员刚保存过）。 */
export function bumpSampleQqAiRevision(): void {
  state.revision += 1
  state.updated_at = nowSec()
}

function usable(r: AiRecord): boolean {
  return r.enabled && r.base_url !== '' && r.model !== '' && r.key !== null && r.passed === r.profile
}

/** 接口回答的样子（同 qqai.Status）。 */
export function sampleQqAi(): QqAi {
  const now = nowSec()
  const r = state
  if (r.hold?.state === 'cooldown' && r.hold.until !== null && r.hold.until <= now) r.hold = null
  const hold = usable(r) ? r.hold : null
  return {
    configured: r.configured,
    revision: r.revision,
    enabled: r.enabled,
    base_url: r.base_url,
    model: r.model,
    thinking: r.thinking,
    token_param: r.token_param,
    max_tokens: r.max_tokens,
    timeout_seconds: r.timeout_seconds,
    has_api_key: r.key !== null,
    tested: r.passed === r.profile,
    updated_at: r.updated_at,
    last_test: r.lastTest ? { ...withoutProfile(r.lastTest), current: r.lastTest.profile === r.profile } : null,
    runtime: {
      state: hold ? hold.state : usable(r) ? 'ok' : 'off',
      code: hold?.code ?? '',
      since: hold?.since ?? null,
      until: hold?.until ?? null,
      last_failure: r.lastFailure?.code ?? '',
      last_failure_at: r.lastFailure?.at ?? null,
    },
    counts: { ...r.counts },
  }
}

function withoutProfile({ profile: _profile, ...rest }: NonNullable<AiRecord['lastTest']>) {
  return rest
}

/** 现在的版本号、有没有密钥（endpoints 检查规则用）。 */
export function sampleQqAiRecord(): Readonly<Pick<AiRecord, 'configured' | 'revision' | 'base_url' | 'model' | 'key' | 'enabled' | 'profile' | 'passed'>> {
  return state
}

/**
 * 保存（检查已经在 endpoints 做过）：模型配置变了换一代，原来启用着而这次没说启用的自动停用，暂停、冷却清掉。
 * 什么都没变时不改版本号。
 */
export function saveSampleQqAi(input: QqAiInput, base: string | undefined, model: string | undefined): void {
  const old = state
  const next: AiRecord = { ...old }
  let changed = false
  const set = <K extends keyof AiRecord>(k: K, v: AiRecord[K] | undefined) => {
    if (v === undefined || v === old[k]) return
    next[k] = v
    changed = true
  }
  set('base_url', base)
  set('model', model)
  set('thinking', input.thinking)
  set('token_param', input.token_param)
  set('max_tokens', input.max_tokens)
  set('timeout_seconds', input.timeout_seconds)
  if (input.api_key !== undefined && input.api_key !== old.key) {
    next.key = input.api_key
    changed = true
  } else if (input.clear_api_key && old.key !== null) {
    next.key = null
    changed = true
  } else if (next.base_url !== old.base_url && old.key !== null) {
    next.key = null
  }
  if (changed || !old.configured) next.profile = old.profile + 1
  if (changed) {
    next.hold = null
    next.lastFailure = null
    next.testCode = null
  }
  if (input.enabled !== undefined) next.enabled = input.enabled
  else if (old.enabled && changed) next.enabled = false
  if (old.configured && !changed && next.enabled === old.enabled) return
  next.configured = true
  next.revision = old.revision + 1
  next.updated_at = nowSec()
  state = next
}

/** 能启用吗（同 Save 的检查）：齐了吗、当前这一代测过吗；把模型配置改了的保存会换代，看的是保存之后的。 */
export function sampleQqAiEnableProblem(): 'incomplete' | 'untested' | null {
  const r = state
  if (r.base_url === '' || r.model === '' || r.key === null) return 'incomplete'
  if (r.passed !== r.profile) return 'untested'
  return null
}

const TEST_CODES = [
  'quota_or_rate_unknown',
  'endpoint_or_model',
  'model_not_found',
  'blocked_address',
  'invalid_intent',
  'key_unreadable',
  'upstream_error',
  'rate_limited',
  'bad_response',
  'unreachable',
  'unsupported',
  'overloaded',
  'truncated',
  'forbidden',
  'redirect',
  'billing',
  'timeout',
  'auth',
  'dns',
  'tls',
]

const STATUS: { [code: string]: number | null } = {
  ok: 200,
  auth: 401,
  forbidden: 403,
  billing: 402,
  model_not_found: 404,
  endpoint_or_model: 404,
  rate_limited: 429,
  quota_or_rate_unknown: 429,
  overloaded: 503,
  unsupported: 400,
  upstream_error: 500,
  bad_response: 200,
  truncated: 200,
  invalid_intent: 200,
  redirect: 302,
}

/** 测试连接限次：10 分钟 3 次。超了返回还要等几秒。 */
export function sampleQqAiTestWait(): number | null {
  const nowMs = Date.now()
  tests = tests.filter((t) => nowMs - t < 10 * 60_000)
  if (tests.length < 3) return null
  const oldest = tests[0] ?? nowMs
  return Math.max(1, Math.ceil((oldest + 10 * 60_000 - nowMs) / 1000))
}

/** 测一次（检查已经在 endpoints 做过）：记进最近一次测试；通过了这一代可以启用、暂停冷却清掉；鉴权、欠费这类让运行时暂停。 */
export function testSampleQqAi(): QqAiTestResult {
  tests.push(Date.now())
  const r = state
  const code = r.testCode ?? TEST_CODES.find((c) => r.model.includes(c)) ?? 'ok'
  const ok = code === 'ok'
  const elapsed = ok ? 640 + Math.floor(Math.random() * 400) : code === 'timeout' ? r.timeout_seconds * 1000 : 180 + Math.floor(Math.random() * 300)
  const now = nowSec()
  r.lastTest = { at: now, ok, code, upstream_status: STATUS[code] ?? null, elapsed_ms: elapsed, revision: r.revision, profile: r.profile }
  if (ok) {
    r.passed = r.profile
    r.hold = null
  } else if (code === 'auth' || code === 'forbidden' || code === 'billing') {
    r.hold = { state: 'paused', code, since: now, until: null }
  }
  return { ok, code, upstream_status: STATUS[code] ?? null, elapsed_ms: elapsed, revision: r.revision }
}
