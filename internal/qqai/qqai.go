// Package qqai 是 QQ 群机器人的模糊指令识别：字典（internal/qqcmd 的 Parse）认不出来的说法，交给管理员配置的 OpenAI 兼容
// 模型服务识别成"哪条指令加什么参数"（实现 qqcmd.Recognizer），之后照字典指令同一条路校验权限、执行、用平台的模板回复。
//
// 模型只识别意图：一次非流式的短补全，不用工具调用、不传 response_format，不组织回答、不反问。它回的只是一个短的 JSON（第二版：
// intent、range、item、top、by、status、daily，用不到的不写；item 是组件清单里的序号，range 是平台认的时间 token，没有对应 token
// 的是原话里的时间说法，由平台按今天解析成 token，见 spanOf），本地严格校验后变成 qqcmd.Command，再过指令层的 check；
// 模型写的任何文字都不进群（群里不带金额这条规则因此不变）。绑定、解绑、确认群永远不走模型。
//
// 发出去的只有：固定的系统提示（SystemPrompt）、今天的北京日期和星期、原话（指令层交给识别器的正文，已去掉 @）、发问人此刻看得到的
// 组件名清单（[{"n":1,"name":"…"}]，去重，最多 MaxComponents 个）、这个人 5 分钟内的上一条指令（只有结构：种类、清单里的序号、
// 时间 token……，不是原话；没有时不带）。没有昵称、编号、权限、历史原话、流水数字。原话先在本地筛一遍（screen.go）：太长、带控制
// 字符或双向控制字符、像密钥、邮箱、手机号、长数字串、网址、金额、问到账打款分成余额、改数据、绑定、要模型改规则的，不调用模型、
// 直接当没认出来。
//
// 保护（都只在内存里，重启从零开始）：
//   - 每分钟的防刷限次在指令层（字典和模型共用，同一条消息只算一次）；不设每日上限；
//   - 单次超时取"配置的超时"和"ctx 剩余时间"里小的；
//   - 全站同时最多 MaxInFlight 个在途调用，占满时不排队，直接按"暂不可用"回；
//   - 连续 3 次超时、连不上、5xx（1 分钟之内）熔断 1 分钟，到点只放一个请求去试；
//   - 429 按 Retry-After（秒或 HTTP 日期，1 秒到 1 小时，没有时 1 分钟）冷却；
//   - 鉴权失败、欠费、无权、模型或路径不对、地址被挡、要求跳转、回了流式：暂停这份模型配置的调用，直到配置变了或者测试连接成功。
//
// 出站（client.go）：只连公网 HTTPS（443）；每次新连接都自己解析域名、检查全部地址（有一个不是公网地址就整体拒绝，
// internal/egress 的底线再加文档、基准测试、保留这几段），直接拨检查过的 IP，套接字上再查一遍；不走代理、不跟随跳转、
// 不要压缩、回复最多读 64 KiB。
//
// 密钥、原话、提示全文、组件名、上游的回答和错误原文、完整地址都不进日志、审计、接口回答和错误：上游的错误只映射成本地的
// 固定代号（Code*）。这个包不写日志；返回给指令层的错误只带代号。
package qqai

import (
	"context"
	"crypto/x509"
	"database/sql"
	"net"
	"net/http"
	"net/netip"
	"sync"
	"time"

	"arris/internal/qqcmd"
	"arris/internal/secret"
)

// PurposeKey 是 API 密钥（连同规整后的基础地址）加密用的用途。
const PurposeKey = "qq-ai-key"

// 审计动作。详情只有字段名、版本号、结果代号，没有任何值。
const (
	ActionUpdated     = "settings.notify_qq_ai_updated"      // 改了配置：{"fields": [...], "revision": n}，第一次保存另有 "created": true
	ActionEnabled     = "settings.notify_qq_ai_enabled"      // {"revision": n}
	ActionDisabled    = "settings.notify_qq_ai_disabled"     // {"revision": n, "reason": "manual" | "config_changed"}
	ActionKeyReplaced = "settings.notify_qq_ai_key_replaced" // {"revision": n}
	ActionKeyCleared  = "settings.notify_qq_ai_key_cleared"  // {"revision": n}
	ActionTested      = "settings.notify_qq_ai_tested"       // {"code": "...", "revision": n, "upstream_status": 401?, "elapsed_ms": n}
)

