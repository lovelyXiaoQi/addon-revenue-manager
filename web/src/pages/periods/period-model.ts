/*
 * 结算期页面里不涉及 React 的部分：到账金额的输入、各行的状态、流水齐不齐、算过之后流水变没变、计算前的检查、
 * 改到账的预览、进度条四步、本期记录的文字、打款情况、新建结算期的预览。
 * node --test 可以直接加载（运行时只用相对路径 + .ts 导入）。
 */
import type { Day, Fen, Platform, UnixSeconds } from '@/types/common'
import type { ShareEntry } from '@/types/components'
import type {
  AccountRow,
  CoverageGap,
  MemberShare,
  Period,
  PeriodConfirm,
  PeriodDetail,
  PeriodEvent,
  PeriodProgress,
  PeriodSummary,
  PeriodSyncedEvent,
  PeriodSyncState,
  RecordRow,
} from '@/types/periods'
import type { SyncJobResult } from '@/types/sync'

import { nextMonth, periodLabel, periodOfDay, periodRange, settlementDay, type YearMonth } from '../../lib/bjtime.ts'
import { DELETED_ACCOUNT } from '../../lib/deleted.ts'
import { formatFen, formatMonthDay, formatNumber, formatSharePercent, formatShortDateTime, formatYuan, parseYuan } from '../../lib/format.ts'

// ───────────────────────── 到账金额的输入 ─────────────────────────

/** 到账金额的上限（与 ledger 的 maxFen 一致）：10 亿元。 */
export const MAX_BANK_FEN = 100_000_000_000

/** 备注最多多少个字（与 ledger.SetNotes 一致，按字符数，不按字节）。 */
export const MAX_NOTES_LENGTH = 500

export type ParsedAmount = { ok: true; fen: Fen } | { ok: false; error: string }

/** 全角数字和标点（中文输入法下常见）换成半角，去掉末尾的「元」。 */
function normalizeAmount(text: string): string {
  return text
    .trim()
    .replace(/[０-９]/g, (d) => String.fromCharCode(d.charCodeAt(0) - 0xfee0))
    .replaceAll('．', '.')
    .replaceAll('，', ',')
    .replace(/\s*元$/, '')
}

/**
 * 把输入框里的到账金额（元）解析成整数分，并说清楚哪里不对。全程整数运算（lib/format 的 parseYuan）。
 * 接受 6634.32、6,634.3、¥ 6634、６６３４．３２、6634.32元；0 是合法的（这个平台这期没有到账）。
 */
export function parseBankInput(text: string): ParsedAmount {
  const s = normalizeAmount(text)
  if (s === '') return { ok: false, error: '请填写到账金额' }
  const fen = parseYuan(s)
  if (fen === null) {
    if (/^[¥￥]?\s*-?[\d,]*\.\d{3,}$/.test(s)) return { ok: false, error: '最多两位小数' }
    return { ok: false, error: '格式应为 6634.32' }
  }
  if (fen < 0) return { ok: false, error: '不能是负数' }
  if (fen >= MAX_BANK_FEN) return { ok: false, error: `超出上限 ${formatYuan(MAX_BANK_FEN - 1)}` }
  return { ok: true, fen }
}

// ───────────────────────── 各行的状态 ─────────────────────────

/**
 * 「账号 × 平台」一行的状态：还没录入、已录入还没计算、已计算；没有流水也没录过的是 idle；没录到账、一钻都没有、
 * 又有拦计算的缺口或没裁决的争议的是 unverified（待核对：没拉全的日子里可能有流水）。算没算过看 calculated（计算时间
 * 可能是 0）。与 ledger.statusOf 的口径一致。
 */
export type BankState = 'missing' | 'unverified' | 'entered' | 'calculated' | 'idle'

export function bankState(row: Pick<AccountRow, 'bank_amount_fen' | 'calculated' | 'total_diamonds' | 'unverified'>): BankState {
  if (row.bank_amount_fen === null) {
    if (row.unverified) return 'unverified'
    return row.total_diamonds > 0 ? 'missing' : 'idle'
  }
  return row.calculated ? 'calculated' : 'entered'
}

export const BANK_STATE_TAG: Record<BankState, { tone: 'neutral' | 'ok' | 'warn'; label: string }> = {
  missing: { tone: 'warn', label: '待录入' },
  unverified: { tone: 'warn', label: '待核对' },
  entered: { tone: 'neutral', label: '待计算' },
  calculated: { tone: 'ok', label: '已计算' },
  idle: { tone: 'neutral', label: '无流水' },
}

/** 改一个已经算过的到账（全站界面规范第 6 节）：按定格的流水和比例重新分配，这一行仍是已计算。 */
export function bankEditEffect(label: string, fen: Fen): string {
  return `「${label}」将按定格的流水和比例，以新到账 ${formatYuan(fen)} 元重新分配。`
}

/** 重新计算（第 6 节）：换用现在的流水和结算日的比例，覆盖 n 项定格的结果。 */
export function recalcEffect(n: number): string {
  return `将用当前流水和结算日比例覆盖 ${n} 项定格结果，并更新成员应得和结余。`
}

/** 清除一个已经算过的到账：这一行的分成作废。 */
export const BANK_CLEAR_EFFECT = '将清除这一行的到账，并从各成员应得和结余中移除本行分成。'


const PLATFORM_LABEL: Record<Platform, string> = { pe: 'PE', pc: 'PC' }

export function platformLabel(platform: Platform): string {
  return PLATFORM_LABEL[platform]
}

