package submissions

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"arris/internal/apperr"
	"arris/internal/submissions/filecheck"
)

// 种类、状态、用途。取值是对外约定（接口、库里的值），只加不改。
const (
	KindNew    = "new"    // 新建作品
	KindUpdate = "update" // 更新已有上架项

	StateDraft     = "draft"     // 草稿
	StatePending   = "pending"   // 待审批
	StateReturned  = "returned"  // 已退回
	StateApproved  = "approved"  // 已批准（待发送）
	StateCancelled = "cancelled" // 已撤销
	// 发往网易（2.4，send.go）。
	StateSending      = "sending"       // 发送中：阶段见 submission_sends.phase（传文件中、待确认、写作品中）
	StateSent         = "sent"          // 已传到网易（结束）
	StateConfirmQueue = "confirm_queue" // 等确认排队：网易回 need_check_apply，生效没有不确定（由人核对后定结论）
	StateUnknown      = "unknown"       // 结果不明：写作品的请求发了但不知道网易生效没有，要人核对
	StateFailed       = "failed"        // 失败：网易明确拒绝、没登录、传文件失败；能原样再发，或者撤回到草稿改了再走审批

	RolePackage     = filecheck.RolePackage     // 资源包
	RoleImage       = filecheck.RoleImage       // 宣传图（带图位编号）
	RoleVideo       = filecheck.RoleVideo       // 视频
	RoleVideoCover  = filecheck.RoleVideoCover  // 视频封面
	RoleProof       = filecheck.RoleProof       // 授权证明
	RoleDetailImage = filecheck.RoleDetailImage // 详情插图
	RolePCImage     = filecheck.RolePCImage     // 电脑版宣传图（同步生成电脑版，图位表是 channel.comp）
)

// Roles 是全部用途（接口文档、limits 用）。
var Roles = []string{RolePackage, RoleImage, RoleVideo, RoleVideoCover, RoleProof, RoleDetailImage, RolePCImage}

func validRole(role string) bool {
	for _, r := range Roles {
		if r == role {
			return true
		}
	}
	return false
}

// editable：资料和文件只有草稿、已退回能改；提交审批之后冻结。
func editable(state string) bool { return state == StateDraft || state == StateReturned }

// open：没结束的状态（撤销、以后的已传到网易是结束）。
func open(state string) bool {
	switch state {
	case StateDraft, StatePending, StateReturned, StateApproved:
		return true
	}
	return false
}

// 最近一次审批动作（Submission.ReviewDecision，库里的 review_decision）。
const (
	ReviewReturned  = "returned"  // 退回
	ReviewApproved  = "approved"  // 批准
	ReviewCancelled = "cancelled" // 审批人撤销
)

// Actor 是发起操作的人和他在"上传"上的权限，由接口层按当前会话填好。
type Actor struct {
	UserID  int64
	Submit  bool // uploads.submit
	ViewOwn bool // uploads.view.own
	ViewAll bool // uploads.view.all
	Review  bool // uploads.review
	// ReviewOwn：uploads.review.own，能批准自己的提交（还要有 Review；见 SelfApprovalAllowed）。
	ReviewOwn bool
	Operate   bool // works.operate：发往网易（预览、发送、确认、取消、核对）
	// AllComponents 为真：update 能选任何上架项（有 uploads.view.all、uploads.review，或者流水看全部）；否则只能选
	// Components 里的组件（他在流水里能看到的）。
	AllComponents bool
	Components    map[int64]bool
}

// seesAll：能看全部提交。
func (a Actor) seesAll() bool { return a.ViewAll || a.Review }

// sees：能看这份提交（看不到的和不存在的一样回答 404）。自己建的：有 uploads.view.own 或 uploads.submit 就能看
// （能准备提交的人总要能看到自己的草稿）。
func (a Actor) sees(createdBy *int64) bool {
	return a.seesAll() || ((a.ViewOwn || a.Submit) && owns(a, createdBy))
}

func owns(a Actor, createdBy *int64) bool { return createdBy != nil && *createdBy == a.UserID }

func (a Actor) mayUpdate(componentID int64) bool { return a.AllComponents || a.Components[componentID] }

