import type { UnixSeconds } from './common'

/*
 * 管理：平台的登录账号、角色、权限节点登记表、审计日志（internal/api/routes_admin.go）。
 * 字段名与 Go 的 JSON 标签一致：internal/iam 的 UserView、RoleView、NodeView、CreatedUser、TempPassword，
 * internal/audit 的 Item、Page。账号的授权组件字段叫 component_ids。
 *
 * 「写法」是角色或账号上保存的权限写法：单个节点（payments.manage）、通配（payments.* / *）、否定（-payments.view.all）。
 * 「生效权限」是服务端按全部写法解析出来的节点名（只含登记表里的节点）。
 */

/** 权限节点登记表里的一项（GET /api/auth/permission-nodes，按后台的展示顺序）。 */
export type PermissionNodeInfo = {
  key: string
  /** 给人看的说明，如「新增、删除打款记录」。 */
  label: string
  /** 分组，如「打款」「系统」。 */
  group: string
  /** 持有它的账号必须启用双因素身份认证（能改钱、改账号或看审计的节点）。 */
  privileged: boolean
}

/** 账号所属的一个角色。 */
export type RoleRef = {
  id: number
  name: string
  display_name: string
}

/** 账号管理里的一个账号（GET /api/admin/users，按 id）。 */
export type AdminUser = {
  id: number
  /** 登录用的用户名，2–32 位字母、数字、下划线、点或短横线；不区分大小写，建好后不能改。 */
  username: string
  display_name: string
  /** 绑定的成员：.own 数据范围就是这位成员的数据。null = 没绑定。 */
  member_id: number | null
  member_name: string | null
  /** 停用的账号不能登录，停用时它的全部会话已被吊销。 */
  is_active: boolean
  /** 还在用临时密码（新建或被重置过），登录后必须先改密码。 */
  must_change_password: boolean
  totp_enabled: boolean
  /** 生效权限里有特权节点，必须启用双因素身份认证；没开时登录后只能先去设置。 */
  totp_required: boolean
  /**
   * 在陌生设备（没在上面成功登录过这个账号的浏览器）上登录这个账号，失败次数达到上限、正在锁定中。
   * 带着「已识别设备」标记的浏览器不受这个锁定的影响。
   */
  locked: boolean
  /** 锁到什么时候；没锁为 null。 */
  locked_until: UnixSeconds | null
  /**
   * 最近 24 小时里陌生设备登录这个账号失败的次数（含进行中的）。一直在涨说明有人在撞这个账号的密码：
   * 被锁期间的尝试直接拒绝、不记，所以撞的人要一直锁着它，这个数大约每 15 分钟涨 5。
   */
  failed_logins_24h: number
  /** 身份确认（改密码、双因素身份认证相关的操作）输错太多被锁到什么时候；没锁为 null。登录不受它影响。 */
  reauth_locked_until: UnixSeconds | null
  /** 成功的登录太频繁、暂停登录（登录限速）到什么时候；没有为 null。解锁不清它。 */
  throttled_until: UnixSeconds | null
  /**
   * 这个账号的已识别设备里失败次数到了上限、被锁着的，最晚锁到什么时候；没有为 null。只锁了已识别设备时 locked 是 false、
   * 这一项不是 null；解锁清这一路。
   */
  device_locked_until: UnixSeconds | null
  /** 还有效的「已识别设备」个数：他在这些浏览器上成功登录过，那里登录不受按用户名锁定的影响。 */
  known_devices: number
  last_login_at: UnixSeconds | null
  /** 上次登录的来访地址；从没登录过为 null。 */
  last_login_ip: string | null
  created_at: UnixSeconds
  roles: RoleRef[]
  /** 单独加给这个账号的写法（字母序）。 */
  nodes: string[]
  /** 额外授权的组件：除了自己有分成、负责的组件之外，还能看这些组件的流水。 */
  component_ids: number[]
  /** 生效权限（字母序）。 */
  permissions: string[]
  /** 还没过期的会话个数（在几处登录着）。 */
  active_sessions: number
  /** 看的人能不能删除这个账号（列表、新建、修改的回答里都带）。后端还没给时没有这个键。 */
  can_delete?: boolean
  /** 不能删的原因：自己、删了就没有拥有全部权限的启用账号、权限比看的人多；能删时为 null。 */
  delete_blocker?: UserDeleteBlocker | null
  /**
   * 看的人能怎么改自己绑定的成员：只在看的人自己那一行有，别人的行为 null；后端还没给时没有这个键。
   * any 能绑定、换绑到任何成员；unbind_only 只能解绑（绑到别的成员会多看到那位成员的数据，PATCH 回 403）。
   */
  self_member?: SelfMemberRule | null
}

export type UserDeleteBlocker = 'self' | 'last_admin' | 'not_manageable'

export type SelfMemberRule = 'any' | 'unbind_only'

