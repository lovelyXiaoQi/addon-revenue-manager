import type { Platform, UnixSeconds } from '@/types/common'
import type { Todo } from '@/types/overview'
import type {
  FileRole,
  SubmissionAction,
  SubmissionCan,
  SubmissionCreate,
  SubmissionDetail,
  SubmissionFile,
  SubmissionForm,
  SubmissionFormOptions,
  SendPreview,
  SendResolveInput,
  SubmissionNeteaseBase,
  SubmissionPCOptions,
  SubmissionPCSlot,
  SubmissionLimits,
  SubmissionListQuery,
  SubmissionOptions,
  SubmissionPage,
  SlotsStatus,
  SubmissionSlot,
  SubmissionState,
  SubmissionSummary,
  WorkOption,
} from '@/types/submissions'

import { dayOf, startOfDay } from '../lib/bjtime.ts'
import { imageSources, parseRich, richHasText, serializeRich, type RichNode } from '../lib/rich-text.ts'
import { ACCOUNTS, accountLabel } from './accounts.ts'
import { COMPONENTS, visibleComponentIds } from './components.ts'
import {
  blankSend,
  cancelSend as sampleCancelSend,
  checkReceiptsFresh,
  checkResolveInput,
  checkSend as sampleCheckSend,
  commitSend as sampleCommitSend,
  dlcRequested,
  dropConfirmed,
  previewOf,
  resolveSend as sampleResolveSend,
  sampleItemId,
  sendCanOf,
  sendChecks,
  sendViewOf,
  settleSend,
  startSend as sampleStartSend,
  type SendEnv,
  type SendRecord,
} from './submission-send.ts'
import {
  coreBase,
  farmBase,
  furnitureBase,
  gearBase,
  kitchenBase,
  kitchenLatest,
  mineBase,
  pixelBase,
  sampleDiscount,
  sampleFormOptions,
  samplePcOptions,
  samplePcPending,
  starBase,
  travelBase,
  type SampleBaseShape,
} from './submission-config.ts'
import { NOW, TODAY } from './now.ts'
import { UNCERTAIN_ITEMS, resolveUncertainMatched, uncertainFoundOf, uncertainRefOf } from './uncertain-creates.ts'

/*
 * 二期「提交」的示例数据和假的服务端（开发服务器上选了示例身份时用）：规则照 b34 第 5、6 条在这里模拟——谁看得到、
 * 能做什么（can）、提交审批还差什么（blockers）、各种拒绝的代号和说明。假的分片上传按时间走进度（每秒约 1.6 MB），
 * 结束时在浏览器里做进门检查（文件头、图片尺寸、视频时长和比例、zip 目录），不合格就 422，能演示「被拒」；
 * 页面底下的示例开关可以「断网」，演示重试、中断和继续。
 *
 * 十三份提交：各状态都有（草稿、待审批、已退回、已批准、已撤销），新建和更新都有；带图、带视频、带包的；被退回带意见的；
 * 已撤销的五份（自己撤销的、审批人撤销的、提交人账号已删除的、审批人账号已删除的），能演示删除和全部删除。
 * 成员甲（2 号账号）只看得到自己的六份、没有批准按钮；管理员看全部、能审批别人的。
 * 示例数据模式下的写操作改这里的内存（刷新页面复原）。凡是要计算的都写成函数（不在模块顶层调用），生产构建里连同数据一起删掉。
 */

/** 示例里的拒绝（状态码、代号、说明同服务端），由 api/endpoints 换成 ApiError。 */
export class SubmissionRejection extends Error {
  readonly status: number
  readonly code: string
  readonly extra: Readonly<Record<string, unknown>> | null
  constructor(status: number, code: string, detail: string, extra: Readonly<Record<string, unknown>> | null = null) {
    super(detail)
    this.status = status
    this.code = code
    this.extra = extra
  }
}

const reject = (status: number, code: string, detail: string, extra: Record<string, unknown> | null = null): never => {
  throw new SubmissionRejection(status, code, detail, extra)
}

/** 当前看的人：账号编号、权限、流水的查看范围和绑定的成员（update 能选哪些上架项）。 */
export type SubmissionViewer = { id: number; has: (node: string) => boolean; incomeScope: 'all' | 'own' | 'none'; memberId: number | null }

const MB = 1 << 20
/** 上限（同 internal/submissions/limits.go）。 */
const LIMITS = {
  files: { package: 200 * MB, video: 50 * MB, image: 10 * MB, video_cover: 10 * MB, proof: 10 * MB, detail_image: 10 * MB, pc_image: 10 * MB } satisfies Record<FileRole, number>,
  submission: 300 * MB,
  detailImages: 20,
  chunk: 2 * MB,
  maxChunk: 4 * MB,
  /** 按人的上限、一份提交的宣传图上限（同 limits.go）。 */
  openPerUser: 10,
  sessionsPerUser: 8,
  bytesPerUser: 1024 * MB,
  imagesPerSubmission: 30,
}
/** 假上传的速度（字节 / 秒）。 */
export const SAMPLE_UPLOAD_SPEED = 1.6 * MB

const USERS: Readonly<Record<number, string>> = { 1: '管理员', 2: '成员甲', 6: '成员丁' }
const userName = (id: number | null) => (id === null ? '' : (USERS[id] ?? `#${id}`))

/** 示例里的「现在」：示例数据停在 NOW，之后按真实时间往前走（新建、上传的时刻）。 */
let loadedAt: number | null = null
function sampleNow(): UnixSeconds {
  loadedAt ??= Date.now()
  return NOW + Math.floor((Date.now() - loadedAt) / 1000)
}

/** 假服务端的时钟（页面上和 base.refresh_after 比的「现在」）。 */
export function sampleClockNow(): UnixSeconds {
  return sampleNow()
}

// ───────────────────────── 上架项 ─────────────────────────

/** 上架项编号（示例里按组件和平台拼：组件 1 的手机版是 11）。 */
const listingId = (componentId: number, platform: Platform) => componentId * 10 + (platform === 'pe' ? 1 : 2)

function listingById(id: number) {
  for (const c of COMPONENTS) {
    for (const p of c.platforms) {
      if (listingId(c.id, p.platform) === id) return { component: c, platform: p }
    }
  }
  return null
}

/**
 * 宣传图的图位和配置的状态（同 internal/submissions 的 SlotsFor）：图位照真机读到的网易表单配置（手机版 6 个，3、5、6 必填；
 * 电脑版 3 个）。示例里账号 1、2 读到了；账号 3 的手机版还没读到（pending）、电脑版读失败过（failed）。
 */
function slotSetFor(accountId: number, platform: Platform): { status: SlotsStatus; slots: SubmissionSlot[]; fetchedAt: UnixSeconds | null } {
  if (accountId === 3) return { status: platform === 'pe' ? 'pending' : 'failed', slots: [], fetchedAt: null }
  const slots: SubmissionSlot[] =
    platform === 'pe'
      ? [
          { id: 3, title: '迭代ICON', width: 992, height: 558, required: true, version: 2 },
          { id: 5, title: '组件ICON', width: 1000, height: 1000, required: true, version: 1 },
          { id: 6, title: 'pos机', width: 900, height: 580, required: true, version: 3 },
          { id: 1001, title: '轮播图1', width: 992, height: 558, required: false, version: 1 },
          { id: 1002, title: '轮播图2', width: 992, height: 558, required: false, version: 1 },
          { id: 1003, title: '轮播图3', width: 992, height: 558, required: false, version: 1 },
        ]
      : [
          { id: 7, title: '好友动态', width: 160, height: 90, required: false },
          { id: 9, title: '首页-轮播图', width: 1082, height: 300, required: false },
          { id: 1001, title: '轮播图1', width: 400, height: 225, required: false },
        ]
  return { status: 'ready', slots, fetchedAt: NOW - 5 * 3600 }
}

const slotsFor = (accountId: number, platform: Platform) => slotSetFor(accountId, platform).slots

// ───────────────────────── 数据 ─────────────────────────

type FileRecord = SubmissionFile & { blob: Blob | null }

type SubmissionRecord = {
  id: number
  kind: 'new' | 'update'
  state: SubmissionState
  account_id: number
  platform: Platform
  listing_id: number | null
  form: SubmissionForm
  /** 建草稿时的资料（update「至少改了点什么」拿它比）。 */
  initialForm: string
  revision: number
  created_by: number | null
  created_at: UnixSeconds
  updated_at: UnixSeconds
  submitted_at: UnixSeconds | null
  reviewed_by: number | null
  reviewed_at: UnixSeconds | null
  review_note: string
  ended_at: UnixSeconds | null
  /** 文件清掉的时刻（提交人撤销自己的当场清）。 */
  files_purged_at: UnixSeconds | null
  /** 最近一次审批动作（再提交、撤回都不清）。 */
  review_decision: 'returned' | 'approved' | 'cancelled' | null
  /** 更新类的提交：网易上的现状（新建作品的为 null）。 */
  base: BaseRecord | null
  files: FileRecord[]
  /** 发往网易（submission_sends）；没发过时 null。 */
  send: SendRecord | null
  /** 更新类：网易上此刻的最新详情（资料的写法；审批之后网易那边变了的从它看出来）；没有时同现状的快照。 */
  latest?: SubmissionForm | null
}

/**
 * 网易上的现状（同 internal/submissions 的 submission_bases）：pending 到了 readyAt 才「读完」（读到 shape，或者 shape 为 null
 * 时读失败）；第一次读到、还没预填过、提交还能改时把建草稿以来没动过的键预填成现状（revision 加 1）。
 */
type BaseRecord = {
  status: 'pending' | 'ready' | 'failed'
  /** 这一次会读到的现状；null：读失败。 */
  shape: SampleBaseShape | null
  /** 最近一次读到的现状。 */
  snapshot: SampleBaseShape | null
  fetchedAt: UnixSeconds | null
  requestedAt: UnixSeconds
  readyAt: UnixSeconds
  error: string | null
  errorAt: UnixSeconds | null
  /** 建草稿时的资料（预填时「没动过」的基准）。 */
  seed: SubmissionForm | null
  prefilled: boolean
}

let records: SubmissionRecord[] | null = null
let nextSubmissionId = 59
let nextFileId = 4001

/** 规整的资料：键按字典序（比较「改没改」用）。 */
function canonical(form: SubmissionForm): string {
  return JSON.stringify(Object.fromEntries(Object.entries(form).toSorted(([a], [b]) => (a < b ? -1 : a > b ? 1 : 0))))
}

/** 示例文件的 SHA-256（按编号造的，同一个编号同一串）。 */
const shaOf = (id: number) => (id.toString(16).padStart(8, '0') + 'a3f1').repeat(6).slice(0, 64)

function file(id: number, role: FileRole, name: string, size: number, meta: Record<string, unknown>, at: UnixSeconds, slot: number | null = null): FileRecord {
  const type = role === 'package' ? 'application/zip' : role === 'video' ? 'video/mp4' : name.endsWith('.jpg') ? 'image/jpeg' : 'image/png'
  return {
    id,
    role,
    slot,
    name,
    size,
    sha256: shaOf(id),
    content_type: type,
    // 图片的 meta 带上格式（同 inspect.go：png、jpeg）
    meta: type.startsWith('image/') ? { format: type === 'image/jpeg' ? 'jpeg' : 'png', ...meta } : meta,
    uploaded_at: at,
    purged_at: null,
    blob: null,
  }
}

function packageMeta(name: string, entries: number): Record<string, unknown> {
  const dirs = ['behavior_packs/gear_workshop', 'resource_packs/gear_workshop']
  const listed: { path: string; size: number }[] = []
  for (const dir of dirs) {
    listed.push({ path: `${dir}/manifest.json`, size: 612 }, { path: `${dir}/pack_icon.png`, size: 18_406 })
  }
  for (let i = 1; i <= 40; i++) listed.push({ path: `behavior_packs/gear_workshop/entities/gear_${String(i).padStart(2, '0')}.json`, size: 1200 + i * 37 })
  for (let i = 1; i <= 60; i++) listed.push({ path: `resource_packs/gear_workshop/textures/blocks/gear_${String(i).padStart(2, '0')}.png`, size: 3400 + i * 211 })
  listed.push({ path: 'behavior_packs/gear_workshop/scripts/main.py', size: 48_210 })
  // 一条很长的路径（服务端截到 256 个字）：看布局撑不撑破
  listed.push({ path: `resource_packs/gear_workshop/textures/${'very_long_folder_name/'.repeat(12)}gear_overlay.png`, size: 2_048 })
  listed.sort((a, b) => (a.path < b.path ? -1 : 1))
  // 同 meta.go：按路径排的前 100 个，截过就标 truncated（entries 是真实的条目数）
  const shown = listed.slice(0, Math.min(100, entries))
  return {
    ...(entries > shown.length ? { truncated: true } : {}),
    entries,
    unpacked_size: 38.2 * MB,
    files: shown,
    manifests: [
      { path: 'behavior_packs/gear_workshop/manifest.json', name: `${name} 行为包`, uuid: '6f0c2a7e-91b4-4d0a-8f61-2c1d4b7e9a10', version: [1, 4, 0], modules: ['data', 'script'] },
      { path: 'resource_packs/gear_workshop/manifest.json', name: `${name} 资源包`, uuid: '0b9e4d21-73aa-4c5e-b1f2-9d8e7c6a5b40', version: [1, 4, 0], modules: ['resources'] },
    ],
  }
}

const INFO_GEAR =
  '<p><strong>齿轮工坊</strong>是一套青铜重工组件：齿轮、传动轴、蒸汽锤和传送带。</p><p>这一版新增<em>蒸汽锤</em>和传送带转角。<br>多人模式下齿轮箱不同步的问题已修好。</p><p><img src="arris-file:3006"></p>'

/** 读到了的现状（预填过）。 */
function readBase(shape: SampleBaseShape, at: UnixSeconds): BaseRecord {
  return { status: 'ready', shape, snapshot: shape, fetchedAt: at, requestedAt: at - 5, readyAt: at, error: null, errorAt: null, seed: null, prefilled: true }
}

/** 模组标签 5 个（上限 3）。 */
const FIVE_TAGS = [
  { name: '机关', source: 1 },
  { name: '红石', source: 1 },
  { name: '门', source: 0 },
  { name: '解谜', source: 0 },
  { name: '建筑', source: 1 },
]

/** 蒸汽机关扩展（从未上架，网易上挂在齿轮工坊下）的现状。 */
function steamBase(): SampleBaseShape {
  const gear = { item_id: '4620358102664791375', item_name: '齿轮工坊' }
  return {
    ...kitchenBase(),
    form: { ...kitchenBase().form, item_name: '蒸汽机关扩展', info: '<p>蒸汽机关：活塞门、压力阀和传动轴。</p>', tags: [{ name: '机械', source: 1 }], dlc_type: 'slave', dlc_master: gear.item_id },
    packages: [{ name: 'steam-gear-1.0.zip', size: 1_820_440, md5: '0b1c2d3e4f5a69788796a5b4c3d2e1f0' }],
    item_version: '1.0',
    item_status: 'init',
    dlc: { type: 'slave', switch: true, master: gear, slaves: [{ item_id: '4620358102663380901', item_name: '齿轮工坊 · 旧版扩展' }, { item_id: '4620358102665120016', item_name: '蒸汽机关扩展' }], online_dlc_id: '' },
  }
}

/** 发往网易的种子：资料齐的新建作品（手机版 add-ons、免费、原创）。 */
const ready = (name: string, over: SubmissionForm = {}): SubmissionForm => ({
  pri_type: 2,
  item_name: name,
  info: `<p>${name}：方块、物品和一套新玩法。</p>`,
  sub_type: 6,
  mod_second_type: 202,
  mod_version: '3.6',
  label_type_list: [106, 202],
  tags: [{ name: '机械', source: 1 }],
  price_type: 'free',
  price: 0,
  is_original: true,
  review_note: '只改了行为包。',
  ...over,
})

