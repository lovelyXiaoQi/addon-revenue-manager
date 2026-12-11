import type { Bps, Day, Fen, Platform, UnixSeconds } from './common'
import type { ShareEntry } from './components'
import type { PeriodStatement } from './estimate'
import type { MovedDay, Totals } from './flow'
import type { SyncUnavailable } from './sync'

/*
 * 结算期（internal/api/routes_periods.go，口径在 internal/ledger）。字段名与 Go 的 JSON 标签一致。
 *
 * 数据范围：income.view.all 看得到全部；只有 income.view.own 时看不到各账号的到账金额和别人的应得，
 * 各类型里写明了这时字段是什么样。
 */

/** 结算期（periodView）。名字是 "2026-11"，覆盖上个月结算日次日到本月结算日。 */
export type Period = {
  id: number
  year: number
  month: number
  /** 含。 */
  start_day: Day
  /** 含，即结算日。 */
  end_day: Day
  settlement_day: number
  /** 最多 500 字；没有备注是空字符串。 */
  notes: string
  created_at: UnixSeconds
}

/**
 * pending：还没录入任何到账金额；partial：录了一部分，或录了还没计算；
 * settled：有流水的账号都已录入到账并计算。（与 ledger.statusOf 一致）
 */
export type PeriodStatus = 'pending' | 'partial' | 'settled'

/**
 * 结算进度的计数（periodProgressView）。只有数量、没有金额，所以只有 income.view.own 的人也照样返回（进度条要用）。
 */
export type PeriodProgress = {
  /** 要录入到账的「账号 × 平台」：有流水的，加上没流水但已经录了金额的，加上待核对的。 */
  rows: number
  /** 其中已录入到账的。 */
  entered: number
  /** 其中已计算分成的。 */
  calculated: number
  /** 其中待核对的（见 AccountRow.unverified）；不是 0 时整期不算结清。 */
  unverified: number
  /** 上面那些「账号 × 平台」涉及几个网易账号。 */
  accounts: number
  /** 其中各平台都已录入到账的账号数。 */
  accounts_entered: number
  /** 最近一次计算分成的时间；0 = 还没算过。 */
  calculated_at: UnixSeconds
}

/** 结算期列表里的一项（periodSummaryView）。 */
export type PeriodSummary = Period & {
  status: PeriodStatus
  progress: PeriodProgress
  /** 净钻石合计（已计算的部分用定格的数字）；只有 .own 时只含自己能看的组件。 */
  net_diamonds: number
  /** 已录入的到账合计；只有 income.view.own 时为 null。 */
  bank_total_fen: Fen | null
  /** 当前账号绑定的成员在这一期已算出的应得；账号没有绑定成员时为 null。 */
  my_earned_fen: Fen | null
}

/**
 * 一个没拉全的「组件 × 平台」（gapView）。平台就是所在「账号 × 平台」的平台。
 */
export type CoverageGap = {
  component_id: number
  /** 网易侧的作品名，可能为空（界面退回显示 item_id）。 */
  name: string
  /** 这个平台上的作品自己的 ID。 */
  item_id: string
  /** 已经从网易作品列表消失。 */
  vanished: boolean
  /** 没设分成比例的组件（不在组件明细里列，缺口照样拦计算）；后端还没给这个键时当作 false。 */
  unregistered?: boolean
  /**
   * 拦计算：还在列表里的都拦；已经消失的，卖过的在消失那天及之前的拦，别的只提醒。拦不拦看它，不看 vanished。
   * 已经消失又卖过的作品可能有两项（消失那天及之前拦、之后只提醒）。
   */
  blocking: boolean
  missing_days: number
  /** 没拉全的日子：连续的写成「开始~结束」，单独一天只写日期；从早到晚，最多 10 段。 */
  ranges: string[]
}

/** 流水争议的种类：lead_zero 开头一段变成零单、empty 整段为空、shrunk 这一天订单数变少、untrusted 相邻日不可信（只能采用上游的）。 */
export type DisputeKind = 'lead_zero' | 'empty' | 'shrunk' | 'untrusted'

