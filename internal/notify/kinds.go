package notify

import "time"

// 通知的类别。渠道按类别订阅（"哪几类事发到哪个渠道"）；一种通知只属于一个类别。取值是对外约定，不能改。
const (
	CategoryAccount      = "account"      // 网易账号：登录失效、自动重新登录失败、检查出错、恢复正常
	CategorySync         = "sync"         // 流水拉取：连续失败、恢复
	CategoryPeriod       = "period"       // 结算期：网易开发者平台出了新的月份结算单（开票、录入新结算期）
	CategoryPayout       = "payout"       // 打款提醒
	CategoryShares       = "shares"       // 分成比例：有流水的组件没有生效的比例
	CategoryReview       = "review"       // 作品审核：审核通过（待上架）、审核未通过、被网易系统下架
	CategoryListing      = "listing"      // 作品上架情况：新发现、别的状态变化、从作品列表消失、重新出现
	CategorySubmission   = "submission"   // 上传审批（平台内的审批，不是网易的审核）：新的待审批提交、批准、退回
	CategoryAnnouncement = "announcement" // 平台公告：站内消息里的系统通知、开发者平台首页的新闻
	CategoryMailbox      = "mailbox"      // 站内消息：重要通知、问题反馈、收益通知、不认识的类别
	CategorySystem       = "system"       // 系统自身的问题：作品列表一直刷新失败、站内消息一直读取失败、空回复没覆盖已有流水……
	CategoryDigest       = "digest"       // 每日汇总
)

// Category 是一个通知类别：给设置页列出来让人勾选。
type Category struct {
	Key         string
	Label       string
	Description string // 包含哪几种事（短语，给悬停提示用）
	// Default：新建渠道不指定类别时订不订它。打款提醒默认不订：它的内容（谁该打款、截止哪天）在平台里只有能看全部
	// 结余或打款的人才看得到。
	Default bool
}

var categories = []Category{
	{CategoryAccount, "网易账号", "登录失效、自动重新登录失败、检查出错、恢复", true},
	{CategorySync, "流水拉取", "连续拉取失败、恢复", true},
	{CategoryPeriod, "结算期", "网易开发者平台出了新的月份结算单（开票、录入新结算期）", true},
	{CategoryPayout, "打款提醒", "到打款周期的成员、截止日", false},
	{CategoryShares, "分成比例", "有流水、无生效分成比例的组件", true},
	{CategoryReview, "作品审核", "审核通过、审核未通过（含已上架作品的更新被驳回）、系统下架", true},
	{CategoryListing, "作品上架情况", "新作品、其他状态变化、从作品列表消失、重新出现", true},
	{CategorySubmission, "上传审批", "新的待审批提交、批准、退回、已传到网易、发往网易失败、发往网易结果不明、文件传完超过 1 小时未确认、网易账号名下有未了结的新建", true},
	{CategoryAnnouncement, "平台公告", "站内消息的系统通知、开发者平台首页新闻", true},
	{CategoryMailbox, "站内消息", "重要通知、问题反馈、收益通知、未识别类别", true},
	{CategorySystem, "系统问题", "作品列表刷新失败、站内消息读取失败或数量异常、流水空回复、后台程序错误、挂到主包后主包名下的副包少了，或主包、原有副包的状态变了、作品操作结果不明", true},
	{CategoryDigest, "每日汇总", "已提醒、未处理的事", true},
}

// Categories 按设置页里的顺序返回全部类别（副本）。
func Categories() []Category { return append([]Category(nil), categories...) }

// ValidCategory 判断 key 是不是一个类别。
func ValidCategory(key string) bool {
	for _, c := range categories {
		if c.Key == key {
			return true
		}
	}
	return false
}

// allCategories 是全部类别的键。
func allCategories() []string {
	out := make([]string, 0, len(categories))
	for _, c := range categories {
		out = append(out, c.Key)
	}
	return out
}

// DefaultCategories 是新建渠道不指定类别时订的类别（Category.Default 为真的，按设置页里的顺序）：由后端说了算，
// 前端预先勾选时也照它。打款提醒不在里面。
func DefaultCategories() []string {
	var out []string
	for _, c := range categories {
		if c.Default {
			out = append(out, c.Key)
		}
	}
	return out
}

