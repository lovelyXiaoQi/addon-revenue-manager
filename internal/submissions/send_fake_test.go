package submissions

import (
	"bytes"
	"context"
	"crypto/md5"
	"crypto/sha1"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	_ "image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"arris/internal/catalog"
	"arris/internal/flow"
	"arris/internal/netease"
)

// 假的网易（发送测试用）：开发者平台接口和文件服务器在同一台测试服务器上（文件服务器的请求经 FileHTTP 改写过来，原来的主机在
// X-Orig-Host 里），照真机的形状、和真机一样严格：
//   - 文件服务器：登录 Cookie 出现在请求里就让测试失败；表单 Authorization 在前、fpfile 在后；回执正文是 Python json.dumps 的写法
//     （": "、", "），签名对正文原文算；
//   - 写作品：回执的签名对 body 原文核对（body 被重新排版就回"签名验证错误"）；更新带 dlc_info 且为 null 回 params error；
//     pri_effect_type 为空回"数据不能为空"；详情里带 <b> 回 bad tag；没带登录 Cookie 回 no_login；
//   - 写请求的次数记着（结果不明之后不许有第二个写请求）。

type fakeNE struct {
	t   *testing.T
	srv *httptest.Server

	mu       sync.Mutex
	nextFile int
	uploads  []fakeUpload
	// uploadFails：第 n 个上传请求（从 1 数）怎么失败："503"、"401"、"hang"。
	uploadFails map[int]string
	uploadN     int
	hang        chan struct{} // uploadFails 是 hang 时等它关掉（或请求被取消）
	hanging     int           // 收完整个表单、卡在 hang 上的请求数（测试等它，再模拟服务退出）
	tokens      int
	writes      []fakeWrite
	// writeFails：下一个写请求怎么回（用掉一个少一个）："timeout"、"drop"、"502"、"html"、"rejected"、"no_login"、
	// "need_check"、"applied502"（照常建成 / 改好，但回 502）。
	writeFails []string
	items      map[string]string // 作品编号 → 详情原文（JSON 对象，键有先后）
	order      []string
	nextItem   int
	reads      int
	// hidden：作品列表里暂时看不到的作品（列表延迟）；now 不为 nil 时新建的作品带 create_time；badMD5、badFSize 里的种类
	// （按传上来的 Content-Type：image、video、zip）回执里的 md5、fsize 和传上来的不一样（文件服务器重新处理过）；fileHosts
	// 里的种类回执地址用这台主机；fileURL 不为空时回执里的 url 都换成它。
	hidden     map[string]bool
	lossy      map[string]bool // 作品列表里不给、但算进 count（网易说有 N 件、只给 N−1 件：列表不完整）
	now        func() time.Time
	badMD5     map[string]bool
	badFSize   map[string]bool
	noMD5      map[string]bool // 这些种类的回执里没有 md5
	badPicSize bool            // 图片回执的 picSize 和图片的宽高对不上
	fileHosts  map[string]string
	fileURL    string
}

type fakeUpload struct {
	host, name, fileType string
	size                 int
	body, sign           string
	cookie               string
}

type fakeWrite struct {
	path string
	body []byte
}

func fakeSign(body string) string {
	sum := sha1.Sum([]byte("fake-netease-key:" + body))
	return base64.StdEncoding.EncodeToString(sum[:])[:28]
}

func newFakeNE(t *testing.T) (*fakeNE, *netease.Client) {
	t.Helper()
	f := &fakeNE{t: t, items: map[string]string{}, uploadFails: map[int]string{}, hang: make(chan struct{}), nextItem: 100}
	f.srv = httptest.NewTLSServer(http.HandlerFunc(f.serve))
	t.Cleanup(func() {
		select {
		case <-f.hang:
		default:
			close(f.hang)
		}
		f.srv.Close()
	})
	target, _ := url.Parse(f.srv.URL)
	rw := &http.Client{Transport: hostRewrite{base: f.srv.Client().Transport, target: target}, Timeout: 3 * time.Second}
	c := &netease.Client{HTTP: rw, FileHTTP: &http.Client{Transport: rw.Transport}, APIBase: f.srv.URL, URSBase: f.srv.URL}
	return f, c
}

