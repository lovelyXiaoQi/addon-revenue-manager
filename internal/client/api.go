package client

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
)

// 平台接口的回答（只取命令行用得到的字段；形状见 internal/api 的 routes_submissions.go、routes_tokens.go）。

// TokenInfo 是 GET /api/auth/token-info。
type TokenInfo struct {
	ID              int64    `json:"id"`
	Name            string   `json:"name"`
	Prefix          string   `json:"prefix"`
	Scopes          []string `json:"scopes"`
	EffectiveScopes []string `json:"effective_scopes"`
	ExpiresAt       int64    `json:"expires_at"`
	Username        string   `json:"username"`
	DisplayName     string   `json:"display_name"`
	ServerVersion   string   `json:"server_version"`
	ServerTime      int64    `json:"server_time"`
}

// Targets 是 GET /api/submissions/options：能往哪个账号新建、能更新哪些上架项。
type Targets struct {
	Accounts []struct {
		ID    int64  `json:"id"`
		Label string `json:"label"`
	} `json:"accounts"`
	Listings []Listing `json:"listings"`
}

// Listing 是一个能更新的上架项。
type Listing struct {
	ID                int64  `json:"id"`
	AccountID         int64  `json:"account_id"`
	Platform          string `json:"platform"`
	ComponentName     string `json:"component_name"`
	ItemID            string `json:"item_id"`
	Status            string `json:"status"`
	HasOpenSubmission bool   `json:"has_open_submission"`
	OpenSubmissionID  *int64 `json:"open_submission_id"`
}

// Slot 是一个宣传图图位。
type Slot struct {
	ID       int    `json:"id"`
	Title    string `json:"title"`
	Width    int    `json:"width"`
	Height   int    `json:"height"`
	Required bool   `json:"required"`
}

// IDTitle 是编号加名字的选项。
type IDTitle struct {
	ID    int    `json:"id"`
	Title string `json:"title"`
}

// FormOptions 是资料表单的选项（同 internal/submissions 的 FormOptions）。
// WorkOption 是一件能选的作品（前置组件、主包）。
type WorkOption struct {
	ItemID    string `json:"item_id"`
	Name      string `json:"name"`
	Status    string `json:"status"`
	ListingID int64  `json:"listing_id"`
}

type FormOptions struct {
	Status         string    `json:"status"`
	Supported      bool      `json:"supported"`
	SubTypes       []IDTitle `json:"sub_types"`
	ModSecondTypes []IDTitle `json:"mod_second_types"`
	ModVersions    []string  `json:"mod_versions"`
	LabelGroups    []struct {
		Group int       `json:"group"`
		Title string    `json:"title"`
		Items []IDTitle `json:"items"`
	} `json:"label_groups"`
	LabelLimit int      `json:"label_limit"`
	Tags       []string `json:"tags"`
	TagLimit   int      `json:"tag_limit"` // 模组标签最多几个（老的服务端没有这个键：0）
	PriceTypes []struct {
		ID    string `json:"id"`
		Title string `json:"title"`
	} `json:"price_types"`
	PriceRanks []PriceRank `json:"price_ranks"`
	PC         *PCOptions  `json:"pc,omitempty"`
	// 前置组件与主包 / 副包的候选（平台作品列表里同一个账号、在架的：前置是 pri_type 9，主包是 pri_type 2 且不是自己）。
	Prerequisites     []WorkOption `json:"prerequisites"`
	DLCMasters        []WorkOption `json:"dlc_masters"`
	PrerequisiteLimit int          `json:"prerequisite_limit"`
	Discount          struct {
		Max          int   `json:"max"`
		MaxSegments  int   `json:"max_segments"`
		UTCOffset    int   `json:"utc_offset"`
		TodayBeginAt int64 `json:"today_begin_at"`
	} `json:"discount"`
}

