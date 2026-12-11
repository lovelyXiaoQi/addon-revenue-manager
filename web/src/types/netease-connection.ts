import type { UnixSeconds } from './common'

/*
 * 连网易的设置（internal/api/routes_netease_conn.go、internal/accounts/connection.go）：出口（直连 / 经中转）和请求间隔
 * （同一个网易账号两次请求至少隔多少毫秒）。文件的上传下载始终直连，不受出口影响。
 */

/** 出口：direct 直连，relay 经中转。 */
export type Egress = 'direct' | 'relay'

/** GET /api/netease/connection（PUT 的回复同它）。 */
export type NeteaseConnection = {
  egress: Egress
  /** 部署时配置了中转；为假时不能改成 relay。 */
  relay_configured: boolean
  /** 中转地址（IP:端口）；没配置时为空字符串。 */
  relay_addr: string
  /** 经中转时走中转的主机名；别的主机（网易的文件服务器等）一律直连。 */
  relay_hosts: string[]
  /** 这次启动以来最近一次切换出口的时刻；没切换过为 0。 */
  switched_at: UnixSeconds
  /** 经现在的出口最近一次连上、连不上网易的时刻（只在内存里，重启清零）；没有为 0。 */
  last_ok_at: UnixSeconds
  last_fail_at: UnixSeconds
  /** 那次失败的简短原因（经中转的以「经中转连接网易失败」开头）；没有为空字符串。 */
  last_fail_reason: string
  min_interval_ms: number
  min_interval_default_ms: number
  min_interval_min_ms: number
  min_interval_max_ms: number
}

/** PUT /api/netease/connection：没带的项不改。 */
export type NeteaseConnectionPatch = { egress?: Egress; min_interval_ms?: number }

/** 经一条出口测一次的结果。 */
export type EgressProbe = {
  egress: Egress
  /** 拿到了 HTTP 回复（探测的路径本来就不存在，404 也算连通）。 */
  ok: boolean
  /** HTTP 状态码；没拿到回复时为 0。 */
  status: number
  /** 从发起到拿到回复头的毫秒数（含新建 TCP 与 TLS 握手）；失败时是到失败为止的。 */
  elapsed_ms: number
  /** 失败的简短原因；成功时为空字符串。 */
  error: string
}

/** POST /api/netease/connection/test：direct 在前；没配置中转时只有 direct。 */
export type EgressTest = { target: string; tested_at: UnixSeconds; results: EgressProbe[] }
