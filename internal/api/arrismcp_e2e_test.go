package api

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"arris/internal/arrismcp"
	"arris/internal/formconfig"
	"arris/internal/localpack"
)

// arrisctl mcp 对着平台真正的处理链走一遍（两种协议时代各一遍）：scan_folder → create_draft → upload_files（大文件、慢平台：
// 调用照样几秒内返回）→ upload_status 到完成 → set_fields → check_submission → submit_for_approval；更新类到 base_unread、
// refresh_base。

func bigZip(t *testing.T, n int) []byte {
	t.Helper()
	var b bytes.Buffer
	zw := zip.NewWriter(&b)
	w, _ := zw.Create("manifest.json")
	_, _ = w.Write([]byte(`{"header": {"name": "包", "uuid": "u", "version": [1, 0, 0]}, "modules": [{"type": "data"}]}`))
	w, _ = zw.CreateHeader(&zip.FileHeader{Name: "data.bin", Method: zip.Store})
	buf := make([]byte, n)
	_, _ = rand.Read(buf)
	_, _ = w.Write(buf)
	_ = zw.Close()
	return b.Bytes()
}

func mcpCall(t *testing.T, cs *mcp.ClientSession, name string, args map[string]any) map[string]any {
	t.Helper()
	start := time.Now()
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("%s：%v", name, err)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("%s 用了 %v", name, d)
	}
	text := ""
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			text += tc.Text
		}
	}
	if res.IsError {
		t.Fatalf("%s 出错：%s", name, text)
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(text), &out); err != nil {
		t.Fatalf("%s：%s", name, text)
	}
	return out
}

func TestArrismcpEndToEnd(t *testing.T) {
	for _, version := range []string{"2026-07-28", "2025-11-25"} {
		e := newUploadsEnv(t)
		forms := formconfig.New(e.conn)
		e.subs.Slots, e.subs.Forms = forms, forms
		e.formConfigRow()
		secret, _ := e.issueToken(e.member, "命令行", "uploads.write")
		ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			r.Host = testHost
			if r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/api/uploads/") {
				time.Sleep(700 * time.Millisecond) // 慢平台
			}
			e.srv.ServeHTTP(w, r)
		}))
		dir := t.TempDir()
		writeTree(t, dir, map[string][]byte{"包.zip": bigZip(t, 5<<20), "宣传图/迭代ICON.png": pngData(t, 992, 558), "详情图/a.png": pngData(t, 20, 20),
			"简介.md": []byte("**齿轮** 工坊\n\n![](详情图/a.png)\n")})
		srv, svc, err := arrismcp.New(arrismcp.Config{Roots: []string{dir}, HTTP: ts.Client(), TaskDir: t.TempDir(), Version: "test",
			Creds: func() (localpack.Creds, error) { return localpack.Creds{URL: ts.URL, Token: secret}, nil }})
		if err != nil {
			t.Fatal(err)
		}
		st, ct := mcp.NewInMemoryTransports()
		ctx := context.Background()
		if _, err := srv.Connect(ctx, st, nil); err != nil {
			t.Fatal(err)
		}
		cs, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil).Connect(ctx, ct, &mcp.ClientSessionOptions{ProtocolVersion: version})
		if err != nil {
			t.Fatal(err)
		}
		scan := mcpCall(t, cs, "scan_folder", map[string]any{"dir": dir, "account_id": 1, "platform": "pe", "kind": "new"})
		if len(scan["files"].([]any)) != 4 || len(scan["questions"].([]any)) == 0 {
			t.Fatalf("scan：%v", scan)
		}
		draft := mcpConfirmed(t, cs, "create_draft", map[string]any{"account": "账号 1", "platform": "pe", "kind": "new"})
		sid := draft["id"].(float64)
		plan := mcpCall(t, cs, "upload_files", map[string]any{"submission_id": sid, "dir": dir, "confirmed_by_user": false})
		if plan["executed"] != false || len(plan["summary"].(map[string]any)["upload"].([]any)) != 3 {
			t.Fatalf("清单：%v", plan)
		}
		started := mcpCall(t, cs, "upload_files", map[string]any{"submission_id": sid, "dir": dir, "confirmed_by_user": true, "fingerprint": plan["fingerprint"]})
		task := started["task_id"].(string)
		state := ""
		for i := 0; i < 100 && state != localpack.TaskDone; i++ {
			state = mcpCall(t, cs, "upload_status", map[string]any{"task_id": task})["state"].(string)
			if i == 0 && state == localpack.TaskDone {
				t.Fatal("上传没在后台跑（第一次查就传完了）")
			}
			time.Sleep(300 * time.Millisecond)
		}
		if state != localpack.TaskDone {
			t.Fatalf("没传完：%s", state)
		}
		again := mcpCall(t, cs, "upload_files", map[string]any{"submission_id": sid, "dir": dir, "confirmed_by_user": false})
		if len(again["summary"].(map[string]any)["already_in_submission"].([]any)) != 3 {
			t.Fatalf("重复传：%v", again)
		}
		set := mcpCall(t, cs, "set_fields", map[string]any{"submission_id": sid, "dir": dir, "fields": map[string]any{"item_name": "齿轮工坊",
			"info": "@简介.md", "sub_type": "6", "mod_second_type": "202", "mod_version": "2.7", "label_type_list": "[106,209]", "price": "free"}})
		if len(set["blockers"].([]any)) != 0 {
			t.Fatalf("set：%v", set)
		}
		chk := mcpCall(t, cs, "check_submission", map[string]any{"submission_id": sid})
		if len(chk["submission"].(map[string]any)["blockers"].([]any)) != 0 {
			t.Fatalf("check：%v", chk)
		}
		sub := mcpConfirmed(t, cs, "submit_for_approval", map[string]any{"submission_id": sid})
		if sub["state"] != "pending" {
			t.Fatalf("submit：%v", sub)
		}
		upd := mcpConfirmed(t, cs, "create_draft", map[string]any{"account": "账号 1", "platform": "pe", "kind": "update", "listing": "4600000000000000001"})
		chk = mcpCall(t, cs, "check_submission", map[string]any{"submission_id": upd["id"]})
		details := chk["submission"].(map[string]any)["blocker_details"].(map[string]any)
		if !strings.Contains(details["base_unread"].(string), "网易上的现状") {
			t.Fatalf("base_unread：%v", chk)
		}
		e.clock.Advance(31 * time.Second)
		if r := mcpCall(t, cs, "refresh_base", map[string]any{"submission_id": upd["id"]}); r["id"] != upd["id"] {
			t.Fatalf("refresh：%v", r)
		}
		_ = cs.Close()
		svc.Stop()
		ts.Close()
	}
}

// mcpConfirmed 先用 confirmed_by_user=false 拿摘要（带 fingerprint 或 revision），再带回来、confirmed_by_user=true 执行。
func mcpConfirmed(t *testing.T, cs *mcp.ClientSession, name string, args map[string]any) map[string]any {
	t.Helper()
	ask := map[string]any{"confirmed_by_user": false}
	for k, v := range args {
		ask[k] = v
	}
	summary := mcpCall(t, cs, name, ask)
	if summary["executed"] != false {
		t.Fatalf("%s 没确认就执行了：%v", name, summary)
	}
	ask["confirmed_by_user"] = true
	if fp, ok := summary["fingerprint"]; ok {
		ask["fingerprint"] = fp
	}
	if rev, ok := summary["revision"]; ok {
		ask["revision"] = rev
	}
	return mcpCall(t, cs, name, ask)
}
