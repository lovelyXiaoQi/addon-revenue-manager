import type { Platform, UnixSeconds } from '@/types/common'
import type { WorkOption } from '@/types/submissions'
import type {
  SelfTestMode,
  SlaveRef,
  WorkBlocker,
  WorkCan,
  WorkDlc,
  WorkOperation,
  WorkOperationCheck,
  WorkOperationInput,
  WorkOperationKind,
  WorkOperationState,
  WorkPreview,
  WorkPreviewMaster,
  WorkPreviewWork,
  WorkPrice,
  WorkPriceRank,
  WorkPriceRules,
  WorkRelatedChange,
  WorkReview,
  WorkReviewBrief,
  WorkReviewRound,
  WorkSlaveEntry,
  WorkSummary,
  WorkUnverified,
  WorkView,
} from '@/types/works'

import { ACCOUNTS, accountLabel } from './accounts.ts'
import { COMPONENTS } from './components.ts'
import { NOW } from './now.ts'
import { reviewListingIds, reviewSeedOf, round as reviewRound, utc, type RoundSeed } from './reviews.ts'
import { sampleFormOptions } from './submission-config.ts'
import { sampleClockNow, sampleSendStops, sampleSubmissionLocks } from './submissions.ts'

/*
 * 示例的假服务端：作品操作（同 internal/works，提交 c836da8 和之后的 attach.go）——提审、撤回提审、挂到主包。规则照后端：能做的
 * 状态（提审 init、reject；撤回提审 preparing、reviewing；挂到主包 init）、不能做的原因（账号在写、这件作品有提交没了结、有没定
 * 结论的操作、主包不可选、已挂到主包……）、发起 → 排队中 → 发送中 → 结果、等确认排队 → 确认排队、结果不明 → 核对 → 定结论（没生效
 * 要离那次写满 10 分钟、核对也在那之后）。不向网易发任何请求。
 *
 * 挂到主包另有「网易那边」的主包 / 副包（net）：齿轮工坊是主包，名下是一件已删作品的残留和蒸汽机关扩展（挂它的时候原有的
 * 发条玩具不见了：slaves_missing）；传送带扩展包（#52 建成的）还没挂。预览照后端读三样（作品列表、主包、这件作品），读完的判断
 * 同 attachPlanFor；写成功了改 net。
 *
 * 这次页面里发起的操作按真实时间推进：排队中约 1.5 秒，发送中约 2 秒，然后照 record.outcome 出结果（默认已生效）。种子里的
 * 操作是定格的。核对的结果按 record.checkPlan 一次取一个（没有了就照列表比）。
 * 都写成函数（不在模块顶层调用），生产构建里连同示例数据一起删掉。
 */

/** 看的人：账号编号、显示名、有没有 works.operate。 */
export type WorkViewer = { id: number; name: string; operate: boolean; items?: boolean; memberId?: number | null }

/** 示例里的拒绝（同 SubmissionRejection 的用法：由 api/endpoints 换成 ApiError）。 */
export class WorkRejection extends Error {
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
  throw new WorkRejection(status, code, detail, extra)
}

const MAX_NOTE = 500
/** 结果不明之后，离那一次写至少过这么久才能定成没生效（同 ResolveWait）；核对看不出来时人工定结论也要等这么久。 */
export const RESOLVE_WAIT = 10 * 60
/** 要求排队确认之后，离第一次请求至少过这么久才能确认（同 ConfirmWait）。 */
export const CONFIRM_WAIT = 3 * 60

const KIND: Record<WorkOperationKind, { label: string; allowed: string[]; note: boolean; queue: boolean; update: boolean; lifecycle: boolean }> = {
  apply_review: { label: '提审', allowed: ['init', 'reject'], note: true, queue: true, update: false, lifecycle: false },
  cancel_review: { label: '撤回提审', allowed: ['preparing', 'reviewing'], note: false, queue: false, update: false, lifecycle: false },
  // 挂到主包：整份往返的更新（POST …/update），只对 init 的作品
  attach_master: { label: '挂到主包', allowed: ['init'], note: false, queue: false, update: true, lifecycle: false },
  // 删除、上架、预约上架、取消预约（lifecycle.go）：写之前读列表和详情、按种类判断，写完按列表核对
  online: { label: '上架', allowed: ['accept'], note: false, queue: false, update: false, lifecycle: true },
  appoint_online: { label: '预约上架', allowed: ['accept'], note: false, queue: false, update: false, lifecycle: true },
  cancel_appoint: { label: '取消预约', allowed: ['appoint_online', 'accept'], note: false, queue: false, update: false, lifecycle: true },
  delete: { label: '删除作品', allowed: ['init'], note: false, queue: false, update: false, lifecycle: true },
  // 自测、取消自测（selftest_price.go）：自测网易要排队时照提审那一套
  self_test: { label: '自测', allowed: ['init'], note: false, queue: true, update: false, lifecycle: false },
  cancel_self_test: { label: '取消自测', allowed: ['self_test', 'self_test_prepare'], note: false, queue: false, update: false, lifecycle: false },
  // 改价（selftest_price.go、lifecycle.go）：写之前读列表和详情、按详情里的定价判断，写完读详情核对
  change_price: { label: '改价', allowed: ['online'], note: false, queue: false, update: false, lifecycle: true },
}

/** 自测的两种（同 selfTestModes：叫法照参考实现的页面，平台不另作解释）。 */
const SELF_TEST_MODES = (): SelfTestMode[] => [
  { pass_check: false, label: '机审自测', basis: 'mcdev_income resource_workflow.dart L399「机审自测」（self_test_pass_check false）；MCDevManager 提交自测弹窗里不勾「免机审」' },
  { pass_check: true, label: '免机审自测', basis: 'mcdev_income resource_workflow.dart L400「免机审自测」（self_test_pass_check true）；MCDevManager 提交自测弹窗里勾「免机审」' },
]
const selfTestLabel = (pass: boolean) => (pass ? '免机审自测' : '机审自测')
/** 自测的正文（键按字典序）。 */
const selfTestBody = (checkApply: boolean, pass: boolean) => ({ is_check_apply: checkApply, self_test_pass_check: pass })

/** 示例里是前置模组（pri_type 9）的组件（同 fixtures/submissions）；别的手机版作品当 add-ons。 */
const PREREQUISITE_COMPONENTS: readonly number[] = [6]

/** 作品编号：19 位数字。 */
const WORK_ID = /^\d{19}$/

/** 网易状态的中文（同 netease.ItemStatusLabel）。 */
export function sampleStatusLabel(status: string): string {
  const L: Record<string, string> = {
    init: '待提交审核',
    preparing: '审核准备中',
    reviewing: '审核中',
    accept: '审核通过，待上架',
    reject: '审核未通过',
    online: '已上架',
    offline: '已下架',
    self_test: '自测中',
    self_test_prepare: '自测准备中',
    online_preparing: '上架准备中',
    system_offline: '系统下架',
    appoint_online: '定时上架',
  }
  return status === '' ? '（没读到）' : (L[status] ?? '')
}

const labels = (list: readonly string[]) => list.map(sampleStatusLabel).join('、')

// ───────────────────────── 作品与操作 ─────────────────────────

type ListingRecord = {
  id: number
  componentId: number
  name: string
  accountId: number
  platform: Platform
  itemId: string
  missing: boolean
  lastSeenAt: UnixSeconds
}

/** 一次操作（库里的样子加上示例怎么演）。 */
type OpRecord = Omit<WorkOperation, 'kind_label' | 'method' | 'path' | 'unverified' | 'can' | 'blockers' | 'resolve_after' | 'confirm_after' | 'started_by_deleted' | 'related_changed_version_only'> & {
  /** 这一次写的结果（示例怎么演）：done 已生效、queue 要排队确认、rejected 网易拒绝、unknown 结果不明。 */
  outcome: 'done' | 'queue' | 'rejected' | 'unknown'
  /** 核对的结果，一次取一个；没有了就照列表比。 */
  checkPlan: WorkOperationCheck['outcome'][]
  /** 真实时间里的计时（毫秒）；null 是定格的。 */
  clock: { phaseMs: number } | null
}

/** 上架项编号（同 fixtures/submissions：组件 1 的手机版是 11）。 */
export const sampleListingId = (componentId: number, platform: Platform) => componentId * 10 + (platform === 'pe' ? 1 : 2)

/** 网易上的状态、提审时刻（平台最近一次读到的作品列表；示例里有的和组件的上架状态不同，演示各种情况）。 */
let statuses: Map<number, { status: string; reviewTime: string }> | null = null
let ops: OpRecord[] | null = null
let nextOpId = 0
/** 这次页面里平台在网易上删掉的作品（之后从作品列表里消失）。 */
let deleted: Set<number> | null = null
const deletedListings = () => (deleted ??= new Set())

function listingOf(id: number): ListingRecord | null {
  for (const c of COMPONENTS) {
    for (const p of c.platforms) {
      if (sampleListingId(c.id, p.platform) !== id) continue
      return {
        id,
        componentId: c.id,
        name: c.name,
        accountId: c.account_id,
        platform: p.platform,
        itemId: p.item_id,
        missing: p.missing_since !== null || deletedListings().has(id),
        lastSeenAt: p.missing_since ?? NOW - 40 * 60,
      }
    }
  }
  return null
}

const MIN = 60

function seedStatuses(): Map<number, { status: string; reviewTime: string }> {
  const out = new Map<number, { status: string; reviewTime: string }>()
  for (const c of COMPONENTS) for (const p of c.platforms) out.set(sampleListingId(c.id, p.platform), { status: p.status, reviewTime: '' })
  // 齿轮工坊手机版：已上架（今天提审的更新审核通过了）；是主包
  out.set(11, { status: 'online', reviewTime: '2026-12-07T03:12:40.000000+00:00' })
  // 核心前置库：待提交审核；提审结果不明（核对演示）
  out.set(61, { status: 'init', reviewTime: '' })
  // 像素画框：审核未通过（能提审；预览里多一条「reject 时提审」的未核实）
  out.set(71, { status: 'reject', reviewTime: '2026-12-05T08:20:11.000000+00:00' })
  // 迷你农场：#40 传到网易之后从提交上点了提审，审核中
  out.set(81, { status: 'reviewing', reviewTime: '2026-12-07T02:15:05.000000+00:00' })
  // 星空观测台：从未上架、待提交审核；提审要排队确认
  out.set(111, { status: 'init', reviewTime: '' })
  // 方块路标：平台还没读到过状态
  out.set(121, { status: '', reviewTime: '' })
  // 齿轮工坊电脑版、方块家具：最近一次提审的时刻（同审核的那一轮）
  out.set(12, { status: 'online', reviewTime: '2025-12-10T02:00:00.000000+00:00' })
  out.set(51, { status: 'online', reviewTime: '2026-12-04T07:00:05.000000+00:00' })
  // 星辉矿业：预约上架了，网易记的时刻比发出去的晚一小时（appoint_time_mismatch）
  out.set(41, { status: 'appoint_online', reviewTime: '2026-12-08T06:40:12.000000+00:00' })
  return out
}

function op(over: Partial<OpRecord> & Pick<OpRecord, 'id' | 'listing_id' | 'kind' | 'state'>): OpRecord {
  const l = listingOf(over.listing_id)
  return {
    account_id: l?.accountId ?? 0,
    platform: l?.platform ?? 'pe',
    item_id: l?.itemId ?? '',
    note: '',
    check_apply: false,
    attempts: 1,
    submission_id: null,
    master_item_id: '',
    master_name: '',
    list_before: [],
    missing: [],
    residue_dropped: [],
    related_changed: [],
    list_digest: '',
    lost_acknowledged: false,
    confirm_name: '',
    appoint_time: '',
    pass_check: null,
    self_test_mode: '',
    status_changed: false,
    price_new: null,
    price_before: null,
    price_after: null,
    item_real_status_before: null,
    appoint_online_time_before: '',
    appoint_online_time_after: '',
    request: null,
    http_status: null,
    netease_status: '',
    netease_msg: '',
    netease_errors: null,
    queue_length: null,
    error_code: '',
    reason: '',
    status_before: '',
    apply_review_time_before: '',
    status_after: '',
    apply_review_time_after: '',
    check: null,
    resolution: '',
    resolved_by: null,
    resolved_by_name: null,
    resolved_by_deleted: false,
    resolved_at: null,
    resolved_from: '',
    confirmed_by: null,
    confirmed_by_name: null,
    confirmed_by_deleted: false,
    confirmed_at: null,
    started_by: 1,
    started_by_name: '管理员',
    created_at: NOW - 3600,
    updated_at: NOW - 3600,
    written_at: NOW - 3600,
    finished_at: null,
    outcome: 'done',
    checkPlan: [],
    clock: null,
    ...over,
  }
}

const applyBody = (note: string, checkApply = false) => ({ apply_review_text: note, is_check_apply: checkApply })

// ───────────────────────── 网易那边的主包 / 副包 ─────────────────────────

const GEAR: SlaveRef = { item_id: '4620358102664791375', item_name: '齿轮工坊' }
/** 主包名单里一件已删作品的残留（作品列表里没有它，读详情 404）。 */
const RESIDUE: SlaveRef = { item_id: '4620358102663380901', item_name: '齿轮工坊 · 旧版扩展' }
/** 挂蒸汽机关扩展的时候从主包名单里不见了的。 */
const CLOCKWORK: SlaveRef = { item_id: '4620358102663380902', item_name: '齿轮工坊 · 发条玩具' }
const STEAM: SlaveRef = { item_id: '4620358102665120016', item_name: '蒸汽机关扩展' }
const FRAME: SlaveRef = { item_id: '4620993018475629104', item_name: '像素画框' }
const WINDMILL: SlaveRef = { item_id: '4620358102665120017', item_name: '风车扩展' }
const WATERWHEEL: SlaveRef = { item_id: '4620358102665120018', item_name: '水车扩展' }
/** 账号 2 的主包：名下有一件账号 1 的作品（像素画框）；滑轮扩展挂上去之后只有主包的版本号变了。 */
const KITCHEN: SlaveRef = { item_id: '4620192837465019284', item_name: '田园厨房' }
const PULLEY: SlaveRef = { item_id: '4620192837465020025', item_name: '滑轮扩展' }
/** 三天前挂到田园厨房下的风扇扩展；那次田园厨房名下原有的提灯不见了（定结论时放行过，至今没补回：副包缺失）。 */
const FAN: SlaveRef = { item_id: '4620192837465020026', item_name: '风扇扩展' }
/** 链条扩展 · 测试：平台挂过它到齿轮工坊下，之后在网页上摘掉了。 */
const CHAIN: SlaveRef = { item_id: '4620358102665120029', item_name: '链条扩展 · 测试' }
const LANTERN: SlaveRef = { item_id: '4620192837465020027', item_name: '田园厨房 · 提灯' }

/** 名单的一项带写之前在不在作品列表里、状态。 */
const entry = (r: SlaveRef, inList: boolean, status: string): WorkSlaveEntry => ({ ...r, in_list: inList, status })
const E_RESIDUE = entry(RESIDUE, false, '')
const E_CLOCKWORK = entry(CLOCKWORK, true, 'online')
const E_STEAM = entry(STEAM, true, 'init')
const E_WINDMILL = entry(WINDMILL, true, 'init')
/** 田园厨房名单里的像素画框：不在账号 2 的作品列表里，平台记着它是账号 1 的作品（不是残留）。 */
const E_FRAME_OTHER: WorkSlaveEntry = { ...FRAME, in_list: false, status: '', other_account: '账号 1' }
const E_LANTERN = entry(LANTERN, true, 'online')
const E_FAN = entry(FAN, true, 'init')

/** 名单的摘要（示例：不是真的 SHA-256，按各项 item_id 的先后算出 64 位十六进制；同样的名单同样的摘要）。 */
export function sampleListDigest(refs: readonly SlaveRef[]): string {
  const text = refs.map((x) => x.item_id).join(',')
  let out = ''
  for (let round = 0; round < 8; round++) {
    let h = (0x811c9dc5 ^ (round * 0x9e3779b1)) >>> 0
    for (let i = 0; i < text.length; i++) h = Math.imul(h ^ text.charCodeAt(i), 0x01000193) >>> 0
    out += h.toString(16).padStart(8, '0')
  }
  return out
}

/** 一件作品详情里的 dlc_info（示例只记 dlc_type、主包、名单）。 */
type NetDlc = { type: 'off' | 'master' | 'slave'; master: SlaveRef | null; slaves: SlaveRef[] }

let net: Map<string, NetDlc> | null = null

function seedNet(): Map<string, NetDlc> {
  const out = new Map<string, NetDlc>()
  // 齿轮工坊名下：一件已删作品的残留、蒸汽机关扩展（挂的时候发条玩具不见了）、风车扩展（挂完之后主包和蒸汽机关扩展变了）
  const slaves = [RESIDUE, STEAM, WINDMILL]
  out.set(GEAR.item_id, { type: 'master', master: GEAR, slaves })
  out.set(STEAM.item_id, { type: 'slave', master: GEAR, slaves })
  out.set(WINDMILL.item_id, { type: 'slave', master: GEAR, slaves })
  const kitchen = [FRAME, FAN, PULLEY]
  out.set(KITCHEN.item_id, { type: 'master', master: KITCHEN, slaves: kitchen })
  out.set(FAN.item_id, { type: 'slave', master: KITCHEN, slaves: kitchen })
  out.set(PULLEY.item_id, { type: 'slave', master: KITCHEN, slaves: kitchen })
  return out
}

function netOf(itemId: string): NetDlc {
  net ??= seedNet()
  return net.get(itemId) ?? { type: 'off', master: null, slaves: [] }
}

/** 挂到主包发出去的正文（示例：这件作品详情里的几个键 + dlc_info + 末尾 is_check_apply）。 */
function attachBody(self: SlaveRef, master: SlaveRef, before: readonly SlaveRef[]): Record<string, unknown> {
  return {
    item_id: self.item_id,
    item_name: self.item_name,
    pri_type: 2,
    sub_type: 6,
    mod_second_type: 202,
    mod_version: '3.6',
    info: '<p>齿轮工坊的扩展：传送带、分拣器和蒸汽锤。</p>',
    price_type: 'diamond',
    price: 200,
    dlc_info: { dlc_switch: true, dlc_type: 'slave', master, slave_list: [...before.filter((x) => x.item_id !== self.item_id).map(({ item_id, item_name }) => ({ item_id, item_name })), self] },
    is_check_apply: false,
  }
}

