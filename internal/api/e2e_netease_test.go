package api

// b116 端到端回归测试用的假网易：一台 https 的测试服务器，同时扮演开发者平台（mc-launcher.webapp.163.com，经 netease.Client.APIBase
// 指过来）和文件服务器（fp / pfp.ps.netease.com，经 netease.Client.FileHTTP 的改写 Transport 指过来）。平台这边是真的账号管理器
// （accounts.Manager + netease.Client）在发请求：请求的方法、路径、正文、排队先后都是真的。
//
// 回复的形状照真机核实过的写；没核实过的照平台现在的假定写，并在那一处标"照平台的假定，真机没核实，第一次真用后照真机的回答改"
// （这样标着的有六处：改价的回复与变化、预约时刻的写法、取消自测后 item_real_status 回 99、排队确认、挂主包时清掉残留、自测状态；
// 另有撤回提审回到 init）。这些地方的断言对真机没有说服力：两边一起错也能过。

import (
	"bytes"
	"crypto/md5"
	"crypto/sha1"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"image"
	_ "image/png"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// e2eSession 是假网易认的 NTES_SESS（导入 Cookie 时用它）。
const e2eSession = "e2e-session-0001"

// e2eReq 是假网易收到的一个请求（按到达的先后）。
type e2eReq struct {
	Seq                int
	Method             string
	File               bool   // 发往文件服务器的
	Host               string // 文件服务器的主机（File 时）
	Path               string // 不带开头的斜杠：items/categories/pe/upload
	Query              string
	Body               []byte
	FileName, FileType string // 文件服务器：fpfile 的文件名、Content-Type
}

func (r e2eReq) String() string { return r.Method + " " + r.Path }

// e2eFeedback 是一件作品的审核反馈（GET …/feedback 的 data，只留最新的一次——真机）。
type e2eFeedback struct {
	OpTime   time.Time
	Rich     string // rich_feedback
	PackCode int64  // pack_error_code
}

// e2eNetEase 是假网易的状态：作品的详情（map，键同真机）、哪些作品不在作品列表里（残留）、审核反馈；收到的请求。
type e2eNetEase struct {
	t    *testing.T
	srv  *httptest.Server
	host string
	now  func() time.Time

	mu       sync.Mutex
	reqs     []e2eReq
	items    map[string]map[string]any
	order    []string        // 作品列表的先后（按创建）
	hidden   map[string]bool // 有详情、但不在作品列表里
	feedback map[string]e2eFeedback
	nextID   int64
	uploads  int
	// queueFirst：提审 / 自测第一次（is_check_apply 为假）回 need_check_apply（真机 async_wait_queue_setting 开着排队确认）。
	queueFirst bool
	// hooks：按"方法 路径"（路径里作品编号写成 {id}）先拦一下；返回 handled 为真时用它的回复（在锁里调用）。
	hooks map[string]func(r *e2eReq, id string) (status int, body string, handled bool)
	// abortNext：下一个匹配"方法 路径"的请求在处理完之后不回复、直接断开（客户端拿不到回复：结果不明）。
	abortNext map[string]bool
	// gate：匹配"方法 路径"的请求到了之后先等 gate 关上（在锁外等），到的时候往 arrived 里报一声（前台优先那条支线）。
	gate    map[string]chan struct{}
	arrived chan string
}

func newE2ENetEase(t *testing.T, now func() time.Time) *e2eNetEase {
	t.Helper()
	f := &e2eNetEase{t: t, now: now, items: map[string]map[string]any{}, hidden: map[string]bool{}, feedback: map[string]e2eFeedback{},
		nextID: 4692000000000003860, queueFirst: true, hooks: map[string]func(*e2eReq, string) (int, string, bool){},
		abortNext: map[string]bool{}, gate: map[string]chan struct{}{}, arrived: make(chan string, 16)}
	f.srv = httptest.NewTLSServer(f)
	t.Cleanup(f.srv.Close)
	u, _ := url.Parse(f.srv.URL)
	f.host = u.Host
	return f
}

// fileTransport 把发往文件服务器（fp / pfp.ps.netease.com）的请求改发到假网易（路径前加 /file/<主机>），别的主机一律拒绝。
type fileTransport struct {
	f  *e2eNetEase
	rt http.RoundTripper
}

func (t fileTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Host != "fp.ps.netease.com" && r.URL.Host != "pfp.ps.netease.com" {
		return nil, fmt.Errorf("测试里不许访问 %s", r.URL.Host)
	}
	r2 := r.Clone(r.Context())
	r2.URL.Scheme, r2.URL.Host = "https", t.f.host
	r2.URL.Path = "/file/" + r.URL.Host + r.URL.Path
	r2.Host = t.f.host
	return t.rt.RoundTrip(r2)
}

// apiOnly 只放行发往假网易的请求：测试绝不能连到真的网易。
type apiOnly struct {
	host string
	rt   http.RoundTripper
}

func (o apiOnly) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Host != o.host {
		return nil, fmt.Errorf("测试里不许访问 %s", r.URL.Host)
	}
	return o.rt.RoundTrip(r)
}