// 通知的种类。取值是对外约定（接口、库里的 kind），不能改。
const (
	KindAccountExpired       = "account_expired"            // 网易账号登录已失效，没保存密码、不能自动重新登录
	KindAccountReloginFailed = "account_relogin_failed"     // 网易账号登录已失效，用保存的密码自动重新登录没成功（含网易要求安全验证）
	KindAccountError         = "account_error"              // 网易账号最近一次检查出错（网络、网易返回错误）
	KindAccountRecovered     = "account_recovered"          // 上面三种之一解决了：账号登录正常
	KindSyncFailed           = "sync_failed"                // 某个组件在某个平台连续拉取失败
	KindSyncRecovered        = "sync_recovered"             // 连续拉取失败的恢复了
	KindBankMissing          = "bank_missing"               // 不再产生（retired，见 spec）：结算期结束了，还有"账号 × 平台"有流水却没录到账
	KindStatementNew         = "statement_new"              // 网易出了新的结算单（哪个账号、哪个平台、哪个月；不带金额），末尾一行要做的事：开票、录入新结算期
	KindBankFilled           = "bank_filled"                // 不再产生（retired，见 spec）：结算期的到账已按网易结算单填入
	KindPayoutDue            = "payout_due"                 // 某位成员到了打款周期
	KindSharesMissing        = "shares_missing"             // 有流水的组件没有生效的分成比例
	KindReviewApproved       = "review_approved"            // 作品审核通过，等上架（网易的状态变成 accept）
	KindReviewRejected       = "review_rejected"            // 作品审核未通过（状态变成 reject），带上审核反馈里的原因
	KindReviewSystemOffline  = "review_system_offline"      // 作品被网易系统下架（状态变成 system_offline），带上原因
	KindListingNew           = "listing_new"                // 发现了新作品（新组件，或者已有组件新上架了一个平台）
	KindListingStatus        = "listing_status"             // 作品在网易的状态变了（审核结果以外的变化）
	KindListingMissing       = "listing_missing"            // 作品从网易的作品列表里消失了
	KindListingBack          = "listing_back"               // 消失的作品重新出现了
	KindSubmissionPending    = "submission_pending"         // 有新的待审批提交（提交审批、改后再提交审批）
	KindSubmissionApproved   = "submission_approved"        // 提交被批准了
	KindSubmissionReturned   = "submission_returned"        // 提交被退回了（带审批意见的前 100 个字）
	KindSubmissionSent       = "submission_sent"            // 提交已传到网易（新建拿到了作品编号，或者更新成功了；不带金额）
	KindAnnouncement         = "announcement_new"           // 新的平台公告：站内消息里的系统通知、开发者平台首页的新闻
	KindMailNew              = "mail_new"                   // 新的站内消息：重要通知、问题反馈、收益通知、不认识的类别（见 mailRoutes）
	KindRefreshFailed        = "listings_refresh_failed"    // 某个账号的作品列表一直刷新失败
	KindRefreshRecovered     = "listings_refresh_recovered" // 作品列表刷新恢复正常
	KindMailboxFailed        = "mailbox_failed"             // 某个账号的站内消息一直读取失败
	KindMailboxRecovered     = "mailbox_recovered"          // 站内消息读取恢复正常
	KindMailboxFlood         = "mailbox_flood"              // 某个账号一轮里的新消息多得反常（网易的消息编号变了）：只记下、没有逐条发
	KindProgramFault         = "program_fault"              // 通知的某一处后台处理连续出了程序错误（panic，兜底接住了）
	KindEmptyReply           = "flow_empty_reply"           // 网易返回的流水开头一段是空的，没有覆盖库里原有的订单
	KindQQDown               = "qq_down"                    // QQ 机器人出了问题（长连接终态、目标群不可用、连续断线）：只发到别的渠道
	KindQQRecovered          = "qq_recovered"               // QQ 机器人恢复正常
	KindDLCSlavesMissing     = "dlc_slaves_missing"         // 作品操作"挂到主包"之后，主包名下原有的副包少了（平台没有自动补救）
	KindDLCRelatedChanged    = "dlc_related_changed"        // 作品操作"挂到主包"之后，主包或原有副包的状态、提审时刻、版本变了
	KindSendUnknown          = "send_unknown"               // 发往网易结果不明（提交 unknown）
	KindSendFailed           = "send_failed"                // 发往网易失败（提交 failed；网易明确拒绝的带网易指出的字段名）
	KindSendCommitWaiting    = "send_commit_waiting"        // 文件传完、等确认超过 1 小时（回执 2 小时过期）
	KindUncertainCreateOpen  = "uncertain_create_open"      // 网易账号名下出现了未了结的新建（它挡着这个账号所有的新建）
	KindWorkOpUnknown        = "work_op_unknown"            // 作品操作结果不明
	KindDigest               = "digest"                     // 每日汇总
	KindTest                 = "test"                       // 测试消息（不落库，只在测试渠道时发）
)

