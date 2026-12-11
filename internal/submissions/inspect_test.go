package submissions

import (
	"archive/zip"
	"bytes"
	"compress/flate"
	"context"
	"encoding/binary"
	"encoding/json"
	"hash/crc32"
	"strings"
	"testing"
)

func inspectBytes(t *testing.T, s *Store, role string, slot *int, name string, data []byte) (inspected, error) {
	t.Helper()
	sub := &Submission{AccountID: 1, Platform: "pe"}
	return s.inspect(context.Background(), sub, role, slot, name, bytes.NewReader(data), int64(len(data)))
}

// pngHeader 造一个只有 IHDR 的 PNG（宽高随便写），CRC 算对。
func pngHeader(w, h uint32) []byte {
	ihdr := make([]byte, 13)
	binary.BigEndian.PutUint32(ihdr[0:], w)
	binary.BigEndian.PutUint32(ihdr[4:], h)
	ihdr[8], ihdr[9] = 8, 2
	chunk := append([]byte("IHDR"), ihdr...)
	out := append([]byte(nil), pngMagic...)
	out = binary.BigEndian.AppendUint32(out, 13)
	out = append(out, chunk...)
	out = binary.BigEndian.AppendUint32(out, crc32.ChecksumIEEE(chunk))
	return out
}

// 图片：PNG、JPEG 都认，宽高记进 meta；扩展名和文件头对不上、HTML 冒充、太大的尺寸、视频封面尺寸不对都拒。
func TestInspectImages(t *testing.T) {
	s := New(nil, t.TempDir())
	for _, c := range []struct {
		role, name string
		data       []byte
		ct         string
		w, h       int
	}{
		{RoleDetailImage, "插图.png", pngBytes(t, 40, 30), "image/png", 40, 30},
		{RoleProof, "证明.JPG", jpegBytes(t, 64, 48), "image/jpeg", 64, 48},
		{RoleProof, "证明.jpeg", jpegBytes(t, 64, 48), "image/jpeg", 64, 48},
		{RoleVideoCover, "封面.png", pngBytes(t, 992, 558), "image/png", 992, 558},
		{RoleImage, "图.png", pngHeader(8192, 8192), "image/png", 8192, 8192},
	} {
		var slot *int
		if c.role == RoleImage {
			slot = slotPtr(1)
		}
		got, err := inspectBytes(t, s, c.role, slot, c.name, c.data)
		if err != nil {
			t.Fatalf("%s：%v", c.name, err)
		}
		m := got.Meta.(imageMeta)
		if got.ContentType != c.ct || m.Width != c.w || m.Height != c.h {
			t.Fatalf("%s：%+v", c.name, got)
		}
	}
	for name, c := range map[string]struct {
		role, name string
		data       []byte
	}{
		"HTML 冒充 .png":   {RoleDetailImage, "x.png", []byte("<html><script>alert(1)</script></html>")},
		"JPEG 写成 .png":   {RoleDetailImage, "x.png", jpegBytes(t, 10, 10)},
		"PNG 写成 .jpg":    {RoleDetailImage, "x.jpg", pngBytes(t, 10, 10)},
		"GIF":            {RoleDetailImage, "x.gif", []byte("GIF89a......")},
		"宽超过 8192":       {RoleDetailImage, "x.png", pngHeader(8193, 10)},
		"高超过 8192":       {RoleProof, "x.png", pngHeader(10, 100000)},
		"宽高为 0":          {RoleProof, "x.png", pngHeader(0, 10)},
		"视频封面不是 992×558": {RoleVideoCover, "x.png", pngBytes(t, 990, 558)},
		"损坏的 PNG":        {RoleProof, "x.png", append(append([]byte(nil), pngMagic...), "垃圾"...)},
		"空文件":            {RoleProof, "x.png", nil},
	} {
		if _, err := inspectBytes(t, s, c.role, nil, c.name, c.data); !IsRejected(err) {
			t.Errorf("%s：应不合格：%v", name, err)
		}
	}
	big := append(pngBytes(t, 10, 10), make([]byte, MaxImageBytes)...)
	if _, err := inspectBytes(t, s, RoleDetailImage, nil, "big.png", big); !IsRejected(err) || !strings.Contains(err.Error(), "10 MiB") {
		t.Errorf("超过 10 MiB 应不合格：%v", err)
	}
}

