import { nowSeconds } from '@/api/clock'
import { ApiError, apiFetch, withReauth } from '@/api/http'
import { sampleForbidden, samplePrincipal, sampleRequireStepUp, sampleResponse, sampleViewer, usesBackendAuth } from '@/api/sample'
import { accountLabel } from '@/fixtures/accounts'
import { disputeView, listDisputes, resolveDisputes as resolveSampleDisputes } from '@/fixtures/disputes'
import { PERIODS } from '@/fixtures/periods'
import { addDays, dayOf } from '@/lib/bjtime'
import type { DisputeQuery, FlowDispute, ResolveDisputesInput, ResolveDisputesResult } from '@/types/flow'

/*
 * 流水争议（internal/api/routes_disputes.go）：重拉时网易给的某一天比库里少，库里的值保留、记一条争议（只算争议、不算缺失），
 * 等人裁决。没裁决的拦默认计算。
 *
 * 列出要 income.manage 或 income.view.all；裁决要 income.manage，并且要先完成身份确认（403 reauth_required，什么都没改）：
 * 请求层弹出、确认后原样重发。
 *
 * 开发服务器上选了示例身份时（见 api/sample.ts）改用示例数据（src/fixtures/disputes.ts），那些分支都写成
 * `if (import.meta.env.DEV && !usesBackendAuth())`：生产构建里条件是常量 false，整段连同示例数据被删掉。
 */

type Options = { signal?: AbortSignal }

/**
 * GET /api/flow/disputes：按网易账号、平台（手机版在前）、组件、日期排。默认只列没裁决的（status=open）。
 * period_id 是这个结算期的日期（含两端），与 from、to 一起给时取交集。
 */
export async function fetchDisputes(query: DisputeQuery, options: Options = {}): Promise<FlowDispute[]> {
  if (import.meta.env.DEV && !usesBackendAuth()) return sampleResponse(() => sampleList(query))
  return apiFetch<FlowDispute[]>('/api/flow/disputes', {
    query: {
      period_id: query.period_id,
      account_id: query.account_id,
      component_id: query.component_id,
      platform: query.platform,
      from: query.from,
      to: query.to,
      status: query.status,
    },
    signal: options.signal,
  })
}

/**
 * POST /api/flow/disputes/resolve：在一个事务里裁决选中的、还没裁决的争议。keep 保留库里的（这一天重新算拉全），
 * accept 采用上游的（写进上游的值和它的取数时刻）。回答裁决了的每一条和那一天流水的前后值。
 * seen 必须带：预览时看到的每一条的编号和版本；选中的、此刻还没裁决的各条和它对不上时整组不做，409 dispute_changed，
 * 错误体的 current 是此刻的各条（disputesChangedOf 取出来；为空表示选中的已经全部了结）。
 * kind 为 untrusted（相邻日不可信）的只能 accept：keep 选中了它回 400 bad_decision。keep 之前，选中的争议所在的「组件 × 平台」
 * 要在候选值那一次之后拉到过它能拉到的最后一天（还在作品列表里的拉到今天，已消失的补拉到消失那天），否则 409 keep_needs_pull
 * （detail 按差什么分类写成一句：先拉到今天、已消失先补拉到某天、账号已停用、已设跳过拉取；原样显示；什么都没改）。
 * 400 bad_selection（什么都没选）、400 invalid_input（给了组件没给平台、seen 为空等）、404 not_found（给的组件在这个平台上没有作品）、
 * 403 reauth_required。
 */
export async function resolveDisputes(input: ResolveDisputesInput): Promise<ResolveDisputesResult> {
  if (import.meta.env.DEV && !usesBackendAuth()) return withReauth(() => sampleResponse(() => sampleResolve(input)))
  return apiFetch<ResolveDisputesResult>('/api/flow/disputes/resolve', { method: 'POST', body: input })
}

/** 409 dispute_changed 的错误体里此刻的各条（current）；不是这个错误、或者没带时为 null。 */
export function disputesChangedOf(error: unknown): FlowDispute[] | null {
  if (!(error instanceof ApiError) || error.code !== 'dispute_changed') return null
  const current = error.body?.current
  return Array.isArray(current) ? (current as FlowDispute[]) : []
}

