package submissions

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"arris/internal/accounts"
	"arris/internal/apperr"
	"arris/internal/catalog"
	"arris/internal/db"
	"arris/internal/flow"
	"arris/internal/netease"
)

// 发往网易（二期 2.4）：有 works.operate 的人把一份已批准的提交发到网易——要凭证、传文件、新建或更新作品。只做手机版
// add-ons（pri_type 2）的新建与更新；开着同步生成电脑版、这次要新开或改电脑版资料的不发（sync_pc_unverified：写法没有实证）。
//
// # 状态
//
//	approved ──发送──▶ sending/uploading ──文件传完──▶ sending/awaiting_commit ──确认──▶ sending/committing ──▶ sending/writing
//	   ▲   ▲                │ 取消                         │ 取消                                                   │
//	   │   └────────────────┴──────────────────────────────┘                                                        │
//	   │                                        ┌──────────── ok ────────────▶ sent（结束：新建拿到作品编号、挂上上架项）◀─┤
//	   │                                        │                                                                    │
//	   │    failed ◀── 网易明确拒绝 / 没登录 / 传文件失败 / 读详情失败 ──────────────────────────────────────────────┤
//	   │    unknown ◀── 超时、断线、3xx、5xx、回复不是 JSON、进程在写的时候退出（不自动重发） ────────────────────────┤
//	   └─── confirm_queue ◀── 网易回 need_check_apply、没带作品编号（当结果不明处理：核对、定结论或取消） ───────────────┘
//
//   - pause_before_commit（默认真）：传完文件停在 awaiting_commit，再调一次 commit 才写作品；假时传完直接写。
//   - failed：可以原样再发（发送）；改资料、换文件要提交人撤回到草稿、重新提交审批。
//   - unknown：只能先"核对"（只读网易：新建列出作品列表里写之后新出现的全部作品；更新重读详情和发出去的值逐项比、看版本），
//     再由人定：算成功（新建要选中核对找到的那一件；编号已落库的直接是它），或者再发一次（回到 awaiting_commit，文件不重传）——
//     再发的条件见 send_guard.go（r10 H1、L3：等够时间、核对够次数、带确认字段）。
//   - confirm_queue（网易回 need_check_apply、没带作品编号）：语义没在真机上核实（r10 M1），这一版不提供"确认排队后再发"
//     （confirm-queue 恒 409 queue_confirm_unverified），能做的同结果不明：核对、定结论，另外能取消。回复里带了 19 位作品编号的
//     不进这里，按建成 / 改好处理。
//   - 一个网易账号同一时间只有一份在发（sending）；一份提交同一时间只有一个发送任务（库里 revision 的比较并交换，加上进程里
//     的登记）。所有对网易的请求走账号的队列与限速（accounts.Manager）。
//   - 每传完一个文件就记下回执（submission_receipts，body 原文当字符串存）；进程重启后从记下的地方接着传，已经传过的（回执
//     还在、文件没换）不重传。写作品的请求发出之前先把阶段记成 writing：重启时看到 writing 就是结果不明。
//   - 新建成功：先把作品编号落库，再挂上组件 / 上架项（catalog.EnsureListing）。
//
// 审计（对象是提交编号）：uploads.send_started、uploads.send_file_uploaded（每个文件，不记回执原文）、uploads.send_committed、
// uploads.send_result（写作品的每一次结果、准备步骤的失败）、uploads.send_cancelled、uploads.send_checked、uploads.send_resolved、
// uploads.send_queue_confirmed、uploads.sent。成功时通知 submission_sent。
//
// r10 复查（b83）：作品列表不完整时核对不算有效、写之前不放行（N1）；等确认排队不能取消（N3）；结果不明的新建记成账号名下
// "未了结的新建"，同账号之后任何一次新建写之前都再查（N4，send_recheck.go）；核对时平台自己认写之后新出现的作品（读详情，拿
// 资源包的 md5 和别的文件的地址与回执比）；结果不明 / 等确认排队之后可以放弃（平台不再往网易写；之前那次写有没有生效不确定，提交结束成 cancelled）；主包 / 副包这一版
// 不随发送写出（dlc.go 的 dlcWriteVerified）。

// Sender 是往网易写要的（accounts.Manager 实现）。
type Sender interface {
	GetFileToken(ctx context.Context, accountID int64, fileType string, secure bool) (*netease.FileToken, error)
	UploadFile(ctx context.Context, accountID int64, tok *netease.FileToken, f netease.UploadFile) (*netease.UploadResult, error)
	// WriteItem 只发一次；err 不为 nil 时没有发出去（账号用不了、ctx 在发之前取消……）。
	WriteItem(ctx context.Context, accountID int64, itemID string, body []byte) (*netease.WriteResult, error)
	// ListItems 读作品列表，带着"完整不完整"（网易说的件数、拿到的件数对不上、翻页途中变了时 Complete 为假，r10 复查 N1）。
	ListItems(ctx context.Context, accountID int64, platform string) (flow.ItemList, error)
}

// 发送中的阶段（submission_sends.phase，state 是 sending 时）。
const (
	PhaseUploading      = "uploading"       // 传文件中
	PhaseAwaitingCommit = "awaiting_commit" // 待确认：文件传完，等人确认再写作品
	PhaseCommitting     = "committing"      // 已确认：正在读最新详情 / 作品列表，准备写
	PhaseWriting        = "writing"         // 写作品的请求已经（或正要）发出
)

// 最近一次写（或准备步骤）的结果（submission_sends.result）。
const (
	ResultOK       = "ok"
	ResultRejected = "rejected"
	ResultNoLogin  = "no_login"
	ResultUnknown  = "unknown"
	ResultQueued   = "queued"
	ResultNotSent  = "not_sent"
	ResultFailed   = "failed"
)

// 审计动作。
const (
	ActionSendStarted        = "uploads.send_started"
	ActionSendFileUploaded   = "uploads.send_file_uploaded"
	ActionSendCommitted      = "uploads.send_committed"
	ActionSendResult         = "uploads.send_result"
	ActionSendCancelled      = "uploads.send_cancelled"
	ActionSendChecked        = "uploads.send_checked"
	ActionSendResolved       = "uploads.send_resolved"
	ActionSendQueueConfirmed = "uploads.send_queue_confirmed"
	ActionSent               = "uploads.sent"
)

// storedReceipt 是库里存着的一个回执。
type storedReceipt struct {
	netease.Receipt
	SHA256     string
	Secure     bool
	UploadedAt int64
}

// sendRow 是 submission_sends 的一行。
type sendRow struct {
	phase                                                   sql.NullString
	pause                                                   bool
	startedBy                                               sql.NullInt64
	startedAt, updatedAt                                    int64
	writes                                                  int
	checkApply                                              bool
	baseDetail, namesBefore, request, sentKeys, baseVersion sql.NullString
	result                                                  sql.NullString
	httpStatus                                              sql.NullInt64
	neteaseStatus, neteaseMsg, neteaseErrors, reply, reason sql.NullString
	errorCode                                               sql.NullString
	queueLength                                             sql.NullInt64
	itemID                                                  sql.NullString
	listingID                                               sql.NullInt64
	itemStatus, itemVersion, checkResult                    sql.NullString
	dlcMasterDetail                                         sql.NullString
	checkedAt, finishedAt                                   sql.NullInt64
	// b78（r10 H1）：写之前作品列表的基线、写的时刻、结果不明的那一次写的时刻、有效核对的时刻（见 send_guard.go）。
	itemsBefore, cleanChecks               sql.NullString
	firstWriteAt, lastWriteAt, uncertainAt sql.NullInt64
	// b83：平台自己认过的新作品、放弃的时刻。
	matchCache  sql.NullString
	abandonedAt sql.NullInt64
	// b87：挡住这一次写的账号名下那条未了结的新建；发起发送的人现在的显示名。
	uncertainCreateID sql.NullInt64
	startedByName     sql.NullString
	// listingComponent：新建挂上的上架项（listing_id）所属的组件。
	listingComponent sql.NullInt64
	// samePackageOK：r13 N1。
	samePackageOK bool
}

const sendColumns = `submission_id, phase, pause_before_commit, started_by, started_at, updated_at, writes, check_apply, base_detail,
	names_before, request, sent_keys, base_version, result, http_status, netease_status, netease_msg, netease_errors, reply, reason,
	error_code, queue_length, item_id, listing_id, item_status, item_version, check_result, checked_at, finished_at, dlc_master_detail,
	items_before, first_write_at, last_write_at, uncertain_at, clean_checks, match_cache, abandoned_at, uncertain_create_id,
	(SELECT display_name FROM users WHERE users.id = submission_sends.started_by),
	(SELECT component_id FROM listings WHERE listings.id = submission_sends.listing_id), same_package_ok`

func scanSend(row interface{ Scan(...any) error }) (int64, *sendRow, error) {
	var id int64
	var r sendRow
	err := row.Scan(&id, &r.phase, &r.pause, &r.startedBy, &r.startedAt, &r.updatedAt, &r.writes, &r.checkApply, &r.baseDetail,
		&r.namesBefore, &r.request, &r.sentKeys, &r.baseVersion, &r.result, &r.httpStatus, &r.neteaseStatus, &r.neteaseMsg,
		&r.neteaseErrors, &r.reply, &r.reason, &r.errorCode, &r.queueLength, &r.itemID, &r.listingID, &r.itemStatus, &r.itemVersion,
		&r.checkResult, &r.checkedAt, &r.finishedAt, &r.dlcMasterDetail, &r.itemsBefore, &r.firstWriteAt, &r.lastWriteAt, &r.uncertainAt,
		&r.cleanChecks, &r.matchCache, &r.abandonedAt, &r.uncertainCreateID, &r.startedByName, &r.listingComponent, &r.samePackageOK)
	return id, &r, err
}

// loadSends 读这些提交的发送任务（没发过的不在里面）。
func loadSends(ctx context.Context, q db.Querier, ids ...int64) (map[int64]*sendRow, error) {
	out := map[int64]*sendRow{}
	if len(ids) == 0 {
		return out, nil
	}
	args := make([]any, len(ids))
	for i, id := range ids {
		args[i] = id
	}
	rows, err := q.QueryContext(ctx, `SELECT `+sendColumns+` FROM submission_sends WHERE submission_id IN (`+placeholders(len(ids))+`)`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		id, r, err := scanSend(rows)
		if err != nil {
			return nil, err
		}
		out[id] = r
	}
	return out, rows.Err()
}

func loadSend(ctx context.Context, q db.Querier, id int64) (*sendRow, error) {
	m, err := loadSends(ctx, q, id)
	if err != nil {
		return nil, err
	}
	return m[id], nil
}

// loadReceipts 读这些提交的回执：提交编号 → 文件编号 → 回执。
func loadReceipts(ctx context.Context, q db.Querier, ids ...int64) (map[int64]map[int64]storedReceipt, error) {
	out := map[int64]map[int64]storedReceipt{}
	if len(ids) == 0 {
		return out, nil
	}
	args := make([]any, len(ids))
	for i, id := range ids {
		args[i] = id
	}
	rows, err := q.QueryContext(ctx, `SELECT submission_id, file_id, sha256, file_type, secure, body, sign, COALESCE(url, ''), COALESCE(fsize, 0),
		uploaded_at FROM submission_receipts WHERE submission_id IN (`+placeholders(len(ids))+`)`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var sid, fid int64
		var r storedReceipt
		if err := rows.Scan(&sid, &fid, &r.SHA256, &r.FileType, &r.Secure, &r.Body, &r.Sign, &r.URL, &r.FSize, &r.UploadedAt); err != nil {
			return nil, err
		}
		if out[sid] == nil {
			out[sid] = map[int64]storedReceipt{}
		}
		out[sid][fid] = r
	}
	return out, rows.Err()
}