// hostRewrite 把发往别的主机（文件服务器）的请求转到假服务器，原来的主机放进 X-Orig-Host。
type hostRewrite struct {
	base   http.RoundTripper
	target *url.URL
}

func (h hostRewrite) RoundTrip(req *http.Request) (*http.Response, error) {
	r := req.Clone(req.Context())
	if req.URL.Host != h.target.Host {
		r.Header.Set("X-Orig-Host", req.URL.Host)
	}
	r.URL.Scheme, r.URL.Host, r.Host = h.target.Scheme, h.target.Host, h.target.Host
	return h.base.RoundTrip(r)
}

func (f *fakeNE) serve(w http.ResponseWriter, r *http.Request) {
	if host := r.Header.Get("X-Orig-Host"); host != "" {
		f.serveFile(w, r, host)
		return
	}
	if !strings.Contains(r.Header.Get("Cookie"), "NTES_SESS=") {
		writeJSON(w, `{"status":"no_login","msg":"请先登录"}`)
		return
	}
	switch p := r.URL.Path; {
	case p == "/filepicker/file_token" && r.Method == http.MethodGet:
		f.mu.Lock()
		f.tokens++
		f.mu.Unlock()
		u := "https://fp.ps.netease.com/x19/file/new/"
		if r.URL.Query().Get("secure") == "true" {
			u = "https://pfp.ps.netease.com/x19s/file/new/"
		}
		policy := base64.StdEncoding.EncodeToString([]byte(`{"timestamp": 1765270000, "method": "POST", "url": "` + u + `", "uploadLimit": 4}`))
		writeJSON(w, `{"status":"ok","data":{"token":"Policy FAKESIGFAKESIGFAKESIGFAKE:`+policy+`"}}`)
	case p == "/items/categories/pe/" && r.Method == http.MethodGet:
		f.mu.Lock()
		var items []string
		count := 0
		for _, id := range f.order {
			if f.hidden[id] {
				continue
			}
			count++
			if f.lossy[id] {
				continue
			}
			var d struct {
				Name       string `json:"item_name"`
				Status     string `json:"status"`
				CreateTime string `json:"create_time"`
			}
			_ = json.Unmarshal([]byte(f.items[id]), &d)
			name, _ := json.Marshal(d.Name)
			items = append(items, fmt.Sprintf(`{"item_id":"%s","item_name":%s,"status":"%s","create_time":"%s"}`, id, name, d.Status, d.CreateTime))
		}
		f.mu.Unlock()
		writeJSON(w, fmt.Sprintf(`{"status":"ok","data":{"count":%d,"item":[%s]}}`, count, strings.Join(items, ",")))
	case p == "/items/categories/pe/upload" && r.Method == http.MethodPost:
		f.write(w, r, "")
	case strings.HasPrefix(p, "/items/categories/pe/") && strings.HasSuffix(p, "/update") && r.Method == http.MethodPost:
		f.write(w, r, strings.TrimSuffix(strings.TrimPrefix(p, "/items/categories/pe/"), "/update"))
	case strings.HasPrefix(p, "/items/categories/pe/") && r.Method == http.MethodGet:
		id := strings.TrimPrefix(p, "/items/categories/pe/")
		f.mu.Lock()
		f.reads++
		d, ok := f.items[id]
		f.mu.Unlock()
		if !ok {
			writeJSON(w, `{"status":"not_found","msg":"作品不存在"}`)
			return
		}
		writeJSON(w, `{"status":"ok","data":`+d+`}`)
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func writeJSON(w http.ResponseWriter, body string) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = io.WriteString(w, body)
}

func (f *fakeNE) serveFile(w http.ResponseWriter, r *http.Request, host string) {
	if r.Header.Get("Cookie") != "" {
		f.t.Errorf("登录 Cookie 出现在文件服务器（%s）的请求里", host)
	}
	f.mu.Lock()
	f.uploadN++
	n := f.uploadN
	fail := f.uploadFails[n]
	f.mu.Unlock()
	mr, err := r.MultipartReader()
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	var names []string
	var auth string
	var data []byte
	var fileName, ctype string
	for p, err := mr.NextPart(); err == nil; p, err = mr.NextPart() {
		names = append(names, p.FormName())
		b, _ := io.ReadAll(p)
		switch p.FormName() {
		case "Authorization":
			auth = string(b)
		case "fpfile":
			data, fileName, ctype = b, p.FileName(), p.Header.Get("Content-Type")
		}
	}
	if strings.Join(names, ",") != "Authorization,fpfile" || !strings.HasPrefix(auth, "Policy ") || r.Header.Get("Accept") != "application/json" {
		f.t.Errorf("上传的表单不对：%v %q", names, r.Header.Get("Accept"))
	}
	switch fail {
	case "503":
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	case "401":
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, "Require Token")
		return
	case "hang":
		f.mu.Lock()
		f.hanging++
		f.mu.Unlock()
		select {
		case <-f.hang:
		case <-r.Context().Done():
		}
		return
	}
	f.mu.Lock()
	f.nextFile++
	id := f.nextFile
	f.mu.Unlock()
	fileHost := "x19.fp.ps.netease.com"
	if host == "pfp.ps.netease.com" {
		fileHost = "pfp.ps.netease.com"
	}
	sum, size := fmt.Sprintf("%x", md5.Sum(data)), len(data)
	kind := "zip"
	switch {
	case strings.HasPrefix(ctype, "image/"):
		kind = "image"
	case strings.HasPrefix(ctype, "video/"):
		kind = "video"
	}
	f.mu.Lock()
	if f.badMD5[kind] {
		sum = strings.Repeat("0", 32)
	}
	if f.badFSize[kind] {
		size += 17
	}
	if h := f.fileHosts[kind]; h != "" {
		fileHost = h
	}
	fileURL := fmt.Sprintf("https://%s/file/%d", fileHost, id)
	if f.fileURL != "" {
		fileURL = f.fileURL
	}
	f.mu.Unlock()
	body := fmt.Sprintf(`{"url": "%s", "mime": "%s", "fsize": %d, "md5": "%s"}`, fileURL, ctype, size, sum)
	f.mu.Lock()
	noMD5, badPic := f.noMD5[kind], f.badPicSize
	f.mu.Unlock()
	if noMD5 {
		body = fmt.Sprintf(`{"url": "%s", "mime": "%s", "fsize": %d}`, fileURL, ctype, size)
	}
	if strings.HasPrefix(ctype, "image/") {
		// 回执里的 picSize 是图片的宽高（真机：图片被重新编码，尺寸不变）；badPicSize 时给错的。
		w, h := 1, 1
		if cfg, _, err := image.DecodeConfig(bytes.NewReader(data)); err == nil {
			w, h = cfg.Width, cfg.Height
		}
		if badPic {
			w++
		}
		body = strings.TrimSuffix(body, "}") + fmt.Sprintf(`, "picSize": [%d, %d]}`, w, h)
	}
	sign := fakeSign(body)
	f.mu.Lock()
	f.uploads = append(f.uploads, fakeUpload{host: host, name: fileName, size: len(data), body: body, sign: sign, cookie: r.Header.Get("Cookie")})
	f.mu.Unlock()
	w.Header().Set("X-Ntes-Signature", sign)
	w.Header().Set("Content-Type", "text/json; charset=utf-8")
	_, _ = io.WriteString(w, body)
}

