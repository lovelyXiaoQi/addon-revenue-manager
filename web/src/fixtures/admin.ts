import type { AdminRole, AdminUser, AuditItem, ComponentOption, MemberOption, PermissionNodeInfo } from '@/types/admin'

import { resolveWith } from '../lib/perm.ts'
import { accountLabel } from './accounts.ts'
import { COMPONENTS, componentFlags } from './components.ts'
import { MEMBERS, memberById } from './members.ts'
import { NOW, TODAY } from './now.ts'

/*
 * 账号、角色、审计的示例数据（只在开发服务器上选了示例身份时用，见 src/api/sample.ts）。
 * 示例身份「管理员」是 1 号账号 admin，「成员甲」是 2 号账号 jia，「成员丁」是 6 号账号 ding，与 fixtures/auth.ts 一致。
 *
 * 能演示的情况：管理员、财务、普通成员、只读、访客几种角色的账号；一个自定义角色（运营：通配 + 否定）；
 * 停用的（成员戊）、被锁的（成员丙）、还没改初始密码的（成员乙）、该设置双因素身份认证还没设置的（成员丁：运营角色里有特权节点）；
 * 只管账号的（账号管理：示例身份之一，看得到删除的三种不能删）；
 * 单独写法里有否定的（顾问：只读但看不到所有人的打款）、有授权组件的（外包美术）；几十条各种动作的审计记录。
 * 示例数据模式下的写操作会真的改这里的内存（刷新页面复原）；规则的模拟在 src/api/endpoints/admin.ts。
 */

/** 权限节点登记表：与 Go 的 internal/perm 的 registry 一字不差。 */
export const PERMISSION_REGISTRY: readonly PermissionNodeInfo[] = [
  { key: 'balance.view.own', label: '查看自己的应得、已付和结余', group: '账目', privileged: false },
  { key: 'balance.view.all', label: '查看所有成员的应得、已付和结余', group: '账目', privileged: false },
  { key: 'payments.view.own', label: '查看自己的打款记录', group: '打款', privileged: false },
  { key: 'payments.view.all', label: '查看所有人的打款记录', group: '打款', privileged: false },
  { key: 'payments.manage', label: '新增、删除打款记录', group: '打款', privileged: true },
  { key: 'income.view.own', label: '查看自己有分成、负责或被授权的组件流水', group: '流水与结算', privileged: false },
  { key: 'income.view.all', label: '查看全部流水，含各账号到账金额', group: '流水与结算', privileged: false },
  { key: 'income.manage', label: '创建结算期、录入到账金额、计算分成', group: '流水与结算', privileged: true },
  { key: 'members.view', label: '查看成员列表', group: '成员与组件', privileged: false },
  { key: 'members.manage', label: '新增、修改成员', group: '成员与组件', privileged: true },
  { key: 'items.view', label: '查看组件和分成比例', group: '成员与组件', privileged: false },
  { key: 'items.manage', label: '登记组件、设置负责人和分成比例', group: '成员与组件', privileged: true },
  { key: 'uploads.submit', label: '准备和提交上传', group: '上传', privileged: false },
  { key: 'uploads.view.own', label: '查看自己的提交', group: '上传', privileged: false },
  { key: 'uploads.view.all', label: '查看全部提交', group: '上传', privileged: false },
  { key: 'uploads.review', label: '审批提交', group: '上传', privileged: true },
  { key: 'works.operate', label: '提审、撤回、自测、上架、预约上架、改价', group: '上传', privileged: true },
  { key: 'promotions.view', label: '查看各网易账号的推广位申请记录、资格和排期预演', group: '上传', privileged: false },
  { key: 'promotions.materials.own', label: '维护自己负责的组件推广素材', group: '上传', privileged: false },
  { key: 'promotions.materials.all', label: '维护全部推广素材和账号预演规则', group: '上传', privileged: false },
  { key: 'promotions.apply', label: '核对图文、上传并申请单件推广位', group: '上传', privileged: true },
  { key: 'promotions.schedule', label: '授权、暂停每周自动申请推广位', group: '上传', privileged: true },
  { key: 'sync.manage', label: '设置拉取计划、手动拉取流水', group: '系统', privileged: true },
  { key: 'settings.netease', label: '管理网易开发者账号', group: '系统', privileged: true },
  { key: 'settings.notify', label: '设置通知渠道，查看和重发通知', group: '系统', privileged: true },
  { key: 'settings.brand', label: '设置团队名称和图标', group: '系统', privileged: true },
  { key: 'admin.users', label: '管理账号：创建、重置密码、停用、分配角色', group: '系统', privileged: true },
  { key: 'admin.roles', label: '管理角色和权限节点', group: '系统', privileged: true },
  { key: 'admin.audit', label: '查看审计日志', group: '系统', privileged: true },
]

/*
 * 下面凡是要计算的都写成函数，不放在模块顶层：生产构建里没人调用示例数据，
 * 顶层的函数调用在打包工具看来可能有副作用，会把整份示例数据留在包里（见 api/sample.ts 的说明）。
 */

/** 登记表里全部节点的 key（展示顺序）。 */
export function registryKeys(): string[] {
  return PERMISSION_REGISTRY.map((n) => n.key)
}

function isPrivileged(key: string): boolean {
  return PERMISSION_REGISTRY.some((n) => n.key === key && n.privileged)
}

// ───────────────────────── 角色 ─────────────────────────

export type RoleRecord = Pick<AdminRole, 'id' | 'name' | 'display_name' | 'description' | 'is_system' | 'nodes'>

const roles: RoleRecord[] = [
  { id: 1, name: 'admin', display_name: '管理员', description: '全部权限', is_system: true, nodes: ['*'] },
  {
    id: 2,
    name: 'finance',
    display_name: '财务',
    description: '打款、录入到账、计算分成、管理拉取',
    is_system: false,
    nodes: [
      'balance.view.all',
      'income.manage',
      'income.view.all',
      'items.view',
      'members.view',
      'payments.manage',
      'payments.view.all',
      'settings.netease',
      'sync.manage',
    ],
  },
  {
    id: 3,
    name: 'member',
    display_name: '成员',
    description: '只看自己的账',
    is_system: false,
    // 0015 给「成员」加了准备、提交和看自己的提交
    nodes: ['balance.view.own', 'income.view.own', 'payments.view.own', 'uploads.submit', 'uploads.view.own'],
  },
  {
    id: 4,
    name: 'viewer',
    display_name: '只读',
    description: '只读',
    is_system: false,
    nodes: ['balance.view.all', 'income.view.all', 'items.view', 'members.view', 'payments.view.all'],
  },
  { id: 5, name: 'visitor', display_name: '访客', description: '只看授权组件的流水', is_system: false, nodes: ['income.view.own'] },
  {
    id: 6,
    name: 'ops',
    display_name: '运营',
    description: '看组件和全部流水、维护负责人和分成比例；不能创建结算期、不碰打款',
    is_system: false,
    nodes: ['-income.manage', 'income.*', 'items.*', 'members.view'],
  },
]