// ───────────────────────── 示例身份下的行为（只在开发服务器上）─────────────────────────

function sampleList(query: DisputeQuery): FlowDispute[] {
  const { permissions } = sampleViewer()
  if (!permissions.has('income.manage') && permissions.scope('income.view') !== 'all') sampleForbidden()
  let from = query.from
  let to = query.to
  if (query.period_id !== undefined) {
    const period = PERIODS.find((p) => p.id === query.period_id)
    if (!period) throw new ApiError(404, 'not_found', '结算期不存在')
    if (from === undefined || from < period.start_day) from = period.start_day
    if (to === undefined || to > period.end_day) to = period.end_day
  }
  return listDisputes({
    accountId: query.account_id,
    componentId: query.component_id,
    platform: query.platform,
    from,
    to,
    openOnly: query.status !== 'all',
  }).map((d) => disputeView(d, accountLabel))
}

/**
 * 409 keep_needs_pull 的说明（同 flow.KeepNeedsPullError.Describe）：按差什么分类，各类之间用「；」连成一句，同一类超过 5 条写「等 N 条」，
 * 每条后面括号里写哪几天没在候选值之后重新拉过。示例里只有「还没拉到今天」这一类。
 */
function keepNeedsPullText(list: readonly Parameters<typeof disputeView>[0][]): string {
  const today = dayOf(nowSeconds())
  const parts = list.slice(0, 5).map((d) => {
    const view = disputeView(d, accountLabel)
    // 被争议那天的后一天到今天都没在候选值之后重新拉过（示例里整段都没拉）；只缺一天时只写那一天
    const next = addDays(d.day, 1)
    const gap = next >= today ? today : `${next} 至 ${today}`
    return `${view.component_name || view.item_id} ${d.platform === 'pc' ? '电脑版' : '手机版'} ${d.day}（${gap} 没重新拉过）`
  })
  if (list.length > 5) parts.push(`等 ${list.length} 条`)
  return `先拉到今天再保留：${parts.join('、')}`
}

function sampleResolve(input: ResolveDisputesInput): ResolveDisputesResult {
  if (!sampleViewer().permissions.has('income.manage')) sampleForbidden()
  sampleRequireStepUp()
  if ((input.component_id === undefined) !== (input.platform === undefined)) {
    throw new ApiError(400, 'invalid_input', '组件和平台要一起给')
  }
  if (input.component_id === undefined && (input.from !== undefined || input.to !== undefined)) {
    throw new ApiError(400, 'invalid_input', '日期要和组件、平台一起给')
  }
  if (input.seen.length === 0) throw new ApiError(400, 'invalid_input', 'seen 不能为空')
  const seen = new Map<number, number>()
  for (const v of input.seen) {
    if (seen.has(v.id)) throw new ApiError(400, 'invalid_input', 'seen 里的编号重复')
    seen.set(v.id, v.version)
  }
  const { user } = samplePrincipal()
  const out = resolveSampleDisputes(
    { ids: input.ids, batch: input.batch, componentId: input.component_id, platform: input.platform, from: input.from, to: input.to },
    input.decision,
    { id: user.id, name: user.display_name },
    nowSeconds(),
    seen,
  )
  if (out === 'empty') throw new ApiError(400, 'bad_selection', '没有选要裁决的争议')
  if ('badDecision' in out) throw new ApiError(400, 'bad_decision', `选中的里有相邻日不可信的争议（${out.badDecision}），只能采用上游的`)
  if ('needsPull' in out) throw new ApiError(409, 'keep_needs_pull', keepNeedsPullText(out.needsPull))
  if ('changed' in out) {
    const current = out.changed.map((d) => disputeView(d, accountLabel))
    const detail = '选中的流水争议已有变化，未裁决'
    throw new ApiError(409, 'dispute_changed', detail, null, { code: 'dispute_changed', detail, current })
  }
  return {
    resolved: out.map((r) => ({
      ...disputeView(r.dispute, accountLabel),
      before: r.before,
      after: r.after,
      complete_before: r.complete_before,
      complete_after: r.complete_after,
    })),
  }
}
