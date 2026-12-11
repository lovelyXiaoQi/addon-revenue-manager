import type { Platform, UnixSeconds } from './common'
import type { WorkSummary } from './works'

/*
 * 二期 2.1「提交」：成员在平台上准备一份要传到网易的资料（新建作品，或更新已有的上架项），交给有审批权的人批准。
 * 接口见 internal/submissions 与 b34 第 7 条（GET/POST/PATCH /api/submissions…、分片上传 /api/uploads/…）。
 *
 * 两个词：审批是平台内管理员对提交的批准；审核是网易对作品的审核。这里只有审批。
 */

/** new 新建作品；update 更新已有上架项。 */
export type SubmissionKind = 'new' | 'update'

/**
 * draft 草稿、pending 待审批、returned 已退回、approved 已批准、cancelled 已撤销；发往网易（2.4）之后：sending 发送中、
 * sent 已传到网易、failed 发送失败、unknown 结果不明、confirm_queue 等确认排队。
 */
export type SubmissionState = 'draft' | 'pending' | 'returned' | 'approved' | 'cancelled' | 'sending' | 'sent' | 'confirm_queue' | 'unknown' | 'failed'

/**
 * 文件的位置：资源包、宣传图（带图位）、视频、视频封面、授权证明、详情插图、电脑版宣传图（同步生成电脑版；带电脑版的图位编号，
 * 图位表是 options.pc.slots——同一个编号在手机版和电脑版是不同的图位）。
 */
export type FileRole = 'package' | 'image' | 'video' | 'video_cover' | 'proof' | 'detail_image' | 'pc_image'

/** 当前这个人对这份提交能做的操作（服务端按状态、权限、是不是提交人算好，前端只照着显示）。 */
export type SubmissionCan = {
  /** 改资料、传文件、删文件。 */
  edit: boolean
  /** 提交审批（还差什么见 blockers）。 */
  submit: boolean
  /** 撤回到草稿。 */
  withdraw: boolean
  /** 批准（要身份确认）。 */
  approve: boolean
  /** 退回（要写意见）。 */
  return: boolean
  /** 撤销。 */
  cancel: boolean
  /** 撤销时要写原因。 */
  cancel_needs_note: boolean
  /** 要求重读网易上的现状（提交人、更新类的提交、草稿和已退回；限频见 base.refresh_after）。 */
  refresh_base: boolean
  /** 删除（只有已撤销的；提交人删自己的，有 uploads.review 的删任何人的）。后端还没给时没有这个键。 */
  delete?: boolean
  /*
   * 发往网易（都要 works.operate；凭个人访问令牌恒为假）。后端还没给时没有这些键。
   * send_preview 看预览（已批准之后的各状态）；send 发往网易（已批准、发送失败）；send_commit 确认写作品（待确认）；
   * send_cancel 取消（传文件中、待确认、等确认排队）；send_check 核对（结果不明、等确认排队）；send_resolve 定结论（核对过之后）；
   * send_retry 此刻能再发一次（send_resolve 且 send.retry.allowed）；send_confirm_queue 这一版恒为假。
   */
  send_preview?: boolean
  send?: boolean
  send_commit?: boolean
  send_cancel?: boolean
  send_check?: boolean
  send_resolve?: boolean
  send_retry?: boolean
  send_confirm_queue?: boolean
  /**
   * 能定成「这是另一件作品」（resolve 的 different_work，带 confirmed_different_work、身份确认）：新建写之前被账号名下那条未了结的
   * 新建挡住（error_code uncertain_create_found）、最近一次核对认出了那一件、这一份的资源包和它不一样（same_work 为假）。
   */
  send_different_work?: boolean
}

