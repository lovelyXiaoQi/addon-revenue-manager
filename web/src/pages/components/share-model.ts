/*
 * 分成比例里不涉及 React 的部分：百分比与万分比的换算和校验、"这套比例从哪一期开始用"的推算、
 * 生效日期的默认值、历史上每一套用于哪些结算期。node --test 可以直接加载（运行时只用相对路径 + .ts 导入）。
 *
 * 结算口径：一期用哪套比例，只看这一期最后一天（结算日）
 * 那天生效的是哪一套，整期都按它算；计算结果会定格，之后再改比例不影响已经算过的期。
 */
import type { Bps, Day } from '@/types/common'
import type { ShareEntry, ShareSet } from '@/types/components'
import type { PeriodSummary } from '@/types/periods'

import { addDays, periodLabel, periodOfDay, periodRange, previousMonth, type YearMonth } from '../../lib/bjtime.ts'
import { formatMonthDay, formatSharePercent } from '../../lib/format.ts'

/** 一个组件的比例合计必须正好是这么多（100%）。 */
export const TOTAL_BPS = 10_000
/** 比例说明最多多少个字（catalog.SetShares）。 */
export const MAX_SHARE_NOTE = 200
/** 一套比例最多几位成员（catalog.SetShares）。 */
export const MAX_SHARE_ROWS = 50

// ───────────────────────── 百分比 ↔ 万分比 ─────────────────────────

export type ParsedPercent = { ok: true; bps: Bps } | { ok: false; error: string }

/** 全角数字和标点（中文输入法下常见）换成半角，去掉末尾的百分号。 */
function normalizePercent(text: string): string {
  return text
    .trim()
    .replace(/[０-９]/g, (d) => String.fromCharCode(d.charCodeAt(0) - 0xfee0))
    .replaceAll('．', '.')
    .replaceAll('。', '.')
    .replace(/\s*[%％]$/, '')
    .trim()
}

/**
 * 把输入框里的百分比解析成万分比（整数），说清楚哪里不对。只用整数运算：整数部分 × 100 + 小数部分（补足两位）。
 * 接受 40、40.5、33.33、40%、４０、40.；最多两位小数（0.01% = 1 个万分点，是后端能存的最小单位）。
 */
export function parsePercent(text: string): ParsedPercent {
  const s = normalizePercent(text)
  if (s === '') return { ok: false, error: '请填写比例' }
  const m = /^(\d+)(?:\.(\d*))?$/.exec(s)
  if (!m) return { ok: false, error: '比例要填数字，例如 40 或 12.5' }
  const whole = m[1] ?? ''
  const fraction = m[2] ?? ''
  if (fraction.length > 2) return { ok: false, error: '最多两位小数（0.01%）' }
  // 整数部分超过 3 位一定超过 100%，不必再算（也免得超出安全整数）
  if (whole.replace(/^0+/, '').length > 3) return { ok: false, error: '一位成员最多 100%' }
  const bps = Number(whole) * 100 + Number(fraction.padEnd(2, '0'))
  if (bps === 0) return { ok: false, error: '比例要大于 0；不参与分成的成员请去掉这一行' }
  if (bps > TOTAL_BPS) return { ok: false, error: '一位成员最多 100%' }
  return { ok: true, bps }
}

/** 万分比 → 输入框里的百分比：4000 → "40"，3350 → "33.5"，3333 → "33.33"，5 → "0.05"。 */
export function bpsToPercentText(bps: Bps): string {
  if (!Number.isSafeInteger(bps)) return ''
  const abs = Math.abs(bps)
  const whole = Math.floor(abs / 100)
  const cents = abs - whole * 100
  const sign = bps < 0 ? '-' : ''
  if (cents === 0) return `${sign}${whole}`
  return `${sign}${whole}.${String(cents).padStart(2, '0').replace(/0$/, '')}`
}

// ───────────────────────── 一套比例的各行 ─────────────────────────

/** 对话框里的一行：选的成员、输入的百分比原文。 */
export type ShareRow = { key: string; memberId: number | null; percent: string }

export type RowCheck = {
  memberError: string | null
  percentError: string | null
  /** 百分比解析得出的万分比；填得不对时为 null。 */
  bps: Bps | null
}

