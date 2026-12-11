import { nowSeconds } from '@/api/clock'
import { ApiError, apiFetch, withReauth } from '@/api/http'
import {
  sampleForbidden,
  sampleNotFound,
  samplePrincipal,
  sampleRequireStepUp,
  sampleResponse,
  sampleViewer,
  usesBackendAuth,
} from '@/api/sample'
import {
  ACCOUNTS,
  accountById,
  addAccount,
  maskEmail,
  patchAccount,
  sampleCaptchaFrame,
  type AccountRecord,
} from '@/fixtures/accounts'
import { COMPONENTS } from '@/fixtures/components'
import { sampleOpenCreateCounts } from '@/fixtures/uncertain-creates'
import type {
  CaptchaKind,
  NeteaseAccount,
  NeteaseAccountInput,
  NeteaseAccountPatch,
  NeteaseChallenge,
  NeteaseLoginInput,
  NeteaseLoginResult,
} from '@/types/system'

/*
 * 网易账号：每个函数对应 internal/api/routes_netease.go 里的一个接口（都要 settings.netease），
 * 错误代号和文案见 internal/accounts 各方法的注释。
 *
 * 这一组已经接上真接口。开发服务器上选了示例身份时（见 api/sample.ts）改用示例数据，
 * 那些分支都写成 `if (import.meta.env.DEV && …)`：生产构建里条件是常量 false，整段连同示例数据被删掉。
 *
 * 密码、Cookie、安全验证答案只经过这里的请求体，不写日志、不进存储。
 *
 * 登录、重新登录、提交安全验证、导入 Cookie、清除凭据要身份确认：没确认时服务端回答 403 reauth_required，什么都没做
 * （没去找网易、没写库、挑战不作废），请求层弹出身份确认、确认后原样重发（apiFetch 都经过 withReauth）。
 */

type Options = { signal?: AbortSignal }

const ACCOUNTS_PATH = '/api/netease/accounts'

const accountPath = (id: number, action = '') => `${ACCOUNTS_PATH}/${id}${action ? `/${action}` : ''}`

/** GET /api/netease/accounts：全部账号（含停用的），按排序号、id。 */
export async function fetchNeteaseAccounts(options: Options = {}): Promise<NeteaseAccount[]> {
  if (import.meta.env.DEV && !usesBackendAuth()) return sampleResponse(() => sampleList())
  return apiFetch<NeteaseAccount[]>(ACCOUNTS_PATH, { signal: options.signal })
}

/**
 * POST /api/netease/accounts：新建一个没有凭据、启用中的账号。
 * 错误：400 bad_label（名称为空、超过 32 个字符或不是一行）、400 label_exists（重名）。
 */
export async function createNeteaseAccount(input: NeteaseAccountInput): Promise<NeteaseAccount> {
  if (import.meta.env.DEV && !usesBackendAuth()) return sampleResponse(() => sampleCreate(input))
  return apiFetch<NeteaseAccount>(ACCOUNTS_PATH, { method: 'POST', body: input })
}

/**
 * PATCH /api/netease/accounts/{id}：改名称、排序号、启用停用（只改带了的字段）。停用的账号不再拉取流水、不再保活，凭据保留。
 * 错误：404 not_found、400 bad_label、400 label_exists。
 */
export async function updateNeteaseAccount(id: number, patch: NeteaseAccountPatch): Promise<NeteaseAccount> {
  if (import.meta.env.DEV && !usesBackendAuth()) return sampleResponse(() => sampleUpdate(id, patch))
  return apiFetch<NeteaseAccount>(accountPath(id), { method: 'PATCH', body: patch })
}

/**
 * POST /api/netease/accounts/{id}/login：邮箱密码登录，可能要十几秒。结果是已经登录好，或者要过安全验证。
 * 错误：400 invalid_input（邮箱 3–100 个字符且是一行、密码 1–128 个字符）；
 * 400 netease_login_failed（网易拒绝，detail 是网易给的原因；原来能用的凭据不变）；404 not_found；
 * 409 netease_identity_mismatch（网易身份不是这个账号记下的那一个，新凭据没有保存）；
 * 409 netease_identity_unverified（这个账号已有作品、网易身份还没记下、原来的会话核对不了，新凭据没有保存）：人确认是同一个网易账号后
 * 带 same_account: true 重发。
 */
