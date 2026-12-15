package api

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"arris/internal/iam"
	"arris/internal/netease"
	"arris/internal/promotions"
)

const singlePath = "/api/promotions/91/applications"
const reviewPath = singlePath + "/review?component_id=81&version=1&start_time=1797782400"
const promoImage = "https://x19.fp.ps.netease.com/file/demo-receipt"
const promoItem = "4600000000000000001"

// 单件申请的协议联调使用实际账号队列、上传、发出和回读逻辑。只允许访问本机 TLS 测试服务器。
type promotionNetwork struct {
	t                                      *testing.T
	h                                      *harness
	mode                                   string
	image                                  []byte // 应当上传的成图（库里那份）；为空时只看下面的检查
	format                                 string
	uploaded                               atomic.Pointer[[]byte] // 最后一次上传的文件
	tokens, uploads, applies, gates, reads atomic.Int32
	accepted, incomplete, recent, limited  atomic.Bool
	afterUpload                            func()
}

func newPromotionNetwork(t *testing.T, mode string) (*promotionNetwork, *testUser, *client) {
	t.Helper()
	h := promotionHarness(t)
	h.clock.Advance(time.Unix(1797091200, 0).Sub(h.clock.Now()))
	// 原文件带文字块（META-SECRET）和附加在后面的字节：传给网易的成图里都不能有。
	f := &promotionNetwork{t: t, h: h, mode: mode, image: append(brandPNG(t, 940, 450), "TRAILER-SECRET"...), format: "png"}
	server := httptest.NewTLSServer(f)
	t.Cleanup(server.Close)
	t.Cleanup(h.srv.Close)
	u, _ := url.Parse(server.URL)
	transport := server.Client().Transport
	m := h.accts.Manager
	m.Client = netease.NewClient()
	m.Client.HTTP = &http.Client{Transport: apiOnly{host: u.Host, rt: transport}}
	m.Client.APIBase = server.URL
	m.Client.FileHTTP = &http.Client{Transport: fileTransport{f: &e2eNetEase{host: u.Host}, rt: transport}}
	m.SetMinInterval(0)
	h.srv.deps.Accounts = m
	if _, err := m.ImportCookie(t.Context(), 91, "NTES_SESS=demo"); err != nil {
		t.Fatal(err)
	}
	author := h.loggedIn(h.makeUser("editor", userOpts{nodes: []string{"promotions.materials.all"}}))
	in := promotions.SaveInput{ItemID: promoItem, ImageAction: "replace", Draft: promotions.Draft{Mode: "rotate", Regular: true,
		ImageConfirmed: true, Feature: "特色 <活动>\n第二段", Activity: "常规周", Update: "常规更新", Extra: "附加 & 说明",
		Overrides: []promotions.WeekText{{Week: "2026-12-21", Activity: "限时活动", Update: "本周更新"}}}}
	var saved promotions.Material
	author.saveMaterial("/api/promotions/91/materials/81", in, "宣传.png", f.image).wantStatus(200).decode(&saved)
	// 上传给网易的是平台生成的成图，不是上传的原文件。
	if err := h.conn.QueryRow("SELECT data FROM promotion_images WHERE sha256=?", saved.Image.SHA256).Scan(&f.image); err != nil {
		t.Fatal(err)
	}
	user := h.makeUser("operator", userOpts{nodes: []string{"promotions.apply", "promotions.view"}, totp: true})
	return f, user, h.loggedIn(user)
}

