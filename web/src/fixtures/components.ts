import type { Day, Platform, UnixSeconds } from '@/types/common'
import type { Component, ComponentPlatform, ShareEntry, ShareSet } from '@/types/components'

import { FLOW_ROWS, SKIPPED_FLOW_ROWS } from './flow.ts'
import { memberName } from './members.ts'
import { NOW } from './now.ts'

/*
 * 组件 = 网易上的一件作品。手机版、电脑版在网易那边是两条作品、各有自己的 item_id，平台把它们合成一个组件；
 * 组件的主 ID 是手机版的（只在电脑版上架的就用电脑版的）。
 *
 * 齿轮工坊两个平台都上架了；核心前置库免费、不拉流水；像素画框、迷你农场、旧版材质包是新发现的作品，
 * 还没有负责人和分成比例——它们的流水对应的到账留在公账，所以稿 B 里会有「进公账」的金额。
 * 旧版材质包今天刚从网易的作品列表里消失；还有一件只在电脑版上架的免费作品，网易没给名字。
 * 星空观测台从未上架（组件列表默认不显示它）；方块路标免费但照常拉取（不用设分成）。这两件没设跳过，所以也是结算期里
 * 要拉的「组件 × 平台」（只是没有流水），periods.test.ts 里账号 1、3 的拉取个数算上了它们。
 * 机械臂工具箱（账号 2 电脑版）设了跳过拉取，库里有设跳过之前拉到的几天流水（结算期里照常计入，还没设分成）；
 * 像素旗帜（账号 2 电脑版）上架不久、还没卖出，2026-11 最后几天没拉全（那一期账号 2 · PC 就是「待核对」）。
 * 作品 ID 是虚构的。
 *
 * 这里存的是库里的样子（catalog.Component / Listing），账号名、负责人名、今天生效的比例、拉取状态由
 * src/api/endpoints/components.ts 按接口的形状拼上去。示例数据模式下写操作会改这里的内存（刷新页面复原）。
 */

/** 组件在一个平台上的上架情况（listings 表的一行，不含拉取状态和接口算出来的标记）。 */
export type PlatformRecord = Omit<ComponentPlatform, 'sync' | 'never_listed' | 'free' | 'listed_from' | 'listing_id' | 'deleted_on_netease'>

/**
 * 各平台的上架下限（listings.listed_from）：平台亲眼看见从未上架变成上架的才有。示例里方块路标手机版是平台接入以后才上架的，
 * 6 月 1 日之前的日子不要求拉全；别的都是第一次见到就已经上架了，没有下限。
 */
const LISTED_FROM = new Map<string, string>([['12:pe', '2026-06-01']])

/** 一个平台的上架下限；没有时为空字符串。 */
export function platformListedFrom(componentId: number, platform: Platform): string {
  return LISTED_FROM.get(`${componentId}:${platform}`) ?? ''
}

/** 库里的组件（不含接口拼出来的字段）。 */
export type ComponentRecord = Omit<
  Component,
  'account_label' | 'owner_member_name' | 'current_shares' | 'platforms' | 'never_listed' | 'free' | 'needs_shares'
> & {
  platforms: PlatformRecord[]
}

const onShelf = (platform: Platform, itemId: string, price: number, onlineTime: string): PlatformRecord => ({
  platform,
  item_id: itemId,
  status: 'online',
  price_type: 'diamond',
  price,
  online_time: onlineTime,
  skip_sync: false,
  missing_since: null,
})

