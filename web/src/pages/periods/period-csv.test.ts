import assert from 'node:assert/strict'
import { describe, test } from 'node:test'

import { PERIOD_DETAILS } from '../../fixtures/periods.ts'
import { buildPeriodCsv, csvCell, csvFileName } from './period-csv.ts'

const NOW = 1_796_620_200

const nov = () => {
  const detail = PERIOD_DETAILS.find((d) => d.period.year === 2026 && d.period.month === 11)
  assert.ok(detail)
  return detail
}

/** 把 CSV 拆回行和格（只处理本文件生成的写法）。 */
function parse(csv: string): string[][] {
  const rows: string[][] = []
  let row: string[] = []
  let cell = ''
  let quoted = false
  for (let i = 0; i < csv.length; i++) {
    const ch = csv[i]
    if (quoted) {
      if (ch === '"' && csv[i + 1] === '"') {
        cell += '"'
        i++
      } else if (ch === '"') quoted = false
      else cell += ch
    } else if (ch === '"') quoted = true
    else if (ch === ',') {
      row.push(cell)
      cell = ''
    } else if (ch === '\r' && csv[i + 1] === '\n') {
      row.push(cell)
      rows.push(row)
      row = []
      cell = ''
      i++
    } else cell += ch
  }
  return rows
}

describe('CSV 单元格', () => {
  test('逗号、引号、换行要加引号', () => {
    assert.equal(csvCell('齿轮工坊'), '齿轮工坊')
    assert.equal(csvCell('a,b'), '"a,b"')
    assert.equal(csvCell('说"好"'), '"说""好"""')
    assert.equal(csvCell('第一行\n第二行'), '"第一行\n第二行"')
    assert.equal(csvCell(null), '')
    assert.equal(csvCell(4_268_000), '4268000')
  })

  test('可能被当成公式的文字前面加 \'', () => {
    assert.equal(csvCell('=1+1'), "'=1+1")
    assert.equal(csvCell('+86'), "'+86")
    assert.equal(csvCell('-x'), "'-x")
    assert.equal(csvCell('@SUM(A1)'), "'@SUM(A1)")
    assert.equal(csvCell({ raw: '-12.00' }), '-12.00') // 金额原样写出
  })

  test('和后端同一套规则：全角的 ＝＋－＠、空白开头的也加 \'（再按需加引号）', () => {
    assert.equal(csvCell('＝HYPERLINK("http://evil.test")'), '"\'＝HYPERLINK(""http://evil.test"")"')
    assert.equal(csvCell('＠SUM(1,2)'), '"\'＠SUM(1,2)"')
    assert.equal(csvCell('－1'), "'－1")
    assert.equal(csvCell(' =1+1'), "' =1+1")
    assert.equal(csvCell(`${String.fromCodePoint(0x3000)}=1+1`), `'${String.fromCodePoint(0x3000)}=1+1`)
    assert.equal(csvCell('\n=1+1'), '"\'\n=1+1"')
    assert.equal(csvCell('1=1'), '1=1')
  })
})

