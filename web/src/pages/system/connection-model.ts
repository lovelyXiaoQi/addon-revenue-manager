/*
 * 网易连接（出口与请求间隔）不涉及 React 的部分：叫法、「刚切换」、请求间隔的检查、确认框的后果、测出口的结果怎么写。
 * node --test 直接加载（运行时只用相对路径 + .ts 导入）。
 */
import type { Egress, EgressProbe, NeteaseConnection } from '@/types/netease-connection'

export const EGRESS_LABEL: Record<Egress, string> = { direct: '直连', relay: '经中转' }

/** 切换出口之后多久之内算「刚切换」（同服务端给网易事件标 egress_switched 的 10 分钟）。 */
export const RECENT_SWITCH_SECONDS = 600

export function recentlySwitched(conn: Pick<NeteaseConnection, 'switched_at'>, now: number): boolean {
  return conn.switched_at > 0 && now - conn.switched_at >= 0 && now - conn.switched_at < RECENT_SWITCH_SECONDS
}

/** 切换出口的确认：标题写动作和去向，后果一句。 */
export function egressPlan(to: Egress): { title: string; consequence: string } {
  return { title: `出口切换为${EGRESS_LABEL[to]}`, consequence: '切换后现有登录状态可能失效，需重新登录。' }
}

/** 请求间隔框里的字：只认整数、在范围里；对时给出数值。 */
export function parseInterval(
  text: string,
  conn: Pick<NeteaseConnection, 'min_interval_min_ms' | 'min_interval_max_ms'>,
): { ok: true; value: number } | { ok: false; message: string } {
  // 范围已经写在框后面：出错时只说差在哪
  const t = text.trim()
  if (!/^\d+$/.test(t)) return { ok: false, message: '填整数' }
  const value = Number(t)
  if (value < conn.min_interval_min_ms) return { ok: false, message: `最小 ${conn.min_interval_min_ms}` }
  if (value > conn.min_interval_max_ms) return { ok: false, message: `最大 ${conn.min_interval_max_ms}` }
  return { ok: true, value }
}

/** 修改请求间隔的确认：比默认值小时多一句后果。 */
export function intervalPlan(conn: Pick<NeteaseConnection, 'min_interval_ms' | 'min_interval_default_ms'>, value: number): { title: string; consequence: string } {
  const head = `同一账号两次请求的最小间隔由 ${conn.min_interval_ms} 毫秒改为 ${value} 毫秒。`
  return { title: '修改请求间隔', consequence: value < conn.min_interval_default_ms ? `${head}间隔越短越容易被网易限流。` : head }
}

/** 测出口的一条：成功写耗时（毫秒），失败写原因（经中转的去掉统一的前缀，只留后面的那段）。 */
export function probeText(p: EgressProbe): string {
  if (p.ok) return `${p.elapsed_ms} ms`
  return shortReason(p.error) || '失败'
}

/** 失败原因的短写法：经中转的以「经中转连接网易失败：」开头，组里已经写着是哪条出口，去掉前缀。 */
export function shortReason(reason: string): string {
  return reason.replace(/^经中转连接网易失败[：:]\s*/, '')
}
