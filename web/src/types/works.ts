import type { Platform, UnixSeconds } from './common'
import type { WorkOption } from './submissions'

/*
 * 作品操作（二期 2.5，internal/works、internal/api/routes_works.go）：对网易上的一件作品提审、撤回提审、挂到主包（attach_master：
 * 建成后由平台发一次整份往返的更新，把它设成某个主包的副包，internal/works/attach.go）。都要 works.operate，
 * 不接个人访问令牌；发起、确认排队、定结论要身份确认。写法都没在真机核实过：先预览、只发一次、结果不明由人核对后定结论。
 * 「审批」是平台内部的，「审核」是网易的。
 */

/**
 * apply_review 提审、cancel_review 撤回提审、attach_master 挂到主包、online 上架、appoint_online 预约上架、cancel_appoint 取消预约、
 * delete 删除作品（这四种：lifecycle.go，预览会读网易）；self_test 自测、cancel_self_test 取消自测、change_price 改价（selftest_price.go，
 * 提交 384a8e0、c6656d8；改价的预览也读网易）。
 */
export type WorkOperationKind =
  | 'apply_review'
  | 'cancel_review'
  | 'self_test'
  | 'cancel_self_test'
  | 'attach_master'
  | 'online'
  | 'appoint_online'
  | 'cancel_appoint'
  | 'delete'
  | 'change_price'

/** 上架、预约上架、取消预约、删除作品（预览会读作品列表和这件作品的详情）。 */
export type WorkLifecycleKind = 'online' | 'appoint_online' | 'cancel_appoint' | 'delete'

/** 名单里的一项（作品编号、名字）。 */
export type SlaveRef = { item_id: string; item_name: string }

/**
 * pending 排队中（已落库、等后台：先读列表再判断）；writing 发送中；done 已生效；rejected 网易拒绝；failed 没发出（准备步骤失败、
 * 本地挡住、网易说没登录）；unknown 结果不明；queue_confirm 等确认排队；not_done 核对之后定成没生效。
 */
export type WorkOperationState = 'pending' | 'writing' | 'done' | 'rejected' | 'unknown' | 'queue_confirm' | 'failed' | 'not_done'

/** 不能做的原因：代号和一句话（detail 照显示）。 */
export type WorkBlocker = {
  code:
    | 'sender_unavailable'
    | 'not_supported'
    | 'listing_missing'
    | 'account_inactive'
    | 'status_unknown'
    | 'status_not_allowed'
    | 'account_busy'
    | 'submission_open'
    | 'operation_open'
    // 挂到主包：发起时按平台记的
    | 'master_not_candidate'
    | 'already_attached'
    // 挂到主包：预览、后台发之前读网易之后的判断
    | 'list_failed'
    | 'list_incomplete'
    | 'master_missing'
    | 'master_not_online'
    | 'master_read_failed'
    | 'master_shape_unknown'
    | 'master_not_master'
    | 'base_read_failed'
    | 'self_shape_unknown'
    | 'already_slave'
    | 'self_is_master'
    | 'master_lost_slaves'
    // 删除、上架、预约上架、取消预约
    | 'deleted_on_netease'
    | 'has_slaves'
    | 'is_slave'
    | 'name_changed'
    // 删除：同步过电脑版的作品这一版不删
    | 'has_pc_twin'
    // 取消预约：审核通过、没有预约上架
    | 'no_appointment'
    // 改价：发起时按平台记的
    | 'price_type_fixed'
    | 'price_options_unavailable'
    | 'price_unchanged'
    | 'price_step_too_large'
    | 'price_cooldown'
    | 'price_quota'
    // 改价：预览、后台写之前读网易之后的判断
    | 'has_discount'
    | 'has_channel_price'
    | 'price_shape_unknown'
    | 'price_table_mismatch'
    | (string & {})
  detail: string
}

/** 改价：一件作品的定价（发出去的、写之前和写完读到的）。price_rank 是定价设置里钻石档位数组的下标。 */
export type WorkPrice = { price_type: string; price: number; price_rank: number }

/** 改价：这个账号钻石定价的一档（表单配置；按 price 升序给）。 */
export type WorkPriceRank = { rank: number; price: number; min_diamond: number; can_use_discount: boolean; min_discount: number }

