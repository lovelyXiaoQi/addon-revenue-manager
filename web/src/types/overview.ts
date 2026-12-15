import type { Day, Platform, UnixSeconds } from './common'

/*
 * 待处理事项（GET /api/overview/todos，internal/api/routes_overview.go）：总览的「待处理」面板和顶栏的通知都用它。
 * 服务端按当前账号的权限过滤，每一类只给有权处理它的人；文字由前端按 kind 组织，服务端只给数字和名字。
 * 网易不告诉会话什么时候过期，所以没有「登录快过期」这一类。
 */
export type Todo =
  /** 启用中的网易账号登录已失效（settings.netease）。定时拉取只拉会话正常的账号，它下面的组件一直拉不到流水。 */
  | { kind: 'account_expired'; account_id: number; account_label: string; last_error: string; last_error_at: UnixSeconds | null }
  /** 启用中的网易账号最近一次检查出错（settings.netease），同样不会被定时拉取。 */
  | { kind: 'account_error'; account_id: number; account_label: string; last_error: string; last_error_at: UnixSeconds | null }
  /** 已结束的结算期里有流水却还没录入到账的「账号 × 平台」（income.manage）。 */
  | { kind: 'bank_missing'; period_id: number; period_label: string; account_labels: string[] }
  /** 结束了的期里到账已填、还没算分成的「账号 × 平台」（income.manage）。 */
  | { kind: 'period_uncalculated'; period_id: number; period_label: string; account_labels: string[] }
  /** 到账与网易结算单不符的「账号 × 平台」：金额不一致，或按结算单填的那张后来用不了、有歧义、不再列出（income.manage）。 */
  | { kind: 'bank_mismatch'; period_id: number; period_label: string; account_labels: string[] }
  /** 扣除项在计算之后改过（income.manage）。 */
  | { kind: 'deductions_changed'; period_id: number; period_label: string }
  /** 分成设置在计算之后变了（income.manage）：count 是变了的组件个数（各「账号 × 平台」相加）。 */
  | { kind: 'shares_changed'; period_id: number; period_label: string; account_labels: string[]; count: number }
  /** 还在定时拉取的「组件 × 平台」连续失败了 2 次以上（sync.manage）。item_id 是这个平台上的作品自己的 ID。 */
  | {
      kind: 'sync_failed'
      component_id: number
      component_name: string
      item_id: string
      platform: Platform
      failures: number
      last_error: string
      last_attempt_at: UnixSeconds
    }
  /** 在职成员到了打款周期（payments.manage）。从未打款时 next_deadline 为空字符串、days_left 为 0。 */
  | { kind: 'payout_due'; member_id: number; member_name: string; next_deadline: Day; days_left: number }
  /** 有过流水、今天却没有生效的分成比例的组件（items.manage），它们的流水对应的到账会留在公账。 */
  | { kind: 'shares_missing'; component_ids: number[] }
  /**
   * 通知的某一处后台处理连续出了程序错误（settings.notify）：where 是哪一处（如「读网易：看站内消息」），failures 连续几次，
   * since 这一串的第一次。只在服务端内存里，服务重启后从零数起。
   */
  | { kind: 'program_fault'; where: string; failures: number; since: UnixSeconds }
  /** 待审批的提交有几份（uploads.review）。 */
  | { kind: 'submissions_pending'; count: number }
  /** 自己被退回的提交有几份（提交人自己，uploads.submit）。 */
  | { kind: 'submissions_returned'; count: number }
  /**
   * 一个启用的通知渠道都没有，最近 24 小时里却产生过通知（settings.notify）：count 是这些通知的条数。QQ 已经报了
   * channel_missing、channel_disabled 时不列（同一件事只报那一条）。
   */
  | { kind: 'notify_no_channel'; count: number }
  /**
   * QQ 机器人现在的一类问题（settings.notify），每类一条：terminal 长连接终态；target 目标群不可用或机器人被移出；
   * offline 长连接断开超过 2 分钟；proactive_denied 主动发送开着、目标群未授权机器人主动发言（后端以后加的原样显示）。
   * active_stopped 主动发送因为不认识的错误码暂停；channel_missing 目标群已确认却没有 QQ 渠道；channel_disabled QQ 渠道停用了。
   * reason 是固定的说法、错误码，没有时为空字符串。
   */
  | { kind: 'qq_problem'; problem: string; reason: string; since: UnixSeconds }
  /** QQ 渠道上结果待核的送达记录有几条（settings.notify，合成一条）。 */
  | { kind: 'qq_review'; count: number; channel_id: number }
  /** 发往网易、作品操作里停下来等人的几类（见 StopTodo）。 */
  | StopTodo
  /** 推广位里停下来等人回来处理的几类（见 PromotionTodo）。 */
  | PromotionTodo

export type TodoKind = Todo['kind']

/**
 * 发往网易、作品操作里停下来等人的十二类（works.operate；internal/pending 的 Stops，提交 451cce4、2b2a879），按要紧程度的先后：
 * send_unknown 发送结果不明、uncertain_creates 网易账号名下未了结的新建（按账号一件）、work_op_unknown 作品操作结果不明、
 * dlc_missing 主包已挂但有副包缺失、send_awaiting_commit 文件传完等确认、send_failed 发送失败、send_confirm_queue 发送等确认排队、
 * work_op_confirm_queue 作品操作等确认排队、send_approved_idle 已批准超过 24 小时没动（另给提交人、审批人：只列自己提交的、
 * 自己批准的）、sent_not_applied 传到网易超过 24 小时还没提审、accepted_not_online 审核通过超过 24 小时还没上架、review_rejected_idle
 * 审核驳回超过 24 小时没有新的提审 / 自测 / 提交（另给组件的负责人：只列自己负责的）。
 */
