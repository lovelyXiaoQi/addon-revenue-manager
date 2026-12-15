package brand

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"hash/crc32"
	"image"
	"image/png"
	"strings"
	"testing"
	"time"

	"arris/internal/apperr"
	"arris/internal/db"
	"arris/internal/db/dbtest"
	"arris/internal/jpegscan/jpegscantest"
)

// b150：名称的规矩——去掉首尾空白后 1–20 个字符（按 Unicode 字符计，表情符号算一个），不能有控制字符、格式字符（Cc、Cf），
// 不能换行（含 U+2028、U+2029）。
func TestCheckName(t *testing.T) {
	for in, want := range map[string]string{
		"星":                     "星",
		" \t星河\u3000":           "星河",
		strings.Repeat("字", 20): strings.Repeat("字", 20),
		"\u00a0A B\u00a0":       "A B",
	} {
		if got, problem := CheckName(in); got != want || problem != "" {
			t.Errorf("%q：%q %q", in, got, problem)
		}
	}
	for in, why := range map[string]string{
		"":                      "1–20",
		" \u3000 ":              "1–20",
		strings.Repeat("字", 21): "1–20",
		"a\x00b":                "控制字符",
		"a\x1bb":                "控制字符",
		"a\u202eb":              "控制字符",
		"a\u200fb":              "控制字符",
		"a\u2069b":              "控制字符",
		"a\u200bb":              "控制字符",
		"a\u2060b":              "控制字符",
		"a\u00adb":              "控制字符", // 软连字符也是 Cf
		"a\nb":                  "不能换行",
		"a\rb":                  "不能换行",
		"a\u2029b":              "不能换行",
		"a\u0085b":              "不能换行",
		"a\xffb":                "UTF-8",
	} {
		if got, problem := CheckName(in); got != "" || !strings.Contains(problem, why) {
			t.Errorf("%q：%q %q", in, got, problem)
		}
	}
}

func chunk(typ string, data []byte) []byte {
	out := binary.BigEndian.AppendUint32(nil, uint32(len(data)))
	out = append(append(out, typ...), data...)
	return binary.BigEndian.AppendUint32(out, crc32.ChecksumIEEE(append([]byte(typ), data...)))
}

// b150：文件头声明的尺寸越界时只读了头、没有去完整解码：后面跟着一段足以解出一大片像素的 IDAT，照样当场按尺寸拒绝；尺寸在
// 范围内而内容坏了的才说"解不开"。规范化的结果是 PNG，版本号是它的 SHA-256 前 12 位。
func TestNormalize(t *testing.T) {
	var src bytes.Buffer
	if err := png.Encode(&src, image.NewGray(image.Rect(0, 0, 40, 40))); err != nil {
		t.Fatal(err)
	}
	n, err := Normalize(src.Bytes())
	if err != nil || n.Width != 40 || n.Height != 40 || n.Version != Version(n.PNG) || len(n.Version) != 12 {
		t.Fatalf("%+v %v", n, err)
	}
	if !bytes.HasPrefix(n.PNG, pngMagic) {
		t.Fatal("规范化的是 PNG")
	}

	header := func(w, h uint32) []byte {
		ihdr := binary.BigEndian.AppendUint32(binary.BigEndian.AppendUint32(nil, w), h)
		return append([]byte(pngMagic), chunk("IHDR", append(ihdr, 8, 0, 0, 0, 0))...)
	}
	// 一段真的 IDAT（取自一张 2048×2048 的灰度图）接在声明 4096×4096 的文件头后面：要是去解码，会解出东西或者报内容坏了。
	var big bytes.Buffer
	if err := png.Encode(&big, image.NewGray(image.Rect(0, 0, 2048, 2048))); err != nil {
		t.Fatal(err)
	}
	idat := big.Bytes()[8+25:]
	for _, c := range []struct {
		raw []byte
		why string
	}{
		{append(header(4096, 4096), idat...), "这张是 4096×4096"},
		{append(header(1<<20, 1<<20), chunk("IEND", nil)...), "这张是 1048576×1048576"},
		{append(header(64, 64), append(chunk("IDAT", []byte("garbage")), chunk("IEND", nil)...)...), "PNG 内容坏了"},
		{append(header(64, 64), chunk("IEND", nil)...), "PNG 内容坏了"},
		{[]byte{0xFF, 0xD8, 0xFF, 0xE0, 0, 0}, "读不出宽高"},
		{[]byte("GIF89a"), "只能是 PNG 或 JPEG"},
	} {
		_, err := Normalize(c.raw)
		ae, ok := apperr.As(err)
		if !ok || ae.Code != "bad_image" || ae.Status != 400 || !strings.Contains(ae.Message, c.why) {
			t.Errorf("%q：%v", c.why, err)
		}
	}
	_, err = Normalize(make([]byte, MaxIconBytes+1))
	if ae, ok := apperr.As(err); !ok || ae.Status != 413 || ae.Code != "body_too_large" {
		t.Fatalf("超过 1 MiB：%v", err)
	}
}