const components: ComponentRecord[] = [
  {
    id: 1,
    account_id: 1,
    item_id: '4620358102664791375',
    name: '齿轮工坊',
    owner_member_id: 1,
    sync_interval_minutes: null,
    notes: '',
    platforms: [
      onShelf('pe', '4620358102664791375', 600, '2025-08-30 10:00:00'),
      // 电脑版是网易上的另一条作品，带着指向手机版的关联字段，平台把它并进同一个组件
      onShelf('pc', '4620471935520649902', 340, '2025-12-12 10:00:00'),
    ],
  },
  {
    id: 2,
    account_id: 2,
    item_id: '4620192837465019284',
    name: '田园厨房',
    owner_member_id: 2,
    sync_interval_minutes: null,
    notes: '',
    platforms: [onShelf('pe', '4620192837465019284', 1600, '2026-02-26 10:00:00')],
  },
  {
    id: 3,
    account_id: 2,
    item_id: '4620738291045566710',
    name: '旅行背包',
    owner_member_id: 3,
    sync_interval_minutes: null,
    notes: '',
    platforms: [onShelf('pe', '4620738291045566710', 600, '2025-11-14 10:00:00')],
  },
  {
    id: 4,
    account_id: 3,
    item_id: '4620501928374652203',
    name: '星辉矿业',
    owner_member_id: 1,
    sync_interval_minutes: null,
    notes: '',
    platforms: [onShelf('pe', '4620501928374652203', 330, '2026-02-27 10:00:00')],
  },
  {
    id: 5,
    account_id: 3,
    item_id: '4620884410293857761',
    name: '方块家具',
    owner_member_id: 4,
    sync_interval_minutes: null,
    notes: '',
    platforms: [onShelf('pe', '4620884410293857761', 350, '2026-05-19 10:00:00')],
  },
  {
    id: 6,
    account_id: 1,
    item_id: '4620117392846501938',
    name: '核心前置库',
    owner_member_id: 1,
    sync_interval_minutes: null,
    notes: '前置模组，免费发布',
    platforms: [
      {
        platform: 'pe',
        item_id: '4620117392846501938',
        status: 'online',
        price_type: 'free',
        price: 0,
        online_time: '2025-08-20 10:00:00',
        skip_sync: true,
        missing_since: null,
      },
    ],
  },
  {
    id: 7,
    account_id: 1,
    item_id: '4620993018475629104',
    name: '像素画框',
    owner_member_id: null,
    sync_interval_minutes: null,
    notes: '',
    platforms: [onShelf('pe', '4620993018475629104', 330, '2026-08-08 10:00:00')],
  },
  {
    id: 8,
    account_id: 2,
    item_id: '4620640293817465532',
    name: '迷你农场',
    owner_member_id: null,
    sync_interval_minutes: null,
    notes: '',
    platforms: [onShelf('pe', '4620640293817465532', 320, '2026-07-31 10:00:00')],
  },
  {
    id: 9,
    account_id: 3,
    item_id: '4620275519304618847',
    name: '旧版材质包',
    owner_member_id: null,
    sync_interval_minutes: 240,
    notes: '',
    platforms: [
      // 今天 11:20 刷新作品列表时已经看不到它了：之后不再拉取，历史流水还在
      { ...onShelf('pe', '4620275519304618847', 330, '2024-11-02 10:00:00'), missing_since: NOW - 110 * 60 },
    ],
  },
  {
    id: 10,
    account_id: 2,
    item_id: '4620827364519203847',
    name: '',
    owner_member_id: null,
    sync_interval_minutes: null,
    notes: '',
    platforms: [
      {
        platform: 'pc',
        item_id: '4620827364519203847',
        status: 'online',
        price_type: 'free',
        price: 0,
        online_time: '2026-11-30 10:00:00',
        skip_sync: true,
        missing_since: null,
      },
    ],
  },
  {
    // 从未上架：作品列表里有（刚建好、还没提审），没有上架时间。组件列表默认不显示，拉取状态标「未上架」。
    id: 11,
    account_id: 1,
    item_id: '4620915573026481193',
    name: '星空观测台',
    owner_member_id: 1,
    sync_interval_minutes: null,
    notes: '',
    platforms: [
      {
        platform: 'pe',
        item_id: '4620915573026481193',
        status: 'init',
        price_type: 'diamond',
        price: 300,
        online_time: '',
        skip_sync: false,
        missing_since: null,
      },
    ],
  },
  {
    // 免费、照常拉取（没设跳过）：不用设分成，不计入「未设分成」，入口照常可用
    id: 12,
    account_id: 3,
    item_id: '4620388104726653310',
    name: '方块路标',
    owner_member_id: 2,
    sync_interval_minutes: null,
    notes: '',
    platforms: [
      {
        platform: 'pe',
        item_id: '4620388104726653310',
        status: 'online',
        price_type: 'free',
        price: 0,
        online_time: '2026-06-02 10:00:00',
        skip_sync: false,
        missing_since: null,
      },
    ],
  },
  {
    // 设了跳过拉取，库里有设跳过之前的流水（SKIPPED_FLOW_ROWS）：结算期照常计入；还没设分成（needs_shares）
    id: 13,
    account_id: 2,
    item_id: '4620716638290145572',
    name: '机械臂工具箱',
    owner_member_id: null,
    sync_interval_minutes: null,
    notes: '',
    platforms: [{ ...onShelf('pc', '4620716638290145572', 320, '2026-09-18 10:00:00'), skip_sync: true }],
  },
  {
    // 上架不久、还没卖出；2026-11 最后几天没拉全
    id: 14,
    account_id: 2,
    item_id: '4620551029384756610',
    name: '像素旗帜',
    owner_member_id: null,
    sync_interval_minutes: null,
    notes: '',
    platforms: [onShelf('pc', '4620551029384756610', 300, '2026-11-10 10:00:00')],
  },
  // 下面两件从未上架：刚建好（设成齿轮工坊的副包，主包 / 副包这一版不随发送写出，建成后由平台挂到主包）
  {
    // #52 新建发出去的，还没挂到主包
    id: 15,
    account_id: 1,
    item_id: '4620358102665120015',
    name: '传送带扩展包',
    owner_member_id: 1,
    sync_interval_minutes: null,
    notes: '',
    platforms: [{ platform: 'pe', item_id: '4620358102665120015', status: 'init', price_type: 'diamond', price: 200, online_time: '', skip_sync: false, missing_since: null }],
  },
  {
    // 挂到主包之后主包名下原有的一件副包不见了（slaves_missing）
    id: 16,
    account_id: 1,
    item_id: '4620358102665120016',
    name: '蒸汽机关扩展',
    owner_member_id: 1,
    sync_interval_minutes: null,
    notes: '',
    platforms: [{ platform: 'pe', item_id: '4620358102665120016', status: 'init', price_type: 'diamond', price: 200, online_time: '', skip_sync: false, missing_since: null }],
  },
  // 挂到主包之后主包和原有副包变了（related_changed）
  {
    id: 17,
    account_id: 1,
    item_id: '4620358102665120017',
    name: '风车扩展',
    owner_member_id: 1,
    sync_interval_minutes: null,
    notes: '',
    platforms: [{ platform: 'pe', item_id: '4620358102665120017', status: 'init', price_type: 'diamond', price: 200, online_time: '', skip_sync: false, missing_since: null }],
  },
  // 挂到主包被网易拒绝、之后没读到主包（rejected_unverified）
  {
    id: 18,
    account_id: 1,
    item_id: '4620358102665120018',
    name: '水车扩展',
    owner_member_id: 1,
    sync_interval_minutes: null,
    notes: '',
    platforms: [{ platform: 'pe', item_id: '4620358102665120018', status: 'init', price_type: 'diamond', price: 200, online_time: '', skip_sync: false, missing_since: null }],
  },
  // 下面五件演示上架、预约上架、取消预约、删除作品：审核通过、还没上架
  {
    id: 19,
    account_id: 1,
    item_id: '4620358102665120019',
    name: '矿灯扩展',
    owner_member_id: 1,
    sync_interval_minutes: null,
    notes: '',
    platforms: [
      {
        platform: 'pe',
        item_id: '4620358102665120019',
        status: 'accept',
        price_type: 'diamond',
        price: 2000,
        online_time: '',
        skip_sync: false,
        missing_since: null,
      },
    ],
  },
  // 审核通过、还没上架（预约上架、取消预约）
  {
    id: 20,
    account_id: 1,
    item_id: '4620358102665120020',
    name: '雪灯扩展',
    owner_member_id: 1,
    sync_interval_minutes: null,
    notes: '',
    platforms: [
      {
        platform: 'pe',
        item_id: '4620358102665120020',
        status: 'accept',
        price_type: 'free',
        price: 0,
        online_time: '',
        skip_sync: false,
        missing_since: null,
      },
    ],
  },
  // 建错了的测试作品：从未上架、未提审（删除作品）
  {
    id: 21,
    account_id: 1,
    item_id: '4620358102665120021',
    name: '测试作品 · 草稿',
    owner_member_id: 1,
    sync_interval_minutes: null,
    notes: '',
    platforms: [
      {
        platform: 'pe',
        item_id: '4620358102665120021',
        status: 'init',
        price_type: 'free',
        price: 0,
        online_time: '',
        skip_sync: false,
        missing_since: null,
      },
    ],
  },
  // 已经预约上架
  {
    id: 22,
    account_id: 1,
    item_id: '4620358102665120022',
    name: '风灯扩展',
    owner_member_id: 1,
    sync_interval_minutes: null,
    notes: '',
    platforms: [
      {
        platform: 'pe',
        item_id: '4620358102665120022',
        status: 'appoint_online',
        price_type: 'diamond',
        price: 200,
        online_time: '',
        skip_sync: false,
        missing_since: null,
      },
    ],
  },
  // 平台在网易上删掉了的测试作品：之后从作品列表里消失
  {
    id: 23,
    account_id: 1,
    item_id: '4620358102665120023',
    name: '风铃扩展 · 测试',
    owner_member_id: 1,
    sync_interval_minutes: null,
    notes: '',
    platforms: [
      {
        platform: 'pe',
        item_id: '4620358102665120023',
        status: 'init',
        price_type: 'free',
        price: 0,
        online_time: '',
        skip_sync: false,
        missing_since: NOW - 20 * 3600,
      },
    ],
  },
  // 下面两件演示自测：免机审自测结果不明（网易上已经是自测准备中）、机审自测要排队确认
  {
    id: 27,
    account_id: 1,
    item_id: '4620358102665120027',
    name: '滚筒扩展',
    owner_member_id: 1,
    sync_interval_minutes: null,
    notes: '',
    // 平台最近一次读到的作品列表里已经是自测准备中
    platforms: [{ platform: 'pe', item_id: '4620358102665120027', status: 'self_test_prepare', price_type: 'diamond', price: 200, online_time: '', skip_sync: false, missing_since: null }],
  },
  {
    id: 28,
    account_id: 1,
    item_id: '4620358102665120028',
    name: '齿条扩展',
    owner_member_id: 1,
    sync_interval_minutes: null,
    notes: '',
    platforms: [{ platform: 'pe', item_id: '4620358102665120028', status: 'init', price_type: 'free', price: 0, online_time: '', skip_sync: false, missing_since: null }],
  },
  // 账号 2：刚建好、挂到田园厨房下（写完之后只有主包的版本号变了）
  {
    id: 25,
    account_id: 2,
    item_id: '4620192837465020025',
    name: '滑轮扩展',
    owner_member_id: 2,
    sync_interval_minutes: null,
    notes: '',
    platforms: [{ platform: 'pe', item_id: '4620192837465020025', status: 'init', price_type: 'diamond', price: 200, online_time: '', skip_sync: false, missing_since: null }],
  },
  // 账号 2：三天前挂到田园厨房下，主包名下原有的提灯不见了、至今没补回（副包缺失）
  {
    id: 26,
    account_id: 2,
    item_id: '4620192837465020026',
    name: '风扇扩展',
    owner_member_id: 2,
    sync_interval_minutes: null,
    notes: '',
    platforms: [{ platform: 'pe', item_id: '4620192837465020026', status: 'init', price_type: 'diamond', price: 200, online_time: '', skip_sync: false, missing_since: null }],
  },
  // 建来试同步电脑版的测试作品：从未上架、未提审；详情里同步了电脑版（删除这一版不做：has_pc_twin）
  {
    id: 24,
    account_id: 1,
    item_id: '4620358102665120024',
    name: '灯塔扩展 · 测试',
    owner_member_id: 1,
    sync_interval_minutes: null,
    notes: '',
    platforms: [
      {
        platform: 'pe',
        item_id: '4620358102665120024',
        status: 'init',
        price_type: 'free',
        price: 0,
        online_time: '',
        skip_sync: false,
        missing_since: null,
      },
    ],
  },
  // 从未上架（删除）：平台挂过它到齿轮工坊下，之后有人在网易的网页上把它从主包摘掉了
  {
    id: 29,
    account_id: 1,
    item_id: '4620358102665120029',
    name: '链条扩展 · 测试',
    owner_member_id: 1,
    sync_interval_minutes: null,
    notes: '',
    platforms: [{ platform: 'pe', item_id: '4620358102665120029', status: 'init', price_type: 'free', price: 0, online_time: '', skip_sync: false, missing_since: null }],
  },
]

