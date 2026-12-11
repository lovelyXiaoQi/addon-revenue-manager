package filecheck

import (
	"encoding/binary"
	"errors"
	"io"
	"strconv"
)

// 一个只读必要盒子的 MP4 小解析器：从文件里按盒子的长度跳着走（mdat 不读），找 moov（在开头、在末尾都行），读出
// mvhd 的时长、第一条视频轨（hdlr 是 vide）的编码（stsd 第一项的类型）和宽高。对畸形文件：盒子长度不对、嵌套太深、
// 盒子太多、要读的字节太多都按"读不出来"处理（不合格），不会 panic、不会把大块数据读进内存。

const (
	mp4MaxDepth = 8       // 盒子嵌套最多几层（moov/trak/mdia/minf/stbl/stsd 是 6 层）
	MP4MaxBoxes = 4096    // 最多看多少个盒子
	MP4MaxRead  = 1 << 20 // 最多读多少字节（只读盒子头和几个小盒子的开头）
	mp4MaxTrack = 64      // 最多看几条轨
)

// VideoMeta 是视频的 meta。
type VideoMeta struct {
	DurationMS int64  `json:"duration_ms"`
	Codec      string `json:"codec"`
	Width      int    `json:"width"`
	Height     int    `json:"height"`
	// 时长的原始值（按 timescale 算），判断"≤ 90 秒"用整数比较，不用浮点。
	duration  uint64
	timescale uint32
}

var errMP4 = errors.New("mp4")

type mp4Reader struct {
	r     io.ReaderAt
	size  int64
	read  int64
	boxes int
}

func (p *mp4Reader) readAt(buf []byte, off int64) error {
	if off < 0 || off > p.size || int64(len(buf)) > p.size-off {
		return errMP4
	}
	p.read += int64(len(buf))
	if p.read > MP4MaxRead {
		return errMP4
	}
	n, err := p.r.ReadAt(buf, off)
	if n != len(buf) {
		if err == nil {
			err = io.ErrUnexpectedEOF
		}
		return errMP4
	}
	return nil
}

// box 是一个盒子：类型、内容的起止（不含盒子头）。
type box struct {
	typ        string
	start, end int64
}

// children 列出 [start, end) 里的盒子。
func (p *mp4Reader) children(start, end int64) ([]box, error) {
	var out []box
	for pos := start; pos < end; {
		if end-pos < 8 {
			return nil, errMP4 // 剩下的不够一个盒子头
		}
		p.boxes++
		if p.boxes > MP4MaxBoxes {
			return nil, errMP4
		}
		var hdr [16]byte
		if err := p.readAt(hdr[:8], pos); err != nil {
			return nil, err
		}
		size := uint64(binary.BigEndian.Uint32(hdr[:4]))
		typ := string(hdr[4:8])
		headLen := int64(8)
		switch size {
		case 0: // 一直到外层结束
			size = uint64(end - pos)
		case 1: // 64 位长度
			if end-pos < 16 {
				return nil, errMP4
			}
			if err := p.readAt(hdr[8:16], pos+8); err != nil {
				return nil, err
			}
			size = binary.BigEndian.Uint64(hdr[8:16])
			headLen = 16
		}
		if size < uint64(headLen) || size > uint64(end-pos) {
			return nil, errMP4
		}
		out = append(out, box{typ: typ, start: pos + headLen, end: pos + int64(size)})
		pos += int64(size)
	}
	return out, nil
}

func find(boxes []box, typ string) (box, bool) {
	for _, b := range boxes {
		if b.typ == typ {
			return b, true
		}
	}
	return box{}, false
}

// path 沿着一串盒子类型往下找（每一层取第一个）。
func (p *mp4Reader) path(b box, depth int, types ...string) (box, bool, error) {
	for _, t := range types {
		depth++
		if depth > mp4MaxDepth {
			return box{}, false, errMP4
		}
		kids, err := p.children(b.start, b.end)
		if err != nil {
			return box{}, false, err
		}
		next, ok := find(kids, t)
		if !ok {
			return box{}, false, nil
		}
		b = next
	}
	return b, true, nil
}

