package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"arris/internal/netease"
)

// 0.8.5 主包 / 副包的写探测：假网易认多件作品，记下每件挂在谁名下（名单按挂上的先后，网易自己维护——只是假的，测的是工具）。

const (
	dlcMain    = "4690000000000007885" // main（0.8.0 那一件）
	dlcMaster  = "4690000000000001111" // 测试主包
	dlcSlave2  = "4690000000000002222" // 第二件测试副包
	dlcForeign = "4690000000000009999" // 不是登记的测试作品（比如真主包）
)

type dlcItem struct {
	name   string
	master string // 挂在谁名下（空 = 不设）
	info   string
}

type fakeDLC struct {
	mu        sync.Mutex
	reqs      []wtRequest
	items     map[string]*dlcItem
	order     []string // 副包挂上的先后
	nextIDs   []string // 新建时给的编号
	reject    string   // 不为空时更新被拒（errors 里写它）
	listExtra string   // 测试主包的名单里另外塞一件（模拟名单里有不是测试作品的）
}

func (f *fakeDLC) slavesOf(m string) []string {
	var out []string
	for _, id := range f.order {
		if it := f.items[id]; it != nil && it.master == m {
			out = append(out, id)
		}
	}
	if f.listExtra != "" && m == dlcMaster {
		out = append(out, f.listExtra)
	}
	return out
}

func (f *fakeDLC) entries(ids []string) string {
	var parts []string
	for _, id := range ids {
		name := "外面的作品SECRET"
		if it := f.items[id]; it != nil {
			name = it.name
		}
		parts = append(parts, fmt.Sprintf(`{"item_id":%q,"item_name":%q}`, id, name))
	}
	return "[" + strings.Join(parts, ",") + "]"
}

func (f *fakeDLC) dlcJSON(id string) string {
	it := f.items[id]
	switch {
	case it.master != "":
		m := f.items[it.master]
		name := "主包SECRET"
		if m != nil {
			name = m.name
		}
		return fmt.Sprintf(`{"dlc_switch":true,"dlc_type":"slave","master":{"item_id":%q,"item_name":%q},"slave_list":%s}`, it.master, name,
			f.entries(f.slavesOf(it.master)))
	case len(f.slavesOf(id)) > 0:
		return `{"dlc_switch":true,"dlc_type":"master","master":null,"slave_list":` + f.entries(f.slavesOf(id)) + `}`
	}
	return `{"dlc_switch":false,"dlc_type":"off","master":null,"slave_list":null}`
}

func (f *fakeDLC) attach(id string, body []byte) {
	var b struct {
		DLC *struct {
			Type   string `json:"dlc_type"`
			Master *struct {
				ItemID string `json:"item_id"`
			} `json:"master"`
		} `json:"dlc_info"`
	}
	_ = json.Unmarshal(body, &b)
	if b.DLC == nil {
		return
	}
	it := f.items[id]
	if b.DLC.Type == "slave" && b.DLC.Master != nil {
		it.master = b.DLC.Master.ItemID
		if !slices.Contains(f.order, id) {
			f.order = append(f.order, id)
		}
		return
	}
	it.master = ""
	f.order = slices.DeleteFunc(f.order, func(s string) bool { return s == id })
}