/** 有两个平台的网易账号（文字里提到它时要带上平台）。 */
export function multiPlatformAccounts(accounts: readonly Pick<AccountRow, 'account_id'>[]): Set<number> {
  const seen = new Set<number>()
  const multi = new Set<number>()
  for (const a of accounts) {
    if (seen.has(a.account_id)) multi.add(a.account_id)
    seen.add(a.account_id)
  }
  return multi
}

/** 「账号 1 · PE」。 */
export function rowLabel(row: { account_label: string; platform: Platform }): string {
  return `${row.account_label} · ${platformLabel(row.platform)}`
}

/** 组件名；网易没给名字时退回作品 ID。 */
export function componentName(row: { name: string; item_id: string }): string {
  return row.name || row.item_id
}

/** 「成员甲 40.00% · 成员乙 40.00%」的每一段（比例精确到 0.01%）。 */
export function shareParts(shares: readonly ShareEntry[]): string[] {
  return shares.map((s) => `${s.member_name} ${formatSharePercent(s.ratio_bps)}`)
}

/** 结算期列表里「到账合计」一格：一项都没录过、看不到金额（只有 .own）的是 null。 */
export function listedBankTotal(period: Pick<PeriodSummary, 'progress' | 'bank_total_fen'>): Fen | null {
  if (period.bank_total_fen === null || period.progress.entered === 0) return null
  return period.bank_total_fen
}


/**
 * 组件明细里「分得金额」一格显示什么：
 * - 已计算：分到的金额；不参与分成的是「进公账」；
 * - 没设分成比例：一眼看出不参与，到账留在公账；
 * - 还没算：所在账号还没录入到账是「待到账」，录了还没算是「待计算」。
 * 只有 .own 时（看不到账号）：已计算的是自己分到的那部分，没有的是「不参与」，没算的是「未计算」。
 */
export type EarnedView = { kind: 'amount'; fen: Fen } | { kind: 'muted'; text: string }

export function earnedView(
  record: Pick<RecordRow, 'frozen' | 'earned_fen' | 'shares' | 'account_id' | 'platform' | 'component_id'>,
  context: { accounts: readonly AccountRow[]; own?: MemberShare | null },
): EarnedView {
  if (context.own !== undefined) {
    if (!record.frozen) return { kind: 'muted', text: '未计算' }
    const mine = context.own?.items.filter((i) => i.component_id === record.component_id && i.platform === record.platform)
    if (!mine || mine.length === 0) return { kind: 'muted', text: '不参与' }
    return { kind: 'amount', fen: mine.reduce((total, i) => total + i.earned_fen, 0) }
  }
  if (record.frozen) {
    return record.earned_fen === null ? { kind: 'muted', text: '进公账' } : { kind: 'amount', fen: record.earned_fen }
  }
  if (record.shares.length === 0) return { kind: 'muted', text: '进公账' }
  const account = context.accounts.find((a) => a.account_id === record.account_id && a.platform === record.platform)
  if (!account || account.bank_amount_fen === null) return { kind: 'muted', text: '待到账' }
  return { kind: 'muted', text: '待计算' }
}

// ───────────────────────── 流水齐不齐、算过之后变没变 ─────────────────────────

/** 「2026-11-20~2026-11-21」→「11-20 至 11-21」，单独一天「11-20」；不是这一年的带上年份。 */
export function gapRangeText(range: string, year: number): string {
  const short = (day: string) => (day.slice(0, 4) === String(year) ? formatMonthDay(day) : day)
  const [from, to] = range.split('~')
  if (!from) return range
  return to ? `${short(from)} 至 ${short(to)}` : short(from)
}

/** 一个没拉全的「组件 × 平台」缺的日子：「11-20 至 11-21、11-25」，段多时只写前几段。 */
export function gapDaysText(gap: Pick<CoverageGap, 'ranges' | 'missing_days'>, year: number, max = 3): string {
  const parts = gap.ranges.slice(0, max).map((r) => gapRangeText(r, year))
  const more = gap.ranges.length > max ? ` 等 ${gap.ranges.length} 段` : ''
  return `${parts.join('、')}${more}`
}

/**
 * 算过之后流水变了的那一行的标签：「实时 +234 钻」（实时比定格多 / 少多少）；合计没变、只是有的组件变了是「实时 ±0 钻」。
 * 没算过、没变的是 null。
 */
export function driftTag(row: Pick<AccountRow, 'calculated' | 'drift'>): string | null {
  const drift = row.drift
  if (!row.calculated || !drift || drift.components === 0) return null
  const diff = drift.diff_diamonds
  return `实时 ${diff === 0 ? '±0' : formatNumber(diff, 'diamonds', { signed: true })} 钻`
}

/** 算过之后流水变了的行（不会自动重算，要不要重算由人决定）。 */
export function driftedRows(accounts: readonly AccountRow[]): AccountRow[] {
  return accounts.filter((a) => a.calculated && (a.drift?.components ?? 0) > 0)
}

/** 一行组件明细现在的净钻石和定格时的差（算过之后流水变了时才有）。 */
export function recordDrift(record: Pick<RecordRow, 'frozen' | 'live_net_diamonds' | 'totals'>): number | null {
  if (!record.frozen || record.live_net_diamonds === null) return null
  const diff = record.live_net_diamonds - record.totals.net_diamonds
  return diff === 0 ? null : diff
}

