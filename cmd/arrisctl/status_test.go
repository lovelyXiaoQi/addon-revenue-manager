package main

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"arris/internal/client"
)

// afterApprovalDetails 是假平台上审批之后各状态的提交详情（send 的形状同 internal/submissions 的 SendView，只放展示用得到的）。
var afterApprovalDetails = map[string]string{
	"21": `{"id":21,"kind":"new","state":"approved","title":"齿轮工坊","revision":5,"files":[],"blockers":[],"can":{"cancel":true},"send":null}`,
	"22": `{"id":22,"kind":"new","state":"sending","title":"齿轮工坊","revision":6,"files":[],"blockers":[],"can":{},
		"send":{"phase":"uploading","files_total":11,"files_done":4,"current":{"file_id":3,"name":"宣传图1.png","size":286069,"sent":120000},"result":""}}`,
	"23": `{"id":23,"kind":"new","state":"sending","title":"齿轮工坊","revision":6,"files":[],"blockers":[],"can":{},
		"send":{"phase":"awaiting_commit","files_total":11,"files_done":11,"receipts_valid_until":1796850000}}`,
	"24": `{"id":24,"kind":"new","state":"sent","title":"齿轮工坊","revision":8,"files":[],"blockers":[],"can":{},
		"send":{"phase":"","files_total":11,"files_done":11,"result":"ok","item_id":"4692000000000003860","item_status":"init","finished_at":1796843820,"dlc_not_sent":true}}`,
	"25": `{"id":25,"kind":"new","state":"failed","title":"齿轮工坊","revision":7,"files":[],"blockers":[],"can":{"withdraw":true},
		"send":{"files_total":11,"files_done":11,"result":"rejected","error_code":"netease_rejected","reason":"网易拒绝了，什么都没建","netease_status":"params error","netease_errors":{"corp_proof_image":["URL格式错误"]}}}`,
	"26": `{"id":26,"kind":"new","state":"unknown","title":"齿轮工坊","revision":7,"files":[],"blockers":[],"can":{},
		"send":{"files_total":11,"files_done":11,"result":"unknown","error_code":"write_unknown","reason":"写作品的请求超时，不知道网易生效没有"}}`,
	"27": `{"id":27,"kind":"new","state":"confirm_queue","title":"齿轮工坊","revision":7,"files":[],"blockers":[],"can":{},
		"send":{"result":"queued","error_code":"need_check_apply","reason":"网易要求排队确认","queue_length":12}}`,
	"28": `{"id":28,"kind":"new","state":"cancelled","title":"齿轮工坊","revision":9,"files":[],"blockers":[],"can":{},
		"send":{"result":"unknown","abandoned":true,"abandoned_at":1796843000}}`,
	"31": `{"id":31,"kind":"update","state":"cancelled","title":"核心前置库","revision":9,"files":[],"blockers":[],"can":{},
		"send":{"result":"unknown","abandoned":true}}`,
	"32": `{"id":32,"kind":"new","state":"unknown","title":"齿轮工坊","revision":7,"files":[],"blockers":[],"can":{},
		"send":{"result":"unknown","error_code":"uncertain_create_found","reason":""}}`,
	"29": `{"id":29,"kind":"new","state":"draft","title":"齿轮工坊","revision":2,"files":[],"blockers":["tags"],"can":{"edit":true},
		"blocker_details":{"tags":"模组标签最多 3 个"},
		"form":{"item_name":"齿轮工坊","tags":[{"name":"a"},{"name":"b"},{"name":"c"},{"name":"d"},{"name":"e"}]},
		"options":{"status":"ready","supported":true,"tag_limit":3}}`,
}