/** 全部组件，按 id（只读视图；写操作见下面的函数）。 */
export const COMPONENTS: readonly ComponentRecord[] = components

export function componentById(id: number): ComponentRecord | undefined {
  return components.find((c) => c.id === id)
}

// ───────────────────────── 分成比例 ─────────────────────────

/** by：设置人（默认管理员）；none 是没记设置人（旧数据），deleted 是设置人的账号后来删除了。 */
type RawShareSet = { component: number; from: Day; note: string; ratios: [member: number, bps: number][]; by?: 'none' | 'deleted' }

const RAW_SHARE_SETS: readonly RawShareSet[] = [
  { component: 1, from: '2025-09-01', note: '首发', ratios: [[1, 5000], [2, 3000], [3, 2000]], by: 'none' },
  { component: 1, from: '2026-03-01', note: '成员乙接手电脑版维护', ratios: [[1, 4000], [2, 4000], [3, 2000]], by: 'deleted' },
  { component: 2, from: '2026-03-01', note: '', ratios: [[2, 6000], [4, 4000]] },
  { component: 3, from: '2025-11-15', note: '', ratios: [[3, 10000]] },
  { component: 4, from: '2026-03-01', note: '', ratios: [[1, 5000], [4, 5000]] },
  { component: 5, from: '2026-05-20', note: '', ratios: [[4, 10000]] },
  // 还没生效：成员庚只在这一套里（删除成员时的「在分成比例里」）
  { component: 3, from: '2027-01-01', note: '成员庚加入', ratios: [[3, 7000], [7, 3000]] },
]