function seed(): SubmissionRecord[] {
  const h = 3600
  const day = 86_400
  const base = (over: Partial<SubmissionRecord> & Pick<SubmissionRecord, 'id' | 'kind' | 'state' | 'account_id' | 'platform' | 'created_by'>): SubmissionRecord => ({
    listing_id: null,
    form: {},
    initialForm: '{}',
    revision: 1,
    created_at: NOW - 3 * day,
    updated_at: NOW - 3 * day,
    submitted_at: null,
    reviewed_by: null,
    reviewed_at: null,
    review_note: '',
    ended_at: null,
    files_purged_at: null,
    review_decision: null,
    base: null,
    files: [],
    send: null,
    ...over,
  })
  const gearForm: SubmissionForm = {
    item_name: '齿轮工坊',
    info: INFO_GEAR,
    update_summary: '新增蒸汽锤与传送带转角；修复齿轮箱在多人模式下不同步',
    review_note: '本次只改了行为包和贴图，玩法说明见详情。',
  }
  /** 资源包、三张必填的宣传图（编号从 base 起）；video 为真时带视频和封面。 */
  const packFiles = (first: number, name: string, at: UnixSeconds, video = false): FileRecord[] => [
    file(first, 'package', `${name}.mcaddon`, 9.6 * MB, packageMeta(name, 412), at),
    file(first + 1, 'image', 'iteration-icon.png', 1.2 * MB, { width: 992, height: 558 }, at, 3),
    file(first + 2, 'image', 'component-icon.png', 0.9 * MB, { width: 1000, height: 1000 }, at, 5),
    file(first + 3, 'image', 'pos.png', 0.6 * MB, { width: 900, height: 580 }, at, 6),
    ...(video
      ? [
          file(first + 4, 'video', 'trailer.mp4', 18.3 * MB, { duration_ms: 42500, codec: 'avc1', width: 1920, height: 1080 }, at),
          file(first + 5, 'video_cover', 'cover.png', 412 * 1024, { width: 992, height: 558 }, at),
        ]
      : []),
  ]
  const approvedAt = NOW - 6 * h
  const approved = { submitted_at: NOW - 8 * h, reviewed_by: 1, reviewed_at: approvedAt, review_decision: 'approved' as const }
  return [
    // 发送失败（确认时回执过期）：最早的一份回执传了超过 2 小时，没写；回执作废，重新发送会重传
    base({
      id: 57,
      kind: 'new',
      state: 'failed',
      account_id: 3,
      platform: 'pe',
      created_by: 6,
      ...approved,
      revision: 8,
      form: ready('方块灯塔'),
      files: packFiles(5701, 'block-lighthouse-1.0.0', NOW - 9 * h),
      send: blankSend({
        started_at: NOW - 3 * h,
        updated_at: NOW - 50 * 60,
        result: 'failed',
        error_code: 'receipts_stale',
        reason: '最早的一份回执传了超过 2 小时（12-07 10:12 传的），网易还认不认没验过：没有写作品，回执已作废，重新发往网易会重传全部文件',
        receipts: [],
      }),
    }),
    // 已传到网易（新建）：设成齿轮工坊的副包，主包 / 副包没随发送写出（dlc_not_sent）；建成的作品还没挂到主包
    base({
      id: 52,
      kind: 'new',
      state: 'sent',
      account_id: 1,
      platform: 'pe',
      created_by: 6,
      ...approved,
      // 传到网易超过 24 小时，作品还是待提交审核、没提审（总览的待处理：已传到网易未提审，主包未挂）
      submitted_at: NOW - 29 * h,
      reviewed_at: NOW - 28 * h,
      ended_at: NOW - 26 * h,
      revision: 9,
      form: ready('传送带扩展包', { dlc_type: 'slave', dlc_master: '4620358102664791375' }),
      files: packFiles(5201, 'conveyor-ext-1.0.0', NOW - 30 * h),
      send: blankSend({
        started_at: NOW - 26 * h - 5 * 60,
        updated_at: NOW - 26 * h,
        writes: 1,
        result: 'ok',
        http_status: 200,
        item_id: '4620358102665120015',
        listing_id: listingId(15, 'pe'),
        item_status: 'init',
        item_version: '1.0',
        finished_at: NOW - 26 * h,
        receipts: [5201, 5202, 5203, 5204],
      }),
    }),
    // 结果不明（写之前）：账号名下那次新建（记录 9，牧场仓库）已经了结、认领了作品，这一份的资源包和它一样——这个包已经建成了
    // 作品：不能算成功、不能再发、不能定成另一件作品，只能放弃（same_work_claimed）
    base({
      id: 58,
      kind: 'new',
      state: 'unknown',
      account_id: 2,
      platform: 'pe',
      created_by: 6,
      ...approved,
      revision: 7,
      form: ready('牧场仓库'),
      files: packFiles(5801, 'ranch-barn-1.0.0', NOW - 9 * h),
      send: blankSend({
        started_at: NOW - 25 * 60,
        updated_at: NOW - 24 * 60,
        result: 'not_sent',
        error_code: 'uncertain_create_found',
        reason: `这个账号名下那次新建（记录 9）已经了结、认领了作品 ${UNCERTAIN_ITEMS.barn.item_id}（牧场仓库），这一份的资源包和它一样：这个包已经建成了作品，只能放弃`,
        receipts: [5801, 5802, 5803, 5804],
        uncertainCreateId: 9,
        check: {
          kind: 'new',
          checked_at: NOW - 24 * 60,
          outcome: 'matched',
          list_incomplete: false,
          list_problem: '',
          found: [{ ...UNCERTAIN_ITEMS.barn }],
          diffs: [],
          compared: 0,
          version_before: '',
          version_now: '',
          can_mark_sent: false,
          can_retry: false,
          uncertain_create: { id: 9, submission_id: null, item_name: '牧场仓库', first_write_at: NOW - 30 * h, resolution: 'matched', same_work: true, claimed: true },
        },
      }),
    }),
    // 发送失败（准备写）：网易上这件此刻是副包（蒸汽机关扩展挂在齿轮工坊下）：带主副包信息的更新还没核实，没写
    base({
      id: 56,
      kind: 'update',
      state: 'failed',
      account_id: 1,
      platform: 'pe',
      listing_id: listingId(16, 'pe'),
      created_by: 6,
      ...approved,
      revision: 6,
      form: { ...steamBase().form, info: '<p>蒸汽机关：活塞门、压力阀和传动轴，新加了蒸汽锤。</p>', update_summary: '新加蒸汽锤' },
      initialForm: canonical(steamBase().form),
      base: readBase(steamBase(), NOW - 9 * h),
      send: blankSend({
        started_at: NOW - 35 * 60,
        updated_at: NOW - 34 * 60,
        result: 'failed',
        error_code: 'dlc_roundtrip_unverified',
        reason: '这件作品在网易上是副包 / 主包：带着主副包信息的更新写法还没在真机核实（没写）',
        receipts: [],
      }),
    }),
    // 草稿：模组标签 5 个（上限 3：网易收下多的不报错、只留其中几个）
    base({
      id: 55,
      kind: 'new',
      state: 'draft',
      account_id: 1,
      platform: 'pe',
      created_by: 1,
      created_at: NOW - 50 * 60,
      updated_at: NOW - 15 * 60,
      revision: 4,
      form: ready('机关门合集 · 二', { tags: FIVE_TAGS }),
      files: packFiles(5501, 'gate-set-2-1.0.0', NOW - 40 * 60),
    }),
    // 已批准（新建）：模组标签 5 个，发送前挡住（tags）
    base({
      id: 54,
      kind: 'new',
      state: 'approved',
      account_id: 1,
      platform: 'pe',
      created_by: 6,
      ...approved,
      revision: 6,
      form: ready('机关门合集', { tags: FIVE_TAGS }),
      files: packFiles(5401, 'gate-set-1.0.0', NOW - 9 * h),
    }),
    // 结果不明（写之前只凭资源包 md5 认出两件、可能其中一件是账号名下那次结果不明的新建建成的作品）：一份已删除的提交那次新建（矿车物流 · 二期）；这一份的资源包
    // 和它一样，是同一件作品：只能算成功并选中它
    base({
      id: 53,
      kind: 'new',
      state: 'unknown',
      account_id: 1,
      platform: 'pe',
      created_by: 6,
      ...approved,
      revision: 8,
      form: ready('矿车物流 · 二期'),
      files: packFiles(5301, 'minecart-2-1.0.0', NOW - 9 * h),
      send: blankSend({
        started_at: NOW - 16 * 60,
        updated_at: NOW - 14 * 60,
        result: 'not_sent',
        error_code: 'uncertain_create_found',
        reason: `这个账号名下一份已删除的提交有一次结果不明的新建（记录 2），有 2 件只凭资源包的 md5 认出来的作品（${UNCERTAIN_ITEMS.minecart.item_id}、${UNCERTAIN_ITEMS.minecart2.item_id}）：可能其中一件是那次建成的，也可能都是有人用同一个资源包另建的。这一份没有写。这一份的资源包和它一样，是同一件作品：只能算成功并选中它`,
        receipts: [5301, 5302, 5303, 5304],
        uncertainCreateId: 2,
        check: {
          kind: 'new',
          checked_at: NOW - 14 * 60,
          outcome: 'matched',
          list_incomplete: false,
          list_problem: '',
          found: [{ ...UNCERTAIN_ITEMS.minecart }, { ...UNCERTAIN_ITEMS.minecart2 }],
          diffs: [],
          compared: 0,
          version_before: '',
          version_now: '',
          can_mark_sent: true,
          can_retry: false,
          uncertain_create: { id: 2, submission_id: null, item_name: '矿车物流 · 二期', first_write_at: NOW - 26 * h, resolution: '', same_work: true, claimed: false },
        },
      }),
    }),
    // 结果不明（写之前认出了账号名下那次结果不明的新建建成的作品）：#45 那次新建（像素家具 · 厨房篇）；资源包不一样——算成功并选中它
    // （#45 还没定结论：先在那份上定），或者确认这是另一件作品、接着发
    base({
      id: 51,
      kind: 'new',
      state: 'unknown',
      account_id: 1,
      platform: 'pe',
      created_by: 6,
      ...approved,
      revision: 7,
      form: ready('齿轮工坊 · 传送带篇'),
      files: packFiles(5101, 'gear-conveyor-1.0.0', NOW - 9 * h),
      send: blankSend({
        started_at: NOW - 20 * 60,
        updated_at: NOW - 18 * 60,
        result: 'not_sent',
        error_code: 'uncertain_create_found',
        reason: `这个账号名下提交 45 有一次结果不明的新建（记录 1），认出了那次建成的作品：作品列表里的 ${UNCERTAIN_ITEMS.kitchen.item_id}（像素家具 · 厨房篇；${UNCERTAIN_ITEMS.kitchen.match_reason}）。这一份没有写。这一份要是同一件作品，算成功并选中它；确认是另一件作品才能接着发`,
        receipts: [5101, 5102, 5103, 5104],
        uncertainCreateId: 1,
        check: {
          kind: 'new',
          checked_at: NOW - 18 * 60,
          outcome: 'matched',
          list_incomplete: false,
          list_problem: '',
          found: [{ ...UNCERTAIN_ITEMS.kitchenMD5 }, { ...UNCERTAIN_ITEMS.kitchen }, { ...UNCERTAIN_ITEMS.kitchen2 }],
          diffs: [],
          compared: 0,
          version_before: '',
          version_now: '',
          can_mark_sent: true,
          can_retry: false,
          uncertain_create: { id: 1, submission_id: 45, item_name: '像素家具 · 厨房篇', first_write_at: NOW - 60 * 60, resolution: '', same_work: false, claimed: false },
        },
      }),
    }),
    // 发送失败（准备写）：账号名下有没了结的新建（#47 牧场物语），作品列表里有一件同名的认不出：没写
    base({
      id: 50,
      kind: 'new',
      state: 'failed',
      account_id: 2,
      platform: 'pe',
      created_by: 6,
      ...approved,
      revision: 7,
      form: ready('牧场物语 · 秋'),
      files: packFiles(5001, 'ranch-autumn-1.0.0', NOW - 9 * h),
      send: blankSend({
        started_at: NOW - 30 * 60,
        updated_at: NOW - 29 * 60,
        result: 'failed',
        error_code: 'uncertain_create_unresolved',
        reason: `这个账号名下提交 47 有一次结果不明的新建没了结（记录 3），作品列表里的 ${UNCERTAIN_ITEMS.ranch.item_id}（牧场物语）认不出是不是它建成的（${UNCERTAIN_ITEMS.ranch.match_reason}）：没有写；过一会儿再发，或者在网易账号的「未了结的新建」里处理`,
        receipts: [5001, 5002, 5003, 5004],
        uncertainCreateId: 3,
      }),
    }),
    // 结果不明之后放弃了：提交变成已撤销，带着 send（abandoned）
    base({
      id: 49,
      kind: 'new',
      state: 'cancelled',
      account_id: 3,
      platform: 'pe',
      created_by: 6,
      ...approved,
      ended_at: NOW - 26 * h,
      revision: 12,
      form: ready('雪地小屋'),
      files: packFiles(4901, 'snow-cabin-1.0.0', NOW - 30 * h),
      send: blankSend({
        started_at: NOW - 29 * h,
        updated_at: NOW - 26 * h,
        writes: 1,
        result: 'unknown',
        error_code: 'write_unknown',
        reason: '写作品的请求 2 分钟没有回复',
        uncertainAt: NOW - 29 * h + 300,
        receipts: [4901, 4902, 4903, 4904],
        abandoned_at: NOW - 26 * h,
        check: {
          kind: 'new',
          checked_at: NOW - 27 * h,
          outcome: 'found',
          list_incomplete: false,
          list_problem: '',
          found: [
            {
              item_id: '4620998812034218804',
              name: '雪地小屋',
              status: 'init',
              create_time: '2026-12-06T02:10:33.000000+00:00',
              same_name: true,
              after_write: true,
              recorded: false,
              match: 'unknown',
              match_by: '',
              match_reason: '这件的详情里没有资源包，没法比',
            },
          ],
          diffs: [],
          compared: 0,
          version_before: '',
          version_now: '',
          can_mark_sent: true,
          can_retry: false,
        },
      }),
    }),
    // 已批准、网易账号停用了、开着同步生成电脑版：发送前检查挡住两条；批准超过 24 小时没动（总览的待处理：已批准未发往网易，
    // 成员甲自己提交的也看得到）
    base({
      id: 48,
      kind: 'new',
      state: 'approved',
      account_id: 4,
      platform: 'pe',
      created_by: 2,
      ...approved,
      submitted_at: NOW - 32 * h,
      reviewed_at: NOW - 30 * h,
      revision: 5,
      form: ready('雪原驿站', { sync_pc: true, pc_item_name: '雪原驿站', pc_sub_type: 301, pc_tags: [412], pc_brief: '雪原上的驿站和马车。', pc_info: '<p>雪原驿站电脑版。</p>' }),
      files: packFiles(4801, 'snow-station-1.0.0', NOW - 9 * h),
    }),
    // 等确认排队：网易要排队确认、回复里没有作品编号；核对过一次，作品列表不完整（不算有效核对）
    base({
      id: 47,
      kind: 'new',
      state: 'confirm_queue',
      account_id: 2,
      platform: 'pe',
      created_by: 6,
      ...approved,
      revision: 9,
      form: ready('牧场物语'),
      files: packFiles(4701, 'ranch-story-1.0.0', NOW - 9 * h),
      send: blankSend({
        started_at: NOW - 45 * 60,
        updated_at: NOW - 40 * 60,
        writes: 1,
        result: 'queued',
        error_code: 'need_check_apply',
        reason: '网易要排队确认，回复里没有作品编号：当结果不明处理',
        http_status: 200,
        netease_status: 'ok',
        netease_msg: '需要排队确认',
        queue_length: 12,
        receipts: [4701, 4702, 4703, 4704],
        uncertainAt: NOW - 40 * 60,
        check: {
          kind: 'new',
          checked_at: NOW - 3 * 60,
          outcome: 'none',
          list_incomplete: true,
          list_problem: '作品列表不完整：网易说有 14 件、读到 12 件',
          found: [],
          diffs: [],
          compared: 0,
          version_before: '',
          version_now: '',
          can_mark_sent: false,
          can_retry: false,
        },
      }),
    }),
    // 结果不明（更新）：核对过（等够 10 分钟之后），没生效、逐项差异；能再发
    base({
      id: 46,
      kind: 'update',
      state: 'unknown',
      account_id: 3,
      platform: 'pe',
      listing_id: listingId(5, 'pe'),
      created_by: 6,
      ...approved,
      revision: 11,
      form: { ...furnitureBase().form, info: '<p>二十件方块风格家具，新加了吊灯和地毯。</p>', update_summary: '新加吊灯和地毯', tags: [{ name: '家具', source: 1 }, { name: '装饰', source: 0 }] },
      initialForm: canonical(furnitureBase().form),
      base: readBase(furnitureBase(), NOW - 9 * h),
      send: blankSend({
        started_at: NOW - 30 * 60,
        updated_at: NOW - 5 * 60,
        writes: 1,
        result: 'unknown',
        error_code: 'write_unknown',
        reason: '写作品的请求 2 分钟没有回复',
        uncertainAt: NOW - 25 * 60,
        check: {
          kind: 'update',
          checked_at: NOW - 5 * 60,
          outcome: 'not_applied',
          list_incomplete: false,
          list_problem: '',
          found: [],
          diffs: [
            { key: 'info', sent: '<p>二十件方块风格家具，新加了吊灯和地毯。</p>', now: '<p>二十件方块风格家具。</p>' },
            { key: 'tags', sent: [{ name: '家具', source: 1 }, { name: '装饰', source: 0 }], now: [{ name: '家具', source: 1 }] },
            { key: 'update_summary', sent: '新加吊灯和地毯', now: '' },
          ],
          compared: 4,
          version_before: '2.0',
          version_now: '2.0',
          can_mark_sent: true,
          can_retry: false,
        },
        updateCheck: {
          diffs: [
            { key: 'info', sent: '<p>二十件方块风格家具，新加了吊灯和地毯。</p>', now: '<p>二十件方块风格家具。</p>' },
            { key: 'tags', sent: [{ name: '家具', source: 1 }, { name: '装饰', source: 0 }], now: [{ name: '家具', source: 1 }] },
            { key: 'update_summary', sent: '新加吊灯和地毯', now: '' },
          ],
          compared: 4,
          versionBefore: '2.0',
          versionNow: '2.0',
          outcome: 'not_applied',
        },
      }),
    }),
    // 结果不明（新建）：核对过，写之后新出现的作品里平台认出来一件就是它（只能算成功），一件认不出，两件不是它（平台自己发过的、
    // 未提审而资源包和文件地址都对不上的）
    base({
      id: 45,
      kind: 'new',
      state: 'unknown',
      account_id: 1,
      platform: 'pe',
      created_by: 6,
      ...approved,
      revision: 10,
      form: ready('像素家具 · 厨房篇'),
      files: packFiles(4501, 'pixel-kitchen-1.0.0', NOW - 9 * h),
      send: blankSend({
        started_at: NOW - 60 * 60,
        updated_at: NOW - 6 * 60,
        writes: 1,
        result: 'unknown',
        error_code: 'write_unknown',
        reason: '写作品的请求断线（网易没有回复）',
        uncertainAt: NOW - 55 * 60,
        receipts: [4501, 4502, 4503, 4504],
        newItems: [
          {
            item_id: '4620998812034572207',
            name: '像素家具 · 厨房篇',
            status: 'init',
            create_time: '2026-12-07T04:18:52.000000+00:00',
            same_name: true,
            after_write: true,
            recorded: false,
            match: 'same',
            match_by: 'md5',
            match_reason: '只有资源包的 md5 和这份提交传的一样（文件的地址一个都不同）：可能是那次建成的，也可能是有人用同一个资源包另建的',
          },
          {
            item_id: '4620998812034573301',
            name: '像素家具 · 厨房篇',
            status: 'init',
            create_time: '2026-12-07T04:21:07.512000+00:00',
            same_name: true,
            after_write: true,
            recorded: false,
            match: 'same',
            match_by: 'url',
            match_reason: '资源包的 md5、宣传图的地址和这次的回执一样',
          },
          {
            item_id: '4620998812034574418',
            name: '像素家具 · 厨房篇',
            status: 'init',
            create_time: '2026-12-07T04:33:40.200000+00:00',
            same_name: true,
            after_write: true,
            recorded: false,
            match: 'unknown',
            match_by: '',
            match_reason: '读这件的详情失败（网易回复 502），没法比',
          },
          {
            item_id: '4620998812034571126',
            name: '矿车物流',
            status: 'init',
            create_time: '2026-12-07T04:40:51.019000+00:00',
            same_name: false,
            after_write: true,
            recorded: false,
            match: 'different',
            match_by: '',
            match_reason: '平台自己发过的作品（提交 #41 建成的那件）',
          },
          {
            item_id: '4620998812034576630',
            name: '像素家具 · 卧室篇',
            status: 'init',
            create_time: '2026-12-07T04:52:12.400000+00:00',
            same_name: false,
            after_write: true,
            recorded: false,
            match: 'different',
            match_by: '',
            match_reason: '比了资源包的 md5 和 10 个文件的地址，都和这一份的回执不同',
          },
        ],
        check: {
          kind: 'new',
          checked_at: NOW - 6 * 60,
          outcome: 'matched',
          list_incomplete: false,
          list_problem: '',
          found: [
            {
              item_id: '4620998812034572207',
              name: '像素家具 · 厨房篇',
              status: 'init',
              create_time: '2026-12-07T04:18:52.000000+00:00',
              same_name: true,
              after_write: true,
              recorded: false,
              match: 'same',
              match_by: 'md5',
              match_reason: '只有资源包的 md5 和这份提交传的一样（文件的地址一个都不同）：可能是那次建成的，也可能是有人用同一个资源包另建的',
            },
            {
              item_id: '4620998812034573301',
              name: '像素家具 · 厨房篇',
              status: 'init',
              create_time: '2026-12-07T04:21:07.512000+00:00',
              same_name: true,
              after_write: true,
              recorded: false,
              match: 'same',
              match_by: 'url',
              match_reason: '资源包的 md5、宣传图的地址和这次的回执一样',
            },
            {
              item_id: '4620998812034574418',
              name: '像素家具 · 厨房篇',
              status: 'init',
              create_time: '2026-12-07T04:33:40.200000+00:00',
              same_name: true,
              after_write: true,
              recorded: false,
              match: 'unknown',
              match_by: '',
              match_reason: '读这件的详情失败（网易回复 502），没法比',
            },
            {
              item_id: '4620998812034571126',
              name: '矿车物流',
              status: 'init',
              create_time: '2026-12-07T04:40:51.019000+00:00',
              same_name: false,
              after_write: true,
              recorded: false,
              match: 'different',
              match_by: '',
              match_reason: '平台自己发过的作品（提交 #41 建成的那件）',
            },
            {
              item_id: '4620998812034576630',
              name: '像素家具 · 卧室篇',
              status: 'init',
              create_time: '2026-12-07T04:52:12.400000+00:00',
              same_name: false,
              after_write: true,
              recorded: false,
              match: 'different',
              match_by: '',
              match_reason: '比了资源包的 md5 和 10 个文件的地址，都和这一份的回执不同',
            },
        ],
          diffs: [],
          compared: 0,
          version_before: '',
          version_now: '',
          can_mark_sent: true,
          can_retry: false,
        },
      }),
    }),
    // 结果不明（新建）：写作品的请求超时，还没核对；离那次写不到 30 分钟
    base({
      id: 44,
      kind: 'new',
      state: 'unknown',
      account_id: 2,
      platform: 'pe',
      created_by: 6,
      ...approved,
      revision: 8,
      form: ready('海岛生存包'),
      files: packFiles(4401, 'island-survival-1.0.0', NOW - 9 * h),
      send: blankSend({
        started_at: NOW - 12 * 60,
        updated_at: NOW - 8 * 60,
        writes: 1,
        result: 'unknown',
        error_code: 'write_unknown',
        reason: '写作品的请求 2 分钟没有回复',
        receipts: [4401, 4402, 4403, 4404],
        uncertainAt: NOW - 8 * 60,
        // 示例：之后核对都没发现新作品
        newItems: [],
      }),
    }),
    // 发送失败（准备写）：设成副包；第一次写之前读到的作品列表不完整，没写。资源包传错了：和 #52 已经建成作品的那个包一模一样
    // （package_already_created：再发要勾「仍然用同一个资源包再建一件」）
    base({
      id: 43,
      kind: 'new',
      state: 'failed',
      account_id: 1,
      platform: 'pe',
      created_by: 6,
      ...approved,
      revision: 7,
      form: ready('齿轮工坊 · 蒸汽扩展', { dlc_type: 'slave', dlc_master: '4620358102664791375', prerequisite_item_ids: ['4620117392846501938'] }),
      files: packFiles(4301, 'conveyor-ext-1.0.0', NOW - 9 * h).map((f) => (f.role === 'package' ? { ...f, sha256: shaOf(5201) } : f)),
      send: blankSend({
        started_by: 1,
        started_at: NOW - 3 * h,
        updated_at: NOW - 3 * h + 40,
        result: 'failed',
        error_code: 'list_incomplete',
        reason: '作品列表不完整：网易说有 14 件、读到 12 件；没写，可原样再发',
        receipts: [4301, 4302, 4303, 4304],
      }),
    }),
    // 发送失败（传文件）：视频重传 3 次都没成
    base({
      id: 42,
      kind: 'new',
      state: 'failed',
      account_id: 2,
      platform: 'pe',
      created_by: 6,
      ...approved,
      revision: 7,
      form: ready('雪地探险 · 续'),
      files: packFiles(4201, 'snow-adventure-2.0.0', NOW - 9 * h, true),
      send: blankSend({
        started_at: NOW - 5 * h,
        updated_at: NOW - 5 * h + 300,
        result: 'failed',
        error_code: 'upload_failed',
        reason: '视频 trailer.mp4：重传 3 次都没成（网易的文件服务器回复 502）',
        receipts: [4201, 4202, 4203, 4204],
      }),
    }),
    // 发送失败（网易拒绝）：网易回复的原文
    base({
      id: 41,
      kind: 'new',
      state: 'failed',
      account_id: 1,
      platform: 'pe',
      created_by: 1,
      ...approved,
      revision: 9,
      form: ready('红石电路教学包'),
      files: packFiles(4101, 'redstone-lessons-1.0.0', NOW - 9 * h),
      send: blankSend({
        started_at: NOW - 2 * h,
        updated_at: NOW - 2 * h + 90,
        writes: 1,
        result: 'rejected',
        error_code: 'netease_rejected',
        reason: '网易拒绝了写作品的请求',
        http_status: 200,
        netease_status: 'params error',
        netease_msg: '参数错误',
        netease_errors: { item_name: ['作品名称已存在'], channel: { '1': ['图片尺寸与图位不符'] }, mod_version: ['modAPI 版本已停用'] },
        sentBody: { item_id: '', item_name: '红石电路教学包', pri_type: 2, res: [{ add_version: true, res_name: 'redstone-lessons-1.0.0.mcaddon', res_url: { body: '{"key":"b1f…e07"}', file_type: 'zip_package', sign: '***' } }] },
      }),
    }),
    // 已传到网易（更新）：作品编号、网易上的状态与版本
    base({
      id: 40,
      kind: 'update',
      state: 'sent',
      account_id: 2,
      platform: 'pe',
      listing_id: listingId(8, 'pe'),
      created_by: 6,
      ...approved,
      ended_at: NOW - 3 * h,
      revision: 12,
      form: { ...farmBase().form, info: '<p>小型自动农场、动物圈和新加的蜂箱。</p>', update_summary: '新加蜂箱' },
      initialForm: canonical(farmBase().form),
      base: readBase(farmBase(), NOW - 9 * h),
      send: blankSend({
        started_at: NOW - 3 * h - 600,
        updated_at: NOW - 3 * h,
        writes: 1,
        result: 'ok',
        http_status: 200,
        item_id: '4620640293817465532',
        item_status: 'reviewing',
        item_version: '1.3',
        finished_at: NOW - 3 * h,
        receipts: [],
      }),
    }),
    // 发送中 · 写作品中（定格）：网易账号是在那之后停用的
    base({
      id: 39,
      kind: 'new',
      state: 'sending',
      account_id: 4,
      platform: 'pe',
      created_by: 6,
      ...approved,
      revision: 8,
      form: ready('方块灯具'),
      files: packFiles(3901, 'block-lamps-1.0.0', NOW - 9 * h),
      send: blankSend({ phase: 'writing', started_at: NOW - 4 * 60, updated_at: NOW - 30, receipts: [3901, 3902, 3903, 3904] }),
    }),
    // 发送中 · 待确认：文件传完了，等人确认再写作品
    base({
      id: 38,
      kind: 'new',
      state: 'sending',
      account_id: 2,
      platform: 'pe',
      created_by: 6,
      ...approved,
      revision: 7,
      form: ready('农场小动物', { info: '<p>农场小动物：鸡、鸭、羊。</p><p><img src="arris-file:3807"></p>' }),
      files: [...packFiles(3801, 'farm-animals-1.0.0', NOW - 9 * h, true), file(3807, 'detail_image', 'animals.png', 0.3 * MB, { width: 800, height: 450 }, NOW - 9 * h)],
      // 回执是将近 2 小时前传的：页面打开后一分半就过期（确认灰着、要重新发送）
      send: blankSend({ phase: 'awaiting_commit', started_at: NOW - 2 * h + 30, updated_at: NOW - 2 * h + 90, receiptsAt: NOW - 2 * h + 90, receipts: [3801, 3802, 3803, 3804, 3805, 3806, 3807] }),
    }),
    // 发送中 · 传文件中（定格）：传了两个，正在传视频
    base({
      id: 37,
      kind: 'new',
      state: 'sending',
      account_id: 3,
      platform: 'pe',
      created_by: 6,
      ...approved,
      revision: 6,
      form: ready('传送带扩展'),
      files: packFiles(3701, 'conveyor-1.0.0', NOW - 9 * h, true),
      send: blankSend({ phase: 'uploading', started_at: NOW - 3 * 60, updated_at: NOW - 10, receipts: [3701, 3702, 3703, 3704], currentSent: Math.floor(7.4 * MB) }),
    }),
    // 已批准（更新）：审批之后网易那边又变了（模组标签、modAPI 版本），这次也改了模组标签（会盖掉）；换了一张轮播图
    base({
      id: 36,
      kind: 'update',
      state: 'approved',
      account_id: 2,
      platform: 'pe',
      listing_id: listingId(2, 'pe'),
      created_by: 6,
      ...approved,
      revision: 6,
      form: {
        ...kitchenBase().form,
        info: '<p>十二道田园菜谱、一套厨具，新加了烤炉。</p>',
        update_summary: '新加烤炉和三道菜',
        tags: [...(kitchenBase().form.tags ?? []), { name: '烹饪', source: 0 }],
      },
      initialForm: canonical(kitchenBase().form),
      base: readBase(kitchenBase(), NOW - 7 * h),
      latest: kitchenLatest(),
      files: [file(3601, 'image', 'carousel-oven.png', 1.1 * MB, { width: 992, height: 558 }, NOW - 9 * h, 1001), file(3602, 'package', 'farm-kitchen-1.3.zip', 1.4 * MB, packageMeta('田园厨房', 96), NOW - 9 * h)],
    }),
    // 已批准（新建）：能发；带视频、详情插图；钻石定价带折扣（提示：新建不带折扣）；设成副包（提示：主包 / 副包这一版不随发送写出）
    base({
      id: 35,
      kind: 'new',
      state: 'approved',
      account_id: 1,
      platform: 'pe',
      created_by: 6,
      ...approved,
      revision: 5,
      form: ready('蒸汽朋克装饰包', {
        dlc_type: 'slave',
        dlc_master: '4620358102664791375',
        info: '<p>蒸汽朋克风的管道、齿轮和仪表盘。</p><p><img src="arris-file:3507"></p>',
        price_type: 'diamond',
        price: 600,
        price_rank: 1,
        discount: [sampleDiscount('2026-12-20', '2026-12-31', 80)],
      }),
      files: [...packFiles(3501, 'steampunk-decor-1.0.0', NOW - 9 * h, true), file(3507, 'detail_image', 'pipes.png', 0.3 * MB, { width: 800, height: 450 }, NOW - 9 * h)],
    }),
    // 新建、开着同步生成电脑版：电脑版资料填了一部分；电脑版宣传图传了两张，其中首页-轮播图尺寸不符，别的必填图位还空着
    base({
      id: 34,
      kind: 'new',
      state: 'draft',
      account_id: 1,
      platform: 'pe',
      created_by: 1,
      created_at: NOW - 90 * 60,
      updated_at: NOW - 25 * 60,
      revision: 6,
      form: {
        pri_type: 2,
        item_name: '矿车物流',
        info: '<p>矿车站台、分拣轨道和自动装卸机。</p><p><img src="arris-file:3404"></p>',
        sub_type: 6,
        mod_second_type: 202,
        mod_version: '3.6',
        label_type_list: [106, 202],
        price_type: 'free',
        price: 0,
        is_original: true,
        sync_pc: true,
        pc_item_name: '矿车物流',
        pc_tags: [412, 471],
        pc_info: '<p>矿车站台、分拣轨道和自动装卸机，电脑版。</p>',
        dlc_type: 'slave',
        dlc_master: '4620358102664791375',
        prerequisite_item_ids: ['4620117392846501938'],
      },
      files: [
        file(3401, 'package', 'minecart-logistics-1.0.0.mcaddon', 3.2 * MB, packageMeta('矿车物流', 64), NOW - 80 * 60),
        file(3402, 'pc_image', 'friend-feed.png', 0.05 * MB, { width: 160, height: 90 }, NOW - 40 * 60, 7),
        file(3403, 'pc_image', 'home-banner.png', 0.6 * MB, { width: 992, height: 558 }, NOW - 38 * 60, 9),
        file(3404, 'detail_image', 'station.png', 0.3 * MB, { width: 800, height: 450 }, NOW - 36 * 60),
        file(3405, 'image', 'iteration-icon.png', 1.0 * MB, { width: 992, height: 558 }, NOW - 35 * 60, 3),
        file(3406, 'image', 'component-icon.png', 0.7 * MB, { width: 1000, height: 1000 }, NOW - 35 * 60, 5),
        file(3407, 'image', 'pos.png', 0.5 * MB, { width: 900, height: 580 }, NOW - 35 * 60, 6),
      ],
    }),
    // 更新、网易上已经同步生成了电脑版（开关锁定开着）：电脑版资料和图都从网易预填、沿用；电脑版标签网易上有 4 个，超过平台定的 3 个
    base({
      id: 33,
      kind: 'update',
      state: 'draft',
      account_id: 1,
      platform: 'pe',
      listing_id: listingId(11, 'pe'),
      created_by: 1,
      created_at: NOW - 4 * h,
      updated_at: NOW - 4 * h,
      revision: 2,
      form: { ...starBase().form },
      initialForm: canonical(starBase().form),
      base: readBase(starBase(), NOW - 4 * h + 60),
    }),
    base({
      id: 31,
      kind: 'new',
      state: 'draft',
      account_id: 1,
      platform: 'pe',
      created_by: 2,
      created_at: NOW - 40 * 60,
      updated_at: NOW - 12 * 60,
      revision: 3,
      // 设成副包没选主包、前置选的不在候选里（命令行写的）：提交审批时 dlc_master、prerequisite_item_ids 两条
      form: { item_name: '像素家具扩展包', info: '<p>四十多件像素风家具：桌椅、灯具、书架。</p>', pri_type: 2, dlc_type: 'slave', prerequisite_item_ids: ['4620117392846500413'] },
    }),
    base({
      id: 30,
      kind: 'update',
      state: 'pending',
      account_id: 1,
      platform: 'pe',
      listing_id: listingId(1, 'pe'),
      created_by: 2,
      created_at: NOW - 2 * day,
      updated_at: NOW - 2 * h,
      submitted_at: NOW - 2 * h,
      revision: 9,
      // 预填过网易的现状；推荐标签、模组标签改了，详情改了；已同步生成电脑版，电脑版简介改了、换了电脑版的详情页轮播图
      form: {
        ...gearBase().form,
        ...gearForm,
        label_type_list: [106, 203],
        tags: [...(gearBase().form.tags ?? []), { name: '蒸汽', source: 0 }],
        pc_brief: '齿轮、传动轴、传送带和新加的蒸汽锤，搭一条自动化产线。',
      },
      initialForm: canonical(gearBase().form),
      base: readBase(gearBase(), NOW - 2 * day + 60),
      files: [
        file(3001, 'package', 'gear-workshop-1.4.0.mcaddon', 9.6 * MB, packageMeta('齿轮工坊', 412), NOW - 2 * h - 600),
        file(3002, 'video', 'trailer-1.4.mp4', 18.3 * MB, { duration_ms: 42500, codec: 'avc1', width: 1920, height: 1080 }, NOW - 2 * h - 500),
        file(3003, 'video_cover', 'cover.png', 412 * 1024, { width: 992, height: 558 }, NOW - 2 * h - 480),
        file(3004, 'image', 'iteration-icon.png', 1.2 * MB, { width: 992, height: 558 }, NOW - 2 * h - 460, 3),
        file(3005, 'image', 'component-icon.png', 0.9 * MB, { width: 1000, height: 1000 }, NOW - 2 * h - 440, 5),
        file(3007, 'image', 'pos.png', 0.6 * MB, { width: 900, height: 580 }, NOW - 2 * h - 430, 6),
        file(3008, 'image', 'carousel-1.png', 1.1 * MB, { width: 992, height: 558 }, NOW - 2 * h - 425, 1001),
        file(3006, 'detail_image', 'steam-hammer.png', 0.4 * MB, { width: 800, height: 450 }, NOW - 2 * h - 420),
        file(3009, 'pc_image', 'pc-detail-carousel.png', 0.3 * MB, { width: 400, height: 225 }, NOW - 2 * h - 410, 14),
      ],
    }),
    base({
      id: 29,
      kind: 'update',
      state: 'returned',
      account_id: 2,
      platform: 'pe',
      listing_id: listingId(3, 'pe'),
      created_by: 2,
      created_at: NOW - 5 * day,
      updated_at: NOW - 20 * h,
      submitted_at: NOW - day - 2 * h,
      reviewed_by: 1,
      reviewed_at: NOW - 20 * h,
      review_note: '轮播图2 带水印，换一张；更新纪要写清楚改了哪些物品。',
      review_decision: 'returned',
      revision: 6,
      // 次类别、推荐标签、详情和现状不一样；网易上是主包，资料里被改成了不设（提交审批时 dlc_type 一条）
      form: {
        ...travelBase().form,
        info: '<p>背包扩容到 54 格，新增登山绳和睡袋。</p>',
        update_summary: '修复了一些问题',
        sub_type: 6,
        label_type_list: [101, 209, 203],
        dlc_type: 'off',
      },
      initialForm: canonical(travelBase().form),
      base: readBase(travelBase(), NOW - 5 * day + 60),
      files: [
        file(2901, 'package', 'travel-pack-2.1.zip', 4.1 * MB, packageMeta('旅行背包', 188), NOW - day - 3 * h),
        file(2902, 'image', 'iteration-icon.png', 1.1 * MB, { width: 992, height: 558 }, NOW - day - 3 * h, 3),
        // 和此刻的图位配置对不上（image_slots）：组件ICON 的尺寸不对；1005 是配置更新前的图位
        file(2904, 'image', 'component-icon.png', 0.8 * MB, { width: 992, height: 558 }, NOW - day - 3 * h, 5),
        file(2903, 'image', 'carousel-watermark.png', 1.3 * MB, { width: 992, height: 558 }, NOW - day - 3 * h, 1002),
        file(2905, 'image', 'carousel-old.png', 1.0 * MB, { width: 992, height: 558 }, NOW - day - 3 * h, 1005),
      ],
    }),
    base({
      id: 28,
      kind: 'new',
      state: 'approved',
      account_id: 2,
      platform: 'pe',
      created_by: 6,
      created_at: NOW - 6 * day,
      updated_at: NOW - 3 * day,
      submitted_at: NOW - 4 * day,
      reviewed_by: 1,
      reviewed_at: NOW - 3 * day,
      review_decision: 'approved',
      revision: 7,
      form: {
        item_name: '山海地图包',
        info: '<p>五张山地与海岛地图，带寻路标记。</p>',
        review_note: '地图包，无脚本。',
        price_type: 'diamond',
        price: 600,
        price_rank: 1,
        discount: [sampleDiscount('2026-12-20', '2026-12-31', 60)],
      },
      files: [
        file(2801, 'package', 'mountains-and-seas.mcworld', 31.5 * MB, packageMeta('山海地图包', 1630), NOW - 4 * day),
        file(2802, 'image', 'iteration-icon.png', 1.6 * MB, { width: 992, height: 558 }, NOW - 4 * day, 3),
        file(2803, 'image', 'component-icon.png', 0.7 * MB, { width: 1000, height: 1000 }, NOW - 4 * day, 5),
        file(2804, 'image', 'pos.png', 0.5 * MB, { width: 900, height: 580 }, NOW - 4 * day, 6),
      ],
    }),
    base({
      id: 27,
      kind: 'update',
      state: 'cancelled',
      account_id: 2,
      platform: 'pe',
      listing_id: listingId(2, 'pe'),
      created_by: 2,
      created_at: NOW - 9 * day,
      updated_at: NOW - 8 * day,
      ended_at: NOW - 8 * day,
      revision: 3,
      form: { item_name: '田园厨房', info: '<p>新菜谱十二道。</p>' },
      initialForm: canonical({ item_name: '田园厨房' }),
    }),
    base({
      id: 26,
      kind: 'new',
      state: 'pending',
      account_id: 3,
      platform: 'pc',
      created_by: 6,
      created_at: NOW - 26 * h,
      updated_at: NOW - 5 * h,
      submitted_at: NOW - 5 * h,
      revision: 5,
      form: { item_name: '机关门禁', info: '<p>红石门禁与刷卡机，电脑版。</p>', review_note: '含原创贴图，授权证明见附件。' },
      files: [
        file(2601, 'package', 'gate-control-1.0.0.mcaddon', 2.3 * MB, packageMeta('机关门禁', 96), NOW - 6 * h),
        file(2602, 'proof', 'license.jpg', 0.8 * MB, { width: 1240, height: 1754 }, NOW - 6 * h),
        // 图位配置读失败（账号 3 的电脑版）：已有的宣传图照图位编号列
        file(2603, 'image', 'friend-feed.png', 0.1 * MB, { width: 160, height: 90 }, NOW - 6 * h, 7),
        file(2604, 'image', 'carousel-1.png', 0.4 * MB, { width: 400, height: 225 }, NOW - 6 * h, 1001),
      ],
    }),
    base({
      id: 25,
      kind: 'update',
      state: 'draft',
      account_id: 1,
      platform: 'pe',
      listing_id: listingId(6, 'pe'),
      created_by: 1,
      created_at: NOW - 3 * h,
      updated_at: NOW - 3 * h,
      form: { item_name: '核心前置库' },
      initialForm: canonical({ item_name: '核心前置库' }),
      // 刚建的：网易上的现状在读，打开几秒后读到并预填
      base: { status: 'pending', shape: coreBase(), snapshot: null, fetchedAt: null, requestedAt: NOW, readyAt: NOW + 5, error: null, errorAt: null, seed: { item_name: '核心前置库' }, prefilled: false },
    }),
    base({
      id: 24,
      kind: 'update',
      state: 'draft',
      account_id: 3,
      platform: 'pe',
      listing_id: listingId(4, 'pe'),
      created_by: 1,
      created_at: NOW - 2 * h,
      updated_at: NOW - 2 * h,
      form: { item_name: '星辉矿业' },
      initialForm: canonical({ item_name: '星辉矿业' }),
      // 读失败了（账号 3）；重新读取能读到
      base: {
        status: 'failed',
        shape: mineBase(),
        snapshot: null,
        fetchedAt: null,
        requestedAt: NOW - 2 * h,
        readyAt: NOW - 2 * h,
        error: '读取超时（账号可能正忙），请稍后重读',
        errorAt: NOW - 2 * h + 120,
        seed: { item_name: '星辉矿业' },
        prefilled: false,
      },
    }),
    // 审批人撤销的别人的（成员丁的），写了原因
    base({
      id: 23,
      kind: 'new',
      state: 'cancelled',
      account_id: 1,
      platform: 'pe',
      created_by: 6,
      created_at: NOW - 11 * day,
      updated_at: NOW - 10 * day,
      submitted_at: NOW - 10 * day - 4 * h,
      reviewed_by: 1,
      reviewed_at: NOW - 10 * day,
      review_decision: 'cancelled',
      review_note: '与 #26 重复，保留电脑版那份。',
      ended_at: NOW - 10 * day,
      revision: 5,
      form: { item_name: '机关门禁（手机版）', info: '<p>红石门禁与刷卡机。</p>' },
    }),
    // 提交人的账号已删除（created_by 置空）：删账号时自动撤销的
    base({
      id: 22,
      kind: 'update',
      state: 'cancelled',
      account_id: 3,
      platform: 'pe',
      listing_id: listingId(4, 'pe'),
      created_by: null,
      created_at: NOW - 14 * day,
      updated_at: NOW - 6 * day,
      ended_at: NOW - 6 * day,
      files_purged_at: NOW - 6 * day,
      revision: 4,
      form: { item_name: '星辉矿业', update_summary: '新增三种矿石' },
      initialForm: canonical({ item_name: '星辉矿业' }),
    }),
    // 做最近一次审批的人的账号已删除（reviewed_by 置空）
    base({
      id: 21,
      kind: 'new',
      state: 'cancelled',
      account_id: 2,
      platform: 'pe',
      created_by: 2,
      created_at: NOW - 20 * day,
      updated_at: NOW - 18 * day,
      submitted_at: NOW - 19 * day,
      reviewed_at: NOW - 18 * day,
      review_decision: 'cancelled',
      review_note: '素材授权到期，暂缓上架。',
      ended_at: NOW - 18 * day,
      revision: 4,
      form: { item_name: '古风建筑包', info: '<p>亭台楼阁二十件。</p>' },
    }),
    // 提交人撤销自己的：文件当场清掉
    base({
      id: 20,
      kind: 'new',
      state: 'cancelled',
      account_id: 1,
      platform: 'pc',
      created_by: 2,
      created_at: NOW - 24 * day,
      updated_at: NOW - 23 * day,
      ended_at: NOW - 23 * day,
      files_purged_at: NOW - 23 * day,
      revision: 2,
      form: { item_name: '像素家具（电脑版试做）' },
    }),
    // 已批准、提交人的账号已删除：不能删，提交人一栏显示已删除的账号
    base({
      id: 19,
      kind: 'new',
      state: 'approved',
      account_id: 3,
      platform: 'pe',
      created_by: null,
      created_at: NOW - 30 * day,
      updated_at: NOW - 27 * day,
      submitted_at: NOW - 28 * day,
      reviewed_by: 1,
      reviewed_at: NOW - 27 * day,
      review_decision: 'approved',
      revision: 6,
      form: { item_name: '萌宠小屋', info: '<p>猫窝、狗屋和鸟笼。</p>' },
    }),
  ]
}