/**
 * 改价的规矩（网易的定价设置：改后 cooldown_hours 小时才能再改、quota_days 天最多 quota 次）和这件作品平台记得的改价：上一次做成的
 * 时刻、近 30 天几次、最早什么时候可以再改（此刻就能改时 null）；warning 是醒目的那一句，basis 规矩的出处，platform_only_note 只数得到
 * 平台做成的改价的说明；adjust_tip 是网易定价设置里改价规矩的原文（去掉 HTML 的纯文字，最多 200 字；表单配置没读到时空串，提交 2026295）。
 */
export type WorkPriceRules = {
  cooldown_hours: number
  quota: number
  quota_days: number
  last_changed_at: UnixSeconds | null
  changes_30d: number
  next_allowed_at: UnixSeconds | null
  warning: string
  basis: string
  platform_only_note: string
  adjust_tip: string
}

/** 一件作品此刻能做什么：blockers 三个键总在，能做时是空数组。attach_master 按平台记的算（主包选哪件另查，发之前还会读网易）。 */
export type WorkCan = {
  apply_review: boolean
  cancel_review: boolean
  attach_master: boolean
  online: boolean
  appoint_online: boolean
  cancel_appoint: boolean
  delete: boolean
  self_test: boolean
  cancel_self_test: boolean
  change_price: boolean
  /** 十个键总在。 */
  blockers: Record<WorkOperationKind, WorkBlocker[]>
}

/**
 * 平台挂过的主包 / 副包：最近一次做成了的挂到主包；不为 null 就是「主包已挂」。has_missing：那次主包名下原有的副包少了、定结论时
 * 人放行过，之后的核对还没看到它们都回来（missing 是少了的）。
 */
export type WorkDlc = {
  type: 'slave' | (string & {})
  master_item_id: string
  master_name: string
  operation_id: number
  confirmed_at: UnixSeconds
  has_missing: boolean
  missing: WorkSlaveEntry[]
}

/** 挂到主包写完 / 核对时主包或原有副包变了的一样：哪一件、主包还是副包、哪一项、之前 → 之后。 */
export type WorkRelatedChange = {
  item_id: string
  item_name: string
  role: 'master' | 'slave' | (string & {})
  key: 'status' | 'apply_review_time' | 'item_version' | 'in_list' | (string & {})
  before: string
  after: string
  /** 只是主包的 item_version 变了（挂副包时网易可能本来就会让它涨）：照旧停在 related_changed，页面用平常色；定成生效不要额外确认。 */
  minor: boolean
}

/** 没有实证的写法（同发往网易的 unverified）。 */
export type WorkUnverified = { key: string; how: string; basis: string; check: string }

/** 核对的结果：effective 生效了、not_effective 没生效、unclear 看不出来。 */
export type WorkOperationCheck = {
  checked_at: UnixSeconds
  /** 核对时列表里的状态（不在列表里时空串）。 */
  status: string
  apply_review_time: string
  outcome: 'effective' | 'not_effective' | 'unclear' | (string & {})
  reason: string
  /** 挂到主包：list_before 里此刻不在主包名单里的、写之前在作品列表里的；别的种类为空数组。 */
  missing: WorkSlaveEntry[]
  /** 挂到主包：list_before 里此刻不见了的、写之前就不在作品列表里的（残留）。 */
  residue_dropped?: WorkSlaveEntry[]
  /** 挂到主包：主包或原有副包和写之前比变了的。 */
  related_changed?: WorkRelatedChange[]
  /** 改价：核对时详情里的定价；别的种类 null。 */
  price?: WorkPrice | null
}

/** 一次操作上能做的（要 works.operate）。 */
/** resolve_needs_web：最近一次核对看不出来，定结论（生效了、没生效都行）要先在网易的网页上看过、带 confirmed_on_netease_web。 */
export type WorkOperationCan = { confirm_queue: boolean; check: boolean; resolve_done: boolean; resolve_not_done: boolean; resolve_needs_web: boolean }

