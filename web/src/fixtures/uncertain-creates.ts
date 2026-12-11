import type { UnixSeconds } from '@/types/common'
import type { SendCheckItem, UncertainBlocker, UncertainCreate, UncertainList, UncertainRef, UncertainResolveInput, UncertainSummary } from '@/types/submissions'

import { NOW } from './now.ts'

/*
 * 示例的假服务端：账号名下未了结的新建（同 internal/submissions/send_uncertain.go，提交 2d570a9、80ca006）。一份新建写作品结果
 * 不明之后，平台把它的基线记在网易账号名下；之后这个账号任何新建写之前都要过它。列出时读一次作品列表（示例里就是事先定好的
 * found），手动了结：没建成（离那份提交最后一次写满 24 小时、列表完整、没有同名的、没有认出来就是它的新作品、带确认）或选中其中
 * 一件（选中的不是认出来的、也不同名的：门槛同没建成，另带 confirmed_same_work）。另有只查库的个数（账号上的、汇总）。
 *
 * 示例：账号 1 的作品列表这次读到的不完整；账号 3 没有登录凭据，读不了网易。提交的状态由调用方给（避免和 fixtures/submissions
 * 互相引用）。都写成函数，生产构建里连同示例数据一起删掉。
 */

/** 看的人：账号编号、有没有 works.operate。 */
export type UncertainViewer = { id: number; operate: boolean }

/** 调用方给的环境：时钟、一份提交此刻的状态（删了为空串）。 */
export type UncertainEnv = { now: () => UnixSeconds; submissionState: (id: number) => string }

export class UncertainRejection extends Error {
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
  throw new UncertainRejection(status, code, detail, extra)
}

/** 手动了结成「没建成」之前，离那次写至少要过这么久（同 UncertainWait）。 */
export const UNCERTAIN_WAIT = 24 * 3600

const MIN = 60
const HOUR = 3600

type Record_ = {
  id: number
  accountId: number
  itemName: string
  submissionId: number | null
  firstWriteAt: UnixSeconds
  uncertainAt: UnixSeconds
  /** 那份提交最后一次写作品的时刻；没有时 0（提交删了）。 */
  lastWriteAt: UnixSeconds
  createdAt: UnixSeconds
  /** 此刻作品列表里基线之后新出现的作品（认过的）。 */
  found: SendCheckItem[]
  /** 这一份的资源包和那次新建传的一样（发送的核对里用）。 */
  sameWork: boolean
  resolution: '' | 'sent' | 'matched' | 'not_created'
  matchedItemId: string
  resolvedAt: UnixSeconds | null
  resolvedBy: number | null
}

const item = (over: Partial<SendCheckItem> & Pick<SendCheckItem, 'item_id' | 'name'>): SendCheckItem => ({
  status: 'init',
  create_time: '',
  same_name: false,
  after_write: true,
  recorded: false,
  match: 'unknown',
  match_by: '',
  match_reason: '',
  ...over,
})

/** 只凭资源包 md5 认出来的说明（同 matchMarksBy）。 */
const MD5_REASON = '只有资源包的 md5 和这份提交传的一样（文件的地址一个都不同）：可能是那次建成的，也可能是有人用同一个资源包另建的'