export type ShareCheck = {
  rows: RowCheck[]
  /** 填对了的各行合计（万分比）。 */
  total: Bps
  /** 还有几行没填好（成员或比例）。 */
  incomplete: number
  /** 可以提交：至少一行、每行都填好、成员不重复、合计正好 100%。 */
  ok: boolean
  /** ok 时提交给后端的各行。 */
  entries: { member_id: number; ratio_bps: Bps }[]
}

/** 逐行检查，并算出合计。同一位成员出现两次时，后出现的那一行报错。 */
export function checkShareRows(rows: readonly ShareRow[]): ShareCheck {
  const seen = new Set<number>()
  let total = 0
  let incomplete = 0
  const checks = rows.map((row): RowCheck => {
    let memberError: string | null = null
    if (row.memberId === null) memberError = '请选择成员'
    else if (seen.has(row.memberId)) memberError = '这位成员上面已经有了'
    else seen.add(row.memberId)
    const parsed = parsePercent(row.percent)
    const bps = parsed.ok ? parsed.bps : null
    if (bps !== null) total += bps
    if (memberError !== null || bps === null) incomplete++
    return { memberError, percentError: parsed.ok ? null : parsed.error, bps }
  })
  const ok = rows.length > 0 && rows.length <= MAX_SHARE_ROWS && incomplete === 0 && total === TOTAL_BPS
  const entries = ok
    ? rows.map((row, i) => ({ member_id: row.memberId ?? 0, ratio_bps: checks[i]?.bps ?? 0 }))
    : []
  return { rows: checks, total, incomplete, ok, entries }
}

/**
 * 合计那一行的说明：正好 100% 时是「合计 100%」；不是时说清差多少（多了也说）。
 * 还有没填好的行时，合计只算填好了的，并说明还有几行。
 */
const pct = (bps: Bps) => `${bpsToPercentText(bps)}%`

export function totalStatus(check: Pick<ShareCheck, 'total' | 'incomplete'>): { ok: boolean; text: string } {
  const { total, incomplete } = check
  // 一个比例都还没填好时，就说合计 0%，不必再数没填好的行
  const partial = incomplete > 0 && total > 0
  const head = partial ? `填好的 ${pct(total)}` : `合计 ${pct(total)}`
  const tail = partial ? `；还有 ${incomplete} 行没填好` : ''
  if (total === TOTAL_BPS) return { ok: incomplete === 0, text: `${head}${tail}` }
  if (total < TOTAL_BPS) return { ok: false, text: `${head}，还差 ${pct(TOTAL_BPS - total)}${tail}` }
  return { ok: false, text: `${head}，多了 ${pct(total - TOTAL_BPS)}${tail}` }
}

/** 「成员甲 40.00% · 成员乙 40.00%」（比例精确到 0.01%）。 */
export function describeEntries(entries: readonly ShareEntry[]): string {
  return entries.map((e) => `${e.member_name} ${formatSharePercent(e.ratio_bps)}`).join(' · ')
}

// ───────────────────────── 结算期 ─────────────────────────

export type PeriodSpan = { ym: YearMonth; label: string; start: Day; end: Day }

export function periodSpan(ym: YearMonth): PeriodSpan {
  const { start, end } = periodRange(ym)
  return { ym, label: periodLabel(ym), start, end }
}

/** 某一天所在的结算期。 */
export function periodSpanOfDay(day: Day): PeriodSpan {
  return periodSpan(periodOfDay(day))
}

const md = formatMonthDay

/** 「11-22 至 12-22」（年份已经在结算期的名字里）。 */
function spanText(span: PeriodSpan): string {
  return `${md(span.start)} 至 ${md(span.end)}`
}

// ───────────────────────── 这套比例从哪一期开始用 ─────────────────────────

export type EffectPlan = {
  date: Day
  /** 第一期用到它的结算期：生效日期所在的那一期（这一期的结算日不早于生效日期）。 */
  first: PeriodSpan
  /** 生效日期不是这一期的第一天：这一整期仍然都按它算。 */
  midPeriod: boolean
  /** 同一天已经有的那一套：保存后会被替换。 */
  replaces: ShareSet | null
  /** 生效日期之前最近的一套（在这之前的结算期用它）。 */
  previous: ShareSet | null
  /** 生效日期之后最近的一套：新的这套用到它开始为止。 */
  next: ShareSet | null
  /** 最后一期用到它的结算期；没有下一套时一直用下去（null）。 */
  last: PeriodSpan | null
  /** 下一套在第一期的结算日（含）之前就生效了：没有任何一期会用到这套。 */
  unused: boolean
}

