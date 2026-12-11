/*
 * 动态验证码和恢复码的输入规整（登录页和应用里共用，所以放在基础控件这一层：登录页只能引用 src/login 和这里）。
 *
 * - 动态验证码：身份验证器应用上的 6 位数字。输入时只留数字（全角数字转半角，空格、短横线去掉），最多 6 位，
 *   所以粘贴「123 456」也行。服务端同样只认去掉空白后正好 6 位的数字（internal/auth.MatchTOTP）。
 * - 恢复码：10 个小写字母或数字，发放时写成 abcde-fghjk。服务端比对前会转小写、去掉字母数字以外的字符
 *   （internal/auth.NormalizeRecoveryCode），所以短横线和空格写不写都行。
 *
 * 位数不对时在本地就拦下、不发请求：动态验证码错一次会计入登录失败次数，手误不该浪费一次机会。
 *
 * 本文件没有运行时依赖，node --test 可以直接加载。
 */

export type CodeKind = 'totp' | 'recovery'

export const TOTP_DIGITS = 6
export const RECOVERY_CHARS = 10

/** 恢复码输入框最多留多少个字符（10 个字母数字，加上短横线和偶尔多打的空格）。 */
const RECOVERY_INPUT_MAX = 16

/** 全角数字 ０-９ 转成半角（中文输入法下常见）。 */
function toHalfWidthDigits(raw: string): string {
  return raw.replace(/[０-９]/g, (d) => String.fromCharCode(d.charCodeAt(0) - 0xff10 + 0x30))
}

/** 动态验证码输入框的规整：只留数字，最多 6 位。 */
export function normalizeTotpInput(raw: string): string {
  return toHalfWidthDigits(raw).replace(/\D/g, '').slice(0, TOTP_DIGITS)
}

/**
 * 恢复码输入框的规整：转小写，全角字母数字转半角，只留字母、数字和短横线（空格当作短横线的写法去掉），
 * 限制长度。不在输入时自动插短横线，免得光标乱跳。
 */
export function normalizeRecoveryInput(raw: string): string {
  const halfWidth = raw.replace(/[！-～]/g, (c) => String.fromCharCode(c.charCodeAt(0) - 0xfee0))
  return halfWidth
    .toLowerCase()
    .replace(/[^a-z0-9-]/g, '')
    .slice(0, RECOVERY_INPUT_MAX)
}

export function normalizeCodeInput(kind: CodeKind, raw: string): string {
  return kind === 'totp' ? normalizeTotpInput(raw) : normalizeRecoveryInput(raw)
}

/** 恢复码里真正有意义的部分：小写字母和数字。 */
export function recoveryCodeCore(code: string): string {
  return code.toLowerCase().replace(/[^a-z0-9]/g, '')
}

/**
 * 提交前的检查：空的、位数不对的返回给人看的说明（与服务端的写法一致），能提交时返回 null。
 * 动态验证码只看是否正好 6 位数字；恢复码只看是否正好 10 个字母数字（对不对由服务端判断）。
 */
export function codeProblem(kind: CodeKind, value: string): string | null {
  if (kind === 'totp') {
    const digits = normalizeTotpInput(value)
    if (digits === '') return '请输入动态验证码'
    if (digits.length !== TOTP_DIGITS) return `动态验证码应为 ${TOTP_DIGITS} 位`
    return null
  }
  const core = recoveryCodeCore(value)
  if (core === '') return '请输入恢复码'
  if (core.length !== RECOVERY_CHARS) return `恢复码应为 ${RECOVERY_CHARS} 个字母或数字`
  return null
}

/** 发给服务端的写法：动态验证码是 6 位数字；恢复码是规整后的 abcde-fghjk。 */
export function codeForRequest(kind: CodeKind, value: string): string {
  if (kind === 'totp') return normalizeTotpInput(value)
  const core = recoveryCodeCore(value)
  return core.length === RECOVERY_CHARS ? `${core.slice(0, 5)}-${core.slice(5)}` : core
}