// shape 是一种通知的来历，决定它怎么去重。
type shape int

const (
	// condition：持续存在的事（看得到就开着、看不到就解决了），由每一轮检查对照当前的数据得出。开着时只在开始时发一次；
	// 发过之后解决了，有 recovery 的再发一条"恢复"；解决之后再出现算新的一次。
	condition shape = iota
	// occurrence：单次的事（发现了新作品、状态变了），发出去就从状态表里删掉。
	occurrence
	// suppressed：单次的事，同一个对象 suppressFor 之内再发生不再发（网易的空回复每天回补都可能碰到）。
	suppressed
	// recovery：某种 condition 解决了的通知，不单独产生。
	recovery
	// scheduled：到点发的（每日汇总）。
	scheduled
)

// spec 是一种通知的规则。
type spec struct {
	category string
	shape    shape
	// confirm：condition 要持续这么久才发。用来挡住一闪而过的状态：自动重新登录要十几秒，这期间账号在库里是"失效"；
	// 一次网络抖动会让账号检查出错一次，下一轮保活就好了。
	confirm time.Duration
	// eventConfirms：账号管理器报告了"会话失效""自动重新登录失败"时，这个账号的这种事马上算确认了（不等 confirm）：
	// 事件是在那次调网易结束、状态写好之后才报的，那时库里的状态已经定了。
	eventConfirms bool
	recovery      string // condition 解决时发哪种通知；空 = 不发（有人处理掉了，用不着再说一声）
	label         string // 每日汇总里的简称
	// cooldown：这一种两条之间至少隔多久，比 Service 的 Cooldown（默认 DefaultCooldown）短时用它；0 = 照 Service 的。
	cooldown time.Duration
	// retired：不再往外发的种类（只留着认库里的历史通知、照旧排出来给人看）。不再产生；升级前记下的状态（notify_conditions）
	// 每一轮对照时删掉；排着没发的送达记录（等着发的、QQ 存着的）记成过期、不发；手动重发拒绝（见 retireLeftovers、Resend）。
	retired bool
}