/** 结算期详情里一条没裁决的流水争议（disputeGapView）。平台就是所在「账号 × 平台」的平台。 */
export type DisputeGap = {
  /** 争议的编号（裁决时用）。 */
  id: number
  component_id: number
  /** 网易侧的作品名，可能为空（界面退回显示 item_id）。 */
  name: string
  item_id: string
  day: Day
  kind: DisputeKind
  /** 属于哪一批（同一批的可以整组裁决）。 */
  batch: string
  /** 库里没有这一天（只有 untrusted）：stored_orders、stored_net_diamonds 为 0。 */
  stored_missing: boolean
  /** 库里的订单数。 */
  stored_orders: number
  /** 上游最近一次给的订单数。 */
  upstream_orders: number
  /** 库里的净钻石（计算按它）。 */
  stored_net_diamonds: number
  upstream_net_diamonds: number
  /** 上游候选值的版本（候选值每变一次加一）；裁决时放进 seen。 */
  version: number
  /** 上游候选值那一次的取数开始时刻。 */
  upstream_fetched_at: UnixSeconds
  /** 这批争议的关联日（这批争议挂着期间订单变多过、照常写进了流水的日子，可能在别的期）；没有时为空数组。 */
  linked_days: MovedDay[]
}

/** 关联日所属那批里一条还没裁决的争议（disputeDayView）：编号、版本、日子和它所在的结算期。 */
export type DisputeDay = {
  id: number
  version: number
  day: Day
  /** 所在的结算期（如 2026-11）；不在任何结算期里为空字符串。 */
  period: string
}

/**
 * 这一期里的一个关联日（linkGapView）：那批争议（可能在别的期）挂着期间订单变多过、照常写进了流水，而那批争议还没裁决完。
 * 拦默认计算，直到那批争议裁决完。
 */
export type LinkGap = MovedDay & {
  /** 那批争议的编号（争议按它整组裁决）。 */
  batch: string
  /** 那批争议里还没裁决的，从早到晚。 */
  disputes: DisputeDay[]
}

/**
 * 一个「账号 × 平台」在这一期已经过去的日子里流水拉全了没有（coverageView）。
 * 一天拉全了 = 有这一天的流水、并且是这一天结束以后拉的。今天和以后的日子见 PeriodDetail.unfinished_days。
 */
export type Coverage = {
  /** 要拉流水的「组件 × 平台」个数：跳过拉取的、从未上架的、已经从网易作品列表消失的不算。 */
  components: number
  /**
   * 有拦计算的缺口的「组件 × 平台」个数（含已经消失、卖过、消失那天之前没拉全的）；有没裁决的流水争议的日子不算缺失
   * （算在 disputed_days 里），只有争议的为 0。不是 0 时计算会被拒绝（409 flow_incomplete），要先重新拉取这一期或确认照算。
   */
  incomplete: number
  /** 拦计算的缺失的「组件 × 平台 × 天」（争议日不在里面）。 */
  missing_days: number
  /** 最早一天拦计算的缺口；没有时为空字符串。 */
  first_missing: Day
  /** 有只提醒的缺口的「组件 × 平台」个数：已经从网易作品列表消失的，没卖过的、或者消失那天及以后的日子。 */
  vanished: number
  vanished_missing_days: number
  /** 没拉全的「组件 × 平台」，拦计算的（blocking）在前；最多 50 项（个数以 incomplete、vanished 为准）。争议日不在 ranges 里。 */
  gaps: CoverageGap[]
  /** 这一期没裁决的流水争议的天数（不算在 missing_days、gaps 里）；不是 0 时计算会被拒绝（409 flow_incomplete）。 */
  disputed_days: number
  /** 没裁决的流水争议，按组件、日子；最多 50 条（条数以 disputed_days 为准）。 */
  disputes: DisputeGap[]
  /** 这一期里关联日的天数（所属那批争议还没裁决完）；不是 0 时计算会被拒绝（409 flow_incomplete）。 */
  linked_days: number
  /** 这一期里的关联日，按组件、日子；最多 50 条（条数以 linked_days 为准）。 */
  links: LinkGap[]
  /** 没设分成比例、流水不齐的组件个数（照样计入 incomplete、拦计算）。 */
  unregistered_incomplete?: number
}

