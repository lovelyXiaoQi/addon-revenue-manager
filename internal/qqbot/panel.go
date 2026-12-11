package qqbot

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

// 指令面板：群里 ＠机器人 时弹出的一排可点的指令。出处是官方"指令面板"几页（2026-08-13 版）；那几页只写了服务端调接口这一种
// 设置方式。鉴权、域名同别的接口。频率：列表、详情每分钟 30 次，创建、修改、删除 10 次，增删关联对象 60 次。
//
// 文档没写的（面板什么时候出现、点了是只填进输入框还是直接发出、会不会自动带上 / 或 ＠机器人、改了多久生效、要不要审核）
// 这里一概不假设。没写回复格式的"详情"不做。
//
// 错误只带码：这几个调用返回的 *APIError 没有腾讯的 message、trace_id，网络错误只有类别（NetworkClass），见 codeOnly。
//
// 回复里省掉的字段：腾讯的 JSON 可能是 proto3 风格的，取默认值的字段（空列表、空串、false、0）整个不出现。所以缺了字段时，只在
// 回复顶层的键全是这个接口认识的（一个键都没有也算）时按默认值理解；有不认识的键（比如外面包了一层 data）时算"2xx 却解不出该有的
// 东西"，错误里带上回复的形状（APIError.Shape：只有键名和类型）供诊断。真机上第一次列面板时腾讯回了 200 和一个没有 records 的
// 对象，原文拿不到。

// 取值（官方）。
const (
	PanelItemCommand    = "command"  // 面板项的类型：指令
	PanelScopeGroup     = "group"    // 生效场景：群
	PanelTargetSpecific = "specific" // 生效范围：只在关联的群
	PanelTargetAll      = "all"      // 生效范围：全部（不能加关联对象）
	PanelOpAdd          = "add"      // 增加关联的群
	PanelOpDel          = "del"      // 去掉关联的群
)

// 上限（官方）。
const (
	MaxPanelItems    = 20 // 每个面板最多几项
	MaxPanelGroups   = 20 // group_openids 每次最多几个
	MaxPanelPageSize = 50 // 列表每页最多几条（默认 20）
	// maxPanelRemark：备注最多 255 个字符；按字节数核对（不会比字符数少，只会更严）。
	maxPanelRemark = 255
)

// 指令面板的错误码（官方）。别的码见各页的错误码表。
const (
	CodePanelNotFound = 40030006 // 面板不存在
	CodePanelBusy     = 40030009 // 操作进行中，稍后重试
)

// PanelItem 是面板上的一项。Name 点了填进输入框，也是面板上显示的文字（最多 14 个字符，约 7 个汉字）；Desc 是说明（最多 30 个
// 字符，约 15 个汉字）；OnlyAdmin 是官方的 only_admin（文档没细说，平台一律填 false）。
type PanelItem struct {
	Type      string `json:"type"`
	Name      string `json:"name"`
	Desc      string `json:"desc"`
	OnlyAdmin bool   `json:"only_admin"`
}

// Panel 是一个面板的内容。Remark 是开发者自用的备注（用户看不到，最多 255 个字符）。
type Panel struct {
	Items  []PanelItem `json:"items"`
	Remark string      `json:"remark"`
}

// PanelRecord 是列表里的一个面板。时间解不开时是零值；Panel 里的面板项解不开时为空（备注照样解）。
type PanelRecord struct {
	ID         string
	Scope      string
	TargetType string
	Panel      Panel
	CreatedAt  time.Time
	UpdatedAt  time.Time
	Version    int64
}

// PanelPage 是列表的一页。NextCursor 为空或 IsEnd 为真：没有下一页。Shape 是这一页回复的形状（replyShape），调用方自己判定
// 回复不对（翻不完、编号不能用）时带进错误。
type PanelPage struct {
	Records    []PanelRecord
	NextCursor string
	IsEnd      bool
	Shape      string
}

// panelPageKeys 是列表回复顶层认识的键。
var panelPageKeys = []string{"records", "next_cursor", "is_end"}