/** DELETE /api/admin/users/{id} 的回答：删掉的是谁，连带没了的东西各几个。 */
export type DeletedUser = {
  id: number
  username: string
  display_name: string
  /** 还有效的会话。 */
  sessions: number
  /** 还有效的已识别设备。 */
  devices: number
  /** 还能用的访问令牌。 */
  tokens: number
  qq_bindings: number
  /** 自动撤销的提交（草稿、待审批、已退回）。 */
  submissions_cancelled: number
}

/** POST /api/admin/users 的请求体。不传的数组当空数组。 */
export type CreateUserInput = {
  username: string
  display_name: string
  member_id?: number | null
  role_ids?: number[]
  nodes?: string[]
  /** 非空时操作人需要 income.view.all。 */
  component_ids?: number[]
}

/** 新建账号的结果。临时密码只在这一次响应里出现。 */
export type CreatedUser = {
  user: AdminUser
  temp_password: string
}

/**
 * PATCH /api/admin/users/{id}：只改带了的字段。member_id 传 null 是解绑；数组传空数组是清空。
 * 除了 display_name，其余字段都不能对自己改（400 self_change）。改 component_ids（含清空）需要 income.view.all。
 */
export type UserPatch = {
  display_name?: string
  member_id?: number | null
  role_ids?: number[]
  nodes?: string[]
  is_active?: boolean
  component_ids?: number[]
}

/** 重置密码的结果，只显示这一次。 */
export type TempPassword = {
  temp_password: string
}

/** 角色管理里的一个角色（GET /api/admin/roles：系统角色在前，其余按 id）。 */
export type AdminRole = {
  id: number
  /** 标识，小写字母开头的 2–32 位小写字母、数字、下划线或短横线；建好后不能改。 */
  name: string
  display_name: string
  description: string
  /** 系统角色（管理员）：不能改，也不能删。 */
  is_system: boolean
  /** 写法（字母序）。 */
  nodes: string[]
  /** 这些写法实际放行的节点（字母序）。 */
  permissions: string[]
  /** 持有这个角色的账号个数（含停用的）。 */
  user_count: number
}

/** POST /api/admin/roles 的请求体。 */
export type CreateRoleInput = {
  name: string
  display_name: string
  description?: string
  nodes?: string[]
}

/** PATCH /api/admin/roles/{id}：只改带了的字段；nodes 传空数组是清空。 */
export type RolePatch = {
  display_name?: string
  description?: string
  nodes?: string[]
}

/** 审计日志的一行（新的在前）。 */
export type AuditItem = {
  id: number
  /** 操作人的账号 id；系统任务、命令行、用户名不存在的登录失败时为 null。 */
  user_id: number | null
  /** 操作人：系统任务是 system，命令行是 cli；登录失败时是输入的用户名。 */
  username: string | null
  /** user_id 为 null 是因为账号已删除（username 仍是当时的用户名）；系统动作、没登录成功的、对不上账号的历史记录为 false。 */
  user_deleted: boolean
  /** 形如 admin.user_created。 */
  action: string
  /** 操作对象：用户名、角色标识、组件 id、结算期 id、网易账号名称…… */
  target: string | null
  /** 存进去的 JSON 文本，原样给出；没有详情时为 null。 */
  detail: string | null
  /** 来访 IP；系统任务是 server，命令行是 cli。 */
  ip: string | null
  created_at: UnixSeconds
  /** 经个人访问令牌做的：令牌的编号、名字、前缀（arris_pat_ 加 8 位）；不是经令牌的（或令牌随账号删掉了）为 null。 */
  token_id: number | null
  token_name: string | null
  token_prefix: string | null
}

/**
 * 一页审计日志。next_before_id 不为 null 时还有更早的记录，把它作为下一页的 before_id。
 * total 是符合筛选条件的总条数（不管翻到了哪一页）。
 */
export type AuditPage = {
  items: AuditItem[]
  next_before_id: number | null
  total: number
}

/** GET /api/admin/audit 的查询条件。各条件同时满足；空的、不传的不筛。 */
export type AuditQuery = {
  /** 动作前缀，如 admin.role_。 */
  action?: string
  /** 动作，精确匹配，如 auth.user_locked。 */
  exact_action?: string
  /** 操作人，精确匹配、不区分大小写。 */
  username?: string
  /** 操作对象（用户名、角色标识、来访地址……），精确匹配、不区分大小写，最多 200 个字符。 */
  target?: string
  /** 时间段的开始（Unix 秒，含）。 */
  from?: UnixSeconds
  /** 时间段的结束（Unix 秒，不含）。 */
  to?: UnixSeconds
  /** 只看 id 比它小的（翻页游标）。 */
  before_id?: number
  /** 每页条数，1–200，默认 50。 */
  limit?: number
}

/** 选成员用的名单（GET /api/members 的一部分）。 */
export type MemberOption = {
  id: number
  name: string
  is_active: boolean
}

/** 选组件用的名单（GET /api/components 的一部分）。 */
export type ComponentOption = {
  id: number
  /** 从未上架（组件列表的 never_listed）：选择框默认不列。 */
  unlisted: boolean
  /** 网易侧的作品名，可能为空（界面退回显示 item_id）。 */
  name: string
  item_id: string
  account_label: string
}