function all(): SubmissionRecord[] {
  records ??= seed()
  return records
}

// ───────────────────────── 规则（同 b34 第 5、6 条）─────────────────────────

const OPEN: readonly SubmissionState[] = ['draft', 'pending', 'returned', 'approved']
const editableState = (s: SubmissionState) => s === 'draft' || s === 'returned'
/** 按人的上限只算这几种状态（同 limits.go 的 personalStatesSQL）：已批准的在往网易传之前没有出口，不算。 */
const PERSONAL: readonly SubmissionState[] = ['draft', 'pending', 'returned']
const personal = (v: SubmissionViewer) => all().filter((r) => r.created_by === v.id && PERSONAL.includes(r.state))
const seesAll = (v: SubmissionViewer) => v.has('uploads.view.all') || v.has('uploads.review')
// 同后端：有 uploads.submit 的人即使没有 uploads.view.own 也看得到自己建的
const sees = (v: SubmissionViewer, r: SubmissionRecord) => seesAll(v) || ((v.has('uploads.view.own') || v.has('uploads.submit')) && r.created_by === v.id)

/** 同 internal/submissions 的 canOf。 */
function canOf(v: SubmissionViewer, r: SubmissionRecord): SubmissionCan {
  const mine = r.created_by === v.id
  const c: SubmissionCan = { edit: false, submit: false, withdraw: false, approve: false, return: false, cancel: false, cancel_needs_note: false, refresh_base: false, delete: false }
  // 删除（submissions.mayDelete）：只有已撤销的；提交人删自己的，有审批权的删任何人的
  c.delete = r.state === 'cancelled' && (v.has('uploads.review') || (v.has('uploads.submit') && mine))
  if (v.has('uploads.submit') && mine) {
    c.edit = editableState(r.state)
    c.submit = editableState(r.state)
    // 发送失败的可以撤回到草稿（改了要重新提交审批）
    c.withdraw = r.state === 'pending' || r.state === 'failed'
    c.cancel = r.state === 'draft' || r.state === 'pending' || r.state === 'returned'
    c.refresh_base = r.kind === 'update' && editableState(r.state)
  }
  if (v.has('uploads.review')) {
    c.return = r.state === 'pending'
    // 提交人不能批准自己的（示例里不模拟「有审批权的只有他一个」的例外）
    c.approve = r.state === 'pending' && !mine
    // 审批人还能撤销发送失败的（发送中、结果不明、等确认排队、已传到网易的不能：等确认排队只能核对后定结论）
    if ((OPEN.includes(r.state) || r.state === 'failed') && !c.cancel) {
      c.cancel = true
      // 以审批人的身份撤销（别人的，或者自己已批准的）都要写原因
      c.cancel_needs_note = true
    }
  }
  return c
}

