package localpack

import (
	"bytes"
	"encoding/json"
	"image"
	"image/png"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"arris/internal/client"
)

func pngOf(t *testing.T, w, h int) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := png.Encode(&b, image.NewGray(image.Rect(0, 0, w, h))); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func tree(t *testing.T, files map[string][]byte) string {
	t.Helper()
	dir := t.TempDir()
	for p, data := range files {
		full := filepath.Join(dir, filepath.FromSlash(p))
		_ = os.MkdirAll(filepath.Dir(full), 0o700)
		if err := os.WriteFile(full, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// 路径逃不出素材目录：..、绝对路径、盘符、反斜杠、Windows 保留名、隐藏的段都拒；符号链接不跟。
func TestPathConfinement(t *testing.T) {
	for _, bad := range []string{"../x.png", "a/../../x", "/etc/passwd", `C:\x.png`, "C:x.png", `a\b.png`, "con.txt", "NUL", "lpt1.png",
		"com9", ".git/config", "a//b", ""} {
		if _, err := CleanRel(bad); err == nil {
			t.Errorf("%q 没拒", bad)
		}
	}
	for _, ok := range []string{"宣传图/3.png", "intro.md", "com.png", "console.txt"} {
		if _, err := CleanRel(ok); err != nil {
			t.Errorf("%q 被拒：%v", ok, err)
		}
	}
	outside := tree(t, map[string][]byte{"secret.txt": []byte("secret")})
	dir := tree(t, map[string][]byte{"简介.md": []byte("x")})
	if _, err := ReadText(dir, "../"+filepath.Base(outside)+"/secret.txt"); err == nil {
		t.Fatal("读到了目录外")
	}
	if err := os.Symlink(filepath.Join(outside, "secret.txt"), filepath.Join(dir, "intro.txt")); err == nil {
		if _, err := ReadText(dir, "intro.txt"); err == nil {
			t.Fatal("跟着符号链接出去了")
		}
		res, _ := Scan(dir, ScanOptions{})
		for _, f := range res.Files {
			if f.Path == "intro.txt" {
				t.Fatal("扫描认了符号链接")
			}
		}
	}
}

// 扫描：扩展名白名单、跳过隐藏的、中英文名都认、几个资源包让人选、宣传图按名字或尺寸对图位、视频缺封面、扫描后改了的文件不让传。
func TestScan(t *testing.T) {
	dir := tree(t, map[string][]byte{
		"a.zip": []byte("PK\x03\x04x"), "b.mcpack": []byte("PK\x03\x04x"), "intro.txt": []byte("简介"), "changelog.txt": []byte("修了"),
		"images/1001.png": pngOf(t, 99, 50), "images/x.png": pngOf(t, 40, 30), "images/y.png": pngOf(t, 7, 7),
		"video/a.mp4": []byte("not mp4"), "detail/d.jpg": pngOf(t, 5, 5), "notes.exe": []byte("x"), ".hidden/a.png": pngOf(t, 1, 1),
		"proof.png": pngOf(t, 9, 9),
	})
	slots := []client.Slot{{ID: 1001, Title: "轮播图1", Width: 99, Height: 50}, {ID: 5, Title: "组件ICON", Width: 40, Height: 30, Required: true},
		{ID: 6, Title: "pos机", Width: 90, Height: 58, Required: true}}
	res, err := Scan(dir, ScanOptions{Slots: slots, SlotsKnown: true})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]ScanFile{}
	for _, f := range res.Files {
		got[f.Path] = f
	}
	if f := got["images/1001.png"]; f.Slot == nil || *f.Slot != 1001 || f.Problem != "" {
		t.Errorf("按编号：%+v", f)
	}
	if f := got["images/x.png"]; f.Slot == nil || *f.Slot != 5 {
		t.Errorf("按尺寸：%+v", f)
	}
	if f := got["detail/d.jpg"]; f.Role != "detail_image" || !strings.Contains(f.Problem, "对不上") {
		t.Errorf("扩展名和内容：%+v", f)
	}
	if f := got["video/a.mp4"]; f.Role != "video" || f.Problem == "" {
		t.Errorf("坏视频：%+v", f)
	}
	if got["intro.txt"].Role != RoleIntro || got["changelog.txt"].Role != RoleChangelog || got["proof.png"].Role != "proof" {
		t.Errorf("%+v", got)
	}
	if !slices.Equal(res.Packages, []string{"a.zip", "b.mcpack"}) || got["a.zip"].Role != "" {
		t.Errorf("几个包：%v", res.Packages)
	}
	reasons := map[string]string{}
	for _, s := range res.Unclassified {
		reasons[s.Path] = s.Reason
	}
	if reasons["notes.exe"] == "" || reasons["images/y.png"] == "" || reasons[".hidden/a.png"] != "" {
		t.Errorf("未归类：%v", reasons)
	}
	if !slices.Equal(res.Missing, []string{"资源包", "宣传图 6 pos机（90×58）"}) { // 坏视频不算"有视频"，不要求封面
		t.Errorf("缺：%v", res.Missing)
	}
	res, _ = Scan(dir, ScanOptions{Package: "b.mcpack"})
	e := &Engine{Client: mustClient(t), TaskDir: t.TempDir()}
	if _, err := e.NewTask(res, 1, []string{"notes.exe"}, nil); err == nil {
		t.Fatal("没扫描到的也收了")
	}
	if _, err := e.NewTask(res, 1, []string{"intro.txt"}, nil); err == nil {
		t.Fatal("文本也传")
	}
	_ = os.WriteFile(filepath.Join(dir, "proof.png"), pngOf(t, 9, 8), 0o600)
	if _, err := e.NewTask(res, 1, []string{"proof.png"}, nil); err == nil || !strings.Contains(err.Error(), "重新 scan") {
		t.Fatalf("改过的文件：%v", err)
	}
}

func mustClient(t *testing.T) *client.Client {
	c, err := client.New("https://arris.example", "arris_pat_TESTSECRET", nil)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// 折扣的人话 ↔ 资料：北京时间的整天（含跨年），写回人话。
func TestDiscountText(t *testing.T) {
	segs, err := ParseDiscount("2026-12-31~2027-01-02 85；2027-01-05~2027-01-05 60")
	if err != nil || len(segs) != 2 {
		t.Fatal(err)
	}
	raw := DiscountForm(segs)
	var list []map[string]int64
	_ = json.Unmarshal(raw, &list)
	// 2026-12-31 00:00 北京时间 = 2026-12-30T16:00:00Z；2027-01-02 23:59:59 北京时间 = 2027-01-02T15:59:59Z
	if list[0]["begin_at"] != 1798646400 || list[0]["end_at"] != 1798905599 || list[0]["vip_discount"] != 85 || list[1]["end_at"]-list[1]["begin_at"] != 86399 {
		t.Fatalf("%s", raw)
	}
	if got := DiscountText(raw); got != "2026-12-31~2027-01-02 85; 2027-01-05~2027-01-05 60" {
		t.Fatal(got)
	}
	for _, bad := range []string{"2026-12-20 85", "2026-12-26~2026-12-20 85", "2026-02-30~2026-03-01 80", "12/20~12/26 85"} {
		if _, err := ParseDiscount(bad); err == nil {
			t.Errorf("%q 认了", bad)
		}
	}
	if segs, err := ParseDiscount(""); err != nil || string(DiscountForm(segs)) != "[]" {
		t.Fatal("空的是不打折")
	}
}

// 清单：写回时保留不认识的键；不存令牌。
func TestManifestKeepsUnknownKeys(t *testing.T) {
	dir := tree(t, map[string][]byte{"arris.json": []byte(`{"account":"账号 1","x_future":{"a":1},"fields":{"item_name":"齿轮"}}`)})
	m, err := LoadManifest(dir)
	if err != nil || m.Account != "账号 1" || string(m.Fields["item_name"]) != `"齿轮"` {
		t.Fatalf("%+v %v", m, err)
	}
	m.Submissions = append(m.Submissions, ManifestSubmission{ID: 12, At: "2026-12-09"})
	if err := SaveManifest(dir, m); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(filepath.Join(dir, "arris.json"))
	if !strings.Contains(string(data), `"x_future"`) || !strings.Contains(string(data), `"id": 12`) || strings.Contains(string(data), "arris_pat_") {
		t.Fatalf("%s", data)
	}
	if m, err := LoadManifest(t.TempDir()); err != nil || m.Account != "" {
		t.Fatalf("没有清单：%+v %v", m, err)
	}
}

// 平台的每个 blockers 代号都有对应的问题（从 rules.go 里找出全部代号；平台加了代号、这里没跟上时失败）。
func TestQuestionsCoverAllBlockers(t *testing.T) {
	var src []byte
	for _, f := range []string{"rules.go", "pc.go", "dlc.go"} { // 代号在 rules.go、同步生成电脑版的 pc.go 和前置与主副包的 dlc.go 里
		b, err := os.ReadFile(filepath.Join("..", "submissions", f))
		if err != nil {
			t.Fatal(err)
		}
		src = append(src, b...)
	}
	codes := map[string]bool{}
	// add("代号", …) 直接给；choice(键, "代号", …) 是 rules.go 里按选项核对的那几个（sub_type、mod_second_type、mod_version）。
	for _, re := range []string{`add\("([a-z_]+)"`, `choice\([A-Za-z]+, "([a-z_]+)"`} {
		for _, m := range regexp.MustCompile(re).FindAllStringSubmatch(string(src), -1) {
			codes[m[1]] = true
		}
	}
	for _, c := range []string{"sub_type", "mod_second_type", "mod_version", "pc_item_name"} {
		if !codes[c] {
			t.Fatalf("没从源码里找到 %s：%v", c, codes)
		}
	}
	if len(codes) < 15 {
		t.Fatalf("只找到 %d 个代号：%v", len(codes), codes)
	}
	for code := range codes {
		if _, ok := blockerQuestions[code]; !ok {
			t.Errorf("blockers 代号 %s 没有对应的问题", code)
		}
	}
	qs := Questions(nil, map[string]json.RawMessage{}, []string{"price", "no_change", "future_code"}, map[string]string{"price": "价格和档位不一致"}, "update")
	keys := map[string]Question{}
	for _, q := range qs {
		keys[q.Key] = q
	}
	if keys["price"].Reason != "价格和档位不一致" || keys["update_summary"].Group != GroupUpdate || keys["blocker:future_code"].Reason == "" {
		t.Fatalf("%+v", qs)
	}
}

// 前置与主副包：新建总问主副包和前置（选项是平台给的候选），是副包时再问主包；更新里预填了的不问，blockers 指到时问；
// 作品编号一律当字符串（前置几个用逗号分开）。
func TestDLCQuestionsAndForm(t *testing.T) {
	cfg := &client.FormConfig{Options: &client.FormOptions{Supported: true, PrerequisiteLimit: 1,
		Prerequisites: []client.WorkOption{{ItemID: "4600000000000000060", Name: "前置"}},
		DLCMasters:    []client.WorkOption{{ItemID: "4600000000000000050", Name: "主包"}}}}
	byKey := func(qs []Question) map[string]Question {
		m := map[string]Question{}
		for _, q := range qs {
			m[q.Key] = q
		}
		return m
	}
	qs := byKey(Questions(cfg, map[string]json.RawMessage{}, nil, nil, "new"))
	if qs["dlc_type"].Group != GroupDLC || len(qs["prerequisite_item_ids"].Choices) != 1 || qs["prerequisite_item_ids"].Choices[0].Value != "4600000000000000060" {
		t.Fatalf("新建：%+v", qs)
	}
	if _, ok := qs["dlc_master"]; ok {
		t.Fatal("不是副包也问了主包")
	}
	qs = byKey(Questions(cfg, map[string]json.RawMessage{"dlc_type": json.RawMessage(`"slave"`)}, nil, nil, "new"))
	if q := qs["dlc_master"]; !q.Required || len(q.Choices) != 1 || q.Choices[0].Value != "4600000000000000050" {
		t.Fatalf("副包：%+v", q)
	}
	pre := map[string]json.RawMessage{"dlc_type": json.RawMessage(`"slave"`), "dlc_master": json.RawMessage(`"4600000000000000050"`),
		"prerequisite_item_ids": json.RawMessage(`[]`)}
	qs = byKey(Questions(cfg, pre, []string{"dlc_master"}, map[string]string{"dlc_master": "不符：主包"}, "update"))
	if _, ok := qs["dlc_type"]; ok || qs["dlc_master"].Reason != "不符：主包" {
		t.Fatalf("更新：%+v", qs)
	}
	if _, ok := qs["prerequisite_item_ids"]; ok {
		t.Fatal("更新里预填了的前置也问了")
	}
	form, err := buildForm(&client.Submission{}, SetParams{Fields: map[string]string{
		"prerequisite_item_ids": " 4600000000000000060, 4600000000000000061 ,", "dlc_master": "4600000000000000050", "dlc_type": "slave"}})
	if err != nil || string(form["prerequisite_item_ids"]) != `["4600000000000000060","4600000000000000061"]` ||
		string(form["dlc_master"]) != `"4600000000000000050"` || string(form["dlc_type"]) != `"slave"` {
		t.Fatalf("%s %v", form, err)
	}
	form, _ = buildForm(&client.Submission{}, SetParams{Fields: map[string]string{"prerequisite_item_ids": `["4600000000000000060"]`, "dlc_master": "null"}})
	if string(form["prerequisite_item_ids"]) != `["4600000000000000060"]` || string(form["dlc_master"]) != "null" {
		t.Fatalf("%s", form)
	}
}

// 凭据：存下再读回来；令牌加密（Windows 上文件里没有明文）；环境变量优先；删掉之后没有令牌。
func TestCredsRoundTrip(t *testing.T) {
	dir := t.TempDir()
	if err := SaveCreds(dir, Creds{URL: "https://arris.example", Token: "arris_pat_SECRETVALUE"}); err != nil {
		t.Fatal(err)
	}
	none := func(string) string { return "" }
	c, err := LoadCreds(none, dir)
	if err != nil || c.Token != "arris_pat_SECRETVALUE" || c.URL != "https://arris.example" {
		t.Fatalf("%v", err)
	}
	raw, _ := os.ReadFile(filepath.Join(dir, "token.bin"))
	if isWindows && bytes.Contains(raw, []byte("SECRETVALUE")) {
		t.Fatal("令牌是明文存的")
	}
	env := map[string]string{"ARRIS_TOKEN": "arris_pat_ENV", "ARRIS_URL": "https://other.example"}
	if c, _ := LoadCreds(func(k string) string { return env[k] }, dir); c.Token != "arris_pat_ENV" || c.URL != "https://other.example" {
		t.Fatal("环境变量没优先")
	}
	if err := DeleteCreds(dir); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadCreds(none, dir); err == nil {
		t.Fatal("删了还有令牌")
	}
}

// 边界：客户端（cmd/arrisctl，可以引用 MCP SDK）不引用服务端的包；服务端（cmd/arris）不引用只给客户端用的包和 MCP SDK。
func TestImportBoundary(t *testing.T) {
	list := func(pkg string) []string {
		out, err := exec.Command("go", "list", "-deps", pkg).Output()
		if err != nil {
			t.Skipf("go list 不可用：%v", err)
		}
		return strings.Fields(string(out))
	}
	for _, dep := range list("arris/cmd/arrisctl") {
		for _, bad := range []string{"arris/internal/db", "arris/internal/iam", "arris/internal/accounts", "arris/internal/netease", "arris/internal/auth",
			"arris/internal/api", "arris/internal/secret", "arris/internal/submissions", "modernc.org/sqlite"} {
			if dep == bad {
				t.Errorf("arrisctl 引用了 %s", dep)
			}
		}
	}
	for _, dep := range list("arris/cmd/arris") {
		if dep == "arris/internal/client" || dep == "arris/internal/localpack" || dep == "arris/internal/arrismcp" ||
			strings.HasPrefix(dep, "github.com/modelcontextprotocol/") {
			t.Errorf("服务端引用了 %s", dep)
		}
	}
}
