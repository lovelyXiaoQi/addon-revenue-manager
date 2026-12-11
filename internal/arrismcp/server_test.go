package arrismcp

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"arris/internal/localpack"
)

const secret = "arris_pat_MCP-SECRET-0123456789abcdef"

// fakePlatform 是只认几个接口的假平台；submits 数提交审批发了几次。
type fakePlatform struct {
	submits  atomic.Int32
	listings int
}

func (f *fakePlatform) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "Bearer "+secret {
		w.WriteHeader(401)
		_, _ = w.Write([]byte(`{"code":"token","detail":"令牌认不出"}`))
		return
	}
	switch {
	case r.URL.Path == "/api/auth/token-info":
		_, _ = w.Write([]byte(`{"name":"笔记本","prefix":"arris_pa","effective_scopes":["uploads.read","uploads.write"],"username":"walter","display_name":"小明"}`))
	case r.URL.Path == "/api/submissions/options":
		var ls []string
		for i := 0; i < f.listings; i++ {
			ls = append(ls, fmt.Sprintf(`{"id":%d,"account_id":1,"platform":"pe","component_name":"作品%d的一个比较长的名字用来撑大回答","item_id":"46000000000%08d","status":"online"}`, i+1, i, i))
		}
		_, _ = w.Write([]byte(`{"accounts":[{"id":1,"label":"账号 1"}],"listings":[` + strings.Join(ls, ",") + `]}`))
	case r.URL.Path == "/api/submissions/7" && r.Method == http.MethodGet:
		_, _ = w.Write([]byte(`{"id":7,"kind":"new","state":"draft","account_label":"账号 1","platform":"pe","title":"齿轮工坊","revision":3,"files":[],"blockers":[]}`))
	case r.URL.Path == "/api/submissions/7/submit":
		f.submits.Add(1)
		_, _ = w.Write([]byte(`{"id":7,"kind":"new","state":"pending","title":"齿轮工坊","revision":4,"blockers":[]}`))
	case r.URL.Path == "/api/submissions" && r.Method == http.MethodPost, strings.HasPrefix(r.URL.Path, "/api/submissions/40"):
		_, _ = w.Write([]byte(idHeavySubmission))
	case r.URL.Path == "/api/submissions/24" && r.Method == http.MethodGet:
		_, _ = w.Write([]byte(sentSubmission))
	case r.URL.Path == "/api/submissions" && r.Method == http.MethodGet:
		_, _ = w.Write([]byte(`{"items":[` + sentSubmission + `,` + updateSubmission + `],"next_before_id":null}`))
	case r.URL.Path == "/api/submissions/29":
		_, _ = w.Write([]byte(`{"id":29,"kind":"new","state":"draft","title":"齿轮工坊","revision":2,"blockers":["tags"],"can":{"edit":true},
			"form":{"tags":[{"name":"a"},{"name":"b"},{"name":"c"},{"name":"d"}]},"options":{"status":"ready","supported":true,"tag_limit":3}}`))
	default:
		w.WriteHeader(404)
		_, _ = w.Write([]byte(`{"code":"not_found","detail":"没有"}`))
	}
}

type harness struct {
	t     *testing.T
	root  string
	fake  *fakePlatform
	creds func() (localpack.Creds, error)
	http  *http.Client
}

func newHarness(t *testing.T) *harness {
	f := &fakePlatform{listings: 3}
	ts := httptest.NewTLSServer(f)
	t.Cleanup(ts.Close)
	h := &harness{t: t, root: t.TempDir(), fake: f, http: ts.Client()}
	h.creds = func() (localpack.Creds, error) { return localpack.Creds{URL: ts.URL, Token: secret}, nil }
	return h
}