var specs = map[string]spec{
	KindAccountExpired:       {category: CategoryAccount, shape: condition, confirm: 3 * time.Minute, eventConfirms: true, recovery: KindAccountRecovered, label: "登录失效"},
	KindAccountReloginFailed: {category: CategoryAccount, shape: condition, confirm: 3 * time.Minute, eventConfirms: true, recovery: KindAccountRecovered, label: "自动重新登录失败"},
	KindAccountError:         {category: CategoryAccount, shape: condition, confirm: 15 * time.Minute, recovery: KindAccountRecovered, label: "账号检查出错"},
	KindAccountRecovered:     {category: CategoryAccount, shape: recovery},
	KindSyncFailed:           {category: CategorySync, shape: condition, recovery: KindSyncRecovered, label: "拉取连续失败"},
	KindSyncRecovered:        {category: CategorySync, shape: recovery},
	// 结算期：只提醒网易开发者平台出了新的月份结算单（负责人 2026-12-10 定："结算期不提醒我们平台内的结算，只提醒网易开发者平台
	// 是否有新的月份结算单，QQ 机器人提醒开票和录入新结算期即可"）。到账未录、到账已按结算单填入不再往外发：平台页面里照旧
	// （总览的待处理、结算期页面、自动填到账都不变），只是不提醒。
	KindBankMissing: {category: CategoryPeriod, shape: condition, label: "到账未录入", retired: true},
	// 由结算单的后台读取在存它的事务里记下（StatementEvent）。负责人要的是"出现后进行提醒"：几个"账号 × 平台"先后几分钟读到时，
	// 后到的不该等上一条的 30 分钟，这一种的间隔是 statementCooldown（合并等待照旧 Gather，r25 C2）。
	KindStatementNew: {category: CategoryPeriod, shape: occurrence, cooldown: statementCooldown},
	KindBankFilled:   {category: CategoryPeriod, shape: occurrence, retired: true},
	KindPayoutDue:    {category: CategoryPayout, shape: condition, label: "打款提醒"},
	// 有流水、没有比例：作品第一次上架时已经发过"发现新作品"，流水往往几分钟后就拉到了；等一天还没设再说。
	KindSharesMissing:       {category: CategoryShares, shape: condition, confirm: 24 * time.Hour, label: "没有分成比例"},
	KindReviewApproved:      {category: CategoryReview, shape: occurrence},
	KindReviewRejected:      {category: CategoryReview, shape: occurrence},
	KindReviewSystemOffline: {category: CategoryReview, shape: occurrence},
	KindListingNew:          {category: CategoryListing, shape: occurrence},
	KindListingStatus:       {category: CategoryListing, shape: occurrence},
	KindListingMissing:      {category: CategoryListing, shape: condition, recovery: KindListingBack, label: "从作品列表消失"},
	KindListingBack:         {category: CategoryListing, shape: recovery},
	// 上传审批：由提交单在改状态的事务里记下（SubmissionEvent），单次的事。
	KindSubmissionPending:  {category: CategorySubmission, shape: occurrence},
	KindSubmissionApproved: {category: CategorySubmission, shape: occurrence},
	KindSubmissionReturned: {category: CategorySubmission, shape: occurrence},
	KindSubmissionSent:     {category: CategorySubmission, shape: occurrence},
	KindAnnouncement:       {category: CategoryAnnouncement, shape: occurrence},
	KindMailNew:            {category: CategoryMailbox, shape: occurrence},
	KindRefreshFailed:      {category: CategorySystem, shape: condition, recovery: KindRefreshRecovered, label: "作品列表刷新失败"},
	KindRefreshRecovered:   {category: CategorySystem, shape: recovery},
	KindMailboxFailed:      {category: CategorySystem, shape: condition, recovery: KindMailboxRecovered, label: "站内消息读取失败"},
	KindMailboxRecovered:   {category: CategorySystem, shape: recovery},
	// 网易的消息编号一直不稳定时每一轮都会碰到：同一个账号 suppressFor 之内只发一次。
	KindMailboxFlood: {category: CategorySystem, shape: suppressed},
	// 好了不发恢复：连续的次数只在内存里，服务重启就清零，"好了"说不准。
	KindProgramFault: {category: CategorySystem, shape: condition, label: "程序错误"},
	KindEmptyReply:   {category: CategorySystem, shape: suppressed},
	// 运行时报来的时候已经是确认过的（连续断线超过 2 分钟才报），不再等；停用了不算恢复（见 recovered）。
	KindQQDown:      {category: CategorySystem, shape: condition, recovery: KindQQRecovered, label: "QQ 机器人异常"},
	KindQQRecovered: {category: CategorySystem, shape: recovery},
	// 由作品操作在发现的那一刻报来（Post），单次的事。
	KindDLCSlavesMissing:  {category: CategorySystem, shape: occurrence},
	KindDLCRelatedChanged: {category: CategorySystem, shape: occurrence},
	// 发往网易、作品操作停下来等人的几种（b97）：判断同总览的待处理事项（pending.Stops）。每件事只发一次：状态离开就删掉（不发恢复），
	// 离开之后再回来算新的一次。
	KindSendUnknown:         {category: CategorySubmission, shape: condition, label: "发往网易结果不明"},
	KindSendFailed:          {category: CategorySubmission, shape: condition, label: "发往网易失败"},
	KindSendCommitWaiting:   {category: CategorySubmission, shape: condition, label: "文件传完未确认"},
	KindUncertainCreateOpen: {category: CategorySubmission, shape: condition, label: "未了结的新建"},
	KindWorkOpUnknown:       {category: CategorySystem, shape: condition, label: "作品操作结果不明"},
	KindDigest:              {category: CategoryDigest, shape: scheduled},
}

// kindOrder 是同一轮里发通知的先后（也是每日汇总里的先后）：要人马上处理的在前。
var kindOrder = []string{
	KindAccountExpired, KindAccountReloginFailed, KindAccountError, KindAccountRecovered,
	KindProgramFault, KindDLCSlavesMissing, KindDLCRelatedChanged,
	KindSendUnknown, KindUncertainCreateOpen, KindWorkOpUnknown, KindSendCommitWaiting, KindSendFailed,
	KindQQDown, KindQQRecovered,
	KindRefreshFailed, KindRefreshRecovered, KindMailboxFailed, KindMailboxRecovered, KindMailboxFlood,
	KindSyncFailed, KindSyncRecovered, KindEmptyReply,
	KindBankMissing, KindStatementNew, KindBankFilled, KindPayoutDue, KindSharesMissing,
	KindSubmissionPending, KindSubmissionReturned, KindSubmissionApproved, KindSubmissionSent,
	KindReviewRejected, KindReviewSystemOffline, KindReviewApproved,
	KindListingNew, KindListingStatus, KindListingMissing, KindListingBack,
	KindMailNew, KindAnnouncement,
	KindDigest,
}

// CategoryOf 返回一种通知的类别；不认识的种类返回空串。
func CategoryOf(kind string) string { return specs[kind].category }