const formText = (form: SubmissionForm, key: string) => (typeof form[key] === 'string' ? form[key] : '')

/** 提交审批还差的（代号，同 internal/submissions 的 Blockers）。 */
function blockersOf(r: SubmissionRecord): string[] {
  return problemsOf(r).map((p) => p.code)
}

/** 还差的每一条和那一句（同 rules.go 的 blockersOf：「未上传：…」「不符：…」「未填：…」或一句短话）。 */
function problemsOf(r: SubmissionRecord): { code: string; detail: string }[] {
  settleBase(r)
  if (!editableState(r.state)) return []
  const out: { code: string; detail: string }[] = []
  const add = (code: string, detail: string) => out.push({ code, detail })
  if (!formText(r.form, 'item_name').trim()) add('item_name', '未填：作品名')
  if (!richHasText(parseRich(formText(r.form, 'info')))) add('info', '未填：详情')
  if (r.kind === 'new' && !r.files.some((f) => f.role === 'package')) add('package', '未上传：资源包')
  const lack = missingRequiredSlots(r)
  if (lack.length > 0) add('required_images', `未上传：${lack.map((s) => s.title).join('、')}`)
  if (videoMissing(r)) add('video', '未上传：视频、视频封面')
  if (proofMissing(r)) add('proof', '未上传：授权证明')
  const wrong = mismatchedImages(r)
  if (wrong.length > 0) add('image_slots', `不符：${wrong.join('；')}`)
  for (const p of formProblems(r)) add(p.code, p.detail === '没选' ? `未填：${BLOCKER_LABEL[p.code] ?? p.code}` : p.detail || (BLOCKER_LABEL[p.code] ?? p.code))
  out.push(...dlcProblems(r))
  out.push(...pcProblems(r))
  if (r.kind === 'update' && r.files.length === 0 && canonical(r.form) === r.initialForm) add('no_change', '没有改动')
  if (r.files.some((f) => f.purged_at !== null)) add('file_missing', '有文件已经丢了，删掉或重新上传')
  return out
}

// ───────────────────────── 同步生成电脑版（同 internal/submissions 的 pc.go）─────────────────────────

/** 电脑版这一块：不是手机版 add-ons 的没有；账号 3 的电脑版配置还没读到；更新看网易现状（已同步的锁定开着，网易说不行的不能开）。 */
function pcFor(r: SubmissionRecord): SubmissionPCOptions | undefined {
  if (!supportedOf(r)) return undefined
  const conf = r.account_id === 3 ? samplePcPending() : samplePcOptions()
  const pc: SubmissionPCOptions = { ...conf, can_enable: conf.status === 'ready', locked_on: false }
  if (!pc.can_enable) pc.disabled_reason = 'pc_config'
  const snap = r.kind === 'update' ? r.base?.snapshot : null
  if (snap) {
    if (snap.form.sync_pc === true) {
      pc.locked_on = true
      pc.can_enable = true
      delete pc.disabled_reason
    } else if (snap.can_sync_pc === false) {
      pc.can_enable = false
      pc.disabled_reason = 'pc_not_allowed'
    }
  }
  return pc
}

const pcSlotLabel = (s: Pick<SubmissionPCSlot, 'id' | 'title'>) => `电脑版${s.title || `图位 ${s.id}`}`

/** 电脑版这一组的问题（同 pcProblems：sync_pc 开着时查；排在 price_locked 之后、no_change 之前）。 */
function pcProblems(r: SubmissionRecord): { code: string; detail: string }[] {
  const pc = pcFor(r)
  if (!pc) return []
  const out: { code: string; detail: string }[] = []
  const f = r.form
  const update = r.kind === 'update'
  const baseOn = update && r.base?.snapshot?.form.sync_pc === true
  if (baseOn && f.sync_pc === false) out.push({ code: 'pc_locked', detail: '网易上已经同步生成了电脑版，更新里不能关' })
  const on = f.sync_pc === true || (f.sync_pc === undefined && baseOn)
  if (!on) return out
  if (pc.status !== 'ready') return [...out, { code: 'pc_config', detail: '电脑版的表单配置还没读到' }]
  if (!pc.can_enable && !pc.locked_on) return [...out, { code: 'pc_not_allowed', detail: '网易说这件作品不能同步生成电脑版' }]
  // 更新、网易上已经同步、资料里没有这个键或者和网易上的一样（预填进来没改）：照网易上的，不被平台的上限挡住
  const was = r.base?.snapshot?.form
  const keep = (k: string) => update && baseOn && (f[k] === undefined || same(f[k], was?.[k]))
  if (!keep('pc_item_name') && !formText(f, 'pc_item_name').trim()) out.push({ code: 'pc_item_name', detail: '未填：电脑版名称' })
  if (!keep('pc_sub_type')) {
    if (typeof f.pc_sub_type !== 'number') out.push({ code: 'pc_sub_type', detail: '未填：电脑版次类别' })
    else if (!pc.sub_types.some((x) => x.id === f.pc_sub_type)) out.push({ code: 'pc_sub_type', detail: '不符：电脑版次类别' })
  }
  if (!keep('pc_tags')) {
    const ids = Array.isArray(f.pc_tags) ? f.pc_tags : []
    const unknown = ids.some((id) => !pc.tags.some((t) => t.id === id)) || new Set(ids).size < ids.length
    if (ids.length === 0) out.push({ code: 'pc_tags', detail: '未填：电脑版标签' })
    else if (unknown) out.push({ code: 'pc_tags', detail: '不符：电脑版标签' })
    else if (ids.length > pc.tag_limit) out.push({ code: 'pc_tags', detail: `电脑版标签最多 ${pc.tag_limit} 个` })
  }
  if (!keep('pc_brief') && !formText(f, 'pc_brief').trim()) out.push({ code: 'pc_brief', detail: '未填：电脑版简介' })
  if (!keep('pc_info') && !richHasText(parseRich(formText(f, 'pc_info')))) out.push({ code: 'pc_info', detail: '未填：电脑版介绍' })
  const kept = new Set(update ? (r.base?.snapshot?.pc_images ?? []).filter((x) => x.version > 0).map((x) => x.slot) : [])
  const live = r.files.filter((x): x is FileRecord & { slot: number } => x.role === 'pc_image' && x.slot !== null && x.purged_at === null)
  const lack = pc.slots.filter((s) => s.required && !kept.has(s.id) && !live.some((x) => x.slot === s.id))
  if (lack.length > 0) out.push({ code: 'pc_required_images', detail: `未上传：${lack.map(pcSlotLabel).join('、')}` })
  const wrong = live
    .toSorted((a, b) => a.slot - b.slot)
    .flatMap((x) => {
      const want = pc.slots.find((s) => s.id === x.slot)
      if (!want) return [`电脑版图位 ${x.slot} 已不在配置里`]
      const w = typeof x.meta.width === 'number' ? x.meta.width : 0
      const h = typeof x.meta.height === 'number' ? x.meta.height : 0
      return w === want.width && h === want.height ? [] : [`${pcSlotLabel(want)} ${w}×${h}（应为 ${want.width}×${want.height}）`]
    })
  if (wrong.length > 0) out.push({ code: 'pc_image_slots', detail: `不符：${wrong.join('；')}` })
  return out
}

// ───────────────────────── 前置组件与主包 / 副包（同 internal/submissions 的 dlc.go）─────────────────────────

/** 前置组件最多几个（同 MaxPrerequisites）；形状上最多几个（同 maxPrerequisiteShape）。 */
const MAX_PREREQUISITES = 1
const MAX_PREREQUISITE_SHAPE = 20
/** 作品编号：19 位数字。 */
const WORK_ID = /^\d{19}$/
/** 示例里是前置模组（pri_type 9）的组件；别的手机版在架作品当 add-ons（pri_type 2）。 */
const PREREQUISITE_COMPONENTS: readonly number[] = [6]

/** 按名字、编号排。 */
const byWorkName = (a: WorkOption, b: WorkOption) => (a.name < b.name ? -1 : a.name > b.name ? 1 : a.item_id < b.item_id ? -1 : 1)

/** 这份提交的作品编号（更新类；新建的没有）。 */
const itemIdOf = (r: SubmissionRecord) => (r.listing_id === null ? '' : (listingById(r.listing_id)?.platform.item_id ?? ''))

/**
 * 能选的前置组件和主包（同 workCandidates）：同一个网易账号、手机版、在架；主包不含这份提交自己的作品；按名字、编号排。
 * 账号 3 的作品列表升级后还没拉过（两个列表都是空的）。
 */
function workOptionsOf(r: SubmissionRecord): { prereqs: WorkOption[]; masters: WorkOption[] } {
  const prereqs: WorkOption[] = []
  const masters: WorkOption[] = []
  if (r.account_id === 3) return { prereqs, masters }
  const self = itemIdOf(r)
  for (const c of COMPONENTS) {
    if (c.account_id !== r.account_id) continue
    const p = c.platforms.find((x) => x.platform === 'pe' && x.status === 'online' && x.missing_since === null)
    if (!p) continue
    const o: WorkOption = { item_id: p.item_id, name: c.name, status: 'online', listing_id: listingId(c.id, 'pe') }
    if (PREREQUISITE_COMPONENTS.includes(c.id)) prereqs.push(o)
    else if (o.item_id !== self) masters.push(o)
  }
  return { prereqs: prereqs.toSorted(byWorkName), masters: masters.toSorted(byWorkName) }
}

/** 资料里的主包 / 副包（没有这个键是不设）。 */
const dlcTypeIn = (f: SubmissionForm) => (typeof f.dlc_type === 'string' && f.dlc_type !== '' ? f.dlc_type : 'off')

/** 这一组的问题（同 dlcProblems：只对手机版 add-ons；更新只查改过的键）。 */
function dlcProblems(r: SubmissionRecord): { code: string; detail: string }[] {
  if (!supportedOf(r)) return []
  const out: { code: string; detail: string }[] = []
  const add = (code: string, detail: string) => out.push({ code, detail })
  const f = r.form
  const update = r.kind === 'update'
  const was = update ? (r.base?.snapshot?.form ?? null) : null
  const need = (k: string) => f[k] !== undefined && (!update || was === null || !same(f[k], was[k]))
  const t = dlcTypeIn(f)
  const baseType = was && typeof was.dlc_type === 'string' ? was.dlc_type : ''
  if (baseType === 'master' && t !== 'master') add('dlc_type', '这件是主包：主包那一侧这一版不能在这里改（改副包名单去改各个副包指向谁）')
  else if (t === 'master' && baseType !== 'master') add('dlc_type', '主包那一侧这一版不能在这里设：要做主包，让各个副包指向它')
  const { prereqs, masters } = workOptionsOf(r)
  const self = itemIdOf(r)
  if (t === 'slave') {
    const m = typeof f.dlc_master === 'string' ? f.dlc_master : ''
    if (m === '') add('dlc_master', '未填：主包')
    else if (update && m === self) add('dlc_master', '主包不能是这件作品自己')
    else if ((need('dlc_master') || need('dlc_type')) && !masters.some((o) => o.item_id === m)) add('dlc_master', '不符：主包')
  }
  const ids = Array.isArray(f.prerequisite_item_ids) ? f.prerequisite_item_ids : null
  if (ids && need('prerequisite_item_ids')) {
    if (ids.length > MAX_PREREQUISITES) add('prerequisite_item_ids', `前置组件最多 ${MAX_PREREQUISITES} 个`)
    else if (update && ids.includes(self)) add('prerequisite_item_ids', '前置组件不能是这件作品自己')
    else if (ids.some((id) => !prereqs.some((o) => o.item_id === id))) add('prerequisite_item_ids', '不符：前置组件')
  }
  return out
}

/** 这一组的形状（同 normalizeDLCKey），不对 400 bad_<键名>；编号去掉首尾空白，前置组件去重。 */
function checkDlcKeys(next: SubmissionForm) {
  if (next.dlc_type !== undefined && !['off', 'slave', 'master'].includes(next.dlc_type as string)) bad('dlc_type', '主包 / 副包要是 "off"（不设）或 "slave"（副包）')
  if (next.dlc_master !== undefined) {
    const id = typeof next.dlc_master === 'string' ? next.dlc_master.trim() : ''
    if (!WORK_ID.test(id)) bad('dlc_master', '主包要是作品编号（19 位数字的字符串）')
    next.dlc_master = id
  }
  if (next.prerequisite_item_ids !== undefined) {
    const list: unknown = next.prerequisite_item_ids
    if (!Array.isArray(list) || list.length > MAX_PREREQUISITE_SHAPE) bad('prerequisite_item_ids', `前置组件要是作品编号（字符串）的数组，最多 ${MAX_PREREQUISITE_SHAPE} 个`)
    const ids: string[] = []
    for (const x of list as unknown[]) {
      const id = typeof x === 'string' ? x.trim() : ''
      if (!WORK_ID.test(id)) bad('prerequisite_item_ids', '前置组件要是作品编号（19 位数字的字符串）的数组')
      if (!ids.includes(id)) ids.push(id)
    }
    next.prerequisite_item_ids = ids
  }
}

