/*
 * 网易账号页里不涉及 React 的部分：状态的文案、排序和调整顺序、名称与登录表单的检查、
 * 登录流程（含安全验证）的状态机、安全验证页消息的判断、挑战的截止时间与倒计时、账号下组件的拉取摘要。
 * node --test 可以直接加载（运行时只用相对路径 + .ts 导入）。
 */
import type { UnixSeconds } from '@/types/common'
import type { CaptchaKind, NeteaseAccount, NeteaseChallenge, SessionState } from '@/types/system'
import type { SyncStateRow } from '@/types/sync'

/** 与 components/app/status-tag 的 tone 相同（这里不能引用 .tsx）。 */
export type Tone = 'neutral' | 'ok' | 'warn' | 'bad'

// ───────────────────────── 状态 ─────────────────────────

/** 措辞与 components/app/status.ts 的 noCredentials、sessionOk、sessionExpired、checkFailed 相同。 */
const SESSION_TAG: Record<SessionState, { tone: Tone; label: string }> = {
  none: { tone: 'neutral', label: '无凭据' },
  ok: { tone: 'ok', label: '登录正常' },
  expired: { tone: 'bad', label: '登录失效' },
  error: { tone: 'bad', label: '检查失败' },
}

/** 登录状态的标签（圆点 + 文字）。 */
export function sessionTag(state: SessionState): { tone: Tone; label: string } {
  return SESSION_TAG[state]
}

/** 账号卡片上的操作：邮箱密码登录、重新登录、导入 Cookie、检查登录状态、刷新作品列表、启用。 */
export type AccountAction = 'login' | 'relogin' | 'cookie' | 'check' | 'refresh' | 'activate'

/**
 * 卡片上直接露出来的按钮和收进「更多」的。要处理的状态只露出一个恢复动作（primary）：停用 → 启用；失效且保存了密码 →
 * 重新登录；出错 → 检查登录状态。没有凭据、失效又没保存密码时「邮箱密码登录」「导入 Cookie」两条路并列。
 * 没保存密码的账号没有「重新登录」；没有凭据的不能检查；刷新作品列表要 sync.manage，停用、没登录的刷不了。
 */
export function accountActions(
  a: Pick<NeteaseAccount, 'is_active' | 'session_state' | 'has_password'>,
  canSync: boolean,
): { buttons: AccountAction[]; primary: AccountAction | null; more: AccountAction[] } {
  const refreshable = canSync && a.is_active && (a.session_state === 'ok' || a.session_state === 'error')
  const available: AccountAction[] = ['login', 'cookie']
  if (a.has_password) available.push('relogin')
  if (a.session_state !== 'none') available.push('check')
  if (refreshable) available.push('refresh')

  let buttons: AccountAction[]
  if (!a.is_active) buttons = ['activate']
  else if (a.session_state === 'none') buttons = ['login', 'cookie']
  else if (a.session_state === 'expired') buttons = a.has_password ? ['relogin'] : ['login', 'cookie']
  else if (a.session_state === 'error') buttons = ['check']
  else buttons = refreshable ? ['check', 'refresh'] : ['check']

  const primary = a.is_active && a.session_state === 'ok' ? null : (buttons[0] ?? null)
  return { buttons, primary, more: available.filter((x) => !buttons.includes(x)) }
}

/** 停用、清除凭据的确认里那一句后果：涉及几个组件、什么失效、什么保留（components 为 null 时不知道个数）。 */
export function confirmConsequence(kind: 'deactivate' | 'clear', label: string, components: number | null): string {
  const scope = components === null || components === 0 ? '' : `${components} 个组件`
  if (kind === 'deactivate') return `「${label}」${scope ? `下 ${scope}` : ''}将停止拉取流水和登录检查，凭据与已拉到的流水保留。`
  return `将清除「${label}」的邮箱、密码和会话，待完成的安全验证也将失效${scope ? `，${scope}拉不到流水` : ''}。`
}

/** 能不能清除凭据：有会话、保存了密码或邮箱的才有东西可清。 */
export function hasCredentials(a: Pick<NeteaseAccount, 'session_state' | 'has_password' | 'email_masked'>): boolean {
  return a.session_state !== 'none' || a.has_password || a.email_masked !== ''
}

// ───────────────────────── 排序与调整顺序 ─────────────────────────