// ───────────────────────── 给人看的 ─────────────────────────

// SendView 是详情、列表里的发送状态（没发过时没有）。凭个人访问令牌也能读（同详情）。
type SendView struct {
	Phase              string          `json:"phase" enum:"uploading,awaiting_commit,committing,writing," doc:"state 是 sending 时的阶段：uploading 传文件中、awaiting_commit 待确认（文件传完，等人确认再写作品）、committing 已确认、正在准备写、writing 写作品中；别的状态为空串"`
	PauseBeforeCommit  bool            `json:"pause_before_commit" doc:"传完文件停下等确认（发送时的开关）"`
	StartedBy          *int64          `json:"started_by" doc:"最近一次发起发送的人；null 是这个人的账号已删除（发送只能由人发起）"`
	StartedByName      *string         `json:"started_by_name" doc:"发起发送的人现在的显示名；账号已删除时 null（同 started_by_deleted）"`
	StartedByDeleted   bool            `json:"started_by_deleted" doc:"发起发送的人的账号已删除（started_by 为 null）：界面显示「已删除的账号」"`
	StartedAt          int64           `json:"started_at"`
	UpdatedAt          int64           `json:"updated_at"`
	FilesTotal         int             `json:"files_total" doc:"这一次要传到网易的文件数"`
	FilesDone          int             `json:"files_done" doc:"其中已经传好的（有回执、文件没换）"`
	Current            *SendProgress   `json:"current" doc:"正在传的文件和字节进度（只在传文件中、正传着时有）"`
	Writes             int             `json:"writes" doc:"往网易发过几次写作品的请求"`
	Result             string          `json:"result" enum:"ok,rejected,no_login,unknown,queued,not_sent,failed," doc:"最近一次写作品（或准备步骤）的结果：ok 成功、rejected 网易明确拒绝、no_login 网易说没登录（没处理）、unknown 不知道生效没有、queued 要排队确认（没生效）、not_sent 没发出去、failed 传文件 / 读详情这些准备步骤失败；还没有时空串"`
	ErrorCode          string          `json:"error_code" doc:"失败、结果不明、排队的代号：传文件 upload_rejected（文件服务器 4xx、上传地址不在白名单）、upload_failed（重传 3 次都没成——超时、断线、5xx、回执认不出、资源包回执的 md5 和传出去的对不上、资源包回执里没有 md5、别的文件的回执里没有 https 地址或 fsize 不是正数、图片回执的 picSize 和入库时的宽高不一样；回执没存上；详情插图、授权证明回执的地址不在白名单）、file_missing（暂存的文件不在了）、file_changed（文件和入库时不一样了）；准备写 receipts_missing、receipts_stale（最早的一份回执传了超过 2 小时：回执作废，没写，重新发送会重传）、base_read_failed、list_failed、list_incomplete（作品列表不完整，没写）、body_failed（拼不出正文，如授权证明的回执里没有地址）、master_read_failed（读主包的现状失败，没写，可原样再发）、master_shape_unknown（主包的 dlc_info / slave_list 形状没见过，没写）、dlc_roundtrip_unverified（更新、网易上这件此刻是副包 / 主包：带着主副包信息的更新写法没核实，没写）；写之前查账号名下未了结的新建 uncertain_create_unresolved（有认不出的新作品，没写，失败；uncertain_create_id 是哪一条）、uncertain_create_found（认出了那次建成的作品——资源包的 md5 或文件的地址和回执一样，这一份没写，结果不明：send.check 里是认出来的那件和那一条）；写之前再查（结果不明之后）new_items_found（作品列表里有第一次写之后新出现的作品，没写，见 check）、item_created（作品编号已落库，没写）、baseline_missing（没有写之前的作品列表，没写）；写作品 netease_rejected、netease_no_login、netease_unavailable（没发出去）、write_unknown、no_item_id（回了 ok 却没有作品编号）、interrupted（服务在写的时候停了）、need_check_apply（要排队确认、没带作品编号）；没有时空串"`
	Reason             string          `json:"reason" doc:"平台的说明（一句话）"`
	HTTPStatus         *int64          `json:"http_status" doc:"网易回复的 HTTP 状态码"`
	NeteaseStatus      string          `json:"netease_status" doc:"网易回复里 status 的原文（被拒时如 \"params error\"）"`
	NeteaseMsg         string          `json:"netease_msg" doc:"网易回复里 msg 的原文（照显示）"`
	NeteaseErrors      json.RawMessage `json:"netease_errors" doc:"网易回复里 errors 的原文（字段 →（子字段 / 下标 →）文案数组，照显示）；没有时 null"`
	QueueLength        *int64          `json:"queue_length" doc:"等确认排队时网易给的排队长度"`
	ItemID             string          `json:"item_id" doc:"网易上的作品编号：新建成功后是新作品的，更新是那件作品的"`
	ListingID          *int64          `json:"listing_id" doc:"新建成功后挂上的上架项"`
	ItemStatus         string          `json:"item_status" doc:"成功后读回来的网易状态（新建是 init）"`
	ItemVersion        string          `json:"item_version" doc:"成功后读回来的作品版本号"`
	Check              *SendCheck      `json:"check" doc:"结果不明时核对的结果；没核对过时 null"`
	Retry              *SendRetry      `json:"retry" doc:"结果不明、等确认排队时：此刻能不能再发、还要等多久、有效核对几次（按此刻的时间算）；别的状态 null"`
	FinishedAt         *int64          `json:"finished_at" doc:"传到网易的时刻"`
	Abandoned          bool            `json:"abandoned" doc:"结果不明 / 等确认排队之后由人放弃了（平台不再往网易写；之前那次写有没有生效不确定；提交的 state 是 cancelled）"`
	AbandonedAt        *int64          `json:"abandoned_at" doc:"放弃的时刻"`
	DLCNotSent         bool            `json:"dlc_not_sent" doc:"资料要求挂到主包下（新建设成了副包、更新改了主包 / 副包），这一版没随发送写出：建成后在作品操作里「挂到主包」（提交详情的 work.can.attach_master、work.suggested_master）"`
	ReceiptsOldestAt   *int64          `json:"receipts_oldest_at" doc:"这一次要用的文件里最早的一份回执是什么时候传的（有回执时）；null 是还没有"`
	ReceiptsValidUntil *int64          `json:"receipts_valid_until" doc:"回执在这之前确认（写作品）有效：receipts_oldest_at 加 2 小时；过了点确认 409 receipts_stale（回执作废、状态回到发送失败，重新发往网易会重传全部）"`
	UncertainCreateID  *int64          `json:"uncertain_create_id" doc:"新建写之前被账号名下哪一条未了结的新建挡住（error_code uncertain_create_found / uncertain_create_unresolved）；页面引到 GET /api/netease/accounts/{account_id}/uncertain-creates；别的为 null，重新发送时清空"`
}

// SendProgress 是正在传的文件。
type SendProgress struct {
	FileID int64  `json:"file_id"`
	Role   string `json:"role"`
	Slot   *int   `json:"slot"`
	Name   string `json:"name"`
	Size   int64  `json:"size"`
	Sent   int64  `json:"sent" doc:"已经发出去的字节"`
}

// SendCheck 是核对（只读网易）的结果。
type SendCheck struct {
	Kind      string `json:"kind" enum:"new,update"`
	CheckedAt int64  `json:"checked_at"`
	Outcome   string `json:"outcome" enum:"created,matched,found,none,applied,not_applied,partial" doc:"新建：created 作品编号已落库（found 里就是它，只能算成功）、matched 平台认出来 found 里有一件就是这次建成的（match same，只能算成功并选中它；uncertain_create 不为 null 时是账号名下那条未了结的新建建成的，见 uncertain_create）、found 有写之后新出现、认不出的作品（挡着再发）、none 没有（或者新出现的都是平台自己发过的）；更新：applied 版本涨了、发出去的值都在（只能算成功）、not_applied 版本没变、值都没生效、partial 介于两者之间或版本读不出（只能算成功）"`
	// ListIncomplete、ListProblem：新建核对时作品列表不完整（这一次不算有效核对，r10 复查 N1）。
	ListIncomplete bool        `json:"list_incomplete" doc:"新建：这次读到的作品列表不完整（不算有效核对，再发被挡 list_incomplete）"`
	ListProblem    string      `json:"list_problem" doc:"不完整的说明（如\"作品列表不完整：网易说有 N 件、读到 M 件\"）；完整时空串"`
	Found          []CheckItem `json:"found" doc:"新建：写之后新出现的全部作品（不在第一次写之前的作品列表里的、建立时刻晚于第一次写的；同名的排前面，最多 50 件）；编号已落库时只有那一件"`
	Diffs          []CheckDiff `json:"diffs" doc:"更新：发出去的键里，网易最新详情和发出去的不一样的（资料的写法）"`
	Compared       int         `json:"compared" doc:"更新：比过的键数（update_summary 详情里没有时不比）"`
	// VersionBefore、VersionNow：更新时写之前、核对时的 item_version（网易每成功更新一次加 0.1：变了多半是生效了）。
	VersionBefore string `json:"version_before"`
	VersionNow    string `json:"version_now"`
	CanMarkSent   bool   `json:"can_mark_sent" doc:"能算成功（新建要选 found 里的一件）"`
	CanRetry      bool   `json:"can_retry" doc:"此刻能再发一次（同 send.retry.allowed，按此刻的时间算）"`
	// UncertainCreate：r11 P2。
	UncertainCreate *UncertainRef `json:"uncertain_create" doc:"这份新建还没写过，写之前被账号名下那条未了结的新建挡住（error_code uncertain_create_found）：found 是那一条的基线之后新出现的作品（认过的）。只能算成功并选中认出来的那件（同时了结那一条），或者定成另一件作品（different_work，same_work 为真时不行）；别的为 null"`
}

// CheckItem 是核对时找到的一件作品。
type CheckItem struct {
	ItemID     string `json:"item_id"`
	Name       string `json:"name"`
	Status     string `json:"status"`
	CreateTime string `json:"create_time" doc:"作品列表里的建立时刻原文（如 2026-12-09T09:23:01.379000+00:00）；没给时空串"`
	SameName   bool   `json:"same_name" doc:"和这份提交的作品名一样（全角半角、首尾和连续空白、大小写、HTML 实体规整过之后比）"`
	AfterWrite bool   `json:"after_write" doc:"建立时刻晚于第一次写作品的请求发出（读不出建立时刻时为假）"`
	Recorded   bool   `json:"recorded" doc:"网易回过的、已经落库的作品编号"`
	// Match、MatchReason：平台自己认的结果（读这件的详情，拿资源包的 md5、文件的地址和这份提交的回执比）。
	Match       string `json:"match" enum:"same,different,unknown," doc:"same 平台认出来的（不许再发、只能算成功并选中它或放弃；凭什么认出来的见 match_by）；different 不是（不挡再发）——这一版只出现在平台自己发过的作品上（\"比了都不同就不是它\"的两个前提没在真机核实，不下这个结论）；unknown 读不到、没有可比的、比了都不同（挡着）；落库的编号为空串"`
	MatchReason string `json:"match_reason" doc:"比了什么、为什么"`
	// MatchBy：b117。
	MatchBy string `json:"match_by" enum:"url,md5," doc:"match 是 same 时凭什么认出来的：url 有一个文件的地址和回执一样（两样都中也是 url）——认出了那次建成的作品；md5 只有资源包的 md5 一样——可能是那次建成的，也可能是有人用同一个资源包另建的，算成功并选中它要带 confirmed_platform_created: true。同一次里有 url 的时只能选 url 那件（md5 的不能选）；没有 url、md5 的有几件时要用 item_id 指明（不给 400 item_id_required）。不是 same 时空串"`
}

