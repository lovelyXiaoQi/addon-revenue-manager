import { useRef, useState } from 'react'
import type * as React from 'react'

import { errorMessage, isApiError } from '@/api/http'
import { useChangePassword } from '@/api/queries/auth'
import { Button } from '@/components/ui/button'
import { CodeInput } from '@/components/ui/code-input'
import { codeForRequest, type CodeKind } from '@/components/ui/one-time-code'
import { PasswordInput } from '@/components/ui/password-input'
import type { PasswordPolicy, Principal } from '@/types/auth'

import { errorCodeShown, passwordErrorField, passwordFormProblem, type PasswordField } from './account-model'
import { FIELD_INPUT_CLASS, FormError, FormField } from './form-field'

type PasswordChangeFormProps = {
  /** 写进隐藏的用户名框，密码管理器靠它把新密码记到对的账号上。 */
  username: string
  /** 新密码的规则（当前用户的 password_policy）：只在不满足时作为一行错误出现。 */
  policy: PasswordPolicy
  /**
   * 账号启用了双因素身份认证：多一栏动态验证码（可以切换成恢复码），服务端要它。被管理员重置了密码的首次改密也一样
   * （重置不动双因素身份认证）。
   */
  withCode: boolean
  /** 设置页叫「临时密码」，设置 · 工具里叫「当前密码」。 */
  currentLabel: string
  submitLabel: string
  /** 改好了：参数是服务端返回的新当前用户（会话和 CSRF 令牌已经换成新的）。 */
  onChanged: (me: Principal) => void
  /** 不给时没有「取消」（必须做完的设置页）。 */
  onCancel?: () => void
  autoFocus?: boolean
}

type FormProblem = { field: PasswordField | null; message: string; code?: string | null }

/**
 * 改密码（设置页和设置 · 工具共用）。三个密码框都不放进 React 状态：提交时从表单读，成功后清空；动态验证码在状态里，
 * 成功或出错后清空，表单收起时随之丢掉。
 * 新密码的长度、不能包含用户名按服务端给的规则先在这里查；够不够强以服务端为准，不够时服务端的说明是「新密码」下面的一行。
 */
export function PasswordChangeForm({
  username,
  policy,
  withCode,
  currentLabel,
  submitLabel,
  onChanged,
  onCancel,
  autoFocus = false,
}: PasswordChangeFormProps) {
  const [problem, setProblem] = useState<FormProblem | null>(null)
  const [kind, setKind] = useState<CodeKind>('totp')
  const [code, setCode] = useState('')
  const currentRef = useRef<HTMLInputElement>(null)
  const nextRef = useRef<HTMLInputElement>(null)
  const confirmRef = useRef<HTMLInputElement>(null)
  const codeRef = useRef<HTMLInputElement>(null)

  const focusField = (field: PasswordField, select = false) => {
    const input = { current: currentRef, next: nextRef, confirm: confirmRef, code: codeRef }[field].current
    input?.focus()
    if (select) input?.select()
  }

  const change = useChangePassword({
    onError: (error) => {
      const field = isApiError(error) ? passwordErrorField(error.code, error.message) : null
      setProblem({ field, message: errorMessage(error, '修改密码失败'), code: isApiError(error) ? errorCodeShown(error.code) : null })
      if (field === 'code') {
        // 动态验证码每 30 秒一换，输错了重新输
        setCode('')
        focusField('code')
      } else if (field) focusField(field, true)
    },
  })

  const submit = (event: React.FormEvent<HTMLFormElement>) => {
    event.preventDefault()
    if (change.isPending) return
    const form = event.currentTarget
    const data = new FormData(form)
    const values = {
      current: String(data.get('current_password') ?? ''),
      next: String(data.get('new_password') ?? ''),
      confirm: String(data.get('confirm_password') ?? ''),
      secondFactor: withCode ? { kind, value: code } : undefined,
    }
    const local = passwordFormProblem(values, currentLabel, { policy, username })
    if (local) {
      setProblem(local)
      focusField(local.field)
      return
    }
    setProblem(null)
    change.mutate(
      { current_password: values.current, new_password: values.next, ...(withCode ? { code: codeForRequest(kind, code) } : {}) },
      {
        onSuccess: (me) => {
          form.reset()
          setCode('')
          change.reset()
          onChanged(me)
        },
        // 错误已经抄进 problem：变更的状态（连同请求里的密码、动态验证码）马上清掉
        onError: () => change.reset(),
      },
    )
  }

  const switchKind = () => {
    setKind(kind === 'totp' ? 'recovery' : 'totp')
    setCode('')
    if (problem?.field === 'code') setProblem(null)
    codeRef.current?.focus()
  }

  const errorOf = (field: PasswordField) => (problem?.field === field ? problem.message : null)
  const clearOn = (field: PasswordField) => () => {
    if (problem?.field === field) setProblem(null)
  }

  return (
    <form noValidate onSubmit={submit} aria-busy={change.isPending || undefined} className="flex max-w-sm flex-col gap-3">
      {/* 密码管理器要知道这是哪个账号的密码 */}
      <input type="text" name="username" autoComplete="username" value={username} readOnly hidden />
      <FormField label={currentLabel} error={errorOf('current')}>
        {(aria) => (
          <PasswordInput
            {...aria}
            ref={currentRef}
            name="current_password"
            autoComplete="current-password"
            required
            autoFocus={autoFocus}
            readOnly={change.isPending}
            onChange={clearOn('current')}
            className={FIELD_INPUT_CLASS}
          />
        )}
      </FormField>
      <FormField label="新密码" error={errorOf('next')}>
        {(aria) => (
          <PasswordInput
            {...aria}
            ref={nextRef}
            name="new_password"
            autoComplete="new-password"
            required
            readOnly={change.isPending}
            onChange={clearOn('next')}
            className={FIELD_INPUT_CLASS}
          />
        )}
      </FormField>
      <FormField label="确认新密码" error={errorOf('confirm')}>
        {(aria) => (
          <PasswordInput
            {...aria}
            ref={confirmRef}
            name="confirm_password"
            autoComplete="new-password"
            required
            readOnly={change.isPending}
            onChange={clearOn('confirm')}
            className={FIELD_INPUT_CLASS}
          />
        )}
      </FormField>
      {withCode && (
        <FormField
          label={kind === 'totp' ? '动态验证码' : '恢复码'}
          labelAside={
            <button type="button" onClick={switchKind} disabled={change.isPending} className="text-link text-xs disabled:opacity-50">
              {kind === 'totp' ? '使用恢复码' : '使用动态验证码'}
            </button>
          }
          error={errorOf('code')}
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
              readOnly={change.isPending}
              className={FIELD_INPUT_CLASS}
            />
          )}
        </FormField>
      )}
      <div className="mt-1">
        <FormError message={problem && problem.field === null ? problem.message : null} code={problem?.field === null ? problem.code : null} />
        <div className="flex flex-wrap gap-2">
          <Button type="submit" variant="primary" loading={change.isPending}>
            {submitLabel}
          </Button>
          {onCancel && (
            <Button type="button" onClick={onCancel} disabled={change.isPending}>
              取消
            </Button>
          )}
        </div>
      </div>
    </form>
  )
}