/** 一次作品操作。 */
export type WorkOperation = {
  id: number
  listing_id: number
  account_id: number
  platform: Platform
  item_id: string
  kind: WorkOperationKind
  kind_label: string
  state: WorkOperationState
  /** 审核备注（撤回提审、挂到主包为空）。 */
  note: string
  /** 最近一次（要）发的请求带 is_check_apply: true（确认排队之后）。 */
  check_apply: boolean
  /** 发过几次写请求。 */
  attempts: number
  submission_id: number | null
  method: string
  path: string
  /** 最近一次发出去的正文；没发过时 null。挂到主包是整份往返的更新（这件作品的详情 + dlc_info）。 */
  request: Record<string, unknown> | null
  http_status: number | null
  netease_status: string
  netease_msg: string
  netease_errors: unknown
  queue_length: number | null
  error_code: string
  reason: string
  status_before: string
  apply_review_time_before: string
  status_after: string
  apply_review_time_after: string
  check: WorkOperationCheck | null
  resolution: 'done' | 'not_done' | ''
  resolved_by: number | null
  /** 定结论的人现在的显示名；没定过、账号已删除时 null。 */
  resolved_by_name: string | null
  resolved_by_deleted: boolean
  resolved_at: UnixSeconds | null
  /** 定结论之前的 error_code（定结论时 error_code 清空、reason 换成「人工定结论：…」）；没定过时空串。 */
  resolved_from: string
  /** 确认排队的人；没确认过、账号已删除时 null。 */
  confirmed_by: number | null
  confirmed_by_name: string | null
  confirmed_by_deleted: boolean
  confirmed_at: UnixSeconds | null
  /** 结果不明、等确认排队时：最早能定成没生效的时刻（核对看不出来时人工定结论也要等到这时）；别的状态 null。 */
  resolve_after: UnixSeconds | null
  /** 等确认排队时：最早能确认排队的时刻（离第一次请求 3 分钟）；别的状态 null。 */
  confirm_after: UnixSeconds | null
  started_by: number | null
  /** 发起的人现在的显示名；账号已删除时为空串。 */
  started_by_name: string
  started_by_deleted: boolean
  created_at: UnixSeconds
  updated_at: UnixSeconds
  written_at: UnixSeconds | null
  finished_at: UnixSeconds | null
  /** 挂到主包：要挂到的主包；别的种类为空串。 */
  master_item_id: string
  /** 挂到主包：写之前读到的主包的名字。 */
  master_name: string
  /** 挂到主包：写之前读到的主包名下的副包名单（原来的先后，永远留着），每项带写之前在不在作品列表里、状态；没写过、别的种类为空数组。 */
  list_before: WorkSlaveEntry[]
  /** 挂到主包：最近一次读发现 list_before 里不见了的、写之前在作品列表里的（error_code slaves_missing）；没有时空数组。 */
  missing: WorkSlaveEntry[]
  /** 挂到主包：最近一次读发现 list_before 里不见了的、写之前就不在作品列表里的（已删作品的残留，网易清掉的）：不挡生效。 */
  residue_dropped: WorkSlaveEntry[]
  /** 挂到主包：最近一次读发现主包或原有副包变了的（error_code related_changed）。 */
  related_changed: WorkRelatedChange[]
  /** 挂到主包：related_changed 里只有主包的 item_version 变了（每项 minor 为真）：平常色。 */
  related_changed_version_only: boolean
  /** 挂到主包：发起时带回的预览里名单的摘要。 */
  list_digest: string
  /** 挂到主包：发起时放行了「以前挂过的副包现在不在名单里」（master_lost_slaves）。 */
  lost_acknowledged: boolean
  /** 删除：发起时输入的作品名；别的种类空串。 */
  confirm_name: string
  /** 预约上架：发给网易的时刻（北京时间 YYYY-MM-DD HH:MM:00）；别的种类空串。 */
  appoint_time: string
  /** 删除、上架、预约：写之前详情里的 item_real_status；没读到时 null。 */
  item_real_status_before: number | null
  /** 预约、取消预约：写之前列表里的 appoint_online_time 原文。 */
  appoint_online_time_before: string
  /** 自测：发起时选的（false 机审自测、true 免机审自测）；别的种类 null。 */
  pass_check: boolean | null
  /** 自测：这一次是哪种（机审自测 / 免机审自测）；别的种类空串。 */
  self_test_mode: string
  /** 改价：写完（或核对时）读到的状态和写之前不一样。 */
  status_changed: boolean
  /** 改价：要改成的定价（发出去的）；别的种类 null。 */
  price_new: WorkPrice | null
  /** 改价：紧挨着写之前读的详情里的定价；没写过、别的种类 null。 */
  price_before: WorkPrice | null
  /** 改价：写完（或核对时）读的详情里的定价（price_mismatch 时看它）；没读过、别的种类 null。 */
  price_after: WorkPrice | null
  /** 预约、取消预约：写完（或核对时）列表里读到的 appoint_online_time 原文（appoint_time_mismatch 时和 appoint_time 不一样）。 */
  appoint_online_time_after: string
  unverified: WorkUnverified[]
  can: WorkOperationCan
  /** 等确认排队时：此刻确认排队会被挡住的原因；别的状态为空数组。 */
  blockers: WorkBlocker[]
}