var e2eIDInPath = regexp.MustCompile(`[0-9]{19}`)

// key 是请求的"方法 路径"，作品编号换成 {id}。
func (r *e2eReq) key() (string, string) {
	id := e2eIDInPath.FindString(r.Path)
	return r.Method + " " + e2eIDInPath.ReplaceAllString(r.Path, "{id}"), id
}

func (f *e2eNetEase) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	req := e2eReq{Method: r.Method, Path: strings.TrimPrefix(r.URL.Path, "/"), Query: r.URL.RawQuery, Body: body}
	if rest, ok := strings.CutPrefix(req.Path, "file/"); ok {
		req.File = true
		req.Host, req.Path, _ = strings.Cut(rest, "/")
	}
	key, id := req.key()
	f.mu.Lock()
	gate := f.gate[key]
	delete(f.gate, key) // 只拦第一个
	f.mu.Unlock()
	if gate != nil {
		f.arrived <- key
		<-gate
	}
	f.mu.Lock()
	req.Seq = len(f.reqs) + 1
	var status int
	var reply string
	var header http.Header
	if req.File {
		status, reply, header = f.fileLocked(&req, r.Header.Get("Content-Type"))
	} else if !strings.Contains(r.Header.Get("Cookie"), "NTES_SESS="+e2eSession) {
		status, reply = http.StatusOK, `{"status":"no_login","msg":"请先登录"}`
	} else if h := f.hooks[key]; h != nil {
		var handled bool
		if status, reply, handled = h(&req, id); !handled {
			status, reply = f.apiLocked(&req, key, id)
		}
	} else {
		status, reply = f.apiLocked(&req, key, id)
	}
	f.reqs = append(f.reqs, req)
	abort := f.abortNext[key]
	delete(f.abortNext, key)
	f.mu.Unlock()
	if abort {
		panic(http.ErrAbortHandler) // 处理完了不回复：客户端拿不到回复（真机的超时、断线）
	}
	for k, vs := range header {
		w.Header()[k] = vs
	}
	if w.Header().Get("Content-Type") == "" {
		w.Header().Set("Content-Type", "application/json")
	}
	w.WriteHeader(status)
	_, _ = io.WriteString(w, reply)
}

func neOK(data any) (int, string) {
	raw, _ := json.Marshal(map[string]any{"status": "ok", "msg": "", "data": data})
	return http.StatusOK, string(raw)
}

// notFound404 是读一件不存在的作品（删掉了的、名单里的残留）：HTTP 404（真机：读详情 404；正文的写法没记，照 DRF 的默认写）。
func notFound404() (int, string) { return http.StatusNotFound, `{"detail":"Not found."}` }