// CheckDiff 是核对时不一样的一个键。
type CheckDiff struct {
	Key  string          `json:"key"`
	Sent json.RawMessage `json:"sent" doc:"发出去的值"`
	Now  json.RawMessage `json:"now" doc:"网易最新详情里的值（资料的写法；没有时 null）"`
}

func strPtr(n sql.NullString) *string {
	if !n.Valid {
		return nil
	}
	s := n.String
	return &s
}

func nullText(n sql.NullString) string {
	if !n.Valid {
		return ""
	}
	return n.String
}

// sendView 是给人看的发送状态。
func (s *Store) sendView(sub *Submission, files []File, r *sendRow, receipts map[int64]storedReceipt) *SendView {
	if r == nil {
		return nil
	}
	v := &SendView{Phase: nullText(r.phase), PauseBeforeCommit: r.pause, StartedBy: ptr(r.startedBy), StartedByDeleted: !r.startedBy.Valid,
		StartedByName: strPtr(r.startedByName), UncertainCreateID: ptr(r.uncertainCreateID),
		StartedAt: r.startedAt,
		UpdatedAt: r.updatedAt, Writes: r.writes, Result: nullText(r.result), ErrorCode: nullText(r.errorCode), Reason: nullText(r.reason),
		HTTPStatus: ptr(r.httpStatus), NeteaseStatus: nullText(r.neteaseStatus), NeteaseMsg: nullText(r.neteaseMsg),
		QueueLength: ptr(r.queueLength), ItemID: nullText(r.itemID), ListingID: ptr(r.listingID), ItemStatus: nullText(r.itemStatus),
		ItemVersion: nullText(r.itemVersion), FinishedAt: ptr(r.finishedAt), NeteaseErrors: json.RawMessage("null"),
		Abandoned: r.abandonedAt.Valid, AbandonedAt: ptr(r.abandonedAt)}
	if sub.State != StateSending {
		v.Phase = ""
	}
	if e := nullText(r.neteaseErrors); e != "" && json.Valid([]byte(e)) {
		v.NeteaseErrors = json.RawMessage(e)
	}
	if v.ItemID == "" && sub.Kind == KindUpdate && sub.ItemID != "" && r.writes > 0 {
		v.ItemID = sub.ItemID
	}
	need := sendFiles(sub, files)
	v.FilesTotal = len(need)
	for _, f := range need {
		if rc, ok := receipts[f.ID]; ok && rc.SHA256 == f.SHA256 {
			v.FilesDone++
		}
	}
	if oldest, ok := oldestReceipt(need, receipts); ok {
		until := oldest + int64(ReceiptMaxAge/time.Second)
		v.ReceiptsOldestAt, v.ReceiptsValidUntil = &oldest, &until
	}
	if sub.State == StateUnknown || sub.State == StateConfirmQueue {
		v.Retry = retryGate(sub, r, s.now())
	}
	if c := nullText(r.checkResult); c != "" {
		var chk SendCheck
		if json.Unmarshal([]byte(c), &chk) == nil {
			v.Check = &chk
			chk.CanRetry = v.Retry != nil && v.Retry.Allowed
		}
	}
	if sub.State == StateSending && v.Phase == PhaseUploading {
		v.Current = s.progressOf(sub.ID)
	}
	return v
}

// sendCan 填上发送相关的 can（要 works.operate）。retry 是此刻能不能再发（结果不明、等确认排队时；别的为 nil）。
func sendCan(a Actor, sub *Submission, r *sendRow, retry *SendRetry, c *Can) {
	if !a.Operate {
		return
	}
	phase := ""
	if r != nil {
		phase = nullText(r.phase)
	}
	switch sub.State {
	case StateApproved, StateFailed:
		c.Send = sub.Platform == "pe"
	case StateSending:
		c.SendCommit = phase == PhaseAwaitingCommit
		c.SendCancel = phase == PhaseUploading || phase == PhaseAwaitingCommit
	case StateConfirmQueue, StateUnknown:
		// 等确认排队：这一版不提供"确认排队后再发"（send_confirm_queue 恒为假），也不能取消（r10 复查 N3：取消之后重新发送会
		// 绕开再发的门槛），同结果不明：核对、定结论（算成功、满足条件后再发、放弃）。
		c.SendCheck = true
		c.SendResolve = r != nil && r.checkResult.Valid
		c.SendRetry = c.SendResolve && retry != nil && retry.Allowed
		if c.SendResolve && foundBeforeWrite(r) {
			var chk SendCheck
			_ = json.Unmarshal([]byte(r.checkResult.String), &chk)
			c.SendDifferentWork = chk.UncertainCreate != nil && !chk.UncertainCreate.SameWork && chk.UncertainCreate.Resolution == "" &&
				slices.ContainsFunc(chk.Found, func(it CheckItem) bool { return it.Match == MatchSame })
		}
	}
	c.SendPreview = sub.State == StateApproved || sub.State == StateFailed || sub.State == StateSending || sub.State == StateConfirmQueue ||
		sub.State == StateUnknown || sub.State == StateSent
}

// withSends 给一批视图补上发送状态和发送相关的 can。
func (s *Store) withSends(ctx context.Context, q db.Querier, views []*View, a Actor) error {
	ids := make([]int64, 0, len(views))
	for _, v := range views {
		if afterApproval(v.State) || v.State == StateDraft || v.State == StateCancelled {
			ids = append(ids, v.ID)
		}
	}
	rows, err := loadSends(ctx, q, ids...)
	if err != nil {
		return err
	}
	receipts, err := loadReceipts(ctx, q, ids...)
	if err != nil {
		return err
	}
	for _, v := range views {
		r := rows[v.ID]
		v.Send = s.sendView(&v.Submission, v.Files, r, receipts[v.ID])
		// 新建传到网易、挂上了上架项：提交的 component_id 是那个组件（提交本身不记上架项，见 submissions 的约束）。
		if r != nil && v.Kind == KindNew && v.ComponentID == nil && r.listingComponent.Valid {
			v.ComponentID = ptr(r.listingComponent)
		}
		var retry *SendRetry
		if v.Send != nil {
			retry = v.Send.Retry
			if _, ok := v.Form[FieldDLCType]; ok {
				v.Send.DLCNotSent = dlcRequested(&v.Submission, s.snapshotForm(ctx, v.ID))
			}
		}
		sendCan(a, &v.Submission, r, retry, &v.Can)
	}
	return nil
}

// afterApproval：批准之后的状态（发送相关的）。
func afterApproval(state string) bool {
	switch state {
	case StateApproved, StateSending, StateSent, StateConfirmQueue, StateUnknown, StateFailed:
		return true
	}
	return false
}

// ───────────────────────── 发送前检查 ─────────────────────────

// sendCheck 是发送前检查的结论：挡住的（blockers，不能发）和提示（warnings，照样能发）。
type sendCheck struct {
	blockers       []string
	details        map[string]string
	warnings       []string
	warningDetails map[string]string
}

func (c *sendCheck) block(code, text string) {
	c.blockers = append(c.blockers, code)
	c.details[code] = text
}

// drop 去掉一条（人带确认字段放行的）。
func (c *sendCheck) drop(code string) {
	c.blockers = slices.DeleteFunc(c.blockers, func(b string) bool { return b == code })
	delete(c.details, code)
}

func (c *sendCheck) warn(code, text string) {
	c.warnings = append(c.warnings, code)
	c.warningDetails[code] = text
}

// sendBlockers 是发送前检查：
//   - not_supported：不是手机版 add-ons（这一版只发它）；
//   - sync_pc_unverified：开着同步生成电脑版、这次要新开或改电脑版资料 / 图（写法没有实证）——网易上已同步、这次没改电脑版的
//     更新可以发（sync_item_info 原样带回）；
//   - is_original：新建作品资料里没写是否原创；
//   - slots_unready：有宣传图、但这个账号的图位配置还没读到（channel 要带配置里的版本号）；
//   - account_inactive：网易账号停用了；sender_unavailable：服务没接上网易（不该出现）；
//   - tags：模组标签超过上限（表单配置的 item_tag_limit，读不到按 3；更新只看这次改了的）；
//   - dlc_roundtrip_unverified：更新、网易上这件是副包 / 主包（开关关着时，r11 P4）；
//   - item_created：新建、作品编号已经落库（网易上已经建成了）；uncertain_write_recent：上次写作品的结果不明（或要排队确认），
//     离那次写还不够 RetryWaitNew（更新 RetryWaitUpdate）——这两条只在已批准、失败的时候查（取消了等确认排队之后重新发送
//     也受它管；够了时间之后真的写之前还会再查作品列表，见 send_guard.go）。
//
// 提示：new_discount_not_sent（新建带了折扣：新建的正文不带折扣，建成之后再用更新加）。
func (s *Store) sendBlockers(ctx context.Context, sub *Submission, files []File) (*sendCheck, error) {
	c := &sendCheck{details: map[string]string{}, warningDetails: map[string]string{}}
	if sub.State == StateApproved || sub.State == StateFailed {
		r, err := loadSend(ctx, s.DB, sub.ID)
		if err != nil {
			return nil, err
		}
		if r != nil && sub.Kind == KindNew && r.itemID.Valid {
			c.block("item_created", "网易上已经建成了这件作品（编号已落库）：不能再新建")
		}
		if r != nil && r.uncertainAt.Valid {
			if wait := r.uncertainAt.Int64 + int64(retryWait(sub.Kind)/time.Second) - s.now(); wait > 0 {
				c.block("uncertain_write_recent", fmt.Sprintf("上次写作品的结果不明：离那次写不到 %d 分钟，%d 分钟后再发",
					int(retryWait(sub.Kind)/time.Minute), (wait+59)/60))
			}
		}
	}
	if s.Sender == nil {
		c.block("sender_unavailable", "服务没有接上网易")
	}
	if !supported(sub) {
		c.block("not_supported", "这一版只发手机版 add-ons 的提交")
	}
	var active bool
	if err := s.DB.QueryRowContext(ctx, `SELECT is_active FROM netease_accounts WHERE id = ?`, sub.AccountID).Scan(&active); err != nil {
		return nil, err
	}
	if !active {
		c.block("account_inactive", "网易账号已停用")
	}
	if supported(sub) {
		changed, err := s.pcChanged(ctx, sub, files)
		if err != nil {
			return nil, err
		}
		if changed {
			c.block("sync_pc_unverified", "同步生成电脑版（新开、改电脑版资料或图）的写法还没在真机上核实，这一版不发")
		}
	}
	if _, ok := original(sub.Form); sub.Kind == KindNew && !ok {
		c.block("is_original", "资料里没写是否原创")
	}
	need := sendFiles(sub, files)
	if slices.ContainsFunc(need, func(f sendFile) bool { return f.Role == RoleImage }) {
		set, err := s.slotSource().Slots(ctx, sub.AccountID, sub.Platform)
		if err != nil {
			return nil, err
		}
		if set.Status != SlotsReady {
			c.block("slots_unready", "这个账号的图位配置还没读到（宣传图要带配置里的版本号）")
		}
	}
	if list, ok := sub.Form.discounts(); sub.Kind == KindNew && ok && len(list) > 0 {
		c.warn("new_discount_not_sent", "新建作品的正文不带折扣：建成之后再提交一次更新把折扣加上")
	}
	snap := s.snapshotForm(ctx, sub.ID)
	// 模组标签超过上限（已批准的旧提交也挡：网易收下多的不报错、只留其中几个）。更新只看这次改了的。
	if tags, ok := sub.Form.tags(); ok && supported(sub) && (sub.Kind == KindNew || !sameValue(sub.Form[FieldTags], snap[FieldTags])) {
		o, err := s.optionSource().FormOptions(ctx, sub.AccountID)
		if err != nil {
			return nil, err
		}
		if lim := tagLimitOf(o); len(tags) > lim {
			c.block("tags", fmt.Sprintf("模组标签最多 %d 个（现在 %d 个）：网易收下多的不报错、只留其中几个", lim, len(tags)))
		}
	}
	if dlcRequested(sub, snap) {
		if sub.Kind == KindNew {
			c.warn("dlc_not_sent", "主包 / 副包不随新建写出：建成后在作品操作里「挂到主包」")
		} else {
			c.warn("dlc_not_sent", "主包 / 副包的改动不随更新写出：在作品操作里「挂到主包」")
		}
	}
	// 同一个资源包已经由同账号另一份提交建成了作品（r13 N1）：按入库时的 SHA-256 比（还没传也比得了）；带确认字段才放行。
	if other, item, err := samePackageCreated(ctx, s.DB, sub, false); err != nil {
		return nil, err
	} else if other != 0 {
		c.block("package_already_created", samePackageText(other, item))
	}
	// 开关关着时，网易上已经是副包 / 主包的作品先不让更新（r11 P4）：整份往返会把 dlc_info（含主包名下的全部名单）原样发回，
	// 这个写法没在真机核实。按审批时的现状快照判断；真的写之前按读到的最新详情再判断一次（commitSend）。
	if t := snap.str(FieldDLCType); sub.Kind == KindUpdate && !dlcWriteVerified && (t == DLCSlave || t == DLCMaster) {
		c.block("dlc_roundtrip_unverified", dlcRoundtripText)
	}
	return c, nil
}