export async function loginNeteaseAccount(id: number, input: NeteaseLoginInput): Promise<NeteaseLoginResult> {
  if (import.meta.env.DEV && !usesBackendAuth()) return sampleGuarded(() => sampleSlow(() => sampleLogin(id, input)))
  return apiFetch<NeteaseLoginResult>(accountPath(id, 'login'), { method: 'POST', body: input })
}

/**
 * POST /api/netease/accounts/{id}/relogin：用保存的密码马上重新登录（不受自动重新登录冷却期的限制）。
 * 错误：400 netease_no_password（这个账号没有保存密码，没去找网易：界面直接改用邮箱密码登录）；
 * 400 netease_login_failed（网易拒绝，失败原因会记进账号的 last_error）；400 netease_credentials_unreadable（保存的密码解不开）。
 */
export async function reloginNeteaseAccount(id: number): Promise<NeteaseLoginResult> {
  if (import.meta.env.DEV && !usesBackendAuth()) return sampleGuarded(() => sampleSlow(() => sampleRelogin(id)))
  return apiFetch<NeteaseLoginResult>(accountPath(id, 'relogin'), { method: 'POST' })
}

/**
 * POST /api/netease/challenges/{id}：交上安全验证页送来的 validate，接着那次登录。可能登录好，也可能还要再过一道（新的挑战）。
 * 每个挑战只能回答一次（validate 格式不对时不作废）。
 * 错误：400 invalid_input；404 netease_challenge_expired（不存在、过期、不是自己的）；400 netease_login_failed；
 * 409 netease_credentials_changed（等验证期间这个账号的凭据被修改或清除了）。
 */
export async function answerNeteaseChallenge(challengeId: string, validate: string): Promise<NeteaseLoginResult> {
  if (import.meta.env.DEV && !usesBackendAuth()) return sampleGuarded(() => sampleSlow(() => sampleAnswer(challengeId, validate)))
  return apiFetch<NeteaseLoginResult>(`/api/netease/challenges/${encodeURIComponent(challengeId)}`, {
    method: 'POST',
    body: { validate },
  })
}

/**
 * 安全验证页放进 iframe 用的来源：GET /api/netease/challenges/{id}/frame（一整页 HTML，带它自己的内容安全策略，
 * 要放进 sandbox="allow-scripts" 的 iframe）。挑战过期、不存在、不是自己的时那一页是 404 的「安全验证已过期」，
 * 它也用 postMessage 告诉父页面 {source: 'netease-captcha', type: 'expired'}。
 * 示例身份下换成一页本地的示例安全验证（srcdoc），不连网易。
 */
export function challengeFrameSource(challenge: Pick<NeteaseChallenge, 'id' | 'kind'>): { src: string } | { srcDoc: string } {
  if (import.meta.env.DEV && !usesBackendAuth()) return { srcDoc: sampleCaptchaFrame(challenge.kind) }
  return { src: `/api/netease/challenges/${encodeURIComponent(challenge.id)}/frame` }
}

/**
 * PUT /api/netease/accounts/{id}/cookie：导入从浏览器复制的 Cookie。先向网易确认有效，有效才保存（保存的邮箱和密码不动）。
 * 错误：400 bad_cookie（解析不了，detail 说明缺什么）；400 netease_cookie_invalid（无效或已过期，没有保存）；
 * 502 netease_error（连不上网易等，没能确认）；404 not_found；409 netease_identity_mismatch、netease_identity_unverified（同登录：
 * 人确认是同一个网易账号后带 same_account: true 重发）。
 */
