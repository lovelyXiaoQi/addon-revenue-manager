import { NOW } from '@/fixtures/now'
import { dayOf, startOfDay } from '@/lib/bjtime'
import { copyReadiness, weekCopy } from '@/lib/promotion-copy'
import type { ApplicationApproval, ApplicationReview, Material, MaterialSave, MaterialSummary, OperationAction, PlanRow, PromotionOperation, PromotionRule, PromotionSnapshot, ReviewTarget } from '@/types/promotions'

export const exampleAccounts = [{ id: 1, label: '青岚工坊' }, { id: 2, label: '栖云工作室' }]

const namesOf = (id: number) => id === 1 ? ['山海行旅', '冬野小屋', '星港列车', '雾林手记', '林间慢车', '深海探险', '月光温室', '云海天梯', '霜林小径', '沙漠驿站'] as const : ['浮空庭院', '城堡历险'] as const
function examples(id: number) {
  return namesOf(id).map((item_name, i) => ({
    item_id: '46000000000000000' + id + i,
    item_name,
    status: i === 2 ? 'init' : 'online',
    reject_reason: i === 2 ? '作品未上架' : i === 3 ? '评分数量不足' : '',
  }))
}

const rank = (r: PlanRow) => r.state !== 'selected' ? 2 : r.mode === 'priority' ? 0 : 1

export function examplePromotions(id: number): PromotionSnapshot {
  const start = startOfDay('2026-12-21')
  const names = namesOf(id)
  const items = examples(id)
  const local = exampleOperations(id)
  const applied = local.filter((op) => op.state === 'done')
  const result = {
    account_id: id, fetched_at: NOW, agreement_required: false, resource_position: true, weekly_limit: 5,
    weeks: [0, 1, 2].map((i) => {
      const used = (i === 0 && id === 1 ? 2 : 0) + applied.filter((op) => op.start_time === start + i * 604800).length
      const permit = id === 1 || i > 0
      return { start_time: start + i * 604800, permit, reason: permit ? '' : '本周暂不可申请', recent_records: used > 0, used, remaining: 5 - used }
    }),
    applications: id === 1 ? Array.from({ length: 32 }, (_, i): PromotionSnapshot['applications'][number] => {
      const pc = i % 2 === 1
      return {
        application_id: 'example' + i, platform: pc ? 'pc' : 'pe',
        item_id: pc ? '5600000000000000011' : '4600000000000000010', item_name: names[pc ? 1 : 0],
        position_id: pc ? '4' : '6', position_name: pc ? 'componentcenter' : 'resourcecenter',
        start_time: start - Math.floor(i / 2) * 604800,
        apply_time: NOW - Math.floor(i / 2) * 604800 - i * 300,
        status: ['reviewing', 'to_modify', 'ready', 'unselected'][i % 5] ?? 'reject',
      }
    }) : [],
    items,
  }
  for (const op of applied) result.applications.unshift({
    application_id: op.application_id, item_id: op.item_id, item_name: op.item_name, platform: 'pe',
    position_id: '6', position_name: 'resourcecenter', status: 'reviewing', start_time: op.start_time, apply_time: op.sent_at,
  })
  const rule = rules[id] ?? { version: 0, weekly_cap: 5, lead_weeks: 2, weekday: 1, run_time: '10:00' }
  const thisStart = start + (rule.lead_weeks - 2) * 604800
  const nextStart = thisStart + 604800
  const weeks = [...new Set([...result.weeks.map((w) => w.start_time), thisStart, nextStart])]
  const plans = weeks.map((start_time) => {
    const w = result.weeks.find((week) => week.start_time === start_time)
    // 和服务端一样：还有未了结的申请（进行中、等确认、结果不明）时每一周都挡住。
    const held = local.some((op) => !['done', 'failed', 'cancelled'].includes(op.state))
    const blocked = held ? '该开发者有未了结的申请' : w ? w.reason : '网易未开放该展示周'
    const used = w?.used ?? 0
    const capacity = blocked ? null : Math.max(0, rule.weekly_cap - used)
    const rows = items.map((_, i): PlanRow => {
      const m = exampleMaterial(id, id * 100 + i)
      const why = items[i]?.reject_reason
      const missing = weekCopy(m, dayOf(start_time)).missing
      if (!m.image) missing.unshift('缺宣传图')
      else if (!m.image_confirmed) missing.unshift('宣传图未确认')
      const already = (id === 1 && start_time === start && i < 2) || applied.some((op) => op.component_id === m.component_id && op.start_time === start_time)
      const reasons = already ? ['该组件在目标展示周已有申请'] : why ? [why] : !m.version ? ['尚未配置素材'] : m.mode === 'off' ? ['不参与'] : missing
      return { component_id: m.component_id, item_id: m.item_id, item_name: m.name, version: m.version, mode: m.mode,
        last_applied: id === 1 && i < 2 ? NOW - 300 * i : 0, state: already ? 'applied' : reasons.length ? 'skipped' : blocked ? 'blocked' : 'selected',
        rank: 0, reasons: reasons.length ? reasons : blocked ? [blocked] : [i < 2 ? '按上次申请时间轮换' : '从未申请'] }
    })
    rows.sort((a, b) => rank(a) - rank(b) || a.last_applied - b.last_applied)
    let n = 0
    for (const row of rows) {
      if (row.state !== 'selected') continue
      row.rank = ++n
      if (n > (capacity ?? 0)) {
        row.state = 'reserve'
        row.reasons.push('本周可新增 ' + capacity + ' 件')
      }
    }
    const run_at = start_time - (7 * rule.lead_weeks - rule.weekday + 1) * 86400 + Number(rule.run_time.slice(0, 2)) * 3600 + Number(rule.run_time.slice(3)) * 60
    return { start_time, run_at, blocked, used, capacity, selected: Math.min(n, capacity ?? 0), reserve: Math.max(0, n - (capacity ?? 0)), recent_records: used > 0, rows }
  })
  return { ...result, preview: { rule, this_start: thisStart, next_start: nextStart, plans } }
}