/** 这一行拦不拦计算：有拦计算的缺口、没裁决的流水争议或关联日（ledger.Coverage.Blocks）。 */
export function rowBlocks(row: Pick<AccountRow, 'coverage'>): boolean {
  return (row.coverage?.incomplete ?? 0) > 0 || (row.coverage?.disputed_days ?? 0) > 0 || (row.coverage?.linked_days ?? 0) > 0
}

export type FlowCheck = {
  /** 有拦计算的缺口的行，带它们缺的组件。 */
  incomplete: AccountRow[]
  /** 有只提醒的缺口（已经从网易作品列表消失的）的行。 */
  vanished: AccountRow[]
  /** 有没裁决的流水争议的行。 */
  disputed: AccountRow[]
  /** 有关联日（所属那批争议还没裁决完）的行。 */
  linked: AccountRow[]
  /** 算过之后流水变了的行。 */
  drifted: AccountRow[]
  /** 这一期还有几天没过完（0 = 已经结束）。 */
  unfinished: number
}

/** 详情里流水这一块要说的事：没拉全的、已经消失的、有争议的、有关联日的、算过之后变了的、还没结束的。 */
export function flowCheck(detail: Pick<PeriodDetail, 'accounts' | 'unfinished_days'>): FlowCheck {
  const checked = detail.accounts.filter((a) => a.coverage !== null)
  return {
    incomplete: checked.filter((a) => (a.coverage?.incomplete ?? 0) > 0),
    vanished: checked.filter((a) => (a.coverage?.vanished ?? 0) > 0),
    disputed: checked.filter((a) => (a.coverage?.disputed_days ?? 0) > 0),
    linked: checked.filter((a) => (a.coverage?.linked_days ?? 0) > 0),
    drifted: driftedRows(detail.accounts),
    unfinished: detail.unfinished_days,
  }
}

/**
 * 流水检查表的一行（一个「账号 × 平台 × 组件」的缺口），拦不拦看接口给的 gap.blocking（不看 vanished：已经消失、卖过的作品
 * 在消失那天及之前的缺口照样拦）：
 * - blocking：录了到账，不补上、也不确认照算，计算会被拒；
 * - pending：拦计算的缺口、还没录到账，这次不算它，但没拉全的日子里可能有没拉到的流水；
 * - vanished：只提醒的（已经从网易作品列表消失的，没卖过的、或者消失那天及以后的日子），不拦计算。
 */
export type GapLine = { row: AccountRow; gap: CoverageGap; state: 'blocking' | 'pending' | 'vanished' }

/**
 * 流水检查表：拦计算的（录了到账的、没录的）在前，只提醒的在后；unlisted 是接口没列出来的缺口个数（gaps 一次最多 50 项，
 * 个数以 coverage.incomplete / vanished 为准）。已经消失又卖过的作品可能各有一项。
 */
export function gapLines(check: Pick<FlowCheck, 'incomplete' | 'vanished'>): { lines: GapLine[]; unlisted: number } {
  const lines: GapLine[] = []
  let unlisted = 0
  for (const row of check.incomplete) {
    const gaps = (row.coverage?.gaps ?? []).filter((g) => g.blocking)
    const state = row.bank_amount_fen === null ? 'pending' : 'blocking'
    for (const gap of gaps) lines.push({ row, gap, state })
    unlisted += Math.max(0, (row.coverage?.incomplete ?? 0) - gaps.length)
  }
  for (const row of check.vanished) {
    const gaps = (row.coverage?.gaps ?? []).filter((g) => !g.blocking)
    for (const gap of gaps) lines.push({ row, gap, state: 'vanished' })
    unlisted += Math.max(0, (row.coverage?.vanished ?? 0) - gaps.length)
  }
  return { lines, unlisted }
}

/**
 * 计算前的检查会拦、页头的「拉取数据」却没算进去的缺口（「组件 × 平台」个数）。页头的拉取情况（sync）只算还在定时拉取的：
 * 停用的网易账号下的组件不算（已经算过的账号里当时没流水、没定格的组件不在组件明细里，同样不算）；计算前的检查按各
 * 「账号 × 平台」的 coverage 算，照样算它们。所以页头可能显示拉全了，计算却被拒（409 flow_incomplete）。
 * 只有能看全部的人拿得到 accounts，别人为 0。
 */
export function uncountedGaps(detail: Pick<PeriodDetail, 'accounts' | 'sync'>): number {
  const checked = detail.accounts.reduce((n, a) => n + (a.coverage?.incomplete ?? 0), 0)
  return Math.max(0, checked - detail.sync.incomplete)
}

// ───────────────────────── 计算前的检查 ─────────────────────────

export type CalcPlan = {
  /** 这次要算的：录了到账的。 */
  rows: AccountRow[]
  /** 其中已经算过的（会换用现在的流水和比例重算，覆盖定格的结果）。 */
  recalculating: AccountRow[]
  /** 有流水、还没录入到账的：这次不算。 */
  missing: AccountRow[]
  /** 待核对的（没录到账、一钻都没有、有拦计算的缺口或争议）：这次不算。 */
  unverified: AccountRow[]
  /** 要算的行里有拦计算的缺口、没裁决的流水争议或关联日的：不确认就会被拒绝（409 flow_incomplete）。 */
  incomplete: AccountRow[]
  /** 其中有没裁决的流水争议的。 */
  disputed: AccountRow[]
  /** 要算的行里有只提醒的缺口（已经从作品列表消失的）：只提醒。 */
  vanished: AccountRow[]
  /** 这一期还没结束：不确认就会被拒绝（409 period_not_ended，不管下面有没有在拉的作品）。 */
  notEnded: boolean
  /** 这一期已经结束、要算的行在结束之后没拿到过完整的作品列表：不确认就会被拒绝（409 item_list_unverified）。 */
  itemList: AccountRow[]
  /** 要重算的行里流水在计算之后变了的。 */
  drifted: AccountRow[]
  /**
   * 能不能算：ok 直接算；confirm 要先确认（详情里的待确认内容不为空：拦计算的缺口、争议、关联日、还没结束、没拿到过完整的作品列表）；
   * nothing 没有要算的（还有该录的到账没录，或者什么都没有）。
   */
  verdict: 'ok' | 'confirm' | 'nothing'
}