/** GET /api/works/{listing_id}/operations：一件作品此刻的样子、能做什么、最近的操作。 */
export type WorkView = {
  listing_id: number
  component_id: number
  name: string
  account_id: number
  account_label: string
  platform: Platform
  item_id: string
  /** 平台记的网易状态原文；没读到过时空串。 */
  status: string
  status_label: string
  /** 最近一次提审的时刻原文（UTC）；没有时空串。 */
  apply_review_time: string
  /** 平台记的网易上的预约上架时刻（最近一次读到的作品列表里的原文；网页上预约的也有）；没有预约时空串。 */
  appoint_online_time: string
  missing: boolean
  last_seen_at: UnixSeconds
  can: WorkCan
  /** 挂到主包能选的主包（同一个网易账号、手机版 add-ons、在架、不是自己）。 */
  master_candidates: WorkOption[]
  /** 平台在网易上删掉了这件作品的那次作品操作；没有时 null。不为 null 时不能再做任何作品操作。 */
  deleted_on_netease: number | null
  dlc: WorkDlc | null
  /** 最近一轮审核的摘要（平台读到的；意见原文在 GET …/review）；平台还没读到过反馈时 null。 */
  review: WorkReviewBrief | null
  /** 新的在前。 */
  operations: WorkOperation[]
  has_more: boolean
}

/** 删除、上架、预约、取消预约的预览里读到的这件作品。 */
export type WorkPreviewWork = {
  item_id: string
  /** 详情里的作品名（删除时 confirm_name 要逐字等于它）。 */
  name: string
  platform: 'pe' | 'pc' | (string & {})
  /** 刚读的作品列表里的状态。 */
  status: string
  /** 详情里的 item_real_status（1 在架、8 上过架现在不在架、99 从未上架、100 自测）；没有时 null。 */
  item_real_status: number | null
  apply_review_time: string
  online_time: string
  first_online_time: string
  /** 列表里的预约上架时刻原文（已经预约时有）。 */
  appoint_online_time: string
  price_type: string
  price: number
  price_rank: number | null
  /** off、master、slave；认不出时空串。 */
  dlc_type: string
  /** 是副包时主包的编号。 */
  master_item_id: string
  /** 是主包时名单里有几项。 */
  slaves: number
  prerequisites: SlaveRef[]
  /** 同步生成了电脑版（详情里 sync_pc_flag 为真，或有 relate_item_id）：上架 / 预约时电脑版多半会跟着上架；删除这一版不做（has_pc_twin）。 */
  sync_pc: boolean
  /** 删除：平台挂过它到主包、这次读到它已不在主包名下（预览只给判断，真删时才标成已摘）；平台没挂过、还在主包名下、读不清的 null。 */
  detached?: WorkDetachSeen | null
}

/**
 * 删除前读到「平台挂过的这件已不在主包名下」（提交 a2c27d0）：not_in_list 读到的主包名单里已经没有它（网页上摘掉了）；master_gone
 * 主包已不在本账号完整的作品列表里、读主包的详情是 404（主包在网易上删了）。
 */
export type WorkDetachSeen = { operation_id: number; master_item_id: string; master_name: string; how: 'not_in_list' | 'master_gone' | (string & {}) }