/** 一份提交（列表、详情共有的部分，文件另说）。 */
type SubmissionBase = {
  id: number
  kind: SubmissionKind
  state: SubmissionState
  account_id: number
  account_label: string
  platform: Platform
  /** update：上架项、组件、这个平台上的作品 ID；new 时为 null / 空。 */
  listing_id: number | null
  component_id: number | null
  component_name: string
  item_id: string
  /** 作品名（资料里的 item_name）；还没填时为空。 */
  title: string
  /** 每次改动加 1：改资料、提交审批、撤回、批准、退回、撤销都要带上看到的这一版。 */
  revision: number
  created_by: number | null
  /** 提交人现在的显示名；提交人的账号已删除时为空字符串（见 creator_deleted）。 */
  creator_name: string
  /** 提交人的账号已删除（created_by 为 null）：显示「已删除的账号」。 */
  creator_deleted?: boolean
  created_at: UnixSeconds
  updated_at: UnixSeconds
  /** 最近一次提交审批。 */
  submitted_at: UnixSeconds | null
  /**
   * 最近一次审批动作是什么：returned 退回、approved 批准、cancelled 审批人撤销；没有过为 null（再提交、撤回都不清它）。
   * reviewed_by、reviewed_at、review_note 说的就是那一次。后端还没给这个字段时没有这个键（前端按状态和时刻推）。
   */
  review_decision?: 'returned' | 'approved' | 'cancelled' | null
  /** 最近一次审批（批准、退回、审批人撤销）的人、时刻、意见。 */
  reviewed_by: number | null
  /** 那个人现在的显示名；他的账号已删除时为空字符串（见 reviewer_deleted）。 */
  reviewer_name: string
  /** 做最近一次审批动作的人的账号已删除。 */
  reviewer_deleted?: boolean
  reviewed_at: UnixSeconds | null
  review_note: string
  /** 结束（撤销）的时刻。 */
  ended_at: UnixSeconds | null
  /** 文件清掉的时刻：提交人撤销自己的当场清，审批人撤销的满 14 天后清。 */
  files_purged_at: UnixSeconds | null
  /** 提交审批那一刻资料和全部文件的摘要；没提交过审批时为空字符串。 */
  content_digest: string
  can: SubmissionCan
  /** 提交审批还差的（代号，只在草稿、已退回时有）；什么都不差时为空数组。 */
  blockers: SubmissionBlocker[]
  /** blockers 每个代号的一句话（同提交审批失败时 409 的 detail，如「未填：作品名」）；没有 blockers 时没有这个键。 */
  blocker_details?: Record<string, string>
  /** 发往网易的状态（internal/submissions 的 SendView）；没发过时 null，后端还没给时没有这个键。 */
  send?: SubmissionSend | null
}

/**
 * 提交审批还差的：item_name 没有作品名；info 详情没有可见文字；package 新建作品没有资源包；no_change 更新却没有传文件、
 * 资料也和建草稿时一样；file_missing 有文件已经不在了；required_images 新建作品、图位配置读到了，有必填的宣传图没传；
 * image_slots 图位配置读到了，有宣传图的图位不在配置里、或宽高和图位不符（新建、更新都查，可以和 required_images 同时有）。
 * 资料的值（options 是 ready 且 supported 时查；更新只查资料里有、并且和现状不一样的键）：pri_type_locked 更新改了主类别；
 * sub_type、mod_second_type、mod_version 没选或不在选项里；labels 推荐标签不在选项里、重复、某组没选、超过上限；tags 模组标签
 * 重名；price 新建的定价不对；discount 限时折扣不对（不能打折、超出范围、折后价太低、日期不对、几段重叠）；price_locked 更新
 * 改了定价（不含折扣）。base_unread：更新类的提交，网易上的现状从来没读到过（读到过一次之后
 * 即使重读失败也不再有）。服务端的先后：……image_slots、这几条、no_change、file_missing。
 * 后端以后加的原样给出。
 */
export type SubmissionBlocker =
  | 'item_name'
  | 'info'
  | 'package'
  | 'no_change'
  | 'file_missing'
  | 'required_images'
  | 'image_slots'
  | 'pri_type_locked'
  | 'sub_type'
  | 'mod_second_type'
  | 'mod_version'
  | 'labels'
  | 'tags'
  | 'price'
  | 'price_locked'
  | 'discount'
  | 'base_unread'
  | 'dlc_type'
  | 'dlc_master'
  | 'prerequisite_item_ids'
  | 'pc_locked'
  | 'pc_config'
  | 'pc_not_allowed'
  | 'pc_item_name'
  | 'pc_sub_type'
  | 'pc_tags'
  | 'pc_brief'
  | 'pc_info'
  | 'pc_required_images'
  | 'pc_image_slots'
  | (string & {})

/** 列表里的文件：瘦的，没有 meta、sha256（那些在详情里）。 */
export type SubmissionListFile = Pick<SubmissionFile, 'id' | 'role' | 'slot' | 'name' | 'size' | 'content_type' | 'uploaded_at' | 'purged_at'>

/** 列表里的一份提交。 */
export type SubmissionSummary = SubmissionBase & {
  /** 文件，按编号（瘦的）。 */
  files: SubmissionListFile[]
}

/** GET /api/submissions 的一页（按编号从新到旧，before_id 往前翻）。 */
export type SubmissionPage = {
  items: SubmissionSummary[]
  /** 再往前翻一页带上的 before_id；没有更早的了为 null。 */
  next_before_id: number | null
}

export type SubmissionListQuery = {
  /** 只看某个状态；不传是全部。 */
  state?: SubmissionState
  /** 只看自己提交的（有全部范围的人用）。 */
  mine?: boolean
  before_id?: number
  limit?: number
}