/**
 * 「计算分成」之前把服务端会怎么判先算出来（ledger.CalculateWith 的把关），让人在按下去之前就看清楚。
 * 要算的行 = 录了到账的；服务端按 flow_incomplete、period_not_ended、item_list_unverified 的顺序拒绝，
 * 确认照算时三样一起照算。要不要确认看详情里的待确认内容（confirm，服务端算的，和确认照算时比较的是同一份）；拿不到它
 * （没有那两种权限）时退回按各行的 coverage 推。
 */
export function calcPlan(detail: Pick<PeriodDetail, 'accounts' | 'unfinished_days'> & Partial<Pick<PeriodDetail, 'confirm'>>): CalcPlan {
  const rows = detail.accounts.filter((a) => a.bank_amount_fen !== null)
  const missing = detail.accounts.filter((a) => bankState(a) === 'missing')
  const unverified = detail.accounts.filter((a) => bankState(a) === 'unverified')
  const incomplete = rows.filter(rowBlocks)
  const notEnded = detail.unfinished_days > 0
  // 作品列表只对已经结束的期查（没结束的由 period_not_ended 管）
  const itemList = notEnded ? [] : rows.filter((a) => !a.item_list_after_end)
  let verdict: CalcPlan['verdict'] = 'ok'
  // 没有要算的：先去录到账
  if (rows.length === 0) verdict = 'nothing'
  else if (detail.confirm ? !detail.confirm.empty : incomplete.length > 0 || notEnded || itemList.length > 0) verdict = 'confirm'
  return {
    rows,
    recalculating: rows.filter((a) => a.calculated),
    missing,
    unverified,
    incomplete,
    disputed: rows.filter((a) => (a.coverage?.disputed_days ?? 0) > 0),
    vanished: rows.filter((a) => (a.coverage?.vanished ?? 0) > 0),
    notEnded,
    itemList,
    drifted: driftedRows(rows),
    verdict,
  }
}

/** 勾选框的文字：照算的后果，按这次要确认的几样（待确认内容里有的）拼起来。 */
export function calcAck(confirm: Pick<PeriodConfirm, 'gaps' | 'disputes' | 'links' | 'unfinished_days' | 'item_lists'>): string {
  const what = [confirm.gaps.length > 0 && '缺失', confirm.disputes.length > 0 && '争议', confirm.links.length > 0 && '关联日'].filter(Boolean)
  const parts = [what.length > 0 ? `按现有流水照算，${what.join('、')}记入审计日志` : '照算']
  if (confirm.item_lists.length > 0) parts.push('未发现的作品不计入')
  if (confirm.unfinished_days > 0) parts.push('本期结束后需重新计算')
  return parts.join('，')
}

// ───────────────────────── 改到账的预览 ─────────────────────────

/** a × b ÷ c 四舍五入（a、b ≥ 0，c > 0），用 BigInt：到账（最多 1e11 分）× 钻石会超出浮点能精确表示的整数。 */
function mulDivRound(a: number, b: number, c: number): number {
  const num = BigInt(a) * BigInt(b)
  const den = BigInt(c)
  return Number((2n * num + den) / (2n * den))
}

/**
 * 已计算的行改成另一个到账金额后，分给成员和进公账各是多少：服务端在计算时定格的钻石上重新分配（ledger.redistribute），
 * 可分配 = 新到账 × 定格的参与分成钻石 ÷ 定格的全部钻石（四舍五入），所以这里算出来和服务端一分不差。
 */
export function redistributePreview(
  row: Pick<AccountRow, 'total_diamonds' | 'registered_diamonds'>,
  bankFen: Fen,
): { distributable: Fen; company: Fen } {
  const registered = row.registered_diamonds
  if (registered <= 0 || bankFen <= 0) return { distributable: 0, company: bankFen }
  const distributable = mulDivRound(bankFen, registered, Math.max(row.total_diamonds, registered))
  return { distributable, company: bankFen - distributable }
}

// ───────────────────────── 打款情况（服务端按「先打的款先抵最早的应得」分摊）─────────────────────────

/** 一个人这一期的应得、已付、未付。已付、未付为 null：看的人对他既没有打款也没有账目的查看权限。 */
type Payout = Pick<MemberShare, 'earned_fen' | 'paid_fen' | 'unpaid_fen'>

/** 看得到这位成员的已付、未付（看不到的两项都是 null，不能拿它们做加减）。 */
export function payoutVisible<T extends Payout>(share: T): share is T & { paid_fen: Fen; unpaid_fen: Fen } {
  return share.paid_fen !== null && share.unpaid_fen !== null
}

/** 看不到某位成员打款情况时，那几格的鼠标提示。 */
export const PAYOUT_HIDDEN = '无这位成员打款的查看权限'