// 配置的取值范围和默认值。
const (
	DefaultMaxTokens = 96
	MinMaxTokens     = 64
	MaxMaxTokens     = 256
	DefaultTimeout   = 4 // 秒
	MinTimeout       = 1
	MaxTimeout       = 8
	MaxBaseURLLen    = 512
	MaxModelLen      = 160
	MaxKeyLen        = 2048

	ThinkingDefault     = "default"           // 服务默认
	ThinkingDeepSeekOff = "deepseek_disabled" // DeepSeek · 停用思考：请求里加 "thinking":{"type":"disabled"}

	TokenParamMaxTokens           = "max_tokens"
	TokenParamMaxCompletionTokens = "max_completion_tokens"
)

// 运行时的上限。
const (
	// MaxInFlight：全站同时最多几个在途的识别调用（测试连接不占）。
	MaxInFlight = 2
	// MaxTextRunes、MaxTextBytes：原话再长就不调用模型。
	MaxTextRunes = 120
	MaxTextBytes = 512
	// MaxComponents：组件名清单最多几个（去重之后）；再多，或者请求体超过 maxRequestBytes，清单整个不发（只能认出不带组件的
	// 指令，问组件的说法模型只能回 none）。截一部分发出去更糟：问的那个恰好不在里面时，模型可能指到一个名字相近的别的组件。
	MaxComponents     = 200
	MaxComponentRunes = 64
	maxRequestBytes   = 24 << 10
	// maxReplyBytes：上游的回复最多读多少（解压后；不要压缩）。maxContentBytes：模型给的正文最长多少。
	maxReplyBytes   = 64 << 10
	maxContentBytes = 1 << 10

	// TestsPerAdmin：同一个管理员 testWindow 里最多测几次（测试会把密钥发出去、会产生费用）。
	TestsPerAdmin = 3
	testWindow    = 10 * time.Minute

	// 熔断：连续 circuitFailures 次超时、连不上、5xx、回复看不懂，最早那次在 circuitWindow 之内，就停 circuitOpen；
	// 到点只放一个请求去试，成了恢复，没成再停。
	circuitFailures = 3
	circuitWindow   = time.Minute
	circuitOpen     = time.Minute
	// 429 的冷却：Retry-After（秒或 HTTP 日期）限制在 minCooldown–maxCooldown，没有或看不懂时 defaultCooldown。
	defaultCooldown = time.Minute
	minCooldown     = time.Second
	maxCooldown     = time.Hour
)

// Actor 是在网页上发起操作的人（审计用）。
type Actor struct {
	UserID   int64
	Username string
	IP       string
}

// Service 是模糊指令识别：配置的存取、测试连接、运行时的识别（qqcmd.Recognizer）。并发安全。
type Service struct {
	db  *sql.DB
	box *secret.Box
	// Now 是时钟（冷却、熔断、测试的限次、审计和测试结果的时刻）；New 设成 time.Now。
	Now func() time.Time

	// 以下只给测试换，正式运行时为零值（不是配置项，也没有环境变量能打开）。Resolve 换掉域名解析，Dial 换掉"拨一个检查过的
	// IP"，RootCAs 换掉系统的根证书。地址检查照样跑在 Resolve 给出的地址上，所以测试要报一个公网地址，再由 Dial 接到本机的
	// 假服务上。
	Resolve func(ctx context.Context, host string) ([]netip.Addr, error)
	Dial    func(ctx context.Context, addr netip.AddrPort) (net.Conn, error)
	RootCAs *x509.CertPool

	slots chan struct{} // 在途调用的名额

	mu        sync.Mutex
	rt        runtimeState
	counts    Counts
	tests     map[int64][]time.Time // 管理员 → 最近的测试时刻
	transport *http.Transport
	trKey     string // transport 对应的模型配置（profile 和基础地址）
}

// New 组装服务。
func New(conn *sql.DB, box *secret.Box) *Service {
	return &Service{db: conn, box: box, Now: time.Now, slots: make(chan struct{}, MaxInFlight), tests: map[int64][]time.Time{}}
}

var (
	_ qqcmd.Recognizer         = (*Service)(nil)
	_ qqcmd.RecognizerActivity = (*Service)(nil)
)