// ───────────────────────── 扣除项（税费、共有成本、组件成本）─────────────────────────

/** 阶段：tax 税费（从到账里先扣）、cost 共有成本（从税后里扣；范围是某个组件时叫「组件成本」）。 */
export type DeductionStage = 'tax' | 'cost'

/** 种类：percent 按比例（value 是万分比）、fixed 固定金额（value 是分）。 */
export type DeductionKind = 'percent' | 'fixed'

/**
 * 一项扣除（deductionView）。范围：三个都是 null 是全部；account_id + platform 是某个「账号 × 平台」；component_id 是某个组件
 * （只有共有成本能这样设，手机版、电脑版一起算）。
 */
export type Deduction = {
  /** 1–30 个字，同一阶段内不重名。 */
  name: string
  stage: DeductionStage
  kind: DeductionKind
  /** 按比例：万分比（600 = 6%，0–10000）；固定金额：分（大于 0、小于 10 亿元）。 */
  value: number
  account_id: number | null
  platform: Platform | null
  component_id: number | null
  /** 组件名（可能为空字符串）；范围不是组件时为 null。 */
  component_name: string | null
  /** 这一项这次落到了行上；false：指向的「账号 × 平台」没录到账，或指向的组件不在参与计算的行里（不是错误）。后端还没给时当作 true。 */
  applied?: boolean
  /**
   * 期一级（deductions.items[]）才有：这一项全期扣了多少（各行合计）。有算过的行、扣除项算后没改过时是定格的合计，别的是按现在的
   * 扣除项预览的合计；applied 为 false、或者算不下去（error 不为 null）时为 null。
   */
  amount_fen?: Fen | null
}

/** 一行上一项扣除扣了多少（rowDeductionView；组件成本合成一项）。 */
export type RowDeduction = Deduction & { amount_fen: Fen }

/** 一期的扣除项（deductionsView）。 */
export type PeriodDeductions = {
  /** 改一次加一；PUT 时原样带回。 */
  revision: number
  /** 按先后。 */
  items: Deduction[]
  /** 有算过的行定格时用的扣除项和现在的不一样：重新计算才生效。 */
  changed_after_calculation: boolean
  /**
   * 这一期有定格的扣除：改、清、改回结算单的那一行本身算过时，这一期算过的行全部作废（整期需重新计算）；给没算过的行录到账不影响别的行。
   */
  frozen: boolean
  /** 按现在的扣除项算不下去（计算会以同样的错误拒绝）：index 是 items 的第几项（从 0 数起）；算得下去时为 null。 */
  error: { code: string; detail: string; index?: number | null } | null
}

/** PUT /api/periods/{id}/deductions 的一项（范围的三个字段可以不带）。 */
export type DeductionInput = {
  name: string
  stage: DeductionStage
  kind: DeductionKind
  value: number
  account_id?: number
  platform?: Platform
  component_id?: number
}

export type DeductionsInput = { revision: number; items: DeductionInput[] }

/**
 * 到账和网易这一期结算单的对照（statementCheckView）：none 网易还没出、ambiguous 同月多张、unusable 状态或金额用不了（reason 说
 * 哪一种）、unfilled 有一张用得了的、这一行还没录到账、match 一致、mismatch 不一致。
 */
export type StatementCheckState = 'none' | 'ambiguous' | 'unusable' | 'unfilled' | 'match' | 'mismatch'

/** unusable 的原因：bad_status 结算单状态是失败 / 待更正、negative 扣费大于税前、too_large 超出上限。 */
export type StatementUnusableReason = 'bad_status' | 'negative' | 'too_large'

