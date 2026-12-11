import assert from 'node:assert/strict'
import { describe, test } from 'node:test'

import type { SendRetry } from '@/types/submissions'

import {
  afterApproval,
  blockLabel,
  bodyRows,
  checkOutcomeLabel,
  matchedByMD5,
  needsPick,
  recognizedOf,
  retryBlockLabelOf,
  sendErrorLabel,
  bodyValueText,
  countdownText,
  errorLabel,
  errorStage,
  fileTarget,
  foundGroups,
  itemTail,
  neteaseErrorLines,
  outcomeLabel,
  progressPercent,
  receiptOf,
  retryBlockLabel,
  retryFacts,
  sendNote,
  sendPhaseLabel,
  sendStepIndex,
} from './send-model.ts'
import { STATE_FILTERS, stateTag } from './upload-model.ts'

const pending = { body: '<回执原文：文件 #3501（steampunk.mcaddon），传完才有>', file_type: 'zip_package', sign: '<签名>' }
const done = { body: '<已传：文件 #3502（icon.png）的回执原文>', file_type: 'image', sign: '<已传：签名>' }

describe('发往网易：叫法', () => {
  test('五个新状态的徽标、筛选里都有；发送中带阶段', () => {
    assert.deepEqual(
      (['sending', 'sent', 'failed', 'unknown', 'confirm_queue'] as const).map((s) => stateTag(s).label),
      ['发送中', '已传到网易', '发送失败', '结果不明', '等确认排队'],
    )
    assert.ok((['sending', 'sent', 'failed', 'unknown', 'confirm_queue'] as const).every((s) => STATE_FILTERS.includes(s)))
    assert.deepEqual(['uploading', 'awaiting_commit', 'committing', 'writing', ''].map(sendPhaseLabel), ['传文件中', '待确认', '写作品中', '写作品中', ''])
    assert.deepEqual(['uploading', 'awaiting_commit', 'writing', ''].map(sendStepIndex), [0, 1, 2, -1])
    assert.equal(sendNote({ state: 'sending', send: { phase: 'awaiting_commit', error_code: '' } }), '待确认')
    assert.equal(sendNote({ state: 'failed', send: { phase: '', error_code: 'netease_rejected' } }), '网易拒绝')
    assert.equal(sendNote({ state: 'approved', send: null }), '')
    // 放弃了的和普通的已撤销分开
    assert.equal(sendNote({ state: 'cancelled', send: { phase: '', error_code: 'write_unknown', abandoned: true } }), '发送结果不明后放弃')
    assert.equal(sendNote({ state: 'cancelled', send: { phase: '', error_code: '', abandoned: false } }), '')
    assert.ok(afterApproval('confirm_queue') && !afterApproval('pending'))
  })

  test('代号：停在哪一步、短词；不认识的原样', () => {
    assert.deepEqual(
      ['upload_failed', 'master_read_failed', 'netease_rejected'].map((c) => [errorStage(c), errorLabel(c)]),
      [
        ['传文件', '传文件失败'],
        ['准备写', '读主包失败'],
        ['写作品', '网易拒绝'],
      ],
    )
    assert.deepEqual([errorStage('new_code'), errorLabel('new_code')], ['', 'new_code'])
    assert.deepEqual(['is_original', 'sync_pc_unverified', 'uncertain_write_recent'].map(blockLabel), ['没写是否原创', '同步生成电脑版未核实', '上次结果不明，未到时间'])
    assert.deepEqual(['retry_too_soon', 'checks_required', 'found_on_netease'].map(retryBlockLabel), ['未到时间', '有效核对不够', '核对发现了新作品'])
    assert.deepEqual(['found', 'matched', 'not_applied'].map(outcomeLabel), ['有写之后新出现的作品', '认出了这次建成的', '没生效'])
    assert.deepEqual(['list_incomplete', 'uncertain_create_unresolved', 'uncertain_create_found'].map(errorStage), ['准备写', '准备写', '准备写'])
    assert.equal(retryBlockLabel('list_incomplete'), '作品列表不完整')
  })
})

describe('发往网易：网易的原文与预览的正文', () => {
  test('errors 展开成「字段 → 文案」：嵌套的子字段、下标用点连起来', () => {
    assert.deepEqual(neteaseErrorLines({ item_name: ['作品名称已存在'], channel: { '1': ['尺寸不符', '格式不对'] } }), [
      { field: 'item_name', text: '作品名称已存在' },
      { field: 'channel.1', text: '尺寸不符；格式不对' },
    ])
    assert.deepEqual(neteaseErrorLines(null), [])
    assert.deepEqual(neteaseErrorLines('出错了'), [{ field: '', text: '出错了' }])
  })

  test('回执的占位认得出（已传 / 待传、文件名），嵌在数组里的也换成一句', () => {
    assert.deepEqual(receiptOf(pending), { uploaded: false, fileId: 3501, name: 'steampunk.mcaddon' })
    assert.deepEqual(receiptOf(done), { uploaded: true, fileId: 3502, name: 'icon.png' })
    assert.equal(receiptOf({ body: 'x', file_type: 'image', sign: 's' }), null)
    assert.equal(bodyValueText(pending), '回执（待传）steampunk.mcaddon')
    assert.equal(bodyValueText([{ channel_id: 3, channel_url: done, version: 2 }]), '[{"channel_id":3,"channel_url":"‹回执（已传）icon.png›","version":2}]')
    const rows = bodyRows({ item_name: '蒸汽朋克', res: [{ res_url: pending }], channel: [{ channel_url: done }, { channel_url: pending }], info: 'x'.repeat(200) })
    assert.deepEqual(
      rows.map((r) => [r.key, r.long, r.receipts]),
      [
        ['item_name', false, { uploaded: 0, pending: 0 }],
        ['res', false, { uploaded: 0, pending: 1 }],
        ['channel', false, { uploaded: 1, pending: 1 }],
        ['info', true, { uploaded: 0, pending: 0 }],
      ],
    )
    assert.equal(fileTarget({ secure: true, host: 'pfp.ps.netease.com' }), '私有 pfp.ps.netease.com')
  })
})

