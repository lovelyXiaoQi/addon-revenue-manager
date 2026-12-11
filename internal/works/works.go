// Package works 是二期 2.5 的"作品操作"：在平台上对网易上的一件作品做写操作。有提审（apply_review）、撤回提审
// （cancel_review）、挂到主包（attach_master，b85，见 attach.go：建成后由平台发一次整份往返的更新，把作品设成某个主包的副包）、
// 删除、上架、预约上架、取消预约（b92，lifecycle.go）、自测、取消自测、改价（b102，selftest.go、price.go）；表和接口按一般的作品
// 操作设计（kinds 里登记一种）。
//
// # 状态
//
//	发起 ──▶ pending ──后台：读列表、再判断──▶ writing ──▶ done（网易接受，读列表确认生效了）
//	            │                                │      ├─▶ rejected（网易明确拒绝，原文照存）
//	            └──▶ failed（读列表失败、状态不   │      ├─▶ failed（网易说没登录：没处理；账号此刻用不了：没发）
//	                 允许、账号在写……：没发）    │      ├─▶ unknown（超时、断线、3xx、5xx、回复不是 JSON；回了 ok 读列表却
//	                                             │      │   没看到变化）──核对──▶ 定结论：done / not_done
//	                                             │      └─▶ queue_confirm（提审要排队确认）──确认排队──▶ pending（再发一次，
//	                                             │          带 is_check_apply: true）；也能核对、定结论
//	                                             └── 进程在 writing 时退出：重启后一律 unknown
//
// # 规矩
//
//   - 写请求的铁律同 2.4（internal/submissions 的 send.go）：先落库（pending → writing 的比较并交换在发之前），只发一次（走
//     accounts.Manager.OperateWork：同账号排队、限速、不重登重发、不跟随跳转、超时只看 ctx），结果不明停下、由人只读核对之后
//     定结论，绝不自动再发。
//   - 发之前先读一次作品列表（读请求，走账号的队列），按读到的最新状态再判断一次，读到的同时镜像进平台的上架项
//     （catalog.MirrorPartialAt：和定时刷新作品列表是同一条路）。写成功之后再读一次。不做本地的冷却判断，网易拒绝时原文照给。
//   - 同一个网易账号同一时间只有一个写：有提交在发（submissions 的 state sending）、有作品操作在 pending / writing 时都不放行；
//     2.4 的发送反过来也看作品操作（send_busy）。同一件作品有提交在发、有结果不明 / 等确认排队的提交、有没定结论的作品操作
//     时不放行。
//   - 权限：全部要 works.operate；写操作（发起、确认排队、定结论）要身份确认（接口层做）；不接个人访问令牌。
//   - 审计（对象是操作编号）：works.operation_started、works.operation_result、works.operation_checked、works.operation_resolved、
//     works.operation_queue_confirmed。详情不含回复原文。通知不加新种类：状态变化由通知的作品审核那一套发现（Changed 叫它马上
//     对照一次；状态是 reject 时它去读审核反馈）。
package works

import (
	"context"
	"database/sql"
	"encoding/json"
	"log/slog"
	"sync"
	"time"

	"arris/internal/catalog"
	"arris/internal/db"
	"arris/internal/flow"
	"arris/internal/formconfig"
	"arris/internal/netease"
	"arris/internal/submissions"
)

// 操作的种类。
const (
	KindApplyReview  = netease.WorkApplyReview
	KindCancelReview = netease.WorkCancelReview
	KindAttachMaster = "attach_master"
)

// 操作的状态（work_operations.state）。
const (
	StatePending      = "pending"
	StateWriting      = "writing"
	StateDone         = "done"
	StateRejected     = "rejected"
	StateUnknown      = "unknown"
	StateQueueConfirm = "queue_confirm"
	StateFailed       = "failed"
	StateNotDone      = "not_done"
)

// 核对的结果。
const (
	OutcomeEffective    = "effective"     // 生效了
	OutcomeNotEffective = "not_effective" // 没生效
	OutcomeUnclear      = "unclear"       // 看不出来
)

// 定结论（Resolve 的 decision）。
const (
	DecisionDone    = "done"
	DecisionNotDone = "not_done"
)

// 审计动作。
const (
	ActionStarted        = "works.operation_started"
	ActionResult         = "works.operation_result"
	ActionChecked        = "works.operation_checked"
	ActionResolved       = "works.operation_resolved"
	ActionQueueConfirmed = "works.operation_queue_confirmed"
	// ActionDetached：平台挂过的副包，删除前读到已经在网易的网页上从主包摘掉了，平台记的"挂过"标成已摘（b107 D1）。
	ActionDetached = "works.operation_detached"
)

