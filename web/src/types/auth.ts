import type { UnixSeconds } from './common'

/*
 * 认证与本人（internal/api/routes_auth.go）。
 * 字段名与 Go 的 JSON 标签一致（internal/iam 的 Me、SessionView、RecoveryCodes、TOTPSetup）。
 */

export type User = {
  id: number
  username: string
  display_name: string
  /** 账号绑定的成员；.own 数据范围就是这位成员的数据。null = 没绑定，.own 看不到任何东西。 */
  member_id: number | null
  member_name: string | null
  /** 临时密码登录（新账号、管理员重置过）：改掉之前只能用改密码这一个功能。 */
  must_change_password: boolean
  totp_enabled: boolean
  /** 持有特权节点，必须启用双因素身份认证（没开时只能先去设置），也不能自己关掉。 */
  totp_required: boolean
  /** 本人的角色（显示名，按角色编号；没有角色时是空数组）。 */
  roles: string[]
}

/**
 * 新密码的规则（internal/iam 的 PasswordPolicy）：长度按字符计；用户名至少 3 个字符时不能包含用户名；
 * 强度评分（zxcvbn，0–4）至少 min_score。改密码的表单照它提示、预先检查长度和用户名，强度以服务端为准。
 */
export type PasswordPolicy = {
  min_length: number
  max_length: number
  min_score: number
}

/** GET /api/auth/me；登录、改密码、确认设置双因素身份认证成功时也返回它。 */
export type Principal = {
  user: User
  /** 生效的权限节点名（服务端已解析好通配和否定），按字母序。 */
  permissions: string[]
  /** 写请求要放进 X-CSRF-Token 头。每个会话一个，改密码、设置双因素身份认证后换新的。 */
  csrf_token: string
  password_policy: PasswordPolicy
}

/** 「我的登录」里的一行（GET /api/auth/sessions），最近活动的在前。已经过期的服务端不再列出。 */
export type SessionView = {
  id: number
  created_at: UnixSeconds
  last_seen_at: UnixSeconds
  /** 什么时候失效：长时间不操作的超时和一次登录的最长有效期里先到的那个（每次操作会顺延前者）。 */
  expires_at: UnixSeconds
  ip: string
  /** 登录时浏览器自报的标识原文，最多 300 个字符；界面上要先说成人话（pages/account/user-agent.ts）。 */
  user_agent: string
  /** 是不是发起这次请求的会话（就是现在这个浏览器）。 */
  current: boolean
}

// ───────────────────────── 访问令牌（internal/api/routes_tokens.go，规则在 internal/iam/tokens.go）─────────────────────────

/**
 * 范围（提交 c6608a8）：uploads.read 查看提交、uploads.write 准备和提交上传（含 uploads.read）、income.read 查询流水（只能查按天、按组件的
 * 流水；要本人有 income.view.own 或 income.view.all，不包含别的范围、也不被包含）。
 */
export type TokenScope = 'uploads.read' | 'uploads.write' | 'income.read'

/** active 有效、expired 已过期、revoked 已吊销。 */
export type TokenStatus = 'active' | 'expired' | 'revoked'

/**
 * 吊销的原因：self 本人吊销、admin 管理员吊销、password_changed 本人改了密码、password_reset 密码被重置、totp_reset 双因素身份认证
 * 被重置、totp_disabled 本人停用了双因素身份认证、forced_logout 被强制退出、user_disabled 账号停用。
 */
export type TokenRevokeReason = 'self' | 'admin' | 'password_changed' | 'password_reset' | 'totp_reset' | 'totp_disabled' | 'forced_logout' | 'user_disabled'

/** 一个访问令牌（TokenView）：列表的一项，也是吊销的回复。没有明文。 */
export type AccessToken = {
  id: number
  name: string
  /** arris_pat_ 加随机部分的前 8 位，只用来认出是哪一个。 */
  prefix: string
  /** 声明的范围（规整过：写了 read 和 write 只存 uploads.write；先后同 uploads.read、uploads.write、income.read）。 */
  scopes: TokenScope[]
  /** 此刻实际有效的范围（含被包含的，按本人此刻的权限算）；吊销、过期的是空数组。 */
  effective_scopes: TokenScope[]
  created_at: UnixSeconds
  expires_at: UnixSeconds
  /** 最近一次用它的时刻（每分钟最多记一次）；没用过为 null。 */
  last_used_at: UnixSeconds | null
  last_used_ip: string | null
  revoked_at: UnixSeconds | null
  revoke_reason: TokenRevokeReason | null
  status: TokenStatus
}

