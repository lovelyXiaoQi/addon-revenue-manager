/*
 * 流水导出（GET /api/flow/export）在示例数据模式下的替身：按服务端 internal/api/routes_flow.go 的 flowExport
 * 同样的格式在浏览器里生成 CSV——表头、行的顺序、防公式注入、作品 ID 的写法、UTF-8 带 BOM、CRLF 换行都一样，
 * 接上真接口以后由服务端生成，这里就不用了。
 * 本文件只用相对路径 + .ts 导入运行时代码，node --test 可以直接加载。
 */
import type { Day, Platform } from '@/types/common'
import type { Totals } from '@/types/flow'

import { csvText, startsWithSpace } from '../lib/csv.ts'

/** 防公式注入：和后端的 csvText 同一套规则（lib/csv.ts），正式的结算期导出也用它。 */
export { csvText }

/** 导出的一行：一个「组件 × 平台」一天的流水（只含有数字的日子）。 */
export type FlowExportRow = Totals & {
  day: Day
  account_id: number
  account_label: string
  /** 网易账号在平台里的排序（账号列表的顺序）。 */
  account_order: number
  component_id: number
  component_name: string
  /** 这个平台上的作品自己的 ID（电脑版的和手机版的不同）。 */
  item_id: string
  platform: Platform
}

/** 与 routes_flow.go 的 csvHeader 相同。 */
export const FLOW_CSV_HEADER = ['日期', '网易账号', '组件', '作品 ID', '平台', '订单数', '退款单数', '总钻石', '退款钻石', '净钻石'] as const

/** 作品 ID（同 csvItemID）：纯数字的前面加一个制表符，Excel 按文本原样显示 19 位数字；其余按普通文本转义。 */
export function csvItemId(id: string): string {
  return /^\d+$/.test(id) ? `\t${id}` : csvText(id)
}

/**
 * 一个字段写进 CSV（Go 的 encoding/csv，UseCRLF）：含逗号、引号、换行，或者以空白开头的要加引号，
 * 引号写成两个；引号里的回车去掉、换行写成 CRLF。
 */
export function csvField(field: string): string {
  if (field === '') return ''
  const needsQuotes = /[",\r\n]/.test(field) || startsWithSpace(field)
  if (!needsQuotes) return field
  return `"${field.replaceAll('"', '""').replaceAll('\r', '').replaceAll('\n', '\r\n')}"`
}

const platformName = (p: Platform) => (p === 'pc' ? '电脑版' : '手机版')

/** 同一天里按账号（排序）、组件 id、平台（手机版在前）排。 */
function compareRows(a: FlowExportRow, b: FlowExportRow): number {
  if (a.day !== b.day) return a.day < b.day ? -1 : 1
  if (a.account_id !== b.account_id) return a.account_order - b.account_order || a.account_id - b.account_id
  if (a.component_id !== b.component_id) return a.component_id - b.component_id
  return a.platform === b.platform ? 0 : a.platform === 'pe' ? -1 : 1
}

const isZero = (t: Totals) =>
  t.order_count === 0 && t.refund_count === 0 && t.gross_diamonds === 0 && t.refund_diamonds === 0 && t.net_diamonds === 0

/** 生成整份 CSV：BOM + 表头 + 每个「组件 × 平台」每天一行（全 0 的行不列）。 */
export function buildFlowCsv(rows: readonly FlowExportRow[]): string {
  const lines = [FLOW_CSV_HEADER.map(csvField).join(',')]
  for (const r of rows.filter((row) => !isZero(row)).toSorted(compareRows)) {
    lines.push(
      [
        r.day,
        csvText(r.account_label),
        csvText(r.component_name),
        csvItemId(r.item_id),
        platformName(r.platform),
        String(r.order_count),
        String(r.refund_count),
        String(r.gross_diamonds),
        String(r.refund_diamonds),
        String(r.net_diamonds),
      ]
        .map(csvField)
        .join(','),
    )
  }
  return `﻿${lines.join('\r\n')}\r\n`
}

/** 下载时的文件名（服务端 Content-Disposition 里带中文的那个）：「流水_2026-10-23_2026-11-21.csv」。 */
export function flowCsvFileName(from: Day, to: Day): string {
  return `流水_${from}_${to}.csv`
}