function seedOps(): OpRecord[] {
  return [
    // 齿轮工坊手机版（11）：做过的几次——网易拒绝、没发出、核对后定成没生效、已生效（提审，审核中）
    op({
      id: 1,
      listing_id: 11,
      kind: 'apply_review',
      state: 'rejected',
      note: '新增蒸汽锤。',
      request: applyBody('新增蒸汽锤。'),
      // 发起人的账号后来删掉了
      started_by: null,
      started_by_name: '',
      http_status: 200,
      netease_status: 'params error',
      netease_msg: '提交审核失败',
      netease_errors: { apply_review_text: ['审核备注包含敏感词'] },
      error_code: 'netease_rejected',
      reason: '网易拒绝了（作品没被改动）',
      status_before: 'init',
      created_at: NOW - 3 * 24 * 3600,
      updated_at: NOW - 3 * 24 * 3600 + 20,
      written_at: NOW - 3 * 24 * 3600 + 5,
      finished_at: NOW - 3 * 24 * 3600 + 20,
    }),
    op({
      id: 2,
      listing_id: 11,
      kind: 'apply_review',
      state: 'failed',
      attempts: 0,
      note: '新增蒸汽锤与传送带转角。',
      error_code: 'list_failed',
      reason: '读作品列表失败（没发）：连接网易开发者平台超时',
      created_at: NOW - 2 * 24 * 3600,
      updated_at: NOW - 2 * 24 * 3600 + 120,
      written_at: null,
      finished_at: NOW - 2 * 24 * 3600 + 120,
    }),
    op({
      id: 3,
      listing_id: 11,
      kind: 'apply_review',
      state: 'not_done',
      note: '新增蒸汽锤与传送带转角。',
      request: applyBody('新增蒸汽锤与传送带转角。'),
      error_code: '',
      reason: '人工定结论：没生效',
      resolved_from: 'write_unknown',
      status_before: 'init',
      check: { checked_at: NOW - 2 * 24 * 3600 + 1500, status: 'init', apply_review_time: '', outcome: 'not_effective', reason: '状态还是「待提交审核」，apply_review_time 没变', missing: [] },
      resolution: 'not_done',
      resolved_by: 1,
      resolved_by_name: '管理员',
      resolved_at: NOW - 2 * 24 * 3600 + 1600,
      created_at: NOW - 2 * 24 * 3600 + 300,
      updated_at: NOW - 2 * 24 * 3600 + 1600,
      written_at: NOW - 2 * 24 * 3600 + 310,
      finished_at: NOW - 2 * 24 * 3600 + 1600,
    }),
    op({
      id: 4,
      listing_id: 11,
      kind: 'apply_review',
      state: 'done',
      note: '新增蒸汽锤与传送带转角；修复齿轮箱不同步。',
      request: applyBody('新增蒸汽锤与传送带转角；修复齿轮箱不同步。'),
      http_status: 200,
      netease_status: 'ok',
      status_before: 'init',
      status_after: 'reviewing',
      apply_review_time_after: '2026-12-07T03:12:40.000000+00:00',
      created_at: NOW - 10 * 3600,
      updated_at: NOW - 10 * 3600 + 8,
      written_at: NOW - 10 * 3600 + 3,
      finished_at: NOW - 10 * 3600 + 8,
    }),
    // 迷你农场（81）：#40 传到网易之后从提交上点的提审，网易要排队确认（排队 3），管理员确认后再发一次，已生效
    op({
      id: 5,
      listing_id: 81,
      kind: 'apply_review',
      state: 'done',
      note: '新加蜂箱。',
      submission_id: 40,
      check_apply: true,
      confirmed_by: 1,
      confirmed_by_name: '管理员',
      confirmed_at: NOW - 3 * 3600 + 300,
      attempts: 2,
      queue_length: 3,
      request: applyBody('新加蜂箱。', true),
      http_status: 200,
      netease_status: 'ok',
      status_before: 'init',
      status_after: 'reviewing',
      apply_review_time_after: '2026-12-07T02:15:05.000000+00:00',
      created_at: NOW - 3 * 3600 + 120,
      updated_at: NOW - 3 * 3600 + 310,
      written_at: NOW - 3 * 3600 + 305,
      finished_at: NOW - 3 * 3600 + 310,
    }),
    // 核心前置库（61）：提审结果不明（超时），还没核对；核对三次：看不出来、没生效、生效了
    op({
      id: 6,
      listing_id: 61,
      kind: 'apply_review',
      state: 'unknown',
      note: '前置库 3.3：新增网络同步接口。',
      request: applyBody('前置库 3.3：新增网络同步接口。'),
      error_code: 'write_unknown',
      reason: '不知道网易生效没有（请求超时，2 分钟没有回复）：没有自动重发，先核对',
      status_before: 'init',
      created_at: NOW - 10 * MIN,
      updated_at: NOW - 9 * MIN - 30,
      written_at: NOW - 9 * MIN - 30,
      checkPlan: ['unclear', 'not_effective', 'effective'],
    }),
    // 星空观测台（111）：提审要排队确认（排队 8）
    op({
      id: 7,
      listing_id: 111,
      kind: 'apply_review',
      state: 'queue_confirm',
      note: '首次提审：望远镜、星图和观测台方块。',
      request: applyBody('首次提审：望远镜、星图和观测台方块。'),
      http_status: 200,
      netease_status: 'ok',
      netease_msg: '需要排队确认',
      queue_length: 8,
      error_code: 'need_check_apply',
      reason: '网易要排队确认（排队 8）：确认排队之后平台再发一次',
      status_before: 'init',
      created_at: NOW - 3 * MIN,
      updated_at: NOW - 2 * MIN - 30,
      written_at: NOW - 2 * MIN - 30,
      checkPlan: ['not_effective'],
    }),
    // 蒸汽机关扩展（161）：挂到主包——选的像素画框还不是主包（没发）；挂齿轮工坊被网易拒绝「关联主包未上架」；再挂一次，
    // 挂上了，但主包名下原有的发条玩具不见了（slaves_missing，结果不明）
    op({
      id: 8,
      listing_id: 161,
      kind: 'attach_master',
      state: 'failed',
      attempts: 0,
      master_item_id: FRAME.item_id,
      error_code: 'master_not_master',
      reason: '这件还不是主包（名下没有副包）：把一件作品变成主包这一版不做（没发）',
      created_at: NOW - 3 * 24 * 3600 + 2 * 3600,
      updated_at: NOW - 3 * 24 * 3600 + 2 * 3600 + 4,
      written_at: null,
      finished_at: NOW - 3 * 24 * 3600 + 2 * 3600 + 4,
    }),
    op({
      id: 9,
      listing_id: 161,
      kind: 'attach_master',
      state: 'rejected',
      master_item_id: GEAR.item_id,
      master_name: GEAR.item_name,
      list_before: [E_RESIDUE, E_CLOCKWORK],
      request: attachBody(STEAM, GEAR, [RESIDUE, CLOCKWORK]),
      http_status: 200,
      netease_status: 'fail',
      netease_msg: '关联主包未上架',
      error_code: 'netease_rejected',
      reason: '网易拒绝了（主包的名单没变）',
      status_before: 'init',
      status_after: 'init',
      created_at: NOW - 2 * 24 * 3600,
      updated_at: NOW - 2 * 24 * 3600 + 9,
      written_at: NOW - 2 * 24 * 3600 + 5,
      finished_at: NOW - 2 * 24 * 3600 + 9,
    }),
    // 传送带扩展包（151）：#52 传到网易之后从提交上点的挂到主包，排了超过 10 分钟还没开始发（stale_pending）
    op({
      id: 10,
      listing_id: 151,
      kind: 'attach_master',
      state: 'failed',
      attempts: 0,
      submission_id: 52,
      master_item_id: GEAR.item_id,
      error_code: 'stale_pending',
      reason: '排了超过 10 分钟还没开始发（没发）：网易那边可能已经变了，要做就重新发起',
      created_at: NOW - 65 * MIN,
      updated_at: NOW - 55 * MIN,
      written_at: null,
      finished_at: NOW - 55 * MIN,
    }),
    op({
      id: 11,
      listing_id: 161,
      kind: 'attach_master',
      state: 'unknown',
      master_item_id: GEAR.item_id,
      master_name: GEAR.item_name,
      list_before: [E_RESIDUE, E_CLOCKWORK],
      missing: [E_CLOCKWORK],
      request: attachBody(STEAM, GEAR, [RESIDUE, CLOCKWORK]),
      http_status: 200,
      netease_status: 'ok',
      error_code: 'slaves_missing',
      reason: `主包名下原有的副包不见了：${CLOCKWORK.item_id}（${CLOCKWORK.item_name}）（平台没有自动补救：照写之前的名单在网易的网页上挂回，再核对、定结论）`,
      status_before: 'init',
      status_after: 'init',
      created_at: NOW - 51 * MIN,
      updated_at: NOW - 50 * MIN,
      written_at: NOW - 50 * MIN,
    }),
    // 风车扩展（171）：挂上了，但写完之后主包的版本、蒸汽机关扩展的提审时刻变了（related_changed，结果不明）
    op({
      id: 12,
      listing_id: 171,
      kind: 'attach_master',
      state: 'unknown',
      master_item_id: GEAR.item_id,
      master_name: GEAR.item_name,
      list_before: [E_RESIDUE, E_STEAM],
      list_digest: sampleListDigest([RESIDUE, STEAM]),
      related_changed: [
        { item_id: GEAR.item_id, item_name: GEAR.item_name, role: 'master', key: 'item_version', before: '1.4', after: '1.5', minor: true },
        { item_id: STEAM.item_id, item_name: STEAM.item_name, role: 'slave', key: 'apply_review_time', before: '', after: '2026-12-07T04:58:30.000000+00:00', minor: false },
      ],
      request: attachBody(WINDMILL, GEAR, [E_RESIDUE, E_STEAM]),
      http_status: 200,
      netease_status: 'ok',
      error_code: 'related_changed',
      reason: `写完之后主包或原有副包变了：齿轮工坊（${GEAR.item_id}）的 item_version：1.4 → 1.5；蒸汽机关扩展（${STEAM.item_id}）的 apply_review_time： → 2026-12-07T04:58:30.000000+00:00（平台没有自动补救：到网易开发者平台看主包和副包是不是被重新送审了，再核对、定结论）`,
      status_before: 'init',
      status_after: 'init',
      created_at: NOW - 41 * MIN,
      updated_at: NOW - 40 * MIN,
      written_at: NOW - 40 * MIN,
    }),
    // 水车扩展（181）：网易拒绝了，之后再读主包失败（rejected_unverified，结果不明）
    op({
      id: 13,
      listing_id: 181,
      kind: 'attach_master',
      state: 'unknown',
      master_item_id: GEAR.item_id,
      master_name: GEAR.item_name,
      list_before: [E_RESIDUE, E_STEAM, E_WINDMILL],
      list_digest: sampleListDigest([RESIDUE, STEAM, WINDMILL]),
      request: attachBody(WATERWHEEL, GEAR, [E_RESIDUE, E_STEAM, E_WINDMILL]),
      http_status: 200,
      netease_status: 'params error',
      netease_msg: '参数错误',
      netease_errors: { dlc_info: { slave_list: ['包含不存在的作品'] } },
      error_code: 'rejected_unverified',
      reason: '网易拒绝了；之后再读失败（读主包的详情失败：网易回复 502），名单变没变没核对',
      status_before: 'init',
      created_at: NOW - 31 * MIN,
      updated_at: NOW - 30 * MIN,
      written_at: NOW - 30 * MIN,
    }),
    // 传送带扩展包（151）：从提交上点的挂到主包，后台真发之前读到的名单和预览的不一样（list_changed，没发）
    op({
      id: 14,
      listing_id: 151,
      kind: 'attach_master',
      state: 'failed',
      attempts: 0,
      submission_id: 52,
      master_item_id: GEAR.item_id,
      master_name: GEAR.item_name,
      list_digest: sampleListDigest([RESIDUE, STEAM]),
      error_code: 'list_changed',
      reason: '主包的名单在预览之后变了，重新预览（没发）',
      created_at: NOW - 45 * MIN,
      updated_at: NOW - 44 * MIN,
      written_at: null,
      finished_at: NOW - 44 * MIN,
    }),
    // 矿灯扩展（191）：上架被网易拒绝了
    op({
      id: 15,
      listing_id: 191,
      kind: 'online',
      state: 'rejected',
      request: { op_platform: 'all' },
      http_status: 200,
      netease_status: 'fail',
      netease_msg: '作品当前状态不能上架',
      error_code: 'netease_rejected',
      reason: '网易拒绝了（作品没被改动）',
      status_before: 'accept',
      item_real_status_before: 99,
      created_at: NOW - 2 * 24 * 3600,
      updated_at: NOW - 2 * 24 * 3600 + 6,
      written_at: NOW - 2 * 24 * 3600 + 4,
      finished_at: NOW - 2 * 24 * 3600 + 6,
    }),
    // 雪灯扩展（201）：预约上架排到发的时候时刻已经过了（没发）
    op({
      id: 16,
      listing_id: 201,
      kind: 'appoint_online',
      state: 'failed',
      attempts: 0,
      appoint_time: bjSend(NOW - 24 * 3600 + 5 * MIN),
      error_code: 'appoint_time_passed',
      reason: '预约的时刻已经过了：重新发起（没发）',
      created_at: NOW - 24 * 3600 - 6 * MIN,
      updated_at: NOW - 24 * 3600 + 6 * MIN,
      written_at: null,
      finished_at: NOW - 24 * 3600 + 6 * MIN,
    }),
    // 风灯扩展（221）：预约上架了（后天 10:00）；之后取消预约，网易回了 ok 但作品列表里还没看到变化（结果不明）
    op({
      id: 17,
      listing_id: 221,
      kind: 'appoint_online',
      state: 'done',
      appoint_time: WINDLAMP_APPOINT(),
      request: { appoint_online_time: WINDLAMP_APPOINT(), op_platform: 'all' },
      http_status: 200,
      netease_status: 'ok',
      reason: `预约上了：appoint_online_time 是 ${WINDLAMP_APPOINT()}，状态「定时上架」`,
      status_before: 'accept',
      status_after: 'appoint_online',
      item_real_status_before: 99,
      created_at: NOW - 5 * 3600,
      updated_at: NOW - 5 * 3600 + 6,
      written_at: NOW - 5 * 3600 + 4,
      finished_at: NOW - 5 * 3600 + 6,
    }),
    op({
      id: 18,
      listing_id: 221,
      kind: 'cancel_appoint',
      state: 'unknown',
      request: { appoint_online_time: null, op_platform: 'all' },
      http_status: 200,
      netease_status: 'ok',
      error_code: 'not_reflected',
      reason: `网易回了 ok，但作品列表里还没看到变化（预约还在（${WINDLAMP_APPOINT()}））：先核对`,
      status_before: 'appoint_online',
      appoint_online_time_before: WINDLAMP_APPOINT(),
      created_at: NOW - 13 * MIN,
      updated_at: NOW - 12 * MIN,
      written_at: NOW - 12 * MIN,
    }),
    // 测试作品 · 草稿（211）：删除时输入的名字和网易上的不一样（没发）
    op({
      id: 19,
      listing_id: 211,
      kind: 'delete',
      state: 'failed',
      attempts: 0,
      confirm_name: '测试作品 草稿',
      error_code: 'name_changed',
      reason: '网易上的名字是「测试作品 · 草稿」，和确认时输入的不一样（没发）',
      created_at: NOW - 3 * 3600,
      updated_at: NOW - 3 * 3600 + 5,
      written_at: null,
      finished_at: NOW - 3 * 3600 + 5,
    }),
    // 方块家具（51）：取消预约之后网易把它直接上架了（unexpected_online）
    op({
      id: 21,
      listing_id: 51,
      kind: 'cancel_appoint',
      state: 'unknown',
      request: { appoint_online_time: null, op_platform: 'all' },
      http_status: 200,
      netease_status: 'ok',
      error_code: 'unexpected_online',
      reason: '取消预约之后上架了：取消预约之后作品的状态是「已上架」：网易可能已经按预约上架了',
      status_before: 'appoint_online',
      status_after: 'online',
      appoint_online_time_before: TILE_APPOINT(),
      item_real_status_before: 8,
      created_at: NOW - 26 * MIN,
      updated_at: NOW - 25 * MIN,
      written_at: NOW - 25 * MIN,
    }),
    // 星辉矿业（41）：预约上了，但网易记的时刻不是发出去的那一刻（appoint_time_mismatch）
    op({
      id: 22,
      listing_id: 41,
      kind: 'appoint_online',
      state: 'unknown',
      appoint_time: STAR_APPOINT(),
      appoint_online_time_after: STAR_APPOINT_READ(),
      request: { appoint_online_time: STAR_APPOINT(), op_platform: 'all' },
      http_status: 200,
      netease_status: 'ok',
      error_code: 'appoint_time_mismatch',
      reason: `预约时刻对不上：列表里的预约时刻是 ${STAR_APPOINT_READ()}，发出去的是 ${STAR_APPOINT()}`,
      status_before: 'accept',
      status_after: 'appoint_online',
      item_real_status_before: 8,
      created_at: NOW - 50 * MIN,
      updated_at: NOW - 49 * MIN,
      written_at: NOW - 49 * MIN,
    }),
    // 风扇扩展（261，账号 2）：三天前挂到田园厨房下，主包名下原有的提灯不见了；定结论时放行、记成生效，至今没补回（副包缺失）
    op({
      id: 23,
      listing_id: 261,
      kind: 'attach_master',
      state: 'done',
      master_item_id: KITCHEN.item_id,
      master_name: KITCHEN.item_name,
      list_before: [E_FRAME_OTHER, E_LANTERN],
      list_digest: sampleListDigest([FRAME, LANTERN]),
      missing: [{ ...E_LANTERN }],
      request: attachBody(FAN, KITCHEN, [E_FRAME_OTHER, E_LANTERN]),
      http_status: 200,
      netease_status: 'ok',
      reason: '人工定结论：生效了',
      resolution: 'done',
      resolved_by: 1,
      resolved_by_name: '管理员',
      resolved_at: NOW - 3 * 24 * 3600 + 3600,
      resolved_from: 'slaves_missing',
      status_before: 'init',
      status_after: 'init',
      created_at: NOW - 3 * 24 * 3600,
      updated_at: NOW - 3 * 24 * 3600 + 3600,
      written_at: NOW - 3 * 24 * 3600 + 60,
      finished_at: NOW - 3 * 24 * 3600 + 3600,
    }),
    // 滑轮扩展（251，账号 2）：挂到田园厨房下，写完之后只有主包的版本号变了（related_changed，每项 minor）；名单里的像素画框是账号 1 的作品
    op({
      id: 24,
      listing_id: 251,
      kind: 'attach_master',
      state: 'unknown',
      master_item_id: KITCHEN.item_id,
      master_name: KITCHEN.item_name,
      list_before: [E_FRAME_OTHER, E_FAN],
      list_digest: sampleListDigest([FRAME, FAN]),
      related_changed: [{ item_id: KITCHEN.item_id, item_name: KITCHEN.item_name, role: 'master', key: 'item_version', before: '2.0', after: '2.1', minor: true }],
      request: attachBody(PULLEY, KITCHEN, [E_FRAME_OTHER, E_FAN]),
      http_status: 200,
      netease_status: 'ok',
      error_code: 'related_changed',
      reason: `写完之后主包或原有副包变了：田园厨房（${KITCHEN.item_id}）的 item_version：2.0 → 2.1（平台没有自动补救：到网易开发者平台看主包和副包是不是被重新送审了，再核对、定结论）`,
      status_before: 'init',
      status_after: 'init',
      created_at: NOW - 33 * MIN,
      updated_at: NOW - 32 * MIN,
      written_at: NOW - 32 * MIN,
    }),
    // 滚筒扩展（271）：免机审自测，请求超时（结果不明；网易上此刻是自测准备中）
    op({
      id: 25,
      listing_id: 271,
      kind: 'self_test',
      state: 'unknown',
      pass_check: true,
      self_test_mode: '免机审自测',
      request: selfTestBody(false, true),
      error_code: 'write_unknown',
      reason: '不知道网易生效没有（请求超时）：没有自动重发，先核对',
      status_before: 'init',
      created_at: NOW - 15 * MIN,
      updated_at: NOW - 14 * MIN,
      written_at: NOW - 14 * MIN,
    }),
    // 齿条扩展（281）：机审自测，网易要排队确认（离第一次请求已经过了 3 分钟，能确认了）
    op({
      id: 26,
      listing_id: 281,
      kind: 'self_test',
      state: 'queue_confirm',
      pass_check: false,
      self_test_mode: '机审自测',
      request: selfTestBody(false, false),
      http_status: 200,
      netease_status: 'ok',
      netease_msg: '需要排队确认',
      queue_length: 3,
      error_code: 'need_check_apply',
      reason: '网易要排队确认（排队 3）：确认排队之后平台再发一次',
      status_before: 'init',
      created_at: NOW - 7 * MIN,
      updated_at: NOW - 6 * MIN,
      written_at: NOW - 6 * MIN,
    }),
    // 田园厨房（21）：改价，写完读详情——钻石数是发出去的，档位还是原来的（price_mismatch，结果不明）
    op({
      id: 27,
      listing_id: 21,
      kind: 'change_price',
      state: 'unknown',
      price_new: { price_type: 'diamond', price: 1600, price_rank: 8 },
      price_before: { price_type: 'diamond', price: 1300, price_rank: 7 },
      price_after: { price_type: 'diamond', price: 1600, price_rank: 7 },
      request: { price: 1600, price_rank: 8, price_type: 'diamond' },
      http_status: 200,
      netease_status: 'ok',
      error_code: 'price_mismatch',
      reason: '价格对不上：读到 1600 钻石（档位 7），发出去的是 1600 钻石（档位 8）',
      status_before: 'online',
      status_after: 'online',
      created_at: NOW - 48 * MIN,
      updated_at: NOW - 47 * MIN,
      written_at: NOW - 47 * MIN,
    }),
    // 旅行背包（31）：8 天前改价 300 → 600，写完读到的状态是上架准备中（之后又回到已上架）
    op({
      id: 28,
      listing_id: 31,
      kind: 'change_price',
      state: 'done',
      price_new: { price_type: 'diamond', price: 600, price_rank: 1 },
      price_before: { price_type: 'diamond', price: 300, price_rank: 0 },
      price_after: { price_type: 'diamond', price: 600, price_rank: 1 },
      request: { price: 600, price_rank: 1, price_type: 'diamond' },
      http_status: 200,
      netease_status: 'ok',
      reason: '定价是 600 钻石（档位 1）',
      status_before: 'online',
      status_after: 'online_preparing',
      created_at: NOW - 8 * 24 * 3600,
      updated_at: NOW - 8 * 24 * 3600 + 5,
      written_at: NOW - 8 * 24 * 3600 + 2,
      finished_at: NOW - 8 * 24 * 3600 + 5,
    }),
    // 链条扩展 · 测试（291）：12 天前挂到齿轮工坊下；之后有人在网易的网页上把它摘掉了（齿轮工坊的名单里没有它、它自己是 off）
    op({
      id: 29,
      listing_id: 291,
      kind: 'attach_master',
      state: 'done',
      master_item_id: GEAR.item_id,
      master_name: GEAR.item_name,
      list_before: [E_RESIDUE, E_STEAM],
      list_digest: sampleListDigest([RESIDUE, STEAM]),
      request: attachBody(CHAIN, GEAR, [E_RESIDUE, E_STEAM]),
      http_status: 200,
      netease_status: 'ok',
      reason: `挂上了：这件的 dlc_type 是 slave、主包是 ${GEAR.item_id}，主包名单里有它（3 项）`,
      status_before: 'init',
      status_after: 'init',
      created_at: NOW - 12 * 24 * 3600,
      updated_at: NOW - 12 * 24 * 3600 + 5,
      written_at: NOW - 12 * 24 * 3600 + 2,
      finished_at: NOW - 12 * 24 * 3600 + 5,
    }),
    // 风铃扩展 · 测试（231）：平台在网易上删掉了（之后从作品列表里消失）
    op({
      id: 20,
      listing_id: 231,
      kind: 'delete',
      state: 'done',
      confirm_name: '风铃扩展 · 测试',
      http_status: 200,
      netease_status: 'ok',
      reason: '作品列表里已经没有它了',
      status_before: 'init',
      item_real_status_before: 99,
      created_at: NOW - 20 * 3600 - 5 * MIN,
      updated_at: NOW - 20 * 3600 - 4 * MIN,
      written_at: NOW - 20 * 3600 - 4 * MIN - 6,
      finished_at: NOW - 20 * 3600 - 4 * MIN,
    }),
  ]
}

