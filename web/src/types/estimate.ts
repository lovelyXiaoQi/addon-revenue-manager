import type { Bps, Day, Fen, Platform, UnixSeconds } from './common'
import type { Deduction } from './periods'

/*
 * 收益预估、网易结算单（internal/api/routes_estimate.go，公式在 internal/estimate、结算单在 internal/statements）。
 * 字段名与 Go 的 JSON 标签一致。钱是整数分；费率、比例是整数：*_ppm 百万分之（320000 = 32%），*_bps 万分比。
 */

/** 百万分之：320000 = 32%。 */
export type Ppm = number

/** 结算单的月份对哪段日子：period 结算期（上月结算日的次日到本月结算日），natural 自然月。 */
export type StatementWindow = 'period' | 'natural'

// ───────────────────────── 本期预估（GET /api/estimate）─────────────────────────

/** 缺流水的一个「组件 × 平台」（estimateGapView），只列拦计算的。 */
export type EstimateGap = {
  component_id: number
  /** 网易侧的作品名，可能为空（界面退回显示 item_id）。 */
  name: string
  item_id: string
  missing_days: number
  /** 连续的写成「开始~结束」，单独一天只写日期；最多 10 段。 */
  ranges: string[]
}

/** 本期到 through_day 的流水齐不齐（estimateFlowView，同结算期详情的 coverage 口径）。不齐时预估偏低。 */
export type EstimateFlow = {
  /** 没有拦计算的缺口、没裁决的流水争议、关联日。 */
  complete: boolean
  /** 要拉流水的「组件 × 平台」个数。 */
  components: number
  /** 有缺口的「组件 × 平台」个数。 */
  incomplete: number
  /** 缺的「组件 × 平台 × 天」。 */
  missing_days: number
  /** 没裁决的流水争议的天数。 */
  disputed_days: number
  /** 关联日的天数。 */
  linked_days: number
  /** 有上面任何一样的日子数（外推时这些日子不算已过的天数）。 */
  bad_days: number
  /** 最多 50 项。 */
  gaps: EstimateGap[]
}

/** 一组税前、税、税后（estimateAmountsView）。tax_fen 只有个人代扣代缴才估，别的为 0。 */
export type EstimateAmounts = {
  pretax_fen: Fen
  tax_fen: Fen
  after_tax_fen: Fen
}

/**
 * 反推无效的原因：no_statement 那个月还没有结算单（只看网易还列着的）、ambiguous 那个月还列着的不止一张、bad_status 结算单的状态是
 * 结算失败或待更正、flow_incomplete 流水不齐或还没过完、no_flow W 为 0、out_of_range 不在 15%～50%。
 */
export type ReversalReason = '' | 'no_statement' | 'not_listed' | 'ambiguous' | 'bad_status' | 'flow_incomplete' | 'no_flow' | 'out_of_range'

/** 一个月的反推（estimateReversalView）。 */
export type EstimateReversal = {
  /** 结算单的月份 YYYY-MM。 */
  month: string
  window: StatementWindow
  /** 那段日子的第一天、最后一天。 */
  from: Day
  to: Day
  valid: boolean
  /** 有效时为空字符串。 */
  reason: ReversalReason
  /** A = 税前收益 − 畅玩计划收益 − 激励收益（结算单上的）；没有结算单（或不止一张）时为 null。 */
  a_fen: Fen | null
  /** 那段日子零生态费时的分成 W；没有结算单时为 null。 */
  w_fen: Fen | null
  /** 反推出的费率；无效时为 null。 */
  eco_rate_ppm: Ppm | null
}

export type EcoRateSource = 'derived' | 'default' | 'manual'

/** 外推（estimateProjectionView）：只外推钻石，不外推钱。 */
export type EstimateProjection = {
  /** 已过的天数：days_counted 里流水齐的日子。 */
  elapsed_days: number
  total_days: number
  /** 流水齐的那些天的钻石 ÷ elapsed_days × total_days；这一期已经结束、或 elapsed_days 不到 3 天时为 null。 */
  projected_diamonds: number | null
  /** 现在没到 5000 万钻、外推会到；已经结束的期为 false。 */
  crosses_cap: boolean
  /** 5000 万钻。 */
  cap_diamonds: number
}