func (f *fakeDLC) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	host := r.Header.Get("X-Orig-Host")
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reqs = append(f.reqs, wtRequest{method: r.Method, host: host, path: r.URL.Path, query: r.URL.RawQuery, header: r.Header.Clone(), body: body})
	say := func(s string) { w.Header().Set("Content-Type", "application/json"); _, _ = io.WriteString(w, s) }
	id, rest, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/items/categories/pe/"), "/")
	switch {
	case host == "fp.ps.netease.com" || host == "pfp.ps.netease.com":
		w.Header().Set("X-Ntes-Signature", wtSignature)
		say(`{"url": "` + wtFileURL + `", "fsize": 1, "md5": "0123456789abcdef0123456789abcdef"}`)
	case r.URL.Path == "/items/mc_consts/":
		say(`{"status":"ok","data":{"sub_type":{"pe":{"2":[{"id":9,"title":"其他功能"}]}},"mod_second_type":{"2":[{"id":202,"title":"物品道具"}]},` +
			`"mod_version":["3.10"],"label_type":{"1":[{"id":102,"title":"解谜"}],"2":[{"id":201,"title":"古代"}]},` +
			`"channel":{"pe":[{"height":558,"id":3,"required":1,"version":2,"width":992},{"height":1000,"id":5,"required":1,"version":3,"width":1000},` +
			`{"height":580,"id":6,"required":1,"version":1,"width":900}]}}}`)
	case r.URL.Path == "/filepicker/file_token":
		u := "https://fp.ps.netease.com/x19/file/new/"
		if r.URL.Query().Get("secure") == "true" {
			u = "https://pfp.ps.netease.com/x19s/file/new/"
		}
		policy := base64.StdEncoding.EncodeToString([]byte(`{"url":"` + u + `","timestamp":1}`))
		say(`{"status":"ok","data":{"token":"Policy TOKENSIG-SECRET-0123456789ab:` + policy + `"}}`)
	case r.Method == "POST" && r.URL.Path == "/items/categories/pe/upload":
		var c struct {
			Name string `json:"item_name"`
		}
		_ = json.Unmarshal(body, &c)
		nid := f.nextIDs[0]
		f.nextIDs = f.nextIDs[1:]
		f.items[nid] = &dlcItem{name: c.Name}
		f.attach(nid, body)
		say(`{"status":"ok","data":{"item_id":"` + nid + `"}}`)
	case r.Method == "GET" && r.URL.Path == "/items/categories/pe/":
		var rows []string
		for _, iid := range []string{dlcMain, dlcMaster, dlcSlave2} {
			if it := f.items[iid]; it != nil {
				rows = append(rows, fmt.Sprintf(`{"item_id":%q,"item_name":%q,"status":"init","item_real_status":99,"pri_type":2}`, iid, it.name))
			}
		}
		say(`{"status":"ok","data":{"count":` + fmt.Sprint(len(rows)) + `,"item":[` + strings.Join(rows, ",") + `]}}`)
	case r.Method == "GET" && rest == "" && f.items[id] != nil:
		it := f.items[id]
		say(`{"status":"ok","data":{"item_id":"` + id + `","item_name":"` + it.name + `","info":` + jsonText(it.info) + `,"status":"init",` +
			`"dlc_info":` + f.dlcJSON(id) + `,"item_real_status":99,"item_version":"0.5","category":"pe","pri_effect_type":"","x_unknown":{"keep":1},` +
			`"charge_desc":` + jsonText(it.name+"付费备注") + `,` +
			`"res":[{"res_id":11,"res_name":"a.zip","res_url":"res_url","add_version":true,"mc_version":[]}],"channel":[],"video_info_list":[]}}`)
	case r.Method == "POST" && rest == "update" && f.items[id] != nil:
		if f.reject != "" {
			say(`{"status":"params error","msg":"","errors":{"dlc_info":{"slave_list":["` + f.reject + `"]}}}`)
			return
		}
		var u struct {
			Info string `json:"info"`
		}
		_ = json.Unmarshal(body, &u)
		f.items[id].info = u.Info
		f.attach(id, body)
		say(`{"status":"ok","data":{"item_id":"` + id + `"}}`)
	case r.Method == "DELETE" && rest == "" && f.items[id] != nil:
		delete(f.items, id)
		say(`{"status":"ok","data":null}`)
	default:
		http.Error(w, "not found", http.StatusNotFound)
	}
}

type dlcTest struct {
	*testRun
	fake *fakeDLC
}

