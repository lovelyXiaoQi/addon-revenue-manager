import { ApiError, apiFetch, setCsrfToken, setSessionUser, withReauth } from '@/api/http'
import { devIdentity, rememberPrincipal, samplePrincipal, sampleRequireStepUp, sampleResponse, sampleViewer, usesBackendAuth } from '@/api/sample'
import { appendAudit } from '@/fixtures/admin'
import { TokenRejection, checkCreate, createSampleToken, revokeAllSampleTokens, revokeSampleToken, sampleTokens } from '@/fixtures/tokens'
import { SAMPLE_QQ_BINDINGS, SAMPLE_SESSIONS, markSampleReauth, sampleRecoveryCodes, sampleTotpSetup, type SampleIdentity } from '@/fixtures/auth'
import type {
  AccessToken,
  ChangePasswordInput,
  CreatedToken,
  Principal,
  QqBindCode,
  QqBinding,
  ReauthResult,
  RecoveryCodes,
  SecondFactorInput,
  SessionView,
  TotpEnabled,
  TotpSetup,
  TotpSetupInput,
  TokenCreateInput,
  TokenScope,
} from '@/types/auth'

/*
 * 认证与本人：每个函数对应 internal/api/routes_auth.go 里的一个接口，错误代号和文案见 internal/iam 各方法的注释。
 *
 * 这一组已经接上真接口。开发服务器上选了示例身份时（见 api/sample.ts）改用示例数据，
 * 那些分支都写成 `if (import.meta.env.DEV && …)`：生产构建里条件是常量 false，整段连同示例数据被删掉。
 *
 * 密码、动态验证码、恢复码、双因素身份认证密钥只经过这里的请求体和返回值，不写日志、不进存储。
 *
 * 再输一次密码的操作（改密码、双因素身份认证的开始设置、确认、停用，重新生成恢复码，身份确认）按账号单独计数，密码和
 * 动态验证码（恢复码）各算各的，输错多了 429 too_many_attempts（说明里写着要等多久）；这个计数和登录的互不相干：
 * 门外有人撞密码不影响已登录的人做这些事。同一个账号同时在算的密码太多时 503 busy（这次没有核对、不算失败）。
 * 带动态验证码的（改密码、更换身份验证器、停用、重新生成恢复码、身份确认）交的是刚用过的那一组时 400 totp_code_reused
 * 「此动态验证码已使用过」：不算失败，要等下一组。
 */

type Options = { signal?: AbortSignal }

/**
 * 拿到新的当前用户（读 /me、改完密码、绑定了双因素身份认证）：换上它的 CSRF 令牌，记下现在以哪个账号发请求
 * （自动重发之前核对用，见 api/http.ts），示例数据也按它过滤。
 */
function applyPrincipal(me: Principal): Principal {
  setCsrfToken(me.csrf_token)
  setSessionUser(me.user.id)
  rememberPrincipal(me)
  return me
}

/** GET /api/auth/me：当前账号、生效权限、CSRF 令牌、新密码的规则。还没改初始密码、还没设置双因素身份认证的受限会话也能取。 */
export async function fetchMe(options: Options = {}): Promise<Principal> {
  if (import.meta.env.DEV && !usesBackendAuth()) {
    const me = await sampleResponse(() => samplePrincipal())
    setCsrfToken(me.csrf_token)
    setSessionUser(me.user.id)
    return me
  }
  return applyPrincipal(await apiFetch<Principal>('/api/auth/me', { signal: options.signal }))
}

/**
 * POST /api/auth/logout：结束当前会话，服务端清掉会话 Cookie。会话已经失效（或根本没带）时服务端照样回答成功，
 * 所以这里不用为 401 另做处理（真遇上了，http.ts 照常去登录页，结果一样）。
 */
export async function logout(): Promise<void> {
  if (import.meta.env.DEV && !usesBackendAuth()) {
    await sampleResponse(() => undefined)
    return
  }
  await apiFetch<unknown>('/api/auth/logout', { method: 'POST' })
}