const materials: Record<number, Material[]> = {}
const images: Record<string, string> = {}
const rules: Record<number, PromotionRule> = {}

export function exampleMaterial(account: number, component: number, version = 0): Material {
  const versions = materials[component] ?? []
  const stored = version ? versions.find((m) => m.version === version) : versions.at(-1)
  if (stored) return stored
  const i = component - account * 100
  const item = examples(account)[i]
  const ready = i !== 2 && i !== 3 && i !== 9
  return {
    component_id: component, item_id: item?.item_id ?? '', name: item?.item_name ?? '', version: ready ? 1 : 0,
    mode: ready ? (i === 4 ? 'priority' : 'rotate') : 'off', updated_at: ready ? NOW - 7000 : 0,
    week_scope: 'every', valid_from: '', valid_until: '', overrides: [], image_confirmed: ready,
    image: ready ? { sha256: 'example', format: 'png', size: 135700, width: 940, height: 450 } : undefined,
    feature: ready ? '沿着山路探索不同地形，收集材料建造小屋。' : '', activity: ready ? '本周暂无活动。' : '',
    update: ready ? '本周无计划更新。' : '', extra: '',
  }
}

export function exampleLibrary(account: number): MaterialSummary[] {
  return examples(account).map((_, i) => {
    const m = exampleMaterial(account, account * 100 + i)
    return { ...m, has_image: !!m.image, ...copyReadiness(m, !!m.image) }
  })
}

export function exampleBanner(account: number, component: number, version: number, original = false) {
  const saved = images[component + '/' + version]
  if (saved) {
    const m = exampleMaterial(account, component, version)
    if (original || !m.crop || !m.source_image) return saved
    const { x, y, width, height } = m.crop
    return 'data:image/svg+xml;charset=utf-8,' + encodeURIComponent(`<svg xmlns="http://www.w3.org/2000/svg" width="${width}" height="${height}" viewBox="${x} ${y} ${width} ${height}"><image href="${saved}" width="${m.source_image.width}" height="${m.source_image.height}"/></svg>`)
  }
  const title = exampleMaterial(account, component, version).name
  const svg = `<svg xmlns="http://www.w3.org/2000/svg" width="940" height="450"><rect width="940" height="450" fill="#253c56"/><circle cx="724" cy="110" r="57" fill="#ffdb99"/><path d="M0 363L270 231L384 318L640 140L940 354V450H0" fill="#497579"/><path d="M0 346L196 270L450 407L801 209L940 281V450H0" fill="#19333f"/><text x="64" y="180" font-size="74" font-weight="bold" fill="white">${title}</text></svg>`
  return 'data:image/svg+xml;charset=utf-8,' + encodeURIComponent(svg)
}

