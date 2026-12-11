/*
 * 身份确认的排队（纯逻辑，node --test 直接加载；没有运行时依赖）。
 *
 * 高危的管理操作在这个会话最近没有确认过身份时，服务端回答 403 reauth_required，什么都没改（检查在事务里，回滚）。
 * 请求层收到它时请外壳弹出身份确认，确认成功后把原请求再发一次；取消时原请求以「已取消」结束。
 *
 * - 同时有几个请求撞上：共用一次弹窗，确认后各自重发，取消时一起结束。
 * - 弹窗的结果管到它之前发出的全部请求：请求发出之后、回答之前别处已经有了结果（它的回答是那之前算的），
 *   照最近一次的结果办，不再弹——确认了就直接重发，取消了就直接以「已取消」结束（迟到的 reauth_required 不会再弹一次）。
 * - 每个请求最多因身份确认重发一次：重发之后仍是 reauth_required 就交给调用方，不会一直弹。
 * - 重发之前核对发起请求时和现在登录的是不是同一个账号（另一个标签页换了身份）：不是就以「已取消」结束，不重发。
 * - 没有挂弹窗（设置页、登录页）：原样交出错误。
 * - 弹窗自己出错（抛出、拒绝）按取消算。
 * - 弹窗卸下（或换了一个）时，正在等它的请求都以「已取消」结束；卸下之后旧弹窗才给的回答不算数。
 */

/** 弹出身份确认：确认成功 resolve(true)，取消 resolve(false)。 */
export type ReauthPrompt = () => Promise<boolean>

export type ReauthGate = {
  /** 外壳挂上（或卸下：null）身份确认的弹窗。换掉或卸下时，正在等原来那个的请求都以「已取消」结束。 */
  setPrompt: (prompt: ReauthPrompt | null) => void
  /** 跑一次请求；撞上要身份确认的错误时请人确认，确认了再跑一次。 */
  run: <T>(attempt: () => Promise<T>) => Promise<T>
}

/** 正开着的一次弹窗：等它的请求共用 answer；settle 只认第一次。 */
type Asking = { answer: Promise<boolean>; settle: (ok: boolean) => void }

/** 占位（构造 Promise 时马上换成它的 resolve）。 */
const unset = (_ok: boolean): void => {}

export function createReauthGate(options: {
  /** 这个错误是不是「要先完成身份确认」。 */
  needsReauth: (error: unknown) => boolean
  /** 取消时原请求以它结束。 */
  cancelled: () => Error
  /** 现在登录的是谁（如账号 id）：请求开始时记下，重发之前再取一次，不一样就不重发。不给时不核对。 */
  identity?: () => unknown
}): ReauthGate {
  let prompt: ReauthPrompt | null = null
  /** 正开着的那一次弹窗；没有时为 null。 */
  let asking: Asking | null = null
  /** 弹窗有过几次结果（确认、取消都算）：请求发出时记下，回答时比一比就知道这期间有没有过结果。 */
  let decisions = 0
  /** 最近一次的结果。 */
  let lastOk = false

  const ask = (show: ReauthPrompt): Promise<boolean> => {
    if (asking) return asking.answer
    let resolve = unset
    const answer = new Promise<boolean>((r) => (resolve = r))
    const entry: Asking = {
      answer,
      settle: (ok) => {
        if (asking !== entry) return
        asking = null
        decisions += 1
        lastOk = ok
        resolve(ok)
      },
    }
    asking = entry
    // 就在这里调用（不排到之后的微任务里）：调用的一定是此刻挂着的弹窗，不会在它卸下之后才被叫起来
    let shown: Promise<boolean>
    try {
      shown = Promise.resolve(show())
    } catch {
      shown = Promise.resolve(false)
    }
    shown.then(
      (ok) => entry.settle(ok === true),
      () => entry.settle(false),
    )
    return answer
  }

  return {
    setPrompt(next) {
      if (next === prompt) return
      prompt = next
      // 原来的弹窗不在了：等它的请求不会再有人回答
      asking?.settle(false)
    },
    async run<T>(attempt: () => Promise<T>): Promise<T> {
      const seen = decisions
      const who = options.identity?.()
      const sameIdentity = () => options.identity === undefined || options.identity() === who
      try {
        return await attempt()
      } catch (error) {
        if (!options.needsReauth(error)) throw error
        if (!sameIdentity()) throw options.cancelled()
        let ok: boolean
        if (asking) ok = await asking.answer
        else if (decisions !== seen) ok = lastOk
        else if (prompt === null) throw error
        else ok = await ask(prompt)
        if (!ok || !sameIdentity()) throw options.cancelled()
        return attempt()
      }
    },
  }
}
