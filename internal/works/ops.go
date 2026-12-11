package works

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"arris/internal/apperr"
	"arris/internal/db"
	"arris/internal/netease"
	"arris/internal/reviews"
	"arris/internal/submissions"
)

// ───────────────────────── 作品（上架项） ─────────────────────────

// listingRow 是一件作品在平台上记的样子（上架项、组件名、账号）。
type listingRow struct {
	id, componentID, accountID int64
	platform, itemID           string
	status, reviewTime         string
	appoint                    string // 平台记的 appoint_online_time（网易上的预约上架时刻，b103）；没有时空串
	priceType                  string // 平台记的定价方式原文（改价，b102）；没有时空串
	price                      int64
	missing                    sql.NullInt64
	lastSeenAt                 int64
	name, accountLabel         string
	accountActive              bool
	priType                    sql.NullInt64
}

func loadListing(ctx context.Context, q db.Querier, id int64) (*listingRow, error) {
	var l listingRow
	err := q.QueryRowContext(ctx, `SELECT l.id, l.component_id, l.account_id, l.platform, l.item_id, COALESCE(l.status, ''),
		COALESCE(l.apply_review_time, ''), l.missing_since, l.last_seen_at, c.name, a.label, a.is_active, l.pri_type,
		TRIM(COALESCE(l.appoint_online_time, '')), COALESCE(l.price_type, ''), COALESCE(l.price, 0)
		FROM listings l JOIN components c ON c.id = l.component_id JOIN netease_accounts a ON a.id = l.account_id WHERE l.id = ?`, id).Scan(
		&l.id, &l.componentID, &l.accountID, &l.platform, &l.itemID, &l.status, &l.reviewTime, &l.missing, &l.lastSeenAt, &l.name,
		&l.accountLabel, &l.accountActive, &l.priType, &l.appoint, &l.priceType, &l.price)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, apperr.New(http.StatusNotFound, "not_found", "没有这件作品")
	}
	if err != nil {
		return nil, err
	}
	return &l, nil
}

// ───────────────────────── 能不能做 ─────────────────────────

// Blocker 是一条不能做的原因。
type Blocker struct {
	Code   string `json:"code" enum:"sender_unavailable,not_supported,listing_missing,account_inactive,status_unknown,status_not_allowed,account_busy,submission_open,operation_open,master_not_candidate,list_failed,list_incomplete,master_missing,master_not_online,master_read_failed,master_shape_unknown,master_not_master,base_read_failed,self_shape_unknown,already_attached,already_slave,self_is_master,master_lost_slaves,deleted_on_netease,is_slave,has_slaves,name_changed,appoint_time_passed,no_appointment,price_type_fixed,price_unchanged,price_step_too_large,has_discount,has_channel_price,price_shape_unknown,price_options_unavailable,price_table_mismatch,price_cooldown,price_quota" doc:"改价（b102、r19）另有：price_type_fixed 定价方式不是钻石（免费的不改价、也不改成免费）、price_unchanged 现价就是要改成的、price_step_too_large 一次只能调一档（下标、价格两种口径都相邻才算）、has_discount 有还没结束的限时折扣或网易的折扣活动 / 促销申请（discount_activity_status、is_in_promotion_application 不是闲着的值）、has_channel_price 开了渠道价、price_shape_unknown 详情里的定价 / 折扣 / 活动键读不出或没有、price_options_unavailable 这个账号的定价档位（表单配置）没读到或太旧又现读不成、price_table_mismatch 现价或要改成的档位和档位表对不上（表旧了）、price_cooldown 平台 24 小时内做成过改价、price_quota 近 30 天平台已经做成 3 次改价；no_appointment 取消预约：审核通过、没有预约上架（平台记的、或刚读的列表里没有 appoint_online_time）；deleted_on_netease 这件作品已经在网易删除了（平台删的；任何操作都挡）；删除另有 is_slave 是副包（平台挂过、或详情里是）、has_slaves 是主包且名单不空、name_changed 网易上的名字和输入的不一样、status_not_allowed 不是从未上架的 init（详情说读到的是什么）；上架、预约、取消预约读网易另有 list_failed、list_incomplete、listing_missing、base_read_failed、status_not_allowed；sender_unavailable 服务没接上网易；not_supported 不是手机版作品（这一版只做手机版；挂到主包还要是 add-ons）；listing_missing 作品列表里已经看不到这件；account_inactive 网易账号停用了；status_unknown 平台还没读到过它的状态；status_not_allowed 这个状态下不能做（detail 说是什么状态、什么状态下能做）；account_busy 这个网易账号正在写（有提交在发、有作品操作在发）；submission_open 这件作品有提交在发、结果不明或等确认排队；operation_open 这件作品有没定结论的作品操作。下面只有挂到主包有：master_not_candidate 主包不在能选的主包里；预览（会读网易）另有 list_failed 读作品列表失败、list_incomplete 作品列表不完整、master_missing 列表里没有主包、master_not_online 主包没上架、master_read_failed 读主包详情失败、master_shape_unknown 主包的 dlc_info / slave_list 形状认不出、master_not_master 主包还不是主包（不设，或者是别人的副包）、base_read_failed 读这件作品的详情失败、self_shape_unknown 这件作品的 dlc_info 认不出、already_attached 平台记着已挂到主包（有做成了的挂到主包；不读网易也给），或者预览读到已经挂在这个主包下了、already_slave 已经是别的主包的副包、self_is_master 这件自己是主包"`
	Detail string `json:"detail" doc:"一句话"`
}

// BlockedError 是不能做（409 work_blocked），Codes 是挡住的代号（错误体的 reasons）。
type BlockedError struct {
	Codes []string
	app   *apperr.Error
}

func (e *BlockedError) Error() string { return e.app.Message }
func (e *BlockedError) Unwrap() error { return e.app }

// ErrorReasons 是挡住的代号（HTTP 层放进错误体的 reasons）。
func (e *BlockedError) ErrorReasons() []string { return e.Codes }

func blockedErr(list []Blocker) error {
	if len(list) == 0 {
		return nil
	}
	codes, parts := make([]string, 0, len(list)), make([]string, 0, len(list))
	for _, b := range list {
		codes, parts = append(codes, b.Code), append(parts, b.Detail)
	}
	return &BlockedError{Codes: codes, app: apperr.New(http.StatusConflict, "work_blocked", "不能做："+strings.Join(parts, "；"))}
}

func statusLabel(status string) string {
	if status == "" {
		return "（没读到）"
	}
	return netease.ItemStatusLabel(status)
}

func labels(statuses []string) string {
	out := make([]string, 0, len(statuses))
	for _, s := range statuses {
		out = append(out, netease.ItemStatusLabel(s))
	}
	return strings.Join(out, "、")
}

// blockers 是此刻对作品 l 做 kind 的拒绝（按平台记的状态；后台真的发之前按刚读到的再判断一次）。self 是这一次自己的操作
// 编号（确认排队时：它自己不算"没定结论的操作"、它的状态不查——后台再判断），0 是新发起的。
func (s *Store) blockers(ctx context.Context, q db.Querier, l *listingRow, kind string, self int64) ([]Blocker, error) {
	var out []Blocker
	add := func(code, detail string) { out = append(out, Blocker{Code: code, Detail: detail}) }
	spec := kinds[kind]
	if s.Writer == nil {
		add("sender_unavailable", "服务没有接上网易")
	}
	if l.platform != string(netease.PlatformPE) {
		add("not_supported", "这一版只对手机版作品做操作")
	} else if kind == KindAttachMaster && l.priType.Valid && l.priType.Int64 != 2 {
		add("not_supported", "挂到主包只对 add-ons（主类别 2）做")
	}
	if l.missing.Valid {
		add("listing_missing", "网易的作品列表里已经看不到这件作品")
	}
	if !l.accountActive {
		add("account_inactive", "网易账号已停用")
	}
	if self == 0 {
		switch {
		case l.status == "":
			add("status_unknown", "平台还没读到过这件作品在网易上的状态：先刷新作品列表")
		case !slices.Contains(spec.allowed, l.status):
			add("status_not_allowed", fmt.Sprintf("网易上是「%s」：%s只在「%s」时能做", statusLabel(l.status), spec.label, labels(spec.allowed)))
		case kind == KindCancelAppoint && l.status == netease.ItemStatusAccept && l.appoint == "":
			add("no_appointment", "审核通过、没有预约上架：没有可取消的")
		}
	}
	var kindOf string
	var other int64
	err := q.QueryRowContext(ctx, `SELECT 'submission', id FROM submissions WHERE account_id = ? AND state = 'sending'
		UNION ALL SELECT 'operation', id FROM work_operations WHERE account_id = ? AND state IN ('pending', 'writing') AND id <> ?
		LIMIT 1`, l.accountID, l.accountID, self).Scan(&kindOf, &other)
	switch {
	case err == nil && kindOf == "submission":
		add("account_busy", fmt.Sprintf("这个网易账号正在发提交 %d：一个账号同一时间只写一样", other))
	case err == nil:
		add("account_busy", fmt.Sprintf("这个网易账号正在做作品操作 %d：一个账号同一时间只写一样", other))
	case !errors.Is(err, sql.ErrNoRows):
		return nil, err
	}
	var state string
	err = q.QueryRowContext(ctx, `SELECT s.id, s.state FROM submissions s LEFT JOIN submission_sends x ON x.submission_id = s.id
		WHERE s.state IN ('sending', 'unknown', 'confirm_queue') AND (s.listing_id = ? OR x.listing_id = ? OR x.item_id = ?) LIMIT 1`,
		l.id, l.id, l.itemID).Scan(&other, &state)
	switch {
	case err == nil:
		what := map[string]string{"sending": "正在发", "unknown": "结果不明、还没定结论", "confirm_queue": "等确认排队"}[state]
		add("submission_open", fmt.Sprintf("这件作品的提交 %d %s", other, what))
	case !errors.Is(err, sql.ErrNoRows):
		return nil, err
	}
	err = q.QueryRowContext(ctx, `SELECT id, state FROM work_operations WHERE listing_id = ? AND id <> ?
		AND state IN ('pending', 'writing', 'unknown', 'queue_confirm') LIMIT 1`, l.id, self).Scan(&other, &state)
	switch {
	case err == nil:
		add("operation_open", fmt.Sprintf("这件作品的作品操作 %d 还没定结论（%s）", other, stateLabel(state)))
	case !errors.Is(err, sql.ErrNoRows):
		return nil, err
	}
	// 平台在网易上删掉了这件作品（b92）：不能再对它做任何作品操作。
	if del, err := deletedOp(ctx, q, l.id); err != nil {
		return nil, err
	} else if del != 0 {
		add("deleted_on_netease", fmt.Sprintf("这件作品已经在网易删除了（作品操作 %d）", del))
	}
	if kind == KindChangePrice && self == 0 && l.priceType != "" && l.priceType != "diamond" {
		add("price_type_fixed", "平台记的定价方式是「"+l.priceType+"」：只改钻石定价的档位，免费的不改价，也不改成免费")
	}
	if kind == KindChangePrice && self == 0 {
		// 档位表（表单配置）还没读到：页面上的按钮就灭着（b117），不等发起时才 409。后台真发之前另有 freshPriceTable 那一道。
		if b, err := s.priceTableBlocker(ctx, l.accountID); err != nil {
			return nil, err
		} else if b != nil {
			out = append(out, *b)
		}
	}
	if kind == KindChangePrice {
		// 网易的改价规矩：改后 24 小时才能再改、30 天最多 3 次（r19 M1；只数得到平台做成的）。
		_, more, err := priceRules(ctx, q, l.id, self, s.now())
		if err != nil {
			return nil, err
		}
		out = append(out, more...)
	}
	if kind == KindAttachMaster {
		d, err := dlcState(ctx, q, l.id)
		if err != nil {
			return nil, err
		}
		if d != nil {
			name := d.MasterName
			if name == "" {
				name = d.MasterItemID
			}
			add("already_attached", fmt.Sprintf("平台记着已挂到主包「%s」（%s，作品操作 %d）", name, d.MasterItemID, d.OperationID))
		}
	}
	return out, nil
}

func stateLabel(state string) string {
	switch state {
	case StatePending:
		return "排着"
	case StateWriting:
		return "在发"
	case StateUnknown:
		return "结果不明"
	case StateQueueConfirm:
		return "等确认排队"
	}
	return state
}