function allOps(): OpRecord[] {
  ops ??= seedOps()
  if (nextOpId === 0) nextOpId = ops.length + 1
  return ops
}

function statusOf(id: number): { status: string; reviewTime: string } {
  statuses ??= seedStatuses()
  return statuses.get(id) ?? { status: '', reviewTime: '' }
}

function setStatus(id: number, status: string, reviewTime: string) {
  statuses ??= seedStatuses()
  if (status === 'accept' && statuses.get(id)?.status !== 'accept') acceptedAtOf().set(id, now())
  statuses.set(id, { status, reviewTime })
}

/** 平台看到审核通过的时刻（同 listings 的 status_at，迁移 0037；示例：矿灯扩展两天前、雪灯扩展 30 小时前）。 */
let acceptedAt: Map<number, UnixSeconds> | null = null
const acceptedAtOf = () =>
  (acceptedAt ??= new Map([
    [191, NOW - 50 * 3600],
    [201, NOW - 30 * 3600],
  ]))

const now = () => sampleClockNow()

/** 这件作品此刻挡住 kind 的原因（同 blockers）。self 是确认排队时自己的那次操作（不查状态、不算自己）。 */
function blockersOf(l: ListingRecord, kind: WorkOperationKind, self = 0): WorkBlocker[] {
  const out: WorkBlocker[] = []
  const add = (code: WorkBlocker['code'], detail: string) => out.push({ code, detail })
  const spec = KIND[kind]
  const { status } = statusOf(l.id)
  if (l.platform !== 'pe') add('not_supported', '这一版只对手机版作品做操作')
  else if (kind === 'attach_master' && PREREQUISITE_COMPONENTS.includes(l.componentId)) add('not_supported', '挂到主包只对 add-ons（主类别 2）做')
  if (l.missing) add('listing_missing', '网易的作品列表里已经看不到这件作品')
  if (!(ACCOUNTS.find((a) => a.id === l.accountId)?.is_active ?? false)) add('account_inactive', '网易账号已停用')
  if (self === 0) {
    if (status === '') add('status_unknown', '平台还没读到过这件作品在网易上的状态：先刷新作品列表')
    else if (!spec.allowed.includes(status)) add('status_not_allowed', `网易上是「${sampleStatusLabel(status)}」：${spec.label}只在「${labels(spec.allowed)}」时能做`)
    else if (kind === 'cancel_appoint' && status === 'accept' && !appointsOf().has(l.id)) add('no_appointment', '审核通过、没有预约上架：没有可取消的')
  }
  const subs = sampleSubmissionLocks()
  const sending = subs.find((s) => s.account_id === l.accountId && s.state === 'sending')
  const writing = allOps().find((o) => o.account_id === l.accountId && o.id !== self && (o.state === 'pending' || o.state === 'writing'))
  if (sending) add('account_busy', `这个网易账号正在发提交 ${sending.id}：一个账号同一时间只写一样`)
  else if (writing) add('account_busy', `这个网易账号正在做作品操作 ${writing.id}：一个账号同一时间只写一样`)
  const sub = subs.find((s) => s.listing_id === l.id && (s.state === 'sending' || s.state === 'unknown' || s.state === 'confirm_queue'))
  if (sub) {
    const what = { sending: '正在发', unknown: '结果不明、还没定结论', confirm_queue: '等确认排队' }[sub.state as 'sending' | 'unknown' | 'confirm_queue']
    add('submission_open', `这件作品的提交 ${sub.id} ${what}`)
  }
  const open = allOps().find((o) => o.listing_id === l.id && o.id !== self && ['pending', 'writing', 'unknown', 'queue_confirm'].includes(o.state))
  if (open) add('operation_open', `这件作品的作品操作 ${open.id} 还没定结论（${{ pending: '排着', writing: '在发', unknown: '结果不明', queue_confirm: '等确认排队' }[open.state as 'pending']}）`)
  if (kind === 'attach_master') {
    const d = dlcStateOf(l.id)
    if (d) add('already_attached', `平台记着已挂到主包「${d.master_name || d.master_item_id}」（${d.master_item_id}，作品操作 ${d.operation_id}）`)
  }
  // 平台在网易上删掉了这件作品：不能再做任何作品操作
  const del = deletedOpOf(l.id)
  if (del !== null) add('deleted_on_netease', `这件作品已经在网易删除了（作品操作 ${del}）`)
  if (kind === 'change_price' && self === 0) {
    const recorded = recordedPriceOf(l)
    if (recorded.price_type !== '' && recorded.price_type !== 'diamond') add('price_type_fixed', `平台记的定价方式是「${recorded.price_type}」：只改钻石定价的档位，免费的不改价，也不改成免费`)
    // 这个账号的定价档位表没读到（同 priceTableBlocker，b117）
    if (priceTableOf(l.accountId) === null) add('price_options_unavailable', PRICE_TABLE_MISSING)
  }
  if (kind === 'change_price') out.push(...priceRulesOf(l.id, self).blockers)
  return out
}

/** 这个账号的手机版作品列表（示例：组件里这个账号的手机版，状态取平台最近读到的）。 */
function accountList(accountId: number): Map<string, { listingId: number; name: string; status: string; pri: number }> {
  const out = new Map<string, { listingId: number; name: string; status: string; pri: number }>()
  for (const c of COMPONENTS) {
    if (c.account_id !== accountId) continue
    for (const p of c.platforms) {
      if (p.platform !== 'pe' || p.missing_since !== null) continue
      const id = sampleListingId(c.id, 'pe')
      out.set(p.item_id, { listingId: id, name: c.name, status: statusOf(id).status, pri: PREREQUISITE_COMPONENTS.includes(c.id) ? 9 : 2 })
    }
  }
  return out
}

/** 挂到主包能选的主包（同 masterCandidates）：同一个网易账号、手机版 add-ons、在架、不是自己；按名字、编号排。 */
function masterCandidatesOf(l: ListingRecord): WorkOption[] {
  const out: WorkOption[] = []
  for (const [itemId, w] of accountList(l.accountId)) {
    if (itemId !== l.itemId && w.pri === 2 && w.status === 'online') out.push({ item_id: itemId, name: w.name, status: w.status, listing_id: w.listingId })
  }
  return out.toSorted((a, b) => (a.name < b.name ? -1 : a.name > b.name ? 1 : a.item_id < b.item_id ? -1 : 1))
}

/** 平台确认过的主包 / 副包（同 dlcState）：最近一次做成了的挂到主包。 */
/** 平台挂过、删除前读到已经在网页上摘掉了的那几次挂到主包（同 detached_at）：不再算「主包已挂」。 */
let detached: Set<number> | null = null
const detachedOps = () => (detached ??= new Set())

function dlcStateOf(listingId: number): WorkDlc | null {
  const done = allOps()
    .filter((o) => o.listing_id === listingId && o.kind === 'attach_master' && o.state === 'done' && o.master_item_id !== '' && !detachedOps().has(o.id))
    .toSorted((a, b) => b.id - a.id)[0]
  if (!done) return null
  return {
    type: 'slave',
    master_item_id: done.master_item_id,
    master_name: done.master_name,
    operation_id: done.id,
    confirmed_at: done.finished_at ?? done.updated_at,
    has_missing: done.missing.length > 0,
    missing: done.missing.map((x) => ({ ...x })),
  }
}

/** 挂到主包的主包（同 resolveMaster）：给了 master_item_id 用它；没给、带了 submission_id 的取那份提交资料里的主包。400 bad_master。 */
function resolveMaster(l: ListingRecord, input: { master_item_id?: string; submission_id?: number }): string {
  let m = (input.master_item_id ?? '').trim()
  if (m === '' && input.submission_id !== undefined) {
    m = sampleSubmissionLocks().find((x) => x.id === input.submission_id)?.dlc_master ?? ''
    if (m === '') reject(400, 'bad_master', '那份提交的资料里没有主包：给 master_item_id')
  }
  if (m === '') reject(400, 'bad_master', '挂到主包要给 master_item_id（或者带 submission_id，取那份提交资料里的主包）')
  if (!WORK_ID.test(m)) reject(400, 'bad_master', 'master_item_id 要是 19 位数字的作品编号')
  if (m === l.itemId) reject(400, 'bad_master', '主包不能是这件作品自己')
  return m
}

/** 主包此刻（按平台记的）能不能选：不在候选里 → master_not_candidate。 */
function masterBlockers(l: ListingRecord, master: string): { blockers: WorkBlocker[]; name: string } {
  const c = masterCandidatesOf(l).find((o) => o.item_id === master)
  if (c) return { blockers: [], name: c.name }
  return { blockers: [{ code: 'master_not_candidate', detail: `主包 ${master} 不在能选的主包里（同一个网易账号、手机版 add-ons、在架、不是自己）` }], name: '' }
}

type AttachPlan = {
  master: WorkPreviewMaster
  blockers: WorkBlocker[]
  reads: string[]
  slaves: SlaveRef[]
  /** 名单每一项带此刻在不在作品列表里、状态（写之前记进 list_before）。 */
  entries: WorkSlaveEntry[]
  digest: string
  /** 以前挂到这个主包时在名单里、在作品列表里的副包，此刻不在名单里了。 */
  lost: WorkSlaveEntry[]
  masterName: string
  self: SlaveRef
  already: boolean
  dlcInfo: WorkPreview['dlc_info']
}

/** 以前对同一个主包的操作写之前在名单里、在作品列表里的副包，此刻不在名单里的（同 lostSlaves）。 */
function lostOf(master: string, slaves: readonly SlaveRef[], selfId: string): WorkSlaveEntry[] {
  const current = new Set(slaves.map((x) => x.item_id))
  const out = new Map<string, WorkSlaveEntry>()
  for (const o of allOps()) {
    if (o.kind !== 'attach_master' || o.master_item_id !== master) continue
    for (const e of o.list_before) if (e.in_list && !current.has(e.item_id) && e.item_id !== selfId && !out.has(e.item_id)) out.set(e.item_id, { ...e })
  }
  return [...out.values()]
}

/** 挂到主包写之前的那几次读和判断（同 attachPlanFor）：读作品列表、主包、这件作品，读不下去的后面不读。 */
function attachPlan(l: ListingRecord, master: string, fallbackName: string): AttachPlan {
  const list = accountList(l.accountId)
  const p: AttachPlan = {
    master: { item_id: master, name: fallbackName, status: '', count: 0, slaves: [] },
    blockers: [],
    reads: ['作品列表'],
    slaves: [],
    entries: [],
    digest: '',
    lost: [],
    masterName: fallbackName,
    self: { item_id: l.itemId, item_name: l.name },
    already: false,
    dlcInfo: null,
  }
  const add = (code: string, detail: string) => p.blockers.push({ code, detail })
  const m = list.get(master)
  if (!m) add('master_missing', `作品列表里没有主包 ${master}`)
  else if (m.status !== 'online') add('master_not_online', `主包在网易上是「${sampleStatusLabel(m.status)}」：主包要已上架（网易会回「关联主包未上架」）`)
  p.master.status = m?.status ?? ''
  const self = list.get(l.itemId)
  if (!self) add('listing_missing', '作品列表里没有这件作品')
  else if (self.status !== 'init') add('status_not_allowed', `网易上是「${sampleStatusLabel(self.status)}」：挂到主包这一版只对「${sampleStatusLabel('init')}」的作品做`)
  else if (self.pri !== 2) add('not_supported', '这件不是 add-ons（主类别 2）')
  // 这件作品的详情
  p.reads.push('这件作品的详情')
  const sd = netOf(l.itemId)
  if (sd.type === 'slave') {
    if (sd.master?.item_id === master) {
      p.already = true
      add('already_attached', '已经挂在这个主包下了')
    } else add('already_slave', `已经是别的主包（${sd.master?.item_id ?? ''}）的副包：换主包这一版不做`)
    return p
  }
  if (sd.type === 'master') {
    add('self_is_master', '这件自己是主包')
    return p
  }
  if (!m) return p
  // 最后读主包的详情（名字取 dlc_info.master.item_name，示例取作品列表里的）
  p.reads.push('主包的详情')
  p.masterName = m.name
  p.master.name = m.name
  const md = netOf(master)
  if (md.type === 'off') {
    add('master_not_master', '这件还不是主包（名下没有副包）：把一件作品变成主包这一版不做')
    return p
  }
  if (md.type === 'slave') {
    add('master_not_master', '这件是别的主包的副包，不是主包')
    return p
  }
  if (md.slaves.length === 0) {
    add('master_shape_unknown', '主包的名单是空的')
    return p
  }
  p.slaves = md.slaves.map((x) => ({ ...x }))
  p.entries = p.slaves.map((x) => {
    const w = list.get(x.item_id)
    return { ...x, in_list: w !== undefined, status: w?.status ?? '', other_account: w === undefined ? otherAccountOf(l.accountId, x.item_id) : '' }
  })
  p.master.count = p.slaves.length
  p.master.slaves = p.entries.map((x) => ({ ...x }))
  p.digest = sampleListDigest(p.slaves)
  p.lost = lostOf(master, p.slaves, l.itemId)
  const masterRef = { item_id: master, item_name: p.masterName }
  p.dlcInfo = { dlc_switch: true, dlc_type: 'slave', master: masterRef, slave_list: [...p.slaves.filter((x) => x.item_id !== l.itemId), p.self] }
  return p
}