/**
 * 钻石定价的一段限时折扣（资料里的 discount，最多 options.discount.max_segments 段，互不重叠）：begin_at 是开始那天北京时间 0 点、
 * end_at 是结束那天 23:59:59 的 Unix 秒；discount 是原价的百分数（60 = 六折）；vip_discount 不用传（服务端取同 discount）。
 * 只有钻石定价、档位 can_use_discount 时能打折，范围 [档位的 min_discount, options.discount.max]，折后价（price × discount ÷ 100
 * 向下取整）不低于档位的 min_diamond。
 */
export type SubmissionDiscount = { begin_at: UnixSeconds; end_at: UnixSeconds; discount: number; vip_discount?: number }

/** 网易上平台活动的一段折扣（base.activity_discounts，只读，不进资料）。 */
export type ActivityDiscount = SubmissionDiscount & { is_activity_discount: number }

/** 资料里的一个模组标签。source 由服务端定（网易现状里原有的照旧；新加的在默认标签表里 1、不在 0），前端原样带回或不带。 */
export type SubmissionTag = { name: string; source?: number }

/**
 * 资料：整份 JSON（form_schema 2）。平台认识的键在这里，别的键原样往返。
 * info 是过滤后的详情 HTML（插图写成 arris-file:<文件编号>，或这份提交的网易现状正文里原有的网易图片地址）；update_summary
 * 不能有空白，≤ 200 字；review_note ≤ 500 字。pri_type 主类别（新建手机版作品默认 2：add-ons）、sub_type 次类别、
 * mod_second_type 模组类别，整数；mod_version modAPI 版本；label_type_list 推荐标签（≤ 16 个）；tags 模组标签（≤ 20 个，
 * 名字 1–20 字、没有空白）；price_type free / diamond，price 价格，price_rank 档位（定价设置里档位数组的下标）；is_original
 * 是否原创。更新类的提交里没有的键是「照网易上的」，发 null 就是删掉这个键。
 * 同步生成电脑版（只对手机版 add-ons 起作用，别的提交里这些键按不认识的原样往返）：sync_pc 开关（没有这个键时新建是关、更新照
 * 网易现状）；pc_item_name 电脑版名称（≤ options.pc.name_limit）；pc_sub_type 次类别；pc_tags 标签编号（1–tag_limit 个）；
 * pc_brief 简介（纯文本，只许换行）；pc_info 介绍（HTML，同 info 的写法，和手机版共用详情插图）。
 * 前置组件与主包 / 副包（同样只对手机版 add-ons）：dlc_type 不设（"off"，没有这个键也是）/ 副包（"slave"）/ 主包（"master"，只会从
 * 网易现状预填、不能由人设）；dlc_master 副包指向的主包的作品编号（19 位数字的字符串）；prerequisite_item_ids 前置组件的作品编号
 * （字符串数组，最多 options.prerequisite_limit 个）。
 */
export type SubmissionForm = {
  item_name?: string
  info?: string
  update_summary?: string
  review_note?: string
  pri_type?: number
  sub_type?: number
  mod_second_type?: number
  mod_version?: string
  label_type_list?: number[]
  tags?: SubmissionTag[]
  price_type?: string
  price?: number
  price_rank?: number
  is_original?: boolean
  /** 限时折扣（按开始排好）；更新类的提交里折扣能改（加、改、去掉：全部去掉是空数组）。 */
  discount?: SubmissionDiscount[]
  sync_pc?: boolean
  pc_item_name?: string
  pc_sub_type?: number
  pc_tags?: number[]
  pc_brief?: string
  pc_info?: string
  dlc_type?: 'off' | 'slave' | 'master' | (string & {})
  dlc_master?: string
  prerequisite_item_ids?: string[]
  [key: string]: unknown
}

/** 一个编号加名字的选项（次类别、模组类别、推荐标签）。 */
export type IdTitle = { id: number; title: string }