/** 与接口相同的顺序：排序号小的在前，相同的按 id。 */
export function sortAccounts<T extends Pick<NeteaseAccount, 'id' | 'sort_order'>>(list: readonly T[]): T[] {
  return list.toSorted((a, b) => a.sort_order - b.sort_order || a.id - b.id)
}

export type OrderPatch = { id: number; sort_order: number }

/**
 * 把账号往前（-1）或往后（+1）挪一位：按挪过之后的顺序重新编号为 1、2、3…，只返回排序号变了的那几个。
 * 排序号可能有重复（新建时没给、直接改过库），只交换两个人的号不一定换得了位置，所以整体重新编号。
 * 已经在最前 / 最后、或者找不到这个账号时返回空数组。
 */
export function moveAccount(list: readonly Pick<NeteaseAccount, 'id' | 'sort_order'>[], id: number, delta: -1 | 1): OrderPatch[] {
  const ordered = sortAccounts(list)
  const from = ordered.findIndex((a) => a.id === id)
  const to = from + delta
  if (from < 0 || to < 0 || to >= ordered.length) return []
  const moved = ordered.slice()
  const [item] = moved.splice(from, 1)
  if (!item) return []
  moved.splice(to, 0, item)
  return moved.flatMap((a, index) => (a.sort_order === index + 1 ? [] : [{ id: a.id, sort_order: index + 1 }]))
}

/** 新建的账号排在最后（接口不传排序号时是 0，会排到最前面）。 */
export function nextSortOrder(list: readonly Pick<NeteaseAccount, 'sort_order'>[]): number {
  return list.reduce((max, a) => Math.max(max, a.sort_order), 0) + 1
}

// ───────────────────────── 名称、登录表单 ─────────────────────────

export const MAX_LABEL_LENGTH = 32

function hasControl(s: string): boolean {
  for (const ch of s) {
    const code = ch.codePointAt(0) ?? 0
    if (code < 0x20 || code === 0x7f) return true
  }
  return false
}

/** 账号名称（与 internal/accounts 的 cleanLabel 一致：去掉首尾空白后 1–32 个字符、一行、不重名）。没问题时返回 null。 */
export function labelProblem(
  raw: string,
  list: readonly Pick<NeteaseAccount, 'id' | 'label'>[],
  selfId: number | null,
): string | null {
  const label = raw.trim()
  if (label === '') return '请填写账号名称'
  if ([...label].length > MAX_LABEL_LENGTH) return `账号名称最多 ${MAX_LABEL_LENGTH} 个字`
  if (hasControl(label)) return '账号名称只能是一行文本'
  if (list.some((a) => a.id !== selfId && a.label === label)) return `已经有叫「${label}」的账号了`
  return null
}

export type LoginField = 'email' | 'password'
export type LoginProblem = { field: LoginField | null; message: string }

/** 邮箱密码登录的表单在发出去之前能查出来的问题（与 internal/accounts 的 cleanEmail、checkPassword 一致）。 */
export function loginFormProblem(email: string, password: string): LoginProblem | null {
  const e = email.trim()
  if (e === '') return { field: 'email', message: '请填写网易账号（邮箱）' }
  const length = [...e].length
  if (length < 3 || length > 100) return { field: 'email', message: '邮箱应为 3–100 个字符' }
  if (hasControl(e)) return { field: 'email', message: '邮箱只能是一行文本' }
  if (password === '') return { field: 'password', message: '请输入密码' }
  if ([...password].length > 128) return { field: 'password', message: '密码不能超过 128 个字符' }
  return null
}

/** 服务端的 invalid_input 落到哪个框：说的是邮箱就是邮箱，说的是密码就是密码；其余写在按钮上面。 */
export function loginErrorField(code: string, message: string): LoginField | null {
  if (code !== 'invalid_input') return null
  if (message.includes('邮箱')) return 'email'
  if (message.includes('密码')) return 'password'
  return null
}

// ───────────────────────── 安全验证页 ─────────────────────────

/**
 * 安全验证页发来的消息（internal/netease/captcha_frame.go）：ready、validate、failed、error；挑战已经不在了
 * （过期、不存在、不是自己的）时服务端给的那一页发 expired。
 */
export type CaptchaMessage =
  | { type: 'ready' }
  | { type: 'validate'; validate: string }
  | { type: 'failed' }
  | { type: 'error' }
  | { type: 'expired' }