/** 有一部分成员的已付、未付是「—」时，表头旁的提示。 */
export const PAYOUT_HIDDEN_NOTE = '「—」：无这位成员打款或结余的查看权限'

export type ShareStatus = 'paid' | 'partial' | 'unpaid' | 'none'

/**
 * 一个人这一期的应得打没打：应得不是正数的（补差留下的 -1 分、0）不用打；看不到他打款情况的是 null（不显示标签，
 * 不能当成没付）。已付、未付一定有的（成员详情的各期）照样得到一个状态。
 */
export function shareStatus(share: { earned_fen: Fen; paid_fen: Fen; unpaid_fen: Fen }): ShareStatus
export function shareStatus(share: Payout): ShareStatus | null
export function shareStatus(share: Payout): ShareStatus | null {
  if (share.earned_fen <= 0) return 'none'
  if (!payoutVisible(share)) return null
  if (share.unpaid_fen <= 0) return 'paid'
  return share.paid_fen > 0 ? 'partial' : 'unpaid'
}

export const SHARE_STATUS_TAG: Record<ShareStatus, { tone: 'neutral' | 'ok' | 'warn'; label: string }> = {
  paid: { tone: 'ok', label: '已付清' },
  partial: { tone: 'warn', label: '部分已付' },
  unpaid: { tone: 'warn', label: '未付' },
  none: { tone: 'neutral', label: '不用打款' },
}

export type PayoutProgress = {
  /** 本期有应得（正数）、看得到打款情况的成员里，这一期的应得已经付清的人数。 */
  paid: number
  /** 本期有应得（正数）的成员数。 */
  total: number
  /** 其中看不到打款情况的人数。 */
  hidden: number
}

/** 进度条最后一步：按服务端分摊的已付、未付数人头；看不到的单独数，不算付清也不算没付。 */
export function payoutProgress(shares: readonly Payout[]): PayoutProgress {
  const owed = shares.filter((s) => s.earned_fen > 0)
  return {
    paid: owed.filter((s) => shareStatus(s) === 'paid').length,
    total: owed.length,
    hidden: owed.filter((s) => !payoutVisible(s)).length,
  }
}

/**
 * 打款表的合计行：应得照加；已付、未付只要有一个人看不到就不合计（为 null）——只加看得到的那几个人，
 * 会被当成全部成员的合计。
 */
export function payoutTotals(shares: readonly Payout[]): { earned: Fen; paid: Fen | null; unpaid: Fen | null } {
  const earned = shares.reduce((total, s) => total + s.earned_fen, 0)
  if (!shares.every(payoutVisible)) return { earned, paid: null, unpaid: null }
  return {
    earned,
    paid: shares.reduce((total, s) => total + (s.paid_fen ?? 0), 0),
    unpaid: shares.reduce((total, s) => total + (s.unpaid_fen ?? 0), 0),
  }
}

// ───────────────────────── 进度条 ─────────────────────────

/** 与 components/app/stepper 的 StepStatus 相同（这里不能引用 .tsx，node --test 要直接加载本文件）。 */
export type StepStatus = 'done' | 'current' | 'upcoming'

export type PeriodStep = {
  id: 'sync' | 'bank' | 'calculate' | 'payout'
  title: string
  status: StepStatus
  detail: string
}

type StepsInput = {
  period: Pick<Period, 'start_day' | 'end_day'>
  progress: PeriodProgress
  sync: PeriodSyncState
  today: Day
  /** 只看自己的人：打款这一步说的是「我」收没收到，而不是几位成员。 */
  own?: boolean
  /** 各成员的应得（含服务端分摊的已付、未付；看不到的是 null）。 */
  shares: readonly Payout[]
}

function payoutStep(payout: PayoutProgress, own: boolean): { done: boolean; text: string } {
  if (payout.total === 0) return { done: true, text: own ? '本期你没有应得' : '本期没有应得' }
  // 看不到打款情况的人，说不出付清了没有：这一步不算做完
  if (payout.hidden >= payout.total) return { done: false, text: '看不到打款情况' }
  if (payout.hidden > 0) {
    return { done: false, text: `已付清 ${payout.paid} / ${payout.total - payout.hidden} 位，另有 ${payout.hidden} 位看不到` }
  }
  if (payout.paid >= payout.total) {
    return { done: true, text: own ? '已完成 · 本期的应得已付清' : `已完成 · ${payout.total} 位成员都已付清` }
  }
  if (own) return { done: false, text: '本期的应得还没付清' }
  if (payout.paid === 0) return { done: false, text: `待打款 · ${payout.total} 位成员` }
  return { done: false, text: `已付清 ${payout.paid} / ${payout.total} 位` }
}