// dlcRoundtripText 是 dlc_roundtrip_unverified 的说明。
const dlcRoundtripText = "这件作品在网易上是副包 / 主包：带着主副包信息的更新写法还没在真机核实"

// pcChanged：这一次要新开同步生成电脑版，或者改了电脑版的资料、传了电脑版的图（这一版不发）。
func (s *Store) pcChanged(ctx context.Context, sub *Submission, files []File) (bool, error) {
	if slices.ContainsFunc(files, func(f File) bool { return f.Role == RolePCImage && f.Live() }) {
		return true, nil
	}
	f := sub.Form
	if sub.Kind == KindNew {
		return syncOn(f), nil
	}
	states, err := baseStates(ctx, s.DB, []int64{sub.ID})
	if err != nil {
		return false, err
	}
	st := states[sub.ID]
	synced := st.pcSynced()
	_, explicit := f[FieldSyncPC]
	if !synced {
		return syncOn(f), nil
	}
	if explicit && !syncOn(f) {
		return true, nil // 要关掉（提交审批时就挡了，兜底）
	}
	for _, k := range pcFields {
		v, ok := f[k]
		switch {
		case !ok:
		case k == FieldPCInfo:
			if !st.basisPCInfo.Valid || f.str(k) != st.basisPCInfo.String {
				return true, nil
			}
		case !sameValue(v, st.basis[k]):
			return true, nil
		}
	}
	return false, nil
}

func (c *sendCheck) err() error {
	if len(c.blockers) == 0 {
		return nil
	}
	parts := make([]string, 0, len(c.blockers))
	for _, b := range c.blockers {
		parts = append(parts, c.details[b])
	}
	return &SendBlockedError{Codes: c.blockers, app: apperr.New(http.StatusConflict, "send_blocked", "不能发："+strings.Join(parts, "；"))}
}

// SendBlockedError 是发送前检查没过（409 send_blocked），Codes 是挡住的代号。
type SendBlockedError struct {
	Codes []string
	app   *apperr.Error
}

func (e *SendBlockedError) Error() string { return e.app.Message }
func (e *SendBlockedError) Unwrap() error { return e.app }

// ErrorReasons 是挡住的代号（HTTP 层放进错误体的 reasons）。
func (e *SendBlockedError) ErrorReasons() []string { return e.Codes }

// ───────────────────────── 预览 ─────────────────────────

// SendPreview 是"将要做什么"：不发任何请求。
type SendPreview struct {
	Kind               string            `json:"kind" enum:"new,update"`
	State              string            `json:"state"`
	Phase              string            `json:"phase"`
	Blockers           []string          `json:"blockers" doc:"发送前检查挡住的（见 POST …/send 的说明）；不为空时不能发"`
	BlockerDetails     map[string]string `json:"blocker_details"`
	Warnings           []string          `json:"warnings" doc:"提示（照样能发）：new_discount_not_sent"`
	WarningDetails     map[string]string `json:"warning_details"`
	Files              []PreviewFile     `json:"files" doc:"要传到网易的文件，按正文里的先后"`
	Method             string            `json:"method"`
	Path               string            `json:"path" doc:"写作品的接口：items/categories/pe/upload（新建）或 items/categories/pe/{作品编号}/update"`
	Body               json.RawMessage   `json:"body" doc:"写作品的正文：回执的位置是占位的文字（传了的写「已传」），别的值照实；拼不出时 null（见 body_error）"`
	BodyError          string            `json:"body_error,omitempty" doc:"拼不出正文的原因"`
	BaseFrom           string            `json:"base_from" enum:"none,snapshot,latest" doc:"更新：正文是在哪份详情上合并的：latest 发送时读到的最新详情；snapshot 审批时的现状快照（还没开始发送；真的发之前会重读最新的）；新建为 none"`
	RemovedKeys        []string          `json:"removed_keys" doc:"更新：从详情里去掉的键（只读的、dlc_info、为空的 pri_effect_type / sub_effect_type）"`
	ChangedKeys        []string          `json:"changed_keys" doc:"更新：改了的键（资料里相对于快照改过的、换了的文件）"`
	Drifted            []DriftKey        `json:"drifted" doc:"更新：审批之后网易那边又变了的键（overwritten 为真的会被这次盖掉）"`
	Unverified         []Unverified      `json:"unverified" doc:"正文里没有实证的写法：怎么拼的、依据、真机上怎么看对不对"`
	ReceiptsOldestAt   *int64            `json:"receipts_oldest_at" doc:"同 send.receipts_oldest_at"`
	ReceiptsValidUntil *int64            `json:"receipts_valid_until" doc:"同 send.receipts_valid_until：回执在这之前确认有效"`
	SentBody           json.RawMessage   `json:"sent_body" doc:"最近一次真的发出去的写作品的正文（回执的签名打了码，键按字典序）；没写过时 null。确认之后会重读最新详情再拼，可能和 body 不同"`
}

// PreviewFile 是要传的一个文件。
type PreviewFile struct {
	FileID     int64   `json:"file_id"`
	Role       string  `json:"role"`
	Slot       *int    `json:"slot"`
	Name       string  `json:"name"`
	Size       int64   `json:"size"`
	FileType   string  `json:"file_type" doc:"要凭证时的 file_type"`
	Secure     bool    `json:"secure" doc:"true 传到私有主机 pfp.ps.netease.com，false 公开主机 fp.ps.netease.com"`
	Host       string  `json:"host"`
	Uploaded   bool    `json:"uploaded" doc:"已经传过（有回执、文件没换），不再传"`
	UploadedAt *int64  `json:"uploaded_at"`
	URL        *string `json:"url" doc:"回执里的地址（传过的）"`
}

// Preview 是发送预览（要 works.operate；已批准之后的各状态）。不发任何请求：更新的正文合在发送时读到的最新详情上，还没开始发送
// 时合在审批时的现状快照上（base_from 说是哪份）。
func (s *Store) Preview(ctx context.Context, a Actor, id int64) (*SendPreview, error) {
	if !a.Operate {
		return nil, apperr.Forbidden()
	}
	sub, err := load(ctx, s.DB, id)
	if err != nil {
		return nil, err
	}
	if !a.sees(sub.CreatedBy) {
		return nil, errNotFound()
	}
	if !afterApproval(sub.State) {
		return nil, errBadState(sub.State)
	}
	files, err := filesOf(ctx, s.DB, id)
	if err != nil {
		return nil, err
	}
	r, err := loadSend(ctx, s.DB, id)
	if err != nil {
		return nil, err
	}
	rec, err := loadReceipts(ctx, s.DB, id)
	if err != nil {
		return nil, err
	}
	chk, err := s.sendBlockers(ctx, sub, files[id])
	if err != nil {
		return nil, err
	}
	p := &SendPreview{Kind: sub.Kind, State: sub.State, Blockers: chk.blockers, BlockerDetails: chk.details, Warnings: chk.warnings,
		WarningDetails: chk.warningDetails, Files: []PreviewFile{}, Method: http.MethodPost, BaseFrom: "none", RemovedKeys: []string{},
		ChangedKeys: []string{}, Drifted: []DriftKey{}, Unverified: []Unverified{}, SentBody: json.RawMessage("null")}
	if r != nil && r.writes > 0 && r.request.Valid {
		p.SentBody = maskSentBody(r.request.String)
	}
	if p.Blockers == nil {
		p.Blockers = []string{}
	}
	if p.Warnings == nil {
		p.Warnings = []string{}
	}
	if r != nil && sub.State == StateSending {
		p.Phase = nullText(r.phase)
	}
	need := sendFiles(sub, files[id])
	if oldest, ok := oldestReceipt(need, rec[id]); ok {
		until := oldest + int64(ReceiptMaxAge/time.Second)
		p.ReceiptsOldestAt, p.ReceiptsValidUntil = &oldest, &until
	}
	for _, f := range need {
		pf := PreviewFile{FileID: f.ID, Role: f.Role, Slot: f.Slot, Name: f.Name, Size: f.Size, FileType: f.FileType, Secure: f.Secure,
			Host: netease.FileHosts[0]}
		if f.Secure {
			pf.Host = netease.FileHosts[1]
		}
		if rc, ok := rec[id][f.ID]; ok && rc.SHA256 == f.SHA256 {
			pf.Uploaded, pf.UploadedAt = true, &rc.UploadedAt
			if rc.URL != "" {
				u := rc.URL
				pf.URL = &u
			}
		}
		p.Files = append(p.Files, pf)
	}
	in, err := s.bodyInput(ctx, sub, need, rec[id], true, r != nil && r.checkApply)
	if err != nil {
		return nil, err
	}
	if sub.Kind == KindUpdate {
		p.BaseFrom = "snapshot"
		if r != nil && r.baseDetail.Valid {
			in.base, p.BaseFrom = json.RawMessage(r.baseDetail.String), "latest"
		} else if in.base == nil {
			p.BaseFrom = "none"
		}
	}
	out, err := s.buildBody(in)
	if err != nil {
		p.BodyError, p.Body = err.Error(), json.RawMessage("null")
		p.Path = netease.WriteItemPath(sub.ItemID)
		if sub.Kind == KindNew {
			p.Path = netease.WriteItemPath("")
		}
		return p, nil
	}
	p.Body, p.Path, p.Unverified = out.Body, out.Path, out.Unverified
	if out.Removed != nil {
		p.RemovedKeys = out.Removed
	}
	if out.Changed != nil {
		p.ChangedKeys = out.Changed
	}
	if out.Drifted != nil {
		p.Drifted = out.Drifted
	}
	return p, nil
}