/** 示例里的作品：同 fixtures/submissions 的种子（#45 像素家具 · 厨房篇、#47 牧场物语）。 */
export const UNCERTAIN_ITEMS = {
  // 只凭资源包 md5 认出来的（排在凭地址认出来的那件前面）：同一次里有凭地址的，它不能选
  kitchenMD5: item({
    item_id: '4620998812034572207',
    name: '像素家具 · 厨房篇',
    create_time: '2026-12-07T04:18:52.000000+00:00',
    same_name: true,
    match: 'same',
    match_by: 'md5',
    match_reason: MD5_REASON,
  }),
  kitchen: item({
    item_id: '4620998812034573301',
    name: '像素家具 · 厨房篇',
    create_time: '2026-12-07T04:21:07.512000+00:00',
    same_name: true,
    match: 'same',
    match_by: 'url',
    match_reason: '有一个文件的地址和这份提交的回执一样（资源包的 md5、宣传图的地址）',
  }),
  kitchen2: item({
    item_id: '4620998812034574418',
    name: '像素家具 · 厨房篇',
    create_time: '2026-12-07T04:33:40.200000+00:00',
    same_name: true,
    match_reason: '读这件的详情失败（网易回复 502），没法比',
  }),
  minecart: item({
    item_id: '4620358102660088801',
    name: '矿车物流 · 二期',
    create_time: '2026-12-06T03:02:11.000000+00:00',
    same_name: true,
    match: 'same',
    match_by: 'md5',
    match_reason: MD5_REASON,
  }),
  // 和矿车物流 · 二期一样只凭资源包 md5 认出来的另一件：两件都可能是另建的，要人指明
  minecart2: item({
    item_id: '4620358102660089902',
    name: '矿车物流 · 二期',
    create_time: '2026-12-06T05:40:10.000000+00:00',
    same_name: true,
    match: 'same',
    match_by: 'md5',
    match_reason: MD5_REASON,
  }),
  // 传动齿轮组：只凭资源包 md5 认出来的一件排在前面，后面是凭文件地址认出来的那件
  gearMD5: item({
    item_id: '4620192837460771120',
    name: '传动齿轮组',
    create_time: '2026-12-05T02:31:05.000000+00:00',
    same_name: true,
    match: 'same',
    match_by: 'md5',
    match_reason: MD5_REASON,
  }),
  gearURL: item({
    item_id: '4620192837460771348',
    name: '传动齿轮组',
    create_time: '2026-12-05T02:44:37.000000+00:00',
    same_name: true,
    match: 'same',
    match_by: 'url',
    match_reason: '有一个文件的地址和这份提交的回执一样（宣传图的地址）',
  }),
  ranch: item({
    item_id: '4620192837465905512',
    name: '牧场物语',
    status: 'reviewing',
    create_time: '2026-12-07T04:31:19.000000+00:00',
    same_name: true,
    match_reason: '比了资源包的 md5 和各文件的地址，都不同；但它此刻不是待提交审核（reviewing）：提审、上架之后这些值变不变没核实，不凭不同就排除',
  }),
  cave: item({
    item_id: '4620192837460440017',
    name: '矿洞探险 · 试玩版',
    create_time: '2026-12-04T06:12:44.000000+00:00',
    match_reason: '读到的详情里没有可比的文件',
  }),
  mill: item({
    item_id: '4620192837460552206',
    name: '磨坊 · 试做',
    create_time: '2026-12-07T02:20:15.000000+00:00',
    match_reason: '读这件的详情失败（网易回复 502），没法比',
  }),
  barn: item({
    item_id: '4620192837460661139',
    name: '牧场仓库',
    create_time: '2026-12-07T01:05:48.000000+00:00',
    same_name: true,
    match: 'same',
    match_by: 'url',
    match_reason: '这个资源包已经由一份已删除的提交建成了作品 …1139',
  }),
  snow: item({
    item_id: '4620998812034218804',
    name: '雪地小屋',
    create_time: '2026-12-06T02:10:33.000000+00:00',
    same_name: true,
    match_reason: '读这件的详情失败，没法比',
  }),
}

let records: Record_[] | null = null