/** validate 的上限与服务端一致（internal/accounts 的 maxValidateLen）。 */
export const MAX_VALIDATE_LENGTH = 4096

/**
 * 判断一条 postMessage 的内容是不是安全验证页的消息。来源（event.source 是不是这个 iframe）由调用方先查；
 * 这里只看内容：source 是 'netease-captcha'、type 是认识的五种之一；validate 要是非空、不超长、只有一行的字符串。
 * 不认识的、格式不对的一律返回 null（不理）。
 */
export function parseCaptchaMessage(data: unknown): CaptchaMessage | null {
  if (typeof data !== 'object' || data === null || Array.isArray(data)) return null
  const { source, type, validate } = data as { source?: unknown; type?: unknown; validate?: unknown }
  if (source !== 'netease-captcha') return null
  switch (type) {
    case 'ready':
    case 'failed':
    case 'error':
    case 'expired':
      return { type }
    case 'validate': {
      if (typeof validate !== 'string') return null
      const value = validate.trim()
      if (value === '' || value.length > MAX_VALIDATE_LENGTH || hasControl(value)) return null
      return { type, validate: value }
    }
    default:
      return null
  }
}

/**
 * 挑战在本机时钟上的截止时刻（毫秒）：收到挑战的时刻加上服务端说的还剩几秒（expires_in，按服务器回答时的时钟算）。
 * 只用两段时长相加，本机时钟准不准都不影响。
 */
export function challengeDeadline(expiresIn: number, receivedAtMs: number): number {
  return receivedAtMs + Math.max(0, expiresIn) * 1000
}

/** 还剩多少毫秒（不小于 0）。 */
export function remainingMs(deadline: number, nowMs: number): number {
  return Math.max(0, deadline - nowMs)
}

/** 倒计时的写法：「4:59」「0:05」（不足一秒按一秒算，到 0 才算过期）。 */
export function formatCountdown(ms: number): string {
  const seconds = Math.ceil(Math.max(0, ms) / 1000)
  return `${Math.floor(seconds / 60)}:${String(seconds % 60).padStart(2, '0')}`
}

/** 迟迟收不到安全验证页的 ready 就提示：易盾自己的加载超时是 20 秒。 */
export const READY_TIMEOUT_MS = 20_000

const CAPTCHA_KIND: Record<CaptchaKind, string> = { slide: '滑块', click: '点选', smart: '无感' }

/** 安全验证的种类（题面在网易的验证页里）。 */
export function captchaKindLabel(kind: CaptchaKind): string {
  return CAPTCHA_KIND[kind]
}

/** 安全验证区域的大小：滑块、点选在 320×160 的图下面还有一条，留 320×240；无感的会自己弹出一层，留大一些。 */
export function captchaFrameSize(kind: CaptchaKind): { width: number; height: number } {
  return kind === 'smart' ? { width: 360, height: 330 } : { width: 320, height: 240 }
}

// ───────────────────────── 登录流程 ─────────────────────────

/** 这次登录是怎么发起的：邮箱密码登录，还是用保存的密码重新登录。安全验证过期后按原来的方式重新发起。 */
export type LoginVia = 'login' | 'relogin'

/**
 * 安全验证页的情况：loading 正在加载、ready 可以做了、slow 迟迟没加载出来、error 加载出错、
 * failed 没通过（无感验证没通过就停在那里，要重新加载；滑块、点选没通过会自己换一道，不到这一步）。
 */
export type FrameStatus = 'loading' | 'ready' | 'slow' | 'error' | 'failed'

/**
 * 登录对话框的状态：
 * - form：填邮箱密码（只有邮箱密码登录有这一步）；sending：登录请求发出去了，等网易（可能十几秒）；
 * - captcha：等人在安全验证页里做题；answering：交验证结果，等网易；
 * - expired：挑战过期了（倒计时到了，或服务端说已过期），要重新发起登录；
 * - failed：用保存的密码重新登录没成功（邮箱密码登录失败时回到 form，错误写在表单里）。
 */
export type LoginPhase = 'form' | 'sending' | 'captcha' | 'answering' | 'expired' | 'failed'

