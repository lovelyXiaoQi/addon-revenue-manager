package api

import (
	"bytes"
	"image/png"
	"strings"
	"testing"
	"time"

	"arris/internal/promotions"
)

// L2：被新版本取代满 30 天的旧版本放掉源图（成图不动），没人引用、存进来满 30 天的图删掉；还在申请里、每周授权里的版本，
// 别的版本还引用着的图，刚存的图，都不动。
func TestPromotionImagePrune(t *testing.T) {
	h := promotionHarness(t)
	user := h.makeUser("prune", userOpts{nodes: []string{"promotions.materials.all"}})
	store := h.srv.deps.Promotions
	ed := promotions.Editor{UserID: user.ID, All: true}
	ctx := t.Context()
	save := func(version int64, action string, file []byte) promotions.Material {
		t.Helper()
		in := promotions.SaveInput{Version: version, ItemID: promoItem, ImageAction: action, Draft: promotions.Draft{Mode: "rotate", Feature: "第" + string(rune('0'+version)) + "版"}}
		var up *promotions.Upload
		if file != nil {
			up = &promotions.Upload{Name: "图.png", Data: file}
		}
		m, err := store.Save(ctx, ed, 91, 81, in, up)
		if err != nil {
			t.Fatal(err)
		}
		h.clock.Advance(24 * time.Hour)
		return *m
	}
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := h.conn.Exec(q, args...); err != nil {
			t.Fatal(err)
		}
	}
	v1 := save(0, "replace", brandPNG(t, 992, 558))
	v2 := save(1, "replace", brandPNG(t, 1200, 600))
	save(2, "keep", nil) // 只改文案：和 v2 用同一张源图、成图
	// 一张没人引用的旧图、一张没人引用的新图（刚存进来）。
	orphan := func(tag string, at int64) {
		data := []byte(tag)
		exec(`INSERT INTO promotion_images(sha256,format,width,height,size,data,created_at,normalized) VALUES(?,'png',940,450,?,?,?,1)`,
			digestHex(data), len(data), data, at)
	}
	orphan("old-orphan", h.clock.Now().Unix())
	h.clock.Advance(40 * 24 * time.Hour)
	orphan("new-orphan", h.clock.Now().Unix())
	// v1 还在一笔没了结的申请里、在每周授权里：先不放。
	dev := strings.Repeat("d", 64)
	exec(`INSERT INTO promotion_applications(id,account_id,developer,component_id,version,item_id,item_name,start_time,rule_version,fingerprint,baseline_ids,state,recent,expires_at,created_at,updated_at)
		VALUES(?,91,?,81,1,?,'同名',1797782400,0,?,'[]','unknown',0,1,1,1)`, strings.Repeat("a", 32), dev, promoItem, dev)
	exec(`INSERT INTO promotion_schedules(account_id,revision,developer,enabled,rule_version,end_time,through_day,materials,approved_at,updated_at)
		VALUES(91,1,?,0,0,'18:00','2027-01-10','[{"component_id":81,"version":1}]',1,1)`, dev)
	st, err := store.PruneImages(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// v2 的源图引用放掉了，但 v3 还引用着同一张：图留着。删掉的只有旧的孤图。
	if st.Released != 1 || st.Deleted != 1 || h.count(`SELECT COUNT(*) FROM promotion_images WHERE sha256=?`, digestHex([]byte("old-orphan"))) != 0 ||
		h.count(`SELECT COUNT(*) FROM promotion_images WHERE sha256=?`, digestHex([]byte("new-orphan"))) != 1 ||
		h.count(`SELECT COUNT(*) FROM promotion_materials WHERE version=1 AND source_sha256 IS NOT NULL`) != 1 ||
		h.count(`SELECT COUNT(*) FROM promotion_materials WHERE version=2 AND source_sha256 IS NULL AND crop IS NULL`) != 1 ||
		h.count(`SELECT COUNT(*) FROM promotion_images WHERE sha256=?`, v2.Source.SHA256) != 1 {
		t.Fatal(st)
	}
	exec(`UPDATE promotion_applications SET state='done', remote_id='r1'`)
	if st, err = store.PruneImages(ctx); err != nil || st.Released != 0 {
		t.Fatal("还在每周授权里的版本不放", st, err)
	}
	exec(`DELETE FROM promotion_schedules`)
	if st, err = store.PruneImages(ctx); err != nil || st.Released != 1 || st.Deleted != 1 {
		t.Fatal(st, err)
	}
	// v1 的源图没人引用了、删了；成图都在，历史版本照样能看、能从成图重新裁剪。
	if h.count(`SELECT COUNT(*) FROM promotion_images WHERE sha256=?`, v1.Source.SHA256) != 0 ||
		h.count(`SELECT COUNT(*) FROM promotion_images WHERE sha256 IN (?,?)`, v1.Image.SHA256, v2.Image.SHA256) != 2 {
		t.Fatal("源图该删、成图该留")
	}
	c := h.loggedIn(user) // 时钟已经往后拨了四十多天：这时候再登录
	res := c.get("/api/promotions/91/materials/81/image?version=1&original=true").wantStatus(200)
	if out, err := png.Decode(bytes.NewReader(res.body)); err != nil || out.Bounds().Dx() != 940 {
		t.Fatal("没有源图时给成图", err)
	}
	var m promotions.Material
	c.get("/api/promotions/91/materials/81?version=1").wantStatus(200).decode(&m)
	if m.Source != nil || m.Crop != nil || m.Image == nil || m.Image.SHA256 != v1.Image.SHA256 {
		t.Fatal(m)
	}
	in := promotions.SaveInput{Version: 3, ItemID: promoItem, ImageAction: "keep", ImageVersion: 1, Crop: &promotions.Crop{X: 0, Y: 0, Width: 470, Height: 225},
		Draft: promotions.Draft{Mode: "rotate"}}
	c.saveMaterial("/api/promotions/91/materials/81", in, "", nil).wantStatus(200).decode(&m)
	if m.Source == nil || m.Source.Width != 940 || m.Source.Height != 450 || m.Image.Width != 940 {
		t.Fatal("从成图重新裁剪", m.Source)
	}
}
