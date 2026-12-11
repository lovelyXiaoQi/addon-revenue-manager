/*
 * 写请求被限速（429 rate_limited）的说法和重试（纯函数，node --test 直接加载）。
 *
 * 服务端按登录会话给写请求限速：突发 30 个，之后每秒补 1 个（internal/api/ratelimit.go）。超了的请求在处理之前就被拒，
 * 什么都没改，响应带 retry_after（秒）。正常点按钮碰不到这个上限；碰到时要说清楚是「太频繁」而不是数据有问题，
 * 一次操作要连发好几个写请求的地方（调整顺序之类）按 retry_after 等一等再发同一个请求。
 */

/** 写请求被限速时给人看的说明：要等几秒，以及刚才这一下没有执行。 */
export function rateLimitedMessage(retryAfter: number | null): string {
  const wait = retryAfter !== null && retryAfter > 0 ? ` ${retryAfter} 秒后` : '稍等一下'
  return `操作太频繁，请${wait}再试。刚才这一下没有执行，数据没有任何改动。`
}

/** 服务端说要等太久（超过这么多秒）时不再自动等，把错误交给调用方。 */
export const RATE_LIMIT_MAX_WAIT = 30

/** 被限速的错误要等几秒再重发（至少 1 秒）；不是限速的错误、或者要等太久时为 null。 */
export function rateLimitWait(error: unknown): number | null {
  if (typeof error !== 'object' || error === null) return null
  const { code, retryAfter } = error as { code?: unknown; retryAfter?: unknown }
  if (code !== 'rate_limited') return null
  const wait = typeof retryAfter === 'number' && Number.isFinite(retryAfter) ? Math.max(1, Math.ceil(retryAfter)) : 1
  return wait > RATE_LIMIT_MAX_WAIT ? null : wait
}

const realSleep = (ms: number) => new Promise<void>((resolve) => setTimeout(resolve, ms))

/**
 * 跑一个写请求；撞上限速就按服务端说的秒数等一等，再发同一个请求（被限速的请求服务端没有处理，重发是安全的），
 * 最多重试 attempts 次。其余错误原样抛出。sleep 可以换成假的（测试用）。
 */
export async function retryWhenRateLimited<T>(
  run: () => Promise<T>,
  options: { attempts?: number; sleep?: (ms: number) => Promise<void> } = {},
): Promise<T> {
  const attempts = options.attempts ?? 3
  const sleep = options.sleep ?? realSleep
  for (let tried = 0; ; tried++) {
    try {
      return await run()
    } catch (error) {
      const wait = rateLimitWait(error)
      if (wait === null || tried >= attempts) throw error
      await sleep(wait * 1000)
    }
  }
}