/** 模型里的一个上架项（estimateItemView）：本期有流水的，按流水从高到低。 */
export type EstimateItem = {
  component_id: number
  name: string
  item_id: string
  diamonds: number
  /** 开发者分成比例 s。 */
  share_rate_ppm: Ppm
  /** 所得；各项之和等于 share_fen。 */
  income_fen: Fen
  /** 模组激励档位（0–5，降档、封顶之后）。 */
  tier: number
  incentive_fen: Fen
  /** 其中分成返还；各项之和等于账号的 return_fen。 */
  return_fen: Fen
  /** 其中开发者分成（不含返还）= income_fen − return_fen。 */
  base_fen: Fen
  /** 小计 = income_fen + incentive_fen。 */
  subtotal_fen: Fen
  /** 这件作品的组件有生效的分成比例；没有的钱留在公账。 */
  registered: boolean
}

/** 一行按扣除项扣了多少（estimateRowDeductionView）。 */
export type EstimateRowDeduction = {
  tax_fen: Fen
  /** 范围是全部或这一行的。 */
  cost_fen: Fen
  /** = 主数字 − 税费 − 共有成本。 */
  net_fen: Fen
  component_cost_fen: Fen
  /** 税费或共有成本比主数字还多，扣到 0 为止了。 */
  capped: boolean
}

export type EstimateMain = 'with_incentives' | 'without_incentives'

/** 一个「账号 × 手机版」的模型预估（estimateModelView）。 */
export type EstimateModel = {
  /** 模型用的本期总流水 S（单件是负数的按 0）。 */
  s_diamonds: number
  eco_rate_ppm: Ppm
  eco_rate_source: EcoRateSource
  /** eco_rate_source 为 derived 时：从哪个月反推的。 */
  eco_rate_derived: EstimateReversal | null
  /** 往前找过的月份（最近的在前，最多 3 个）；手动设了费率时为空数组。 */
  lookback: EstimateReversal[]
  /** 分成返还比例 r。 */
  rebate_rate_ppm: Ppm
  /** 零生态费时的分成 W（不含激励）。 */
  w_fen: Fen
  /** 分成合计 = W × (1 − 生态费率)。 */
  share_fen: Fen
  module_incentive_fen: Fen
  flow_incentive_fen: Fen
  incentives_fen: Fen
  /** s_diamonds 已经到 5000 万钻：没有模组激励、流水激励。 */
  capped: boolean
  projection: EstimateProjection
  /** 主数字用哪一组：外推会过 5000 万钻时 without_incentives。 */
  main: EstimateMain
  /** 主数字。 */
  pretax_fen: Fen
  tax_fen: Fen
  /** 交给分成的「到账」就是它。 */
  after_tax_fen: Fen
  with_incentives: EstimateAmounts
  without_incentives: EstimateAmounts
  /** 主数字扣了税费、共有成本以后分给成员的部分（组件成本从这里面再扣）。 */
  distributable_fen: Fen
  /** 同上，留在公账的部分。 */
  company_fen: Fen
  items: EstimateItem[]
  deduction: EstimateRowDeduction
  /** 扣除合计 = 税费 + 共有成本 + 组件成本。 */
  deduction_fen: Fen
  /** 净额 = after_tax_fen − deduction_fen：成员预估应得与公账的合计。 */
  net_fen: Fen
  /** share_fen 里分成返还的部分。 */
  return_fen: Fen
  /** share_fen 里开发者分成（不含返还）的部分。 */
  base_share_fen: Fen
  /** 生态费按 30% 算的税前（含不含激励同 main）。 */
  pretax_at_baseline_fen: Fen
  /** 模组激励各档（0–5）的作品数。 */
  tier_counts: number[]
  /** 月总流水折合的元（两位小数的字符串）。 */
  flow_yuan: string
  /** items 里没设分成比例的作品个数。 */
  unregistered_items: number
}

/** 预估用的一个组件的成本（estimateComponentCostView）。 */
export type EstimateComponentCost = {
  component_id: number
  /** 这个组件所在的网易账号。 */
  account_id: number
  name: string
  /** 这个组件预估分到的。 */
  allotted_fen: Fen
  cost_fen: Fen
  /** 成本超过了它预估分到的：只扣到分到的为止，它的成员预估应得是 0。 */
  capped: boolean
}