// ───────────────────────── 审核备注、正文 ─────────────────────────

var noteTagRe = regexp.MustCompile(`<\s*/?\s*[A-Za-z!?]`)

// NormalizeNote 检查、规整审核备注：去掉首尾空白，换行统一成 \n；最多 MaxNoteRunes 个字，不能有 HTML 标签（网易对正文报过
// bad tag），不能有换行、制表以外的控制字符。错误 400 bad_note。
func NormalizeNote(raw string) (string, error) {
	s := strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(raw, "\r\n", "\n"), "\r", "\n"))
	switch {
	case utf8.RuneCountInString(s) > MaxNoteRunes:
		return "", apperr.BadRequest("bad_note", fmt.Sprintf("审核备注最多 %d 个字", MaxNoteRunes))
	case noteTagRe.MatchString(s):
		return "", apperr.BadRequest("bad_note", "审核备注里不能有 HTML 标签")
	case strings.IndexFunc(s, func(r rune) bool { return unicode.IsControl(r) && r != '\n' && r != '\t' }) >= 0:
		return "", apperr.BadRequest("bad_note", "审核备注里不能有控制字符")
	}
	return s, nil
}

// requestBody 是一次操作发出去的正文（键按字典序，不转义 <>&）。提审：{apply_review_text, is_check_apply}；自测：{is_check_apply,
// self_test_pass_check}；撤回提审、取消自测：{}。
func requestBody(kind, note string, checkApply, passCheck bool) []byte {
	if kind == KindSelfTest {
		return selfTestBody(checkApply, passCheck)
	}
	if kind != KindApplyReview {
		return []byte("{}")
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(map[string]any{"apply_review_text": note, "is_check_apply": checkApply})
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n"))
}

// unverified 是一种操作没有实证的写法（预览、操作里给出）。status 是此刻平台记的状态（提审时是 reject 另列一条）；queue 为真时
// 加上排队确认那一条。
func unverified(kind, status string, queue bool) []Unverified {
	out := []Unverified{}
	switch kind {
	case KindApplyReview:
		out = append(out, Unverified{Key: "apply_review_text、is_check_apply",
			How:   `PUT items/categories/pe/{作品编号}/apply_review，正文 {"apply_review_text": 审核备注, "is_check_apply": false}；不带 conflict_notify、conflict_notify_type`,
			Basis: "mcdev_income resource_api.dart L83-101（apply_review_text、is_check_apply，conflict_notify 只在账号有 can_set_conflict_notify 时带）；MCDevManager WorkReviewDTOs.kt L7-13、WorkManageUseCase.kt L35-46（总带 conflict_notify 1、conflict_notify_type [1]），WorkDetailUseCase.kt L104-106（都用默认值：0、null）；真机没发过",
			Check: "发完读列表：apply_review_time 变成这一次的时刻、状态是 preparing / reviewing（机审几秒内驳回的是 reject，apply_review_time 照样变）；被拒时看 errors"},
			Unverified{Key: "列表多久反映提审",
				How:   "核对、定成没生效都按作品列表里的状态和 apply_review_time 判断；定成没生效要离那一次写 10 分钟之后再核对",
				Basis: "网易列表多久反映一次提审没核实（真机没提审过）；反映得比 10 分钟慢时，定成没生效之后再发起会重复提审（r11 L2）",
				Check: "第一次真提审时看列表多久反映，记进协议文档"},
			Unverified{Key: "data.need_check_apply、data.queue_length",
				How:   "回复的 data 里 need_check_apply 为真就停在等确认排队（queue_length 给人看），不自动再发",
				Basis: "MCDevManager WorkReviewVOs.kt L9-15（ReviewApplyResultVO）；mcdev_income resource_review_page.dart L196-222（确认后带 is_check_apply: true 再发）；MCDevManager 不看这个回复（WorkManageViewModel.kt L202，注释说 is_check_apply 为真是\"先校验\"，WorkManageUseCase.kt L33）",
				Check: "真机遇到排队时：回复里有没有 queue_length、作品状态和 apply_review_time 变没变"})
		if status == netease.ItemStatusReject {
			out = append(out, Unverified{Key: "状态 reject 时提审",
				How:   "审核未通过（reject）的作品也放行提审（不先更新）",
				Basis: "两份参考实现都只在 init 时给提审（mcdev_income resource_workflow.dart L396-401；MCDevManager WorkItemEnum.kt L53-67：reject 只有更新、看反馈）；真机上负责人在网页上把一件 reject 的作品原样再提审过（apply_review_time 跟着变了）",
				Check: "被拒时看 status、msg、errors 的原文（可能要先更新才能再提审）"})
		}
		if queue {
			out = append(out, Unverified{Key: "确认排队（is_check_apply: true）",
				How:   "人确认之后，同样的审核备注带 is_check_apply: true 再 PUT 一次；再发之前先读列表，状态或 apply_review_time 变了（第一次可能已经生效）就不发、转成结果不明",
				Basis: "mcdev_income resource_review_page.dart L196-222、resource_management_page.dart L330-345；MCDevManager 没有这一步；2.4 里新建遇到排队这一版不提供（语义没核实）",
				Check: "第一次遇到先别确认：先在网易的网页上看这件是不是已经在排队 / 审核（已经在的话就不用确认，核对后定成生效）；确认之后读列表：apply_review_time 变成这一次的时刻；回复里不该再有 need_check_apply（再有就停成结果不明）"})
		}
	case KindAttachMaster:
		out = append(out, attachUnverified()...)
	case KindDelete, KindOnline, KindAppointOnline, KindCancelAppoint, KindChangePrice:
		out = append(out, lifecycleUnverified(kind)...)
	case KindSelfTest, KindCancelSelfTest:
		out = append(out, selfTestPriceUnverified(kind, queue)...)
	case KindCancelReview:
		out = append(out, Unverified{Key: "cancel_review 的正文",
			How:   `PUT items/categories/pe/{作品编号}/cancel_review，正文 {}（Content-Type: application/json）`,
			Basis: "mcdev_income mcdev_api.dart L333-350（changeResourceStatus：payload 为空时发 {}）；MCDevManager ResourceApi.kt L74-75（不带正文）；两份都只在 preparing、reviewing 时给撤回；真机没发过",
			Check: "发完读列表：状态不再是 preparing / reviewing（回到 init？）；被拒时看 errors"})
	}
	return out
}

// ───────────────────────── 给人看的 ─────────────────────────

// OperationView 是一次作品操作。
type OperationView struct {
	ID                 int64           `json:"id"`
	ListingID          int64           `json:"listing_id"`
	AccountID          int64           `json:"account_id"`
	Platform           string          `json:"platform" enum:"pe,pc"`
	ItemID             string          `json:"item_id"`
	Kind               string          `json:"kind" enum:"apply_review,cancel_review,self_test,cancel_self_test,attach_master,online,appoint_online,cancel_appoint,change_price,delete" doc:"apply_review 提审、cancel_review 撤回提审、self_test 自测、cancel_self_test 取消自测、attach_master 挂到主包、online 上架、appoint_online 预约上架、cancel_appoint 取消预约、change_price 改价、delete 删除作品"`
	KindLabel          string          `json:"kind_label"`
	State              string          `json:"state" enum:"pending,writing,done,rejected,unknown,queue_confirm,failed,not_done" doc:"pending 已落库、等后台（先读列表再判断）；writing 请求在路上；done 网易接受、读列表确认生效了（或核对后定成生效了）；rejected 网易明确拒绝（原文见 netease_*）；unknown 结果不明（先核对，再定结论）；queue_confirm 提审、自测要排队确认（确认排队再发，或核对、定结论）；failed 没生效（准备步骤失败、本地挡住、网易说没登录，见 error_code）；not_done 核对之后定成没生效"`
	Note               string          `json:"note" doc:"审核备注（撤回提审为空）"`
	CheckApply         bool            `json:"check_apply" doc:"最近一次（要）发的请求带 is_check_apply: true（确认排队之后）"`
	Attempts           int             `json:"attempts" doc:"发过几次写请求（确认排队再发算第二次）"`
	Method             string          `json:"method"`
	Path               string          `json:"path"`
	Request            json.RawMessage `json:"request" doc:"最近一次发出去的正文；没发过时 null"`
	HTTPStatus         *int64          `json:"http_status"`
	NeteaseStatus      string          `json:"netease_status" doc:"网易回复里 status 的原文"`
	NeteaseMsg         string          `json:"netease_msg" doc:"网易回复里 msg 的原文（照显示）"`
	NeteaseErrors      json.RawMessage `json:"netease_errors" doc:"网易回复里 errors 的原文；没有时 null"`
	ErrorCode          string          `json:"error_code" doc:"代号（见接口说明）；没有时空串"`
	Reason             string          `json:"reason" doc:"平台的说明（一句话）"`
	QueueLength        *int64          `json:"queue_length" doc:"要排队确认时网易给的排队长度（确认框用）"`
	StatusBefore       string          `json:"status_before" doc:"第一次发之前读到的网易状态"`
	ReviewTimeBefore   string          `json:"apply_review_time_before" doc:"第一次发之前读到的 apply_review_time 原文"`
	StatusAfter        string          `json:"status_after" doc:"写之后（或核对时）读到的网易状态"`
	ReviewTimeAfter    string          `json:"apply_review_time_after" doc:"写之后（或核对时）读到的 apply_review_time 原文"`
	Check              *OperationCheck `json:"check" doc:"核对的结果；没核对过时 null"`
	Resolution         string          `json:"resolution" enum:"done,not_done," doc:"人定的结论；没定过时空串"`
	ResolvedBy         *int64          `json:"resolved_by"`
	ResolvedByName     *string         `json:"resolved_by_name" doc:"定结论的人现在的显示名；没定过、账号已删除时 null"`
	ResolvedByDeleted  bool            `json:"resolved_by_deleted" doc:"定结论的人的账号已删除"`
	ResolvedAt         *int64          `json:"resolved_at"`
	ResolvedFrom       string          `json:"resolved_from" doc:"定结论之前的 error_code（定结论时 error_code 清空、reason 换成\"人工定结论：…\"）；没定过时空串"`
	ConfirmedBy        *int64          `json:"confirmed_by" doc:"确认排队的人；没确认过、账号已删除时 null"`
	ConfirmedByName    *string         `json:"confirmed_by_name" doc:"确认排队的人现在的显示名；没确认过、账号已删除时 null"`
	ConfirmedByDeleted bool            `json:"confirmed_by_deleted" doc:"确认排队的人的账号已删除（confirmed_at 有、confirmed_by 为 null）"`
	ConfirmedAt        *int64          `json:"confirmed_at" doc:"确认排队的时刻；没确认过时 null"`
	// b92：删除、预约上架。
	ConfirmName      string `json:"confirm_name" doc:"删除：发起时输入的作品名；别的种类空串"`
	AppointTime      string `json:"appoint_time" doc:"预约上架：发给网易的时刻（北京时间 YYYY-MM-DD HH:MM:00）；别的种类空串"`
	RealStatusBefore *int64 `json:"item_real_status_before" doc:"删除、上架、预约这几种：写之前详情里的 item_real_status；没读到时 null"`
	AppointBefore    string `json:"appoint_online_time_before" doc:"预约、取消预约：写之前列表里的 appoint_online_time（网易给的原文，照存照给；见过的写法有 RFC 3339 与「年-月-日 时:分:秒」（参考实现），不带时区的按北京时间）"`
	AppointAfter     string `json:"appoint_online_time_after" doc:"预约、取消预约：写完（或核对时）列表里读到的 appoint_online_time 原文（时刻对不上 appoint_time_mismatch 时看它）"`
	// b102：自测、改价。
	PassCheck        *bool           `json:"pass_check" doc:"自测：发起时选的（false 机审自测、true 免机审自测，正文的 self_test_pass_check）；别的种类 null"`
	SelfTestMode     string          `json:"self_test_mode" doc:"自测：这一次是哪种（机审自测 / 免机审自测）；别的种类空串"`
	PriceNew         *PriceSet       `json:"price_new" doc:"改价：要改成的定价（发出去的）；别的种类 null"`
	PriceBefore      *PriceSet       `json:"price_before" doc:"改价：紧挨着写之前读的详情里的定价；没写过、别的种类 null"`
	PriceAfter       *PriceSet       `json:"price_after" doc:"改价：写完（或核对时）读的详情里的定价（price_mismatch 时看它）；没读过、别的种类 null"`
	StatusChanged    bool            `json:"status_changed" doc:"改价：写完（或核对时）读到的状态和写之前不一样（改价之后可能要重新审核，没见过）：页面要提示"`
	ResolveAfter     *int64          `json:"resolve_after" doc:"结果不明、等确认排队时：最早能定成没生效的时刻（离那一次写 10 分钟；核对看不出来时人工定结论也要等到这时）；别的状态 null"`
	ConfirmAfter     *int64          `json:"confirm_after" doc:"等确认排队时：最早能确认排队的时刻（离第一次请求 3 分钟）；别的状态 null"`
	SubmissionID     *int64          `json:"submission_id" doc:"从哪份已传到网易的提交上点的"`
	StartedBy        *int64          `json:"started_by" doc:"发起的人；null 是他的账号已删除"`
	StartedByName    string          `json:"started_by_name" doc:"发起的人现在的显示名；账号已删除时为空串"`
	StartedByDeleted bool            `json:"started_by_deleted" doc:"发起的人的账号已删除（started_by 为 null）"`
	CreatedAt        int64           `json:"created_at"`
	UpdatedAt        int64           `json:"updated_at"`
	WrittenAt        *int64          `json:"written_at" doc:"最近一次写请求发出的时刻"`
	FinishedAt       *int64          `json:"finished_at" doc:"有结论（done、rejected、failed、not_done）的时刻"`
	MasterItemID     string          `json:"master_item_id" doc:"挂到主包：要挂到的主包；别的种类为空串"`
	MasterName       string          `json:"master_name" doc:"挂到主包：写之前读到的主包的名字"`
	ListBefore       []SlaveEntry    `json:"list_before" doc:"挂到主包：写之前读到的主包名下的副包名单（原来的先后；永远留着），每项带写之前在不在作品列表里（in_list）、状态（status）；没写过、别的种类为空数组"`
	Missing          []SlaveEntry    `json:"missing" doc:"挂到主包：最近一次读（写完或核对）发现 list_before 里不见了的、写之前在作品列表里的（error_code slaves_missing）；没有时空数组"`
	ResidueDropped   []SlaveEntry    `json:"residue_dropped" doc:"挂到主包：最近一次读发现 list_before 里不见了的、写之前就不在作品列表里的（已删作品的残留，网易清掉的）：不发通知、不挡生效；没有时空数组"`
	RelatedChanged   []RelatedChange `json:"related_changed" doc:"挂到主包：最近一次读发现主包或原有副包（写之前在作品列表里的）变了的：状态、提审时刻、主包的 item_version、在不在作品列表里（error_code related_changed）；没有时空数组"`
	ListDigest       string          `json:"list_digest" doc:"挂到主包：发起时带回的预览里名单的摘要"`
	// RelatedChangedVersionOnly：r14。
	RelatedChangedVersionOnly bool         `json:"related_changed_version_only" doc:"挂到主包：related_changed 里只有主包的 item_version 变了（每项 minor 为真）：页面可用平常色"`
	LostAcknowledged          bool         `json:"lost_acknowledged" doc:"挂到主包：发起时放行了\"以前挂过的副包现在不在名单里\"（master_lost_slaves）"`
	Unverified                []Unverified `json:"unverified" doc:"这种操作没有实证的写法（排队确认那一条在提审时总在）"`
	Can                       OperationCan `json:"can"`
	Blockers                  []Blocker    `json:"blockers" doc:"等确认排队时：此刻确认排队会被挡住的原因（空的就能确认）；别的状态为空数组"`
}

// OperationCheck 是核对（只读网易）的结果。
type OperationCheck struct {
	CheckedAt       int64  `json:"checked_at"`
	Status          string `json:"status" doc:"核对时列表里的状态（不在列表里时空串）"`
	ApplyReviewTime string `json:"apply_review_time" doc:"核对时列表里的 apply_review_time"`
	Outcome         string `json:"outcome" enum:"effective,not_effective,unclear" doc:"effective 生效了（提审：apply_review_time 变了，或者状态进了审核；撤回：状态不再是审核中；挂到主包：这件的 dlc_type 是 slave、指向主包，主包名单里有它）；not_effective 没生效（提审 / 撤回：状态、apply_review_time 都没变；挂到主包：这件还是 off、主包名单里没有它）；unclear 看不出来"`
	Reason          string `json:"reason"`
	// Missing、ResidueDropped、RelatedChanged：挂到主包核对时（r12）。
	Missing        []SlaveEntry    `json:"missing" doc:"挂到主包：list_before 里此刻不见了的、写之前在作品列表里的；别的种类为空数组"`
	ResidueDropped []SlaveEntry    `json:"residue_dropped" doc:"挂到主包：list_before 里此刻不见了的、写之前就不在作品列表里的（残留）"`
	RelatedChanged []RelatedChange `json:"related_changed" doc:"挂到主包：主包或原有副包和写之前比变了的"`
	// Price：改价核对时（b102）。
	Price *PriceSet `json:"price" doc:"改价：核对时详情里的定价；别的种类 null"`
}

// OperationCan 是对这次操作此刻能做的（要 works.operate）。
type OperationCan struct {
	ConfirmQueue   bool `json:"confirm_queue" doc:"确认排队、再发一次（要身份确认）：等确认排队的提审、自测，没有挡住的原因"`
	Check          bool `json:"check" doc:"核对（只读）：结果不明、等确认排队"`
	ResolveDone    bool `json:"resolve_done" doc:"定成生效了（要身份确认）：最近一次核对是 effective；或者看不出来（unclear）、离那一次写 10 分钟了（还要带 confirmed_on_netease_web，见 resolve_needs_web）"`
	ResolveNotDone bool `json:"resolve_not_done" doc:"定成没生效（要身份确认）：最近一次核对是 not_effective，并且是在离那一次写 10 分钟之后做的；或者看不出来（unclear）、离那一次写 10 分钟了（还要带 confirmed_on_netease_web）"`
	// ResolveNeedsWeb：r11 W1。
	ResolveNeedsWeb bool `json:"resolve_needs_web" doc:"最近一次核对看不出来（unclear）：定结论（done、not_done 都行）要先在网易的网页上看这件作品，再带 confirmed_on_netease_web: true"`
}

type opRow struct {
	id, listingID, accountID                 int64
	platform, itemID, kind                   string
	state                                    string
	note                                     sql.NullString
	checkApply                               bool
	attempts                                 int
	request                                  sql.NullString
	httpStatus                               sql.NullInt64
	neteaseStatus, neteaseMsg, neteaseErrors sql.NullString
	errorCode, reason                        sql.NullString
	queueLength                              sql.NullInt64
	statusBefore, reviewBefore               sql.NullString
	statusAfter, reviewAfter                 sql.NullString
	checkResult                              sql.NullString
	checkedAt                                sql.NullInt64
	resolution                               sql.NullString
	resolvedBy, resolvedAt                   sql.NullInt64
	submissionID, startedBy                  sql.NullInt64
	startedByName                            sql.NullString
	createdAt, updatedAt                     int64
	writtenAt, finishedAt                    sql.NullInt64
	masterItemID, masterName                 sql.NullString
	listBefore, missing                      sql.NullString
	// b89（r12）。
	listDigest                      sql.NullString
	lostAcknowledged                bool
	relatedBefore, relatedChanged   sql.NullString
	residueDropped, resolvedFrom    sql.NullString
	confirmedBy, confirmedAt        sql.NullInt64
	resolvedByName, confirmedByName sql.NullString
	// b92。
	confirmName, appointTime, appointBefore sql.NullString
	appointAfter                            sql.NullString
	realStatusBefore                        sql.NullInt64
	// b102。
	passCheck                         sql.NullInt64
	priceNew, priceBefore, priceAfter sql.NullString
}

const opColumns = `o.id, o.listing_id, o.account_id, o.platform, o.item_id, o.kind, o.state, o.note, o.check_apply, o.attempts, o.request,
	o.http_status, o.netease_status, o.netease_msg, o.netease_errors, o.error_code, o.reason, o.queue_length, o.status_before,
	o.review_time_before, o.status_after, o.review_time_after, o.check_result, o.checked_at, o.resolution, o.resolved_by, o.resolved_at,
	o.submission_id, o.started_by, u.display_name, o.created_at, o.updated_at, o.written_at, o.finished_at, o.master_item_id, o.master_name,
	o.list_before, o.missing, o.list_digest, o.lost_acknowledged, o.related_before, o.related_changed, o.residue_dropped, o.resolved_from,
	o.confirmed_by, o.confirmed_at, (SELECT display_name FROM users WHERE users.id = o.resolved_by),
	(SELECT display_name FROM users WHERE users.id = o.confirmed_by), o.confirm_name, o.appoint_time, o.appoint_before, o.real_status_before,
	o.appoint_after, o.pass_check, o.price_new, o.price_before, o.price_after`

func scanOp(row interface{ Scan(...any) error }) (*opRow, error) {
	var o opRow
	err := row.Scan(&o.id, &o.listingID, &o.accountID, &o.platform, &o.itemID, &o.kind, &o.state, &o.note, &o.checkApply, &o.attempts,
		&o.request, &o.httpStatus, &o.neteaseStatus, &o.neteaseMsg, &o.neteaseErrors, &o.errorCode, &o.reason, &o.queueLength,
		&o.statusBefore, &o.reviewBefore, &o.statusAfter, &o.reviewAfter, &o.checkResult, &o.checkedAt, &o.resolution, &o.resolvedBy,
		&o.resolvedAt, &o.submissionID, &o.startedBy, &o.startedByName, &o.createdAt, &o.updatedAt, &o.writtenAt, &o.finishedAt, &o.masterItemID,
		&o.masterName, &o.listBefore, &o.missing, &o.listDigest, &o.lostAcknowledged, &o.relatedBefore, &o.relatedChanged, &o.residueDropped,
		&o.resolvedFrom, &o.confirmedBy, &o.confirmedAt, &o.resolvedByName, &o.confirmedByName, &o.confirmName, &o.appointTime, &o.appointBefore,
		&o.realStatusBefore, &o.appointAfter, &o.passCheck, &o.priceNew, &o.priceBefore, &o.priceAfter)
	return &o, err
}

func loadOp(ctx context.Context, q db.Querier, id int64) (*opRow, error) {
	o, err := scanOp(q.QueryRowContext(ctx, `SELECT `+opColumns+` FROM work_operations o LEFT JOIN users u ON u.id = o.started_by
		WHERE o.id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, apperr.New(http.StatusNotFound, "not_found", "没有这次作品操作")
	}
	return o, err
}

// opOf 取作品 listingID 的操作 opID（不是这件作品的 404）。
func opOf(ctx context.Context, q db.Querier, listingID, opID int64) (*opRow, error) {
	o, err := loadOp(ctx, q, opID)
	if err != nil {
		return nil, err
	}
	if o.listingID != listingID {
		return nil, apperr.New(http.StatusNotFound, "not_found", "没有这次作品操作")
	}
	return o, nil
}

func (o *opRow) check() *OperationCheck {
	if !o.checkResult.Valid {
		return nil
	}
	var c OperationCheck
	if json.Unmarshal([]byte(o.checkResult.String), &c) != nil {
		return nil
	}
	return &c
}

// resolveAfter 是最早能定成没生效的时刻（离最近一次写 ResolveWait）。
// confirmAfter 是最早能确认排队的时刻：离第一次请求（written_at：确认之前只发过一次）ConfirmWait。
func (o *opRow) confirmAfter() int64 {
	base := o.updatedAt
	if o.writtenAt.Valid {
		base = o.writtenAt.Int64
	}
	return base + int64(ConfirmWait/time.Second)
}

func (o *opRow) resolveAfter() int64 {
	base := o.updatedAt
	if o.writtenAt.Valid {
		base = o.writtenAt.Int64
	}
	return base + int64(ResolveWait/time.Second)
}

// methodOf、pathOf 是一种操作发的方法和路径（挂到主包是整份往返的更新）。
func methodOf(kind string) string {
	if kinds[kind].update {
		return http.MethodPost
	}
	return netease.WorkOperationMethod(netOp(kind))
}

func pathOf(kind, itemID string) string {
	if kinds[kind].update {
		return netease.WriteItemPath(itemID)
	}
	return netease.WorkOperationPath(itemID, netOp(kind))
}

// refsOf 是库里的名单原文（slave_list）的编号和名字；没有时空数组。
func refsOf(n sql.NullString) []SlaveRef {
	if !n.Valid {
		return []SlaveRef{}
	}
	_, refs, ok := slaveList(json.RawMessage(n.String))
	if !ok {
		return []SlaveRef{}
	}
	return refs
}

func (s *Store) view(ctx context.Context, q db.Querier, a Actor, o *opRow, l *listingRow) (*OperationView, error) {
	v := &OperationView{ID: o.id, ListingID: o.listingID, AccountID: o.accountID, Platform: o.platform, ItemID: o.itemID, Kind: o.kind,
		KindLabel: KindLabel(o.kind), State: o.state, Note: nullText(o.note), CheckApply: o.checkApply, Attempts: o.attempts,
		Method: methodOf(o.kind), Path: pathOf(o.kind, o.itemID), Request: json.RawMessage("null"),
		HTTPStatus: ptr(o.httpStatus), NeteaseStatus: nullText(o.neteaseStatus), NeteaseMsg: nullText(o.neteaseMsg),
		NeteaseErrors: json.RawMessage("null"), ErrorCode: nullText(o.errorCode), Reason: nullText(o.reason), QueueLength: ptr(o.queueLength),
		StatusBefore: nullText(o.statusBefore), ReviewTimeBefore: nullText(o.reviewBefore), StatusAfter: nullText(o.statusAfter),
		ReviewTimeAfter: nullText(o.reviewAfter), Check: o.check(), Resolution: nullText(o.resolution), ResolvedBy: ptr(o.resolvedBy),
		ResolvedByDeleted: o.resolvedAt.Valid && !o.resolvedBy.Valid, ResolvedAt: ptr(o.resolvedAt), SubmissionID: ptr(o.submissionID),
		StartedBy: ptr(o.startedBy), StartedByName: nullText(o.startedByName), StartedByDeleted: !o.startedBy.Valid, CreatedAt: o.createdAt,
		UpdatedAt: o.updatedAt, WrittenAt: ptr(o.writtenAt), FinishedAt: ptr(o.finishedAt), Blockers: []Blocker{},
		MasterItemID: nullText(o.masterItemID), MasterName: nullText(o.masterName), ListBefore: entriesOf(o.listBefore, parseRelated(o.relatedBefore)),
		Missing: []SlaveEntry{}, ResidueDropped: []SlaveEntry{}, RelatedChanged: []RelatedChange{}, ListDigest: nullText(o.listDigest),
		LostAcknowledged: o.lostAcknowledged, ResolvedFrom: nullText(o.resolvedFrom), ResolvedByName: strPtr(o.resolvedByName),
		ConfirmedBy: ptr(o.confirmedBy), ConfirmedByName: strPtr(o.confirmedByName), ConfirmedByDeleted: o.confirmedAt.Valid && !o.confirmedBy.Valid,
		ConfirmedAt: ptr(o.confirmedAt), ConfirmName: nullText(o.confirmName), AppointTime: nullText(o.appointTime),
		RealStatusBefore: ptr(o.realStatusBefore), AppointBefore: nullText(o.appointBefore),
		AppointAfter: nullText(o.appointAfter), PriceNew: priceOf(o.priceNew), PriceBefore: priceOf(o.priceBefore), PriceAfter: priceOf(o.priceAfter)}
	if o.kind == KindSelfTest && o.passCheck.Valid {
		pass := o.passCheck.Int64 == 1
		v.PassCheck, v.SelfTestMode = &pass, selfTestLabel(pass)
	}
	v.StatusChanged = o.kind == KindChangePrice && v.StatusBefore != "" && v.StatusAfter != "" && v.StatusBefore != v.StatusAfter
	for col, dst := range map[*sql.NullString]any{&o.missing: &v.Missing, &o.residueDropped: &v.ResidueDropped, &o.relatedChanged: &v.RelatedChanged} {
		if m := nullText(*col); m != "" {
			_ = json.Unmarshal([]byte(m), dst)
		}
	}
	v.RelatedChangedVersionOnly = versionOnly(v.RelatedChanged)
	if r := nullText(o.request); r != "" && json.Valid([]byte(r)) {
		v.Request = json.RawMessage(r)
	}
	if e := nullText(o.neteaseErrors); e != "" && json.Valid([]byte(e)) {
		v.NeteaseErrors = json.RawMessage(e)
	}
	v.Unverified = unverified(o.kind, nullText(o.statusBefore), kinds[o.kind].queue)
	if v.Check != nil {
		if v.Check.Missing == nil {
			v.Check.Missing = []SlaveEntry{}
		}
		if v.Check.ResidueDropped == nil {
			v.Check.ResidueDropped = []SlaveEntry{}
		}
		if v.Check.RelatedChanged == nil {
			v.Check.RelatedChanged = []RelatedChange{}
		}
	}
	open := o.state == StateUnknown || o.state == StateQueueConfirm
	if open {
		after := o.resolveAfter()
		v.ResolveAfter = &after
	}
	if o.state == StateQueueConfirm {
		after := o.confirmAfter()
		v.ConfirmAfter = &after
	}
	if !a.Operate {
		return v, nil
	}
	c := v.Check
	v.Can.Check = open || attachMissingOpen(o)
	v.Can.ResolveDone = open && c != nil && c.Outcome == OutcomeEffective
	v.Can.ResolveNotDone = open && c != nil && c.Outcome == OutcomeNotEffective && c.CheckedAt >= o.resolveAfter() && s.now() >= o.resolveAfter()
	if open && c != nil && c.Outcome == OutcomeUnclear {
		v.Can.ResolveNeedsWeb = true
		v.Can.ResolveDone = s.now() >= o.resolveAfter()
		v.Can.ResolveNotDone = v.Can.ResolveDone
	}
	if o.state == StateQueueConfirm && kinds[o.kind].queue {
		if l == nil {
			var err error
			if l, err = loadListing(ctx, q, o.listingID); err != nil {
				return nil, err
			}
		}
		list, err := s.blockers(ctx, q, l, o.kind, o.id)
		if err != nil {
			return nil, err
		}
		v.Blockers = list
		v.Can.ConfirmQueue = len(list) == 0 && s.now() >= o.confirmAfter()
	}
	return v, nil
}

// WorkView 是一件作品此刻的样子、能做的操作和最近的操作（GET /api/works/{listing_id}/operations）。
type WorkView struct {
	ListingID       int64  `json:"listing_id"`
	ComponentID     int64  `json:"component_id"`
	Name            string `json:"name" doc:"组件名（网易上的作品名）"`
	AccountID       int64  `json:"account_id"`
	AccountLabel    string `json:"account_label"`
	Platform        string `json:"platform" enum:"pe,pc"`
	ItemID          string `json:"item_id"`
	Status          string `json:"status" doc:"平台记的网易状态原文（最近一次读到的作品列表）；没读到过时空串"`
	StatusLabel     string `json:"status_label"`
	ApplyReviewTime string `json:"apply_review_time" doc:"平台记的 apply_review_time 原文（最近一次提审的时刻，UTC）；没有时空串"`
	// AppointOnlineTime：b103。
	AppointOnlineTime string  `json:"appoint_online_time" doc:"平台记的网易上的预约上架时刻（最近一次读到的作品列表里的 appoint_online_time；网页上预约的也有）：网易给的原文，照存照给；见过的写法有 RFC 3339 与「年-月-日 时:分:秒」（参考实现），不带时区的按北京时间；没有预约时空串"`
	Missing           bool    `json:"missing" doc:"网易的作品列表里已经看不到这件"`
	LastSeenAt        int64   `json:"last_seen_at" doc:"最近一次在作品列表里看到它的时刻"`
	Can               WorkCan `json:"can"`
	// MasterCandidates：挂到主包能选的主包。
	MasterCandidates []submissions.WorkOption `json:"master_candidates" doc:"挂到主包能选的主包（同一个网易账号、手机版 add-ons、在架、不是自己；出自平台定时读的作品列表）"`
	DeletedOnNetease *int64                   `json:"deleted_on_netease" doc:"平台在网易上删掉了这件作品的那次作品操作（done 的删除）；没有时 null。不为 null 时这件作品不能再做任何作品操作"`
	Review           *reviews.Brief           `json:"review" doc:"最近一轮审核的摘要（平台读到的：状态、有没有审核意见、op_time，b106）；意见原文在 GET …/review；平台还没读到过反馈时 null"`
	Dlc              *DLCState                `json:"dlc" doc:"平台挂过的主包 / 副包：最近一次做成了的挂到主包（读主包核对过）。是\"平台挂过\"，不是网易现在的状态（之后有人在网页上摘掉，这里不会变）；has_missing 为真时那次少了原有的副包、还没看到补回；没有时 null"`
	Operations       []OperationView          `json:"operations" doc:"最近的操作，新的在前"`
	HasMore          bool                     `json:"has_more" doc:"还有更早的（下一页用 before = 这一页最后一条的 id）"`
}

// WorkCan 是此刻对这件作品能发起的操作。
type WorkCan struct {
	ApplyReview  bool `json:"apply_review" doc:"能提审（要身份确认）"`
	CancelReview bool `json:"cancel_review" doc:"能撤回提审（要身份确认）"`
	AttachMaster bool `json:"attach_master" doc:"能挂到主包（要身份确认；按平台记的算，主包选哪件另查，真的发之前还会读网易再判断）"`
	// b92。
	Online        bool `json:"online" doc:"能上架（要身份确认；按平台记的算，真的发之前还会读网易再判断）"`
	AppointOnline bool `json:"appoint_online" doc:"能预约上架（同上）"`
	CancelAppoint bool `json:"cancel_appoint" doc:"能取消预约（同上）：只在有预约时——状态是 appoint_online，或审核通过且平台记着预约时刻（appoint_online_time）"`
	// b102。
	SelfTest       bool                 `json:"self_test" doc:"能自测（要身份确认；init）"`
	CancelSelfTest bool                 `json:"cancel_self_test" doc:"能取消自测（要身份确认；self_test、self_test_prepare）"`
	ChangePrice    bool                 `json:"change_price" doc:"能改价（要身份确认、confirm_price；已上架、平台记的定价方式是钻石、这个账号的定价档位表读到了——没读到时 blockers 里是 price_options_unavailable；真的发之前还会读列表和详情再判断）"`
	Delete         bool                 `json:"delete" doc:"能删除（要身份确认、confirm_name；按平台记的算，真的发之前还会读列表和详情再判断）"`
	Blockers       map[string][]Blocker `json:"blockers" doc:"按操作种类（apply_review、cancel_review、self_test、cancel_self_test、attach_master、online、appoint_online、cancel_appoint、change_price、delete 十个键总在）：不能发起的原因；能发起的是空数组。没有 works.operate 时都是假、原因为空"`
}

func (s *Store) workCan(ctx context.Context, q db.Querier, a Actor, l *listingRow) (WorkCan, error) {
	c := WorkCan{Blockers: map[string][]Blocker{}}
	for _, k := range Kinds() {
		c.Blockers[k] = []Blocker{}
		if !a.Operate {
			continue
		}
		list, err := s.blockers(ctx, q, l, k, 0)
		if err != nil {
			return c, err
		}
		c.Blockers[k] = list
	}
	c.ApplyReview = a.Operate && len(c.Blockers[KindApplyReview]) == 0
	c.CancelReview = a.Operate && len(c.Blockers[KindCancelReview]) == 0
	c.AttachMaster = a.Operate && len(c.Blockers[KindAttachMaster]) == 0
	c.Online = a.Operate && len(c.Blockers[KindOnline]) == 0
	c.AppointOnline = a.Operate && len(c.Blockers[KindAppointOnline]) == 0
	c.CancelAppoint = a.Operate && len(c.Blockers[KindCancelAppoint]) == 0
	c.Delete = a.Operate && len(c.Blockers[KindDelete]) == 0
	c.SelfTest = a.Operate && len(c.Blockers[KindSelfTest]) == 0
	c.CancelSelfTest = a.Operate && len(c.Blockers[KindCancelSelfTest]) == 0
	c.ChangePrice = a.Operate && len(c.Blockers[KindChangePrice]) == 0
	return c, nil
}

// List 是一件作品此刻的样子、能做的操作和最近的操作（新的在前；before 不为 0 时只要编号比它小的；limit 0 是默认）。
func (s *Store) List(ctx context.Context, a Actor, listingID, before int64, limit int) (*WorkView, error) {
	if !a.Operate {
		return nil, apperr.Forbidden()
	}
	l, err := loadListing(ctx, s.DB, listingID)
	if err != nil {
		return nil, err
	}
	if limit <= 0 {
		limit = DefaultPageSize
	}
	limit = min(limit, MaxPageSize)
	v := &WorkView{ListingID: l.id, ComponentID: l.componentID, Name: l.name, AccountID: l.accountID, AccountLabel: l.accountLabel,
		Platform: l.platform, ItemID: l.itemID, Status: l.status, StatusLabel: statusLabel(l.status), ApplyReviewTime: l.reviewTime,
		AppointOnlineTime: l.appoint, Missing: l.missing.Valid, LastSeenAt: l.lastSeenAt, Operations: []OperationView{}}
	if v.Can, err = s.workCan(ctx, s.DB, a, l); err != nil {
		return nil, err
	}
	if v.MasterCandidates, err = masterCandidates(ctx, s.DB, l); err != nil {
		return nil, err
	}
	if del, err := deletedOp(ctx, s.DB, l.id); err != nil {
		return nil, err
	} else if del != 0 {
		v.DeletedOnNetease = &del
	}
	if v.Dlc, err = dlcState(ctx, s.DB, l.id); err != nil {
		return nil, err
	}
	if v.Review, err = reviews.Latest(ctx, s.DB, l.id); err != nil {
		return nil, err
	}
	where, args := "", []any{listingID}
	if before > 0 {
		where, args = " AND o.id < ?", append(args, before)
	}
	rows, err := s.DB.QueryContext(ctx, `SELECT `+opColumns+` FROM work_operations o LEFT JOIN users u ON u.id = o.started_by
		WHERE o.listing_id = ?`+where+` ORDER BY o.id DESC LIMIT ?`, append(args, limit+1)...)
	if err != nil {
		return nil, err
	}
	var ops []*opRow
	for rows.Next() {
		o, err := scanOp(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		ops = append(ops, o)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(ops) > limit {
		ops, v.HasMore = ops[:limit], true
	}
	for _, o := range ops {
		ov, err := s.view(ctx, s.DB, a, o, l)
		if err != nil {
			return nil, err
		}
		v.Operations = append(v.Operations, *ov)
	}
	return v, nil
}

// Get 是一次操作。
func (s *Store) Get(ctx context.Context, a Actor, listingID, opID int64) (*OperationView, error) {
	if !a.Operate {
		return nil, apperr.Forbidden()
	}
	o, err := opOf(ctx, s.DB, listingID, opID)
	if err != nil {
		return nil, err
	}
	return s.view(ctx, s.DB, a, o, nil)
}

// Summary 是提交详情里的 work：已传到网易的提交的作品此刻的状态、能不能提审 / 撤回、最近一次操作。
type Summary struct {
	ListingID       int64  `json:"listing_id"`
	ItemID          string `json:"item_id"`
	Status          string `json:"status"`
	StatusLabel     string `json:"status_label"`
	ApplyReviewTime string `json:"apply_review_time"`
	// AppointOnlineTime：b103。
	AppointOnlineTime string          `json:"appoint_online_time" doc:"同作品操作页的 appoint_online_time：平台记的网易上的预约上架时刻（网易给的原文，照存照给；见过的写法有 RFC 3339 与「年-月-日 时:分:秒」（参考实现），不带时区的按北京时间）；没有预约时空串"`
	Can               WorkCan         `json:"can"`
	LastOperation     *OperationBrief `json:"last_operation" doc:"最近一次作品操作；没有时 null"`
	DeletedOnNetease  *int64          `json:"deleted_on_netease" doc:"作品已在网易删除（平台删的那次作品操作的编号）；没有时 null"`
	Dlc               *DLCState       `json:"dlc" doc:"平台挂过的主包 / 副包（最近一次做成了的挂到主包；是\"平台挂过\"，不是网易现在的状态）：不为 null 就是\"主包已挂\"；has_missing 为真时那次少了原有的副包"`
	SuggestedMaster   *SlaveRef       `json:"suggested_master" doc:"这份提交资料里要挂的主包（send.dlc_not_sent 为真时；挂到主包不给 master_item_id、带 submission_id 时就用它）；别的为 null"`
}

// DLCState 是平台确认过的主包 / 副包：最近一次做成了（done）的挂到主包——写完读主包核对过，或核对后定成生效了。
type DLCState struct {
	Type         string `json:"type" enum:"slave" doc:"这一版只有 slave（挂在某个主包下）"`
	MasterItemID string `json:"master_item_id"`
	MasterName   string `json:"master_name"`
	OperationID  int64  `json:"operation_id"`
	ConfirmedAt  int64  `json:"confirmed_at" doc:"核对过的时刻"`
	// HasMissing、Missing：r12 M1。
	HasMissing bool         `json:"has_missing" doc:"那次挂的时候主包名下原有的副包少了、定结论时人放行过，之后的核对还没看到它们都回来"`
	Missing    []SlaveEntry `json:"missing" doc:"少了的（同那次操作的 missing）；没有时空数组"`
}

// dlcState 是作品 listingID 平台确认过的主包 / 副包；没有时 nil。
func dlcState(ctx context.Context, q db.Querier, listingID int64) (*DLCState, error) {
	d := DLCState{Type: "slave"}
	var name, missing sql.NullString
	var at sql.NullInt64
	err := q.QueryRowContext(ctx, `SELECT id, master_item_id, master_name, COALESCE(finished_at, updated_at), missing FROM work_operations
		WHERE listing_id = ? AND kind = 'attach_master' AND state = 'done' AND master_item_id IS NOT NULL AND detached_at IS NULL
		ORDER BY id DESC LIMIT 1`, listingID).Scan(
		&d.OperationID, &d.MasterItemID, &name, &at, &missing)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	d.MasterName, d.ConfirmedAt, d.Missing = name.String, at.Int64, []SlaveEntry{}
	if missing.Valid {
		_ = json.Unmarshal([]byte(missing.String), &d.Missing)
	}
	d.HasMissing = len(d.Missing) > 0
	return &d, nil
}

// OperationBrief 是一次操作的摘要。
type OperationBrief struct {
	ID        int64  `json:"id"`
	Kind      string `json:"kind" enum:"apply_review,cancel_review,self_test,cancel_self_test,attach_master,online,appoint_online,cancel_appoint,change_price,delete"`
	State     string `json:"state" enum:"pending,writing,done,rejected,unknown,queue_confirm,failed,not_done"`
	ErrorCode string `json:"error_code"`
	CreatedAt int64  `json:"created_at"`
	UpdatedAt int64  `json:"updated_at"`
}

// Summary 给提交详情用（调用方保证 a 有 works.operate）。上架项不存在时 nil。
func (s *Store) Summary(ctx context.Context, a Actor, listingID int64) (*Summary, error) {
	l, err := loadListing(ctx, s.DB, listingID)
	if err != nil {
		if ae, ok := apperr.As(err); ok && ae.Status == http.StatusNotFound {
			return nil, nil
		}
		return nil, err
	}
	out := &Summary{ListingID: l.id, ItemID: l.itemID, Status: l.status, StatusLabel: statusLabel(l.status), ApplyReviewTime: l.reviewTime,
		AppointOnlineTime: l.appoint}
	if out.Can, err = s.workCan(ctx, s.DB, a, l); err != nil {
		return nil, err
	}
	if del, err := deletedOp(ctx, s.DB, l.id); err != nil {
		return nil, err
	} else if del != 0 {
		out.DeletedOnNetease = &del
	}
	if out.Dlc, err = dlcState(ctx, s.DB, l.id); err != nil {
		return nil, err
	}
	var b OperationBrief
	var code sql.NullString
	err = s.DB.QueryRowContext(ctx, `SELECT id, kind, state, error_code, created_at, updated_at FROM work_operations WHERE listing_id = ?
		ORDER BY id DESC LIMIT 1`, l.id).Scan(&b.ID, &b.Kind, &b.State, &code, &b.CreatedAt, &b.UpdatedAt)
	switch {
	case err == nil:
		b.ErrorCode = nullText(code)
		out.LastOperation = &b
	case !errors.Is(err, sql.ErrNoRows):
		return nil, err
	}
	return out, nil
}

// SuggestedMaster 是一份提交资料里要挂的主包（dlc_master；提交详情在 send.dlc_not_sent 时给，调用方判断）：编号和平台记的名字
// （同一网易账号、手机版的作品列表里的组件名；不在列表里时为空串）。资料里没有、不是 19 位编号时 nil。
func (s *Store) SuggestedMaster(ctx context.Context, submissionID int64) (*SlaveRef, error) {
	var accountID int64
	var master sql.NullString
	err := s.DB.QueryRowContext(ctx, `SELECT account_id, json_extract(form, '$.dlc_master') FROM submissions WHERE id = ?`, submissionID).
		Scan(&accountID, &master)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !master.Valid || !validItemID(master.String) {
		return nil, nil
	}
	out := &SlaveRef{ItemID: master.String}
	err = s.DB.QueryRowContext(ctx, `SELECT COALESCE(c.name, '') FROM listings l JOIN components c ON c.id = l.component_id
		WHERE l.account_id = ? AND l.platform = 'pe' AND l.item_id = ?`, accountID, master.String).Scan(&out.ItemName)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	return out, nil
}

// ───────────────────────── 预览 ─────────────────────────

// Preview 是发起之前看的：方法、路径、正文、此刻挡住的原因、没有实证的写法。提审、撤回提审不发任何请求（按平台记的状态判断；
// 后台真的发之前按刚读到的再判断一次）；挂到主包会发读请求（读作品列表、主包、这件作品，见 reads），不发写请求。
type Preview struct {
	Kind            string          `json:"kind" enum:"apply_review,cancel_review,self_test,cancel_self_test,attach_master,online,appoint_online,cancel_appoint,change_price,delete"`
	KindLabel       string          `json:"kind_label"`
	Method          string          `json:"method"`
	Path            string          `json:"path"`
	Body            json.RawMessage `json:"body" doc:"要发的正文（第一次发的；确认排队之后再发的同样的正文、is_check_apply 为 true）"`
	Note            string          `json:"note" doc:"规整过的审核备注"`
	Status          string          `json:"status" doc:"平台记的网易状态（最近一次读到的作品列表）"`
	StatusLabel     string          `json:"status_label"`
	ApplyReviewTime string          `json:"apply_review_time"`
	AllowedStatuses []string        `json:"allowed_statuses" doc:"这种操作在哪些状态下能做"`
	Blockers        []Blocker       `json:"blockers" doc:"此刻挡住的原因；空的就能发起"`
	Unverified      []Unverified    `json:"unverified"`
	// 挂到主包另有的。
	Reads     []string        `json:"reads" doc:"这次预览发了哪些读请求（挂到主包：作品列表、主包的详情、这件作品的详情；读不下去的后面就不读了）；别的种类为空数组"`
	Master    *PreviewMaster  `json:"master" doc:"挂到主包：主包和它此刻的名单（读到的）；别的种类 null"`
	DLCInfo   json.RawMessage `json:"dlc_info" doc:"挂到主包：要发的 dlc_info（名单每一项原文、先后不变，末尾是自己）；读不全时 null；别的种类 null"`
	OtherKeys string          `json:"other_keys" doc:"挂到主包：正文里 dlc_info 以外的键怎么来（照这件作品的最新详情原样）；body 为 null"`
	// ListDigest、Lost：r12 M4、M1。
	ListDigest string `json:"list_digest" doc:"挂到主包：读到的主包名单的摘要（各项 item_id 按先后用逗号连起来的 SHA-256，十六进制小写）；发起时原样带回（必填）。后台真发之前读到的名单算出来不一样就不发（list_changed）。读不全时空串"`
	// Work、AppointTime：删除、上架、预约、取消预约（b92）。
	Work        *PreviewWork `json:"work" doc:"删除、上架、预约、取消预约：预览时读到的这件作品（作品名、状态、item_real_status、上架时刻、定价、主包 / 副包、前置）；别的种类 null"`
	AppointTime string       `json:"appoint_time" doc:"预约上架：发给网易的时刻（北京时间 YYYY-MM-DD HH:MM:00，预览带了 appoint_time 时）"`
	// b102：自测、改价。
	PassCheck     bool                          `json:"pass_check" doc:"自测：这次预览的 pass_check"`
	SelfTestModes []SelfTestMode                `json:"self_test_modes" doc:"自测：两种（机审自测、免机审自测）的叫法和出处；别的种类空数组"`
	PriceNew      *PriceSet                     `json:"price_new" doc:"改价：要改成的定价（预览带了 price_rank 时）；别的 null。现价在 work 的 price_type、price、price_rank"`
	PriceRanks    []submissions.PriceRankOption `json:"price_ranks" doc:"改价：这个账号钻石定价的全部档位（表单配置，按 price 升序）；别的种类、配置没读到时空数组"`
	PriceChoices  []PriceSet                    `json:"price_choices" doc:"改价：此刻能改成的——下标和价格两种口径都和现在相邻的档（一次只能调一档；按钻石数从低到高）；读不出现价、现价和档位表对不上时空数组"`
	PriceRules    *PriceRules                   `json:"price_rules" doc:"改价：网易的改价规矩（改后 24 小时才能再改、30 天最多 3 次）和这件作品平台记得的上一次改价、近 30 天的次数、最早可以再改的时刻，另有一句醒目的提示；别的种类 null"`
	Lost          []SlaveEntry                  `json:"lost" doc:"挂到主包：以前对这个主包的挂到主包操作（任何作品）写之前在名单里、在作品列表里的副包，和挂成了的作品自己，此刻不在主包名单里的（其中有没放行过的时 blockers 里有 master_lost_slaves，除非预览带了 lost_acknowledged；放行过的照旧列出、acknowledged 为 true）；每项的 in_list / status 是此刻读到的（此刻在不在本账号的作品列表里、此刻的状态；不在时 status 为空串）；别的种类为空数组"`
}

func checkKind(kind string) (kindSpec, error) {
	spec, ok := kinds[kind]
	if !ok {
		return spec, apperr.BadRequest("bad_kind", "kind 是 apply_review、cancel_review、self_test、cancel_self_test、attach_master、online、appoint_online、cancel_appoint、change_price 或 delete")
	}
	return spec, nil
}

// prepare 是发起、预览共用的检查：权限 403、种类 400 bad_kind、备注 400 bad_note、作品 404。
func (s *Store) prepare(ctx context.Context, a Actor, listingID int64, kind, note string) (*listingRow, kindSpec, string, error) {
	if !a.Operate {
		return nil, kindSpec{}, "", apperr.Forbidden()
	}
	spec, err := checkKind(kind)
	if err != nil {
		return nil, spec, "", err
	}
	if note, err = NormalizeNote(note); err != nil {
		return nil, spec, "", err
	}
	if !spec.note && note != "" {
		return nil, spec, "", apperr.BadRequest("bad_note", spec.label+"不带审核备注")
	}
	l, err := loadListing(ctx, s.DB, listingID)
	if err != nil {
		return nil, spec, "", err
	}
	return l, spec, note, nil
}

// Preview 见 Preview 类型（in 的 Kind、Note；挂到主包另用 MasterItemID、SubmissionID）。
func (s *Store) Preview(ctx context.Context, a Actor, listingID int64, in StartInput) (*Preview, error) {
	kind := in.Kind
	l, spec, note, err := s.prepare(ctx, a, listingID, kind, in.Note)
	if err != nil {
		return nil, err
	}
	if err := checkInput(ctx, s.DB, l, in); err != nil {
		return nil, err
	}
	list, err := s.blockers(ctx, s.DB, l, kind, 0)
	if err != nil {
		return nil, err
	}
	p := &Preview{Kind: kind, KindLabel: spec.label, Method: methodOf(kind), Path: pathOf(kind, l.itemID),
		Body: requestBody(kind, note, false, in.PassCheck), Note: note, Status: l.status, StatusLabel: statusLabel(l.status), ApplyReviewTime: l.reviewTime,
		AllowedStatuses: spec.allowed, Blockers: list, Unverified: unverified(kind, l.status, spec.queue), Reads: []string{}, Lost: []SlaveEntry{},
		DLCInfo: json.RawMessage("null"), PassCheck: in.PassCheck, SelfTestModes: []SelfTestMode{}, PriceRanks: []submissions.PriceRankOption{},
		PriceChoices: []PriceSet{}}
	if kind == KindSelfTest {
		p.SelfTestModes = selfTestModes
	}
	if kind == KindAttachMaster {
		if err := s.previewAttach(ctx, p, l, in); err != nil {
			return nil, err
		}
	}
	if spec.lifecycle {
		if err := s.previewLifecycle(ctx, p, l, in); err != nil {
			return nil, err
		}
	}
	if p.Blockers == nil {
		p.Blockers = []Blocker{}
	}
	if p.PriceRanks == nil {
		p.PriceRanks = []submissions.PriceRankOption{}
	}
	if p.PriceChoices == nil {
		p.PriceChoices = []PriceSet{}
	}
	return p, nil
}

// previewAttach 补上挂到主包的预览：主包（要在候选里），读作品列表、主包、这件作品（读不下去的后面不读），把读到的名单、要发的
// dlc_info、挡住的原因写进 p。
func (s *Store) previewAttach(ctx context.Context, p *Preview, l *listingRow, in StartInput) error {
	master, err := resolveMaster(ctx, s.DB, l, in)
	if err != nil {
		return err
	}
	more, name, err := masterBlockers(ctx, s.DB, l, master)
	if err != nil {
		return err
	}
	p.Blockers = append(p.Blockers, more...)
	p.Body = json.RawMessage("null")
	p.OtherKeys = "照这件作品的最新详情原样带回（去掉只读的键、为空的 pri_effect_type / sub_effect_type）；末尾 is_check_apply: false"
	if s.Writer == nil {
		p.Master = &PreviewMaster{ItemID: master, Name: name, Slaves: []SlaveEntry{}}
		return nil
	}
	plan, blocked := s.attachPlanFor(ctx, l.accountID, l.platform, l.itemID, master, name)
	p.Master = plan.master
	// 读的先后：作品列表 → 这件作品 → 主包（读不下去的后面就不读）。
	p.Reads = append(p.Reads, "作品列表")
	if !slices.ContainsFunc(blocked, func(b Blocker) bool { return b.Code == "list_failed" || b.Code == "list_incomplete" }) {
		p.Reads = append(p.Reads, "这件作品的详情")
		if !slices.ContainsFunc(blocked, func(b Blocker) bool {
			return b.Code == "base_read_failed" || b.Code == "self_shape_unknown" || b.Code == "already_attached" || b.Code == "already_slave" ||
				b.Code == "self_is_master"
		}) {
			p.Reads = append(p.Reads, "主包的详情")
		}
	}
	if plan.dlcInfo != nil {
		p.DLCInfo = json.RawMessage(plan.dlcInfo)
	}
	p.ListDigest = plan.digest
	p.Blockers = append(p.Blockers, blocked...)
	if plan.refs != nil {
		lost, err := lostSlaves(ctx, s.DB, l.accountID, 0, master, l.itemID, plan.refs)
		if err != nil {
			return err
		}
		// lost 每项的 in_list / status 是此刻读到的（此刻在不在本账号的作品列表里、此刻的状态；不在时空串）。
		for i := range lost {
			it, ok := plan.items0[lost[i].ItemID]
			lost[i].InList, lost[i].Status = ok, it.Status
		}
		p.Lost = lost
		if len(unacked(lost)) > 0 && !in.LostAcknowledged {
			p.Blockers = append(p.Blockers, lostBlocker(lost))
		}
	}
	return nil
}

// ───────────────────────── 发起 ─────────────────────────

// StartInput 是发起一次操作。
type StartInput struct {
	Kind         string
	Note         string
	SubmissionID *int64 // 从哪份已传到网易的提交上点的（可空）
	MasterItemID string // 挂到主包：要挂到的主包（没给、带了 SubmissionID 时取那份提交资料里的 dlc_master）
	// ListDigest：挂到主包发起时带回预览给的名单摘要（必填，r12 M4）；后台真发之前读到的名单和它对不上就不发（list_changed）。
	ListDigest string
	// LostAcknowledged：挂到主包发起时放行"以前挂过的副包现在不在名单里"（master_lost_slaves，r12 M1）。预览带它时不列这一条。
	LostAcknowledged bool
	// ConfirmName：删除要输入作品名（逐字等于网易上的名字，b92）。发起时只看形状（不空、不超过 MaxConfirmNameRunes 个字）；和网易上的
	// 名字比只在后台紧挨着写之前、用刚读的详情里的名字比（b103：人是照预览里详情的名字输入的，平台记的列表里的名字可能没同步）。
	ConfirmName string
	// AppointTime：预约上架的时刻（北京时间 YYYY-MM-DD HH:MM）。
	AppointTime string
	// PassCheck：自测选免机审（正文的 self_test_pass_check，b102）；别的种类不带。
	PassCheck bool
	// PriceRank、ConfirmPrice：改价的新档位和确认的新价钻石数（b102；预览时可以不带）；别的种类不带。
	PriceRank    *int64
	ConfirmPrice *int64
}

// CheckStart 是发起之前、不用身份确认就能判定的拒绝（403、400 bad_kind / bad_note / bad_submission / bad_master、404、409
// work_blocked）。
func (s *Store) CheckStart(ctx context.Context, a Actor, listingID int64, in StartInput) error {
	_, _, _, _, err := s.startPrecheck(ctx, s.DB, a, listingID, in)
	return err
}

// checkInput 是预览、发起都要的：只有挂到主包带 master_item_id（400 bad_master）；submission_id 要是这件作品的、已传到网易的
// 提交（400 bad_submission）。
func checkInput(ctx context.Context, q db.Querier, l *listingRow, in StartInput) error {
	if in.Kind != KindAttachMaster && strings.TrimSpace(in.MasterItemID) != "" {
		return apperr.BadRequest("bad_master", "只有挂到主包带 master_item_id")
	}
	if in.Kind != KindDelete && in.ConfirmName != "" {
		return apperr.BadRequest("bad_confirm_name", "只有删除带 confirm_name")
	}
	if in.Kind != KindAppointOnline && in.AppointTime != "" {
		return apperr.BadRequest("bad_appoint_time", "只有预约上架带 appoint_time")
	}
	if err := selfTestPriceInput(in); err != nil {
		return err
	}

	if in.SubmissionID == nil {
		return nil
	}
	var state string
	var listing, sendListing sql.NullInt64
	var sendItem sql.NullString
	err := q.QueryRowContext(ctx, `SELECT s.state, s.listing_id, x.listing_id, x.item_id FROM submissions s
		LEFT JOIN submission_sends x ON x.submission_id = s.id WHERE s.id = ?`, *in.SubmissionID).Scan(&state, &listing, &sendListing, &sendItem)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if err != nil || state != "sent" || (listing.Int64 != l.id && sendListing.Int64 != l.id && sendItem.String != l.itemID) {
		return apperr.BadRequest("bad_submission", "submission_id 要是这件作品的、已传到网易的提交")
	}
	return nil
}

func (s *Store) startPrecheck(ctx context.Context, q db.Querier, a Actor, listingID int64, in StartInput) (*listingRow, string, string,
	*PriceSet, error) {
	l, _, note, err := s.prepare(ctx, a, listingID, in.Kind, in.Note)
	if err != nil {
		return nil, "", "", nil, err
	}
	if err := checkInput(ctx, q, l, in); err != nil {
		return nil, "", "", nil, err
	}
	list, err := s.blockers(ctx, q, l, in.Kind, 0)
	if err != nil {
		return nil, "", "", nil, err
	}
	master := ""
	if in.Kind == KindAttachMaster {
		if master, err = resolveMaster(ctx, q, l, in); err != nil {
			return nil, "", "", nil, err
		}
		if !validDigest(in.ListDigest) {
			return nil, "", "", nil, apperr.BadRequest("bad_list_digest", "挂到主包要带预览给的 list_digest（64 位小写十六进制）：先预览")
		}
		more, _, err := masterBlockers(ctx, q, l, master)
		if err != nil {
			return nil, "", "", nil, err
		}
		list = append(list, more...)
	}
	var price *PriceSet
	switch in.Kind {
	case KindDelete:
		// 删除要人输入作品名（照预览里详情的名字）：这里只看形状；后台紧挨着写之前读详情，名字不一样就不发（name_changed）。
		if strings.TrimSpace(in.ConfirmName) == "" || utf8.RuneCountInString(in.ConfirmName) > MaxConfirmNameRunes {
			return nil, "", "", nil, apperr.BadRequest("bad_confirm_name", fmt.Sprintf("删除要带 confirm_name：预览里的作品名，不超过 %d 个字", MaxConfirmNameRunes))
		}
	case KindAppointOnline:
		if _, err := ParseAppointTime(in.AppointTime, s.now()); err != nil {
			return nil, "", "", nil, err
		}
	case KindChangePrice:
		// 改价：档位要在表单配置里、confirm_price 要等于那一档的钻石数（400）；按平台记的现价先挡一次（后台写之前按详情再判断）。
		w, ranks, blocked, err := s.priceWanted(ctx, l.accountID, in.PriceRank, in.ConfirmPrice, true)
		if err != nil {
			return nil, "", "", nil, err
		}
		if blocked != nil && !slices.ContainsFunc(list, func(b Blocker) bool { return b.Code == blocked.Code }) {
			list = append(list, *blocked)
		}
		price = w
		list = append(list, priceStartBlockers(l, w, ranks)...)
	}
	if err := blockedErr(list); err != nil {
		return nil, "", "", nil, err
	}
	return l, note, master, price, nil
}

// Start 发起一次操作（身份确认由接口层在调用之前做）：落库成 pending、叫醒后台；后台读列表、按最新状态再判断、发（Run）。
// 拒绝同 CheckStart；同时点两次的第二次 409 work_blocked（operation_open）。
func (s *Store) Start(ctx context.Context, a Actor, listingID int64, in StartInput) (*OperationView, error) {
	if _, _, _, _, err := s.startPrecheck(ctx, s.DB, a, listingID, in); err != nil {
		return nil, err
	}
	var id int64
	err := db.Tx(ctx, s.DB, func(tx *sql.Tx) error {
		l, note, master, price, err := s.startPrecheck(ctx, tx, a, listingID, in)
		if err != nil {
			return err
		}
		now := s.now()
		// 挂到主包：主包的名字先从候选（平台的作品列表）里填上，后台读到主包的详情再换成详情里的。
		masterName := ""
		if master != "" {
			_ = tx.QueryRowContext(ctx, `SELECT COALESCE(c.name, '') FROM listings x JOIN components c ON c.id = x.component_id
				WHERE x.account_id = ? AND x.platform = 'pe' AND x.item_id = ?`, l.accountID, master).Scan(&masterName)
		}
		appoint := ""
		if in.Kind == KindAppointOnline {
			appoint, _ = ParseAppointTime(in.AppointTime, now)
		}
		var pass any
		if in.Kind == KindSelfTest {
			pass = in.PassCheck
		}
		res, err := tx.ExecContext(ctx, `INSERT INTO work_operations (listing_id, account_id, platform, item_id, kind, state, note,
			submission_id, started_by, created_at, updated_at, master_item_id, master_name, list_digest, lost_acknowledged, confirm_name, appoint_time,
			pass_check, price_new)
			VALUES (?, ?, ?, ?, ?, 'pending', NULLIF(?, ''), ?, ?, ?, ?, NULLIF(?, ''), NULLIF(?, ''), NULLIF(?, ''), ?, NULLIF(?, ''), NULLIF(?, ''), ?, ?)`,
			l.id, l.accountID, l.platform, l.itemID, in.Kind, note, in.SubmissionID, a.UserID, now, now, master, masterName, in.ListDigest,
			in.LostAcknowledged && master != "", in.ConfirmName, appoint, pass, priceText(price))
		if err != nil {
			if strings.Contains(err.Error(), "UNIQUE") {
				return blockedErr([]Blocker{{Code: "operation_open", Detail: "这件作品有没定结论的作品操作"}})
			}
			return err
		}
		id, _ = res.LastInsertId()
		detail := map[string]any{"kind": in.Kind, "listing_id": l.id, "item_id": l.itemID, "account_id": l.accountID, "status": l.status}
		if note != "" {
			detail["note"] = note
		}
		if in.SubmissionID != nil {
			detail["submission_id"] = *in.SubmissionID
		}
		if in.Kind == KindDelete {
			detail["confirm_name_runes"] = len([]rune(in.ConfirmName))
		}
		if appoint != "" {
			detail["appoint_time"] = appoint
		}
		if in.Kind == KindSelfTest {
			detail["pass_check"] = in.PassCheck
		}
		if price != nil {
			// 改价：要改成的、平台记的现价（钻石数；价格不是敏感信息）。
			priceAudit(detail, "price_new", price)
			detail["price_type_recorded"], detail["price_recorded"] = l.priceType, l.price
		}
		if master != "" {
			detail["master_item_id"], detail["list_digest"] = master, in.ListDigest
			if in.LostAcknowledged {
				detail["lost_acknowledged"] = true
			}
		}
		return s.audit(ctx, tx, ActionStarted, id, detail)
	})
	if err != nil {
		return nil, err
	}
	s.wake()
	return s.Get(ctx, a, listingID, id)
}

// ───────────────────────── 确认排队 ─────────────────────────

// CheckConfirmQueue 是确认排队之前、不用身份确认就能判定的拒绝：403、404、409 bad_state（不是等确认排队的提审）、409
// work_blocked。
func (s *Store) CheckConfirmQueue(ctx context.Context, a Actor, listingID, opID int64) error {
	_, err := s.confirmPrecheck(ctx, s.DB, a, listingID, opID)
	return err
}

func (s *Store) confirmPrecheck(ctx context.Context, q db.Querier, a Actor, listingID, opID int64) (*opRow, error) {
	if !a.Operate {
		return nil, apperr.Forbidden()
	}
	o, err := opOf(ctx, q, listingID, opID)
	if err != nil {
		return nil, err
	}
	if o.state != StateQueueConfirm || !kinds[o.kind].queue {
		return nil, errBadState(o.state)
	}
	// 离第一次请求不到 3 分钟不让确认（r11 W2）：网易可能已经收下、列表一时没变。后台再发之前还会读一次列表，状态或
	// apply_review_time 变了就不发（changed_before_confirm）。
	if after := o.confirmAfter(); s.now() < after {
		return nil, &RetryError{After: time.Duration(after-s.now()) * time.Second, app: apperr.New(http.StatusConflict, "confirm_too_soon",
			fmt.Sprintf("离第一次请求不到 %d 分钟：先在网易的网页上看这件是不是已经在排队 / 审核，过一会儿再确认", int(ConfirmWait/time.Minute)))}
	}
	l, err := loadListing(ctx, q, listingID)
	if err != nil {
		return nil, err
	}
	list, err := s.blockers(ctx, q, l, o.kind, o.id)
	if err != nil {
		return nil, err
	}
	return o, blockedErr(list)
}

func errBadState(state string) error {
	return apperr.New(http.StatusConflict, "bad_state", "这次作品操作现在是「"+stateLabel(state)+"」，不能这样操作")
}

// ConfirmQueue 确认排队（queue_confirm → pending，这一次带 is_check_apply: true；身份确认由接口层做）。后台再发之前先读列表：
// 状态或 apply_review_time 和第一次发之前不一样了（第一次可能已经生效）就不发，转成结果不明。
func (s *Store) ConfirmQueue(ctx context.Context, a Actor, listingID, opID int64) (*OperationView, error) {
	if _, err := s.confirmPrecheck(ctx, s.DB, a, listingID, opID); err != nil {
		return nil, err
	}
	err := db.Tx(ctx, s.DB, func(tx *sql.Tx) error {
		o, err := s.confirmPrecheck(ctx, tx, a, listingID, opID)
		if err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, `UPDATE work_operations SET state = 'pending', check_apply = 1, error_code = NULL, reason = NULL,
			confirmed_by = ?, confirmed_at = ?, updated_at = ? WHERE id = ? AND state = 'queue_confirm'`, a.UserID, s.now(), s.now(), o.id)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n != 1 {
			return errBadState(o.state)
		}
		return s.audit(ctx, tx, ActionQueueConfirmed, o.id, map[string]any{"kind": o.kind, "queue_length": ptr(o.queueLength)})
	})
	if err != nil {
		return nil, err
	}
	s.wake()
	return s.Get(ctx, a, listingID, opID)
}

// ───────────────────────── 核对、定结论 ─────────────────────────

// effect 判断一次操作生效了没有：拿第一次发之前读到的状态、apply_review_time 和此刻的比。
//   - 提审：apply_review_time 变了 → 生效；状态、apply_review_time 都没变 → 没生效；状态从能提审的变成了审核中、待上架 →
//     生效；别的看不出来。
//   - 撤回提审：状态不再是 preparing / reviewing、apply_review_time 没变 → 生效；状态、apply_review_time 都没变 → 没生效；别的
//     看不出来。
func effect(kind, statusBefore, timeBefore, status, reviewTime string, found bool) (string, string) {
	if !found {
		return OutcomeUnclear, "网易的作品列表里没有这件作品"
	}
	if outcome, why, ok := selfTestEffect(kind, statusBefore, status); ok {
		return outcome, why
	}
	timeChanged := reviewTime != "" && reviewTime != timeBefore
	same := status == statusBefore && !timeChanged
	switch kind {
	case KindApplyReview:
		switch {
		case timeChanged:
			return OutcomeEffective, "apply_review_time 变成了 " + reviewTime + "（状态「" + statusLabel(status) + "」）"
		case same:
			return OutcomeNotEffective, "状态还是「" + statusLabel(status) + "」，apply_review_time 没变"
		case slices.Contains([]string{netease.ItemStatusPreparing, netease.ItemStatusReviewing, netease.ItemStatusAccept}, status):
			return OutcomeEffective, "状态从「" + statusLabel(statusBefore) + "」变成了「" + statusLabel(status) + "」"
		}
	case KindCancelReview:
		review := status == netease.ItemStatusPreparing || status == netease.ItemStatusReviewing
		switch {
		case !review && !timeChanged:
			return OutcomeEffective, "状态从「" + statusLabel(statusBefore) + "」变成了「" + statusLabel(status) + "」"
		case same:
			return OutcomeNotEffective, "状态还是「" + statusLabel(status) + "」，apply_review_time 没变"
		}
	}
	return OutcomeUnclear, "状态从「" + statusLabel(statusBefore) + "」变成了「" + statusLabel(status) + "」，apply_review_time " +
		map[bool]string{true: "变了", false: "没变"}[timeChanged] + "：看不出来"
}

// readItem 读一次这个账号的作品列表（读请求，走账号的队列），镜像进平台的上架项，取出这件作品的状态和 apply_review_time。
// complete 为假时列表不完整：没找到不能当"列表里没有"。
func (s *Store) readItem(ctx context.Context, accountID int64, platform, itemID string) (status, reviewTime string, found, complete bool, err error) {
	list, err := s.readList(ctx, accountID, platform)
	if err != nil {
		return "", "", false, false, err
	}
	if it, ok := list.items[itemID]; ok {
		return it.Status, it.ApplyReviewTime, true, list.complete, nil
	}
	return "", "", false, list.complete, nil
}

// Check 核对结果不明（或等确认排队）的操作（只读网易）：读列表里这件作品的状态和 apply_review_time，和第一次发之前的比
// （effect）；挂到主包读主包和这件作品的详情（attachRead）。结果存下、审计；网易读不了时同读接口的错误（409
// netease_unavailable、502 netease_error）；列表不完整、没看到这件时 409 list_incomplete（不记）。
func (s *Store) Check(ctx context.Context, a Actor, listingID, opID int64) (*OperationView, error) {
	if !a.Operate {
		return nil, apperr.Forbidden()
	}
	o, err := opOf(ctx, s.DB, listingID, opID)
	if err != nil {
		return nil, err
	}
	if o.state != StateUnknown && o.state != StateQueueConfirm && !attachMissingOpen(o) {
		return nil, errBadState(o.state)
	}
	if s.Writer == nil {
		return nil, apperr.New(http.StatusConflict, "sender_unavailable", "服务没有接上网易")
	}
	c := OperationCheck{CheckedAt: s.now(), Missing: []SlaveEntry{}, ResidueDropped: []SlaveEntry{}, RelatedChanged: []RelatedChange{}}
	var missingText, residueText, changedText, code, priceAfterText any
	appointText := ""
	newlyMissing, newlyChanged := false, false
	if kinds[o.kind].update {
		// 挂到主包：读作品列表、主包和这件作品（attachVerify）。
		v, err := s.attachVerify(ctx, o)
		if err != nil {
			return nil, readErr(err)
		}
		c.Outcome, c.Reason, c.Status, c.Missing, c.ResidueDropped, c.RelatedChanged = v.outcome, v.reason, v.status, v.missing, v.residue, v.changed
		missingText, residueText, changedText = jsonText(v.missing), jsonText(v.residue), jsonText(v.changed)
		switch {
		case len(v.missing) > 0:
			code = "slaves_missing"
		case len(v.changed) > 0:
			code = "related_changed"
		}
		newlyMissing = len(v.missing) > 0 && !hasEntries(o.missing)
		var before []RelatedChange
		_ = json.Unmarshal([]byte(nullText(o.relatedChanged)), &before)
		newlyChanged = len(v.changed) > 0 && len(before) == 0
	} else if kinds[o.kind].lifecycle {
		// 删除、上架、预约、取消预约：读作品列表（lifecycleEffect）；列表不完整、没看到这件 → 409 list_incomplete（这次不记）。
		lr, err := s.lifecycleRead(ctx, o)
		if err != nil {
			return nil, readErr(err)
		}
		c.Outcome, c.Reason, c.Status, appointText = lr.outcome, lr.why, lr.status, lr.appoint
		if lr.price != nil {
			priceAfterText = priceText(lr.price)
			c.Price = lr.price
		}
		if lc := lifecycleCode(o.kind, lr.why); lc != "" && lr.outcome == OutcomeUnclear {
			code = lc
		}
	} else {
		status, reviewTime, found, complete, err := s.readItem(ctx, o.accountID, o.platform, o.itemID)
		if err != nil {
			return nil, err
		}
		if !found && !complete {
			// 列表不完整时"没看到"下不了结论：这次不记，让人过一会儿再核对。
			return nil, apperr.New(http.StatusConflict, "list_incomplete", "作品列表不完整，没看到这件作品：过一会儿再核对（这次没记）")
		}
		c.Status, c.ApplyReviewTime = status, reviewTime
		c.Outcome, c.Reason = effect(o.kind, nullText(o.statusBefore), nullText(o.reviewBefore), status, reviewTime, found)
	}
	text, _ := json.Marshal(c)
	err = db.Tx(ctx, s.DB, func(tx *sql.Tx) error {
		// 挂到主包的三样每次都照这次读到的记（空的记成空数组：少了的回来了就清掉）；还没定结论的，error_code 跟着改。
		res, err := tx.ExecContext(ctx, `UPDATE work_operations SET check_result = ?, checked_at = ?, status_after = NULLIF(?, ''),
			review_time_after = NULLIF(?, ''), missing = COALESCE(?, missing), residue_dropped = COALESCE(?, residue_dropped),
			related_changed = COALESCE(?, related_changed), appoint_after = COALESCE(NULLIF(?, ''), appoint_after),
			price_after = COALESCE(?, price_after),
			base_error_code = CASE WHEN ? IS NOT NULL AND COALESCE(error_code, '') NOT IN ('slaves_missing', 'related_changed')
				THEN error_code ELSE base_error_code END,
			error_code = CASE WHEN state NOT IN ('unknown', 'queue_confirm') THEN error_code
				WHEN ? IS NOT NULL THEN ?
				WHEN ? IS NOT NULL AND error_code IN ('slaves_missing', 'related_changed') THEN COALESCE(base_error_code, 'not_reflected')
				ELSE error_code END, updated_at = ?
			WHERE id = ? AND state = ?`,
			string(text), c.CheckedAt, c.Status, c.ApplyReviewTime, missingText, residueText, changedText, appointText, priceAfterText, code, code, code,
			missingText,
			c.CheckedAt, o.id, o.state)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n != 1 {
			return apperr.New(http.StatusConflict, "revision_conflict", "这次作品操作刚被改过，重新看一下")
		}
		detail := map[string]any{"kind": o.kind, "outcome": c.Outcome, "status": c.Status, "apply_review_time": c.ApplyReviewTime}
		if kinds[o.kind].update {
			detail["master_item_id"] = nullText(o.masterItemID)
			auditMissing(detail, c.Missing)
			detail["residue_dropped"], detail["related_changed"] = len(c.ResidueDropped), len(c.RelatedChanged)
		}
		priceAudit(detail, "price_after", c.Price)
		return s.audit(ctx, tx, ActionChecked, o.id, detail)
	})
	if err != nil {
		return nil, err
	}
	if newlyMissing {
		s.alertMissing(ctx, o, c.Missing)
	}
	if newlyChanged {
		s.alertRelated(ctx, o, c.RelatedChanged)
	}
	s.changed()
	return s.Get(ctx, a, listingID, opID)
}

// ResolveInput 是定结论的请求。
type ResolveInput struct {
	Decision string // DecisionDone 或 DecisionNotDone
	// ConfirmedOnNeteaseWeb：最近一次核对看不出来时要为真（r11 W1）。
	ConfirmedOnNeteaseWeb bool
	// MissingAcknowledged：挂到主包、最近一次读的 missing 不空时要为真（r12 M1）。
	MissingAcknowledged bool
}

// CheckResolve 是定结论之前、不用身份确认就能判定的拒绝。
func (s *Store) CheckResolve(ctx context.Context, a Actor, listingID, opID int64, in ResolveInput) error {
	_, err := s.resolvePrecheck(ctx, s.DB, a, listingID, opID, in)
	return err
}

// MissingError 是 409 missing_unacknowledged：reasons 是当时 missing 里的作品编号。
type MissingError struct {
	IDs []string
	app *apperr.Error
}

func (e *MissingError) Error() string          { return e.app.Message }
func (e *MissingError) Unwrap() error          { return e.app }
func (e *MissingError) ErrorReasons() []string { return e.IDs }

func (s *Store) resolvePrecheck(ctx context.Context, q db.Querier, a Actor, listingID, opID int64, in ResolveInput) (*opRow, error) {
	decision, confirmedWeb := in.Decision, in.ConfirmedOnNeteaseWeb
	if !a.Operate {
		return nil, apperr.Forbidden()
	}
	if decision != DecisionDone && decision != DecisionNotDone {
		return nil, apperr.BadRequest("bad_decision", "decision 是 done（生效了）或 not_done（没生效）")
	}
	o, err := opOf(ctx, q, listingID, opID)
	if err != nil {
		return nil, err
	}
	if o.state != StateUnknown && o.state != StateQueueConfirm {
		return nil, errBadState(o.state)
	}
	c := o.check()
	if c == nil {
		return nil, apperr.New(http.StatusConflict, "check_required", "先核对（POST …/check）再定结论")
	}
	// 挂到主包少了原有的副包（r12 M1）：定结论（生效、没生效都是）要人明说知道少了。
	if o.kind == KindAttachMaster && hasEntries(o.missing) && !in.MissingAcknowledged {
		var missing []SlaveEntry
		_ = json.Unmarshal([]byte(o.missing.String), &missing)
		ids := make([]string, 0, len(missing))
		for _, m := range missing {
			ids = append(ids, m.ItemID)
		}
		return nil, &MissingError{IDs: ids, app: apperr.New(http.StatusConflict, "missing_unacknowledged",
			"主包名下原有的副包少了："+entryText(missing)+"。先在网易的网页上补回再核对；要定结论得带 missing_acknowledged: true")}
	}
	// 核对看不出来（r11 W1）：由人在网易的网页上看过之后定（done、not_done 都行），离那一次写至少 ResolveWait。
	if c.Outcome == OutcomeUnclear {
		after := o.resolveAfter()
		switch {
		case !confirmedWeb:
			return nil, apperr.BadRequest("confirmation_required",
				"最近一次核对看不出来："+c.Reason+"。先在网易的网页上看这件作品，再带 confirmed_on_netease_web: true 定结论")
		case s.now() < after:
			return nil, &RetryError{After: time.Duration(after-s.now()) * time.Second, app: apperr.New(http.StatusConflict, "resolve_too_soon",
				fmt.Sprintf("离那一次写不到 %d 分钟：列表可能还没变，等一会儿再核对、再定", int(ResolveWait/time.Minute)))}
		}
		return o, nil
	}
	switch decision {
	case DecisionDone:
		if c.Outcome != OutcomeEffective {
			return nil, apperr.New(http.StatusConflict, "check_not_effective", "最近一次核对没显示生效："+c.Reason)
		}
	case DecisionNotDone:
		after := o.resolveAfter()
		switch {
		case c.Outcome != OutcomeNotEffective:
			return nil, apperr.New(http.StatusConflict, "check_not_conclusive", "最近一次核对没显示没生效："+c.Reason)
		case s.now() < after:
			return nil, &RetryError{After: time.Duration(after-s.now()) * time.Second, app: apperr.New(http.StatusConflict, "resolve_too_soon",
				fmt.Sprintf("离那一次写不到 %d 分钟：列表可能还没变，等一会儿再核对", int(ResolveWait/time.Minute)))}
		case c.CheckedAt < after:
			return nil, apperr.New(http.StatusConflict, "check_too_early",
				fmt.Sprintf("核对要在离那一次写 %d 分钟之后再做一次", int(ResolveWait/time.Minute)))
		}
	}
	return o, nil
}

// Resolve 定结论（结果不明、等确认排队时；身份确认由接口层做）：done 生效了（最近一次核对是 effective）；not_done 没生效
// （最近一次核对是 not_effective，并且离那一次写 ResolveWait 之后做的）。定成没生效之后才允许对这件作品再发起操作。
func (s *Store) Resolve(ctx context.Context, a Actor, listingID, opID int64, in ResolveInput) (*OperationView, error) {
	decision := in.Decision
	if _, err := s.resolvePrecheck(ctx, s.DB, a, listingID, opID, in); err != nil {
		return nil, err
	}
	err := db.Tx(ctx, s.DB, func(tx *sql.Tx) error {
		o, err := s.resolvePrecheck(ctx, tx, a, listingID, opID, in)
		if err != nil {
			return err
		}
		now := s.now()
		// 定结论之前的 error_code 记进 resolved_from，error_code 清空、reason 换成人定的结论（页面不用猜哪句是过时的）。
		reason := map[string]string{DecisionDone: "人工定结论：生效了", DecisionNotDone: "人工定结论：没生效"}[decision]
		res, err := tx.ExecContext(ctx, `UPDATE work_operations SET state = ?, resolution = ?, resolved_by = ?, resolved_at = ?,
			resolved_from = error_code, error_code = NULL, reason = ?, finished_at = ?, updated_at = ? WHERE id = ? AND state = ?`,
			decision, decision, a.UserID, now, reason, now, now, o.id, o.state)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n != 1 {
			return errBadState(o.state)
		}
		c := o.check()
		detail := map[string]any{"kind": o.kind, "from": o.state, "decision": decision, "outcome": c.Outcome, "error_code": nullText(o.errorCode),
			"reason_before": nullText(o.reason)}
		if hasEntries(o.missing) {
			var missing []SlaveEntry
			_ = json.Unmarshal([]byte(o.missing.String), &missing)
			detail["missing_acknowledged"] = true
			auditMissing(detail, missing)
		}
		if c.Outcome == OutcomeUnclear {
			// 人工定结论：记下当时核对读到的（状态、提审时间、看不出来的原因、核对的时刻）。
			detail["confirmed_on_netease_web"] = true
			detail["check_status"], detail["check_apply_review_time"], detail["check_reason"], detail["checked_at"] = c.Status, c.ApplyReviewTime,
				c.Reason, c.CheckedAt
			if len(c.Missing) > 0 {
				detail["check_missing"] = len(c.Missing)
			}
		}
		return s.audit(ctx, tx, ActionResolved, o.id, detail)
	})
	if err != nil {
		return nil, err
	}
	if decision == DecisionDone {
		if o, err := loadOp(ctx, s.DB, opID); err == nil {
			s.markDeleted(ctx, o)
		}
	}
	return s.Get(ctx, a, listingID, opID)
}

// RetryError 是"过一会儿再试"（带 Retry-After）。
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

// GetHeaders 让 Huma 在响应上加 Retry-After。
func (e *RetryError) GetHeaders() http.Header {
	h := http.Header{}
	h.Set("Retry-After", fmt.Sprint(e.RetryAfterSeconds()))
	return h
}
