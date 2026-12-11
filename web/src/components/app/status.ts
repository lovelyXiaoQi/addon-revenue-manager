import type { StatusTone } from './status-tag'

/*
 * 全站统一的状态措辞和颜色（全站界面规范第 4 节）：同一种状态在哪一页都叫同一个名字、用同一个颜色。
 * 颜色只是辅助，文字本身要说清楚；同色的几种状态靠文字区分。业务模型决定「是什么状态」，这里只管怎么显示。
 * 用法：<StatusTag status="disabled" />；要带数字或时间时 <StatusTag status="failed">失败 · 12:40</StatusTag>。
 * 按钮用「启用 / 停用」，结果用「已启用 / 已停用」。对象类型、平台、期号这类不是状态，用普通 Badge。
 */
export const STATUS = {
  // 拉取、请求
  ok: { tone: 'ok', label: '成功' },
  failed: { tone: 'bad', label: '失败' },
  running: { tone: 'neutral', label: '进行中' },
  waiting: { tone: 'neutral', label: '等待中' },
  /** 应拉没拉（运行结果）。 */
  skipped: { tone: 'warn', label: '未拉' },
  /** 明确设置了跳过拉取（配置）。 */
  skipConfigured: { tone: 'neutral', label: '跳过拉取' },
  partial: { tone: 'warn', label: '部分成功' },
  aborted: { tone: 'warn', label: '已中止' },
  // 账号（启用状态和登录状态分两列）
  enabled: { tone: 'ok', label: '已启用' },
  disabled: { tone: 'neutral', label: '已停用' },
  locked: { tone: 'bad', label: '已锁定' },
  unavailable: { tone: 'warn', label: '账号不可用' },
  noCredentials: { tone: 'neutral', label: '无凭据' },
  sessionOk: { tone: 'ok', label: '登录正常' },
  sessionExpired: { tone: 'bad', label: '登录失效' },
  checkFailed: { tone: 'bad', label: '检查失败' },
  // 平台、来源
  unlisted: { tone: 'neutral', label: '未上架' },
  free: { tone: 'neutral', label: '免费' },
  vanished: { tone: 'warn', label: '作品已消失' },
  unshared: { tone: 'warn', label: '未设分成' },
  // 到账
  pendingEntry: { tone: 'warn', label: '待录入' },
  pendingCalc: { tone: 'warn', label: '待计算' },
  calculated: { tone: 'ok', label: '已计算' },
  noFlow: { tone: 'neutral', label: '无流水' },
  // 结算期与结余
  notStarted: { tone: 'neutral', label: '未开始' },
  inProgress: { tone: 'neutral', label: '进行中' },
  settled: { tone: 'ok', label: '已结算' },
  paidOff: { tone: 'ok', label: '已结清' },
  payoutDue: { tone: 'warn', label: '待打款' },
  overpaid: { tone: 'warn', label: '已超付' },
  // 通知与认证
  pendingSend: { tone: 'neutral', label: '待发送' },
  delivered: { tone: 'ok', label: '已送达' },
  expired: { tone: 'warn', label: '已过期' },
  /** 发出去了却没拿到回执、要人核实的（QQ 渠道）。 */
  pendingReview: { tone: 'warn', label: '待核' },
  /** 只用于必须完成的设置（改初始密码、设置双因素身份认证）。 */
  setupRequired: { tone: 'warn', label: '待设置' },

  // 上传的提交（审批是平台内的，审核是网易的，两个词不混）
  pendingApproval: { tone: 'warn', label: '待审批' },
  returned: { tone: 'bad', label: '已退回' },
} as const satisfies Record<string, { tone: StatusTone; label: string }>

export type StatusKey = keyof typeof STATUS