/**
 * 推算一套生效日期为 date 的比例会用于哪些结算期。history 是这个组件已有的比例（顺序不限）；
 * 同一天的那套会被替换，不算作"下一套"。
 */
export function effectPlan(date: Day, history: readonly ShareSet[]): EffectPlan {
  const first = periodSpanOfDay(date)
  let previous: ShareSet | null = null
  let next: ShareSet | null = null
  let replaces: ShareSet | null = null
  for (const s of history) {
    if (s.effective_from === date) replaces = s
    else if (s.effective_from < date && (!previous || s.effective_from > previous.effective_from)) previous = s
    else if (s.effective_from > date && (!next || s.effective_from < next.effective_from)) next = s
  }
  let last: PeriodSpan | null = null
  let unused = false
  if (next) {
    // 下一套生效前一天所在的那一期：它的结算日早于下一套的生效日期才用新的这套，否则再往前一期
    const before = periodSpanOfDay(addDays(next.effective_from, -1))
    last = before.end < next.effective_from ? before : periodSpan(previousMonth(before.ym))
    unused = first.end >= next.effective_from
  }
  return { date, first, midPeriod: date > first.start, replaces, previous, next, last, unused }
}

export type PlanNote = {
  tone: 'neutral' | 'warn'
  text: string
  /** 一键改正：把生效日期改成这一天。 */
  fix?: { label: string; date: Day }
}

const ended = (p: Pick<PeriodSummary, 'end_day'>, today: Day) => p.end_day < today
/** 已经结束、还没算完、确实有要结算的东西（有流水或录过到账）的结算期。 */
const unsettled = (p: PeriodSummary, today: Day) => ended(p, today) && p.status !== 'settled' && p.progress.rows > 0

const periodName = (p: Pick<PeriodSummary, 'year' | 'month'>) => periodLabel({ year: p.year, month: p.month })

function joinPeriods(list: readonly PeriodSummary[]): string {
  return `${list.map(periodName).join('、')} 结算期`
}

type DescribeContext = {
  today: Day
  /** 已有的结算期（列表接口）；看不到时为 null，只按日期规则说。 */
  periods: readonly PeriodSummary[] | null
  /** 这个组件以前从没设过比例。 */
  firstTime: boolean
}

/**
 * 生效日期下面的实时说明，一条一句：从哪一期开始用（落在一期中间时说清整期都按它）、会不会被下一套盖住、
 * 会覆盖同一天的哪一套、哪些已经算过的期不会自动改；第一次设比例时，生效日期晚于哪些还没算完的期，
 * 那几期里这个组件的到账会留在公账。
 */
export function describePlan(plan: EffectPlan, context: DescribeContext): PlanNote[] {
  const { first, next, last } = plan
  const notes: PlanNote[] = []

  if (plan.unused && next) {
    notes.push({
      tone: 'warn',
      text: `无适用结算期：${next.effective_from} 起的一套在 ${first.label} 的结算日（${md(first.end)}）之前生效`,
    })
  } else {
    let until = ''
    if (next && last) {
      until =
        last.label === first.label
          ? ` · 只用于这一期（${next.effective_from} 起改按下一套）`
          : ` · 最后适用期 ${last.label}（${next.effective_from} 起改按下一套）`
    }
    notes.push({ tone: 'neutral', text: `首个适用期 ${first.label}（${spanText(first)}）${until}` })
    if (plan.midPeriod) {
      // 一期只按结算日那天生效的比例算：生效日期落在期中，这一整期都按它
      notes.push({
        tone: 'neutral',
        text: `${md(plan.date)} 在期中：${first.label} 整期（${md(first.start)} 起）都按这套，按结算日（${md(first.end)}）生效的比例算`,
      })
    }
  }

  if (plan.replaces) {
    notes.push({
      tone: 'warn',
      text: `将覆盖 ${plan.date} 的一套：${describeEntries(plan.replaces.entries)}`,
    })
  }

  const { periods, today } = context
  if (periods && !plan.unused) {
    // 这套会用到、而且已经算过（全部或一部分）的结算期：算好的结果不会自己变
    const calculated = periods
      .filter(
        (p) =>
          p.end_day >= plan.date &&
          (next === null || p.end_day < next.effective_from) &&
          p.progress.calculated > 0,
      )
      .toSorted((a, b) => (a.start_day < b.start_day ? -1 : 1))
    if (calculated.length > 0) {
      notes.push({
        tone: 'warn',
        text: `${joinPeriods(calculated)}已计算：重新计算后才改按这套`,
      })
    }
  }

  if (context.firstTime) {
    if (periods) {
      // 从没设过比例：结算日早于生效日期、还没算完的期里找不到生效的比例，这个组件的到账会留在公账
      const uncovered = periods
        .filter((p) => unsettled(p, today) && p.end_day < plan.date)
        .toSorted((a, b) => (a.start_day < b.start_day ? -1 : 1))
      const earliest = uncovered[0]
      if (earliest) {
        notes.push({
          tone: 'warn',
          text: `${joinPeriods(uncovered)}未算完、结算日早于生效日期：这个组件的到账进公账（生效日期不晚于 ${earliest.end_day} 才参与分成）`,
          fix: { label: `改成 ${earliest.start_day}`, date: earliest.start_day },
        })
      }
    }
  }
  return notes
}

