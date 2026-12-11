import { usesBackendAuth } from '@/api/sample'
import { NOW } from '@/fixtures/now'
import type { UnixSeconds } from '@/types/common'

/*
 * 页面上的"现在"（今天是哪天、还剩几天、截至几点）。示例数据停在 2026-12-07 13:10，
 * 用真实时间会和示例数据对不上，所以示例数据模式下返回那个时刻。
 * 接上真接口后改成 Math.floor(Date.now() / 1000)。
 */
export function nowSeconds(): UnixSeconds {
  return NOW
}

/**
 * 已经接上真接口的数据（网易账号、拉取计划、待处理事项）配的"现在"：真实后端时是真实时间；
 * 开发服务器上选了示例身份时仍是示例时刻，和示例数据对得上。
 */
export function liveNowSeconds(): UnixSeconds {
  if (import.meta.env.DEV && !usesBackendAuth()) return NOW
  return Math.floor(Date.now() / 1000)
}
