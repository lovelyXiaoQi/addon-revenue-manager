package promotions

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"hash/crc32"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"math/rand/v2"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"arris/internal/apperr"
	"arris/internal/jpegscan/jpegscantest"
)

func chunk(typ string, data []byte) []byte {
	out := binary.BigEndian.AppendUint32(nil, uint32(len(data)))
	out = append(append(out, typ...), data...)
	return binary.BigEndian.AppendUint32(out, crc32.ChecksumIEEE(append([]byte(typ), data...)))
}

// headerPNG 是文件头、IHDR、可选的几个块、一段 IDAT：只给 readHeader 看。
func headerPNG(w, h uint32, depth, colorType, interlace byte, extra ...[]byte) []byte {
	ihdr := binary.BigEndian.AppendUint32(binary.BigEndian.AppendUint32(nil, w), h)
	out := append([]byte("\x89PNG\r\n\x1a\n"), chunk("IHDR", append(ihdr, depth, colorType, 0, 0, interlace))...)
	for _, e := range extra {
		out = append(out, e...)
	}
	return append(out, chunk("IDAT", []byte{0})...)
}

func encodePNG(t *testing.T, img image.Image) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// 文件头里的位深、颜色类型、隔行、透明色决定标准库解成什么图、占多少字节；JPEG 按采样因子和是否渐进式算。
func TestReadHeaderCost(t *testing.T) {
	trns := chunk("tRNS", []byte{0, 1})
	for _, tc := range []struct {
		name string
		data []byte
		cost int64
		note string
	}{
		{"8 位 RGBA", headerPNG(100, 50, 8, 6, 0), 4 * 5000, ""},
		{"8 位真彩", headerPNG(100, 50, 8, 2, 0), 4 * 5000, ""},
		{"8 位灰度", headerPNG(100, 50, 8, 0, 0), 5000, ""},
		{"8 位灰度带透明色", headerPNG(100, 50, 8, 0, 0, trns), 4 * 5000, ""},
		{"16 位灰度", headerPNG(100, 50, 16, 0, 0), 2 * 5000, "16 位"},
		{"16 位 RGBA", headerPNG(100, 50, 16, 6, 0), 8 * 5000, "16 位"},
		{"调色板", headerPNG(100, 50, 8, 3, 0, chunk("PLTE", []byte{0, 0, 0})), 5000, "带调色板"},
		{"隔行扫描", headerPNG(100, 50, 8, 6, 1), 2 * 4 * 5000, "隔行扫描"},
		{"16 位隔行", headerPNG(100, 50, 16, 2, 1), 2 * 8 * 5000, "16 位、隔行扫描"},
		{"APNG 只算默认图", headerPNG(100, 50, 8, 6, 0, chunk("acTL", make([]byte, 8))), 4 * 5000, ""},
	} {
		h, err := readHeader(tc.data, "png")
		if err != nil || h.width != 100 || h.height != 50 || h.cost != tc.cost || h.note != tc.note {
			t.Errorf("%s：%+v %v", tc.name, h, err)
		}
	}
	// 标准库的 JPEG 编码器是 4:2:0：Y 按 16×16 的 MCU 补齐，Cb、Cr 各四分之一。
	var b bytes.Buffer
	if err := jpeg.Encode(&b, image.NewRGBA(image.Rect(0, 0, 100, 50)), nil); err != nil {
		t.Fatal(err)
	}
	if h, err := readHeader(b.Bytes(), "jpeg"); err != nil || h.cost != 64*7*4*6 || h.note != "" {
		t.Errorf("基线 JPEG：%+v %v", h, err)
	}
	sof := func(marker byte, precision byte, comps ...byte) []byte {
		seg := append([]byte{precision, 0x08, 0x00, 0x10, 0x00, byte(len(comps))}, nil...)
		for i, f := range comps {
			seg = append(seg, byte(i+1), f, 0)
		}
		out := []byte{0xFF, 0xD8, 0xFF, 0xE1, 0, 6, 'E', 'x', 'i', 'f'} // 帧头之前的段照样跳过
		return append(append(out, 0xFF, marker, 0, byte(len(seg)+2)), seg...)
	}
	// 4096×2048，4:4:4 的三个分量：样本 3×4096×2048；渐进式另加每个样本 4 字节的系数。
	if h, err := readHeader(sof(0xC2, 8, 0x11, 0x11, 0x11), "jpeg"); err != nil || h.cost != 5*3*4096*2048 || h.note != "渐进式" {
		t.Errorf("渐进式：%+v %v", h, err)
	}
	if h, err := readHeader(sof(0xC0, 8, 0x11, 0x11, 0x11, 0x11), "jpeg"); err != nil || h.cost != 8*4096*2048 || h.note != "CMYK" {
		t.Errorf("CMYK：%+v %v", h, err)
	}
	for name, data := range map[string][]byte{
		"12 位":    sof(0xC1, 12, 0x11, 0x11, 0x11),
		"无损":      sof(0xC3, 8, 0x11),
		"截断":      sof(0xC0, 8, 0x11, 0x11, 0x11)[:12],
		"没有帧头":    {0xFF, 0xD8, 0xFF, 0xDA, 0, 2},
		"采样因子为 0": sof(0xC0, 8, 0x01),
	} {
		if _, err := readHeader(data, "jpeg"); err == nil {
			t.Errorf("%s 应当拒绝", name)
		}
	}
	for name, data := range map[string][]byte{
		"截断的 IHDR": headerPNG(1, 1, 8, 6, 0)[:20],
		"没有 IDAT":  headerPNG(1, 1, 8, 6, 0)[:33],
		"块长度越界":    append(headerPNG(1, 1, 8, 6, 0)[:33], 0x7F, 0, 0, 0, 't', 'E', 'X', 't'),
		"颜色类型不对":   headerPNG(1, 1, 8, 5, 0),
	} {
		if _, err := readHeader(data, "png"); err == nil {
			t.Errorf("%s 应当拒绝", name)
		}
	}
}

