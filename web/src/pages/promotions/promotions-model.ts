import { matchesQuery } from '../../components/app/search.ts'
import { addDays, dayOf } from '../../lib/bjtime.ts'
import type { PromotionApplication, PromotionItem, PromotionSnapshot, PromotionWeek } from '../../types/promotions.ts'

type Tag = { label: string; tone: 'ok' | 'warn' | 'bad' | 'neutral' }

// 「不可申请」是网易给的事实，用中性色；读不出来的分开写是什么读不出来（协议、余量），不笼统写「待核实」。
export function weekStatus(snapshot: Pick<PromotionSnapshot, 'resource_position' | 'agreement_required'>, week: PromotionWeek): Tag {
  if (!week.permit) return { label: '不可申请', tone: 'neutral' }
  if (!snapshot.resource_position) return { label: '未找到申请位', tone: 'bad' }
  if (snapshot.agreement_required) return { label: '待确认协议', tone: 'warn' }
  if (week.remaining === 0) return { label: '名额已用完', tone: 'neutral' }
  if (snapshot.agreement_required === null) return { label: '协议未知', tone: 'warn' }
  if (week.remaining === null) return { label: '余量未知', tone: 'warn' }
  return { label: '可申请', tone: 'ok' }
}

export function itemStatus(item: PromotionItem): Tag {
  if (item.reject_reason) return { label: '受限', tone: 'bad' }
  return { label: '可申请', tone: 'ok' }
}

export type ItemRow = PromotionItem & { appliedWeeks?: string }

// 候选列表是手机版的。按完整作品 ID 对应，不能把同名作品或电脑版的申请误标到这里。
export function itemsWithWeeks({ weeks, items, applications }: Pick<PromotionSnapshot, 'weeks' | 'items' | 'applications'>): ItemRow[] {
  const applied = new Map<string, Set<number>>()
  for (const r of applications) {
    if (r.platform !== 'pe' || !r.item_id) continue
    const dates = applied.get(r.item_id) ?? new Set<number>()
    dates.add(r.start_time)
    applied.set(r.item_id, dates)
  }
  return items.map((item) => {
    const dates = applied.get(item.item_id)
    const labels = weeks.filter((w) => dates?.has(w.start_time)).map((w) => dayOf(w.start_time))
    return labels.length ? { ...item, appliedWeeks: labels.join('、') } : item
  })
}

const POSITIONS = new Map([
  ['resourcecenter', '资源中心'], ['componentcenter', '模组中心'], ['pegamebanner', '网络游戏'],
  ['wonderfulworld', '精彩世界'], ['gamecenter', '游戏中心'], ['popupwindow', '首屏弹窗'],
  ['hotitem_new_game', '近期推荐 · 新服'], ['hotitem_activity', '近期推荐 · 活动'], ['fansplateform', '发烧平台'],
])

export function positionLabel(row: PromotionApplication) {
  return POSITIONS.get(row.position_name) ?? (row.position_name || (row.position_id ? '位置 ' + row.position_id : '未知位置'))
}

// 普通位置展示七天。特殊位置仅显示官网给出的起点，不把月度和双周档期误标为一周。
export function displayPeriod(row: PromotionApplication) {
  const start = dayOf(row.start_time)
  if (['12', '13', '14'].includes(row.position_id)) return start + ' 起'
  return daySpan(row.start_time)
}

export function daySpan(start: number) {
  const from = dayOf(start)
  const to = addDays(from, 6)
  return from + ' 至 ' + (from.slice(0, 4) === to.slice(0, 4) ? to.slice(5) : to)
}

export function applicationStatus(row: PromotionApplication, now: number): Tag {
  switch (row.status) {
    case 'init': return { label: '初始状态', tone: 'neutral' }
    case 'reviewing_1': return { label: '待一审', tone: 'warn' }
    case 'reviewing_2': return { label: '待二审', tone: 'warn' }
    case 'reviewing':
    case 'accept': return { label: '审核中', tone: 'warn' }
    case 'to_modify': return { label: '待更正', tone: 'warn' }
    case 'unselected': return { label: row.start_time + 604800 <= now && !['12', '13', '14'].includes(row.position_id) ? '未入选' : '替补', tone: 'neutral' }
    case 'reject': return { label: '审核未通过', tone: 'bad' }
    case 'ready':
      if (row.start_time > now) return { label: '待上线', tone: 'ok' }
      if (['12', '13', '14'].includes(row.position_id)) return { label: '已入选', tone: 'ok' }
      return row.start_time + 604800 > now ? { label: '展示中', tone: 'ok' } : { label: '展示完成', tone: 'neutral' }
    case 'auto_offline': return { label: '自动下线', tone: 'neutral' }
    case 'force_offline': return { label: '强制下线', tone: 'bad' }
    case 'cancel': return { label: '已取消', tone: 'neutral' }
    default: return { label: row.status ? '未识别 · ' + row.status : '未识别', tone: 'warn' }
  }
}

// status：'all' 全部，或网易的状态值（记录页的「待更正」筛 to_modify）。
export function filterApplications(list: readonly PromotionApplication[], start: number | null, platform: string, query: string, now: number, status = 'all') {
  return list.filter((r) => (start === null || r.start_time === start) && (platform === 'all' || r.platform === platform) && (status === 'all' || r.status === status)
    && matchesQuery(query, r.item_name, r.item_id, r.application_id, positionLabel(r), applicationStatus(r, now).label, dayOf(r.start_time)))
}

