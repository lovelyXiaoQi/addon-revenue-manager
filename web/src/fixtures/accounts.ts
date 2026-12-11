import type { CaptchaKind, NeteaseAccount, NeteaseAccountPatch } from '@/types/system'

import { NOW } from './now.ts'

const DAY = 86_400
const MINUTE = 60

/*
 * 网易开发者账号（示例数据）。邮箱、昵称都是虚构的。四个账号把各种状态都演示到：
 *
 * - 账号 1：正常，保存了密码；
 * - 账号 2：登录已失效（保存了密码，自动重新登录时网易要求安全验证），总览「待处理」的第一项；之前发现过另一个网易身份、
 *   还没核对成功，取数暂停（identity_blocked）；
 * - 账号 3：没有凭据（刚清除过：邮箱、密码、会话都清掉了，昵称和历史时间保留）；它有作品、网易身份还没记下，换凭据时
 *   要人确认是同一个网易账号（netease_identity_unverified，见 api/endpoints/system.ts）；
 * - 账号 4：已停用（停用前最后一次检查出错；停用的账号不催，不进「待处理」），下面没有组件。
 *
 * 示例数据模式下写操作（新建、改名、调整顺序、登录……）直接改这里的内存，刷新页面复原。
 * 接口里的组件个数（component_count）由 endpoints 按组件的示例数据现数，这里不存。
 */
export type AccountRecord = Omit<NeteaseAccount, 'component_count' | 'uncertain_creates_open'>

const accounts: AccountRecord[] = [
  {
    id: 1,
    label: '账号 1',
    email_masked: 'a1***@163.com',
    has_password: true,
    session_state: 'ok',
    nickname: '开发一号',
    last_login_at: NOW - 9 * DAY,
    last_ok_at: NOW,
    last_error: '',
    last_error_code: '',
    last_error_at: null,
    is_active: true,
    sort_order: 1,
    identity_blocked: false,
  },
  {
    id: 2,
    label: '账号 2',
    email_masked: 'a2***@163.com',
    has_password: true,
    session_state: 'expired',
    nickname: '开发二号',
    last_login_at: NOW - 28 * DAY,
    last_ok_at: NOW - 25 * MINUTE,
    last_error: '自动重新登录失败：网易要求安全验证',
    last_error_code: 'netease_unavailable',
    last_error_at: NOW - 20 * MINUTE,
    is_active: true,
    sort_order: 2,
    identity_blocked: true,
  },
  {
    id: 3,
    label: '账号 3',
    email_masked: '',
    has_password: false,
    session_state: 'none',
    nickname: '开发三号',
    last_login_at: NOW - 3 * DAY,
    last_ok_at: NOW - 40 * MINUTE,
    last_error: '',
    last_error_code: '',
    last_error_at: null,
    is_active: true,
    sort_order: 3,
    identity_blocked: false,
  },
  {
    id: 4,
    label: '旧账号',
    email_masked: 'ol***@163.com',
    has_password: false,
    session_state: 'error',
    nickname: '开发旧号',
    last_login_at: NOW - 160 * DAY,
    last_ok_at: NOW - 41 * DAY,
    last_error: '连接网易开发者平台失败：请求超时',
    last_error_code: 'netease_error',
    last_error_at: NOW - 40 * DAY,
    is_active: false,
    sort_order: 4,
    identity_blocked: false,
  },
]

let nextAccountId = accounts.length + 1

/** 全部网易账号，按 id（只读视图；写操作见下面的函数，接口的排序在 endpoints 里做）。 */
export const ACCOUNTS: readonly AccountRecord[] = accounts

export function accountLabel(id: number): string {
  return ACCOUNTS.find((a) => a.id === id)?.label ?? `账号 ${id}`
}

export function accountById(id: number): AccountRecord | undefined {
  return accounts.find((a) => a.id === id)
}