/** 资料表单的选项（详情里的 options；来自网易的公开配置，按这份提交的账号）。 */
export type SubmissionFormOptions = {
  /** 同 slots_status：ready 三样配置都读到了；pending 还没读齐；failed 读失败过、还没有能用的。不是 ready 时各列表是空的。 */
  status: SlotsStatus
  fetched_at: UnixSeconds | null
  /** 这份提交的平台、主类别支不支持（手机版 add-ons）；为假时平台不提供选项、不查资料的值。 */
  supported: boolean
  sub_types: IdTitle[]
  mod_second_types: IdTitle[]
  /** modAPI 版本，原样的先后。 */
  mod_versions: string[]
  /** 推荐标签：每组至少选 1 个，合计不超过 label_limit。title：1 玩法、2 主题。 */
  label_groups: { group: number; title: string; items: IdTitle[] }[]
  /** 推荐标签合计最多几个；0 是配置里没有。 */
  label_limit: number
  /** 模组标签（资料的 tags）最多几个（表单配置的 item_tag_limit，读不到时 3）。超了保存不拦，提交审批、发送前挡（tags）。 */
  tag_limit: number
  /** 默认标签表（模组标签可以选这些，也可以自己写）。 */
  tags: string[]
  /** 定价方式：只有 free、diamond。 */
  price_types: { id: 'free' | 'diamond'; title: string }[]
  /** 钻石定价的档位，按 price 升序；rank 是资料里的 price_rank。 */
  price_ranks: { rank: number; price: number; min_diamond: number; can_use_discount: boolean; min_discount: number }[]
  /** 限时折扣的全局限制（配置没读到时也给）：折扣最大值、最多几段、日界的时区、服务端此刻北京日期今天 0 点（「今天」用它）。 */
  discount: { max: number; max_segments: number; utc_offset: number; today_begin_at: UnixSeconds }
  /** 同步生成电脑版：只在手机版 add-ons 的提交里有（电脑版作品、别的类型没有这个键）。 */
  pc?: SubmissionPCOptions
  /**
   * 能选的前置组件、主包：出自平台定时读的作品列表（同一个网易账号、手机版、在架的；主包不含这份提交自己的作品），按名字排。
   * 网易配置没读到时也给；作品列表还没读到时是空的。
   */
  prerequisites?: WorkOption[]
  dlc_masters?: WorkOption[]
  /** 前置组件最多几个（这一版 1）。 */
  prerequisite_limit?: number
}

/** 能选的一件作品（前置组件、主包）。 */
export type WorkOption = { item_id: string; name: string; status: string; listing_id: number }

/** 现状里提到的一件作品（主包、副包、前置组件）。 */
export type BaseWork = { item_id: string; item_name: string }

/** 现状里的主包 / 副包（只读）：type 是 off、slave、master（别的原样）；slaves 是这个主包名下全部副包（副包的详情里也有，含它自己）。 */
export type BaseDLC = { type: string; switch: boolean; master: BaseWork | null; slaves: BaseWork[]; online_dlc_id: string }

/**
 * 电脑版宣传图的一个图位（channel.comp）。网易的配置里没有必填标记：required 是平台推定的（required_inferred 为真时），
 * 更新时网易上已有图的图位不算缺。
 */
export type SubmissionPCSlot = { id: number; title: string; width: number; height: number; required: boolean; required_inferred: boolean }

/** 选项里电脑版这一块（同步生成电脑版）。 */
export type SubmissionPCOptions = {
  /** ready：电脑版一侧的配置都读到了；pending 还没读到（不能开同步）；failed 读失败过。不是 ready 时各列表是空的。 */
  status: SlotsStatus
  /** 主类别，固定 3（功能组件），不让人选。 */
  pri_type: number
  sub_types: IdTitle[]
  tags: IdTitle[]
  /** 标签最多几个（平台定的，没核实）。 */
  tag_limit: number
  /** tag_limit、brief_limit 是平台定的（没核实）。 */
  tag_limit_inferred: boolean
  brief_limit: number
  name_limit: number
  slots: SubmissionPCSlot[]
  /** 这份提交能不能开同步：新建恒真（配置读到了）；更新看网易现状。 */
  can_enable: boolean
  /** 更新：网易上已经同步，恒开、不能关。 */
  locked_on: boolean
  /** can_enable 为假的原因。 */
  disabled_reason?: 'pc_not_allowed' | 'pc_config'
}

/** 现状的一个宣传图图位。url 只给网易文件服务器（白名单主机）上的，别的为 null。 */
export type BaseImage = { slot: number; url: string | null; version: number }

/**
 * 网易上的现状（详情里的 base；只有更新类的提交有）：建草稿之后服务端在后台读这件作品的详情。pending 在读（之前读到的照旧
 * 给出）；ready 读到了；failed 最近一次读失败（error 是原因）。refresh_after 之后才能再要求重读。
 */
