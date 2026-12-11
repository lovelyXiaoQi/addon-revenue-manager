import { sampleBrandName } from '@/fixtures/brand'
import { NOW } from '@/fixtures/now'
import type { PasswordPolicy, Principal, QqBinding, SessionView, TotpSetup } from '@/types/auth'

/*
 * 示例身份（只在开发服务器上用，生产构建里没有：见 src/api/sample.ts）。
 * 真实的 /api/auth/me 返回的是服务端解析好的节点名；这里故意用写法（* 和单个节点），
 * 前端照样按 lib/perm.ts 的规则解析，顺便验证通配。
 *
 * 示例身份下「设置 · 工具」也能操作：改密码、双因素身份认证、退出别处的登录、QQ 绑定都会改动这里的数据（刷新页面复原）。
 */

/** 新密码的规则：与服务端的默认值相同（ARRIS_PASSWORD_MIN_LENGTH 默认 12，最长 128，zxcvbn 至少 3 分）。 */
export const SAMPLE_PASSWORD_POLICY: PasswordPolicy = { min_length: 12, max_length: 128, min_score: 3 }

export const SAMPLE_PRINCIPALS = {
  admin: {
    user: {
      id: 1,
      username: 'admin',
      display_name: '管理员',
      member_id: null,
      member_name: null,
      must_change_password: false,
      totp_enabled: true,
      totp_required: true,
      roles: ['管理员'],
    },
    permissions: ['*'],
    csrf_token: 'sample-csrf-admin',
    password_policy: SAMPLE_PASSWORD_POLICY,
  },
  member: {
    user: {
      id: 2,
      username: 'jia',
      display_name: '成员甲',
      member_id: 1,
      member_name: '成员甲',
      must_change_password: false,
      totp_enabled: false,
      totp_required: false,
      roles: ['成员'],
    },
    permissions: ['balance.view.own', 'payments.view.own', 'income.view.own', 'uploads.submit', 'uploads.view.own'],
    csrf_token: 'sample-csrf-member',
    password_policy: SAMPLE_PASSWORD_POLICY,
  },
  // 角色「成员」+「运营」（fixtures/admin.ts 的 6 号账号）：看得到全部收益和组件，打款、结余只看得到自己的。
  // 结算期里别的成员的已付、未付对他是 null（服务端按打款、账目的查看范围给），示例里靠这个身份看那种样子。
  // 运营角色有特权节点、必须设置双因素身份认证：示例身份当作已经设置好了（账号列表里那个 6 号账号还没设置，是演示「该设置没设置」用的），
  // 否则一进来就被带去设置页，看不到别的页面。
  ding: {
    user: {
      id: 6,
      username: 'ding',
      display_name: '成员丁',
      member_id: 4,
      member_name: '成员丁',
      must_change_password: false,
      totp_enabled: true,
      totp_required: true,
      roles: ['成员', '运营'],
    },
    permissions: ['balance.view.own', 'income.view.own', 'payments.view.own', '-income.manage', 'income.*', 'items.*', 'members.view'],
    csrf_token: 'sample-csrf-ding',
    password_policy: SAMPLE_PASSWORD_POLICY,
  },
  // 只有 admin.users 和 members.view（fixtures/admin.ts 的 10 号账号）：账号列表里删除的三种不能删都看得到——
  // 自己、最后一个拥有全部权限的启用账号（管理员）、权限比他多的（其余多数）。
  accounts: {
    user: {
      id: 10,
      username: 'zhanghao',
      display_name: '账号管理',
      member_id: null,
      member_name: null,
      must_change_password: false,
      totp_enabled: true,
      totp_required: true,
      roles: [],
    },
    permissions: ['admin.users', 'members.view'],
    csrf_token: 'sample-csrf-accounts',
    password_policy: SAMPLE_PASSWORD_POLICY,
  },
  // 只管上传（准备、提交、看自己的提交）、看不到流水：新建访问令牌时没有「查询流水」。已启用双因素身份认证。
  uploader: {
    user: {
      id: 11,
      username: 'shangchuan',
      display_name: '上传专员',
      member_id: null,
      member_name: null,
      must_change_password: false,
      totp_enabled: true,
      totp_required: false,
      roles: [],
    },
    permissions: ['uploads.submit', 'uploads.view.own'],
    csrf_token: 'sample-csrf-uploader',
    password_policy: SAMPLE_PASSWORD_POLICY,
  },
  // 管账号、只看自己的（fixtures/admin.ts 的 12 号账号，绑着成员己）：.own 没有对应的 .all，自己那一行 self_member 是
  // unbind_only——绑定的成员只能解绑，换绑会多看到别人的数据（解绑之后再也绑不回去，刷新页面复原）。
  ji: {
    user: {
      id: 12,
      username: 'ji',
      display_name: '成员己',
      member_id: 6,
      member_name: '成员己',
      must_change_password: false,
      totp_enabled: true,
      totp_required: true,
      roles: [],
    },
    permissions: ['admin.users', 'members.view', 'balance.view.own', 'income.view.own', 'payments.view.own'],
    csrf_token: 'sample-csrf-ji',
    password_policy: SAMPLE_PASSWORD_POLICY,
  },
  // 管账号、有 income.view.own 但没绑成员（13 号账号）：self_member 是 unbind_only，又没有可解绑的，绑定的成员整个锁着。
  // 管理员（*）自己那一行是 any；账号管理没有 works.operate、别的成员负责着组件（绑过去就成了组件负责人），也是 unbind_only。
  renshi: {
    user: {
      id: 13,
      username: 'renshi',
      display_name: '人事',
      member_id: null,
      member_name: null,
      must_change_password: false,
      totp_enabled: true,
      totp_required: true,
      roles: [],
    },
    permissions: ['admin.users', 'members.view', 'income.view.own'],
    csrf_token: 'sample-csrf-renshi',
    password_policy: SAMPLE_PASSWORD_POLICY,
  },
} satisfies Record<string, Principal>