/** 2025-09-01 12:00 北京时间，之后每组晚一天，只是为了有个看起来合理的创建时间。 */
const CREATED_BASE = 1_756_699_200

/** 与 catalog.loadEntries 一样按成员 id 排。 */
const entriesOf = (ratios: readonly (readonly [member: number, bps: number])[]): ShareEntry[] =>
  ratios
    .map(([member, bps]) => ({ member_id: member, member_name: memberName(member), ratio_bps: bps }))
    .toSorted((a, b) => a.member_id - b.member_id)

const shareSets: ShareSet[] = RAW_SHARE_SETS.map((raw, index) => ({
  id: index + 1,
  component_id: raw.component,
  effective_from: raw.from,
  note: raw.note,
  created_at: CREATED_BASE + index * 86_400,
  created_by: raw.by ? null : 1,
  created_by_name: raw.by ? null : '管理员',
  created_by_deleted: raw.by === 'deleted',
  entries: entriesOf(raw.ratios),
}))

let nextShareSetId = shareSets.length + 1

/** 全部分成比例（只读视图）。 */
export const SHARE_SETS: readonly ShareSet[] = shareSets

// ───────────────────────── 接口算出来的标记（routes_components.go）─────────────────────────

/** 库里这个「组件 × 平台」全部的流水（含设了跳过拉取之前拉到的）。 */
function listingSold(componentId: number, platform: Platform): { orders: number; net: number } {
  let orders = 0
  let net = 0
  for (const row of [...FLOW_ROWS, ...SKIPPED_FLOW_ROWS]) {
    if (row.component_id !== componentId || row.platform !== platform) continue
    orders += row.order_count
    net += row.net_diamonds
  }
  return { orders, net }
}