export const ROLES: readonly RoleRecord[] = roles

export function roleRecordById(id: number): RoleRecord | undefined {
  return roles.find((r) => r.id === id)
}

export function addRole(record: Omit<RoleRecord, 'id' | 'is_system'>): RoleRecord {
  const role: RoleRecord = { ...record, id: Math.max(0, ...roles.map((r) => r.id)) + 1, is_system: false }
  roles.push(role)
  return role
}

export function patchRole(id: number, patch: Partial<Pick<RoleRecord, 'display_name' | 'description' | 'nodes'>>): RoleRecord | undefined {
  const index = roles.findIndex((r) => r.id === id)
  const current = roles[index]
  if (!current) return undefined
  const next = { ...current, ...patch }
  roles[index] = next
  return next
}

/** 删掉角色，持有它的账号随之失去它（与数据库的级联删除相同）。 */
export function removeRole(id: number): void {
  const index = roles.findIndex((r) => r.id === id)
  if (index >= 0) roles.splice(index, 1)
  for (const user of users) user.role_ids = user.role_ids.filter((r) => r !== id)
}

// ───────────────────────── 账号 ─────────────────────────

export type UserRecord = Pick<
  AdminUser,
  | 'id'
  | 'username'
  | 'display_name'
  | 'member_id'
  | 'is_active'
  | 'must_change_password'
  | 'totp_enabled'
  | 'locked_until'
  | 'failed_logins_24h'
  | 'reauth_locked_until'
  | 'throttled_until'
  | 'device_locked_until'
  | 'known_devices'
  | 'last_login_at'
  | 'last_login_ip'
  | 'created_at'
  | 'nodes'
  | 'component_ids'
  | 'active_sessions'
> & { role_ids: number[] }

const MINUTE = 60
const HOUR = 3600
const DAY = 24 * HOUR

/** 没有锁定、没有失败记录、没有登录限速（各账号在这个基础上改）。 */
const CLEAN = { locked_until: null, failed_logins_24h: 0, reauth_locked_until: null, throttled_until: null, device_locked_until: null } as const

const users: UserRecord[] = [
  {
    id: 1,
    username: 'admin',
    display_name: '管理员',
    member_id: null,
    is_active: true,
    must_change_password: false,
    totp_enabled: true,
    ...CLEAN,
    known_devices: 2,
    last_login_at: NOW - 5 * MINUTE,
    last_login_ip: '10.8.0.12',
    created_at: NOW - 20 * DAY,
    role_ids: [1],
    nodes: [],
    component_ids: [],
    active_sessions: 3,
  },
  {
    id: 2,
    username: 'jia',
    display_name: '成员甲',
    member_id: 1,
    is_active: true,
    must_change_password: false,
    totp_enabled: false,
    ...CLEAN,
    known_devices: 1,
    last_login_at: NOW - 90 * MINUTE,
    last_login_ip: '10.8.0.44',
    created_at: NOW - 20 * DAY + 2 * HOUR,
    role_ids: [3],
    nodes: [],
    component_ids: [],
    active_sessions: 1,
  },
  {
    // 改密码时连着输错了当前密码：身份确认被锁一阵（登录不受影响）
    id: 3,
    username: 'caiwu',
    display_name: '财务小周',
    member_id: null,
    is_active: true,
    must_change_password: false,
    totp_enabled: true,
    ...CLEAN,
    reauth_locked_until: NOW + 6 * MINUTE,
    known_devices: 2,
    last_login_at: NOW - 10 * HOUR,
    last_login_ip: '10.8.0.31',
    created_at: NOW - 20 * DAY + HOUR,
    role_ids: [2],
    nodes: [],
    component_ids: [],
    active_sessions: 2,
  },
  {
    id: 4,
    username: 'yi',
    display_name: '成员乙',
    member_id: 2,
    is_active: true,
    must_change_password: true,
    totp_enabled: false,
    ...CLEAN,
    known_devices: 0,
    last_login_at: null,
    last_login_ip: null,
    created_at: NOW - 40 * HOUR,
    role_ids: [3],
    nodes: [],
    component_ids: [],
    active_sessions: 0,
  },
  {
    // 有人从外面一直在撞这个账号：被锁着，最近 24 小时失败了 23 次；本人在自己的浏览器上照样能登录
    id: 5,
    username: 'bing',
    display_name: '成员丙',
    member_id: 3,
    is_active: true,
    must_change_password: false,
    totp_enabled: false,
    locked_until: NOW + 7 * MINUTE,
    failed_logins_24h: 23,
    reauth_locked_until: null,
    throttled_until: null,
    device_locked_until: null,
    known_devices: 1,
    last_login_at: NOW - 6 * DAY,
    last_login_ip: '10.8.0.57',
    created_at: NOW - 19 * DAY,
    role_ids: [3],
    nodes: [],
    component_ids: [],
    active_sessions: 0,
  },
  {
    id: 6,
    username: 'ding',
    display_name: '成员丁',
    member_id: 4,
    is_active: true,
    must_change_password: false,
    totp_enabled: false,
    ...CLEAN,
    failed_logins_24h: 2,
    known_devices: 1,
    last_login_at: NOW - 3 * DAY,
    last_login_ip: '10.8.0.66',
    created_at: NOW - 18 * DAY,
    role_ids: [3, 6],
    nodes: [],
    component_ids: [],
    active_sessions: 1,
  },
  {
    id: 7,
    username: 'guwen',
    display_name: '顾问老林',
    member_id: null,
    is_active: true,
    must_change_password: false,
    totp_enabled: false,
    ...CLEAN,
    failed_logins_24h: 1,
    // 只锁了已识别的浏览器：在常用的那台电脑上输错太多次（locked 是 false）
    device_locked_until: NOW + 12 * MINUTE,
    known_devices: 1,
    last_login_at: NOW - 2 * DAY,
    last_login_ip: '10.8.0.63',
    created_at: NOW - 17 * DAY,
    role_ids: [4],
    nodes: ['-payments.view.all'],
    component_ids: [],
    active_sessions: 0,
  },
  {
    // 停用时会话和已识别设备都作废了
    id: 8,
    username: 'wu',
    display_name: '成员戊',
    member_id: 5,
    is_active: false,
    must_change_password: false,
    totp_enabled: false,
    ...CLEAN,
    known_devices: 0,
    last_login_at: NOW - 12 * DAY,
    last_login_ip: '10.8.0.70',
    created_at: NOW - 19 * DAY,
    role_ids: [3],
    nodes: [],
    component_ids: [],
    active_sessions: 0,
  },
  {
    // 10 分钟里成功登录到了上限：登录限速到 3 分钟以后（审计里的 auth.user_throttled）
    id: 9,
    username: 'waibao',
    display_name: '外包美术',
    member_id: null,
    is_active: true,
    must_change_password: false,
    totp_enabled: false,
    ...CLEAN,
    throttled_until: NOW + 3 * MINUTE,
    known_devices: 1,
    last_login_at: NOW - DAY,
    last_login_ip: '198.51.100.24',
    created_at: NOW - 16 * DAY,
    role_ids: [5],
    nodes: [],
    component_ids: [1, 3],
    active_sessions: 1,
  },
  {
    // 只管账号（示例身份「账号管理」）：管不了权限比他多的账号；删管理员是「最后一个」，删别人多半「管不了」
    id: 10,
    username: 'zhanghao',
    display_name: '账号管理',
    member_id: null,
    is_active: true,
    must_change_password: false,
    totp_enabled: true,
    ...CLEAN,
    known_devices: 1,
    last_login_at: NOW - HOUR,
    last_login_ip: '10.8.0.15',
    created_at: NOW - 9 * DAY,
    role_ids: [],
    nodes: ['admin.users', 'members.view'],
    component_ids: [],
    active_sessions: 1,
  },
  {
    // 管账号、只看自己的（示例身份「成员己」）：自己那一行绑定的成员只能解绑
    id: 12,
    username: 'ji',
    display_name: '成员己',
    member_id: 6,
    is_active: true,
    must_change_password: false,
    totp_enabled: true,
    ...CLEAN,
    known_devices: 1,
    last_login_at: NOW - 3 * HOUR,
    last_login_ip: '10.8.0.48',
    created_at: NOW - 8 * DAY,
    role_ids: [],
    nodes: ['admin.users', 'balance.view.own', 'income.view.own', 'members.view', 'payments.view.own'],
    component_ids: [],
    active_sessions: 1,
  },
  {
    // 管账号、有 income.view.own 但没绑成员（示例身份「人事」）：自己那一行绑定的成员锁着
    id: 13,
    username: 'renshi',
    display_name: '人事',
    member_id: null,
    is_active: true,
    must_change_password: false,
    totp_enabled: true,
    ...CLEAN,
    known_devices: 1,
    last_login_at: NOW - 7 * HOUR,
    last_login_ip: '10.8.0.19',
    created_at: NOW - 7 * DAY,
    role_ids: [],
    nodes: ['admin.users', 'income.view.own', 'members.view'],
    component_ids: [],
    active_sessions: 1,
  },
]