// PCOptions 是选项里同步生成电脑版那一块。
type PCOptions struct {
	Status         string    `json:"status"`
	PriType        int       `json:"pri_type"`
	SubTypes       []IDTitle `json:"sub_types"`
	Tags           []IDTitle `json:"tags"`
	TagLimit       int       `json:"tag_limit"`
	BriefLimit     int       `json:"brief_limit"`
	NameLimit      int       `json:"name_limit"`
	Slots          []PCSlot  `json:"slots"`
	CanEnable      bool      `json:"can_enable"`
	LockedOn       bool      `json:"locked_on"`
	DisabledReason string    `json:"disabled_reason,omitempty"`
}

// PCSlot 是一个电脑版宣传图图位。
type PCSlot struct {
	ID               int    `json:"id"`
	Title            string `json:"title"`
	Width            int    `json:"width"`
	Height           int    `json:"height"`
	Required         bool   `json:"required"`
	RequiredInferred bool   `json:"required_inferred"`
}

// PriceRank 是一个钻石定价档位。
type PriceRank struct {
	Rank           int   `json:"rank"`
	Price          int64 `json:"price"`
	MinDiamond     int64 `json:"min_diamond"`
	CanUseDiscount bool  `json:"can_use_discount"`
	MinDiscount    int64 `json:"min_discount"`
}

// Limits 是各类文件的上限。
type Limits struct {
	Files        map[string]int64 `json:"files"`
	Submission   int64            `json:"submission"`
	Used         int64            `json:"used"`
	DetailImages int              `json:"detail_images"`
	ChunkSize    int64            `json:"chunk_size"`
	MaxChunkSize int64            `json:"max_chunk_size"`
}

// FormConfig 是 GET /api/submissions/form-config（和详情里的 slots、options、limits 是同一段代码）。
type FormConfig struct {
	Limits      *Limits      `json:"limits"`
	Slots       []Slot       `json:"slots"`
	SlotsStatus string       `json:"slots_status"`
	Options     *FormOptions `json:"options"`
}

// File 是提交里的一个文件。
type File struct {
	ID                 int64  `json:"id"`
	Role               string `json:"role"`
	Slot               *int   `json:"slot"`
	Name               string `json:"name"`
	Size               int64  `json:"size"`
	SHA256             string `json:"sha256"`
	SubmissionRevision int64  `json:"submission_revision"`
}

// Base 是更新类提交在网易上的现状（只取状态）。
type Base struct {
	Status string `json:"status"`
	Error  string `json:"error"`
}

// SendState 是提交里的 send：发往网易的状态和进度（审批之后由有"作品操作"权限的人在网页上发；凭令牌只能读）。只取展示用得到的
// 字段，形状见 internal/submissions 的 SendView；原文在 Submission.Send 里原样留着。
type SendState struct {
	Phase              string          `json:"phase"` // uploading 传文件中、awaiting_commit 待确认、committing 准备写、writing 写作品中
	FilesTotal         int             `json:"files_total"`
	FilesDone          int             `json:"files_done"`
	Current            *SendProgress   `json:"current"`
	Result             string          `json:"result"` // ok、rejected、no_login、unknown、queued、not_sent、failed
	ErrorCode          string          `json:"error_code"`
	Reason             string          `json:"reason"`
	NeteaseStatus      string          `json:"netease_status"`
	NeteaseMsg         string          `json:"netease_msg"`
	NeteaseErrors      json.RawMessage `json:"netease_errors"` // 网易指出的字段 → 文案
	QueueLength        *int64          `json:"queue_length"`
	ItemID             string          `json:"item_id"`
	ItemStatus         string          `json:"item_status"`
	FinishedAt         *int64          `json:"finished_at"`
	Abandoned          bool            `json:"abandoned"`
	DLCNotSent         bool            `json:"dlc_not_sent"`
	ReceiptsValidUntil *int64          `json:"receipts_valid_until"`
}

// SendProgress 是正在传到网易的那个文件。
type SendProgress struct {
	Name string `json:"name"`
	Size int64  `json:"size"`
	Sent int64  `json:"sent"`
}

// SendState 解析 send；没发过（没有这个键、null）或认不出时为 nil。
func (s *Submission) SendState() *SendState {
	if len(s.Send) == 0 || string(s.Send) == "null" {
		return nil
	}
	var st SendState
	if json.Unmarshal(s.Send, &st) != nil {
		return nil
	}
	return &st
}