export type LoginFlow = {
  via: LoginVia
  phase: LoginPhase
  /** 要给人看的错误（网易拒绝的原因原样写出来）。 */
  problem: LoginProblem | null
  challenge: NeteaseChallenge | null
  /** 挑战在本机时钟上的截止时刻（毫秒），没有挑战时为 0。 */
  deadline: number
  /** 这是这次登录的第几道安全验证，从 1 起；还没有时为 0。 */
  round: number
  frame: FrameStatus
  /** 换一个值就重新加载安全验证页。 */
  frameKey: number
  /** 安全验证区域（或登录表单）上方的一行事实：上一道没通过、保存的密码没了（服务端原话）。 */
  notice: string | null
  /**
   * 服务端回答过 409 netease_identity_unverified（这个账号已有作品、网易身份还没记下、原来的会话核对不了）：表单上出现
   * 「确认是同一个网易账号」的勾选框，勾上后带 same_account 重发。只在这之后出现。
   */
  sameAccount: boolean
}

export type LoginEvent =
  | { type: 'open'; via: LoginVia }
  | { type: 'send' }
  | { type: 'challenge'; challenge: NeteaseChallenge; receivedAt: number }
  | { type: 'error'; code: string; message: string }
  /** 取消了身份确认：请求没有发给网易，回到发之前的样子（填的表单还在）。 */
  | { type: 'cancelled' }
  | { type: 'frame'; message: CaptchaMessage }
  | { type: 'frame-slow' }
  | { type: 'reload-frame' }
  | { type: 'tick'; now: number }
  | { type: 'restart' }

/** 刚打开对话框时：邮箱密码登录先填表；重新登录直接发请求（由调用方马上 send）。notice 在表单上面说明一句为什么来这一步。 */
export function initialLoginFlow(via: LoginVia): LoginFlow {
  return {
    via,
    phase: via === 'login' ? 'form' : 'sending',
    problem: null,
    challenge: null,
    deadline: 0,
    round: 0,
    frame: 'loading',
    frameKey: 0,
    notice: null,
    sameAccount: false,
  }
}

/** 这次登录就此结束（网易拒绝、凭据中途被改）：邮箱密码登录回到表单，重新登录停在失败那一步。 */
function over(flow: LoginFlow, problem: LoginProblem): LoginFlow {
  return {
    ...initialLoginFlow(flow.via),
    phase: flow.via === 'login' ? 'form' : 'failed',
    problem,
  }
}

/** 这几个错误代号说明这次登录已经结束，安全验证不用再做了。 */
const LOGIN_OVER = new Set([
  'netease_login_failed',
  'netease_identity_mismatch',
  'netease_credentials_changed',
  'netease_credentials_unreadable',
  'not_found',
  'forbidden',
])

