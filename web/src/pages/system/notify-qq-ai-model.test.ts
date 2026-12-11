import assert from 'node:assert/strict'
import { describe, test } from 'node:test'

import type { QqAi } from '@/types/notify'

import {
  AI_CODE_TEXT,
  DEEPSEEK_PRESET,
  aiCodeText,
  aiDirty,
  aiErrorField,
  aiFormInitial,
  aiFormProblem,
  aiInput,
  baseChanged,
  countsLine,
  enableBlock,
  missingText,
  rebaseForm,
  retryDeadline,
  roughBaseUrl,
  runtimeTag,
  testMissing,
  thinkingLabel,
  type AiForm,
} from './notify-qq-ai-model.ts'

const NOW = 1_796_620_200

function ai(over: Partial<QqAi> = {}): QqAi {
  return {
    configured: true,
    revision: 3,
    enabled: false,
    base_url: 'https://api.deepseek.com',
    model: 'deepseek-chat',
    thinking: 'deepseek_disabled',
    token_param: 'max_tokens',
    max_tokens: 96,
    timeout_seconds: 4,
    has_api_key: true,
    tested: false,
    updated_at: NOW - 600,
    last_test: null,
    runtime: { state: 'off', code: '', since: null, until: null, last_failure: '', last_failure_at: null },
    counts: { calls: 0, recognized: 0, unrecognized: 0, failed: 0, filtered: 0, unavailable: 0 },
    ...over,
  }
}

const BLANK = ai({ configured: false, revision: 0, base_url: '', model: '', thinking: 'default', has_api_key: false, updated_at: null })

const form = (over: Partial<AiForm> = {}): AiForm => ({ ...aiFormInitial(ai()), ...over })

/** 后端 qqAITestResultView 的 code 枚举（routes_notify_qq_ai.go），加上运行时的 local_limit、circuit。 */
const BACKEND_CODES = [
  'ok', 'bad_config', 'blocked_address', 'redirect', 'dns', 'tls', 'unreachable', 'timeout', 'auth', 'forbidden', 'billing',
  'model_not_found', 'endpoint_or_model', 'rate_limited', 'quota_or_rate_unknown', 'overloaded', 'unsupported', 'upstream_error',
  'bad_response', 'truncated', 'invalid_intent', 'key_unreadable', 'local_limit', 'circuit',
]

describe('模糊指令识别：说法', () => {
  test('每个代号一个本地说法，互不重复；后端以后加的原样给出', () => {
    for (const code of BACKEND_CODES) assert.ok(AI_CODE_TEXT[code], code)
    assert.equal(new Set(BACKEND_CODES.map(aiCodeText)).size, BACKEND_CODES.length)
    assert.equal(aiCodeText('auth'), '鉴权失败')
    assert.equal(aiCodeText('billing'), '账户欠费')
    assert.equal(aiCodeText('truncated'), '输出截断')
    assert.equal(aiCodeText('blocked_address'), '地址被拦')
    assert.equal(aiCodeText('something_new'), 'something_new')
  })

  test('运行状态、思考模式', () => {
    assert.deepEqual(runtimeTag('off'), { tone: 'neutral', label: '不调用' })
    assert.deepEqual(runtimeTag('ok'), { tone: 'ok', label: '正常' })
    assert.deepEqual(runtimeTag('paused'), { tone: 'bad', label: '暂停' })
    assert.deepEqual(runtimeTag('cooldown'), { tone: 'warn', label: '冷却' })
    assert.equal(runtimeTag('new_state').label, 'new_state')
    assert.equal(thinkingLabel('deepseek_disabled'), 'DeepSeek · 停用思考')
    assert.equal(thinkingLabel('default'), '服务默认')
  })

  test('计数的一行', () => {
    assert.equal(
      countsLine({ calls: 12, recognized: 9, unrecognized: 2, failed: 1, filtered: 3, unavailable: 0 }),
      '调用 12 · 认出 9 · 没认出 2 · 失败 1 · 本地拦下 3 · 不可用 0',
    )
  })
})

describe('模糊指令识别：启用', () => {
  test('启用不了的原因：没配置齐、没测过、配置改过要重测、测试未通过', () => {
    assert.equal(enableBlock(BLANK), '没配置齐（缺地址、密钥、模型）')
    assert.equal(enableBlock(ai({ has_api_key: false })), '没配置齐（缺密钥）')
    assert.equal(enableBlock(ai()), '没测过')
    const t = { at: NOW, ok: true, code: 'ok', upstream_status: 200, elapsed_ms: 800, revision: 2, current: false }
    assert.equal(enableBlock(ai({ last_test: t })), '配置改过，要重测')
    assert.equal(enableBlock(ai({ last_test: { ...t, ok: false, code: 'auth', current: true } })), '测试未通过')
    assert.equal(enableBlock(ai({ tested: true, last_test: { ...t, current: true } })), null)
    assert.equal(enableBlock(ai({ base_url: '', model: '' })), '没配置齐（缺地址、模型）')
  })
})