const (
	// MaxNoteRunes：审核备注最多几个字（mcdev_income 的提审页：500）。
	MaxNoteRunes = 500
	// MaxConfirmNameRunes：删除时输入的作品名最多几个字（同接口的 maxLength）。
	MaxConfirmNameRunes = 200
	// ResolveWait：结果不明之后，离那一次写至少过这么久才能定成"没生效"（列表可能晚一阵才变）；核对看不出来时人工定结论同样
	// 要等这么久（r11 W1）。
	ResolveWait = 10 * time.Minute
	// ConfirmWait：要求排队确认之后，离第一次请求至少过这么久才能确认（r11 W2：网易可能已经收下、列表一时没变）。
	ConfirmWait = 3 * time.Minute
	// ListTimeout：读一次作品列表最多等多久（包括等账号的锁）。
	ListTimeout = 2 * time.Minute
	// StaleAfter：排着（pending）超过这么久还没开始发的不再发（stale_pending）：第一次发起的记成 failed、要人重新发起，确认排队
	// 之后的回到等确认排队。从排进去（发起、确认排队）的那一刻算。
	StaleAfter = 10 * time.Minute
	// maxReplyBytes：存下的网易回复最多这么多字节。
	maxReplyBytes = 64 << 10
	// DefaultPageSize、MaxPageSize：操作列表一页几条。
	DefaultPageSize = 20
	MaxPageSize     = 100
)

// kindSpec 是一种操作：能在哪些状态下做、正文怎么拼、能不能遇到排队确认。
type kindSpec struct {
	label   string
	allowed []string
	note    bool // 带审核备注
	queue   bool // 网易可能回 need_check_apply（要人确认后带 is_check_apply: true 再发）
	update  bool // 是一次整份往返的更新（POST …/update，走 WriteItem），不是 PUT …/{操作}
	// lifecycle：删除、上架、预约上架、取消预约（b92，lifecycle.go）：写之前读列表和详情、按种类判断，写完按列表核对。
	lifecycle bool
}

// kinds 是这一版能做的操作。提审：init（两份参考实现都只在这时给提审）、reject（参考实现不给，真机上负责人在网页上把驳回的
// 作品原样再提审过，apply_review_time 跟着变了；列进未核实）。撤回提审：preparing、reviewing（两份参考实现一致）。别的状态
// 拿不准，不放行。
var kinds = map[string]kindSpec{
	KindApplyReview:  {label: "提审", allowed: []string{netease.ItemStatusInit, netease.ItemStatusReject}, note: true, queue: true},
	KindCancelReview: {label: "撤回提审", allowed: []string{netease.ItemStatusPreparing, netease.ItemStatusReviewing}},
	// 挂到主包：只对 init 的作品（在架的作品做更新会不会触发重新审核没核实，不碰）。
	KindAttachMaster: {label: "挂到主包", allowed: []string{netease.ItemStatusInit}, update: true},
	// 删除：只对从未上架的 init（两份参考实现都只在 init 时给删除；reject 的不删）；上架、预约上架：只对 accept（两份参考实现同；
	// offline 的重新上架没实证、不碰）；取消预约：已经预约的（mcdev_income 的 appoint_online 状态，或者 accept 且有预约时刻）。
	KindDelete:        {label: "删除作品", allowed: []string{netease.ItemStatusInit}, lifecycle: true},
	KindOnline:        {label: "上架", allowed: []string{netease.ItemStatusAccept}, lifecycle: true},
	KindAppointOnline: {label: "预约上架", allowed: []string{netease.ItemStatusAccept}, lifecycle: true},
	KindCancelAppoint: {label: "取消预约", allowed: []string{ItemStatusAppointOnline, netease.ItemStatusAccept}, lifecycle: true},
	// 自测：只对 init（两份参考实现同）；网易可能回要排队确认（mcdev_income 带 is_check_apply 并查排队，照提审那一套）。取消自测：
	// self_test、self_test_prepare（两份参考实现同）。改价：只对已上架（两份参考实现同；定价方式要是钻石，另查）。
	KindSelfTest:       {label: "自测", allowed: []string{netease.ItemStatusInit}, queue: true},
	KindCancelSelfTest: {label: "取消自测", allowed: []string{netease.ItemStatusSelfTest, netease.ItemStatusSelfTestPrepare}},
	KindChangePrice:    {label: "改价", allowed: []string{netease.ItemStatusOnline}, lifecycle: true},
}

// KindLabel 是一种操作的中文名。
func KindLabel(kind string) string { return kinds[kind].label }

// Kinds 是能做的操作（按展示的先后）。
func Kinds() []string {
	return []string{KindApplyReview, KindCancelReview, KindSelfTest, KindCancelSelfTest, KindAttachMaster, KindOnline, KindAppointOnline,
		KindCancelAppoint, KindChangePrice, KindDelete}
}

// Writer 是往网易写、读要的（accounts.Manager 实现）。写的两样都只发一次；err 不为 nil 时没有发出去（账号用不了、ctx 在发之前
// 取消……）。
type Writer interface {
	OperateWork(ctx context.Context, accountID int64, itemID, op string, body []byte) (*netease.WriteResult, error)
	// WriteItem 是更新作品（POST items/categories/pe/{作品编号}/update；挂到主包用）。
	WriteItem(ctx context.Context, accountID int64, itemID string, body []byte) (*netease.WriteResult, error)
	// ListItems 读作品列表，带着"完不完整"。
	ListItems(ctx context.Context, accountID int64, platform string) (flow.ItemList, error)
	// ReadItemDetail 读一件作品的详情原文（挂到主包读主包和这件作品）。
	ReadItemDetail(ctx context.Context, accountID int64, platform, itemID string) (json.RawMessage, error)
}