export type SubmissionNeteaseBase = {
  status: 'pending' | 'ready' | 'failed'
  fetched_at: UnixSeconds | null
  error?: string
  error_at?: UnixSeconds
  refresh_after: UnixSeconds
  /** 网易上的资料（预填的那些键里网易有的；info 是过滤后的）；还没读到过时 null。 */
  form: SubmissionForm | null
  images: BaseImage[]
  video: { url: string | null; cover: string | null; size: number } | null
  /** 资源包（不给地址）。 */
  packages: { name: string; size: number; md5: string }[]
  item_version: string
  /** 网易上的状态原文（online、reject、init……）。 */
  item_status: string
  /** 最近一次提审的时刻（网易给的原文，如 2026-12-06T17:10:00.000000+08:00）。 */
  apply_review_time: string
  /** 取现状的资料时截过的键（item_name、info、label_type_list、tags）；没有时空数组。 */
  truncated?: string[]
  /** 网易上平台活动的折扣（只读，不进资料，往网易传时原样带回）；没有时空数组（旧的后端没有这个键）。 */
  activity_discounts?: ActivityDiscount[]
  /** 网易上现有的电脑版宣传图（按图位编号；version 为 0 的是现行配置里没有的旧图位，只读）；没有时空数组。 */
  pc_images?: BaseImage[]
  /** 同步出来的电脑版那件的作品 ID；没同步时空串。 */
  pc_item_id?: string
  /** 网易说这件作品能不能同步生成电脑版；读不到时 null。 */
  can_synchronize_pc?: boolean | null
  /** 手机版 add-ons：网易上的主包 / 副包；详情里没有、别的提交为 null。 */
  dlc?: BaseDLC | null
  /** 手机版 add-ons：网易上的前置组件；没有时空数组。 */
  prerequisites?: BaseWork[]
}

/** 提交里的一个文件。 */
export type SubmissionFile = {
  id: number
  role: FileRole
  /** 宣传图的图位编号；别的位置为 null。 */
  slot: number | null
  /** 上传者给的文件名（只用来显示）。 */
  name: string
  size: number
  sha256: string
  /** 服务端检查时认出来的类型。 */
  content_type: string
  /**
   * 检查时读出来的东西（不超过 64 KiB）：图片 {format, width, height}；视频 {duration_ms, codec, width, height}；资源包
   * {entries（真实的条目数）, unpacked_size（解压后的字节数）, files（按路径排的前 100 个 {path, size}，路径截到 256 个字）,
   * manifests（[{path, name, uuid, version, modules}]）, truncated（截过时为 true）}。
   */
  meta: Record<string, unknown>
  uploaded_at: UnixSeconds
  /** 文件已经清掉（提交人撤销时当场、审批人撤销满 14 天）：行和 SHA-256 还在，内容取不到了（410 file_purged）。 */
  purged_at: UnixSeconds | null
}

/** 上限和已用（字节）。 */
export type SubmissionLimits = {
  /** 各位置每个文件的上限。 */
  files: Record<FileRole, number>
  /** 一份提交全部文件的合计上限。 */
  submission: number
  /** 这份提交已经用了多少。 */
  used: number
  /** 详情插图最多几个。 */
  detail_images: number
  /** 建议的分片大小。 */
  chunk_size: number
  /** 一片最多多少字节。 */
  max_chunk_size: number
}

/** 宣传图的图位（来自网易的作品表单配置，按编号；不含只有 VIP 能用的）。required：必填（新建作品时没有图就不能提交审批）。 */
export type SubmissionSlot = {
  id: number
  title: string
  width: number
  height: number
  required: boolean
  /** 配置里这个图位的版本（发往网易时 channel 带上）；后端还没给时没有这个键。 */
  version?: number
}

/** 图位配置的状态：ready 读到了（slots 为空就是这个平台没有图位）；pending 还没读到；failed 读失败过、还没有能用的配置。 */
export type SlotsStatus = 'ready' | 'pending' | 'failed'

/** GET /api/submissions/{id}：一份提交和它的资料、文件。 */
export type SubmissionDetail = SubmissionBase & {
  /** 作品操作（已传到网易的提交、看的人有 works.operate 时才有这个键）：网易上的状态、能不能提审 / 撤回提审、最近一次操作。 */
  work?: WorkSummary
  /** 文件，按编号（带 meta、sha256）。 */
  files: SubmissionFile[]
  form: SubmissionForm
  /** 资料格式的版本。 */
  form_schema: number
  limits: SubmissionLimits
  /** 图位：slots_status 不是 ready 时是空数组。 */
  slots: SubmissionSlot[]
  slots_status: SlotsStatus
  /** 图位配置是什么时候从网易读到的；还没读到时没有这个键。 */
  slots_fetched_at?: UnixSeconds
  /** 资料表单的选项。 */
  options: SubmissionFormOptions
  /** 网易上的现状：只有更新类的提交有（新建作品的没有这个键）。 */
  base?: SubmissionNeteaseBase
}

/** POST /api/uploads/{upload_id}/complete：结束上传的回答是文件，另带提交新的 revision。 */
export type CompletedFile = SubmissionFile & { submission_revision: number }

/** POST /api/submissions：建草稿。 */
export type SubmissionCreate = { kind: SubmissionKind; account_id: number; platform: Platform; listing_id?: number }