/**
 * POST /api/auth/password：修改自己的密码（受限会话也能用）。启用了双因素身份认证的账号要带 code（动态验证码或恢复码）。
 * 成功后这个账号的全部会话失效，服务端换上新的会话 Cookie；返回的当前用户里 csrf_token 也是新的，这里立即换上，
 * 之后的写请求才不会被拒。新会话没有确认过身份。
 *
 * 错误：400 invalid_input；400 weak_password（与当前密码相同，或不满足 password_policy，说明可以直接给人看）；
 * 400 second_factor_required（启用了双因素身份认证、没带 code）；429 too_many_attempts；503 busy；
 * 400 invalid_password「登录密码不正确」；400 invalid_totp、invalid_recovery_code。
 */
export async function changePassword(input: ChangePasswordInput): Promise<Principal> {
  if (import.meta.env.DEV && !usesBackendAuth()) return applyPrincipal(await sampleResponse(() => sampleChangePassword(input)))
  return applyPrincipal(await apiFetch<Principal>('/api/auth/password', { method: 'POST', body: input }))
}

/**
 * POST /api/auth/totp/setup：开始设置（或更换身份验证器）双因素身份认证，先校验当前密码；已经启用了的（更换身份验证器）还要带动态验证码
 * 或一个恢复码。返回的密钥在确认之前不生效，只能在这个登录里、expires_at（10 分钟）之前确认。
 * 错误：403 password_change_required；400 invalid_input；400 second_factor_required（更换身份验证器没带动态验证码）；
 * 429 too_many_attempts；400 invalid_password、invalid_totp、invalid_recovery_code（都计失败）。
 */
export async function startTotpSetup(input: TotpSetupInput): Promise<TotpSetup> {
  if (import.meta.env.DEV && !usesBackendAuth()) return sampleResponse(() => sampleStartTotp(input))
  return apiFetch<TotpSetup>('/api/auth/totp/setup', { method: 'POST', body: input })
}

/**
 * POST /api/auth/totp/enable：用新密钥的动态验证码确认设置。返回 10 个恢复码（只有这一次）和换发会话之后的当前用户：
 * 服务端作废了这个账号的全部会话（包括当前这个），给这个浏览器换上了新的会话 Cookie，所以这里马上换上新的 CSRF 令牌，
 * 之后的写请求不会先失败一次。
 * 错误：403 password_change_required；400 invalid_input；400 totp_not_started「请先生成二维码」（没有待确认的密钥、
 * 已经过了 10 分钟，或者不是在发起它的那个登录里确认）；429 too_many_attempts；400 invalid_totp（计失败）。
 */
export async function enableTotp(code: string): Promise<TotpEnabled> {
  const result =
    import.meta.env.DEV && !usesBackendAuth()
      ? await sampleResponse(() => sampleEnableTotp(code))
      : await apiFetch<TotpEnabled>('/api/auth/totp/enable', { method: 'POST', body: { code } })
  applyPrincipal(result.me)
  return result
}

/**
 * POST /api/auth/totp/disable：关闭自己的双因素身份认证（密码 + 动态验证码或恢复码）。
 * 错误：400 totp_mandatory「管理账号不能停用双因素身份认证」；400 totp_not_enabled；429 too_many_attempts；
 * 400 invalid_password；400 invalid_totp、invalid_recovery_code。
 */
export async function disableTotp(input: SecondFactorInput): Promise<void> {
  if (import.meta.env.DEV && !usesBackendAuth()) {
    await sampleResponse(() => sampleDisableTotp(input))
    return
  }
  await apiFetch<unknown>('/api/auth/totp/disable', { method: 'POST', body: input })
}

/**
 * POST /api/auth/totp/recovery-codes：作废全部旧恢复码、发一组新的（密码 + 动态验证码或恢复码）。
 * 错误：400 totp_not_enabled；429 too_many_attempts；400 invalid_password；400 invalid_totp、invalid_recovery_code。
 */
export async function regenerateRecoveryCodes(input: SecondFactorInput): Promise<RecoveryCodes> {
  if (import.meta.env.DEV && !usesBackendAuth()) return sampleResponse(() => sampleRegenerate(input))
  return apiFetch<RecoveryCodes>('/api/auth/totp/recovery-codes', { method: 'POST', body: input })
}

