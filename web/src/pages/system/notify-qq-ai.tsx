import { useEffect, useId, useRef, useState } from 'react'
import type * as React from 'react'
import { toast } from 'sonner'

import { bumpSampleQqAi, sampleQqAiScenarios, switchSampleQqAi, type QqAiScenario } from '@/api/endpoints/notify-qq-ai'
import { errorMessage, isApiError } from '@/api/http'
import { useQqAi, useRefreshQqAi, useSaveQqAi, useTestQqAi } from '@/api/queries/notify-qq-ai'
import { StateLine } from '@/components/app/empty-state'
import { FormError } from '@/components/app/form-field'
import { Panel, PanelFooter, PanelHeader } from '@/components/app/panel'
import { Stamp } from '@/components/app/stamp'
import { StatusTag } from '@/components/app/status-tag'
import { Button } from '@/components/ui/button'
import { Input, UnitInput } from '@/components/ui/input'
import { PasswordInput } from '@/components/ui/password-input'
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'
import { formatCountdown } from '@/lib/format'
import { FIELD_INPUT_CLASS, FormField } from '@/pages/account/form-field'
import type { UnixSeconds } from '@/types/common'
import type { QqAi, QqAiThinking, QqAiTokenParam } from '@/types/notify'

import { Code, Dash, Group, Row } from './notify-qq-parts'
import {
  DEEPSEEK_PRESET,
  REVISION_CONFLICT,
  THINKING_OPTIONS,
  TOKEN_PARAM_OPTIONS,
  aiCodeText,
  aiDirty,
  aiErrorField,
  aiFormInitial,
  aiFormProblem,
  aiInput,
  enableBlock,
  missingText,
  rebaseForm,
  retryDeadline,
  runtimeTag,
  testMissing,
  type AiField,
  type AiForm,
} from './notify-qq-ai-model'
import { useNowSeconds } from './use-now-seconds'

/*
 * 通知设置「渠道」标签里 QQ 机器人下面的「模糊指令识别」（锚点 #qq-ai）。
 *
 * 标题行：启用状态、运行状态、版本号，和启用 / 停用（不能启用时后面写原因）。左边是配置表单（一直展开），右边是运行状态、
 * 最近一次调用失败、计数、最近一次测试连接。
 *
 * API 密钥只在提交时从输入框读，不放进 React 状态（只记「填了没有」），从不回填，请求结束就清空输入框。
 * 测试连接只测保存着的那一版：表单里有没保存的改动时先保存、再拿保存后的版本号去测。版本号对不上（别处改过）时重新取配置，
 * 表单里填的留着。地址、密钥、模型照表单缺着时测试按钮不可用：按钮后面写缺哪几样，缺的框标出来（服务端的 409
 * qq_ai_incomplete 照原话显示，作兜底）；保存不受影响。
 */

type Problem = { field: AiField | null; message: string; code?: string }

const CONFLICT_TEXT = '配置已被别处修改，已重新读取'

function problemOf(error: unknown, fallback: string): Problem {
  if (isApiError(error) && error.code === REVISION_CONFLICT) return { field: null, message: CONFLICT_TEXT }
  const field = isApiError(error) ? aiErrorField(error.code) : null
  return { field, message: errorMessage(error, fallback), code: isApiError(error) && !field ? error.code : undefined }
}

/** 选择框：上面一行标签。 */
function Choice<T extends string>({
  label,
  value,
  options,
  disabled,
  onChange,
}: {
  label: string
  value: T
  options: readonly { value: T; label: string }[]
  disabled: boolean
  onChange: (value: T) => void
}) {
  const id = useId()
  return (
    <div className="flex min-w-0 flex-col gap-1.5">
      <span id={id} className="text-sm font-medium text-ink">
        {label}
      </span>
      <Select<T> value={value} disabled={disabled} onValueChange={(v) => v !== null && onChange(v)}>
        <SelectTrigger aria-labelledby={id}>
          <SelectValue>{(v: T) => options.find((o) => o.value === v)?.label ?? v}</SelectValue>
        </SelectTrigger>
        <SelectContent>
          {options.map((o) => (
            <SelectItem key={o.value} value={o.value}>
              {o.label}
            </SelectItem>
          ))}
        </SelectContent>
      </Select>
    </div>
  )
}

// ───────────────────────── 配置表单 ─────────────────────────