export type StatementCheck = {
  state: StatementCheckState
  /** 只有 state 是 unusable 时有。 */
  reason?: StatementUnusableReason | null
  /** 同月只有一张时是它。 */
  statement_id: number | null
  /** 那一张算出来的到账（税前 − 税 − 技术服务费 − 使用费）；用不了、没有、不止一张时为 null。 */
  amount_fen: Fen | null
  /** 同月网易还列着几张。 */
  count: number
}

/** 算过之后分成设置变了的组件（sharesDriftView）。 */
export type SharesDrift = { components: number; component_ids: number[] }

/**
 * 已经计算的「账号 × 平台」现在的流水和计算时定格的数字的比较（driftView）。不会自动重算。
 */
export type Drift = {
  /** 按现在的流水，这个「账号 × 平台」全部「组件 × 平台」（跳过拉取的不算）的净钻石。 */
  live_total_diamonds: number
  /** live_total_diamonds − 定格的 total_diamonds。 */
  diff_diamonds: number
  /** 流水与定格时不一样的「组件 × 平台」个数；不是 0 就是算过之后流水变了，要不要重算由人决定。 */
  components: number
}

/** 结算期里"网易账号 × 平台"的一行（accountRowView）：到账金额按这个粒度各录一笔。 */
export type AccountRow = {
  account_id: number
  account_label: string
  /** 这个网易账号现在是不是启用的：停用的不再拉取，流水检查里的缺口由它而来时直接说明（不要求看的人有网易账号页的权限）。 */
  account_active: boolean
  /** 打码后的登录邮箱，如 a1***@163.com；只导入了 Cookie 的账号为空字符串。 */
  email_masked: string
  platform: Platform
  /** 该账号该平台全部组件的净钻石（已计算的是定格的数字）。 */
  total_diamonds: number
  /** 其中参与分成的（组件在结算期最后一天有生效的分成比例）。 */
  registered_diamonds: number
  /** 银行实际到账；null = 还没录入。 */
  bank_amount_fen: Fen | null
  /** 分给成员的部分；null = 还没计算。 */
  distributable_fen: Fen | null
  /** 留在公账的部分；null = 还没计算。 */
  company_fen: Fen | null
  /** 算过没有（计算时间可能恰好是 0，不要按 calculated_at 判断）。 */
  calculated: boolean
  /** 计算的时间；没算过时为 0（算没算过看 calculated）。 */
  calculated_at: UnixSeconds
  /**
   * 待核对：没录到账、这一期按现在的流水一钻都没有，而要拉流水的作品有拦计算的缺口或没裁决的流水争议。
   * 有这样的行整期不算结清。
   */
  unverified: boolean
  /** 这个「账号 × 平台」最近一次拿到完整作品列表的时间；0 = 没拿到过。 */
  item_list_complete_at: UnixSeconds
  /**
   * item_list_complete_at 在这一期结束之后。已经结束的期里录了到账、不是它的行，计算会被拒绝（409 item_list_unverified）。
   */
  item_list_after_end: boolean
  /** 这一期已经过去的日子里流水拉全了没有。 */
  coverage: Coverage | null
  /** 已经计算的：现在的流水和定格的比；没计算时为 null。 */
  drift: Drift | null
  /**
   * 网易这一期（同年月）的结算单，录到账时参照，不会自动填：网易还列着的只有一张时就是它；一张都没有、或者不止一张（有歧义）
   * 时为 null，看 statements。
   */
  statement: PeriodStatement | null
  /** 这一期网易还列着的结算单，按编号；没有时是空数组。 */
  statements: PeriodStatement[]
  /** 到账从哪来：manual 管理员录的、statement 按网易结算单填的；没录到账时为 null。 */
  bank_source: 'manual' | 'statement' | null
  /** 按结算单填的那一张；手动的、没录的为 null。 */
  bank_statement_id: number | null
  statement_check: StatementCheck
  /** 税费合计：算过的是定格的，没算的、录了到账的是按现在的扣除项预览的（deductions_preview）；没录到账、预览算不下去时为 null。 */
  tax_fen: Fen | null
  /** 共有成本合计（范围是全部或这一行的；组件的在 component_cost_fen）；同上。 */
  cost_fen: Fen | null
  /** 税后 = 到账 − 税费；同上。 */
  after_tax_fen: Fen | null
  /** 税后 − 共有成本：照原来的规则分到各组件的数（distributable_fen + company_fen）；同上。 */
  net_fen: Fen | null
  /** 从这一行的各「组件 × 平台」分到的里扣的组件成本合计；成员应得之和 = distributable_fen − 它；同上。 */
  component_cost_fen: Fen | null
  /** 这一行上各项扣了多少（按先后；组件成本合成一项）；没有时为空数组。 */
  deductions: RowDeduction[]
  /** 上面几项是按现在的扣除项预览的（还没算）。 */
  deductions_preview: boolean
  /** 这一行里这一期有流水、没设分成比例的组件个数（不在 records 里列，钱留在公账）。 */
  unregistered_components: number
  /** 算过之后分成设置变了的组件；没变、没算时为 null。 */
  shares_drift: SharesDrift | null
}