// payload 读盒子内容的前 n 字节（不够 n 时报错）。
func (p *mp4Reader) payload(b box, n int) ([]byte, error) {
	if b.end-b.start < int64(n) {
		return nil, errMP4
	}
	buf := make([]byte, n)
	return buf, p.readAt(buf, b.start)
}

func rejectVideo(reason string) error {
	return rejected("读不出视频的信息（%s）：不是合规的 MP4 文件", reason)
}

// ParseMP4 读出视频的时长、编码和宽高。
func ParseMP4(r io.ReaderAt, size int64) (*VideoMeta, error) {
	p := &mp4Reader{r: r, size: size}
	var head [8]byte
	if size < 8 || p.readAt(head[:], 0) != nil || string(head[4:8]) != "ftyp" {
		return nil, rejected("文件内容不是 MP4（开头没有 ftyp）")
	}
	top, err := p.children(0, size)
	if err != nil || len(top) == 0 || top[0].typ != "ftyp" {
		return nil, rejectVideo("盒子结构不对")
	}
	moov, ok := find(top, "moov")
	if !ok {
		return nil, rejectVideo("找不到 moov")
	}
	v := &VideoMeta{}
	mvhd, ok, err := p.path(moov, 1, "mvhd")
	if err != nil || !ok {
		return nil, rejectVideo("找不到 mvhd")
	}
	if err := readMvhd(p, mvhd, v); err != nil {
		return nil, rejectVideo("mvhd 不对")
	}
	kids, err := p.children(moov.start, moov.end)
	if err != nil {
		return nil, rejectVideo("moov 的结构不对")
	}
	tracks := 0
	for _, trak := range kids {
		if trak.typ != "trak" {
			continue
		}
		if tracks++; tracks > mp4MaxTrack {
			return nil, rejectVideo("轨太多")
		}
		found, err := readVideoTrack(p, trak, v)
		if err != nil {
			return nil, rejectVideo("视频轨的结构不对")
		}
		if found {
			if v.timescale == 0 || v.duration == 0 || v.duration == 0xFFFFFFFF || v.duration == ^uint64(0) {
				return nil, rejectVideo("没有时长")
			}
			v.DurationMS = int64(min(v.duration, uint64(1)<<52) * 1000 / uint64(v.timescale))
			return v, nil
		}
	}
	return nil, rejectVideo("没有视频轨")
}

// readMvhd 读整个影片的 timescale 和时长。
func readMvhd(p *mp4Reader, b box, v *VideoMeta) error {
	head, err := p.payload(b, 4)
	if err != nil {
		return err
	}
	if head[0] == 1 {
		buf, err := p.payload(b, 32)
		if err != nil {
			return err
		}
		v.timescale = binary.BigEndian.Uint32(buf[20:24])
		v.duration = binary.BigEndian.Uint64(buf[24:32])
		return nil
	}
	buf, err := p.payload(b, 20)
	if err != nil {
		return err
	}
	v.timescale = binary.BigEndian.Uint32(buf[12:16])
	v.duration = uint64(binary.BigEndian.Uint32(buf[16:20]))
	return nil
}

