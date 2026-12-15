package netease

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"mime"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"arris/internal/bjtime"
)

// PromotionGate 是申请页额外的两个开关。只在准备单件申请和发送前读取。
type PromotionGate struct {
	Limited bool
	Tip     string
}

func (c *Client) PromotionGate(ctx context.Context, s *Session) (PromotionGate, error) {
	var out PromotionGate
	data, err := c.apiGetLimit(ctx, s, "promotion-banner/setting/", "", smallBodyLimit)
	if err != nil {
		return out, err
	}
	var d struct {
		User *struct {
			Limit json.RawMessage `json:"limit"`
		} `json:"user"`
	}
	if json.Unmarshal(data, &d) != nil || d.User == nil {
		return out, formatError("推广位账号限制")
	}
	// 官网用 user.limit && user.limit.pe_apply 判断是否受限。非空的原因字符串也表示受限。
	switch string(d.User.Limit) {
	case "", "null", "false", "0", `""`:
		return out, nil
	}
	var limits map[string]json.RawMessage
	if json.Unmarshal(d.User.Limit, &limits) != nil {
		return out, formatError("推广位账号限制")
	}
	switch string(limits["pe_apply"]) {
	case "", "null", "false", "0", `""`:
	default:
		out.Limited = true
	}
	return out, nil
}

func (c *Client) PromotionApplyTip(ctx context.Context, s *Session) (string, error) {
	data, err := c.apiGetLimit(ctx, s, "setting/common/", "name=promotion_banner_instruction", smallBodyLimit)
	if err != nil {
		return "", err
	}
	var d struct {
		Setting struct {
			Tip string `json:"apply_tip"`
		} `json:"setting"`
	}
	if json.Unmarshal(data, &d) != nil {
		return "", formatError("推广位申请提示")
	}
	tip := strings.TrimSpace(strings.ReplaceAll(d.Setting.Tip, "{{position}}", "手机版"))
	if tip == "" || utf8.RuneCountInString(tip) > 2000 || strings.Contains(tip, "{{") ||
		strings.ContainsFunc(tip, func(r rune) bool { return unicode.Is(unicode.Cf, r) || (unicode.IsControl(r) && !unicode.IsSpace(r)) }) {
		return "", formatError("推广位申请提示")
	}
	return RedactEmails(tip), nil
}

// 宣传图只传公开文件服务器。仅允许回执里的公开 HTTPS 链接进入申请，不能由浏览器传入链接或凭证。
func validPromotionURL(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && len(raw) <= 2048 && u.Scheme == "https" && u.User == nil &&
		(u.Host == "x19.fp.ps.netease.com" || u.Host == "fp.ps.netease.com") &&
		strings.HasPrefix(u.Path, "/file/") && len(u.Path) > len("/file/") && !strings.Contains(u.Path, "..") &&
		!strings.ContainsAny(u.Path, "\\\r\n\t") && u.RawQuery == "" && !u.ForceQuery && u.Fragment == ""
}

// PromotionUploadError 仅含固定文案和 HTTP 状态码。禁止透传服务器回复、凭证、签名、链接。
type PromotionUploadError struct{ reason string }

func (e *PromotionUploadError) Error() string { return e.reason }

// PromotionImageURL 只供不需要区分失败原因的调用者使用。
func PromotionImageURL(result *UploadResult, bytes int64) (string, bool) {
	link, err := CheckPromotionImage(result, bytes)
	return link, err == nil
}

// CheckPromotionImage 校验上传回执。网易会重编码图片，按资源中心 94:45 的取景比例核对。
func CheckPromotionImage(result *UploadResult, bytes int64) (string, error) {
	switch {
	case result == nil || result.Outcome == WriteNotSent:
		return "", &PromotionUploadError{"宣传图上传请求未发出"}
	case result.HTTPStatus >= 400 && result.HTTPStatus <= 599:
		return "", &PromotionUploadError{fmt.Sprintf("网易图片服务器返回 HTTP %d", result.HTTPStatus)}
	case result.Outcome == WriteRejected:
		return "", &PromotionUploadError{"网易图片服务器拒绝了上传"}
	case bytes <= 0 || result.Sent != bytes:
		return "", &PromotionUploadError{"宣传图未完整传输"}
	case result.Outcome != WriteOK && result.JSON == "":
		return "", &PromotionUploadError{"未收到有效的宣传图上传回执"}
	case strings.TrimSpace(result.Signature) == "":
		return "", &PromotionUploadError{"网易图片回执缺少签名"}
	case result.Outcome != WriteOK:
		return "", &PromotionUploadError{"未能确认宣传图上传成功"}
	}
	var d struct {
		URL        string      `json:"url"`
		Size       json.Number `json:"fsize"`
		Mime       string      `json:"mime"`
		Dimensions []int       `json:"picSize"`
	}
	if json.Unmarshal([]byte(result.JSON), &d) != nil {
		return "", &PromotionUploadError{"网易图片回执格式异常"}
	}
	if !validPromotionURL(d.URL) {
		return "", &PromotionUploadError{"网易图片回执中的公开地址无效"}
	}
	if len(d.Dimensions) != 2 || !promotionRatio(d.Dimensions[0], d.Dimensions[1]) {
		return "", &PromotionUploadError{"网易未返回符合 94:45 比例的宣传图尺寸"}
	}
	// 文件服务器会返回 image/png; charset=binary 等带参数的 MIME，仍严格核对主类型。
	if d.Mime != "" {
		kind, _, err := mime.ParseMediaType(d.Mime)
		if err != nil || (kind != "image/png" && kind != "image/jpeg") {
			return "", &PromotionUploadError{"网易图片回执中的格式无效，仅支持 PNG 和 JPEG"}
		}
	}
	if size, err := d.Size.Int64(); err != nil || size <= 0 || size > 10<<20 {
		return "", &PromotionUploadError{"网易图片回执中的文件大小无效或超过 10 MB"}
	}
	return d.URL, nil
}