function seed(): Record_[] {
  const base = { sameWork: false, lastWriteAt: 0, resolution: '' as const, matchedItemId: '', resolvedAt: null, resolvedBy: null }
  return [
    // 账号 1：#45 那次新建结果不明（还没定结论）；作品列表里认出了它建成的那件
    { ...base, id: 1, accountId: 1, itemName: '像素家具 · 厨房篇', submissionId: 45, firstWriteAt: NOW - 60 * MIN, uncertainAt: NOW - 55 * MIN, createdAt: NOW - 55 * MIN, found: [UNCERTAIN_ITEMS.kitchenMD5, UNCERTAIN_ITEMS.kitchen, UNCERTAIN_ITEMS.kitchen2] },
    // 账号 1：一份已经永久删除的提交那次新建结果不明，后来 #53 写之前只凭资源包 md5 认出了两件（资源包一样：同一件作品；要人指明是哪一件）
    {
      ...base,
      id: 2,
      accountId: 1,
      itemName: '矿车物流 · 二期',
      submissionId: null,
      firstWriteAt: NOW - 26 * HOUR,
      uncertainAt: NOW - 26 * HOUR + 120,
      createdAt: NOW - 26 * HOUR + 120,
      found: [UNCERTAIN_ITEMS.minecart, UNCERTAIN_ITEMS.minecart2],
      sameWork: true,
    },
    // 账号 2：提交已经永久删除、两天前的；只凭资源包 md5 认出来的一件排在前面，后面是凭文件地址认出来的那件——只能选凭地址的
    { ...base, id: 10, accountId: 2, itemName: '传动齿轮组', submissionId: null, firstWriteAt: NOW - 50 * HOUR, uncertainAt: NOW - 50 * HOUR + 60, createdAt: NOW - 50 * HOUR + 60, found: [UNCERTAIN_ITEMS.gearMD5, UNCERTAIN_ITEMS.gearURL] },
    // 账号 2：#47 等确认排队（还没定结论）；作品列表里有一件同名的认不出
    { ...base, id: 3, accountId: 2, itemName: '牧场物语', submissionId: 47, firstWriteAt: NOW - 45 * MIN, uncertainAt: NOW - 40 * MIN, createdAt: NOW - 40 * MIN, found: [UNCERTAIN_ITEMS.ranch] },
    // 账号 2：#44 结果不明（还没定结论）；没有新出现的作品
    { ...base, id: 4, accountId: 2, itemName: '海岛生存包', submissionId: 44, firstWriteAt: NOW - 12 * MIN, uncertainAt: NOW - 8 * MIN, createdAt: NOW - 8 * MIN, found: [] },
    // 账号 2：提交已经永久删除、三天前的；有一件不同名的认不出——能了结成没建成，也能选中它
    { ...base, id: 5, accountId: 2, itemName: '矿洞探险', submissionId: null, firstWriteAt: NOW - 3 * 24 * HOUR, uncertainAt: NOW - 3 * 24 * HOUR + 90, createdAt: NOW - 3 * 24 * HOUR + 90, found: [UNCERTAIN_ITEMS.cave] },
    // 账号 2：提交已经永久删除、两天前的；没有新出现的作品——只能了结成没建成
    { ...base, id: 6, accountId: 2, itemName: '旧版测试包', submissionId: null, firstWriteAt: NOW - 2 * 24 * HOUR, uncertainAt: NOW - 2 * 24 * HOUR + 60, createdAt: NOW - 2 * 24 * HOUR + 60, found: [] },
    // 账号 2：提交已经永久删除、3 小时前的；有一件不同名的认不出——选中它要等满 24 小时、带确认
    { ...base, id: 8, accountId: 2, itemName: '风车磨坊', submissionId: null, firstWriteAt: NOW - 3 * HOUR, uncertainAt: NOW - 3 * HOUR + 60, createdAt: NOW - 3 * HOUR + 60, found: [UNCERTAIN_ITEMS.mill] },
    // 账号 2：已经了结（选中了牧场仓库）；#58 的资源包和它一样：这个包已经建成了作品（claimed），#58 只能放弃
    {
      ...base,
      id: 9,
      accountId: 2,
      itemName: '牧场仓库',
      submissionId: null,
      firstWriteAt: NOW - 30 * HOUR,
      uncertainAt: NOW - 30 * HOUR + 60,
      createdAt: NOW - 30 * HOUR + 60,
      found: [UNCERTAIN_ITEMS.barn],
      sameWork: true,
      resolution: 'matched',
      matchedItemId: UNCERTAIN_ITEMS.barn.item_id,
      resolvedAt: NOW - 5 * HOUR,
      resolvedBy: 1,
    },
    // 账号 3：#49 结果不明之后放弃了；账号 3 没有登录凭据，列出时读不了网易
    { ...base, id: 7, accountId: 3, itemName: '雪地小屋', submissionId: 49, firstWriteAt: NOW - 29 * HOUR, uncertainAt: NOW - 29 * HOUR + 300, createdAt: NOW - 29 * HOUR + 300, found: [UNCERTAIN_ITEMS.snow] },
  ]
}

function all(): Record_[] {
  records ??= seed()
  return records
}

/** 这次读到的作品列表完不完整（示例：账号 1 不完整）。 */
function listOf(accountId: number): { complete: boolean; problem: string } {
  return accountId === 1 ? { complete: false, problem: '网易说有 14 件、读到 12 件' } : { complete: true, problem: '' }
}

/** 读作品列表（示例：账号 3 没有登录凭据；账号 4 停用了没有记录）。 */
function readList(accountId: number) {
  if (accountId === 3) reject(409, 'netease_unavailable', '网易账号 3 没有登录凭据：读不了作品列表')
  return listOf(accountId)
}

const OPEN_STATES = ['sending', 'unknown', 'confirm_queue']

/** 这条的「那次写」：那份提交最后一次写作品的时刻（之后每次再写都往后推）；没有时是结果不明的那次写、第一次写（同 since）。 */
const sinceOf = (e: Record_) => Math.max(e.lastWriteAt, e.uncertainAt, e.firstWriteAt)