// 工作尺寸：94:45 的取景框不超过 1880 宽、总像素不超过 250 万，只缩不放。
func TestWorkSize(t *testing.T) {
	for _, tc := range []struct{ w, h, ww, wh int }{
		{940, 450, 940, 450}, {600, 300, 600, 300}, {1880, 900, 1880, 900},
		{3840, 2160, 1880, 1058}, {3760, 1800, 1880, 900}, {1080, 2400, 1061, 2357}, {4096, 4096, 1581, 1581},
	} {
		ww, wh := workSize(tc.w, tc.h)
		if ww != tc.ww || wh != tc.wh || centered(ww, wh).Width > workFrame || ww*wh > maxWorkPixels+tc.w+tc.h {
			t.Errorf("%d×%d → %d×%d", tc.w, tc.h, ww, wh)
		}
	}
	// 工作图再算一遍还是它自己：从工作图重新裁剪时不会再缩一遍。
	r := rand.New(rand.NewPCG(3, 4))
	for range 20000 {
		w, h := 1+r.IntN(4096), 1+r.IntN(4096)
		ww, wh := workSize(w, h)
		if w2, h2 := workSize(ww, wh); w2 != ww || h2 != wh {
			t.Fatalf("%d×%d → %d×%d → %d×%d", w, h, ww, wh, w2, h2)
		}
	}
}

// 原图坐标的取景框换算到工作图上以后，仍在图内、仍是 94:45（半个像素以内）。
func TestScaleFrameStaysValid(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	for range 5000 {
		w, h := 2+r.IntN(4095), 2+r.IntN(4095)
		full := centered(w, h)
		if !full.fits(w, h) {
			t.Fatalf("居中的取景框不合格：%d×%d %+v", w, h, full)
		}
		fw := max(2, full.Width-r.IntN(full.Width))
		c := Crop{Width: fw, Height: (fw*45 + 47) / 94}
		if c.Height < 1 || !(Crop{Width: c.Width, Height: c.Height}).fits(w, h) {
			continue
		}
		c.X, c.Y = r.IntN(w-c.Width+1), r.IntN(h-c.Height+1)
		ww, wh := workSize(w, h)
		if got := scaleFrame(c, w, h, ww, wh); !got.fits(ww, wh) {
			t.Fatalf("%d×%d %+v → %d×%d %+v", w, h, c, ww, wh, got)
		}
	}
}