// newDLCTest：假网易里有 roles 这几件（main、master、slave2 里挑），状态文件登记它们（main 在顶层，同 0.8.4 的写法）。
func newDLCTest(t *testing.T, roles ...string) *dlcTest {
	t.Helper()
	f := &fakeDLC{items: map[string]*dlcItem{}, nextIDs: []string{dlcMaster, dlcSlave2}}
	srv := httptest.NewTLSServer(f)
	t.Cleanup(srv.Close)
	target, _ := url.Parse(srv.URL)
	tr := newTestRun(t)
	tr.app.now = func() time.Time { return time.Date(2026, 12, 9, 7, 0, 0, 0, time.UTC) }
	tr.app.newClient = func() *netease.Client {
		hc := &http.Client{Transport: &rewriteTransport{base: srv.Client().Transport, target: target}, Timeout: 10 * time.Second}
		return &netease.Client{HTTP: hc, FileHTTP: hc, APIBase: srv.URL, URSBase: srv.URL, UserAgent: netease.DefaultUserAgent, Now: time.Now,
			Sleep: func(ctx context.Context, d time.Duration) error { return ctx.Err() }}
	}
	tr.write(t, cookieFileName, wtCookie)
	ids := map[string]string{roleMain: dlcMain, roleMaster: dlcMaster, roleSlave2: dlcSlave2}
	st := &writeState{Version: 1, workState: workState{Item: itemNone}, Steps: []writeStepLog{}}
	for _, role := range roles {
		w := st.work(role, true)
		w.Item, w.ItemID, w.TestName = itemCreated, ids[role], writeTestNameFor(role, tr.app.now())
		f.items[ids[role]] = &dlcItem{name: w.TestName}
	}
	if len(roles) > 0 {
		raw, _ := json.MarshalIndent(st, "", "  ")
		tr.write(t, writeStateName, string(raw))
	}
	return &dlcTest{testRun: tr, fake: f}
}

func (dt *dlcTest) mustRun(t *testing.T, want int, args ...string) {
	t.Helper()
	dt.stdout.Reset()
	dt.stderr.Reset()
	if code := dt.run(t, args...); code != want {
		t.Fatalf("%v：退出码 %d，want %d\n%s\n%s", args, code, want, dt.stderr, dt.stdout)
	}
}

func (dt *dlcTest) count() int {
	dt.fake.mu.Lock()
	defer dt.fake.mu.Unlock()
	return len(dt.fake.reqs)
}

func (dt *dlcTest) requests(from int) []wtRequest {
	dt.fake.mu.Lock()
	defer dt.fake.mu.Unlock()
	return append([]wtRequest(nil), dt.fake.reqs[from:]...)
}

// posted 是从 from 起发给作品接口的写请求的正文（按先后；不含文件服务器的上传）。
func (dt *dlcTest) posted(from int) [][]byte {
	var out [][]byte
	for _, r := range dt.requests(from) {
		if (r.method == "POST" || r.method == "DELETE") && r.host == "" && strings.HasPrefix(r.path, "/items/categories/pe/") {
			out = append(out, r.body)
		}
	}
	return out
}

func (dt *dlcTest) latest(t *testing.T, step string) string {
	t.Helper()
	list, _ := filepath.Glob(filepath.Join(dt.dir, "neprobe-write-"+step+"-*.txt"))
	if len(list) == 0 {
		t.Fatalf("没有 %s 的报告", step)
	}
	slices.Sort(list)
	data, _ := os.ReadFile(list[len(list)-1])
	return string(data)
}

func (dt *dlcTest) state(t *testing.T) *writeState {
	t.Helper()
	st, err := loadWriteState(filepath.Join(dt.dir, writeStateName))
	if err != nil {
		t.Fatal(err)
	}
	return st
}

// assertDLCClean：报告里没有完整的作品编号、Cookie、凭证、签名、外面作品的名字。
func assertDLCClean(t *testing.T, text string) {
	t.Helper()
	for _, s := range []string{dlcMain, dlcMaster, dlcSlave2, dlcForeign, "WRITE-COOKIE-SECRET", "TOKENSIG-SECRET", "SIGNATURE-SECRET", "FILEPATH-SECRET", "SECRET"} {
		if strings.Contains(text, s) {
			t.Fatalf("输出里有 %q：\n%s", s, text)
		}
	}
}

