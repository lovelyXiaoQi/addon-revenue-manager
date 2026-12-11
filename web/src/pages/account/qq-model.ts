/*
 * 设置 · 工具「QQ 绑定」里不涉及 React 的部分：绑定码的截止时刻、群里要发的那一句、场景的叫法、生成码之后新出现的绑定。
 * node --test 可以直接加载（运行时只用相对路径 + .ts 导入）。
 */
import type { QqBinding } from '@/types/auth'

/** 绑定码的有效期（qqcmd：生成后 5 分钟）。 */
export const QQ_CODE_TTL_SECONDS = 5 * 60

/** 剩下不到这么久（毫秒）时倒计时变成警示色（同设置双因素身份认证）。 */
export const QQ_CODE_WARN_MS = 60_000

/**
 * 绑定码在本机时钟上的截止时刻（毫秒）：收到回答的时刻加上服务端说的还剩几秒（expires_in，按服务器回答时的时钟算），
 * 照设置双因素身份认证的写法——只用两段时长相加，本机时钟准不准都不影响，不拿本机时钟和 expires_at 比。
 * 到点只是在界面上收起码，是不是真的作废以服务端为准。
 */
export function qqCodeDeadline(expiresIn: number, receivedAtMs: number): number {
  return receivedAtMs + Math.max(0, expiresIn) * 1000
}

/** 在群里要发的那一句（@机器人 之后的部分由 QQ 自己插入成提及）。 */
export function qqBindSentence(code: string): string {
  return `@机器人 绑定 ${code}`
}

/** 绑定的场景：group 群、c2c 单聊；后端以后加的原样给出。 */
export function qqSceneLabel(scene: string): string {
  if (scene === 'group') return '群'
  if (scene === 'c2c') return '单聊'
  return scene
}

/** 生成码之后新出现的绑定（码用掉了）：known 是生成码那一刻已有的绑定的编号。 */
export function newBindings(known: ReadonlySet<number>, list: readonly QqBinding[]): QqBinding[] {
  return list.filter((b) => !known.has(b.id))
}
