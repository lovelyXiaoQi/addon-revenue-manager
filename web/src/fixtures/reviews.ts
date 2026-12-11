import type { UnixSeconds } from '@/types/common'
import type { WorkReview, WorkReviewRound } from '@/types/works'

import { NOW } from './now.ts'

/*
 * 示例数据：平台记下的作品审核（同 internal/reviews 的 review_rounds、review_reads，提交 2b2a879）。每件作品按轮记读到的结果
 * （同一个 apply_review_time 是同一轮），新的在前，和最近一次读审核反馈的时刻、结果。接口（看、刷新、待处理）在 fixtures/works.ts。
 * 都写成函数（不在模块顶层调用），生产构建里连同示例数据一起删掉。
 */

const MIN = 60
const HOUR = 3600

/** 网易给的时刻原文（UTC）→ Unix 秒。 */
export const utc = (text: string): UnixSeconds => Math.floor(Date.parse(text) / 1000)

/** 一轮（库里的样子：状态的中文、op_at、有没有意见、能不能看由接口算；inferred 不写时是假）。 */
export type RoundSeed = Omit<WorkReviewRound, 'status_label' | 'op_at' | 'feedback_hidden' | 'has_feedback'>

export function round(r: Omit<RoundSeed, 'inferred'> & { inferred?: boolean }): RoundSeed {
  return { inferred: false, ...r }
}

/** 各件作品的各轮（新的在前）与最近一次读反馈的时刻、结果。 */
export type ReviewSeed = { rounds: RoundSeed[]; fetchedAt: UnixSeconds | null; outcome: WorkReview['fetch_outcome'] }

let seeds: Map<number, ReviewSeed> | null = null

