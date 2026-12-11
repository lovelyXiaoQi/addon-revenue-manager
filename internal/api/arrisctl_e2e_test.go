package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"arris/internal/bjtime"
	cli "arris/internal/client"
	"arris/internal/formconfig"
	"arris/internal/localpack"
)

// 命令行客户端（internal/client、internal/localpack）对着平台真正的处理链走一遍：whoami → targets → options → scan → draft new →
// set（折扣、Markdown 详情带插图）→ push（中途掐断一次，引擎自己接着传完）→ status 到没有 blockers → submit → list 看到待审批 → withdraw；
// 更新类的走到 base_unread。另外：本地检查和平台进门检查对同一批坏文件说的话一样。

// cliServer 把 harness 的处理链起成 https 的 httptest.Server（Host 换成平台认的），abort 为真时掐断下一个传分片的请求一次。
func cliServer(t *testing.T, e *uploadsEnv, abort *atomic.Bool) *httptest.Server {
	t.Helper()
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Host = testHost
		if r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/api/uploads/") && abort.CompareAndSwap(true, false) {
			panic(http.ErrAbortHandler) // 断开连接：客户端拿不到回答
		}
		e.srv.ServeHTTP(w, r)
	}))
	t.Cleanup(ts.Close)
	return ts
}

func writeTree(t *testing.T, dir string, files map[string][]byte) {
	t.Helper()
	for p, data := range files {
		full := filepath.Join(dir, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestArrisctlEndToEnd(t *testing.T) {
	e := newUploadsEnv(t)
	forms := formconfig.New(e.conn)
	e.subs.Slots, e.subs.Forms = forms, forms
	e.formConfigRow()
	secret, _ := e.issueToken(e.member, "命令行", "uploads.write")
	var abort atomic.Bool
	ts := cliServer(t, e, &abort)
	c, err := cli.New(ts.URL, secret, ts.Client())
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	who, err := localpack.Whoami(ctx, c, "test")
	if err != nil || who.Username != "walter" || !slices.Contains(who.Scopes, "uploads.write") || strings.Contains(who.TokenPrefix, secret) {
		t.Fatalf("whoami：%+v %v", who, err)
	}
	targets, err := c.Targets(ctx)
	if err != nil || len(targets.Accounts) != 1 || targets.Accounts[0].Label != "账号 1" {
		t.Fatalf("targets：%+v %v", targets, err)
	}
	acc := targets.Accounts[0].ID
	cfg, err := c.FormConfig(ctx, acc, "pe", "new")
	if err != nil || cfg.SlotsStatus != "ready" || len(cfg.Slots) != 1 || cfg.Options == nil || len(cfg.Options.PriceRanks) != 2 {
		t.Fatalf("options：%+v %v", cfg, err)
	}

	dir := t.TempDir()
	writeTree(t, dir, map[string][]byte{
		"包.zip":          zipData(t),
		"宣传图/迭代ICON.png": pngData(t, 992, 558),
		"详情图/a.png":      pngData(t, 120, 80),
		"简介.md":          []byte("# 齿轮工坊\n\n**大型** 机械 *模组*，详见 [网站](https://example.com)。\n第二行\n\n- 一\n- 二\n\n![](详情图/a.png)\n"),
		"说明.docx":        []byte("x"),
		".git/config":    []byte("x"),
	})
	scan, err := localpack.ScanFolder(ctx, c, localpack.ScanParams{Dir: dir, AccountID: acc, Platform: "pe", Kind: "new"})
	if err != nil {
		t.Fatal(err)
	}
	roles := map[string]string{}
	for _, f := range scan.Files {
		roles[f.Path] = f.Role
		if f.Problem != "" {
			t.Fatalf("不该不合格：%+v", f)
		}
	}
	if roles["包.zip"] != "package" || roles["宣传图/迭代ICON.png"] != "image" || roles["详情图/a.png"] != "detail_image" || roles["简介.md"] != "intro" ||
		len(scan.Unclassified) != 1 || scan.Unclassified[0].Path != "说明.docx" || len(scan.Missing) != 0 || len(scan.Questions) == 0 {
		t.Fatalf("scan：%+v", scan.ScanResult)
	}

	sub, err := localpack.CreateDraft(ctx, c, localpack.CreateParams{Account: "账号 1", Platform: "pe", Kind: "new"})
	if err != nil || sub.State != "draft" {
		t.Fatalf("draft：%+v %v", sub, err)
	}
	eng := &localpack.Engine{Client: c, TaskDir: t.TempDir()}
	task, err := eng.NewTask(scan.ScanResult, sub.ID, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	// 传分片时掐断一次：引擎问平台收到多少、自己接着传完，任务不停成 paused（b75）。
	abort.Store(true)
	eng.Sleep = func(ctx context.Context, _ time.Duration) error { return ctx.Err() } // 断开后的等待不真等
	done, err := eng.Run(ctx, task.ID)
	if err != nil || done.State != localpack.TaskDone || len(done.Files) != 3 || abort.Load() {
		t.Fatalf("掐断一次后应自己接着传完：%+v %v", done, err)
	}
	raw, _ := os.ReadFile(filepath.Join(eng.TaskDir, task.ID+".json"))
	if strings.Contains(string(raw), secret) || strings.Contains(string(raw), "arris_pat_") {
		t.Fatal("任务文件里有令牌")
	}

	day := bjtime.Of(e.clock.Now()).AddDays(1)
	disc := day.String() + "~" + day.AddDays(2).String() + " 80"
	sub, err = localpack.SetFields(ctx, c, sub.ID, localpack.SetParams{Dir: dir, Fields: map[string]string{
		"item_name": "齿轮工坊", "info": "@简介.md", "sub_type": "6", "mod_second_type": "202", "mod_version": "2.7",
		"label_type_list": "[106,209]", "price": "diamond:0", "discount": disc}})
	if err != nil {
		t.Fatal(err)
	}
	if localpack.DiscountText(sub.Form["discount"]) != strings.Replace(disc, " ", " ", 1) || !slices.Contains(sub.Blockers, "video") ||
		!strings.Contains(string(sub.Form["info"]), `<img src=\"arris-file:`) {
		t.Fatalf("set：%s %s %v", sub.Form["discount"], sub.Form["info"], sub.Blockers)
	}
	sub, err = localpack.SetFields(ctx, c, sub.ID, localpack.SetParams{Fields: map[string]string{"price": "free", "discount": ""}})
	if err != nil {
		t.Fatal(err)
	}
	chk, err := localpack.Check(ctx, c, sub.ID)
	if err != nil || len(chk.Submission.Blockers) != 0 {
		t.Fatalf("status：%+v %v", chk, err)
	}
	if s, err := localpack.Act(ctx, c, sub.ID, "submit", 0); err != nil || s.State != "pending" {
		t.Fatalf("submit：%+v %v", s, err)
	}
	page, err := c.List(ctx, "pending", 0)
	if err != nil || len(page.Items) != 1 || page.Items[0].ID != sub.ID {
		t.Fatalf("list：%+v %v", page, err)
	}
	if s, err := localpack.Act(ctx, c, sub.ID, "withdraw", 0); err != nil || s.State != "draft" {
		t.Fatalf("withdraw：%+v %v", s, err)
	}

	// 更新类：网易现状读不到（这里没接现状来源）时如实显示 base_unread。
	upd, err := localpack.CreateDraft(ctx, c, localpack.CreateParams{Account: "账号 1", Platform: "pe", Kind: "update", Listing: "4600000000000000001"})
	if err != nil {
		t.Fatal(err)
	}
	chk, err = localpack.Check(ctx, c, upd.ID)
	if err != nil || !slices.Contains(chk.Submission.Blockers, "base_unread") {
		t.Fatalf("更新：%+v %v", chk, err)
	}
	found := false
	for _, q := range chk.Questions {
		found = found || q.Key == "base" && q.Reason != ""
	}
	if !found {
		t.Fatalf("base_unread 没变成问题：%+v", chk.Questions)
	}
}

// 本地检查和平台进门检查对同一批文件说的话一样：图位尺寸不对、扩展名和内容对不上、不是 zip 的包。
func TestArrisctlLocalCheckMatchesPlatform(t *testing.T) {
	e := newUploadsEnv(t)
	forms := formconfig.New(e.conn)
	e.subs.Slots, e.subs.Forms = forms, forms
	e.formConfigRow()
	secret, _ := e.issueToken(e.member, "命令行", "uploads.write")
	var abort atomic.Bool
	ts := cliServer(t, e, &abort)
	c, _ := cli.New(ts.URL, secret, ts.Client())
	ctx := context.Background()
	sub, err := localpack.CreateDraft(ctx, c, localpack.CreateParams{Account: "账号 1", Platform: "pe", Kind: "new"})
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	writeTree(t, dir, map[string][]byte{
		"宣传图/迭代ICON.png": pngData(t, 100, 100),
		"详情图/a.jpg":      pngData(t, 10, 10),
		"坏.zip":          []byte("PK\x03\x04这不是 zip"),
	})
	full, _ := c.Get(ctx, sub.ID)
	scan, err := localpack.Scan(dir, localpack.ScanOptions{Slots: full.Slots, SlotsKnown: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(scan.Files) != 3 {
		t.Fatalf("%+v", scan)
	}
	for _, f := range scan.Files {
		if f.Problem == "" {
			t.Fatalf("本地没挡住 %s", f.Path)
		}
		data, _ := os.ReadFile(filepath.Join(dir, filepath.FromSlash(f.Path)))
		u, err := c.BeginUpload(ctx, sub.ID, cli.BeginUploadInput{Role: f.Role, Slot: f.Slot, Name: filepath.Base(f.Path), Size: int64(len(data))})
		if err == nil {
			if _, err = c.PutChunk(ctx, u.UploadID, 0, data); err == nil {
				_, err = c.CompleteUpload(ctx, u.UploadID)
			}
		}
		var ae *cli.APIError
		if !errors.As(err, &ae) || ae.Detail != f.Problem {
			t.Errorf("%s：本地说「%s」，平台说 %v", f.Path, f.Problem, err)
		}
	}
}

// 开同步生成电脑版的新建：扫描认出电脑版图、按电脑版图位核对，set 电脑版这一组（介绍从 info-pc.md 转），传完、没有 blockers、
// 提交审批；没传电脑版必填图时 blockers 有 pc_required_images。
func TestArrisctlSyncPC(t *testing.T) {
	e := newUploadsEnv(t)
	forms := formconfig.New(e.conn)
	e.subs.Slots, e.subs.Forms = forms, forms
	e.formConfigRow()
	secret, _ := e.issueToken(e.member, "命令行", "uploads.write")
	var abort atomic.Bool
	ts := cliServer(t, e, &abort)
	c, _ := cli.New(ts.URL, secret, ts.Client())
	ctx := context.Background()
	dir := t.TempDir()
	writeTree(t, dir, map[string][]byte{"包.zip": zipData(t), "宣传图/迭代ICON.png": pngData(t, 992, 558), "简介.md": []byte("**齿轮** 工坊"),
		"宣传图-电脑版/好友动态.png": pngData(t, 160, 90), "info-pc.md": []byte("电脑版 **介绍**")})
	on := true
	scan, err := localpack.ScanFolder(ctx, c, localpack.ScanParams{Dir: dir, AccountID: 1, Platform: "pe", Kind: "new", SyncPC: &on})
	if err != nil || len(scan.Missing) != 0 {
		t.Fatalf("scan：%+v %v", scan.Missing, err)
	}
	sub, err := localpack.CreateDraft(ctx, c, localpack.CreateParams{Account: "账号 1", Platform: "pe", Kind: "new"})
	if err != nil || sub.Options != nil && sub.Options.PC == nil {
		t.Fatal(err)
	}
	full, _ := c.Get(ctx, sub.ID)
	if full.Options == nil || full.Options.PC == nil || full.Options.PC.Status != "ready" || len(full.Options.PC.Slots) != 1 || !full.Options.PC.Slots[0].RequiredInferred {
		t.Fatalf("options.pc：%+v", full.Options)
	}
	sub, err = localpack.SetFields(ctx, c, sub.ID, localpack.SetParams{Dir: dir, Fields: map[string]string{"item_name": "齿轮工坊", "info": "@简介.md",
		"sub_type": "6", "mod_second_type": "202", "mod_version": "2.7", "label_type_list": "[106,209]", "price": "free", "sync_pc": "true",
		"pc_item_name": "齿轮工坊PC", "pc_sub_type": "35", "pc_tags": "[88]", "pc_brief": "电脑版简介", "pc_info": "@info-pc.md"}})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(sub.Blockers, "pc_required_images") || sub.BlockerDetails["pc_required_images"] != "未上传：电脑版好友动态" {
		t.Fatalf("没传电脑版图：%v %v", sub.Blockers, sub.BlockerDetails)
	}
	eng := &localpack.Engine{Client: c, TaskDir: t.TempDir()}
	scan2, _ := localpack.Scan(dir, localpack.ScanOptions{Slots: full.Slots, SlotsKnown: true, PCSlots: full.Options.PC.Slots, SyncPC: true})
	task, err := eng.NewTask(scan2, sub.ID, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if done, err := eng.Run(ctx, task.ID); err != nil || done.State != localpack.TaskDone {
		t.Fatalf("上传：%+v %v", done, err)
	}
	chk, err := localpack.Check(ctx, c, sub.ID)
	if err != nil || len(chk.Submission.Blockers) != 0 {
		t.Fatalf("status：%v %v", chk.Submission.Blockers, err)
	}
	if s, err := localpack.Act(ctx, c, sub.ID, "submit", 0); err != nil || s.State != "pending" {
		t.Fatalf("submit：%+v %v", s, err)
	}
}
