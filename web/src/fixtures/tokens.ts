import type { AccessToken, TokenCreateInput, TokenRevokeReason, TokenScope } from '@/types/auth'

import { NOW } from './now.ts'

/*
 * 个人访问令牌的示例数据（internal/iam/tokens.go），按用户名放在内存里、可以改（刷新页面复原）。只在开发服务器的示例身份下用。
 * 明文只在新建时编一串明显的假值（不是真的令牌格式），不存在任何地方。
 *
 * - admin：4 个有效（用过的、没用过的、快到期的；其中一个上传和查询流水都有），过期的、本人吊销的、改密码吊销的各一个；再建一个
 *   就满 5 个；
 * - jia（没启用双因素身份认证）：停用双因素身份认证时吊销的一个、过期的一个，没有有效的；
 * - ding（没有上传权限，看得到全部流水）：一个查询流水的，一个还没过期、但声明的「准备和提交上传」此刻够不着的（权限被撤了），和
 *   管理员吊销、强制退出、重置密码、重置双因素身份认证、账号停用吊销的各一个。
 * 写成函数（不在模块顶层调用）：生产构建里没人用，整个模块连同数据被删掉。
 */

const DAY = 86_400
const MINUTE = 60

/** 每人同时最多几个有效的（iam.MaxActiveTokens）。 */
const MAX_ACTIVE = 5
const LIFETIMES = [7, 30, 90] as const
const MAX_NAME = 60

type Seed = {
  id: number
  name: string
  /** 随机部分的前 8 位（编的）。 */
  shown: string
  scopes: TokenScope[]
  /** 本人此刻还够得着的（权限被撤了的不在里面）。 */
  reach?: TokenScope[]
  createdDaysAgo: number
  days: (typeof LIFETIMES)[number]
  usedMinutesAgo?: number
  ip?: string
  revoked?: { reason: TokenRevokeReason; daysAgo: number }
}

/** 全部范围，先后同 iam 的 tokenScopes。 */
const SCOPES: readonly TokenScope[] = ['uploads.read', 'uploads.write', 'income.read']

/** 声明的范围连同被包含的（准备和提交上传含查看提交），先后同 SCOPES。 */
function withImplied(scopes: readonly TokenScope[]): TokenScope[] {
  return SCOPES.filter((s) => scopes.includes(s) || (s === 'uploads.read' && scopes.includes('uploads.write')))
}

/** 规整声明的范围（同 normalizeScopes）：被别的包含的去掉（写了 read 和 write 只存 uploads.write），先后同 SCOPES。 */
function normalizeScopes(scopes: readonly TokenScope[]): TokenScope[] {
  return SCOPES.filter((s) => scopes.includes(s) && !(s === 'uploads.read' && scopes.includes('uploads.write')))
}

/** 每个范围要本人有的权限（有其中之一即可；同 tokenScopes 的 Needs）。 */
const NEEDS: Readonly<Record<TokenScope, readonly string[]>> = {
  'uploads.read': ['uploads.submit', 'uploads.view.own'],
  'uploads.write': ['uploads.submit'],
  'income.read': ['income.view.own', 'income.view.all'],
}

function tokenOf(s: Seed): AccessToken {
  const created = NOW - s.createdDaysAgo * DAY
  const expires = created + s.days * DAY
  const revokedAt = s.revoked ? NOW - s.revoked.daysAgo * DAY : null
  const status = revokedAt !== null ? 'revoked' : expires <= NOW ? 'expired' : 'active'
  const reach = s.reach ?? withImplied(s.scopes)
  return {
    id: s.id,
    name: s.name,
    prefix: `arris_pat_${s.shown}`,
    scopes: s.scopes,
    effective_scopes: status === 'active' ? withImplied(s.scopes).filter((x) => reach.includes(x)) : [],
    created_at: created,
    expires_at: expires,
    last_used_at: s.usedMinutesAgo === undefined ? null : NOW - s.usedMinutesAgo * MINUTE,
    last_used_ip: s.usedMinutesAgo === undefined ? null : (s.ip ?? '10.8.0.12'),
    revoked_at: revokedAt,
    revoke_reason: s.revoked?.reason ?? null,
    status,
  }
}

