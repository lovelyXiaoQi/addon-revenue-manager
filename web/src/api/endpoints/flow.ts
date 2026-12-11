import { nowSeconds } from '@/api/clock'
import { ApiError, apiDownload, apiFetch } from '@/api/http'
import { sampleForbidden, sampleResponse, sampleViewer, usesBackendAuth } from '@/api/sample'
import { ACCOUNTS, accountLabel } from '@/fixtures/accounts'
import { COMPONENTS, shareSetOn, visibleComponentIds, type ComponentRecord } from '@/fixtures/components'
import { withRecentDisputes } from '@/fixtures/disputes'
import { FLOW_ROWS, ZERO_TOTALS, addTotals, dailyFlow, sumFlow, syncStateOf } from '@/fixtures/flow'
import { buildFlowCsv, flowCsvFileName, type FlowExportRow } from '@/fixtures/flow-export'
import { dayOf, daysBetween, isDay } from '@/lib/bjtime'
import type { Platform } from '@/types/common'
import type { ComponentFlow, DayPoint, FlowQuery } from '@/types/flow'

/*
 * 流水（internal/api/routes_flow.go）。三个接口用同样的筛选条件，选中的是「能看的组件 × 要拉流水的平台」：
 * income.view.all 看全部组件，只有 .own 时只看与自己有关的（负责的、今天有分成的、单独授权的）；指定了看不到的、
 * 不存在的组件或账号，和「选中了但没有流水」一样回答（全 0 的序列、空列表、只有表头的 CSV）；跳过拉取的平台不算。
 * 都要 income.view.own 或 .all。日期不对（格式、先后、超过 366 天）是 400 invalid_input，detail 可以直接给人看。
 *
 * 这一组已经接上真接口。开发服务器上选了示例身份时（见 api/sample.ts）改用示例数据，
 * 那些分支都写成 `if (import.meta.env.DEV && !usesBackendAuth())`：生产构建里条件是常量 false，整段连同示例数据被删掉。
 * 拉取计划（设置、立即拉取）在 sync 那一组。
 */

type Options = { signal?: AbortSignal }

/** 查询参数：只带有值的项（接口不认空值）。 */
function params(query: FlowQuery) {
  return {
    from: query.from,
    to: query.to,
    component_id: query.component_id,
    platform: query.platform,
    account_id: query.account_id,
  }
}

/**
 * GET /api/flow/components?from&to[&component_id][&platform][&account_id]：每个选中的组件在这段时间的流水
 * （各平台分列，带拉取状态，加合计），按净钻石从多到少（相同的按组件 id）。没有流水的组件也列（全 0）；
 * 所有平台都跳过拉取的组件不列。
 */
export async function fetchComponentFlows(query: FlowQuery, options: Options = {}): Promise<ComponentFlow[]> {
  if (import.meta.env.DEV && !usesBackendAuth()) return sampleResponse(() => sampleComponentFlows(query))
  return apiFetch<ComponentFlow[]>('/api/flow/components', { query: params(query), signal: options.signal })
}

/**
 * GET /api/flow/daily?from&to[&component_id][&platform][&account_id]：每日序列，[from, to] 每天一项，没有数据补 0。
 * 不给 component_id 是能看的全部组件；不给 platform 是两个平台合计；给了 account_id 只算这个网易账号下的组件。
 */
export async function fetchFlowDaily(query: FlowQuery, options: Options = {}): Promise<DayPoint[]> {
  if (import.meta.env.DEV && !usesBackendAuth()) return sampleResponse(() => sampleDaily(query))
  return apiFetch<DayPoint[]>('/api/flow/daily', { query: params(query), signal: options.signal })
}

/** 导出得到的文件：浏览器里的地址和文件名。 */
export type FlowExportFile = {
  /** 下载时用的文件名：服务端给的「流水_2026-10-23_2026-11-21.csv」。 */
  file_name: string
  /** blob: 开头的地址（内容已经在浏览器里了），下载开始后由调用方释放（URL.revokeObjectURL）。 */
  url: string
}

/**
 * GET /api/flow/export?from&to[&component_id][&platform][&account_id]：导出 CSV（UTF-8 带 BOM，Excel 能直接打开）。
 * 每个「组件 × 平台」每天一行（只含有数字的日子），按日期、账号、组件、平台排；「作品 ID」是这个平台上的作品自己的 ID。
 *
 * 先把文件取回来再交给浏览器保存：会话失效（401 回登录页）、参数不对（400）、没权限（403）都抛 ApiError，
 * 由调用方给人看，不会把错误说明当成文件存下来。日期范围大时服务端要算一会儿，调用方要有进行中的样子。
 */
export async function exportFlow(query: FlowQuery, options: Options = {}): Promise<FlowExportFile> {
  if (import.meta.env.DEV && !usesBackendAuth()) {
    const text = await sampleResponse(() => sampleCsv(query))
    return {
      file_name: flowCsvFileName(query.from, query.to),
      url: URL.createObjectURL(new Blob([text], { type: 'text/csv;charset=utf-8' })),
    }
  }
  const file = await apiDownload('/api/flow/export', { query: params(query), signal: options.signal })
  return { file_name: file.fileName ?? `流水_${query.from}_${query.to}.csv`, url: URL.createObjectURL(file.blob) }
}