func promotionRatio(w, h int) bool {
	if w < 2 || h < 1 || w > 8192 || h > 8192 {
		return false
	}
	diff := w*45 - h*94
	return diff >= -47 && diff <= 47
}

// PromotionApply 只接收本地已核对的内容。三个推广类型字段和时区在协议层固定。
type PromotionApply struct {
	ItemID                           string
	Start                            int64
	Feature, Activity, Update, Extra string
	ImageURL                         string
	Confirmed                        bool
}

func promotionHTML(text string) string {
	var b strings.Builder
	for _, line := range strings.Split(text, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			b.WriteString("<p>")
			b.WriteString(html.EscapeString(line))
			b.WriteString("</p>")
		}
	}
	return b.String()
}

func (p PromotionApply) Body() ([]byte, error) {
	d := time.Unix(p.Start, 0).In(bjtime.Zone)
	if len(p.ItemID) != 19 || !validItemID(p.ItemID) || !validPromotionURL(p.ImageURL) || !promotionTime(p.Start) ||
		d.Weekday() != time.Monday || bjtime.Of(d).Start().Unix() != p.Start ||
		strings.TrimSpace(p.Feature) == "" || strings.TrimSpace(p.Activity) == "" || strings.TrimSpace(p.Update) == "" {
		return nil, formatError("单件推广位申请")
	}
	return json.Marshal(map[string]any{
		"position_id": "6", "item_category": "pe", "special_promotion": false,
		"start_time": p.Start, "start_time_zone": -8, "item_id": p.ItemID,
		"pe_channel": p.ImageURL, "is_check": p.Confirmed,
		"feature": promotionHTML(p.Feature), "activity": promotionHTML(p.Activity),
		"update": promotionHTML(p.Update), "extra": promotionHTML(p.Extra),
	})
}

// ApplyPromotion 的第一次 POST 本身就可能生效，绝不重试或自行确认。
func (c *Client) ApplyPromotion(ctx context.Context, s *Session, p PromotionApply) *WriteResult {
	body, err := p.Body()
	if err != nil {
		return &WriteResult{Outcome: WriteNotSent, Reason: "推广位申请内容有误"}
	}
	return c.postJSON(ctx, s, http.MethodPost, "promotion-banner/apply/", body)
}

// PromotionReply 只把用于判定下一步的字段交给业务层。回复中的错误正文、链接、签名不能写进日志或审计。
type PromotionReply struct {
	Outcome     WriteOutcome
	Repeat      bool
	KnownRepeat bool
	ID          string
}

func PromotionReplyOf(result *WriteResult) PromotionReply {
	unknown := PromotionReply{Outcome: WriteUnknown}
	if result == nil {
		return unknown
	}
	if result.Outcome != WriteOK {
		return PromotionReply{Outcome: result.Outcome}
	}
	var d map[string]json.RawMessage
	if json.Unmarshal(result.Data, &d) != nil || d == nil {
		return unknown
	}
	out := PromotionReply{Outcome: WriteOK}
	switch string(d["repeat_application"]) {
	case "true":
		out.Repeat = true
		// 新增的提示或错误字段必须交由人核对，不能沿用对固定提醒的授权。
		out.KnownRepeat = len(d) == 1 && result.Msg == "" && (len(result.Errors) == 0 || string(result.Errors) == "null")
	case "", "false":
	default:
		return unknown
	}
	if id := d["application_id"]; len(id) != 0 && string(id) != "null" {
		var f flex
		if json.Unmarshal(id, &f) != nil {
			return unknown
		}
		var ok bool
		out.ID, ok = f.scalar()
		if !ok {
			return unknown
		}
		if out.ID != "" && (!promotionID.MatchString(out.ID) || out.Repeat) {
			return unknown
		}
	}
	return out
}
