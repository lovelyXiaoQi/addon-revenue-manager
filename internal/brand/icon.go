package brand

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"math"
	"net/http"
	"sync"

	"arris/internal/apperr"
	"arris/internal/jpegscan"
)

const (
	// MaxIconBytes 是上传的图标文件最大多少字节（同接口的请求体上限）。
	MaxIconBytes = 1 << 20
	// MinIconSide、MaxIconSide 是图标的宽、高各自的范围（像素，含两端）。
	MinIconSide = 32
	MaxIconSide = 2048
	// MaxNormalizedBytes 是重新编码成 PNG 以后最多多少字节：1 MiB 的照片式 JPEG 解成 2048×2048 再编成 PNG 可能有十几 MiB，
	// 图标每个页面都要取，这么大的不收。线条、色块的标志远小于它。
	MaxNormalizedBytes = 4 << 20
	// DefaultIconSide 是默认图标的边长（像素）。
	DefaultIconSide = 128
)

var (
	pngMagic  = []byte("\x89PNG\r\n\x1a\n")
	jpegMagic = []byte{0xFF, 0xD8, 0xFF}
)

func errBadImage(reason string) error { return apperr.BadRequest("bad_image", reason) }

func errIconTooLarge() error {
	return apperr.New(http.StatusRequestEntityTooLarge, "body_too_large", "图标文件不能超过 1 MiB")
}

// Normalized 是检查过、重新编码成 PNG 的图标。
type Normalized struct {
	PNG           []byte
	Width, Height int
	Version       string // PNG 的 SHA-256 前 12 位十六进制
}

// Normalize 检查上传的图标并重新编码成 PNG：
//  1. 不超过 MaxIconBytes（超了 413 body_too_large）；
//  2. 按文件头认 PNG 或 JPEG（别的 400 bad_image）；
//  3. 只读文件头里的宽高（image.DecodeConfig 那一步，不解像素），宽、高都要在 MinIconSide–MaxIconSide 之间——文件头声明得特别大的
//     在这里就挡住，不去完整解码；
//  4. JPEG 再把整个文件的标记扫一遍（jpegscan；解码时间和扫描数成正比）：顺序式（基线、扩展）每个分量只能出现在一个扫描里，
//     渐进式最多 jpegscan.MaxScans 个扫描，超了不解码；
//  5. 通过了才完整解码，解出来的尺寸要和文件头一致；
//  6. 重新编码成 PNG：原文件的元数据（EXIF、文字块、色彩配置……）和拼接在图片后面的内容都不会带过来；不超过 MaxNormalizedBytes。
//
// 认不出、解不开、尺寸不对都是 400 bad_image，说明里写是哪一条不合格。
func Normalize(raw []byte) (*Normalized, error) {
	if len(raw) > MaxIconBytes {
		return nil, errIconTooLarge()
	}
	var (
		decodeConfig func([]byte) (image.Config, error)
		decode       func([]byte) (image.Image, error)
		kind         string
	)
	switch {
	case bytes.HasPrefix(raw, pngMagic):
		kind = "PNG"
		decodeConfig = func(b []byte) (image.Config, error) { return png.DecodeConfig(bytes.NewReader(b)) }
		decode = func(b []byte) (image.Image, error) { return png.Decode(bytes.NewReader(b)) }
	case bytes.HasPrefix(raw, jpegMagic):
		kind = "JPEG"
		decodeConfig = func(b []byte) (image.Config, error) { return jpeg.DecodeConfig(bytes.NewReader(b)) }
		decode = func(b []byte) (image.Image, error) { return jpeg.Decode(bytes.NewReader(b)) }
	default:
		return nil, errBadImage("图标只能是 PNG 或 JPEG 图片（按文件头认）")
	}
	cfg, err := decodeConfig(raw)
	if err != nil {
		return nil, errBadImage(fmt.Sprintf("图标的文件头是 %s，但读不出宽高（文件头坏了）", kind))
	}
	if cfg.Width < MinIconSide || cfg.Width > MaxIconSide || cfg.Height < MinIconSide || cfg.Height > MaxIconSide {
		return nil, errBadImage(fmt.Sprintf("图标的宽、高都要在 %d–%d 像素之间，这张是 %d×%d", MinIconSide, MaxIconSide, cfg.Width, cfg.Height))
	}
	if kind == "JPEG" {
		// 扫描段太多的 JPEG 文件很小、解码却要很久（标准库每个扫描都把整张图走一遍，停不下来）：解码之前数一遍。
		switch err := jpegscan.Check(raw); {
		case errors.Is(err, jpegscan.ErrTooManyScans):
			return nil, errBadImage("图标的 JPEG 扫描段过多，请另存为普通 JPEG 或 PNG")
		case err != nil:
			return nil, errBadImage("图标的 JPEG 内容坏了，解不开")
		}
	}
	img, err := decode(raw)
	if err != nil {
		return nil, errBadImage(fmt.Sprintf("图标的 %s 内容坏了，解不开", kind))
	}
	if b := img.Bounds(); b.Dx() != cfg.Width || b.Dy() != cfg.Height {
		return nil, errBadImage(fmt.Sprintf("图标解出来是 %d×%d，和文件头写的 %d×%d 不一样", b.Dx(), b.Dy(), cfg.Width, cfg.Height))
	}
	var out bytes.Buffer
	if err := (&png.Encoder{CompressionLevel: png.BestCompression}).Encode(&out, img); err != nil {
		return nil, err
	}
	if out.Len() > MaxNormalizedBytes {
		return nil, errBadImage(fmt.Sprintf("图标重新编码成 PNG 后有 %.1f MiB，超过 %d MiB：换一张颜色简单些或尺寸小些的",
			float64(out.Len())/(1<<20), MaxNormalizedBytes>>20))
	}
	data := out.Bytes()
	return &Normalized{PNG: data, Width: cfg.Width, Height: cfg.Height, Version: Version(data)}, nil
}