// 宣传图按图位的尺寸查：知道图位表时，尺寸不对、没有这个图位都拒，说明里写两边的尺寸；还没读到、读失败时不查。
type fixedSlots struct {
	status string
	slots  []Slot
}

func (f fixedSlots) Slots(context.Context, int64, string) (SlotSet, error) {
	return SlotSet{Status: f.status, Slots: f.slots}, nil
}

func TestInspectSlotSize(t *testing.T) {
	s := New(nil, t.TempDir())
	img := pngBytes(t, 120, 60)
	if _, err := inspectBytes(t, s, RoleImage, slotPtr(2), "a.png", img); err != nil {
		t.Fatalf("不知道图位时不查：%v", err)
	}
	slots := []Slot{{ID: 2, Title: "迭代ICON", Width: 120, Height: 60}, {ID: 3, Title: "组件ICON", Width: 100, Height: 100}}
	s.Slots = fixedSlots{SlotsFailed, slots}
	if _, err := inspectBytes(t, s, RoleImage, slotPtr(9), "a.png", img); err != nil {
		t.Fatalf("配置读失败时不查：%v", err)
	}
	s.Slots = fixedSlots{SlotsReady, slots}
	if _, err := inspectBytes(t, s, RoleImage, slotPtr(2), "a.png", img); err != nil {
		t.Fatalf("尺寸对：%v", err)
	}
	if _, err := inspectBytes(t, s, RoleImage, slotPtr(3), "a.png", img); !IsRejected(err) ||
		!strings.Contains(err.Error(), "图位 3（组件ICON）要 100×100，传的是 120×60") {
		t.Fatalf("尺寸不对应拒：%v", err)
	}
	if _, err := inspectBytes(t, s, RoleImage, slotPtr(9), "a.png", img); !IsRejected(err) ||
		!strings.Contains(err.Error(), "这个账号的手机版没有图位 9（有的图位：2、3）") {
		t.Fatalf("没有这个图位应拒：%v", err)
	}
}

// 视频：合格的记下时长、编码、宽高；扩展名不是 mp4、内容不是 MP4 的拒。
func TestInspectVideo(t *testing.T) {
	s := New(nil, t.TempDir())
	got, err := inspectBytes(t, s, RoleVideo, nil, "宣传.MP4", mp4Bytes(defaultMP4()))
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(got.Meta)
	if got.ContentType != "video/mp4" || string(raw) != `{"duration_ms":30000,"codec":"avc1","width":1920,"height":1080}` {
		t.Fatalf("%s %s", got.ContentType, raw)
	}
	if _, err := inspectBytes(t, s, RoleVideo, nil, "宣传.mov", mp4Bytes(defaultMP4())); !IsRejected(err) {
		t.Fatalf(".mov 应不合格：%v", err)
	}
	if _, err := inspectBytes(t, s, RoleVideo, nil, "宣传.mp4", pngBytes(t, 10, 10)); !IsRejected(err) {
		t.Fatalf("PNG 冒充应不合格：%v", err)
	}
}