/** 新建一个没有凭据、启用中的账号（校验在 endpoints 里）。 */
export function addAccount(label: string, sortOrder: number): AccountRecord {
  const account: AccountRecord = {
    id: nextAccountId++,
    label,
    email_masked: '',
    has_password: false,
    session_state: 'none',
    nickname: '',
    last_login_at: null,
    last_ok_at: null,
    last_error: '',
    last_error_code: '',
    last_error_at: null,
    is_active: true,
    sort_order: sortOrder,
    identity_blocked: false,
  }
  accounts.push(account)
  return account
}

/** 改账号（只改 patch 里有的键，包括登录状态这些由登录、导入、清除带来的变化）。不存在时返回 undefined。 */
export function patchAccount(
  id: number,
  patch: NeteaseAccountPatch & Partial<Omit<AccountRecord, 'id'>>,
): AccountRecord | undefined {
  const index = accounts.findIndex((a) => a.id === id)
  const current = accounts[index]
  if (!current) return undefined
  const next: AccountRecord = { ...current, ...patch }
  accounts[index] = next
  return next
}

/** 邮箱脱敏，照 internal/accounts 的 maskEmail：@ 前面超过 3 个字符留前 2 个，否则留第 1 个，后面一律 ***。 */
export function maskEmail(email: string): string {
  if (email === '') return ''
  const at = email.indexOf('@')
  const name = [...(at >= 0 ? email.slice(0, at) : email)]
  const shown = name.length > 3 ? name.slice(0, 2) : name.slice(0, 1)
  return `${shown.join('')}***${at >= 0 ? email.slice(at) : ''}`
}

// ───────────────────────── 示例安全验证页 ─────────────────────────

const KIND_TEXT: Record<CaptchaKind, string> = {
  slide: '安全验证 · 滑块',
  click: '安全验证 · 点选',
  smart: '安全验证 · 无感',
}

/**
 * 示例身份下顶替真安全验证页的一页（放进 iframe 的 srcdoc，sandbox 同样只给 allow-scripts）：
 * 和 internal/netease/captcha_frame.go 的页面发同样的消息——加载好了发 ready，然后点按钮发
 * validate（「通过验证」「再来一道」）、failed（「没通过」）、error（「加载出错」）、
 * expired（「已过期」，同挑战不在了时服务端给的那一页 CaptchaExpiredFrame）。
 * 只在开发服务器的示例数据里用，生产构建里没有。不连任何外部地址。
 */
export function sampleCaptchaFrame(kind: CaptchaKind): string {
  return `<!doctype html>
<html lang="zh-CN"><head><meta charset="utf-8">
<style>
  html, body { margin: 0; font: 13px/1.5 system-ui, sans-serif; color: #3a3340; background: transparent; }
  .box { box-sizing: border-box; width: 320px; height: 220px; border: 1px dashed #b9b0bf; border-radius: 6px;
         display: flex; flex-direction: column; justify-content: center; align-items: center; gap: 10px; background: #fbf9fc; }
  .row { display: flex; gap: 6px; flex-wrap: wrap; justify-content: center; }
  button { font: inherit; padding: 4px 10px; border: 1px solid #b9b0bf; border-radius: 5px; background: #fff; cursor: pointer; }
  button.ok { background: #7b2d73; border-color: #7b2d73; color: #fff; }
  p { margin: 0; color: #6d6573; }
</style></head>
<body><div class="box">
  <strong>示例${KIND_TEXT[kind]}</strong>
  <p>只在开发服务器的示例数据里出现</p>
  <div class="row">
    <button class="ok" data-send="validate" data-value="sample-pass">通过验证</button>
    <button data-send="validate" data-value="sample-again">再来一道</button>
  </div>
  <div class="row">
    <button data-send="failed">没通过</button>
    <button data-send="error">加载出错</button>
    <button data-send="expired">已过期</button>
  </div>
</div>
<script>
  const send = (message) => parent.postMessage(Object.assign({ source: 'netease-captcha' }, message), '*')
  document.querySelectorAll('button').forEach((b) => b.addEventListener('click', () => {
    const type = b.dataset.send
    send(type === 'validate' ? { type, validate: b.dataset.value } : { type })
  }))
  setTimeout(() => send({ type: 'ready' }), 400)
</script></body></html>`
}