export const USERS: readonly UserRecord[] = users

export function userRecordById(id: number): UserRecord | undefined {
  return users.find((u) => u.id === id)
}

/** 发过的最大编号（删掉的不复用）。 */
let lastUserId = 0

export function addUser(record: Omit<UserRecord, 'id'>): UserRecord {
  lastUserId = Math.max(lastUserId, ...users.map((u) => u.id)) + 1
  const user: UserRecord = { ...record, id: lastUserId }
  users.push(user)
  return user
}

export function patchUser(id: number, patch: Partial<Omit<UserRecord, 'id' | 'username'>>): UserRecord | undefined {
  const index = users.findIndex((u) => u.id === id)
  const current = users[index]
  if (!current) return undefined
  const next = { ...current, ...patch }
  users[index] = next
  return next
}

/** 删掉账号（调用方先查过能不能删）。编号不复用（addUser 按现有的最大编号往上数，删掉最大的那个之后照样不复用）。 */
export function removeUser(id: number): UserRecord | undefined {
  lastUserId = Math.max(lastUserId, ...users.map((u) => u.id))
  const index = users.findIndex((u) => u.id === id)
  const [gone] = index < 0 ? [] : users.splice(index, 1)
  return gone
}

/** 账号全部写法：所有角色的写法 + 单独加给账号的写法。 */
export function userPatterns(user: Pick<UserRecord, 'role_ids' | 'nodes'>): string[] {
  return [...user.role_ids.flatMap((id) => roleRecordById(id)?.nodes ?? []), ...user.nodes]
}

/** 生效权限（字母序，与服务端 perms.Keys() 一样）。 */
export function userPermissions(user: Pick<UserRecord, 'role_ids' | 'nodes'>): string[] {
  return [...resolveWith(userPatterns(user), registryKeys())].toSorted()
}

/** 拼出接口返回的样子（成员名、角色、生效权限、是否必须开双因素身份认证、是否锁着）。 */
export function userView(user: UserRecord): AdminUser {
  const permissions = userPermissions(user)
  return {
    id: user.id,
    username: user.username,
    display_name: user.display_name,
    member_id: user.member_id,
    member_name: user.member_id === null ? null : (memberById(user.member_id)?.name ?? null),
    is_active: user.is_active,
    must_change_password: user.must_change_password,
    totp_enabled: user.totp_enabled,
    totp_required: permissions.some(isPrivileged),
    locked: user.locked_until !== null,
    locked_until: user.locked_until,
    failed_logins_24h: user.failed_logins_24h,
    reauth_locked_until: user.reauth_locked_until,
    throttled_until: user.throttled_until,
    device_locked_until: user.device_locked_until,
    known_devices: user.known_devices,
    last_login_at: user.last_login_at,
    last_login_ip: user.last_login_ip,
    created_at: user.created_at,
    roles: user.role_ids
      .toSorted((a, b) => a - b)
      .flatMap((id) => {
        const role = roleRecordById(id)
        return role ? [{ id: role.id, name: role.name, display_name: role.display_name }] : []
      }),
    nodes: user.nodes.toSorted(),
    component_ids: user.component_ids.toSorted((a, b) => a - b),
    permissions,
    active_sessions: user.active_sessions,
  }
}