// Version 是一份图标 PNG 的版本号：SHA-256 的前 12 位十六进制。
func Version(pngData []byte) string {
	sum := sha256.Sum256(pngData)
	return hex.EncodeToString(sum[:])[:12]
}

// DefaultIconVersion 是没传过图标时的版本号："default-" 加默认图标 PNG 的 SHA-256 前 8 位十六进制。默认图标的画法改了，
// 版本号就跟着变：浏览器按 ?v= 长期缓存的、ETag 对上回 304 的都是旧图，换了版本号才会重新取。
// 传过的图标的版本号是 12 位十六进制（Version），不会和它重。
func DefaultIconVersion() string { return defaultIconVersion() }

var defaultIconVersion = sync.OnceValue(func() string {
	sum := sha256.Sum256(DefaultIcon())
	return "default-" + hex.EncodeToString(sum[:])[:8]
})

// DefaultIcon 是没传过图标时用的图标（PNG）：128×128，中性的深灰蓝色圆角方块，里面是白色的 2×2 小方块，像"组件"；四角透明。
// 第一次用时画一次，之后返回同一份字节，每次运行都一样。调用方不要改它。
func DefaultIcon() []byte { return defaultIcon() }

var defaultIcon = sync.OnceValue(func() []byte {
	img := drawDefaultIcon()
	var out bytes.Buffer
	if err := (&png.Encoder{CompressionLevel: png.BestCompression}).Encode(&out, img); err != nil {
		panic("brand: 画默认图标：" + err.Error()) // 编码内存里的图不会失败
	}
	return out.Bytes()
})

// drawDefaultIcon 用 4×4 超采样画出带抗锯齿边缘的圆角矩形。
func drawDefaultIcon() *image.NRGBA {
	const (
		side    = DefaultIconSide
		radius  = 26.0 // 外框的圆角半径
		cell    = 30.0 // 小方块的边长
		gap     = 10.0 // 小方块之间的间隔
		cellR   = 6.0  // 小方块的圆角半径
		samples = 4
	)
	bg := color.NRGBA{R: 0x3B, G: 0x4A, B: 0x5C, A: 0xFF} // 中性的深灰蓝
	start := (side - (2*cell + gap)) / 2
	var cells [4][4]float64 // x0, y0, x1, y1
	for i := range 4 {
		x0 := start + float64(i%2)*(cell+gap)
		y0 := start + float64(i/2)*(cell+gap)
		cells[i] = [4]float64{x0, y0, x0 + cell, y0 + cell}
	}
	img := image.NewNRGBA(image.Rect(0, 0, side, side))
	for y := range side {
		for x := range side {
			var inBox, inCell int
			for sy := range samples {
				for sx := range samples {
					px := float64(x) + (float64(sx)+0.5)/samples
					py := float64(y) + (float64(sy)+0.5)/samples
					if !inRoundRect(px, py, 0, 0, side, side, radius) {
						continue
					}
					inBox++
					for _, c := range cells {
						if inRoundRect(px, py, c[0], c[1], c[2], c[3], cellR) {
							inCell++
							break
						}
					}
				}
			}
			if inBox == 0 {
				continue // 四角透明
			}
			// 方块里的样本是白色，其余是底色；覆盖率是透明度。
			total := float64(samples * samples)
			w := float64(inCell) / float64(inBox)
			mix := func(c uint8) uint8 { return uint8(math.Round(float64(c)*(1-w) + 255*w)) }
			img.SetNRGBA(x, y, color.NRGBA{R: mix(bg.R), G: mix(bg.G), B: mix(bg.B), A: uint8(math.Round(255 * float64(inBox) / total))})
		}
	}
	return img
}

// inRoundRect：点 (px, py) 是否在 [x0, x1]×[y0, y1]、圆角半径 r 的圆角矩形里。
func inRoundRect(px, py, x0, y0, x1, y1, r float64) bool {
	if px < x0 || px > x1 || py < y0 || py > y1 {
		return false
	}
	cx := math.Max(x0+r, math.Min(px, x1-r))
	cy := math.Max(y0+r, math.Min(py, y1-r))
	dx, dy := px-cx, py-cy
	return dx*dx+dy*dy <= r*r
}