export type SampleIdentity = keyof typeof SAMPLE_PRINCIPALS

export const SAMPLE_IDENTITIES: readonly { value: SampleIdentity; label: string }[] = [
  { value: 'admin', label: '管理员（全部权限）' },
  { value: 'member', label: '成员甲（只看自己的）' },
  { value: 'ding', label: '成员丁（看全部收益，打款只看自己的）' },
  { value: 'accounts', label: '账号管理（只管账号）' },
  { value: 'uploader', label: '上传专员（只管上传，看不到流水）' },
  { value: 'ji', label: '成员己（管账号，看自己的）' },
  { value: 'renshi', label: '人事（管账号，没绑成员）' },
]

export function isSampleIdentity(value: unknown): value is SampleIdentity {
  return typeof value === 'string' && Object.hasOwn(SAMPLE_PRINCIPALS, value)
}

/** 示例身份当前的样子（改过双因素身份认证之后会变）。 */
export function samplePrincipalOf(identity: SampleIdentity): Principal {
  return SAMPLE_PRINCIPALS[identity]
}

// ───────────────────────── 我的登录 ─────────────────────────

const EDGE_WINDOWS =
  'Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36 Edg/131.0.0.0'
const SAFARI_IPHONE =
  'Mozilla/5.0 (iPhone; CPU iPhone OS 18_1 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.1 Mobile/15E148 Safari/604.1'
const CHROME_MAC =
  'Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36'

const HOUR = 3600
/** 服务端默认：不操作 2 小时退出，一次登录最长 12 小时（ARRIS_SESSION_IDLE_MINUTES / ARRIS_SESSION_MAX_HOURS）。 */
const IDLE = 2 * HOUR
const MAX = 12 * HOUR

/** 会话什么时候失效：不操作的超时和最长有效期里先到的那个（与 auth.SessionStore.EffectiveExpiry 一致）。 */
function session(id: number, createdAgo: number, seenAgo: number, ip: string, userAgent: string, current: boolean): SessionView {
  const created = NOW - createdAgo
  const seen = NOW - seenAgo
  return { id, created_at: created, last_seen_at: seen, expires_at: Math.min(seen + IDLE, created + MAX), ip, user_agent: userAgent, current }
}

/** 各示例身份还有效的会话，当前这个在最前（服务端按最近活动排序，过期的不列）。 */
export const SAMPLE_SESSIONS: Record<SampleIdentity, SessionView[]> = {
  admin: [
    session(41, 3 * HOUR, 60, '10.8.0.12', EDGE_WINDOWS, true),
    session(38, 9 * HOUR, HOUR + 20 * 60, '10.8.0.31', SAFARI_IPHONE, false),
    session(35, 11 * HOUR + 30 * 60, 15 * 60, '203.0.113.7', CHROME_MAC, false),
  ],
  member: [session(52, 2 * HOUR, 120, '10.8.0.44', EDGE_WINDOWS, true)],
  ding: [session(61, HOUR, 300, '10.8.0.66', EDGE_WINDOWS, true)],
  accounts: [session(71, HOUR, 600, '10.8.0.15', EDGE_WINDOWS, true)],
  uploader: [session(81, HOUR, 240, '10.8.0.92', EDGE_WINDOWS, true)],
  ji: [session(91, HOUR, 180, '10.8.0.48', EDGE_WINDOWS, true)],
  renshi: [session(95, HOUR, 420, '10.8.0.19', EDGE_WINDOWS, true)],
}

