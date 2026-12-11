package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/validation"

	"arris/internal/apperr"
	"arris/internal/ledger"
)

// httpError 是写给前端的错误。响应体是 {"code": ..., "detail": ...}：code 是稳定的代号，前端按它分支；
// detail 是给人看的中文说明。要人过一会儿再试的（429、503）另有 retry_after（秒），同时带 Retry-After 头。
// 409 dispute_changed 另有 current（选中的争议此刻的样子），409 confirm_stale 另有 confirm（此刻的待确认内容）。
// 指得出列表第几项的错误（修改扣除项的校验、计算时扣除算不下去）另有 index（从 0 数起）；带机器可读原因的（删除成员的
// member_in_use）另有 reasons。
// 业务包返回的 *apperr.Error 原样转成它；其余错误一律是 500，真实原因只写服务端日志。
type httpError struct {
	status     int
	Code       string         `json:"code" doc:"稳定的错误代号，前端按它分支"`
	Detail     string         `json:"detail" doc:"给人看的中文说明"`
	RetryAfter *int64         `json:"retry_after,omitempty" doc:"要过一会儿再试的错误（429、503）：多少秒之后可以再试，同 Retry-After 头"`
	Current    *[]disputeView `json:"current,omitempty" doc:"409 dispute_changed：选中的、此刻还没裁决的各条争议（带此刻的版本），可能是空数组；别的错误不出现"`
	Confirm    *confirmView   `json:"confirm,omitempty" doc:"409 confirm_stale：此刻的待确认内容（同结算期详情的 confirm）；别的错误不出现"`
	Received   *int64         `json:"received,omitempty" doc:"409 upload_offset、upload_incomplete：服务端已经收到的字节数（从这里续传）；别的错误不出现"`
	Index      *int           `json:"index,omitempty" doc:"错误指得出是请求里列表的第几项时（从 0 数起），如修改扣除项的 400 bad_deduction_*、duplicate_deduction_name、component_not_registered，计算的 409 deduction_exceeds_bank、deduction_unallocatable、component_cost_exceeds（这一期扣除项的第几项）；别的错误不出现"`
	Reasons    []string       `json:"reasons,omitempty" doc:"机器可读的原因代号（不止一个时都列出），如删除成员的 409 member_in_use：shares（在分成比例里）、earned（有应得记录）、payments（有打款记录）；发往网易的 409 send_blocked：挡住的代号（见 POST /api/submissions/{id}/send）；作品操作定结论的 409 missing_unacknowledged：少了的副包的作品编号；别的错误不出现"`
}

func (e *httpError) Error() string { return e.Detail }

// GetStatus 让 Huma 把它当成带状态码的错误（huma.StatusError）。
func (e *httpError) GetStatus() int { return e.status }

// GetHeaders 让 Huma 在响应上加 Retry-After（huma.HeadersError）。
func (e *httpError) GetHeaders() http.Header {
	h := http.Header{}
	if e.RetryAfter != nil {
		h.Set("Retry-After", strconv.FormatInt(*e.RetryAfter, 10))
	}
	return h
}

func newHTTPError(status int, code, detail string) *httpError {
	return &httpError{status: status, Code: code, Detail: detail}
}

// retryAfterError 是带着"多久之后再试"的错误（如 *iam.RetryError）。
type retryAfterError interface{ RetryAfterSeconds() int64 }

// receivedError 是带着"服务端已经收到多少字节"的错误（submissions.OffsetError）。
type receivedError interface{ ReceivedBytes() int64 }

// indexedError 是指得出列表第几项的错误（ledger.ItemError）。
type indexedError interface{ ItemIndex() int }

// fromApp 把业务包的错误转成 httpError；错误链里带着"多久之后再试""已经收到多少字节"时一并带上。
func fromApp(ae *apperr.Error, err error) *httpError {
	he := newHTTPError(ae.Status, ae.Code, ae.Message)
	var ra retryAfterError
	if errors.As(err, &ra) {
		secs := ra.RetryAfterSeconds()
		he.RetryAfter = &secs
	}
	var re receivedError
	if errors.As(err, &re) {
		n := re.ReceivedBytes()
		he.Received = &n
	}
	var ie indexedError
	if errors.As(err, &ie) {
		i := ie.ItemIndex()
		he.Index = &i
	}
	var rs reasonsError
	if errors.As(err, &rs) {
		he.Reasons = rs.ErrorReasons()
	}
	return he
}