// 缩放：纯色还是纯色；透明像素按预乘平均，不会把旁边的颜色拉暗；不透明的给 RGBA，带透明的给 NRGBA；原尺寸是逐像素拷贝。
func TestResample(t *testing.T) {
	solid := image.NewNRGBA(image.Rect(0, 0, 333, 211))
	for i := 0; i < len(solid.Pix); i += 4 {
		copy(solid.Pix[i:], []byte{10, 200, 30, 255})
	}
	out := resample(solid, solid.Bounds(), 94, 45)
	rgba, ok := out.(*image.RGBA)
	if !ok || rgba.Bounds().Dx() != 94 {
		t.Fatalf("%T", out)
	}
	for i := 0; i < len(rgba.Pix); i += 4 {
		if !bytes.Equal(rgba.Pix[i:i+4], []byte{10, 200, 30, 255}) {
			t.Fatal("纯色缩放后变了", rgba.Pix[i:i+4])
		}
	}
	edge := image.NewNRGBA(image.Rect(0, 0, 2, 1))
	edge.SetNRGBA(0, 0, color.NRGBA{255, 0, 0, 255})
	half := resample(edge, edge.Bounds(), 1, 1)
	if n, ok := half.(*image.NRGBA); !ok || n.Pix[0] != 255 || n.Pix[1] != 0 || n.Pix[3] < 127 || n.Pix[3] > 128 {
		t.Fatalf("%T %v", half, half)
	}
	grad := image.NewNRGBA(image.Rect(0, 0, 50, 30))
	for i := range grad.Pix {
		grad.Pix[i] = uint8(i * 7)
		if i%4 == 3 {
			grad.Pix[i] = 255
		}
	}
	same := resample(grad, image.Rect(10, 5, 40, 25), 30, 20).(*image.RGBA)
	for y := range 20 {
		for x := range 30 {
			if color.NRGBAModel.Convert(same.At(x, y)) != grad.At(x+10, y+5) {
				t.Fatal("原尺寸应逐像素一样", x, y)
			}
		}
	}
}

// 上传的 PNG 带文字块和附加在后面的字节：工作图、成图都是重新编码的，里面没有这些；成图 940×450，工作图不超过工作尺寸。
func TestPrepareReencodes(t *testing.T) {
	img := image.NewNRGBA(image.Rect(0, 0, 2000, 1000))
	for y := range 1000 {
		for x := range 2000 {
			img.SetNRGBA(x, y, color.NRGBA{uint8(x), uint8(y), 7, 255})
		}
	}
	raw := encodePNG(t, img)
	raw = append(append(append([]byte(nil), raw[:33]...), chunk("tEXt", []byte("Author\x00META-SECRET"))...), raw[33:]...)
	raw = append(raw, "TRAILER-SECRET"...)
	p, err := (Upload{Name: "图.PNG", Data: raw}).prepare(context.Background(), NewImageGate(1, 0), &Crop{X: 1000, Y: 500, Width: 940, Height: 450})
	if err != nil {
		t.Fatal(err)
	}
	if p.banner.info.Width != 940 || p.banner.info.Height != 450 || p.source.info.Width != 1880 || p.source.info.Height != 940 ||
		p.crop != (Crop{X: 940, Y: 470, Width: 884, Height: 423}) || !p.banner.info.Normalized || !p.source.info.Normalized {
		t.Fatalf("%+v %+v %+v", p.banner.info, p.source.info, p.crop)
	}
	for _, a := range []imageAsset{p.banner, p.source} {
		if bytes.Contains(a.bytes, []byte("SECRET")) || digest(a.bytes) != a.info.SHA256 || len(a.bytes) != a.info.Size {
			t.Fatal("重新编码的图里不能有原文件的元数据和附加字节")
		}
		if _, err := png.Decode(bytes.NewReader(a.bytes)); err != nil {
			t.Fatal(err)
		}
	}
}

