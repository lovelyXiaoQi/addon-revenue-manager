import { CircleAlert } from 'lucide-react'
import { useEffect, useId, useReducer, useRef, useState } from 'react'
import type * as React from 'react'

import { Button } from '@/components/ui/button'
import { CodeInput } from '@/components/ui/code-input'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import { PasswordInput } from '@/components/ui/password-input'

import {
  afterLogin,
  formatWait,
  initialLoginState,
  loginBody,
  loginReducer,
  shouldClearCode,
  validateLogin,
  waiting,
  type LoginField,
} from './login-model'
import { requestLogin } from './login-request'

/*
 * 登录页。没登录的人只拿得到这一页，所以页面上不出现站名、标志或任何能看出这是什么系统的文字；
 * 只能引用 src/login 和 components/ui 的基础控件（见 login.css 的扫描范围、Go 端 frontend.go 的放行规则）。
 *
 * 用户名和密码不放进 React 状态：提交时从表单里读（浏览器自动填充的值也读得到），
 * 第二步时这两个框只是藏起来，返回上一步还在。动态验证码要边输边规整，是受控的。
 * 任何输入都不写进存储、地址栏或日志；页面换掉就没了。
 *
 * 出错：属于某个框的贴在框下面一行；不属于哪个框的（被限次、服务器正忙、连不上）在按钮上面一行。
 * 要等一会儿的时候按钮上倒计时：被限次的到点之前不能点；服务器正忙的到点自动再提交一次表单。
 */

/** 手机上输入框的字至少 16px，否则 iOS 会在聚焦时放大页面。 */
const FIELD_CLASS = 'h-10 text-lg sm:text-base'

/** 贴在输入框下面的一行错误。 */
function FieldError({ id, message }: { id: string; message: string | null }) {
  if (!message) return null
  return (
    <p id={id} role="alert" className="text-xs text-bad">
      {message}
    </p>
  )
}

