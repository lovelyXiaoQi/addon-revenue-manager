package netease

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// 往网易写：新建、更新手机版作品（二期 2.4，internal/submissions 的发送），传文件到文件服务器。写法照 2026-12-09 真机核实
// 过的（核实项 W1，见 cmd/neprobe 的写探测）。探测工具（cmd/neprobe）也用这里的函数；只给探测用的
// （提审、撤回、自测、删除这些路径，试取文件）在 probe_write.go。
//
// 规矩：
//   - 写作品的请求只发一次：不重试；遇到未登录不重登重发（accounts.call 的重登重试会把 fn 再调一次，写操作不能走那条路）。
//   - 超时、断线、3xx、5xx、回复不是 JSON 都算"结果不明"（不知道网易那边生效没有），由调用方停下、要人核对。
//   - 正式的写路径：POST items/categories/pe/upload（新建）、POST items/categories/pe/{19 位作品 ID}/update（更新），作品操作
//     PUT items/categories/pe/{19 位作品 ID}/{apply_review | cancel_review}（提审、撤回提审，二期 2.5，internal/works）。
//   - 文件服务器只认 fp.ps.netease.com、pfp.ps.netease.com 两个主机（凭证里的 url 不在里面就不传），不带登录 Cookie，
//     永远直连：用自己的 http.Client（FileHTTP，默认是本包单独的直连 Transport），不经过 Client.HTTP（那里可能接着
//     "经中转"的出口，见 egress.go；中转的名单里也没有这两个主机）。

// WriteOutcome 是一次写请求的结果。
type WriteOutcome string

const (
	WriteOK          WriteOutcome = "ok"       // HTTP 2xx、status 是 ok
	WriteRejected    WriteOutcome = "rejected" // 回了 JSON、status 不是 ok（网易拒绝了）；文件服务器回 4xx
	WriteNotLoggedIn WriteOutcome = "no_login" // HTTP 401 或 status 是 no_login：没处理
	WriteUnknown     WriteOutcome = "unknown"  // 超时、断线、3xx、5xx、回复认不出：不知道生效没有
	WriteNotSent     WriteOutcome = "not_sent" // 本地就拒绝了（路径、主机不在白名单），一个字节都没发
)

// WriteResult 是一次写请求（或文件上传）的原样结果。Body 是回复原文，里面可能有作品 ID、地址、签名：调用方只能存进库里、
// 本机的私有文件，不能写进报告、日志。
type WriteResult struct {
	Outcome    WriteOutcome
	HTTPStatus int // 0：没拿到回复
	Header     http.Header
	Body       []byte
	Status     string          // 回复里的 status 原文
	Msg        string          // 回复里的 msg / message（邮箱打了码）
	Data       json.RawMessage // 回复里的 data 原文
	Errors     json.RawMessage // 回复里的 errors 原文（有的话）
	Reason     string          // 本包的说明：为什么是这个结果
	Err        error           // 底层原因（网络错误、取消……）
}

// ItemReadOnlyKeys 是更新（整份往返）时从详情里去掉的只读元数据（mcdev_income 的 readOnlyFields，照网页的公开 JS）；W1 用
// 这份加上 ItemUpdateDropKeys 通过了（发了 112 个顶层键）。别的键（含不认识的）原样发回。
var ItemReadOnlyKeys = []string{"item_id", "category", "status", "item_real_status", "author_info", "create_time", "update_time",
	"online_time", "first_online_time", "apply_review_time", "queue_position", "urgent_status", "urgent_reason", "perf_data", "change_log",
	"intercept_fields", "level_data_sync_error", "level_data_sync_status", "discount_activity_status", "is_in_promotion_application",
	"can_manage_server", "can_silent_online", "can_synchronize_pc_old"}

// ItemUpdateDropKeys 是更新时另外去掉的键：不是只读元数据，但原样发回过不了网易的校验（W1：dlc_info 的 master、slave_list
// 读回来是 null，发回去 params error "Field may not be null."）。
var ItemUpdateDropKeys = []string{"dlc_info"}

