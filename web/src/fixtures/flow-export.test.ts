import assert from 'node:assert/strict'
import { test } from 'node:test'

import { buildFlowCsv, csvField, csvItemId, csvText, flowCsvFileName, type FlowExportRow } from './flow-export.ts'

const totals = (net: number) => ({ order_count: 2, refund_count: 1, gross_diamonds: net + 30, refund_diamonds: 30, net_diamonds: net })

const row = (over: Partial<FlowExportRow>): FlowExportRow => ({
  day: '2026-11-01',
  account_id: 1,
  account_label: '账号 1',
  account_order: 1,
  component_id: 1,
  component_name: '齿轮工坊',
  item_id: '4620358102664791375',
  platform: 'pe',
  ...totals(300),
  ...over,
})

test('防公式注入：= + - @ 和制表、回车开头的文本前面加单引号', () => {
  assert.equal(csvText('=SUM(A1)'), "'=SUM(A1)")
  assert.equal(csvText('+1'), "'+1")
  assert.equal(csvText('-x'), "'-x")
  assert.equal(csvText('@who'), "'@who")
  assert.equal(csvText('\tx'), "'\tx")
  assert.equal(csvText('齿轮工坊'), '齿轮工坊')
  assert.equal(csvText(''), '')
})

test('作品 ID：纯数字前面加制表符，Excel 按文本显示；字段以空白开头所以要加引号', () => {
  assert.equal(csvItemId('4620358102664791375'), '\t4620358102664791375')
  assert.equal(csvItemId('=1'), "'=1")
  assert.equal(csvField(csvItemId('4620358102664791375')), '"\t4620358102664791375"')
})

test('字段加引号的规则与 Go 的 encoding/csv 一致', () => {
  assert.equal(csvField('a,b'), '"a,b"')
  assert.equal(csvField('说"明"'), '"说""明"""')
  assert.equal(csvField('一行\r\n两行'), '"一行\r\n两行"')
  assert.equal(csvField(' 前面有空格'), '" 前面有空格"')
  assert.equal(csvField(''), '')
  assert.equal(csvField('普通'), '普通')
})

test('整份 CSV：BOM、表头、按日期 → 账号顺序 → 组件 → 平台（手机版在前）排，全 0 的行不列，CRLF', () => {
  const csv = buildFlowCsv([
    row({ day: '2026-11-02', platform: 'pc', item_id: '4620471935520649902' }),
    row({ day: '2026-11-02' }),
    row({ day: '2026-11-01', account_id: 3, account_label: '账号 3', account_order: 3, component_id: 4, component_name: '星辉矿业' }),
    row({ day: '2026-11-01', account_id: 2, account_label: '账号 2', account_order: 2, component_id: 2, component_name: '=坏名字' }),
    row({ day: '2026-11-03', ...totals(0), order_count: 0, refund_count: 0, gross_diamonds: 0, refund_diamonds: 0 }),
  ])
  assert.ok(csv.startsWith('﻿'))
  assert.ok(csv.endsWith('\r\n'))
  const lines = csv.slice(1).split('\r\n')
  assert.equal(lines.at(-1), '')
  assert.deepEqual(lines.slice(0, -1), [
    '日期,网易账号,组件,作品 ID,平台,订单数,退款单数,总钻石,退款钻石,净钻石',
    "2026-11-01,账号 2,'=坏名字,\"\t4620358102664791375\",手机版,2,1,330,30,300",
    '2026-11-01,账号 3,星辉矿业,"\t4620358102664791375",手机版,2,1,330,30,300',
    '2026-11-02,账号 1,齿轮工坊,"\t4620358102664791375",手机版,2,1,330,30,300',
    '2026-11-02,账号 1,齿轮工坊,"\t4620471935520649902",电脑版,2,1,330,30,300',
  ])
})

test('没有流水时只有表头', () => {
  assert.equal(buildFlowCsv([]), '﻿日期,网易账号,组件,作品 ID,平台,订单数,退款单数,总钻石,退款钻石,净钻石\r\n')
})

test('文件名与服务端的 filename* 相同', () => {
  assert.equal(flowCsvFileName('2026-10-23', '2026-11-21'), '流水_2026-10-23_2026-11-21.csv')
})