/** 结算期里一个组件在一个平台上的流水和分成（recordRowView，「组件 × 平台」一行）。 */
export type RecordRow = {
  component_id: number
  account_id: number
  /** 只有 .own 的人拿不到 accounts，也要能显示「账号 1 · PE」。 */
  account_label: string
  platform: Platform
  /** 这个平台上的作品自己的 ID（电脑版的和手机版的不同）。 */
  item_id: string
  /** 网易侧的作品名，可能是空串（界面退回显示 item_id）。 */
  name: string
  /** 这个平台设了跳过拉取：不拉、不查缺口，库里已有的流水照常计入（这一期没有流水的不列）。流水页不列它。 */
  skip_sync: boolean
  totals: Totals
  /**
   * 结算期最后一天生效的分成比例（两个平台共用一套），已计算的是计算时定格的那套；没设比例时为空。
   * 只有 income.view.own 时只含自己那一项。
   */
  shares: ShareEntry[]
  /**
   * 这一行分到的金额；所在「账号 × 平台」还没计算或它不参与分成时为 null。
   * 只有 income.view.own 时一律为 null（自己分到多少见 member_shares 的 items）。
   */
  earned_fen: Fen | null
  /** 数字来自计算时的定格，而不是当前的实时流水。 */
  frozen: boolean
  /** 这一期已经过去的日子里没拉全的天数（争议日不算）。 */
  missing_days: number
  /** 从这一期第一天起连续拉全到哪一天（今天拉过就算到今天；争议日不打断它）；第一天就没拉全时为空字符串。 */
  covered_through: Day
  /** 所在「账号 × 平台」已经计算时，这一行现在的净钻石（与定格的 totals 比）；没计算时为 null。 */
  live_net_diamonds: number | null
  /** 已经计算时，这一行分到的（扣组件成本之前）；没计算、只有 .own 时为 null。 */
  allotted_fen: Fen | null
  /** 已经计算时，从这一行分到的里扣的组件成本（没有为 0）；earned_fen = allotted_fen − 它；没计算、只有 .own 时为 null。 */
  component_cost_fen: Fen | null
}

/** 一个成员的应得里，来自某个组件某个平台的那一笔（memberShareItemView）。 */
export type MemberShareItem = {
  /** 这一笔没有对应的组件时为 null（库里只有「成员 × 平台」的历史数据）。 */
  component_id: number | null
  /** 组件名；没有组件的为空字符串。 */
  name: string
  /** 这个平台上的作品自己的 ID；没有组件的为空字符串。 */
  item_id: string
  account_id: number | null
  account_label: string
  platform: Platform
  /** 计算时用的比例；没有组件的为 null。 */
  ratio_bps: Bps | null
  earned_fen: Fen
}