// ItemUpdateDropIfEmpty 是为空（null、空串、空数组、空对象）时不发的键（W1：换过包之后原样发回报"数据不能为空"，不发则通过）。
var ItemUpdateDropIfEmpty = []string{"pri_effect_type", "sub_effect_type"}

// WriteTimeout 是写作品的请求最多等多久（调用方的 ctx 没有截止时间时）。写请求不受 Client.HTTP 的总超时（生产 30 秒）限制：
// 网易新建时要多久没量过，带几十 MB 的包时可能超过 30 秒，断在半路就成了结果不明（r10 M2）。
const WriteTimeout = 2 * time.Minute

// itemWritePath 是正式的写路径：新建（itemID 为空）或更新手机版作品。
var itemWritePath = regexp.MustCompile(`^items/categories/pe/(upload|[0-9]{19}/update)$`)

// WriteItemPath 是新建（itemID 为空）或更新 itemID 的路径。
func WriteItemPath(itemID string) string {
	if itemID == "" {
		return "items/categories/pe/upload"
	}
	return "items/categories/pe/" + itemID + "/update"
}

// WriteItem 新建（itemID 为空）或更新一件手机版作品：POST 一份 JSON 正文，只发一次。请求头同读接口，另加
// Content-Type: application/json;charset=UTF-8（两份参考实现、W1 都这样）。itemID 不是 19 位数字时一个字节都不发。
func (c *Client) WriteItem(ctx context.Context, s *Session, itemID string, body []byte) *WriteResult {
	path := WriteItemPath(itemID)
	if !itemWritePath.MatchString(path) {
		return &WriteResult{Outcome: WriteNotSent, Reason: "作品 ID 不是 19 位数字"}
	}
	return c.postJSON(ctx, s, http.MethodPost, path, body)
}

// 作品操作（二期 2.5，internal/works）：提审、撤回提审、自测（self-test-apply）、取消自测、上架、预约上架（含取消预约）是
// PUT items/categories/pe/{作品 ID}/{操作} 带 JSON 正文；改价是 POST …/change_price 带 JSON 正文（b102，两份参考实现都是 POST）；
// 删除是 DELETE items/categories/pe/{作品 ID}、不带正文（W1 真机核实过，两份参考实现同）。每一种只认自己的方法和路径（workOps），
// 别的不认。
const (
	WorkApplyReview    = "apply_review"
	WorkCancelReview   = "cancel_review"
	WorkSelfTest       = "self-test-apply"
	WorkCancelSelfTest = "cancel_self_test"
	WorkOnline         = "online"
	WorkAppointOnline  = "appoint_online" // 取消预约也是它（正文的 appoint_online_time 为 null）
	WorkChangePrice    = "change_price"
	WorkDelete         = "delete"
)

// workOp 是一种作品操作的方法和路径规则。
type workOp struct {
	method string
	path   *regexp.Regexp
	body   bool // 带 JSON 正文
}

var workOps = map[string]workOp{
	WorkApplyReview:    {http.MethodPut, regexp.MustCompile(`^items/categories/pe/[0-9]{19}/apply_review$`), true},
	WorkCancelReview:   {http.MethodPut, regexp.MustCompile(`^items/categories/pe/[0-9]{19}/cancel_review$`), true},
	WorkSelfTest:       {http.MethodPut, regexp.MustCompile(`^items/categories/pe/[0-9]{19}/self-test-apply$`), true},
	WorkCancelSelfTest: {http.MethodPut, regexp.MustCompile(`^items/categories/pe/[0-9]{19}/cancel_self_test$`), true},
	WorkChangePrice:    {http.MethodPost, regexp.MustCompile(`^items/categories/pe/[0-9]{19}/change_price$`), true},
	WorkOnline:         {http.MethodPut, regexp.MustCompile(`^items/categories/pe/[0-9]{19}/online$`), true},
	WorkAppointOnline:  {http.MethodPut, regexp.MustCompile(`^items/categories/pe/[0-9]{19}/appoint_online$`), true},
	WorkDelete:         {http.MethodDelete, regexp.MustCompile(`^items/categories/pe/[0-9]{19}$`), false},
}