/**
 * POST /api/auth/reauth：身份确认（密码 + 动态验证码或恢复码）。成功时服务端换发会话（新的会话 Cookie，旧令牌当场作废），
 * 回复里是新会话的 CSRF 令牌：这里马上换上，之后自动重发的原请求才不会被拒。新会话在 reauth_until 之前可以做高危的管理操作
 * （确认后 10 分钟、且不晚于会话的绝对过期时间，以回复为准，不顺延；登录不算）。由外壳的身份确认弹窗在收到
 * 403 reauth_required 时调用（api/http.ts），确认后原请求自动重发。
 * 错误：400 invalid_input；400 totp_not_enabled「尚未启用双因素身份认证」；400 second_factor_required；
 * 429 too_many_attempts；503 busy；400 invalid_password；400 invalid_totp、invalid_recovery_code（都计失败）；
 * 400 totp_code_reused「此动态验证码已使用过」（刚用过的那一组，不计失败）。
 */
export async function confirmIdentity(input: SecondFactorInput): Promise<ReauthResult> {
  const result =
    import.meta.env.DEV && !usesBackendAuth()
      ? await sampleResponse(() => sampleReauth(input))
      : await apiFetch<ReauthResult>('/api/auth/reauth', { method: 'POST', body: input })
  setCsrfToken(result.csrf_token)
  return result
}

/** GET /api/auth/sessions：自己还有效的会话（带什么时候失效），最近活动的在前。 */
export async function fetchSessions(options: Options = {}): Promise<SessionView[]> {
  if (import.meta.env.DEV && !usesBackendAuth()) return sampleResponse(() => SAMPLE_SESSIONS[sampleIdentity()])
  return apiFetch<SessionView[]>('/api/auth/sessions', { signal: options.signal })
}

/** POST /api/auth/sessions/revoke-others：退出其他地方的登录，保留当前会话。 */
export async function revokeOtherSessions(): Promise<void> {
  if (import.meta.env.DEV && !usesBackendAuth()) {
    await sampleResponse(() => {
      const id = sampleIdentity()
      SAMPLE_SESSIONS[id] = SAMPLE_SESSIONS[id].filter((s) => s.current)
    })
    return
  }
  await apiFetch<unknown>('/api/auth/sessions/revoke-others', { method: 'POST' })
}

/**
 * DELETE /api/auth/sessions/{id}：退出自己的某一个会话。是当前会话时服务端同时清掉会话 Cookie，
 * 调用方接着去登录页。不是自己的会话一律 404「会话不存在」。
 */
export async function revokeSession(id: number): Promise<void> {
  if (import.meta.env.DEV && !usesBackendAuth()) {
    await sampleResponse(() => {
      const identity = sampleIdentity()
      const before = SAMPLE_SESSIONS[identity]
      if (!before.some((s) => s.id === id)) throw new ApiError(404, 'not_found', '会话不存在')
      SAMPLE_SESSIONS[identity] = before.filter((s) => s.id !== id)
    })
    return
  }
  await apiFetch<unknown>(`/api/auth/sessions/${id}`, { method: 'DELETE' })
}

// ───────────────────────── 访问令牌（internal/api/routes_tokens.go）─────────────────────────
// 都只接网页的会话（令牌打过来 403 token_not_allowed）。明文只在新建的回复里出现一次：调用方只放在对话框的状态里，
// 不进查询缓存、不写日志、不上报。

/** GET /api/auth/tokens：本人的访问令牌，能用的在前，其余按新到旧，最多 100 个。 */
export async function fetchTokens(options: Options = {}): Promise<AccessToken[]> {
  if (import.meta.env.DEV && !usesBackendAuth()) return sampleResponse(() => sampleTokens(samplePrincipal().user.username))
  return apiFetch<AccessToken[]>('/api/auth/tokens', { signal: options.signal })
}

/**
 * POST /api/auth/tokens {name, scopes, expires_in_days?}：新建。先回答不用身份确认的：400 bad_token_name、bad_scopes、bad_expiry，
 * 403 forbidden（本人够不着的范围），409 token_limit（能用的已有 5 个），400 totp_not_enabled；都没有才要身份确认（403 reauth_required）。
 */
export async function createToken(input: TokenCreateInput): Promise<CreatedToken> {
  if (import.meta.env.DEV && !usesBackendAuth()) return withReauth(() => sampleResponse(() => sampleCreateToken(input)))
  return apiFetch<CreatedToken>('/api/auth/tokens', { method: 'POST', body: input })
}

