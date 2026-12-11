import { useEffect, useRef, useState } from 'react'
import type * as React from 'react'
import { useNavigate } from 'react-router'

import { confirmIdentity } from '@/api/endpoints/auth'
import { errorMessage, isApiError, isReauthCancelled, setReauthPrompt } from '@/api/http'
import { usePrincipal } from '@/api/queries/auth'
import { FIELD_INPUT_CLASS, FormError, FormField } from '@/components/app/form-field'
import { Button } from '@/components/ui/button'
import { CodeInput } from '@/components/ui/code-input'
import { Dialog, DialogBody, DialogContent, DialogFooter, DialogHeader, DialogTitle } from '@/components/ui/dialog'
import { codeForRequest, codeProblem, type CodeKind } from '@/components/ui/one-time-code'
import { PasswordInput } from '@/components/ui/password-input'
import { errorCodeShown, reauthErrorField, type ReauthField } from '@/pages/account/account-model'

/** 服务端说这个账号没启用双因素身份认证（只能先去设置）的代号和说明（internal/iam.errTOTPNotEnabled）。 */
const TOTP_NOT_ENABLED = 'totp_not_enabled'
const TOTP_NOT_ENABLED_TEXT = '尚未启用双因素身份认证'

type Problem = { field: ReauthField | null; message: string; code: string | null; setup: boolean }

type FieldsProps = {
  username: string
  /** 账号没启用双因素身份认证：不让填，只给去设置的入口。 */
  totpEnabled: boolean
  passwordRef: React.RefObject<HTMLInputElement | null>
  onBusy: (busy: boolean) => void
  onConfirmed: () => void
  /** 确认的请求没有发出（另一个标签页换了登录身份）：弹窗按取消关掉。 */
  onCancelled: () => void
  onSetup: () => void
}

/**
 * 弹窗里的表单：登录密码 + 动态验证码（可以切换成恢复码）。密码不进 React 状态（提交时从表单读）；动态验证码在状态里，
 * 弹窗关上之后整个表单卸载，状态随之丢掉。输错计入身份确认的失败次数，位数不对的在本地就拦下。
 * 动态验证码是刚用过的那一组（totp_code_reused，不计失败）时，服务端的一行写在动态验证码下面，清空这一栏等下一组。
 * 确认成功时服务端换发了会话，confirmIdentity 已经换上回复里的 CSRF 令牌，原请求随后自动重发。
 */
function ReauthFields({ username, totpEnabled, passwordRef, onBusy, onConfirmed, onCancelled, onSetup }: FieldsProps) {
  const [kind, setKind] = useState<CodeKind>('totp')
  const [code, setCode] = useState('')
  const [problem, setProblem] = useState<Problem | null>(null)
  const [pending, setPending] = useState(false)
  const codeRef = useRef<HTMLInputElement>(null)
  const needsSetup = !totpEnabled || problem?.setup === true

  const fail = (field: ReauthField, message: string) => {
    setProblem({ field, message, code: null, setup: false })
    if (field === 'password') passwordRef.current?.focus()
    else codeRef.current?.focus()
  }

  const submit = async (event: React.FormEvent<HTMLFormElement>) => {
    event.preventDefault()
    if (pending || needsSetup) return
    const password = String(new FormData(event.currentTarget).get('password') ?? '')
    if (password === '') return fail('password', '请输入密码')
    const local = codeProblem(kind, code)
    if (local) return fail('code', local)
    setProblem(null)
    setPending(true)
    onBusy(true)
    try {
      await confirmIdentity({ password, code: codeForRequest(kind, code) })
    } catch (error) {
      // 另一个标签页换了登录身份（请求层不替新身份确认）：这次身份确认连同等着的请求一起取消
      if (isReauthCancelled(error)) return onCancelled()
      const apiCode = isApiError(error) ? error.code : ''
      const field = isApiError(error) ? reauthErrorField(error.code, error.message) : null
      setProblem({ field, message: errorMessage(error, '身份确认失败'), code: errorCodeShown(apiCode), setup: apiCode === TOTP_NOT_ENABLED })
      setPending(false)
      onBusy(false)
      if (field === 'password') {
        passwordRef.current?.focus()
        passwordRef.current?.select()
      } else if (field === 'code') {
        setCode('')
        codeRef.current?.focus()
      }
      return
    }
    // 成功：弹窗关上，原请求接着重发；关上的动画期间按钮保持「忙」
    onConfirmed()
  }

  const switchKind = () => {
    setKind(kind === 'totp' ? 'recovery' : 'totp')
    setCode('')
    if (problem?.field === 'code') setProblem(null)
    codeRef.current?.focus()
  }

  const formError = !totpEnabled ? TOTP_NOT_ENABLED_TEXT : problem && problem.field === null ? problem.message : null

  return (
    <form noValidate onSubmit={submit} aria-busy={pending || undefined} className="contents">
      <DialogBody className="flex flex-col gap-3">
        {/* 密码管理器要知道这是哪个账号的密码 */}
        <input type="text" name="username" autoComplete="username" value={username} readOnly hidden />
        {totpEnabled && (
          <>
            <FormField label="登录密码" error={problem?.field === 'password' ? problem.message : null}>
              {(aria) => (
                <PasswordInput
                  {...aria}
                  ref={passwordRef}
                  name="password"
                  autoComplete="current-password"
                  required
                  readOnly={pending}
                  onChange={() => problem?.field === 'password' && setProblem(null)}
                  className={FIELD_INPUT_CLASS}
                />
              )}
            </FormField>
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
          </>
        )}
        <FormError className="-mb-3" message={formError} code={problem?.field === null ? problem.code : null} />
      </DialogBody>
      <DialogFooter>
        {needsSetup ? (
          <Button variant="primary" onClick={onSetup}>
            设置双因素身份认证
          </Button>
        ) : (
          <Button type="submit" variant="primary" loading={pending}>
            确认
          </Button>
        )}
      </DialogFooter>
    </form>
  )
}