// Submission 是一份提交（列表项没有 form、options、slots、limits、base）。
type Submission struct {
	ID             int64                      `json:"id"`
	Kind           string                     `json:"kind"`
	State          string                     `json:"state"`
	AccountID      int64                      `json:"account_id"`
	AccountLabel   string                     `json:"account_label"`
	Platform       string                     `json:"platform"`
	ListingID      *int64                     `json:"listing_id"`
	ComponentName  string                     `json:"component_name"`
	ItemID         string                     `json:"item_id"`
	Title          string                     `json:"title"`
	ReviewDecision *string                    `json:"review_decision"`
	ReviewNote     string                     `json:"review_note"`
	UpdatedAt      int64                      `json:"updated_at"`
	Revision       int64                      `json:"revision"`
	Files          []File                     `json:"files"`
	Can            map[string]bool            `json:"can"`
	Blockers       []string                   `json:"blockers"`
	BlockerDetails map[string]string          `json:"blocker_details,omitempty"`
	Form           map[string]json.RawMessage `json:"form,omitempty"`
	Options        *FormOptions               `json:"options,omitempty"`
	Slots          []Slot                     `json:"slots,omitempty"`
	SlotsStatus    string                     `json:"slots_status,omitempty"`
	Limits         *Limits                    `json:"limits,omitempty"`
	Base           *Base                      `json:"base,omitempty"`
	// Send 是发往网易的状态（原文，--json 原样带出；解析用 SendState）。没发过时没有这个键或 null。
	Send json.RawMessage `json:"send,omitempty"`
}

// Page 是提交列表的一页。
type Page struct {
	Items        []Submission `json:"items"`
	NextBeforeID *int64       `json:"next_before_id"`
}

// Upload 是一个上传会话。
type Upload struct {
	UploadID     string `json:"upload_id"`
	SubmissionID int64  `json:"submission_id"`
	Role         string `json:"role"`
	Size         int64  `json:"size"`
	Received     int64  `json:"received"`
	ExpiresAt    int64  `json:"expires_at"`
	ChunkSize    int64  `json:"chunk_size"`
	MaxChunkSize int64  `json:"max_chunk_size"`
}

// TokenInfo 读令牌和它的主人（也是"令牌还能不能用"的检查）。
func (c *Client) TokenInfo(ctx context.Context) (*TokenInfo, error) {
	var out TokenInfo
	return &out, c.do(ctx, http.MethodGet, "/api/auth/token-info", nil, nil, &out)
}

// Targets 读能往哪个账号新建、能更新哪些上架项。
func (c *Client) Targets(ctx context.Context) (*Targets, error) {
	var out Targets
	return &out, c.do(ctx, http.MethodGet, "/api/submissions/options", nil, nil, &out)
}

// FormConfig 不建草稿读表单配置：图位、选项、上限。
func (c *Client) FormConfig(ctx context.Context, accountID int64, platform, kind string) (*FormConfig, error) {
	q := url.Values{"account_id": {strconv.FormatInt(accountID, 10)}, "platform": {platform}, "kind": {kind}}
	var out FormConfig
	return &out, c.do(ctx, http.MethodGet, "/api/submissions/form-config", q, nil, &out)
}

// List 读自己的提交（state 为空时不限）。
func (c *Client) List(ctx context.Context, state string, beforeID int64) (*Page, error) {
	q := url.Values{"mine": {"true"}}
	if state != "" {
		q.Set("state", state)
	}
	if beforeID > 0 {
		q.Set("before_id", strconv.FormatInt(beforeID, 10))
	}
	var out Page
	return &out, c.do(ctx, http.MethodGet, "/api/submissions", q, nil, &out)
}

// Get 读一份提交的详情。
func (c *Client) Get(ctx context.Context, id int64) (*Submission, error) {
	var out Submission
	return &out, c.do(ctx, http.MethodGet, fmt.Sprintf("/api/submissions/%d", id), nil, nil, &out)
}

// CreateInput 是建草稿的参数。
type CreateInput struct {
	Kind      string `json:"kind"`
	AccountID int64  `json:"account_id"`
	Platform  string `json:"platform"`
	ListingID *int64 `json:"listing_id,omitempty"`
}

