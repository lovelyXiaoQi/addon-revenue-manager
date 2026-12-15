// Package jpegscantest 给测试拼 JPEG（扫描数、扫描里的分量可以随意定；标准库只会编码一个交错扫描的基线图），不放二进制文件。
// 拼出来的图整张同一个颜色：每块的直流差值是 0（一个比特的码字），交流系数全是 EOB，用 EOB 游程编码，所以扫描再多文件也很小。
package jpegscantest

// Progressive 拼一张 w×h 的渐进式灰度 JPEG：一个直流首扫，再接 acScans 个交流首扫（频带 1–63 分成 9 段轮着用）。标准库能正常
// 解码；acScans 很大时文件仍然很小（每个扫描十来个字节），解码却要把每个扫描都在整张图的块上走一遍。
func Progressive(w, h, acScans int) []byte {
	blocks := blocksOf(w, h)
	out := head(0xC2, w, h, 1)
	// 直流首扫：每块一个码字 0。
	out = segment(out, 0xDA, []byte{1, 1, 0x00, 0, 0, 0})
	var b bitWriter
	for range blocks {
		b.put(0, 1)
	}
	out = append(out, b.flush()...)
	for i := range acScans {
		band := i % 9
		out = segment(out, 0xDA, []byte{1, 1, 0x00, byte(1 + 7*band), byte(7 + 7*band), 0})
		for left := blocks; left > 0; {
			run := eobRun(&b, left)
			left -= run
		}
		out = append(out, b.flush()...)
	}
	return append(out, 0xFF, 0xD9)
}

// Baseline 拼一张 w×h、comps 个分量（4:4:4）的基线 JPEG，接 scans 个交错扫描，每个扫描都覆盖全部分量。scans 为 1 时和标准库
// 编码出来的结构一样；大于 1 时每个分量出现在不止一个扫描里，标准规定不许这样，标准库却照样一遍遍解。
func Baseline(w, h, comps, scans int) []byte {
	out := head(0xC0, w, h, comps)
	sos := []byte{byte(comps)}
	for c := 1; c <= comps; c++ {
		sos = append(sos, byte(c), 0x00)
	}
	sos = append(sos, 0, 63, 0)
	for range scans {
		out = segment(out, 0xDA, sos)
		out = append(out, sequentialScan(blocksOf(w, h)*comps)...)
	}
	return append(out, 0xFF, 0xD9)
}

// BaselineSeparate 拼一张 w×h、comps 个分量（4:4:4）的基线 JPEG，每个分量各占一个非交错扫描（合规，标准库能正常解码）。
func BaselineSeparate(w, h, comps int) []byte {
	out := head(0xC0, w, h, comps)
	for c := 1; c <= comps; c++ {
		out = segment(out, 0xDA, []byte{1, byte(c), 0x00, 0, 63, 0})
		out = append(out, sequentialScan(blocksOf(w, h))...)
	}
	return append(out, 0xFF, 0xD9)
}

func blocksOf(w, h int) int { return ((w + 7) / 8) * ((h + 7) / 8) }

// head 是 SOI、JFIF、量化表（系数全是 1）、帧头（sof：0xC0 基线、0xC2 渐进；各分量 4:4:4、都用 0 号量化表）和哈夫曼表：
// 直流 0 号表只有一个码字 0，表示差值类别 0；交流 0 号表是 15 个 4 位码字，依次是 EOB0…EOB14（EOBn：游程 2^n 加 n 个附加位）。
func head(sof byte, w, h, comps int) []byte {
	out := []byte{0xFF, 0xD8}
	out = segment(out, 0xE0, []byte{'J', 'F', 'I', 'F', 0, 1, 1, 0, 0, 1, 0, 1, 0, 0})
	dqt := make([]byte, 65) // 8 位精度、0 号表
	for i := 1; i < len(dqt); i++ {
		dqt[i] = 1
	}
	out = segment(out, 0xDB, dqt)
	frame := []byte{8, byte(h >> 8), byte(h), byte(w >> 8), byte(w), byte(comps)}
	for c := 1; c <= comps; c++ {
		frame = append(frame, byte(c), 0x11, 0)
	}
	out = segment(out, sof, frame)
	dc := make([]byte, 16) // 各码长的码字个数
	dc[0] = 1
	ac := make([]byte, 16)
	ac[3] = 15
	dht := append(append([]byte{0x00}, dc...), 0x00)
	dht = append(append(dht, 0x10), ac...)
	for r := range 15 {
		dht = append(dht, byte(r<<4))
	}
	return segment(out, 0xC4, dht)
}

// sequentialScan 是顺序式扫描的熵编码数据：每块先是直流码字 0，交流系数用 EOB 游程一口气跳过后面的块。
func sequentialScan(blocks int) []byte {
	var b bitWriter
	pending := 0 // 前面的 EOB 游程还要跳过的块
	for k := range blocks {
		b.put(0, 1)
		if pending > 0 {
			pending--
			continue
		}
		pending = eobRun(&b, blocks-k) - 1
	}
	return b.flush()
}

// eobRun 写一个 EOB 游程，盖住接下来最多 left 块（一个码字最多 32767 块），返回盖住了几块。
func eobRun(b *bitWriter, left int) int {
	run := min(left, 1<<15-1)
	r := 0
	for 1<<(r+1) <= run {
		r++
	}
	b.put(uint32(r), 4)
	b.put(uint32(run-1<<r), uint(r))
	return run
}

func segment(out []byte, marker byte, body []byte) []byte {
	n := len(body) + 2
	return append(append(out, 0xFF, marker, byte(n>>8), byte(n)), body...)
}

// bitWriter 按位写熵编码数据：写出 0xFF 字节时补一个 0x00，收尾用 1 补齐到整字节。
type bitWriter struct {
	out []byte
	acc byte
	n   uint
}

func (b *bitWriter) put(code uint32, length uint) {
	for i := length; i > 0; i-- {
		b.acc = b.acc<<1 | byte(code>>(i-1)&1)
		if b.n++; b.n == 8 {
			b.out = append(b.out, b.acc)
			if b.acc == 0xFF {
				b.out = append(b.out, 0)
			}
			b.acc, b.n = 0, 0
		}
	}
}

func (b *bitWriter) flush() []byte {
	for b.n != 0 {
		b.put(1, 1)
	}
	out := b.out
	b.out = nil
	return out
}