/** 选中它不用额外的门槛：平台认出来就是它，或者和那次新建同名（同 directMatch）。 */
export const directMatch = (x: Pick<SendCheckItem, 'match' | 'same_name'>) => x.match === 'same' || x.same_name

/** 认出来就是它的编号（同 sameMatched）。 */
const sameMatched = (found: readonly SendCheckItem[]) => found.filter((x) => x.match === 'same').map((x) => x.item_id)

/** 凭文件地址认出了那次建成的作品（同 recognized，b119）：有它时只能选它。 */
const urlMatched = (found: readonly SendCheckItem[]) => found.find((x) => x.match === 'same' && x.match_by !== 'md5')

/** 基线之后认出了 same 时不能了结成没建成的说明（同 sameFoundText，b117、b119）：有凭地址认出来的只说它；没有的说只凭资源包 md5 的那几件。 */
function sameFoundText(found: readonly SendCheckItem[]): string {
  const url = urlMatched(found)
  if (url) return `基线之后新出现的作品里认出了那次建成的作品（${url.item_id}：文件的地址和回执一样）：只能选中它（matched）`
  const ids = found.filter((x) => x.match === 'same' && x.match_by === 'md5').map((x) => x.item_id)
  return `基线之后新出现的作品里有只凭资源包的 md5 认出来的作品（${ids.join('、')}）：可能是那次建成的，也可能是有人用同一个资源包另建的——在网易的网页上看过之后，带 confirmed_platform_created ${ids.length > 1 ? '选中确实是那次建的那一件' : '选中它'}（matched）`
}

/** 一条给人看的样子（同 uncertainView）：listed 为假时没读列表，和列表有关的不判、can 都为假。 */
function viewOf(e: Record_, env: UncertainEnv, list: { complete: boolean }, listed: boolean): UncertainCreate {
  const now = env.now()
  const found = e.found.toSorted((a, b) => Number(b.same_name) - Number(a.same_name)).map((x) => ({ ...x }))
  const state = e.submissionId === null ? '' : env.submissionState(e.submissionId)
  const blockers: { not_created: UncertainBlocker[]; matched: UncertainBlocker[] } = { not_created: [], matched: [] }
  const both = (code: string, detail: string) => {
    blockers.not_created.push({ code, detail })
    blockers.matched.push({ code, detail })
  }
  const sameName = found.filter((x) => x.same_name).map((x) => x.item_id)
  if (e.resolvedAt !== null) both('already_resolved', '这一条已经了结了')
  if (OPEN_STATES.includes(state)) both('submission_open', `那份提交（${e.submissionId}）还没定结论：在那份提交上核对、定结论（算成功时一并了结）`)
  const since = sinceOf(e)
  const resolvableAt = since + UNCERTAIN_WAIT
  if (resolvableAt > now) blockers.not_created.push({ code: 'resolve_too_soon', detail: `离那份提交最后一次写不到 24 小时（还要 ${Math.ceil((resolvableAt - now) / 60)} 分钟）` })
  if (listed && !list.complete) blockers.not_created.push({ code: 'list_incomplete', detail: '这次读到的作品列表不完整：过一会儿再看' })
  if (sameName.length > 0) blockers.not_created.push({ code: 'same_name_found', detail: `基线之后新出现的作品里有同名的（${sameName.join('、')}），可能是那次建成的：只能选中它（matched）` })
  const same = sameMatched(found)
  if (same.length > 0) blockers.not_created.push({ code: 'same_found', detail: sameFoundText(found) })
  if (listed && !found.some((x) => x.match !== 'different')) blockers.matched.push({ code: 'nothing_found', detail: '基线之后没有新出现的、能选的作品' })
  return {
    id: e.id,
    account_id: e.accountId,
    item_name: e.itemName,
    submission_id: e.submissionId,
    submission_state: state as UncertainCreate['submission_state'],
    first_write_at: e.firstWriteAt,
    uncertain_at: e.uncertainAt,
    last_write_at: since,
    age_seconds: Math.max(0, now - since),
    resolvable_at: resolvableAt,
    created_at: e.createdAt,
    found,
    same_name: sameName,
    can: { not_created: listed && blockers.not_created.length === 0, matched: listed && blockers.matched.length === 0 },
    blockers,
    resolution: e.resolution,
    matched_item_id: e.matchedItemId,
    resolved_at: e.resolvedAt,
  }
}

function requireOperate(v: UncertainViewer) {
  if (!v.operate) reject(403, 'forbidden', '没有权限执行此操作')
}