/**
 * 一个成员在结算期里的应得（memberShareView，只含已计算的「账号 × 平台」）。
 * paid_fen、unpaid_fen 是服务端按「先打的款先抵最早的应得」分摊出来的（ledger.Payouts）。它们是打款的情况，不归收益的权限管：
 * 看的人对这位成员有打款（payments.view）或账目（balance.view）的查看权限才给，否则两项都是 null（只看得到应得）。
 */
export type MemberShare = {
  member_id: number
  member_name: string
  earned_fen: Fen
  /**
   * 这一期的应得里已付的部分。应得为负的一期（例如补差留下的 -1 分）：已付等于应得、未付为 0。
   * 看的人对这位成员既没有 payments.view 也没有 balance.view 时为 null。
   */
  paid_fen: Fen | null
  /** 这一期的应得里还没付的部分；给的时候 earned_fen = paid_fen + unpaid_fen，不给时同 paid_fen 为 null。 */
  unpaid_fen: Fen | null
  /** 按「组件 × 平台」分开的明细，合计等于 earned_fen；顺序：账号、平台（手机版在前）、组件。 */
  items: MemberShareItem[]
}

/**
 * 这一期涉及的「组件 × 平台」的拉取情况（periodSyncView）：只算还在定时拉取的（停用的网易账号下的、跳过拉取的、
 * 已经从网易作品列表消失的都不算）；只有 .own 时只算自己看得到的那些行。不含金额，只有 .own 的人也照样返回。
 *
 * 计算前的检查按各「账号 × 平台」的 coverage 算，停用账号下的组件照样算：所以这里显示拉全了，计算仍可能被拒
 * （409 flow_incomplete）。要不要拦计算看 accounts[].coverage，不看它。
 */
export type PeriodSyncState = {
  /** 最近一次拉取成功的时间；0 = 还没拉取过。 */
  last_success_at: UnixSeconds
  /**
   * 各「组件 × 平台」从这一期第一天起都已连续拉全到的日期（最小值，最晚是结算日；今天拉过就算到今天）；
   * 有从第一天就没拉全的是空字符串。
   */
  synced_to: Day
  /**
   * 连续失败了 2 次以上的「组件 × 平台」个数（与总览待处理事项的「拉取失败」同一口径；偶尔一次失败会自动重试，不算）。
   */
  failing: number
  /** 这一期已经过去的日子里有没拉全的「组件 × 平台」个数。 */
  incomplete: number
  /** 它们没拉全的「组件 × 平台 × 天」（争议日不算，算在 disputed_days 里）。 */
  missing_days: number
  /** 它们这一期没裁决的流水争议的天数。 */
  disputed_days: number
  /** 它们这一期里关联日的天数（所属那批争议还没裁决完）。 */
  linked_days: number
}

/**
 * 计算要确认的内容（confirmView，「待确认内容」）：只含要算的「账号 × 平台」（录了到账的）。确认照算时原样放进
 * 请求体的 confirm；计算的事务里按此刻的库重算一份比较，不一样时 409 confirm_stale（错误体的 confirm 是此刻的）。
 * 计算对话框里「要确认什么」直接照它画，看到的和提交的是同一份。
 */
export type PeriodConfirm = {
  /** 没有要确认的（下面都为空、unfinished_days 为 0）；带回时服务端不看它。 */
  empty: boolean
  /** 拦计算的缺口：哪个「组件 × 平台」、哪几段日子（全部，不截断；连续的写成「开始~结束」）。 */
  gaps: { component_id: number; platform: Platform; ranges: string[] }[]
  /** 没裁决的流水争议：编号和版本。 */
  disputes: { id: number; version: number }[]
  /** 关联日：批次、「组件 × 平台」、日子、变多之前和此刻的订单数与净钻石、那批没裁决的争议的编号和版本。 */
  links: PeriodConfirmLink[]
  /** 这一期还没到的天数。 */
  unfinished_days: number
  /** 这一期结束之后没拿到过完整作品列表的「账号 × 平台」。 */
  item_lists: { account_id: number; platform: Platform }[]
}