/**
 * 主包名单的一项：in_list 为假是这个账号的作品列表里没有它——other_account 不空时是平台里别的网易账号的作品（不是残留），空时可能是
 * 已删作品的残留（原样带回）。lost 里的 in_list / status 是此刻读到的。
 */
export type WorkSlaveEntry = SlaveRef & { in_list: boolean; status: string; other_account?: string }

/** 预览里的主包和它此刻的名单（读到的）。 */
export type WorkPreviewMaster = { item_id: string; name: string; status: string; count: number; slaves: WorkSlaveEntry[] }

/** POST …/operations/preview：提审、撤回提审不发任何请求；挂到主包会发读请求（reads），不发写请求。 */
export type WorkPreview = {
  kind: WorkOperationKind
  kind_label: string
  method: string
  path: string
  /** 挂到主包时 null（别的键照这件作品的最新详情，见 other_keys）。 */
  body: Record<string, unknown> | null
  /** 规整过的审核备注。 */
  note: string
  status: string
  status_label: string
  apply_review_time: string
  allowed_statuses: string[]
  blockers: WorkBlocker[]
  unverified: WorkUnverified[]
  /** 挂到主包：这次预览读了哪几样（读不下去的后面不读）；别的种类为空数组。 */
  reads: string[]
  /** 挂到主包：主包和它此刻的名单；别的种类 null。 */
  master: WorkPreviewMaster | null
  /** 挂到主包：要发的 dlc_info（名单每一项原文、先后不变，末尾是自己）；读不全时、别的种类 null。 */
  dlc_info: { dlc_switch?: boolean; dlc_type?: string; master?: SlaveRef; slave_list?: SlaveRef[] } | null
  /** 挂到主包：正文里 dlc_info 以外的键怎么来。 */
  other_keys: string
  /** 挂到主包：读到的主包名单的摘要，发起时原样带回（必填）。 */
  list_digest: string
  /** 挂到主包：以前挂过、在作品列表里、此刻不在主包名单里的副包（有的时候 blockers 里有 master_lost_slaves，带 lost_acknowledged 预览时不列）。 */
  lost: WorkSlaveEntry[]
  /** 删除、上架、预约、取消预约：预览时读到的这件作品；别的种类、读不到时 null。 */
  work?: WorkPreviewWork | null
  /** 预约上架：发给网易的时刻（预览带了 appoint_time 时）；别的为空串。 */
  appoint_time?: string
  /** 自测：这次预览的 pass_check。 */
  pass_check?: boolean
  /** 自测：两种的叫法与出处（后端只给叫法，页面不另作解释）；别的种类空数组。 */
  self_test_modes?: SelfTestMode[]
  /** 改价：要改成的定价（预览带了 price_rank 时）；别的 null。现价在 work 的 price_type、price、price_rank。 */
  price_new?: WorkPrice | null
  /** 改价：这个账号钻石定价的全部档位（按 price 升序）；别的种类、配置没读到时空数组。 */
  price_ranks?: WorkPriceRank[]
  /** 改价：此刻能改成的（下标和价格两种口径都和现在相邻的档，按钻石数从低到高）；读不出现价、现价和档位表对不上时空数组。 */
  price_choices?: WorkPrice[]
  /** 改价：规矩和平台记得的改价；别的种类 null。 */
  price_rules?: WorkPriceRules | null
}

/** 自测的一种：发起时的 pass_check、叫法、叫法的出处。 */
export type SelfTestMode = { pass_check: boolean; label: string; basis: string }

/** 提交详情里的 work（已传到网易的提交、看的人有 works.operate 时才有这个键）。 */
export type WorkSummary = {
  listing_id: number
  item_id: string
  status: string
  status_label: string
  apply_review_time: string
  /** 同作品操作的 appoint_online_time：网易上的预约上架时刻；没有预约时空串。 */
  appoint_online_time: string
  can: WorkCan
  last_operation: { id: number; kind: WorkOperationKind; state: WorkOperationState; error_code: string; created_at: UnixSeconds; updated_at: UnixSeconds } | null
  /** 作品已在网易删除（平台删的那次作品操作的编号）；没有时 null。 */
  deleted_on_netease: number | null
  dlc: WorkDlc | null
  /** 这份提交资料里要挂的主包（send.dlc_not_sent 为真时给）；别的为 null。 */
  suggested_master: SlaveRef | null
}