// Submission 是一份提交（不带文件）。
type Submission struct {
	ID            int64
	Kind          string
	AccountID     int64
	AccountLabel  string
	Platform      string
	ListingID     *int64
	ComponentID   *int64
	ComponentName string
	ItemID        string // update：这个平台上的作品 ID
	Title         string
	Form          Form
	FormText      string // 库里存的那段 JSON（算摘要用）
	FormSchema    int
	InitialDigest string
	State         string
	Revision      int64
	ContentDigest string
	CreatedBy     *int64
	CreatorName   string
	SubmittedAt   *int64
	ReviewedBy    *int64
	ReviewerName  string
	ReviewedAt    *int64
	ReviewNote    string
	// ReviewDecision 是最近一次审批动作：ReviewReturned、ReviewApproved、ReviewCancelled，没有过时为空串。再提交、撤回、提交人
	// 自己撤销都不清它；ReviewedBy、ReviewedAt、ReviewNote 说的就是这一次。
	ReviewDecision string
	CreatedAt      int64
	UpdatedAt      int64
	EndedAt        *int64
	FilesPurgedAt  *int64
}

// File 是提交里的一个文件。
type File struct {
	ID           int64
	SubmissionID int64
	Role         string
	Slot         *int
	Name         string
	Size         int64
	SHA256       string
	ContentType  string
	Meta         json.RawMessage
	Path         string // 相对 uploads 目录
	UploadedBy   *int64
	UploadedAt   int64
	PurgedAt     *int64
}

// Live：文件还在（没清掉）。
func (f File) Live() bool { return f.PurgedAt == nil }

// Detail 是一份提交和它的文件。
type Detail struct {
	Submission
	Files []File
}

// Can 是当前这个人对一份提交能做的操作（前端照它显示按钮，不自己推规则）。
type Can struct {
	Edit     bool `json:"edit" doc:"改资料、传文件、删文件"`
	Submit   bool `json:"submit" doc:"提交审批（还差什么见 blockers）"`
	Withdraw bool `json:"withdraw" doc:"撤回到草稿"`
	Approve  bool `json:"approve" doc:"批准（要身份确认）"`
	Return   bool `json:"return" doc:"退回（要写意见）"`
	Cancel   bool `json:"cancel" doc:"撤销"`
	// CancelNeedsNote：撤销要写原因（审批人撤销已批准的）。
	CancelNeedsNote bool `json:"cancel_needs_note" doc:"撤销时要写原因（撤销已批准的提交）"`
	// RefreshBase：能要求重读网易上的现状（提交人、更新类的提交、草稿和已退回）。
	RefreshBase bool `json:"refresh_base" doc:"要求重读网易上的现状（POST /api/submissions/{id}/base/refresh；限频见 base.refresh_after）"`
	// Delete：能永久删除（只有已撤销的；提交人删自己的，有审批权的删任何人的）。
	Delete bool `json:"delete" doc:"永久删除（DELETE /api/submissions/{id}）：只有已撤销的；提交人删自己的，有 uploads.review 的删任何人的。凭个人访问令牌恒为假"`
	// 发往网易（send.go）：都要 works.operate；凭个人访问令牌恒为假。
	SendPreview      bool `json:"send_preview" doc:"看发送预览（GET …/send/preview）：已批准之后的各状态"`
	Send             bool `json:"send" doc:"发往网易（POST …/send，要身份确认）：已批准、失败的"`
	SendCommit       bool `json:"send_commit" doc:"确认写作品（POST …/send/commit，要身份确认）：待确认（文件传完）的"`
	SendCancel       bool `json:"send_cancel" doc:"取消发送、回到已批准（POST …/send/cancel）：传文件中、待确认、等确认排队的"`
	SendCheck        bool `json:"send_check" doc:"核对（POST …/send/check，只读网易）：结果不明、等确认排队的"`
	SendResolve      bool `json:"send_resolve" doc:"核对之后定结论（POST …/send/resolve，要身份确认）：结果不明、等确认排队、已经核对过的（算成功）"`
	SendRetry        bool `json:"send_retry" doc:"此刻能再发一次（resolve 的 retry，还要带 confirmed_not_on_netease）：send_resolve 为真并且 send.retry.allowed"`
	SendConfirmQueue bool `json:"send_confirm_queue" doc:"确认排队后再发：这一版不提供，恒为假（POST …/send/confirm-queue 一律 409 queue_confirm_unverified）"`
	// SendDifferentWork：r11 P2。
	SendDifferentWork bool `json:"send_different_work" doc:"能定成\"这是另一件作品\"（resolve 的 different_work，还要带 confirmed_different_work、身份确认）：这份新建写之前被账号名下那条未了结的新建挡住（send.error_code uncertain_create_found）、最近一次核对认出了那一件（send.check.found[].match same）、这一份的资源包和它不一样（send.check.uncertain_create.same_work 为假）"`
}

// Event 是一件要通知的事（交给 Store.Notify，在改状态的同一个事务里）。
type Event struct {
	Kind           string // EventSubmitted、EventApproved、EventReturned、EventClosed、EventDeleted
	SubmissionID   int64
	SubmissionKind string
	Title          string
	ComponentName  string
	AccountID      int64
	AccountLabel   string
	Platform       string
	Submitter      string // 提交人的显示名
	Note           string // 审批意见（退回时）
}