// WorkOperationPath 是作品 itemID 的操作 op 的路径（删除是作品本身的路径）。
func WorkOperationPath(itemID, op string) string {
	if op == WorkDelete {
		return "items/categories/pe/" + itemID
	}
	return "items/categories/pe/" + itemID + "/" + op
}

// WorkOperationMethod 是操作 op 的 HTTP 方法；不认识的操作是空串。
func WorkOperationMethod(op string) string { return workOps[op].method }

// WorkOperationAllowed：方法 method、路径 path 是操作 op 能发的（每一种只认自己的方法和路径）。
func WorkOperationAllowed(op, method, path string) bool {
	w, ok := workOps[op]
	return ok && w.method == method && w.path.MatchString(path)
}

// OperateWork 对一件手机版作品做一个操作，只发一次，规矩同 WriteItem（不重试、不跟随跳转、不重登重发、超时只看 ctx）。
// 方法、路径不是这种操作的（WorkOperationAllowed）时一个字节都不发；删除不带正文（body 不为 nil 时不发），别的要带 JSON 正文。
func (c *Client) OperateWork(ctx context.Context, s *Session, itemID, op string, body []byte) *WriteResult {
	w, ok := workOps[op]
	path := WorkOperationPath(itemID, op)
	if !ok || !WorkOperationAllowed(op, w.method, path) {
		return &WriteResult{Outcome: WriteNotSent, Reason: "作品操作的路径不对（作品 ID 不是 19 位数字，或者不认识这个操作）"}
	}
	if w.body != (body != nil) {
		return &WriteResult{Outcome: WriteNotSent, Reason: "作品操作的正文不对（删除不带正文，别的要带）"}
	}
	return c.postJSON(ctx, s, w.method, path, body)
}

// postJSON 发一个写请求（body 不为 nil 时是 JSON 正文），只发一次，按写请求的规矩分类结果。超时只看 ctx（没有截止时间时按
// WriteTimeout 给），不用 Client.HTTP 的总超时。
func (c *Client) postJSON(ctx context.Context, s *Session, method, path string, body []byte) *WriteResult {
	if s == nil {
		return &WriteResult{Outcome: WriteNotSent, Reason: "没有会话"}
	}
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, WriteTimeout)
		defer cancel()
	}
	h := c.webHeaders()
	if body != nil {
		h.Set("Content-Type", "application/json;charset=UTF-8")
	}
	u := &url.URL{Scheme: "https", Host: apiHost, Path: "/" + path}
	resp, err := c.sendWith(ctx, c.writeHTTPClient(), s, method, u, h, body, smallBodyLimit)
	if err != nil {
		return &WriteResult{Outcome: WriteUnknown, Reason: "没拿到回复：" + netReason(err), Err: err}
	}
	return classifyWrite(resp)
}