export function roleView(role: RoleRecord): AdminRole {
  return {
    ...role,
    nodes: role.nodes.toSorted(),
    permissions: [...resolveWith(role.nodes, registryKeys())].toSorted(),
    user_count: users.filter((u) => u.role_ids.includes(role.id)).length,
  }
}

const TEMP_ALPHABET = 'abcdefghjkmnpqrstuvwxyzABCDEFGHJKMNPQRSTUVWXYZ23456789'

/** 示例临时密码（与 internal/auth 的 TempPassword 同一个字母表、16 位）。 */
export function sampleTempPassword(): string {
  let out = ''
  for (let i = 0; i < 16; i++) out += TEMP_ALPHABET[Math.floor(Math.random() * TEMP_ALPHABET.length)]
  return out
}

// ───────────────────────── 成员、组件的名单（只读引用其他领域的示例数据）─────────────────────────

export function memberOptions(): MemberOption[] {
  return MEMBERS.map((m) => ({ id: m.id, name: m.name, is_active: m.is_active }))
}

export function componentOptions(): ComponentOption[] {
  return COMPONENTS.map((c) => ({ id: c.id, name: c.name, item_id: c.item_id, account_label: accountLabel(c.account_id), unlisted: componentFlags(c, TODAY).never_listed }))
}

// ───────────────────────── 审计 ─────────────────────────

/** 操作人：name 为 null 的是没有操作人的记录（登录限次自动锁定时，服务端不记操作人）；deleted 是账号后来删除了（user_deleted）。 */
type Actor = { id: number | null; name: string | null; ip: string; deleted?: true }

const CLI: Actor = { id: null, name: 'cli', ip: 'cli' }
const SYSTEM: Actor = { id: null, name: 'system', ip: 'server' }
const ADMIN: Actor = { id: 1, name: 'admin', ip: '10.8.0.12' }
const JIA: Actor = { id: 2, name: 'jia', ip: '10.8.0.44' }
const CAIWU: Actor = { id: 3, name: 'caiwu', ip: '10.8.0.31' }
const GUWEN: Actor = { id: 7, name: 'guwen', ip: '10.8.0.63' }
const WAIBAO: Actor = { id: 9, name: 'waibao', ip: '198.51.100.24' }
/**
 * 有人从外面撞成员丙的密码：登录失败按被试的账号记（服务端对存在的用户名记上账号 id、用户名和对象），
 * 来访地址是对方的；锁定那一行没有操作人。
 */
const AT_BING: Actor = { id: 5, name: 'bing', ip: '198.51.100.77' }
const LOCK_BING: Actor = { id: null, name: null, ip: '198.51.100.77' }
/**
 * 新写法（7071b9b 起）的登录失败：没有操作人（还没有人登录），被试的账号在对象里，对上了账号的详情里带 user_id（字符串）；
 * 没对上的只有对象（以后可能是打过码的样子）；格式不对的连对象都没有。
 */
const VISITOR_BING: Actor = { id: null, name: null, ip: '198.51.100.77' }
const VISITOR_PROBE: Actor = { id: null, name: null, ip: '203.0.113.88' }
/** 用不存在的用户名乱试的，后来这个地址被封了一阵。 */
const PROBE: Actor = { id: null, name: 'root', ip: '203.0.113.50' }
/** 后来删掉的账号（成员壬的 ren）：审计的 user_id 置空，用户名留着，标着 user_deleted。 */
const REN: Actor = { id: null, name: 'ren', ip: '10.8.0.81', deleted: true }
/** 0027 之前删掉的账号做的：审计里有用户名、user_id 为空，但没标已删除（user_deleted 为假）。 */
const OLD_ZHANG: Actor = { id: null, name: 'laozhang', ip: '192.168.1.20' }
const LOCK_PROBE: Actor = { id: null, name: null, ip: '203.0.113.50' }

/** 一条审计：多少分钟以前、谁、做了什么、对象、详情（会转成 JSON 文本，与服务端一样）。 */
/** 经访问令牌做的：令牌的编号、名字、前缀。 */
type ViaToken = { id: number; name: string; prefix: string }

type Seed = [minutesAgo: number, actor: Actor, action: string, target: string | null, detail?: unknown, token?: ViaToken]

/** 管理员的两个访问令牌（fixtures/tokens 里同编号的那两个）。 */
const MATERIAL_BOX: ViaToken = { id: 107, name: '素材机', prefix: 'arris_pat_Mx9Fs3Gj' }
const AI_WORKSTATION: ViaToken = { id: 101, name: 'AI 助手 · 工作站', prefix: 'arris_pat_Hq7Lw2Ze' }

const event = (kind: string, accountId: number, message: string, minutesAgo: number) => ({
  kind,
  account_id: accountId,
  label: accountLabel(accountId),
  message,
  at: NOW - minutesAgo * 60,
})