/**
 * 预估用的扣除项（estimateDeductionsView）。source：period 这一期的；previous 这一期还没建，沿用它建出来会抄到的那一份（最近的上一期
 * 按比例的税费、共有成本）；none 没有。
 */
export type EstimateDeductions = {
  source: 'period' | 'previous' | 'none'
  /** 那一份来自哪一期；none 时为空字符串。 */
  from: string
  items: Deduction[]
  tax_fen: Fen
  cost_fen: Fen
  /** 扣完以后分给成员和公账的合计。 */
  net_fen: Fen
  component_costs: EstimateComponentCost[]
}

/** 一个「账号 × 平台」的预估（estimateAccountView）。 */
export type AccountEstimate = {
  account_id: number
  account_label: string
  platform: Platform
  /** 手机版 true；电脑版 false（只给流水，model 为 null）。 */
  supported: boolean
  /** 网易的结算类型原文（company_owned、individual_withhold、individual_owned……）；还没读到时为 null。 */
  pay_type: string | null
  /** 本期到 through_day 的净钻石。 */
  diamonds: number
  /** 同上，含退款。 */
  gross_diamonds: number
  /** 流水（分）：100 钻 1 元，与 diamonds 相同。 */
  flow_fen: Fen
  flow: EstimateFlow
  model: EstimateModel | null
}

/** 每人预估应得里的一笔（estimateMemberItemView）。 */
export type EstimateMemberItem = {
  component_id: number
  name: string
  item_id: string
  account_id: number
  account_label: string
  platform: Platform
  ratio_bps: Bps
  estimated_fen: Fen
}

export type EstimateMember = {
  member_id: number
  member_name: string
  estimated_fen: Fen
  /** 按「组件 × 平台」，合计等于 estimated_fen。 */
  items: EstimateMemberItem[]
}

export type Estimate = {
  /** 如 2026-12。 */
  period: string
  start_day: Day
  end_day: Day
  /** 算到哪天（含）：昨天，这一期已经结束的是结算日；还没有过完的一天时为 null（全部是 0）。 */
  through_day: Day | null
  days_total: number
  days_counted: number
  /** 今天的流水最近一次拉到的时刻（不计入预估）；今天不在这一期里、或者今天还没拉过时为 null。 */
  today_synced_at: UnixSeconds | null
  window: StatementWindow
  /** 手机版在前；只有 income.view.own 时为空数组。 */
  accounts: AccountEstimate[]
  /** 按成员编号；只有 .own 时只有自己（没有预估应得时 estimated_fen 为 0），没绑定成员时为空数组。 */
  members: EstimateMember[]
  /** 只有 .own 时为 null。 */
  company_fen: Fen | null
  /** 用的扣除项和各自扣了多少；只有 .own 时为 null。 */
  deductions: EstimateDeductions | null
}

// ───────────────────────── 历史（GET /api/estimate/history）─────────────────────────

/** 一个「账号 × 手机版」一个月（estimateHistoryItemView）。网易没出的月份也列。 */
export type EstimateHistoryItem = {
  month: string
  account_id: number
  account_label: string
  /** 用来反推的那张；没有网易还列着的、同月不止一张时为 null。 */
  statement_id: number | null
  /** 实际税前（结算单的 income，含激励收益）；没有可用的结算单时为 null。 */
  income_fen: Fen | null
  play_plan_fen: Fen | null
  incentive_fen: Fen | null
  total_diamond: number | null
  /** 结算单的状态（网易的原文）。 */
  status: string | null
  /** 那段日子（现在的时间窗）平台的净钻石。 */
  flow_diamonds: number
  /** 那段日子已经过完、流水齐。 */
  flow_complete: boolean
  eco: EstimateReversal
  /** 生态费金额 = 流水（分）× 反推的费率；反推无效时为 null。 */
  eco_fee_fen: Fen | null
  /** 按 30% 会估成多少（模型的税前，含激励）。 */
  default_estimate_fen: Fen
  /** default_estimate_fen − income_fen：正数是估高了；没有实际税前时为 null。 */
  diff_fen: Fen | null
}

export type EstimateHistory = {
  window: StatementWindow
  /** 按月份（新的在前）、账号的顺序；最多 48 个月。 */
  items: EstimateHistoryItem[]
}

// ───────────────────────── 网易结算单（GET /api/statements）─────────────────────────