export async function importNeteaseCookie(id: number, cookie: string, sameAccount = false): Promise<NeteaseAccount> {
  if (import.meta.env.DEV && !usesBackendAuth()) return sampleGuarded(() => sampleSlow(() => sampleImportCookie(id, cookie, sameAccount)))
  return apiFetch<NeteaseAccount>(accountPath(id, 'cookie'), { method: 'PUT', body: sameAccount ? { cookie, same_account: true } : { cookie } })
}

/** DELETE /api/netease/accounts/{id}/credentials：清除邮箱、密码和会话，状态回到 none；这个账号等安全验证的登录一并作废。 */
export async function clearNeteaseCredentials(id: number): Promise<NeteaseAccount> {
  if (import.meta.env.DEV && !usesBackendAuth()) return sampleGuarded(() => sampleResponse(() => sampleClear(id)))
  return apiFetch<NeteaseAccount>(accountPath(id, 'credentials'), { method: 'DELETE' })
}

/**
 * POST /api/netease/accounts/{id}/check：向网易确认会话是否有效（顺带更新昵称）。结果看返回的 session_state 和 last_error；
 * 失效了、保存了密码、又不在自动重新登录的冷却期内时，会自动重新登录一次。没有凭据的不调网易，原样返回。
 */
export async function checkNeteaseAccount(id: number): Promise<NeteaseAccount> {
  if (import.meta.env.DEV && !usesBackendAuth()) return sampleSlow(() => sampleCheck(id))
  return apiFetch<NeteaseAccount>(accountPath(id, 'check'), { method: 'POST' })
}

// ───────────────────────── 示例身份下的行为（只在开发服务器上）─────────────────────────
/*
 * 文案与 internal/accounts、internal/api 相同；只模拟界面会遇到的几种情况。登录的结果按密码决定：
 *   wrong  → 网易拒绝（账号或密码错误）     risk → 网易拒绝（风控）
 *   direct → 直接登录好                    其余 → 先过一道滑块安全验证
 * 账号 3 有作品、网易身份还没记下、原来的会话（已经清掉了）核对不了：邮箱密码登录、导入 Cookie 不带 same_account 时
 * 回答 409 netease_identity_unverified，带了照常。登录成功（或导入成功）后取数暂停（identity_blocked）解除。
 * 安全验证页上「通过验证」就登录好，「再来一道」换一道点选安全验证，「已过期」演示挑战不在了的那一页。
 * 接口里的组件个数（component_count）按组件的示例数据现数。
 */

/** 示例里网易的回复要等这么久，看得到「正在登录」。 */
const SAMPLE_NETEASE_MS = 1_200
const SAMPLE_CHALLENGE_TTL_SECONDS = 300

async function sampleSlow<T>(produce: () => T): Promise<T> {
  await new Promise((resolve) => setTimeout(resolve, SAMPLE_NETEASE_MS))
  return sampleResponse(produce)
}

function requireManage(): void {
  if (!sampleViewer().permissions.has('settings.netease')) sampleForbidden()
}

/** 要身份确认的操作：先看权限和确认（没确认时马上 403，不「找网易」），再照常做；同真接口一样经过 withReauth。 */
function sampleGuarded<T>(run: () => Promise<T>): Promise<T> {
  return withReauth(async () => {
    requireManage()
    sampleRequireStepUp()
    return run()
  })
}

function badRequest(code: string, detail: string): never {
  throw new ApiError(400, code, detail)
}

/** 库里的账号 → 接口返回的样子：带上这个账号下的组件个数（catalog.ComponentCounts）、没了结的新建的条数（OpenCreateCounts）。 */
function view(account: AccountRecord): NeteaseAccount {
  return { ...account, component_count: COMPONENTS.filter((c) => c.account_id === account.id).length, uncertain_creates_open: sampleOpenCreateCounts()[account.id] ?? 0 }
}

function sampleAccount(id: number): AccountRecord {
  requireManage()
  return accountById(id) ?? sampleNotFound('网易账号')
}

function sampleList(): NeteaseAccount[] {
  requireManage()
  return ACCOUNTS.toSorted((a, b) => a.sort_order - b.sort_order || a.id - b.id).map(view)
}