// ───────────────────────── 资料表单的选项、网易现状（同 b44）─────────────────────────

/** 预填、对照的键（同 base.go 的 prefillKeys，含同步生成电脑版那一组）。 */
const PREFILL_KEYS = [
  'item_name',
  'info',
  'pri_type',
  'sub_type',
  'mod_second_type',
  'mod_version',
  'label_type_list',
  'tags',
  'price_type',
  'price',
  'price_rank',
  'discount',
  'is_original',
  'sync_pc',
  'pc_item_name',
  'pc_sub_type',
  'pc_tags',
  'pc_brief',
  'pc_info',
  'dlc_type',
  'dlc_master',
  'prerequisite_item_ids',
] as const

const same = (a: unknown, b: unknown) => JSON.stringify(a ?? null) === JSON.stringify(b ?? null)

/** 这份提交支不支持（手机版，主类别是 add-ons 或没填）。 */
function supportedOf(r: SubmissionRecord): boolean {
  return r.platform === 'pe' && (r.form.pri_type === undefined || r.form.pri_type === 2)
}

/** 折扣的全局限制（同 discountLimits）：配置没读到时也给；today_begin_at 是此刻北京日期今天 0 点。 */
function discountLimits(): SubmissionFormOptions['discount'] {
  return { max: MAX_DISCOUNT, max_segments: MAX_DISCOUNT_SEGMENTS, utc_offset: 8 * 3600, today_begin_at: startOfDay(dayOf(sampleNow())) }
}

const MAX_DISCOUNT = 99
const MAX_DISCOUNT_SEGMENTS = 10

/** 资料表单的选项（同 OptionsFor）：账号 3 还没读齐（pending）；别的读到了。 */
function optionsOf(r: SubmissionRecord): SubmissionFormOptions {
  const pc = pcFor(r)
  const { prereqs, masters } = workOptionsOf(r)
  const works = { prerequisites: prereqs, dlc_masters: masters, prerequisite_limit: MAX_PREREQUISITES }
  if (r.account_id === 3) {
    return {
      status: 'pending',
      fetched_at: null,
      supported: supportedOf(r),
      sub_types: [],
      mod_second_types: [],
      mod_versions: [],
      label_groups: [],
      label_limit: 0,
      tag_limit: 3,
      tags: [],
      price_types: [],
      price_ranks: [],
      discount: discountLimits(),
      ...(pc ? { pc } : {}),
      ...works,
    }
  }
  return { ...sampleFormOptions(NOW - 5 * 3600), supported: supportedOf(r), discount: discountLimits(), ...(pc ? { pc } : {}), ...works }
}

/** 现状读完了没有：pending 到了时刻就读完（读到、或读失败）；第一次读到、还能改时预填没动过的键。 */
function settleBase(r: SubmissionRecord) {
  const b = r.base
  if (!b || b.status !== 'pending' || sampleNow() < b.readyAt) return
  if (!b.shape) {
    b.status = 'failed'
    b.error = '读取超时（账号可能正忙），请稍后重读'
    b.errorAt = sampleNow()
    return
  }
  b.status = 'ready'
  b.snapshot = b.shape
  b.fetchedAt = sampleNow()
  b.error = null
  b.errorAt = null
  if (b.prefilled) return
  b.prefilled = true
  if (!b.seed || !editableState(r.state)) return
  const seedForm = b.seed
  const have = b.shape.form
  const next: Record<string, unknown> = { ...r.form }
  const baseline: Record<string, unknown> = { ...seedForm }
  for (const k of PREFILL_KEYS) {
    if (have[k] === undefined) continue
    baseline[k] = have[k]
    if (same(r.form[k], seedForm[k])) next[k] = have[k]
  }
  r.form = next
  r.initialForm = canonical(baseline)
  touch(r)
}

/** 资料的值不合规的那几条（同 rules.go 的 formProblems）。 */
function formProblems(r: SubmissionRecord): { code: string; detail: string }[] {
  const out: { code: string; detail: string }[] = []
  const f = r.form
  const update = r.kind === 'update'
  const was = update ? (r.base?.snapshot?.form ?? null) : null
  const present = (k: string) => f[k] !== undefined
  const need = (k: string) => !update || (present(k) && (was === null || !same(f[k], was[k])))
  // 更新类的提交，网易上的现状从来没读到过：不能提交审批（读到过一次之后即使重读失败也不再有；同服务端排在资料那几条前面）
  if (update && r.base && r.base.fetchedAt === null) {
    out.push({ code: 'base_unread', detail: r.base.status === 'failed' ? `上次读取失败：${r.base.error ?? '读取失败'}；请重新读取` : '' })
  }
  if (update && was && present('pri_type') && !same(f.pri_type, was.pri_type)) out.push({ code: 'pri_type_locked', detail: `更新里不能改，网易上是 ${String(was.pri_type)}` })
  const o = optionsOf(r)
  // 模组标签的个数（真机：多了网易不报错、只留其中几个）：配置没读到时也按 3 查
  if (o.supported && need('tags') && Array.isArray(f.tags) && f.tags.length > o.tag_limit) out.push({ code: 'tags', detail: `模组标签最多 ${o.tag_limit} 个` })
  let priceBad = false
  if (o.status === 'ready' && o.supported) {
    const choice = (key: 'sub_type' | 'mod_second_type', items: readonly { id: number }[]) => {
      if (!need(key)) return
      if (!present(key)) out.push({ code: key, detail: '没选' })
      else if (!items.some((x) => x.id === f[key])) out.push({ code: key, detail: `${String(f[key])} 不在可选的里面` })
    }
    choice('sub_type', o.sub_types)
    choice('mod_second_type', o.mod_second_types)
    if (need('mod_version')) {
      if (!present('mod_version')) out.push({ code: 'mod_version', detail: '没选' })
      else if (!o.mod_versions.includes(String(f.mod_version))) out.push({ code: 'mod_version', detail: `"${String(f.mod_version)}" 不在可选的里面` })
    }
    if (need('label_type_list')) {
      const ids = Array.isArray(f.label_type_list) ? f.label_type_list : null
      const groupOf = new Map(o.label_groups.flatMap((g) => g.items.map((it) => [it.id, g.group] as const)))
      const msgs: string[] = []
      if (!ids) msgs.push('没选')
      else {
        const seen = new Set<number>()
        const counts = new Map<number, number>()
        for (const id of ids) {
          if (seen.has(id)) continue
          seen.add(id)
          const g = groupOf.get(id)
          if (g === undefined) msgs.push(`${id} 不在可选的里面`)
          else counts.set(g, (counts.get(g) ?? 0) + 1)
        }
        if (seen.size < ids.length) msgs.push('有重复')
        for (const g of o.label_groups) if ((g.group === 1 || g.group === 2) && !counts.get(g.group)) msgs.push(`${g.title}至少选 1 个`)
        if (o.label_limit > 0 && seen.size > o.label_limit) msgs.push(`合计最多 ${o.label_limit} 个`)
      }
      if (msgs.length > 0) out.push({ code: 'labels', detail: msgs.join('；') })
    }
    if (need('tags') && Array.isArray(f.tags)) {
      const names = f.tags.map((t) => t.name)
      const dup = names.filter((n, i) => names.indexOf(n) !== i)
      if (dup.length > 0) out.push({ code: 'tags', detail: `有重名：${[...new Set(dup)].join('、')}` })
    }
    if (!update) {
      let msg = ''
      // 新建作品定价本身不对时不查折扣（price 挡着）
      if (f.price_type === undefined) msg = '没选定价方式'
      else if (f.price_type === 'free') msg = f.price !== undefined && f.price !== 0 ? '免费的价格要是 0' : f.price_rank !== undefined ? '免费的不选档位（去掉 price_rank）' : ''
      else if (f.price_type === 'diamond') {
        const hit = o.price_ranks.find((x) => x.rank === f.price_rank)
        if (!hit) msg = '钻石定价要选一个档位'
        else if (f.price !== hit.price) msg = `价格要和档位一致：档位 ${hit.rank} 是 ${hit.price} 钻石`
      } else msg = '定价方式只能是免费或钻石'
      if (msg) out.push({ code: 'price', detail: msg })
      priceBad = msg !== ''
    }
    // 限时折扣（更新类的提交里也能改；排在 price 后、price_locked 前）
    if (need('discount') && present('discount')) {
      const msgs = discountMessages(f, was, update, priceBad, o, sampleNow())
      if (msgs.length > 0) out.push({ code: 'discount', detail: `折扣：${msgs.join('，')}` })
    }
  }
  if (update && was && (['price_type', 'price', 'price_rank'] as const).some((k) => present(k) && !same(f[k], was[k]))) {
    out.push({ code: 'price_locked', detail: `更新里不能改，网易上是${was.price_type === 'free' ? '免费' : `钻石 ${String(was.price)}、档位 ${String(was.price_rank)}`}` })
  }
  return out
}

type Seg = { begin_at: number; end_at: number; discount: number; vip_discount: number }

const isDayBegin = (t: number) => startOfDay(dayOf(t)) === t
const isDayEnd = (t: number) => startOfDay(dayOf(t + 1)) === t + 1
const sameSeg = (a: Seg, b: Seg) => a.begin_at === b.begin_at && a.end_at === b.end_at && a.discount === b.discount && a.vip_discount === b.vip_discount

/** 折扣不对的地方（同服务端 discountProblems 的说法）；没有时为空。 */
function discountMessages(f: SubmissionForm, was: SubmissionForm | null, update: boolean, priceBad: boolean, o: SubmissionFormOptions, now: UnixSeconds): string[] {
  const list = (Array.isArray(f.discount) ? f.discount : []) as Seg[]
  if (list.length === 0) return []
  const price: SubmissionForm = {}
  for (const k of ['price_type', 'price', 'price_rank'] as const) {
    if (f[k] !== undefined) (price as Record<string, unknown>)[k] = f[k]
    else if (update && was?.[k] !== undefined) (price as Record<string, unknown>)[k] = was[k]
  }
  if (price.price_type === undefined) return []
  if (price.price_type === 'free') return ['免费不能打折']
  if (price.price_type !== 'diamond') return ['只有钻石定价能打折']
  if (!update && priceBad) return []
  const tier = o.price_ranks.find((x) => x.rank === price.price_rank)
  if (!tier) return update ? ['这一档不能打折'] : []
  if (!tier.can_use_discount) return ['这一档不能打折']
  const amount = typeof price.price === 'number' ? price.price : tier.price
  const base = (update && Array.isArray(was?.discount) ? was.discount : []) as Seg[]
  const onBase = (d: Seg) => base.some((b) => sameSeg(b, d))
  const today = startOfDay(dayOf(now))
  const msgs: string[] = []
  const note = (m: string) => {
    if (!msgs.includes(m)) msgs.push(m)
  }
  const valid = list.map(() => false)
  list.forEach((d, i) => {
    if (onBase(d)) {
      valid[i] = true
      return
    }
    if (d.discount < tier.min_discount) note(`最低 ${tier.min_discount}`)
    else if (d.discount > MAX_DISCOUNT) note(`最高 ${MAX_DISCOUNT}`)
    else if (Math.floor((amount * d.discount) / 100) < tier.min_diamond) note(`折后最低 ${tier.min_diamond} 钻石`)
    if (d.vip_discount !== d.discount) note('会员折扣要与折扣相同')
    if (!isDayBegin(d.begin_at) || !isDayEnd(d.end_at)) note('起止不是整天（北京时间）')
    else if (d.begin_at > d.end_at) note('开始晚于结束')
    else {
      valid[i] = true
      if (d.end_at < today) note('已经结束')
      else if (d.begin_at < today && !base.some((b) => b.begin_at === d.begin_at)) note('开始早于今天')
    }
  })
  for (let i = 0; i < list.length; i++) {
    for (let j = i + 1; j < list.length; j++) {
      const a = list[i]
      const b = list[j]
      if (!a || !b || !valid[i] || !valid[j] || (onBase(a) && onBase(b))) continue
      if (a.begin_at <= b.end_at && b.begin_at <= a.end_at) note('时间重叠')
    }
  }
  return msgs
}

/** 详情里的 base（同 BaseFor）。图、视频封面用本机画的示意图（示例模式不向外发请求），视频没有内容（地址为 null）。 */
function baseViewOf(r: SubmissionRecord): SubmissionNeteaseBase | undefined {
  const b = r.base
  if (r.kind !== 'update' || !b) return undefined
  const snap = b.snapshot
  const slots = slotsFor(r.account_id, r.platform)
  return {
    status: b.status,
    fetched_at: b.fetchedAt,
    ...(b.status === 'failed' ? { error: b.error ?? '读取失败', error_at: b.errorAt ?? b.requestedAt } : {}),
    refresh_after: b.requestedAt + BASE_REFRESH_EVERY,
    form: snap ? { ...snap.form } : null,
    images: (snap?.slots ?? []).map((slot) => {
      const sl = slots.find((x) => x.id === slot)
      return { slot, url: svgPreview(sl?.width ?? 992, sl?.height ?? 558, `现状 · ${sl?.title ?? slot}`, (slot * 37 + r.id * 11) % 360), version: 1 }
    }),
    video: snap?.video ? { url: null, cover: svgPreview(992, 558, '现状 · 视频封面', 200), size: snap.video.size } : null,
    packages: snap ? snap.packages.map((p) => ({ ...p })) : [],
    item_version: snap?.item_version ?? '',
    item_status: snap?.item_status ?? '',
    apply_review_time: snap?.apply_review_time ?? '',
    activity_discounts: (snap?.activity_discounts ?? []).map((d) => ({ ...d })),
    pc_images: (snap?.pc_images ?? []).map(({ slot, version }) => {
      const sl = samplePcOptions().slots.find((x) => x.id === slot)
      const [w, h] = sl && version > 0 ? [sl.width, sl.height] : [160, 90]
      return { slot, url: svgPreview(w, h, `现状 · ${sl?.title ?? `旧图位 ${slot}`}`, (slot * 53 + r.id * 7) % 360), version }
    }),
    pc_item_id: snap?.pc_item_id ?? '',
    can_synchronize_pc: snap?.can_sync_pc ?? null,
    dlc: snap?.dlc ? structuredClone(snap.dlc) : null,
    prerequisites: (snap?.prerequisites ?? []).map((w) => ({ ...w })),
  }
}

/** 要求重读最多多久一次（秒）：按提交、按人各一层（同 BaseRefreshEvery）。 */
const BASE_REFRESH_EVERY = 30
let refreshedByUser: Map<number, number> | null = null

/** 要求重读网易上的现状（同 RefreshBase）。 */
export function refreshBase(v: SubmissionViewer, id: number): SubmissionDetail {
  const r = find(v, id)
  settleBase(r)
  if (r.kind !== 'update') reject(409, 'bad_kind', '只有更新已有上架项的提交有网易上的现状')
  if (!editableState(r.state)) reject(409, 'bad_state', `提交现在是「${stateLabel(r.state)}」，不能重读`)
  if (r.created_by !== v.id || !v.has('uploads.submit')) reject(403, 'forbidden', '没有权限执行此操作')
  const now = sampleNow()
  const b = r.base
  if (!b) return detailOf(v, r)
  refreshedByUser ??= new Map()
  const wait = Math.max(b.requestedAt + BASE_REFRESH_EVERY - now, (refreshedByUser.get(v.id) ?? -Infinity) + BASE_REFRESH_EVERY - now)
  if (wait > 0) reject(429, 'refresh_too_soon', `刚要求过重读，${wait} 秒后再试`, { retry_after: wait })
  refreshedByUser.set(v.id, now)
  b.status = 'pending'
  b.requestedAt = now
  b.readyAt = now + 3
  b.error = null
  b.errorAt = null
  return detailOf(v, r)
}

const BLOCKER_LABEL: Readonly<Record<string, string>> = {
  item_name: '作品名',
  info: '详情',
  package: '资源包',
  no_change: '改动（文件或资料）',
  file_missing: '处理丢失的文件',
  required_images: '必填的宣传图',
  image_slots: '更换和图位不符的宣传图',
  video: '视频',
  proof: '授权证明',
  pri_type_locked: '主类别',
  sub_type: '次类别',
  mod_second_type: '模组类别',
  mod_version: 'modAPI 版本',
  labels: '推荐标签',
  tags: '模组标签',
  price: '定价',
  price_locked: '定价',
  discount: '折扣',
  base_unread: '网易上的现状还没读到',
  pc_locked: '同步生成电脑版（网易上已同步，不能关）',
  pc_config: '电脑版的表单配置还没读到',
  pc_not_allowed: '同步生成电脑版（网易不允许）',
  pc_item_name: '电脑版名称',
  pc_sub_type: '电脑版次类别',
  pc_tags: '电脑版标签',
  pc_brief: '电脑版简介',
  pc_info: '电脑版介绍',
  pc_required_images: '必填的电脑版宣传图',
  pc_image_slots: '更换和图位不符的电脑版宣传图',
  dlc_type: '主包 / 副包',
  dlc_master: '主包',
  prerequisite_item_ids: '前置组件',
}

const liveFile = (r: SubmissionRecord, role: FileRole) => r.files.some((f) => f.role === role && f.purged_at === null)

/** 视频和封面（同服务端的 video）：新建作品、定价是钻石时两个都要；不论哪种，只传了一个也算缺。 */
function videoMissing(r: SubmissionRecord): boolean {
  const hasVideo = liveFile(r, 'video')
  const hasCover = liveFile(r, 'video_cover')
  if (hasVideo !== hasCover) return true
  return r.kind === 'new' && r.form.price_type === 'diamond' && !hasVideo
}

/** 授权证明（同服务端的 proof）：非原创时要——新建一律要；更新只有这次从原创改成非原创才要。 */
function proofMissing(r: SubmissionRecord): boolean {
  const was = r.kind === 'update' ? (r.base?.snapshot?.form ?? null) : null
  const original = r.form.is_original ?? was?.is_original
  if (original !== false) return false
  if (r.kind === 'update' && was?.is_original === false) return false
  return !liveFile(r, 'proof')
}

/** 新建作品、图位配置读到了：必填的图位里还没有图的（只 new 查；清掉的文件不算有图）。 */
function missingRequiredSlots(r: SubmissionRecord): SubmissionSlot[] {
  const set = slotSetFor(r.account_id, r.platform)
  if (r.kind !== 'new' || set.status !== 'ready') return []
  return set.slots.filter((sl) => sl.required && !r.files.some((f) => f.role === 'image' && f.slot === sl.id && f.purged_at === null))
}

/**
 * 和此刻的图位配置对不上的宣传图（同 state.go 的 mismatchedImages，按图位编号排）：配置读到了时，图位不在配置里、或宽高和
 * 图位不一样。写法同服务端：「5 组件ICON：992×558，应为 1000×1000」「1005：配置里没有这个图位」。
 */