// dlcOfBody 是一次更新的正文里的 dlc_info（没有这个键时 nil）。
func dlcOfBody(t *testing.T, body []byte) map[string]json.RawMessage {
	t.Helper()
	var top map[string]json.RawMessage
	if err := json.Unmarshal(body, &top); err != nil {
		t.Fatal(err)
	}
	raw, ok := top["dlc_info"]
	if !ok {
		return nil
	}
	var m map[string]json.RawMessage
	_ = json.Unmarshal(raw, &m)
	return m
}

// 旧的状态文件（0.8.4，只有顶层那一件）原样读成 main：不带 --work 的旧用法不变；选了没建过的那件时说清要先 create 哪一件、不发请求；
// --work 写错了拒绝。
func TestDLCLegacyState(t *testing.T) {
	dt := newDLCTest(t)
	dt.fake.items[dlcMain] = &dlcItem{name: "接口测试 请忽略 1209"}
	dt.write(t, writeStateName, `{"version":1,"item":"created","item_id":"`+dlcMain+`","test_name":"接口测试 请忽略 1209","pack_uuid":"u","steps":[]}`)
	dt.mustRun(t, exitOK, "--write", "status")
	if r := dt.latest(t, "status"); !strings.Contains(r, "测试作品（main）：4690…7885") || !strings.Contains(r, `dlc_type="off"`) {
		t.Fatal(r)
	}
	st := dt.state(t)
	if st.Item != itemCreated || st.ItemID != dlcMain || st.work(roleMaster, false) != nil {
		t.Fatalf("%+v", st)
	}
	n := dt.count()
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"--write", "status", "--work", "master"}, "还没有测试主包（先 create --work master）"},
		{[]string{"--write", "dlc-attach", "--work", "slave2", "--shape", "full"}, "还没有测试副包二（先 create --work slave2）"},
		{[]string{"--write", "dlc-attach", "--shape", "no-list"}, "要先有测试主包：还没有测试主包"},
		{[]string{"--write", "create", "--work", "slave2", "--with-dlc"}, "--with-dlc 要先有测试主包"},
		{[]string{"--write", "status", "--work", "other"}, "--work 只能是 main、master、slave2"},
		{[]string{"--write", "dlc-attach", "--work", "master", "--shape", "full"}, "--work 只能是 main 或 slave2"},
		{[]string{"--write", "dlc-attach", "--shape", "all"}, "dlc-attach 要 --shape no-list、full 或 self-only"},
		{[]string{"--write", "dlc-keep"}, "dlc-keep 要 --mode keep"},
		{[]string{"--write", "dlc-detach", "--shape", "no-list"}, "dlc-detach 要 --shape asis、null 或 drop-lists"},
		{[]string{"--write", "create", "--with-dlc"}, "--with-dlc 只用于 create --work slave2"},
		{[]string{"--write", "update-info", "--shape", "full"}, "--shape 只用于"},
		{[]string{"--write", "create", "--all"}, "--all 只用于 status"},
		{[]string{"--write", "files", "--work", "master"}, "files 只传文件服务器"},
	} {
		dt.mustRun(t, exitUsage, c.args...)
		if !strings.Contains(dt.stderr.String(), c.want) {
			t.Fatalf("%v：%s", c.args, dt.stderr)
		}
	}
	if dt.count() != n {
		t.Fatal("拒绝时发了请求")
	}
}