/** 反推无效的原因（对照里的）：pc_unsupported 电脑版没有模型、not_listed 网易已经不再列出、ambiguous 同月还列着的不止一张。 */
export type StatementWindowReason = '' | 'pc_unsupported' | 'not_listed' | 'ambiguous' | 'bad_status' | 'flow_incomplete' | 'no_flow' | 'out_of_range'

/** 一种时间窗下的对照（statementWindowView）。 */
export type StatementCompareWindow = {
  from: Day
  to: Day
  /** 平台这段日子的净钻石合计（这个「账号 × 平台」）。 */
  net_diamonds: number
  gross_diamonds: number
  /** (net_diamonds − total_diamond) ÷ total_diamond，万分比；total_diamond 为 0 时为 null。 */
  net_diff_bps: Bps | null
  gross_diff_bps: Bps | null
  /** 这段日子已经过完。 */
  ended: boolean
  /** 这段日子已经过完、流水齐。 */
  flow_complete: boolean
  /** 反推有效。 */
  valid: boolean
  reason: StatementWindowReason
  /** 电脑版为 null。 */
  a_fen: Fen | null
  w_fen: Fen | null
  /** 无效时为 null。 */
  eco_rate_ppm: Ppm | null
}

/** 一张网易结算单（statementView）。 */
export type NeteaseStatement = {
  id: number
  account_id: number
  account_label: string
  platform: Platform
  /** 网易的编号。 */
  netease_id: string
  /** YYYY-MM。 */
  month: string
  /** 税前收益（含激励收益）。 */
  income_fen: Fen
  tax_fen: Fen
  /** 畅玩计划收益。 */
  play_plan_fen: Fen
  /** 激励收益。 */
  incentive_fen: Fen
  available_fen: Fen
  tech_service_fee_fen: Fen
  total_usage_fen: Fen
  total_diamond: number
  adjust_diamond: number
  /** 网易的原文：init、applying、pay_success、pay_fail、fail、need_modify……不认识的原样显示。 */
  status: string
  /** 网易的原文：company_owned、individual_withhold、individual_owned……。 */
  type: string
  /** 网易的原文。 */
  op_time: string
  first_seen_at: UnixSeconds
  /** 最近一次在网易的列表里看到它；早于最近一次读成功的，网易已经不再列出。 */
  last_seen_at: UnixSeconds
  /** 网易最近一次（读成功的那次）还列着它；不再列出的留着，不拿来反推，结算期详情里也不出现。 */
  listed: boolean
  compare: { period: StatementCompareWindow; natural: StatementCompareWindow }
}

/** 一个「账号 × 平台」读结算单的进度（statementReadView）。还没读过的不列。 */
export type StatementRead = {
  account_id: number
  account_label: string
  platform: Platform
  /** 第一次读成功（那一批算底数、不通知）。 */
  first_ok_at: UnixSeconds | null
  last_ok_at: UnixSeconds | null
  /** 连续失败的次数。 */
  failures: number
  last_error: string
  last_error_at: UnixSeconds | null
  /** 最近一次读成功时解析不了而跳过的张数。 */
  skipped: number
}

export type StatementList = {
  /** 现在的设定：反推费率用哪种时间窗。 */
  window: StatementWindow
  /** 按账号、平台（手机版在前）、月份（新的在前）。 */
  statements: NeteaseStatement[]
  reads: StatementRead[]
}

export type StatementFilter = { account_id?: number; platform?: Platform }

// ───────────────────────── 设定（GET / PUT /api/estimate/settings）─────────────────────────

export type EstimateSettings = {
  window: StatementWindow
  /** 手动设的生态费率；null = 自动（反推，反推不出来时 30%）。 */
  eco_rate_ppm: Ppm | null
}

/** PUT 的请求体：没带的项不改；eco_rate_ppm 带 null 是改回自动。 */
export type EstimateSettingsInput = Partial<EstimateSettings>

// ───────────────────────── 结算期详情里的结算单 ─────────────────────────

/** 结算期详情 accounts[] 每行的 statement、statements 的一项（periodStatementView）：网易这一期（同年月）还列着的结算单。 */
export type PeriodStatement = {
  id: number
  month: string
  /** 税前收益（含激励收益）。 */
  income_fen: Fen
  tax_fen: Fen
  play_plan_fen: Fen
  incentive_fen: Fen
  status: string
  type: string
}