func classifyWrite(resp *response) *WriteResult {
	r := &WriteResult{HTTPStatus: resp.status, Header: resp.header, Body: resp.body}
	if resp.status == http.StatusUnauthorized {
		r.Outcome, r.Reason = WriteNotLoggedIn, "HTTP 401"
		return r
	}
	var env struct {
		Status  flex            `json:"status"`
		Msg     flex            `json:"msg"`
		Message flex            `json:"message"`
		Data    json.RawMessage `json:"data"`
		Errors  json.RawMessage `json:"errors"`
	}
	if !isJSONObject(resp.body) || json.Unmarshal(resp.body, &env) != nil {
		r.Outcome, r.Reason = WriteUnknown, fmt.Sprintf("HTTP %d，回复不是 JSON 对象", resp.status)
		return r
	}
	r.Status, r.Data, r.Errors = env.Status.str(), env.Data, env.Errors
	r.Msg = env.Msg.str()
	if r.Msg == "" {
		r.Msg = env.Message.str()
	}
	r.Msg = RedactEmails(r.Msg)
	switch {
	case r.Status == "no_login":
		r.Outcome, r.Reason = WriteNotLoggedIn, "status=no_login"
	case resp.status >= 300 && resp.status <= 399 || resp.status >= 500:
		r.Outcome, r.Reason = WriteUnknown, fmt.Sprintf("HTTP %d", resp.status)
	case r.Status == "ok" && resp.status >= 200 && resp.status <= 299:
		r.Outcome = WriteOK
	case r.Status == "" || r.Status == "ok":
		r.Outcome, r.Reason = WriteUnknown, fmt.Sprintf("HTTP %d，status=%q", resp.status, r.Status)
	default:
		r.Outcome, r.Reason = WriteRejected, fmt.Sprintf("HTTP %d，status=%s", resp.status, truncateRunes(r.Status, 64))
	}
	return r
}

// ───── 上传凭证 ─────

// FileHosts 是文件服务器的主机（凭证里的 url 只认这两个）：secure=false 是 fp，true 是 pfp（2026-12-09 真机）。
var FileHosts = []string{"fp.ps.netease.com", "pfp.ps.netease.com"}

// ProbeFileHosts 是 FileHosts 原来的名字（出口开关的测试、探测工具还在用）。
var ProbeFileHosts = FileHosts

// CheckUploadURL 检查凭证里的上传地址：https、主机在 FileHosts 里、不带端口和用户名。
func CheckUploadURL(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Port() != "" || u.Opaque != "" {
		return nil, errors.New("上传地址不是 https 的普通地址")
	}
	for _, h := range FileHosts {
		if u.Host == h {
			return u, nil
		}
	}
	return nil, errors.New("上传地址的主机不在白名单里（只认 fp.ps.netease.com、pfp.ps.netease.com）")
}

// FileToken 是解开的上传凭证（Policy <签名>:<base64(JSON)>）。Token 全文能拿去上传：不能写进报告、日志。
type FileToken struct {
	Token    string
	URL      string   // JSON 里的 url
	Keys     []string // JSON 的键（原来的先后）
	FileType string   // 要凭证时的 file_type（回执里带回给作品接口）
	Secure   bool     // 要凭证时的 secure
}

// ParseFileToken 解 filepicker/file_token 回复的 data（{token: "Policy …"}）。
func ParseFileToken(data json.RawMessage) (*FileToken, error) {
	var d struct {
		Token string `json:"token"`
	}
	if json.Unmarshal(data, &d) != nil || !strings.HasPrefix(d.Token, "Policy ") {
		return nil, errors.New("凭证不是 Policy 开头的字符串")
	}
	_, b64, ok := strings.Cut(strings.TrimPrefix(d.Token, "Policy "), ":")
	if !ok {
		return nil, errors.New("凭证里没有冒号")
	}
	raw, err := base64.StdEncoding.DecodeString(b64)
	if err != nil {
		if raw, err = base64.RawStdEncoding.DecodeString(b64); err != nil {
			return nil, errors.New("凭证冒号后面不是 base64")
		}
	}
	keys, err := tokenJSONKeys(raw)
	if err != nil {
		return nil, errors.New("凭证里的 JSON 解不开")
	}
	var p struct {
		URL string `json:"url"`
	}
	_ = json.Unmarshal(raw, &p)
	if p.URL == "" {
		return nil, errors.New("凭证里没有 url")
	}
	return &FileToken{Token: d.Token, URL: p.URL, Keys: keys}, nil
}

// tokenJSONKeys 是一个 JSON 对象的键，按原文的先后。
func tokenJSONKeys(raw []byte) ([]string, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return nil, errors.New("不是对象")
	}
	var keys []string
	for dec.More() {
		t, err := dec.Token()
		if err != nil {
			return nil, err
		}
		k, _ := t.(string)
		keys = append(keys, k)
		var skip json.RawMessage
		if err := dec.Decode(&skip); err != nil {
			return nil, err
		}
	}
	return keys, nil
}