/** PATCH /api/submissions/{id}：改资料（按键合并：带了的键换成新值，值为 null 的删掉）。 */
export type SubmissionPatch = { revision: number; form: Record<string, unknown> }

/** 提交审批、撤回、批准、退回、撤销。 */
export type SubmissionAction = 'submit' | 'withdraw' | 'approve' | 'return' | 'cancel'

/** 建草稿时能选的：启用中的网易账号；各账号各平台里他能更新的上架项。 */
export type SubmissionOptions = {
  accounts: { id: number; label: string }[]
  listings: SubmissionListingOption[]
}

export type SubmissionListingOption = {
  /** 上架项（listings）的编号。 */
  id: number
  account_id: number
  platform: Platform
  component_id: number
  component_name: string
  item_id: string
  /** 网易侧的上架状态原文（online、reviewing……）。 */
  status: string
  /** 这个上架项已经有一份没结束的提交（再建会被拒：409 submission_open）。 */
  has_open_submission: boolean
  /** 那份提交的编号：只在当前这个人看得到它时有，否则（以及没有时）为 null。 */
  open_submission_id: number | null
}

// ───────────────────────── 发往网易（internal/submissions 的 send.go、send_guard.go、send_body.go）─────────────────────────

/** state 是 sending 时的阶段：uploading 传文件中、awaiting_commit 待确认、committing 已确认正在准备写、writing 写作品中；别的状态为空串。 */
export type SendPhase = 'uploading' | 'awaiting_commit' | 'committing' | 'writing' | ''

/** 最近一次写作品（或准备步骤）的结果；还没有时空串。 */
export type SendResult = 'ok' | 'rejected' | 'no_login' | 'unknown' | 'queued' | 'not_sent' | 'failed' | ''

/** 正在传的文件和字节进度。 */
export type SendProgress = { file_id: number; role: FileRole; slot: number | null; name: string; size: number; sent: number }

/** 核对时作品列表里写之后新出现的一件。 */
export type SendCheckItem = {
  /** 完整的作品编号（算成功时要传），界面上显示后几位。 */
  item_id: string
  name: string
  status: string
  /** 作品列表里的建立时刻原文；没给时空串。 */
  create_time: string
  /** 和这份提交的作品名一样（规整过之后比）。 */
  same_name: boolean
  /** 建立时刻晚于第一次写。 */
  after_write: boolean
  /** 网易回过的、已经落库的作品编号。 */
  recorded: boolean
  /** 平台自己认的结果：same 平台认出来的（凭什么见 match_by）、different 不是它、unknown 认不出；已落库的那件为空串。 */
  match: 'same' | 'different' | 'unknown' | '' | (string & {})
  /**
   * match 是 same 时凭什么认出来的（提交 b539381）：url 有一个文件的地址和回执一样——认出了那次建成的作品；md5 只有资源包的 md5 一样——
   * 可能是那次建成的，也可能是有人用同一个资源包另建的，选中它要带 confirmed_platform_created；不是 same 时空串。
   */
  match_by: 'url' | 'md5' | '' | (string & {})
  /** 比了什么、为什么。 */
  match_reason: string
}

/** 更新的核对：发出去的键里网易最新详情和发出去的不一样的（资料的写法）。 */
export type SendCheckDiff = { key: string; sent: unknown; now: unknown }

/** 核对的结果（结果不明、等确认排队时；POST …/send/check 之后）。 */
export type SendCheck = {
  kind: SubmissionKind
  checked_at: UnixSeconds
  /**
   * 新建：created 编号已落库、matched 平台认出来有一件就是这次建成的、found 有写之后新出现、认不出的作品、none 没有（或新出现的
   * 都认出来不是它）；更新：applied 生效、not_applied 没生效、partial 介于两者之间。
   */
  outcome: 'created' | 'matched' | 'found' | 'none' | 'applied' | 'not_applied' | 'partial' | (string & {})
  /** 新建：这次读到的作品列表不完整（这次核对不算有效）。 */
  list_incomplete: boolean
  /** 不完整的说明；完整时空串。 */
  list_problem: string
  /** 新建：写之后新出现的全部作品（同名的在前，最多 50 件）。 */
  found: SendCheckItem[]
  /** 更新：和发出去的不一样的键。 */
  diffs: SendCheckDiff[]
  /** 更新：比过的键数。 */
  compared: number
  version_before: string
  version_now: string
  can_mark_sent: boolean
  /** 此刻能再发一次（同 send.retry.allowed）。 */
  can_retry: boolean
  /**
   * 这份新建还没写过、写之前被账号名下那条未了结的新建挡住（error_code uncertain_create_found）：那一条；found 是它的基线之后
   * 新出现的作品。别的为 null（旧的记录没有这个键）。
   */
  uncertain_create?: UncertainRef | null
}