func afterApprovalPlatform(t *testing.T) *httptest.Server {
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+secret {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		id := strings.TrimPrefix(r.URL.Path, "/api/submissions/")
		switch {
		case r.URL.Path == "/api/submissions" && r.Method == http.MethodGet:
			_, _ = w.Write([]byte(`{"items":[` + afterApprovalDetails["24"] + `,` + afterApprovalDetails["22"] + `,` + afterApprovalDetails["28"] + `],"next_before_id":null}`))
		case r.Method == http.MethodPatch && id == "29":
			body, _ := io.ReadAll(r.Body)
			if !strings.Contains(string(body), `"tags"`) {
				t.Errorf("改资料的正文：%s", body)
			}
			_, _ = w.Write([]byte(afterApprovalDetails["29"]))
		case afterApprovalDetails[id] != "":
			_, _ = w.Write([]byte(afterApprovalDetails[id]))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"code":"not_found","detail":"没有"}`))
		}
	}))
	t.Cleanup(ts.Close)
	return ts
}

// status 认得审批之后的各状态：状态的人话（发送中带阶段、已撤销里分出发送结果不明后放弃）、发往网易的几行（作品编号只留后
// 4 位、网易指出的字段、主包未挂、待确认时回执的有效时刻）、下一步是谁的事；--json 原样带出 send；list 写人话；set 的模组标签
// 超过上限在本地提示（写到标准错误，--json 照旧只有提交）。
func TestStatusAfterApproval(t *testing.T) {
	ts := afterApprovalPlatform(t)
	var out, errb bytes.Buffer
	a := &app{stdout: &out, stderr: &errb, credDir: t.TempDir(), taskDir: t.TempDir(), httpc: ts.Client(), isTerminal: func() bool { return false },
		getenv: func(k string) string { return map[string]string{"ARRIS_URL": ts.URL, "ARRIS_TOKEN": secret}[k] }}
	run := func(args ...string) string {
		t.Helper()
		out.Reset()
		errb.Reset()
		if code := a.run(context.Background(), args); code != 0 {
			t.Fatalf("%v：%d %s", args, code, errb.String())
		}
		if os.Getenv("ARRISCTL_DUMP") != "" {
			t.Logf("$ arrisctl %s\n%s%s", strings.Join(args, " "), out.String(), errb.String())
		}
		return out.String()
	}
	for id, wants := range map[string][]string{
		"21": {"已批准（approved）", "下一步：等有『作品操作』权限的人在网页上发往网易"},
		"22": {"发送中：传文件中（sending）", "  阶段：传文件中", "  文件：传好 4/11（正在传 宣传图1.png，120000/286069 字节）", "下一步：平台正在发往网易，过一会儿再查"},
		"23": {"发送中：待确认（sending）", "  回执有效到：12-10 05:00（北京时间", "下一步：文件已传完，等发送的人在网页上确认写作品"},
		"24": {"已传到网易（sent）", "  结果：成功", "  网易作品：…3860（init）", "  主包未挂：由有权限的人在作品操作里挂", "下一步：等有权限的人在网页上先挂到主包、再提审"},
		"25": {"发送失败（failed）", "  结果：网易拒绝了", "  原因：网易拒绝了，什么都没建", "  网易的说法：params error", "  网易指出的字段：corp_proof_image",
			"下一步：由发送的人在网页上处理（看原因再发）；你也可以把它撤回到草稿修改"},
		"26": {"发送结果不明（unknown）", "  原因：结果不明：写作品的请求超时", "下一步：由发送的人在网页上核对网易、定结论"},
		"27": {"等确认排队（confirm_queue）", "  原因：网易要求排队确认\n", "  网易给的排队长度：12", "下一步：网易要求排队确认：生效与否不确定，由发送的人在网页上核对后定结论；核对清楚之前不要另建一份同样的提交"},
		"28": {"已撤销：发送结果不明后放弃（cancelled）", "  发送结果不明后放弃：平台不再往网易写；之前那次有没有在网易上建成不确定（由有权限的人在网易的网页上核对）",
			"下一步：已结束（发送结果不明后放弃：之前那次有没有在网易上建成不确定）；要重新做这件作品前，先让有权限的人确认网易上没有它"},
		"31": {"已撤销：发送结果不明后放弃（cancelled）", "  发送结果不明后放弃：平台不再往网易写；之前那次更新有没有在网易上生效不确定（由有权限的人在网易的网页上核对）",
			"下一步：已结束（发送结果不明后放弃：之前那次更新有没有在网易上生效不确定）；要再改这件作品前，先让有权限的人在网易的网页上看它现在的样子"},
		"32": {"  原因：认出了一件很可能是之前那次建成的作品：由发送的人在网页上核对后定结论"},
		"29": {"草稿（draft）", "模组标签（tags）：模组标签最多 3 个", "下一步：提交人把还差的补齐"}, // 平台的那句话优先
	} {
		got := run("status", id)
		for _, w := range wants {
			if !strings.Contains(got, w) {
				t.Errorf("status %s 里没有 %q：\n%s", id, w, got)
			}
		}
		if strings.Contains(got, "4692000000000003860") {
			t.Errorf("status %s 写出了完整的作品编号：\n%s", id, got)
		}
		if id != "29" && strings.Contains(got, "[") {
			t.Errorf("status %s：审批之后不该列要问的项：\n%s", id, got)
		}
	}
	if got := run("status", "24", "--json"); !strings.Contains(got, `"item_id": "4692000000000003860"`) || !strings.Contains(got, `"dlc_not_sent": true`) ||
		!strings.Contains(got, `"next_step": "等有权限的人在网页上先挂到主包、再提审"`) {
		t.Fatalf("--json 原样带出 send：\n%s", got)
	}
	got := run("list")
	if !strings.Contains(got, "已传到网易") || !strings.Contains(got, "发送中：传文件中") || !strings.Contains(got, "已撤销：发送结果不明后放弃") {
		t.Fatalf("list：\n%s", got)
	}
	// 状态里有中文也对齐：每行"new"前面占的终端列数一样（中文、全角冒号算 2 列）。
	col := -1
	for line := range strings.Lines(got) {
		before, _, ok := strings.Cut(line, " new ")
		if !ok {
			t.Fatalf("list 的行：%q", line)
		}
		if w := displayWidth(before); col < 0 {
			col = w
		} else if w != col {
			t.Fatalf("list 没对齐（%d 列、%d 列）：\n%s", col, w, got)
		}
	}
	if displayWidth("已传到网易") != 10 || displayWidth("发送中：传文件中") != 16 || displayWidth("ab…") != 3 || padRight("草稿", 6) != "草稿  " {
		t.Fatal("显示宽度")
	}
	got = run("set", "29", `tags=[{"name":"a"},{"name":"b"},{"name":"c"},{"name":"d"},{"name":"e"}]`, "--json")
	if !strings.Contains(errb.String(), "提示：模组标签有 5 个，最多 3 个") || strings.Contains(got, "提示") {
		t.Fatalf("set 的提示：stdout %s\nstderr %s", got, errb.String())
	}
}

// options 写出模组标签的上限（老的服务端没给时按 3）；装出来的技能说明有"提交审批之后"一节和几条不要做的。
func TestOptionsTagLimitAndSkillSection(t *testing.T) {
	var out bytes.Buffer
	printOptions(&out, &client.FormConfig{Options: &client.FormOptions{TagLimit: 3, Tags: []string{"生存", "科技"}}})
	if !strings.Contains(out.String(), "模组标签最多 3 个（多了网易只留其中几个）；默认标签表 生存、科技") {
		t.Fatal(out.String())
	}
	out.Reset()
	printOptions(&out, &client.FormConfig{Options: &client.FormOptions{}})
	if !strings.Contains(out.String(), "模组标签最多 3 个") {
		t.Fatal(out.String())
	}
	dir := t.TempDir()
	var errb bytes.Buffer
	a := &app{stdout: &out, stderr: &errb, getenv: func(string) string { return "" }}
	if code := a.run(context.Background(), []string{"skill", "install", "--dir", dir}); code != 0 {
		t.Fatal(errb.String())
	}
	skill, err := os.ReadFile(filepath.Join(dir, "arris-upload", "SKILL.md"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"## 提交审批之后", "`sent` 已传到网易", "`unknown` 发送结果不明", "next_step", "主包必须已上架",
		"同一个资源包不能建两件作品", "不向用户要手机验证码、动态验证码", "不建议绕过审批", "也不建议用户把令牌用于这些"} {
		if !strings.Contains(string(skill), want) {
			t.Errorf("技能说明里没有 %q", want)
		}
	}
	// 只有网易明确拒绝才说得上"什么都没建"：结果不明、等确认排队、放弃都不下"没生效 / 网易上没写"的结论（r17 K1）。
	for _, bad := range []string{"什么都没生效", "网易上没写", "生效没有不确定", "其实建成了"} {
		if strings.Contains(string(skill), bad) {
			t.Errorf("技能说明里还有 %q", bad)
		}
	}
	if !strings.Contains(string(skill), "只有网易明确拒绝") || !strings.Contains(string(skill), "先让有权限的人在网易的网页上确认没有它") {
		t.Error("技能说明里没写只有明确拒绝才说得上没建、放弃之后要先确认")
	}
}
