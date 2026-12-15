package api

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"net/http"
	"strings"
	"testing"
	"time"

	"arris/internal/promotions"
)

func digestHex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// pngIHDR 是只有文件头、IHDR、一段空 IDAT 和 IEND 的 PNG：只为让文件头检查挡住，不会走到解码。
func pngIHDR(w, h uint32, depth, colorType, interlace byte) []byte {
	ihdr := binary.BigEndian.AppendUint32(nil, w)
	ihdr = binary.BigEndian.AppendUint32(ihdr, h)
	ihdr = append(ihdr, depth, colorType, 0, 0, interlace)
	out := append([]byte("\x89PNG\r\n\x1a\n"), pngChunk("IHDR", ihdr)...)
	return append(append(out, pngChunk("IDAT", []byte{0})...), pngChunk("IEND", nil)...)
}

// jpegSOF 是只有 SOI、JFIF、一个帧头（sof：0xC0 基线、0xC2 渐进）和 EOI 的 JPEG，三个分量都不抽样（4:4:4）。
func jpegSOF(w, h uint16, sof byte) []byte {
	seg := []byte{8, byte(h >> 8), byte(h), byte(w >> 8), byte(w), 3, 1, 0x11, 0, 2, 0x11, 1, 3, 0x11, 1}
	jfif := []byte{0xFF, 0xE0, 0, 16, 'J', 'F', 'I', 'F', 0, 1, 1, 0, 0, 1, 0, 1, 0, 0} // 有 JFIF 时读宽高读到帧头就停
	out := append([]byte{0xFF, 0xD8}, jfif...)
	out = append(out, 0xFF, sof, 0, byte(len(seg)+2))
	return append(append(out, seg...), 0xFF, 0xD9)
}

// exifJPEG 是一张 w×h 的彩色 JPEG：SOI 之后插一段带 GPS-SECRET 的 EXIF（APP1），文件末尾附加 TRAILER-SECRET。
func exifJPEG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			img.Set(x, y, color.RGBA{uint8(x), uint8(y), 90, 255})
		}
	}
	var b bytes.Buffer
	if err := jpeg.Encode(&b, img, &jpeg.Options{Quality: 90}); err != nil {
		t.Fatal(err)
	}
	exif := append([]byte("Exif\x00\x00"), "GPS-SECRET 0.0N 0.0E"...)
	app1 := append([]byte{0xFF, 0xE1, byte((len(exif) + 2) >> 8), byte(len(exif) + 2)}, exif...)
	raw := b.Bytes()
	return append(append(append(append([]byte(nil), raw[:2]...), app1...), raw[2:]...), "TRAILER-SECRET"...)
}

