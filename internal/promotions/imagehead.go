package promotions

import (
	"encoding/binary"
	"errors"
	"fmt"

	"arris/internal/jpegscan"
)

// header 是只读文件头得到的、决定要不要解码的那些信息：宽高、位深，以及按标准库解码器的分配方式估出来的解码要占多少字节。
type header struct {
	width, height int
	depth         int    // PNG 的位深（1、2、4、8、16）；JPEG 的采样精度（标准库只认 8）
	note          string // 解码贵的原因（16 位、隔行扫描、渐进式……），超出预算时写进说明
	cost          int64  // 估出来的解码分配（字节）
}

// readHeader 只看文件头里的几个块，不解压像素。
//
// PNG：IHDR 给宽高、位深、颜色类型、是否隔行；一直看到第一个 IDAT，记下有没有 tRNS（灰度、真彩带透明色时标准库解成 NRGBA）。
// 标准库按颜色类型和位深解成不同的图：8 位及以下的灰度 1 字节/像素、带调色板的 1 字节/像素、8 位真彩和带透明的 4 字节/像素，
// 16 位的灰度 2 字节/像素、16 位真彩和带透明的 8 字节/像素；隔行扫描的先把 7 遍各解成一张小图再拼起来，按两倍算。
// APNG 的动画帧（acTL、fcTL、fdAT）标准库不解，只解 IDAT 那一张默认图，分配和普通 PNG 一样。
//
// JPEG：找到帧头（SOF0 基线、SOF1 扩展、SOF2 渐进，标准库只支持这三种），按各分量的采样因子算出解出来的样本数；
// 渐进式要另外为每个样本留 4 字节的系数，4 个分量（CMYK）和 RGB 存的要多一份 4 字节/像素的转换结果。另外把整个文件的标记
// 扫一遍（jpegscan）：解码时间和扫描数成正比，按尺寸估的内存管不住它。顺序式（基线、扩展）每个分量只能出现在一个扫描里
// （各扫描的分量数合计不超过帧头的分量数），渐进式最多 jpegscan.MaxScans 个扫描，超了不解码。
func readHeader(data []byte, format string) (header, error) {
	switch format {
	case "png":
		return pngHeader(data)
	case "jpeg":
		return jpegHeader(data)
	}
	return header{}, invalidImage("宣传图只支持 PNG、JPG 或 JPEG")
}

func corrupt() error { return invalidImage("宣传图的文件头不完整或已损坏") }

func pngHeader(data []byte) (header, error) {
	const sig = 8
	if len(data) < sig+8+13 || string(data[sig+4:sig+8]) != "IHDR" || binary.BigEndian.Uint32(data[sig:]) != 13 {
		return header{}, corrupt()
	}
	ihdr := data[sig+8 : sig+8+13]
	h := header{width: int(binary.BigEndian.Uint32(ihdr[0:])), height: int(binary.BigEndian.Uint32(ihdr[4:])), depth: int(ihdr[8])}
	colorType, interlaced := ihdr[9], ihdr[12] == 1
	transparent := false
	for at := sig + 8 + 13 + 4; ; {
		if at+8 > len(data) {
			return header{}, corrupt()
		}
		n, kind := int(binary.BigEndian.Uint32(data[at:])), string(data[at+4:at+8])
		if kind == "IDAT" {
			break
		}
		if kind == "tRNS" {
			transparent = true
		}
		if n < 0 || n > len(data)-at-12 {
			return header{}, corrupt()
		}
		at += 12 + n
	}
	var bpp int64
	switch colorType {
	case 0: // 灰度
		bpp = 1
		if h.depth == 16 {
			bpp = 2
		}
		if transparent {
			bpp *= 4
		}
	case 3: // 调色板
		bpp = 1
	case 2, 4, 6: // 真彩、灰度带透明、真彩带透明
		bpp = 4
	default:
		return header{}, corrupt()
	}
	if h.depth == 16 && colorType != 0 {
		bpp = 8
	}
	switch {
	case h.depth == 16:
		h.note = "16 位"
	case colorType == 3:
		h.note = "带调色板"
	}
	h.cost = bpp * int64(h.width) * int64(h.height)
	if interlaced {
		h.cost *= 2
		h.note = joinNote(h.note, "隔行扫描")
	}
	return h, nil
}

