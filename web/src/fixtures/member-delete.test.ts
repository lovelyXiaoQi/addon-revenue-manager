import assert from 'node:assert/strict'
import { test } from 'node:test'

import { memberDeleteBlockers } from './member-delete.ts'
import { MEMBERS } from './members.ts'

test('示例成员不能删的原因：甲乙丙丁三样都有；己只有打款；庚只在还没生效的比例里；戊、辛能删', () => {
  assert.deepEqual(
    MEMBERS.map((m) => [m.name, memberDeleteBlockers(m.id)]),
    [
      ['成员甲', ['shares', 'earned', 'payments']],
      ['成员乙', ['shares', 'earned', 'payments']],
      ['成员丙', ['shares', 'earned', 'payments']],
      ['成员丁', ['shares', 'earned', 'payments']],
      ['成员戊', []],
      ['成员己', ['payments']],
      ['成员庚', ['shares']],
      ['成员辛', []],
    ],
  )
})