function mismatchedImages(r: SubmissionRecord): string[] {
  const set = slotSetFor(r.account_id, r.platform)
  if (set.status !== 'ready') return []
  return r.files
    .filter((f): f is FileRecord & { slot: number } => f.role === 'image' && f.slot !== null && f.purged_at === null)
    .toSorted((a, b) => a.slot - b.slot)
    .flatMap((f) => {
      const want = set.slots.find((sl) => sl.id === f.slot)
      if (!want) return [`${f.slot}：配置里没有这个图位`]
      const width = typeof f.meta.width === 'number' ? f.meta.width : 0
      const height = typeof f.meta.height === 'number' ? f.meta.height : 0
      if (width === want.width && height === want.height) return []
      const have = width > 0 && height > 0 ? `${width}×${height}` : '尺寸不明'
      return [`${`${want.id} ${want.title}`.trim()}：${have}，应为 ${want.width}×${want.height}`]
    })
}

function usedBytes(r: SubmissionRecord): number {
  return r.files.reduce((sum, f) => sum + (f.purged_at === null ? f.size : 0), 0)
}

/** 列表、详情共有的部分（文件另说）。 */
function baseOf(v: SubmissionViewer, r: SubmissionRecord): Omit<SubmissionSummary, 'files'> {
  // 先看现状读完了没有（读完时可能预填、revision 加 1），再取各字段
  settleBase(r)
  const listing = r.listing_id === null ? null : listingById(r.listing_id)
  // 新建传到网易、挂上了上架项：提交的组件是那个上架项的（提交本身不记上架项）
  const sentListing = listing ?? (r.kind === 'new' && r.send?.listing_id != null ? listingById(r.send.listing_id) : null)
  return {
    id: r.id,
    kind: r.kind,
    state: r.state,
    account_id: r.account_id,
    account_label: accountLabel(r.account_id),
    platform: r.platform,
    listing_id: r.listing_id,
    component_id: sentListing?.component.id ?? null,
    component_name: sentListing?.component.name ?? '',
    item_id: listing?.platform.item_id ?? '',
    title: formText(r.form, 'item_name'),
    revision: r.revision,
    created_by: r.created_by,
    creator_name: userName(r.created_by),
    // 账号删掉之后外键置空（routes_submissions.go 的 CreatorDeleted、ReviewerDeleted）
    creator_deleted: r.created_by === null,
    created_at: r.created_at,
    updated_at: r.updated_at,
    submitted_at: r.submitted_at,
    review_decision: r.review_decision,
    reviewed_by: r.reviewed_by,
    reviewer_name: userName(r.reviewed_by),
    reviewer_deleted: r.review_decision !== null && r.reviewed_by === null,
    reviewed_at: r.reviewed_at,
    review_note: r.review_note,
    ended_at: r.ended_at,
    files_purged_at: r.files_purged_at,
    content_digest: r.submitted_at === null ? '' : (r.id.toString(16).padStart(8, '0') + 'c0de').repeat(6).slice(0, 64),
    can: { ...canOf(v, r), ...sendCanOf(r, v.has('works.operate'), sendEnv()) },
    send: sendViewOf(r, sendEnv()),
    ...((problems) => (problems.length > 0 ? { blockers: problems.map((p) => p.code), blocker_details: Object.fromEntries(problems.map((p) => [p.code, p.detail])) } : { blockers: [] }))(problemsOf(r)),
  }
}

const byId = (a: { id: number }, b: { id: number }) => a.id - b.id

/** 列表里的一份：文件是瘦的（没有 meta、sha256）。 */
function summaryOf(v: SubmissionViewer, r: SubmissionRecord): SubmissionSummary {
  const files = r.files.map(({ id, role, slot, name, size, content_type, uploaded_at, purged_at }) => ({ id, role, slot, name, size, content_type, uploaded_at, purged_at }))
  return { ...baseOf(v, r), files: files.toSorted(byId) }
}

function detailOf(v: SubmissionViewer, r: SubmissionRecord): SubmissionDetail {
  const limits: SubmissionLimits = {
    files: { ...LIMITS.files },
    submission: LIMITS.submission,
    used: usedBytes(r),
    detail_images: LIMITS.detailImages,
    chunk_size: LIMITS.chunk,
    max_chunk_size: LIMITS.maxChunk,
  }
  const set = slotSetFor(r.account_id, r.platform)
  const files = r.files.map(({ blob: _blob, ...f }) => ({ ...f, meta: { ...f.meta } })).toSorted(byId)
  return {
    ...baseOf(v, r),
    files,
    form: structuredClone(r.form),
    form_schema: 2,
    limits,
    slots: set.slots,
    slots_status: set.status,
    ...(set.fetchedAt === null ? {} : { slots_fetched_at: set.fetchedAt }),
    options: optionsOf(r),
    ...(r.kind === 'update' && r.base ? { base: baseViewOf(r) } : {}),
  }
}

function find(v: SubmissionViewer, id: number): SubmissionRecord {
  const r = all().find((x) => x.id === id)
  // 看不到的和不存在的一样回答 404
  if (!r || !sees(v, r)) return reject(404, 'not_found', '提交不存在')
  // 后台读现状的那一轮到点了：先读完（可能预填、revision 加 1），之后的改动就会撞上 409 revision_conflict（同真服务端）
  settleBase(r)
  // 这次页面里发起的发送：按真实时间往前走
  settleSend(r, sendEnv())
  return r
}

function touch(r: SubmissionRecord) {
  r.revision++
  r.updated_at = sampleNow()
}

// ───────────────────────── 读 ─────────────────────────

export function listSubmissions(v: SubmissionViewer, q: SubmissionListQuery): SubmissionPage {
  if (!v.has('uploads.view.own') && !v.has('uploads.submit') && !seesAll(v)) reject(403, 'forbidden', '没有权限执行此操作')
  const limit = Math.min(50, Math.max(1, q.limit ?? 50))
  const rows = all()
    .filter((r) => sees(v, r))
    .filter((r) => !q.mine || r.created_by === v.id)
    .filter((r) => !q.state || r.state === q.state)
    .filter((r) => q.before_id === undefined || r.id < q.before_id)
    .toSorted((a, b) => b.id - a.id)
  const page = rows.slice(0, limit)
  return { items: page.map((r) => summaryOf(v, r)), next_before_id: rows.length > limit ? (page.at(-1)?.id ?? null) : null }
}

export function submissionDetail(v: SubmissionViewer, id: number): SubmissionDetail {
  return detailOf(v, find(v, id))
}

export function submissionOptions(v: SubmissionViewer): SubmissionOptions {
  if (!v.has('uploads.submit')) reject(403, 'forbidden', '没有权限执行此操作')
  // 同后端：有 uploads.review 或流水看全部的不限；只有 uploads.view.all 不放开「能更新哪些」
  const unlimited = v.has('uploads.review') || v.incomeScope === 'all'
  const visible = visibleComponentIds(unlimited ? 'all' : v.incomeScope, v.memberId, TODAY)
  const open = new Map(all().flatMap((r) => (r.listing_id !== null && r.ended_at === null ? [[r.listing_id, r] as const] : [])))
  return {
    accounts: ACCOUNTS.filter((a) => a.is_active).map((a) => ({ id: a.id, label: a.label })),
    listings: COMPONENTS.filter((c) => visible.has(c.id)).flatMap((c) =>
      // 从网易作品列表里消失了的不列
      c.platforms.filter((p) => p.missing_since === null).map((p) => ({
        id: listingId(c.id, p.platform),
        account_id: c.account_id,
        platform: p.platform,
        component_id: c.id,
        component_name: c.name,
        item_id: p.item_id,
        status: p.status,
        has_open_submission: open.has(listingId(c.id, p.platform)),
        // 那份的编号只给看得到它的人
        open_submission_id: ((o) => (o && sees(v, o) ? o.id : null))(open.get(listingId(c.id, p.platform))),
      })),
    ),
  }
}

/** 发往网易停下来等人的一份提交（同 submissions.Stops）：已批准、传完待确认、发送失败、结果不明、等确认排队；另有已传到网易的。 */
export type SampleSendStop = {
  id: number
  kind: 'new' | 'update'
  state: SubmissionState
  /** 传完文件、停在待确认。 */
  awaiting: boolean
  account_id: number
  account_label: string
  platform: Platform
  listing_id: number | null
  component_id: number | null
  component_name: string
  title: string
  /** 进入这个状态的时刻：已批准是批准的时刻，别的是发送最近一次变动。 */
  at: UnixSeconds
  error_code: string
  /** 网易明确拒绝时网易指出的字段名。 */
  fields: string[]
  receipts_valid_until: UnixSeconds | null
  created_by: number | null
  reviewed_by: number | null
  /** 已传到网易：资料要求挂到主包而这一版没随发送写出。 */
  dlc_not_sent: boolean
}

export function sampleSendStops(): SampleSendStop[] {
  const env = sendEnv()
  return all()
    .filter((r) => ['approved', 'sending', 'failed', 'unknown', 'confirm_queue', 'sent'].includes(r.state))
    .filter((r) => r.state !== 'sending' || r.send?.phase === 'awaiting_commit')
    .map((r) => {
      const lid = r.listing_id ?? r.send?.listing_id ?? null
      const l = lid === null ? null : listingById(lid)
      const errors = r.send?.netease_errors
      const rejectedFields = r.state === 'failed' && r.send?.error_code === 'netease_rejected' && errors && typeof errors === 'object' ? Object.keys(errors) : []
      return {
        id: r.id,
        kind: r.kind,
        state: r.state,
        awaiting: r.state === 'sending',
        account_id: r.account_id,
        account_label: accountLabel(r.account_id),
        platform: r.platform,
        listing_id: lid,
        component_id: l?.component.id ?? null,
        component_name: l?.component.name ?? '',
        title: typeof r.form.item_name === 'string' ? r.form.item_name : '',
        at: r.state === 'approved' ? (r.reviewed_at ?? r.updated_at) : r.state === 'sent' ? (r.send?.finished_at ?? r.ended_at ?? r.updated_at) : (r.send?.updated_at ?? r.updated_at),
        error_code: r.send?.error_code ?? '',
        fields: rejectedFields,
        receipts_valid_until: sendViewOf(r, env)?.receipts_valid_until ?? null,
        created_by: r.created_by,
        reviewed_by: r.reviewed_by,
        dlc_not_sent: r.state === 'sent' && dlcRequested(r),
      }
    })
}

/** 总览的两种待处理：有审批权的看待审批的份数；提交人看自己被退回的份数。 */
export function submissionTodos(v: SubmissionViewer): Todo[] {
  const out: Todo[] = []
  if (v.has('uploads.review')) {
    const count = all().filter((r) => r.state === 'pending').length
    if (count > 0) out.push({ kind: 'submissions_pending', count })
  }
  if (v.has('uploads.submit')) {
    const count = all().filter((r) => r.state === 'returned' && r.created_by === v.id).length
    if (count > 0) out.push({ kind: 'submissions_returned', count })
  }
  return out
}

// ───────────────────────── 写 ─────────────────────────

export function createSubmission(v: SubmissionViewer, input: SubmissionCreate): SubmissionDetail {
  if (!v.has('uploads.submit')) reject(403, 'forbidden', '没有权限执行此操作')
  if (input.kind !== 'new' && input.kind !== 'update') reject(400, 'invalid_input', '种类只能是 new 或 update')
  if (input.platform !== 'pe' && input.platform !== 'pc') reject(400, 'invalid_input', '平台只能是 pe 或 pc')
  const account = ACCOUNTS.find((a) => a.id === input.account_id)
  if (!account) reject(404, 'not_found', '网易账号不存在')
  if (!account?.is_active) reject(409, 'account_inactive', '这个网易账号已停用')
  // 按人的上限：草稿、待审批、已退回的提交每人最多 10 份（同 limits.go 的 MaxOpenSubmissionsPerUser；已批准的不算）
  const opened = personal(v).length
  if (opened >= LIMITS.openPerUser) {
    reject(409, 'quota_exceeded', `草稿、待审批、已退回的提交已有 ${opened} 份（每人最多 ${LIMITS.openPerUser} 份），先撤销用不着的`)
  }
  // 新建手机版作品默认 add-ons（同 createSubmission）
  let form: SubmissionForm = input.kind === 'new' && input.platform === 'pe' ? { pri_type: 2 } : {}
  let listing: number | null = null
  if (input.kind === 'new' && input.listing_id !== undefined) reject(400, 'bad_listing', '新建作品不选上架项')
  if (input.kind === 'update') {
    if (input.listing_id === undefined) reject(400, 'bad_listing', '更新要选上架项')
    const option = submissionOptions(v).listings.find((l) => l.id === input.listing_id)
    const found = input.listing_id === undefined ? null : listingById(input.listing_id)
    // 看得到、但已经从网易作品列表里消失了：400 bad_listing；看不到的和不存在的一样 404
    if (!option && found && found.platform.missing_since !== null) reject(400, 'bad_listing', '这个上架项已经从网易作品列表里消失')
    if (!option) reject(404, 'not_found', '上架项不存在')
    if (option && (option.account_id !== input.account_id || option.platform !== input.platform)) reject(400, 'bad_listing', '上架项不属于这个账号和平台')
    // 同服务端：错误体里不带已有那份的编号
    if (option?.has_open_submission) reject(409, 'submission_open', '这个上架项已有一份没结束的提交')
    listing = input.listing_id ?? null
    // 更新：先填上组件名，后台读到网易上的现状之后预填没动过的键
    form = { item_name: option?.component_name ?? '' }
  }
  const now = sampleNow()
  const SHAPES: Readonly<Record<number, () => SampleBaseShape>> = { 1: gearBase, 3: travelBase, 4: mineBase, 6: coreBase, 7: pixelBase, 11: starBase }
  const shapeOf = (componentId: number | undefined) => {
    const make = componentId === undefined ? undefined : SHAPES[componentId]
    return make ? make() : { ...coreBase(), form: { ...coreBase().form, item_name: form.item_name ?? '' } }
  }
  const r: SubmissionRecord = {
    id: nextSubmissionId++,
    kind: input.kind,
    state: 'draft',
    account_id: input.account_id,
    platform: input.platform,
    listing_id: listing,
    form,
    initialForm: canonical(form),
    revision: 1,
    created_by: v.id,
    created_at: now,
    updated_at: now,
    submitted_at: null,
    reviewed_by: null,
    reviewed_at: null,
    review_note: '',
    ended_at: null,
    files_purged_at: null,
    review_decision: null,
    send: null,
    // 更新：网易上的现状在读（几秒后读到；账号 3 的读失败，要重读）
    base:
      input.kind === 'update'
        ? {
            status: 'pending',
            shape: input.account_id === 3 ? null : shapeOf(listing === null ? undefined : listingById(listing)?.component.id),
            snapshot: null,
            fetchedAt: null,
            requestedAt: now,
            readyAt: now + 4,
            error: null,
            errorAt: null,
            seed: { ...form },
            prefilled: false,
          }
        : null,
    files: [],
  }
  all().push(r)
  return detailOf(v, r)
}

function checkRevision(r: SubmissionRecord, revision: number) {
  if (revision !== r.revision) reject(409, 'revision_conflict', '提交已被修改，请刷新后再试')
}

const CONTROL = /[\p{Cc}]/u

/** 详情里的插图只留这份提交现有的。 */
function keepImages(nodes: RichNode[], allowed: ReadonlySet<number>): RichNode[] {
  return nodes.flatMap((n): RichNode[] => {
    if (n.type === 'img') return allowed.has(n.fileId) ? [n] : []
    if (n.type === 'el') return [{ ...n, children: keepImages(n.children, allowed) }]
    return [n]
  })
}

export function patchSubmission(v: SubmissionViewer, id: number, revision: number, patch: Record<string, unknown>): SubmissionDetail {
  const r = find(v, id)
  if (!canOf(v, r).edit) reject(409, 'bad_state', `提交现在是「${stateLabel(r.state)}」，不能修改`)
  checkRevision(r, revision)
  const next: SubmissionForm = { ...r.form }
  for (const [key, value] of Object.entries(patch)) {
    if (value === null) delete next[key]
    else next[key] = value
  }
  const text = (key: string, label: string) => {
    const value = next[key]
    if (value !== undefined && typeof value !== 'string') reject(400, 'bad_form', `${label}要是文字`)
    return typeof value === 'string' ? value : null
  }
  const name = text('item_name', '作品名')
  if (name !== null) {
    const trimmed = name.trim()
    if (CONTROL.test(trimmed)) reject(400, 'bad_item_name', '作品名里不能有控制字符')
    if (Array.from(trimmed).length > 60) reject(400, 'bad_item_name', '作品名不能超过 60 个字')
    next.item_name = trimmed
  }
  const images = new Set(r.files.filter((f) => f.role === 'detail_image').map((f) => f.id))
  // 网易现状正文（手机版详情、电脑版介绍）里原有的网易图片地址也认（逐字相同；同 sanitize.go）
  const baseTexts = [r.base?.snapshot?.form.info, r.base?.snapshot?.form.pc_info].filter((t): t is string => typeof t === 'string')
  const external = new Set(baseTexts.flatMap((t) => imageSources(t).filter((u) => u.startsWith('https://x19.fp.ps.netease.com/'))))
  const info = text('info', '详情')
  if (info !== null) {
    const html = serializeRich(keepImages(parseRich(info, { external }), images))
    if (Array.from(html).length > 20000) reject(400, 'bad_info', '详情不能超过 20000 个字（过滤后的 HTML）')
    next.info = html
  }
  // 同步生成电脑版那一组：只对手机版 add-ons 查（别的提交里按不认识的原样留着）
  if (supportedOf({ ...r, form: next })) {
    checkPcKeys(next, images, external)
    checkDlcKeys(next)
  }
  const summary = text('update_summary', '更新纪要')
  if (summary !== null) {
    if (/\s/u.test(summary)) reject(400, 'bad_update_summary', '更新纪要不能有空白字符（空格、换行、制表符）')
    if (Array.from(summary).length > 200) reject(400, 'bad_update_summary', '更新纪要不能超过 200 个字')
  }
  const note = text('review_note', '审核备注')
  if (note !== null && Array.from(note).length > 500) reject(400, 'bad_review_note', '审核备注不能超过 500 个字')
  checkOptionKeys(r, next)
  r.form = next
  touch(r)
  return detailOf(v, r)
}

/** 电脑版那一组的形状（同 pc.go 的 normalizePCKey；pc_info 同 info 过滤），不对 400 bad_<键名>。 */
function checkPcKeys(next: SubmissionForm, images: ReadonlySet<number>, external: ReadonlySet<string>) {
  if (next.sync_pc !== undefined && typeof next.sync_pc !== 'boolean') bad('sync_pc', '同步生成电脑版要是真假值')
  if (next.pc_item_name !== undefined) {
    if (typeof next.pc_item_name !== 'string') bad('pc_item_name', '电脑版名称要是文字')
    const name = String(next.pc_item_name).trim()
    if (CONTROL.test(name) || Array.from(name).length > 60) bad('pc_item_name', '电脑版名称不能有控制字符，不能超过 60 个字')
    next.pc_item_name = name
  }
  if (next.pc_sub_type !== undefined && !isInt(next.pc_sub_type, 0, 999_999)) bad('pc_sub_type', '电脑版次类别要是整数（0–999999）')
  if (next.pc_tags !== undefined) {
    const list: unknown = next.pc_tags
    if (!Array.isArray(list) || list.length > 16 || !list.every((x) => isInt(x, 0, 999_999))) bad('pc_tags', '电脑版标签要是整数数组，最多 16 个')
  }
  if (next.pc_brief !== undefined) {
    if (typeof next.pc_brief !== 'string') bad('pc_brief', '电脑版简介要是文字')
    const brief = String(next.pc_brief)
    if (CONTROL.test(brief.replaceAll('\n', '')) || Array.from(brief).length > 200) bad('pc_brief', '电脑版简介不能超过 200 个字，除了换行不能有控制字符')
  }
  if (next.pc_info !== undefined) {
    if (typeof next.pc_info !== 'string') bad('pc_info', '电脑版介绍要是文字')
    const html = serializeRich(keepImages(parseRich(String(next.pc_info), { external }), images))
    if (Array.from(html).length > 20000) bad('pc_info', '电脑版介绍不能超过 20000 个字（过滤后的 HTML）')
    next.pc_info = html
  }
}