// 位子：两个都占着时第三个等一会儿就回 503 busy（带 2 秒的 Retry-After）；Acquire 一直等到 ctx 结束；同时在做的从不超过位子数。
func TestImageGate(t *testing.T) {
	g := NewImageGate(2, 10*time.Millisecond)
	ctx := context.Background()
	r1, err1 := g.enter(ctx)
	r2, err2 := g.enter(ctx)
	if err1 != nil || err2 != nil {
		t.Fatal(err1, err2)
	}
	_, err := g.enter(ctx)
	var busy *busyError
	if e, ok := apperr.As(err); !ok || e.Status != 503 || e.Code != "busy" || !errors.As(err, &busy) || busy.RetryAfterSeconds() != 2 ||
		busy.GetHeaders().Get("Retry-After") != "2" {
		t.Fatal(err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := g.Acquire(cancelled); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	r1()
	r2()
	wide := NewImageGate(2, time.Minute)
	var now, most atomic.Int32
	var wg sync.WaitGroup
	for range 10 {
		wg.Go(func() {
			release, err := wide.enter(ctx)
			if err != nil {
				t.Error(err)
				return
			}
			n := now.Add(1)
			for m := most.Load(); n > m && !most.CompareAndSwap(m, n); m = most.Load() {
			}
			time.Sleep(time.Millisecond)
			now.Add(-1)
			release()
		})
	}
	wg.Wait()
	if most.Load() > 2 {
		t.Fatal("同时处理的超过了位子数", most.Load())
	}
}

// 核对指纹里核对单那一段的 JSON 和改用 image_sha256 之前一字不差（含恒为空的 image_base64），升级时等二次确认的申请照样对得上。
func TestReviewFingerprintShapeUnchanged(t *testing.T) {
	r := Review{Target: Target{ComponentID: 1, Version: 2, Start: 3}, AccountID: 4, Label: "账号", ItemID: "4600000000000000001", Name: "作品",
		Feature: "特色", Activity: "活动", Update: "更新", Extra: "补充", ImageSHA256: strings.Repeat("a", 64), Used: 5, Cap: 6, RecentTip: "提示"}
	got, err := json.Marshal(fingerprintOf(r))
	if err != nil {
		t.Fatal(err)
	}
	const want = `{"component_id":1,"version":2,"start_time":3,"account_id":4,"label":"账号","item_id":"4600000000000000001","item_name":"作品",` +
		`"feature":"特色","activity":"活动","update":"更新","extra":"补充","image_base64":"","used":5,"weekly_cap":6,"recent_tip":"提示",` +
		`"repeat_tip":"","expires_at":0,"ticket":""}`
	if string(got) != want {
		t.Fatalf("\n%s\n%s", got, want)
	}
}

// 扫描段过多的 JPEG：按尺寸估的内存在预算内，文件也很小，但解码要把每个扫描都在整张图上走一遍（几秒到几十分钟，停不下来）。
//   - 渐进式：4096×2000、1500 个扫描，几十 KB；
//   - 基线：2896×2896、三个分量，两个都覆盖全部分量的扫描（每个分量出现了两次）。
//
// 读文件头时就拒，不去占图片处理的位子：这里把唯一的位子先占住，走到解码那一步就会是 503。旧图重新编码走同一个检查。
// 十个扫描的渐进式、每个分量各占一个扫描的基线 JPEG 照常通过。
func TestManyScanJPEGRejectedBeforeDecode(t *testing.T) {
	gate := NewImageGate(1, 0)
	release, err := gate.Acquire(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	for _, tc := range []struct {
		name string
		w, h int
		data []byte
	}{
		{"渐进式", 4096, 2000, jpegscantest.Progressive(4096, 2000, 1500)},
		{"基线", 2896, 2896, jpegscantest.Baseline(2896, 2896, 3, 2)},
	} {
		start := time.Now()
		_, err = (Upload{Name: "多扫描.jpg", Data: tc.data}).prepare(context.Background(), gate, nil)
		if e, ok := apperr.As(err); !ok || e.Code != "bad_promotion_image" || e.Message != "宣传图的 JPEG 扫描段过多，请另存为普通 JPEG 或 PNG" {
			t.Fatal(tc.name, err)
		}
		info := ImageInfo{SHA256: digest(tc.data), Format: "jpeg", Width: tc.w, Height: tc.h, Size: len(tc.data)}
		_, err = (&Store{Images: gate}).normalize(context.Background(), info, tc.data, workSize, false)
		if e, ok := apperr.As(err); !ok || e.Message != "这个旧版本的宣传图需要重新上传" {
			t.Fatal(tc.name, err)
		}
		if d := time.Since(start); d > time.Second {
			t.Fatalf("%s：应当在解码之前就拒：%v", tc.name, d)
		}
	}
	for name, data := range map[string][]byte{
		"十个扫描的渐进式":    jpegscantest.Progressive(1880, 900, 9),
		"每个分量一个扫描的基线": jpegscantest.BaselineSeparate(1880, 900, 3),
	} {
		p, err := (Upload{Name: "图.jpg", Data: data}).prepare(context.Background(), NewImageGate(1, 0), nil)
		if err != nil || p.banner.info.Width != BannerWidth || p.source.info.Width != 1880 {
			t.Fatal(name, err)
		}
	}
}