// checkReceipts 找出正文里的回执对象（有 body、file_type、sign 三个键的），按原文核签名：被重新排版过就不对。
func checkReceipts(v any, path string, errs map[string]any) {
	switch x := v.(type) {
	case map[string]any:
		if b, ok := x["body"].(string); ok {
			if s, ok := x["sign"].(string); ok && x["file_type"] != nil {
				if fakeSign(b) != s {
					errs[path] = []string{"签名验证错误"}
				}
				return
			}
		}
		for k, e := range x {
			checkReceipts(e, strings.TrimPrefix(path+"."+k, "."), errs)
		}
	case []any:
		for i, e := range x {
			checkReceipts(e, path+"."+strconv.Itoa(i), errs)
		}
	}
}

// receiptURL 是回执对象里 body 的 url（读回来时文件字段是地址字符串）。
func receiptURL(v any) any {
	m, ok := v.(map[string]any)
	if !ok {
		return v
	}
	b, ok := m["body"].(string)
	if !ok {
		return v
	}
	var d struct {
		URL string `json:"url"`
	}
	_ = json.Unmarshal([]byte(b), &d)
	return d.URL
}

func (f *fakeNE) write(w http.ResponseWriter, r *http.Request, itemID string) {
	body, _ := io.ReadAll(r.Body)
	f.mu.Lock()
	f.writes = append(f.writes, fakeWrite{path: r.URL.Path, body: body})
	var fail string
	if len(f.writeFails) > 0 {
		fail, f.writeFails = f.writeFails[0], f.writeFails[1:]
	}
	f.mu.Unlock()
	switch fail {
	case "timeout":
		<-r.Context().Done()
		return
	case "drop":
		panic(http.ErrAbortHandler)
	case "502":
		w.WriteHeader(http.StatusBadGateway)
		return
	case "html":
		_, _ = io.WriteString(w, "<html>服务器开小差了</html>")
		return
	case "rejected":
		writeJSON(w, `{"status":"params error","msg":"","errors":{"res":{"0":{"res_url":["文件不存在"]}}}}`)
		return
	case "no_login":
		writeJSON(w, `{"status":"no_login","msg":"请先登录"}`)
		return
	case "need_check":
		var m map[string]any
		_ = json.Unmarshal(body, &m)
		if m["is_check_apply"] != true {
			writeJSON(w, `{"status":"ok","msg":"","data":{"need_check_apply":true,"queue_length":42}}`)
			return
		}
	}
	var m map[string]any
	if err := json.Unmarshal(body, &m); err != nil {
		writeJSON(w, `{"status":"params error","msg":"bad json"}`)
		return
	}
	errs := map[string]any{}
	checkReceipts(m, "", errs)
	// 授权证明只收地址字符串（真机 2026-12-10：发回执对象被拒「URL格式错误」）。
	if p, ok := m["corp_proof_image"]; ok {
		if u, isStr := p.(string); !isStr || !strings.HasPrefix(u, "https://") {
			errs["corp_proof_image"] = []string{"URL格式错误"}
		}
	}
	if info, _ := m["info"].(string); strings.Contains(info, "<b>") || strings.Contains(info, "<b ") {
		errs["info"] = []string{"提交内容中含有非法字符: bad tag: b"}
	}
	if itemID != "" {
		if d, ok := m["dlc_info"].(map[string]any); ok && (d["master"] == nil || d["slave_list"] == nil) {
			errs["dlc_info"] = map[string]any{"master": []string{"Field may not be null."}, "slave_list": []string{"Field may not be null."}}
		}
		for _, k := range []string{"pri_effect_type", "sub_effect_type"} {
			if v, ok := m[k]; ok && (v == nil || v == "") {
				errs[k] = []string{"数据不能为空"}
			}
		}
	}
	if len(errs) > 0 {
		text, _ := json.Marshal(errs)
		writeJSON(w, `{"status":"params error","msg":"","errors":`+string(text)+`}`)
		return
	}
	f.mu.Lock()
	if itemID == "" {
		f.nextItem++
		itemID = fmt.Sprintf("46990000000000%05d", f.nextItem)
		f.order = append(f.order, itemID)
		var before map[string]any
		if f.now != nil {
			before = map[string]any{"create_time": f.now().UTC().Format("2006-01-02T15:04:05.000000+00:00")}
		}
		f.items[itemID] = readBack(m, itemID, "0.1", before)
	} else {
		old := f.items[itemID]
		var before map[string]any
		_ = json.Unmarshal([]byte(old), &before)
		v, _ := strconv.ParseFloat(fmt.Sprint(before["item_version"]), 64)
		f.items[itemID] = readBack(m, itemID, strconv.FormatFloat(v+0.1, 'f', 1, 64), before)
	}
	f.mu.Unlock()
	if fail == "applied502" {
		w.WriteHeader(http.StatusBadGateway)
		return
	}
	writeJSON(w, `{"status":"ok","msg":"","data":{"item_id":"`+itemID+`"}}`)
}