// ListPanels 取群场景的面板的一页（GET /v2/panels?scope=group&cursor=&limit=，每分钟 30 次）。limit 不在 1–MaxPanelPageSize 时
// 按 MaxPanelPageSize。没有 records 时：顶层的键全是认识的（records、next_cursor、is_end，空对象也算）就是空的一页（proto3 把
// 空列表省掉了）；有别的键时报错、带上形状——不能当成"一个面板都没有"，调用方据此决定要不要新建。
func (c *Client) ListPanels(ctx context.Context, cursor string, limit int) (*PanelPage, error) {
	if limit <= 0 || limit > MaxPanelPageSize {
		limit = MaxPanelPageSize
	}
	q := url.Values{"scope": {PanelScopeGroup}, "cursor": {cursor}, "limit": {strconv.Itoa(limit)}}
	var raw json.RawMessage
	if err := c.panelCall(ctx, http.MethodGet, "/v2/panels?"+q.Encode(), nil, &raw); err != nil {
		return nil, err
	}
	o, ok := asObject(raw)
	if !ok {
		return nil, badPanelReply("面板列表的回复不是 JSON 对象", raw)
	}
	var list []json.RawMessage
	switch jsonKind(o["records"]) {
	case "null":
	case "array":
		if json.Unmarshal(o["records"], &list) != nil {
			return nil, badPanelReply("面板列表的 records 解不开", raw)
		}
	case "":
		if !onlyKeys(o, panelPageKeys...) {
			return nil, badPanelReply("面板列表的回复里没有 records", raw)
		}
	default:
		return nil, badPanelReply("面板列表的 records 不是数组", raw)
	}
	page := &PanelPage{NextCursor: stringValue(o["next_cursor"]), Shape: replyShape(raw)}
	_ = json.Unmarshal(o["is_end"], &page.IsEnd)
	for _, item := range list {
		if rec, ok := panelRecord(item); ok {
			page.Records = append(page.Records, rec)
		}
	}
	return page, nil
}

// panelRecord 解列表里的一条：每个字段单独解，一个字段类型不对不连累别的（尤其是备注：调用方按备注认自己的面板，认不出来
// 就会再建一个）。不是对象时 ok 为假。
func panelRecord(raw json.RawMessage) (PanelRecord, bool) {
	o, ok := asObject(raw)
	if !ok {
		return PanelRecord{}, false
	}
	rec := PanelRecord{ID: stringValue(o["panel_id"]), Scope: stringValue(o["scope"]), TargetType: stringValue(o["target_type"]),
		CreatedAt: rfc3339(o["created_at"]), UpdatedAt: rfc3339(o["updated_at"])}
	rec.Version, _, _ = intValue(o["version"])
	if p, ok := asObject(o["panel"]); ok {
		rec.Panel.Remark = stringValue(p["remark"])
		_ = json.Unmarshal(p["items"], &rec.Panel.Items)
	}
	return rec, true
}

func rfc3339(raw json.RawMessage) time.Time {
	t, err := time.Parse(time.RFC3339, stringValue(raw))
	if err != nil {
		return time.Time{}
	}
	return t
}

// CreatePanel 建一个只在 groupOpenIDs 这几个群生效的群面板（POST /v2/panels，scope group、target_type specific，每分钟 10 次），
// 返回面板编号。2xx 却没有能用的面板编号（包括回了空对象：编号没有默认值可言）的是 KindUnconfirmed，带上回复的形状：可能已经
// 建好了，不能当成没建，也不能当成建好了。
func (c *Client) CreatePanel(ctx context.Context, groupOpenIDs []string, p Panel) (string, error) {
	if err := checkPanel(p); err != nil {
		return "", err
	}
	if err := checkPanelGroups(groupOpenIDs); err != nil {
		return "", err
	}
	in := struct {
		Scope        string   `json:"scope"`
		TargetType   string   `json:"target_type"`
		GroupOpenIDs []string `json:"group_openids"`
		Panel        Panel    `json:"panel"`
	}{PanelScopeGroup, PanelTargetSpecific, groupOpenIDs, p}
	var raw json.RawMessage
	if err := c.panelCall(ctx, http.MethodPost, "/v2/panels", in, &raw); err != nil {
		return "", err
	}
	o, _ := asObject(raw)
	id := stringValue(o["panel_id"])
	if !ValidPanelID(id) {
		return "", &APIError{HTTPStatus: http.StatusOK, Kind: KindUnconfirmed, Message: "建面板的回复里没有面板编号", Shape: replyShape(raw)}
	}
	return id, nil
}

// UpdatePanel 改一个面板的面板项和备注（PUT /v2/panels/{panel_id}，每分钟 10 次；官方：覆盖原有的面板项和备注，不影响已关联的
// 群），返回腾讯给的版本号。没有 version 时：顶层只有认识的键（空对象也算）就是 0（proto3 把 0 省掉了），有别的键时报错、带上
// 形状。面板不存在时错误码是 CodePanelNotFound。
func (c *Client) UpdatePanel(ctx context.Context, panelID string, p Panel) (int64, error) {
	if err := checkPanel(p); err != nil {
		return 0, err
	}
	if !ValidPanelID(panelID) {
		return 0, errBadPanelID()
	}
	var raw json.RawMessage
	if err := c.panelCall(ctx, http.MethodPut, "/v2/panels/"+url.PathEscape(panelID), map[string]Panel{"panel": p}, &raw); err != nil {
		return 0, err
	}
	o, _ := asObject(raw)
	if v, _, ok := intValue(o["version"]); ok {
		return v, nil
	}
	if !onlyKeys(o, "version") {
		return 0, badPanelReply("改面板的回复里没有 version", raw)
	}
	return 0, nil
}