// bodyInput 准备拼正文要的：图位的版本号、默认标签表、更新时审批时的现状快照（base 先给快照的原文，调用方换成最新详情）。
func (s *Store) bodyInput(ctx context.Context, sub *Submission, files []sendFile, receipts map[int64]storedReceipt, preview, checkApply bool) (*bodyInput, error) {
	in := &bodyInput{sub: sub, files: files, receipts: receipts, preview: preview, checkApply: checkApply, slots: map[int]Slot{},
		works: map[string]string{}}
	prereqs, masters, err := workCandidates(ctx, s.DB, sub.AccountID)
	if err != nil {
		return nil, err
	}
	for _, o := range append(prereqs, masters...) {
		in.works[o.ItemID] = o.Name
	}
	var masterDetail sql.NullString
	err = s.DB.QueryRowContext(ctx, `SELECT dlc_master_detail FROM submission_sends WHERE submission_id = ?`, sub.ID).Scan(&masterDetail)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	if masterDetail.Valid {
		var m dlcMasterInfo
		if json.Unmarshal([]byte(masterDetail.String), &m) == nil && m.ItemID == sub.Form.str(FieldDLCMaster) {
			in.master = &m
		}
	}
	set, err := s.slotSource().Slots(ctx, sub.AccountID, sub.Platform)
	if err != nil {
		return nil, err
	}
	for _, sl := range set.Slots {
		in.slots[sl.ID] = sl
	}
	o, err := s.optionSource().FormOptions(ctx, sub.AccountID)
	if err != nil {
		return nil, err
	}
	if o.Status == SlotsReady {
		in.tagTable = map[string]bool{}
		for _, t := range o.Tags {
			in.tagTable[t] = true
		}
	}
	if sub.Kind == KindUpdate {
		var raw, form, extra, prefilled sql.NullString
		err := s.DB.QueryRowContext(ctx, `SELECT raw, form, extra, prefilled FROM submission_bases WHERE submission_id = ?`, sub.ID).Scan(&raw,
			&form, &extra, &prefilled)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
		var ex baseExtra
		if extra.Valid && json.Unmarshal([]byte(extra.String), &ex) == nil {
			// 现状里提到的作品的名字（候选里没有的才用：候选是平台此刻读到的作品列表）。
			named := ex.Prerequisites
			if ex.DLC != nil {
				named = append(append(named, ex.DLC.Slaves...), ptrWorks(ex.DLC.Master)...)
			}
			for _, w := range named {
				if _, ok := in.works[w.ItemID]; !ok {
					in.works[w.ItemID] = w.ItemName
				}
			}
		}
		if raw.Valid && json.Valid([]byte(raw.String)) {
			in.base = json.RawMessage(raw.String)
		}
		in.snapshot = Form{}
		if form.Valid {
			if f, err := parseForm(form.String); err == nil {
				in.snapshot = f
			}
		}
		in.snapshot = basisForm(in.snapshot, prefilled) // 比"改了哪些键"用依据（base.go，r10 M3）
	}
	return in, nil
}

// buildBody 拼正文（新建或更新）。
func (s *Store) buildBody(in *bodyInput) (*bodyOut, error) {
	if in.sub.Kind == KindNew {
		return buildNewBody(in)
	}
	if in.base == nil {
		return nil, errors.New("还没有网易上的详情（更新要在最新详情上合并）")
	}
	return buildUpdateBody(in)
}

// ───────────────────────── 动作 ─────────────────────────

// 发送的动作（CheckSendAction 的 action）。
const (
	SendActionSend         = "send"
	SendActionCommit       = "commit"
	SendActionCancel       = "cancel"
	SendActionCheck        = "check"
	SendActionResolve      = "resolve"
	SendActionConfirmQueue = "confirm_queue"
)

// sendPrecheck 是不用身份确认就能判定的：没有 works.operate 403、看不到 / 不存在 404、revision 对不上 409 revision_conflict、
// 状态不对 409 bad_state。
func (s *Store) sendPrecheck(ctx context.Context, q db.Querier, a Actor, id, revision int64, action string) (*Submission, *sendRow, error) {
	if !a.Operate {
		return nil, nil, apperr.Forbidden()
	}
	sub, err := load(ctx, q, id)
	if err != nil {
		return nil, nil, err
	}
	if !a.sees(sub.CreatedBy) {
		return nil, nil, errNotFound()
	}
	if revision != sub.Revision {
		return nil, nil, errRevision()
	}
	r, err := loadSend(ctx, q, id)
	if err != nil {
		return nil, nil, err
	}
	phase := ""
	if r != nil {
		phase = nullText(r.phase)
	}
	ok := false
	switch action {
	case SendActionSend:
		ok = sub.State == StateApproved || sub.State == StateFailed
	case SendActionCommit:
		ok = sub.State == StateSending && phase == PhaseAwaitingCommit
	case SendActionCancel:
		ok = sub.State == StateSending && (phase == PhaseUploading || phase == PhaseAwaitingCommit)
	case SendActionCheck:
		ok = sub.State == StateUnknown || sub.State == StateConfirmQueue
	case SendActionResolve:
		ok = sub.State == StateUnknown || sub.State == StateConfirmQueue
		if ok && (r == nil || !r.checkResult.Valid) {
			return nil, nil, apperr.New(http.StatusConflict, "check_required", "先核对（POST …/send/check）再定结论")
		}
	case SendActionConfirmQueue:
		if sub.State == StateConfirmQueue {
			return nil, nil, errQueueUnverified()
		}
	}
	if !ok {
		if sub.State == StateSending && phase != "" {
			return nil, nil, apperr.New(http.StatusConflict, "bad_state", "提交现在是「"+StateLabel(sub.State)+"」（"+phaseLabel(phase)+"），不能这样操作")
		}
		return nil, nil, errBadState(sub.State)
	}
	return sub, r, nil
}

func phaseLabel(phase string) string {
	switch phase {
	case PhaseUploading:
		return "传文件中"
	case PhaseAwaitingCommit:
		return "待确认"
	case PhaseCommitting, PhaseWriting:
		return "写作品中"
	}
	return phase
}

// errQueueUnverified：确认排队后再发这一版不提供（r10 M1）。
func errQueueUnverified() error {
	return apperr.New(http.StatusConflict, "queue_confirm_unverified",
		"「确认排队后再发」的语义没有在真机上核实，这一版不提供：先核对，再定结论（算成功或再发），或者取消")
}

// CheckSendAction 是要身份确认的发送动作（发送、确认写作品、核对后定结论、确认排队）之前不用确认身份就能判定的拒绝；发送另外
// 先做发送前检查（409 send_blocked）。都没有时返回 nil，接口层再做身份确认、调对应的方法（它们照样再查一遍）。定结论用
// CheckResolve（要看 decision）。
func (s *Store) CheckSendAction(ctx context.Context, a Actor, id, revision int64, action string) error {
	sub, _, err := s.sendPrecheck(ctx, s.DB, a, id, revision, action)
	if err != nil {
		return err
	}
	if action == SendActionCommit {
		return s.receiptsFresh(ctx, sub, PhaseAwaitingCommit)
	}
	if action != SendActionSend {
		return nil
	}
	files, err := filesOf(ctx, s.DB, id)
	if err != nil {
		return err
	}
	chk, err := s.sendBlockers(ctx, sub, files[id])
	if err != nil {
		return err
	}
	return chk.err()
}

// errSendBusy：这个网易账号已经有一份提交在发。
func errSendBusy(other int64) error {
	return apperr.New(http.StatusConflict, "send_busy", fmt.Sprintf("这个网易账号正在发提交 %d：一个账号同一时间只发一份", other))
}

// sendTransition 在一个事务里把提交从 action 允许的状态改到 to（revision 加 1），set 是 submission_sends 要改的（"phase = ?, …"），
// 记审计 action。
func (s *Store) sendTransition(ctx context.Context, a Actor, id, revision int64, action, to string, phase any, set string, args []any,
	audit string, detail map[string]any, before func(tx *sql.Tx, sub *Submission) error) error {
	return db.Tx(ctx, s.DB, func(tx *sql.Tx) error {
		sub, _, err := s.sendPrecheck(ctx, tx, a, id, revision, action)
		if err != nil {
			return err
		}
		if before != nil {
			if err := before(tx, sub); err != nil {
				return err
			}
		}
		now := s.now()
		res, err := tx.ExecContext(ctx, `UPDATE submissions SET state = ?, revision = revision + 1, updated_at = ? WHERE id = ? AND revision = ?`,
			to, now, id, revision)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n != 1 {
			return errRevision()
		}
		q := `UPDATE submission_sends SET phase = ?, updated_at = ?`
		qargs := []any{phase, now}
		if set != "" {
			q += ", " + set
			qargs = append(qargs, args...)
		}
		if _, err := tx.ExecContext(ctx, q+` WHERE submission_id = ?`, append(qargs, id)...); err != nil {
			return err
		}
		if detail == nil {
			detail = map[string]any{}
		}
		detail["from"], detail["to"], detail["revision"] = sub.State, to, revision+1
		return s.audit(ctx, tx, audit, id, detail)
	})
}

// Send 发往网易（approved / failed → sending）：pause 为真时传完文件停在待确认。发送前检查没过 409 send_blocked；文件丢了、
// 变了 409 file_missing / file_changed；这个网易账号已经有一份在发、有作品操作在排着或在发 409 send_busy。身份确认由接口层在调用之前做。之后在后台传
// 文件（RunSends），这里不等网易。
func (s *Store) Send(ctx context.Context, a Actor, id, revision int64, pause bool) (*View, error) {
	return s.SendWith(ctx, a, id, revision, SendOptions{Pause: pause})
}

// SendOptions 是发往网易的请求。
type SendOptions struct {
	Pause bool // 传完文件停下等确认
	// ConfirmedSamePackage：放行"这个资源包已经由同账号另一份提交建成了作品"（package_already_created，r13 N1），审计记下。
	ConfirmedSamePackage bool
}

// CheckSend 是发往网易之前不用确认身份就能判定的拒绝（同 CheckSendAction 的 send，另认 ConfirmedSamePackage）。
func (s *Store) CheckSend(ctx context.Context, a Actor, id, revision int64, o SendOptions) error {
	sub, _, err := s.sendPrecheck(ctx, s.DB, a, id, revision, SendActionSend)
	if err != nil {
		return err
	}
	files, err := filesOf(ctx, s.DB, id)
	if err != nil {
		return err
	}
	chk, err := s.sendBlockers(ctx, sub, files[id])
	if err != nil {
		return err
	}
	if o.ConfirmedSamePackage {
		chk.drop("package_already_created")
	}
	return chk.err()
}

