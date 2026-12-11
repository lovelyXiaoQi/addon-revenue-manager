import { useRef, useState } from 'react'
import type * as React from 'react'

import { errorMessage, isApiError } from '@/api/http'
import { Button } from '@/components/ui/button'
import { CodeInput } from '@/components/ui/code-input'
import { codeForRequest, codeProblem, type CodeKind } from '@/components/ui/one-time-code'
import { PasswordInput } from '@/components/ui/password-input'
import type { SecondFactorInput } from '@/types/auth'

import { errorCodeShown, reauthErrorField, type ReauthField } from './account-model'
import { FIELD_INPUT_CLASS, FormError, FormField } from './form-field'

type Problem = { field: ReauthField | null; message: string; code: string | null }

type ReauthFormProps = {
  submitLabel: string
  pendingLabel: string
  /** 停用双因素身份认证这类会降低安全性的操作用 danger。 */
  variant?: 'primary' | 'danger'
  /**
   * 要不要动态验证码那一栏（默认要）。第一次设置时还没有身份验证器应用，只要密码；更换身份验证器、停用、
   * 重新生成恢复码都要动态验证码或一个恢复码。
   */
  withCode?: boolean
  /** 发请求；失败时抛出（错误写在对应的框下面），成功后由调用方换掉这个表单。没有动态验证码那一栏时 code 是空串。 */
  run: (input: SecondFactorInput) => Promise<unknown>
  /** 不给时没有「取消」（必须做完的设置页）。 */
  onCancel?: () => void
}

/**
 * 身份确认：登录密码 + 动态验证码（可以切换成恢复码，切换按钮在标签旁边，是一个可以聚焦的按钮）。
 * 停用、重新生成恢复码、开始设置、更换身份验证器用它。
 * 密码、动态验证码输错都计入身份确认的失败次数（服务端规则，和登录的计数分开），所以位数不对的在本地就拦下。
 */
export function ReauthForm({ submitLabel, pendingLabel, variant = 'primary', withCode = true, run, onCancel }: ReauthFormProps) {
  const [kind, setKind] = useState<CodeKind>('totp')
  const [code, setCode] = useState('')
  const [problem, setProblem] = useState<Problem | null>(null)
  const [pending, setPending] = useState(false)
  const passwordRef = useRef<HTMLInputElement>(null)
  const codeRef = useRef<HTMLInputElement>(null)

  const submit = async (event: React.FormEvent<HTMLFormElement>) => {
    event.preventDefault()
    if (pending) return
    const password = String(new FormData(event.currentTarget).get('password') ?? '')
    if (password === '') {
      setProblem({ field: 'password', message: '请输入密码', code: null })
      passwordRef.current?.focus()
      return
    }
    const local = withCode ? codeProblem(kind, code) : null
    if (local) {
      setProblem({ field: 'code', message: local, code: null })
      codeRef.current?.focus()
      return
    }
    setProblem(null)
    setPending(true)
    try {
      await run({ password, code: withCode ? codeForRequest(kind, code) : '' })
    } catch (error) {
      const raw = isApiError(error) ? reauthErrorField(error.code, error.message) : null
      // 没有动态验证码那一栏时，说动态验证码的错误也只能写在按钮上面
      const field = raw === 'code' && !withCode ? null : raw
      setProblem({ field, message: errorMessage(error, '身份确认失败'), code: isApiError(error) ? errorCodeShown(error.code) : null })
      if (field === 'password') {
        passwordRef.current?.focus()
        passwordRef.current?.select()
      } else if (field === 'code') {
        setCode('')
        codeRef.current?.focus()
      }
    } finally {
      setPending(false)
    }
  }

  const switchKind = () => {
    setKind(kind === 'totp' ? 'recovery' : 'totp')
    setCode('')
    if (problem?.field === 'code') setProblem(null)
    codeRef.current?.focus()
  }

  return (
    <form noValidate onSubmit={submit} aria-busy={pending || undefined} className="flex max-w-sm flex-col gap-3">
      <FormField label="密码" error={problem?.field === 'password' ? problem.message : null}>
        {(aria) => (
          <PasswordInput
            {...aria}
            ref={passwordRef}
            name="password"
            autoComplete="current-password"
            required
            autoFocus
            readOnly={pending}
            onChange={() => problem?.field === 'password' && setProblem(null)}
            className={FIELD_INPUT_CLASS}
          />
        )}
      </FormField>
      {withCode && (
        <FormField
          label={kind === 'totp' ? '动态验证码' : '恢复码'}
          labelAside={
            <button type="button" onClick={switchKind} disabled={pending} className="text-link text-xs disabled:opacity-50">
              {kind === 'totp' ? '使用恢复码' : '使用动态验证码'}
            </button>
          }
          error={problem?.field === 'code' ? problem.message : null}
        >
          {(aria) => (
            <CodeInput
              {...aria}
              ref={codeRef}
              kind={kind}
              name="code"
              value={code}
              onValueChange={(next) => {
                setCode(next)
                if (problem?.field === 'code') setProblem(null)
              }}
              required
              readOnly={pending}
              className={FIELD_INPUT_CLASS}
            />
          )}
        </FormField>
      )}
      <div className="mt-1">
        <FormError message={problem && problem.field === null ? problem.message : null} code={problem?.field === null ? problem.code : null} />
        <div className="flex flex-wrap gap-2">
          <Button type="submit" variant={variant} loading={pending}>
            {pending ? pendingLabel : submitLabel}
          </Button>
          {onCancel && (
            <Button type="button" onClick={onCancel} disabled={pending}>
              取消
            </Button>
          )}
        </div>
      </div>
    </form>
  )
}