// readBack 是写进去之后读回来的详情：文件字段换成地址（res_url 是占位串、带 res_id），只读的键补上。
func readBack(m map[string]any, itemID, version string, before map[string]any) string {
	d := map[string]any{}
	for k, v := range before {
		d[k] = v
	}
	for k, v := range m {
		d[k] = v
	}
	delete(d, "is_check_apply")
	if ch, ok := d["channel"].([]any); ok {
		for _, e := range ch {
			if m, ok := e.(map[string]any); ok {
				m["channel_url"] = receiptURL(m["channel_url"])
				m["version"] = fmt.Sprint(m["version"])
			}
		}
	}
	if res, ok := d["res"].([]any); ok {
		for i, e := range res {
			if m, ok := e.(map[string]any); ok {
				if _, isReceipt := m["res_url"].(map[string]any); isReceipt {
					m["res_id"] = float64(i + 10)
				}
				m["res_url"] = "res_url"
			}
		}
	}
	if vs, ok := d["video_info_list"].([]any); ok {
		for _, e := range vs {
			if m, ok := e.(map[string]any); ok {
				m["url"], m["cover"] = receiptURL(m["url"]), receiptURL(m["cover"])
			}
		}
	}
	d["item_id"], d["item_version"], d["status"], d["item_real_status"] = itemID, version, "init", 99
	d["dlc_info"] = map[string]any{"dlc_switch": false, "dlc_type": "off", "master": nil, "slave_list": nil}
	d["pri_effect_type"], d["sub_effect_type"] = nil, nil
	text, _ := json.Marshal(d)
	return string(text)
}