const seeds = (): Record<string, Seed[]> => ({
  admin: [
    { id: 101, name: 'AI 助手 · 工作站', shown: 'Hq7Lw2Ze', scopes: ['uploads.write'], createdDaysAgo: 12, days: 30, usedMinutesAgo: 14, ip: '10.8.0.12' },
    { id: 104, name: '笔记本', shown: 'Tn4Vc8Pa', scopes: ['uploads.write'], createdDaysAgo: 5, days: 7, usedMinutesAgo: 26 * 60, ip: '10.8.0.57' },
    { id: 106, name: '查看进度', shown: 'Rb2Kd6Uy', scopes: ['uploads.read'], createdDaysAgo: 2, days: 90 },
    { id: 107, name: '素材机', shown: 'Mx9Fs3Gj', scopes: ['uploads.write', 'income.read'], createdDaysAgo: 1, days: 30, usedMinutesAgo: 3 * 60, ip: '10.8.0.88' },
    { id: 102, name: '旧的上传脚本', shown: 'Wc5Nb1Qe', scopes: ['uploads.write'], createdDaysAgo: 40, days: 30, usedMinutesAgo: 13 * 24 * 60 },
    { id: 103, name: '试用', shown: 'Pz8Ht4Dk', scopes: ['uploads.read'], createdDaysAgo: 20, days: 30, revoked: { reason: 'self', daysAgo: 18 } },
    { id: 105, name: '家里的电脑', shown: 'Ja3Ye7Vm', scopes: ['uploads.write'], createdDaysAgo: 9, days: 90, usedMinutesAgo: 8 * 24 * 60, revoked: { reason: 'password_changed', daysAgo: 7 } },
  ],
  jia: [
    { id: 201, name: '家里的电脑', shown: 'Ku6Rd2Wn', scopes: ['uploads.write'], createdDaysAgo: 6, days: 30, usedMinutesAgo: 5 * 24 * 60, ip: '10.8.0.44', revoked: { reason: 'totp_disabled', daysAgo: 4 } },
    { id: 202, name: '试用', shown: 'Ev1Sq9Lb', scopes: ['uploads.read'], createdDaysAgo: 30, days: 7 },
  ],
  ding: [
    // 查询流水（看得到全部流水）
    { id: 307, name: '流水日报', shown: 'Hv6Tr2Mb', scopes: ['income.read'], createdDaysAgo: 4, days: 30, usedMinutesAgo: 40, ip: '10.8.0.66' },
    // 建的时候有上传权限，后来角色改了：声明的「准备和提交上传」此刻够不着
    { id: 301, name: 'AI 上传', shown: 'Gf5Cx8Ts', scopes: ['uploads.write'], reach: [], createdDaysAgo: 8, days: 30, usedMinutesAgo: 2 * 24 * 60, ip: '10.8.0.71' },
    { id: 302, name: '旧笔记本', shown: 'Ld2Pw6Hr', scopes: ['uploads.write'], createdDaysAgo: 25, days: 90, revoked: { reason: 'admin', daysAgo: 3 } },
    { id: 303, name: '工作站', shown: 'Bs7Mq3Zc', scopes: ['uploads.write'], createdDaysAgo: 24, days: 90, revoked: { reason: 'forced_logout', daysAgo: 16 } },
    { id: 304, name: '查看进度', shown: 'Ny4Uh1Fk', scopes: ['uploads.read'], createdDaysAgo: 23, days: 90, revoked: { reason: 'password_reset', daysAgo: 15 } },
    { id: 305, name: '试用', shown: 'Ow8Ga5Je', scopes: ['uploads.read'], createdDaysAgo: 22, days: 30, revoked: { reason: 'totp_reset', daysAgo: 14 } },
    { id: 306, name: '外出用', shown: 'Ci3Vz7Xp', scopes: ['uploads.write'], createdDaysAgo: 21, days: 30, revoked: { reason: 'user_disabled', daysAgo: 13 } },
  ],
})

let store: Map<string, AccessToken[]> | null = null
let nextId = 400

function tokensOf(username: string): AccessToken[] {
  store ??= new Map(Object.entries(seeds()).map(([user, list]) => [user, list.map(tokenOf)]))
  let list = store.get(username)
  if (!list) {
    list = []
    store.set(username, list)
  }
  return list
}

/** 能用的在前，其余按新到旧（同 iam.ListTokens），最多 100 个。 */
export function sampleTokens(username: string): AccessToken[] {
  return tokensOf(username)
    .toSorted((a, b) => Number(b.status === 'active') - Number(a.status === 'active') || b.created_at - a.created_at || b.id - a.id)
    .slice(0, 100)
    .map((t) => ({ ...t, scopes: [...t.scopes], effective_scopes: [...t.effective_scopes] }))
}

/** 删账号时令牌跟着没了（外键 CASCADE）：返回其中还能用的个数。 */
export function dropSampleTokens(username: string): number {
  const active = tokensOf(username).filter((t) => t.status === 'active').length
  store?.delete(username)
  return active
}

