package api

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"testing"

	"arris/internal/promotions"
)

// 原图解码一次就缩成工作图存为源图（992×558 不用缩），成图一律是 940×450；重新裁剪按源图坐标、从源图裁。
func TestPromotionCropAndRestore(t *testing.T) {
	h := promotionHarness(t)
	c := h.loggedIn(h.makeUser("crop", userOpts{nodes: []string{"promotions.materials.all"}}))
	peer := h.loggedIn(h.makeUser("other", userOpts{nodes: []string{"promotions.materials.own"}, member: 72}))
	const path = "/api/promotions/91/materials/81"
	im := image.NewNRGBA(image.Rect(0, 0, 992, 558))
	for y := 0; y < 558; y++ {
		for x := 0; x < 992; x++ {
			im.SetNRGBA(x, y, color.NRGBA{uint8(y / 3), uint8(x / 4), 17, 255})
		}
	}
	var b bytes.Buffer
	if err := png.Encode(&b, im); err != nil {
		t.Fatal(err)
	}
	input := promotions.SaveInput{ItemID: promoItem, ImageAction: "replace", Draft: promotions.Draft{Mode: "rotate", ImageConfirmed: true}}
	var original promotions.Material
	c.saveMaterial(path, input, "图.png", b.Bytes()).wantStatus(200).decode(&original)
	if original.Source == nil || original.Source.Width != 992 || original.Source.Height != 558 || original.Crop == nil ||
		*original.Crop != (promotions.Crop{X: 0, Y: 41, Width: 992, Height: 475}) || original.Image.Width != 940 || original.Image.Height != 450 {
		t.Fatal(original)
	}
	// 成图是取景框缩放出来的，左上角的颜色和取景框左上角的差不到 2；源图逐像素一样。
	near := func(a, b color.Color) bool {
		x, y := color.NRGBAModel.Convert(a).(color.NRGBA), color.NRGBAModel.Convert(b).(color.NRGBA)
		d := func(p, q uint8) bool { return p-q <= 2 || q-p <= 2 }
		return d(x.R, y.R) && d(x.G, y.G) && d(x.B, y.B) && x.A == y.A
	}
	assertCrop := func(query string, width, height, x, y int) {
		t.Helper()
		out, err := png.Decode(bytes.NewReader(c.get(path + "/image" + query).wantStatus(200).body))
		if err != nil || out.Bounds().Dx() != width || out.Bounds().Dy() != height || !near(out.At(0, 0), im.At(x, y)) {
			t.Fatalf("画面不一致 %s %v", query, err)
		}
	}
	assertCrop("", 940, 450, 0, 41)
	assertCrop("?original=true", 992, 558, 0, 0)
	if out, _ := png.Decode(bytes.NewReader(c.get(path + "/image?original=true").body)); color.NRGBAModel.Convert(out.At(991, 557)) != im.At(991, 557) {
		t.Fatal("源图应逐像素不变")
	}
	peer.get(path + "/image?original=true").wantStatus(404)
	input.ImageAction = "keep"
	input.Version = 1
	for _, crop := range []promotions.Crop{{X: -1, Width: 940, Height: 450}, {X: 53, Width: 940, Height: 450}, {X: 1 << 50, Width: 940, Height: 450}, {Width: 940, Height: 280}, {}} {
		input.Crop = &crop
		c.saveMaterial(path, input, "", nil).wantStatus(422)
	}
	input.Crop = &promotions.Crop{X: 112, Y: 100, Width: 752, Height: 360}
	var cropped promotions.Material
	c.saveMaterial(path, input, "", nil).wantStatus(200).decode(&cropped)
	if *cropped.Crop != *input.Crop || cropped.Source.SHA256 != original.Source.SHA256 {
		t.Fatal("重新裁剪应沿用同一张源图、记下新的取景框", cropped.Crop)
	}
	assertCrop("", 940, 450, 112, 100)
	input.Version = 2
	input.Crop = nil
	input.Feature = "只改文案"
	c.saveMaterial(path, input, "", nil).wantStatus(200)
	assertCrop("?version=3", 940, 450, 112, 100)
	assertCrop("?version=3&original=true", 992, 558, 0, 0)
	input.Version = 3
	input.ImageVersion = 1
	c.saveMaterial(path, input, "", nil).wantStatus(200)
	assertCrop("", 940, 450, 0, 41)
	if h.count("select count(*) from promotion_images") != 3 || h.count("select count(*) from promotion_images where normalized=1") != 3 {
		t.Fatal("同一源图或裁剪结果被重复保存")
	}
	input.Version = 4
	input.ImageVersion = 0
	input.ImageAction = "replace"
	c.saveMaterial(path, input, "图.jpg", brandJPEG(t, 1880, 900)).wantStatus(200)
	var same promotions.Material
	c.get(path).wantStatus(200).decode(&same)
	if same.Crop == nil || *same.Crop != (promotions.Crop{Width: 1880, Height: 900}) || same.Source == nil || same.Source.Width != 1880 ||
		same.Source.Format != "jpeg" || same.Image.Width != 940 || same.Image.Height != 450 || same.Image.Format != "jpeg" {
		t.Fatal(same)
	}
}

// 大于工作尺寸的原图：解码后缩到取景框 1880 宽，换图时传的原图坐标的取景框按比例换算到工作图上。
func TestPromotionLargeOriginalScaledToWorkingSize(t *testing.T) {
	h := promotionHarness(t)
	c := h.loggedIn(h.makeUser("crop", userOpts{nodes: []string{"promotions.materials.all"}}))
	const path = "/api/promotions/91/materials/81"
	im := image.NewNRGBA(image.Rect(0, 0, 3760, 2115))
	for y := range 2115 {
		for x := range 3760 {
			c := color.NRGBA{R: 200, G: 40, B: 40, A: 255} // 左半红、右半蓝
			if x >= 1880 {
				c = color.NRGBA{R: 40, G: 40, B: 200, A: 255}
			}
			im.SetNRGBA(x, y, c)
		}
	}
	var b bytes.Buffer
	if err := png.Encode(&b, im); err != nil {
		t.Fatal(err)
	}
	// 取原图右半边里的一块：成图应是纯蓝。
	input := promotions.SaveInput{ItemID: promoItem, ImageAction: "replace", Crop: &promotions.Crop{X: 1960, Y: 400, Width: 1600, Height: 766},
		Draft: promotions.Draft{Mode: "rotate", ImageConfirmed: true}}
	var m promotions.Material
	c.saveMaterial(path, input, "大图.png", b.Bytes()).wantStatus(200).decode(&m)
	if m.Source.Width != 1880 || m.Source.Height != 1058 || m.Crop.Width != 800 || m.Crop.Height != 383 || m.Crop.X != 980 || m.Crop.Y != 200 {
		t.Fatal(m.Source, m.Crop)
	}
	out, err := png.Decode(bytes.NewReader(c.get(path + "/image").wantStatus(200).body))
	if err != nil || out.Bounds().Dx() != 940 {
		t.Fatal(err)
	}
	for _, p := range []image.Point{{0, 0}, {939, 449}, {470, 225}} {
		if got := color.NRGBAModel.Convert(out.At(p.X, p.Y)).(color.NRGBA); got.B < 190 || got.R > 50 {
			t.Fatal("取景框换算错了", p, got)
		}
	}
}