function requireAccount(accountId: number) {
  if (![1, 2, 3, 4].includes(accountId)) reject(404, 'not_found', '网易账号不存在')
}

/** GET /api/netease/accounts/{account_id}/uncertain-creates（同 UncertainCreates）：有没了结的时读一次作品列表。 */
export function sampleUncertainCreates(v: UncertainViewer, accountId: number, env: UncertainEnv): UncertainList {
  requireOperate(v)
  requireAccount(accountId)
  const open = all().filter((e) => e.accountId === accountId && e.resolvedAt === null)
  if (open.length === 0) return { account_id: accountId, read_at: 0, list_complete: true, list_problem: '', items: [] }
  const list = readList(accountId)
  return { account_id: accountId, read_at: env.now(), list_complete: list.complete, list_problem: list.problem, items: open.map((e) => viewOf(e, env, list, true)) }
}

/** 了结之前不用读网易、不用确认身份就能判定的拒绝（同 resolvePre）。 */
export function checkResolveUncertain(v: UncertainViewer, accountId: number, id: number, input: UncertainResolveInput, env: UncertainEnv): void {
  requireOperate(v)
  const e = all().find((x) => x.id === id)
  if (!e || e.accountId !== accountId) return reject(404, 'not_found', '这个网易账号名下没有这一条未了结的新建')
  if (e.resolvedAt !== null) reject(409, 'already_resolved', '这一条已经了结了')
  if (input.decision !== 'not_created' && input.decision !== 'matched') reject(400, 'bad_decision', 'decision 是 not_created（没建成）或 matched（选中一件）')
  if (e.submissionId !== null && OPEN_STATES.includes(env.submissionState(e.submissionId))) {
    reject(409, 'submission_open', `那份提交（${e.submissionId}）还没定结论：在那份提交上核对、定结论（算成功时一并了结）`)
  }
  if (input.decision === 'not_created') {
    if (input.confirmed_not_on_netease !== true) reject(400, 'confirmation_required', '要带 confirmed_not_on_netease: true：先在网易的网页上确认那次没有建成')
    const wait = sinceOf(e) + UNCERTAIN_WAIT - env.now()
    if (wait > 0) reject(409, 'resolve_too_soon', `离那份提交最后一次写不到 24 小时（还要 ${Math.ceil(wait / 60)} 分钟）`, { retry_after: wait })
  } else if (!/^\d{19}$/.test(input.item_id ?? '')) {
    reject(400, 'bad_item_id', 'item_id 是基线之后新出现的一件作品的编号（19 位数字）')
  }
}

/** POST …/uncertain-creates/{create_id}/resolve（同 ResolveUncertain）：再读一次作品列表再判断；回了结之后的这一条。 */
export function sampleResolveUncertain(v: UncertainViewer, accountId: number, id: number, input: UncertainResolveInput, env: UncertainEnv): UncertainCreate {
  checkResolveUncertain(v, accountId, id, input, env)
  const e = all().find((x) => x.id === id) as Record_
  const list = readList(accountId)
  const view = viewOf(e, env, list, true)
  if (input.decision === 'not_created') {
    if (!list.complete) reject(409, 'list_incomplete', `${list.problem}：过一会儿再了结`)
    if (view.same_name.length > 0) reject(409, 'same_name_found', `基线之后新出现的作品里有同名的（${view.same_name.join('、')}）：在网易的网页上看是不是它；是的话选中它（matched）`)
    const same = sameMatched(view.found)
    if (same.length > 0) reject(409, 'same_found', sameFoundText(view.found))
  } else {
    const hit = view.found.find((x) => x.item_id === input.item_id)
    if (!hit || hit.match === 'different') return reject(400, 'bad_item_id', 'item_id 要是基线之后新出现的、不是平台自己发过的作品之一')
    // 凭文件地址认出了那次建成的作品：只能选它（b119）
    const url = urlMatched(view.found)
    if (url && hit.item_id !== url.item_id) reject(400, 'bad_item_id', `凭文件的地址认出了那次建成的作品 ${url.item_id}：只能选它`)
    // 只凭资源包 md5 认出来的（b117）：可能是另建的，要人确认在网易的网页上看过
    if (hit.match === 'same' && hit.match_by === 'md5' && input.confirmed_platform_created !== true) {
      reject(400, 'confirmation_required', `作品 ${hit.item_id} 只有资源包的 md5 和那次的一样（文件的地址一个都不同）：可能是那次建成的，也可能是有人用同一个资源包另建的。在网易的网页上看过、确实是那次建的，带 confirmed_platform_created: true`)
    }
    // 不是认出来的、也不同名的：门槛同没建成——带确认、列表完整、离最后一次写满 24 小时
    if (!directMatch(hit)) {
      if (input.confirmed_same_work !== true) reject(400, 'confirmation_required', '选中的不是认出来的、也不同名：要带 confirmed_same_work: true（在网易的网页上确认那次建成的就是它）')
      if (!list.complete) reject(409, 'list_incomplete', `${list.problem}：过一会儿再了结`)
      const wait = sinceOf(e) + UNCERTAIN_WAIT - env.now()
      if (wait > 0) reject(409, 'resolve_too_soon', `选中认不出的作品要离那份提交最后一次写满 24 小时（还要 ${Math.ceil(wait / 60)} 分钟）`, { retry_after: wait })
    }
  }
  Object.assign(e, { resolution: input.decision, matchedItemId: input.decision === 'matched' ? (input.item_id ?? '') : '', resolvedAt: env.now(), resolvedBy: v.id })
  return viewOf(e, env, list, true)
}