/** 这个平台从未上架（catalog.Listing.NeverListed）：没有上架时间、状态不是 online、也没卖过。 */
export function platformNeverListed(componentId: number, p: PlatformRecord): boolean {
  return p.online_time.trim() === '' && p.status !== 'online' && listingSold(componentId, p.platform).orders === 0
}

/**
 * 组件和各平台的标记（componentLookups.view）：never_listed 每个平台都从未上架；free 每个平台都免费；
 * needs_shares 今天没有生效的比例、却有过流水（各平台净钻石合计大于 0，设了跳过拉取的平台库里已有的也算）。
 * 一个平台都没有的不算从未上架、也不算免费。
 */
export function componentFlags(c: ComponentRecord, today: Day): { never_listed: boolean; free: boolean; needs_shares: boolean } {
  const any = c.platforms.length > 0
  const net = c.platforms.reduce((total, p) => total + listingSold(c.id, p.platform).net, 0)
  return {
    never_listed: any && c.platforms.every((p) => platformNeverListed(c.id, p)),
    free: any && c.platforms.every((p) => p.price_type === 'free'),
    needs_shares: shareSetOn(c.id, today) === null && net > 0,
  }
}

/** 组件在某一天生效的分成比例；没有时返回 null。 */
export function shareSetOn(componentId: number, day: Day): ShareSet | null {
  let found: ShareSet | null = null
  for (const set of SHARE_SETS) {
    if (set.component_id !== componentId || set.effective_from > day) continue
    if (!found || set.effective_from > found.effective_from) found = set
  }
  return found
}