/** 账号名下一条未了结的新建（发送的核对里引用的那一条）。 */
export type UncertainRef = {
  id: number
  /** 那次新建是哪份提交的；提交被永久删除后 null。 */
  submission_id: number | null
  item_name: string
  first_write_at: UnixSeconds
  /** 已经了结时怎么了结的；没了结时空串。 */
  resolution: 'sent' | 'matched' | 'not_created' | ''
  /** 这一份的资源包和那次新建的一样：同一件作品，只能算成功并选中它。 */
  same_work: boolean
  /** 那一条已经认领了作品，而这一份的资源包和它一样：这个包已经建成了作品，再发被挡（same_work_claimed），只能放弃。 */
  claimed: boolean
}

/** 账号名下未了结的新建不能了结的一条原因。 */
export type UncertainBlocker = {
  code: 'already_resolved' | 'submission_open' | 'resolve_too_soon' | 'list_incomplete' | 'same_name_found' | 'same_found' | 'nothing_found' | (string & {})
  detail: string
}

/** GET /api/netease/accounts/{account_id}/uncertain-creates 的一条。 */
export type UncertainCreate = {
  id: number
  account_id: number
  item_name: string
  submission_id: number | null
  /** 那份提交此刻的状态；删了为空串。 */
  submission_state: SubmissionState | ''
  first_write_at: UnixSeconds
  uncertain_at: UnixSeconds
  /** 那份提交最后一次写作品的时刻（24 小时从它算）；没有时同 uncertain_at。 */
  last_write_at: UnixSeconds
  /** 离 last_write_at 多久。 */
  age_seconds: number
  /** 最早能了结成「没建成」、选中认不出（不是就是它、也不同名）的作品的时刻：last_write_at 加 24 小时。 */
  resolvable_at: UnixSeconds
  created_at: UnixSeconds
  /** 此刻作品列表里那份基线之后新出现的全部作品（认过的；同名的在前）。 */
  found: SendCheckItem[]
  /** found 里同名的编号（有同名的不能了结成没建成，只能选中它）。 */
  same_name: string[]
  can: { not_created: boolean; matched: boolean }
  blockers: { not_created: UncertainBlocker[]; matched: UncertainBlocker[] }
  /** 了结之后：怎么了结的（列表里都是空串）。 */
  resolution: 'sent' | 'matched' | 'not_created' | ''
  matched_item_id: string
  resolved_at: UnixSeconds | null
}

/** GET /api/netease/accounts/{account_id}/uncertain-creates：没有时不读网易（read_at 为 0）。 */
export type UncertainList = {
  account_id: number
  read_at: UnixSeconds
  list_complete: boolean
  list_problem: string
  items: UncertainCreate[]
}

/** POST …/uncertain-creates/{create_id}/resolve 的请求体。 */
export type UncertainResolveInput = {
  decision: 'not_created' | 'matched'
  item_id?: string
  confirmed_not_on_netease?: boolean
  /** matched 选的不是认出来的（就是它）、也不同名的作品时必须为 true（另要离最后一次写满 24 小时、列表完整）。 */
  confirmed_same_work?: boolean
  /** matched 选的是只凭资源包 md5 认出来的（match_by md5）作品时必须为 true：在网易的网页上看过，确实是那次建的。 */
  confirmed_platform_created?: boolean
}

/** GET /api/netease/uncertain-creates/summary（works.operate，只查库）：全部网易账号名下没了结的新建的条数。 */
export type UncertainSummary = {
  total: number
  /** 有没了结的新建的账号（open > 0），按账号的排序。 */
  accounts: { account_id: number; account_label: string; open: number }[]
}

/** 不能再发的第一个原因；能再发时空串。 */
export type SendRetryBlocked =
  | 'item_created'
  | 'found_on_netease'
  | 'list_incomplete'
  | 'baseline_missing'
  | 'retry_too_soon'
  | 'checks_required'
  | 'update_applied'
  | 'update_partial'
  | 'uncertain_create_found'
  | 'same_work_claimed'
  | ''
  | (string & {})

/** 结果不明、等确认排队时：此刻能不能再发（按此刻的时间算）。 */
export type SendRetry = {
  allowed: boolean
  blocked: SendRetryBlocked
  /** blocked 的一句话。 */
  reason: string
  /** 最早能再发的时刻（新建离那次写 30 分钟，更新 10 分钟）。 */
  wait_until: UnixSeconds
  wait_seconds: number
  /** 已经做过几次有效核对、要几次（新建 2，更新 1）。 */
  clean_checks: number
  checks_needed: number
  /** 下一次核对最早什么时候做才算数；够了时为 0。 */
  next_check_at: UnixSeconds
}