// ───────────────────────── QQ 绑定 ─────────────────────────

/** 各示例身份的 QQ 绑定（按绑定时间排）：管理员在团队群里绑过一次。 */
export const SAMPLE_QQ_BINDINGS: Record<SampleIdentity, QqBinding[]> = {
  admin: [{ id: 3, scene: 'group', nickname: '老板', created_at: NOW - 6 * 24 * HOUR }],
  member: [],
  ding: [],
  accounts: [],
  uploader: [],
  ji: [],
  renshi: [],
}

// ───────────────────────── 双因素身份认证 ─────────────────────────

/** 示例二维码：不是真的二维码（前端不带二维码库），只是一个占位的方块，真实的由服务端生成。 */
function placeholderQr(): string {
  const cells: string[] = []
  for (let y = 0; y < 21; y++) {
    for (let x = 0; x < 21; x++) {
      // 左上、右上、左下三个定位块，其余格子随便填一些
      const finder = (y < 7 && (x < 7 || x > 13)) || (x < 7 && y > 13)
      if (finder || (x * 7 + y * 13 + x * y) % 3 === 0) cells.push(`<rect x="${x * 10 + 15}" y="${y * 10 + 15}" width="10" height="10"/>`)
    }
  }
  const svg =
    `<svg xmlns="http://www.w3.org/2000/svg" width="240" height="240" viewBox="0 0 240 240">` +
    `<rect width="240" height="240" fill="#fff"/><g fill="#1e1a1f">${cells.join('')}</g>` +
    `<rect x="70" y="104" width="100" height="32" fill="#fff"/>` +
    `<text x="120" y="126" font-size="16" text-anchor="middle" fill="#1e1a1f">示例二维码</text></svg>`
  return `data:image/svg+xml;charset=utf-8,${encodeURIComponent(svg)}`
}

/**
 * 示例密钥（RFC 4226 附录里的测试密钥 "12345678901234567890" 的 Base32）。expiresAt：要在这之前确认（调用方按真实时间给，
 * 示例数据的「现在」是固定的，倒计时要按真实时间走）。
 */
export function sampleTotpSetup(username: string, expiresAt: number): TotpSetup {
  const secret = 'GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ'
  // 发行方跟着团队名称（同服务端：没设过时是「组件管理平台」）
  const issuer = sampleBrandName()
  return {
    secret,
    otpauth_uri: `otpauth://totp/${encodeURIComponent(issuer)}:${encodeURIComponent(username)}?secret=${secret}&issuer=${encodeURIComponent(issuer)}`,
    qr_code: placeholderQr(),
    expires_at: expiresAt,
    expires_in: Math.max(0, expiresAt - Math.floor(Date.now() / 1000)),
  }
}

// ───────────────────────── 身份确认 ─────────────────────────

/** 身份确认的有效期（与 iam.DefaultStepUpTTL 相同）：从确认那一刻算，不顺延。 */
export const SAMPLE_REAUTH_SECONDS = 10 * 60

/** 示例身份最近一次身份确认的截止时刻（真实时间，Unix 秒；按真实时间过期）；没确认过为 0。刷新页面复原。 */
let sampleReauthUntil = 0

/** 记下一次身份确认，返回截止时刻。 */
export function markSampleReauth(nowSeconds: number): number {
  sampleReauthUntil = nowSeconds + SAMPLE_REAUTH_SECONDS
  return sampleReauthUntil
}

/** 示例身份现在是否在身份确认的有效期内。 */
export function sampleReauthFresh(nowSeconds: number): boolean {
  return nowSeconds < sampleReauthUntil
}

const RECOVERY_ALPHABET = 'abcdefghjkmnpqrstuvwxyz23456789'

/** 一组示例恢复码，形如 abcde-fghjk（与 internal/auth 的字母表相同）。 */
export function sampleRecoveryCodes(): string[] {
  return Array.from({ length: 10 }, () => {
    let raw = ''
    for (let i = 0; i < 10; i++) raw += RECOVERY_ALPHABET[Math.floor(Math.random() * RECOVERY_ALPHABET.length)]
    return `${raw.slice(0, 5)}-${raw.slice(5)}`
  })
}
