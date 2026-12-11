/*
 * 登录页的步骤和错误处理（纯函数，node --test 直接加载；只用相对路径 + .ts 导入运行时代码）。
 *
 * 两步：先填用户名和密码；服务端回 401 totp_required（密码对了、账号开了双因素身份认证）时，同一页换成填动态验证码，
 * 用户名和密码留在表单里（只是藏起来），提交时三样一起重发。动态验证码那一步可以换成恢复码，也可以返回上一步。
 *
 * 错误代号与文案来自 internal/iam（Login 的注释列了全部）：
 *   400 invalid_input           用户名、密码为空或太长，动态验证码太长
 *   429 too_many_attempts       被限次拒绝：输错太多是「尝试次数过多，请 N 分钟后再试」，成功的登录太频繁是
 *                               「登录过于频繁，请 N 分钟后再试」，都带 retry_after（秒）。这次没有核对密码
 *   503 busy                    服务器正忙（排队算密码的请求太多、同一账号同时登录的太多），这次没有核对、不算失败，
 *                               带 retry_after（通常 2 秒）
 *   401 invalid_credentials     「用户名或密码错误」（用户名不存在、账号停用、密码错误对外完全相同）
 *   401 totp_required           还要动态验证码（不算失败）
 *   401 invalid_totp            「动态验证码不正确」
 *   401 invalid_recovery_code   「恢复码不正确或已使用」
 *   400 totp_code_reused        「此动态验证码已使用过」：密码对了，动态验证码是刚用过的那一组（刚在别处登录、确认过），
 *                               不算输错；同没带动态验证码一样占「等动态验证码」的上限，满了按失败记、回 429
 * 显示时一律用服务端给的 detail，一行；没有 detail（网络不通、反向代理的错误页）时只说事实和状态码。
 *
 * 被限次：按钮上倒计时（到点之前不能点），加服务端给的一行。服务器正忙：按 retry_after 自动再试，最多 MAX_BUSY_RETRIES 次，
 * 状态一行（第几次）。
 */
import { codeForRequest, codeProblem, type CodeKind } from '../components/ui/one-time-code.ts'
import { normalizedPathname, sameOriginPath } from './safe-path.ts'

export type LoginStep = 'credentials' | 'code'
export type LoginField = 'username' | 'password' | 'code'

export type LoginValues = { username: string; password: string; code: string }

/** 一次登录请求的结果（login-request.ts 把 fetch 的结果整理成这个）。retryAfter：服务端说的要等多少秒，没说为 null。 */
export type LoginOutcome =
  | { kind: 'ok' }
  | { kind: 'error'; status: number; code: string; detail: string; retryAfter: number | null }
  | { kind: 'network' }

export type LoginError = {
  message: string
  /** 出错的输入框；null = 不是哪一个框的问题（被限流、服务器出错）。 */
  field: LoginField | null
  /** 跟着说明一起显示的错误代号（被限次、服务器正忙）；没有时不给。 */
  code?: string
  /** 是状态不是错误（服务器正忙、正在自动重试）：不标红。 */
  status?: boolean
}

/**
 * 要等一会儿才能再试：limited 被限次拒绝（到点之前登录按钮不能点）；busy 服务器正忙（到点自动再试）。
 * until 是本机时钟上的时刻（毫秒）。
 */
export type LoginWait = { reason: 'limited' | 'busy'; until: number }

export type LoginState = {
  step: LoginStep
  codeKind: CodeKind
  /** 请求还没回来。 */
  busy: boolean
  /** 登录成功，正在进入（页面马上换掉）。 */
  done: boolean
  error: LoginError | null
  /** 要把焦点放到哪个框；seq 每次都变，同一个框连着出错也会再聚焦一次。select：把框里的字全选上，方便重输。 */
  focus: { field: LoginField; select: boolean; seq: number } | null
  /** 每次出错加一：读屏要把同样的错误再读一遍时，用它换掉提示的 key。 */
  seq: number
  wait: LoginWait | null
  /** 服务器正忙时已经连着自动重试了几次（人自己点「登录」时清零）。 */
  busyRetries: number
}

export const initialLoginState: LoginState = {
  step: 'credentials',
  codeKind: 'totp',
  busy: false,
  done: false,
  error: null,
  focus: null,
  seq: 0,
  wait: null,
  busyRetries: 0,
}

/** 服务器正忙时最多连着自动重试几次；之后请人自己再点。 */
export const MAX_BUSY_RETRIES = 3

/** 服务器正忙却没说要等多久时，等这么久再试。 */
const BUSY_DEFAULT_SECONDS = 2

