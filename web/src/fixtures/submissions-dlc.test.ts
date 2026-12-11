/*
 * 示例的「提交」假服务端的前置组件与主包 / 副包（同 internal/submissions 的 dlc.go）：候选、现状、预填、三条 blockers 和那一句、
 * 资料的形状。单独一个文件：从没动过的示例数据开始。
 */
import assert from 'node:assert/strict'
import { describe, test } from 'node:test'

import { SubmissionRejection, createSubmission, patchSubmission, submissionDetail, submissionOptions, type SubmissionViewer } from './submissions.ts'

const viewer = (id: number, nodes: string[]): SubmissionViewer => ({ id, has: (n) => nodes.includes(n), incomeScope: 'own', memberId: null })
const ADMIN = viewer(1, ['uploads.submit', 'uploads.view.own', 'uploads.view.all', 'uploads.review'])
const MEMBER = viewer(2, ['uploads.submit', 'uploads.view.own'])

const GEAR = '4620358102664791375'
const PIXEL = '4620993018475629104'
const CORE = '4620117392846501938'
const REDSTONE = '4620117392846500413'

function rejected(run: () => unknown): { status: number; code: string; message: string } {
  try {
    run()
  } catch (error) {
    if (error instanceof SubmissionRejection) return { status: error.status, code: error.code, message: error.message }
    throw error
  }
  throw new Error('没有被拒')
}

describe('候选与现状', () => {
  test('候选：同账号、手机版、在架；主包不含自己；账号 3 的两个列表都是空的；上限 1', () => {
    const fresh = submissionDetail(ADMIN, 34).options
    assert.deepEqual(
      fresh.prerequisites?.map((o) => [o.name, o.item_id, o.status]),
      [['核心前置库', CORE, 'online']],
    )
    assert.deepEqual(
      fresh.dlc_masters?.map((o) => o.name),
      ['像素画框', '齿轮工坊'],
    )
    assert.equal(fresh.prerequisite_limit, 1)
    // 更新齿轮工坊：主包的候选里没有它自己
    assert.deepEqual(
      submissionDetail(ADMIN, 30).options.dlc_masters?.map((o) => o.item_id),
      [PIXEL],
    )
    // 账号 2：没有前置模组
    assert.deepEqual(submissionDetail(MEMBER, 29).options.prerequisites, [])
    // 账号 3：网易配置没读到，候选照样给（空的）
    const empty = submissionDetail(ADMIN, 24).options
    assert.deepEqual([empty.status, empty.prerequisites, empty.dlc_masters, empty.prerequisite_limit], ['pending', [], [], 1])
  })

  test('现状：副包带主包和名单；主包带副包名单；前置带名字（已不在候选里的也有）；详情里没有的为 null', () => {
    const slave = submissionDetail(ADMIN, 30).base
    assert.deepEqual([slave?.dlc?.type, slave?.dlc?.master?.item_name, slave?.dlc?.slaves.length], ['slave', '像素画框', 2])
    assert.deepEqual([slave?.form?.dlc_type, slave?.form?.dlc_master, slave?.form?.prerequisite_item_ids], ['slave', PIXEL, [CORE]])
    assert.deepEqual(slave?.prerequisites, [{ item_id: CORE, item_name: '核心前置库' }])
    const master = submissionDetail(MEMBER, 29).base
    assert.deepEqual([master?.dlc?.type, master?.dlc?.master, master?.dlc?.slaves.map((w) => w.item_name)], ['master', null, ['田园厨房', '迷你农场']])
    assert.equal(master?.form?.dlc_master, undefined)
    const star = submissionDetail(ADMIN, 33)
    assert.deepEqual(star.base?.prerequisites, [{ item_id: REDSTONE, item_name: '旧版红石前置' }])
    assert.equal(
      star.options.prerequisites?.some((o) => o.item_id === REDSTONE),
      false,
    )
    // 网易上就是这样、没改：不查（即使已不在候选里）
    assert.equal(star.blockers.includes('prerequisite_item_ids'), false)
    assert.equal(submissionDetail(ADMIN, 24).base?.dlc, null)
  })

  test('更新：读到现状后预填 dlc_type、prerequisite_item_ids（副包另有 dlc_master）', (t) => {
    t.mock.timers.enable({ apis: ['Date'], now: Date.now() })
    const pixel = submissionOptions(ADMIN).listings.find((l) => l.component_id === 7 && l.platform === 'pe')
    assert.ok(pixel)
    const made = createSubmission(ADMIN, { kind: 'update', account_id: 1, platform: 'pe', listing_id: pixel.id })
    t.mock.timers.tick(6000)
    const d = submissionDetail(ADMIN, made.id)
    assert.deepEqual([d.form.dlc_type, d.form.dlc_master, d.form.prerequisite_item_ids], ['master', undefined, []])
    assert.deepEqual(d.base?.dlc?.slaves.map((w) => w.item_name), ['齿轮工坊', '节日相框包'])
    // 主包没改：没有 dlc_type 这一条
    assert.equal(d.blockers.includes('dlc_type'), false)
    // 改成不设：挡住（主包这一侧不能改）
    const off = patchSubmission(ADMIN, d.id, d.revision, { dlc_type: 'off' })
    assert.equal(off.blocker_details?.dlc_type, '这件是主包：主包那一侧这一版不能在这里改（改副包名单去改各个副包指向谁）')
    const back = patchSubmission(ADMIN, d.id, off.revision, { dlc_type: 'master' })
    assert.equal(back.blockers.includes('dlc_type'), false)
  })
})

