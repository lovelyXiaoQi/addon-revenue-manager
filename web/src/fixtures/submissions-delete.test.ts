/*
 * 示例的「提交」假服务端的删除（同 internal/submissions/delete.go、routes_submissions.go）。单独一个文件：
 * node --test 每个文件一个进程，这里从没动过的示例数据开始。
 */
import assert from 'node:assert/strict'
import { describe, test } from 'node:test'

import {
  SubmissionRejection,
  closeForDeletedUser,
  deleteCancelled,
  deleteSubmission,
  submissionDetail,
  type SubmissionViewer,
} from './submissions.ts'

const viewer = (id: number, nodes: string[]): SubmissionViewer => ({ id, has: (n) => nodes.includes(n), incomeScope: 'own', memberId: null })
const ADMIN = viewer(1, ['uploads.submit', 'uploads.view.own', 'uploads.view.all', 'uploads.review'])
const MEMBER = viewer(2, ['uploads.submit', 'uploads.view.own'])

function rejected(run: () => unknown): { status: number; code: string; message: string } {
  try {
    run()
  } catch (error) {
    if (error instanceof SubmissionRejection) return { status: error.status, code: error.code, message: error.message }
    throw error
  }
  throw new Error('没有被拒')
}

describe('删除（同 internal/submissions/delete.go）', () => {
  test('只有已撤销的能删：提交人删自己的，审批人删任何人的；creator_deleted、reviewer_deleted 按置空的编号', () => {
    assert.equal(submissionDetail(MEMBER, 27).can.delete, true)
    assert.equal(submissionDetail(MEMBER, 30).can.delete, false)
    assert.equal(submissionDetail(ADMIN, 23).can.delete, true)
    // 已批准的永远不能删
    assert.equal(submissionDetail(ADMIN, 19).can.delete, false)
    const gone = submissionDetail(ADMIN, 22)
    assert.deepEqual([gone.created_by, gone.creator_name, gone.creator_deleted], [null, '', true])
    const reviewed = submissionDetail(ADMIN, 21)
    assert.deepEqual([reviewed.reviewer_name, reviewed.reviewer_deleted, reviewed.creator_deleted], ['', true, false])
    assert.equal(submissionDetail(ADMIN, 23).reviewer_deleted, false)
    // 没有审批记录的不算审批人被删
    assert.equal(submissionDetail(ADMIN, 27).reviewer_deleted, false)
  })

  test('删一份：不是已撤销 409 not_cancelled，别人的 403（成员看不到的是 404），删了之后 404', () => {
    const pending = rejected(() => deleteSubmission(MEMBER, 30))
    assert.deepEqual([pending.status, pending.code], [409, 'not_cancelled'])
    assert.match(pending.message, /待审批/)
    assert.equal(rejected(() => deleteSubmission(ADMIN, 19)).message, '已批准的提交不能删除')
    assert.equal(rejected(() => deleteSubmission(MEMBER, 23)).status, 404)
    // 看得到全部、但没有审批权：别人的 403
    assert.equal(rejected(() => deleteSubmission(viewer(3, ['uploads.view.all']), 23)).status, 403)
    assert.deepEqual(deleteSubmission(MEMBER, 27), { ok: true })
    assert.equal(rejected(() => submissionDetail(MEMBER, 27)).status, 404)
  })

  test('全部删除：mine 只删自己建的；审批人 mine=false 删所有人的；一次删不完时 remaining 不为 0，接着调', () => {
    const mine = deleteCancelled(MEMBER, false)
    // 没有审批权：mine=false 照样只删自己的
    assert.deepEqual(mine, { deleted: 2, ids: [20, 21], remaining: 0 })
    const first = deleteCancelled(ADMIN, false)
    assert.deepEqual([first.ids, first.remaining], [[22, 23], 1])
    // 发送结果不明之后放弃的（#49）也是已撤销的
    assert.deepEqual(deleteCancelled(ADMIN, false), { deleted: 1, ids: [49], remaining: 0 })
    assert.deepEqual(deleteCancelled(ADMIN, false), { deleted: 0, ids: [], remaining: 0 })
    assert.equal(rejected(() => deleteCancelled(viewer(3, ['uploads.view.all']), true)).status, 403)
  })

  test('删账号时：他没结束的撤销、文件清掉；他建的、他审批的编号置空', () => {
    const cancelled = closeForDeletedUser(6)
    // 成员丁：#26 待审批 → 撤销；#28 已批准不动；#23 已撤销不动
    assert.equal(cancelled, 1)
    const d = submissionDetail(ADMIN, 26)
    assert.deepEqual([d.state, d.creator_deleted, d.files.every((f) => f.purged_at !== null)], ['cancelled', true, true])
    assert.deepEqual([submissionDetail(ADMIN, 28).state, submissionDetail(ADMIN, 28).creator_deleted], ['approved', true])
    closeForDeletedUser(1)
    assert.equal(submissionDetail(ADMIN, 28).reviewer_deleted, true)
  })
})