function workCan(l: ListingRecord, v: WorkViewer): WorkCan {
  const blockers: WorkCan['blockers'] = {
    apply_review: [],
    cancel_review: [],
    self_test: [],
    cancel_self_test: [],
    attach_master: [],
    online: [],
    appoint_online: [],
    cancel_appoint: [],
    delete: [],
    change_price: [],
  }
  if (v.operate) for (const k of Object.keys(blockers) as WorkOperationKind[]) blockers[k] = blockersOf(l, k)
  const can = (k: WorkOperationKind) => v.operate && blockers[k].length === 0
  return {
    apply_review: can('apply_review'),
    cancel_review: can('cancel_review'),
    attach_master: can('attach_master'),
    online: can('online'),
    appoint_online: can('appoint_online'),
    cancel_appoint: can('cancel_appoint'),
    delete: can('delete'),
    self_test: can('self_test'),
    cancel_self_test: can('cancel_self_test'),
    change_price: can('change_price'),
    blockers,
  }
}

/** 没有实证的写法（同 unverified）。 */
function unverifiedOf(kind: WorkOperationKind, status: string): WorkUnverified[] {
  if (KIND[kind].lifecycle) return lifecycleUnverified(kind)
  if (kind === 'attach_master') {
    return [
      {
        key: 'dlc_info.slave_list',
        how: '带主包此刻的完整名单：每一项原文、先后不变（已有自己先去掉），末尾加上自己',
        basis: '真机读到主包和名下每件副包的 slave_list 逐项一致、先后一样（探测工具 0.8.5，2026-12-09）；写入时它是权威的、参考的还是网易不看，没核实——带完整名单在三种情况下都不会少',
        check: '写完平台立刻读主包：list_before 的每一项都还在、自己也在（少了就记 slaves_missing、发通知）',
      },
      {
        key: '对 init 作品带 dlc_info 的整份往返更新',
        how: 'POST items/categories/pe/{作品}/update：最新详情去掉只读的键和为空的效果类型，dlc_info 换成副包的写法，别的键一个不动，末尾 is_check_apply: false',
        basis: '真机对一件 init 测试作品发过带 dlc_info（不带 slave_list）的同样形状的更新，走到了业务校验（「关联主包未上架」，两件都没变）；带完整名单、主包在架的没发过',
        check: '写完读这件作品：dlc_type 是 slave、master 指向主包；被拒时看 msg、errors 的原文',
      },
      {
        key: '名单里已不存在的那一项',
        how: '主包名单里不在作品列表里的项（可能是已删作品的残留，读详情 404）也原样带回',
        basis: '真机主包的名单里有一项已删作品的残留；网易收不收它没试过',
        check: '被拒时看 errors 是不是指着 slave_list 的某一项',
      },
    ]
  }
  if (kind === 'self_test') {
    return [
      {
        key: 'self-test-apply 的正文',
        how: 'PUT items/categories/pe/{作品}/self-test-apply，正文 {"is_check_apply": false, "self_test_pass_check": false（机审自测）/ true（免机审自测）}',
        basis: 'mcdev_income resource_commands.dart L160-167（两个键都带）、resource_management_page.dart L290-294（免机审只带 self_test_pass_check）；MCDevManager ResourceApi.kt L77-81、ApplySelfTestDTO.kt（只带 self_test_pass_check，默认 false）；两份都只在 init 时给自测；真机没发过',
        check: '发完读列表：状态变成 self_test（自测中）/ self_test_prepare（自测准备中）；详情的 item_real_status 是不是 100；被拒时看 errors',
      },
      {
        key: '两种自测的差别',
        how: '叫法照 mcdev_income 的页面（机审自测 / 免机审自测），平台不另作解释',
        basis: '两份参考实现只有叫法和这一个布尔值，没有说明；网易的网页上怎么说没看过',
        check: '第一次真自测时看网易网页上的说法，记进协议文档',
      },
      {
        key: '自测的确认排队（is_check_apply: true）',
        how: '回复的 data 里 need_check_apply 为真就停在等确认排队；人确认之后同样的正文带 is_check_apply: true 再 PUT 一次（离第一次请求 3 分钟之后），再发之前先读列表，状态变了就不发、转成结果不明',
        basis: 'mcdev_income resource_commands.dart L160-178（自测带 is_check_apply、发完查排队 _checkQueue）；MCDevManager 不看；真机没遇到过',
        check: '第一次遇到先别确认：先在网易的网页上看这件是不是已经在自测',
      },
    ]
  }
  if (kind === 'cancel_self_test') {
    return [
      {
        key: 'cancel_self_test 的正文',
        how: 'PUT items/categories/pe/{作品}/cancel_self_test，正文 {}',
        basis: 'mcdev_income mcdev_api.dart L333-350（changeResourceStatus：payload 为空时发 {}）；MCDevManager ResourceApi.kt L83-84（不带正文）；两份都在 self_test、self_test_prepare 时给取消；真机没发过',
        check: '发完读列表：状态回到 init；被拒时看 errors',
      },
    ]
  }
  if (kind === 'cancel_review') {
    return [
      {
        key: 'cancel_review 的正文',
        how: 'PUT items/categories/pe/{作品编号}/cancel_review，正文 {}（Content-Type: application/json）',
        basis: 'mcdev_income mcdev_api.dart L333-350（changeResourceStatus：payload 为空时发 {}）；MCDevManager ResourceApi.kt L74-75（不带正文）；两份都只在 preparing、reviewing 时给撤回；真机没发过',
        check: '发完读列表：状态不再是 preparing / reviewing（回到 init？）；被拒时看 errors',
      },
    ]
  }
  const out: WorkUnverified[] = [
    {
      key: 'apply_review_text、is_check_apply',
      how: 'PUT items/categories/pe/{作品编号}/apply_review，正文 {"apply_review_text": 审核备注, "is_check_apply": false}；不带 conflict_notify、conflict_notify_type',
      basis: 'mcdev_income resource_api.dart L83-101；MCDevManager WorkReviewDTOs.kt L7-13、WorkManageUseCase.kt L35-46；真机没发过',
      check: '发完读列表：apply_review_time 变成这一次的时刻、状态是 preparing / reviewing（机审几秒内驳回的是 reject，apply_review_time 照样变）；被拒时看 errors',
    },
    {
      key: '列表多久反映提审',
      how: '核对、定成没生效都按作品列表里的状态和 apply_review_time 判断；定成没生效要离那一次写 10 分钟之后再核对',
      basis: '网易列表多久反映一次提审没核实（真机没提审过）；反映得比 10 分钟慢时，定成没生效之后再发起会重复提审（r11 L2）',
      check: '第一次真提审时看列表多久反映，记进协议文档',
    },
    {
      key: 'data.need_check_apply、data.queue_length',
      how: '回复的 data 里 need_check_apply 为真就停在等确认排队（queue_length 给人看），不自动再发',
      basis: 'MCDevManager WorkReviewVOs.kt L9-15；mcdev_income resource_review_page.dart L196-222；MCDevManager 不看这个回复',
      check: '真机遇到排队时：回复里有没有 queue_length、作品状态和 apply_review_time 变没变',
    },
  ]
  if (status === 'reject') {
    out.push({
      key: '状态 reject 时提审',
      how: '审核未通过（reject）的作品也放行提审（不先更新）',
      basis: '两份参考实现都只在 init 时给提审；真机上负责人在网页上把一件 reject 的作品原样再提审过',
      check: '被拒时看 status、msg、errors 的原文（可能要先更新才能再提审）',
    })
  }
  out.push({
    key: '确认排队（is_check_apply: true）',
    how: '人确认之后，同样的审核备注带 is_check_apply: true 再 PUT 一次；再发之前先读列表，状态或 apply_review_time 变了（第一次可能已经生效）就不发、转成结果不明',
    basis: 'mcdev_income resource_review_page.dart L196-222、resource_management_page.dart L330-345；MCDevManager 没有这一步',
    check: '第一次遇到先别确认：先在网易的网页上看这件是不是已经在排队 / 审核（已经在的话就不用确认，核对后定成生效）；确认之后读列表：apply_review_time 变成这一次的时刻；回复里不该再有 need_check_apply（再有就停成结果不明）',
  })
  return out
}

const pathOf = (itemId: string, kind: WorkOperationKind) => {
  if (KIND[kind].update) return `items/categories/pe/${itemId}/update`
  if (kind === 'delete') return `items/categories/pe/${itemId}`
  // 取消预约走预约上架那条路径（appoint_online_time 为 null）
  if (kind === 'cancel_appoint') return `items/categories/pe/${itemId}/appoint_online`
  if (kind === 'self_test') return `items/categories/pe/${itemId}/self-test-apply`
  return `items/categories/pe/${itemId}/${kind}`
}
const methodOf = (kind: WorkOperationKind) => (KIND[kind].update || kind === 'change_price' ? 'POST' : kind === 'delete' ? 'DELETE' : 'PUT')

const resolveAfterOf = (o: OpRecord) => (o.written_at ?? o.updated_at) + RESOLVE_WAIT
const confirmAfterOf = (o: OpRecord) => (o.written_at ?? o.updated_at) + CONFIRM_WAIT

function viewOf(o: OpRecord, v: WorkViewer): WorkOperation {
  const { outcome: _o, checkPlan: _c, clock: _k, ...rest } = o
  const open = o.state === 'unknown' || o.state === 'queue_confirm'
  const after = resolveAfterOf(o)
  const l = listingOf(o.listing_id)
  const blockers = v.operate && o.state === 'queue_confirm' && l ? blockersOf(l, o.kind, o.id) : []
  const c = o.check
  return {
    ...structuredClone(rest),
    kind_label: KIND[o.kind].label,
    status_changed: o.kind === 'change_price' && o.status_before !== '' && o.status_after !== '' && o.status_before !== o.status_after,
    related_changed_version_only: o.related_changed.length > 0 && o.related_changed.every((x) => x.minor),
    method: methodOf(o.kind),
    path: pathOf(o.item_id, o.kind),
    started_by_deleted: o.started_by === null,
    resolve_after: open ? after : null,
    confirm_after: o.state === 'queue_confirm' ? confirmAfterOf(o) : null,
    unverified: unverifiedOf(o.kind, o.status_before),
    blockers,
    can: {
      confirm_queue: v.operate && o.state === 'queue_confirm' && blockers.length === 0 && now() >= confirmAfterOf(o),
      check: v.operate && (open || (o.kind === 'attach_master' && o.state === 'done' && o.missing.length > 0)),
      // 核对看不出来：满 10 分钟后两种都能定（还要在网易的网页上看过、带 confirmed_on_netease_web）
      resolve_done: v.operate && open && (c?.outcome === 'effective' || (c?.outcome === 'unclear' && now() >= after)),
      resolve_not_done: v.operate && open && ((c?.outcome === 'not_effective' && c.checked_at >= after && now() >= after) || (c?.outcome === 'unclear' && now() >= after)),
      resolve_needs_web: v.operate && open && c?.outcome === 'unclear',
    },
  }
}

function listing(id: number): ListingRecord {
  return listingOf(id) ?? reject(404, 'not_found', '作品不存在')
}

function requireOperate(v: WorkViewer) {
  if (!v.operate) reject(403, 'forbidden', '没有权限执行此操作')
}

function opOf(listingId: number, opId: number): OpRecord {
  settle()
  return allOps().find((o) => o.id === opId && o.listing_id === listingId) ?? reject(404, 'not_found', '作品操作不存在')
}

// ───────────────────────── 推进 ─────────────────────────

/** 挂到主包写的结果（示例照 outcome 演：done 挂上了、rejected 网易拒绝「关联主包未上架」）。 */
function finishAttach(o: OpRecord) {
  const t = now()
  o.clock = null
  o.updated_at = t
  o.http_status = 200
  if (o.outcome === 'rejected') {
    Object.assign(o, { state: 'rejected', netease_status: 'fail', netease_msg: '关联主包未上架', error_code: 'netease_rejected', reason: '网易拒绝了（主包的名单没变）', finished_at: t })
    return
  }
  const master = netOf(o.master_item_id)
  const self = { item_id: o.item_id, item_name: listingOf(o.listing_id)?.name ?? '' }
  // 示例：网易收下了，顺手清掉了名单里写之前就不在作品列表里的残留（真机第一次挂很可能就是这样）
  const gone = new Set(o.list_before.filter((x) => !x.in_list).map((x) => x.item_id))
  const slaves = [...master.slaves.filter((x) => x.item_id !== o.item_id && !gone.has(x.item_id)), self]
  net ??= seedNet()
  net.set(o.master_item_id, { ...master, slaves })
  for (const x of slaves) if (x.item_id !== o.item_id && net.get(x.item_id)?.type === 'slave') net.set(x.item_id, { type: 'slave', master: { item_id: o.master_item_id, item_name: o.master_name }, slaves })
  net.set(o.item_id, { type: 'slave', master: { item_id: o.master_item_id, item_name: o.master_name }, slaves })
  Object.assign(o, {
    state: 'done',
    netease_status: 'ok',
    netease_msg: '',
    error_code: '',
    residue_dropped: o.list_before.filter((x) => gone.has(x.item_id)),
    reason: `挂上了：这件的 dlc_type 是 slave、主包是 ${o.master_item_id}，主包名单里有它（${slaves.length} 项）`,
    status_after: statusOf(o.listing_id).status,
    finished_at: t,
  })
}

/** 写作品的结果（示例照 outcome 演）。 */
function finish(o: OpRecord) {
  if (KIND[o.kind].update) {
    finishAttach(o)
    return
  }
  if (KIND[o.kind].lifecycle) {
    finishLifecycle(o)
    return
  }
  const t = now()
  const s = statusOf(o.listing_id)
  o.clock = null
  o.updated_at = t
  o.http_status = 200
  switch (o.outcome) {
    case 'done': {
      const next = o.kind === 'apply_review' ? 'reviewing' : o.kind === 'self_test' ? (o.pass_check ? 'self_test_prepare' : 'self_test') : 'init'
      const time = o.kind === 'apply_review' ? new Date(t * 1000).toISOString().replace('Z', '+00:00').replace('.000', '.000000') : s.reviewTime
      setStatus(o.listing_id, next, time)
      Object.assign(o, { state: 'done', netease_status: 'ok', netease_msg: '', error_code: '', reason: '', status_after: next, apply_review_time_after: time, finished_at: t })
      break
    }
    case 'queue':
      Object.assign(o, { state: 'queue_confirm', netease_status: 'ok', netease_msg: '需要排队确认', queue_length: 5, error_code: 'need_check_apply', reason: '网易要排队确认（排队 5）：确认排队之后平台再发一次' })
      break
    case 'rejected':
      Object.assign(o, { state: 'rejected', netease_status: 'params error', netease_msg: '提交审核失败', netease_errors: { apply_review_text: ['审核备注过长'] }, error_code: 'netease_rejected', reason: '网易拒绝了（作品没被改动）', finished_at: t })
      break
    case 'unknown':
      Object.assign(o, { state: 'unknown', http_status: null, error_code: 'write_unknown', reason: '不知道网易生效没有（请求超时）：没有自动重发，先核对' })
      break
  }
}

/** 自测、取消自测生效了没有（同 selfTestEffect）：读列表，自测看状态进了自测中 / 自测准备中，取消自测看回到待提交审核；别的种类 null。 */
function selfTestEffect(o: OpRecord): { outcome: WorkOperationCheck['outcome']; reason: string; status: string } | null {
  if (o.kind !== 'self_test' && o.kind !== 'cancel_self_test') return null
  const status = statusOf(o.listing_id).status
  const label = sampleStatusLabel
  const reached = o.kind === 'self_test' ? status === 'self_test' || status === 'self_test_prepare' : status === 'init'
  if (reached) return { outcome: 'effective', reason: `状态是「${label(status)}」`, status }
  if (status === o.status_before) return { outcome: 'not_effective', reason: `状态还是「${label(status)}」`, status }
  return { outcome: 'unclear', reason: `状态从「${label(o.status_before)}」变成了「${label(status)}」：看不出来`, status }
}

/** 挂到主包在后台发之前（同 runAttach）：读作品列表、主包、这件作品；已经挂上了就算已生效（没发），不满足就没发出。 */
function startAttach(o: OpRecord) {
  const l = listingOf(o.listing_id)
  const t = now()
  if (!l) return
  const plan = attachPlan(l, o.master_item_id, '')
  if (plan.already) {
    Object.assign(o, { state: 'done', error_code: 'already_attached', reason: '已经挂在这个主包下了：没有发', status_after: statusOf(l.id).status, finished_at: t, updated_at: t, clock: null })
    return
  }
  const first = plan.blockers[0]
  if (first) {
    Object.assign(o, { state: 'failed', error_code: first.code, reason: `${plan.blockers.map((b) => b.detail).join('；')}（没发）`, finished_at: t, updated_at: t, clock: null })
    return
  }
  if (plan.digest !== o.list_digest) {
    Object.assign(o, { state: 'failed', error_code: 'list_changed', reason: '主包的名单在预览之后变了，重新预览（没发）', finished_at: t, updated_at: t, clock: null })
    return
  }
  if (plan.lost.length > 0 && !o.lost_acknowledged) {
    Object.assign(o, { state: 'failed', error_code: 'master_lost_slaves', reason: `${lostDetail(plan.lost)}（没发）`, finished_at: t, updated_at: t, clock: null })
    return
  }
  Object.assign(o, {
    state: 'writing',
    attempts: 1,
    master_name: plan.masterName,
    list_before: plan.entries,
    request: attachBody(plan.self, { item_id: o.master_item_id, item_name: plan.masterName }, plan.slaves),
    status_before: statusOf(l.id).status,
    written_at: t,
    updated_at: t,
    clock: { phaseMs: Date.now() },
  })
}

/** master_lost_slaves 的说明。 */
function lostDetail(lost: readonly WorkSlaveEntry[]): string {
  return `以前挂到这个主包时在名单里的副包，此刻不在主包的名单里了：${lost.map((x) => `${x.item_name}（${x.item_id}）`).join('、')}。先在网易的网页上补回；确实不要了的，在发起的确认框里勾选`
}