/** 组件的全部分成比例，生效日期新的在前（catalog.ShareHistory）。 */
export function shareHistory(componentId: number): ShareSet[] {
  return SHARE_SETS.filter((s) => s.component_id === componentId).toSorted((a, b) =>
    a.effective_from < b.effective_from ? 1 : a.effective_from > b.effective_from ? -1 : 0,
  )
}

/**
 * 某个数据范围能看到哪些组件的流水：
 * all 全部；own 是账号绑定的成员负责的、或者当前有分成的组件（单独授权的组件示例数据里没有）。
 */
export function visibleComponentIds(scope: 'all' | 'own' | 'none', memberId: number | null, today: Day): Set<number> {
  if (scope === 'all') return new Set(COMPONENTS.map((c) => c.id))
  if (scope === 'none' || memberId === null) return new Set()
  return new Set(
    COMPONENTS.filter(
      (c) =>
        c.owner_member_id === memberId ||
        (shareSetOn(c.id, today)?.entries.some((e) => e.member_id === memberId) ?? false),
    ).map((c) => c.id),
  )
}

// ───────────────────────── 写操作（与 internal/catalog 的同名方法口径一致，校验在 endpoints 里）─────────────────────────

export type ComponentRecordPatch = Partial<Pick<ComponentRecord, 'owner_member_id' | 'sync_interval_minutes' | 'notes'>>

/** 改负责人、拉取间隔、备注（只改 patch 里有的键）。组件不存在时返回 undefined。 */
export function patchComponent(id: number, patch: ComponentRecordPatch): ComponentRecord | undefined {
  const index = components.findIndex((c) => c.id === id)
  const current = components[index]
  if (!current) return undefined
  const next: ComponentRecord = { ...current }
  if ('owner_member_id' in patch) next.owner_member_id = patch.owner_member_id ?? null
  if ('sync_interval_minutes' in patch) next.sync_interval_minutes = patch.sync_interval_minutes ?? null
  if ('notes' in patch) next.notes = patch.notes ?? ''
  components[index] = next
  return next
}

/** 设置组件在某个平台上是否跳过拉取。组件没有在这个平台上架时返回 false。 */
export function setPlatformSkip(id: number, platform: Platform, skip: boolean): boolean {
  const index = components.findIndex((c) => c.id === id)
  const current = components[index]
  if (!current || !current.platforms.some((p) => p.platform === platform)) return false
  components[index] = {
    ...current,
    platforms: current.platforms.map((p) => (p.platform === platform ? { ...p, skip_sync: skip } : p)),
  }
  return true
}

/**
 * 给组件设一套从 effectiveFrom 起生效的比例；同一天已经有一套时替换它（catalog.SetShares）。
 * 调用方先校验合计和成员。返回新的一套，以及是否替换了同一天的。
 */
export function putShareSet(
  componentId: number,
  input: { effective_from: Day; note: string; entries: readonly { member_id: number; ratio_bps: number }[] },
  createdAt: UnixSeconds,
  createdBy: number | null,
  createdByName: string | null = null,
): { set: ShareSet; replaced: boolean } {
  let replaced = false
  for (let i = shareSets.length - 1; i >= 0; i--) {
    const s = shareSets[i]
    if (s && s.component_id === componentId && s.effective_from === input.effective_from) {
      shareSets.splice(i, 1)
      replaced = true
    }
  }
  const set: ShareSet = {
    id: nextShareSetId++,
    component_id: componentId,
    effective_from: input.effective_from,
    note: input.note,
    created_at: createdAt,
    created_by: createdBy,
    created_by_name: createdByName,
    created_by_deleted: false,
    entries: entriesOf(input.entries.map((e) => [e.member_id, e.ratio_bps] as const)),
  }
  shareSets.push(set)
  return { set, replaced }
}

/** 删账号（迁移 0027）：他设的分成比例 created_by、created_by_name 置空，标上 created_by_deleted。 */
export function markShareCreatorDeleted(userId: number): void {
  for (const s of shareSets) {
    if (s.created_by === userId) Object.assign(s, { created_by: null, created_by_name: null, created_by_deleted: true })
  }
}

/** 删除一套比例（catalog.DeleteShareSet）。不存在、或不属于这个组件时返回 false。 */
export function removeShareSet(componentId: number, setId: number): boolean {
  const index = shareSets.findIndex((s) => s.id === setId && s.component_id === componentId)
  if (index < 0) return false
  shareSets.splice(index, 1)
  return true
}
