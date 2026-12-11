import type { UnixSeconds } from './common'

/*
 * 网易账号（internal/api/routes_netease.go）。字段与 Go 的 JSON 标签一致。
 * 响应里只有账号管理器给的安全视图：任何情况下都没有密码、Cookie 和完整邮箱。
 * 请求里的密码、Cookie、安全验证答案只经过请求体，不进缓存、地址栏和本地存储。
 */

/** 登录状态（netease_accounts.session_state）：none 没有凭据、ok 正常、expired 登录已失效、error 最近一次检查出错。 */
export type SessionState = 'none' | 'ok' | 'expired' | 'error'

/**
 * 托管的网易开发者账号。网易不告诉会话什么时候过期，所以没有「过期时间」，也就没有「快过期」这一说：
 * 失效了才知道（定时拉取、保活检查、手动检查时发现）。
 */
export type NeteaseAccount = {
  id: number
  /** 平台里显示的名字，如「账号 1」；1–32 个字符、一行，不能和别的账号重名。 */
  label: string
  /** 脱敏的登录邮箱，如 a1***@163.com；没用邮箱密码登录过（只导入了 Cookie）、清除过凭据时为空字符串。 */
  email_masked: string
  /** 保存了密码：会话失效后平台能自动重新登录，界面上也能一键「重新登录」。 */
  has_password: boolean
  session_state: SessionState
  /** 开发者平台上的昵称（最近一次取到的）；清除凭据后保留。 */
  nickname: string
  /** 上次登录或导入 Cookie 的时间。 */
  last_login_at: UnixSeconds | null
  /** 上次确认会话有效的时间。 */
  last_ok_at: UnixSeconds | null
  /** 账号层面最近一次失败的原因（会话失效、自动重新登录失败、检查出错）；之后成功了会清空。 */
  last_error: string
  /**
   * last_error 的代号（同接口出错时的 code），界面按它分支：netease_unavailable 会话失效、没法自动恢复；netease_login_failed
   * 网易拒绝了登录；netease_identity_mismatch 网易身份不是这个账号记下的那一个（取数暂停时见 identity_blocked）；netease_credentials_unreadable 保存的密码解不开；
   * netease_error 检查时网易出错、连不上。没有错误、这个错误没有代号、或者是升级之前记下的错误时为空字符串。
   */
  last_error_code: string
  last_error_at: UnixSeconds | null
  /** false = 停用：不拉流水、不保活，凭据保留。账号没有删除，只能停用。 */
  is_active: boolean
  /** 排序号，小的在前（相同的按 id）。 */
  sort_order: number
  /**
   * 发现过另一个网易身份、还没用记下的身份核对成功：取数暂停——刷新作品列表、拉流水、补拉一律拒绝（409 netease_identity_mismatch）。
   * 用原来那个网易账号重新登录或导入它的 Cookie 后恢复。
   */
  identity_blocked: boolean
  /** 这个账号下的组件个数（含作品已从网易作品列表里消失的）。 */
  component_count: number
  /** 这个账号名下没了结的新建的条数（只查库）：不为 0 时才去列出（列出会读网易）。 */
  uncertain_creates_open: number
}

/** POST /api/netease/accounts。不传 sort_order 是 0（会排到最前），所以页面新建时总会带上。 */
export type NeteaseAccountInput = { label: string; sort_order?: number }

/** PATCH /api/netease/accounts/{id}：只改带了的字段。 */
export type NeteaseAccountPatch = { label?: string; sort_order?: number; is_active?: boolean }

/** POST /api/netease/accounts/{id}/login。 */
export type NeteaseLoginInput = {
  /** 网易账号（邮箱），3–100 个字符、一行。 */
  email: string
  /** 1–128 个字符，原样发送（密码里的空格也是密码）。 */
  password: string
  /** true：加密保存密码，会话失效后能自动重新登录；false：不保存，并清掉原来保存的密码。 */
  save_password: boolean
  /**
   * true：人确认这次登录的和原来的是同一个网易账号。只在回答过 409 netease_identity_unverified（这个账号已有作品、网易身份还没记下、
   * 原来的会话核对不了）之后由人勾选再重发；原来的会话核对得了身份时不起作用。
   */
  same_account?: boolean
}

/** 易盾安全验证的种类：滑块、点选、无感（无感的也要打开安全验证页，它会自己弹出来）。 */
export type CaptchaKind = 'slide' | 'click' | 'smart'

/** 登录途中网易要人工过的一道安全验证。只放在服务端内存里，5 分钟过期，只有发起人能取页面和回答，只能回答一次。 */
export type NeteaseChallenge = {
  /** 取安全验证页、回答时带上。 */
  id: string
  kind: CaptchaKind
  /** 易盾安全验证 id（32 位小写十六进制）。 */
  captcha_id: string
  /** 过期时间（服务器时钟）；过了要重新发起登录。 */
  expires_at: UnixSeconds
  /** 还剩多少秒过期（按服务器回答时的时钟算，最少 0）：界面倒计时用它，不受本机时钟不准的影响。 */
  expires_in: number
}

/** 登录、重新登录、回答安全验证的结果：已经登录好（带账号的最新状态），或者网易要人工过安全验证（带挑战）。 */
export type NeteaseLoginResult =
  | { result: 'logged_in'; account: NeteaseAccount }
  | { result: 'captcha_required'; challenge: NeteaseChallenge }