// utc 是 apply_review_time、online_time 那种写法（UTC、六位小数秒，真机）。
func utc(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05.000000+00:00") }

func (f *e2eNetEase) apiLocked(r *e2eReq, key, id string) (int, string) {
	q, _ := url.ParseQuery(r.Query)
	switch key {
	case "GET users/me":
		return neOK(map[string]any{"user_id": "e2e0000000000000000000a1", "nickname": "测试开发者", "level": 3, "use_price_rank": true})
	case "GET items/mc_consts/":
		return http.StatusOK, `{"status":"ok","msg":"","data":` + e2eConsts + `}`
	case "GET setting/common/":
		if q.Get("name") != "item_price_setting" {
			break
		}
		return http.StatusOK, `{"status":"ok","msg":"","data":` + e2ePriceSetting + `}`
	case "GET item-tag/":
		return http.StatusOK, `{"status":"ok","msg":"","data":{"tag_list":["生存","武器","科技","幸运方块"]}}`
	case "GET items/categories/pe/":
		return neOK(f.listLocked())
	case "GET items/categories/comp/":
		return neOK(map[string]any{"count": 0, "item": []any{}})
	case "GET items/categories/pe/{id}":
		d, found := f.items[id]
		if !found {
			return notFound404()
		}
		return neOK(d)
	case "GET items/categories/pe/{id}/feedback":
		fb, found := f.feedback[id]
		if !found {
			return notFound404() // 从未提审（真机 404）
		}
		var code any
		if fb.PackCode != 0 {
			code = fb.PackCode
		}
		return neOK(map[string]any{"op_time": utc(fb.OpTime), "rich_feedback": fb.Rich, "feedback": "", "pack_error_code": code})
	case "GET items/categories/pe/{id}/incomes/":
		return neOK(map[string]any{"count": 0, "total_diamonds": 0, "total_points": 0, "orders": []any{}})
	case "GET filepicker/file_token":
		return f.tokenLocked(q.Get("file_type"), q.Get("secure") == "true")
	case "POST items/categories/pe/upload":
		return f.createLocked(r)
	case "POST items/categories/pe/{id}/update":
		return f.updateLocked(r, id)
	case "PUT items/categories/pe/{id}/apply_review", "PUT items/categories/pe/{id}/self-test-apply":
		return f.applyLocked(r, id, strings.HasSuffix(key, "self-test-apply"))
	case "PUT items/categories/pe/{id}/cancel_self_test":
		// 照平台的假定，真机没核实，第一次真用后照真机的回答改：取消自测后回到 init、item_real_status 回 99（删除要 99，"自测 → 取消 →
		// 删除"这条主线最要紧的一步是这里替它定的）。
		d := f.items[id]
		if d == nil {
			return notFound404()
		}
		d["status"], d["item_real_status"] = "init", 99
		return neOK(map[string]any{})
	case "PUT items/categories/pe/{id}/cancel_review":
		// 照平台的假定，真机没核实，第一次真用后照真机的回答改：撤回提审后回到 init（平台按"状态不再是审核中"判生效）。
		d := f.items[id]
		if d == nil {
			return notFound404()
		}
		d["status"] = "init"
		return neOK(map[string]any{})
	case "PUT items/categories/pe/{id}/online":
		d := f.items[id]
		if d == nil {
			return notFound404()
		}
		d["status"], d["item_real_status"] = "online", 1
		d["online_time"] = utc(f.now())
		if d["first_online_time"] == nil {
			d["first_online_time"] = d["online_time"]
		}
		delete(d, "appoint_online_time")
		return neOK(map[string]any{})
	case "PUT items/categories/pe/{id}/appoint_online":
		// 照平台的假定，真机没核实，第一次真用后照真机的回答改：预约后列表行的 appoint_online_time 是发出去的那一刻的原文、状态留在
		// accept；取消（null）后这个键没了（真机没预约时是没有这个键或 null；有预约时的写法没见过）。
		d := f.items[id]
		if d == nil {
			return notFound404()
		}
		var b struct {
			At *string `json:"appoint_online_time"`
		}
		_ = json.Unmarshal(r.Body, &b)
		if b.At == nil {
			delete(d, "appoint_online_time")
		} else {
			d["appoint_online_time"] = *b.At
		}
		return neOK(map[string]any{})
	case "POST items/categories/pe/{id}/change_price":
		// 照平台的假定，真机没核实，第一次真用后照真机的回答改：改价的请求与回复（回 ok、data 空）、改完详情里三个价格字段变成发出去的
		// （真机没发过改价）。
		d := f.items[id]
		if d == nil {
			return notFound404()
		}
		var b map[string]any
		_ = json.Unmarshal(r.Body, &b)
		d["price"], d["price_rank"], d["price_type"] = b["price"], b["price_rank"], b["price_type"]
		return neOK(map[string]any{})
	case "DELETE items/categories/pe/{id}":
		d := f.items[id]
		if d == nil {
			return notFound404()
		}
		if d["status"] != "init" {
			return http.StatusOK, `{"status":"fail","msg":"只能删除未上架的组件"}`
		}
		delete(f.items, id)
		f.order = slices.DeleteFunc(f.order, func(s string) bool { return s == id })
		return neOK(map[string]any{})
	}
	f.t.Errorf("假网易收到意外的请求：%s %s?%s", r.Method, r.Path, r.Query)
	return http.StatusNotFound, `{"detail":"Not found."}`
}

// listLocked 是作品列表（items/categories/pe/）的 data：count 等于条数（真机），每行是详情里的几个键。
func (f *e2eNetEase) listLocked() map[string]any {
	rows := []any{}
	for _, id := range f.order {
		d, found := f.items[id]
		if !found || f.hidden[id] {
			continue
		}
		row := map[string]any{}
		for _, k := range []string{"item_id", "item_name", "status", "price_type", "price", "pri_type", "create_time", "apply_review_time",
			"online_time", "appoint_online_time", "sync_pc_flag"} {
			if v, has := d[k]; has {
				row[k] = v
			}
		}
		rows = append(rows, row)
	}
	return map[string]any{"count": len(rows), "item": rows}
}

// tokenLocked 是上传凭证：Policy <28 个字符的签名>:<base64(JSON)>，JSON 的键和先后照真机（W1）；主机由 secure 决定。
func (f *e2eNetEase) tokenLocked(fileType string, secure bool) (int, string) {
	host, dir := "fp.ps.netease.com", "/x19/file/new/"
	if secure {
		host, dir = "pfp.ps.netease.com", "/x19s/file/new/"
	}
	ts := f.now().Add(15 * time.Minute).Unix()
	policy := fmt.Sprintf(`{"timestamp": %d, "method": "POST", "url": "https://%s%s", "https": true, "uploadLimit": 4, "rmMeta": true, "uid": "e2e", "fsizeLimit": [1, 2147483648], "mimeLimit": [%q]}`,
		ts, host, dir, fileType)
	sig := base64.StdEncoding.EncodeToString(sha1.New().Sum([]byte(policy)))[:28]
	return neOK(map[string]any{"token": "Policy " + sig + ":" + base64.StdEncoding.EncodeToString([]byte(policy))})
}

// fileLocked 是文件服务器收一个文件（multipart：Authorization 在前、fpfile 在后）：回执照真机——裸 JSON、Python json.dumps 的
// 分隔符、响应头 x-ntes-signature（28 个字符）、Content-Type text/json。资源包、视频原样（fsize、md5 是传出去的）；图片被重新
// 处理（fsize 变大、md5 不是原来的，picSize 是 [宽, 高]）。地址：资源包在 pfp.ps.netease.com，别的在 x19.fp.ps.netease.com。
func (f *e2eNetEase) fileLocked(r *e2eReq, contentType string) (int, string, http.Header) {
	_, params, err := mime.ParseMediaType(contentType)
	if err != nil {
		return http.StatusBadRequest, `{"error":"bad form"}`, nil
	}
	mr := multipart.NewReader(bytes.NewReader(r.Body), params["boundary"])
	var auth string
	var data []byte
	for {
		p, err := mr.NextPart()
		if err != nil {
			break
		}
		b, _ := io.ReadAll(p)
		switch p.FormName() {
		case "Authorization":
			auth = string(b)
		case "fpfile":
			data, r.FileName, r.FileType = b, p.FileName(), p.Header.Get("Content-Type")
		}
	}
	if !strings.HasPrefix(auth, "Policy ") || data == nil {
		return http.StatusForbidden, `{"error":"no auth"}`, nil
	}
	f.uploads++
	sum := md5.Sum(data)
	h := http.Header{}
	h.Set("Content-Type", "text/json; charset=utf-8")
	h.Set("X-Ntes-Signature", fmt.Sprintf("sig%025d", f.uploads))
	name := fmt.Sprintf("%032x", f.uploads*7919)
	switch {
	case r.Host == "pfp.ps.netease.com":
		return http.StatusOK, fmt.Sprintf(`{"url": "https://pfp.ps.netease.com/x19s/file/%s", "mime": "application/zip", "fsize": %d, "md5": "%s"}`,
			name, len(data), hex.EncodeToString(sum[:])), h
	case strings.HasPrefix(r.FileType, "image/"):
		cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
		if err != nil {
			return http.StatusBadRequest, `{"error":"bad image"}`, nil
		}
		re := md5.Sum(append([]byte("reprocessed"), data...))
		return http.StatusOK, fmt.Sprintf(`{"url": "https://x19.fp.ps.netease.com/file/%s", "mime": "%s", "fsize": %d, "md5": "%s", "picSize": [%d, %d]}`,
			name, r.FileType, len(data)+4096, hex.EncodeToString(re[:]), cfg.Width, cfg.Height), h
	default:
		return http.StatusOK, fmt.Sprintf(`{"url": "https://x19.fp.ps.netease.com/file/%s", "mime": "%s", "fsize": %d, "md5": "%s"}`,
			name, r.FileType, len(data), hex.EncodeToString(sum[:])), h
	}
}

// receiptURL 取回执对象（{body, file_type, sign}）里 body 的 url。
func receiptURL(v any) string {
	m, _ := v.(map[string]any)
	body, _ := m["body"].(string)
	var r struct {
		URL string `json:"url"`
		MD5 string `json:"md5"`
	}
	_ = json.Unmarshal([]byte(body), &r)
	return r.URL
}

func receiptMD5(v any) string {
	m, _ := v.(map[string]any)
	body, _ := m["body"].(string)
	var r struct {
		MD5 string `json:"md5"`
	}
	_ = json.Unmarshal([]byte(body), &r)
	return r.MD5
}

// createLocked 是新建（POST items/categories/pe/upload）：照真机建成后的样子存详情（status init、item_real_status 99、版本 0.1、
// dlc_info 不设；文件引用读回来是地址字符串，资源包的 res_info.res_md5 是回执的 md5），回 data 只有 item_id。
func (f *e2eNetEase) createLocked(r *e2eReq) (int, string) {
	var b map[string]any
	if err := json.Unmarshal(r.Body, &b); err != nil {
		return http.StatusOK, `{"status":"params error","msg":"","errors":{"body":["bad json"]}}`
	}
	if s, isStr := b["corp_proof_image"].(string); b["corp_proof_image"] != nil && (!isStr || !strings.HasPrefix(s, "https://")) {
		// 真机（2026-12-09）：授权证明发回执对象时 params error、URL格式错误，没有建出作品。
		return http.StatusOK, `{"status":"params error","msg":"","errors":{"corp_proof_image":["URL格式错误"]}}`
	}
	id := strconv.FormatInt(f.nextID, 10)
	f.nextID++
	d := map[string]any{}
	for k, v := range b {
		d[k] = v
	}
	d["item_id"], d["status"], d["item_real_status"], d["item_version"] = id, "init", 99, "0.1"
	d["create_time"] = utc(f.now())
	d["dlc_info"] = map[string]any{"dlc_switch": false, "dlc_type": "off", "master": nil, "slave_list": nil}
	d["prerequisite_items"] = []any{}
	d["discount"], d["discount_activity_status"], d["is_in_promotion_application"] = []any{}, "init", false
	d["first_online_time"] = nil
	if chans, isList := b["channel"].([]any); isList {
		out := []any{}
		for _, c := range chans {
			cm, _ := c.(map[string]any)
			out = append(out, map[string]any{"channel_id": cm["channel_id"], "channel_url": receiptURL(cm["channel_url"]), "version": fmt.Sprint(cm["version"])})
		}
		d["channel"] = out
	}
	if res, isList := b["res"].([]any); isList {
		out := []any{}
		for i, x := range res {
			rm, _ := x.(map[string]any)
			out = append(out, map[string]any{"add_version": true, "mc_version": []any{}, "res_id": i + 1, "res_name": rm["res_name"], "res_url": "res_url",
				"res_info": map[string]any{"res_md5": receiptMD5(rm["res_url"]), "res_size": 1, "res_time": utc(f.now())}})
		}
		d["res"] = out
	}
	if vids, isList := b["video_info_list"].([]any); isList {
		out := []any{}
		for _, v := range vids {
			vm, _ := v.(map[string]any)
			out = append(out, map[string]any{"url": receiptURL(vm["url"]), "cover": receiptURL(vm["cover"]), "size": vm["size"]})
		}
		d["video_info_list"] = out
	}
	if tags, isList := b["tags"].([]any); isList && len(tags) > 3 {
		d["tags"] = tags[:3] // 真机：模组标签最多留 3 个，多的不报错
	}
	delete(d, "is_check_apply")
	f.items[id] = d
	f.order = append(f.order, id)
	return neOK(map[string]any{"item_id": id})
}

// updateLocked 是更新（整份往返）。这里只认挂到主包那一种（dlc_info 是 slave）：主包要在架（不在架回 fail、关联主包未上架——真机），
// 这件和名单里各件的 dlc_info、主包的名单都换成发来的 slave_list；名单里已经不存在的作品被网易清掉（未核实：
// 名单里那项残留原样带回网易收不收、清不清，真机没见过）。
// 照平台的假定，真机没核实，第一次真用后照真机的回答改：名单里已经不存在的残留被网易清掉（协议文档写着没核实）。
func (f *e2eNetEase) updateLocked(r *e2eReq, id string) (int, string) {
	d := f.items[id]
	if d == nil {
		return notFound404()
	}
	var b map[string]any
	if err := json.Unmarshal(r.Body, &b); err != nil {
		return http.StatusOK, `{"status":"params error","msg":"","errors":{"body":["bad json"]}}`
	}
	dlc, _ := b["dlc_info"].(map[string]any)
	if dlc == nil || dlc["dlc_type"] != "slave" {
		f.t.Errorf("假网易只认挂到主包的更新：%s", r.Body)
		return http.StatusOK, `{"status":"params error","msg":"","errors":{"dlc_info":["?"]}}`
	}
	master, _ := dlc["master"].(map[string]any)
	mid, _ := master["item_id"].(string)
	m := f.items[mid]
	if m == nil || m["status"] != "online" {
		return http.StatusOK, `{"status":"fail","msg":"关联主包未上架"}`
	}
	list, _ := dlc["slave_list"].([]any)
	kept := []any{}
	for _, x := range list {
		xm, _ := x.(map[string]any)
		sid, _ := xm["item_id"].(string)
		if _, exists := f.items[sid]; exists || sid == id {
			kept = append(kept, map[string]any{"item_id": sid, "item_name": xm["item_name"]})
		}
	}
	for k, v := range b {
		if k != "dlc_info" && k != "is_check_apply" {
			d[k] = v
		}
	}
	slave := func(x map[string]any) {
		x["dlc_info"] = map[string]any{"dlc_switch": true, "dlc_type": "slave", "master": map[string]any{"item_id": mid, "item_name": m["item_name"]},
			"slave_list": kept}
		x["online_dlc_id"] = mid
	}
	slave(d)
	md := m["dlc_info"].(map[string]any)
	md["slave_list"] = kept
	for _, x := range kept {
		sid := x.(map[string]any)["item_id"].(string)
		if s := f.items[sid]; s != nil && sid != id {
			slave(s)
		}
	}
	return neOK(map[string]any{"item_id": id})
}

// applyLocked 是提审 / 自测：is_check_apply 为假且 queueFirst 时回要排队确认（data.need_check_apply、queue_length，未核实：
// 两份参考实现里 mcdev_income 的理解，真机的设置里排队确认开着）；确认后（is_check_apply 为真）提审进审核中、apply_review_time
// 换成此刻，自测进 self_test、item_real_status 100。
// 照平台的假定，真机没核实，第一次真用后照真机的回答改：排队确认的回复形状与"确认后带 is_check_apply: true 再发就生效"（mcdev_income 的理解，真机设置里排队开着、
// 没真遇到过）；自测直接进 self_test、item_real_status 100（self_test_prepare 那一步没模拟）。
func (f *e2eNetEase) applyLocked(r *e2eReq, id string, selfTest bool) (int, string) {
	d := f.items[id]
	if d == nil {
		return notFound404()
	}
	var b struct {
		Check bool `json:"is_check_apply"`
	}
	_ = json.Unmarshal(r.Body, &b)
	if f.queueFirst && !b.Check {
		return neOK(map[string]any{"need_check_apply": true, "queue_length": 41})
	}
	if selfTest {
		d["status"], d["item_real_status"] = "self_test", 100
		return neOK(map[string]any{})
	}
	d["status"] = "reviewing"
	d["apply_review_time"] = utc(f.now())
	return neOK(map[string]any{})
}

// ───── 测试里改网易那边的状态、看收到的请求 ─────

func (f *e2eNetEase) with(fn func(f *e2eNetEase)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn(f)
}

// put 放一件作品（详情）；listed 为假时它不在作品列表里。
func (f *e2eNetEase) put(d map[string]any, listed bool) {
	f.with(func(f *e2eNetEase) {
		id := d["item_id"].(string)
		f.items[id] = d
		f.order = append(f.order, id)
		f.hidden[id] = !listed
	})
}

func (f *e2eNetEase) item(id string) map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	d := f.items[id]
	if d == nil {
		return nil
	}
	raw, _ := json.Marshal(d)
	var out map[string]any
	_ = json.Unmarshal(raw, &out)
	return out
}