// 原图上限只看文件头：长边、总像素、按位深和编码方式估出来的解码分配，超了 422，不解码。
func TestPromotionImageLimits(t *testing.T) {
	h := promotionHarness(t)
	c := h.loggedIn(h.makeUser("limits", userOpts{nodes: []string{"promotions.materials.all"}}))
	const path = "/api/promotions/91/materials/81"
	input := promotions.SaveInput{ItemID: promoItem, ImageAction: "replace", Draft: promotions.Draft{Mode: "rotate"}}
	for _, tc := range []struct {
		name string
		data []byte
		want string
	}{
		{"wide.png", pngIHDR(4097, 100, 8, 6, 0), "长边不能超过 4096"},
		{"many.png", pngIHDR(4096, 2049, 8, 6, 0), "不能超过 838 万像素"},
		{"deep.png", pngIHDR(3000, 2000, 16, 6, 1), "16 位、隔行扫描"},
		{"progressive.jpg", jpegSOF(4096, 2048, 0xC2), "渐进式"},
	} {
		body := c.saveMaterial(path, input, tc.name, tc.data).wantError(http.StatusUnprocessableEntity, "bad_promotion_image")
		if !strings.Contains(body.Detail, tc.want) {
			t.Errorf("%s：%s", tc.name, body.Detail)
		}
	}
	if h.count(`SELECT COUNT(*) FROM promotion_images`) != 0 {
		t.Fatal("挡下来的图不该进库")
	}
	// 预算以内的 16 位 PNG 照收，存下的工作图和成图都是 8 位。
	deep := image.NewNRGBA64(image.Rect(0, 0, 2000, 1000))
	for y := range 1000 {
		for x := range 2000 {
			deep.SetNRGBA64(x, y, color.NRGBA64{uint16(x * 32), uint16(y * 64), 0x8000, 0xFFFF})
		}
	}
	var b bytes.Buffer
	if err := png.Encode(&b, deep); err != nil {
		t.Fatal(err)
	}
	if b.Bytes()[24] != 16 {
		t.Fatal("测试图应是 16 位")
	}
	var m promotions.Material
	c.saveMaterial(path, input, "deep.png", b.Bytes()).wantStatus(200).decode(&m)
	if m.Source.Width != 1880 || m.Source.Height != 940 || m.Image.Width != 940 {
		t.Fatal(m.Source, m.Image)
	}
	for _, sha := range []string{m.Image.SHA256, m.Source.SHA256} {
		var data []byte
		if err := h.conn.QueryRow(`SELECT data FROM promotion_images WHERE sha256=? AND normalized=1`, sha).Scan(&data); err != nil || data[24] != 8 {
			t.Fatal("存下的图应是 8 位", err)
		}
	}
}

// 图片处理排不上（这里把唯一的位子占住）：等一小会儿还排不上就 503 busy，带 Retry-After；位子空出来就能保存。
func TestPromotionImageBusy(t *testing.T) {
	h := promotionHarness(t)
	c := h.loggedIn(h.makeUser("busy", userOpts{nodes: []string{"promotions.materials.all"}}))
	gate := promotions.NewImageGate(1, 20*time.Millisecond)
	h.srv.deps.Promotions.Images = gate
	release, err := gate.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	const path = "/api/promotions/91/materials/81"
	input := promotions.SaveInput{ItemID: promoItem, ImageAction: "replace", Draft: promotions.Draft{Mode: "rotate"}}
	res := c.saveMaterial(path, input, "图.png", brandPNG(t, 940, 450))
	if body := res.wantError(http.StatusServiceUnavailable, "busy"); body.Detail != "服务器正忙，请稍后再试" || res.header.Get("Retry-After") != "2" {
		t.Fatal(body, res.header)
	}
	if h.count(`SELECT COUNT(*) FROM promotion_materials`) != 0 {
		t.Fatal("没处理的保存不该落库")
	}
	release()
	c.saveMaterial(path, input, "图.png", brandPNG(t, 940, 450)).wantStatus(200)
}