// UpdatePanelTargets 给一个面板增加（PanelOpAdd）或去掉（PanelOpDel）关联的群（PUT /v2/panels/{panel_id}/target，每次最多
// MaxPanelGroups 个，每分钟 60 次）。全局面板不能加关联对象（40030021）。
func (c *Client) UpdatePanelTargets(ctx context.Context, panelID, op string, groupOpenIDs []string) error {
	if op != PanelOpAdd && op != PanelOpDel {
		return &APIError{Kind: KindOther, Message: "关联对象的操作只能是 add 或 del"}
	}
	if !ValidPanelID(panelID) {
		return errBadPanelID()
	}
	if err := checkPanelGroups(groupOpenIDs); err != nil {
		return err
	}
	in := struct {
		Op           string   `json:"op"`
		GroupOpenIDs []string `json:"group_openids"`
	}{op, groupOpenIDs}
	return c.panelCall(ctx, http.MethodPut, "/v2/panels/"+url.PathEscape(panelID)+"/target", in, nil)
}

// DeletePanel 删一个面板（DELETE /v2/panels/{panel_id}，每分钟 10 次）。成功时腾讯回 {} 或 204 空包体，两种都算成功。
// 平台的同步不删任何面板；这个留给排障。
func (c *Client) DeletePanel(ctx context.Context, panelID string) error {
	if !ValidPanelID(panelID) {
		return errBadPanelID()
	}
	return c.panelCall(ctx, http.MethodDelete, "/v2/panels/"+url.PathEscape(panelID), nil, nil)
}

// panelCall 是 call，失败时只留码（codeOnly）。不是 *APIError 的错误（WithGate 的检查点挡下的）原样返回。
func (c *Client) panelCall(ctx context.Context, method, path string, in, out any) error {
	err := c.call(ctx, method, path, in, out)
	var ae *APIError
	if errors.As(err, &ae) {
		return ae.codeOnly()
	}
	return err
}

// codeOnly 是只带码的副本：去掉取自腾讯回复的 message、trace_id；网络错误的说明换成固定的类别（底层错误的原文带着地址）。
// Unwrap 照旧给出底层原因（errors.Is 判断超时、取消用），它的原文不要往外写。
func (e *APIError) codeOnly() *APIError {
	out := *e
	if out.peer {
		out.Message, out.TraceID, out.peer = "", "", false
	}
	if out.Kind == KindNetwork {
		out.Message = "调用 QQ 开放平台接口失败：" + NetworkClass(e)
	}
	return &out
}

func checkPanel(p Panel) error {
	if len(p.Items) == 0 || len(p.Items) > MaxPanelItems {
		return &APIError{Kind: KindOther, Message: "面板项应为 1–20 项"}
	}
	if len(p.Remark) > maxPanelRemark {
		return &APIError{Kind: KindOther, Message: "面板的备注太长"}
	}
	for _, it := range p.Items {
		if it.Type == "" || strings.TrimSpace(it.Name) == "" {
			return &APIError{Kind: KindOther, Message: "面板项缺类型或名字"}
		}
	}
	return nil
}

func checkPanelGroups(ids []string) error {
	if len(ids) == 0 || len(ids) > MaxPanelGroups {
		return &APIError{Kind: KindOther, Message: "群编号应为 1–20 个"}
	}
	for _, id := range ids {
		if !validID(id) {
			return &APIError{Kind: KindOther, Message: "群编号不对"}
		}
	}
	return nil
}

// ValidPanelID：面板编号像个编号（可见字符、不长），而且放得进路径（没有 / ? #）。
func ValidPanelID(id string) bool { return id != "" && validID(id) && !strings.ContainsAny(id, "/?#") }

func errBadPanelID() error { return &APIError{Kind: KindOther, Message: "面板编号不对"} }

// badPanelReply 是 2xx 却解不出该有的东西，带上回复 raw 的形状。
func badPanelReply(msg string, raw []byte) error {
	return &APIError{HTTPStatus: http.StatusOK, Kind: KindOther, Message: msg, Shape: replyShape(raw)}
}

// onlyKeys：o 顶层的键都在 known 里（空对象、nil 也算）。缺了的字段只在这时按默认值理解。
func onlyKeys(o jobj, known ...string) bool {
	for k := range o {
		if !slices.Contains(known, k) {
			return false
		}
	}
	return true
}