function AiConfigForm({ ai: latest }: { ai: QqAi }) {
  const [form, setForm] = useState<AiForm>(() => aiFormInitial(latest))
  /** 表单是照哪个版本填的（保存、测试时带它）。 */
  const [baseRevision, setBaseRevision] = useState(latest.revision)
  /** 动过的项：别处改了配置时这些留着填的，别的换成新的。 */
  const [edited, setEdited] = useState<ReadonlySet<keyof AiForm>>(() => new Set())
  /** 刚撞上版本冲突：等重新取到的配置，换上新的版本号。 */
  const [rebase, setRebase] = useState(false)
  // 别处改过（定时刷新取到的）：没动过表单时整张换成新的；动过的等保存撞上版本冲突、重新取到之后再换（动过的项留着）
  if (latest.revision !== baseRevision && (edited.size === 0 || rebase)) {
    setForm(rebaseForm(latest, form, edited))
    setBaseRevision(latest.revision)
    setRebase(false)
  }
  const ai: QqAi = { ...latest, revision: baseRevision }
  /** 密钥框里有没有填（值本身不进状态）。 */
  const [keyFilled, setKeyFilled] = useState(false)
  const [problem, setProblem] = useState<Problem | null>(null)
  /** 测试连接被限次：本机时钟上可以再测的时刻（毫秒）。 */
  const [limitedUntil, setLimitedUntil] = useState<number | null>(null)
  const [nowMs, setNowMs] = useState(() => Date.now())
  const keyRef = useRef<HTMLInputElement>(null)
  const refs: Record<AiField, React.RefObject<HTMLInputElement | null>> = {
    base_url: useRef<HTMLInputElement>(null),
    api_key: keyRef,
    model: useRef<HTMLInputElement>(null),
    max_tokens: useRef<HTMLInputElement>(null),
    timeout: useRef<HTMLInputElement>(null),
  }
  const clearId = useId()
  const refresh = useRefreshQqAi()

  const fail = (error: unknown, fallback: string) => {
    const next = problemOf(error, fallback)
    setProblem(next)
    if (isApiError(error) && error.code === REVISION_CONFLICT) {
      setRebase(true)
      void refresh()
    }
    if (next.field) refs[next.field].current?.focus()
  }
  const save = useSaveQqAi({ onError: (error) => fail(error, '保存失败') })
  const test = useTestQqAi({
    onError: (error) => {
      if (isApiError(error) && error.code === 'qq_ai_test_limited') {
        setLimitedUntil(retryDeadline(error.retryAfter, Date.now()))
        setNowMs(Date.now())
      }
      fail(error, '测试连接失败')
    },
  })
  const pending = save.isPending || test.isPending
  const dirty = aiDirty(form, keyFilled, ai)
  const limited = limitedUntil !== null && nowMs < limitedUntil
  const missing = testMissing(form, keyFilled, ai)
  const testBlock = missingText(missing)
  /** 测试连接缺这一样：框标成提醒色（有错误时错误的红色优先）。 */
  const lacking = (field: AiField) => (missing.some((f) => f === field) ? 'border-warn' : '')

  // 限次的倒计时：每秒走一下，到点解除
  useEffect(() => {
    if (limitedUntil === null) return
    const timer = window.setInterval(() => {
      const now = Date.now()
      setNowMs(now)
      if (now >= limitedUntil) {
        window.clearInterval(timer)
        setLimitedUntil(null)
      }
    }, 1000)
    return () => window.clearInterval(timer)
  }, [limitedUntil])

  const update = (change: Partial<AiForm>, field?: AiField) => {
    setForm((f) => ({ ...f, ...change }))
    setEdited((prev) => new Set([...prev, ...(Object.keys(change) as (keyof AiForm)[])]))
    if (field && problem?.field === field) setProblem(null)
  }
  const clearKeyInput = () => {
    const input = keyRef.current
    if (input) input.value = ''
    setKeyFilled(false)
  }

  /** 检查、保存；成功后 then 拿到保存后的状态。什么都没改时直接 then(ai)。 */
  const saveThen = (then?: (saved: QqAi) => void) => {
    const key = keyRef.current?.value ?? ''
    const local = aiFormProblem(form, key, ai)
    if (local) {
      setProblem(local)
      if (local.field) refs[local.field].current?.focus()
      return
    }
    setProblem(null)
    const input = aiInput(form, key, ai)
    if (!input) {
      then?.(ai)
      return
    }
    save.mutate(input, {
      onSuccess: (saved) => {
        setForm(aiFormInitial(saved))
        setBaseRevision(saved.revision)
        setEdited(new Set())
        if (then) then(saved)
        else toast.success('已保存模糊指令识别')
      },
      onSettled: () => {
        clearKeyInput()
        save.reset()
      },
    })
  }

  const runTest = (revision: number) => {
    setProblem(null)
    test.mutate(revision, {
      onSuccess: (r) => {
        if (r.ok) toast.success(`测试通过 · ${r.elapsed_ms} ms`)
        else toast.error(`测试未通过：${aiCodeText(r.code)}`)
      },
    })
  }

  const submit = (event: React.FormEvent<HTMLFormElement>) => {
    event.preventDefault()
    if (!pending) saveThen()
  }
  const onTest = () => {
    if (pending || limited || testBlock) return
    if (dirty) saveThen((saved) => runTest(saved.revision))
    else runTest(ai.revision)
  }
  const errorOf = (field: AiField) => (problem?.field === field ? problem.message : null)

  return (
    <form noValidate onSubmit={submit} aria-busy={pending || undefined} className="flex min-w-0 flex-col gap-3">
      <div className="grid grid-cols-1 gap-x-4 gap-y-3 sm:grid-cols-2">
        <FormField
          className="sm:col-span-2"
          label="服务地址"
          labelAside={
            <button
              type="button"
              className="text-link text-sm"
              disabled={pending}
              onClick={() => update({ baseUrl: DEEPSEEK_PRESET.baseUrl, thinking: DEEPSEEK_PRESET.thinking }, 'base_url')}
            >
              DeepSeek
            </button>
          }
          error={errorOf('base_url')}
        >
          {(aria) => (
            <Input
              {...aria}
              ref={refs.base_url}
              value={form.baseUrl}
              type="text"
              inputMode="url"
              autoComplete="off"
              autoCapitalize="none"
              autoCorrect="off"
              spellCheck={false}
              placeholder="https://…"
              readOnly={pending}
              onChange={(event) => update({ baseUrl: event.target.value }, 'base_url')}
              className={`font-mono ${FIELD_INPUT_CLASS} ${lacking('base_url')}`}
            />
          )}
        </FormField>
        <div className="flex min-w-0 flex-col gap-1.5">
          <FormField
            label="API 密钥"
            labelAside={ai.configured ? <StatusTag tone={ai.has_api_key ? 'ok' : 'neutral'}>{ai.has_api_key ? '已设置' : '未设置'}</StatusTag> : undefined}
            error={errorOf('api_key')}
          >
            {(aria) => (
              <PasswordInput
                {...aria}
                ref={keyRef}
                name="api_key"
                autoComplete="new-password"
                placeholder={ai.has_api_key && !form.clearKey ? '留空不改' : undefined}
                readOnly={pending}
                disabled={form.clearKey}
                onChange={(event) => {
                  setKeyFilled(event.target.value !== '')
                  if (problem?.field === 'api_key') setProblem(null)
                }}
                className={`${FIELD_INPUT_CLASS} ${lacking('api_key')}`}
              />
            )}
          </FormField>
          {ai.has_api_key && (
            <span className="flex items-center gap-2">
              <input
                id={clearId}
                type="checkbox"
                checked={form.clearKey}
                disabled={pending}
                onChange={(event) => {
                  if (event.target.checked) clearKeyInput()
                  update({ clearKey: event.target.checked }, 'api_key')
                }}
                className="size-4 shrink-0 accent-acc"
              />
              <label htmlFor={clearId} className="text-sm text-ink select-none">
                清除密钥
              </label>
            </span>
          )}
        </div>
        <FormField label="模型 ID" error={errorOf('model')}>
          {(aria) => (
            <Input
              {...aria}
              ref={refs.model}
              value={form.model}
              autoComplete="off"
              autoCapitalize="none"
              autoCorrect="off"
              spellCheck={false}
              readOnly={pending}
              onChange={(event) => update({ model: event.target.value }, 'model')}
              className={`font-mono ${FIELD_INPUT_CLASS} ${lacking('model')}`}
            />
          )}
        </FormField>
        <Choice<QqAiThinking> label="思考模式" value={form.thinking} options={THINKING_OPTIONS} disabled={pending} onChange={(thinking) => update({ thinking })} />
        <div className="grid grid-cols-[minmax(0,1fr)_6.5rem] gap-2">
          <Choice<QqAiTokenParam>
            label="输出上限参数"
            value={form.tokenParam}
            options={TOKEN_PARAM_OPTIONS}
            disabled={pending}
            onChange={(tokenParam) => update({ tokenParam })}
          />
          <FormField label="输出上限" error={errorOf('max_tokens')}>
            {(aria) => (
              <Input
                {...aria}
                ref={refs.max_tokens}
                value={form.maxTokens}
                inputMode="numeric"
                autoComplete="off"
                readOnly={pending}
                onChange={(event) => update({ maxTokens: event.target.value }, 'max_tokens')}
                className={`tabular-nums ${FIELD_INPUT_CLASS}`}
              />
            )}
          </FormField>
        </div>
        <FormField label="超时" error={errorOf('timeout')}>
          {(aria) => (
            <UnitInput
              {...aria}
              ref={refs.timeout}
              unit="秒"
              containerClassName="w-28"
              value={form.timeout}
              inputMode="numeric"
              autoComplete="off"
              readOnly={pending}
              onChange={(event) => update({ timeout: event.target.value }, 'timeout')}
              className={FIELD_INPUT_CLASS}
            />
          )}
        </FormField>
      </div>
      <FormError className="[&>p]:mb-0" message={problem && problem.field === null ? problem.message : null} code={problem?.code ?? null} />
      <div className="flex flex-wrap items-center gap-2">
        <Button type="submit" size="sm" variant="primary" loading={save.isPending} disabled={pending || !dirty}>
          保存
        </Button>
        <Button size="sm" loading={test.isPending} disabled={pending || limited || testBlock !== null} onClick={onTest}>
          {dirty ? '保存并测试连接' : '测试连接'}
        </Button>
        {testBlock && <span className="text-xs text-ink3">{testBlock}</span>}
        {limited && limitedUntil !== null && (
          <span className="text-sm text-ink3 tabular-nums">
            <time dateTime={`PT${Math.ceil(Math.max(0, limitedUntil - nowMs) / 1000)}S`}>{formatCountdown(limitedUntil - nowMs)}</time> 后可再测
          </span>
        )}
      </div>
    </form>
  )
}