// SlavesMissing 是挂到主包之后主包名下原有的副包少了（Alert 交给通知）。
type SlavesMissing struct {
	OperationID  int64
	AccountID    int64
	AccountLabel string
	ListingID    int64
	ComponentID  int64  // 这件作品（挂的那件）所在的组件：通知链到它的发布标签（b110）
	ItemID       string // 这件作品
	MasterItemID string
	MasterName   string
	Missing      []SlaveEntry // 每一项带写之前在不在作品列表里、状态
}

// Store 是作品操作的存取和后台。
type Store struct {
	DB *sql.DB
	// Writer 是往网易写的；nil 时写操作回 sender_unavailable。
	Writer Writer
	// Catalog 镜像读到的作品列表（上架项的状态、提审时间）；nil 时按 DB 新建一个。
	Catalog *catalog.Store
	// Audit 记审计（和改动在同一个事务里）；必须有。
	Audit func(ctx context.Context, q db.Querier, action, target string, detail any) error
	// Changed 在平台记的作品状态可能变了之后调（通知那边马上对照一次）；可以为 nil。
	Changed func()
	// Alert 报"挂到主包之后主包名下原有的副包少了"（发一条通知）；可以为 nil（只记在操作里）。
	Alert func(ctx context.Context, a SlavesMissing) error
	// AlertRelated 报"挂到主包之后主包或原有副包变了"（r12 M2，发一条通知）；可以为 nil。
	AlertRelated func(ctx context.Context, a RelatedChanged) error
	// Forms 是资料表单的选项（钻石定价的档位，改价用；internal/formconfig）；nil 时按 DB 新建一个（读同一张表）。
	Forms submissions.OptionSource
	// Feedback 读作品的审核反馈（accounts.Manager.ReviewFeedback，b106）；nil 时不能刷新审核意见、写完也不安排读。
	Feedback FeedbackReader
	Now      func() time.Time
	Log      *slog.Logger

	mu        sync.Mutex
	recovered bool
	refreshes map[int64][]int64 // 每件作品最近几次刷新审核反馈的时刻（限速，b106）
	kickOnce  sync.Once
	kick      chan struct{}
	running   sync.Mutex // 后台同一时间只跑一轮
}

// New 返回一个作品操作的存取（Writer、Audit 由调用方接上）。
func New(conn *sql.DB) *Store { return &Store{DB: conn} }

func (s *Store) now() int64 {
	if s.Now != nil {
		return s.Now().Unix()
	}
	return time.Now().Unix()
}

func (s *Store) forms() submissions.OptionSource {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.Forms == nil {
		f := formconfig.New(s.DB)
		if s.Now != nil {
			f.Now = s.Now
		}
		s.Forms = f
	}
	return s.Forms
}

func (s *Store) catalog() *catalog.Store {
	if s.Catalog != nil {
		return s.Catalog
	}
	c := catalog.New(s.DB)
	if s.Now != nil {
		c.Now = s.Now
	}
	return c
}

func (s *Store) logger() *slog.Logger {
	if s.Log != nil {
		return s.Log
	}
	return slog.Default()
}

func (s *Store) audit(ctx context.Context, q db.Querier, action string, id int64, detail map[string]any) error {
	if s.Audit == nil {
		return nil
	}
	return s.Audit(ctx, q, action, itoa(id), detail)
}

func (s *Store) changed() {
	if s.Changed != nil {
		s.Changed()
	}
}

func (s *Store) kickChan() chan struct{} {
	s.kickOnce.Do(func() { s.kick = make(chan struct{}, 1) })
	return s.kick
}

// Kick 是叫醒后台的通道（cmd/arris 的 worksLoop 等它）。
func (s *Store) Kick() <-chan struct{} { return s.kickChan() }

func (s *Store) wake() {
	select {
	case s.kickChan() <- struct{}{}:
	default:
	}
}

// Actor 是做操作的人。
type Actor struct {
	UserID  int64
	Operate bool // works.operate
}

// Unverified 是一处没有实证的写法：怎么拼的、依据、真机上怎么看对不对（同 2.4 预览里的 unverified）。
type Unverified struct {
	Key   string `json:"key" doc:"正文里的键或这一条说的事"`
	How   string `json:"how" doc:"这一版怎么做的"`
	Basis string `json:"basis" doc:"依据（参考实现的哪一行、真机见过的）"`
	Check string `json:"check" doc:"真机上怎么看对不对"`
}

func nullText(n sql.NullString) string {
	if !n.Valid {
		return ""
	}
	return n.String
}

func ptr(n sql.NullInt64) *int64 {
	if !n.Valid {
		return nil
	}
	v := n.Int64
	return &v
}

func itoa(n int64) string { return jsonNumber(n) }

func jsonNumber(n int64) string {
	b, _ := json.Marshal(n)
	return string(b)
}