// SendWith 同 Send，另带确认字段。
func (s *Store) SendWith(ctx context.Context, a Actor, id, revision int64, o SendOptions) (*View, error) {
	pause := o.Pause
	sub, _, err := s.sendPrecheck(ctx, s.DB, a, id, revision, SendActionSend)
	if err != nil {
		return nil, err
	}
	files, err := filesOf(ctx, s.DB, id)
	if err != nil {
		return nil, err
	}
	chk, err := s.sendBlockers(ctx, sub, files[id])
	if err != nil {
		return nil, err
	}
	samePackage := slices.Contains(chk.blockers, "package_already_created")
	if o.ConfirmedSamePackage {
		chk.drop("package_already_created")
	}
	if err := chk.err(); err != nil {
		return nil, err
	}
	need := sendFiles(sub, files[id])
	plain := make([]File, len(need))
	for i, f := range need {
		plain[i] = f.File
	}
	if err := s.verifyFiles(ctx, plain); err != nil {
		return nil, err
	}
	err = db.Tx(ctx, s.DB, func(tx *sql.Tx) error {
		cur, _, err := s.sendPrecheck(ctx, tx, a, id, revision, SendActionSend)
		if err != nil {
			return err
		}
		var other int64
		err = tx.QueryRowContext(ctx, `SELECT id FROM submissions WHERE account_id = ? AND state = 'sending' AND id <> ? LIMIT 1`,
			cur.AccountID, id).Scan(&other)
		switch {
		case err == nil:
			return errSendBusy(other)
		case !errors.Is(err, sql.ErrNoRows):
			return err
		}
		// 作品操作（2.5，internal/works）在排着、在发：同一个账号同一时间只写一样。
		err = tx.QueryRowContext(ctx, `SELECT id FROM work_operations WHERE account_id = ? AND state IN ('pending', 'writing') LIMIT 1`,
			cur.AccountID).Scan(&other)
		switch {
		case err == nil:
			return apperr.New(http.StatusConflict, "send_busy", fmt.Sprintf("这个网易账号正在做作品操作 %d：一个账号同一时间只写一样", other))
		case !errors.Is(err, sql.ErrNoRows):
			return err
		}
		now := s.now()
		// 太旧的回执（超过 ReceiptMaxAge）不再沿用：作废，这次重传（r12：网易还认不认没验过）。
		if _, err := tx.ExecContext(ctx, `DELETE FROM submission_receipts WHERE submission_id = ? AND uploaded_at < ?`, id,
			now-int64(ReceiptMaxAge/time.Second)); err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, `UPDATE submissions SET state = 'sending', revision = revision + 1, updated_at = ? WHERE id = ? AND revision = ?`,
			now, id, revision)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n != 1 {
			return errRevision()
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO submission_sends (submission_id, phase, pause_before_commit, started_by, started_at, updated_at,
			same_package_ok) VALUES (?, 'uploading', ?, ?, ?, ?, ?)
			ON CONFLICT (submission_id) DO UPDATE SET phase = 'uploading', pause_before_commit = excluded.pause_before_commit,
				started_by = excluded.started_by, started_at = excluded.started_at, updated_at = excluded.updated_at, check_apply = 0,
				base_detail = NULL, result = NULL, http_status = NULL, netease_status = NULL, netease_msg = NULL,
				netease_errors = NULL, reply = NULL, reason = NULL, error_code = NULL, queue_length = NULL, check_result = NULL,
				checked_at = NULL, clean_checks = NULL, dlc_master_detail = NULL, uncertain_create_id = NULL,
				same_package_ok = excluded.same_package_ok`, id, pause, a.UserID, now, now, o.ConfirmedSamePackage); err != nil {
			return err
		}
		detail := map[string]any{"from": cur.State, "to": StateSending, "revision": revision + 1,
			"pause_before_commit": pause, "files": len(need), "warnings": chk.warnings}
		if o.ConfirmedSamePackage && samePackage {
			detail["confirmed_same_package"] = true
		}
		return s.audit(ctx, tx, ActionSendStarted, id, detail)
	})
	if err != nil {
		return nil, err
	}
	s.kickSends()
	return s.Get(ctx, a, id)
}

// Commit 确认写作品（sending/awaiting_commit → sending/committing）。身份确认由接口层做。之后在后台写（RunSends）。
func (s *Store) Commit(ctx context.Context, a Actor, id, revision int64) (*View, error) {
	sub, _, err := s.sendPrecheck(ctx, s.DB, a, id, revision, SendActionCommit)
	if err != nil {
		return nil, err
	}
	if err := s.receiptsFresh(ctx, sub, PhaseAwaitingCommit); err != nil {
		return nil, err
	}
	err = s.sendTransition(ctx, a, id, revision, SendActionCommit, StateSending, PhaseCommitting, "", nil, ActionSendCommitted, nil, nil)
	if err != nil {
		return nil, err
	}
	s.kickSends()
	return s.Get(ctx, a, id)
}

// CancelSend 取消发送、回到已批准：传文件中、待确认、等确认排队时能取消；写作品中不能。已经传上去的文件留在网易的文件服务器上
// （没人引用，无害），回执留着，下次发送不重传。正在传的那个文件当场停下。
func (s *Store) CancelSend(ctx context.Context, a Actor, id, revision int64) (*View, error) {
	err := s.sendTransition(ctx, a, id, revision, SendActionCancel, StateApproved, nil, "", nil, ActionSendCancelled, nil, nil)
	if err != nil {
		return nil, err
	}
	s.stopRun(id)
	return s.Get(ctx, a, id)
}

// ConfirmQueue 确认排队后再发：这一版不提供（r10 M1：need_check_apply / is_check_apply 的语义没在真机上核实——两份参考实现
// 一份当"什么都没生效、确认后再发"，一份当"保存并提审"）。等确认排队的状态里一律 409 queue_confirm_unverified；别的状态照旧
// 403 / 404 / 409 revision_conflict / bad_state。
func (s *Store) ConfirmQueue(ctx context.Context, a Actor, id, revision int64) (*View, error) {
	if _, _, err := s.sendPrecheck(ctx, s.DB, a, id, revision, SendActionConfirmQueue); err != nil {
		return nil, err
	}
	return nil, errBadState(StateConfirmQueue)
}

// Check 核对结果不明的写（结果不明、等确认排队时；只读网易，不写）：
//   - 新建：作品编号已经落库的直接给出它（outcome created，只能算成功，不读网易）；否则读作品列表，列出写之后新出现的全部作品
//     （不在第一次写之前的作品列表里的、建立时刻晚于第一次写的；同名的排前面）。等够 RetryWaitNew 之后做的、没发现任何新作品
//     的核对记为有效（再发要 RetryChecksNew 次、相隔至少 RetryCheckGap）；发现了就清零。
//   - 更新：重读详情，和发出去的值逐项比、看 item_version 变没变（outcome applied / not_applied / partial）。
//
// 结果记下（revision 加 1），之后用 Resolve 定结论。网易读不了时 502 / 409（同读接口）。
func (s *Store) Check(ctx context.Context, a Actor, id, revision int64) (*View, error) {
	ctx = accounts.Foreground(ctx) // b88：人点的核对，读网易排在后台前面
	sub, r, err := s.sendPrecheck(ctx, s.DB, a, id, revision, SendActionCheck)
	if err != nil {
		return nil, err
	}
	if s.Sender == nil {
		return nil, apperr.New(http.StatusConflict, "sender_unavailable", "服务没有接上网易")
	}
	now := s.now()
	chk := SendCheck{Kind: sub.Kind, CheckedAt: now, Found: []CheckItem{}, Diffs: []CheckDiff{}}
	clean := r.cleanChecks
	if sub.Kind == KindNew {
		name := strings.TrimSpace(sub.Form.str(FieldItemName))
		if r.itemID.Valid {
			chk.Found = append(chk.Found, CheckItem{ItemID: r.itemID.String, Name: name, SameName: true, Recorded: true})
			chk.Outcome = CheckCreated
		} else if foundBeforeWrite(r) {
			// 还没写过、写之前被账号名下那条未了结的新建挡住（r11 P2）：拿那一条再认一遍。
			if err := s.checkFoundCreate(ctx, sub, r.uncertainCreateID.Int64, &chk); err != nil {
				return nil, err
			}
		} else {
			list, err := s.Sender.ListItems(ctx, sub.AccountID, sub.Platform)
			if err != nil {
				return nil, err
			}
			works := list.Items
			if r.itemsBefore.Valid {
				var before []string
				_ = json.Unmarshal([]byte(r.itemsBefore.String), &before)
				chk.Found = newWorks(works, before, r.firstWriteAt.Int64, name)
			} else {
				// 升级之前发的：只记了写之前同名作品的编号。照旧按名字找（再发不放行：baseline_missing）。
				var before []string
				_ = json.Unmarshal([]byte(nullText(r.namesBefore)), &before)
				for _, it := range newWorks(works, nil, 0, name) {
					if it.SameName && !slices.Contains(before, it.ItemID) {
						chk.Found = append(chk.Found, it)
					}
				}
			}
			// 平台自己认（读详情和回执比）：认出来不是它的不挡；认出来是它的只能算成功。
			known, err := knownItems(ctx, s.DB, sub.ID)
			if err != nil {
				return nil, err
			}
			marks, err := marksOf(ctx, s.DB, sub.ID)
			if err != nil {
				return nil, err
			}
			cache, budget := parseCache(r.matchCache), maxDetailReads
			s.recognize(ctx, sub.AccountID, sub.Platform, chk.Found, marks, cache, known, &budget, nil)
			s.saveCache(ctx, sub.ID, cache)
			chk.ListIncomplete, chk.ListProblem = !list.Complete, listProblem(list)
			blocking := blockingItems(chk.Found)
			chk.Outcome = CheckNone
			times := int64List(json.RawMessage(nullText(r.cleanChecks)))
			switch {
			case slices.ContainsFunc(chk.Found, func(it CheckItem) bool { return it.Match == MatchSame }):
				chk.Outcome, times = CheckMatched, []int64{}
			case len(blocking) > 0:
				chk.Outcome, times = CheckFound, []int64{}
			case chk.ListIncomplete:
				// 列表不完整：这一次不算有效核对（r10 复查 N1）。
			case now >= retryGate(sub, r, now).WaitUntil:
				times = append(times, now)
			}
			text, _ := json.Marshal(times)
			clean = sql.NullString{String: string(text), Valid: true}
		}
		chk.CanMarkSent = len(blockingItems(chk.Found)) > 0 && (chk.UncertainCreate == nil || !chk.UncertainCreate.Claimed)
	} else {
		if s.Bases == nil {
			return nil, apperr.New(http.StatusConflict, "sender_unavailable", "服务没有接上网易")
		}
		raw, err := s.Bases.ReadItemDetail(ctx, sub.AccountID, sub.Platform, sub.ItemID)
		if err != nil {
			return nil, err
		}
		snap, err := extractBase(raw, sub.Platform)
		if err != nil {
			return nil, apperr.New(http.StatusBadGateway, "netease_error", "网易返回的作品详情认不出："+err.Error())
		}
		var detail map[string]json.RawMessage
		_ = json.Unmarshal(raw, &detail)
		var sent map[string]json.RawMessage
		_ = json.Unmarshal([]byte(nullText(r.sentKeys)), &sent)
		keys := make([]string, 0, len(sent))
		for k := range sent {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		for _, k := range keys {
			cur := snap.form[k]
			if k == FieldUpdateSummary {
				v, ok := detail[k]
				if !ok {
					continue // 详情里没有更新纪要：不比
				}
				cur = v
			}
			chk.Compared++
			if !sameJSON(sent[k], cur) {
				chk.Diffs = append(chk.Diffs, CheckDiff{Key: k, Sent: sent[k], Now: jsonOrNull(cur)})
			}
		}
		var d struct {
			ItemVersion string `json:"item_version"`
		}
		_ = json.Unmarshal(raw, &d)
		chk.VersionBefore, chk.VersionNow = nullText(r.baseVersion), d.ItemVersion
		known := chk.VersionBefore != "" && chk.VersionNow != ""
		switch {
		case known && chk.VersionBefore != chk.VersionNow && len(chk.Diffs) == 0:
			chk.Outcome = CheckApplied
		case known && chk.VersionBefore == chk.VersionNow && (chk.Compared == 0 || len(chk.Diffs) == chk.Compared):
			chk.Outcome = CheckNotApplied
		default:
			chk.Outcome = CheckPartial
		}
		chk.CanMarkSent = true
	}
	text, _ := json.Marshal(chk)
	next := *r
	next.checkResult, next.cleanChecks = sql.NullString{String: string(text), Valid: true}, clean
	chk.CanRetry = retryGate(sub, &next, now).Allowed
	text, _ = json.Marshal(chk)
	err = db.Tx(ctx, s.DB, func(tx *sql.Tx) error {
		if _, _, err := s.sendPrecheck(ctx, tx, a, id, revision, SendActionCheck); err != nil {
			return err
		}
		now := s.now()
		if _, err := tx.ExecContext(ctx, `UPDATE submissions SET revision = revision + 1, updated_at = ? WHERE id = ?`, now, id); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE submission_sends SET check_result = ?, checked_at = ?, clean_checks = ?, updated_at = ?
			WHERE submission_id = ?`, string(text), now, clean, now, id); err != nil {
			return err
		}
		return s.audit(ctx, tx, ActionSendChecked, id, map[string]any{"revision": revision + 1, "outcome": chk.Outcome, "found": len(chk.Found),
			"diffs": len(chk.Diffs), "version_before": chk.VersionBefore, "version_now": chk.VersionNow, "can_retry": chk.CanRetry})
	})
	if err != nil {
		return nil, err
	}
	return s.Get(ctx, a, id)
}