// create --work master、create --work slave2 --with-dlc：名字按角色；新建的正文里直接带副包的 dlc_info（no-list：只有
// dlc_switch、dlc_type、master，主包是登记的测试主包）；拿到编号落盘进 works；先读、发完读测试主包和登记的副包。
func TestDLCCreateMasterAndSlave2(t *testing.T) {
	dt := newDLCTest(t, roleMain)
	dt.mustRun(t, exitOK, "--write", "create", "--work", "master", "--confirm", "create")
	st := dt.state(t)
	if w := st.work(roleMaster, false); w == nil || w.Item != itemCreated || w.ItemID != dlcMaster || w.TestName != "接口测试主包 请忽略 1209" ||
		st.ItemID != dlcMain {
		t.Fatalf("%+v", st)
	}
	if b := dt.posted(0); len(b) != 1 || dlcOfBody(t, b[0]) != nil {
		t.Fatalf("测试主包的新建正文不该带 dlc_info：%s", b)
	}
	// 0.8.6：详情读回来的 charge_desc（"接口测试主包 请忽略 1209付费备注"，超过 40 个字节）不再被当成敏感内容，正文照写。
	if r := dt.latest(t, "create"); strings.Contains(r, "脱敏复查：发现") || strings.Contains(r, "***") ||
		!strings.Contains(r, `"charge_desc": "接口测试主包 请忽略 1209付费备注"`) {
		t.Fatalf("误报：\n%s", r)
	}
	dt.mustRun(t, exitOK, "--write", "create", "--work", "slave2", "--with-dlc", "--dry-run")
	plan := requestBlock(dt.stdout.String())
	n := dt.count()
	dt.mustRun(t, exitOK, "--write", "create", "--work", "slave2", "--with-dlc", "--confirm", "create")
	real := requestBlock(dt.latest(t, "create"))
	if strings.Join(plan, "\n") != strings.Join(real, "\n") {
		t.Fatalf("演练和真跑不一样：\n%s\n----\n%s", strings.Join(plan, "\n"), strings.Join(real, "\n"))
	}
	bodies := dt.posted(n)
	if len(bodies) != 1 {
		t.Fatalf("写了 %d 次", len(bodies))
	}
	d := dlcOfBody(t, bodies[0])
	var master map[string]string
	_ = json.Unmarshal(d["master"], &master)
	if string(d["dlc_switch"]) != "true" || string(d["dlc_type"]) != `"slave"` || master["item_id"] != dlcMaster ||
		master["item_name"] != "接口测试主包 请忽略 1209" || d["slave_list"] != nil {
		t.Fatalf("新建的 dlc_info：%v", d)
	}
	if w := dt.state(t).work(roleSlave2, false); w == nil || w.ItemID != dlcSlave2 || w.TestName != "接口测试副包二 请忽略 1209" {
		t.Fatalf("%+v", w)
	}
	r := dt.latest(t, "create")
	assertDLCClean(t, r)
	for _, want := range []string{"实际发出的 dlc_info：dlc_switch=true、dlc_type=\"slave\"；master=测试主包（4690…1111）", "slave_list 没有这个键",
		"这次动的测试副包二现在在不在测试主包的名单里：true", "测试副包二：dlc_type=\"slave\"，挂在测试主包名下；它的 slave_list 和测试主包的逐项一致"} {
		if !strings.Contains(r, want) {
			t.Fatalf("报告里没有 %q：\n%s", want, r)
		}
	}
	// 读了测试主包（之前、之后）和 main：一共 15 个以内。
	if got := len(dt.requests(n)); got > 15 {
		t.Fatalf("请求 %d 个", got)
	}
}