// ───────────────────────── 发往网易那边用的 ─────────────────────────

/** 发送的核对里引用的那一条（同 ref）；没有时 null。 */
export function uncertainRefOf(id: number): UncertainRef | null {
  const e = all().find((x) => x.id === id)
  if (!e) return null
  return { id: e.id, submission_id: e.submissionId, item_name: e.itemName, first_write_at: e.firstWriteAt, resolution: e.resolution, same_work: e.sameWork, claimed: e.sameWork && e.matchedItemId !== '' }
}

/** 那一条此刻认出来的作品（核对时再认一遍用）。 */
export function uncertainFoundOf(id: number): SendCheckItem[] {
  return (all().find((x) => x.id === id)?.found ?? []).map((x) => ({ ...x }))
}

/** 那一条的提交（还没定结论时发送的「算成功」要先在那份上定）。 */
export function uncertainSubmissionOf(id: number): number | null {
  return all().find((x) => x.id === id)?.submissionId ?? null
}

/** 发送定结论（算成功选中它、定成另一件作品）时一并了结那一条（matched）。 */
export function resolveUncertainMatched(id: number, itemId: string, by: number, at: UnixSeconds): void {
  const e = all().find((x) => x.id === id)
  if (e && e.resolvedAt === null) Object.assign(e, { resolution: 'matched', matchedItemId: itemId, resolvedAt: at, resolvedBy: by })
}

// ───────────────────────── 只查库的个数 ─────────────────────────

/** 每个网易账号名下没了结的新建的条数（同 OpenCreateCounts，只查库）。 */
export function sampleOpenCreateCounts(): Record<number, number> {
  const out: Record<number, number> = {}
  for (const e of all()) if (e.resolvedAt === null) out[e.accountId] = (out[e.accountId] ?? 0) + 1
  return out
}

/** GET /api/netease/uncertain-creates/summary（同 UncertainCreatesSummary）：只列有的账号，按账号的先后。 */
export function sampleUncertainSummary(v: UncertainViewer, accounts: readonly { id: number; label: string }[]): UncertainSummary {
  requireOperate(v)
  const counts = sampleOpenCreateCounts()
  const list = accounts.filter((a) => (counts[a.id] ?? 0) > 0).map((a) => ({ account_id: a.id, account_label: a.label, open: counts[a.id] ?? 0 }))
  return { total: list.reduce((n, a) => n + a.open, 0), accounts: list }
}

/** 总览的待处理（同 OpenCreates）：每个账号一件——几条、最早那一条结果不明的时刻、作品名、提交。 */
export function sampleOpenCreateStops(): { account_id: number; count: number; since: UnixSeconds; title: string; submission_id: number | null; ids: number[] }[] {
  const out = new Map<number, { account_id: number; count: number; since: UnixSeconds; title: string; submission_id: number | null; ids: number[] }>()
  for (const e of all().filter((x) => x.resolvedAt === null).toSorted((a, b) => a.uncertainAt - b.uncertainAt)) {
    const cur = out.get(e.accountId)
    if (cur) {
      cur.count++
      if (cur.ids.length < 20) cur.ids.push(e.id)
    } else out.set(e.accountId, { account_id: e.accountId, count: 1, since: e.uncertainAt, title: e.itemName, submission_id: e.submissionId, ids: [e.id] })
  }
  return [...out.values()]
}
