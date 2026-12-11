import type { Day, Fen, UnixSeconds } from './common'

/** 给成员的一笔打款（internal/api/routes_payments.go 的 paymentView）。 */
export type Payment = {
  id: number
  member_id: number
  member_name: string
  /** 税前，结余按它算；负数是冲正（撤回多记的一笔）。 */
  amount_fen: Fen
  /** 税后，可不填。 */
  post_tax_fen: Fen | null
  payment_date: Day
  notes: string
  created_at: UnixSeconds
}

/** 一组打款的合计（routes_payments.go 的 paymentTotalsView）：打款列表按筛选条件的全部、成员详情里他的全部，不受分页影响。 */
export type PaymentTotals = {
  /** 笔数。 */
  count: number
  /** 税前合计（冲正的负数照减）。 */
  amount_fen: Fen
  /** 填了税后金额的那些笔的税后合计。 */
  post_tax_fen: Fen
  /** 没填税后金额的笔数（它们不在 post_tax_fen 里）；不为 0 时税后合计不完整。 */
  post_tax_missing: number
}

/** POST /api/payments 的请求体。 */
export type PaymentInput = {
  member_id: number
  /** 税前，整数分：不能为 0（负数是冲正），绝对值小于 10 亿元。 */
  amount_fen: Fen
  /** 税后，整数分；不传或 null 是不填。 */
  post_tax_fen?: Fen | null
  /** 北京日期，2000-01-01 到今天之后 7 天之间（400 bad_date）。 */
  payment_date: Day
  /** 最多 500 个字符；首尾空白会被去掉。 */
  notes?: string
  /**
   * 请求编号（1–64 个字母、数字或 -_.:），防重复提交：同一个编号、同样的内容再提交只记一次，回答第一次记下的那一笔；
   * 同一个编号、内容不一样时 409 request_id_conflict。不带的照常每次都记。
   */
  request_id?: string
}

/** 年终结算里的一行（internal/api/routes_settlements.go 的 yearRowView）。 */
export type YearRow = {
  member_id: number
  name: string
  is_active: boolean
  /** 这一年各结算期（按结算期的年份）的应得。 */
  earned_fen: Fen
  /** 打款日期在这一自然年内的税前打款。 */
  paid_fen: Fen
  /** earned_fen − paid_fen；为负是这一年打多了。 */
  surplus_fen: Fen
}

/**
 * GET /api/settlements/{year}：一年的年终结算。成员按 id 排：全部在职成员，加上这一年里有过应得或打款的已停用成员；
 * total_surplus_fen 是列出的各行结余之和。
 */
export type YearSettlement = {
  year: number
  members: YearRow[]
  total_surplus_fen: Fen
}
