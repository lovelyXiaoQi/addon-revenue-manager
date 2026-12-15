package jpegscan

import (
	"bytes"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"testing"
	"time"

	"arris/internal/jpegscan/jpegscantest"
)

func baseline(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			img.Set(x, y, color.RGBA{uint8(x * 37), uint8(y * 91), uint8(x ^ y), 255}) // 杂乱的像素：熵编码数据里会有 FF 00
		}
	}
	var b bytes.Buffer
	if err := jpeg.Encode(&b, img, &jpeg.Options{Quality: 100}); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func decodes(t *testing.T, data []byte, w, h int) {
	t.Helper()
	img, err := jpeg.Decode(bytes.NewReader(data))
	if err != nil || img.Bounds().Dx() != w || img.Bounds().Dy() != h {
		t.Fatal("应能正常解码", err)
	}
}

// 读帧头、数真正的 SOS：熵编码数据里的 FF 00、重启标记、填充字节，APP1 里嵌的缩略图（自带 SOI、帧头、SOS、EOI），EOI 之后
// 附加的字节都不算。
func TestScan(t *testing.T) {
	base := baseline(t, 64, 64)
	if !bytes.Contains(base, []byte{0xFF, 0x00}) {
		t.Fatal("测试图的熵编码数据里应有 FF 00")
	}
	want := Frame{Sequential: true, Components: 3, Scans: 1, ScanComponents: 3}
	if f, err := Scan(base); err != nil || f != want {
		t.Fatalf("标准库编码的基线图：%+v %v", f, err)
	}
	thumb := baseline(t, 8, 8)
	app1 := append([]byte{0xFF, 0xE1, byte((len(thumb) + 8) >> 8), byte(len(thumb) + 8), 'E', 'x', 'i', 'f', 0, 0}, thumb...)
	withThumb := append(append(append([]byte{}, base[:2]...), app1...), base[2:]...)
	withThumb = append(withThumb, thumb...) // EOI 之后的东西不看
	if f, err := Scan(withThumb); err != nil || f != want {
		t.Fatalf("带缩略图、EOI 后有附加数据：%+v %v", f, err)
	}
	// 段之间的填充字节、重启标记、个别编码器写的多余字节
	odd := append(append([]byte{}, base[:2]...), 0xFF, 0xFF, 0xFF)
	odd = append(odd, base[3:]...) // SOI 之后的第一个 FF 前面又多了两个填充的 FF
	odd = append(odd[:len(odd)-2], 0x12, 0xFF, 0xD3, 0xFF, 0xD9)
	if f, err := Scan(odd); err != nil || f != want {
		t.Fatalf("填充和重启标记：%+v %v", f, err)
	}
	if f, err := Scan(base[:len(base)/2]); err != nil || f != want {
		t.Fatalf("没有 EOI 时数到文件末尾：%+v %v", f, err)
	}
	sofAt := bytes.Index(base, []byte{0xFF, 0xC0})
	sosAt := bytes.Index(base, []byte{0xFF, 0xDA})
	frame := base[sofAt : sofAt+2+(int(base[sofAt+2])<<8|int(base[sofAt+3]))]
	for name, data := range map[string][]byte{
		"不是 JPEG":    []byte("\x89PNG\r\n\x1a\n"),
		"段长度越界":      {0xFF, 0xD8, 0xFF, 0xE0, 0x40, 0x00, 'J'},
		"段长度不到 2":    {0xFF, 0xD8, 0xFF, 0xE0, 0x00, 0x01},
		"SOS 在帧头之前":  append(append(append([]byte{}, base[:sofAt]...), base[sosAt:sosAt+14]...), base[sofAt:]...),
		"两个帧头":       append(append(append([]byte{}, base[:sofAt]...), frame...), base[sofAt:]...),
		"帧头的分量数是 0":  {0xFF, 0xD8, 0xFF, 0xC0, 0, 8, 8, 0, 8, 0, 8, 0},
		"SOS 段头长度不对": {0xFF, 0xD8, 0xFF, 0xC0, 0, 11, 8, 0, 8, 0, 8, 1, 1, 0x11, 0, 0xFF, 0xDA, 0, 9, 1, 1, 0, 0, 63, 0, 0},
	} {
		if _, err := Scan(data); !errors.Is(err, ErrMalformed) {
			t.Errorf("%s：%v", name, err)
		}
	}
}