// 上传给网易的一律是平台重新编码的成图：JPEG 的 EXIF（APP1）、附加在文件后面的字节都不在（假网易逐次检查 GPS-SECRET、
// TRAILER-SECRET、META-SECRET）。核对单只给成图的 SHA-256，图另取，带 v 时长期缓存。
func TestPromotionUploadIsReencoded(t *testing.T) {
	f, u, c := newPromotionNetwork(t, "ok")
	h := f.h
	author := h.loggedIn(h.makeUser("jpeg-author", userOpts{nodes: []string{"promotions.materials.all"}}))
	const path = "/api/promotions/91/materials/81"
	var old promotions.Material
	author.get(path).wantStatus(200).decode(&old)
	in := promotions.SaveInput{Version: old.Version, ItemID: old.ItemID, Draft: old.Draft, ImageAction: "replace"}
	var saved promotions.Material
	author.saveMaterial(path, in, "宣传.jpg", exifJPEG(t, 1000, 479)).wantStatus(200).decode(&saved)
	if saved.Image.Format != "jpeg" || saved.Image.Width != 940 || saved.Version != 2 {
		t.Fatal(saved.Image)
	}
	if h.count(`SELECT COUNT(*) FROM promotion_images WHERE instr(data, 'GPS-SECRET')>0 OR instr(data, 'TRAILER-SECRET')>0`) != 0 {
		t.Fatal("库里存了原文件的 EXIF 或附加数据")
	}
	if err := h.conn.QueryRow("SELECT data FROM promotion_images WHERE sha256=?", saved.Image.SHA256).Scan(&f.image); err != nil {
		t.Fatal(err)
	}
	f.format = "jpeg"
	review := c.get(singlePath + "/review?component_id=81&version=2&start_time=1797782400").wantStatus(200)
	var v promotions.Review
	review.decode(&v)
	if v.ImageSHA256 != saved.Image.SHA256 || bytes.Contains(review.body, []byte("image_base64")) || len(review.body) > 4096 {
		t.Fatal("核对单只带成图的 SHA-256，不带图片本身")
	}
	img := c.get(singlePath + "/image?component_id=81&version=2&v=" + v.ImageSHA256[:12]).wantStatus(200)
	if !bytes.Equal(img.body, f.image) || img.header.Get("Content-Type") != "image/jpeg" ||
		img.header.Get("Cache-Control") != "private, max-age=31536000, immutable" {
		t.Fatal(img.header)
	}
	author.get(singlePath+"/image?component_id=81&version=2").wantError(http.StatusForbidden, "forbidden") // 要申请权限
	c.reauth(u)
	c.post(singlePath, approveReview(v)).wantStatus(200)
	waitPromotion(t, c, "done")
	sent := f.uploaded.Load()
	if sent == nil || !bytes.Equal(*sent, f.image) {
		t.Fatal("上传的不是库里的成图")
	}
}

// 迁移 0050 之前原样存下的图（normalized=0）：给浏览器看、传给网易之前都重新编码成 940×450，原文件的文字块和附加数据不出去。
func TestPromotionLegacyImageReencoded(t *testing.T) {
	f, u, c := newPromotionNetwork(t, "ok")
	h := f.h
	legacy := append(brandPNG(t, 1880, 900), "TRAILER-SECRET"...) // brandPNG 自带 META-SECRET 文字块
	sum := digestHex(legacy)
	for _, q := range []string{
		`INSERT INTO promotion_images(sha256,format,width,height,size,data,created_at) VALUES(?,'png',1880,900,?,?,0)`,
		`UPDATE promotion_materials SET image_sha256=?, source_sha256=NULL, crop=NULL WHERE component_id=81 AND version=1`,
	} {
		args := []any{sum}
		if strings.HasPrefix(q, "INSERT") {
			args = append(args, len(legacy), legacy)
		}
		if _, err := h.conn.Exec(q, args...); err != nil {
			t.Fatal(err)
		}
	}
	author := h.loggedIn(h.makeUser("legacy-author", userOpts{nodes: []string{"promotions.materials.all"}}))
	for _, p := range []string{"/api/promotions/91/materials/81/image?version=1", "/api/promotions/91/materials/81/image?version=1&original=true"} {
		res := author.get(p).wantStatus(200)
		out, err := png.Decode(bytes.NewReader(res.body))
		if err != nil || out.Bounds().Dx() != 940 || out.Bounds().Dy() != 450 || bytes.Contains(res.body, []byte("SECRET")) {
			t.Fatal(p, err)
		}
	}
	f.image = nil // 重新编码出来的字节库里没有：只看尺寸和有没有带出原文件的东西
	v := applicationReview(t, c, reviewPath)
	c.reauth(u)
	c.post(singlePath, approveReview(v)).wantStatus(200)
	waitPromotion(t, c, "done")
	sent := f.uploaded.Load()
	if sent == nil {
		t.Fatal("没有上传")
	}
	out, err := png.Decode(bytes.NewReader(*sent))
	if err != nil || out.Bounds().Dx() != 940 || out.Bounds().Dy() != 450 || bytes.Equal(*sent, legacy) {
		t.Fatal("旧图应重新编码成 940×450 再上传", err)
	}
}