/**
 * POST …/operations（和 …/preview）的请求体。挂到主包带 master_item_id（不带时取 submission_id 那份提交资料里的主包），
 * 不带备注；别的种类带了 master_item_id 400 bad_master。
 */
export type WorkOperationInput = {
  kind: WorkOperationKind
  note?: string
  submission_id?: number
  master_item_id?: string
  list_digest?: string
  lost_acknowledged?: boolean
  /** 删除：作品名，要和网易上的名字逐字一样。 */
  confirm_name?: string
  /** 预约上架：北京时间 YYYY-MM-DD HH:MM（10 分钟之后、90 天以内）。 */
  appoint_time?: string
  /** 自测：true 免机审自测、false（默认）机审自测；别的种类不带。 */
  pass_check?: boolean
  /** 改价：新的钻石档位（预览的 price_ranks 里的 rank）；发起时必填，预览可不带。 */
  price_rank?: number
  /** 改价：新价的钻石数（人照选的那一档自己输入，要等于那一档的 price）；发起时必填。 */
  confirm_price?: number
}

// ───────────────────────── 审核状态与审核意见（internal/reviews，提交 2b2a879）─────────────────────────

/** 读到的来源：notify 通知取驳回原因时顺带、refresh 人点的刷新、operation 提审 / 撤回 / 自测写完之后。 */
export type WorkReviewSource = 'notify' | 'refresh' | 'operation' | (string & {})

/** 一轮审核（同一个 apply_review_time 是同一轮）的结果。 */
export type WorkReviewRound = {
  /** 这一轮的提审时刻（列表行的原文，UTC）；没看到过时空串。 */
  apply_review_time: string
  /** 最后一次看到时作品列表里的状态原文。 */
  status: string
  status_label: string
  /** 审核反馈的 op_time 原文（这一轮最近一次审核动作的时刻）；没有时空串。 */
  op_time: string
  op_at: UnixSeconds | null
  /** 打包错误码（机审驳回见过 41）；没有时 null。 */
  pack_error_code: number | null
  has_feedback: boolean
  /** 审核意见（纯文字，去掉了 HTML 标签，最多 5000 字，换行保留）；没有意见、或看的人无权看原文时 null。 */
  feedback: string | null
  /** 有审核意见，但看的人无权看原文（只有 works.operate、组件的负责人能看）。 */
  feedback_hidden: boolean
  source: WorkReviewSource
  first_seen_at: UnixSeconds
  last_seen_at: UnixSeconds
  /**
   * 这一轮是推断的（提交 a2c27d0）：读到的反馈和平台记的那一轮已有的意见不同、时刻更晚，是网易上又提审了一轮、平台还没读到新的提审
   * 时刻；这时 apply_review_time 是这条反馈的 op_time 原文。之后读到真正的提审时刻时换过来。
   */
  inferred: boolean
}

/** GET /api/works/{listing_id}/review（只查库）、POST …/review/refresh（读网易）。 */
export type WorkReview = {
  listing_id: number
  /** 平台记的此刻的状态原文；没读到过时空串。 */
  status: string
  status_label: string
  /** 平台记的最近一次提审的时刻（原文，UTC）；没有时空串。 */
  apply_review_time: string
  /** 最近一轮；平台还没读到过反馈时 null。 */
  latest: WorkReviewRound | null
  /** 之前各轮，新的在前，最多 20 轮。 */
  previous: WorkReviewRound[]
  /** 最近一次读网易审核反馈的时刻；没读过时 null。 */
  fetched_at: UnixSeconds | null
  /** ok 读到了、none 网易说没有（从未提审）、failed 没读成；没读过时空串。 */
  fetch_outcome: 'ok' | 'none' | 'failed' | ''
  /** 看的人能看意见原文（works.operate、组件的负责人）。 */
  can_view_feedback: boolean
}

/** 作品操作列表里最近一轮的摘要（没有意见原文）。 */
export type WorkReviewBrief = Pick<WorkReviewRound, 'apply_review_time' | 'status' | 'status_label' | 'op_time' | 'op_at' | 'pack_error_code' | 'has_feedback' | 'last_seen_at' | 'inferred'>