const isInt = (v: unknown, lo: number, hi: number) => typeof v === 'number' && Number.isInteger(v) && v >= lo && v <= hi
const isWord = (v: unknown, max: number) => typeof v === 'string' && v !== '' && Array.from(v).length <= max && !/[\s\p{Cc}]/u.test(v)
const bad = (key: string, msg: string): never => reject(400, `bad_${key}`, msg)

/** 新键只查类型和形状（同 form.go 的 normalizeKey），不对 400 bad_<键名>；模组标签的 source 由服务端定。 */
function checkOptionKeys(r: SubmissionRecord, next: SubmissionForm) {
  const LABEL: Readonly<Record<string, string>> = {
    pri_type: '主类别',
    sub_type: '次类别',
    mod_second_type: '模组类别',
    mod_version: 'modAPI 版本',
    label_type_list: '推荐标签',
    tags: '模组标签',
    price_type: '定价方式',
    price: '价格',
    price_rank: '定价档位',
    is_original: '是否原创',
  }
  if (next.discount !== undefined) {
    // 同 normalizeDiscount：数组、最多 10 段，每段只认这四个键，vip_discount 没带时等于 discount；存成排好的
    const list: unknown = next.discount
    if (!Array.isArray(list) || list.length > MAX_DISCOUNT_SEGMENTS) bad('discount', `折扣要是 [{begin_at, end_at, discount, vip_discount}] 的数组，最多 ${MAX_DISCOUNT_SEGMENTS} 段`)
    const segs = (list as unknown[]).map((d) => {
      const o = d && typeof d === 'object' && !Array.isArray(d) ? (d as Record<string, unknown>) : null
      const keysOk = o !== null && Object.keys(o).every((k) => ['begin_at', 'end_at', 'discount', 'vip_discount'].includes(k))
      const vip = o?.vip_discount ?? null
      if (!o || !keysOk || !isInt(o.begin_at, 0, 2 ** 34) || !isInt(o.end_at, 0, 2 ** 34) || !isInt(o.discount, 0, 100) || (vip !== null && !isInt(vip, 0, 100))) {
        bad('discount', '折扣的每一段要是 {begin_at, end_at, discount, vip_discount}：起止是 Unix 秒（0–17179869184），折扣是 0–100 的整数')
      }
      const seg = o as Seg
      return { begin_at: seg.begin_at, end_at: seg.end_at, discount: seg.discount, vip_discount: vip === null ? seg.discount : (vip as number) }
    })
    next.discount = segs.toSorted((a, b) => a.begin_at - b.begin_at || a.end_at - b.end_at || a.discount - b.discount || a.vip_discount - b.vip_discount)
  }
  for (const key of ['pri_type', 'sub_type', 'mod_second_type'] as const) {
    if (next[key] !== undefined && !isInt(next[key], 0, 999_999)) bad(key, `${LABEL[key]}要是整数（0–999999）`)
  }
  if (next.mod_version !== undefined && !isWord(next.mod_version, 32)) bad('mod_version', 'modAPI 版本要是 1–32 个字，不能有空白')
  if (next.price_type !== undefined && !isWord(next.price_type, 32)) bad('price_type', '定价方式要是 1–32 个字，不能有空白')
  if (next.price !== undefined && !isInt(next.price, 0, 2 ** 30)) bad('price', '价格要是整数（0–1073741824）')
  if (next.price_rank !== undefined && !isInt(next.price_rank, -1000, 1000)) bad('price_rank', '定价档位要是整数（-1000–1000）')
  if (next.is_original !== undefined && typeof next.is_original !== 'boolean') bad('is_original', '是否原创要是真假值')
  if (next.label_type_list !== undefined) {
    const list: unknown = next.label_type_list
    if (!Array.isArray(list) || list.length > 16 || !list.every((x) => isInt(x, 0, 999_999))) bad('label_type_list', '推荐标签要是整数数组，最多 16 个')
  }
  if (next.tags !== undefined) {
    const list: unknown = next.tags
    if (!Array.isArray(list) || list.length > 20) bad('tags', '模组标签要是 [{name, source}] 的数组，最多 20 个')
    const arr = list as unknown[]
    const baseTags = new Map((r.base?.snapshot?.form.tags ?? []).map((t) => [t.name, t.source ?? 0]))
    const table = new Set(optionsOf(r).tags)
    next.tags = arr.map((t) => {
      const name = t && typeof t === 'object' ? (t as { name?: unknown }).name : undefined
      if (!isWord(name, 20)) bad('tags', '模组标签要是 1–20 个字，不能有空白和控制字符')
      const n = String(name)
      return { name: n, source: baseTags.get(n) ?? (table.has(n) ? 1 : 0) }
    })
  }
}

function stateLabel(state: SubmissionState): string {
  const LABEL: Record<string, string> = { draft: '草稿', pending: '待审批', returned: '已退回', approved: '已批准', cancelled: '已撤销' }
  return LABEL[state] ?? state
}

export function actOnSubmission(v: SubmissionViewer, id: number, action: SubmissionAction, revision: number, note: string): SubmissionDetail {
  const r = find(v, id)
  const can = canOf(v, r)
  const allowed = action === 'return' ? can.return : can[action]
  if (!allowed) {
    if (action === 'approve' && r.created_by === v.id && r.state === 'pending') reject(403, 'self_approval', '不能批准自己的提交')
    reject(409, 'bad_state', `提交现在是「${stateLabel(r.state)}」，不能这样操作`)
  }
  checkRevision(r, revision)
  const trimmed = note.trim()
  if (Array.from(trimmed).length > 1000) reject(400, 'bad_note', '意见不能超过 1000 个字')
  const now = sampleNow()
  switch (action) {
    case 'submit': {
      const blockers = blockersOf(r)
      if (blockers.length > 0) {
        // 同 errIncompleteSubmission：必填的宣传图点名缺哪几个图位（编号加名字），和图位不符的逐张写出来
        const missing = missingRequiredSlots(r).map((sl) => `${sl.id} ${sl.title}`.trim())
        const mismatched = mismatchedImages(r)
        const details = new Map(formProblems(r).map((p) => [p.code, p.detail]))
        const labels = blockers.map((b) => {
          const label = BLOCKER_LABEL[b] ?? b
          if (b === 'required_images' && missing.length > 0) return `${label}（${missing.join('、')}）`
          if (b === 'image_slots' && mismatched.length > 0) return `${label}（${mismatched.join('；')}）`
          const detail = details.get(b)
          return detail ? `${label}（${detail}）` : label
        })
        reject(409, 'submission_incomplete', `还差：${labels.join('、')}`)
      }
      r.state = 'pending'
      r.submitted_at = now
      break
    }
    case 'withdraw':
      r.state = 'draft'
      break
    case 'approve':
      r.state = 'approved'
      r.review_decision = 'approved'
      r.reviewed_by = v.id
      r.reviewed_at = now
      r.review_note = trimmed
      break
    case 'return':
      if (!trimmed) reject(400, 'note_required', '退回要写意见')
      r.state = 'returned'
      r.review_decision = 'returned'
      r.reviewed_by = v.id
      r.reviewed_at = now
      r.review_note = trimmed
      break
    case 'cancel':
      if (can.cancel_needs_note && !trimmed) reject(400, 'note_required', '撤销已批准的提交要写原因')
      if (r.created_by !== v.id) {
        r.review_decision = 'cancelled'
        r.reviewed_by = v.id
        r.reviewed_at = now
        r.review_note = trimmed
      }
      // 提交人撤销自己的（草稿、待审批、已退回）：文件当场清掉（行留着，取文件 410）；审批人撤销的满 14 天后清，示例里不清
      if (!can.cancel_needs_note) {
        for (const f of r.files) {
          f.purged_at = now
          f.blob = null
          forgetObjectUrl(f.id)
        }
        r.files_purged_at = now
      }
      r.state = 'cancelled'
      r.ended_at = now
      break
  }
  // 批准、退回、撤销时作废这份提交上进行中的上传会话（同服务端）
  if (action === 'approve' || action === 'return' || action === 'cancel') {
    for (const [key, s] of sessionMap()) if (s.submissionId === r.id) sessionMap().delete(key)
  }
  touch(r)
  return detailOf(v, r)
}

// ───────────────────────── 发往网易（同 internal/submissions 的 send.go）─────────────────────────

/** 假服务端给发送用的环境。 */
function sendEnv(): SendEnv {
  return {
    now: sampleNow,
    reject,
    itemIdOf: (s) => (s.listing_id === null ? '' : (listingById(s.listing_id)?.platform.item_id ?? '')),
    accountActive: (id) => ACCOUNTS.find((a) => a.id === id)?.is_active ?? false,
    slotsReady: (id) => slotSetFor(id, 'pe').status === 'ready',
    slotVersion: (id, slot) => slotsFor(id, 'pe').find((x) => x.id === slot)?.version ?? 0,
    latestOf: (s) => all().find((r) => r.id === s.id)?.latest ?? null,
    touch: (s) => {
      const r = all().find((x) => x.id === s.id)
      if (r) touch(r)
    },
    tagLimit: (id) => optionsOfAccount(id).tag_limit,
    samePackage: (s) => samePackageOf(s.id),
    userName: (id) => (id === null ? null : (USERS[id] ?? null)),
    uncertain: {
      ref: uncertainRefOf,
      found: uncertainFoundOf,
      submissionState: (id) => all().find((x) => x.id === id)?.state ?? '',
      resolve: (id, itemId, by) => resolveUncertainMatched(id, itemId, by, sampleNow()),
    },
  }
}

/** 同一个网易账号里已经传到网易的新建提交、资源包文件的 SHA-256 和这一份一样的（同 samePackageCreated）。 */
function samePackageOf(id: number): { other: number; item: string } | null {
  const r = all().find((x) => x.id === id)
  if (!r || r.kind !== 'new') return null
  const mine = new Set(r.files.filter((f) => f.role === 'package' && f.purged_at === null).map((f) => f.sha256))
  const hit = all()
    .filter((x) => x.id !== id && x.account_id === r.account_id && x.kind === 'new' && x.state === 'sent')
    .toSorted((a, b) => b.id - a.id)
    .find((x) => x.files.some((f) => f.role === 'package' && mine.has(f.sha256)))
  return hit ? { other: hit.id, item: hit.send?.item_id ?? '' } : null
}

/** 一个账号的表单选项里的模组标签上限（示例：配置读到了的是 3，没读到也按 3）。 */
function optionsOfAccount(_accountId: number): { tag_limit: number } {
  return { tag_limit: 3 }
}

export type SendAction = 'send' | 'commit' | 'cancel' | 'check' | 'resolve' | 'confirm-queue'

const SEND_CAN: Record<SendAction, 'send' | 'send_commit' | 'send_cancel' | 'send_check' | 'send_resolve' | 'send_confirm_queue'> = {
  send: 'send',
  commit: 'send_commit',
  cancel: 'send_cancel',
  check: 'send_check',
  resolve: 'send_resolve',
  'confirm-queue': 'send_confirm_queue',
}

/** GET …/send/preview（同 Preview）：已批准之后的各状态。 */
export function submissionSendPreview(v: SubmissionViewer, id: number): SendPreview {
  const r = find(v, id)
  if (!v.has('works.operate')) reject(403, 'forbidden', '没有权限执行此操作')
  if (!['approved', 'sending', 'sent', 'failed', 'unknown', 'confirm_queue'].includes(r.state)) reject(409, 'bad_state', `提交现在是「${stateLabel(r.state)}」，没有发送预览`)
  return previewOf(r, sendEnv())
}

/**
 * 先回答不用确认身份就能判定的拒绝（同 CheckSendAction）：没权限 403、看不到 404、revision 对不上 409、状态不对 409；发送还要过
 * 发送前检查（409 send_blocked）；定结论另有 checkResolveInput。都过了才要身份确认。
 */
export function checkSendAction(v: SubmissionViewer, id: number, revision: number, action: SendAction, input?: SendResolveInput, confirmedSamePackage = false): void {
  const r = find(v, id)
  if (!v.has('works.operate')) reject(403, 'forbidden', '没有权限执行此操作')
  if (action === 'confirm-queue' && r.state === 'confirm_queue') {
    checkRevision(r, revision)
    reject(409, 'queue_confirm_unverified', '确认排队这一版不提供：核对后定结论，或者取消')
  }
  const can = sendCanOf(r, true, sendEnv())
  if (!can[SEND_CAN[action]]) {
    if (action === 'resolve' && (r.state === 'unknown' || r.state === 'confirm_queue')) {
      checkRevision(r, revision)
      reject(409, 'check_required', '先核对，再定结论')
    }
    reject(409, 'bad_state', `提交现在是「${stateLabel(r.state)}」，不能这样操作`)
  }
  checkRevision(r, revision)
  if (action === 'send') {
    // 发送前检查（409 send_blocked，reasons 是代号）先于「这个网易账号已经有一份在发」
    const c = dropConfirmed(sendChecks(r, sendEnv()), confirmedSamePackage)
    if (c.blockers.length > 0) reject(409, 'send_blocked', `不能发：${c.blockers.map((b) => c.details[b]).join('；')}`, { reasons: c.blockers })
    const busy = all().find((x) => x.id !== r.id && x.account_id === r.account_id && x.state === 'sending')
    if (busy) reject(409, 'send_busy', '这个网易账号已经有一份提交在发，等它结束再发')
  }
  if (action === 'resolve' && input) checkResolveInput(r, sendEnv(), input)
  // 确认写作品之前看回执的年龄：最早的一份超过 2 小时 409 receipts_stale（状态收成发送失败、回执作废）
  if (action === 'commit') checkReceiptsFresh(r, sendEnv())
}

/** 发送的几个动作（调用方先跑过 checkSendAction、要身份确认的先确认过）。 */
export function submissionSendAction(
  v: SubmissionViewer,
  id: number,
  revision: number,
  action: SendAction,
  input: { pause?: boolean; resolve?: SendResolveInput; confirmedSamePackage?: boolean } = {},
): SubmissionDetail {
  checkSendAction(v, id, revision, action, input.resolve, input.confirmedSamePackage)
  const r = find(v, id)
  const env = sendEnv()
  switch (action) {
    case 'send':
      sampleStartSend(r, env, v.id, input.pause ?? true, input.confirmedSamePackage === true)
      break
    case 'commit':
      sampleCommitSend(r, env)
      break
    case 'cancel':
      sampleCancelSend(r, env)
      break
    case 'check':
      sampleCheckSend(r, env)
      break
    case 'resolve':
      if (input.resolve) sampleResolveSend(r, env, input.resolve, v.id)
      break
    case 'confirm-queue':
      break
  }
  return detailOf(v, r)
}

/**
 * 作品操作（fixtures/works.ts）要看的提交：哪些在发（账号在写）、哪些在发 / 结果不明 / 等确认排队（这件作品有提交没了结）。
 * listing_id 是提交自己的，或者发出去之后挂上的。
 */
export function sampleSubmissionLocks(): { id: number; account_id: number; listing_id: number | null; state: SubmissionState; dlc_master: string; dlc_not_sent: boolean; created_at: UnixSeconds }[] {
  return all().map((r) => ({
    id: r.id,
    created_at: r.created_at,
    account_id: r.account_id,
    listing_id: r.listing_id ?? r.send?.listing_id ?? null,
    state: r.state,
    dlc_master: typeof r.form.dlc_master === 'string' ? r.form.dlc_master : '',
    dlc_not_sent: r.state === 'sent' && dlcRequested(r),
  }))
}

/** 示例里一件新建成功的作品的编号（测试用）。 */
export function sampleSentItemId(id: number): string {
  return sampleItemId(id)
}

// ───────────────────────── 删除（同 internal/submissions/delete.go）─────────────────────────

/** 批量删除一次最多删几份：服务端是 500，示例里取 2，好演示 remaining 不为 0 时接着删、进度在走。 */
const SAMPLE_BATCH_DELETE = 2

function forget(r: SubmissionRecord) {
  for (const f of r.files) forgetObjectUrl(f.id)
  for (const [key, s] of sessionMap()) if (s.submissionId === r.id) sessionMap().delete(key)
  records = all().filter((x) => x.id !== r.id)
}

/** DELETE /api/submissions/{id}：看不到的 404；没有删的权 403；不是已撤销的 409 not_cancelled。 */
export function deleteSubmission(v: SubmissionViewer, id: number): { ok: true } {
  const r = find(v, id)
  if (!v.has('uploads.review') && !(v.has('uploads.submit') && r.created_by === v.id)) reject(403, 'forbidden', '没有权限执行此操作')
  if (r.state === 'approved') reject(409, 'not_cancelled', '已批准的提交不能删除')
  if (r.state !== 'cancelled') reject(409, 'not_cancelled', `只有已撤销的提交能删除，现在是「${stateLabel(r.state)}」，先撤销`)
  forget(r)
  return { ok: true }
}

/** POST /api/submissions/delete-cancelled?mine=：mine 为假且有审批权时删全部人的，否则只删自己建的；按编号从小到大，一次最多 SAMPLE_BATCH_DELETE 份。 */
export function deleteCancelled(v: SubmissionViewer, mine: boolean): { deleted: number; ids: number[]; remaining: number } {
  if (!v.has('uploads.submit') && !v.has('uploads.review')) reject(403, 'forbidden', '没有权限执行此操作')
  const everyone = !mine && v.has('uploads.review')
  const pick = () => all().filter((r) => r.state === 'cancelled' && (everyone || r.created_by === v.id))
  const batch = pick()
    .toSorted(byId)
    .slice(0, SAMPLE_BATCH_DELETE)
  for (const r of batch) forget(r)
  return { deleted: batch.length, ids: batch.map((r) => r.id), remaining: pick().length }
}

/**
 * 删账号时（submissions.CloseForDeletedUserTx 加上外键的 SET NULL）：他建的没结束的（草稿、待审批、已退回）撤销、文件清掉；
 * 他建的、他审批的提交上的编号置空（界面显示已删除的账号）。返回撤销了几份。
 */
export function closeForDeletedUser(userId: number): number {
  const now = sampleNow()
  let cancelled = 0
  for (const r of all()) {
    if (r.created_by === userId && PERSONAL.includes(r.state)) {
      r.state = 'cancelled'
      r.ended_at = now
      for (const f of r.files) {
        f.purged_at = now
        f.blob = null
        forgetObjectUrl(f.id)
      }
      r.files_purged_at = now
      for (const [key, s] of sessionMap()) if (s.submissionId === r.id) sessionMap().delete(key)
      touch(r)
      cancelled++
    }
    if (r.created_by === userId) r.created_by = null
    if (r.reviewed_by === userId) r.reviewed_by = null
  }
  return cancelled
}

export function deleteSubmissionFile(v: SubmissionViewer, id: number, fileId: number): { revision: number } {
  const r = find(v, id)
  if (!canOf(v, r).edit) reject(409, 'bad_state', `提交现在是「${stateLabel(r.state)}」，不能删文件`)
  const target = r.files.find((f) => f.id === fileId)
  if (!target) reject(404, 'not_found', '文件不存在')
  r.files = r.files.filter((f) => f.id !== fileId)
  if (target?.role === 'detail_image') {
    // 删详情插图时详情和电脑版介绍里的引用一起去掉
    const remaining = new Set(r.files.filter((f) => f.role === 'detail_image').map((f) => f.id))
    const strip = (key: 'info' | 'pc_info') => serializeRich(keepImages(parseRich(formText(r.form, key)), remaining))
    r.form = { ...r.form, info: strip('info'), ...(typeof r.form.pc_info === 'string' ? { pc_info: strip('pc_info') } : {}) }
  }
  touch(r)
  return { revision: r.revision }
}