const seeds = (): Seed[] => [
  // 0027 之前删掉的账号做的（有用户名、没有账号 id）
  [43_200, OLD_ZHANG, 'members.created', '成员丙', { name: '成员丙', payout_cycle_days: 30 }],
  [28_800, CLI, 'cli.user_created', 'admin'],
  [28_790, ADMIN, 'auth.login', null],
  [28_788, ADMIN, 'auth.password_changed', null],
  [28_785, ADMIN, 'auth.totp_enabled', null, { rebind: false }],
  [28_700, ADMIN, 'admin.user_created', 'caiwu', { role_ids: [2], nodes: [], member_id: null, component_ids: [] }],
  [28_690, ADMIN, 'members.created', '成员甲', { name: '成员甲', payout_cycle_days: 30 }],
  [28_688, ADMIN, 'members.created', '成员乙', { name: '成员乙', payout_cycle_days: 30 }],
  [28_686, ADMIN, 'admin.user_created', 'jia', { role_ids: [3], nodes: [], member_id: 1, component_ids: [] }],
  [27_000, ADMIN, 'admin.role_created', 'ops', { nodes: ['-income.manage', 'income.*', 'items.*', 'members.view'] }],
  [26_990, ADMIN, 'admin.user_created', 'ding', { role_ids: [3], nodes: [], member_id: 4, component_ids: [] }],
  [25_000, ADMIN, 'admin.user_created', 'guwen', { role_ids: [4], nodes: ['-payments.view.all'], member_id: null, component_ids: [] }],
  [24_000, ADMIN, 'admin.user_created', 'waibao', { role_ids: [5], nodes: [], member_id: null, component_ids: [1, 3] }],
  [23_000, ADMIN, 'settings.netease_account_created', '账号 3', { account_id: 3, sort_order: 2 }],
  [22_990, ADMIN, 'settings.netease_login', '账号 3', { account_id: 3 }],
  [21_000, CAIWU, 'income.period_created', '2026-11', { end_day: '2026-11-21', start_day: '2026-10-23' }],
  [15_000, CAIWU, 'income.bank_amounts_set', '3', { account_id: 1, amount_fen: 663_432, period: '2026-11', platform: 'pe', previous_fen: null }],
  [14_990, CAIWU, 'income.bank_amounts_set', '3', { account_id: 1, amount_fen: 136_224, period: '2026-11', platform: 'pc', previous_fen: null }],
  [
    14_980,
    CAIWU,
    'income.calculated',
    '3',
    {
      company_fen: 55_605,
      distributable_fen: 1_328_217,
      members: [
        { earned_fen: 309_566, member_id: 1 },
        { earned_fen: 504_854, member_id: 2 },
        { earned_fen: 328_000, member_id: 3 },
        { earned_fen: 130_192, member_id: 4 },
      ],
      period: '2026-11',
      rows: 3,
    },
  ],
  [14_000, CAIWU, 'payments.created', '成员甲', { amount_fen: 309_566, id: 41, member_id: 1, payment_date: '2026-11-28', post_tax_fen: null }],
  [13_990, CAIWU, 'payments.created', '成员乙', { amount_fen: 504_854, id: 42, member_id: 2, payment_date: '2026-11-28', post_tax_fen: 480_000 }],
  [
    13_980,
    CAIWU,
    'payments.deleted',
    '成员乙',
    { amount_fen: 504_854, id: 42, member_id: 2, notes: '记重了', payment_date: '2026-11-28', post_tax_fen: 480_000 },
  ],
  [
    12_000,
    ADMIN,
    'items.ratios_set',
    '1',
    {
      effective_from: '2026-11-01',
      ratios: [
        { member_id: 1, ratio_bps: 6000 },
        { member_id: 2, ratio_bps: 4000 },
      ],
    },
  ],
  // 作品操作（改价）：旅行背包 300 → 600 钻，写完读到的状态是上架准备中
  [11_520, ADMIN, 'auth.reauth', null],
  [11_520, ADMIN, 'works.operation_started', '28', { kind: 'change_price', listing_id: 31, item_id: '4620738291045566710', account_id: 2, status: 'online', price_new: { price_type: 'diamond', price: 600, price_rank: 1 }, price_type_recorded: 'diamond', price_recorded: 300 }],
  [11_520, SYSTEM, 'works.operation_result', '28', { kind: 'change_price', from: 'writing', to: 'done', attempts: 1, http_status: 200, netease_status: 'ok', price_new: { price_type: 'diamond', price: 600, price_rank: 1 }, price_before: { price_type: 'diamond', price: 300, price_rank: 0 }, price_after: { price_type: 'diamond', price: 600, price_rank: 1 } }],
  [11_000, ADMIN, 'items.updated', '2', { owner_member_id: 2 }],
  [10_000, ADMIN, 'items.skip_sync_set', '6', { platform: 'pc', skip_sync: true }],
  [9_000, ADMIN, 'sync.settings_updated', null, { default_interval_minutes: 30 }],
  [8_000, ADMIN, 'admin.role_updated', 'ops', { display_name: '运营', nodes: ['-income.manage', 'income.*', 'items.*', 'members.view'] }],
  [7_990, ADMIN, 'admin.user_updated', 'ding', { role_ids: [3, 6] }],
  [7_000, ADMIN, 'admin.role_created', 'review', { nodes: ['items.view'] }],
  [6_990, ADMIN, 'admin.role_deleted', 'review'],
  [6_000, SYSTEM, 'netease.session_expired', '账号 2', event('session_expired', 2, '网易返回登录已失效', 6_000)],
  [5_999, SYSTEM, 'netease.auto_relogin', '账号 2', event('auto_relogin', 2, '用保存的密码重新登录成功', 5_999)],
  [5_000, SYSTEM, 'netease.keepalive_failed', '账号 3', event('keepalive_failed', 3, '连接网易超时，稍后再试', 5_000)],
  [
    4_500,
    CAIWU,
    'sync.all_synced',
    null,
    { errors: ['田园厨房（电脑版）：网易返回 502'], failed: 1, from: '2026-11-22', succeeded: 15, to: '2026-12-04', total: 16 },
  ],
  // 管理员吊销了成员丁的一个访问令牌（对象是用户名，详情是哪一个）
  [4_321, ADMIN, 'auth.reauth', null],
  [4_320, ADMIN, 'admin.token_revoked', 'ding', { token_id: 302, name: '旧笔记本', prefix: 'arris_pat_Ld2Pw6Hr' }],
  // 高危的管理操作之前先完成身份确认（4519a0f 起）：确认后 10 分钟内的操作不再要
  [4_001, ADMIN, 'auth.reauth', null],
  [4_000, ADMIN, 'admin.user_updated', 'wu', { is_active: false }],
  [3_990, ADMIN, 'members.updated', '成员戊', { is_active: false }],
  [3_002, ADMIN, 'auth.reauth_failed', null, { op: 'reauth', reason: 'totp' }],
  [3_001, ADMIN, 'auth.reauth', null],
  [3_000, ADMIN, 'admin.totp_reset', 'caiwu'],
  [2_990, CAIWU, 'auth.login', null],
  [2_985, CAIWU, 'auth.totp_enabled', null, { rebind: false }],
  // 作品操作（b86）：齿轮工坊手机版的提审结果不明，核对没生效、定成没生效
  [2_855, ADMIN, 'works.operation_checked', '3', { kind: 'apply_review', outcome: 'not_effective', status: 'init', apply_review_time: '' }],
  [2_853, ADMIN, 'auth.reauth', null],
  [2_853, ADMIN, 'works.operation_resolved', '3', { kind: 'apply_review', from: 'unknown', decision: 'not_done', outcome: 'not_effective' }],
  // 一个地址拿不存在的用户名乱试，20 次以后整个地址被封 15 分钟（每次锁定只记一行「开始锁定」）
  ...Array.from({ length: 4 }, (_, i): Seed => [2_510 - i, PROBE, 'auth.login_failed', 'root']),
  [2_506, { ...PROBE, name: null }, 'auth.login_failed', null, { reason: 'malformed_username' }],
  [2_505, LOCK_PROBE, 'auth.ip_blocked', '203.0.113.50', { until: NOW - 2_490 * 60 }],
  [2_400, ADMIN, 'admin.user_created', 'yi', { role_ids: [3], nodes: [], member_id: 2, component_ids: [] }],
  [2_100, REN, 'auth.login', null],
  [2_090, REN, 'uploads.submitted', '18'],
  // 网易结算单：读到的 2026-11 账号 3 那张税变了（系统记一行，不写金额）
  [
    1_800,
    SYSTEM,
    'income.statement_changed',
    '3/pe/2026-11',
    { account_id: 3, account_label: '账号 3', fields: ['tax', 'available_income'], month: '2026-11', netease_id: '6575c0e94d2f8a0031b6e2c9', platform: 'pe' },
  ],
  // #49 结果不明：核对之后放弃（平台不再往网易写；之前那次写有没有生效不确定，提交结束）
  [1_620, ADMIN, 'uploads.send_checked', '49', { revision: 11, outcome: 'found', found: 1, diffs: 0, version_before: '', version_now: '', can_retry: false }],
  [1_561, ADMIN, 'auth.reauth', null],
  [1_560, ADMIN, 'uploads.send_resolved', '49', { decision: 'abandon', from: 'unknown', to: 'cancelled', revision: 12, confirmed_abandon: true }],
  [1_501, ADMIN, 'auth.reauth', null],
  [1_500, ADMIN, 'admin.password_reset', 'jia'],
  [1_499, ADMIN, 'income.estimate_settings_updated', null, { eco_rate_ppm: 352500, window: 'natural' }],
  [1_498, ADMIN, 'income.estimate_settings_updated', null, { eco_rate_ppm: null, window: 'period' }],
  // 删除（b67）：提交人删自己已撤销的一份（详情是摘要）；管理员全部删除已撤销的；删成员（解除绑定、清负责人）；
  // 删账号（他没结束的提交先自动撤销，原因 user_deleted）
  [
    1_480,
    JIA,
    'uploads.submission_deleted',
    '13',
    { account_id: 2, account_label: '账号 2', created_by: 2, creator_name: '成员甲', ended_at: NOW - 9 * DAY, kind: 'new', platform: 'pe', submission_id: 13, title: '雪地探险' },
  ],
  [1_470, ADMIN, 'uploads.submissions_deleted', null, { all: true, count: 3, ids: [10, 11, 12] }],
  [1_462, ADMIN, 'members.deleted', '成员壬', { cleared_components: [6], member_id: 9, name: '成员壬', unbound_accounts: ['ren'] }],
  [1_456, ADMIN, 'auth.reauth', null],
  [1_455, ADMIN, 'uploads.cancelled', '18', { from: 'pending', note: '账号已删除', reason: 'user_deleted', revision: 5, to: 'cancelled' }],
  [
    1_455,
    ADMIN,
    'admin.user_deleted',
    'ren',
    { devices: 1, display_name: '成员壬', member_id: null, qq_bindings: 0, roles: ['member'], sessions: 1, submissions_cancelled: 1, tokens: 2, username: 'ren' },
  ],
  // 新建访问令牌（详情是名字、前缀、范围、到期，没有明文）
  [1_441, ADMIN, 'auth.reauth', null],
  [1_440, ADMIN, 'auth.token_created', '107', { name: '素材机', prefix: 'arris_pat_Mx9Fs3Gj', scopes: ['uploads.write', 'income.read'], expires_at: NOW + 29 * 86_400 }],
  [1_400, JIA, 'auth.login', null],
  [1_398, JIA, 'auth.password_changed', null],
  // 作品操作（删除作品）：风铃扩展 · 测试在网易上删掉了（详情只记输入的作品名有几个字）
  [1_206, ADMIN, 'auth.reauth', null],
  [1_205, ADMIN, 'works.operation_started', '20', { kind: 'delete', listing_id: 231, item_id: '4620358102665120023', account_id: 1, status: 'init', confirm_name_runes: 10 }],
  [1_204, SYSTEM, 'works.operation_result', '20', { kind: 'delete', from: 'writing', to: 'done', attempts: 1, http_status: 200, netease_status: 'ok' }],
  // 账号名下未了结的新建：一份已删除的提交那次新建（旧版牧场）离第一次写过了 24 小时、在网页上确认没有建成，手动了结
  [1_205, ADMIN, 'auth.reauth', null],
  [
    1_204,
    ADMIN,
    'uploads.uncertain_create_resolved',
    '8',
    { account_id: 2, decision: 'not_created', item_name: '旧版牧场', listed: ['4620192837460441101', '4620192837460441102'], list_complete: true, confirmed_not_on_netease: true },
  ],
  // 作品操作：齿轮工坊手机版提审，已生效
  [601, ADMIN, 'works.operation_started', '4', { kind: 'apply_review', listing_id: 11, item_id: '4620358102664791375', account_id: 1, status: 'init', note: '新增蒸汽锤与传送带转角；修复齿轮箱不同步。' }],
  [600, SYSTEM, 'works.operation_result', '4', { kind: 'apply_review', from: 'writing', to: 'done', attempts: 1, http_status: 200, netease_status: 'ok' }],
  [600, CAIWU, 'auth.login', null, { second_factor: 'totp', device: 'recognized' }],
  // 网易连接：改成经中转、请求间隔调到 1200（b74）；切换后 10 分钟内的网易事件带 egress_switched
  [420, ADMIN, 'auth.reauth', null],
  // 发往网易（b76）：#36 发了又取消；#17 结果不明、核对后算成功
  [430, ADMIN, 'auth.reauth', null],
  [429, ADMIN, 'uploads.send_started', '36', { from: 'approved', to: 'sending', revision: 5, pause_before_commit: true, files: 2, warnings: [] }],
  [427, ADMIN, 'uploads.send_cancelled', '36', { from: 'sending', to: 'approved', revision: 6 }],
  [425, ADMIN, 'uploads.send_checked', '17', { revision: 12, outcome: 'found', found: 1, diffs: 0, version_before: '', version_now: '', can_retry: false }],
  [424, ADMIN, 'uploads.send_resolved', '17', { decision: 'sent', item_id: '4620998812034560071', from: 'unknown', to: 'sent', revision: 13 }],
  [424, ADMIN, 'uploads.sent', '17', { item_id: '4620998812034560071', listing_id: null }],
  [419, ADMIN, 'settings.netease_connection_updated', '', { egress: { from: 'direct', to: 'relay' }, min_interval_ms: { from: 2000, to: 1200 }, relay: '10.8.0.1:8443' }],
  [413, SYSTEM, 'netease.session_expired', '账号 1', { ...event('session_expired', 1, '网易返回登录已失效', 413), egress_switched: true }],
  [
    300,
    CAIWU,
    'sync.listings_refreshed',
    '账号 1',
    { account_id: 1, added: 0, mismatched: 0, missing: 0, new_components: 1, renamed: 0, updated: 7 },
  ],
  [240, GUWEN, 'auth.login_failed', 'guwen', { reason: 'totp' }],
  // 密码对了、一直不填动态验证码，到了上限之后按失败记
  [236, { id: null, name: null, ip: '10.8.0.63' }, 'auth.login_failed', 'guwen', { user_id: '7', reason: 'code_missing' }],
  [200, ADMIN, 'admin.sessions_revoked', 'guwen', { count: 1, devices: 1 }],
  // #40 发往网易：传文件、确认写作品、成功；#41 网易拒绝
  [192, ADMIN, 'uploads.send_started', '40', { from: 'approved', to: 'sending', revision: 9, pause_before_commit: true, files: 1, warnings: [] }],
  [191, SYSTEM, 'uploads.send_file_uploaded', '40', { file_id: 4011, role: 'package', slot: null, size: 2_330_120, file_type: 'zip_package', secure: true }],
  [189, ADMIN, 'uploads.send_committed', '40', { from: 'sending', to: 'sending', revision: 10 }],
  [188, SYSTEM, 'uploads.sent', '40', { from: 'sending', to: 'sent', revision: 11, item_id: '4620640293817465532' }],
  [125, ADMIN, 'uploads.send_started', '41', { from: 'approved', to: 'sending', revision: 7, pause_before_commit: false, files: 4, warnings: [] }],
  [123, SYSTEM, 'uploads.send_result', '41', { from: 'sending', to: 'failed', phase: 'writing', result: 'rejected', error_code: 'netease_rejected', http_status: 200, netease_status: 'params error' }],
  // 命令行工具经访问令牌新建提交、上传文件、提交审批（操作人仍是本人，另记是经哪个令牌）
  [181, ADMIN, 'uploads.submission_created', '14', undefined, MATERIAL_BOX],
  [180, ADMIN, 'uploads.file_added', '14', { name: 'travel-backpack-1.4.mcaddon' }, MATERIAL_BOX],
  [178, ADMIN, 'uploads.submitted', '14', undefined, MATERIAL_BOX],
  // 作品操作：#40 传到网易之后从提交上点的提审，网易要排队确认，确认之后再发一次，已生效
  [178, ADMIN, 'auth.reauth', null],
  [178, ADMIN, 'works.operation_started', '5', { kind: 'apply_review', listing_id: 81, item_id: '4620640293817465532', account_id: 2, status: 'init', note: '新加蜂箱。', submission_id: 40 }],
  [178, SYSTEM, 'works.operation_result', '5', { kind: 'apply_review', from: 'writing', to: 'queue_confirm', attempts: 1, error_code: 'need_check_apply', http_status: 200, netease_status: 'ok', queue_length: 3 }],
  [175, ADMIN, 'works.operation_queue_confirmed', '5', { kind: 'apply_review', queue_length: 3 }],
  [175, SYSTEM, 'works.operation_result', '5', { kind: 'apply_review', from: 'writing', to: 'done', attempts: 2, http_status: 200, netease_status: 'ok', queue_length: 3 }],
  // 成员丙的账号从早上起一直有人在撞：每 15 分钟试满 5 次、锁上，锁一过又来
  ...Array.from({ length: 5 }, (_, i): Seed => [130 - i, AT_BING, 'auth.login_failed', 'bing']),
  [126, LOCK_BING, 'auth.user_locked', 'bing', { until: NOW - 111 * 60 }],
  [90, JIA, 'auth.login', null, { device: 'recognized' }],
  // 新写法：拿一个不存在的名字试，对象是输入的摘要（「~」加 12 位十六进制，认不出原文；同一个输入每次一样）；
  // 迁移 0002 之前记下的原文被抹成了单独的「~」
  [72, VISITOR_PROBE, 'auth.login_failed', '~'],
  [70, VISITOR_PROBE, 'auth.login_failed', '~3f9a1c07b2d4'],
  [69, VISITOR_PROBE, 'auth.login_failed', '~3f9a1c07b2d4'],
  // 作品操作（挂到主包）：#52 建成的传送带扩展包从提交上点了挂到主包，排了超过 10 分钟没开始发；蒸汽机关扩展挂上了，
  // 但主包名下原有的一件副包不见了
  [65, ADMIN, 'auth.reauth', null],
  [65, ADMIN, 'works.operation_started', '10', { kind: 'attach_master', listing_id: 151, item_id: '4620358102665120015', account_id: 1, status: 'init', submission_id: 52, master_item_id: '4620358102664791375' }],
  [55, SYSTEM, 'works.operation_result', '10', { kind: 'attach_master', from: 'pending', to: 'failed', attempts: 0, error_code: 'stale_pending' }],
  [51, ADMIN, 'auth.reauth', null],
  [51, ADMIN, 'works.operation_started', '11', { kind: 'attach_master', listing_id: 161, item_id: '4620358102665120016', account_id: 1, status: 'init', master_item_id: '4620358102664791375' }],
  [50, SYSTEM, 'works.operation_result', '11', { kind: 'attach_master', from: 'writing', to: 'unknown', attempts: 1, error_code: 'slaves_missing', http_status: 200, netease_status: 'ok', missing_count: 1, missing: [{ item_id: '0902', in_list: true }] }],
  [50, ADMIN, 'uploads.form_updated', '15', { fields: ['description'] }, AI_WORKSTATION],
  // 作品操作（预约上架）：星辉矿业预约上了，但网易记的时刻和发出去的不一样
  [50, ADMIN, 'auth.reauth', null],
  [50, ADMIN, 'works.operation_started', '22', { kind: 'appoint_online', listing_id: 41, item_id: '4620501928374652203', account_id: 3, status: 'accept', appoint_time: '2026-12-12 20:00:00' }],
  [49, SYSTEM, 'works.operation_result', '22', { kind: 'appoint_online', from: 'writing', to: 'unknown', attempts: 1, error_code: 'appoint_time_mismatch', http_status: 200, netease_status: 'ok' }],
  // 作品操作（改价）：田园厨房写完读到的钻石数是发出去的，档位还是原来的
  [48, ADMIN, 'auth.reauth', null],
  [48, ADMIN, 'works.operation_started', '27', { kind: 'change_price', listing_id: 21, item_id: '4620192837465019284', account_id: 2, status: 'online', price_new: { price_type: 'diamond', price: 1600, price_rank: 8 }, price_type_recorded: 'diamond', price_recorded: 1300 }],
  [47, SYSTEM, 'works.operation_result', '27', { kind: 'change_price', from: 'writing', to: 'unknown', attempts: 1, error_code: 'price_mismatch', http_status: 200, netease_status: 'ok', price_new: { price_type: 'diamond', price: 1600, price_rank: 8 }, price_before: { price_type: 'diamond', price: 1300, price_rank: 7 }, price_after: { price_type: 'diamond', price: 1600, price_rank: 7 } }],
  [45, WAIBAO, 'auth.logout', null],
  [30, ADMIN, 'auth.session_revoked', '35'],
  [
    20,
    ADMIN,
    'sync.component_synced',
    '2',
    { account_id: 2, component_id: 2, failed: 0, from: '2026-11-22', succeeded: 2, to: '2026-12-07', total: 2 },
  ],
  // 作品操作（自测）：滚筒扩展免机审自测、请求超时（结果不明）；齿条扩展机审自测、网易要排队确认
  [15, ADMIN, 'auth.reauth', null],
  [15, ADMIN, 'works.operation_started', '25', { kind: 'self_test', listing_id: 271, item_id: '4620358102665120027', account_id: 1, status: 'init', pass_check: true }],
  [14, SYSTEM, 'works.operation_result', '25', { kind: 'self_test', from: 'writing', to: 'unknown', attempts: 1, error_code: 'write_unknown' }],
  ...Array.from({ length: 5 }, (_, i): Seed => [12 - i, VISITOR_BING, 'auth.login_failed', 'bing', { user_id: '5' }]),
  [8, LOCK_BING, 'auth.user_locked', 'bing', { until: NOW + 7 * 60 }],
  // 外包小吴的账号 10 分钟里成功登录到了上限：暂停这个账号的登录（7fb6b4a 起）
  [7, { id: null, name: null, ip: '192.0.2.31' }, 'auth.user_throttled', 'waibao', { until: NOW + 3 * 60 }],
  // 财务小周改密码时连着输错了当前密码：每次输错记一行，到了上限身份确认被锁（登录不受影响），都记为他自己的操作
  ...Array.from({ length: 5 }, (): Seed => [6, CAIWU, 'auth.reauth_failed', null, { op: 'password_change', reason: 'password' }]),
  [6, CAIWU, 'auth.reauth_locked', 'caiwu', { until: NOW + 6 * 60 }],
  [7, ADMIN, 'works.operation_started', '26', { kind: 'self_test', listing_id: 281, item_id: '4620358102665120028', account_id: 1, status: 'init', pass_check: false }],
  [6, SYSTEM, 'works.operation_result', '26', { kind: 'self_test', from: 'writing', to: 'queue_confirm', attempts: 1, error_code: 'need_check_apply', http_status: 200, netease_status: 'ok', queue_length: 3 }],
  [5, ADMIN, 'auth.login', null, { second_factor: 'totp', device: 'recognized' }],
  // 作品操作：星空观测台提审，网易要排队确认（离第一次请求不到 3 分钟，还不能确认）
  [4, ADMIN, 'auth.reauth', null],
  [3, ADMIN, 'works.operation_started', '7', { kind: 'apply_review', listing_id: 111, item_id: '4620915573026481193', account_id: 1, status: 'init', note: '首次提审：望远镜、星图和观测台方块。' }],
  [2, SYSTEM, 'works.operation_result', '7', { kind: 'apply_review', from: 'writing', to: 'queue_confirm', attempts: 1, error_code: 'need_check_apply', http_status: 200, netease_status: 'ok', queue_length: 8 }],
]