/**
 * 身份确认的弹窗，挂在外壳上：请求层（api/http.ts）收到 403 reauth_required 时调用这里挂上的 prompt，弹出它；
 * 确认成功后 resolve(true)，请求层自动重发原请求；关掉（×、Esc）resolve(false)，原请求以「已取消」结束。
 * 同时撞上的几个请求只弹一次（请求层负责）。确认之后 10 分钟内的高危操作服务端不再要求，也就不会再弹。
 * 不点遮罩关闭：免得填到一半误触丢了输入。
 */
export function ReauthDialog() {
  const { user } = usePrincipal()
  const navigate = useNavigate()
  const resolver = useRef<((ok: boolean) => void) | null>(null)
  const passwordRef = useRef<HTMLInputElement>(null)
  const [open, setOpen] = useState(false)
  /** 第几次弹出（表单的 key）；关上的动画结束后为 null，表单卸载。 */
  const [round, setRound] = useState<number | null>(null)
  const [busy, setBusy] = useState(false)

  useEffect(() => {
    let count = 0
    setReauthPrompt(
      () =>
        new Promise<boolean>((resolve) => {
          resolver.current = resolve
          count += 1
          setRound(count)
          setBusy(false)
          setOpen(true)
        }),
    )
    return () => {
      setReauthPrompt(null)
      resolver.current?.(false)
      resolver.current = null
    }
  }, [])

  const finish = (ok: boolean) => {
    const resolve = resolver.current
    resolver.current = null
    setOpen(false)
    resolve?.(ok)
  }

  return (
    <Dialog
      open={open}
      onOpenChange={(next) => !next && !busy && finish(false)}
      onOpenChangeComplete={(next) => {
        if (!next) {
          setRound(null)
          setBusy(false)
        }
      }}
      disablePointerDismissal
    >
      <DialogContent className="max-w-sm" showCloseButton={!busy} initialFocus={() => passwordRef.current ?? true}>
        <DialogHeader>
          <DialogTitle>身份确认</DialogTitle>
        </DialogHeader>
        {round !== null && (
          <ReauthFields
            key={round}
            username={user.username}
            totpEnabled={user.totp_enabled}
            passwordRef={passwordRef}
            onBusy={setBusy}
            onConfirmed={() => finish(true)}
            onCancelled={() => finish(false)}
            onSetup={() => {
              finish(false)
              void navigate('/account')
            }}
          />
        )}
      </DialogContent>
    </Dialog>
  )
}