/** 按真实时间推进这次页面里发起的操作：排队中 → 发送中 → 结果。 */
function settle() {
  for (const o of allOps()) {
    if (!o.clock) continue
    const elapsed = (Date.now() - o.clock.phaseMs) / 1000
    if (o.state === 'pending' && elapsed >= 1.5 && KIND[o.kind].lifecycle) {
      startLifecycle(o)
      continue
    }
    if (o.state === 'pending' && elapsed >= 1.5 && KIND[o.kind].update) {
      startAttach(o)
      continue
    }
    if (o.state === 'pending' && elapsed >= 1.5) {
      const l = listingOf(o.listing_id)
      const s = statusOf(o.listing_id)
      // 发之前按刚读到的状态再判断（确认排队时看状态、提审时刻变没变）
      if (!o.check_apply && l && !KIND[o.kind].allowed.includes(s.status)) {
        Object.assign(o, { state: 'failed', error_code: 'status_not_allowed', reason: `网易上此刻是「${sampleStatusLabel(s.status)}」（没发）`, finished_at: now(), updated_at: now(), clock: null })
        continue
      }
      o.state = 'writing'
      o.attempts = o.check_apply ? o.attempts + 1 : Math.max(1, o.attempts)
      o.request = o.kind === 'apply_review' ? applyBody(o.note, o.check_apply) : o.kind === 'self_test' ? selfTestBody(o.check_apply, o.pass_check === true) : {}
      o.written_at = now()
      o.updated_at = now()
      if (o.attempts === 1 || !o.status_before) {
        o.status_before = s.status
        o.apply_review_time_before = s.reviewTime
      }
      o.clock = { phaseMs: Date.now() }
      continue
    }
    if (o.state === 'writing' && elapsed >= 2) finish(o)
  }
}

// ───────────────────────── 接口 ─────────────────────────

/** GET /api/works/{listing_id}/operations。 */
export function sampleWork(v: WorkViewer, listingId: number, before = 0, limit = 20): WorkView {
  requireOperate(v)
  settle()
  const l = listing(listingId)
  const s = statusOf(l.id)
  const size = Math.min(100, limit > 0 ? limit : 20)
  const list = allOps()
    .filter((o) => o.listing_id === l.id && (before <= 0 || o.id < before))
    .toSorted((a, b) => b.id - a.id)
  return {
    listing_id: l.id,
    component_id: l.componentId,
    name: l.name,
    account_id: l.accountId,
    account_label: accountLabel(l.accountId),
    platform: l.platform,
    item_id: l.itemId,
    status: s.status,
    status_label: sampleStatusLabel(s.status),
    apply_review_time: s.reviewTime,
    appoint_online_time: appointsOf().get(l.id) ?? '',
    missing: l.missing,
    last_seen_at: l.lastSeenAt,
    can: workCan(l, v),
    master_candidates: masterCandidatesOf(l),
    deleted_on_netease: deletedOpOf(l.id),
    dlc: dlcStateOf(l.id),
    review: reviewBriefOf(l.id),
    operations: list.slice(0, size).map((o) => viewOf(o, v)),
    has_more: list.length > size,
  }
}

/** GET …/operations/{operation_id}。 */
export function sampleWorkOperation(v: WorkViewer, listingId: number, opId: number): WorkOperation {
  requireOperate(v)
  return viewOf(opOf(listingId, opId), v)
}

/** 审核备注（同 NormalizeNote）。 */
function normalizeNote(kind: WorkOperationKind, raw: string | undefined): string {
  const note = (raw ?? '').replaceAll('\r\n', '\n').trim()
  if (kind !== 'apply_review') {
    if (note !== '') reject(400, 'bad_note', `${KIND[kind].label}不带审核备注`)
    return ''
  }
  if (Array.from(note).length > MAX_NOTE) reject(400, 'bad_note', `审核备注最多 ${MAX_NOTE} 个字`)
  if (/<\s*\/?\s*[A-Za-z!?]/.test(note)) reject(400, 'bad_note', '审核备注里不能有 HTML 标签')
  // oxlint-disable-next-line no-control-regex
  if (/[\u0000-\u0008\u000b-\u001f\u007f]/.test(note)) reject(400, 'bad_note', '审核备注里不能有控制字符')
  return note
}

function kindOf(kind: string): WorkOperationKind {
  if (!(kind in KIND)) reject(400, 'bad_kind', 'kind 是 apply_review、cancel_review、self_test、cancel_self_test、attach_master、online、appoint_online、cancel_appoint、delete 或 change_price')
  return kind as WorkOperationKind
}

/** 预览、发起都要的（同 checkInput）：只有挂到主包带 master_item_id；submission_id 要是这件作品的、已传到网易的提交。 */
function checkInput(
  l: ListingRecord,
  kind: WorkOperationKind,
  input: { submission_id?: number; master_item_id?: string; confirm_name?: string; appoint_time?: string; pass_check?: boolean; price_rank?: number; confirm_price?: number },
) {
  if (kind !== 'self_test' && input.pass_check === true) reject(400, 'bad_pass_check', '只有自测带 pass_check')
  if (kind !== 'change_price' && (input.price_rank !== undefined || input.confirm_price !== undefined)) reject(400, 'bad_price', '只有改价带 price_rank、confirm_price')
  if (kind !== 'attach_master' && (input.master_item_id ?? '').trim() !== '') reject(400, 'bad_master', '只有挂到主包带 master_item_id')
  if (kind !== 'delete' && (input.confirm_name ?? '') !== '') reject(400, 'bad_confirm_name', '只有删除带 confirm_name')
  if (kind !== 'appoint_online' && (input.appoint_time ?? '') !== '') reject(400, 'bad_appoint_time', '只有预约上架带 appoint_time')
  if (input.submission_id !== undefined) {
    const sub = sampleSubmissionLocks().find((x) => x.id === input.submission_id)
    if (!sub || sub.listing_id !== l.id || sub.state !== 'sent') reject(400, 'bad_submission', 'submission_id 要是这件作品的、已传到网易的提交')
  }
}

const OTHER_KEYS = '照这件作品的最新详情原样带回（去掉只读的键、为空的 pri_effect_type / sub_effect_type）；末尾 is_check_apply: false'

/** POST …/operations/preview：提审、撤回提审不发任何请求；挂到主包读作品列表、主包、这件作品（示例照 attachPlanFor 演）。 */
export function sampleWorkPreview(
  v: WorkViewer,
  listingId: number,
  input: {
    kind: string
    note?: string
    submission_id?: number
    master_item_id?: string
    lost_acknowledged?: boolean
    confirm_name?: string
    appoint_time?: string
    pass_check?: boolean
    price_rank?: number
    confirm_price?: number
  },
): WorkPreview {
  requireOperate(v)
  settle()
  const l = listing(listingId)
  const kind = kindOf(input.kind)
  const note = normalizeNote(kind, input.note)
  checkInput(l, kind, input)
  const s = statusOf(l.id)
  const out: WorkPreview = {
    kind,
    kind_label: KIND[kind].label,
    method: methodOf(kind),
    path: pathOf(l.itemId, kind),
    body: kind === 'apply_review' ? applyBody(note) : kind === 'self_test' ? selfTestBody(false, input.pass_check === true) : {},
    note,
    status: s.status,
    status_label: sampleStatusLabel(s.status),
    apply_review_time: s.reviewTime,
    allowed_statuses: [...KIND[kind].allowed],
    blockers: blockersOf(l, kind),
    unverified: unverifiedOf(kind, s.status),
    reads: [],
    master: null,
    dlc_info: null,
    other_keys: '',
    list_digest: '',
    lost: [],
    work: null,
    appoint_time: '',
    pass_check: kind === 'self_test' && input.pass_check === true,
    self_test_modes: kind === 'self_test' ? SELF_TEST_MODES() : [],
    price_new: null,
    price_ranks: [],
    price_choices: [],
    price_rules: null,
  }
  if (kind === 'change_price') return pricePreview(l, out, input)
  if (KIND[kind].lifecycle) {
    const appoint = kind === 'appoint_online' && input.appoint_time ? parseAppointTime(input.appoint_time) : ''
    const plan = lifecyclePlan(l, kind, input.confirm_name ?? '')
    return { ...out, body: lifecycleBody(kind, appoint), appoint_time: appoint, reads: plan.reads, work: plan.work, blockers: [...out.blockers, ...plan.blockers] }
  }
  if (kind !== 'attach_master') return out
  const master = resolveMaster(l, input)
  const chosen = masterBlockers(l, master)
  const plan = attachPlan(l, master, chosen.name)
  const lostBlock: WorkBlocker[] = plan.lost.length > 0 && !input.lost_acknowledged ? [{ code: 'master_lost_slaves', detail: lostDetail(plan.lost) }] : []
  return {
    ...out,
    body: null,
    other_keys: OTHER_KEYS,
    reads: plan.reads,
    master: plan.master,
    dlc_info: plan.dlcInfo,
    list_digest: plan.digest,
    lost: plan.lost,
    blockers: [...out.blockers, ...chosen.blockers, ...plan.blockers, ...lostBlock],
  }
}

/** 发起之前先回答的拒绝（同 CheckStart）：403、404、400、409 work_blocked。 */
export function checkWorkStart(v: WorkViewer, listingId: number, input: WorkOperationInput): void {
  requireOperate(v)
  settle()
  const l = listing(listingId)
  const kind = kindOf(input.kind)
  normalizeNote(kind, input.note)
  checkInput(l, kind, input)
  if (kind === 'attach_master' && !/^[0-9a-f]{64}$/.test(input.list_digest ?? '')) reject(400, 'bad_list_digest', '挂到主包要带预览给的 list_digest（64 位小写十六进制）：先预览')
  // 删除要人输入作品名：和平台记的名字逐字一样（后台发之前再和详情里的比一次）
  // 删除：发起时只看形状（不空、不超过 200 个字）；和网易上的名字比在后台紧挨着写之前（不一样就没发出 name_changed）
  if (kind === 'delete' && ((input.confirm_name ?? '').trim() === '' || Array.from(input.confirm_name ?? '').length > 200)) {
    reject(400, 'bad_confirm_name', '删除要带 confirm_name：预览里的作品名，不超过 200 个字')
  }
  if (kind === 'appoint_online') parseAppointTime(input.appoint_time ?? '')
  const list = blockersOf(l, kind)
  if (kind === 'attach_master') list.push(...masterBlockers(l, resolveMaster(l, input)).blockers)
  // 同一个代号只列一遍（档位表没读到的已经在 blockersOf 里）
  if (kind === 'change_price') list.push(...priceStart(l, input).filter((b) => !list.some((x) => x.code === b.code)))
  if (list.length > 0) reject(409, 'work_blocked', `不能做：${list.map((b) => b.detail).join('；')}`, { reasons: list.map((b) => b.code) })
}

/** POST …/operations：落库成排队中，之后按真实时间往前走。调用方先跑过 checkWorkStart、确认过身份。 */
export function sampleStartWork(v: WorkViewer, listingId: number, input: WorkOperationInput): WorkOperation {
  checkWorkStart(v, listingId, input)
  const l = listing(listingId)
  const kind = kindOf(input.kind)
  const t = now()
  const o = op({
    id: nextOpId++,
    listing_id: l.id,
    kind,
    state: 'pending',
    attempts: 0,
    note: normalizeNote(kind, input.note),
    submission_id: input.submission_id ?? null,
    master_item_id: kind === 'attach_master' ? resolveMaster(l, input) : '',
    // 主包的名字先从候选里填上，读到详情后换成详情里的
    master_name: kind === 'attach_master' ? masterBlockers(l, resolveMaster(l, input)).name : '',
    list_digest: kind === 'attach_master' ? (input.list_digest ?? '') : '',
    confirm_name: kind === 'delete' ? (input.confirm_name ?? '') : '',
    appoint_time: kind === 'appoint_online' ? parseAppointTime(input.appoint_time ?? '') : '',
    pass_check: kind === 'self_test' ? input.pass_check === true : null,
    self_test_mode: kind === 'self_test' ? selfTestLabel(input.pass_check === true) : '',
    price_new: kind === 'change_price' ? priceWanted(priceTableOf(l.accountId) ?? [], input.price_rank, input.confirm_price, true) : null,
    lost_acknowledged: kind === 'attach_master' && input.lost_acknowledged === true,
    started_by: v.id,
    started_by_name: v.name,
    created_at: t,
    updated_at: t,
    written_at: null,
    // 示例：星空观测台的提审要排队确认，别的已生效（删除、上架、预约、取消预约见 FIRST_OUTCOME）
    outcome: kind === 'apply_review' && l.id === 111 ? 'queue' : KIND[kind].lifecycle ? lifecycleOutcome(l.id, kind) : 'done',
    clock: { phaseMs: Date.now() },
  })
  allOps().push(o)
  return viewOf(o, v)
}

/** 确认排队之前先回答的拒绝（同 CheckConfirmQueue）。 */
export function checkWorkConfirm(v: WorkViewer, listingId: number, opId: number): void {
  requireOperate(v)
  const o = opOf(listingId, opId)
  if (o.state !== 'queue_confirm' || !KIND[o.kind].queue) reject(409, 'bad_state', '这次作品操作现在不是等确认排队，不能这样操作')
  const wait = confirmAfterOf(o) - now()
  if (wait > 0) reject(409, 'confirm_too_soon', '离第一次请求不到 3 分钟：先在网易的网页上看这件是不是已经在排队 / 审核，过一会儿再确认', { retry_after: wait })
  const l = listing(listingId)
  const list = blockersOf(l, o.kind, o.id)
  if (list.length > 0) reject(409, 'work_blocked', `不能做：${list.map((b) => b.detail).join('；')}`, { reasons: list.map((b) => b.code) })
}

/** POST …/confirm-queue：带 is_check_apply 再发一次（回到排队中）。 */
export function sampleConfirmWorkQueue(v: WorkViewer, listingId: number, opId: number): WorkOperation {
  checkWorkConfirm(v, listingId, opId)
  const o = opOf(listingId, opId)
  Object.assign(o, { state: 'pending', check_apply: true, error_code: '', reason: '', confirmed_by: v.id, confirmed_by_name: v.name, confirmed_at: now(), updated_at: now(), outcome: 'done', clock: { phaseMs: Date.now() } })
  return viewOf(o, v)
}

/** POST …/check：只读核对（同 Check / effect）。 */
export function sampleCheckWork(v: WorkViewer, listingId: number, opId: number): WorkOperation {
  requireOperate(v)
  const o = opOf(listingId, opId)
  const doneMissing = o.kind === 'attach_master' && o.state === 'done' && o.missing.length > 0
  if (o.state !== 'unknown' && o.state !== 'queue_confirm' && !doneMissing) reject(409, 'bad_state', '这次作品操作现在不是结果不明或等确认排队，不能核对')
  if (KIND[o.kind].update) {
    checkAttach(o)
    return viewOf(o, v)
  }
  if (KIND[o.kind].lifecycle) {
    if (o.kind === 'delete' && laggingDeletes().delete(o.listing_id)) deletedListings().add(o.listing_id)
    const e = lifecycleEffect(o)
    o.check = { checked_at: now(), status: e.status, apply_review_time: '', outcome: e.outcome, reason: e.reason, missing: [], ...(o.kind === 'change_price' ? { price: netPriceOf(o.listing_id) } : {}) }
    o.status_after = e.status
    if (o.kind === 'change_price') o.price_after = netPriceOf(o.listing_id)
    if (o.kind === 'appoint_online') o.appoint_online_time_after = appointsOf().get(o.listing_id) ?? ''
    o.updated_at = now()
    return viewOf(o, v)
  }
  const st = selfTestEffect(o)
  if (st) {
    o.check = { checked_at: now(), status: st.status, apply_review_time: '', outcome: st.outcome, reason: st.reason, missing: [] }
    o.status_after = st.status
    o.updated_at = now()
    return viewOf(o, v)
  }
  const s = statusOf(o.listing_id)
  const planned = o.checkPlan.shift()
  let outcome: WorkOperationCheck['outcome']
  let reason: string
  let status = s.status
  let time = s.reviewTime
  if (planned === 'unclear') {
    outcome = 'unclear'
    status = 'self_test'
    reason = `状态从「${sampleStatusLabel(o.status_before)}」变成了「${sampleStatusLabel(status)}」，apply_review_time 没变`
  } else if (planned === 'effective') {
    outcome = 'effective'
    status = 'reviewing'
    time = new Date(now() * 1000).toISOString().replace('Z', '+00:00').replace('.000', '.000000')
    setStatus(o.listing_id, status, time)
    reason = `apply_review_time 变成了 ${time}（状态「${sampleStatusLabel(status)}」）`
  } else {
    const changed = time !== '' && time !== o.apply_review_time_before
    outcome = changed ? 'effective' : status === o.status_before ? 'not_effective' : 'unclear'
    reason = outcome === 'not_effective' ? `状态还是「${sampleStatusLabel(status)}」，apply_review_time 没变` : `状态「${sampleStatusLabel(status)}」，apply_review_time ${time || '没有'}`
  }
  o.check = { checked_at: now(), status, apply_review_time: time, outcome, reason, missing: [] }
  o.status_after = status
  o.apply_review_time_after = time
  o.updated_at = now()
  return viewOf(o, v)
}

/** 挂到主包的核对（同 attachRead）：读主包和这件作品；list_before 里此刻不在主包名单里的放进 missing。 */
function checkAttach(o: OpRecord) {
  const master = netOf(o.master_item_id)
  const ids = new Set(master.slaves.map((x) => x.item_id))
  const gone = o.list_before.filter((x) => x.item_id !== o.item_id && !ids.has(x.item_id))
  // 不见了的分两类：写之前在作品列表里的（少了副包）、写之前就不在的（残留被清掉）
  const missing = gone.filter((x) => x.in_list)
  const residue = gone.filter((x) => !x.in_list)
  // 示例：主包和原有副包变了的照写完时读到的（一直没变回去）
  const related: WorkRelatedChange[] = o.related_changed.map((x) => ({ ...x }))
  const self = netOf(o.item_id)
  const status = statusOf(o.listing_id).status
  let outcome: WorkOperationCheck['outcome'] = 'unclear'
  let reason = `看不出来：这件的 dlc_type 是 "${self.type}"、主包名单里${ids.has(o.item_id) ? '有' : '没有'}它`
  if (ids.has(o.item_id) && self.type === 'slave' && self.master?.item_id === o.master_item_id) {
    outcome = 'effective'
    reason = `挂上了：这件的 dlc_type 是 slave、主包是 ${o.master_item_id}，主包名单里有它（${ids.size} 项）`
  } else if (!ids.has(o.item_id) && self.type === 'off') {
    outcome = 'not_effective'
    reason = '还没挂上：这件的 dlc_type 还是 off，主包名单里没有它'
  }
  o.check = { checked_at: now(), status, apply_review_time: '', outcome, reason, missing, residue_dropped: residue, related_changed: related }
  // 三样照这次读到的改（少了的回来了就清掉）；还没定结论的代号跟着改
  o.missing = missing.map((x) => ({ ...x }))
  o.residue_dropped = residue.map((x) => ({ ...x }))
  if (o.state === 'unknown') {
    if (missing.length > 0) o.error_code = 'slaves_missing'
    else if (related.length > 0) o.error_code = 'related_changed'
  }
  o.status_after = status
  o.updated_at = now()
}