// reasonsError 是带着机器可读原因的错误（apperr.ReasonsError）。
type reasonsError interface{ ErrorReasons() []string }

// 这一层自己产生的错误。写成函数而不是包级变量：*httpError 是指针，共用一个实例等于共用可变状态。
func errInternal() *httpError {
	return newHTTPError(http.StatusInternalServerError, "internal", "服务器内部错误")
}

// errNotLoggedIn 是没登录（没带会话、会话失效、账号停用）访问接口时的回答。所有接口、所有方法完全相同，
// 所以没登录的人分不出哪些接口是真的。
func errNotLoggedIn() *httpError {
	return newHTTPError(http.StatusUnauthorized, "not_authenticated", "请先登录")
}

func errBadOrigin() *httpError {
	return newHTTPError(http.StatusForbidden, "bad_origin", "跨站请求被拒绝")
}

func errNoSuchAPI() *httpError {
	return newHTTPError(http.StatusNotFound, "not_found", "接口不存在")
}

func errMethodNotAllowed() *httpError {
	return newHTTPError(http.StatusMethodNotAllowed, "method_not_allowed", "接口不支持这个请求方法")
}

func errBodyTooLarge() *httpError {
	return newHTTPError(http.StatusRequestEntityTooLarge, "body_too_large", "请求内容太大")
}

func errInvalidInput(detail string) *httpError {
	return newHTTPError(http.StatusBadRequest, "invalid_input", detail)
}

// toHTTPError 把任意错误转成写给前端的错误：*httpError 和业务包的 *apperr.Error 原样转出；
// 其余（数据库出错、密钥无法解密……）一律 500，真实原因记进请求状态，由请求日志写出，不给客户端。
func toHTTPError(ctx context.Context, err error) *httpError {
	var he *httpError
	if errors.As(err, &he) {
		return he
	}
	if ae, ok := apperr.As(err); ok {
		return fromApp(ae, err)
	}
	if ledger.IsSQLOverflow(err) {
		// SQLite 求和越界（流水视图、导出、合计这些按 SQL 求和的地方）：同账本里的越界，422 amount_overflow。
		stateOf(ctx).fail(err)
		ae, _ := apperr.As(ledger.ErrOverflow())
		return fromApp(ae, err)
	}
	if clientGone(ctx, err) {
		return errClientClosed()
	}
	stateOf(ctx).fail(err)
	return errInternal()
}

// statusClientClosed 是客户端自己断开时记的状态码（同 nginx 的 499）：请求的 context 被取消了，回答不会有人收到。
const statusClientClosed = 499

// clientGone 报告错误是不是因为客户端自己断开（切走页面、关掉浏览器、网络断了）：请求的 context 已经被取消，错误也是
// 取消。这不是服务器的错，不记成内部错误；已经转到后台的拉取用的是自己的 context，不受影响。
func clientGone(ctx context.Context, errs ...error) bool {
	if ctx == nil || !errors.Is(ctx.Err(), context.Canceled) {
		return false
	}
	for _, err := range errs {
		if errors.Is(err, context.Canceled) {
			return true
		}
	}
	return false
}

func errClientClosed() *httpError {
	return newHTTPError(statusClientClosed, "client_closed", "请求已被客户端取消")
}

// writeError 在普通的 http.Handler 里写错误响应。
func writeError(w http.ResponseWriter, e *httpError) {
	w.Header().Set("Content-Type", "application/json")
	if e.RetryAfter != nil {
		w.Header().Set("Retry-After", strconv.FormatInt(*e.RetryAfter, 10))
	}
	w.WriteHeader(e.status)
	_ = writeJSON(w, e)
}

// writeHumaError 在 Huma 的中间件里写错误响应（例如权限检查不通过）。
func writeHumaError(ctx huma.Context, err error) {
	e := toHTTPError(ctx.Context(), err)
	ctx.SetHeader("Content-Type", "application/json")
	if e.RetryAfter != nil {
		ctx.SetHeader("Retry-After", strconv.FormatInt(*e.RetryAfter, 10))
	}
	ctx.SetStatus(e.status)
	_ = writeJSON(ctx.BodyWriter(), e)
}

// writeJSON 与 Huma 写 JSON 的方式相同：不转义 <>&（中文也原样输出）。
func writeJSON(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	return enc.Encode(v)
}

