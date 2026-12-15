package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"image/png"
	"mime/multipart"
	"net/http"
	"strings"
	"testing"

	"arris/internal/apperr"
	"arris/internal/db"
	"arris/internal/iam"
	"arris/internal/promotions"
)

func promotionHarness(t *testing.T) *harness {
	h := newHarness(t)
	for _, q := range []string{
		`INSERT INTO netease_accounts(id,label,is_active,netease_user_id,created_at,updated_at) VALUES(91,'甲',1,'a',0,0),(92,'乙',1,'b',0,0),(93,'停用',0,'c',0,0)`,
		`INSERT INTO members(id,name,created_at,updated_at) VALUES(71,'负责人',1,1),(72,'其他人',1,1)`,
		`INSERT INTO components(id,account_id,item_id,name,owner_member_id,created_at,updated_at)
		 VALUES(81,91,'4600000000000000001','同名',71,0,0),(82,91,'4600000000000000002','同名',72,0,0),(83,92,'4600000000000000003','第三件',72,0,0)`,
		`INSERT INTO listings(component_id,account_id,platform,item_id,status,first_seen_at,last_seen_at)
		 VALUES(81,91,'pe','4600000000000000001','online',0,0),(81,91,'pc','5600000000000000001','online',0,0),
		 (82,91,'pe','4600000000000000002','online',0,0),(83,92,'pe','4600000000000000003','online',0,0)`,
	} {
		if _, err := h.conn.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	return h
}

func (c *client) saveMaterial(path string, form any, name string, data []byte) *response {
	t := c.h.t
	t.Helper()
	buf := new(bytes.Buffer)
	w := multipart.NewWriter(buf)
	raw, err := json.Marshal(form)
	if err != nil {
		t.Fatal(err)
	}
	if err := w.WriteField("material", string(raw)); err != nil {
		t.Fatal(err)
	}
	if name != "" {
		p, err := w.CreateFormFile("image", name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = p.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return c.do(http.MethodPut, path, buf.Bytes(), func(r *http.Request) { r.Header.Set("Content-Type", w.FormDataContentType()) })
}

func TestPromotionMaterialsScopeAndVersions(t *testing.T) {
	h := promotionHarness(t)
	owner := h.makeUser("owner", userOpts{nodes: []string{"promotions.materials.own"}, member: 71, totp: true})
	c := h.loggedIn(owner)
	other := h.loggedIn(h.makeUser("peer", userOpts{nodes: []string{"promotions.materials.own"}, member: 72}))
	empty := h.loggedIn(h.makeUser("noMember", userOpts{nodes: []string{"promotions.materials.own"}}))
	view := h.loggedIn(h.makeUser("viewer", userOpts{nodes: []string{"promotions.view"}}))
	admin := h.loggedIn(h.makeUser("all", userOpts{nodes: []string{"promotions.materials.all", "promotions.view"}}))
	const base = "/api/promotions/91"
	const materials = base + "/materials"
	const path = materials + "/81"
	var acc []promotions.Account
	c.get("/api/promotions/accounts").wantStatus(200).decode(&acc)
	if len(acc) != 1 || acc[0].ID != 91 {
		t.Fatal(acc)
	}
	empty.get("/api/promotions/accounts").wantStatus(200).decode(&acc)
	if len(acc) != 0 {
		t.Fatal(acc)
	}
	var list []promotions.MaterialSummary
	c.get(materials).wantStatus(200).decode(&list)
	if len(list) != 1 || list[0].ComponentID != 81 || list[0].Version != 0 || list[0].Missing == nil {
		t.Fatal(list)
	}
	admin.get(materials).wantStatus(200).decode(&list)
	if len(list) != 2 {
		t.Fatal(list)
	}
	c.get(base).wantError(403, "forbidden")
	secret, _ := h.issueToken(owner, "命令行", iam.ScopeUploadsWrite)
	for _, p := range []string{path, path + "/image"} {
		view.get(p).wantError(403, "forbidden")
		empty.get(p).wantError(404, "not_found")
		other.get(p).wantError(404, "not_found")
		h.bearer(secret).get(p).wantError(403, "token_not_allowed")
	}
	c.get("/api/promotions/92/materials/81").wantError(404, "not_found")
	var m promotions.Material
	c.get(path).wantStatus(200).decode(&m)
	if m.Version != 0 || m.Mode != "off" || m.ItemID != "4600000000000000001" || m.Overrides == nil {
		t.Fatal(m)
	}
	input := promotions.SaveInput{ItemID: m.ItemID, ImageAction: "replace", Draft: promotions.Draft{Mode: "rotate", ImageConfirmed: true, Regular: true,
		Feature: " \r\n  SECRET特色   \n\n 第二段 ", Activity: "活动", Update: "更新", Overrides: []promotions.WeekText{{Week: "2026-12-28", Activity: "限定联动", Update: "跨年更新"}}}}
	file := brandPNG(t, 940, 450)
	// 超过小 JSON 的默认上限，接口单独放宽。附加字节不会进入给浏览器的预览。
	file = append(file, bytes.Repeat([]byte("X"), 1<<20)...)
	other.saveMaterial(path, input, "图.png", file).wantError(404, "not_found")
	h.bearer(secret).saveMaterial(path, input, "图.png", file).wantError(403, "token_not_allowed")
	c.saveMaterial(path, input, "宣传图.PNG", file).wantStatus(200).decode(&m)
	if m.Version != 1 || m.Image == nil || m.Image.Width != 940 || m.Image.Height != 450 || m.Image.Size >= len(file) || m.Feature != "SECRET特色\n第二段" ||
		!m.ImageConfirmed || len(m.Overrides) != 1 {
		t.Fatal(m)
	}
	// 库里存的是平台重新编码的图：上传文件里的文字块和附加在后面的 1 MiB 都不在。
	if h.count(`SELECT COUNT(*) FROM promotion_images WHERE instr(data, 'META-SECRET')>0 OR instr(data, 'XXXXXXXX')>0`) != 0 {
		t.Fatal("库里存了原文件的元数据或附加数据")
	}
	res := c.get(path + "/image?version=1").wantStatus(200)
	if res.header.Get("Content-Type") != "image/png" || !strings.Contains(res.header.Get("Cache-Control"), "no-store") || res.header.Get("X-Content-Type-Options") != "nosniff" || bytes.Contains(res.body, []byte("SECRET")) {
		t.Fatal(res.header)
	}
	if im, err := png.Decode(bytes.NewReader(res.body)); err != nil || im.Bounds().Dx() != 940 {
		t.Fatal(err)
	}
	// 带版本号的地址长期缓存（private），ETag 对得上回 304；版本号对不上照常给图、不缓存。
	tag := m.Image.SHA256[:12]
	res = c.get(path + "/image?version=1&v=" + tag).wantStatus(200)
	if res.header.Get("Cache-Control") != "private, max-age=31536000, immutable" || res.header.Get("ETag") != `"`+tag+`"` || len(res.body) != m.Image.Size {
		t.Fatal(res.header)
	}
	res = c.do(http.MethodGet, path+"/image?version=1&v="+tag, nil, func(r *http.Request) { r.Header.Set("If-None-Match", `"`+tag+`"`) }).wantStatus(304)
	if len(res.body) != 0 {
		t.Fatal("304 不该带图")
	}
	if res = c.get(path + "/image?version=1&v=000000000000").wantStatus(200); !strings.Contains(res.header.Get("Cache-Control"), "no-store") {
		t.Fatal(res.header)
	}
	other.get(path+"/image?version=1").wantError(404, "not_found")
	c.saveMaterial(path, input, "宣传图.PNG", file).wantError(409, "promotion_conflict")
	input.Version = 1
	input.Feature = "新版"
	input.ImageAction = "keep"
	admin.saveMaterial(path, input, "", nil).wantStatus(200).decode(&m)
	if m.Version != 2 || m.Feature != "新版" || m.Image == nil {
		t.Fatal(m)
	}
	input.Version = 2
	input.ImageAction = "remove"
	input.ImageConfirmed = false
	admin.saveMaterial(path, input, "", nil).wantStatus(200)
	c.get(path+"/image").wantError(404, "not_found")
	c.get(path + "?version=1").wantStatus(200).decode(&m)
	if m.Version != 1 || m.Feature != "SECRET特色\n第二段" || m.Image == nil {
		t.Fatal(m)
	}
	input.Version = 3
	input.ImageAction = "keep"
	input.ImageVersion = 1
	admin.saveMaterial(path, input, "", nil).wantStatus(200).decode(&m)
	if m.Version != 4 || m.Image == nil {
		t.Fatal(m)
	}
	if h.count(`SELECT COUNT(*) FROM promotion_images`) != 1 ||
		h.count(`SELECT COUNT(*) FROM promotion_materials`) != 4 ||
		h.count(`SELECT COUNT(*) FROM audit_log WHERE action='promotions.material_saved' AND target='81'`) != 4 ||
		h.count(`SELECT COUNT(*) FROM audit_log WHERE detail LIKE '%SECRET%' OR detail LIKE '%联动%'`) != 0 {
		t.Fatal("审计、去重或版本数量不对")
	}
	// 编辑时换了负责人。历史图和旧页面提交都不能越权。
	if _, err := h.conn.Exec(`UPDATE components SET owner_member_id=72 WHERE id=81`); err != nil {
		t.Fatal(err)
	}
	c.get(path+"/image?version=1").wantError(404, "not_found")
	c.saveMaterial(path, input, "", nil).wantError(404, "not_found")
	other.get(path).wantStatus(200)
}

func TestPromotionMaterialAtomicity(t *testing.T) {
	h := promotionHarness(t)
	user := h.makeUser("editor", userOpts{nodes: []string{"promotions.materials.all"}})
	actor := promotions.Editor{UserID: user.ID, All: true}
	store := *h.srv.deps.Promotions
	auditFailed := errors.New("模拟审计失败")
	store.Audit = func(context.Context, db.Querier, string, string, any) error { return auditFailed }
	input := promotions.SaveInput{ItemID: "4600000000000000001", ImageAction: "replace", Draft: promotions.Draft{Mode: "rotate"}}
	file := &promotions.Upload{Name: "banner.png", Data: brandPNG(t, 940, 450)}
	ctx := t.Context()
	if m, err := store.Save(ctx, actor, 91, 81, input, file); !errors.Is(err, auditFailed) || m != nil {
		t.Fatal(m, err)
	}
	rule := promotions.Rule{WeeklyCap: 4, LeadWeeks: 2, Weekday: 1, RunTime: "09:30"}
	if _, err := store.SaveRule(ctx, actor, 91, rule); !errors.Is(err, auditFailed) {
		t.Fatal(err)
	}
	if h.count("SELECT COUNT(*) FROM promotion_images") != 0 || h.count("SELECT COUNT(*) FROM promotion_materials") != 0 ||
		h.count("SELECT COUNT(*) FROM promotion_rules") != 0 {
		t.Fatal("审计失败时应该回滚图片、素材和规则")
	}

	// 两份编辑器同时基于版本 0 提交，最多一个版本写入，另一个明确报告冲突。
	store.Audit = h.srv.deps.Promotions.Audit
	start := make(chan struct{})
	done := make(chan error, 2)
	for _, feature := range []string{"第一份", "第二份"} {
		go func() {
			in := input
			in.Feature = feature
			<-start
			_, err := store.Save(ctx, actor, 91, 81, in, file)
			done <- err
		}()
	}
	close(start)
	var saved, conflicts int
	for range 2 {
		err := <-done
		if e, ok := apperr.As(err); ok && e.Code == "promotion_conflict" {
			conflicts++
		} else if err == nil {
			saved++
		} else {
			t.Error(err)
		}
	}
	if saved != 1 || conflicts != 1 || h.count("SELECT COUNT(*) FROM promotion_materials") != 1 ||
		h.count("SELECT COUNT(*) FROM promotion_images") != 1 || h.count(`SELECT COUNT(*) FROM audit_log WHERE action='promotions.material_saved'`) != 1 {
		t.Fatalf("保存成功 %d，版本冲突 %d", saved, conflicts)
	}
}

func TestPromotionMaterialValidationAndRules(t *testing.T) {
	h := promotionHarness(t)
	cl := h.loggedIn(h.makeUser("allmat", userOpts{nodes: []string{"promotions.materials.all", "promotions.view"}}))
	owner := h.loggedIn(h.makeUser("owner", userOpts{nodes: []string{"promotions.materials.own"}, member: 71}))
	const path = "/api/promotions/91/materials/81"
	input := promotions.SaveInput{ItemID: "4600000000000000001", ImageAction: "replace", Draft: promotions.Draft{Mode: "priority"}}
	for _, tc := range []struct {
		name string
		data []byte
	}{
		{"wrong.png", brandPNG(t, 1, 5)}, {"bad.png", pngHeaderOnly(940, 450, []byte("not-image"))},
		{"disguised.png", brandJPEG(t, 940, 450)}, {"logo.gif", brandGIF(t)}, {"empty.png", nil},
	} {
		cl.saveMaterial(path, input, tc.name, tc.data).wantStatus(http.StatusUnprocessableEntity)
	}
	cl.saveMaterial(path, input, "big.png", make([]byte, promotions.MaxImageBytes+1)).wantError(413, "body_too_large")
	input.ImageAction = "keep"
	cl.saveMaterial(path, input, "extra.png", []byte("img")).wantStatus(400)
	cl.do(http.MethodPut, path, input).wantStatus(400)
	cl.saveMaterial(path, map[string]any{"mode": "priority", "surprise": 3}, "", nil).wantStatus(400)
	for _, adjust := range []func(*promotions.SaveInput){
		func(i *promotions.SaveInput) { i.ValidFrom = "2026-01-01" },
		func(i *promotions.SaveInput) { i.ValidFrom = "2026-12-20"; i.ValidUntil = "2026-12-19" },
		func(i *promotions.SaveInput) { i.Mode = "bad" },
		func(i *promotions.SaveInput) { i.Feature = strings.Repeat("字", 2001) },
		func(i *promotions.SaveInput) { i.Activity = "一\u200b二" },
		func(i *promotions.SaveInput) { i.Overrides = []promotions.WeekText{{Week: "2026-12-22"}} },
		func(i *promotions.SaveInput) {
			i.Overrides = []promotions.WeekText{{Week: "2026-12-21"}, {Week: "2026-12-21"}}
		},
		func(i *promotions.SaveInput) { i.ImageVersion = 10 },
		func(i *promotions.SaveInput) { i.ImageConfirmed = true },
	} {
		i := input
		adjust(&i)
		cl.saveMaterial(path, i, "", nil).wantStatus(400)
	}
	if h.count(`SELECT COUNT(*) FROM promotion_materials`) != 0 || h.count(`SELECT COUNT(*) FROM promotion_images`) != 0 {
		t.Fatal("无效素材写入了数据库")
	}
	// 不完整的资料可以保存为草稿。
	cl.saveMaterial(path, input, "", nil).wantStatus(200)
	input.Version = 1
	input.ImageAction = "replace"
	cl.saveMaterial(path, input, "logo.JPEG", brandJPEG(t, 940, 450)).wantStatus(200)
	cl.get(path + "/image").wantStatus(200)
	const rules = "/api/promotions/91/rule"
	r := promotions.Rule{WeeklyCap: 3, LeadWeeks: 2, Weekday: 4, RunTime: "08:30"}
	owner.do(http.MethodPut, rules, r).wantError(403, "forbidden")
	var got promotions.Rule
	cl.do(http.MethodPut, rules, r).wantStatus(200).decode(&got)
	if got.Version != 1 || got.WeeklyCap != 3 || got.Weekday != 4 {
		t.Fatal(got)
	}
	cl.do(http.MethodPut, rules, r).wantError(409, "promotion_conflict")
	got.WeeklyCap = 6
	cl.do(http.MethodPut, rules, got).wantStatus(400)
	got.WeeklyCap = 4
	got.RunTime = "24:00"
	cl.do(http.MethodPut, rules, got).wantStatus(400)
	cl.do(http.MethodPut, "/api/promotions/93/rule", r).wantError(409, "netease_unavailable")
	if h.count(`SELECT COUNT(*) FROM audit_log WHERE action='promotions.rule_saved'`) != 1 {
		t.Fatal("缺审计")
	}
}