/** 拉取这一步：按「从第一天起连续拉全到哪天」和没拉全的天数说，而不是「拉到过哪天」。 */
function syncStep(input: StepsInput): { done: boolean; text: string } {
  const { period, sync, today } = input
  if (today < period.start_day) return { done: false, text: `${formatMonthDay(period.start_day)} 开始` }
  const ended = today > period.end_day
  const nothing = sync.last_success_at === 0 && sync.synced_to === '' && sync.incomplete === 0
  let result: { done: boolean; text: string }
  if (sync.incomplete > 0) result = { done: false, text: `没拉全 · ${sync.incomplete} 个组件缺 ${sync.missing_days} 天` }
  else if (sync.disputed_days > 0) result = { done: false, text: `流水争议 ${sync.disputed_days} 天待裁决` }
  else if (sync.linked_days > 0) result = { done: false, text: `争议关联日 ${sync.linked_days} 天待裁决` }
  else if (nothing) result = ended ? { done: true, text: '没有要拉的流水' } : { done: false, text: '还没拉取过' }
  else if (!ended) result = { done: false, text: `进行中 · 已拉全到 ${sync.synced_to ? formatMonthDay(sync.synced_to) : '—'}` }
  else if (sync.synced_to !== '' && sync.synced_to >= period.end_day) {
    result = { done: true, text: `已拉全${sync.last_success_at ? ` · ${formatShortDateTime(sync.last_success_at)}` : ''}` }
  } else result = { done: false, text: `还没拉全 · 已拉全到 ${sync.synced_to ? formatMonthDay(sync.synced_to) : '—'}` }
  if (sync.incomplete > 0 && sync.disputed_days > 0) result.text += ` · 争议 ${sync.disputed_days} 天`
  if ((sync.incomplete > 0 || sync.disputed_days > 0) && sync.linked_days > 0) result.text += ` · 关联 ${sync.linked_days} 天`
  if (!result.done && sync.failing > 0) result.text += ` · ${sync.failing} 个在失败`
  return result
}

/**
 * 稿 B 的四步：拉取数据 → 录入到账 → 计算分成 → 打款。每一步按数据判断做完没有；
 * 第一个没做完的是当前步骤，其余没做完的是未开始。还没开始的结算期四步都是未开始。
 */
export function periodSteps(input: StepsInput): PeriodStep[] {
  const { period, progress, today, own = false } = input
  const notStarted = today < period.start_day
  const ended = today > period.end_day
  const { rows, entered, calculated, unverified, accounts, accounts_entered } = progress
  const sync = syncStep(input)

  // 到账：网易出了结算单会自动填，手动录也可以
  let bankDone = false
  let bankText: string
  if (!ended) bankText = '结束后按结算单填入'
  else if (rows === 0) {
    bankDone = true
    bankText = '没有要填的到账'
  } else if (entered === rows) {
    bankDone = true
    bankText = accounts === 1 ? '已完成 · 账号已填入' : `已完成 · ${accounts} 个账号都已填入`
  } else if (entered === 0) bankText = `待结算单或录入 · 共 ${accounts} 个账号`
  else bankText = `进行中 · ${accounts} 个账号已填入 ${accounts_entered} 个`
  if (ended && unverified > 0) bankText += ` · 待核对 ${unverified} 项`

  let calcDone = false
  let calcText: string
  if (!ended) calcText = '到账后计算'
  else if (rows === 0) {
    calcDone = true
    calcText = '没有要计算的'
  } else if (calculated === rows) {
    calcDone = true
    calcText = `已完成 · ${formatShortDateTime(progress.calculated_at)}`
  } else if (entered === 0) calcText = '待到账'
  else if (calculated === 0) calcText = `待计算 · 已录入 ${entered} 项`
  else if (calculated < entered) calcText = `已算 ${calculated} 项，${entered - calculated} 项待计算`
  else calcText = `已算 ${calculated} / ${rows} 项，其余待录入`

  let payoutDone = false
  let payoutText = '未开始'
  if (calcDone) {
    const step = payoutStep(payoutProgress(input.shares), own)
    payoutDone = step.done
    payoutText = step.text
  }

  const steps = [
    { id: 'sync', title: '拉取数据', done: sync.done, detail: sync.text },
    { id: 'bank', title: '到账', done: bankDone, detail: bankText },
    { id: 'calculate', title: '计算分成', done: calcDone, detail: calcText },
    { id: 'payout', title: '打款', done: payoutDone, detail: payoutText },
  ] as const
  const current = notStarted ? -1 : steps.findIndex((s) => !s.done)
  return steps.map((s, index) => ({
    id: s.id,
    title: s.title,
    detail: s.detail,
    status: s.done ? 'done' : index === current ? 'current' : 'upcoming',
  }))
}

// ───────────────────────── 说明文字 ─────────────────────────

/** 页头的时间范围：「10-23 00:00 至 11-21 23:59（北京时间）」。 */
export function periodSpanText(period: Pick<Period, 'start_day' | 'end_day'>): string {
  return `${formatMonthDay(period.start_day)} 00:00 至 ${formatMonthDay(period.end_day)} 23:59（北京时间）`
}

export type SyncTone = 'neutral' | 'ok' | 'warn' | 'bad'

/**
 * 「重新拉取这一期」结束后的结果（GET /api/sync/jobs/{id} 的 result）写成一句话：共几个、成功失败几个、没拉几个；
 * 因为账号不可用没拉的写出是哪个账号、为什么（这不是出错，只是没拉）；失败的写出原因。整个任务没做下去、被中止的单独说。
 */
