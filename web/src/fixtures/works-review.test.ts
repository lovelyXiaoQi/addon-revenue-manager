/*
 * 示例的假服务端：作品的审核状态与审核意见（同 internal/reviews、works/review.go，提交 2b2a879）——谁能看、意见原文只给 works.operate
 * 和组件的负责人、各轮新的在前、刷新（每件每分钟 2 次、账号 3 读不成记成没读成、从未提审的网易说没有）、作品操作列表里的摘要、
 * 审核驳回未处理。单独一个文件：从没动过的示例数据开始。
 */
import assert from 'node:assert/strict'
import { describe, test } from 'node:test'

import { patchComponent } from './components.ts'
import { NOW } from './now.ts'
import { WorkRejection, sampleRefreshWorkReview, sampleReviewStops, sampleStartWork, sampleWork, sampleWorkReview, type WorkViewer } from './works.ts'

const ADMIN: WorkViewer = { id: 1, name: '管理员', operate: true }
/** 成员丁：看得到组件（items.view），没有作品操作权限，是方块家具的负责人。 */
const DING: WorkViewer = { id: 6, name: '成员丁', operate: false, items: true, memberId: 4 }
/** 成员甲：看不到组件，是齿轮工坊的负责人。 */
const JIA: WorkViewer = { id: 2, name: '成员甲', operate: false, items: false, memberId: 1 }

function rejected(run: () => unknown): { status: number; code: string; retryAfter: unknown } {
  try {
    run()
  } catch (error) {
    if (error instanceof WorkRejection) return { status: error.status, code: error.code, retryAfter: error.extra?.retry_after }
    throw error
  }
  throw new Error('没有被拒')
}

describe('看', () => {
  test('像素画框：最近一轮驳回（打包错误码 41、意见保留换行），是推断的一轮（标识是反馈的时刻）；之前三轮新的在前；读于 3 小时前', () => {
    const r = sampleWorkReview(ADMIN, 71)
    assert.deepEqual([r.status, r.latest?.status, r.latest?.pack_error_code, r.latest?.has_feedback, r.can_view_feedback], ['reject', 'reject', 41, true, true])
    assert.ok(r.latest?.feedback?.includes('\n1. behavior_packs/'))
    assert.deepEqual([r.latest?.inferred, r.latest?.apply_review_time, r.apply_review_time], [true, r.latest?.op_time, '2026-12-05T08:20:11.000000+00:00'])
    assert.deepEqual(
      r.previous.map((x) => [x.apply_review_time.slice(0, 16), x.status, x.inferred]),
      [
        ['2026-12-05T08:20', 'reject', false],
        ['2026-11-28T03:00', 'online', false],
        ['2026-11-27T02:10', 'reject', false],
      ],
    )
    // 意见原文里的尖括号照原样给（页面当纯文字显示）
    assert.equal(r.previous[2]?.feedback, '简介里有站外链接和「<b>官方推荐</b>」字样，请删除后重新提交。')
    assert.deepEqual([r.fetched_at, r.fetch_outcome], [NOW - 3 * 3600, 'ok'])
    assert.equal(r.latest?.op_at, Date.parse('2026-12-05T08:20:31Z') / 1000)
  })

  test('意见原文只给 works.operate 和组件的负责人；别人只知道有；都没有的 403', () => {
    const other = sampleWorkReview(DING, 71)
    assert.deepEqual([other.can_view_feedback, other.latest?.feedback, other.latest?.feedback_hidden, other.latest?.has_feedback], [false, null, true, true])
    const own = sampleWorkReview(DING, 51)
    assert.deepEqual([own.can_view_feedback, own.previous[0]?.feedback], [true, '第 3 张截图里出现了其他游戏的界面，请替换。'])
    // 看不到组件、但是负责人：能看自己负责的
    assert.equal(sampleWorkReview(JIA, 11).previous[0]?.feedback_hidden, false)
    assert.equal(rejected(() => sampleWorkReview(JIA, 71)).status, 403)
    assert.equal(rejected(() => sampleWorkReview({ id: 9, name: '访客', operate: false }, 71)).status, 403)
    assert.equal(rejected(() => sampleWorkReview(ADMIN, 999)).status, 404)
    // 没有查看权限、只可能是负责人的：不存在和不是负责人一样回 403
    assert.equal(rejected(() => sampleWorkReview(JIA, 999)).status, 403)
  })

  test('审核中：最近一轮没有审核动作的时刻；从未提审的网易说没有；没读过的 latest 为 null', () => {
    const reviewing = sampleWorkReview(ADMIN, 81)
    assert.deepEqual([reviewing.latest?.status, reviewing.latest?.op_time, reviewing.latest?.op_at], ['reviewing', '', null])
    const never = sampleWorkReview(ADMIN, 111)
    assert.deepEqual([never.latest, never.fetch_outcome], [null, 'none'])
    assert.deepEqual([sampleWorkReview(ADMIN, 21).latest, sampleWorkReview(ADMIN, 21).fetched_at, sampleWorkReview(ADMIN, 21).fetch_outcome], [null, null, ''])
  })

  test('作品操作列表带最近一轮的摘要（没有意见原文）', () => {
    const brief = sampleWork(ADMIN, 71).review
    assert.deepEqual([brief?.status, brief?.pack_error_code, brief?.has_feedback, brief?.inferred], ['reject', 41, true, true])
    assert.equal(brief !== null && 'feedback' in brief, false)
    assert.equal(sampleWork(ADMIN, 21).review, null)
  })
})