export type LoginEvent =
  /** 本地检查通过，请求发出去了。auto：服务器正忙之后到点自动重发的（不清零自动重试的次数）。 */
  | { type: 'submit'; auto?: boolean }
  /** 本地检查没通过（没填、动态验证码位数不对），不发请求。 */
  | { type: 'invalid'; error: LoginError & { field: LoginField } }
  /** 请求的结果；at 是收到它的本机时刻（毫秒），算「要等到什么时候」用。 */
  | { type: 'outcome'; outcome: LoginOutcome; at: number }
  /** 动态验证码那一步切换「动态验证码 / 恢复码」。 */
  | { type: 'switchCode'; kind: CodeKind }
  /** 从动态验证码那一步回到用户名密码。 */
  | { type: 'back' }
  /** 改了某个框：这个框上的错误就不再显示。 */
  | { type: 'edited'; field: LoginField }

const NETWORK_MESSAGE = '连不上服务器'

/** 本地检查：用户名、密码不能空；动态验证码那一步要填满位数。服务端的长度上限交给服务端说。 */
export function validateLogin(step: LoginStep, codeKind: CodeKind, values: LoginValues): (LoginError & { field: LoginField }) | null {
  if (values.username.trim() === '') return { field: 'username', message: '请输入用户名' }
  if (values.password === '') return { field: 'password', message: '请输入密码' }
  if (step === 'code') {
    const problem = codeProblem(codeKind, values.code)
    if (problem) return { field: 'code', message: problem }
  }
  return null
}

/** 请求体：用户名去掉首尾空白（服务端也这样比较），密码原样，动态验证码只在第二步带。 */
export function loginBody(step: LoginStep, codeKind: CodeKind, values: LoginValues): { username: string; password: string; code?: string } {
  const body = { username: values.username.trim(), password: values.password }
  return step === 'code' ? { ...body, code: codeForRequest(codeKind, values.code) } : body
}

/** invalid_input 的说明里写着是哪个框（「用户名不能超过 64 个字符」「动态验证码或恢复码不能超过 32 个字符」）。 */
function fieldOfInvalidInput(detail: string): LoginField | null {
  if (detail.includes('用户名')) return 'username'
  if (detail.includes('验证码') || detail.includes('恢复码')) return 'code'
  if (detail.includes('密码')) return 'password'
  return null
}

/** 没有可用的 detail 时的说明。 */
function fallbackMessage(status: number): string {
  if (status >= 500) return `服务器错误 · HTTP ${status}`
  return `登录失败 · HTTP ${status}`
}

/** 要等多久的说法（按钮上的倒计时）：一分钟以内说秒，否则「M 分 SS 秒」。 */
export function formatWait(ms: number): string {
  const seconds = Math.ceil(Math.max(0, ms) / 1000)
  if (seconds < 60) return `${seconds} 秒`
  return `${Math.floor(seconds / 60)} 分 ${String(seconds % 60).padStart(2, '0')} 秒`
}

export type FailureView = LoginError & { step: LoginStep; wait: LoginWait | null }

/**
 * 失败的结果对应的提示、出错的框、接下来停在哪一步、要不要等。
 * busyRetries：这次之前已经连着自动重试了几次（决定还要不要自动再试）。at：收到结果的本机时刻（毫秒）。
 */
export function describeFailure(outcome: Exclude<LoginOutcome, { kind: 'ok' }>, step: LoginStep, at = 0, busyRetries = 0): FailureView {
  if (outcome.kind === 'network') return { message: NETWORK_MESSAGE, field: null, step, wait: null }
  const message = outcome.detail || fallbackMessage(outcome.status)
  switch (outcome.code) {
    case 'invalid_credentials':
      // 第二步重发时密码不对了（刚被改掉、账号被停用）：回到第一步重填密码
      return { message, field: 'password', step: 'credentials', wait: null }
    case 'invalid_totp':
    case 'invalid_recovery_code':
    case 'totp_code_reused':
      return { message, field: step === 'code' ? 'code' : null, step, wait: null }
    case 'invalid_input': {
      const field = fieldOfInvalidInput(outcome.detail)
      // 用户名、密码的问题要回到第一步才看得见那两个框
      return { message, field, step: field === 'username' || field === 'password' ? 'credentials' : step, wait: null }
    }
    case 'too_many_attempts': {
      const wait: LoginWait | null = outcome.retryAfter !== null && outcome.retryAfter > 0 ? { reason: 'limited', until: at + outcome.retryAfter * 1000 } : null
      return { message: outcome.detail || '尝试次数过多', code: outcome.code, field: null, step, wait }
    }
    case 'busy': {
      const auto = busyRetries < MAX_BUSY_RETRIES
      const seconds = outcome.retryAfter !== null && outcome.retryAfter > 0 ? outcome.retryAfter : BUSY_DEFAULT_SECONDS
      return {
        message: auto ? `服务器正忙 · 自动重试 ${busyRetries + 1}/${MAX_BUSY_RETRIES}` : `服务器正忙 · 已重试 ${MAX_BUSY_RETRIES} 次`,
        code: outcome.code,
        ...(auto ? { status: true } : {}),
        field: null,
        step,
        wait: auto ? { reason: 'busy', until: at + seconds * 1000 } : null,
      }
    }
    default:
      return { message, field: null, step, wait: null }
  }
}

