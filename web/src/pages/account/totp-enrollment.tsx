import { useEffect, useRef, useState } from 'react'
import type * as React from 'react'
import { toast } from 'sonner'

import { errorMessage, isApiError } from '@/api/http'
import { useEnableTotp, useStartTotpSetup } from '@/api/queries/auth'
import { IconAlert } from '@/components/app/icons'
import { InlineSteps, type Step } from '@/components/app/stepper'
import { StatusTag } from '@/components/app/status-tag'
import { Button } from '@/components/ui/button'
import { CodeInput } from '@/components/ui/code-input'
import { codeForRequest, codeProblem } from '@/components/ui/one-time-code'
import { formatCountdown } from '@/lib/format'
import type { TotpSetup } from '@/types/auth'

import { errorCodeShown, groupSecret, TOTP_WARN_MS, totpDeadline } from './account-model'
import { copyText } from '@/components/app/clipboard'
import { FIELD_INPUT_CLASS, FormError, FormField } from './form-field'
import { ReauthForm } from './reauth-form'
import { RecoveryCodes } from './recovery-codes'

const STEP_TITLES = ['身份确认', '扫码', '保存恢复码'] as const

function stepsAt(current: number): Step[] {
  return STEP_TITLES.map((title, i) => ({ id: title, title, status: i < current ? 'done' : i === current ? 'current' : 'upcoming' }))
}

/** 不弹全局提示：错误都写在表单里（mutateAsync 失败时由表单接住）。 */
const quiet = { onError: () => undefined }

/** 回到第 1 步时带的一行（服务端说二维码过期了、在别的会话里生成的，或者双因素身份认证其实已经启用了）。 */
function Notice({ children }: { children: React.ReactNode }) {
  return (
    <p role="alert" className="flex items-start gap-1.5 text-sm text-warn">
      <IconAlert className="mt-0.5 size-3.5" />
      <span className="min-w-0">{children}</span>
    </p>
  )
}

/**
 * 第 1 步：身份确认，换一个新密钥。第一次设置只要密码；更换身份验证器还要动态验证码或一个恢复码。
 * 服务端说其实已经启用了（second_factor_required：可能刚在别处启用）时，补上动态验证码那一栏。
 */
function ConfirmStep({
  rebind,
  notice,
  onStarted,
  onNeedsCode,
  onCancel,
}: {
  rebind: boolean
  notice: string | null
  onStarted: (setup: TotpSetup, receivedAt: number) => void
  onNeedsCode: () => void
  onCancel?: () => void
}) {
  const start = useStartTotpSetup(quiet)
  return (
    <div className="flex flex-col gap-3">
      {notice && <Notice>{notice}</Notice>}
      <ReauthForm
        key={rebind ? 'rebind' : 'first'}
        withCode={rebind}
        submitLabel="下一步"
        pendingLabel="正在生成…"
        onCancel={onCancel}
        run={async (input) => {
          try {
            const setup = await start.mutateAsync(rebind ? input : { password: input.password })
            onStarted(setup, Date.now())
          } catch (error) {
            if (!rebind && isApiError(error) && error.code === 'second_factor_required') onNeedsCode()
            throw error
          } finally {
            // 请求体里有密码、返回值里有密钥：不在缓存里留
            start.reset()
          }
        }}
      />
    </div>
  )
}

type Problem = { field: 'code' | null; message: string; code: string | null }

/**
 * 第 2 步：扫码或手动输入密钥（二选一），输入动态验证码确认。二维码 10 分钟内有效：倒计时，到点收起二维码、给「重新生成」。
 */