// 资源包：清单摘要（条目数、解压后总大小、按路径排好的前 500 个、manifest.json 的 header 和 modules）；manifest 解析不了
// 就略过不拒。
func TestInspectZip(t *testing.T) {
	s := New(nil, t.TempDir())
	entries := map[string]string{
		"behavior_pack/manifest.json":   manifest("行为包", "11111111-1111-1111-1111-111111111111"),
		"resource_pack/manifest.json":   `{"header": {"name": "资源包", "uuid": "2", "version": "1.2.3"}, "modules": [{"type": "resources"}]}`,
		"broken/manifest.json":          `{ // 带注释的 manifest，标准 JSON 解析不了` + "\n}",
		"behavior_pack/scripts/main.py": "print(1)",
		"z.txt":                         strings.Repeat("z", 1000),
	}
	for _, ext := range []string{"zip", "mcpack", "mcaddon", "mcworld"} {
		got, err := inspectBytes(t, s, RolePackage, nil, "包."+ext, zipBytes(t, entries))
		if err != nil {
			t.Fatalf("%s：%v", ext, err)
		}
		m := got.Meta.(*zipMeta)
		if got.ContentType != "application/zip" || m.Entries != 5 || m.UnpackedSize != int64(len(strings.Join(func() []string {
			var v []string
			for _, s := range entries {
				v = append(v, s)
			}
			return v
		}(), ""))) {
			t.Fatalf("%s：%+v", ext, m)
		}
		if m.Files[0].Path != "behavior_pack/manifest.json" || m.Files[4].Path != "z.txt" || m.Files[4].Size != 1000 {
			t.Fatalf("清单：%+v", m.Files)
		}
		if len(m.Manifests) != 2 || m.Manifests[0].Name != "行为包" || string(m.Manifests[0].Version) != "[1,0,0]" ||
			m.Manifests[0].Modules[0] != "data" || m.Manifests[1].Name != "资源包" || string(m.Manifests[1].Version) != `"1.2.3"` {
			t.Fatalf("manifest：%+v", m.Manifests)
		}
	}
	// 只列前 500 个，按路径。
	many := map[string]string{}
	for i := 0; i < 600; i++ {
		many[strings.Repeat("d/", 1)+string(rune('a'+i%26))+strings.Repeat("x", i%7)+"_"+itoa(int64(i))] = "1"
	}
	got, err := inspectBytes(t, s, RolePackage, nil, "多.zip", zipBytes(t, many))
	if err != nil {
		t.Fatal(err)
	}
	m := got.Meta.(*zipMeta)
	if m.Entries != 600 || len(m.Files) != ZipListedEntries {
		t.Fatalf("条目 %d，列出 %d", m.Entries, len(m.Files))
	}
	for i := 1; i < len(m.Files); i++ {
		if m.Files[i-1].Path > m.Files[i].Path {
			t.Fatal("清单要按路径排")
		}
	}
	// manifest.json 最多读 8 个。
	ten := map[string]string{}
	for i := 0; i < 10; i++ {
		ten["p"+itoa(int64(i))+"/manifest.json"] = manifest("包"+itoa(int64(i)), "u")
	}
	got, _ = inspectBytes(t, s, RolePackage, nil, "十.zip", zipBytes(t, ten))
	if n := len(got.Meta.(*zipMeta).Manifests); n != MaxManifests {
		t.Fatalf("读了 %d 个 manifest", n)
	}
}

// 复查 N4：manifest.json 的压缩数据前面垫着很多"空块"（不出一个字节，只限解出来的字节挡不住）：压缩后超过 1 MiB 的不读
// （包照收）；1 MiB 以内的照常读出来。
func TestInspectZipManifestCompressedLimit(t *testing.T) {
	s := New(nil, t.TempDir())
	body := []byte(manifest("垫过的包", "u"))
	build := func(emptyBlocks int) []byte {
		t.Helper()
		var deflated bytes.Buffer
		for i := 0; i < emptyBlocks; i++ {
			deflated.Write([]byte{0x00, 0x00, 0x00, 0xff, 0xff}) // 空的 stored 块（不是最后一块）：5 字节，不出一个字节
		}
		fw, _ := flate.NewWriter(&deflated, flate.BestCompression)
		_, _ = fw.Write(body)
		_ = fw.Close()
		var b bytes.Buffer
		zw := zip.NewWriter(&b)
		w, err := zw.CreateRaw(&zip.FileHeader{Name: "bp/manifest.json", Method: zip.Deflate, CRC32: crc32.ChecksumIEEE(body),
			CompressedSize64: uint64(deflated.Len()), UncompressedSize64: uint64(len(body))})
		if err != nil {
			t.Fatal(err)
		}
		_, _ = w.Write(deflated.Bytes())
		if err := zw.Close(); err != nil {
			t.Fatal(err)
		}
		return b.Bytes()
	}
	got, err := inspectBytes(t, s, RolePackage, nil, "a.zip", build(200_000)) // 压缩后约 1000 KB
	if err != nil {
		t.Fatal(err)
	}
	if m := got.Meta.(*zipMeta); len(m.Manifests) != 1 || m.Manifests[0].Name != "垫过的包" {
		t.Fatalf("1 MiB 以内照常读：%+v", m.Manifests)
	}
	got, err = inspectBytes(t, s, RolePackage, nil, "b.zip", build(220_000)) // 压缩后约 1.05 MiB
	if err != nil {
		t.Fatal(err)
	}
	if m := got.Meta.(*zipMeta); m.Entries != 1 || len(m.Manifests) != 0 {
		t.Fatalf("超过 1 MiB 的不读、包照收：%+v", m)
	}
}