/** 定结论之前先回答的拒绝（同 CheckResolve）。 */
export function checkWorkResolve(v: WorkViewer, listingId: number, opId: number, decision: string, confirmedWeb = false, missingAcknowledged = false): void {
  requireOperate(v)
  if (decision !== 'done' && decision !== 'not_done') reject(400, 'bad_decision', 'decision 是 done（生效了）或 not_done（没生效）')
  const o = opOf(listingId, opId)
  if (o.state !== 'unknown' && o.state !== 'queue_confirm') reject(409, 'bad_state', '这次作品操作现在不能定结论')
  const c = o.check
  if (!c) return reject(409, 'check_required', '先核对（POST …/check）再定结论')
  // 挂到主包少了原有的副包：定结论（生效、没生效都是）要人明说知道少了
  if (o.kind === 'attach_master' && o.missing.length > 0 && !missingAcknowledged) {
    reject(409, 'missing_unacknowledged', `主包名下原有的副包少了：${o.missing.map((x) => `${x.item_name}（${x.item_id}）`).join('、')}。先在网易的网页上补回再核对；要定结论得带 missing_acknowledged: true`, {
      reasons: o.missing.map((x) => x.item_id),
    })
  }
  // 核对看不出来：由人在网易的网页上看过之后定（生效了、没生效都行），离那一次写至少 10 分钟
  if (c.outcome === 'unclear') {
    if (!confirmedWeb) reject(400, 'confirmation_required', `最近一次核对看不出来：${c.reason}。先在网易的网页上看这件作品，再带 confirmed_on_netease_web: true 定结论`)
    const wait = resolveAfterOf(o) - now()
    if (wait > 0) reject(409, 'resolve_too_soon', '离那一次写不到 10 分钟：列表可能还没变，等一会儿再核对、再定', { retry_after: wait })
    return
  }
  if (decision === 'done') {
    if (c.outcome !== 'effective') reject(409, 'check_not_effective', `最近一次核对没显示生效：${c.reason}`)
    return
  }
  const after = resolveAfterOf(o)
  if (c.outcome !== 'not_effective') reject(409, 'check_not_conclusive', `最近一次核对没显示没生效：${c.reason}`)
  if (now() < after) reject(409, 'resolve_too_soon', '离那一次写不到 10 分钟：列表可能还没变，等一会儿再核对', { retry_after: after - now() })
  if (c.checked_at < after) reject(409, 'check_too_early', '核对要在离那一次写 10 分钟之后再做一次')
}

/** POST …/resolve。 */
export function sampleResolveWork(v: WorkViewer, listingId: number, opId: number, decision: string, confirmedWeb = false, missingAcknowledged = false): WorkOperation {
  checkWorkResolve(v, listingId, opId, decision, confirmedWeb, missingAcknowledged)
  const o = opOf(listingId, opId)
  const t = now()
  Object.assign(o, {
    state: decision as WorkOperationState,
    resolution: decision,
    resolved_by: v.id,
    resolved_by_name: v.name,
    resolved_at: t,
    resolved_from: o.error_code,
    error_code: '',
    reason: decision === 'done' ? '人工定结论：生效了' : '人工定结论：没生效',
    finished_at: t,
    updated_at: t,
  })
  if (decision === 'done' && KIND[o.kind].lifecycle) applyLifecycle(o)
  return viewOf(o, v)
}

/** 这份提交资料里要挂的主包（同 SuggestedMaster）：编号和这个账号手机版作品列表里的名字。 */
function suggestedMasterOf(submissionId: number): SlaveRef | null {
  const sub = sampleSubmissionLocks().find((x) => x.id === submissionId)
  if (!sub || !WORK_ID.test(sub.dlc_master)) return null
  return { item_id: sub.dlc_master, item_name: accountList(sub.account_id).get(sub.dlc_master)?.name ?? '' }
}

/** 提交详情里的 work（已传到网易的提交；看的人有 works.operate）。主包 / 副包没随发送写出时另给资料里要挂的主包。 */
export function sampleWorkSummary(v: WorkViewer, listingId: number, submissionId: number | null = null): WorkSummary | undefined {
  if (!v.operate) return undefined
  settle()
  const l = listingOf(listingId)
  if (!l) return undefined
  const s = statusOf(l.id)
  const last = allOps()
    .filter((o) => o.listing_id === l.id)
    .toSorted((a, b) => b.id - a.id)[0]
  return {
    listing_id: l.id,
    item_id: l.itemId,
    status: s.status,
    status_label: sampleStatusLabel(s.status),
    apply_review_time: s.reviewTime,
    appoint_online_time: appointsOf().get(l.id) ?? '',
    can: workCan(l, v),
    last_operation: last ? { id: last.id, kind: last.kind, state: last.state, error_code: last.error_code, created_at: last.created_at, updated_at: last.updated_at } : null,
    deleted_on_netease: deletedOpOf(l.id),
    dlc: dlcStateOf(l.id),
    suggested_master: submissionId !== null && sampleSubmissionLocks().find((x) => x.id === submissionId)?.dlc_not_sent ? suggestedMasterOf(submissionId) : null,
  }
}

// ───────────────────────── 删除、上架、预约上架、取消预约（同 lifecycle.go）─────────────────────────

const BJ = 8 * 3600

/** Unix 秒 → 北京时间「YYYY-MM-DD HH:MM:00」（发给网易的写法）。 */
function bjSend(t: UnixSeconds): string {
  const d = new Date((t + BJ) * 1000).toISOString()
  return `${d.slice(0, 10)} ${d.slice(11, 16)}:00`
}

/** 风灯扩展的预约时刻：后天北京时间 10:00。 */
function WINDLAMP_APPOINT(): string {
  return `${bjSend(NOW + 2 * 24 * 3600).slice(0, 10)} 10:00:00`
}

/** 方块家具取消掉的预约：昨天北京时间 20:00。 */
function TILE_APPOINT(): string {
  return `${bjSend(NOW - 24 * 3600).slice(0, 10)} 20:00:00`
}

/** 星辉矿业发出去的预约：后天北京时间 20:00；网易记成了 21:00。 */
function STAR_APPOINT(): string {
  return `${bjSend(NOW + 2 * 24 * 3600).slice(0, 10)} 20:00:00`
}
function STAR_APPOINT_READ(): string {
  return `${bjSend(NOW + 2 * 24 * 3600).slice(0, 10)} 21:00:00`
}

/** 列表里的预约上架时刻（示例：作品 → 北京时间「YYYY-MM-DD HH:MM:00」）。 */
let appoints: Map<number, string> | null = null
const appointsOf = () =>
  (appoints ??= new Map([
    [221, WINDLAMP_APPOINT()],
    [41, STAR_APPOINT_READ()],
  ]))

/** 示例：详情里同步了电脑版的（上架、预约、改价时提醒；删除不做）。 */
const SYNC_PC: ReadonlySet<number> = new Set([191, 111, 241, 11])

/** 请求里的预约时刻（北京时间「YYYY-MM-DD HH:MM」）→ 发给网易的写法；不对 400 bad_appoint_time（同 ParseAppointTime）。 */
export function parseAppointTime(raw: string): string {
  const m = /^(\d{4})-(\d{2})-(\d{2}) (\d{2}):(\d{2})$/.exec(raw.trim())
  if (!m) return reject(400, 'bad_appoint_time', 'appoint_time 是北京时间 YYYY-MM-DD HH:MM')
  const t = Date.UTC(Number(m[1]), Number(m[2]) - 1, Number(m[3]), Number(m[4]), Number(m[5])) / 1000 - BJ
  if (!Number.isFinite(t) || bjSend(t) !== `${raw.trim()}:00`) return reject(400, 'bad_appoint_time', 'appoint_time 是北京时间 YYYY-MM-DD HH:MM')
  if (t < now() + 10 * 60) reject(400, 'bad_appoint_time', '预约上架的时刻要在 10 分钟之后')
  if (t > now() + 90 * 24 * 3600) reject(400, 'bad_appoint_time', '预约上架的时刻不能超过 90 天之后')
  return `${raw.trim()}:00`
}

/** 要发的正文（删除不带：null）。 */
function lifecycleBody(kind: WorkOperationKind, appoint: string): Record<string, unknown> | null {
  if (kind === 'online') return { op_platform: 'all' }
  if (kind === 'appoint_online') return { appoint_online_time: appoint, op_platform: 'all' }
  if (kind === 'cancel_appoint') return { appoint_online_time: null, op_platform: 'all' }
  return null
}

/** 平台在网易上删掉了这件作品的那次操作（done 的删除）；没有时 null（同 deletedOp）。 */
function deletedOpOf(listingId: number): number | null {
  return (
    allOps()
      .filter((o) => o.listing_id === listingId && o.kind === 'delete' && o.state === 'done')
      .toSorted((a, b) => b.id - a.id)[0]?.id ?? null
  )
}

/** 示例：前置组件（矿灯扩展要核心前置库）。 */
const PREREQUISITES: Readonly<Record<number, SlaveRef[]>> = { 191: [{ item_id: '4620117392846501938', item_name: '核心前置库' }] }

/** 读作品列表和这件作品的详情、按种类判断（同 lifecycleCheck）。 */
function lifecyclePlan(
  l: ListingRecord,
  kind: WorkOperationKind,
  confirmName: string,
  want: WorkPrice | null = null,
  table: readonly WorkPriceRank[] = [],
): { work: WorkPreviewWork | null; reads: string[]; blockers: WorkBlocker[]; price: WorkPrice | null } {
  const reads = ['作品列表']
  const blockers: WorkBlocker[] = []
  const add = (code: string, detail: string) => blockers.push({ code, detail })
  if (l.missing) {
    add('listing_missing', '作品列表里没有这件作品')
    return { work: null, reads, blockers, price: null }
  }
  const status = statusOf(l.id).status
  const c = COMPONENTS.find((x) => x.id === l.componentId)
  const p = c?.platforms.find((x) => x.platform === l.platform)
  reads.push('这件作品的详情')
  const neverListed = (p?.online_time ?? '') === ''
  const realStatus = status === 'online' ? 1 : neverListed ? 99 : 8
  const dlc = netOf(l.itemId)
  const detailPrice = netPriceOf(l.id) ?? { price_type: p?.price_type ?? '', price: p?.price ?? 0, price_rank: null }
  const work: WorkPreviewWork = {
    item_id: l.itemId,
    name: l.name,
    platform: l.platform,
    status,
    item_real_status: realStatus,
    apply_review_time: statusOf(l.id).reviewTime,
    online_time: neverListed ? '' : `${p?.online_time ?? ''}`,
    first_online_time: neverListed ? '' : `${p?.online_time ?? ''}`,
    appoint_online_time: appointsOf().get(l.id) ?? '',
    price_type: detailPrice.price_type,
    price: detailPrice.price,
    price_rank: detailPrice.price_rank,
    dlc_type: dlc.type,
    master_item_id: dlc.type === 'slave' ? (dlc.master?.item_id ?? '') : '',
    slaves: dlc.type === 'master' ? dlc.slaves.length : 0,
    prerequisites: (PREREQUISITES[l.id] ?? []).map((x) => ({ ...x })),
    sync_pc: SYNC_PC.has(l.id),
    detached: null,
  }
  if (kind === 'delete') {
    if (status !== 'init') add('status_not_allowed', `网易上是「${sampleStatusLabel(status)}」：删除只对从未上架的「待提交审核」作品`)
    else if (realStatus !== 99) add('status_not_allowed', `详情里的 item_real_status 不是 99（从未上架）：${realStatus}`)
    if (dlc.type === 'master' && dlc.slaves.length > 0) add('has_slaves', `这件是主包、名下有 ${dlc.slaves.length} 项：删除这一版不做`)
    else if (dlc.type === 'slave') add('is_slave', `这件是副包（主包 ${dlc.master?.item_id ?? ''}）：删掉会在主包的名单里留下残留，先在网易的网页上摘掉`)
    else if (dlc.type === 'off') {
      // 平台挂过它到主包（同 detachedCheck）：这件已经不是副包，再读那个主包——主包不在作品列表里（读详情 404）：主包删了；名单里还有
      // 它就不删；没有了：可以删。预览只给判断（work.detached），真发删除、确认能删时才把那次标成已摘
      const d = dlcStateOf(l.id)
      if (d) {
        reads.push('主包的详情')
        const seen = { operation_id: d.operation_id, master_item_id: d.master_item_id, master_name: d.master_name }
        const master = netOf(d.master_item_id)
        if (!accountList(l.accountId).has(d.master_item_id)) work.detached = { ...seen, how: 'master_gone' }
        else if (master.slaves.some((x) => x.item_id === l.itemId)) {
          add('is_slave', `这件的详情里已经不是副包，但主包「${d.master_name || d.master_item_id}」的名单里还有它（${master.slaves.length} 项）：删掉会在主包的名单里留下残留，先在网易的网页上从主包摘掉`)
        } else work.detached = { ...seen, how: 'not_in_list' }
      }
    }
    if (work.sync_pc) add('has_pc_twin', '这件同步生成了电脑版（sync_pc_flag / relate_item_id）：删了手机版、电脑版那件会怎样没见过，这一版不删')
    if (confirmName !== '' && confirmName !== work.name) add('name_changed', `网易上的名字是「${work.name}」，和确认时输入的不一样`)
  } else if (kind === 'online' || kind === 'appoint_online') {
    if (status !== 'accept') add('status_not_allowed', `网易上是「${sampleStatusLabel(status)}」：${KIND[kind].label}只对「审核通过，待上架」（审核通过、未上架）的作品`)
  } else if (kind === 'cancel_appoint') {
    if (status === 'accept' && work.appoint_online_time === '') add('no_appointment', '审核通过、没有预约上架：没有可取消的')
    else if (status !== 'appoint_online' && status !== 'accept') add('status_not_allowed', `网易上是「${sampleStatusLabel(status)}」、没有预约上架：没有可取消的`)
  } else if (kind === 'change_price') {
    return { work, reads, blockers: [...blockers, ...priceBlockers(l, status, want, table)], price: netPriceOf(l.id) }
  }
  return { work, reads, blockers, price: null }
}

/** 删除、上架、预约、取消预约在后台发之前（同 runLifecycle）：读、判断，不满足就没发出。 */
function startLifecycle(o: OpRecord) {
  const l = listingOf(o.listing_id)
  const t = now()
  if (!l) return
  const table = o.kind === 'change_price' ? priceTableOf(l.accountId) : []
  const plan = lifecyclePlan(l, o.kind, o.confirm_name, o.price_new, table ?? [])
  if (o.kind === 'change_price' && table === null) plan.blockers.unshift({ code: 'price_options_unavailable', detail: '定价档位（表单配置）太旧了，现读一次没读成：确认不了档位表，不改价' })
  if (o.kind === 'appoint_online' && o.appoint_time !== '' && appointUnix(o.appoint_time) <= t) {
    plan.blockers.push({ code: 'appoint_time_passed', detail: '预约的时刻已经过了：重新发起' })
  }
  const first = plan.blockers[0]
  if (first) {
    Object.assign(o, { state: 'failed', error_code: first.code, reason: `${plan.blockers.map((b) => b.detail).join('；')}（没发）`, finished_at: t, updated_at: t, clock: null })
    return
  }
  // 删除：平台挂过、读到已不在主包名下的，确认能删、真发之前才把那次挂到主包标成已摘（同 markDetached）
  if (o.kind === 'delete' && plan.work?.detached) detachedOps().add(plan.work.detached.operation_id)
  Object.assign(o, {
    state: 'writing',
    attempts: 1,
    request: o.kind === 'change_price' && o.price_new ? priceBody(o.price_new) : lifecycleBody(o.kind, o.appoint_time),
    price_before: o.kind === 'change_price' ? plan.price : null,
    status_before: plan.work?.status ?? '',
    apply_review_time_before: plan.work?.apply_review_time ?? '',
    item_real_status_before: plan.work?.item_real_status ?? null,
    appoint_online_time_before: plan.work?.appoint_online_time ?? '',
    written_at: t,
    updated_at: t,
    clock: { phaseMs: Date.now() },
  })
}

const appointUnix = (send: string) => {
  const m = /^(\d{4})-(\d{2})-(\d{2}) (\d{2}):(\d{2})/.exec(send)
  return m ? Date.UTC(Number(m[1]), Number(m[2]) - 1, Number(m[3]), Number(m[4]), Number(m[5])) / 1000 - BJ : 0
}

/** 示例：这次页面里第一次发起时怎么演（之后都照常已生效）。 */
const FIRST_OUTCOME: Readonly<Record<string, OpRecord['outcome']>> = {
  // 测试作品 · 草稿：删除结果不明（网易其实删掉了，作品列表晚一步才反映）
  '211:delete': 'unknown',
  // 雪灯扩展：取消预约第一次被网易拒绝
  '201:cancel_appoint': 'rejected',
}
let firstUsed: Set<string> | null = null

/** 这一次发起的删除、上架、预约、取消预约怎么演。 */
function lifecycleOutcome(listingId: number, kind: WorkOperationKind): OpRecord['outcome'] {
  const key = `${listingId}:${kind}`
  firstUsed ??= new Set()
  const planned = FIRST_OUTCOME[key]
  if (!planned || firstUsed.has(key)) return 'done'
  firstUsed.add(key)
  return planned
}

/** 删除结果不明、网易其实删掉了的：下一次读作品列表才看不到它。 */
let lagging: Set<number> | null = null
const laggingDeletes = () => (lagging ??= new Set())

const REJECT_MSG: Readonly<Record<string, string>> = {
  change_price: '价格调整过于频繁',
  online: '作品当前状态不能上架',
  appoint_online: '定时上架时间不合法',
  cancel_appoint: '作品当前没有定时上架',
  delete: '作品当前状态不能删除',
}

