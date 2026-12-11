import { useCallback, useReducer, useRef, useState } from 'react'
import { toast } from 'sonner'

import { errorMessage, isApiError, isReauthCancelled } from '@/api/http'
import { useNeteaseLoginStep, type LoginStep } from '@/api/queries/system'
import type { NeteaseAccount, NeteaseLoginInput, NeteaseLoginResult } from '@/types/system'

import { initialLoginFlow, loginReducer, type CaptchaMessage, type LoginVia } from './accounts-model'

/*
 * 登录网易账号的控制器：网易账号页持有它，账号卡片上的按钮调 open，登录对话框（accounts-login.tsx）照它显示。
 *
 * 状态机在 accounts-model 的 loginReducer 里；这里负责发请求、计时和收尾：
 * - 每次打开对话框是一个新的「会话」。请求发出去以后对话框被关掉（或换成别的账号），回来的结果不再改对话框，
 *   只在右下角提示一句（登录在服务端照常完成，账号列表照常刷新）。
 * - 同一时间只有一个请求：安全验证页连着发两次 validate 时只交第一次（挑战只能回答一次）。
 * - 登录、重新登录、交安全验证都要身份确认：请求层在对话框上面弹出身份确认，确认后原样重发（挑战编号不变）；
 *   这期间对话框停在「正在登录」「正在交」，填的表单不卸掉。取消时没去找网易：邮箱密码登录回到表单、安全验证换一页重做、
 *   用保存的密码重新登录关掉对话框，都不写错误。
 * - 密码只在表单的输入框和那一次请求里：不放进 React 状态；请求结束就 reset 掉 mutation（gcTime 为 0），
 *   请求体随之从缓存里删掉。
 */

function describeLogin(account: NeteaseAccount): string | undefined {
  return account.nickname ? `昵称：${account.nickname}` : undefined
}

/** 对话框被关掉以后才回来的结果。 */
function lateResult(target: NeteaseAccount, result: NeteaseLoginResult) {
  if (result.result === 'logged_in') {
    toast.success(`「${target.label}」已登录`, { description: describeLogin(result.account) })
  } else {
    toast.info(`「${target.label}」的登录要过安全验证`, { description: '对话框已关，登录未完成' })
  }
}

function lateError(target: NeteaseAccount, error: unknown) {
  if (isApiError(error) && error.code === 'netease_challenge_expired') return
  toast.error(`「${target.label}」登录失败`, { description: errorMessage(error, '') || undefined })
}

export function useLoginController() {
  const { mutateAsync, reset } = useNeteaseLoginStep()
  const [state, setState] = useState<{ account: NeteaseAccount | null; open: boolean }>({ account: null, open: false })
  const [flow, dispatch] = useReducer(loginReducer, 'login', initialLoginFlow)
  const session = useRef(0)
  const inFlight = useRef(false)

  const close = useCallback(() => {
    session.current += 1
    inFlight.current = false
    setState((s) => ({ ...s, open: false }))
  }, [])

  const run = useCallback(
    async (request: LoginStep, target: NeteaseAccount, via: LoginVia) => {
      const mine = session.current
      inFlight.current = true
      dispatch({ type: 'send' })
      // 对话框已经关了（或者换了一次登录）：结果只提示一句。后面没有新的请求在路上时清掉这一次的 mutation
      // （请求体里有密码）；有新的请求时它已经换上了新的，这一次的没人看着，按 gcTime 0 马上被丢掉。
      const late = () => {
        if (!inFlight.current) reset()
      }
      try {
        const result = await mutateAsync(request)
        if (session.current !== mine) {
          late()
          lateResult(target, result)
          return
        }
        inFlight.current = false
        reset()
        if (result.result === 'captcha_required') {
          dispatch({ type: 'challenge', challenge: result.challenge, receivedAt: Date.now() })
          return
        }
        toast.success(via === 'relogin' ? `已重新登录「${target.label}」` : `「${target.label}」已登录`, {
          description: describeLogin(result.account),
        })
        close()
      } catch (error) {
        if (session.current !== mine) {
          late()
          if (!isReauthCancelled(error)) lateError(target, error)
          return
        }
        inFlight.current = false
        reset()
        // 取消了身份确认：没去找网易。表单、安全验证回到发之前；用保存的密码重新登录没有可回的，关掉
        if (isReauthCancelled(error)) {
          if (request.kind === 'relogin') close()
          else dispatch({ type: 'cancelled' })
          return
        }
        // 用保存的密码重新登录，可密码已经不在了（可能刚被别人清掉）：表单按没保存密码的样子显示
        if (isApiError(error) && error.code === 'netease_no_password') {
          setState((s) => (s.account ? { ...s, account: { ...s.account, has_password: false } } : s))
        }
        dispatch({
          type: 'error',
          code: isApiError(error) ? error.code : 'unknown',
          message: errorMessage(error, '没能登录，请稍后再试'),
        })
      }
    },
    [mutateAsync, reset, close],
  )

  const open = useCallback(
    (target: NeteaseAccount, via: LoginVia) => {
      session.current += 1
      inFlight.current = false
      setState({ account: target, open: true })
      dispatch({ type: 'open', via })
      if (via === 'relogin') void run({ kind: 'relogin', accountId: target.id }, target, 'relogin')
    },
    [run],
  )

  const account = state.account

  const submitLogin = (input: NeteaseLoginInput) => {
    if (!account || inFlight.current) return
    void run({ kind: 'login', accountId: account.id, input }, account, 'login')
  }

  const retryRelogin = () => {
    if (!account || inFlight.current) return
    dispatch({ type: 'restart' })
    void run({ kind: 'relogin', accountId: account.id }, account, 'relogin')
  }

  /** 安全验证过期后重新发起：邮箱密码登录回到空表单，重新登录直接再发一次。 */
  const restart = () => {
    if (flow.via === 'relogin') retryRelogin()
    else dispatch({ type: 'restart' })
  }

  /** 安全验证页发来的消息（来源已经核对过）：validate 交给服务端（只在等人做题时、且没有请求在路上），其余改状态。 */
  const onFrameMessage = (message: CaptchaMessage) => {
    if (message.type !== 'validate') {
      dispatch({ type: 'frame', message })
      return
    }
    const challenge = flow.challenge
    if (!account || !challenge || flow.phase !== 'captcha' || inFlight.current) return
    void run({ kind: 'answer', challengeId: challenge.id, validate: message.validate }, account, flow.via)
  }

  /** 倒计时走一格（安全验证那一步每秒调一次）；没到点时状态不变，页面不会因此重画。 */
  const tick = useCallback((now: number) => dispatch({ type: 'tick', now }), [])

  return {
    account,
    isOpen: state.open,
    flow,
    open,
    close,
    submitLogin,
    retryRelogin,
    restart,
    onFrameMessage,
    onFrameSlow: () => dispatch({ type: 'frame-slow' }),
    reloadFrame: () => dispatch({ type: 'reload-frame' }),
    tick,
  }
}

export type LoginController = ReturnType<typeof useLoginController>