/** 核对列出的一件（只关心编号、认的结果、凭什么认出来的、落没落库）。 */
const item = (item_id: string, match: string, recorded = false, by = match === 'same' ? 'url' : '') => ({
  item_id,
  name: '',
  status: 'init',
  create_time: '',
  same_name: true,
  after_write: true,
  recorded,
  match,
  match_by: by,
  match_reason: '',
})

describe('发往网易：核对出来的作品', () => {
  test('按平台认的结果分开：已落库、就是它（凭地址）、可能是它（只凭资源包 md5）、认不出（含没给结果的）、不是它', () => {
    const g = foundGroups([item('a', 'same'), item('m', 'same', false, 'md5'), item('b', 'unknown'), item('c', 'different'), item('d', ''), item('e', '', true)])
    assert.deepEqual(
      [g.recorded, g.same, g.maybe, g.unknown, g.different].map((list) => list.map((x) => x.item_id)),
      [['e'], ['a'], ['m'], ['b', 'd'], ['c']],
    )
  })

  test('平台认出来的只凭资源包 md5：代号、核对结论、再发被挡的短词另说，不说「认出了」', () => {
    const md5 = { outcome: 'matched', found: [item('m', 'same', false, 'md5'), item('b', 'unknown')] }
    const url = { outcome: 'matched', found: [item('a', 'same')] }
    assert.deepEqual([matchedByMD5(md5), matchedByMD5(url), matchedByMD5(null)], [true, false, false])
    assert.deepEqual(
      [sendErrorLabel('uncertain_create_found', md5), retryBlockLabelOf('uncertain_create_found', md5), checkOutcomeLabel(md5)],
      ['只有资源包 md5 相同', '只有资源包 md5 相同', '只有资源包 md5 相同'],
    )
    assert.deepEqual([sendErrorLabel('uncertain_create_found', url), checkOutcomeLabel(url)], ['认出了那次建成的作品', '认出了这次建成的'])
    assert.equal(sendNote({ state: 'unknown', send: { phase: '', error_code: 'uncertain_create_found', check: md5 as never } }), '只有资源包 md5 相同')
  })

  test('认出来的怎么选：有凭地址的就是它（只凭 md5 的不能选）；没有的，只凭 md5 的一件就是它、几件要人选', () => {
    const both = [item('m', 'same', false, 'md5'), item('a', 'same')]
    assert.deepEqual([recognizedOf(both).url?.item_id, recognizedOf(both).md5.map((x) => x.item_id), needsPick({ found: both }), matchedByMD5({ found: both })], ['a', ['m'], false, false])
    const two = [item('m1', 'same', false, 'md5'), item('m2', 'same', false, 'md5')]
    assert.deepEqual([recognizedOf(two).url, needsPick({ found: two }), matchedByMD5({ found: two })], [null, true, true])
    assert.equal(needsPick({ found: [item('m1', 'same', false, 'md5')] }), false)
  })
})

describe('发往网易：进度与再发的条件', () => {
  test('字节进度、编号后几位、倒计时', () => {
    assert.equal(progressPercent({ sent: 7, size: 20 }), 35)
    assert.equal(progressPercent(null), 0)
    assert.equal(itemTail('4620998812034573301'), '…573301')
    assert.deepEqual([countdownText(1325), countdownText(3725), countdownText(-3)], ['22:05', '1:02:05', '0:00'])
  })

  test('再发：还要等几秒、有效核对 N / M、下一次核对最早几点、此刻核对算不算数', () => {
    const retry: SendRetry = { allowed: false, blocked: 'retry_too_soon', reason: '', wait_until: 1000, wait_seconds: 400, clean_checks: 0, checks_needed: 2, next_check_at: 1000 }
    assert.deepEqual(retryFacts(retry, 700), { waitLeft: 300, checks: '0 / 2', nextCheckAt: 1000, checkCountsNow: false })
    assert.deepEqual(retryFacts({ ...retry, clean_checks: 1, next_check_at: 1400 }, 1500), { waitLeft: 0, checks: '1 / 2', nextCheckAt: 1400, checkCountsNow: true })
    assert.equal(retryFacts({ ...retry, clean_checks: 2, next_check_at: 0 }, 2000).nextCheckAt, null)
  })
})