func (f *promotionNetwork) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	const policy = `{"url":"https://fp.ps.netease.com/x19/file/new/"}`
	token := "Policy SECRET:" + base64.StdEncoding.EncodeToString([]byte(policy))
	if r.URL.Path == "/file/fp.ps.netease.com/x19/file/new/" {
		f.uploads.Add(1)
		if r.Method != "POST" || r.Header.Get("Cookie") != "" || r.Header.Get("Authorization") != "" {
			f.t.Error("上传主机收到了会话或错误方法")
		}
		if err := r.ParseMultipartForm(12 << 20); err != nil {
			f.t.Error(err)
			w.WriteHeader(400)
			return
		}
		defer r.MultipartForm.RemoveAll()
		file, head, err := r.FormFile("fpfile")
		if err != nil {
			f.t.Error(err)
			w.WriteHeader(400)
			return
		}
		defer file.Close()
		b, err := io.ReadAll(file)
		if err != nil || (f.image != nil && !bytes.Equal(b, f.image)) || head.Header.Get("Content-Type") != "image/"+f.format || r.FormValue("Authorization") != token {
			f.t.Error("图文版本或凭证不对")
		}
		for _, private := range []string{"META-SECRET", "TRAILER-SECRET", "GPS-SECRET"} {
			if bytes.Contains(b, []byte(private)) {
				f.t.Error("上传给网易的图里带着原文件的元数据或附加数据：" + private)
			}
		}
		f.uploaded.Store(&b)
		if f.afterUpload != nil {
			f.afterUpload()
		}
		if f.mode == "manual" {
			f.accepted.Store(true)
		}
		if f.mode == "upload-denied" {
			http.Error(w, "PRIVATE-SIGNATURE", http.StatusForbidden)
			return
		}
		w.Header().Set("X-Ntes-Signature", "PRIVATE-SIGNATURE")
		width := 940
		if f.mode == "bad-size" || (f.mode == "bad-size-once" && f.uploads.Load() == 1) {
			width = 450
		}
		fmt.Fprintf(w, `{"url":"%s","mime":"image/png; charset=binary","picSize":[%d,450],"fsize":1893}`, promoImage, width)
		return
	}
	session, err := r.Cookie("NTES_SESS")
	if err != nil || session.Value != "demo" {
		f.t.Error("平台接口会话不对")
		w.WriteHeader(401)
		return
	}
	if r.URL.Path == "/promotion-banner/apply/" {
		f.apply(w, r)
		return
	}
	if r.Method != "GET" {
		f.t.Error("未预期的写请求")
		w.WriteHeader(405)
		return
	}
	var data string
	switch r.URL.Path {
	case "/users/me":
		data = `{"user_id":"a","agreement":{"promotion_banner":false}}`
	case "/promotion-banner/positions/":
		data = `{"positions":[{"id":"6"}]}`
	case "/promotion-banner/pe/can_apply/":
		data = fmt.Sprintf(`{"permit":{"1797782400":true},"recent_records":{"1797782400":%t}}`, f.recent.Load())
	case "/promotion-banner/setting/":
		f.gates.Add(1)
		data = fmt.Sprintf(`{"user":{"limit":{"pe_apply":%t}}}`, f.limited.Load())
	case "/setting/common/":
		if r.URL.Query().Get("name") != "promotion_banner_instruction" {
			f.t.Error("错误的推广配置")
		}
		data = `{"setting":{"apply_tip":"近期有{{position}}推广记录"}}`
	case "/promotion-banner/user-applications/":
		f.reads.Add(1)
		data = `{"count":0,"applications":[]}`
		if r.URL.Query().Get("platform") == "pe" && f.accepted.Load() {
			data = `{"count":1,"applications":[{"application_id":"receipt-01","item_id":"4600000000000000001","start_time":1797782400,"apply_time":1797091300,"position_id":"6","status":"reviewing"}]}`
			if f.mode == "partial-receipt" {
				data = strings.Replace(data, `"item_id":"4600000000000000001",`, "", 1)
			}
		}
		if r.URL.Query().Get("platform") == "pc" && f.incomplete.Load() {
			data = `{"count":1,"applications":[]}`
		}
	case "/items/categories/pe/":
		data = `{"count":1,"item":[{"item_id":"4600000000000000001","item_name":"测试小屋","reject_reason":""}]}`
	case "/filepicker/file_token":
		f.tokens.Add(1)
		if r.URL.Query().Get("file_type") != "image" || r.URL.Query().Get("secure") != "false" {
			f.t.Error("推广位只能取公开图片凭证")
		}
		data = fmt.Sprintf(`{"token":%q}`, token)
	default:
		f.t.Error("意外的网易路径", r.URL.Path)
		w.WriteHeader(404)
		return
	}
	fmt.Fprintf(w, `{"status":"ok","data":%s}`, data)
}

func (f *promotionNetwork) apply(w http.ResponseWriter, r *http.Request) {
	n := f.applies.Add(1)
	var v map[string]any
	err := json.NewDecoder(r.Body).Decode(&v)
	if err != nil || r.Method != "POST" || len(v) != 12 || v["position_id"] != "6" || v["item_category"] != "pe" || v["special_promotion"] != false ||
		v["start_time"] != float64(1797782400) || v["start_time_zone"] != float64(-8) || v["item_id"] != promoItem ||
		v["pe_channel"] != promoImage || v["is_check"] != (n == 2) || n > 2 ||
		v["activity"] != "<p>限时活动</p>" || v["feature"] != "<p>特色 &lt;活动&gt;</p><p>第二段</p>" ||
		v["update"] != "<p>本周更新</p>" || v["extra"] != "<p>附加 &amp; 说明</p>" {
		f.t.Error("提交编号、展示周、专属文案、宣传图或确认字段错误")
	}
	switch f.mode {
	case "repeat", "twice", "repeat-found":
		if n == 1 || f.mode == "twice" {
			if f.mode == "repeat-found" {
				f.accepted.Store(true)
			}
			io.WriteString(w, `{"status":"ok","data":{"repeat_application":true}}`)
			return
		}
	case "dropped":
		panic(http.ErrAbortHandler)
	case "lost-after-accept", "partial-receipt":
		f.accepted.Store(true)
		panic(http.ErrAbortHandler)
	case "rejected":
		io.WriteString(w, `{"status":"error","msg":"PRIVATE-SIGNATURE","data":{}}`)
		return
	case "expired":
		io.WriteString(w, `{"status":"no_login","data":{}}`)
		return
	case "incomplete":
		f.incomplete.Store(true)
	case "different-id":
		f.accepted.Store(true)
		io.WriteString(w, `{"status":"ok","data":{"application_id":"receipt-02"}}`)
		return
	}
	f.accepted.Store(true)
	io.WriteString(w, `{"status":"ok","data":{"repeat_application":false,"application_id":"receipt-01"}}`)
}