// dlc-attach 三种写法的正文：no-list 不带名单；full 是测试主包此刻的名单去掉自己再加上自己；self-only 只有自己。主包都是登记的
// 测试主包；别的键照整份往返（只读的去掉、为空的 pri_effect_type 不发、不认识的保留）。发完读三件，写明原来的副包还在不在。
func TestDLCAttachShapes(t *testing.T) {
	dt := newDLCTest(t, roleMain, roleMaster, roleSlave2)
	dt.fake.items[dlcSlave2].master, dt.fake.order = dlcMaster, []string{dlcSlave2} // slave2 已经挂在测试主包名下
	for _, c := range []struct {
		shape string
		list  []string // 发出的 slave_list 的编号（nil = 没有这个键）
	}{
		{"no-list", nil},
		{"full", []string{dlcSlave2, dlcMain}},
		{"self-only", []string{dlcMain}},
	} {
		dt.mustRun(t, exitOK, "--write", "dlc-attach", "--shape", c.shape, "--dry-run")
		plan := requestBlock(dt.stdout.String())
		n := dt.count()
		dt.mustRun(t, exitOK, "--write", "dlc-attach", "--shape", c.shape, "--confirm", "dlc-attach")
		r := dt.latest(t, "dlc-attach")
		if real := requestBlock(r); strings.Join(plan, "\n") != strings.Join(real, "\n") {
			t.Fatalf("%s 演练和真跑不一样：\n%s\n----\n%s", c.shape, strings.Join(plan, "\n"), strings.Join(real, "\n"))
		}
		reqs := dt.requests(n)
		if len(reqs) != 6 || reqs[0].path != "/items/categories/pe/"+dlcMain || reqs[1].path != "/items/categories/pe/"+dlcMaster ||
			reqs[2].path != "/items/categories/pe/"+dlcMain+"/update" {
			t.Fatalf("%s：%d 个请求", c.shape, len(reqs))
		}
		var top map[string]json.RawMessage
		_ = json.Unmarshal(reqs[2].body, &top)
		if _, has := top["pri_effect_type"]; has || string(top["x_unknown"]) != `{"keep":1}` || top["status"] != nil {
			t.Fatalf("%s 整份往返：%s", c.shape, reqs[2].body)
		}
		d := dlcOfBody(t, reqs[2].body)
		var master map[string]string
		_ = json.Unmarshal(d["master"], &master)
		if master["item_id"] != dlcMaster || string(d["dlc_type"]) != `"slave"` {
			t.Fatalf("%s：%v", c.shape, d)
		}
		var list []map[string]string
		_ = json.Unmarshal(d["slave_list"], &list)
		var got []string
		for _, e := range list {
			got = append(got, e["item_id"])
		}
		if c.list == nil && d["slave_list"] != nil || c.list != nil && !slices.Equal(got, c.list) {
			t.Fatalf("%s 的 slave_list：%v", c.shape, got)
		}
		assertDLCClean(t, r)
		if !strings.Contains(r, "测试主包名下原来的副包（不算这次动的这件）1 件：都还在") || !strings.Contains(r, "测试副包二：dlc_type=\"slave\"，挂在测试主包名下") {
			t.Fatalf("%s：\n%s", c.shape, r)
		}
	}
}

// 写死的检查：正文里的主包、名单只能是登记的测试作品。测试主包的名单里混进了别的作品（比如真作品）时 full 不发、keep 不发；main
// 挂在别人名下时 keep、detach 都不发；被拒时 status、msg、errors 的原文进报告。
func TestDLCMasterGuard(t *testing.T) {
	dt := newDLCTest(t, roleMain, roleMaster)
	dt.fake.listExtra = dlcForeign
	n := dt.count()
	dt.mustRun(t, exitOK, "--write", "dlc-attach", "--shape", "full", "--confirm", "dlc-attach")
	if len(dt.posted(n)) != 0 {
		t.Fatal("名单里有别的作品还发了")
	}
	if r := dt.latest(t, "dlc-attach"); !strings.Contains(r, "slave_list 第 1 项不是写探测登记的测试作品，没发") || !strings.Contains(r, "这次没有发写请求") {
		t.Fatal(r)
	}
	// no-list 不带名单：照发（主包是登记的测试主包）。
	dt.mustRun(t, exitOK, "--write", "dlc-attach", "--shape", "no-list", "--confirm", "dlc-attach")
	if len(dt.posted(n)) != 1 {
		t.Fatal("no-list 没发")
	}
	// keep 把读到的 dlc_info 原样带回：名单里有别的作品，不发。
	n = dt.count()
	dt.mustRun(t, exitOK, "--write", "dlc-keep", "--mode", "keep", "--confirm", "dlc-keep")
	if len(dt.posted(n)) != 0 || !strings.Contains(dt.latest(t, "dlc-keep"), "不是写探测登记的测试作品，没发") {
		t.Fatalf("%s", dt.latest(t, "dlc-keep"))
	}
	// main 挂在别人名下：不是测试主包的副包，keep、detach 都不发。
	dt.fake.listExtra = ""
	dt.fake.items[dlcMain].master = dlcForeign
	n = dt.count()
	dt.mustRun(t, exitOK, "--write", "dlc-keep", "--mode", "keep", "--confirm", "dlc-keep")
	dt.mustRun(t, exitOK, "--write", "dlc-detach", "--shape", "asis", "--confirm", "dlc-detach")
	if len(dt.posted(n)) != 0 || !strings.Contains(dt.latest(t, "dlc-detach"), "现在不是测试主包的副包，没发") {
		t.Fatal(dt.latest(t, "dlc-detach"))
	}
	// 状态文件里登记的测试主包看着不像这个工具建的（名字不对：比如被手改成了真作品的编号）、或者不是 init：不发。
	dt.fake.items[dlcMain].master = ""
	dt.fake.items[dlcMaster].name = "真主包SECRET"
	n = dt.count()
	dt.mustRun(t, exitOK, "--write", "dlc-attach", "--shape", "no-list", "--confirm", "dlc-attach")
	if len(dt.posted(n)) != 0 || !strings.Contains(dt.latest(t, "dlc-attach"), "测试主包的名字和状态文件里登记的对不上（不像这个工具建的作品），没发") {
		t.Fatal(dt.latest(t, "dlc-attach"))
	}
	dt.fake.items[dlcMaster].name = writeTestNameFor(roleMaster, dt.app.now())
	// 被拒：原文进报告，没有挂上。
	dt.fake.items[dlcMain].master = ""
	dt.fake.reject = "名单不对"
	dt.mustRun(t, exitOK, "--write", "dlc-attach", "--shape", "self-only", "--confirm", "dlc-attach")
	r := dt.latest(t, "dlc-attach")
	if !strings.Contains(r, `status="params error"`) || !strings.Contains(r, `{"dlc_info":{"slave_list":["名单不对"]}}`) || !strings.Contains(r, "网易拒绝了") {
		t.Fatal(r)
	}
	if st := dt.state(t); st.Blocked != nil {
		t.Fatal("被拒不是结果不明")
	}
}