// connect 起服务、用 SDK 自带的客户端按 version 连上（2026-07-28 走 server/discover，2025-11-25 走 initialize 握手）。
func (h *harness) connect(version string, opts *mcp.ClientOptions) *mcp.ClientSession {
	h.t.Helper()
	srv, svc, err := New(Config{Roots: []string{h.root}, Creds: h.creds, HTTP: h.http, TaskDir: h.t.TempDir(), Version: "test"})
	if err != nil {
		h.t.Fatal(err)
	}
	h.t.Cleanup(svc.Stop)
	st, ct := mcp.NewInMemoryTransports()
	ctx := context.Background()
	if _, err := srv.Connect(ctx, st, nil); err != nil {
		h.t.Fatal(err)
	}
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, opts).Connect(ctx, ct, &mcp.ClientSessionOptions{ProtocolVersion: version})
	if err != nil {
		h.t.Fatal(err)
	}
	h.t.Cleanup(func() { _ = cs.Close() })
	return cs
}

func call(t *testing.T, cs *mcp.ClientSession, name string, args any) (*mcp.CallToolResult, string) {
	t.Helper()
	start := time.Now()
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("%s：%v", name, err)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("%s 用了 %v", name, d)
	}
	var text strings.Builder
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			text.WriteString(tc.Text)
		}
	}
	return res, text.String()
}

var versions = []string{"2026-07-28", "2025-11-25"}

// 两种协议时代都能连上、列出全部工具；注解、_meta、instructions 照设的给。
func TestToolsBothProtocolEras(t *testing.T) {
	for _, v := range versions {
		h := newHarness(t)
		cs := h.connect(v, nil)
		list, err := cs.ListTools(context.Background(), nil)
		if err != nil {
			t.Fatal(err)
		}
		tools := map[string]*mcp.Tool{}
		for _, tl := range list.Tools {
			tools[tl.Name] = tl
		}
		for _, name := range []string{"whoami", "list_targets", "form_options", "scan_folder", "create_draft", "set_fields", "upload_files",
			"upload_status", "cancel_upload", "check_submission", "refresh_base", "remove_file", "submit_for_approval", "withdraw",
			"cancel_submission", "list_submissions", "flow_daily", "flow_components"} {
			if tools[name] == nil {
				t.Fatalf("%s：没有工具 %s", v, name)
			}
		}
		if len(tools) != 18 || !tools["whoami"].Annotations.ReadOnlyHint || !tools["flow_daily"].Annotations.ReadOnlyHint ||
			!tools["flow_components"].Annotations.ReadOnlyHint || !*tools["cancel_submission"].Annotations.DestructiveHint ||
			tools["submit_for_approval"].Meta["anthropic/requiresUserInteraction"] != true {
			t.Fatalf("%s：注解或 _meta 不对", v)
		}
		schema, _ := json.Marshal(tools["create_draft"].InputSchema)
		if !strings.Contains(string(schema), "confirmed_by_user") || !strings.Contains(string(schema), "只有用户") {
			t.Fatalf("%s：%s", v, schema)
		}
		if ir := cs.InitializeResult(); ir == nil || !strings.Contains(ir.Instructions, "绝不做") {
			t.Fatalf("%s：instructions %+v", v, ir)
		}
		if _, text := call(t, cs, "whoami", map[string]any{}); !strings.Contains(text, "小明") || strings.Contains(text, "MCP-SECRET") {
			t.Fatalf("%s：%s", v, text)
		}
	}
}

// 没有凭据：工具回业务错误（isError），说明怎么办，不让用户发令牌；平台的回答太大时截断并写明总数。
func TestNoCredsAndAnswerSize(t *testing.T) {
	h := newHarness(t)
	ok := h.creds
	h.creds = func() (localpack.Creds, error) { return localpack.Creds{}, os.ErrNotExist }
	cs := h.connect(versions[0], nil)
	for _, name := range []string{"whoami", "list_targets", "list_submissions"} {
		res, text := call(t, cs, name, map[string]any{})
		if !res.IsError || !strings.Contains(text, "arrisctl login") || !strings.Contains(text, "不要把令牌发进对话") {
			t.Fatalf("%s：%v %s", name, res.IsError, text)
		}
	}
	h.creds, h.fake.listings = ok, 2000
	cs = h.connect(versions[0], nil)
	res, text := call(t, cs, "list_targets", map[string]any{})
	if res.IsError || len(text) > MaxAnswerBytes+2000 || !strings.Contains(text, `"listings_truncated":true`) || !strings.Contains(text, `"listings_total":2000`) {
		t.Fatalf("%v %d %s", res.IsError, len(text), text[:200])
	}
}

