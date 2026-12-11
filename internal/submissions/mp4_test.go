package submissions

import (
	"bytes"
	"encoding/binary"
	"math/rand/v2"
	"testing"
)

// 合格的：moov 在前、在后，64 位版本的 mvhd / tkhd，先有一条音频轨，正好 90 秒，avc3，容差以内的比例。
func TestParseMP4Accepts(t *testing.T) {
	cases := map[string]func(*mp4Opts){
		"moov 在前":      func(o *mp4Opts) {},
		"moov 在末尾":     func(o *mp4Opts) { o.moovAtEnd = true; o.mdatBytes = 200_000 },
		"64 位版本":       func(o *mp4Opts) { o.version1 = true },
		"先有音频轨":        func(o *mp4Opts) { o.audioFirst = true },
		"正好 90 秒":      func(o *mp4Opts) { o.timescale = 90000; o.duration = 90 * 90000 },
		"avc3":         func(o *mp4Opts) { o.codec = "avc3" },
		"比例在容差内（5%）":   func(o *mp4Opts) { o.width, o.height = 1280, 750 }, // 1.7067 / 1.7778 = 0.96
		"720p":         func(o *mp4Opts) { o.width, o.height = 1280, 720 },
		"转了 90° 的竖拍横放": func(o *mp4Opts) { o.width, o.height = 1080, 1920; o.rotate90 = true },
	}
	for name, mod := range cases {
		t.Run(name, func(t *testing.T) {
			o := defaultMP4()
			mod(&o)
			data := mp4Bytes(o)
			v, err := parseMP4(bytes.NewReader(data), int64(len(data)))
			if err != nil {
				t.Fatalf("解析：%v", err)
			}
			if err := checkVideo(v); err != nil {
				t.Fatalf("检查：%v", err)
			}
			if v.Width <= v.Height {
				t.Fatalf("宽高：%d×%d", v.Width, v.Height)
			}
		})
	}
	data := mp4Bytes(defaultMP4())
	v, err := parseMP4(bytes.NewReader(data), int64(len(data)))
	if err != nil || v.DurationMS != 30_000 || v.Codec != "avc1" || v.Width != 1920 || v.Height != 1080 {
		t.Fatalf("读出来的：%+v %v", v, err)
	}
}

// 不合格的：超过 90 秒、不是 H.264、不是 16:9、竖的、没有视频轨、没有时长、不是 MP4。
func TestParseMP4Rejects(t *testing.T) {
	cases := map[string]func(*mp4Opts){
		"90 秒多一点":     func(o *mp4Opts) { o.timescale = 90000; o.duration = 90*90000 + 1 },
		"H.265":       func(o *mp4Opts) { o.codec = "hvc1" },
		"4:3":         func(o *mp4Opts) { o.width, o.height = 1440, 1080 },
		"竖的 9:16":     func(o *mp4Opts) { o.width, o.height = 1080, 1920 },
		"横放的转成了竖的":    func(o *mp4Opts) { o.rotate90 = true },
		"没有时长":        func(o *mp4Opts) { o.duration = 0 },
		"timescale 0": func(o *mp4Opts) { o.timescale = 0 },
		"超出容差":        func(o *mp4Opts) { o.width, o.height = 1280, 760 },
	}
	for name, mod := range cases {
		t.Run(name, func(t *testing.T) {
			o := defaultMP4()
			mod(&o)
			data := mp4Bytes(o)
			v, err := parseMP4(bytes.NewReader(data), int64(len(data)))
			if err == nil {
				err = checkVideo(v)
			}
			if !IsRejected(err) {
				t.Fatalf("应不合格：%v", err)
			}
		})
	}
	for name, data := range map[string][]byte{
		"HTML 冒充": []byte("<html><body>不是视频</body></html>"),
		"空文件":     {},
		"只有 ftyp": mp4Box("ftyp", []byte("isom")),
		"没有视频轨":   mp4Box("ftyp", []byte("isom")),
	} {
		if _, err := parseMP4(bytes.NewReader(data), int64(len(data))); !IsRejected(err) {
			t.Errorf("%s：应不合格：%v", name, err)
		}
	}
	noVideo := bytes.Join([][]byte{mp4Box("ftyp", []byte("isom")), mp4Box("moov", mp4Box("mvhd", []byte{0, 0, 0, 0}, u32(0), u32(0),
		u32(1000), u32(1000), make([]byte, 80)), mp4Box("trak", mp4Box("mdia", mp4Box("hdlr", u32(0), u32(0), []byte("soun")))))}, nil)
	if _, err := parseMP4(bytes.NewReader(noVideo), int64(len(noVideo))); !IsRejected(err) {
		t.Errorf("没有视频轨：应不合格：%v", err)
	}
}