describe('三条 blockers', () => {
  test('新建设成副包：选了候选里的主包和前置时没有这一组的问题', () => {
    const d = submissionDetail(ADMIN, 34)
    assert.deepEqual([d.form.dlc_type, d.form.dlc_master, d.form.prerequisite_item_ids], ['slave', GEAR, [CORE]])
    assert.deepEqual(
      d.blockers.filter((b) => ['dlc_type', 'dlc_master', 'prerequisite_item_ids'].includes(b)),
      [],
    )
  })

  test('副包没选主包：未填；前置不在候选里：不符；网易上是主包而改成不设：一句话；排在资料那几条之后、电脑版之前', () => {
    const d = submissionDetail(MEMBER, 31)
    assert.deepEqual([d.blocker_details?.dlc_master, d.blocker_details?.prerequisite_item_ids], ['未填：主包', '不符：前置组件'])
    const travel = submissionDetail(MEMBER, 29)
    assert.equal(travel.blocker_details?.dlc_type, '这件是主包：主包那一侧这一版不能在这里改（改副包名单去改各个副包指向谁）')
    const order = d.blockers
    assert.ok(order.indexOf('price') < order.indexOf('dlc_master'))
    assert.ok(order.indexOf('dlc_master') < order.indexOf('prerequisite_item_ids'))
    // 选上候选里的主包：dlc_master 没了；选的主包不在候选里：不符；新建不能设主包
    const fixed = patchSubmission(MEMBER, 31, d.revision, { dlc_master: PIXEL, prerequisite_item_ids: [CORE] })
    assert.deepEqual([fixed.blockers.includes('dlc_master'), fixed.blockers.includes('prerequisite_item_ids')], [false, false])
    const stranger = patchSubmission(MEMBER, 31, fixed.revision, { dlc_master: '4620000000000000001' })
    assert.equal(stranger.blocker_details?.dlc_master, '不符：主包')
    const master = patchSubmission(MEMBER, 31, stranger.revision, { dlc_type: 'master', dlc_master: null })
    assert.equal(master.blocker_details?.dlc_type, '主包那一侧这一版不能在这里设：要做主包，让各个副包指向它')
    // 不设：主包不查（留在资料里也不查）
    const off = patchSubmission(MEMBER, 31, master.revision, { dlc_type: 'off', dlc_master: '4620000000000000001' })
    assert.deepEqual([off.blockers.includes('dlc_type'), off.blockers.includes('dlc_master')], [false, false])
  })

  test('更新：主包是自己、前置是自己时各一句；超过上限一句', () => {
    const d = submissionDetail(ADMIN, 33)
    const self = d.item_id
    const own = patchSubmission(ADMIN, 33, d.revision, { dlc_type: 'slave', dlc_master: self, prerequisite_item_ids: [self] })
    assert.deepEqual([own.blocker_details?.dlc_master, own.blocker_details?.prerequisite_item_ids], ['主包不能是这件作品自己', '前置组件不能是这件作品自己'])
    const two = patchSubmission(ADMIN, 33, own.revision, { prerequisite_item_ids: [CORE, REDSTONE] })
    assert.equal(two.blocker_details?.prerequisite_item_ids, '前置组件最多 1 个')
    // 改回网易上的：不查
    const back = patchSubmission(ADMIN, 33, two.revision, { dlc_type: 'off', dlc_master: null, prerequisite_item_ids: [REDSTONE] })
    assert.deepEqual(
      back.blockers.filter((b) => ['dlc_type', 'dlc_master', 'prerequisite_item_ids'].includes(b)),
      [],
    )
  })
})

describe('资料的形状', () => {
  test('bad_dlc_type、bad_dlc_master、bad_prerequisite_item_ids；编号去空白、前置去重', () => {
    const d = submissionDetail(ADMIN, 34)
    assert.equal(rejected(() => patchSubmission(ADMIN, 34, d.revision, { dlc_type: 'primary' })).code, 'bad_dlc_type')
    assert.equal(rejected(() => patchSubmission(ADMIN, 34, d.revision, { dlc_master: 4620 })).code, 'bad_dlc_master')
    assert.equal(rejected(() => patchSubmission(ADMIN, 34, d.revision, { dlc_master: '46203581026647913' })).code, 'bad_dlc_master')
    assert.equal(rejected(() => patchSubmission(ADMIN, 34, d.revision, { prerequisite_item_ids: CORE })).code, 'bad_prerequisite_item_ids')
    assert.equal(rejected(() => patchSubmission(ADMIN, 34, d.revision, { prerequisite_item_ids: ['abc'] })).code, 'bad_prerequisite_item_ids')
    const saved = patchSubmission(ADMIN, 34, d.revision, { dlc_master: ` ${PIXEL} `, prerequisite_item_ids: [CORE, ` ${CORE}`] })
    assert.deepEqual([saved.form.dlc_master, saved.form.prerequisite_item_ids], [PIXEL, [CORE]])
  })

  test('不是手机版 add-ons 的提交：这一组不查形状、不进 blockers', () => {
    const pc = createSubmission(ADMIN, { kind: 'new', account_id: 1, platform: 'pc' })
    const saved = patchSubmission(ADMIN, pc.id, pc.revision, { dlc_type: 'whatever', prerequisite_item_ids: 1 })
    assert.equal(saved.form.dlc_type, 'whatever')
    assert.equal(saved.options.supported, false)
    assert.deepEqual(
      saved.blockers.filter((b) => ['dlc_type', 'dlc_master', 'prerequisite_item_ids'].includes(b)),
      [],
    )
  })
})