function hasControl(s: string): boolean {
  return [...s].some((ch) => {
    const code = ch.codePointAt(0) ?? 0
    return code < 0x20 || code === 0x7f
  })
}

function sampleLabel(raw: string, selfId: number | null): string {
  const label = raw.trim()
  const length = [...label].length
  if (length < 1 || length > 32 || hasControl(label)) badRequest('bad_label', '账号名称应为 1–32 个字符，且只能是一行文本')
  if (ACCOUNTS.some((a) => a.id !== selfId && a.label === label)) badRequest('label_exists', '账号名称已存在')
  return label
}

function sampleCreate(input: NeteaseAccountInput): NeteaseAccount {
  requireManage()
  return view(addAccount(sampleLabel(input.label, null), input.sort_order ?? 0))
}

function sampleUpdate(id: number, patch: NeteaseAccountPatch): NeteaseAccount {
  sampleAccount(id)
  const next: NeteaseAccountPatch = {}
  if (patch.label !== undefined) next.label = sampleLabel(patch.label, id)
  if (patch.sort_order !== undefined) next.sort_order = patch.sort_order
  if (patch.is_active !== undefined) next.is_active = patch.is_active
  return view(patchAccount(id, next) ?? sampleNotFound('网易账号'))
}

type SamplePending = {
  accountId: number
  userId: number
  origin: 'login' | 'relogin'
  email: string
  savePassword: boolean
  expiresAt: number
}

const pendingChallenges = new Map<string, SamplePending>()
let nextChallenge = 1

function sampleChallenge(kind: CaptchaKind, pending: Omit<SamplePending, 'expiresAt'>): NeteaseLoginResult {
  // 示例数据的时刻是固定的，挑战的过期时间按真实时间算，倒计时才对得上
  const now = Math.floor(Date.now() / 1000)
  const expiresAt = now + SAMPLE_CHALLENGE_TTL_SECONDS
  // 每人同时只有一个挑战：发起新的就作废原来的
  for (const [id, p] of pendingChallenges) if (p.userId === pending.userId) pendingChallenges.delete(id)
  const id = `SAMPLE${String(nextChallenge++).padStart(20, '0')}`
  pendingChallenges.set(id, { ...pending, expiresAt })
  const challenge: NeteaseChallenge = {
    id,
    kind,
    captcha_id: '0123456789abcdef0123456789abcdef',
    expires_at: expiresAt,
    expires_in: SAMPLE_CHALLENGE_TTL_SECONDS,
  }
  return { result: 'captcha_required', challenge }
}

/** 这个账号已有作品、网易身份还没记下、原来的会话核对不了（示例里是账号 3）：换凭据要人确认是同一个网易账号。 */
const IDENTITY_UNVERIFIED = new Set([3])

function requireSameAccount(id: number, sameAccount: boolean | undefined): void {
  if (IDENTITY_UNVERIFIED.has(id) && !sameAccount) {
    throw new ApiError(409, 'netease_identity_unverified', '这个账号已有作品，未记录网易身份，原来的会话无法核对网易身份，未保存')
  }
}

function loggedIn(id: number, patch: Partial<AccountRecord>): NeteaseLoginResult {
  const now = nowSeconds()
  const account = patchAccount(id, {
    ...patch,
    identity_blocked: false,
    session_state: 'ok',
    last_login_at: now,
    last_ok_at: now,
    last_error: '',
    last_error_code: '',
    last_error_at: null,
  })
  return { result: 'logged_in', account: view(account ?? sampleNotFound('网易账号')) }
}