// 顺序式：每个分量只能出现在一个扫描里——一个交错扫描、每个分量各占一个非交错扫描都照常；两个都覆盖全部分量的扫描（Ns 合计
// 超过 Nf）就拒。标准库对后者照样一遍遍解：2896×2896、三个分量时每多一遍约多 50 毫秒，64 遍要三秒多，而文件只有 3 MB。
// 超出就停，后面的不再看。
func TestCheckBaseline(t *testing.T) {
	if err := Check(baseline(t, 64, 64)); err != nil {
		t.Fatal("标准库编码的基线图（一个交错扫描）", err)
	}
	for _, comps := range []int{1, 3} {
		one := jpegscantest.Baseline(256, 128, comps, 1)
		if err := Check(one); err != nil {
			t.Fatal(comps, err)
		}
		decodes(t, one, 256, 128)
	}
	separate := jpegscantest.BaselineSeparate(256, 128, 3)
	if f, err := Scan(separate); err != nil || f != (Frame{Sequential: true, Components: 3, Scans: 3, ScanComponents: 3}) || f.TooMany() {
		t.Fatalf("三个非交错扫描：%+v %v", f, err)
	}
	decodes(t, separate, 256, 128)
	if err := Check(jpegscantest.Baseline(256, 128, 3, 2)); !errors.Is(err, ErrTooManyScans) {
		t.Fatal("两个都覆盖全部分量的扫描", err)
	}
	if err := Check(jpegscantest.Baseline(64, 64, 1, 2)); !errors.Is(err, ErrTooManyScans) {
		t.Fatal("灰度图重复一个扫描", err)
	}
	big := jpegscantest.Baseline(2896, 2896, 3, 4)
	start := time.Now()
	f, err := Scan(big)
	if err != nil || f.Scans != 2 || !f.TooMany() || !errors.Is(Check(big), ErrTooManyScans) {
		t.Fatalf("超出就停：%+v %v", f, err)
	}
	if d := time.Since(start); d > time.Second {
		t.Fatalf("应当很快：%v", d)
	}
}

// 渐进式：扫描数不超过 64。4096×2000、1500 个扫描的图只有几十 KB，数一遍很快，超过上限就停；十个扫描的照常通过、能解码。
func TestCheckProgressive(t *testing.T) {
	many := jpegscantest.Progressive(4096, 2000, 1500)
	if len(many) > 100<<10 {
		t.Fatalf("测试图应很小：%d 字节", len(many))
	}
	start := time.Now()
	f, err := Scan(many)
	if err != nil || f.Sequential || f.Components != 1 || f.Scans != MaxScans+1 {
		t.Fatalf("数到上限加一就停：%+v %v", f, err)
	}
	if err := Check(many); !errors.Is(err, ErrTooManyScans) {
		t.Fatal(err)
	}
	if d := time.Since(start); d > time.Second {
		t.Fatalf("线性扫一遍应当很快：%v", d)
	}
	ok := jpegscantest.Progressive(256, 128, 9)
	if err := Check(ok); err != nil {
		t.Fatal(err)
	}
	decodes(t, ok, 256, 128)
	if edge := jpegscantest.Progressive(64, 64, MaxScans-1); Check(edge) != nil { // 一个直流加 63 个交流：正好 64 个
		t.Fatal("正好 64 个扫描应当通过")
	}
	if over := jpegscantest.Progressive(64, 64, MaxScans); !errors.Is(Check(over), ErrTooManyScans) {
		t.Fatal("65 个扫描应当拒绝")
	}
}