// Create 建草稿。
func (c *Client) Create(ctx context.Context, in CreateInput) (*Submission, error) {
	var out Submission
	return &out, c.do(ctx, http.MethodPost, "/api/submissions", nil, in, &out)
}

// UpdateForm 按键合并改资料（值是 null 的删掉这个键）；revision 对不上 409 revision_conflict。
func (c *Client) UpdateForm(ctx context.Context, id, revision int64, form map[string]json.RawMessage) (*Submission, error) {
	var out Submission
	body := map[string]any{"revision": revision, "form": form}
	return &out, c.do(ctx, http.MethodPatch, fmt.Sprintf("/api/submissions/%d", id), nil, body, &out)
}

// Action 是提交审批、撤回、撤销（action 是 submit、withdraw、cancel）。
func (c *Client) Action(ctx context.Context, id, revision int64, action string) (*Submission, error) {
	switch action {
	case "submit", "withdraw", "cancel":
	default:
		return nil, fmt.Errorf("不认识的操作 %s", action)
	}
	var out Submission
	return &out, c.do(ctx, http.MethodPost, fmt.Sprintf("/api/submissions/%d/%s", id, action), nil, map[string]any{"revision": revision}, &out)
}

// BeginUploadInput 是建上传会话的参数。
type BeginUploadInput struct {
	Role   string `json:"role"`
	Slot   *int   `json:"slot,omitempty"`
	Name   string `json:"name"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256,omitempty"`
}

// BeginUpload 建上传会话。
func (c *Client) BeginUpload(ctx context.Context, submissionID int64, in BeginUploadInput) (*Upload, error) {
	var out Upload
	return &out, c.do(ctx, http.MethodPost, fmt.Sprintf("/api/submissions/%d/uploads", submissionID), nil, in, &out)
}

// PutChunk 传一片（offset 是这一片在文件里的偏移），返回平台已收到的字节数。
func (c *Client) PutChunk(ctx context.Context, uploadID string, offset int64, data []byte) (int64, error) {
	var out struct {
		Received int64 `json:"received"`
	}
	q := url.Values{"offset": {strconv.FormatInt(offset, 10)}}
	err := c.do(ctx, http.MethodPut, "/api/uploads/"+url.PathEscape(uploadID), q, data, &out)
	return out.Received, err
}

// UploadStatus 问上传会话的进度（received 是下一片的 offset）。
func (c *Client) UploadStatus(ctx context.Context, uploadID string) (*Upload, error) {
	var out Upload
	return &out, c.do(ctx, http.MethodGet, "/api/uploads/"+url.PathEscape(uploadID), nil, nil, &out)
}

// CompleteUpload 结束上传：平台做进门检查，不合格 422 file_rejected。
func (c *Client) CompleteUpload(ctx context.Context, uploadID string) (*File, error) {
	var out File
	return &out, c.do(ctx, http.MethodPost, "/api/uploads/"+url.PathEscape(uploadID)+"/complete", nil, nil, &out)
}

// AbandonUpload 放弃上传会话。
func (c *Client) AbandonUpload(ctx context.Context, uploadID string) error {
	return c.do(ctx, http.MethodDelete, "/api/uploads/"+url.PathEscape(uploadID), nil, nil, nil)
}

// DeleteFile 删提交里的一个文件，返回新的 revision。
func (c *Client) DeleteFile(ctx context.Context, submissionID, fileID int64) (int64, error) {
	var out struct {
		Revision int64 `json:"revision"`
	}
	err := c.do(ctx, http.MethodDelete, fmt.Sprintf("/api/submissions/%d/files/%d", submissionID, fileID), nil, nil, &out)
	return out.Revision, err
}

// RefreshBase 要求平台重读更新类提交在网易上的现状（同一个人 30 秒一次，429 refresh_too_soon 带 retry_after）。
func (c *Client) RefreshBase(ctx context.Context, id int64) (*Submission, error) {
	var out Submission
	return &out, c.do(ctx, http.MethodPost, fmt.Sprintf("/api/submissions/%d/base/refresh", id), nil, nil, &out)
}