func (f *fakeNE) putItem(id, detail string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !slices.Contains(f.order, id) {
		f.order = append(f.order, id)
	}
	f.items[id] = detail
}

func (f *fakeNE) item(id string) map[string]json.RawMessage {
	f.mu.Lock()
	defer f.mu.Unlock()
	var m map[string]json.RawMessage
	_ = json.Unmarshal([]byte(f.items[id]), &m)
	return m
}

func (f *fakeNE) writeCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.writes)
}

func (f *fakeNE) lastWrite() fakeWrite {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.writes[len(f.writes)-1]
}

func (f *fakeNE) uploaded() []fakeUpload {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]fakeUpload(nil), f.uploads...)
}

func (f *fakeNE) failWrites(kinds ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.writeFails = append(f.writeFails, kinds...)
}

// neSender 是用真的 netease.Client 接假网易的 Sender（也当 Bases 用）：同 accounts.Manager 的几个入口，只是没有账号的锁和限速。
type neSender struct {
	c      *netease.Client
	s      *netease.Session
	writes atomic.Int32
}

func newNESender(t *testing.T, c *netease.Client) *neSender {
	t.Helper()
	s, err := netease.SessionFromCookieHeader("NTES_SESS=fake-session")
	if err != nil {
		t.Fatal(err)
	}
	return &neSender{c: c, s: s}
}

func (n *neSender) GetFileToken(ctx context.Context, _ int64, fileType string, secure bool) (*netease.FileToken, error) {
	return n.c.GetFileToken(ctx, n.s, fileType, secure)
}

func (n *neSender) UploadFile(ctx context.Context, _ int64, tok *netease.FileToken, f netease.UploadFile) (*netease.UploadResult, error) {
	return n.c.UploadFile(ctx, tok, f), nil
}

func (n *neSender) WriteItem(ctx context.Context, _ int64, itemID string, body []byte) (*netease.WriteResult, error) {
	n.writes.Add(1)
	return n.c.WriteItem(ctx, n.s, itemID, body), nil
}

func (n *neSender) ListItems(ctx context.Context, _ int64, platform string) (flow.ItemList, error) {
	list, err := n.c.ListItems(ctx, n.s, netease.PlatformPE)
	if err != nil {
		return flow.ItemList{}, err
	}
	out := flow.ItemList{Items: make([]catalog.RemoteItem, len(list.Items)), Complete: list.Complete, Want: list.Want, Problem: list.Problem}
	for i, it := range list.Items {
		out.Items[i] = catalog.RemoteItem(it)
	}
	return out, nil
}

func (n *neSender) ReadItemDetail(ctx context.Context, _ int64, _, itemID string) (json.RawMessage, error) {
	return n.c.ItemDetail(ctx, n.s, netease.PlatformPE, itemID)
}

// canon 是一段 JSON 的规整写法（解开再写出：键按字典序），比较用。
func canon(t *testing.T, raw []byte) string {
	t.Helper()
	var v any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&v); err != nil {
		t.Fatalf("不是 JSON：%v %s", err, raw)
	}
	b, _ := json.Marshal(v)
	return string(b)
}