describe('模糊指令识别：测试连接要的三样', () => {
  test('真机上的那次：第一次只填了地址和密钥，缺模型，测试不可用', () => {
    const blank = aiFormInitial(BLANK)
    const missing = testMissing({ ...blank, baseUrl: 'https://api.deepseek.com' }, true, BLANK)
    assert.deepEqual(missing, ['model'])
    assert.equal(missingText(missing), '没配置齐（缺模型）')
    // 填上模型就齐了（还没保存也算：测试按钮先保存再测）
    assert.deepEqual(testMissing({ ...blank, baseUrl: 'https://api.deepseek.com', model: 'deepseek-chat' }, true, BLANK), [])
  })

  test('什么都没填：三样都缺，顺序同启用那一句', () => {
    const missing = testMissing(aiFormInitial(BLANK), false, BLANK)
    assert.deepEqual(missing, ['base_url', 'api_key', 'model'])
    assert.equal(missingText(missing), '没配置齐（缺地址、密钥、模型）')
    assert.equal(missingText([]), null)
  })

  test('密钥：已设置的算有，这次填了的也算；勾了清除、又没填新的算缺', () => {
    assert.deepEqual(testMissing(form(), false, ai()), [])
    assert.deepEqual(testMissing(form(), false, ai({ has_api_key: false })), ['api_key'])
    assert.deepEqual(testMissing(form(), true, ai({ has_api_key: false })), [])
    assert.deepEqual(testMissing(form({ clearKey: true }), false, ai()), ['api_key'])
  })

  test('地址、模型照框里填的算（框里清空了的算缺，只有空格的也算）', () => {
    assert.deepEqual(testMissing(form({ baseUrl: '  ' }), false, ai()), ['base_url'])
    assert.deepEqual(testMissing(form({ model: '' }), false, ai()), ['model'])
    assert.deepEqual(testMissing(form({ baseUrl: '', model: ' ' }), false, ai()), ['base_url', 'model'])
  })

  test('缺着也照样能保存一部分', () => {
    const partial = { ...aiFormInitial(BLANK), baseUrl: 'https://api.deepseek.com' }
    assert.notDeepEqual(testMissing(partial, true, BLANK), [])
    assert.equal(aiFormProblem(partial, 'sk-test', BLANK), null)
    assert.deepEqual(aiInput(partial, 'sk-test', BLANK), { expected_revision: 0, base_url: 'https://api.deepseek.com', api_key: 'sk-test' })
  })
})