function seedReviews(): Map<number, ReviewSeed> {
  const out = new Map<number, ReviewSeed>()
  // 齿轮工坊手机版：今天提审的更新过了（已上架）；前一天那一轮被驳回
  out.set(11, {
    rounds: [
      round({ apply_review_time: '2026-12-07T03:12:40.000000+00:00', status: 'online', op_time: '2026-12-07T04:02:10.000000+00:00', pack_error_code: null, feedback: null, source: 'operation', first_seen_at: utc('2026-12-07T03:14:00Z'), last_seen_at: NOW - 50 * MIN }),
      round({
        apply_review_time: '2026-12-06T09:30:02.000000+00:00',
        status: 'reject',
        op_time: '2026-12-06T11:05:44.000000+00:00',
        pack_error_code: null,
        feedback: '更新说明与实际改动不符：说明里写了新增「蒸汽锤」，资源包里没有对应的物品。\n请补上物品或改掉说明后重新提交。',
        source: 'notify',
        first_seen_at: utc('2026-12-06T11:06:30Z'),
        last_seen_at: utc('2026-12-06T11:06:30Z'),
      }),
    ],
    fetchedAt: NOW - 50 * MIN,
    outcome: 'ok',
  })
  // 齿轮工坊电脑版：上一次更新审核通过
  out.set(12, {
    rounds: [round({ apply_review_time: '2025-12-10T02:00:00.000000+00:00', status: 'online', op_time: '2025-12-11T03:00:12.000000+00:00', pack_error_code: null, feedback: null, source: 'notify', first_seen_at: utc('2025-12-11T03:01:00Z'), last_seen_at: NOW - 2 * 24 * HOUR })],
    fetchedAt: NOW - 2 * 24 * HOUR,
    outcome: 'ok',
  })
  // 方块家具（负责人成员丁）：上一轮过了；再上一轮因截图被驳回
  out.set(51, {
    rounds: [
      round({ apply_review_time: '2026-12-04T07:00:05.000000+00:00', status: 'online', op_time: '2026-12-04T09:10:40.000000+00:00', pack_error_code: null, feedback: null, source: 'notify', first_seen_at: utc('2026-12-04T07:01:00Z'), last_seen_at: NOW - 24 * HOUR }),
      round({
        apply_review_time: '2026-12-03T05:00:00.000000+00:00',
        status: 'reject',
        op_time: '2026-12-03T06:20:00.000000+00:00',
        pack_error_code: null,
        feedback: '第 3 张截图里出现了其他游戏的界面，请替换。',
        source: 'notify',
        first_seen_at: utc('2026-12-03T06:21:00Z'),
        last_seen_at: utc('2026-12-03T06:21:00Z'),
      }),
    ],
    fetchedAt: NOW - 24 * HOUR,
    outcome: 'ok',
  })
  // 像素画框：机审驳回（打包错误码 41）之后几秒内又提审、又被驳回——平台还没读到新的提审时刻，最近一轮是推断的（标识是那条反馈的
  // op_time）；两天没人动。再往前一轮驳回、一轮通过
  out.set(71, {
    rounds: [
      round({
        apply_review_time: '2026-12-05T08:20:31.000000+00:00',
        inferred: true,
        status: 'reject',
        op_time: '2026-12-05T08:20:31.000000+00:00',
        pack_error_code: 41,
        feedback:
          '资源包校验未通过：\n1. behavior_packs/pixel_frame/entities/frame.json 第 12 行：minecraft:collision_box 的 width 超出范围（应在 0–16）\n2. textures/blocks/frame_oak.png 的尺寸不是 2 的幂（48×40）\n请修改后重新提交。',
        source: 'notify',
        first_seen_at: utc('2026-12-05T08:21:02Z'),
        last_seen_at: NOW - 3 * HOUR,
      }),
      round({
        apply_review_time: '2026-12-05T08:20:11.000000+00:00',
        status: 'reject',
        op_time: '2026-12-05T08:20:16.000000+00:00',
        pack_error_code: 41,
        feedback: '资源包校验未通过：\nmanifest.json 里缺少 header.uuid\n请修改后重新提交。',
        source: 'notify',
        first_seen_at: utc('2026-12-05T08:20:40Z'),
        last_seen_at: utc('2026-12-05T08:20:40Z'),
      }),
      round({ apply_review_time: '2026-11-28T03:00:00.000000+00:00', status: 'online', op_time: '2026-11-28T06:40:00.000000+00:00', pack_error_code: null, feedback: null, source: 'notify', first_seen_at: utc('2026-11-28T03:01:00Z'), last_seen_at: utc('2026-11-28T06:41:00Z') }),
      round({ apply_review_time: '2026-11-27T02:10:00.000000+00:00', status: 'reject', op_time: '2026-11-27T04:30:00.000000+00:00', pack_error_code: null, feedback: '简介里有站外链接和「<b>官方推荐</b>」字样，请删除后重新提交。', source: 'notify', first_seen_at: utc('2026-11-27T04:31:00Z'), last_seen_at: utc('2026-11-27T04:31:00Z') }),
    ],
    fetchedAt: NOW - 3 * HOUR,
    outcome: 'ok',
  })
  // 迷你农场：#40 提审之后审核中（反馈还没有新的结果）
  out.set(81, {
    rounds: [round({ apply_review_time: '2026-12-07T02:15:05.000000+00:00', status: 'reviewing', op_time: '', pack_error_code: null, feedback: null, source: 'operation', first_seen_at: utc('2026-12-07T02:16:10Z'), last_seen_at: NOW - 2 * HOUR })],
    fetchedAt: NOW - 2 * HOUR,
    outcome: 'ok',
  })
  // 星空观测台：从未提审，网易说没有
  out.set(111, { rounds: [], fetchedAt: NOW - 6 * HOUR, outcome: 'none' })
  return out
}

/** 一件作品记下的（没有时开一份空的）。 */
export const reviewSeedOf = (listingId: number): ReviewSeed => {
  seeds ??= seedReviews()
  let s = seeds.get(listingId)
  if (!s) {
    s = { rounds: [], fetchedAt: null, outcome: '' }
    seeds.set(listingId, s)
  }
  return s
}

/** 记着审核的那几件（待处理用）。 */
export function reviewListingIds(): number[] {
  seeds ??= seedReviews()
  return [...seeds.keys()]
}
