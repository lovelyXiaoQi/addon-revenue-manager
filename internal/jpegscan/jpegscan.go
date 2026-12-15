// Package jpegscan 在解码之前看一张 JPEG 有几个扫描（SOS 段），扫描多得不正常的不解码。
//
// 标准库的 jpeg.Decode 每遇到一个扫描都要把这个扫描里的分量在整张图上走一遍，而且中途停不下来（不看 ctx）。它不拦重复的扫描：
//
//   - 渐进式（SOF2）：可以塞进大量只有几个字节的扫描（只含 EOB 游程的交流系数扫描），文件只有几十 KB，解码却要几秒到几十分钟；
//   - 顺序式（SOF0 基线、SOF1 扩展）：同样可以把覆盖全部分量的扫描重复很多遍，每遍对每个块都做一次反变换，每块只要一个比特
//     的直流码加 EOB 游程，文件也很小。
//
// 所以按帧的模式分开数：
//
//   - 顺序式：标准规定每个分量只出现在一个扫描里，所有 SOS 段头里的分量数（Ns）加起来不能超过帧头的分量数（Nf）。标准库
//     编码的基线图是一个交错扫描（Ns = Nf），也有每个分量各占一个非交错扫描的（Ns 都是 1，合计 Nf）；
//   - 渐进式：扫描数不超过 MaxScans（正常的一般十个左右）。
//
// 推广位宣传图（internal/promotions）和团队图标（internal/brand）都在完整解码之前用它；放在这个小包里，两边不互相引用。
package jpegscan

import "errors"

// MaxScans 是渐进式 JPEG 最多允许的扫描数。顺序式的上限是帧头的分量数（见包说明）。
const MaxScans = 64

var (
	// ErrTooManyScans：顺序式的扫描里分量数合计超过帧头的分量数，或者渐进式的扫描数超过 MaxScans。
	ErrTooManyScans = errors.New("jpegscan: 扫描段过多")
	// ErrMalformed：不是以 SOI 开头、某个段的长度越过了文件末尾、帧头或 SOS 段头的格式不对、有不止一个帧头，或者 SOS 出现在
	// 帧头之前。标准库遇到这些也解不开（没有帧头时第一个 SOS 就报错），当成坏图拒收，用不着先决定按哪种模式数。
	ErrMalformed = errors.New("jpegscan: JPEG 的标记或段长度不对")
)

// Frame 是扫一遍得到的：帧的模式和分量数，以及数到的扫描。
type Frame struct {
	// Sequential：顺序式（SOF0 基线、SOF1 扩展）。否则是渐进式（SOF2）；标准库不支持的帧（无损、算术编码）也按渐进式的上限数。
	Sequential     bool
	Components     int // 帧头的分量数 Nf
	Scans          int // SOS 的个数
	ScanComponents int // 各 SOS 段头的分量数 Ns 之和
}

// TooMany 报告数到的扫描是不是已经超出这种模式的上限。
func (f Frame) TooMany() bool {
	if f.Sequential {
		return f.ScanComponents > f.Components
	}
	return f.Scans > MaxScans
}

// Scan 从文件头到第一个 EOI 线性地扫一遍标记：读帧头，数 SOS 和每个 SOS 的分量数；一超出上限就停（够判断了），没有 EOI 就数到
// 文件末尾。不解码，每个字节只看常数次：
//
//   - 带长度的段（APPn、DQT、DHT、SOFn、SOS 的段头……）按长度整段跳过，EXIF 里嵌的缩略图也就跟着跳过了；
//   - SOS 段头之后是熵编码数据：FF 00 是填出来的 0xFF 字节，FF D0–D7 是重启标记，连续的 FF 是填充字节，都不是新的标记；
//     别的 FF xx 才是下一个标记；
//   - 段与段之间夹着的不是 FF 的字节照标准库的做法跳过（它也容忍个别编码器写的多余字节）。
func Scan(data []byte) (Frame, error) {
	var f Frame
	if len(data) < 2 || data[0] != 0xFF || data[1] != 0xD8 {
		return f, ErrMalformed
	}
	frame := false
	for i := 2; ; {
		// 找下一个标记。
		for {
			for i < len(data) && data[i] != 0xFF {
				i++
			}
			for i+1 < len(data) && data[i+1] == 0xFF { // 填充字节：停在最后一个 FF 上
				i++
			}
			if i+1 >= len(data) {
				return f, nil // 没有 EOI：解码器会自己报错，这里只管数
			}
			if m := data[i+1]; m != 0x00 && (m < 0xD0 || m > 0xD7) {
				break
			}
			i += 2
		}
		marker := data[i+1]
		i += 2
		switch marker {
		case 0xD9: // EOI
			return f, nil
		case 0xD8, 0x01: // 没有长度的标记
			continue
		}
		if i+2 > len(data) {
			return f, ErrMalformed
		}
		size := int(data[i])<<8 | int(data[i+1])
		if size < 2 || i+size > len(data) {
			return f, ErrMalformed
		}
		body := data[i+2 : i+size]
		i += size
		switch {
		case marker >= 0xC0 && marker <= 0xCF && marker != 0xC4 && marker != 0xC8 && marker != 0xCC: // SOFn
			if frame || len(body) < 6 || body[5] == 0 || len(body) != 6+3*int(body[5]) {
				return f, ErrMalformed
			}
			frame = true
			f.Sequential = marker == 0xC0 || marker == 0xC1
			f.Components = int(body[5])
		case marker == 0xDA: // SOS
			if !frame || len(body) < 1 || body[0] < 1 || body[0] > 4 || len(body) != 4+2*int(body[0]) {
				return f, ErrMalformed
			}
			f.Scans++
			f.ScanComponents += int(body[0])
			if f.TooMany() {
				return f, nil
			}
		}
	}
}

// Check 是解码之前的检查：扫描超出这种模式的上限时返回 ErrTooManyScans，结构不对时返回 ErrMalformed。
func Check(data []byte) error {
	f, err := Scan(data)
	if err != nil {
		return err
	}
	if f.TooMany() {
		return ErrTooManyScans
	}
	return nil
}