/** 待确认内容里的一个关联日（confirmLinkView）：量和争议的版本变了，带回时回答 confirm_stale。 */
export type PeriodConfirmLink = {
  batch: string
  component_id: number
  platform: Platform
  day: Day
  /** 变多之前的订单数。 */
  old_orders: number
  /** 此刻的订单数。 */
  new_orders: number
  old_net_diamonds: number
  new_net_diamonds: number
  /** 那批争议里还没裁决的：编号和版本。 */
  disputes: { id: number; version: number }[]
}

export type PeriodDetail = {
  period: Period
  status: PeriodStatus
  progress: PeriodProgress
  sync: PeriodSyncState
  /** 只有 income.view.own 时为空数组。 */
  accounts: AccountRow[]
  /** 只有 income.view.own 时只含自己能看的组件。 */
  records: RecordRow[]
  /** 只有 income.view.own 时只含自己（没有应得时是空数组）。 */
  member_shares: MemberShare[]
  /** 已录入的到账合计；只有 income.view.own 时为 0。 */
  bank_total_fen: Fen
  /** 已计算部分留在公账的合计；只有 income.view.own 时为 0。 */
  company_fen: Fen
  /**
   * 这一期里今天和以后的天数（还没过完，流水不可能拉全）；已经结束的为 0。
   * 不是 0 时计算会被拒绝（409 period_not_ended，不管下面有没有在拉的作品），确认后可以照算。
   */
  unfinished_days: number
  /** 现在计算要确认的内容；empty 为真时不用确认。既没有 income.manage 也没有 income.view.all 时为 null。 */
  confirm: PeriodConfirm | null
  /** 这一期的扣除项；既没有 income.view.all 也没有 income.manage 时为 null。 */
  deductions: PeriodDeductions | null
}

/**
 * 本期记录里的一次拉取（kind: synced）。个数都按「组件 × 平台」数（一个组件两个平台算两个）。
 * actor 为 null 是定时拉取（只在这一期的流水都拉全了时才列，unavailable 总是空的）；不为 null 是有人点的「重新拉取这一期」，
 * 每一次都列：拉完的、有网易账号不可用没拉的、出错的、被中止的。
 */
export type PeriodSyncedEvent = {
  kind: 'synced'
  /** 拉取成功的个数。 */
  components: number
  /** 拉取失败的个数。 */
  failed: number
  /** 要拉的个数；0 是没有要拉的（停用的网易账号、设成跳过拉取的、已经从网易作品列表消失的都不拉）。 */
  total: number
  /** 没拉的个数（total − components − failed）：网易账号不可用的（见 unavailable）、被中止或出错时剩下的。 */
  skipped: number
  /** 因为网易账号不可用（没登录、会话失效）而没拉的账号、原因和没拉的个数；没有时为空数组。 */
  unavailable: SyncUnavailable[]
  /** 失败、没拉的原因（每个账号最多一条有代表性的，账号不可用的原因也在里面）；没有时为空数组。 */
  errors: string[]
  /** 服务退出、任务被取消，没拉完（已经拉了的算数）。 */
  aborted: boolean
  /** 整个任务没能做下去的原因（业务错误的说明；别的只说「服务器内部错误」）；没有时为空字符串。 */
  error: string
}

/** 本期记录里一条记录的内容（按 kind 区分）。 */
export type PeriodEventBody =
  | { kind: 'created' }
  /** 录入或修改到账；amount_fen 为 null 是清除。 */
  | { kind: 'bank_set'; account_id: number; account_label: string; platform: Platform; amount_fen: Fen | null }
  | { kind: 'calculated'; rows: number; distributable_fen: Fen; company_fen: Fen }
  | { kind: 'notes_updated' }
  | PeriodSyncedEvent

/**
 * 本期记录（periodEventView）：这一期的操作记录和最近一次覆盖到这一期日期的定时拉取，新的在前，最多 50 条。
 * 文字由前端按 kind 组织。
 */