describe('模糊指令识别：表单', () => {
  test('初始值照现在的配置；DeepSeek 预设只有地址和思考模式', () => {
    assert.deepEqual(aiFormInitial(BLANK), { baseUrl: '', model: '', thinking: 'default', tokenParam: 'max_tokens', maxTokens: '96', timeout: '4', clearKey: false })
    assert.deepEqual(DEEPSEEK_PRESET, { baseUrl: 'https://api.deepseek.com', thinking: 'deepseek_disabled' })
  })

  test('地址的粗略规整：scheme、主机小写，去掉 :443 和末尾的 /', () => {
    assert.equal(roughBaseUrl(' HTTPS://API.DeepSeek.com:443/v1/ '), 'https://api.deepseek.com/v1')
    assert.equal(baseChanged({ baseUrl: 'https://api.deepseek.com/' }, ai()), false)
    assert.equal(baseChanged({ baseUrl: 'https://llm.example.com' }, ai()), true)
  })

  test('检查（说法同后端）', () => {
    const a = ai()
    assert.equal(aiFormProblem(form(), '', a), null)
    assert.deepEqual(aiFormProblem(form({ baseUrl: '' }), '', a), { field: 'base_url', message: '服务地址为空' })
    assert.deepEqual(aiFormProblem(form({ baseUrl: 'http://api.deepseek.com' }), '', a), { field: 'base_url', message: '服务地址须为 https' })
    assert.equal(aiFormProblem(form({ baseUrl: 'https://a.com/x?y=1' }), 'k', a)?.message, '服务地址不能带 ? 或 #')
    assert.equal(aiFormProblem(form({ baseUrl: 'https://a.com/v1/chat/completions' }), 'k', a)?.message, '填基础地址，不带 /chat/completions')
    assert.deepEqual(aiFormProblem(form(), 'a b', a), { field: 'api_key', message: 'API 密钥应为 1–2048 个可见 ASCII 字符' })
    assert.equal(aiFormProblem(form({ model: 'deep seek' }), '', a)?.field, 'model')
    assert.equal(aiFormProblem(form({ model: '' }), '', a)?.field, 'model')
    assert.equal(aiFormProblem(form({ maxTokens: '63' }), '', a)?.message, '输出上限应为 64–256')
    assert.equal(aiFormProblem(form({ maxTokens: '257' }), '', a)?.field, 'max_tokens')
    assert.equal(aiFormProblem(form({ timeout: '0' }), '', a)?.message, '超时应为 1–8 秒')
    assert.equal(aiFormProblem(form({ timeout: '9' }), '', a)?.field, 'timeout')
    // 没配置过：地址、模型空着可以先存
    assert.equal(aiFormProblem(aiFormInitial(BLANK), '', BLANK), null)
    // 填了密钥却没有地址
    assert.deepEqual(aiFormProblem(aiFormInitial(BLANK), 'sk-1', BLANK), { field: 'base_url', message: '须填写服务地址' })
  })

  test('改了地址而原来有密钥：要么填新密钥、要么清除', () => {
    const moved = form({ baseUrl: 'https://llm.example.com' })
    assert.deepEqual(aiFormProblem(moved, '', ai()), { field: 'api_key', message: '改服务地址须重新填写 API 密钥' })
    assert.equal(aiFormProblem(moved, 'sk-new', ai()), null)
    assert.equal(aiFormProblem({ ...moved, clearKey: true }, '', ai()), null)
    // 原来没有密钥：不用
    assert.equal(aiFormProblem(moved, '', ai({ has_api_key: false })), null)
    // 只是写法不同（大小写、末尾的 /）不算改
    assert.equal(aiFormProblem(form({ baseUrl: 'https://API.deepseek.com/' }), '', ai()), null)
  })

  test('请求体：只带改了的项和看到的版本号；没改是 null；没配置过总要发一次', () => {
    const a = ai()
    assert.equal(aiInput(form(), '', a), null)
    assert.deepEqual(aiInput(form({ model: ' deepseek-reasoner ', maxTokens: '128' }), '', a), {
      expected_revision: 3,
      model: 'deepseek-reasoner',
      max_tokens: 128,
    })
    assert.deepEqual(aiInput(form({ baseUrl: 'https://llm.example.com' }), 'sk-1', a), {
      expected_revision: 3,
      base_url: 'https://llm.example.com',
      api_key: 'sk-1',
    })
    assert.deepEqual(aiInput(form({ clearKey: true }), '', a), { expected_revision: 3, clear_api_key: true })
    // 没有密钥时勾了清除也不发
    assert.equal(aiInput(form({ clearKey: true }), '', ai({ has_api_key: false })), null)
    assert.deepEqual(aiInput(aiFormInitial(BLANK), '', BLANK), { expected_revision: 0 })
    assert.deepEqual(aiInput({ ...aiFormInitial(BLANK), ...DEEPSEEK_PRESET }, '', BLANK), {
      expected_revision: 0,
      base_url: 'https://api.deepseek.com',
      thinking: 'deepseek_disabled',
    })
  })

  test('别处改过之后：动过的项留着填的，没动过的换成新的', () => {
    const mine = form({ timeout: '6', model: 'mine' })
    const theirs = ai({ revision: 4, max_tokens: 128, model: 'theirs' })
    assert.deepEqual(rebaseForm(theirs, mine, new Set(['timeout'])), { ...aiFormInitial(theirs), timeout: '6' })
    assert.deepEqual(rebaseForm(theirs, mine, new Set()), aiFormInitial(theirs))
  })

  test('有没有没保存的改动（填了密钥也算）', () => {
    assert.equal(aiDirty(form(), false, ai()), false)
    assert.equal(aiDirty(form(), true, ai()), true)
    assert.equal(aiDirty(form({ timeout: '6' }), false, ai()), true)
    assert.equal(aiDirty(form({ clearKey: true }), false, ai()), true)
    assert.equal(aiDirty(aiFormInitial(BLANK), false, BLANK), false)
  })

  test('服务端的错误落到对应的框', () => {
    assert.equal(aiErrorField('bad_base_url'), 'base_url')
    assert.equal(aiErrorField('qq_ai_key_required'), 'api_key')
    assert.equal(aiErrorField('bad_api_key'), 'api_key')
    assert.equal(aiErrorField('bad_model'), 'model')
    assert.equal(aiErrorField('bad_max_tokens'), 'max_tokens')
    assert.equal(aiErrorField('bad_timeout'), 'timeout')
    assert.equal(aiErrorField('qq_ai_untested'), null)
    assert.equal(aiErrorField('qq_ai_revision_conflict'), null)
  })

  test('测试连接被限次：按 retry_after 算可以再测的时刻；没给时按 60 秒', () => {
    assert.equal(retryDeadline(125, 1_000), 126_000)
    assert.equal(retryDeadline(0, 1_000), 2_000)
    assert.equal(retryDeadline(null, 1_000), 61_000)
  })
})