/** 这个结果之后要不要清空动态验证码框（动态验证码错了、是刚用过的那一组，要等下一组重输；恢复码错了也一样）。 */
export function shouldClearCode(outcome: LoginOutcome): boolean {
  return (
    outcome.kind === 'error' &&
    (outcome.code === 'invalid_totp' || outcome.code === 'invalid_recovery_code' || outcome.code === 'totp_code_reused')
  )
}

/** 现在还要不要等（按钮不能点）。 */
export function waiting(state: Pick<LoginState, 'wait'>, now: number): boolean {
  return state.wait !== null && now < state.wait.until
}

export function loginReducer(state: LoginState, event: LoginEvent): LoginState {
  switch (event.type) {
    case 'submit':
      return { ...state, busy: true, error: null, wait: null, busyRetries: event.auto ? state.busyRetries : 0 }
    case 'invalid': {
      const seq = state.seq + 1
      return { ...state, busy: false, error: event.error, focus: { field: event.error.field, select: false, seq }, seq }
    }
    case 'outcome': {
      const { outcome } = event
      if (outcome.kind === 'ok') return { ...state, busy: false, done: true, error: null, wait: null, busyRetries: 0 }
      const seq = state.seq + 1
      if (outcome.kind === 'error' && outcome.code === 'totp_required') {
        // 密码对了，还要动态验证码：不是错误，换到第二步
        return {
          ...state,
          busy: false,
          step: 'code',
          codeKind: 'totp',
          error: null,
          wait: null,
          busyRetries: 0,
          focus: { field: 'code', select: false, seq },
          seq,
        }
      }
      const failure = describeFailure(outcome, state.step, event.at, state.busyRetries)
      const error: LoginError = {
        message: failure.message,
        field: failure.field,
        ...(failure.code ? { code: failure.code } : {}),
        ...(failure.status ? { status: true } : {}),
      }
      const focus = failure.field ? { field: failure.field, select: failure.field === 'password', seq } : state.focus
      const isBusy = outcome.kind === 'error' && outcome.code === 'busy'
      return {
        ...state,
        busy: false,
        step: failure.step,
        error,
        focus,
        seq,
        wait: failure.wait,
        busyRetries: isBusy ? state.busyRetries + 1 : 0,
      }
    }
    case 'switchCode': {
      if (state.step !== 'code' || state.busy) return state
      const seq = state.seq + 1
      return { ...state, codeKind: event.kind, error: null, focus: { field: 'code', select: false, seq }, seq }
    }
    case 'back': {
      if (state.step !== 'code' || state.busy) return state
      const seq = state.seq + 1
      return { ...state, step: 'credentials', codeKind: 'totp', error: null, focus: { field: 'password', select: true, seq }, seq }
    }
    case 'edited': {
      // 换了用户名：被限次的可能是原来那个用户名，按钮先放开（还被拦着的话服务端会再说，被拒的尝试不计数）
      const wait = event.field === 'username' && state.wait?.reason === 'limited' ? null : state.wait
      const error = state.error?.field === event.field || (wait !== state.wait && state.error?.field === null) ? null : state.error
      return error === state.error && wait === state.wait ? state : { ...state, error, wait }
    }
  }
}

const LOGIN_PAGE = '/login.html'

/**
 * 地址里的 ?next=（只有开发服务器从应用跳到 /login.html 时才带）：经过 safe-path.ts 的校验，
 * 交出去的是规范化之后、一定还在本站的地址；也不回登录页自己。不可用时返回 null。
 */
export function safeNextPath(raw: string | null): string | null {
  if (raw === null) return null
  const path = sameOriginPath(raw)
  if (path === null) return null
  const pathname = normalizedPathname(path)
  if (pathname === null || pathname.replace(/\/+$/, '') === LOGIN_PAGE) return null
  return path
}

/**
 * 登录成功以后去哪。服务器对没登录的浏览器、任何地址都给登录页，所以地址栏里还是用户本来要去的地方，
 * 重新加载就进了应用（重新加载的是浏览器已经规范化过的当前地址，到不了别的站）。
 *
 * 直接打开 /login.html 时要换地址：
 * - 正式构建（acceptNext = false）：一律去首页。正式环境从不生成 ?next=（会话失效时只是重新加载），
 *   所以不认它：认了就等于给别人一个「登录后跳到哪」的开关。
 * - 开发服务器（acceptNext = true）：应用会带着 ?next= 跳过来，校验过的才用，不合格的去首页。
 * acceptNext 由调用方给（登录页传 import.meta.env.DEV），这里不读环境，两种情况都能直接测试。
 */
export function afterLogin(
  location: { pathname: string; search: string },
  options: { acceptNext: boolean },
): { kind: 'reload' } | { kind: 'go'; to: string } {
  // 服务端认登录页不分大小写，这里也一样
  if (location.pathname.toLowerCase() !== LOGIN_PAGE) return { kind: 'reload' }
  if (!options.acceptNext) return { kind: 'go', to: '/' }
  const next = safeNextPath(new URLSearchParams(location.search).get('next'))
  return { kind: 'go', to: next ?? '/' }
}