/** 生效了：网易那边的状态跟着变（写完读到的、定结论生效了之后下一次读到的）。 */
function applyLifecycle(o: OpRecord) {
  const s = statusOf(o.listing_id)
  if (o.kind === 'delete') deletedListings().add(o.listing_id)
  else if (o.kind === 'online') {
    setStatus(o.listing_id, 'online', s.reviewTime)
    appointsOf().delete(o.listing_id)
  } else if (o.kind === 'appoint_online') {
    setStatus(o.listing_id, 'appoint_online', s.reviewTime)
    appointsOf().set(o.listing_id, o.appoint_time)
  } else if (o.kind === 'cancel_appoint') {
    // 取消预约之后被上架了的（unexpected_online）照旧在架
    if (s.status !== 'online') setStatus(o.listing_id, 'accept', s.reviewTime)
    appointsOf().delete(o.listing_id)
  } else if (o.kind === 'change_price' && o.price_new) {
    netPricesOf().set(o.listing_id, { ...o.price_new })
  }
}

/** 写的结果（示例照 outcome 演：done 生效了、rejected 网易拒绝、unknown 结果不明）；生效了改作品的状态。 */
function finishLifecycle(o: OpRecord) {
  const t = now()
  o.clock = null
  o.updated_at = t
  o.http_status = 200
  if (o.outcome === 'rejected') {
    Object.assign(o, { state: 'rejected', netease_status: 'fail', netease_msg: REJECT_MSG[o.kind] ?? '', error_code: 'netease_rejected', reason: '网易拒绝了（作品没被改动）', finished_at: t })
    return
  }
  if (o.outcome === 'unknown' && o.kind === 'delete') {
    laggingDeletes().add(o.listing_id)
    Object.assign(o, { state: 'unknown', netease_status: 'ok', error_code: 'not_reflected', reason: `网易回了 ok，但作品列表里还没看到变化（列表里还有它，状态还是「${sampleStatusLabel(o.status_before)}」）：先核对` })
    return
  }
  if (o.outcome === 'unknown') {
    Object.assign(o, { state: 'unknown', http_status: null, error_code: 'write_unknown', reason: '不知道网易生效没有（请求超时）：没有自动重发，先核对' })
    return
  }
  applyLifecycle(o)
  const e = lifecycleEffect(o)
  Object.assign(o, { state: 'done', netease_status: 'ok', netease_msg: '', error_code: '', reason: e.reason, status_after: e.status, finished_at: t })
  if (o.kind === 'appoint_online') o.appoint_online_time_after = appointsOf().get(o.listing_id) ?? ''
  if (o.kind === 'change_price') o.price_after = netPriceOf(o.listing_id)
}

/** 读作品列表，判断这一次生效了没有（同 lifecycleEffect）。 */
function lifecycleEffect(o: OpRecord): { outcome: WorkOperationCheck['outcome']; reason: string; status: string } {
  const l = listingOf(o.listing_id)
  if (!l || l.missing) {
    return o.kind === 'delete' ? { outcome: 'effective', reason: '作品列表里已经没有它了', status: '' } : { outcome: 'unclear', reason: '网易的作品列表里没有这件作品', status: '' }
  }
  const status = statusOf(l.id).status
  const appoint = appointsOf().get(l.id) ?? ''
  const before = o.status_before
  const label = sampleStatusLabel
  if (o.kind === 'change_price') return { ...judgePrice(o, netPriceOf(l.id)), status }
  switch (o.kind) {
    case 'delete':
      if (status === before) return { outcome: 'not_effective', reason: `列表里还有它，状态还是「${label(status)}」`, status }
      break
    case 'online':
      if (status === 'online') return { outcome: 'effective', reason: `上架了：状态是「${label(status)}」`, status }
      if (status === before) return { outcome: 'not_effective', reason: `状态还是「${label(status)}」`, status }
      break
    case 'appoint_online':
      if (appoint !== '' && appoint !== o.appoint_time) return { outcome: 'unclear', reason: `预约时刻对不上：列表里的预约时刻是 ${appoint}，发出去的是 ${o.appoint_time}`, status }
      if (appoint === o.appoint_time || status === 'appoint_online') return { outcome: 'effective', reason: `预约上了：appoint_online_time 是 ${appoint}，状态「${label(status)}」`, status }
      if (status === before && appoint === o.appoint_online_time_before) return { outcome: 'not_effective', reason: `状态还是「${label(status)}」，appoint_online_time 没变`, status }
      break
    case 'cancel_appoint':
      if (status === 'online') return { outcome: 'unclear', reason: `取消预约之后上架了：取消预约之后作品的状态是「${label(status)}」：网易可能已经按预约上架了`, status }
      if (appoint === '' && status !== 'appoint_online') return { outcome: 'effective', reason: `预约取消了：没有 appoint_online_time，状态「${label(status)}」`, status }
      if (status === before && appoint === o.appoint_online_time_before) return { outcome: 'not_effective', reason: `预约还在（${appoint}）`, status }
      break
  }
  return { outcome: 'unclear', reason: `状态从「${label(before)}」变成了「${label(status)}」：看不出来`, status }
}

/** 这几种没有实证的写法（同 lifecycleUnverified）。 */
function lifecycleUnverified(kind: WorkOperationKind): WorkUnverified[] {
  switch (kind) {
    case 'delete':
      return [
        {
          key: '删除之后平台这边',
          how: '网易接受后读一次完整的作品列表：它不在了才算 done；上架项照"作品从列表里消失"记 missing_since（流水、组件、提交都不删）',
          basis: '删除本身 W1 真机核实过（DELETE items/categories/pe/{作品}，init 的测试作品删除成功、删完列表里没有它）；删完之后列表多久反映没量过',
          check: '删完看作品列表里没有它、组件页这个平台标"已从网易消失"',
        },
      ]
    case 'online':
      return [
        {
          key: 'online 的正文',
          how: 'PUT items/categories/pe/{作品}/online，正文 {"op_platform": "all"}',
          basis: 'MCDevManager ResourceApi.kt L89-93、WorkReviewDTOs.kt L16-17（op_platform 默认 all，注释说依据开放平台文档第 6 节）；mcdev_income resource_commands.dart 发 {}（changeResourceStatus 的空 payload）；两份都只在 accept 时给上架；真机没发过',
          check: '发完读列表：状态变成 online（或详情 item_real_status 变成 1）；被拒时看 errors；同步了电脑版的作品看电脑版那件跟着上没上',
        },
      ]
    case 'appoint_online':
      return [
        {
          key: 'appoint_online 的正文与时刻',
          how: 'PUT items/categories/pe/{作品}/appoint_online，正文 {"appoint_online_time": "YYYY-MM-DD HH:MM:00"（北京时间）, "op_platform": "all"}；时刻至少 10 分钟之后、不超过 90 天',
          basis: 'MCDevManager WorkManageUseCase.kt L72-84（格式 YYYY-MM-DD HH:mm:ss，带 op_platform all）；mcdev_income resource_commands.dart L142-155、resource_dialog.dart（本机时间 yyyy-MM-dd HH:mm:00，只要求在将来，不带 op_platform）；上限两份都没有，90 天是平台定的；真机没发过',
          check: '发完读列表：appoint_online_time 是发出去的时刻（列表里的写法没见过），或者状态变成 appoint_online；到点之后看有没有自己上架',
        },
      ]
    case 'change_price':
      return PRICE_UNVERIFIED()
    case 'cancel_appoint':
      return [
        {
          key: '取消预约',
          how: 'PUT items/categories/pe/{作品}/appoint_online，正文 {"appoint_online_time": null, "op_platform": "all"}',
          basis: '两份参考实现都用 appoint_online_time: null 取消（mcdev_income 在状态 appoint_online 时给"取消定时上架"，resource_workflow.dart L409）；真机没发过',
          check: '发完读列表：appoint_online_time 空了、状态回到 accept',
        },
      ]
  }
  return []
}

/** 平台记着 itemId 是别的网易账号（不是 accountId）的作品时那个账号的名字；没有时空串（同 otherAccountOf）。 */
function otherAccountOf(accountId: number, itemId: string): string {
  for (const c of COMPONENTS) {
    if (c.account_id !== accountId && c.platforms.some((p) => p.item_id === itemId)) return accountLabel(c.account_id)
  }
  return ''
}

// ───────────────────────── 改价（同 selftest_price.go）─────────────────────────

/**
 * 网易上这件作品详情里的定价（改价读的；生效了跟着变）：齿轮工坊 600 钻石（档位 1：能改成 300 或 1000）、矿灯扩展 2000 钻石（档位 3：
 * 按价格排它两边都隔着别的档，没有能直接改到的相邻档；上架之后才能改价）、田园厨房（上一次改价之后档位对不上）、旅行背包 600 钻石。
 * 没列的取组件记的定价。
 */
let netPrices: Map<number, WorkPrice> | null = null
const netPricesOf = () =>
  (netPrices ??= new Map([
    [11, { price_type: 'diamond', price: 600, price_rank: 1 }],
    [191, { price_type: 'diamond', price: 2000, price_rank: 3 }],
    [21, { price_type: 'diamond', price: 1600, price_rank: 7 }],
    [31, { price_type: 'diamond', price: 600, price_rank: 1 }],
  ]))

/** 详情里的定价：列了的照列的，没列的取组件记的（钻石的按价格找档位，找不到时 null）。 */
function netPriceOf(listingId: number): WorkPrice | null {
  const hit = netPricesOf().get(listingId)
  if (hit) return { ...hit }
  return null
}

/** 平台记的定价（组件这个平台记的 price_type、price）。 */
function recordedPriceOf(l: ListingRecord): { price_type: string; price: number } {
  const p = COMPONENTS.find((c) => c.id === l.componentId)?.platforms.find((x) => x.platform === l.platform)
  return { price_type: p?.price_type ?? '', price: p?.price ?? 0 }
}

/**
 * 示例：详情里网易自己的折扣活动、促销、联合活动的键（同 promotionKeys）。没有活动时是 discount_activity_status "init"、
 * is_in_promotion_application false、is_joint_activity false、activity_only false、pe_activity_coupon []（真机 2026-12-10 读到的样子）；
 * 矿灯扩展在联合活动里（is_joint_activity true）。
 */
const PROMOTIONS: Readonly<Record<number, { key: string; raw: string }>> = { 191: { key: 'is_joint_activity', raw: 'true' } }

/** 定价档位表没读到时的那一句。 */
const PRICE_TABLE_MISSING = '这个网易账号的定价档位（表单配置）还没读到：等平台读到之后再改价'

/** 这个账号钻石定价的档位（表单配置，按 price 升序）；账号 3 还没读到时 null。 */
function priceTableOf(accountId: number): WorkPriceRank[] | null {
  if (accountId === 3) return null
  return sampleFormOptions(NOW - 5 * 3600).price_ranks.map((r) => ({ ...r }))
}

const priceText = (p: WorkPrice) => (p.price_type === 'diamond' ? `${p.price} 钻石（档位 ${p.price_rank}）` : `${p.price_type} ${p.price}（档位 ${p.price_rank}）`)
const priceBody = (p: WorkPrice) => ({ price: p.price, price_rank: p.price_rank, price_type: p.price_type })
const rankPrice = (table: readonly WorkPriceRank[], rank: number) => table.find((r) => r.rank === rank)?.price ?? null

/** 两种口径（下标差 1；按价格排好之后紧挨着、中间没有别的档）都相邻（同 adjacentRanks）。 */
function adjacentRanks(table: readonly WorkPriceRank[], cur: number, want: number): boolean {
  if (Math.abs(want - cur) !== 1) return false
  const pc = rankPrice(table, cur)
  const pw = rankPrice(table, want)
  if (pc === null || pw === null || pc === pw) return false
  const lo = Math.min(pc, pw)
  const hi = Math.max(pc, pw)
  return !table.some((r) => r.price > lo && r.price < hi)
}

/** 此刻能改成的（同 priceChoices）：按钻石数从低到高。 */
function priceChoices(table: readonly WorkPriceRank[], cur: number): WorkPrice[] {
  return table
    .filter((r) => adjacentRanks(table, cur, r.rank))
    .map((r) => ({ price_type: 'diamond', price: r.price, price_rank: r.rank }))
    .toSorted((a, b) => a.price - b.price)
}

/** 现价 → 要改成的（同 priceStepBlockers）。 */
function priceStepBlockers(cur: WorkPrice | null, want: WorkPrice | null, table: readonly WorkPriceRank[]): WorkBlocker[] {
  if (!cur || !want || cur.price_type !== 'diamond') return []
  const p = rankPrice(table, cur.price_rank)
  if (p !== cur.price) {
    const text = p === null ? `现价 ${priceText(cur)} 和平台的档位表对不上（表里没有档位 ${cur.price_rank}）` : `现价 ${priceText(cur)} 和平台的档位表对不上（表里档位 ${cur.price_rank} 是 ${p} 钻石）`
    return [{ code: 'price_table_mismatch', detail: `${text}：档位表可能旧了，不改价` }]
  }
  if (want.price_rank === cur.price_rank && want.price === cur.price) return [{ code: 'price_unchanged', detail: `现价就是 ${priceText(cur)}：不用改` }]
  if (!adjacentRanks(table, cur.price_rank, want.price_rank)) {
    return [{ code: 'price_step_too_large', detail: `一次只能调一档：现在是 ${priceText(cur)}，要改成 ${priceText(want)}——这两档按价格 / 按档位不都相邻（平台只放行两种口径都相邻的）` }]
  }
  return []
}

/** 读列表和详情之后的判断（同 priceBlockers）：状态、定价方式、折扣与活动、渠道价、档位。 */
function priceBlockers(l: ListingRecord, status: string, want: WorkPrice | null, table: readonly WorkPriceRank[]): WorkBlocker[] {
  const out: WorkBlocker[] = []
  const add = (code: string, detail: string) => out.push({ code, detail })
  if (status !== 'online') add('status_not_allowed', `网易上是「${sampleStatusLabel(status)}」：改价只对「已上架」的作品`)
  const cur = netPriceOf(l.id)
  if (!cur) add('price_shape_unknown', '详情里的定价读不出（price_type、price、price_rank 不全）')
  else if (cur.price_type !== 'diamond') add('price_type_fixed', `网易上的定价方式是「${cur.price_type}」：只改钻石定价的档位，免费的不改价，也不改成免费`)
  const promo = PROMOTIONS[l.id]
  if (promo) add('has_discount', `详情里的 ${promo.key} 是 ${promo.raw}：网易自己的折扣活动、促销、联合活动期间不改价（会怎样没见过）`)
  out.push(...priceStepBlockers(cur, want, table))
  return out
}

/** 改价请求里的档位、确认的钻石数 → 要发的定价（同 priceWanted；预览时 needConfirm 为假）。400 bad_price、bad_confirm_price。 */
function priceWanted(table: readonly WorkPriceRank[], rank: number | undefined, confirm: number | undefined, needConfirm: boolean): WorkPrice | null {
  if (rank === undefined) return needConfirm ? reject(400, 'bad_price', '改价要带 price_rank（新的钻石档位）') : null
  const hit = table.find((r) => r.rank === rank)
  if (!hit) return reject(400, 'bad_price', `没有档位 ${rank}：钻石定价的档位见预览的 price_ranks`)
  if (confirm === undefined && needConfirm) return reject(400, 'bad_confirm_price', '改价要带 confirm_price（新价的钻石数）')
  if (confirm !== undefined && confirm !== hit.price) return reject(400, 'bad_confirm_price', `confirm_price 是 ${confirm}，档位 ${hit.rank} 是 ${hit.price} 钻石：看清档位再确认`)
  return { price_type: 'diamond', price: hit.price, price_rank: hit.rank }
}

/** 发起时（同 startPrecheck 的改价那段）：档位表没读到挡；按平台记的现价对得上表里某一档时先看一次档位。 */
function priceStart(l: ListingRecord, input: { price_rank?: number; confirm_price?: number }): WorkBlocker[] {
  const table = priceTableOf(l.accountId)
  if (!table) return [{ code: 'price_options_unavailable', detail: PRICE_TABLE_MISSING }]
  const want = priceWanted(table, input.price_rank, input.confirm_price, true)
  const recorded = recordedPriceOf(l)
  const at = recorded.price_type === 'diamond' ? table.find((r) => r.price === recorded.price) : undefined
  return at ? priceStepBlockers({ price_type: 'diamond', price: at.price, price_rank: at.rank }, want, table) : []
}

const PRICE_COOLDOWN = 24 * 3600
const PRICE_QUOTA = 3
const PRICE_WINDOW = 30 * 24 * 3600

/** Unix 秒 → 北京时间「MM-DD HH:MM」。 */
function bjClock(t: UnixSeconds): string {
  const d = new Date((t + BJ) * 1000).toISOString()
  return `${d.slice(5, 10)} ${d.slice(11, 16)}`
}

/** 改价的规矩和这件作品平台记得的改价（同 priceRules）：24 小时内做成过、近 30 天做成了 3 次的挡住。self 是这一次（不算）。 */
function priceRulesOf(listingId: number, self = 0): { rules: WorkPriceRules; blockers: WorkBlocker[] } {
  const t = now()
  const times = allOps()
    .filter((o) => o.listing_id === listingId && o.kind === 'change_price' && o.state === 'done' && o.id !== self)
    .map((o) => o.written_at ?? o.finished_at ?? o.updated_at)
    .toSorted((a, b) => b - a)
  const rules: WorkPriceRules = {
    cooldown_hours: 24,
    quota: PRICE_QUOTA,
    quota_days: 30,
    last_changed_at: times[0] ?? null,
    changes_30d: times.filter((x) => x > t - PRICE_WINDOW).length,
    next_allowed_at: null,
    warning: '改价后至少 24 小时不能改回（网易的定价设置：改后 24 小时才能再改，30 天最多 3 次）',
    basis: '网易的定价设置（2026-12-10 只读核实）：adjust_price_tip「快速修改价格功能只能修改上架临近价格档位，并免除审核，修改调整后24小时后才可以再次修改」，price_rank_change_cd_count 3、price_rank_change_cd_day 30',
    platform_only_note: '平台只数得到自己做成的改价；在网易网页上改的不知道，网易拒绝时原文照给',
    adjust_tip: '',
  }
  const blockers: WorkBlocker[] = []
  let next = 0
  const last = times[0]
  if (last !== undefined && t < last + PRICE_COOLDOWN) {
    next = last + PRICE_COOLDOWN
    blockers.push({ code: 'price_cooldown', detail: `平台 ${bjClock(last)} 做成过一次改价：网易的定价设置说改后 24 小时才能再改，最早 ${bjClock(next)}` })
  }
  const third = times[PRICE_QUOTA - 1]
  if (rules.changes_30d >= PRICE_QUOTA && third !== undefined) {
    const until = third + PRICE_WINDOW
    next = Math.max(next, until)
    blockers.push({ code: 'price_quota', detail: `近 30 天平台做成了 ${rules.changes_30d} 次改价：网易的定价设置说 30 天最多 ${PRICE_QUOTA} 次，最早 ${bjClock(until)}` })
  }
  if (next > 0) rules.next_allowed_at = next
  return { rules, blockers }
}