/** POST /api/auth/tokens/{id}/revoke：吊销本人的一个（已经吊销的原样回答）。别人的、不存在的 404。 */
export async function revokeToken(id: number): Promise<AccessToken> {
  if (import.meta.env.DEV && !usesBackendAuth()) return sampleResponse(() => sampleRevokeToken(id))
  return apiFetch<AccessToken>(`/api/auth/tokens/${encodeURIComponent(String(id))}/revoke`, { method: 'POST' })
}

// ───────────────────────── QQ 绑定（internal/api/routes_qq.go）─────────────────────────
// 都要完整会话、只操作本人（还没改初始密码、还没设置双因素身份认证的受限会话是 403 password_change_required /
// totp_setup_required）；写操作带 CSRF 令牌，不要身份确认。生成得太勤是 429 rate_limited。

/** GET /api/auth/qq-bindings：本人的 QQ 绑定，按绑定时间排。 */
export async function fetchQqBindings(options: Options = {}): Promise<QqBinding[]> {
  if (import.meta.env.DEV && !usesBackendAuth()) return sampleResponse(() => sampleQqBindings())
  return apiFetch<QqBinding[]>('/api/auth/qq-bindings', { signal: options.signal })
}

/**
 * POST /api/auth/qq-bindings/code（不带请求体）：生成一个 8 位数字的一次性绑定码，5 分钟有效；明文只在这一次回复里，
 * 调用方只放在组件状态里，不进查询缓存、不写日志。再生成一次，上一个立即作废。
 */
export async function createQqBindCode(): Promise<QqBindCode> {
  if (import.meta.env.DEV && !usesBackendAuth()) return sampleResponse(() => sampleQqBindCode())
  return apiFetch<QqBindCode>('/api/auth/qq-bindings/code', { method: 'POST' })
}

/** DELETE /api/auth/qq-bindings/{id}：解除本人的一条绑定。不是自己的、不存在的：404 not_found。 */
export async function deleteQqBinding(id: number): Promise<void> {
  if (import.meta.env.DEV && !usesBackendAuth()) {
    await sampleResponse(() => {
      const identity = sampleIdentity()
      const before = SAMPLE_QQ_BINDINGS[identity]
      if (!before.some((b) => b.id === id)) throw new ApiError(404, 'not_found', 'QQ 绑定不存在')
      SAMPLE_QQ_BINDINGS[identity] = before.filter((b) => b.id !== id)
    })
    return
  }
  await apiFetch<unknown>(`/api/auth/qq-bindings/${encodeURIComponent(String(id))}`, { method: 'DELETE' })
}

// ───────────────────────── 示例身份下的行为（只在开发服务器上）─────────────────────────
// 文案与 internal/iam 相同；只模拟界面会遇到的几种情况，不校验真实的密码和动态验证码：
//   密码 wrong → 登录密码不正确；动态验证码 000000 → 动态验证码不正确，111111 → 此动态验证码已使用过；
//   恢复码 zzzzz-zzzzz → 恢复码不正确；
//   其余格式对的都当作对的。待确认的密钥按真实时间 10 分钟过期。

function sampleIdentity(): SampleIdentity {
  const identity = devIdentity()
  if (identity === 'backend') throw new ApiError(500, 'internal', '示例身份已停用')
  return identity
}

function badRequest(code: string, detail: string): never {
  throw new ApiError(400, code, detail)
}

/** 待确认的密钥的有效期（与 iam.TOTPPendingTTL 相同）。 */
const SAMPLE_PENDING_SECONDS = 10 * 60

/** 示例身份下正在绑定（已生成二维码、还没确认）：截止时刻（真实时间，Unix 秒）；没有时为 null。 */
let samplePendingUntil: number | null = null

const realNow = () => Math.floor(Date.now() / 1000)

function samplePassword(password: string): void {
  if (password === '') badRequest('invalid_input', '请输入密码')
  if (password === 'wrong') badRequest('invalid_password', '登录密码不正确')
}

/** 示例的第二因素：000000 和 zzzzz-zzzzz 不对，111111 算刚用过的那一组，其余格式对的都算对。 */
function sampleSecondFactor(code: string): void {
  if (/^\d{6}$/.test(code)) {
    if (code === '000000') badRequest('invalid_totp', '动态验证码不正确')
    if (code === '111111') badRequest('totp_code_reused', '此动态验证码已使用过')
    return
  }
  if (/^[a-z0-9]{5}-?[a-z0-9]{5}$/.test(code) && code.replace('-', '') !== 'zzzzzzzzzz') return
  badRequest('invalid_recovery_code', '恢复码不正确或已使用')
}