// 根目录：没给根拒绝启动；根外的、..、符号链接逃出去的一律拒。
func TestRootConfinement(t *testing.T) {
	if _, _, err := New(Config{}); err == nil || !strings.Contains(err.Error(), "--root") {
		t.Fatalf("%v", err)
	}
	h := newHarness(t)
	cs := h.connect(versions[1], nil)
	outside := t.TempDir()
	_ = os.MkdirAll(filepath.Join(h.root, "ok"), 0o700)
	bad := []string{outside, filepath.Join(h.root, "..", filepath.Base(outside)), filepath.Join(h.root, "ok", "..", "..")}
	link := filepath.Join(h.root, "link")
	if os.Symlink(outside, link) == nil {
		bad = append(bad, link)
	}
	if v := filepath.VolumeName(h.root); v != "" {
		other := "Z:\\"
		if strings.EqualFold(v, "Z:") {
			other = "Y:\\"
		}
		bad = append(bad, other)
	}
	for _, d := range bad {
		if res, text := call(t, cs, "scan_folder", map[string]any{"dir": d}); !res.IsError {
			t.Errorf("%s 没拒：%s", d, text)
		}
	}
	if res, text := call(t, cs, "scan_folder", map[string]any{"dir": filepath.Join(h.root, "ok")}); res.IsError {
		t.Fatalf("根里的被拒：%s", text)
	}
}

// 必须人点头：confirmed_by_user 为假时不执行、回摘要；为真且客户端支持 elicitation 时还要在界面上点确认（两种协议时代：新的走
// inputRequests，旧的由 SDK 转成 elicitation/create）；拒绝就不提交。
func TestConfirmationAndElicitation(t *testing.T) {
	for _, v := range versions {
		for _, accept := range []bool{false, true} {
			h := newHarness(t)
			asked := 0
			cs := h.connect(v, &mcp.ClientOptions{ElicitationHandler: func(_ context.Context, req *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
				asked++
				if !strings.Contains(req.Params.Message, "齿轮工坊") {
					t.Errorf("确认框：%s", req.Params.Message)
				}
				if !accept {
					return &mcp.ElicitResult{Action: "decline"}, nil
				}
				return &mcp.ElicitResult{Action: "accept", Content: map[string]any{"confirm": true}}, nil
			}})
			_, text := call(t, cs, "submit_for_approval", map[string]any{"submission_id": 7, "confirmed_by_user": false})
			if !strings.Contains(text, `"executed":false`) || h.fake.submits.Load() != 0 || asked != 0 {
				t.Fatalf("%s：没确认也提交了：%s", v, text)
			}
			_, text = call(t, cs, "submit_for_approval", map[string]any{"submission_id": 7, "confirmed_by_user": true, "revision": 3})
			want := int32(0)
			if accept {
				want = 1
			}
			if asked != 1 || h.fake.submits.Load() != want {
				t.Fatalf("%s accept=%v：问了 %d 次，提交 %d 次：%s", v, accept, asked, h.fake.submits.Load(), text)
			}
		}
		h := newHarness(t)
		cs := h.connect(v, nil) // 客户端不支持 elicitation：confirmed_by_user 为真就提交
		for name, args := range map[string]map[string]any{
			"create_draft":      {"account": "账号 1", "platform": "pe", "kind": "new", "confirmed_by_user": false},
			"cancel_submission": {"submission_id": 7, "confirmed_by_user": false},
			"upload_files":      {"submission_id": 7, "dir": h.root, "confirmed_by_user": false},
		} {
			if _, text := call(t, cs, name, args); !strings.Contains(text, `"executed":false`) {
				t.Fatalf("%s：%s", name, text)
			}
		}
		call(t, cs, "submit_for_approval", map[string]any{"submission_id": 7, "confirmed_by_user": true, "revision": 3})
		if h.fake.submits.Load() != 1 {
			t.Fatalf("%s：没有 elicitation 时没提交", v)
		}
	}
}