/** 改价写完（或核对时）按详情判断（同 judgePrice）。 */
const samePrice = (a: WorkPrice | null, b: WorkPrice | null) => a !== null && b !== null && a.price_type === b.price_type && a.price === b.price && a.price_rank === b.price_rank

function judgePrice(o: OpRecord, after: WorkPrice | null): { outcome: WorkOperationCheck['outcome']; reason: string } {
  if (!after) return { outcome: 'unclear', reason: '详情里的定价读不出' }
  if (samePrice(after, o.price_new)) return { outcome: 'effective', reason: `定价是 ${priceText(after)}` }
  if (samePrice(after, o.price_before)) return { outcome: 'not_effective', reason: `定价还是 ${priceText(after)}` }
  return { outcome: 'unclear', reason: `价格对不上：读到 ${priceText(after)}${o.price_new ? `，发出去的是 ${priceText(o.price_new)}` : ''}` }
}

/** 改价的预览（同 previewLifecycle 的改价那段）：读列表和详情，给现价、能改成的、规矩；带了档位时给要改成的和正文。 */
function pricePreview(l: ListingRecord, out: WorkPreview, input: { price_rank?: number; confirm_price?: number }): WorkPreview {
  const table = priceTableOf(l.accountId)
  const blockers = [...out.blockers]
  let want: WorkPrice | null = null
  if (!table) {
    if (!blockers.some((b) => b.code === 'price_options_unavailable')) blockers.push({ code: 'price_options_unavailable', detail: PRICE_TABLE_MISSING })
  } else want = priceWanted(table, input.price_rank, input.confirm_price, false)
  const plan = lifecyclePlan(l, 'change_price', '', want, table ?? [])
  const cur = plan.price
  const choices = table && cur && cur.price_type === 'diamond' && rankPrice(table, cur.price_rank) === cur.price ? priceChoices(table, cur.price_rank) : []
  return {
    ...out,
    body: want ? priceBody(want) : null,
    reads: plan.reads,
    work: plan.work,
    // 刚读到的和按平台记的判出同一个代号：只留刚读到的那一条
    blockers: [...blockers.filter((b) => !plan.blockers.some((x) => x.code === b.code)), ...plan.blockers],
    price_new: want,
    price_ranks: table ?? [],
    price_choices: choices,
    price_rules: { ...priceRulesOf(l.id).rules, adjust_tip: table ? ADJUST_TIP : '' },
  }
}

/** 定价设置里 adjust_price_tip 去掉 HTML 之后的纯文字（同真机 2026-12-10 读到的原文）。 */
const ADJUST_TIP = '快速修改价格功能只能修改上架临近价格档位，并免除审核，修改调整后24小时后才可以再次修改'

/** 改价没有实证的写法（同 selfTestPriceUnverified 的改价那段）。 */
function PRICE_UNVERIFIED(): WorkUnverified[] {
  return [
    {
      key: 'change_price 的方法与正文',
      how: 'POST items/categories/pe/{作品}/change_price，正文 {"price": 钻石数, "price_rank": 档位, "price_type": "diamond"}',
      basis: 'MCDevManager ResourceApi.kt L101-105、ChangePriceDTO.kt（POST，price、price_rank、price_type）、WorkManageViewModel.kt adjustPrice（只对已上架、不免费的，price_type 保持原来的）；mcdev_income resource_commands.dart _pricePayload、resource_api.dart resourcePostAction（POST，只对已上架、diamond / point 的）；真机没发过',
      check: '发完读详情：price_type、price、price_rank 都是发出去的；状态变没变（改价要不要重新审核没见过）；被拒时看 errors',
    },
    {
      key: '一次只能调一档（相邻的口径）',
      how: '只放行两种口径都相邻的档：下标差 1，并且按钻石数排好之后紧挨着（中间没有别的档）；别的不发（price_step_too_large）。预览的 price_choices 只给这样的档',
      basis: '网易的定价设置 adjust_price_tip「快速改价只能改到相邻的价格档位」，没说按下标还是按价格；真机的档位表不按价格排（300、600、1000、2000、5000、10000、20000、1300、1600、3000、4000），只按下标会把 20000 → 1300 当一档（r19 H1）；mcdev_income 按下标（ResourcePriceSettings.choices），MCDevManager 不限。两种口径都没核实，平台取交集',
      check: '网易要是只按其中一种口径，以后放开另一种',
    },
    {
      key: '档位表',
      how: '写之前用的档位表要在 24 小时之内读到过，太旧就现读一次（读请求）；刚读的详情里现价要等于表里那一档的钻石数、要改成的那一档的钻石数要还是发起时确认的，对不上不发（price_table_mismatch）',
      basis: '档位表是平台缓存的表单配置（internal/formconfig，24 小时读一次），不是刚读的（r19 M2）',
      check: '遇到 price_table_mismatch 时看详情里的 price、price_rank 和定价设置的原文',
    },
    {
      key: '限时折扣、折扣活动、促销、联合活动、渠道价',
      how: '详情里没有 discount 键、或有还没结束的限时折扣（end_at 不早于此刻；还没开始的段也算）、discount_activity_status 不是 "init"（或空串、"0"、0、false、null）、is_in_promotion_application 为真（这两个键没有、形状认不出也不发）、is_joint_activity / activity_only 为真、pe_activity_coupon 不是空数组（这三个缺了不挡）、开了渠道价（other_channel_price 不为 0，或 channel_price_rank 不为负；两个键都没有就是没开）的不改价',
      basis: '2026-12-10 用 neprobe 0.8.8 --works-price 只读 5 件在架手机版 add-ons（data\\neprobe-works-20261210-052316.txt）：discount_activity_status 都是 "init"、is_in_promotion_application 都是 false、is_joint_activity 和 activity_only 都是 false、pe_activity_coupon 都是空数组、other_channel_price / channel_price_rank 都没有这个键；discount 是数组，一件有一段（begin_at / end_at 是 Unix 秒）。别的取值（活动进行中是什么样）没见过；两份参考实现改价时都不看这些',
      check: '遇到挡住的作品时看详情里这几个键的原文',
    },
    {
      key: '改价的冷却与次数',
      how: '平台 24 小时内做成过改价的不发（price_cooldown），近 30 天平台已经做成 3 次的不发（price_quota），都带最早可以再改的时刻；在网易网页上改的平台不知道，网易拒绝时原文照给。写完读到的状态和写之前不一样时标 status_changed（设置说免审核）',
      basis: '网易的定价设置（2026-12-10 neprobe 0.8.8 --works-price 读到的原文，data\\neprobe-works-20261210-052316.txt；2026-12-09 也读到过）：adjust_price_tip「快速修改价格功能只能修改上架临近价格档位，并免除审核，修改调整后24小时后才可以再次修改」，price_rank_change_cd_count "3"、price_rank_change_cd_day "30"——看着是 30 天最多 3 次，计数从什么时候起算没核实',
      check: '第一次真改价时看网易的回复、改完的状态；改完 24 小时之内网页上的改价按钮是不是灰的',
    },
    {
      key: '同步了电脑版的作品',
      how: '照样只改手机版这一件；电脑版的价格跟不跟着变没见过',
      basis: '两份参考实现改价都只发手机版的路径（mcdev_income 的 comp 另有一套，平台不做）',
      check: '改完看电脑版那件的价格',
    },
  ]
}

// ───────────────────────── 审核状态与审核意见（同 internal/reviews、works/review.go）─────────────────────────

/** 一轮给看的人的样子：意见原文只给能看的人，别人只知道有。 */
function roundView(r: RoundSeed, show: boolean): WorkReviewRound {
  const has = (r.feedback ?? '').trim() !== ''
  const at = r.op_time ? utc(r.op_time) : Number.NaN
  return {
    ...r,
    status_label: sampleStatusLabel(r.status) || r.status,
    op_at: Number.isFinite(at) ? at : null,
    has_feedback: has,
    feedback: has && show ? r.feedback : null,
    feedback_hidden: has && !show,
  }
}

/** 组件的负责人（成员编号）；没有时 null。 */
function ownerOf(l: ListingRecord): number | null {
  return COMPONENTS.find((c) => c.id === l.componentId)?.owner_member_id ?? null
}

/** 看的人能不能看、能不能看意见原文（同 getReview）：都没有的先回答 403，不透露作品在不在。 */
function reviewAccess(v: WorkViewer, listingId: number): { l: ListingRecord; show: boolean } {
  if (!v.operate && !v.items && (v.memberId ?? null) === null) reject(403, 'forbidden', '没有权限执行此操作')
  // 没有 items.view、works.operate 的（只可能是负责人）：作品不存在和不是负责人一样回 403，不透露作品在不在
  const l = listingOf(listingId) ?? (v.operate || v.items ? reject(404, 'not_found', '没有这件作品') : reject(403, 'forbidden', '没有权限执行此操作'))
  const owner = ownerOf(l)
  const isOwner = owner !== null && (v.memberId ?? null) === owner
  if (!v.operate && !isOwner && !v.items) reject(403, 'forbidden', '没有权限执行此操作')
  return { l, show: v.operate || isOwner }
}

function reviewOf(l: ListingRecord, show: boolean): WorkReview {
  const s = statusOf(l.id)
  const seed = reviewSeedOf(l.id)
  const [latest, ...previous] = seed.rounds
  return {
    listing_id: l.id,
    status: s.status,
    status_label: sampleStatusLabel(s.status) || s.status,
    apply_review_time: s.reviewTime,
    latest: latest ? roundView(latest, show) : null,
    previous: previous.slice(0, 20).map((r) => roundView(r, show)),
    fetched_at: seed.fetchedAt,
    fetch_outcome: seed.outcome,
    can_view_feedback: show,
  }
}

/** GET /api/works/{listing_id}/review。 */
export function sampleWorkReview(v: WorkViewer, listingId: number): WorkReview {
  const { l, show } = reviewAccess(v, listingId)
  return reviewOf(l, show)
}

/** 每件作品最近几次刷新的时刻（每分钟最多 2 次）。 */
let refreshed: Map<number, UnixSeconds[]> | null = null

/** POST …/review/refresh：读一次网易（示例：照平台记的状态把这一轮再看一遍；账号 3 没有凭据读不成，记成没读成）。 */
export function sampleRefreshWorkReview(v: WorkViewer, listingId: number): WorkReview {
  requireOperate(v)
  const l = listingOf(listingId) ?? reject(404, 'not_found', '没有这件作品')
  const t = now()
  refreshed ??= new Map()
  const kept = (refreshed.get(l.id) ?? []).filter((x) => x > t - 60)
  const oldest = kept[0]
  if (kept.length >= 2 && oldest !== undefined) reject(429, 'review_refresh_too_often', '这件作品 60 秒内最多刷新 2 次：过一会儿再刷新', { retry_after: Math.max(1, oldest + 60 - t) })
  refreshed.set(l.id, [...kept, t])
  const seed = reviewSeedOf(l.id)
  seed.fetchedAt = t
  if (l.accountId === 3) {
    seed.outcome = 'failed'
    reject(409, 'netease_unavailable', '网易账号 3 没有登录凭据：读不了')
  }
  const s = statusOf(l.id)
  if (s.reviewTime === '') {
    seed.outcome = 'none'
    return reviewOf(l, true)
  }
  seed.outcome = 'ok'
  const cur = seed.rounds[0]
  if (cur && cur.apply_review_time === s.reviewTime) Object.assign(cur, { status: s.status, source: 'refresh', last_seen_at: t })
  else seed.rounds.unshift(reviewRound({ apply_review_time: s.reviewTime, status: s.status, op_time: '', pack_error_code: null, feedback: null, source: 'refresh', first_seen_at: t, last_seen_at: t }))
  return reviewOf(l, true)
}

/** 作品操作列表里最近一轮的摘要（同 reviews.Latest）；没有时 null。 */
function reviewBriefOf(listingId: number): WorkReviewBrief | null {
  const r = reviewSeedOf(listingId).rounds[0]
  if (!r) return null
  const { apply_review_time, status, status_label, op_time, op_at, pack_error_code, has_feedback, last_seen_at, inferred } = roundView(r, false)
  return { apply_review_time, status, status_label, op_time, op_at, pack_error_code, has_feedback, last_seen_at, inferred }
}

/** 审核驳回超过这么久没人处理才算（同 RejectedIdleAfter）。 */
const REJECTED_IDLE = 24 * 3600

/**
 * 审核驳回未处理（同 ReviewRejectedIdle）：列表里是驳回、最近一轮驳回（反馈的时刻，不晚于最后一次看到；认不出时第一次看到这一轮的
 * 时刻，a2c27d0）超过 24 小时，之后没有新的提审 / 自测（失败、被拒、没生效的不算）、也没有这件作品新的提交（撤销的不算）；账号停用的、
 * 删掉了的、从作品列表消失了的不算。带组件的负责人，按看到驳回的先后。
 */
export function sampleReviewStops(t: UnixSeconds): { listing_id: number; at: UnixSeconds; owner: number | null }[] {
  const out: { listing_id: number; at: UnixSeconds; owner: number | null }[] = []
  for (const id of reviewListingIds()) {
    const l = listingOf(id)
    const latest = reviewSeedOf(id).rounds[0]
    if (!l || l.missing || deletedOpOf(id) !== null || statusOf(id).status !== 'reject' || latest?.status !== 'reject') continue
    if (!(ACCOUNTS.find((a) => a.id === l.accountId)?.is_active ?? false)) continue
    const seen = latest.op_time ? utc(latest.op_time) : Number.NaN
    const at = Number.isFinite(seen) ? Math.min(seen, latest.last_seen_at) : latest.first_seen_at
    if (at > t - REJECTED_IDLE) continue
    const reviewed = allOps().some((o) => o.listing_id === id && (o.kind === 'apply_review' || o.kind === 'self_test') && o.created_at >= at && !['failed', 'rejected', 'not_done'].includes(o.state))
    if (reviewed || sampleSubmissionLocks().some((x) => x.listing_id === id && x.created_at >= at && x.state !== 'cancelled')) continue
    out.push({ listing_id: id, at, owner: ownerOf(l) })
  }
  return out.toSorted((a, b) => a.at - b.at)
}

// ───────────────────────── 总览的待处理（同 works 的 todos.go）─────────────────────────

/** 作品操作那边停下来等人的：结果不明、等确认排队的操作；副包缺失；传到网易还没提审；审核通过还没上架。 */
export type SampleWorkStop = {
  related_changed_version_only: boolean
  kind: 'work_op_unknown' | 'work_op_confirm_queue' | 'dlc_missing' | 'sent_not_applied' | 'accepted_not_online'
  operation_id: number | null
  op_kind: WorkOperationKind | ''
  listing_id: number
  component_id: number
  component_name: string
  account_id: number
  account_label: string
  platform: Platform
  at: UnixSeconds
  code: string
  master_name: string
  count: number
  submission_id: number | null
  master_not_attached: boolean
}

/** 一件的上架项、组件、账号。 */
const stopBase = (l: ListingRecord) => ({
  listing_id: l.id,
  component_id: l.componentId,
  component_name: l.name,
  account_id: l.accountId,
  account_label: accountLabel(l.accountId),
  platform: l.platform,
})

/** 一件的上架项、组件、账号（审核驳回未处理用）；没有时 null。 */
export function sampleWorkStopBase(listingId: number): ReturnType<typeof stopBase> | null {
  const l = listingOf(listingId)
  return l ? stopBase(l) : null
}

/** 超过这么久还没提审、还没上架才算（同 SentIdleAfter、AcceptedIdleAfter）。 */
const IDLE = 24 * 3600

export function sampleWorkStops(): SampleWorkStop[] {
  settle()
  const t = now()
  const out: SampleWorkStop[] = []
  const base = stopBase
  const blank = { operation_id: null, op_kind: '' as const, code: '', master_name: '', count: 0, submission_id: null, master_not_attached: false, related_changed_version_only: false }
  for (const o of allOps().toSorted((a, b) => a.updated_at - b.updated_at)) {
    if (o.state !== 'unknown' && o.state !== 'queue_confirm') continue
    const l = listingOf(o.listing_id)
    if (!l) continue
    out.push({
      ...blank,
      ...base(l),
      kind: o.state === 'unknown' ? 'work_op_unknown' : 'work_op_confirm_queue',
      operation_id: o.id,
      op_kind: o.kind,
      at: o.updated_at,
      code: o.error_code,
      related_changed_version_only: o.related_changed.length > 0 && o.related_changed.every((x) => x.minor),
    })
  }
  const listings = COMPONENTS.flatMap((c) => c.platforms.map((p) => listingOf(sampleListingId(c.id, p.platform)))).filter((l): l is ListingRecord => l !== null && !l.missing)
  for (const l of listings) {
    const d = dlcStateOf(l.id)
    if (d?.has_missing) out.push({ ...blank, ...base(l), kind: 'dlc_missing', operation_id: d.operation_id, at: d.confirmed_at, master_name: d.master_name, count: d.missing.length })
  }
  const sends = sampleSendStops().filter((x) => x.state === 'sent' && x.listing_id !== null)
  for (const l of listings) {
    const s = statusOf(l.id)
    const sent = sends.filter((x) => x.listing_id === l.id).toSorted((a, b) => b.at - a.at)[0]
    const applied = allOps().some((o) => o.listing_id === l.id && o.kind === 'apply_review' && o.state !== 'failed' && o.state !== 'not_done')
    if (sent && s.status === 'init' && s.reviewTime === '' && !applied && sent.at <= t - IDLE) {
      out.push({ ...blank, ...base(l), kind: 'sent_not_applied', at: sent.at, submission_id: sent.id, master_not_attached: sent.dlc_not_sent && dlcStateOf(l.id) === null })
    }
  }
  for (const l of listings) {
    const at = acceptedAtOf().get(l.id)
    if (statusOf(l.id).status === 'accept' && at !== undefined && at <= t - IDLE && !appointsOf().has(l.id)) out.push({ ...blank, ...base(l), kind: 'accepted_not_online', at })
  }
  return out
}

/**
 * 平台在网易上删掉了这件作品的那次操作的编号与做成的时刻（组件页的 platforms[].deleted_on_netease；删掉的同时上架项记成消失，
 * 同 catalog.MarkDeleted）；没有时 null。
 */
export function sampleDeletedOpOf(listingId: number): { id: number; at: UnixSeconds } | null {
  const id = deletedOpOf(listingId)
  const o = id === null ? undefined : allOps().find((x) => x.id === id)
  return o ? { id: o.id, at: o.finished_at ?? o.updated_at } : null
}