/** 顺序同 iam.ChangePassword：先看新密码（不做任何验证），再看第二因素带没带，再验当前密码、动态验证码。 */
function sampleChangePassword(input: ChangePasswordInput): Principal {
  if (input.current_password === '') badRequest('invalid_input', '请输入当前密码')
  if (input.new_password === '') badRequest('invalid_input', '请输入新密码')
  if (input.new_password === input.current_password) badRequest('weak_password', '新密码不能与当前密码相同')
  const principal = samplePrincipal()
  if ([...input.new_password].length < principal.password_policy.min_length) {
    badRequest('weak_password', `密码至少 ${principal.password_policy.min_length} 位`)
  }
  const code = input.code ?? ''
  if (principal.user.totp_enabled && code === '') badRequest('second_factor_required', '请输入动态验证码或恢复码')
  samplePassword(input.current_password)
  if (principal.user.totp_enabled) sampleSecondFactor(code)
  principal.user.must_change_password = false
  const identity = sampleIdentity()
  SAMPLE_SESSIONS[identity] = SAMPLE_SESSIONS[identity].filter((s) => s.current)
  // 改密码时一并吊销本人全部的访问令牌
  revokeAllSampleTokens(principal.user.username, 'password_changed')
  return principal
}

function sampleStartTotp(input: TotpSetupInput): TotpSetup {
  const { user } = samplePrincipal()
  if (user.must_change_password) throw new ApiError(403, 'password_change_required', '请先修改初始密码')
  if (input.password === '') badRequest('invalid_input', '请输入密码')
  if (user.totp_enabled && !input.code) {
    badRequest('second_factor_required', '请输入动态验证码或恢复码')
  }
  samplePassword(input.password)
  if (user.totp_enabled && input.code) sampleSecondFactor(input.code)
  samplePendingUntil = realNow() + SAMPLE_PENDING_SECONDS
  return sampleTotpSetup(user.username, samplePendingUntil)
}

function sampleEnableTotp(code: string): TotpEnabled {
  // 说明同 internal/iam：没生成过、过期了各说各的（示例里没有「在别的会话里生成的」这种）
  if (samplePendingUntil === null) badRequest('totp_not_started', '请先生成二维码')
  if (samplePendingUntil <= realNow()) {
    samplePendingUntil = null
    badRequest('totp_not_started', '二维码已过期，请重新生成')
  }
  if (!/^\d{6}$/.test(code) || code === '000000') badRequest('invalid_totp', '动态验证码不正确')
  samplePendingUntil = null
  const me = samplePrincipal()
  me.user.totp_enabled = true
  const identity = sampleIdentity()
  SAMPLE_SESSIONS[identity] = SAMPLE_SESSIONS[identity].filter((s) => s.current)
  return { recovery_codes: sampleRecoveryCodes(), me }
}

function sampleDisableTotp(input: SecondFactorInput): void {
  const { user } = samplePrincipal()
  if (user.totp_required) badRequest('totp_mandatory', '此账号必须启用双因素身份认证')
  if (!user.totp_enabled) badRequest('totp_not_enabled', '尚未启用双因素身份认证')
  samplePassword(input.password)
  sampleSecondFactor(input.code)
  user.totp_enabled = false
  // 停用双因素身份认证时一并吊销本人全部的访问令牌（个数记进同一条审计）
  revokeAllSampleTokens(user.username, 'totp_disabled')
}

/**
 * 本人此刻够得着的范围（iam 的 tokenScopes）：准备和提交上传要 uploads.submit，查看提交要 uploads.submit 或 uploads.view.own，查询流水要
 * income.view.own 或 income.view.all。
 */
function reachableScopes(): TokenScope[] {
  const { permissions } = sampleViewer()
  const out: TokenScope[] = permissions.has('uploads.submit') ? ['uploads.read', 'uploads.write'] : permissions.scope('uploads.view') === 'none' ? [] : ['uploads.read']
  if (permissions.scope('income.view') !== 'none') out.push('income.read')
  return out
}