// ───────────────────────── 状态 ─────────────────────────

function RuntimeGroup({ ai, now }: { ai: QqAi; now: UnixSeconds }) {
  const r = ai.runtime
  const tag = runtimeTag(r.state)
  const c = ai.counts
  return (
    <Group title="运行">
      <Row term="状态">
        <StatusTag tone={tag.tone}>{tag.label}</StatusTag>
        {r.code && <span className={r.state === 'paused' ? 'text-bad' : 'text-warn'}>{aiCodeText(r.code)}</span>}
        {r.code && <Code>{r.code}</Code>}
      </Row>
      {r.since && (
        <Row term="开始">
          <Stamp at={r.since} now={now} />
        </Row>
      )}
      {r.state === 'cooldown' && r.until && (
        <Row term="冷却到">
          <Stamp at={r.until} now={now} />
          {r.until > now && <span className="text-xs text-ink3">{formatCountdown((r.until - now) * 1000)}</span>}
        </Row>
      )}
      <Row term="最近失败">
        {r.last_failure ? (
          <>
            <span>{aiCodeText(r.last_failure)}</span>
            {r.last_failure_at && (
              <span className="text-xs text-ink3">
                <Stamp at={r.last_failure_at} now={now} />
              </span>
            )}
          </>
        ) : (
          <Dash />
        )}
      </Row>
      <Row term="调用">
        <span>{c.calls}</span>
        <span className="text-xs text-ink3">
          认出 {c.recognized} · 没认出 {c.unrecognized} · 失败 {c.failed}
        </span>
      </Row>
      <Row term="没有调用">
        <span className="text-xs text-ink3">
          本地拦下 {c.filtered} · 不可用 {c.unavailable}
        </span>
      </Row>
    </Group>
  )
}