// readVideoTrack 看一条轨是不是视频轨；是的话填上编码和宽高。
func readVideoTrack(p *mp4Reader, trak box, v *VideoMeta) (bool, error) {
	hdlr, ok, err := p.path(trak, 1, "mdia", "hdlr")
	if err != nil || !ok {
		return false, err
	}
	h, err := p.payload(hdlr, 12)
	if err != nil {
		return false, err
	}
	if string(h[8:12]) != "vide" {
		return false, nil
	}
	stsd, ok, err := p.path(trak, 1, "mdia", "minf", "stbl", "stsd")
	if err != nil {
		return false, err
	}
	if !ok {
		return false, errMP4
	}
	// stsd：版本和标志（4）、条目数（4），然后是第一项（视觉样本描述：盒子头 8、保留 6、数据引用 2、预留 16、宽 2、高 2）。
	entry, err := p.payload(stsd, 8+36)
	if err != nil {
		return false, err
	}
	if binary.BigEndian.Uint32(entry[4:8]) == 0 {
		return false, errMP4
	}
	e := entry[8:]
	entrySize := binary.BigEndian.Uint32(e[0:4])
	if entrySize < 36 || int64(entrySize) > stsd.end-stsd.start-8 {
		return false, errMP4
	}
	v.Codec = printable(string(e[4:8]))
	v.Width = int(binary.BigEndian.Uint16(e[32:34]))
	v.Height = int(binary.BigEndian.Uint16(e[34:36]))
	// tkhd：显示尺寸（16.16 定点）和变换矩阵。样本描述里没写宽高时用它；矩阵转了 90° / 270° 时宽高对调（竖着拍、带旋转的）。
	if tkhd, ok, err := p.path(trak, 1, "tkhd"); err == nil && ok {
		if w, h, rotated, ok := readTkhd(p, tkhd); ok {
			if v.Width == 0 || v.Height == 0 {
				v.Width, v.Height = w, h
			}
			if rotated {
				v.Width, v.Height = v.Height, v.Width
			}
		}
	}
	return true, nil
}

// readTkhd 读 tkhd 的显示宽高和"是不是转了 90° / 270°"。
func readTkhd(p *mp4Reader, b box) (w, h int, rotated, ok bool) {
	head, err := p.payload(b, 4)
	if err != nil {
		return 0, 0, false, false
	}
	n := 84 // 版本 0
	if head[0] == 1 {
		n = 96
	}
	buf, err := p.payload(b, n)
	if err != nil {
		return 0, 0, false, false
	}
	m := buf[n-44 : n-8] // 矩阵：9 个 32 位数，a b u / c d v / x y w
	a := int32(binary.BigEndian.Uint32(m[0:4]))
	d := int32(binary.BigEndian.Uint32(m[16:20]))
	w = int(binary.BigEndian.Uint32(buf[n-8:n-4]) >> 16)
	h = int(binary.BigEndian.Uint32(buf[n-4:n]) >> 16)
	return w, h, a == 0 && d == 0, true
}

func printable(s string) string {
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] > 0x7e {
			return strconv.Quote(s)
		}
	}
	return s
}

// CheckVideo 是视频的规则：≤ MaxVideoSeconds 秒、H.264（avc1 / avc3）、横的 16:9（容差 5%）。
func CheckVideo(v *VideoMeta) error {
	if v.duration > uint64(MaxVideoSeconds)*uint64(v.timescale) {
		return rejected("视频不能超过 %d 秒（这个 %s 秒）", MaxVideoSeconds, secondsText(v.DurationMS))
	}
	if v.Codec != "avc1" && v.Codec != "avc3" {
		return rejected("视频要用 H.264 编码（这个是 %s）", v.Codec)
	}
	if v.Width <= 0 || v.Height <= 0 {
		return rejected("读不出视频的宽高")
	}
	if !Aspect16x9(v.Width, v.Height) {
		return rejected("视频要是横的 16:9（这个 %d×%d）", v.Width, v.Height)
	}
	return nil
}

// Aspect16x9：横的、宽高比和 16:9 相差不到 5%：|w/h − 16/9| ≤ 0.05 × 16/9，两边乘 9h 得 5·|9w − 16h| ≤ 4h。
func Aspect16x9(w, h int) bool {
	if w <= h {
		return false
	}
	diff := int64(9*w - 16*h)
	if diff < 0 {
		diff = -diff
	}
	return 5*diff <= 4*int64(h)
}

func secondsText(ms int64) string {
	return strconv.FormatInt(ms/1000, 10) + "." + strconv.FormatInt(ms%1000/100, 10)
}