function ScanStep({
  setup,
  deadline,
  submitLabel,
  onEnabled,
  onRestart,
  onCancel,
}: {
  setup: TotpSetup
  /** 本机时钟上的截止时刻（毫秒）。 */
  deadline: number
  submitLabel: string
  onEnabled: (codes: string[]) => void
  /** 回到第 1 步重新生成；message 是服务端说的原因（人自己点「重新生成」时没有）。 */
  onRestart: (message: string | null) => void
  onCancel?: () => void
}) {
  const [code, setCode] = useState('')
  const [manual, setManual] = useState(false)
  const [problem, setProblem] = useState<Problem | null>(null)
  const [nowMs, setNowMs] = useState(() => Date.now())
  const codeRef = useRef<HTMLInputElement>(null)
  const left = deadline - nowMs
  const expired = left <= 0

  // 每秒走一下倒计时，过期就停
  useEffect(() => {
    const timer = window.setInterval(() => {
      const now = Date.now()
      setNowMs(now)
      if (now >= deadline) window.clearInterval(timer)
    }, 1000)
    return () => window.clearInterval(timer)
  }, [deadline])

  const enable = useEnableTotp({
    onError: (error) => {
      if (isApiError(error) && error.code === 'totp_not_started') {
        // 服务端分得清是没生成过、在别的会话里生成的，还是过期了，说明原样显示
        onRestart(error.message)
        return
      }
      const field = isApiError(error) && error.code === 'invalid_totp' ? 'code' : null
      setProblem({ field, message: errorMessage(error, '启用失败'), code: isApiError(error) ? errorCodeShown(error.code) : null })
      if (field) {
        setCode('')
        codeRef.current?.focus()
      }
    },
  })

  const copySecret = async (event: React.MouseEvent<HTMLElement>) => {
    if (await copyText(setup.secret, event.currentTarget)) toast.success('已复制密钥')
  }

  const submit = (event: React.FormEvent<HTMLFormElement>) => {
    event.preventDefault()
    if (enable.isPending || expired) return
    const local = codeProblem('totp', code)
    if (local) {
      setProblem({ field: 'code', message: local, code: null })
      codeRef.current?.focus()
      return
    }
    setProblem(null)
    enable.mutate(codeForRequest('totp', code), {
      onSuccess: (result) => {
        enable.reset()
        onEnabled(result.recovery_codes)
      },
    })
  }

  if (expired && !enable.isPending) {
    return (
      <div role="alert" className="flex flex-wrap items-center gap-2">
        <StatusTag status="expired">二维码已过期</StatusTag>
        <Button size="sm" variant="primary" onClick={() => onRestart(null)}>
          重新生成
        </Button>
        {onCancel && (
          <Button size="sm" onClick={onCancel}>
            取消
          </Button>
        )}
      </div>
    )
  }

  return (
    <div className="flex flex-col gap-4">
      <div className="flex flex-col gap-3 sm:flex-row sm:items-start">
        {manual ? (
          <dl className="grid w-full max-w-sm grid-cols-[max-content_minmax(0,1fr)] items-center gap-x-4 gap-y-2 rounded-md border border-line px-3 py-2.5 text-sm">
            <dt className="text-ink3">类型</dt>
            <dd>基于时间</dd>
            <dt className="text-ink3">密钥</dt>
            <dd className="flex min-w-0 flex-wrap items-center gap-2">
              {/* 四个一组，只在组与组之间换行 */}
              <code className="font-mono text-sm break-words text-ink select-all">{groupSecret(setup.secret)}</code>
              <Button type="button" size="xs" onClick={copySecret}>
                复制
              </Button>
            </dd>
          </dl>
        ) : (
          <img
            src={setup.qr_code}
            alt="双因素身份认证的二维码"
            width={168}
            height={168}
            className="size-[168px] shrink-0 rounded-md border border-line bg-white p-1"
          />
        )}
        <div className="flex flex-row flex-wrap items-center gap-x-3 gap-y-1.5 text-sm sm:flex-col sm:items-start">
          <span className={`tabular-nums ${left < TOTP_WARN_MS ? 'text-warn' : 'text-ink2'}`}>
            <span className="text-ink3">有效 </span>
            <time dateTime={`PT${Math.ceil(Math.max(0, left) / 1000)}S`}>{formatCountdown(left)}</time>
          </span>
          <button type="button" onClick={() => setManual((v) => !v)} className="text-link">
            {manual ? '显示二维码' : '手动输入密钥'}
          </button>
          <a href={setup.otpauth_uri} className="text-link">
            在本机应用中打开
          </a>
        </div>
      </div>
      <form noValidate onSubmit={submit} aria-busy={enable.isPending || undefined} className="flex max-w-sm flex-col gap-3">
        <FormField label="动态验证码" error={problem?.field === 'code' ? problem.message : null}>
          {(aria) => (
            <CodeInput
              {...aria}
              ref={codeRef}
              kind="totp"
              name="code"
              value={code}
              onValueChange={(next) => {
                setCode(next)
                if (problem?.field === 'code') setProblem(null)
              }}
              required
              autoFocus
              readOnly={enable.isPending}
              className={FIELD_INPUT_CLASS}
            />
          )}
        </FormField>
        <div className="mt-1">
          <FormError message={problem && problem.field === null ? problem.message : null} code={problem?.field === null ? problem.code : null} />
          <div className="flex flex-wrap gap-2">
            <Button type="submit" variant="primary" loading={enable.isPending}>
              {submitLabel}
            </Button>
            {onCancel && (
              <Button type="button" onClick={onCancel} disabled={enable.isPending}>
                取消
              </Button>
            )}
          </div>
        </div>
      </form>
    </div>
  )
}

