import { useEffect, useId, useRef, useState } from 'react'
import type * as React from 'react'

import { Button } from '@/components/ui/button'
import {
  DialogBody,
  DialogContent,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from '@/components/ui/dialog'
import { GuardedDialog } from '@/components/app/unsaved-guard'
import { DialogStepHeight } from '@/components/motion/dialog-step'
import { useDialogForm } from '@/components/app/use-unsaved-guard'
import { Input } from '@/components/ui/input'
import { PasswordInput } from '@/components/ui/password-input'
import { FIELD_INPUT_CLASS, FormField } from '@/pages/account/form-field'
import type { NeteaseAccount, NeteaseChallenge } from '@/types/system'

import { CaptchaPanel } from './accounts-captcha'
import type { LoginController } from './accounts-login-flow'
import { loginFormProblem, type LoginField, type LoginFlow, type LoginProblem } from './accounts-model'
import { BusyNote, ProblemBox } from './accounts-parts'

/*
 * 登录网易账号的对话框：邮箱密码登录、用保存的密码重新登录，两者都可能要过（一道或几道）安全验证。
 * 发请求、计时、收尾在 accounts-login-flow 的控制器里，这里只按它的状态显示。
 * 登录成功、要过安全验证（表单换成安全验证）、关掉对话框时，输入框都随表单一起卸掉，填过的密码不留下。
 * 服务端回答 409 netease_identity_unverified 时表单不动（填的还在），原话写在按钮上面，下面出现「确认是同一个网易账号」，
 * 勾上才能再点「登录」，请求带 same_account: true。
 */

/** 视图换了（表单 → 安全验证 → 过期）以后把焦点放到新内容的标题上，读屏会读出来。 */
function useFocusOnMount<T extends HTMLElement>() {
  const ref = useRef<T>(null)
  useEffect(() => {
    ref.current?.focus()
  }, [])
  return ref
}

/** 邮箱密码登录的表单。两个框都不放进 React 状态：提交时从表单读。 */
function LoginForm({ controller, account }: { controller: LoginController; account: NeteaseAccount }) {
  const { flow } = controller
  const sending = flow.phase === 'sending'
  const [local, setLocal] = useState<LoginProblem | null>(null)
  const emailRef = useRef<HTMLInputElement>(null)
  const passwordRef = useRef<HTMLInputElement>(null)
  const saveId = useId()
  const dropId = useId()
  const sameId = useId()
  /** 「确认是同一个网易账号」：服务端回答过 netease_identity_unverified 之后才出现，勾上才能重发。 */
  const [sameAccount, setSameAccount] = useState(false)
  const [savePassword, setSavePassword] = useState(account.has_password)
  const dropsSaved = account.has_password && !savePassword
  const problem = local ?? flow.problem
  // 邮箱、密码是不受控的框：打过字就算改过；正在登录时不让关
  const [typed, setTyped] = useState(false)
  const { requestClose } = useDialogForm({ dirty: typed, busy: sending })

  // 服务端说哪个框不对，就把焦点放过去；网易拒绝（密码错误这类）时选中密码，方便重输
  const serverProblem = flow.problem
  useEffect(() => {
    if (!serverProblem) return
    const input = serverProblem.field === 'email' ? emailRef.current : passwordRef.current
    input?.focus()
    input?.select()
  }, [serverProblem])

  const submit = (event: React.FormEvent<HTMLFormElement>) => {
    event.preventDefault()
    if (sending) return
    const data = new FormData(event.currentTarget)
    const email = String(data.get('email') ?? '')
    const password = String(data.get('password') ?? '')
    const found = loginFormProblem(email, password)
    if (found) {
      setLocal(found)
      const input = found.field === 'email' ? emailRef.current : passwordRef.current
      input?.focus()
      return
    }
    setLocal(null)
    const input = { email: email.trim(), password, save_password: savePassword }
    controller.submitLogin(flow.sameAccount ? { ...input, same_account: sameAccount } : input)
  }

  const errorOf = (field: LoginField) => (problem?.field === field ? problem.message : null)
  const clearOn = (field: LoginField) => () => {
    if (local?.field === field) setLocal(null)
  }

  return (
    <form noValidate onSubmit={submit} onInput={() => setTyped(true)} aria-busy={sending || undefined} className="contents">
      <DialogHeader>
        <DialogTitle>登录「{account.label}」</DialogTitle>
      </DialogHeader>
      <DialogBody>
        <div className="flex flex-col gap-4">
          {flow.notice && (
            <output className="block rounded-md bg-warnbg px-3 py-2 text-sm text-ink">{flow.notice}</output>
          )}
          <FormField label="网易账号（邮箱）" error={errorOf('email')}>
            {(aria) => (
              <Input
                {...aria}
                ref={emailRef}
                name="email"
                type="text"
                inputMode="email"
                autoComplete="off"
                autoCapitalize="none"
                autoCorrect="off"
                spellCheck={false}
                autoFocus
                readOnly={sending}
                onChange={clearOn('email')}
                className={FIELD_INPUT_CLASS}
              />
            )}
          </FormField>
          <FormField label="密码" error={errorOf('password')}>
            {(aria) => (
              <PasswordInput
                {...aria}
                ref={passwordRef}
                name="password"
                autoComplete="new-password"
                readOnly={sending}
                onChange={clearOn('password')}
                className={FIELD_INPUT_CLASS}
              />
            )}
          </FormField>
          <div className="flex flex-wrap items-center gap-x-2 gap-y-1">
            <input
              id={saveId}
              type="checkbox"
              name="save_password"
              checked={savePassword}
              onChange={(event) => setSavePassword(event.target.checked)}
              disabled={sending}
              aria-describedby={dropsSaved ? dropId : undefined}
              className="size-4 shrink-0 accent-acc"
            />
            <label htmlFor={saveId} className="text-sm text-ink select-none">
              保存密码
            </label>
            {/* 覆盖已存密码的后果：只在会发生时出现 */}
            {dropsSaved && (
              <span id={dropId} className="text-xs text-warn">
                已保存的密码将被清除
              </span>
            )}
          </div>
        </div>
        <ProblemBox title="登录失败" message={problem && problem.field === null ? problem.message : null} />
        {flow.sameAccount && (
          <div className="mt-3 flex items-center gap-2">
            <input
              id={sameId}
              type="checkbox"
              checked={sameAccount}
              onChange={(event) => setSameAccount(event.target.checked)}
              disabled={sending}
              className="size-4 shrink-0 accent-acc"
            />
            <label htmlFor={sameId} className="text-sm text-ink select-none">
              确认是同一个网易账号
            </label>
          </div>
        )}
      </DialogBody>
      <DialogFooter>
        <Button onClick={requestClose}>取消</Button>
        <Button type="submit" variant="primary" loading={sending} disabled={flow.sameAccount && !sameAccount}>
          {sending ? '正在登录…' : '登录'}
        </Button>
      </DialogFooter>
    </form>
  )
}

/** 用保存的密码重新登录：正在登录，或者没登上（原因原样写出来，可以改用邮箱密码登录）。 */
function ReloginView({ controller, account }: { controller: LoginController; account: NeteaseAccount }) {
  const { flow } = controller
  const failed = flow.phase === 'failed'
  const heading = useFocusOnMount<HTMLDivElement>()
  return (
    <>
      <DialogHeader ref={heading} tabIndex={-1} className="outline-none">
        <DialogTitle>重新登录「{account.label}」</DialogTitle>
      </DialogHeader>
      <DialogBody>
        {failed ? (
          <ProblemBox title="登录失败" message={flow.problem?.message ?? '登录失败'} className="[&>p]:mt-0" />
        ) : (
          <BusyNote>正在用保存的密码登录{account.email_masked && ` ${account.email_masked}`}…</BusyNote>
        )}
      </DialogBody>
      <DialogFooter>
        {failed && <Button onClick={() => controller.open(account, 'login')}>邮箱密码登录</Button>}
        <Button onClick={controller.close}>关闭</Button>
        {failed && (
          <Button variant="primary" onClick={controller.retryRelogin}>
            再试一次
          </Button>
        )}
      </DialogFooter>
    </>
  )
}

function CaptchaView({
  controller,
  account,
  flow,
}: {
  controller: LoginController
  account: NeteaseAccount
  flow: LoginFlow & { challenge: NeteaseChallenge }
}) {
  const heading = useFocusOnMount<HTMLDivElement>()
  // 每秒走一次倒计时，到点由状态机进入「已过期」
  const [nowMs, setNowMs] = useState(() => Date.now())
  const { tick } = controller
  useEffect(() => {
    const timer = window.setInterval(() => {
      const now = Date.now()
      setNowMs(now)
      tick(now)
    }, 1000)
    return () => window.clearInterval(timer)
  }, [tick])
  return (
    <>
      <DialogHeader ref={heading} tabIndex={-1} className="outline-none">
        <DialogTitle>
          安全验证「{account.label}」{flow.round > 1 && <span className="font-normal text-ink2 tabular-nums"> · 第 {flow.round} 道</span>}
        </DialogTitle>
      </DialogHeader>
      <DialogBody className="px-3 sm:px-5">
        <CaptchaPanel
          flow={flow}
          nowMs={nowMs}
          onMessage={controller.onFrameMessage}
          onSlow={controller.onFrameSlow}
          onReload={controller.reloadFrame}
        />
      </DialogBody>
      <DialogFooter>
        <Button onClick={controller.close}>取消登录</Button>
      </DialogFooter>
    </>
  )
}

function ExpiredView({ controller, account }: { controller: LoginController; account: NeteaseAccount }) {
  const heading = useFocusOnMount<HTMLDivElement>()
  return (
    <>
      <DialogHeader ref={heading} tabIndex={-1} className="outline-none">
        <DialogTitle>安全验证已过期「{account.label}」</DialogTitle>
      </DialogHeader>
      <DialogFooter>
        <Button onClick={controller.close}>关闭</Button>
        <Button variant="primary" onClick={controller.restart}>
          重新登录
        </Button>
      </DialogFooter>
    </>
  )
}

function hasChallenge(flow: LoginFlow): flow is LoginFlow & { challenge: NeteaseChallenge } {
  return flow.challenge !== null
}

/**
 * 登录对话框。点对话框外面不关（填了一半的表单、做到一半的安全验证不能一碰就没了），Esc 和按钮照常关。
 * 关掉时不清空内容（关闭的动画里还看得到），下次打开时换成新的。
 */
export function LoginDialog({ controller }: { controller: LoginController }) {
  const { account, flow, isOpen } = controller
  const captcha = (flow.phase === 'captcha' || flow.phase === 'answering') && hasChallenge(flow)
  let content: React.ReactNode = null
  // 哪一步：填邮箱密码（或重新登录）→ 安全验证 → 过期；换步时对话框高度平滑过渡
  let step = 'form'
  if (account) {
    if (captcha) {
      step = 'captcha'
      content = <CaptchaView key={flow.round} controller={controller} account={account} flow={flow} />
    } else if (flow.phase === 'expired') {
      step = 'expired'
      content = <ExpiredView controller={controller} account={account} />
    } else if (flow.via === 'relogin') content = <ReloginView controller={controller} account={account} />
    else content = <LoginForm key={account.id} controller={controller} account={account} />
  }
  return (
    <GuardedDialog open={isOpen} onClose={controller.close} disablePointerDismissal>
      <DialogContent className={captcha ? 'w-[calc(100%-1rem)] max-w-[27rem]' : undefined}>
        <DialogStepHeight step={step}>{content}</DialogStepHeight>
      </DialogContent>
    </GuardedDialog>
  )
}