// GetFileToken 要一个上传凭证（GET filepicker/file_token?file_type=&secure=，带登录 Cookie，读操作），解开、核对上传地址的
// 主机在白名单里。凭证大约管 15 分钟（真机：timestamp 是请求之后约 15 分钟）：要了马上传。
func (c *Client) GetFileToken(ctx context.Context, s *Session, fileType string, secure bool) (*FileToken, error) {
	if !fileTypeName.MatchString(fileType) {
		return nil, errors.New("file_type 只能是小写字母、数字和下划线")
	}
	data, err := c.apiGetLimit(ctx, s, "filepicker/file_token", "file_type="+fileType+"&secure="+strconv.FormatBool(secure), smallBodyLimit)
	if err != nil {
		return nil, err
	}
	tok, err := ParseFileToken(data)
	if err != nil {
		return nil, &APIError{HTTPStatus: http.StatusOK, Message: "上传凭证认不出：" + err.Error()}
	}
	if _, err := CheckUploadURL(tok.URL); err != nil {
		return nil, &APIError{HTTPStatus: http.StatusOK, Message: "上传凭证里的地址不能用：" + err.Error()}
	}
	tok.FileType, tok.Secure = fileType, secure
	return tok, nil
}

// ───── 传文件 ─────

// UploadResult 是传一个文件的结果。JSON 是回复里那段 JSON 的原文（包在 <textarea> 里时取出来、解了 HTML 实体），回执的
// body 就用它；Signature 是响应头 x-ntes-signature。两样都不能写进报告、日志。
type UploadResult struct {
	WriteResult
	ContentType string
	JSON        string
	Wrapped     bool // 回复是 HTML、JSON 包在 <textarea> 里
	Signature   string
	Sent        int64 // 文件本身发出去了多少字节（不含表单的其余部分）
}

// Receipt 是一个上传回执：交给作品接口的是 {body, file_type, sign}（Value）；URL、FSize 取自回执正文，只是记下来用（详情
// 插图的地址、视频的 size）。Body 必须逐字是文件服务器给的原文：把它解析再写出来（分隔符、键序变了）网易回"签名验证错误"
// （2026-12-09 真机）。
type Receipt struct {
	Body     string
	FileType string
	Sign     string
	URL      string
	FSize    int64
}

// Value 是交给作品接口的回执对象（键按字典序：body、file_type、sign，同 W1 发出去的）。
func (r Receipt) Value() map[string]string {
	return map[string]string{"body": r.Body, "file_type": r.FileType, "sign": r.Sign}
}

// ReceiptOf 从回执正文（原文）里取 url、fsize，配上 file_type、签名。正文不是 JSON 对象时 ok 为假。
func ReceiptOf(body, fileType, sign string) (Receipt, bool) {
	var d struct {
		URL   string      `json:"url"`
		FSize json.Number `json:"fsize"`
	}
	dec := json.NewDecoder(strings.NewReader(body))
	dec.UseNumber()
	if !isJSONObject([]byte(body)) || dec.Decode(&d) != nil {
		return Receipt{}, false
	}
	n, _ := d.FSize.Int64()
	return Receipt{Body: body, FileType: fileType, Sign: sign, URL: d.URL, FSize: n}, true
}

var textareaRe = regexp.MustCompile(`(?is)<textarea[^>]*>(.*?)</textarea>`)

// UploadFile 是要传的一个文件：Body 读出来的正好是 Size 个字节。Progress 不为 nil 时随发送进度回调（文件本身已发的字节数）。
type UploadFile struct {
	Name        string
	ContentType string
	Body        io.Reader
	Size        int64
	Progress    func(sent int64)
	// NoAccept：不带 Accept: application/json（只给探测工具对照回复包不包在 <textarea> 里用；平台的发送总是带）。
	NoAccept bool
}