export function saveExampleMaterial(account: number, component: number, input: MaterialSave, picked?: { file: File; url: string; width: number; height: number }) {
  const prev = exampleMaterial(account, component, input.image_version)
  const version = input.version + 1
  const source = input.image_action === 'remove' ? undefined : picked ? {
    sha256: 'example', format: picked.file.type === 'image/png' ? 'png' as const : 'jpeg' as const, size: picked.file.size, width: picked.width, height: picked.height,
  } : prev.source_image ?? prev.image
  const crop = input.crop ?? (input.image_action === 'keep' ? prev.crop : undefined)
  const image = source && crop ? { ...source, width: crop.width, height: crop.height } : source
  const next = { ...prev, ...input, version, updated_at: NOW, image, crop, source_image: crop ? source : undefined }
  if (image) images[component + '/' + version] = picked?.url ?? exampleBanner(account, component, prev.version, true)
  ;(materials[component] ??= []).push(next)
  return next
}

export function saveExampleRule(id: number, input: PromotionRule) {
  rules[id] = { ...input, version: input.version + 1 }
  return rules[id]
}

const operations: PromotionOperation[] = []
const tickets = new Map<string, { review: ApplicationReview; id: string }>()
let sequence = 0
// 核对单的有效期（秒）。示例数据的时钟停在 NOW 不走，走查倒计时和过期时用 exampleReviewTtl 把它调短。
let reviewTtl = 600

export function exampleReviewTtl(seconds: number) {
  reviewTtl = seconds
}

export function exampleOperations(account: number) {
  return operations.filter((op) => op.account_id === account)
}

export function exampleReview(account: number, target: ReviewTarget): ApplicationReview {
  const op = 'operation_id' in target ? exampleOperations(account).find((o) => o.id === target.operation_id) : target
  if (!op) throw new Error('申请不存在')
  const repeat = 'operation_id' in target
  const scheduled = 'scheduled_at' in op && typeof op.scheduled_at === 'number' ? op.scheduled_at : undefined
  const m = exampleMaterial(account, op.component_id, op.version)
  const { preview } = examplePromotions(account)
  const week = preview.plans.find((w) => w.start_time === op.start_time)
  if (!week || (!repeat && !week.rows.some((r) => r.component_id === op.component_id &&
    (r.state === 'selected' || (scheduled && r.state === 'reserve' && week.capacity))))) throw new Error('不在拟申请名单内')
  const copy = weekCopy(m, dayOf(week.start_time))
  const ticket = String(++sequence)
  const review: ApplicationReview = {
    scheduled_at: scheduled,
    account_id: account, label: exampleAccounts.find((a) => a.id === account)?.label ?? '', component_id: m.component_id,
    item_id: m.item_id, item_name: m.name, version: m.version, start_time: week.start_time, image_sha256: '',
    activity: copy.activity, feature: m.feature, update: copy.update, extra: m.extra, used: week.used, weekly_cap: preview.rule.weekly_cap,
    recent_tip: week.recent_records ? '近期已有手机版推广申请，后续申请的成功率可能降低。' : '',
    repeat_tip: repeat ? '本账号在这个推广周期已有申请，继续申请可能降低成功率。' : '', expires_at: NOW + reviewTtl, ticket,
  }
  tickets.set(ticket, { review, id: repeat ? target.operation_id : 'demo-' + ticket })
  return review
}

export function exampleSubmit(account: number, input: ApplicationApproval): PromotionOperation {
  const key = tickets.get(input.ticket)
  if (!key || key.review.account_id !== account) throw new Error('核对单已失效')
  const { review: r, id } = key
  const prev = operations.find((op) => op.id === id)
  if (prev && (!r.repeat_tip || prev.state !== 'confirm')) return prev
  const wait = !!r.recent_tip && !r.repeat_tip
  const op: PromotionOperation = {
    id, account_id: account, automatic: false, scheduled_at: r.scheduled_at, item_id: r.item_id, item_name: r.item_name, component_id: r.component_id,
    version: r.version, start_time: r.start_time, attempt: prev ? 2 : 1, state: wait ? 'confirm' : 'done',
    reason: wait ? '本周期已有申请，继续申请可能降低成功率。' : '已核对示例申请', application_id: wait ? '' : 'example-' + id,
    created_at: NOW, sent_at: NOW, updated_at: NOW, expires_at: r.expires_at, receipt_conflict: false, release_at: 0,
  }
  if (prev) Object.assign(prev, op)
  else operations.unshift(op)
  return op
}

export function exampleAction(account: number, id: string, action: OperationAction) {
  const op = exampleOperations(account).find((x) => x.id === id)
  if (!op) throw new Error('申请不存在')
  if (action === 'cancel') {
    op.state = 'cancelled'
    op.reason = '已取消继续申请'
  }
  return op
}