// retiredKinds 是不再往外发的种类（spec.retired），按 kindOrder。
func retiredKinds() []string {
	var out []string
	for _, k := range kindOrder {
		if specs[k].retired {
			out = append(out, k)
		}
	}
	return out
}

// Retired 报告一种通知是不是不再往外发了（spec.retired）。
func Retired(kind string) bool { return specs[kind].retired }

// 时间上的规则（默认值；Service 上的同名字段可以改，测试里用）。
// statementCooldown 是「网易结算单」两条之间至少隔多久（见 specs 里 KindStatementNew）。
const statementCooldown = 2 * time.Minute

const (
	// DefaultGather：同一种通知第一件可以发了之后，再等这么久，把这期间冒出来的同类的事合并成一条。
	DefaultGather = time.Minute
	// DefaultCooldown：同一种通知两条之间至少隔这么久；这期间冒出来的同类的事攒着，到时候合并成一条发。
	DefaultCooldown = 30 * time.Minute
	// DefaultWatchEvery：多久对照一次当前的数据。账号管理器报告事件、拉取碰到空回复时另外马上对照一次。
	DefaultWatchEvery = time.Minute
	// DefaultDispatchEvery：多久看一次有没有到时候要发（重试、安静时段结束）的；有新通知时马上发。
	DefaultDispatchEvery = 15 * time.Second
	// DefaultSendTimeout：发一条消息最多等多久（连接、发送、等回复都算在里面）。
	DefaultSendTimeout = 10 * time.Second
	// DefaultSendGap：同一个渠道两条消息之间至少隔这么久（飞书群机器人每秒最多 5 条）。
	DefaultSendGap = 300 * time.Millisecond
	// DefaultInboxEvery：读网易的那个 goroutine 多久醒一次：给等着的"审核未通过""系统下架"取原因，到点了就看站内消息、
	// 首页新闻。发现了要取原因的事时另外马上醒一次。服务启动后约一分钟才第一次看站内消息和新闻。
	DefaultInboxEvery = time.Minute
	// DefaultMailEvery：多久看一次各账号的站内消息。
	DefaultMailEvery = 30 * time.Minute
	// DefaultNewsEvery：多久看一次开发者平台首页的新闻（全平台一样，用一个能用的账号看）。
	DefaultNewsEvery = 3 * time.Hour
	// DefaultReasonWait："审核未通过""系统下架"最多等这么久去取原因；到时候还没取到（服务正忙、读网易的 goroutine
	// 没在跑）就不带原因发。
	DefaultReasonWait = 5 * time.Minute
	// DefaultReasonTimeout：取一次原因最多等多久（同一个账号的请求在账号管理器里排队，拉取正忙时要等）。超时就不带原因发。
	DefaultReasonTimeout = 30 * time.Second
)

const (
	// suppressFor：空回复这类单次的事，同一个对象多久之内不再提醒。
	suppressFor = 7 * 24 * time.Hour
	// digestMinAge：每日汇总只列提醒过至少这么久的事（刚提醒过的不用再说一遍）。
	digestMinAge = 12 * time.Hour
	// DeliveryTTL：一条通知在一个渠道上，从发出通知（或手动重发）起这么久还没发出去就算过期、不再发。
	// 没有任何渠道可发的通知，这么久之内配上（或启用）了渠道，会补发到新渠道上；过了就算过期。
	DeliveryTTL = 24 * time.Hour
	// Retention：通知和它的送达记录保留多久。
	Retention = 90 * 24 * time.Hour
	// SeenRetention：看到过的站内消息、首页新闻的记录（去重用），这么久没在列表里看到就删掉。每一轮都会再看到第一页的
	// 那些，删掉的只是早就翻过去了的；万一又出现，网易给的时间早于 7 天前的也不会当新消息发（见 mailMaxAge）。
	SeenRetention = 180 * 24 * time.Hour
	// MaxAttempts：一条通知在一个渠道上最多自动发几次（含第一次）。
	MaxAttempts = 6
)

// retryDelays[i] 是第 i+1 次失败之后等多久再发（第 MaxAttempts 次失败之后不再自动发）：1、5、15、30、60 分钟，
// 前后约两小时。对方要求等更久（限频）时按对方的。
var retryDelays = []time.Duration{time.Minute, 5 * time.Minute, 15 * time.Minute, 30 * time.Minute, time.Hour}

func retryDelay(failures int) time.Duration {
	if failures < 1 {
		failures = 1
	}
	if failures > len(retryDelays) {
		return retryDelays[len(retryDelays)-1]
	}
	return retryDelays[failures-1]
}