// directTransport 是上传用的直连 Transport：不读环境变量里的代理，不经过 Client.HTTP（那里可能接着经中转的出口）。
var directTransport = sync.OnceValue(func() *http.Transport {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.Proxy = nil
	return t
})

// DirectTransport 是连文件服务器用的直连 Transport（探测工具给它包上自己的限速）。
func DirectTransport() *http.Transport { return directTransport() }

// fileClient 是发往文件服务器的 http.Client：FileHTTP（测试换成假服务器的）或者本包的直连 Transport；不带 Cookie 罐、不跟随
// 重定向、没有总超时（按大小算的超时由 UploadFile 用 ctx 给）。
func (c *Client) fileClient() *http.Client {
	hc := http.Client{Transport: directTransport()}
	if c.FileHTTP != nil {
		hc = *c.FileHTTP
	}
	hc.Jar = nil
	hc.Timeout = 0
	hc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &hc
}

// UploadTimeout 是传 size 字节的文件最多等多久：2 分钟加上按 32 KiB/s 算的时间，最多 60 分钟（视频几十 MB 在慢网下也够）。
func UploadTimeout(size int64) time.Duration {
	d := 2*time.Minute + time.Duration(size/(32<<10))*time.Second
	return min(d, 60*time.Minute)
}

// switchWriter 把 multipart.Writer 的输出先写进 head、再写进 tail：文件内容不进内存，Content-Length 照样算得准（和整块
// 拼好再发的字节逐个相同，W1 就是整块发的）。
type switchWriter struct{ w *bytes.Buffer }

func (s *switchWriter) Write(p []byte) (int, error) { return s.w.Write(p) }

// countingReader 数读出去了多少字节，按进度回调（最多每 64 KiB 一次，读完时一次）。
type countingReader struct {
	r        io.Reader
	n, last  int64
	progress func(int64)
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	if c.progress != nil && (c.n-c.last >= 64<<10 || err == io.EOF && c.n != c.last) {
		c.last = c.n
		c.progress(c.n)
	}
	return n, err
}