// ───────────────────────── 示例身份下的行为（只在开发服务器上）─────────────────────────

/** 一次查询最多跨几天（含两端），与 routes_flow.go 的 maxFlowDays 一致。 */
const MAX_FLOW_DAYS = 366

function badRequest(code: string, detail: string): never {
  throw new ApiError(400, code, detail)
}

/** 当前示例身份能看的组件（模拟服务端按 income.view 的数据范围过滤）。 */
function visibleIds(): Set<number> {
  const { permissions, memberId } = sampleViewer()
  const scope = permissions.scope('income.view')
  if (scope === 'none') sampleForbidden()
  return visibleComponentIds(scope, memberId, dayOf(nowSeconds()))
}

/** 日期范围的检查（flowRange）：格式、先后、最多 366 天。 */
function checkRange(query: Pick<FlowQuery, 'from' | 'to'>) {
  if (!isDay(query.from)) badRequest('invalid_input', '请求参数不正确：query.from')
  if (!isDay(query.to)) badRequest('invalid_input', '请求参数不正确：query.to')
  if (query.from > query.to) badRequest('invalid_input', '开始日期不能晚于结束日期')
  if (daysBetween(query.from, query.to) + 1 > MAX_FLOW_DAYS) badRequest('invalid_input', `日期范围不能超过 ${MAX_FLOW_DAYS} 天`)
}

type Selected = { component: ComponentRecord; platforms: Platform[] }

/** 按筛选条件和数据范围选出组件和平台（selectFlow）：组件按 id，平台手机版在前；一个平台都不剩的组件不要。 */
function select(query: FlowQuery): Selected[] {
  checkRange(query)
  const visible = visibleIds()
  const out: Selected[] = []
  for (const component of COMPONENTS) {
    if (!visible.has(component.id)) continue
    if (query.component_id !== undefined && component.id !== query.component_id) continue
    if (query.account_id !== undefined && component.account_id !== query.account_id) continue
    const platforms = component.platforms
      .filter((p) => !p.skip_sync && (query.platform === undefined || p.platform === query.platform))
      .map((p) => p.platform)
    if (platforms.length > 0) out.push({ component, platforms })
  }
  return out
}

/** 示例的拉取状态，带上最近 62 天没裁决的流水争议的天数。 */
function sampleSyncState(componentId: number, platform: Platform) {
  const state = syncStateOf(componentId, platform)
  return state && withRecentDisputes(state)
}

function sampleComponentFlows(query: FlowQuery): ComponentFlow[] {
  const range = { from: query.from, to: query.to }
  const rows: ComponentFlow[] = select(query).map(({ component, platforms }) => {
    const perPlatform = platforms.map((platform) => ({
      platform,
      totals: sumFlow({ componentIds: new Set([component.id]), platform, ...range }),
      sync: sampleSyncState(component.id, platform),
    }))
    return {
      component_id: component.id,
      name: component.name,
      item_id: component.item_id,
      account_id: component.account_id,
      account_label: accountLabel(component.account_id),
      platforms: perPlatform,
      totals: perPlatform.reduce((a, p) => addTotals(a, p.totals), ZERO_TOTALS),
      has_shares: (shareSetOn(component.id, range.to)?.entries.length ?? 0) > 0,
    }
  })
  return rows.toSorted((a, b) => b.totals.net_diamonds - a.totals.net_diamonds)
}

function sampleDaily(query: FlowQuery): DayPoint[] {
  const range = { from: query.from, to: query.to }
  const empty = dailyFlow({ componentIds: new Set(), ...range })
  return select(query)
    .flatMap(({ component, platforms }) =>
      platforms.map((platform) => dailyFlow({ componentIds: new Set([component.id]), platform, ...range })),
    )
    .reduce((total, series) => total.map((d, i) => ({ ...addTotals(d, series[i] ?? ZERO_TOTALS), day: d.day })), empty)
}

/** 在浏览器里按服务端同样的格式生成 CSV（示例数据模式下没有这个接口）。 */
function sampleCsv(query: FlowQuery): string {
  const selected = select(query)
  const accountOrder = new Map(ACCOUNTS.map((a) => [a.id, a.sort_order]))
  const rows: FlowExportRow[] = []
  for (const { component, platforms } of selected) {
    for (const platform of platforms) {
      const itemId = component.platforms.find((p) => p.platform === platform)?.item_id ?? component.item_id
      for (const row of FLOW_ROWS) {
        if (row.component_id !== component.id || row.platform !== platform || row.day < query.from || row.day > query.to) continue
        rows.push({
          ...row,
          account_id: component.account_id,
          account_label: accountLabel(component.account_id),
          account_order: accountOrder.get(component.account_id) ?? 0,
          component_name: component.name,
          item_id: itemId,
        })
      }
    }
  }
  return buildFlowCsv(rows)
}