export type PeriodEvent = {
  /** 操作记录是审计记录的 id；定时拉取是拉取记录 id 的相反数，两者不会相撞。 */
  id: number
  at: UnixSeconds
  /** 操作人的显示名（账号已删除时是当时的用户名）；系统任务（定时拉取）为 null。 */
  actor: string | null
  /** 操作人的账号已删除；定时拉取、系统操作为 false。 */
  actor_deleted: boolean
} & PeriodEventBody

export type PeriodEventKind = PeriodEvent['kind']

/** 新建结算期：起止日期由服务端按结算日规则算出。 */
export type PeriodCreateInput = { year: number; month: number }

/** 录入（或清除）一个「账号 × 平台」的到账金额。 */
export type BankAmountInput = {
  account_id: number
  platform: Platform
  /** null = 清除。 */
  bank_amount_fen: Fen | null
}

/** 计算分成的选项（请求体可以不带）。 */
export type CalcInput = {
  /**
   * 流水没拉全、有没裁决的流水争议或关联日、这一期还没结束、结束之后没拿到过完整的作品列表时也照算；确认了什么完整记进审计。
   * 要和 confirm 一起给。不确认时服务端按 flow_incomplete、period_not_ended、item_list_unverified 的顺序回答。
   */
  confirm_incomplete?: boolean
  /** confirm_incomplete 为真时：确认的人看到的待确认内容（详情里的 confirm 原样带回）。不给、或者和此刻的不一样时 409 confirm_stale。 */
  confirm?: PeriodConfirm
}

/** 计算的回答里一个「账号 × 平台」最近一次拿到完整作品列表的时间（itemListCheckView）。 */
export type ItemListCheck = {
  account_id: number
  account_label: string
  platform: Platform
  /** 0 = 没拿到过。 */
  complete_at: UnixSeconds
}

/** 计算结果里一个「账号 × 平台」缺了多少（rowCoverageView）。 */
export type RowCoverage = {
  account_id: number
  account_label: string
  platform: Platform
  /** 有缺失的「组件 × 平台」个数（只有争议的不算）。 */
  components: number
  /** 它们缺失的「组件 × 平台 × 天」（争议日不算，算在 disputed_days 里）。 */
  missing_days: number
  /** 最早没拉全的一天。 */
  first_missing: Day
  /** 没裁决的流水争议的天数（incomplete 里才有；vanished 里为 0）。 */
  disputed_days: number
  /** 关联日的天数（incomplete 里才有；vanished 里为 0）。 */
  linked_days: number
}

/** 一次计算的摘要（calcResultView）。 */
export type CalcResult = {
  /** 计算了几个「账号 × 平台」。 */
  rows: number
  /** 分给成员的合计；没有 income.view.all 时为 0。 */
  distributable_fen: Fen
  /** 留在公账的合计；没有 income.view.all 时为 0。 */
  company_fen: Fen
  /** 各成员这次算出的应得，按成员 id；没有 income.view.all 时只含自己。 */
  by_member: { member_id: number; member_name: string; earned_fen: Fen }[]
  /** 确认照算时有拦计算的缺口、没裁决的流水争议或关联日的「账号 × 平台」；没有时是空数组。 */
  incomplete: RowCoverage[]
  /** 有只提醒的缺口（已经从网易作品列表消失的）的「账号 × 平台」。 */
  vanished: RowCoverage[]
  /** 确认照算时这一期结束之后没拿到过完整作品列表的「账号 × 平台」；没有时是空数组。 */
  item_list_unverified: ItemListCheck[]
  /** 确认照算时这一期还有几天没到；否则为 0。 */
  unfinished_days: number
}

/** 重新拉取这一期的选项（请求体可以不带）。 */
export type PeriodSyncInput = {
  /**
   * 这一期结束已经超过 60 天时必须为 true 才发起（网易可能已经取不到那么早的订单）。不带时服务端回答
   * 409 old_period_confirm，detail 是写给人看的说明（原样显示，确认后带上它重发）。
   */
  confirm_old?: boolean
}