function sampleLogin(id: number, input: NeteaseLoginInput): NeteaseLoginResult {
  const account = sampleAccount(id)
  const email = input.email.trim()
  if ([...email].length < 3 || [...email].length > 100) badRequest('invalid_input', '邮箱应为 3–100 个字符')
  if (hasControl(email)) badRequest('invalid_input', '邮箱只能是一行文本')
  if (input.password === '') badRequest('invalid_input', '密码为空')
  if ([...input.password].length > 128) badRequest('invalid_input', '密码不能超过 128 个字符')
  if (input.password === 'wrong') badRequest('netease_login_failed', '网易账号或密码错误')
  if (input.password === 'risk') badRequest('netease_login_failed', '网易账号存在安全风险')
  requireSameAccount(id, input.same_account)
  const done = { email_masked: maskEmail(email), has_password: input.save_password, nickname: account.nickname || '网易开发者' }
  if (input.password === 'direct') return loggedIn(id, done)
  return sampleChallenge('slide', {
    accountId: id,
    userId: samplePrincipal().user.id,
    origin: 'login',
    email,
    savePassword: input.save_password,
  })
}

/** 没保存密码时不去找网易，单独一个代号（internal/accounts 的 errNoPassword）。 */
function sampleRelogin(id: number): NeteaseLoginResult {
  const account = sampleAccount(id)
  if (!account.has_password || account.email_masked === '') {
    badRequest('netease_no_password', '未保存密码')
  }
  return sampleChallenge('slide', {
    accountId: id,
    userId: samplePrincipal().user.id,
    origin: 'relogin',
    email: '',
    savePassword: account.has_password,
  })
}

function challengeExpired(): never {
  throw new ApiError(404, 'netease_challenge_expired', '安全验证已过期')
}

function sampleAnswer(challengeId: string, validate: string): NeteaseLoginResult {
  requireManage()
  if (validate.trim() === '') badRequest('invalid_input', '未完成安全验证')
  const pending = pendingChallenges.get(challengeId)
  if (!pending || pending.userId !== samplePrincipal().user.id) return challengeExpired()
  pendingChallenges.delete(challengeId)
  if (pending.expiresAt <= Math.floor(Date.now() / 1000)) return challengeExpired()
  if (validate === 'sample-again') {
    return sampleChallenge('click', {
      accountId: pending.accountId,
      userId: pending.userId,
      origin: pending.origin,
      email: pending.email,
      savePassword: pending.savePassword,
    })
  }
  if (pending.origin === 'relogin') return loggedIn(pending.accountId, {})
  const account = accountById(pending.accountId)
  return loggedIn(pending.accountId, {
    email_masked: maskEmail(pending.email),
    has_password: pending.savePassword,
    nickname: account?.nickname || '网易开发者',
  })
}

function sampleImportCookie(id: number, cookie: string, sameAccount: boolean): NeteaseAccount {
  const account = sampleAccount(id)
  if (cookie.trim() === '' || !cookie.includes('NTES_SESS')) badRequest('bad_cookie', 'Cookie 里没有 NTES_SESS')
  requireSameAccount(id, sameAccount)
  if (cookie.includes('expired')) badRequest('netease_cookie_invalid', 'Cookie 无效，未保存')
  const now = nowSeconds()
  const next = patchAccount(id, {
    identity_blocked: false,
    session_state: 'ok',
    nickname: account.nickname || '网易开发者',
    last_login_at: now,
    last_ok_at: now,
    last_error: '',
    last_error_code: '',
    last_error_at: null,
  })
  return view(next ?? sampleNotFound('网易账号'))
}

function sampleClear(id: number): NeteaseAccount {
  sampleAccount(id)
  for (const [challengeId, p] of pendingChallenges) if (p.accountId === id) pendingChallenges.delete(challengeId)
  const next = patchAccount(id, {
    email_masked: '',
    has_password: false,
    session_state: 'none',
    last_error: '',
    last_error_code: '',
    last_error_at: null,
  })
  return view(next ?? sampleNotFound('网易账号'))
}

function sampleCheck(id: number): NeteaseAccount {
  const account = sampleAccount(id)
  if (account.session_state === 'none') return view(account)
  if (account.session_state === 'expired') return view(account) // 示例：保存的密码也要过安全验证，自动重新登录不了
  const now = nowSeconds()
  return view(patchAccount(id, { session_state: 'ok', last_ok_at: now, last_error: '', last_error_code: '', last_error_at: null }) ?? account)
}