func (f *e2eNetEase) set(id string, kv ...any) {
	f.with(func(f *e2eNetEase) {
		d := f.items[id]
		for i := 0; i+1 < len(kv); i += 2 {
			d[kv[i].(string)] = kv[i+1]
		}
	})
}

func (f *e2eNetEase) setFeedback(id string, fb e2eFeedback) {
	f.with(func(f *e2eNetEase) { f.feedback[id] = fb })
}

func (f *e2eNetEase) hook(key string, h func(r *e2eReq, id string) (int, string, bool)) {
	f.with(func(f *e2eNetEase) { f.hooks[key] = h })
}

func (f *e2eNetEase) abort(key string) { f.with(func(f *e2eNetEase) { f.abortNext[key] = true }) }

// mark 返回此刻收到了几个请求（之后用 since 取这之后的）。
func (f *e2eNetEase) mark() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.reqs)
}

func (f *e2eNetEase) since(mark int) []e2eReq {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]e2eReq(nil), f.reqs[mark:]...)
}

// writes 是 mark 之后的写请求（不是 GET 的、发往开发者平台的）。
func (f *e2eNetEase) writes(mark int) []e2eReq {
	var out []e2eReq
	for _, r := range f.since(mark) {
		if !r.File && r.Method != http.MethodGet {
			out = append(out, r)
		}
	}
	return out
}

