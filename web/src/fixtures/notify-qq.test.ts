/*
 * 示例模式里「群里确认目标群时自动建 QQ 渠道」（同 notify.EnsureQQChannel）：确认的那一刻记一下，还没有 QQ 渠道时建一个
 * （启用、默认类别、名字「QQ 群」，重名时加序号），已经有的不动；切换示例状态时 QQ 渠道跟着有没有、不会多出第二个。
 * 还有通知发不到群里的两类问题（没有 QQ 渠道、QQ 渠道停用）和总览的「没有启用的通知渠道」（同 qqchan.channelProblems、
 * routes_overview.go）。
 */
import assert from 'node:assert/strict'
import { afterEach, describe, mock, test } from 'node:test'

import type { Todo } from '@/types/overview'

import {
  NOTIFY_CATEGORIES,
  ensureSampleQqChannel,
  patchSampleChannel,
  sampleChannels,
  sampleNotifyTodos,
  sampleUnroutedCount,
  setSampleChannelsFor,
  setSampleQqChannel,
} from './notify.ts'
import {
  type QqScenario,
  newSampleQqCode,
  sampleQqChannelProblems,
  sampleQqState,
  scenarioChannels,
  setSampleQqScenario,
  takeSampleQqConfirmed,
} from './notify-qq.ts'

const qqChannels = () => sampleChannels().filter((c) => c.type === 'qq')
const DEFAULTS = NOTIFY_CATEGORIES.filter((c) => c.default).map((c) => c.key)

/** 同 api/endpoints/notify-qq.ts 的 switchSampleQq（那个文件引用了请求层，这里加载不了）。 */
function switchTo(s: QqScenario) {
  setSampleQqScenario(s)
  setSampleChannelsFor(scenarioChannels(s))
}

/** 同 api/endpoints/notify-qq.ts 的 sampleBot 里的问题：QQ 渠道照示例渠道算。 */
const channelProblems = () => sampleQqChannelProblems(sampleQqState(), qqChannels()[0])

/** 把 Date.now 换成「现在 + 偏移」，返回改偏移的函数（一开始偏移 0）。 */
function laterBy(): (ms: number) => void {
  const start = Date.now()
  let offset = 0
  mock.method(Date, 'now', () => start + offset)
  return (ms) => {
    offset = ms
  }
}

afterEach(() => {
  mock.restoreAll()
  switchTo('online')
})

describe('示例：通知发不到群里、哪儿都发不出去', () => {
  test('没有 QQ 渠道：机器人在用、目标群已确认，问题 channel_missing，从确认的时刻算起', () => {
    switchTo('no_channel')
    assert.equal(qqChannels().length, 0)
    assert.deepEqual(channelProblems(), [{ problem: 'channel_missing', reason: '', since: sampleQqState().target.confirmed_at }])
  })

  test('QQ 渠道停用：问题 channel_disabled，从渠道最近一次修改算起；换回在线时渠道重新启用、问题没了', () => {
    switchTo('channel_disabled')
    const [qq] = qqChannels()
    assert.ok(qq)
    assert.equal(qq.is_active, false)
    assert.deepEqual(channelProblems(), [{ problem: 'channel_disabled', reason: '', since: qq.updated_at }])
    switchTo('online')
    assert.equal(qqChannels()[0]?.is_active, true)
    assert.deepEqual(channelProblems(), [])
  })

  test('机器人没配置、目标群没确认或被移出时不报（同 qqchan.channelProblems）', () => {
    switchTo('none')
    assert.deepEqual(channelProblems(), [])
    switchTo('removed')
    setSampleQqChannel(false)
    assert.deepEqual(channelProblems(), [])
    const s = sampleQqState()
    assert.deepEqual(sampleQqChannelProblems({ ...s, target: { ...s.target, state: 'unavailable' } }, undefined)[0]?.problem, 'channel_missing')
    assert.deepEqual(sampleQqChannelProblems({ ...s, running: false, target: { ...s.target, state: 'confirmed' } }, undefined), [])
  })

  test('没有启用的渠道：飞书都停了、QQ 没配置，最近 24 小时的群通知都算没发出；换回别的状态时停掉的飞书渠道重新启用', () => {
    const activeBefore = sampleChannels().filter((c) => c.type === 'feishu' && c.is_active).map((c) => c.id)
    assert.equal(sampleUnroutedCount(), 0)
    switchTo('no_active_channel')
    assert.equal(sampleChannels().some((c) => c.is_active), false)
    const count = sampleUnroutedCount()
    assert.ok(count > 0)
    assert.deepEqual(sampleNotifyTodos([]), [{ kind: 'notify_no_channel', count }])
    switchTo('online')
    assert.deepEqual(
      sampleChannels().filter((c) => c.type === 'feishu' && c.is_active).map((c) => c.id),
      activeBefore,
    )
    assert.deepEqual(sampleNotifyTodos([]), [])
  })

  test('没有启用的渠道排在 QQ 的前面；QQ 已经报了没有 QQ 渠道、QQ 渠道停用时只列 QQ 那条', () => {
    switchTo('no_active_channel')
    const since = 1_796_620_000
    const offline: Todo = { kind: 'qq_problem', problem: 'offline', reason: '', since }
    const review: Todo = { kind: 'qq_review', count: 1, channel_id: 5 }
    const count = sampleUnroutedCount()
    assert.deepEqual(sampleNotifyTodos([offline, review]), [{ kind: 'notify_no_channel', count }, offline, review])
    for (const problem of ['channel_missing', 'channel_disabled']) {
      const specific: Todo = { kind: 'qq_problem', problem, reason: '', since }
      assert.deepEqual(sampleNotifyTodos([offline, specific]), [offline, specific])
    }
  })
})

