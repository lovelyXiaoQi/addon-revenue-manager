import type { Bps, Day, Fen } from './common'
import type { Payment, PaymentTotals } from './payments'

/**
 * 团队成员（分成的对象），与 internal/api/routes_members.go 的 memberView 一致。和平台账号是两回事：账号可以绑定一位成员。
 * 成员只有名称、在职状态和打款周期，没有备注。
 */
export type Member = {
  id: number
  name: string
  is_active: boolean
  /** 两次打款最多隔几天（1–365）；null = 不提醒。 */
  payout_cycle_days: number | null
}

/**
 * 成员列表的一项（memberListItemView）：有 admin.users 的人另有绑定到这位成员的平台账号（按账号 id，没有绑定时是空数组）；
 * 没有这个权限时没有这个字段（不是空数组）。
 */
export type MemberListItem = Member & {
  accounts?: MemberAccount[]
  /** 能不能删除（delete_blockers 为空）。只给有 members.manage 的人，别人的回答里没有这个键。 */
  can_delete?: boolean
  /** 不能删的原因；空数组是能删。只给有 members.manage 的人。 */
  delete_blockers?: MemberDeleteBlocker[]
}

/** 成员不能删的原因（catalog.MemberInShares 等）：在分成比例里（含历史的、还没生效的）、有应得记录、有打款记录。 */
export type MemberDeleteBlocker = 'shares' | 'earned' | 'payments'

/** DELETE /api/members/{id} 的回答：原来绑定到他、已解除绑定的平台账号；原来他是负责人、现在没有负责人的组件。 */
export type MemberDeleted = {
  ok: true
  unbound_accounts: { id: number; username: string }[]
  cleared_components: number[]
}

/** POST /api/members 的请求体。payout_cycle_days 不传默认 15 天，传 null 是不提醒。 */
export type MemberCreateInput = {
  /** 1–64 个字符（去掉首尾空白后），不能和已有成员重名。 */
  name: string
  payout_cycle_days?: number | null
}

/**
 * PATCH /api/members/{id}：只改带了的字段。payout_cycle_days 传 null 是不提醒、不传是不改；
 * 停用、启用就是改 is_active（停用不删任何数据，也不改分成比例）。
 */
export type MemberPatch = {
  name?: string
  is_active?: boolean
  payout_cycle_days?: number | null
}

/**
 * 一位成员的应得、已付和结余，以及打款提醒（routes_balances.go 的 balanceView）。
 * 名单（balance.view.all）：在职成员，以及结余不为 0、或还在某个组件今天生效的比例里的已停用成员（is_active 为 false）。
 */
export type Balance = {
  member_id: number
  name: string
  is_active: boolean
  /** 各结算期已计算的应得合计。 */
  earned_fen: Fen
  /** 打款合计（税前，冲正算在里面）。 */
  paid_fen: Fen
  balance_fen: Fen
  /** 上次打款日（只看正数的打款，冲正不算）；空字符串 = 从未打款。 */
  last_payment_date: Day
  /** 距上次打款的天数，只在 last_payment_date 非空时有意义。 */
  days_since_payment: number
  /** 上次打款日 + 周期；从未打款或不提醒时为空字符串。 */
  next_deadline: Day
  payout_cycle_days: number | null
  /** 该提醒了：设了周期，并且从未打款或距上次打款 ≥ 周期 − 2 天。 */
  overdue_soon: boolean
  /** 还在某个组件今天生效的分成比例里（停用了也照样在分钱）。 */
  in_current_shares: boolean
}

/** 成员在一个结算期的应得、已付、未付（routes_members.go 的 memberPeriodView）。已付、未付按打款合计依次抵扣各期应得（先抵最早的）。 */
export type MemberPeriod = {
  period_id: number
  /** 如 2026-11。 */
  label: string
  year: number
  month: number
  earned_fen: Fen
  paid_fen: Fen
  /** earned_fen − paid_fen。 */
  unpaid_fen: Fen
}

/** 成员在一个组件上的份额（memberShareRowView）：今天生效的比例里有他，或者他是负责人。 */
export type MemberComponentShare = {
  component_id: number
  /** 网易侧的作品名，可能为空（界面退回显示 item_id）。 */
  name: string
  item_id: string
  account_id: number
  account_label: string
  /** 他在今天生效的那一套比例里的万分比；只是负责、没有份额时为 null。 */
  ratio_bps: Bps | null
  /** 那一套比例的生效日期；没有份额时为 null。 */
  effective_from: Day | null
  is_owner: boolean
}

/** 绑定到这位成员的平台账号（memberAccountView）。 */
export type MemberAccount = {
  id: number
  username: string
  display_name: string
  is_active: boolean
}

/**
 * GET /api/members/{id}：成员详情，一次取全（memberDetailView）。基本信息总有；别的每一块按看的人各自的权限给，没有权限的那一块是 null：
 * balance、periods 要 balance.view；shares 要 items.view 或看得到他的 income.view；payments 要 payments.view；accounts 要 admin.users。
 * 只有 .own 的人只能看自己绑定的那位，看别人的与成员不存在一样是 404。停用的成员照样有结余。
 */
export type MemberDetail = {
  member: Member
  balance: Balance | null
  /** 他有应得记录的各结算期，新的在前。 */
  periods: MemberPeriod[] | null
  /** 他今天有份的组件和他负责的组件，按组件 id。 */
  shares: MemberComponentShare[] | null
  /** 最近 20 笔打款（新的在前）和他全部打款的合计。 */
  payments: { recent: Payment[]; totals: PaymentTotals } | null
  accounts: MemberAccount[] | null
  /** 能不能删除；要 members.manage，没有时为 null。 */
  can_delete: boolean | null
  /** 不能删的原因（空数组是能删）；要 members.manage，没有时为 null。 */
  delete_blockers: MemberDeleteBlocker[] | null
}