describe('刷新', () => {
  test('works.operate 才能刷新；每件每分钟最多 2 次（429 带 retry_after）', (t) => {
    t.mock.timers.enable({ apis: ['Date'], now: Date.now() })
    assert.equal(rejected(() => sampleRefreshWorkReview(DING, 81)).status, 403)
    const r = sampleRefreshWorkReview(ADMIN, 81)
    assert.deepEqual([r.latest?.source, r.fetch_outcome, r.can_view_feedback], ['refresh', 'ok', true])
    sampleRefreshWorkReview(ADMIN, 81)
    const limited = rejected(() => sampleRefreshWorkReview(ADMIN, 81))
    assert.deepEqual([limited.status, limited.code], [429, 'review_refresh_too_often'])
    assert.ok(typeof limited.retryAfter === 'number' && limited.retryAfter > 0 && limited.retryAfter <= 60)
    t.mock.timers.tick(61_000)
    assert.equal(sampleRefreshWorkReview(ADMIN, 81).fetch_outcome, 'ok')
  })

  test('账号 3 读不成：409 netease_unavailable，之后看到的是没读成；从未提审的网易说没有', () => {
    assert.deepEqual(
      (({ status, code }) => [status, code])(rejected(() => sampleRefreshWorkReview(ADMIN, 51))),
      [409, 'netease_unavailable'],
    )
    assert.equal(sampleWorkReview(ADMIN, 51).fetch_outcome, 'failed')
    assert.equal(sampleRefreshWorkReview(ADMIN, 111).fetch_outcome, 'none')
  })
})

describe('审核驳回未处理', () => {
  test('像素画框（最近一轮驳回在两天前：从那条反馈的时刻算）；负责人照组件；之后提审了就不算', (t) => {
    t.mock.timers.enable({ apis: ['Date'], now: Date.now() })
    const now = NOW
    assert.deepEqual(
      sampleReviewStops(now).map((s) => [s.listing_id, s.at, s.owner]),
      [[71, Date.parse('2026-12-05T08:20:31Z') / 1000, null]],
    )
    patchComponent(7, { owner_member_id: 1 })
    try {
      assert.equal(sampleReviewStops(now)[0]?.owner, 1)
    } finally {
      patchComponent(7, { owner_member_id: null })
    }
    // 不到 24 小时的不算
    assert.deepEqual(sampleReviewStops(Date.parse('2026-12-06T08:00:00Z') / 1000), [])
    sampleStartWork(ADMIN, 71, { kind: 'apply_review' })
    assert.deepEqual(sampleReviewStops(now), [])
  })
})