type TotpEnrollmentProps = {
  username: string
  /** 已经启用过，这次是更换身份验证器（打开时记下，中途账号变成「已启用」也不变）。 */
  rebind?: boolean
  /** 设置 · 工具里可以中途取消；必须完成的设置页不给取消。 */
  onCancel?: () => void
  /** 恢复码已确认保存。 */
  onDone: () => void
  /** 最后一步的按钮：设置页是「继续」，设置 · 工具里是「完成」。 */
  doneLabel: string
  /** 恢复码标题的级别（比外面最近的一级标题低一级）。 */
  headingLevel?: 2 | 3 | 4
}

/**
 * 设置双因素身份认证 / 更换身份验证器的三步：身份确认 → 扫码并输入动态验证码 → 保存恢复码。
 * 设置页和设置 · 工具共用。密钥和二维码只在第 2 步的状态里，进入第 3 步就丢掉；恢复码只在第 3 步显示一次。
 * 二维码 10 分钟内、只能在这个浏览器里确认；过期或在别处又开始了一次，回到第 1 步重新生成。
 * 确认后服务端换发了这个浏览器的会话（新的 CSRF 令牌已经换上），这个账号在别处的登录全部失效。
 */
export function TotpEnrollment({ username, rebind: rebindProp = false, onCancel, onDone, doneLabel, headingLevel = 3 }: TotpEnrollmentProps) {
  const [rebind, setRebind] = useState(rebindProp)
  const [started, setStarted] = useState<{ setup: TotpSetup; deadline: number } | null>(null)
  const [codes, setCodes] = useState<{ list: string[]; at: number } | null>(null)
  const [notice, setNotice] = useState<string | null>(null)
  const [attempt, setAttempt] = useState(0)

  const step = codes ? 2 : started ? 1 : 0
  let body: React.ReactNode
  if (codes) {
    body = (
      <RecoveryCodes
        codes={codes.list}
        username={username}
        generatedAt={codes.at}
        reason={rebind ? 'regenerated' : 'enabled'}
        confirmLabel={doneLabel}
        onConfirm={onDone}
        headingLevel={headingLevel}
      />
    )
  } else if (started) {
    body = (
      <ScanStep
        key={started.deadline}
        setup={started.setup}
        deadline={started.deadline}
        submitLabel={rebind ? '验证并更换' : '验证并启用'}
        onCancel={onCancel}
        onEnabled={(list) => {
          setStarted(null)
          setCodes({ list, at: Math.floor(Date.now() / 1000) })
        }}
        onRestart={(message) => {
          setStarted(null)
          setNotice(message)
          setAttempt((n) => n + 1)
        }}
      />
    )
  } else {
    body = (
      <ConfirmStep
        key={attempt}
        rebind={rebind}
        notice={notice}
        onCancel={onCancel}
        onNeedsCode={() => {
          setRebind(true)
          setNotice('双因素身份认证已启用')
        }}
        onStarted={(setup, receivedAt) => {
          setNotice(null)
          setStarted({ setup, deadline: totpDeadline(setup.expires_in, receivedAt) })
        }}
      />
    )
  }

  return (
    <div className="flex flex-col gap-4">
      <InlineSteps label={rebind ? '更换身份验证器的步骤' : '设置双因素身份认证的步骤'} steps={stepsAt(step)} />
      {body}
    </div>
  )
}