function TestGroup({ ai, now }: { ai: QqAi; now: UnixSeconds }) {
  const t = ai.last_test
  return (
    <Group title="最近一次测试连接">
      {t ? (
        <>
          <Row term="结果">
            <StatusTag tone={t.ok ? 'ok' : 'bad'}>{t.ok ? '通过' : '未通过'}</StatusTag>
            {!t.ok && <span>{aiCodeText(t.code)}</span>}
            {t.upstream_status !== null && <Code>HTTP {t.upstream_status}</Code>}
          </Row>
          <Row term="耗时">{t.elapsed_ms} ms</Row>
          <Row term="时间">
            <Stamp at={t.at} now={now} />
            <span className="text-xs text-ink3">版本 {t.revision}</span>
            {!t.current && <StatusTag tone="warn">配置已改</StatusTag>}
          </Row>
        </>
      ) : (
        <Row term="结果">
          <Dash />
        </Row>
      )}
    </Group>
  )
}

// ───────────────────────── 示例状态的切换（只在开发服务器的示例模式里）─────────────────────────

const chip = (active: boolean) =>
  `rounded-sm border px-1.5 py-0.5 ${active ? 'border-brandhov bg-brand text-brandink' : 'border-line2 bg-surf text-ink2 hover:bg-hover'}`