// ───────────────────────── 服务端拒绝时写在哪儿 ─────────────────────────

export type ShareErrorField = 'rows' | 'date' | 'note' | 'form'

/**
 * 设比例被服务端拒绝时，说明写在对话框的哪个地方（catalog.SetShares 的代号）：
 * bad_ratios（没有成员、成员重复、某人的比例不对、合计不是 100%、成员不存在）→ 成员与比例下面；
 * bad_date → 生效日期下面；bad_notes → 说明下面；请求体格式不对（invalid_input「请求参数不正确：body.xxx」）按字段落；
 * 其余（组件不存在、没权限、服务器出错……）写在底部。
 */
export function shareErrorField(code: string, message: string): ShareErrorField {
  if (code === 'bad_ratios') return 'rows'
  if (code === 'bad_date') return 'date'
  if (code === 'bad_notes') return 'note'
  if (code === 'invalid_input') {
    if (message.includes('body.effective_from')) return 'date'
    if (message.includes('body.note')) return 'note'
    if (message.includes('body.entries')) return 'rows'
  }
  return 'form'
}

// ───────────────────────── 生效日期的默认值 ─────────────────────────

/**
 * 「调整比例」时生效日期的默认值：
 * - 已经有比例时：今天所在结算期的第一天——改比例一般是"从这一期起"，日期和实际效果（整期都按它）一致，
 *   不会让人以为是从今天才开始；已经有一套在这一期或以后生效时，默认就是那一套的日期（改的是它，会覆盖）。
 * - 第一次设比例时：还没算完的结算期里最早那一期的第一天——没设比例的这段时间它的到账都留在公账，
 *   默认让还没结算的期都能分到；已经算完的期本来就不受影响。看不到结算期时退回今天所在结算期的第一天。
 */
export function defaultEffectiveDate(input: {
  today: Day
  history: readonly ShareSet[]
  periods: readonly PeriodSummary[] | null
}): Day {
  const { today, history, periods } = input
  const current = periodSpanOfDay(today).start
  let latest: Day | null = null
  for (const s of history) if (latest === null || s.effective_from > latest) latest = s.effective_from
  if (latest !== null) return latest >= current ? latest : current
  let earliest: Day | null = null
  for (const p of periods ?? []) {
    if (unsettled(p, today) && (earliest === null || p.start_day < earliest)) earliest = p.start_day
  }
  return earliest !== null && earliest < current ? earliest : current
}

/** 默认填进去的各行：最新的一套（照着改）；第一次设比例时，有负责人就先给负责人 100%。 */
export function defaultShareRows(history: readonly ShareSet[], ownerId: number | null): ShareRow[] {
  let latest: ShareSet | null = null
  for (const s of history) if (!latest || s.effective_from > latest.effective_from) latest = s
  if (latest) {
    return latest.entries.map((e, i) => ({ key: `row-${i}`, memberId: e.member_id, percent: bpsToPercentText(e.ratio_bps) }))
  }
  return [{ key: 'row-0', memberId: ownerId, percent: ownerId === null ? '' : '100' }]
}