// dlc-keep：keep 把读到的 dlc_info 原样带回、drop 不带这个键，两种都只改一句话；dlc-detach 三种写法的正文。
func TestDLCKeepAndDetach(t *testing.T) {
	dt := newDLCTest(t, roleMain, roleMaster, roleSlave2)
	dt.fake.items[dlcMain].master, dt.fake.items[dlcSlave2].master, dt.fake.order = dlcMaster, dlcMaster, []string{dlcSlave2, dlcMain}
	for _, mode := range []string{"keep", "drop"} {
		n := dt.count()
		dt.mustRun(t, exitOK, "--write", "dlc-keep", "--mode", mode, "--confirm", "dlc-keep")
		b := dt.posted(n)
		if len(b) != 1 {
			t.Fatalf("%s：写了 %d 次", mode, len(b))
		}
		d := dlcOfBody(t, b[0])
		var top map[string]json.RawMessage
		_ = json.Unmarshal(b[0], &top)
		switch {
		case mode == "drop" && d != nil, mode == "keep" && (d == nil || string(d["dlc_type"]) != `"slave"`):
			t.Fatalf("%s：%s", mode, b[0])
		case !strings.Contains(string(top["info"]), "副包改一句"):
			t.Fatalf("%s：info %s", mode, top["info"])
		}
		if mode == "keep" {
			var list []map[string]string
			_ = json.Unmarshal(d["slave_list"], &list)
			if len(list) != 2 || list[0]["item_id"] != dlcSlave2 || list[1]["item_id"] != dlcMain {
				t.Fatalf("原样带回的名单：%v", list)
			}
		}
		assertDLCClean(t, dt.latest(t, "dlc-keep"))
	}
	for _, c := range []struct {
		shape string
		check func(d map[string]json.RawMessage) bool
	}{
		{"asis", func(d map[string]json.RawMessage) bool {
			return strings.Contains(string(d["master"]), dlcMaster) && strings.Contains(string(d["slave_list"]), dlcSlave2)
		}},
		{"null", func(d map[string]json.RawMessage) bool {
			return string(d["master"]) == "null" && string(d["slave_list"]) == "null"
		}},
		{"drop-lists", func(d map[string]json.RawMessage) bool { _, m := d["master"]; _, l := d["slave_list"]; return !m && !l }},
	} {
		dt.fake.items[dlcMain].master = dlcMaster
		if !slices.Contains(dt.fake.order, dlcMain) {
			dt.fake.order = append(dt.fake.order, dlcMain)
		}
		n := dt.count()
		dt.mustRun(t, exitOK, "--write", "dlc-detach", "--shape", c.shape, "--confirm", "dlc-detach")
		b := dt.posted(n)
		if len(b) != 1 {
			t.Fatalf("%s：写了 %d 次", c.shape, len(b))
		}
		d := dlcOfBody(t, b[0])
		if string(d["dlc_switch"]) != "false" || string(d["dlc_type"]) != `"off"` || !c.check(d) {
			t.Fatalf("%s：%s", c.shape, b[0])
		}
		r := dt.latest(t, "dlc-detach")
		assertDLCClean(t, r)
		if !strings.Contains(r, "这次动的测试作品现在在不在测试主包的名单里：false") || !strings.Contains(r, "测试副包二：dlc_type=\"slave\"，挂在测试主包名下") {
			t.Fatalf("%s：\n%s", c.shape, r)
		}
	}
}