// Huma 自己产生的错误（参数校验失败、请求体太大、处理函数返回了不认识的错误）都经过这两个包级钩子，
// 这是 Huma 官方的定制方式。在这里设置一次，之后不再改动：统一成 {"code", "detail"}，状态码按我们的约定。
func init() {
	huma.NewError = func(status int, msg string, errs ...error) huma.StatusError {
		return fromHuma(context.Background(), status, msg, errs)
	}
	huma.NewErrorWithContext = func(ctx huma.Context, status int, msg string, errs ...error) huma.StatusError {
		c := context.Background()
		if ctx != nil {
			c = ctx.Context()
		}
		return fromHuma(c, status, msg, errs)
	}
}

// fromHuma 改写 Huma 的错误：
//   - errs 里有业务错误（处理函数返回的 *apperr.Error 会以 500 "unexpected error occurred" 的形式走到这里）：原样转出；
//   - 参数校验失败（Huma 默认 422）和格式错误（400）：400 invalid_input，只说是哪个参数，不回显参数值
//     （值里可能有密码），也不带 Huma 的英文说明；
//   - 请求体太大、类型不对、读超时：各自的状态码和代号；
//   - 客户端自己断开（请求的 context 被取消，处理函数因此返回了取消）：499 client_closed，不算服务器错误（见 clientGone）；
//   - 其余一律 500 internal，真实原因写日志。
func fromHuma(ctx context.Context, status int, msg string, errs []error) huma.StatusError {
	for _, err := range errs {
		var he *httpError
		if errors.As(err, &he) {
			return he
		}
		if ae, ok := apperr.As(err); ok {
			return fromApp(ae, err)
		}
		if ledger.IsSQLOverflow(err) {
			return toHTTPError(ctx, err)
		}
	}
	switch status {
	case http.StatusBadRequest, http.StatusUnprocessableEntity:
		return errInvalidInput(validationDetail(msg, errs))
	case http.StatusRequestEntityTooLarge:
		return errBodyTooLarge()
	case http.StatusUnsupportedMediaType:
		return newHTTPError(status, "unsupported_media_type", "请求内容要用 JSON")
	case http.StatusRequestTimeout:
		return newHTTPError(status, "request_timeout", "请求超时")
	case http.StatusNotAcceptable:
		return newHTTPError(status, "not_acceptable", "只能返回 JSON")
	}
	if status >= 400 && status < 500 {
		return newHTTPError(status, "bad_request", "请求不正确")
	}
	if clientGone(ctx, errs...) {
		return errClientClosed()
	}
	if status != 0 { // 0 是 Huma 登记接口时取错误类型用的样本，不是真的出错
		cause := errors.Join(errs...)
		if cause == nil {
			cause = errors.New(msg)
		}
		stateOf(ctx).fail(fmt.Errorf("huma %d %s: %w", status, msg, cause))
	}
	return errInternal()
}

// validationDetail 列出出错的参数，最多 5 个：认得的参数写成"中文说法（位置）"，如"税前金额（body.amount_fen）"，
// 不认得的只写位置（如 body.foo），多余的字段写成"多余的字段（body.foo）"。位置留着，界面按它把错误落到对应的框上。
// 缺少必填字段时 Huma 报的位置是外层对象，字段名只在它的英文说明里，这里取出来拼成 body.password。
func validationDetail(msg string, errs []error) string {
	requiredPrefix, requiredSuffix, _ := strings.Cut(validation.MsgExpectedRequiredProperty, "%s")
	var locs []string
	seen := map[string]bool{}
	extra := map[string]bool{} // 多余的字段
	for _, err := range errs {
		var d huma.ErrorDetailer
		if !errors.As(err, &d) {
			continue
		}
		detail := d.ErrorDetail()
		loc := detail.Location
		if name, ok := strings.CutPrefix(detail.Message, requiredPrefix); ok {
			if name, ok = strings.CutSuffix(name, requiredSuffix); ok && loc != "" {
				loc += "." + name
			}
		}
		if detail.Message == validation.MsgUnexpectedProperty {
			extra[loc] = true
		}
		if loc != "" && !seen[loc] {
			seen[loc] = true
			locs = append(locs, loc)
		}
	}
	if len(locs) == 0 {
		if msg == "request body is required" {
			return "缺少请求内容"
		}
		return "请求参数不正确"
	}
	slices.Sort(locs) // Huma 报缺少字段的顺序不固定
	more := len(locs) > 5
	if more {
		locs = locs[:5]
	}
	parts := make([]string, 0, len(locs)+1)
	for _, loc := range locs {
		if extra[loc] {
			parts = append(parts, "多余的字段（"+loc+"）")
			continue
		}
		parts = append(parts, paramText(loc))
	}
	if more {
		parts = append(parts, "…")
	}
	return "请求参数不正确：" + strings.Join(parts, "、")
}