// UploadFile 把一个文件 multipart POST 到凭证里的地址（主机要过 CheckUploadURL）：表单字段 Authorization（凭证全文）在前、
// fpfile（文件，带文件名和 Content-Type）在后，带 Accept: application/json（真机：回复是裸 JSON；不带时包在 <textarea> 里，
// 也认）。不带任何 Cookie，只发一次（重试由调用方决定：超时、断线、5xx 可以换个凭证重传，4xx 不重传）。文件流式发送、带
// Content-Length；ctx 没有截止时间时按 UploadTimeout(Size) 给。
func (c *Client) UploadFile(ctx context.Context, tok *FileToken, f UploadFile) *UploadResult {
	if tok == nil {
		return &UploadResult{WriteResult: WriteResult{Outcome: WriteNotSent, Reason: "没有上传凭证"}}
	}
	u, err := CheckUploadURL(tok.URL)
	if err != nil {
		return &UploadResult{WriteResult: WriteResult{Outcome: WriteNotSent, Reason: err.Error()}}
	}
	if f.Size < 0 || f.Body == nil {
		return &UploadResult{WriteResult: WriteResult{Outcome: WriteNotSent, Reason: "文件不对"}}
	}
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, UploadTimeout(f.Size))
		defer cancel()
	}
	var head, tail bytes.Buffer
	sw := &switchWriter{w: &head}
	mw := multipart.NewWriter(sw)
	if err := mw.WriteField("Authorization", tok.Token); err != nil {
		return &UploadResult{WriteResult: WriteResult{Outcome: WriteNotSent, Reason: "拼不出表单"}}
	}
	ph := textproto.MIMEHeader{}
	ph.Set("Content-Disposition", fmt.Sprintf(`form-data; name="fpfile"; filename=%q`, f.Name))
	ph.Set("Content-Type", f.ContentType)
	if _, err := mw.CreatePart(ph); err != nil {
		return &UploadResult{WriteResult: WriteResult{Outcome: WriteNotSent, Reason: "拼不出表单"}}
	}
	sw.w = &tail
	if err := mw.Close(); err != nil {
		return &UploadResult{WriteResult: WriteResult{Outcome: WriteNotSent, Reason: "拼不出表单"}}
	}
	counter := &countingReader{r: io.LimitReader(f.Body, f.Size), progress: f.Progress}
	body := io.MultiReader(bytes.NewReader(head.Bytes()), counter, bytes.NewReader(tail.Bytes()))
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.String(), body)
	if err != nil {
		return &UploadResult{WriteResult: WriteResult{Outcome: WriteNotSent, Reason: "上传地址无效"}}
	}
	req.ContentLength = int64(head.Len()) + f.Size + int64(tail.Len())
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("Origin", webOrigin)
	req.Header.Set("Referer", webReferer)
	req.Header.Set("User-Agent", c.userAgent())
	if !f.NoAccept {
		req.Header.Set("Accept", "application/json")
	}
	resp, err := c.fileClient().Do(req)
	if err != nil {
		err = bareError(err)
		return &UploadResult{WriteResult: WriteResult{Outcome: WriteUnknown, Reason: "没拿到回复：" + netReason(err), Err: err}, Sent: counter.n}
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, smallBodyLimit+1))
	if err != nil || len(data) > smallBodyLimit {
		return &UploadResult{WriteResult: WriteResult{Outcome: WriteUnknown, HTTPStatus: resp.StatusCode, Reason: "回复没读完或太大"}, Sent: counter.n}
	}
	r := classifyUpload(resp.StatusCode, resp.Header, data)
	r.Sent = counter.n
	if r.Outcome == WriteOK && counter.n != f.Size {
		r.Outcome, r.Reason = WriteUnknown, fmt.Sprintf("文件只读出 %d / %d 字节", counter.n, f.Size)
	}
	return r
}

func classifyUpload(status int, header http.Header, body []byte) *UploadResult {
	r := &UploadResult{WriteResult: WriteResult{HTTPStatus: status, Header: header, Body: body}, ContentType: header.Get("Content-Type"),
		Signature: header.Get("X-Ntes-Signature")}
	switch {
	case status >= 400 && status <= 499:
		r.Outcome, r.Reason = WriteRejected, fmt.Sprintf("文件服务器回 HTTP %d", status)
		return r
	case status < 200 || status > 299:
		r.Outcome, r.Reason = WriteUnknown, fmt.Sprintf("文件服务器回 HTTP %d", status)
		return r
	}
	text := strings.TrimSpace(string(body))
	if !isJSONObject([]byte(text)) {
		m := textareaRe.FindAllStringSubmatch(text, -1)
		if len(m) != 1 {
			r.Outcome, r.Reason = WriteUnknown, fmt.Sprintf("回复既不是 JSON，也不是恰好一个 <textarea>（%d 个）", len(m))
			return r
		}
		text, r.Wrapped = strings.TrimSpace(html.UnescapeString(m[0][1])), true
	}
	var env map[string]json.RawMessage
	if !isJSONObject([]byte(text)) || json.Unmarshal([]byte(text), &env) != nil {
		r.Outcome, r.Reason = WriteUnknown, "回复里的 JSON 解不开"
		return r
	}
	r.JSON = text
	var st flex
	if raw, ok := env["status"]; ok && json.Unmarshal(raw, &st) == nil && st.str() != "" && st.str() != "ok" {
		r.Status = st.str()
		r.Outcome, r.Reason = WriteRejected, "回复里 status="+truncateRunes(st.str(), 64)
		return r
	}
	if r.Signature == "" {
		r.Outcome, r.Reason = WriteUnknown, "响应头里没有 x-ntes-signature"
		return r
	}
	r.Outcome = WriteOK
	return r
}