// b150：默认图标每次画出来都一样：128×128，四角透明，边缘抗锯齿（半透明），底色是不透明的灰蓝，2×2 的小方块是白色。
func TestDefaultIcon(t *testing.T) {
	first := DefaultIcon()
	var reEncoded bytes.Buffer
	if err := (&png.Encoder{CompressionLevel: png.BestCompression}).Encode(&reEncoded, drawDefaultIcon()); err != nil ||
		!bytes.Equal(reEncoded.Bytes(), first) || !bytes.Equal(DefaultIcon(), first) {
		t.Fatal("默认图标每次都一样")
	}
	img, err := png.Decode(bytes.NewReader(first))
	if err != nil || img.Bounds() != image.Rect(0, 0, DefaultIconSide, DefaultIconSide) {
		t.Fatalf("%v %v", img.Bounds(), err)
	}
	alpha := func(x, y int) uint32 { _, _, _, a := img.At(x, y).RGBA(); return a >> 8 }
	for _, p := range [][2]int{{0, 0}, {127, 0}, {0, 127}, {127, 127}} {
		if alpha(p[0], p[1]) != 0 {
			t.Errorf("角 %v 应透明", p)
		}
	}
	if a := alpha(7, 7); a == 0 || a == 255 {
		t.Errorf("圆角的边缘应是半透明的：%d", a)
	}
	r, g, b, _ := img.At(64, 2).RGBA()
	if alpha(64, 2) != 255 || !(b > r && b > g) || r>>8 > 0x60 {
		t.Errorf("底色：%d %d %d", r>>8, g>>8, b>>8)
	}
	for _, p := range [][2]int{{42, 42}, {85, 42}, {42, 85}, {85, 85}} {
		if r, g, b, _ := img.At(p[0], p[1]).RGBA(); r>>8 != 255 || g>>8 != 255 || b>>8 != 255 {
			t.Errorf("小方块 %v 应是白色", p)
		}
	}
	if r, _, _, _ := img.At(64, 64).RGBA(); r>>8 == 255 {
		t.Error("小方块之间是底色")
	}
}