export function loginReducer(flow: LoginFlow, event: LoginEvent): LoginFlow {
  switch (event.type) {
    case 'open':
      return initialLoginFlow(event.via)
    case 'send':
      if (flow.phase === 'captcha') return { ...flow, phase: 'answering', problem: null }
      return { ...flow, phase: 'sending', problem: null }
    case 'challenge':
      return {
        ...flow,
        phase: 'captcha',
        problem: null,
        challenge: event.challenge,
        deadline: challengeDeadline(event.challenge.expires_in, event.receivedAt),
        // 第几道由标题里的轮次表达
        round: flow.round + 1,
        frame: 'loading',
        frameKey: flow.frameKey + 1,
        notice: null,
      }
    case 'error': {
      const problem: LoginProblem = { field: null, message: event.message }
      if (event.code === 'netease_challenge_expired') return { ...flow, phase: 'expired', problem: null, notice: null }
      // 用保存的密码重新登录，可这个账号没保存密码（服务端没去找网易）：直接改成邮箱密码登录，表单上方是服务端原话
      if (event.code === 'netease_no_password') return { ...initialLoginFlow('login'), notice: event.message }
      // 原来的会话核对不了网易身份：回到表单（填的还在），原话写在按钮上面，出现「确认是同一个网易账号」
      if (event.code === 'netease_identity_unverified' && flow.via === 'login') {
        const back = flow.phase === 'answering' ? over(flow, problem) : { ...flow, phase: 'form' as const, problem }
        return { ...back, sameAccount: true }
      }
      if (flow.phase === 'answering') {
        if (LOGIN_OVER.has(event.code)) return over(flow, problem)
        // 挑战可能还在（验证结果格式不对、连不上服务器）：换一页安全验证重新做；真的过期了，下一次回答会说
        return { ...flow, phase: 'captcha', problem, frame: 'loading', frameKey: flow.frameKey + 1, notice: null }
      }
      if (flow.via === 'login') {
        return { ...flow, phase: 'form', problem: { field: loginErrorField(event.code, event.message), message: event.message } }
      }
      return { ...flow, phase: 'failed', problem }
    }
    case 'cancelled':
      // 交安全验证的路上取消：挑战还在（服务端没交给网易），换一页安全验证重新做；邮箱密码登录回到表单，不写错误。
      // 用保存的密码重新登录没有表单可回：由调用方关掉对话框
      if (flow.phase === 'answering') return { ...flow, phase: 'captcha', problem: null, frame: 'loading', frameKey: flow.frameKey + 1, notice: null }
      if (flow.phase === 'sending' && flow.via === 'login') return { ...flow, phase: 'form', problem: null }
      return flow
    case 'frame': {
      if (flow.phase !== 'captcha') return flow
      switch (event.message.type) {
        case 'ready':
          return { ...flow, frame: 'ready' }
        case 'error':
          return { ...flow, frame: 'error' }
        case 'expired':
          // 服务端那边这道验证已经不在了（过期、被新的挑战顶掉）：不用等倒计时，直接请人重新登录
          return { ...flow, phase: 'expired', notice: null, problem: null }
        case 'failed':
          // 滑块、点选没通过会自己换一道题；无感验证没通过就停住了，要重新加载
          return flow.challenge?.kind === 'smart'
            ? { ...flow, frame: 'failed' }
            : { ...flow, frame: 'ready', notice: '未通过，已换一道' }
        case 'validate':
          return flow // 由调用方发出回答（send）
      }
      return flow
    }
    case 'frame-slow':
      return flow.phase === 'captcha' && flow.frame === 'loading' ? { ...flow, frame: 'slow' } : flow
    case 'reload-frame':
      return flow.phase === 'captcha' ? { ...flow, frame: 'loading', frameKey: flow.frameKey + 1, problem: null } : flow
    case 'tick':
      // 正在交验证结果时不算过期：以服务端的回答为准
      return flow.phase === 'captcha' && flow.deadline > 0 && event.now >= flow.deadline
        ? { ...flow, phase: 'expired', notice: null, problem: null }
        : flow
    case 'restart':
      return initialLoginFlow(flow.via)
  }
}

// ───────────────────────── 组件与拉取摘要 ─────────────────────────

export type AccountSyncSummary = {
  /** 这个账号下上过架的组件个数（账号列表接口的 component_count 减去从未上架的，和组件列表默认显示的一致）。 */
  components: number
  /** 其中从未上架的个数（看得到组件列表时才知道，否则 0）。 */
  unlisted: number
  /** 拉取情况（从拉取状态拼，要 sync.manage）；取不到时为 null，只说组件个数。 */
  sync: {
    /** 要拉流水的「组件 × 平台」（没跳过、网易上还看得到）。 */
    pulled: number
    /** 其中正在连续失败的。 */
    failing: number
    /** 最近一次成功拉取的时间；从没成功过为 0。 */
    lastSuccessAt: UnixSeconds
  } | null
}

/**
 * 一个账号下的组件个数（接口给的）和拉取情况（从拉取状态 GET /api/sync/states 拼；没有时只说个数）。
 * listing：从未上架的（组件列表的 never_listed，由页面传进来）——个数单列，它们的「组件 × 平台」不算连续失败。
 */
export function accountSyncSummary(
  account: Pick<NeteaseAccount, 'id' | 'component_count'>,
  rows: readonly SyncStateRow[] | undefined,
  listing: { unlisted: number; isUnlisted: (row: Pick<SyncStateRow, 'component_id' | 'platform'>) => boolean } = { unlisted: 0, isUnlisted: () => false },
): AccountSyncSummary {
  const unlisted = Math.min(listing.unlisted, account.component_count)
  const components = account.component_count - unlisted
  if (!rows) return { components, unlisted, sync: null }
  const mine = rows.filter((r) => r.account_id === account.id)
  const pulled = mine.filter((r) => !r.skip_sync && r.missing_since === null)
  return {
    components,
    unlisted,
    sync: {
      pulled: pulled.length,
      failing: pulled.filter((r) => r.failures > 0 && !listing.isUnlisted(r)).length,
      lastSuccessAt: mine.reduce((max, r) => Math.max(max, r.last_success_at), 0),
    },
  }
}