// 通知的事。
const (
	EventSubmitted = "submitted" // 有新的待审批（提交审批、改后再提交审批）
	EventApproved  = "approved"
	EventReturned  = "returned"
	EventClosed    = "closed" // 撤回、撤销：还没发出去的"待审批"不再发
	// EventDeleted：提交被永久删除了，关于它的、还没发出去的通知（待审批、批准、退回）都不再发（链到它的地址已经打不开）。
	EventDeleted = "deleted"
	// EventSent：提交已传到网易（新建拿到了作品编号，或者更新成功了）。
	EventSent = "sent"
)

// ───────────────────────── 错误 ─────────────────────────

func errNotFound() error       { return apperr.NotFound("提交") }
func errFileNotFound() error   { return apperr.NotFound("文件") }
func errUploadNotFound() error { return apperr.NotFound("上传会话") }

func errRevision() error {
	return apperr.New(http.StatusConflict, "revision_conflict", "提交已被修改，请刷新后再试")
}

func errBadState(state string) error {
	return apperr.New(http.StatusConflict, "bad_state", "提交现在是「"+StateLabel(state)+"」，不能这样操作")
}

func errNotOwner() error {
	return apperr.New(http.StatusForbidden, "forbidden", "只有提交人能这样操作")
}

// StateLabel 是状态的中文说法（错误信息用）。
func StateLabel(state string) string {
	switch state {
	case StateDraft:
		return "草稿"
	case StatePending:
		return "待审批"
	case StateReturned:
		return "已退回"
	case StateApproved:
		return "已批准"
	case StateCancelled:
		return "已撤销"
	case StateSending:
		return "发送中"
	case StateSent:
		return "已传到网易"
	case StateConfirmQueue:
		return "等确认排队"
	case StateUnknown:
		return "结果不明"
	case StateFailed:
		return "发送失败"
	}
	return state
}

// RoleLabel 是用途的中文说法（错误信息用）。
func RoleLabel(role string) string { return filecheck.RoleLabel(role) }

// RetryError 是要人过一会儿再试的错误（429 upload_busy、download_busy、refresh_too_soon）：错误链里有 *apperr.Error，HTTP 层据此带上 retry_after 和
// Retry-After 头。
type RetryError struct {
	After time.Duration
	app   *apperr.Error
}

func (e *RetryError) Error() string { return e.app.Message }
func (e *RetryError) Unwrap() error { return e.app }

// RetryAfterSeconds 是向上取整的秒数，至少 1。
func (e *RetryError) RetryAfterSeconds() int64 {
	return max(int64((e.After+time.Second-1)/time.Second), 1)
}

// GetHeaders 让 Huma 在响应上加 Retry-After（huma.HeadersError；经 Huma 的接口返回它时用，如 429 refresh_too_soon）。
func (e *RetryError) GetHeaders() http.Header {
	h := http.Header{}
	h.Set("Retry-After", strconv.FormatInt(e.RetryAfterSeconds(), 10))
	return h
}

// OffsetError 是"偏移不对 / 还没传完"：带上服务端已经收到的字节数，客户端从那里续（409 upload_offset、upload_incomplete）。
type OffsetError struct {
	Received int64
	app      *apperr.Error
}

func (e *OffsetError) Error() string { return e.app.Message }
func (e *OffsetError) Unwrap() error { return e.app }

// ReceivedBytes 是服务端已经收到的字节数。
func (e *OffsetError) ReceivedBytes() int64 { return e.Received }

func errOffset(received int64) error {
	return &OffsetError{Received: received, app: apperr.New(http.StatusConflict, "upload_offset",
		fmt.Sprintf("偏移不对：已经收到 %d 字节", received))}
}

func errIncomplete(received, size int64) error {
	return &OffsetError{Received: received, app: apperr.New(http.StatusConflict, "upload_incomplete",
		fmt.Sprintf("还没传完：%d / %d 字节", received, size))}
}

// RejectError 是文件进门检查不合格（422 file_rejected），Message 说清为什么。
func errRejected(format string, args ...any) error {
	return apperr.New(http.StatusUnprocessableEntity, "file_rejected", fmt.Sprintf(format, args...))
}

// IsRejected 判断是不是进门检查不合格。
func IsRejected(err error) bool {
	ae, ok := apperr.As(err)
	return ok && ae.Code == "file_rejected"
}

func joinLabels(parts []string) string { return strings.Join(parts, "、") }