// status --all：列表 1 个、登记的每件各读一次详情；删测试主包前名下还有副包就不删；--work 选的那件删了之后照旧标成已删。
func TestDLCStatusAllAndDeleteMaster(t *testing.T) {
	dt := newDLCTest(t, roleMain, roleMaster, roleSlave2)
	dt.fake.items[dlcSlave2].master, dt.fake.order = dlcMaster, []string{dlcSlave2}
	n := dt.count()
	dt.mustRun(t, exitOK, "--write", "status", "--all")
	if got := len(dt.requests(n)); got != 4 {
		t.Fatalf("status --all 发了 %d 个", got)
	}
	r := dt.latest(t, "status")
	for _, want := range []string{"测试主包：status=\"init\"", "测试副包二：status=\"init\"", `dlc_type="master"`, "测试副包二：dlc_type=\"slave\"，挂在测试主包名下"} {
		if !strings.Contains(r, want) {
			t.Fatalf("没有 %q：\n%s", want, r)
		}
	}
	assertDLCClean(t, r)
	n = dt.count()
	dt.mustRun(t, exitOK, "--write", "delete", "--work", "master", "--confirm", "delete")
	if len(dt.posted(n)) != 0 || !strings.Contains(dt.latest(t, "delete"), "测试主包名下还挂着 1 件：测试副包二（4690…2222）。没删") {
		t.Fatal(dt.latest(t, "delete"))
	}
	dt.fake.items[dlcSlave2].master, dt.fake.order = "", nil
	dt.mustRun(t, exitOK, "--write", "delete", "--work", "master", "--confirm", "delete")
	if w := dt.state(t).work(roleMaster, false); w.Item != itemDeleted || dt.state(t).Item != itemCreated {
		t.Fatalf("%+v", w)
	}
}

// create --with-dlc --shape full：新建时自己还没有编号，名单只带测试主包现有的（平台的发送就这样拼），不加自己。
func TestDLCCreateFullShape(t *testing.T) {
	dt := newDLCTest(t, roleMain, roleMaster)
	dt.fake.items[dlcMain].master, dt.fake.order, dt.fake.nextIDs = dlcMaster, []string{dlcMain}, []string{dlcSlave2}
	n := dt.count()
	dt.mustRun(t, exitOK, "--write", "create", "--work", "slave2", "--with-dlc", "--shape", "full", "--confirm", "create")
	b := dt.posted(n)
	if len(b) != 1 {
		t.Fatalf("写了 %d 次", len(b))
	}
	var list []map[string]string
	_ = json.Unmarshal(dlcOfBody(t, b[0])["slave_list"], &list)
	if len(list) != 1 || list[0]["item_id"] != dlcMain {
		t.Fatalf("名单：%v", list)
	}
	r := dt.latest(t, "create")
	assertDLCClean(t, r)
	if !strings.Contains(r, "新建的自己没有编号、不加") || !strings.Contains(r, "测试主包名下原来的副包（不算这次动的这件）1 件：都还在") {
		t.Fatal(r)
	}
}