// paths 是一串请求的"方法 路径"（作品编号换成 {id}）。
func paths(reqs []e2eReq) []string {
	out := make([]string, 0, len(reqs))
	for _, r := range reqs {
		if r.File {
			out = append(out, "FILE "+r.Host)
			continue
		}
		k, _ := r.key()
		out = append(out, k)
	}
	return out
}

func keysOf(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// ───── 假网易里的固定数据（照真机的形状，删减过） ─────

// e2eConsts 是表单配置（items/mc_consts/ 的 data）：手机版图位 3、5、6 必填（真机 required 1），7 不必填；资料表单要的几样。
const e2eConsts = `{"item_tag_limit":3,
"channel":{"pe":[{"id":3,"title":"迭代ICON","width":992,"height":558,"version":1,"required":1},
{"id":5,"title":"组件ICON","width":1000,"height":1000,"version":1,"required":1},
{"id":6,"title":"pos机","width":900,"height":580,"version":1,"required":1},
{"id":7,"title":"封面图","width":200,"height":200,"version":1,"required":0,"vip_only":true},
{"id":1001,"title":"轮播图1","width":992,"height":558,"version":1}],
"comp":[{"id":7,"title":"好友动态","width":160,"height":90,"version":1}]},
"sub_type":{"pe":{"2":[{"id":6,"title":"玩法拓展"},{"id":7,"title":"原创道具"}]},"pc":{"3":[{"id":15,"title":"工具类"}]}},
"mod_second_type":{"2":[{"id":202,"title":"物品道具"},{"id":204,"title":"建筑方块"}]},
"label_type":{"1":[{"id":106,"title":"建造"},{"id":107,"title":"科技"}],"2":[{"id":209,"title":"原生"}]},
"mod_version":["2.7","3.10"],
"tag":{"comp":[{"id":88,"title":"休闲"}]},
"fp_type":{"pe":["zip_package","png"],"comp":["zip_package","png"]},
"price_type":[{"id":"diamond","min":10,"step":10,"title":"钻石"},{"id":"free","max":0,"min":0,"step":10,"title":"免费"}]}`

// e2ePriceSetting 是定价设置（setting/common/?name=item_price_setting 的 data）：真机的 11 档（下标就是 price_rank、不按价格排）。
const e2ePriceSetting = `{"name":"item_price_setting","setting":{"new_price_rank_switch":"1","price_rank_change_cd_count":"3","price_rank_change_cd_day":"30",
"adjust_price_tip":"<p> 钻石组件：快速修改价格功能只能修改上架临近价格档位，并免除审核，修改调整后24小时后才可以再次修改 </p>",
"item_price_rank":"[{\"price\": 300, \"can_use_discount\": 0, \"min_discount\": 100, \"min_diamond\": 300, \"contribution_class\": -1}, {\"price\": 600, \"can_use_discount\": 1, \"min_discount\": 60, \"min_diamond\": 360, \"contribution_class\": -1}, {\"price\": 1000, \"can_use_discount\": 1, \"min_discount\": 60, \"min_diamond\": 600, \"contribution_class\": -1}, {\"price\": 2000, \"can_use_discount\": 1, \"min_discount\": 60, \"min_diamond\": 1200, \"contribution_class\": -1}, {\"price\": 5000, \"can_use_discount\": 1, \"min_discount\": 60, \"min_diamond\": 3000, \"contribution_class\": -1}, {\"price\": 10000, \"can_use_discount\": 1, \"min_discount\": 60, \"min_diamond\": 6000, \"contribution_class\": -1}, {\"price\": 20000, \"can_use_discount\": 1, \"min_discount\": 60, \"min_diamond\": 12000, \"contribution_class\": -1}, {\"price\": 1300, \"can_use_discount\": 1, \"min_discount\": 60, \"min_diamond\": 780, \"contribution_class\": -1}, {\"price\": 1600, \"can_use_discount\": 1, \"min_discount\": 60, \"min_diamond\": 960, \"contribution_class\": -1}, {\"price\": 3000, \"can_use_discount\": 1, \"min_discount\": 60, \"min_diamond\": 1800, \"contribution_class\": -1}, {\"price\": 4000, \"can_use_discount\": 1, \"min_discount\": 60, \"min_diamond\": 2400, \"contribution_class\": -1}]"}}`

// onlineWork 是一件在架的手机版 add-ons 的详情（真机在架作品上的平常值：活动键都是"没有活动"的样子、没开渠道价）。
func onlineWork(id, name string, price, rank int64, at time.Time) map[string]any {
	priceType := "diamond"
	if price == 0 {
		priceType, rank = "free", -4
	}
	return map[string]any{"item_id": id, "item_name": name, "status": "online", "item_real_status": 1, "pri_type": 2, "sub_type": 6,
		"mod_second_type": 202, "price_type": priceType, "price": price, "price_rank": rank, "discount": []any{},
		"discount_activity_status": "init", "is_in_promotion_application": false, "is_joint_activity": false, "activity_only": false,
		"pe_activity_coupon": []any{}, "joint_activity_name": "", "joint_activity_tag": []any{}, "item_version": "1.0",
		"create_time": utc(at.Add(-400 * 24 * time.Hour)), "online_time": utc(at.Add(-300 * 24 * time.Hour)),
		"first_online_time": utc(at.Add(-300 * 24 * time.Hour)), "apply_review_time": utc(at.Add(-301 * 24 * time.Hour)),
		"dlc_info": map[string]any{"dlc_switch": false, "dlc_type": "off", "master": nil, "slave_list": nil}, "online_dlc_id": nil,
		"prerequisite_items": []any{}, "sync_pc_flag": false, "is_sync": false, "info": "<p>介绍</p>"}
}
