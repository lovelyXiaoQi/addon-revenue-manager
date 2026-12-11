/*
 * 设置 · 工具和两个设置页共用的纯函数（node --test 直接加载；只用相对路径 + .ts 导入运行时代码）。
 */
import type { PasswordPolicy, SessionView } from '@/types/auth'
import type { UnixSeconds } from '@/types/common'

import { codeProblem, type CodeKind } from '../../components/ui/one-time-code.ts'
import { dayOf } from '../../lib/bjtime.ts'
import { formatDateTime } from '../../lib/format.ts'

import { describeUserAgent } from './user-agent.ts'

// ───────────────────────── 双因素身份认证密钥与恢复码 ─────────────────────────

/** 手动输入用的密钥，每 4 个字符一组：「GEZD GNBV GY3T …」。 */
export function groupSecret(secret: string): string {
  return (secret.replace(/\s+/g, '').match(/.{1,4}/g) ?? []).join(' ')
}

/** 恢复码存成文本文件时的文件名：arris-recovery-codes-admin-20261208.txt（日期按北京时间）。 */
export function recoveryFileName(username: string, generatedAt: UnixSeconds): string {
  const safe = username.replace(/[^A-Za-z0-9_.-]/g, '_') || 'account'
  return `arris-recovery-codes-${safe}-${dayOf(generatedAt).replaceAll('-', '')}.txt`
}

/** 复制、下载的恢复码文本：团队名称（没设过时是「组件管理平台」）、账号、生成时间（北京时间），再逐行列出（带序号，方便划掉用过的）。 */
export function recoveryCodesText(input: { team: string; username: string; codes: readonly string[]; generatedAt: UnixSeconds }): string {
  const lines = [
    `${input.team} · 恢复码`,
    `账号：${input.username}`,
    `生成时间：${formatDateTime(input.generatedAt)}（北京时间）`,
    '',
    ...input.codes.map((code, i) => `${String(i + 1).padStart(2, ' ')}. ${code}`),
    '',
  ]
  return lines.join('\n')
}

// ───────────────────────── 改密码 ─────────────────────────

/** code：启用了双因素身份认证的账号改密码时的动态验证码（或恢复码）那一栏。 */
export type PasswordField = 'current' | 'next' | 'confirm' | 'code'

export type PasswordValues = {
  current: string
  next: string
  confirm: string
  /** 启用了双因素身份认证时那一栏的内容和种类；没有那一栏时不给。 */
  secondFactor?: { kind: CodeKind; value: string }
}

/**
 * 提交前的检查（按框的顺序）：都要填、两次新密码要一样；有服务端给的规则（password_policy）时，长度和「不能包含用户名」
 * 也先在这里查（写法与 internal/auth.CheckPolicy 相同：长度按字符计，用户名不足 3 个字符不查）。够不够强（zxcvbn 评分）
 * 只能由服务端说。有动态验证码那一栏时最后查它的位数（输错计入失败次数，手误不该浪费一次）。
 * 规则不在页面上常驻，只在不满足时作为这一个框的一行错误出现。
 * currentLabel：设置页叫「临时密码」，设置 · 工具里叫「当前密码」。
 */
export function passwordFormProblem(
  values: PasswordValues,
  currentLabel: string,
  rules?: { policy: Pick<PasswordPolicy, 'min_length' | 'max_length'>; username: string },
): { field: PasswordField; message: string } | null {
  if (values.current === '') return { field: 'current', message: `请输入${currentLabel}` }
  if (values.next === '') return { field: 'next', message: '请输入新密码' }
  if (rules) {
    const length = [...values.next].length
    if (length < rules.policy.min_length) return { field: 'next', message: `至少 ${rules.policy.min_length} 位` }
    if (length > rules.policy.max_length) return { field: 'next', message: `最多 ${rules.policy.max_length} 位` }
    const username = rules.username.toLowerCase()
    if ([...username].length >= 3 && values.next.toLowerCase().includes(username)) return { field: 'next', message: '不能包含用户名' }
  }
  if (values.confirm === '') return { field: 'confirm', message: '请再输入一次新密码' }
  if (values.confirm !== values.next) return { field: 'confirm', message: '两次输入不一致' }
  if (values.secondFactor) {
    const problem = codeProblem(values.secondFactor.kind, values.secondFactor.value)
    if (problem) return { field: 'code', message: problem }
  }
  return null
}