// rawZip 造一个目录里的条目信息可以随便写的 zip（声明的解压后大小、条目名）。
func rawZip(t *testing.T, files ...zip.FileHeader) []byte {
	t.Helper()
	var b bytes.Buffer
	zw := zip.NewWriter(&b)
	for _, fh := range files {
		fh := fh
		fh.Method = zip.Store
		w, err := zw.CreateRaw(&fh)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(make([]byte, fh.CompressedSize64)); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// 压缩炸弹（目录里声明的解压后很大）、路径穿越、绝对路径、盘符、条目太多、不是 zip、空 zip 都拒。
func TestInspectZipRejects(t *testing.T) {
	s := New(nil, t.TempDir())
	cases := map[string]struct {
		name string
		data []byte
	}{
		"压缩炸弹（一个条目声明 3 GiB）": {"a.zip", rawZip(t, zip.FileHeader{Name: "bomb.bin", CompressedSize64: 10, UncompressedSize64: 3 << 30})},
		"压缩炸弹（加起来超过 2 GiB）": {"a.zip", rawZip(t,
			zip.FileHeader{Name: "a.bin", CompressedSize64: 10, UncompressedSize64: 1500 << 20},
			zip.FileHeader{Name: "b.bin", CompressedSize64: 10, UncompressedSize64: 1500 << 20})},
		"路径穿越":    {"a.zip", zipBytes(t, map[string]string{"ok.txt": "1", "../../etc/passwd": "x"})},
		"中间的 ..":  {"a.zip", zipBytes(t, map[string]string{"a/../../b.txt": "x"})},
		"反斜杠穿越":   {"a.zip", zipBytes(t, map[string]string{`a\..\..\b.txt`: "x"})},
		"绝对路径":    {"a.zip", zipBytes(t, map[string]string{"/etc/passwd": "x"})},
		"盘符":      {"a.mcpack", zipBytes(t, map[string]string{"C:/Windows/x.dll": "x"})},
		"不是 zip":  {"a.zip", []byte("<html>不是 zip</html>")},
		"空 zip":   {"a.zip", zipBytes(t, map[string]string{})},
		"扩展名不对":   {"a.rar", zipBytes(t, map[string]string{"a": "1"})},
		"zip 被截断": {"a.zip", zipBytes(t, map[string]string{"a": strings.Repeat("a", 100)})[:60]},
	}
	for name, c := range cases {
		_, err := inspectBytes(t, s, RolePackage, nil, c.name, c.data)
		if !IsRejected(err) {
			t.Errorf("%s：应不合格：%v", name, err)
			continue
		}
		want := map[string]string{"路径穿越": "不安全", "中间的 ..": "不安全", "反斜杠穿越": "不安全", "绝对路径": "不安全", "盘符": "不安全",
			"压缩炸弹（一个条目声明 3 GiB）": "解压后太大", "压缩炸弹（加起来超过 2 GiB）": "解压后太大"}[name]
		if !strings.Contains(err.Error(), want) {
			t.Errorf("%s：原因 %q 里应有 %q", name, err.Error(), want)
		}
	}
	// 条目太多：目录结束记录里写的条目数超过上限，在 archive/zip 读目录之前就挡住。
	data := zipBytes(t, map[string]string{"a": "1"})
	eocd := bytes.LastIndex(data, []byte("PK\x05\x06"))
	binary.LittleEndian.PutUint16(data[eocd+8:], 30000)
	binary.LittleEndian.PutUint16(data[eocd+10:], 30000)
	if _, err := inspectBytes(t, s, RolePackage, nil, "a.zip", data); !IsRejected(err) || !strings.Contains(err.Error(), "条目太多") {
		t.Errorf("条目太多应不合格：%v", err)
	}
}

func TestBadZipPath(t *testing.T) {
	for p, bad := range map[string]bool{"a/b.txt": false, "a/..b/c": false, "..a": false, "a/./b": false, "../a": true,
		"a/../b": true, `a\..\b`: true, "/a": true, `\a`: true, "C:/a": true, "c:a": true, "": true, "a\x00b": true} {
		if got := badZipPath(p) != ""; got != bad {
			t.Errorf("%q：%v", p, got)
		}
	}
}