func jpegHeader(data []byte) (header, error) {
	if len(data) < 4 || data[0] != 0xFF || data[1] != 0xD8 {
		return header{}, corrupt()
	}
	adobeRGB := false
	for at := 2; ; {
		for at < len(data) && data[at] == 0xFF { // 段之间可以有填充的 0xFF
			at++
		}
		if at >= len(data) {
			return header{}, corrupt()
		}
		marker := data[at]
		at++
		if marker == 0xD8 || marker == 0x01 || (marker >= 0xD0 && marker <= 0xD7) {
			continue // 没有长度的标记
		}
		if marker == 0xD9 || marker == 0xDA || at+2 > len(data) {
			return header{}, corrupt() // 到了图像数据还没有帧头
		}
		n := int(binary.BigEndian.Uint16(data[at:]))
		if n < 2 || at+n > len(data) {
			return header{}, corrupt()
		}
		seg := data[at+2 : at+n]
		at += n
		switch {
		case marker == 0xEE && len(seg) >= 12 && string(seg[:5]) == "Adobe":
			adobeRGB = seg[11] == 0
		case marker == 0xC0 || marker == 0xC1 || marker == 0xC2:
			h, err := jpegFrame(seg, marker == 0xC2, adobeRGB)
			if err != nil {
				return h, err
			}
			// 标准库每个扫描都要把整张图走一遍，又停不下来：扫描太多的文件很小、解码却要几分钟，解码之前数一遍整个文件。
			switch err := jpegscan.Check(data); {
			case errors.Is(err, jpegscan.ErrTooManyScans):
				return header{}, invalidImage("宣传图的 JPEG 扫描段过多，请另存为普通 JPEG 或 PNG")
			case err != nil:
				return header{}, corrupt()
			}
			return h, nil
		case marker >= 0xC3 && marker <= 0xCF && marker != 0xC4 && marker != 0xC8 && marker != 0xCC:
			return header{}, invalidImage("宣传图是无损或算术编码的 JPEG，请另存为普通 JPEG 或 PNG")
		}
	}
}

func jpegFrame(seg []byte, progressive, adobeRGB bool) (header, error) {
	if len(seg) < 6 {
		return header{}, corrupt()
	}
	h := header{depth: int(seg[0]), height: int(binary.BigEndian.Uint16(seg[1:])), width: int(binary.BigEndian.Uint16(seg[3:]))}
	if h.depth != 8 {
		return header{}, invalidImage("宣传图是 12 位的 JPEG，请另存为普通 JPEG 或 PNG")
	}
	comps := int(seg[5])
	if (comps != 1 && comps != 3 && comps != 4) || len(seg) < 6+3*comps {
		return header{}, corrupt()
	}
	hmax, vmax := 1, 1
	type factor struct{ h, v int }
	factors := make([]factor, comps)
	ids := make([]byte, comps)
	for i := range comps {
		c := seg[6+3*i:]
		ids[i] = c[0]
		factors[i] = factor{int(c[1] >> 4), int(c[1] & 0x0F)}
		if factors[i].h < 1 || factors[i].h > 4 || factors[i].v < 1 || factors[i].v > 4 {
			return header{}, corrupt()
		}
		hmax, vmax = max(hmax, factors[i].h), max(vmax, factors[i].v)
	}
	// 标准库按 MCU 补齐：横向 mxx 个、纵向 myy 个，每个分量在一个 MCU 里有 h×v 个 8×8 的块。
	mxx := (int64(h.width) + 8*int64(hmax) - 1) / (8 * int64(hmax))
	myy := (int64(h.height) + 8*int64(vmax) - 1) / (8 * int64(vmax))
	var samples int64
	for _, f := range factors {
		samples += 64 * mxx * int64(f.h) * myy * int64(f.v)
	}
	if comps == 1 {
		samples = 64 * mxx * int64(hmax) * myy * int64(vmax)
	}
	h.cost = samples
	if comps == 4 || (comps == 3 && (adobeRGB || string(ids) == "RGB")) {
		h.cost += 4 * int64(h.width) * int64(h.height)
	}
	if progressive {
		h.cost += 4 * samples
		h.note = "渐进式"
	}
	if comps == 4 {
		h.note = joinNote(h.note, "CMYK")
	}
	return h, nil
}

func joinNote(a, b string) string {
	if a == "" {
		return b
	}
	return fmt.Sprintf("%s、%s", a, b)
}