export function LoginApp() {
  const [state, dispatch] = useReducer(loginReducer, initialLoginState)
  const [code, setCode] = useState('')
  const [now, setNow] = useState(() => Date.now())
  const formRef = useRef<HTMLFormElement>(null)
  const usernameRef = useRef<HTMLInputElement>(null)
  const passwordRef = useRef<HTMLInputElement>(null)
  const codeRef = useRef<HTMLInputElement>(null)
  const submitRef = useRef<HTMLButtonElement>(null)
  /** 下一次提交是服务器正忙之后自动重发的。 */
  const autoRef = useRef(false)
  const titleId = useId()
  const usernameId = useId()
  const passwordId = useId()
  const codeId = useId()
  const fieldErrorId = useId()
  const formErrorId = useId()

  const busy = state.busy || state.done
  const onCode = state.step === 'code'
  const recovery = state.codeKind === 'recovery'
  const wait = state.wait
  const blocked = waiting(state, now)
  const fieldError = (field: LoginField) => (state.error?.field === field ? state.error.message : null)
  const formError = state.error && state.error.field === null ? state.error : null

  // 出错、换步骤之后把焦点放到该改的框上（密码错了顺手全选，直接重输）
  useEffect(() => {
    if (!state.focus) return
    const target = { username: usernameRef, password: passwordRef, code: codeRef }[state.focus.field].current
    if (!target) return
    target.focus()
    if (state.focus.select) target.select()
  }, [state.focus])

  // 不属于哪个框的错误（被限流、连不上服务器）：点按钮提交的人焦点跟着按钮一起丢了，放回按钮上
  useEffect(() => {
    if (!state.error || state.error.field !== null) return
    const active = document.activeElement
    if (!active || active === document.body) submitRef.current?.focus()
  }, [state.error])

  // 要等的时候每秒走一下倒计时，到点就停（开始等的那一刻的「现在」由提交那里记下）
  useEffect(() => {
    if (!wait) return
    const timer = window.setInterval(() => {
      const current = Date.now()
      setNow(current)
      if (current >= wait.until) window.clearInterval(timer)
    }, 1000)
    return () => window.clearInterval(timer)
  }, [wait])

  // 服务器正忙：到点自动再提交一次（表单里的用户名、密码、动态验证码都还在）
  useEffect(() => {
    if (wait?.reason !== 'busy') return
    const timer = window.setTimeout(
      () => {
        autoRef.current = true
        formRef.current?.requestSubmit()
      },
      Math.max(0, wait.until - Date.now()),
    )
    return () => window.clearTimeout(timer)
  }, [wait])

  const submit = async (event: React.FormEvent<HTMLFormElement>) => {
    event.preventDefault()
    const auto = autoRef.current
    autoRef.current = false
    if (busy || waiting(state, Date.now())) return
    const data = new FormData(event.currentTarget)
    const values = { username: String(data.get('username') ?? ''), password: String(data.get('password') ?? ''), code }
    const problem = validateLogin(state.step, state.codeKind, values)
    if (problem) {
      dispatch({ type: 'invalid', error: problem })
      return
    }
    dispatch({ type: 'submit', auto })
    const outcome = await requestLogin(loginBody(state.step, state.codeKind, values))
    if (shouldClearCode(outcome)) setCode('')
    const at = Date.now()
    dispatch({ type: 'outcome', outcome, at })
    setNow(at)
    if (outcome.kind !== 'ok') return
    // 正式构建里不认 ?next=（只有开发服务器会带它）：import.meta.env.DEV 在正式构建里是常量 false
    const next = afterLogin(window.location, { acceptNext: import.meta.env.DEV })
    if (next.kind === 'reload') window.location.reload()
    else window.location.replace(next.to)
  }

  const fieldAria = (field: LoginField) => ({
    'aria-invalid': fieldError(field) ? true : undefined,
    'aria-describedby': fieldError(field) ? fieldErrorId : undefined,
  })

  let submitText: string
  if (state.done) submitText = '正在进入…'
  else if (state.busy) submitText = onCode ? '正在验证…' : '正在登录…'
  else if (blocked && wait) submitText = `${formatWait(wait.until - now)}后重试`
  else submitText = onCode ? '验证并登录' : '登录'

  return (
    <main className="flex min-h-dvh flex-col items-center justify-center bg-bg px-4 py-10 text-ink">
      <form
        ref={formRef}
        noValidate
        onSubmit={submit}
        aria-labelledby={titleId}
        aria-busy={busy || undefined}
        className="flex w-full max-w-[22.5rem] flex-col gap-4 rounded-lg border border-line bg-surf p-6"
      >
        <h1 id={titleId} className="text-xl font-semibold">
          {onCode ? '双因素身份认证' : '登录'}
        </h1>

        {/* 第二步时只是藏起来：表单提交时连同动态验证码一起发，返回上一步时也还在 */}
        <div hidden={onCode} className="flex flex-col gap-4">
          <div className="flex flex-col gap-1.5">
            <Label htmlFor={usernameId}>用户名</Label>
            <Input
              ref={usernameRef}
              id={usernameId}
              name="username"
              type="text"
              autoComplete="username"
              autoCapitalize="none"
              autoCorrect="off"
              spellCheck={false}
              enterKeyHint="next"
              required
              autoFocus
              readOnly={busy}
              {...fieldAria('username')}
              onChange={() => dispatch({ type: 'edited', field: 'username' })}
              className={FIELD_CLASS}
            />
            <FieldError id={fieldErrorId} message={fieldError('username')} />
          </div>
          <div className="flex flex-col gap-1.5">
            <Label htmlFor={passwordId}>密码</Label>
            <PasswordInput
              ref={passwordRef}
              id={passwordId}
              name="password"
              autoComplete="current-password"
              enterKeyHint="go"
              required
              readOnly={busy}
              {...fieldAria('password')}
              onChange={() => dispatch({ type: 'edited', field: 'password' })}
              className={FIELD_CLASS}
            />
            <FieldError id={fieldErrorId} message={fieldError('password')} />
          </div>
        </div>

        {onCode && (
          <div className="flex flex-col gap-1.5">
            <Label htmlFor={codeId}>{recovery ? '恢复码' : '动态验证码'}</Label>
            <CodeInput
              ref={codeRef}
              id={codeId}
              name="code"
              kind={state.codeKind}
              value={code}
              onValueChange={(next) => {
                setCode(next)
                dispatch({ type: 'edited', field: 'code' })
              }}
              required
              readOnly={busy}
              {...fieldAria('code')}
              className={FIELD_CLASS}
            />
            <FieldError id={fieldErrorId} message={fieldError('code')} />
          </div>
        )}

        <div>
          {/* 一直在页面上的提示区（空的时候不占地方）：内容一变读屏就会读；同样的错误再出现时换 key 让它重读 */}
          <div role="alert" id={formErrorId}>
            {formError && (
              <p key={state.seq} className={`mb-3 flex items-start gap-1.5 text-sm ${formError.status ? 'text-ink2' : 'text-bad'}`}>
                {!formError.status && <CircleAlert aria-hidden className="mt-0.5 size-3.5 shrink-0" />}
                <span className="min-w-0">
                  {formError.message}
                  {formError.code && <code className="ml-2 font-mono text-xs text-ink3">{formError.code}</code>}
                </span>
              </p>
            )}
          </div>
          <Button
            ref={submitRef}
            type="submit"
            variant="primary"
            loading={busy}
            disabled={blocked && !busy}
            aria-describedby={formError ? formErrorId : undefined}
            className="h-10 w-full text-md tabular-nums"
          >
            {submitText}
          </Button>
        </div>

        {onCode && (
          <div className="flex items-center justify-between gap-4 text-sm">
            <button type="button" disabled={busy} onClick={() => dispatch({ type: 'back' })} className="text-link disabled:opacity-50">
              返回
            </button>
            <button
              type="button"
              disabled={busy}
              onClick={() => {
                setCode('')
                dispatch({ type: 'switchCode', kind: recovery ? 'totp' : 'recovery' })
              }}
              className="text-link disabled:opacity-50"
            >
              {recovery ? '使用动态验证码' : '使用恢复码'}
            </button>
          </div>
        )}
      </form>
    </main>
  )
}