func applicationReview(t *testing.T, c *client, path string) promotions.Review {
	t.Helper()
	var review promotions.Review
	res := c.get(path).wantStatus(200)
	res.decode(&review)
	if review.Ticket == "" || review.ItemID != promoItem || review.Version != 1 || review.Start != 1797782400 ||
		review.Activity != "限时活动" || review.Update != "本周更新" || len(review.ImageSHA256) != 64 || !strings.Contains(res.header.Get("Cache-Control"), "no-store") {
		t.Fatal("核对单缺字段或文案、版本、缓存头错误")
	}
	return review
}

func approveReview(v promotions.Review) promotions.Approval {
	return promotions.Approval{Ticket: v.Ticket, Confirmed: true, Recent: v.RecentTip != "", Repeat: v.RepeatTip != ""}
}

// waitPromotion 等后台的申请任务跑完（Sender.Wait，不轮询、不看真实时间），再读一次进度：最新一笔要是 states 之一。
func waitPromotion(t *testing.T, c *client, states ...string) promotions.Operation {
	t.Helper()
	c.h.srv.promotionSender.Wait()
	var got []promotions.Operation
	resp := c.get(singlePath).wantStatus(200)
	resp.decode(&got)
	if len(got) == 0 || !slices.Contains(states, got[0].State) {
		t.Fatalf("预期 %v，实际 %+v", states, got)
	}
	for _, private := range []string{"PRIVATE-SIGNATURE", "SECRET", promoImage, "限时活动", "image_url", "fingerprint"} {
		if bytes.Contains(resp.body, []byte(private)) {
			t.Fatal("进度泄露了私有信息")
		}
	}
	return got[0]
}

func TestPromotionSingleApplyAndPermissions(t *testing.T) {
	f, u, c := newPromotionNetwork(t, "ok")
	h := f.h
	reader := h.loggedIn(h.makeUser("viewer", userOpts{nodes: []string{"promotions.view", "promotions.materials.all"}}))
	reader.get(reviewPath).wantError(403, "forbidden")
	reader.post(singlePath, map[string]any{}).wantError(403, "forbidden")
	secret, _ := h.issueToken(u, "工具", iam.ScopeUploadsWrite)
	h.bearer(secret).get(reviewPath).wantError(403, "token_not_allowed")
	h.bearer(secret).post(singlePath, map[string]any{}).wantError(403, "token_not_allowed")
	f.recent.Store(true)
	review := applicationReview(t, c, reviewPath)
	if review.RecentTip != "近期有手机版推广记录" || review.RepeatTip != "" || review.Used != 0 || review.Cap != 5 {
		t.Fatal("近期提示或配额不对")
	}
	a := approveReview(review)
	c.post(singlePath, a).wantError(403, "reauth_required")
	c.reauth(u)
	c.post("/api/promotions/92/applications", a).wantError(409, "promotion_review_changed")
	bad := a
	bad.Ticket = "bad"
	c.post(singlePath, bad).wantError(409, "promotion_review_changed")
	bad = a
	bad.Recent = false
	c.post(singlePath, bad).wantStatus(400)
	// 旧版记录的额度已用完，新回执核实后，页面仍要能立即查询新列表和新余量。
	c.get("/api/promotions/91").wantStatus(200)
	c.get("/api/promotions/91").wantStatus(200)
	c.get("/api/promotions/91").wantStatus(429)
	if f.tokens.Load() != 0 || f.uploads.Load() != 0 || f.applies.Load() != 0 {
		t.Fatal("核对或被拒的请求触发了上传")
	}
	var op promotions.Operation
	c.post(singlePath, a).wantStatus(200).decode(&op)
	done := waitPromotion(t, c, "done")
	if done.ID != op.ID || done.RemoteID != "receipt-01" || done.Attempt != 1 {
		t.Fatal(done)
	}
	var updated promotionView
	c.get("/api/promotions/91").wantStatus(200).decode(&updated)
	if len(updated.Applications) != 1 || updated.Weeks[0].Used != 1 || updated.Preview.Plans[0].Selected != 0 {
		t.Fatal("没有按受理后最新申请重算")
	}
	c.post(singlePath, a).wantStatus(200).decode(&op)
	if op.ID != done.ID || op.State != "done" || f.tokens.Load() != 1 || f.uploads.Load() != 1 || f.applies.Load() != 1 || f.gates.Load() != 3 {
		t.Fatal(op)
	}
	if h.count(`SELECT COUNT(*) FROM promotion_applications WHERE image_url<>''`) != 0 || h.count(`SELECT COUNT(*) FROM audit_log WHERE action LIKE 'promotions.%' AND (detail LIKE '%SECRET%' OR detail LIKE '%限时活动%' OR detail LIKE '%PRIVATE%' OR detail LIKE '%https://%')`) != 0 {
		t.Fatal("留存了凭证或原始回执")
	}
	c.get(reviewPath).wantError(409, "promotion_not_ready")
}
