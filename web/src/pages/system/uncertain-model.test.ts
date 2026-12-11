import assert from 'node:assert/strict'
import { test } from 'node:test'

import type { SendCheckItem } from '@/types/submissions'

import { ageText, blockLabel, choiceBlock, createTimeOf, defaultPick, matchGate, matchTag, orderedFound, sameFoundLabel, selectableFound, splitBlockers } from './uncertain-model.ts'

const item = (item_id: string, over: Partial<SendCheckItem> = {}): SendCheckItem => ({
  item_id,
  name: item_id,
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

test('多久了：分钟、小时、天', () => {
  assert.deepEqual([ageText(0), ageText(12 * 60 + 30), ageText(3600), ageText(5 * 3600 + 20 * 60), ageText(26 * 3600), ageText(3 * 86400)], ['0 分钟', '12 分钟', '1 小时', '5 小时 20 分钟', '1 天 2 小时', '3 天'])
})

const b = (code: string) => ({ code, detail: '' })

test('不能了结的原因的短词；两种了结都有的摆一行', () => {
  assert.deepEqual(
    ['submission_open', 'resolve_too_soon', 'list_incomplete', 'same_name_found', 'nothing_found', 'already_resolved', 'later'].map(blockLabel),
    ['那份提交还没定结论', '未满 24 小时', '作品列表不完整', '有同名的新作品，可能是那次建成的：只能选中它', '没有能选的作品', '已了结', 'later'],
  )
  const split = splitBlockers({
    can: { not_created: false, matched: false },
    blockers: { not_created: [b('submission_open'), b('resolve_too_soon')], matched: [b('submission_open'), b('nothing_found')] },
  })
  assert.deepEqual(
    [split.common.map((x) => x.code), split.notCreated.map((x) => x.code), split.matched.map((x) => x.code)],
    [['submission_open'], ['resolve_too_soon'], ['nothing_found']],
  )
  // 能做的那一种不列原因
  assert.deepEqual(splitBlockers({ can: { not_created: false, matched: true }, blockers: { not_created: [b('same_name_found')], matched: [] } }).notCreated.length, 1)
})

test('认法的标签；同名的、就是它的在前；不是它的不能选；默认选凭地址认出来的那件，没有时第一件能选的', () => {
  assert.deepEqual([matchTag('same').label, matchTag('same', 'url').label, matchTag('unknown').label, matchTag('different').label], ['就是它', '就是它', '认不出', '不是它'])
  // 只凭资源包 md5 认出来的：可能是另建的，说法和标记分开
  assert.deepEqual(matchTag('same', 'md5'), { tone: 'warn', label: '可能是它' })
  assert.equal(sameFoundLabel([item('a', { match: 'same', match_by: 'md5' })]), '有只凭资源包 md5 认出来的：确认后选中它')
  assert.equal(sameFoundLabel([item('a', { match: 'same', match_by: 'md5' }), item('b', { match: 'same', match_by: 'url' })]), '认出了那次建成的作品：只能选中它')
  assert.equal(sameFoundLabel([item('a', { match: 'same', match_by: 'md5' }), item('b', { match: 'same', match_by: 'md5' })]), '有 2 件只凭资源包 md5 认出来的：确认后选中一件')
  const found = [item('a'), item('b', { match: 'different', same_name: true }), item('c', { match: 'same', match_by: 'url' }), item('d', { same_name: true })]
  assert.deepEqual(orderedFound(found).map((x) => x.item_id), ['b', 'd', 'c', 'a'])
  assert.deepEqual(selectableFound(found).map((x) => x.item_id), ['d', 'c', 'a'])
  // 凭地址认出了 c：默认选它，别的都灭掉（短词）
  assert.equal(defaultPick(found), 'c')
  assert.deepEqual(
    found.map((x) => choiceBlock(found, x)),
    ['已凭地址认出另一件', '已凭地址认出另一件', '', '已凭地址认出另一件'],
  )
  // 只凭 md5 的几件：各自能选；没有认出来的：默认同名的
  const md5s = [item('m1', { match: 'same', match_by: 'md5', same_name: true }), item('m2', { match: 'same', match_by: 'md5', same_name: true })]
  assert.deepEqual([md5s.map((x) => choiceBlock(md5s, x)), defaultPick(md5s)], [['', ''], 'm1'])
  assert.equal(defaultPick([item('a'), item('d', { same_name: true })]), 'd')
  assert.equal(defaultPick([item('x', { match: 'different' })]), null)
})

test('作品列表里的建立时刻原文（六位小数、UTC）→ Unix 秒；空的、认不出时 null', () => {
  assert.equal(createTimeOf('2026-12-07T04:21:07.512000+00:00'), Date.UTC(2026, 11, 7, 4, 21, 7) / 1000)
  assert.equal(createTimeOf(''), null)
  assert.equal(createTimeOf('不是时间'), null)
})

test('就是这一件：认出来就是它、同名的直接能选；别的要勾确认，离最后一次写满 24 小时、列表完整才能选', () => {
  const at = { resolvable_at: 1000 }
  assert.deepEqual(matchGate(item('a', { match: 'same', match_by: 'url' }), at, false, 0), { needsConfirm: false, needsPlatform: false, tooSoon: false, allowed: true, after: 1000 })
  assert.deepEqual(matchGate(item('b', { same_name: true }), at, false, 0), { needsConfirm: false, needsPlatform: false, tooSoon: false, allowed: true, after: 1000 })
  assert.deepEqual(matchGate(item('c'), at, true, 999), { needsConfirm: true, needsPlatform: false, tooSoon: true, allowed: false, after: 1000 })
  assert.deepEqual(matchGate(item('c'), at, false, 1000), { needsConfirm: true, needsPlatform: false, tooSoon: false, allowed: false, after: 1000 })
  assert.deepEqual(matchGate(item('c'), at, true, 1000), { needsConfirm: true, needsPlatform: false, tooSoon: false, allowed: true, after: 1000 })
  // 只凭资源包 md5 认出来的：直接能选，但要勾「在网易的网页上看过，确实是那次建的」
  assert.deepEqual(matchGate(item('d', { match: 'same', match_by: 'md5' }), at, false, 0), { needsConfirm: false, needsPlatform: true, tooSoon: false, allowed: true, after: 1000 })
  assert.equal(blockLabel('same_found'), '认出了那次建成的作品：只能选中它')
})