// ───────────────────────── 历史上每一套用于哪些结算期 ─────────────────────────

export type SetState = 'current' | 'upcoming' | 'replaced'

export type SetUsage = {
  state: SetState
  /** 适用的结算期：「2026-03 起」「2025-09 至 2026-02」「2026-12」；没有一期用到时为 null（「无适用结算期」）。 */
  first: string | null
  last: string | null
  /** 适用的结算期里已经算过分成的期数（给了结算期列表时才有，否则 null）。 */
  calculated: number | null
}

/** 适用期的一格：「2026-03 起」「2025-09 至 2026-02」「2026-12」「无适用结算期」。 */
export function usageText(u: Pick<SetUsage, 'first' | 'last'>): string {
  if (u.first === null) return '无适用结算期'
  if (u.last === null) return `${u.first} 起`
  return u.last === u.first ? u.first : `${u.first} 至 ${u.last}`
}

/**
 * 每一套的状态、适用的首末结算期和其中已经算过分成的期数。state：today 那天生效的是 current，还没到生效日期的是
 * upcoming，其余是 replaced。periods：已有的结算期（数已计算的期用；不给时 calculated 为 null）。
 */
export function setUsages(
  history: readonly ShareSet[],
  today: Day,
  periods?: readonly Pick<PeriodSummary, 'end_day' | 'progress'>[] | null,
): Map<number, SetUsage> {
  let current: ShareSet | null = null
  for (const s of history) {
    if (s.effective_from <= today && (!current || s.effective_from > current.effective_from)) current = s
  }
  const out = new Map<number, SetUsage>()
  for (const s of history) {
    const plan = effectPlan(
      s.effective_from,
      history.filter((h) => h.id !== s.id),
    )
    const state: SetState = s === current ? 'current' : s.effective_from > today ? 'upcoming' : 'replaced'
    // 用到它的结算期：结算日在它生效之后、下一套生效之前（与 describePlan 的判断相同）
    const calculated =
      periods && !plan.unused
        ? periods.filter(
            (p) => p.end_day >= plan.date && (plan.next === null || p.end_day < plan.next.effective_from) && p.progress.calculated > 0,
          ).length
        : periods
          ? 0
          : null
    out.set(s.id, {
      state,
      first: plan.unused ? null : plan.first.label,
      last: plan.unused ? null : (plan.last?.label ?? null),
      calculated,
    })
  }
  return out
}

/**
 * 删除一套之后会怎样（确认框里说）：之后那些结算期改按前一套，没有前一套时它们里这个组件的到账会留在公账。
 * 已经算过的结算期不受影响。
 */
export function deletionEffect(set: ShareSet, history: readonly ShareSet[]): string {
  const plan = effectPlan(
    set.effective_from,
    history.filter((h) => h.id !== set.id),
  )
  if (plan.unused) return '无适用结算期，删除不影响任何结算期。'
  const range = plan.last
    ? plan.last.label === plan.first.label
      ? `${plan.first.label} 结算期`
      : `${plan.first.label} 至 ${plan.last.label} 结算期`
    : `${plan.first.label} 结算期起`
  if (plan.previous) {
    return `删除后，${range}改按前一套（${plan.previous.effective_from} 起：${describeEntries(plan.previous.entries)}）计算。`
  }
  return `删除后，${range}没有生效的分成比例，未计算的期里这个组件的到账进公账。`
}

// ───────────────────────── 历史表的排序 ─────────────────────────

export type ShareHistorySortKey = 'from' | 'calculated' | 'created'

/** 历史表能排的列：生效日（默认新的在前）、已计算的期数（有结算期列表时才有）、设置的时刻。比例是几个人的结构，不排。 */
export function shareHistoryColumns(calculated: boolean) {
  return { from: 'desc', ...(calculated ? { calculated: 'desc' } : {}), created: 'desc' } as const satisfies Partial<Record<ShareHistorySortKey, 'asc' | 'desc'>>
}

export function shareHistorySortValue(set: ShareSet, key: ShareHistorySortKey, usage: SetUsage | undefined): string | number | null {
  switch (key) {
    case 'from':
      return set.effective_from
    case 'calculated':
      return usage?.calculated ?? null
    case 'created':
      return set.created_at
  }
}
