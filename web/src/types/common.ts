/*
 * 全平台通用的数据约定（与 internal/db/migrations/0001_init.sql 开头的约定一致）。
 * 这些别名不增加类型检查，只是让字段声明一眼看出单位，免得把分当成元、把万分比当成百分比。
 */

/** 北京日期，形如 2026-11-21。按字符串比较大小即按日期先后。 */
export type Day = string

/** Unix 秒（UTC）。显示时一律换算成北京时间。 */
export type UnixSeconds = number

/** 人民币，整数分。 */
export type Fen = number

/** 万分比：4000 = 40%。一个组件的分成比例合计正好是 10000。 */
export type Bps = number

/** 网易的平台：手机版（pe）、电脑版（pc）。同一个模组在两个平台各上架一份，是两个组件。 */
export type Platform = 'pe' | 'pc'