function SampleScenarios({
  list,
  initial,
  onSwitch,
  onBump,
}: {
  list: readonly { key: QqAiScenario; label: string }[]
  initial: QqAiScenario
  onSwitch: () => void
  onBump: () => void
}) {
  const [current, setCurrent] = useState<QqAiScenario>(initial)
  return (
    <PanelFooter className="flex flex-wrap items-center gap-1.5">
      <span>示例状态</span>
      {list.map((s) => (
        <button
          key={s.key}
          type="button"
          aria-pressed={current === s.key}
          onClick={() => {
            switchSampleQqAi(s.key)
            setCurrent(s.key)
            onSwitch()
          }}
          className={chip(current === s.key)}
        >
          {s.label}
        </button>
      ))}
      <button type="button" onClick={onBump} className={`ml-2 ${chip(false)}`}>
        别处保存一次
      </button>
    </PanelFooter>
  )
}

// ───────────────────────── 整块 ─────────────────────────

/** 通知设置里的模糊指令识别。 */
export function QqAiPanel() {
  const query = useQqAi()
  const ai = query.data
  const now = useNowSeconds()
  const refresh = useRefreshQqAi()
  const [enableProblem, setEnableProblem] = useState<string | null>(null)
  const toggle = useSaveQqAi({
    onError: (error) => {
      if (isApiError(error) && error.code === REVISION_CONFLICT) {
        setEnableProblem(CONFLICT_TEXT)
        void refresh()
      } else setEnableProblem(errorMessage(error, '保存失败'))
    },
  })
  const [scenarios] = useState(sampleQqAiScenarios)
  /** 示例模式下换了状态：表单按新的配置重来。 */
  const [formKey, setFormKey] = useState(0)

  const setEnabled = (on: boolean) => {
    if (!ai) return
    setEnableProblem(null)
    toggle.mutate(
      { expected_revision: ai.revision, enabled: on },
      { onSuccess: () => toast.success(on ? '已启用模糊指令识别' : '已停用模糊指令识别'), onSettled: () => toggle.reset() },
    )
  }

  let body: React.ReactNode
  let actions: React.ReactNode = null
  if (!ai) {
    body = query.isPending ? (
      <StateLine kind="loading">正在读取模糊指令识别…</StateLine>
    ) : (
      <StateLine
        kind="error"
        action={
          <Button size="sm" onClick={() => void query.refetch()} loading={query.isFetching}>
            重试
          </Button>
        }
      >
        读取模糊指令识别失败{isApiError(query.error) ? `（${query.error.code}）` : ''}
      </StateLine>
    )
  } else {
    const block = ai.enabled ? null : enableBlock(ai)
    const runtime = runtimeTag(ai.runtime.state)
    actions = (
      <>
        <StatusTag tone={ai.enabled ? 'ok' : 'neutral'}>{ai.enabled ? '已启用' : '已停用'}</StatusTag>
        {ai.configured && (
          <StatusTag tone={runtime.tone}>
            运行 · {runtime.label}
          </StatusTag>
        )}
        {block && <span className="text-xs text-ink3">{block}</span>}
        <Button size="sm" loading={toggle.isPending} disabled={block !== null || toggle.isPending} onClick={() => setEnabled(!ai.enabled)}>
          {ai.enabled ? '停用' : '启用'}
        </Button>
      </>
    )
    body = (
      <>
        <FormError className="px-(--panel-x) [&>p]:mt-2 [&>p]:mb-0" message={enableProblem} />
        <div className="grid grid-cols-1 gap-x-6 gap-y-4 px-(--panel-x) py-3 lg:grid-cols-[minmax(0,1fr)_minmax(0,21rem)]">
          <AiConfigForm key={formKey} ai={ai} />
          <div className="flex min-w-0 flex-col gap-3">
            <RuntimeGroup ai={ai} now={now} />
            <TestGroup ai={ai} now={now} />
          </div>
        </div>
      </>
    )
  }

  return (
    <Panel id="qq-ai" className="scroll-mt-20">
      <PanelHeader
        title="模糊指令识别"
        description={ai?.configured ? `版本 ${ai.revision}` : undefined}
        actions={actions}
      />
      {body}
      {import.meta.env.DEV && scenarios && (
        <SampleScenarios
          list={scenarios.list}
          initial={scenarios.current}
          onSwitch={() => {
            setEnableProblem(null)
            void refresh().then(() => setFormKey((k) => k + 1))
          }}
          onBump={bumpSampleQqAi}
        />
      )}
    </Panel>
  )
}