// errInvalidParam 是"这个参数不对"（400 invalid_input），说明与 Huma 的参数校验一样写（见 paramText）。
func errInvalidParam(loc string) *httpError {
	return errInvalidInput("请求参数不正确：" + paramText(loc))
}

// paramText 把参数位置写成给人看的样子：认得的参数（按最后一段的名字，不论在 body、query 还是 path 里）写成
// "中文说法（位置）"，不认得的原样写位置。
func paramText(loc string) string {
	name := loc[strings.LastIndex(loc, ".")+1:]
	if i := strings.Index(name, "["); i >= 0 { // entries[0] → entries
		name = name[:i]
	}
	if label, ok := paramLabels[name]; ok {
		return label + "（" + loc + "）"
	}
	return loc
}

// paramLabels 是常见请求参数的中文说法，键是参数名（JSON 字段名、查询参数名、路径参数名）。
var paramLabels = map[string]string{
	"body": "请求内容",
	// 登录、账号、角色
	"username": "用户名", "password": "密码", "code": "动态验证码", "current_password": "当前密码", "new_password": "新密码",
	"display_name": "显示名", "role_ids": "角色", "role_id": "角色", "nodes": "权限节点", "component_ids": "组件",
	"is_active": "启用状态", "description": "说明", "user_id": "账号", "session_id": "会话",
	// 成员、打款、结算
	"name": "名称", "accent": "主色", "member_id": "成员", "payout_cycle_days": "打款周期", "amount_fen": "税前金额", "post_tax_fen": "税后金额",
	"payment_date": "打款日期", "notes": "备注", "note": "说明", "request_id": "请求编号", "year": "年份", "month": "月份",
	"bank_amount_fen": "到账金额", "confirm_incomplete": "确认照算", "confirm_old": "确认重新拉取", "period_id": "结算期",
	"payment_id": "打款记录",
	// 组件、比例、拉取
	"component_id": "组件", "effective_from": "生效日期", "entries": "成员与比例", "ratio_bps": "比例", "set_id": "比例",
	"owner_member_id": "负责人", "sync_interval_minutes": "拉取间隔", "skip_sync": "跳过拉取", "platform": "平台",
	"enabled": "定时拉取", "default_interval_minutes": "默认拉取间隔", "backfill_days": "回补天数", "backfill_hour": "回补时间",
	"listings_refresh_minutes": "作品列表刷新间隔", "job_id": "任务编号",
	// 网易账号
	"account_id": "网易账号", "label": "名称", "sort_order": "排序号", "email": "邮箱", "save_password": "保存密码",
	"validate": "验证结果", "cookie": "Cookie", "challenge_id": "验证",
	// 通知
	"channel_id": "通知渠道", "notification_id": "通知", "type": "渠道种类", "categories": "通知类别",
	"webhook_url": "Webhook 地址", "secret": "签名密钥", "remove_secret": "去掉签名密钥", "quiet_enabled": "安静时段",
	"quiet_from_hour": "安静时段的开始", "quiet_to_hour": "安静时段的结束", "digest_enabled": "每日汇总", "digest_hour": "每日汇总的时间",
	"category": "类别", "kind": "种类", "failed": "只看发送失败",
	// 列表、筛选
	"from": "开始日期", "to": "结束日期", "limit": "每页条数", "offset": "跳过条数", "before_id": "翻页位置",
	"action": "动作", "exact_action": "动作", "target": "对象", "status": "状态",
	// 流水争议
	"decision": "裁决", "ids": "争议", "batch": "拉取编号",
	// 上传与审批
	"submission_id": "提交", "file_id": "文件", "upload_id": "上传会话", "listing_id": "上架项", "revision": "版本",
	"form": "资料", "role": "用途", "slot": "图位", "size": "大小", "sha256": "SHA-256", "mine": "只看自己的",
	"state": "状态",
	// 访问令牌
	"token_id": "令牌", "scopes": "范围", "expires_in_days": "有效期",
}