/** 有效期只能是 7、30、90 天。 */
export type TokenLifetime = 7 | 30 | 90

/** POST /api/auth/tokens 的请求：name 1–60 个字；scopes 可以同时给几个；expires_in_days 不带是 30。 */
export type TokenCreateInput = { name: string; scopes: TokenScope[]; expires_in_days?: TokenLifetime }

/** 新建的回复：secret 是明文（arris_pat_ 开头），只出现这一次。 */
export type CreatedToken = { token: AccessToken; secret: string }

/**
 * POST /api/auth/totp/setup 的请求。已经启用了双因素身份认证（更换身份验证器）时 code 必填：动态验证码或一个恢复码，
 * 没带是 400 second_factor_required；第一次启用时不带。
 */
export type TotpSetupInput = {
  password: string
  code?: string
}

/**
 * POST /api/auth/totp/setup 的返回：新密钥在确认（enable）之前不生效，原来的双因素身份认证照常有效。
 * 只能在发起它的这个登录（这个浏览器）里、expires_at 之前确认，过了要重新生成。
 */
export type TotpSetup = {
  /** Base32 密钥，给不能扫码的人手动输入。 */
  secret: string
  otpauth_uri: string
  /** 二维码，PNG 的 data URI，直接放进 <img src>（全站 CSP 允许 img-src data:）。 */
  qr_code: string
  /** 要在这之前确认（服务器时钟，Unix 秒），生成后 10 分钟。 */
  expires_at: UnixSeconds
  /** 还剩多少秒过期（按服务器回答时的时钟算，最少 0）：倒计时用它，不受本机时钟不准的影响。 */
  expires_in: number
}

/** 新发的一组恢复码（10 个，形如 abcde-fghjk），只在这次响应里出现。 */
export type RecoveryCodes = {
  recovery_codes: string[]
}

/**
 * POST /api/auth/totp/enable 的返回：恢复码（只这一次），以及换发会话之后的当前用户（里面是新的 csrf_token；
 * 服务端同时换上了新的会话 Cookie，这个账号别处的登录全部失效）。
 */
export type TotpEnabled = RecoveryCodes & {
  me: Principal
}

/**
 * POST /api/auth/password。账号启用了双因素身份认证时 code 必填（动态验证码或恢复码，被管理员重置了密码、
 * 双因素身份认证还在的首次改密也一样），没带是 400 second_factor_required；没启用时不带。
 */
export type ChangePasswordInput = {
  current_password: string
  new_password: string
  code?: string
}

/** 停用双因素身份认证、重新生成恢复码、身份确认（POST /api/auth/reauth）：当前密码 + 动态验证码或恢复码。 */
export type SecondFactorInput = {
  password: string
  code: string
}

/**
 * POST /api/auth/reauth 的返回。确认成功时服务端换发了会话（新的会话 Cookie 在 Set-Cookie 里，旧令牌当场作废）：
 * csrf_token 是新会话的 CSRF 令牌；新会话在 reauth_until（服务器时钟）之前可以做高危的管理操作——确认后 10 分钟，
 * 且不晚于会话的绝对过期时间，所以可能更早；期间做了操作也不顺延。只属于这个会话（登录、改密码换发的会话都不算确认过）。
 */
export type ReauthResult = {
  reauth_until: UnixSeconds
  csrf_token: string
}

/**
 * 本人的一条 QQ 绑定（GET /api/auth/qq-bindings 的一项，internal/api/routes_qq.go 的 qqBindingView），按绑定时间排。
 * 绑上的 QQ 在群里 @机器人 查询时，按这个平台账号此刻的权限回答（只读、不带金额）。
 */
export type QqBinding = {
  id: number
  /** group 群；c2c 单聊（首版没有）。后端以后加的原样显示。 */
  scene: 'group' | 'c2c' | (string & {})
  /** 绑定那一刻的群内昵称，只作显示；没取到时是空字符串。 */
  nickname: string
  created_at: UnixSeconds
}

/**
 * POST /api/auth/qq-bindings/code：8 位数字的一次性绑定码，明文只在这一次回复里给出；用一次就作废，再生成一次上一个立即作废。
 * 在群里 @机器人 发「绑定 <码>」，发送者就绑到本账号。
 */
export type QqBindCode = {
  code: string
  /** 过了这个时刻（服务器时钟，Unix 秒）作废：生成后 5 分钟。 */
  expires_at: UnixSeconds
  /** 回答时还剩多少秒（按服务器回答时的时钟算，向下取整，最少 0）：倒计时用它，不依赖两边时钟一致。 */
  expires_in: number
}