describe('示例：确认目标群时自动建 QQ 渠道', () => {
  test('没有 QQ 渠道时建一个：启用、默认类别（不含打款提醒）、名字「QQ 群」；再来一次不重复建', () => {
    setSampleQqChannel(false)
    assert.equal(qqChannels().length, 0)
    assert.equal(ensureSampleQqChannel(), true)
    const [made, ...rest] = qqChannels()
    assert.equal(rest.length, 0)
    assert.equal(made?.name, 'QQ 群')
    assert.equal(made?.is_active, true)
    assert.deepEqual(made?.categories, DEFAULTS)
    assert.ok(!made?.categories.includes('payout'))
    assert.equal(ensureSampleQqChannel(), false)
    assert.equal(qqChannels().length, 1)
  })

  test('已经有的（停用的也算）不动', () => {
    const [before] = qqChannels()
    assert.ok(before)
    patchSampleChannel(before.id, { is_active: false })
    assert.equal(ensureSampleQqChannel(), false)
    assert.deepEqual(
      qqChannels().map((c) => [c.id, c.is_active]),
      [[before.id, false]],
    )
  })

  test('和已有的渠道重名时加序号', () => {
    setSampleQqChannel(false)
    const feishu = sampleChannels().find((c) => c.type === 'feishu')
    assert.ok(feishu)
    const original = feishu.name
    patchSampleChannel(feishu.id, { name: 'QQ 群' })
    try {
      assert.equal(ensureSampleQqChannel(), true)
      assert.deepEqual(qqChannels().map((c) => c.name), ['QQ 群 2'])
    } finally {
      patchSampleChannel(feishu.id, { name: original })
    }
  })

  test('切换示例状态：自动建的跟着去掉；加回来时已有 QQ 渠道就不再加第二个', () => {
    setSampleQqChannel(false)
    ensureSampleQqChannel()
    setSampleQqChannel(true)
    assert.equal(qqChannels().length, 1)
    setSampleQqChannel(false)
    assert.equal(qqChannels().length, 0)
    setSampleQqChannel(true)
    assert.equal(qqChannels().length, 1)
  })

  test('群确认码过了 12 秒「在群里发了」：目标群确认，记一次（取一次就清掉）', () => {
    setSampleQqScenario('online')
    const after = laterBy()
    const before = sampleQqState().target.confirmed_at
    newSampleQqCode()
    assert.equal(takeSampleQqConfirmed(), false)
    after(11_000)
    assert.equal(sampleQqState().target.confirmed_at, before)
    assert.equal(takeSampleQqConfirmed(), false)
    after(13_000)
    const state = sampleQqState()
    assert.equal(state.target.state, 'confirmed')
    assert.notEqual(state.target.confirmed_at, before)
    assert.equal(takeSampleQqConfirmed(), true)
    assert.equal(takeSampleQqConfirmed(), false)
  })

  test('换示例状态时清掉没取的确认', () => {
    setSampleQqScenario('online')
    const after = laterBy()
    newSampleQqCode()
    after(13_000)
    sampleQqState()
    setSampleQqScenario('none')
    assert.equal(takeSampleQqConfirmed(), false)
  })
})