/** 编号从 1000 往后排：看起来像是用了一阵子的库。 */
const FIRST_ID = 1000

/** 第一次用到时才拼出来（见文件开头的说明）。 */
let audit: AuditItem[] | undefined

function auditLog(): AuditItem[] {
  audit ??= seeds().map(([minutesAgo, actor, action, target, detail, token], index) => ({
    id: FIRST_ID + index,
    user_id: actor.id,
    username: actor.name,
    user_deleted: actor.deleted === true,
    action,
    target,
    detail: detail === undefined ? null : JSON.stringify(detail),
    ip: actor.ip,
    created_at: NOW - minutesAgo * 60,
    token_id: token?.id ?? null,
    token_name: token?.name ?? null,
    token_prefix: token?.prefix ?? null,
  }))
  return audit
}

/** 全部审计记录，旧的在前（接口按 id 倒序给）。 */
export function auditItems(): readonly AuditItem[] {
  return auditLog()
}

/** 删账号（迁移 0027）：他做的审计行 user_id 置空、标上 user_deleted，用户名留着。 */
export function markAuditUserDeleted(userId: number): void {
  for (const item of auditLog()) {
    if (item.user_id === userId) Object.assign(item, { user_id: null, user_deleted: true })
  }
}

/** 示例模式下的写操作也记一行审计（时间用示例数据的「现在」往后排，保证新的在前）。 */
export function appendAudit(
  entry: Omit<AuditItem, 'id' | 'created_at' | 'user_deleted' | 'token_id' | 'token_name' | 'token_prefix'> & Partial<Pick<AuditItem, 'user_deleted' | 'token_id' | 'token_name' | 'token_prefix'>>,
): void {
  const log = auditLog()
  const last = log.at(-1)
  log.push({
    user_deleted: false,
    token_id: null,
    token_name: null,
    token_prefix: null,
    ...entry,
    id: (last?.id ?? FIRST_ID) + 1,
    created_at: Math.max(NOW, (last?.created_at ?? NOW) + 1),
  })
}