function tokenRethrow<T>(run: () => T): T {
  try {
    return run()
  } catch (error) {
    if (error instanceof TokenRejection) throw new ApiError(error.status, error.code, error.message)
    throw error
  }
}

function sampleCreateToken(input: TokenCreateInput): CreatedToken {
  const { user } = samplePrincipal()
  const checked = tokenRethrow(() => checkCreate(user.username, input, reachableScopes(), user.totp_enabled))
  sampleRequireStepUp()
  const created = createSampleToken(user.username, checked)
  const t = created.token
  appendAudit({
    user_id: user.id,
    username: user.username,
    action: 'auth.token_created',
    target: String(t.id),
    detail: JSON.stringify({ name: t.name, prefix: t.prefix, scopes: t.scopes, expires_at: t.expires_at }),
    ip: '10.8.0.12',
  })
  return created
}

function sampleRevokeToken(id: number): AccessToken {
  const { user } = samplePrincipal()
  const before = sampleTokens(user.username).find((t) => t.id === id)
  if (!before) throw new ApiError(404, 'not_found', '访问令牌不存在')
  const t = revokeSampleToken(user.username, id, 'self') ?? before
  if (before.status !== 'revoked') {
    appendAudit({ user_id: user.id, username: user.username, action: 'auth.token_revoked', target: String(id), detail: JSON.stringify({ name: t.name, prefix: t.prefix }), ip: '10.8.0.12' })
  }
  return t
}

/** 顺序同 iam.StepUp：密码为空、没启用双因素身份认证、没带动态验证码，再验密码和动态验证码。 */
function sampleReauth(input: SecondFactorInput): ReauthResult {
  const { user } = samplePrincipal()
  if (input.password === '') badRequest('invalid_input', '请输入密码')
  if (!user.totp_enabled) badRequest('totp_not_enabled', '尚未启用双因素身份认证')
  if (input.code === '') badRequest('second_factor_required', '请输入动态验证码或恢复码')
  samplePassword(input.password)
  sampleSecondFactor(input.code)
  return { reauth_until: markSampleReauth(realNow()), csrf_token: samplePrincipal().csrf_token }
}

function sampleRegenerate(input: SecondFactorInput): RecoveryCodes {
  if (!samplePrincipal().user.totp_enabled) badRequest('totp_not_enabled', '尚未启用双因素身份认证')
  samplePassword(input.password)
  sampleSecondFactor(input.code)
  return { recovery_codes: sampleRecoveryCodes() }
}

/** 绑定码的有效期（与 qqcmd 的码相同）。 */
const SAMPLE_QQ_CODE_SECONDS = 5 * 60
/** 示例里生成码之后过这么久，当作有人在群里发了「绑定 <码>」（按真实时间）。 */
const SAMPLE_QQ_BIND_AFTER_MS = 15_000

/** 示例身份下刚生成、还没用掉的绑定码：生成的时刻（毫秒）和截止时刻（Unix 秒）；没有时为 null。 */
let sampleQqCode: { identity: SampleIdentity; at: number; until: number } | null = null

/** 本人的 QQ 绑定。生成码 15 秒后（码还没过期）示例当作绑上了一个群里的 QQ，用来看轮询和收起码。 */
function sampleQqBindings(): QqBinding[] {
  const identity = sampleIdentity()
  const pending = sampleQqCode
  if (pending && pending.identity === identity && Date.now() - pending.at >= SAMPLE_QQ_BIND_AFTER_MS) {
    sampleQqCode = null
    if (realNow() < pending.until) {
      const list = SAMPLE_QQ_BINDINGS[identity]
      const id = Math.max(10, ...list.map((b) => b.id)) + 1
      SAMPLE_QQ_BINDINGS[identity] = [...list, { id, scene: 'group', nickname: '示例群昵称', created_at: realNow() }]
    }
  }
  return SAMPLE_QQ_BINDINGS[identity]
}

/** 一个 8 位数字的码，5 分钟后作废；再生成一次，上一个作废。 */
function sampleQqBindCode(): QqBindCode {
  const identity = sampleIdentity()
  const until = realNow() + SAMPLE_QQ_CODE_SECONDS
  sampleQqCode = { identity, at: Date.now(), until }
  const code = String(Math.floor(Math.random() * 100_000_000)).padStart(8, '0')
  return { code, expires_at: until, expires_in: SAMPLE_QQ_CODE_SECONDS }
}
