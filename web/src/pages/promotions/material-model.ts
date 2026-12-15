import { matchesQuery } from '../../components/app/search.ts'
import { addDays, isDay, weekdayOf } from '../../lib/bjtime.ts'
import type { Material, MaterialDraft, MaterialSave, MaterialSummary, Participation, PlanRow, PlanState, PromotionPreview } from '../../types/promotions.ts'

export const MODE_NAMES: Record<Participation, string> = { priority: '优先', rotate: '轮换', off: '不参与' }

// 排在名额外的叫「备选」，和网易记录里的「替补」（未入选）分开；整周被挡住的行是「不可申请」，原因列写清楚。
export const PLAN_STATES: Record<PlanState, { label: string; tone: 'ok' | 'warn' | 'neutral' | 'bad' }> = {
  selected: { label: '拟申请', tone: 'ok' },
  reserve: { label: '备选', tone: 'warn' },
  applied: { label: '已申请', tone: 'neutral' },
  skipped: { label: '跳过', tone: 'neutral' },
  blocked: { label: '不可申请', tone: 'neutral' },
}

export function draftOf(m: Material): MaterialDraft {
  const { mode, feature, activity, update, extra, week_scope, valid_from, valid_until, overrides, image_confirmed } = m
  return { mode, feature, activity, update, extra, week_scope, valid_from, valid_until, overrides, image_confirmed }
}

// 保存总是基于打开时的最新版本做并发检查。载入旧版只复用其内容和图片，不回退版本号。
export function materialSave(current: Material, source: Material, draft: MaterialDraft, replace: boolean, removed: boolean): MaterialSave {
  const action = replace ? 'replace' : removed || !source.image ? 'remove' : 'keep'
  return {
    ...draft, version: current.version, item_id: current.item_id, image_action: action,
    overrides: draft.overrides.filter((w) => draft.week_scope === 'selected' || w.activity.trim() || w.update.trim()),
    image_version: action === 'keep' ? source.version : 0,
    image_confirmed: action !== 'remove' && draft.image_confirmed,
  }
}

export function draftProblem(d: MaterialDraft) {
  if (d.week_scope === 'selected' && !d.overrides.length) return '请至少选择一个展示周'
  if (d.week_scope === 'range' || d.valid_from || d.valid_until) {
    if (!isDay(d.valid_from) || !isDay(d.valid_until)) return '请填完整的适用日期'
    if (d.valid_from > d.valid_until) return '结束日期不能早于开始日期'
    if (addDays(d.valid_from, ((8 - weekdayOf(d.valid_from)) % 7) + 6) > d.valid_until) return '请至少包含一个周一至周日的完整展示周'
  }
  if (d.overrides.length > 26) return '每个版本最多设置 26 个展示周'
  const fields = [d.feature, d.activity, d.update, d.extra]
  const seen = new Set<string>()
  for (const w of d.overrides) {
    if (!isDay(w.week) || weekdayOf(w.week) !== 1) return '展示周起点必须是周一'
    if (seen.has(w.week)) return '同一个展示周只能填一份文案'
    seen.add(w.week)
    fields.push(w.activity, w.update)
  }
  for (const field of fields) {
    const normalized = field.replaceAll('\t', ' ').split(/\r\n?|\n/).map((v) => v.trim()).filter(Boolean).join('\n')
    if ([...normalized].length > 2000) return '每栏文案最多 2000 字'
    if (/[\p{Cc}\p{Cf}]/u.test(normalized.replaceAll('\n', ''))) return '文案含有不可见控制字符'
  }
  return null
}

// 素材编辑底栏只写缺什么：「缺：宣传图、模组特色」。缺项自带「缺」字的去掉，免得写成「缺：缺宣传图」。
export function missingLine(missing: readonly string[]) {
  return missing.length ? '缺：' + missing.map((v) => v.replace(/^缺/, '')).join('、') : ''
}

export function fileProblem(file: Pick<File, 'size' | 'name'>): string | null {
  if (!/\.(png|jpe?g)$/i.test(file.name)) return '宣传图只支持 PNG、JPG 或 JPEG'
  if (file.size <= 0 || file.size > 10 * 1024 * 1024) return '宣传图应为非空文件，最大 10 MB'
  return null
}

export function materialPeriod(m: MaterialSummary) {
  if (!m.version) return '—'
  if (m.week_scope === 'range') return m.valid_from + ' 至 ' + m.valid_until
  if (m.week_scope === 'selected') return '仅选 ' + m.weeks.length + ' 周'
  return '每周'
}

export function filterMaterials(items: MaterialSummary[], filter: string, q: string) {
  return items.filter((m) => {
    if (filter === 'missing' && (m.mode === 'off' || !m.missing.length)) return false
    if (filter === 'active' && m.mode === 'off') return false
    if (filter === 'off' && m.mode !== 'off') return false
    return matchesQuery(q, m.name, m.item_id, MODE_NAMES[m.mode], materialPeriod(m), ...m.weeks, ...m.missing)
  })
}

// state：'all' 全部，'active' 拟申请和备选（手机上默认只看这两种），其余是某一种状态。
export function filterPlan(rows: PlanRow[], state: string, q: string) {
  return rows.filter((row) => (state === 'all' || state === row.state || (state === 'active' && (row.state === 'selected' || row.state === 'reserve')))
    && matchesQuery(q, row.item_name, row.item_id, MODE_NAMES[row.mode], PLAN_STATES[row.state].label, ...row.reasons))
}

export type PlanSortKey = 'plan' | 'name' | 'mode' | 'last' | 'version'
const MODE_ORDER: Record<Participation, number> = { priority: 0, rotate: 1, off: 2 }

// 候选名单的排序取值。「本周安排」是服务端给的先后（先拟申请、备选，再已申请、跳过……），默认就按它；没申请过、没版本的排最后。
export function planSortValue(rows: readonly PlanRow[]) {
  const order = new Map(rows.map((r, i) => [r.item_id, i]))
  return (row: PlanRow, key: PlanSortKey): number | string | null => {
    switch (key) {
      case 'plan': return order.get(row.item_id) ?? null
      case 'name': return row.item_name
      case 'mode': return MODE_ORDER[row.mode]
      case 'last': return row.last_applied || null
      case 'version': return row.version || null
    }
  }
}

export function previewOutdated(preview: PromotionPreview, local: MaterialSummary[]) {
  const versions = new Map(preview.plans[0]?.rows.map((row) => [row.component_id, row.version]))
  return local.some((m) => m.version > (versions.get(m.component_id) ?? 0))
}