// 畸形的盒子：长度比外层还长、小于盒子头、64 位长度乱写、嵌套很深、盒子特别多。都按不合格，不 panic。
func TestParseMP4Malformed(t *testing.T) {
	good := mp4Bytes(defaultMP4())
	var deep []byte
	deep = mp4Box("stbl")
	for i := 0; i < 50; i++ {
		deep = mp4Box("mdia", deep)
	}
	many := mp4Box("ftyp", []byte("isom"))
	for i := 0; i < mp4MaxBoxes+10; i++ {
		many = append(many, mp4Box("free")...)
	}
	cases := map[string][]byte{
		"截断":   good[:len(good)/2],
		"嵌套很深": append(mp4Box("ftyp", []byte("isom")), mp4Box("moov", mp4Box("trak", deep))...),
		"盒子很多": many,
	}
	// moov 的长度写得比文件还长
	bad := append([]byte(nil), good...)
	pos := bytes.Index(bad, []byte("moov")) - 4
	binary.BigEndian.PutUint32(bad[pos:], 0x7FFFFFFF)
	cases["长度超出"] = bad
	// moov 的长度小于盒子头
	bad2 := append([]byte(nil), good...)
	binary.BigEndian.PutUint32(bad2[pos:], 3)
	cases["长度太小"] = bad2
	// 64 位长度：写成很大的数
	bad3 := append([]byte(nil), good...)
	binary.BigEndian.PutUint32(bad3[pos:], 1)
	cases["64 位长度不对"] = bad3
	for name, data := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := parseMP4(bytes.NewReader(data), int64(len(data))); !IsRejected(err) {
				t.Fatalf("应不合格：%v", err)
			}
		})
	}
}

// 随机损坏一个合格的样本（改字节、截断、插入垃圾）几千次：不 panic，读的字节有上限。
func TestParseMP4RandomCorruption(t *testing.T) {
	seeds := [][]byte{mp4Bytes(defaultMP4()), func() []byte { o := defaultMP4(); o.moovAtEnd = true; return mp4Bytes(o) }(),
		func() []byte { o := defaultMP4(); o.version1 = true; o.audioFirst = true; return mp4Bytes(o) }()}
	r := rand.New(rand.NewPCG(1, 2))
	for i := 0; i < 3000; i++ {
		data := append([]byte(nil), seeds[i%len(seeds)]...)
		switch r.IntN(4) {
		case 0: // 改几个字节
			for k := 0; k < 1+r.IntN(8); k++ {
				data[r.IntN(len(data))] = byte(r.Uint32())
			}
		case 1: // 改盒子长度那样的 4 个字节
			p := r.IntN(len(data) - 4)
			binary.BigEndian.PutUint32(data[p:], r.Uint32())
		case 2: // 截断
			data = data[:r.IntN(len(data))]
		case 3: // 中间插一段垃圾
			p := r.IntN(len(data))
			junk := make([]byte, r.IntN(64))
			for k := range junk {
				junk[k] = byte(r.Uint32())
			}
			data = append(data[:p:p], append(junk, data[p:]...)...)
		}
		v, err := parseMP4(bytes.NewReader(data), int64(len(data)))
		if err == nil {
			_ = checkVideo(v)
		}
	}
}

// 模糊测试：go test 只跑种子；go test -fuzz=FuzzParseMP4 时随机变异。
func FuzzParseMP4(f *testing.F) {
	f.Add(mp4Bytes(defaultMP4()))
	o := defaultMP4()
	o.moovAtEnd = true
	f.Add(mp4Bytes(o))
	f.Add([]byte("\x00\x00\x00\x08ftyp"))
	f.Fuzz(func(t *testing.T, data []byte) {
		v, err := parseMP4(bytes.NewReader(data), int64(len(data)))
		if err == nil {
			_ = checkVideo(v)
		} else if !IsRejected(err) {
			t.Fatalf("错误应是不合格：%v", err)
		}
	})
}

// 读的字节有上限：一个塞满小盒子的 moov 不会被整个读进来。
func TestParseMP4ReadBudget(t *testing.T) {
	var kids []byte
	for i := 0; i < 3000; i++ {
		kids = append(kids, mp4Box("trak", mp4Box("mdia", mp4Box("hdlr", u32(0), u32(0), []byte("soun"), make([]byte, 400))))...)
	}
	data := append(mp4Box("ftyp", []byte("isom")), mp4Box("moov", mp4Box("mvhd", []byte{0, 0, 0, 0}, u32(0), u32(0), u32(1000),
		u32(1000), make([]byte, 80)), kids)...)
	counter := &countingReader{r: bytes.NewReader(data)}
	if _, err := parseMP4(counter, int64(len(data))); !IsRejected(err) {
		t.Fatalf("应不合格：%v", err)
	}
	if counter.n > mp4MaxRead+16 {
		t.Fatalf("读了 %d 字节，上限 %d", counter.n, mp4MaxRead)
	}
}

type countingReader struct {
	r *bytes.Reader
	n int64
}

func (c *countingReader) ReadAt(p []byte, off int64) (int, error) {
	n, err := c.r.ReadAt(p, off)
	c.n += int64(n)
	return n, err
}

func TestAspect16x9(t *testing.T) {
	for _, c := range []struct {
		w, h int
		ok   bool
	}{{1920, 1080, true}, {1280, 720, true}, {854, 480, true}, {1920, 1081, true}, {1440, 1080, false}, {1080, 1920, false},
		{1920, 1200, false}, {2560, 1080, false}, {1, 1, false}} {
		if got := aspect16x9(c.w, c.h); got != c.ok {
			t.Errorf("%d×%d：%v", c.w, c.h, got)
		}
	}
}