// ───────────────────────── 分片上传 ─────────────────────────

type Session = { id: string; submissionId: number; role: FileRole; slot: number | null; name: string; size: number; chunks: Blob[]; received: number; userId: number; expiresAt: UnixSeconds }

let sessions: Map<string, Session> | null = null
const sessionMap = () => (sessions ??= new Map())
let offline = false

/** 示例开关：断网（传分片、问进度都连不上）。 */
export function setSampleUploadOffline(value: boolean): void {
  offline = value
}

export function sampleUploadOffline(): boolean {
  return offline
}

/**
 * 示例开关：慢线路（像在境外、丢包的线路，约 24 KiB/s）。假平台照真的最低速率规则判：每 10 秒要收满 320 KiB，一片小于
 * 320 KiB 时 10 秒内收完这一片；不够就过 10 秒断开（400 upload_interrupted）、这一片不收。
 */
let slowLink = false
export const SLOW_LINK_SPEED = 24 * 1024
export const SLOW_WINDOW = { bytes: 320 * 1024, seconds: 10 } as const

export function setSampleSlowLink(value: boolean): void {
  slowLink = value
}

export function sampleSlowLink(): boolean {
  return slowLink
}

export function createUpload(v: SubmissionViewer, submissionId: number, body: { role: FileRole; slot?: number; name: string; size: number }) {
  const r = find(v, submissionId)
  if (!canOf(v, r).edit) reject(409, 'bad_state', `提交现在是「${stateLabel(r.state)}」，不能传文件`)
  const limit = LIMITS.files[body.role]
  if (limit === undefined) reject(400, 'bad_role', '用途不对')
  const slotted = body.role === 'image' || body.role === 'pc_image'
  const slot = slotted ? (body.slot ?? null) : null
  if (slotted !== (body.slot !== undefined && body.slot !== null)) reject(400, 'bad_slot', '宣传图、电脑版宣传图要带图位编号（0–99999），别的用途不带')
  if (body.role === 'pc_image') {
    // 同 checkPCSlot：只有手机版 add-ons 能传；电脑版一侧没读到 409 pc_config；不在电脑版图位里 400 bad_slot
    const pc = pcFor(r)
    if (!pc) reject(400, 'bad_role', '只有手机版 add-ons 的提交能传电脑版宣传图')
    if (pc?.status !== 'ready') reject(409, 'pc_config', '电脑版的图位配置还没读到')
    if (pc && !pc.slots.some((s) => s.id === slot)) reject(400, 'bad_slot', `电脑版没有图位 ${slot}（${pc.slots.map((s) => s.id).join('、')}）`)
  }
  if (body.role === 'image') {
    // 图位配置读到了时，图位要在这个账号、平台的图位里；没读到时不查（同 checkSlot）
    const set = slotSetFor(r.account_id, r.platform)
    if (set.status === 'ready' && !set.slots.some((sl) => sl.id === slot)) {
      const available = set.slots.length === 0 ? '没有图位' : `有的图位：${set.slots.map((sl) => `${sl.id}（${sl.title}）`).join('、')}`
      reject(400, 'bad_slot', `这个账号的${r.platform === 'pe' ? '手机版' : '电脑版'}没有图位 ${slot}（${available}）`)
    }
  }
  if (!body.name || Array.from(body.name).length > 200) reject(400, 'bad_name', '文件名不对')
  const ext = body.name.slice(body.name.lastIndexOf('.') + 1).toLowerCase()
  if (!EXTENSIONS[body.role].includes(ext)) reject(400, 'bad_file_type', `${roleName(body.role)}只收 ${EXTENSIONS[body.role].join('、')}`)
  if (!Number.isSafeInteger(body.size) || body.size <= 0) reject(400, 'bad_size', '文件大小不对')
  if (body.size > limit) reject(413, 'file_too_large', `${roleName(body.role)}不能超过 ${limit / MB} MB`)
  const replacing = body.role === 'detail_image' ? 0 : (r.files.find((f) => f.role === body.role && f.slot === slot)?.size ?? 0)
  if (usedBytes(r) - replacing + body.size > LIMITS.submission) reject(409, 'submission_too_large', `一份提交合计不能超过 ${LIMITS.submission / MB} MB`)
  if (body.role === 'detail_image' && r.files.filter((f) => f.role === 'detail_image').length >= LIMITS.detailImages) {
    reject(409, 'too_many_files', `详情插图最多 ${LIMITS.detailImages} 个`)
  }
  if (body.role === 'image' && !r.files.some((f) => f.role === 'image' && f.slot === slot) && r.files.filter((f) => f.role === 'image').length >= LIMITS.imagesPerSubmission) {
    reject(409, 'too_many_files', `一份提交的宣传图最多 ${LIMITS.imagesPerSubmission} 张`)
  }
  // 按人的上限：进行中的上传会话、文件和会话合计，只算草稿、待审批、已退回的提交（同 upload.go 的 errQuota）
  const counted = personal(v)
  const mine = [...sessionMap().values()].filter((x) => x.userId === v.id && counted.some((c) => c.id === x.submissionId))
  if (mine.length >= LIMITS.sessionsPerUser) reject(409, 'quota_exceeded', `进行中的上传已有 ${mine.length} 个（每人最多 ${LIMITS.sessionsPerUser} 个）`)
  const usedByMe = counted.reduce((sum, x) => sum + usedBytes(x), 0) + mine.reduce((sum, x) => sum + x.size, 0)
  if (usedByMe + body.size > LIMITS.bytesPerUser) {
    reject(
      409,
      'quota_exceeded',
      `草稿、待审批、已退回的提交里的文件和进行中的上传合计 ${(usedByMe / MB).toFixed(1)} MiB，再加这个 ${(body.size / MB).toFixed(1)} MiB 超过每人上限 1 GiB`,
    )
  }
  const id = crypto.randomUUID().replaceAll('-', '')
  const now = sampleNow()
  const session: Session = { id, submissionId, role: body.role, slot, name: body.name, size: body.size, chunks: [], received: 0, userId: v.id, expiresAt: now + 86_400 }
  sessionMap().set(id, session)
  return sessionView(session)
}

/** 会话的回答（同 api 的 uploadView）。 */
function sessionView(s: Session) {
  return {
    upload_id: s.id,
    submission_id: s.submissionId,
    role: s.role,
    slot: s.slot,
    name: s.name,
    size: s.size,
    received: s.received,
    expires_at: s.expiresAt,
    chunk_size: LIMITS.chunk,
    max_chunk_size: LIMITS.maxChunk,
  }
}

function sessionOf(v: SubmissionViewer, id: string): Session {
  const s = sessionMap().get(id)
  if (!s || s.userId !== v.id) return reject(404, 'not_found', '上传会话不存在')
  return s
}

export function uploadStatus(v: SubmissionViewer, id: string) {
  return sessionView(sessionOf(v, id))
}

/** 收一片（假的传输时间由 endpoints 等）。偏移不对 409 upload_offset 带 received；超过声明的大小 413 upload_exceeds_size。 */
export function appendChunk(v: SubmissionViewer, id: string, offset: number, blob: Blob) {
  const s = sessionOf(v, id)
  if (offset !== s.received) reject(409, 'upload_offset', `偏移不对：已经收到 ${s.received} 字节`, { received: s.received })
  if (blob.size > LIMITS.maxChunk) reject(413, 'chunk_too_large', '一片最多 4 MiB')
  if (blob.size === 0) reject(400, 'empty_chunk', '这一片是空的')
  if (s.received + blob.size > s.size) reject(413, 'upload_exceeds_size', '收到的比声明的大小多')
  s.chunks.push(blob)
  s.received += blob.size
  return { received: s.received, size: s.size }
}

export function dropUpload(v: SubmissionViewer, id: string): { ok: true } {
  sessionOf(v, id)
  sessionMap().delete(id)
  return { ok: true }
}

/** 结束：核对大小、做进门检查（在浏览器里读），合格的挪成正式文件（同一个位置的旧文件换掉）。 */
export async function completeUpload(v: SubmissionViewer, id: string): Promise<SubmissionFile & { submission_revision: number }> {
  const s = sessionOf(v, id)
  if (s.received !== s.size) reject(409, 'upload_incomplete', `还没传完：${s.received} / ${s.size} 字节`, { received: s.received })
  const r = find(v, s.submissionId)
  const blob = new Blob(s.chunks)
  sessionMap().delete(id)
  const slot =
    s.role === 'image'
      ? slotsFor(r.account_id, r.platform).find((x) => x.id === s.slot)
      : s.role === 'pc_image'
        ? (() => {
            const sl = pcFor(r)?.slots.find((x) => x.id === s.slot)
            return sl ? { ...sl, title: `电脑版图位 ${sl.id}（${sl.title}）` } : undefined
          })()
        : undefined
  const checked = await inspect(s.role, s.name, blob, slot)
  const record: FileRecord = {
    id: nextFileId++,
    role: s.role,
    slot: s.slot,
    name: s.name,
    size: s.size,
    sha256: Array.from(crypto.getRandomValues(new Uint8Array(32)), (b) => b.toString(16).padStart(2, '0')).join(''),
    content_type: checked.contentType,
    meta: checked.meta,
    uploaded_at: sampleNow(),
    purged_at: null,
    blob,
  }
  if (s.role !== 'detail_image') r.files = r.files.filter((f) => !(f.role === s.role && f.slot === s.slot))
  r.files.push(record)
  touch(r)
  const { blob: _blob, ...view } = record
  return { ...view, submission_revision: r.revision }
}

/** 各用途收的扩展名（同 internal/submissions 的 inspect.go）。 */
const EXTENSIONS: Record<FileRole, readonly string[]> = {
  package: ['zip', 'mcpack', 'mcaddon', 'mcworld'],
  image: ['png', 'jpg', 'jpeg'],
  video: ['mp4'],
  video_cover: ['png', 'jpg', 'jpeg'],
  proof: ['png', 'jpg', 'jpeg'],
  detail_image: ['png', 'jpg', 'jpeg'],
  pc_image: ['png', 'jpg', 'jpeg'],
}

function roleName(role: FileRole): string {
  const NAME: Record<FileRole, string> = { package: '资源包', image: '宣传图', video: '视频', video_cover: '视频封面', proof: '授权证明', detail_image: '详情插图', pc_image: '电脑版宣传图' }
  return NAME[role]
}

// ───────────────────────── 进门检查（示例：在浏览器里读）─────────────────────────

async function head(blob: Blob, n: number): Promise<Uint8Array> {
  return new Uint8Array(await blob.slice(0, n).arrayBuffer())
}

const ascii = (bytes: Uint8Array, from: number, to: number) => String.fromCharCode(...bytes.slice(from, to))

async function inspect(role: FileRole, name: string, blob: Blob, slot: Pick<SubmissionSlot, 'id' | 'title' | 'width' | 'height'> | undefined): Promise<{ contentType: string; meta: Record<string, unknown> }> {
  const ext = name.slice(name.lastIndexOf('.') + 1).toLowerCase()
  const bytes = await head(blob, 16)
  if (role === 'package') {
    if (bytes[0] !== 0x50 || bytes[1] !== 0x4b) reject(422, 'file_rejected', `资源包不是 zip 文件（${ext} 的文件头不对）`)
    return { contentType: 'application/zip', meta: await zipListing(blob) }
  }
  if (role === 'video') {
    if (ascii(bytes, 4, 8) !== 'ftyp') reject(422, 'file_rejected', '视频不是 MP4 文件（文件头不对）')
    const info = await videoInfo(blob)
    if (info.duration > 90) reject(422, 'file_rejected', `视频不能超过 90 秒（这个 ${Math.round(info.duration)} 秒）`)
    const ratio = info.width / info.height
    if (!(info.width > info.height) || Math.abs(ratio - 16 / 9) / (16 / 9) > 0.05) reject(422, 'file_rejected', `视频要 16:9 的横屏（这个 ${info.width}×${info.height}）`)
    return { contentType: 'video/mp4', meta: { duration_ms: Math.round(info.duration * 1000), codec: 'avc1', width: info.width, height: info.height } }
  }
  const png = bytes[0] === 0x89 && ascii(bytes, 1, 4) === 'PNG'
  const jpeg = bytes[0] === 0xff && bytes[1] === 0xd8 && bytes[2] === 0xff
  if (!png && !jpeg) reject(422, 'file_rejected', `${roleName(role)}不是 PNG 或 JPEG 图片（文件头不对）`)
  const bitmap = await createImageBitmap(blob).catch(() => reject(422, 'file_rejected', `${roleName(role)}读不出尺寸`))
  const { width, height } = bitmap
  bitmap.close()
  if (width > 8192 || height > 8192) reject(422, 'file_rejected', `图片的宽高不能超过 8192（这个 ${width}×${height}）`)
  if (role === 'video_cover' && (width !== 992 || height !== 558)) reject(422, 'file_rejected', `视频封面要 992×558（这张 ${width}×${height}）`)
  if (slot && (width !== slot.width || height !== slot.height)) {
    const label = role === 'pc_image' ? slot.title : `图位 ${slot.id}（${slot.title}）`
    reject(422, 'file_rejected', `${label}要 ${slot.width}×${slot.height}，传的是 ${width}×${height}`)
  }
  return { contentType: png ? 'image/png' : 'image/jpeg', meta: { format: png ? 'png' : 'jpeg', width, height } }
}

function videoInfo(blob: Blob): Promise<{ duration: number; width: number; height: number }> {
  return new Promise((resolve, reject_) => {
    const url = URL.createObjectURL(blob)
    const video = document.createElement('video')
    const done = () => URL.revokeObjectURL(url)
    const timer = setTimeout(() => {
      done()
      reject_(new SubmissionRejection(422, 'file_rejected', '读不出视频的时长和尺寸'))
    }, 8000)
    video.preload = 'metadata'
    video.addEventListener('loadedmetadata', () => {
      clearTimeout(timer)
      done()
      resolve({ duration: video.duration, width: video.videoWidth, height: video.videoHeight })
    })
    video.addEventListener('error', () => {
      clearTimeout(timer)
      done()
      reject_(new SubmissionRejection(422, 'file_rejected', '读不出视频的时长和尺寸（编码不认识）'))
    })
    video.src = url
  })
}

/** 读 zip 的目录（不解压）：条目数、解压后总大小、前 500 个路径；不安全的路径拒。 */
async function zipListing(blob: Blob): Promise<Record<string, unknown>> {
  const tailSize = Math.min(blob.size, 66_000)
  const tail = new DataView(await blob.slice(blob.size - tailSize).arrayBuffer())
  let eocd = -1
  for (let i = tail.byteLength - 22; i >= 0; i--) {
    if (tail.getUint32(i, true) === 0x06054b50) {
      eocd = i
      break
    }
  }
  if (eocd < 0) reject(422, 'file_rejected', '资源包读不出 zip 目录（文件不完整或不是 zip）')
  const count = tail.getUint16(eocd + 10, true)
  const dirSize = tail.getUint32(eocd + 12, true)
  const dirOffset = tail.getUint32(eocd + 16, true)
  const dir = new DataView(await blob.slice(dirOffset, dirOffset + Math.min(dirSize, 32 * MB)).arrayBuffer())
  const decoder = new TextDecoder()
  const files: { path: string; size: number }[] = []
  let unpacked = 0
  for (let p = 0, n = 0; n < count && p + 46 <= dir.byteLength; n++) {
    if (dir.getUint32(p, true) !== 0x02014b50) break
    const size = dir.getUint32(p + 24, true)
    const nameLength = dir.getUint16(p + 28, true)
    const skip = dir.getUint16(p + 30, true) + dir.getUint16(p + 32, true)
    const path = decoder.decode(new Uint8Array(dir.buffer, dir.byteOffset + p + 46, nameLength))
    if (path.startsWith('/') || /(^|\/)\.\.(\/|$)/.test(path) || /^[a-zA-Z]:/.test(path)) reject(422, 'file_rejected', `资源包里有不安全的路径：${path}`)
    unpacked += size
    if (!path.endsWith('/')) files.push({ path, size })
    p += 46 + nameLength + skip
  }
  if (unpacked > 2 * 1024 * MB) reject(422, 'file_rejected', '资源包解压后超过 2 GiB')
  files.sort((a, b) => (a.path < b.path ? -1 : a.path > b.path ? 1 : 0))
  // 同 meta.go：列前 100 个、路径截到 256 个字，截过就标 truncated
  let truncated = files.length > 100
  const listed = files.slice(0, 100).map((x) => {
    const chars = Array.from(x.path)
    if (chars.length <= 256) return x
    truncated = true
    return { ...x, path: chars.slice(0, 256).join('') }
  })
  return { entries: count, unpacked_size: unpacked, files: listed, manifests: [], ...(truncated ? { truncated: true } : {}) }
}

// ───────────────────────── 取文件（示例：本机的地址）─────────────────────────

let objectUrls: Map<number, string> | null = null

function svgPreview(width: number, height: number, label: string, hue: number): string {
  const svg = `<svg xmlns="http://www.w3.org/2000/svg" width="${width}" height="${height}" viewBox="0 0 ${width} ${height}"><defs><linearGradient id="g" x1="0" y1="0" x2="1" y2="1"><stop offset="0" stop-color="hsl(${hue} 45% 42%)"/><stop offset="1" stop-color="hsl(${(hue + 50) % 360} 50% 24%)"/></linearGradient></defs><rect width="100%" height="100%" fill="url(#g)"/><g fill="none" stroke="rgba(255,255,255,.18)" stroke-width="${Math.max(2, width / 320)}"><circle cx="${width * 0.72}" cy="${height * 0.42}" r="${height * 0.26}"/><circle cx="${width * 0.72}" cy="${height * 0.42}" r="${height * 0.12}"/></g><text x="${width * 0.06}" y="${height * 0.86}" fill="rgba(255,255,255,.92)" font-family="sans-serif" font-size="${Math.round(Math.min(height / 11, width / 22))}">${label} · ${width}×${height}</text></svg>`
  return `data:image/svg+xml;charset=utf-8,${encodeURIComponent(svg)}`
}

/** 文件清掉了：放掉它的 blob 地址。 */
function forgetObjectUrl(fileId: number) {
  const url = objectUrls?.get(fileId)
  if (url === undefined) return
  URL.revokeObjectURL(url)
  objectUrls?.delete(fileId)
}

/**
 * 示例里取文件的地址：这次传上来的用本机的 blob 地址；原有的图片画一张示意图，视频没有内容，包给一个小文件。
 * 清掉了的（服务端 410 file_purged）为空字符串。
 */
export function sampleFileUrl(submissionId: number, fileId: number): string {
  const r = all().find((x) => x.id === submissionId)
  const f = r?.files.find((x) => x.id === fileId)
  if (!f || f.purged_at !== null) return ''
  if (f.blob) {
    objectUrls ??= new Map()
    let url = objectUrls.get(f.id)
    if (!url) {
      url = URL.createObjectURL(f.blob)
      objectUrls.set(f.id, url)
    }
    return url
  }
  if (f.role === 'video') return ''
  if (f.role === 'package') return `data:application/zip;base64,${btoa('sample package')}`
  const width = typeof f.meta.width === 'number' ? f.meta.width : 800
  const height = typeof f.meta.height === 'number' ? f.meta.height : 450
  return svgPreview(width, height, f.name.replace(/\.[^.]+$/, ''), (f.id * 47) % 360)
}