// sameJSON：两段 JSON 的值相同（解开再比，不看空白、键序）。
func sameJSON(a, b json.RawMessage) bool {
	var x, y any
	if json.Unmarshal(a, &x) != nil || json.Unmarshal(b, &y) != nil {
		return sameValue(a, b)
	}
	ax, _ := json.Marshal(x)
	by, _ := json.Marshal(y)
	return string(ax) == string(by)
}

// 核对之后的结论（Resolve 的 decision）。
const (
	ResolveSent    = "sent"    // 算成功
	ResolveRetry   = "retry"   // 再发一次（回到待确认，文件不重传）
	ResolveAbandon = "abandon" // 放弃：平台不再往网易写；之前那次写有没有生效不确定，提交结束（cancelled，send.abandoned）
	// ResolveDifferentWork：这份新建写之前被账号名下那条未了结的新建挡住、认出了那次建成的作品，由人确认"这是另一件作品"（r11 P2）：
	// 了结那一条（matched，编号是认出来的那件），这一份回到待确认、照常发。
	ResolveDifferentWork = "different_work"
)

// Resolve 核对之后由人定结论（结果不明、等确认排队时）：sent 算成功（新建：编号已落库的就是它，item_id 可以不给、给了要一样；
// 平台认出来的（match same）只能选它；别的 item_id 必须是核对找到的、没认出不是它的那几件之一；然后挂上上架项）；abandon 放弃
// （confirmed 为真——"confirmed_abandon"；平台不再往网易写；之前那次写有没有生效不确定，提交结束）；retry 再发一次（条件见 send_guard.go 的 retryGate，另要
// confirmed 为真——"我已经在网易的网页上确认没有建成 / 没有生效"；回到 sending/awaiting_commit，再确认才写，写之前还会再查一遍
// 作品列表）。身份确认由接口层做（之前先调 CheckResolve）。
//
// 算成功时 confirmed 是"confirmed_platform_created"：选中的是只凭资源包 md5 认出来的（match_by md5）时必须为真（b117）。
func (s *Store) Resolve(ctx context.Context, a Actor, id, revision int64, decision, itemID string, confirmed bool) (*View, error) {
	sub, r, err := s.sendPrecheck(ctx, s.DB, a, id, revision, SendActionResolve)
	if err != nil {
		return nil, err
	}
	chosen, err := s.resolveCheck(sub, r, decision, itemID, confirmed)
	if err != nil {
		return nil, err
	}
	if err := s.resolveCreateCheck(ctx, s.DB, r, decision); err != nil {
		return nil, err
	}
	switch decision {
	case ResolveSent:
		if sub.Kind == KindNew && !r.itemID.Valid {
			if err := s.saveItemID(ctx, id, chosen); err != nil {
				return nil, err
			}
		}
		detail := map[string]any{"decision": decision}
		if confirmed {
			detail["confirmed_platform_created"] = true
		}
		if foundBeforeWrite(r) {
			detail["uncertain_create_id"] = r.uncertainCreateID.Int64
		}
		var extra []func(tx *sql.Tx) error
		if foundBeforeWrite(r) {
			// 选中的就是账号名下那条未了结的新建建成的：在算成功的同一个事务里再查一遍那一条、一并了结它（r16 N7）。
			extra = append(extra, func(tx *sql.Tx) error { return s.matchCreate(ctx, tx, a, r, decision, chosen) })
		}
		if err := s.finishSent(ctx, sub, revision, chosen, ActionSendResolved, detail, extra...); err != nil {
			return nil, err
		}
	case ResolveDifferentWork:
		err := s.sendTransition(ctx, a, id, revision, SendActionResolve, StateSending, PhaseAwaitingCommit,
			"check_result = NULL, checked_at = NULL, check_apply = 0, uncertain_create_id = NULL", nil, ActionSendResolved,
			map[string]any{"decision": decision, "item_id": chosen, "uncertain_create_id": r.uncertainCreateID.Int64, "confirmed_different_work": true},
			func(tx *sql.Tx, cur *Submission) error { return s.matchCreate(ctx, tx, a, r, decision, chosen) })
		if err != nil {
			return nil, err
		}
	case ResolveRetry:
		err := s.sendTransition(ctx, a, id, revision, SendActionResolve, StateSending, PhaseAwaitingCommit,
			"check_result = NULL, checked_at = NULL, check_apply = 0, uncertain_create_id = NULL", nil, ActionSendResolved,
			map[string]any{"decision": decision, "confirmed_not_on_netease": true}, func(tx *sql.Tx, cur *Submission) error {
				r, err := loadSend(ctx, tx, id)
				if err != nil || r == nil {
					return errors.Join(err, errors.New("没有发送任务"))
				}
				if g := retryGate(cur, r, s.now()); !g.Allowed {
					return retryError(g)
				}
				return nil
			})
		if err != nil {
			return nil, err
		}
	case ResolveAbandon:
		if err := s.abandon(ctx, sub, revision); err != nil {
			return nil, err
		}
	}
	return s.Get(ctx, a, id)
}

// abandon 放弃（结果不明 / 等确认排队、核对过之后；平台不再往网易写；之前那次写有没有生效不确定）：提交结束成 cancelled（ended_at、send.abandoned_at），revision 加 1，
// 审计 uploads.send_resolved（decision abandon）。新建的那条账号名下未了结的新建留着（N4：之后同账号的新建写之前照样拿它再查）。
func (s *Store) abandon(ctx context.Context, sub *Submission, revision int64) error {
	return db.Tx(ctx, s.DB, func(tx *sql.Tx) error {
		now := s.now()
		res, err := tx.ExecContext(ctx, `UPDATE submissions SET state = 'cancelled', ended_at = ?, revision = revision + 1, updated_at = ?
			WHERE id = ? AND revision = ? AND state IN ('unknown', 'confirm_queue')`, now, now, sub.ID, revision)
		if err != nil {
			return err
		}
		if !rowsOne(res) {
			return errRevision()
		}
		if _, err := tx.ExecContext(ctx, `UPDATE submission_sends SET phase = NULL, abandoned_at = ?, updated_at = ? WHERE submission_id = ?`,
			now, now, sub.ID); err != nil {
			return err
		}
		return s.audit(ctx, tx, ActionSendResolved, sub.ID, map[string]any{"decision": ResolveAbandon, "from": sub.State, "to": StateCancelled,
			"revision": revision + 1, "confirmed_abandon": true})
	})
}

// CheckResolve 是定结论之前不用确认身份就能判定的拒绝（权限、状态、revision、没核对、item_id 不对、再发的条件不够、没带确认
// 字段）。都没有时返回 nil。
func (s *Store) CheckResolve(ctx context.Context, a Actor, id, revision int64, decision, itemID string, confirmed bool) error {
	sub, r, err := s.sendPrecheck(ctx, s.DB, a, id, revision, SendActionResolve)
	if err != nil {
		return err
	}
	if _, err = s.resolveCheck(sub, r, decision, itemID, confirmed); err != nil {
		return err
	}
	return s.resolveCreateCheck(ctx, s.DB, r, decision)
}

// resolveCheck 核对定结论的请求；算成功时返回作品编号（更新是这件作品的）。
func (s *Store) resolveCheck(sub *Submission, r *sendRow, decision, itemID string, confirmed bool) (string, error) {
	var chk SendCheck
	if err := json.Unmarshal([]byte(nullText(r.checkResult)), &chk); err != nil {
		return "", apperr.New(http.StatusConflict, "check_required", "先核对再定结论")
	}
	switch decision {
	case ResolveSent:
		if chk.UncertainCreate != nil && chk.UncertainCreate.Claimed {
			return "", errClaimed(chk)
		}
		switch {
		case sub.Kind != KindNew:
			return sub.ItemID, nil
		case r.itemID.Valid:
			if itemID != "" && itemID != r.itemID.String {
				return "", apperr.BadRequest("bad_item_id", "这件作品的编号已经落库（网易回过）：item_id 不给，或者给它")
			}
			return r.itemID.String, nil
		}
		// 平台认出来的（match same，b119 见 recognized）：凭文件地址认出来的只能选它（不给 item_id 就是它）；只凭资源包 md5 的
		// 一件时就是它、几件时要用 item_id 指明（400 item_id_required），都要人确认在网易的网页上看过、确实是这次建的（b117）。
		if rc := recognizedOf(chk.Found); rc.any() {
			i, err := rc.pick(chk.Found, itemID, "这次建成的")
			if err != nil {
				return "", err
			}
			if chk.Found[i].MatchBy == MatchByMD5 && !confirmed {
				return "", apperr.BadRequest("confirmation_required", "作品 "+chk.Found[i].ItemID+" 只有资源包的 md5 和这次的一样（文件的地址一个都不同）："+
					"可能是那次建成的，也可能是有人用同一个资源包另建的。在网易的网页上看过、确实是这次建的，带 confirmed_platform_created: true；不是的话放弃")
			}
			return chk.Found[i].ItemID, nil
		}
		if !slices.ContainsFunc(chk.Found, func(c CheckItem) bool { return c.ItemID == itemID && c.Match != MatchDifferent }) {
			return "", apperr.BadRequest("bad_item_id", "item_id 要是核对找到的、没认出不是它的作品之一")
		}
		return itemID, nil
	case ResolveRetry:
		if g := retryGate(sub, r, s.now()); !g.Allowed {
			return "", retryError(g)
		}
		if !confirmed {
			return "", apperr.BadRequest("confirmation_required", "再发要带 confirmed_not_on_netease: true：先在网易的网页上确认没有建成（没有生效）")
		}
		return "", nil
	case ResolveAbandon:
		if !confirmed {
			return "", apperr.BadRequest("confirmation_required", "放弃要带 confirmed_abandon: true")
		}
		return "", nil
	case ResolveDifferentWork:
		if chk.UncertainCreate != nil && chk.UncertainCreate.Claimed {
			return "", errClaimed(chk)
		}
		if !foundBeforeWrite(r) || chk.UncertainCreate == nil {
			return "", apperr.New(http.StatusConflict, "not_applicable",
				"只有写之前被账号名下那条未了结的新建挡住、认出了那次建成的作品（error_code uncertain_create_found）的新建能定成另一件作品")
		}
		rc := recognizedOf(chk.Found)
		switch {
		case chk.UncertainCreate.Resolution != "":
			return "", apperr.New(http.StatusConflict, "check_outdated", "那一条已经了结了：再核对一次")
		case !rc.any():
			return "", apperr.New(http.StatusConflict, "check_not_matched", "最近一次核对没有认出那次建成的作品：先核对；认不出的等账号名下那一条了结")
		case chk.UncertainCreate.SameWork:
			which := "认出来的那件"
			if i := rc.sole(); i >= 0 {
				which = chk.Found[i].ItemID
			}
			return "", apperr.New(http.StatusConflict, "same_work", "这一份的资源包和那次新建的一样，是同一件作品：只能算成功并选中 "+which)
		}
		i, err := rc.pick(chk.Found, itemID, "那次建成的")
		if err != nil {
			return "", err
		}
		switch {
		case normName(chk.Found[i].Name) == normName(sub.Title) && sub.Title != "":
			// r13 N5：同名又认出来是同一件——要建另一件先改名。
			return "", apperr.New(http.StatusConflict, "same_name_as_found", "认出来的那件和这一份同名（"+chk.Found[i].Name+"），又认出来是同一件：要另建一件先改名")
		case !confirmed:
			return "", apperr.BadRequest("confirmation_required", "要带 confirmed_different_work: true：确认认出来的那件是另一件作品、这一份要另建一件")
		}
		return chk.Found[i].ItemID, nil
	}
	return "", apperr.BadRequest("bad_decision", "decision 是 sent、retry、abandon 或 different_work")
}