/** 示例里的拒绝（状态码、代号、说明同服务端），由 api/endpoints 换成 ApiError。 */
export class TokenRejection extends Error {
  readonly status: number
  readonly code: string
  constructor(status: number, code: string, detail: string) {
    super(detail)
    this.status = status
    this.code = code
  }
}

/** 名称有没有控制字符、零宽之类（iam.cleanTokenName）。 */
function invisible(ch: string): boolean {
  const c = ch.codePointAt(0) ?? 0
  return c < 0x20 || (c >= 0x7f && c <= 0x9f) || (c >= 0x200b && c <= 0x200f) || (c >= 0x2028 && c <= 0x202e) || c === 0xfeff
}

/**
 * 新建之前、不用身份确认就能判定的检查（顺序同 iam.CreateToken）：名字、范围、有效期、够不够得着、满没满、双因素身份认证。
 * reach：本人此刻够得着的范围。返回整理好的名字、范围、天数。
 */
export function checkCreate(
  username: string,
  input: TokenCreateInput,
  reach: readonly TokenScope[],
  totpEnabled: boolean,
): { name: string; scopes: TokenScope[]; days: (typeof LIFETIMES)[number] } {
  const name = input.name.trim()
  if ([...name].length === 0 || [...name].length > MAX_NAME || [...name].some(invisible)) {
    throw new TokenRejection(400, 'bad_token_name', `名字应为 1–${MAX_NAME} 个字，不能有控制字符`)
  }
  if (input.scopes.length === 0 || input.scopes.length > 8 || input.scopes.some((s) => !SCOPES.includes(s))) {
    throw new TokenRejection(400, 'bad_scopes', `范围至少选一个，只能是 ${SCOPES.join('、')}`)
  }
  const days = input.expires_in_days ?? 30
  if (!LIFETIMES.includes(days)) throw new TokenRejection(400, 'bad_expiry', `有效期只能是 ${LIFETIMES.join('、')} 天`)
  const scopes = normalizeScopes(input.scopes)
  for (const scope of scopes) {
    if (reach.includes(scope)) continue
    const needs = NEEDS[scope]
    throw new TokenRejection(403, 'forbidden', needs.length === 1 ? `没有 ${needs[0]}，不能建范围是 ${scope} 的令牌` : `${needs.join('、')} 都没有，不能建范围是 ${scope} 的令牌`)
  }
  if (tokensOf(username).filter((t) => t.status === 'active').length >= MAX_ACTIVE) {
    throw new TokenRejection(409, 'token_limit', `能用的令牌已有 ${MAX_ACTIVE} 个（每人最多 ${MAX_ACTIVE} 个），先吊销用不着的`)
  }
  if (!totpEnabled) throw new TokenRejection(400, 'totp_not_enabled', '建访问令牌要先启用双因素身份认证')
  return { name, scopes, days }
}

const LETTERS = 'ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnopqrstuvwxyz23456789'

/** 新建（检查过了、身份确认过了）：明文是一串明显的假值，只在这一次回复里。 */
export function createSampleToken(username: string, checked: ReturnType<typeof checkCreate>): { token: AccessToken; secret: string } {
  const id = nextId++
  const shown = Array.from({ length: 8 }, (_, i) => LETTERS[(id * 7 + i * 13) % LETTERS.length]).join('')
  const token = tokenOf({ id, name: checked.name, shown, scopes: checked.scopes, createdDaysAgo: 0, days: checked.days })
  tokensOf(username).push(token)
  return { token: { ...token }, secret: `arris_pat_${shown}-SAMPLE-ONLY-not-a-real-token` }
}

/** 吊销一个（已经吊销的原样回答）；不是这个人的、不存在的为 null。 */
export function revokeSampleToken(username: string, id: number, reason: TokenRevokeReason): AccessToken | null {
  const t = tokensOf(username).find((x) => x.id === id)
  if (!t) return null
  if (t.status !== 'revoked') {
    t.status = 'revoked'
    t.revoked_at = NOW
    t.revoke_reason = reason
    t.effective_scopes = []
  }
  return { ...t }
}

/** 吊销这个人全部有效的（改密码、重置、停用、强制退出时），返回吊销了几个。 */
export function revokeAllSampleTokens(username: string, reason: TokenRevokeReason): number {
  let n = 0
  for (const t of tokensOf(username)) {
    if (t.status !== 'active') continue
    revokeSampleToken(username, t.id, reason)
    n++
  }
  return n
}