/**
 * 落在动态验证码那一栏的错误：输错了（invalid_totp、invalid_recovery_code）、没带（second_factor_required）、
 * 带的是刚用过的那一组（totp_code_reused「此动态验证码已使用过」，不计失败，等下一组）。表单清空这一栏、把焦点放回去。
 */
const CODE_ERRORS = new Set(['invalid_totp', 'invalid_recovery_code', 'second_factor_required', 'totp_code_reused'])

/**
 * 服务端的错误落在哪个框上（internal/iam.ChangePassword）：
 * invalid_password「登录密码不正确」→ 当前密码；weak_password（太弱、包含用户名、和当前密码相同）→ 新密码；
 * CODE_ERRORS → 动态验证码；
 * invalid_input 按说明里的字段名（「当前密码不能超过…」「新密码不能超过…」「动态验证码或恢复码不能超过…」）；
 * 其余（被限次、服务器正忙、网络）不属于哪个框。
 */
export function passwordErrorField(code: string, detail: string): PasswordField | null {
  if (code === 'invalid_password') return 'current'
  if (code === 'weak_password') return 'next'
  if (CODE_ERRORS.has(code)) return 'code'
  if (code === 'invalid_input') {
    if (detail.includes('验证码') || detail.includes('恢复码')) return 'code'
    if (detail.includes('新密码')) return 'next'
    if (detail.includes('密码')) return 'current'
  }
  return null
}

// ─────────────── 再输一次密码的表单（停用、重新生成恢复码、开始设置、更换身份验证器、身份确认的弹窗）───────────────

export type ReauthField = 'password' | 'code'

/**
 * 服务端的错误落在哪个框：invalid_password → 密码框；CODE_ERRORS（含更换身份验证器没带动态验证码、刚用过的那一组）
 * → 动态验证码框；invalid_input 按说明里的字段名；其余（被锁、服务器正忙、没启用双因素身份认证、
 * 必须启用……）不属于哪个框。
 */
export function reauthErrorField(code: string, detail: string): ReauthField | null {
  if (code === 'invalid_password') return 'password'
  if (CODE_ERRORS.has(code)) return 'code'
  if (code === 'invalid_input') {
    if (detail.includes('验证码') || detail.includes('恢复码')) return 'code'
    if (detail.includes('密码')) return 'password'
  }
  return null
}

/** 不属于哪个框的错误里，跟着说明一起显示代号的几种（被限次、服务器正忙）。 */
export function errorCodeShown(code: string): string | null {
  return code === 'too_many_attempts' || code === 'busy' || code === 'rate_limited' ? code : null
}

// ───────────────────────── 设置双因素身份认证：待确认的密钥的时限 ─────────────────────────

/**
 * 待确认的密钥在本机时钟上的截止时刻（毫秒）：收到回答的时刻加上服务端说的还剩几秒（totp/setup 的 expires_in，按服务器回答时的
 * 时钟算）。只用两段时长相加，本机时钟准不准都不影响。到点只是先在界面上收起二维码、给出「重新生成」，是不是真的过期以服务端为准
 * （totp_not_started，说明由服务端给）。
 */
export function totpDeadline(expiresIn: number, receivedAtMs: number): number {
  return receivedAtMs + Math.max(0, expiresIn) * 1000
}

/** 剩下不到这么久（毫秒）时倒计时变成警示色。 */
export const TOTP_WARN_MS = 60_000

// ───────────────────────── 登录会话的排序 ─────────────────────────

export type SessionSortKey = 'device' | 'ip' | 'created' | 'last' | 'expires'

export const SESSION_COLUMNS = { device: 'asc', ip: 'asc', created: 'desc', last: 'desc', expires: 'desc' } as const

/** 登录会话一行的值：设备按显示的名字（浏览器 · 系统）；没有 IP 的是空值。 */
export function sessionSortValue(s: SessionView, key: SessionSortKey): string | number | null {
  switch (key) {
    case 'device':
      return describeUserAgent(s.user_agent)
    case 'ip':
      return s.ip || null
    case 'created':
      return s.created_at
    case 'last':
      return s.last_seen_at
    case 'expires':
      return s.expires_at
  }
}