// resolveCreateCheck：这份新建写之前被账号名下那条未了结的新建挡住时（r11 P2），算成功（选中认出来的那件）、定成另一件作品都要
// 那一条还没了结（了结了 409 check_outdated：再核对一次）；算成功还要那一条的提交已经结束——那份提交还在发、结果不明或等确认
// 排队时由它自己定结论（409 uncertain_create_open），免得两份提交都认同一件。
func (s *Store) resolveCreateCheck(ctx context.Context, q db.Querier, r *sendRow, decision string) error {
	if !foundBeforeWrite(r) || decision != ResolveSent && decision != ResolveDifferentWork {
		return nil
	}
	e, err := loadCreate(ctx, q, r.uncertainCreateID.Int64)
	if err != nil {
		return err
	}
	if e == nil || e.resolvedAt.Valid {
		return apperr.New(http.StatusConflict, "check_outdated", "账号名下那一条未了结的新建已经了结了：再核对一次")
	}
	if decision != ResolveSent || !e.submissionID.Valid {
		return nil
	}
	var state string
	if err := q.QueryRowContext(ctx, `SELECT state FROM submissions WHERE id = ?`, e.submissionID.Int64).Scan(&state); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		return err
	}
	if state == StateSending || state == StateUnknown || state == StateConfirmQueue {
		return apperr.New(http.StatusConflict, "uncertain_create_open",
			fmt.Sprintf("那次新建的提交 %d 还没定结论：先在那份提交上核对、定结论", e.submissionID.Int64))
	}
	return nil
}

// matchCreate 在定结论的事务里了结账号名下那一条未了结的新建（matched，编号是选中 / 认出来的那件）：先在同一个事务里再查一遍
// 那一条（resolveCreateCheck），再了结，必须正好影响 1 行——查过之后被别人了结了就 409，整个定结论不生效（r16 N7）。
func (s *Store) matchCreate(ctx context.Context, tx *sql.Tx, a Actor, r *sendRow, decision, itemID string) error {
	ctx = context.WithoutCancel(ctx)
	if err := s.resolveCreateCheck(ctx, tx, r, decision); err != nil {
		return err
	}
	res, err := tx.ExecContext(ctx, `UPDATE uncertain_creates SET resolved_at = ?, resolution = 'matched', matched_item_id = ?, resolved_by = ?
		WHERE id = ? AND resolved_at IS NULL`, s.now(), itemID, a.UserID, r.uncertainCreateID.Int64)
	if err != nil {
		return err
	}
	if !rowsOne(res) {
		return apperr.New(http.StatusConflict, "check_outdated", "账号名下那一条未了结的新建已经了结了：再核对一次")
	}
	return nil
}

// maskSentBody 是给人看的发出去的正文：回执对象（有 body、file_type、sign 的）的签名打码；解开再写出（键按字典序）。
func maskSentBody(raw string) json.RawMessage {
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.UseNumber()
	var v any
	if dec.Decode(&v) != nil {
		return json.RawMessage("null")
	}
	var walk func(v any)
	walk = func(v any) {
		switch x := v.(type) {
		case map[string]any:
			if _, ok := x["body"].(string); ok && x["file_type"] != nil {
				if _, ok := x["sign"]; ok {
					x["sign"] = "<签名>"
					return
				}
			}
			for _, e := range x {
				walk(e)
			}
		case []any:
			for _, e := range x {
				walk(e)
			}
		}
	}
	walk(v)
	out, err := encodeBody(v)
	if err != nil {
		return json.RawMessage("null")
	}
	return out
}

// saveItemID 先把新作品的编号落库（先于任何别的动作）。
func (s *Store) saveItemID(ctx context.Context, id int64, itemID string) error {
	_, err := s.DB.ExecContext(context.WithoutCancel(ctx), `UPDATE submission_sends SET item_id = ?, updated_at = ? WHERE submission_id = ?`,
		itemID, s.now(), id)
	return err
}

// finishSent 收尾成功：新建的挂上组件 / 上架项（catalog.EnsureListing，挂不上只记下原因），读回网易上的状态和版本（读不到就
// 空着），然后 state → sent（结束，revision 加 1），记审计、通知。revision 为 0 时不比较（后台的写）。
func (s *Store) finishSent(ctx context.Context, sub *Submission, revision int64, itemID, action string, detail map[string]any,
	extra ...func(tx *sql.Tx) error) error {
	wctx := context.WithoutCancel(ctx)
	r, err := loadSend(wctx, s.DB, sub.ID)
	if err != nil || r == nil {
		return errors.Join(err, errors.New("没有发送任务"))
	}
	if itemID == "" {
		itemID = nullText(r.itemID)
	}
	if sub.Kind == KindUpdate {
		itemID = sub.ItemID
	}
	var listingID *int64
	reason := ""
	if sub.Kind == KindNew && itemID != "" {
		cat := s.Catalog
		if cat == nil {
			cat = catalog.New(s.DB)
			if s.Now != nil {
				cat.Now = s.Now
			}
		}
		err := db.Tx(wctx, s.DB, func(tx *sql.Tx) error {
			e, err := cat.EnsureListing(wctx, tx, sub.AccountID, catalog.PlatformPE,
				catalog.RemoteItem{ItemID: itemID, Name: strings.TrimSpace(sub.Form.str(FieldItemName)), Status: "init"})
			if err != nil {
				return err
			}
			listingID = &e.ListingID
			return nil
		})
		if err != nil {
			reason = "作品建成了，挂上上架项没成功（下次读作品列表时会挂上）：" + err.Error()
		}
	}
	var status, version string
	if s.Bases != nil && itemID != "" {
		rctx, cancel := context.WithTimeout(wctx, BaseReadTimeout)
		if raw, err := s.Bases.ReadItemDetail(rctx, sub.AccountID, sub.Platform, itemID); err == nil {
			var d struct {
				Status      string `json:"status"`
				ItemVersion string `json:"item_version"`
			}
			_ = json.Unmarshal(raw, &d)
			status, version = d.Status, d.ItemVersion
		}
		cancel()
	}
	return db.Tx(wctx, s.DB, func(tx *sql.Tx) error {
		cur, err := load(wctx, tx, sub.ID)
		if err != nil {
			return err
		}
		if revision > 0 && cur.Revision != revision || cur.State != StateUnknown && cur.State != StateSending && cur.State != StateConfirmQueue {
			return errRevision()
		}
		for _, f := range extra {
			if err := f(tx); err != nil {
				return err
			}
		}
		now := s.now()
		if _, err := tx.ExecContext(wctx, `UPDATE submissions SET state = 'sent', ended_at = ?, revision = revision + 1, updated_at = ? WHERE id = ?`,
			now, now, sub.ID); err != nil {
			return err
		}
		if sub.Kind == KindNew {
			if err := resolveCreates(wctx, tx, sub.ID, itemID, now); err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(wctx, `UPDATE submission_sends SET phase = NULL, result = 'ok', item_id = ?, listing_id = COALESCE(?, listing_id),
			item_status = NULLIF(?, ''), item_version = NULLIF(?, ''), finished_at = ?, reason = NULLIF(?, ''), error_code = NULL, updated_at = ?
			WHERE submission_id = ?`, nullString(itemID), listingID, status, version, now, reason, now, sub.ID); err != nil {
			return err
		}
		if detail == nil {
			detail = map[string]any{}
		}
		detail["from"], detail["to"], detail["revision"], detail["item_id"] = cur.State, StateSent, cur.Revision+1, itemID
		if err := s.audit(wctx, tx, action, sub.ID, detail); err != nil {
			return err
		}
		if action != ActionSent {
			if err := s.audit(wctx, tx, ActionSent, sub.ID, map[string]any{"item_id": itemID, "listing_id": listingID}); err != nil {
				return err
			}
		}
		return s.notify(wctx, tx, Event{Kind: EventSent, SubmissionID: sub.ID, SubmissionKind: sub.Kind, Title: sub.Title,
			ComponentName: sub.ComponentName, AccountID: sub.AccountID, AccountLabel: sub.AccountLabel, Platform: sub.Platform,
			Submitter: sub.CreatorName})
	})
}

// ReceiptMaxAge：回执传完之后多久之内确认（写作品）还算数。依据：真机上从传完到确认隔一两分钟是认的（2026-12-10 测试提交）；
// 更久没验过，先按 2 小时（r12）。过了不写，回执作废、重传。
const ReceiptMaxAge = 2 * time.Hour

// oldestReceipt 是这一次要用的文件里最早的一份（对得上的）回执的时刻；没有时 ok 为假。
func oldestReceipt(need []sendFile, receipts map[int64]storedReceipt) (int64, bool) {
	oldest, ok := int64(0), false
	for _, f := range need {
		if rc, has := receipts[f.ID]; has && rc.SHA256 == f.SHA256 && (!ok || rc.UploadedAt < oldest) {
			oldest, ok = rc.UploadedAt, true
		}
	}
	return oldest, ok
}

// receiptsFresh：确认（写作品）之前看回执的年龄。最早的一份超过 ReceiptMaxAge：不写，把这份提交的回执作废、状态收成发送失败
// （receipts_stale，重新"发往网易"会重传全部），回 409 receipts_stale。phase 是此刻应在的阶段（确认时是待确认；后台写之前是
// 已确认）。
func (s *Store) receiptsFresh(ctx context.Context, sub *Submission, phase string) error {
	files, err := filesOf(ctx, s.DB, sub.ID)
	if err != nil {
		return err
	}
	rec, err := loadReceipts(ctx, s.DB, sub.ID)
	if err != nil {
		return err
	}
	oldest, ok := oldestReceipt(sendFiles(sub, files[sub.ID]), rec[sub.ID])
	if !ok || s.now()-oldest <= int64(ReceiptMaxAge/time.Second) {
		return nil
	}
	reason := fmt.Sprintf("最早的一份回执传了超过 %d 小时（%s 传的），网易还认不认没验过：没有写作品，回执已作废，重新发往网易会重传全部文件",
		int(ReceiptMaxAge/time.Hour), time.Unix(oldest, 0).In(time.FixedZone("CST", 8*3600)).Format("01-02 15:04"))
	wctx := context.WithoutCancel(ctx)
	if err := s.settle(wctx, sub.ID, phase, StateFailed, ResultFailed, "receipts_stale", reason, nil, nil); err != nil {
		return err
	}
	if _, err := s.DB.ExecContext(wctx, `DELETE FROM submission_receipts WHERE submission_id = ?`, sub.ID); err != nil {
		return err
	}
	return apperr.New(http.StatusConflict, "receipts_stale", reason)
}

// errClaimed：这个资源包已经由账号名下那条了结时认领的作品建成了（r13 N1）：不能算成功（那件是别的提交的）、不能另建，只能放弃。
func errClaimed(chk SendCheck) error {
	return apperr.New(http.StatusConflict, "same_work_claimed", claimedText(chk)+"：只能放弃")
}

// claimedText 是"这个资源包已经由提交 #n 建成了作品 …1139"（核对认领的那件的说明，见 checkFoundCreate）。
func claimedText(chk SendCheck) string {
	if len(chk.Found) > 0 && chk.Found[0].MatchReason != "" {
		return chk.Found[0].MatchReason
	}
	return "这个资源包已经建成了作品"
}