// b150：Store 的名称、图标、删除；图标按版本号缓存，另一个进程（另一个 Store）改了图标，这边下一次取就是新的。
func TestStore(t *testing.T) {
	ctx := context.Background()
	conn := dbtest.New(t)
	var audits []string
	a := &Store{DB: conn, Audit: func(_ context.Context, _ db.Querier, action, target string, _ any) error {
		audits = append(audits, action)
		return nil
	}}
	other := &Store{DB: conn}
	if info, err := a.Info(ctx); err != nil || info != (Info{IconVersion: DefaultIconVersion()}) {
		t.Fatalf("%+v %v", info, err)
	}
	if name, err := DisplayName(ctx, conn); err != nil || name != DefaultName {
		t.Fatalf("%q %v", name, err)
	}
	if _, err := a.SetName(ctx, "\u200b", 0); err == nil {
		t.Fatal("不合规的名称")
	}
	if info, err := a.SetName(ctx, " 星河 ", 0); err != nil || info.Name != "星河" {
		t.Fatalf("%+v %v", info, err)
	}
	if name, _ := DisplayName(ctx, conn); name != "星河" {
		t.Fatal(name)
	}
	icon := func(w int) []byte {
		var b bytes.Buffer
		if err := png.Encode(&b, image.NewGray(image.Rect(0, 0, w, w))); err != nil {
			t.Fatal(err)
		}
		return b.Bytes()
	}
	info, err := a.SetIcon(ctx, icon(32), 0)
	if err != nil || info.Name != "星河" || !info.CustomIcon {
		t.Fatalf("%+v %v", info, err)
	}
	data, v, err := a.Icon(ctx)
	if err != nil || v != info.IconVersion || Version(data) != v {
		t.Fatalf("%s %v", v, err)
	}
	info2, err := other.SetIcon(ctx, icon(33), 0)
	if err != nil || info2.IconVersion == info.IconVersion {
		t.Fatalf("%+v %v", info2, err)
	}
	if data, v, _ = a.Icon(ctx); v != info2.IconVersion || Version(data) != v {
		t.Fatal("别处换了图标，这边拿到的应是新的")
	}
	if _, err := other.RemoveIcon(ctx, 0); err != nil {
		t.Fatal(err)
	}
	if data, v, _ = a.Icon(ctx); v != DefaultIconVersion() || !bytes.Equal(data, DefaultIcon()) {
		t.Fatal("别处删了图标，这边回到默认的")
	}
	if info, err := a.Info(ctx); err != nil || info.CustomIcon || info.IconVersion != DefaultIconVersion() {
		t.Fatalf("删了图标之后：%+v %v", info, err)
	}
	if strings.Join(audits, " ") != "settings.brand_updated settings.brand_icon_updated" {
		t.Fatalf("审计：%v", audits)
	}
}

// 默认图标的版本号随图片内容变："default-" 加默认 PNG 的 SHA-256 前 8 位；传过的图标的版本号（12 位十六进制）不会和它重。
func TestDefaultIconVersion(t *testing.T) {
	sum := sha256.Sum256(DefaultIcon())
	want := "default-" + hex.EncodeToString(sum[:])[:8]
	if v := DefaultIconVersion(); v != want || v == "default" {
		t.Fatalf("DefaultIconVersion() = %q，应为 %q", v, want)
	}
	if strings.HasPrefix(Version(DefaultIcon()), "default-") || len(Version(DefaultIcon())) != 12 {
		t.Fatal("传过的图标的版本号应是 12 位十六进制")
	}
}

// b180：扫描段过多的 JPEG 在解码之前就拒（标准库每个扫描都把整张图走一遍，1500 个扫描的 2048×2048 要解几十秒）：渐进式超过
// 64 个扫描，基线的分量出现在不止一个扫描里。十个扫描的渐进式、标准结构的基线图标照常规范化。
func TestNormalizeManyScanJPEG(t *testing.T) {
	for name, data := range map[string][]byte{
		"渐进式": jpegscantest.Progressive(2048, 2048, 1500),
		"基线":  jpegscantest.Baseline(2048, 2048, 3, 2),
	} {
		start := time.Now()
		_, err := Normalize(data)
		if ae, ok := apperr.As(err); !ok || ae.Code != "bad_image" || ae.Message != "图标的 JPEG 扫描段过多，请另存为普通 JPEG 或 PNG" {
			t.Fatalf("%s：%v", name, err)
		}
		if d := time.Since(start); d > time.Second {
			t.Fatalf("%s：应当在解码之前就拒：%v", name, d)
		}
	}
	for name, data := range map[string][]byte{
		"渐进式":       jpegscantest.Progressive(64, 64, 9),
		"基线，一个交错扫描": jpegscantest.Baseline(64, 64, 3, 1),
		"基线，每个分量一个": jpegscantest.BaselineSeparate(64, 64, 3),
	} {
		n, err := Normalize(data)
		if err != nil || n.Width != 64 || n.Height != 64 || !bytes.HasPrefix(n.PNG, pngMagic) {
			t.Fatalf("%s：%+v %v", name, n, err)
		}
	}
}