export type StopKind =
  | 'send_unknown'
  | 'uncertain_creates'
  | 'work_op_unknown'
  | 'dlc_missing'
  | 'send_awaiting_commit'
  | 'send_failed'
  | 'send_confirm_queue'
  | 'work_op_confirm_queue'
  | 'send_approved_idle'
  | 'sent_not_applied'
  | 'accepted_not_online'
  | 'review_rejected_idle'

/** 一类：count 件（uncertain_creates 是各账号条数之和）、since 最早那件的时刻、urgent 有要紧的、entries 每一件。 */
export type StopTodo = { kind: StopKind; count: number; since: UnixSeconds; urgent: boolean; entries: StopEntry[] }

/** 其中的一件。各类用到的字段不同，用不到的是 null、空串、0、false、空数组。 */
export type StopEntry = {
  /** 发往网易的几类；传到网易还没提审时是最近一次传到网易的那份；uncertain_creates 是最早那一条的。 */
  submission_id: number | null
  submission_kind: 'new' | 'update' | ''
  /** 作品操作的两类；dlc_missing 是那次挂到主包。 */
  operation_id: number | null
  /** 作品操作的种类（apply_review、attach_master、online……）。 */
  op_kind: string
  listing_id: number | null
  component_id: number | null
  component_name: string
  account_id: number
  account_label: string
  /** 发往网易的几类：提交里的作品名；uncertain_creates：最早那一条的作品名。 */
  title: string
  platform: Platform | ''
  /** 从什么时候起：进入这个状态、最早那一条结果不明、最近一次变动、挂上的时刻、传到网易、看到审核通过。 */
  at: UnixSeconds
  urgent: boolean
  /** error_code（work_op_unknown 里 slaves_missing、related_changed、unexpected_online 要单独标出）。 */
  code: string
  /** send_failed、网易明确拒绝时：网易指出的字段名。 */
  fields: string[]
  /** send_awaiting_commit：回执在这之前确认有效。 */
  valid_until: UnixSeconds | null
  /** uncertain_creates：这个账号名下几条；dlc_missing：少了几件。 */
  count: number
  /** dlc_missing：主包名。 */
  master_name: string
  /** sent_not_applied：资料要求挂到主包而平台还没挂过。 */
  master_not_attached: boolean
  /** uncertain_creates：这个账号名下没了结的那几条的编号（早的在前，最多 20 个）；别的为空数组。 */
  uncertain_create_ids: number[]
  /** work_op_unknown：related_changed 里只有主包的版本号变了（平常的说法）。 */
  related_changed_version_only: boolean
}

/**
 * 推广位里停下来等人回来处理的五类（internal/pending 的 Promotions，提交 afc3c5b），按要紧程度的先后：
 * promotion_confirm 等待二次确认（要紧；valid_until 是确认截止）、promotion_confirm_expired 确认已过期（要紧；这一笔还占着这个
 * 开发者，取消后才能继续申请）、promotion_unknown 结果不明（要紧）、promotion_retry 可重试（排期时段的申请确定没发出去，时段结束
 * 之前还能重试）、promotion_to_modify 网易待更正（推广位页面完整读到网易的申请记录时记下的）。
 * 都要 promotions.view；网易待更正之外的四类另要 promotions.apply。侧栏「推广位」的角标是这五类的 count 之和。
 */
export type PromotionKind = 'promotion_confirm' | 'promotion_confirm_expired' | 'promotion_unknown' | 'promotion_retry' | 'promotion_to_modify'

/** 一类：count 件、since 最早那件的时刻、urgent 有要紧的、entries 每一件（有截止的按截止、早的在前）。 */
export type PromotionTodo = { kind: PromotionKind; count: number; since: UnixSeconds; urgent: boolean; entries: PromotionEntry[] }

/** 其中的一件。服务端的条目还带着发往网易那几类的字段，这里只列推广位用得到的。 */
export type PromotionEntry = {
  /** 本地申请操作的编号；promotion_retry 是没发出去的那一笔；promotion_to_modify 为空串。 */
  promotion_id: string
  account_id: number
  account_label: string
  /** 平台里对应的组件；网易待更正找不到对应组件时为 null。 */
  component_id: number | null
  /** 作品名。 */
  component_name: string
  item_id: string
  platform: Platform | ''
  /** 展示周（北京周一零时）。 */
  start_time: UnixSeconds | null
  /** 进入这个状态的时刻；网易待更正是在网易申请的时刻。 */
  at: UnixSeconds
  urgent: boolean
  /** promotion_unknown：回执和网易记录对不上时是 receipt_conflict。 */
  code: string
  /** promotion_confirm：确认截止；promotion_confirm_expired：已经过了的截止；promotion_retry：时段结束。 */
  valid_until: UnixSeconds | null
  /** promotion_unknown：从这时起可以核实未受理（回执冲突、有回执时为 null）。 */
  release_at: UnixSeconds | null
  /** promotion_to_modify：网易的申请编号；promotion_unknown：回执里的编号（有时）。 */
  application_id: string
}