describe('结算期导出', () => {
  test('带 BOM、CRLF，数字没有千分位和货币符号', () => {
    const csv = buildPeriodCsv(nov(), { statusLabel: '待录入到账', exportedAt: NOW, own: false })
    assert.ok(csv.startsWith('﻿2026-11 结算期,2026-10-23 至 2026-11-21（北京时间）\r\n'))
    assert.ok(csv.endsWith('\r\n'))
    assert.ok(!csv.replaceAll('\r\n', '').includes('\n'))
    const rows = parse(csv.slice(1))
    assert.deepEqual(rows[1], ['状态', '待录入到账'])
    assert.deepEqual(rows[2], ['导出时间', '2026-12-07 13:10（北京时间）'])

    const at = (title: string) => rows.findIndex((r) => r[0] === title)
    const accounts = at('各账号到账')
    assert.deepEqual(rows[accounts + 1]?.slice(-2), ['流水', '计算后流水变化（钻）'])
    assert.deepEqual(rows[accounts + 1]?.slice(4, 9), ['到账金额（元）', '税费（元）', '共有成本（元）', '组件成本（元）', '净额（元）'])
    // 算的时候没有扣除项：税费、共有成本、组件成本是 0，净额就是到账
    assert.deepEqual(rows[accounts + 2], ['账号 1', 'PE', '2010400', '1932400', '6634.32', '0.00', '0.00', '0.00', '6634.32', '6376.92', '257.40', '已计算', '争议 3 天', ''])
    assert.deepEqual(rows[accounts + 3]?.slice(-3), ['已计算', '齐全', ''])
    assert.deepEqual(rows[accounts + 5], ['账号 2', 'PC', '0', '0', '', '', '', '', '', '', '', '待核对', '1 个组件缺 2 天；争议 1 天', ''])
    assert.deepEqual(rows[accounts + 6], ['账号 3', 'PE', '438900', '411600', '', '', '', '', '', '', '', '待录入', '2 个组件缺 3 天', ''])
    assert.deepEqual(rows[accounts + 7], ['合计', '', '4463800', '4268000', '13282.17', '0.00', '0.00', '0.00', '13282.17', '12726.12', '556.05', '', '', ''])

    const records = at('组件明细')
    assert.deepEqual(rows[records + 2], [
      '齿轮工坊',
      '="4620358102664791375"',
      '账号 1',
      'PE',
      '5804',
      '64',
      '1954000',
      '21600',
      '1932400',
      '成员甲 40.00% · 成员乙 40.00% · 成员丙 20.00%',
      '6376.92',
      '计算时定格',
    ])
    // 没设分成的组件（像素画框）不在结算期的组件明细里
    assert.equal(
      rows.find((r) => r[0] === '像素画框'),
      undefined,
    )
    const mining = rows.find((r) => r[0] === '星辉矿业')
    assert.deepEqual(mining?.slice(10), ['', '待到账'])
    // 没拉全的天数写在说明里
    const furniture = rows.find((r) => r[0] === '方块家具')
    assert.deepEqual(furniture?.slice(10), ['', '待到账；缺 2 天'])

    const members = at('成员分成')
    assert.ok(members > records)
    assert.deepEqual(rows[members + 1], ['成员', '组件', '作品 ID', '网易账号', '平台', '比例', '应得（元）', '已付（元）', '未付（元）'])
    // 示例数据的详情里还没按打款分摊（接口按看的人的权限给，看不到的是 null）：已付、未付两格空着，说明里写为什么
    assert.deepEqual(rows.find((r) => r[0] === '成员甲 合计'), ['成员甲 合计', '', '', '', '', '', '3095.66', '', ''])
    assert.deepEqual(rows.find((r) => r[0] === '公账'), ['公账', '', '', '', '', '', '556.05', '', ''])
    assert.deepEqual(rows.slice(members).filter((r) => r[0] === '说明'), [['说明', '已付、未付要有查看打款或查看结余的权限才看得到，这里空着']])
  })

  test('已付、未付只看得到一部分成员的：看得到的照写，看不到的空着并说明', () => {
    const full = nov()
    const detail = {
      ...full,
      member_shares: full.member_shares.map((s) =>
        s.member_id === 1 ? { ...s, paid_fen: 100_000, unpaid_fen: s.earned_fen - 100_000 } : s,
      ),
    }
    const rows = parse(buildPeriodCsv(detail, { statusLabel: '待录入到账', exportedAt: NOW, own: false }).slice(1))
    assert.deepEqual(rows.find((r) => r[0] === '成员甲 合计')?.slice(6), ['3095.66', '1000.00', '2095.66'])
    assert.deepEqual(rows.find((r) => r[0] === '成员乙 合计')?.slice(6), ['5048.54', '', ''])
    const members = rows.findIndex((r) => r[0] === '成员分成')
    assert.deepEqual(
      rows.slice(members).filter((r) => r[0] === '说明').map((r) => r[1]),
      ['已付、未付按「先打的款先抵最早的应得」分摊（打款记录按成员记、不挂在某一期上）', '已付、未付空着的成员，你看不到他的打款情况（要有查看打款或查看结余的权限）'],
    )
  })

  test('算过之后流水变了：账号一行写出差多少钻，组件明细写出现在的净钻石', () => {
    const oct = PERIOD_DETAILS.find((d) => d.period.year === 2026 && d.period.month === 10)
    assert.ok(oct)
    const rows = parse(buildPeriodCsv(oct, { statusLabel: '已结算', exportedAt: NOW, own: false }).slice(1))
    const drift = oct.accounts.find((a) => a.account_id === 3)?.drift
    assert.ok(drift)
    const account3 = rows.find((r) => r[0] === '账号 3' && r[1] === 'PE')
    assert.deepEqual(account3?.slice(-2), ['齐全', String(drift.diff_diamonds)])
    const furniture = rows.find((r) => r[0] === '方块家具')
    assert.match(furniture?.at(-1) ?? '', new RegExp(`^计算时定格；现在 \\d+ 钻（计算后变了 \\+${drift.diff_diamonds}）$`))
  })

  test('争议的关联日写在流水那一列（2026-12 的齿轮工坊 12-01 是 2026-11 那批争议的关联日）', () => {
    const dec = PERIOD_DETAILS.find((d) => d.period.year === 2026 && d.period.month === 12)
    assert.ok(dec)
    const rows = parse(buildPeriodCsv(dec, { statusLabel: '进行中', exportedAt: NOW, own: false }).slice(1))
    assert.equal(rows.find((r) => r[0] === '账号 1' && r[1] === 'PE')?.at(-2), '1 个组件缺 1 天；关联 1 天')
  })

  test('只看自己：没有各账号到账和公账，组件明细是自己分到的部分', () => {
    const full = nov()
    const own = {
      ...full,
      accounts: [],
      bank_total_fen: 0,
      company_fen: 0,
      records: full.records
        .filter((r) => r.component_id === 1 || r.component_id === 4)
        .map((r) => ({ ...r, earned_fen: null, shares: r.shares.filter((s) => s.member_id === 1) })),
      member_shares: full.member_shares.filter((s) => s.member_id === 1),
    }
    const rows = parse(buildPeriodCsv(own, { statusLabel: '待录入到账', exportedAt: NOW, own: true }).slice(1))
    assert.equal(rows.findIndex((r) => r[0] === '各账号到账'), -1)
    assert.equal(rows.findIndex((r) => r[0] === '公账'), -1)
    assert.deepEqual(rows.find((r) => r[0] === '说明'), ['说明', '只含你能看的组件和你自己的应得'])
    const gears = rows.find((r) => r[0] === '齿轮工坊' && r[3] === 'PE')
    // 11-14、11-15 有没裁决的争议：只算争议、不算缺失
    assert.deepEqual(gears?.slice(9), ['成员甲 40.00%', '2550.77', '计算时定格'])
    const mining = rows.find((r) => r[0] === '星辉矿业')
    assert.deepEqual(mining?.slice(9), ['成员甲 50.00%', '', '未计算'])
  })

  test('文件名', () => {
    assert.equal(csvFileName(nov()), '结算期-2026-11.csv')
  })
})