export function periodSyncOutcome(result: SyncJobResult): { tone: SyncTone; description: string } {
  if (result.error) return { tone: 'bad', description: `拉取失败：${result.error}` }
  if (result.aborted) {
    return { tone: 'warn', description: `服务重启，拉取已中止 · 已完成 ${result.succeeded} 个` }
  }
  if (result.total === 0) return { tone: 'neutral', description: '没有要拉取的组件' }
  const counts = [`成功 ${result.succeeded}`, `失败 ${result.failed}`]
  if (result.skipped > 0) counts.push(`未拉 ${result.skipped}`)
  const parts = [`共 ${result.total} 个组件 × 平台：${counts.join('，')}`]
  if (result.unavailable.length > 0) {
    const accounts = result.unavailable.map((u) => `${u.account_label || `账号 #${u.account_id}`}（${u.reason}；${u.skipped} 个）`)
    parts.push(`网易账号不可用：${accounts.join('、')}`)
  }
  const unavailable = new Set(result.unavailable.map((u) => u.reason))
  const failures = result.errors.filter((e) => !unavailable.has(e))
  if (failures.length > 0) parts.push(`失败原因：${failures.join('；')}`)
  const tone: SyncTone = result.failed > 0 || result.skipped > 0 ? (result.succeeded > 0 ? 'warn' : 'bad') : 'ok'
  return { tone, description: parts.join(' · ') }
}

/**
 * 成员分成里「未并入」那一行（稿 B「账号 3 录入到账后，星辉矿业和方块家具的分成会并进来。」改成事实）：
 * 「账号 3 待录入：星辉矿业、方块家具」「账号 1 PE 待计算」。都算完了返回 null。只有 .own 时没有账号明细，按进度计数。
 */
export function pendingSharesNote(detail: Pick<PeriodDetail, 'accounts' | 'records' | 'progress'>): string | null {
  const { progress } = detail
  if (progress.rows === 0 || progress.calculated >= progress.rows) return null
  if (detail.accounts.length === 0) {
    return `${progress.rows - progress.calculated} 项未计算`
  }
  const multi = multiPlatformAccounts(detail.accounts)
  const label = (r: AccountRow) => (multi.has(r.account_id) ? `${r.account_label} ${platformLabel(r.platform)}` : r.account_label)
  const sharedIn = (r: AccountRow) =>
    detail.records
      .filter(
        (rec) =>
          rec.account_id === r.account_id &&
          rec.platform === r.platform &&
          rec.shares.length > 0 &&
          rec.totals.net_diamonds > 0,
      )
      .map(componentName)

  const parts: string[] = []
  const missing = detail.accounts.filter((r) => bankState(r) === 'missing')
  if (missing.length > 0) {
    const names = [...new Set(missing.flatMap(sharedIn))]
    parts.push(`${missing.map(label).join('、')} 待录入${names.length > 0 ? `：${names.join('、')}` : ''}`)
  }
  const unverified = detail.accounts.filter((r) => bankState(r) === 'unverified')
  if (unverified.length > 0) parts.push(`${unverified.map(label).join('、')} 待核对`)
  const entered = detail.accounts.filter((r) => bankState(r) === 'entered')
  if (entered.length > 0) parts.push(`${entered.map(label).join('、')} 待计算`)
  return parts.length > 0 ? parts.join('；') : null
}

/** 成员分成、打款表格的最后一行：还没结束的结算期写结束日，结束了的写「未并入：」加 pendingSharesNote。 */
export function sharesNote(detail: Pick<PeriodDetail, 'period' | 'accounts' | 'records' | 'progress'>, today: Day): string | null {
  if (today <= detail.period.end_day) return `本期 ${formatMonthDay(detail.period.end_day)} 结束`
  const pending = pendingSharesNote(detail)
  return pending === null ? null : `未并入：${pending}`
}

/** 本期记录一行的语气：warn 没有全部成功（有失败、有没拉的、被中止）；bad 一个也没拉成，或者整个任务出错。 */
export type EventTone = 'neutral' | 'warn' | 'bad'

export type EventLine = {
  key: string
  at: UnixSeconds
  actor: string
  text: string
  /** 补充说明（拉取：哪个网易账号不可用、为什么，失败、没拉的其它原因）；没有时是空数组。 */
  notes: string[]
  tone: EventTone
}

/** 记录里的金额：「¥」和数字之间用不换行的空格，折行时不会把「¥」单独留在行末。 */
const money = (fen: Fen) => formatFen(fen).replace(' ', ' ')

/** 同一个人在这么短的时间里给同一个账号录的几笔，合成一行（稿 B「录入账号 1 到账（PE、PC）」）。 */
const MERGE_WINDOW_SECONDS = 600

/** 「成功 5 个、失败 1 个、3 个没拉（组件 × 平台）」；都成功时只写个数。 */
function syncCounts(event: Pick<PeriodSyncedEvent, 'components' | 'failed' | 'skipped'>): string {
  if (event.failed === 0 && event.skipped === 0) return `${event.components} 个（组件 × 平台）`
  const parts = [`成功 ${event.components} 个`]
  if (event.failed > 0) parts.push(`失败 ${event.failed} 个`)
  if (event.skipped > 0) parts.push(`${event.skipped} 个没拉`)
  return `${parts.join('、')}（组件 × 平台）`
}

/**
 * 本期记录里一次拉取的那一行（actor 为 null 是定时拉取，否则是有人点的「重新拉取这一期」）：拉完了几个、没拉几个；
 * 因为网易账号不可用没拉的，写出是哪个账号、为什么（这不是出错，只是没拉）；失败、没拉的其它原因另起一行；
 * 整个任务出错、被中止的单独说；要拉的是 0 的是「没有要拉的」。
 */
export function describeSynced(event: PeriodSyncedEvent & { actor: string | null }): Pick<EventLine, 'text' | 'notes' | 'tone'> {
  const who = event.actor === null ? '自动拉取' : '重新拉取这一期'
  const notes = event.unavailable.map(
    (u) => `${u.account_label || `账号 #${u.account_id}`} 不可用，${u.skipped} 个没拉：${u.reason}`,
  )
  // errors 里也有账号不可用的原因（上面已经写了）和整个任务的出错（写在第一行）
  const explained = new Set([...event.unavailable.map((u) => u.reason), event.error])
  const others = [...new Set(event.errors.filter((e) => e !== '' && !explained.has(e)))]
  if (others.length > 0) notes.push(`原因：${others.join('；')}`)
  if (event.error) {
    if (event.components > 0) notes.unshift(`出错之前成功的 ${event.components} 个（组件 × 平台）照样算数`)
    return { text: `${who}出错：${event.error}`, notes, tone: 'bad' }
  }
  // 旧的记录可能没有 total（为 0）：拉到过的照样按个数说
  if (event.total === 0 && event.components === 0 && event.failed === 0 && !event.aborted) {
    return { text: `${who}：没有要拉的`, notes, tone: 'neutral' }
  }
  if (event.aborted) {
    return { text: `${who}被中止（服务重启或退出），已拉的算数：${syncCounts(event)}`, notes, tone: 'warn' }
  }
  const short = event.failed > 0 || event.skipped > 0
  const tone: EventTone = short ? (event.components > 0 ? 'warn' : 'bad') : 'neutral'
  if (event.components === 0 && event.failed === 0) {
    return { text: `${who}：${event.skipped} 个都没拉（组件 × 平台）`, notes, tone }
  }
  return { text: `${who}完成：${syncCounts(event)}`, notes, tone }
}

/**
 * 本期记录的文字（新的在前）。multiPlatform 是有两个平台的账号：提到它们时要带上平台。
 * 拉取的个数按「组件 × 平台」数（一个组件两个平台算两个）。
 */
export function describeEvents(events: readonly PeriodEvent[], multiPlatform: ReadonlySet<number>): EventLine[] {
  const lines: EventLine[] = []
  for (let i = 0; i < events.length; i++) {
    const event = events[i]
    if (!event) continue
    // 操作人的账号已删除：写「已删除的账号」，带上当时的用户名
    const actor = event.actor === null ? '系统' : event.actor_deleted ? (event.actor ? `${DELETED_ACCOUNT}（${event.actor}）` : DELETED_ACCOUNT) : event.actor
    const line = (text: string) => lines.push({ key: String(event.id), at: event.at, actor, text, notes: [], tone: 'neutral' })
    switch (event.kind) {
      case 'created':
        line('新建结算期')
        break
      case 'notes_updated':
        line('修改备注')
        break
      case 'calculated':
        line(`计算分成（${event.rows} 项），分给成员 ${money(event.distributable_fen)}、进公账 ${money(event.company_fen)}`)
        break
      case 'synced':
        lines.push({ key: String(event.id), at: event.at, actor, ...describeSynced(event) })
        break
      case 'bank_set': {
        if (event.amount_fen === null) {
          const target = multiPlatform.has(event.account_id)
            ? `${event.account_label} ${platformLabel(event.platform)}`
            : event.account_label
          line(`清除${target} 的到账金额`)
          break
        }
        // 往后（更早的）找同一个人、同一个账号、相隔不远的几笔，合成一行
        const group = [event]
        for (let j = i + 1; j < events.length; j++) {
          const next = events[j]
          if (
            next?.kind !== 'bank_set' ||
            next.amount_fen === null ||
            next.account_id !== event.account_id ||
            next.actor !== event.actor ||
            event.at - next.at > MERGE_WINDOW_SECONDS ||
            group.some((g) => g.platform === next.platform)
          ) {
            break
          }
          group.push(next)
        }
        i += group.length - 1
        if (group.length > 1) {
          const platforms = group
            .map((g) => g.platform)
            .toSorted((a, b) => (a === b ? 0 : a === 'pe' ? -1 : 1))
            .map(platformLabel)
          line(`录入${event.account_label} 到账（${platforms.join('、')}）`)
        } else if (multiPlatform.has(event.account_id)) {
          line(`录入${event.account_label} ${platformLabel(event.platform)} 到账 ${money(event.amount_fen)}`)
        } else {
          line(`录入${event.account_label} 到账 ${money(event.amount_fen)}`)
        }
        break
      }
    }
  }
  return lines
}

// ───────────────────────── 新建结算期 ─────────────────────────

export type PeriodPreview = { label: string; start: Day; end: Day; settlement_day: number }

/** 某月结算期的名字、起止日期、结算日（与 ledger.PeriodRange 一致）。 */
export function periodPreview(ym: YearMonth): PeriodPreview {
  const { start, end } = periodRange(ym)
  return { label: periodLabel(ym), start, end, settlement_day: settlementDay(ym.year, ym.month) }
}

/** 新建时默认选哪个月：今天所在的结算期；已经有了就往后找第一个还没有的。 */
export function suggestNewPeriod(existing: readonly YearMonth[], today: Day): YearMonth {
  let ym = periodOfDay(today)
  for (let i = 0; i < 36; i++) {
    if (!existing.some((e) => e.year === ym.year && e.month === ym.month)) return ym
    ym = nextMonth(ym)
  }
  return ym
}

/** 年份下拉的选项：最早的结算期（或今年往前两年）到明年。 */
export function yearOptions(existing: readonly YearMonth[], today: Day): number[] {
  const thisYear = Number(today.slice(0, 4))
  const earliest = Math.min(thisYear - 2, ...existing.map((e) => e.year))
  const out: number[] = []
  for (let y = thisYear + 1; y >= earliest; y--) out.push(y)
  return out
}