/** 详情、列表里的 send。 */
export type SubmissionSend = {
  phase: SendPhase
  pause_before_commit: boolean
  /** 最近一次发起发送的人；null 是这个人的账号已删除（见 started_by_deleted）。 */
  started_by: number | null
  /** 发起的人现在的显示名；账号已删除时 null。 */
  started_by_name: string | null
  started_by_deleted: boolean
  started_at: UnixSeconds
  updated_at: UnixSeconds
  files_total: number
  files_done: number
  /** 正在传的文件（只在传文件中、正传着时有）。 */
  current: SendProgress | null
  /** 往网易发过几次写作品的请求。 */
  writes: number
  result: SendResult
  /** 失败、结果不明、排队的代号；没有时空串。 */
  error_code: string
  /** 平台的说明（一句话）。 */
  reason: string
  http_status: number | null
  /** 网易回复的原文（照显示）。 */
  netease_status: string
  netease_msg: string
  /** 网易回复里 errors 的原文：字段 →（子字段 / 下标 →）文案数组；没有时 null。 */
  netease_errors: unknown
  queue_length: number | null
  item_id: string
  /** 新建成功后挂上的上架项。 */
  listing_id: number | null
  item_status: string
  item_version: string
  check: SendCheck | null
  /** 只在结果不明、等确认排队时有。 */
  retry: SendRetry | null
  finished_at: UnixSeconds | null
  /** 结果不明 / 等确认排队之后由人放弃了（提交的 state 是 cancelled）。 */
  abandoned: boolean
  abandoned_at: UnixSeconds | null
  /** 资料要求挂到主包下、这一版没随发送写出（在网易开发者平台的网页上挂）。 */
  dlc_not_sent: boolean
  /** 新建写之前被账号名下哪一条未了结的新建挡住（uncertain_create_found / uncertain_create_unresolved）；别的为 null。 */
  uncertain_create_id: number | null
  /** 这一次要用的文件里最早的一份回执是什么时候传的；还没有时 null。 */
  receipts_oldest_at: UnixSeconds | null
  /** 回执在这之前确认（写作品）有效：最早一份加 2 小时；过了点确认 409 receipts_stale（回执作废、发送失败，重新发送会重传）。 */
  receipts_valid_until: UnixSeconds | null
}

/** 预览里要传的一个文件（按正文里的先后）。 */
export type SendPreviewFile = {
  file_id: number
  role: FileRole
  slot: number | null
  name: string
  size: number
  file_type: string
  /** true 私有主机，false 公开主机。 */
  secure: boolean
  host: string
  uploaded: boolean
  uploaded_at: UnixSeconds | null
  url: string | null
}

/** 审批之后网易那边又变了的键。 */
export type SendDrift = { key: string; snapshot: unknown; latest: unknown; overwritten: boolean }

/** 正文里没有实证的写法。 */
export type SendUnverified = { key: string; how: string; basis: string; check: string }

/** GET /api/submissions/{id}/send/preview：不发任何请求，给出发往网易时要做什么。 */
export type SendPreview = {
  kind: SubmissionKind
  state: SubmissionState
  phase: SendPhase
  blockers: string[]
  blocker_details: Record<string, string>
  warnings: string[]
  warning_details: Record<string, string>
  files: SendPreviewFile[]
  method: string
  path: string
  /** 写作品的正文：回执的位置是占位的文字；拼不出时 null（见 body_error）。 */
  body: Record<string, unknown> | null
  body_error?: string
  /** 更新：正文合在哪份详情上。 */
  base_from: 'none' | 'snapshot' | 'latest'
  removed_keys: string[]
  changed_keys: string[]
  drifted: SendDrift[]
  unverified: SendUnverified[]
  /** 最近一次真的发出去的正文（签名打码、键按字典序）；没写过时 null。 */
  sent_body: Record<string, unknown> | null
  /** 同 send.receipts_oldest_at、receipts_valid_until。 */
  receipts_oldest_at?: UnixSeconds | null
  receipts_valid_until?: UnixSeconds | null
}

/** POST …/send/resolve 的请求体。 */
export type SendResolveInput = {
  revision: number
  decision: 'sent' | 'retry' | 'abandon' | 'different_work'
  item_id?: string
  /** 定成另一件作品要带 true。 */
  confirmed_different_work?: boolean
  /** 再发要带 true。 */
  confirmed_not_on_netease?: boolean
  /** 放弃要带 true。 */
  confirmed_abandon?: boolean
  /** 算成功选中的是只凭资源包 md5 认出来的（match_by md5）作品时必须为 true：在网易的网页上看过，确实是这次建的。 */
  confirmed_platform_created?: boolean
}
