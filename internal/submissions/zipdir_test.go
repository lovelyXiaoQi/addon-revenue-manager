package submissions

import (
	"archive/zip"
	"bytes"
	"encoding/binary"
	"runtime"
	"strings"
	"testing"
)

// 评审 H1 的几种构造：资源包的目录要在交给 archive/zip 之前被拒，并且检查时堆的增长只有几 MiB（archive/zip 读进这么多
// 条目要几十上百 MiB）。

// cdEntry 是一个最小的目录条目：46 字节固定头加名字（不带扩展字段、注释）。
func cdEntry(name string) []byte {
	b := make([]byte, zipDirEntryLen, zipDirEntryLen+len(name))
	binary.LittleEndian.PutUint32(b[0:], zipDirEntrySig)
	binary.LittleEndian.PutUint16(b[4:], 20)
	binary.LittleEndian.PutUint16(b[6:], 20)
	binary.LittleEndian.PutUint16(b[28:], uint16(len(name)))
	return append(b, name...)
}

// zipEnd 是一个目录结束记录。
func zipEnd(records uint16, dirSize, dirOffset uint32, comment string) []byte {
	b := make([]byte, zipEndLen, zipEndLen+len(comment))
	binary.LittleEndian.PutUint32(b[0:], zipEndSig)
	binary.LittleEndian.PutUint16(b[8:], records)
	binary.LittleEndian.PutUint16(b[10:], records)
	binary.LittleEndian.PutUint32(b[12:], dirSize)
	binary.LittleEndian.PutUint32(b[16:], dirOffset)
	binary.LittleEndian.PutUint16(b[20:], uint16(len(comment)))
	return append(b, comment...)
}

// manyEntries 造一个目录里有 n 个最小条目的包（开头 30 字节假装是一个本地文件头）。
func manyEntries(n int, records uint16, declaredSize int) []byte {
	var b bytes.Buffer
	b.Write([]byte("PK\x03\x04"))
	b.Write(make([]byte, 26))
	start := b.Len()
	e := cdEntry("a")
	for i := 0; i < n; i++ {
		b.Write(e)
	}
	size := b.Len() - start
	if declaredSize >= 0 {
		size = declaredSize
	}
	b.Write(zipEnd(records, uint32(size), uint32(b.Len()-size), ""))
	return b.Bytes()
}

// heapGrowth 是 fn 期间分配的字节数（TotalAlloc 只增不减，不受垃圾回收的时机影响）。
func heapGrowth(fn func()) uint64 {
	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	fn()
	runtime.ReadMemStats(&after)
	return after.TotalAlloc - before.TotalAlloc
}

const maxCheckGrowth = 4 << 20 // 检查一个包最多分配这么多（实际不到 200 KiB：两块结束记录的缓冲加一个 64 KiB 的读缓冲）

func TestZipDirectoryAttacks(t *testing.T) {
	cases := map[string]struct {
		data []byte
		want string
	}{
		// 条目数的低 16 位凑对（65536 + 7 个写成 7），目录大小写真实的（3 MiB，在上限以内）：自己数到 20001 个就停。
		"条目数低 16 位相同、实际很多": {manyEntries(65536+7, 7, -1), "条目太多"},
		// 评审的写法：条目数写 7、目录大小写 47，前面放着几十万个条目。目录和结束记录接得上，但从那里数只有 1 个条目。
		"目录大小写小、前面放着很多条目": {manyEntries(200000, 7, 47), "目录里有 1 个条目"},
		// 目录大小写真实的（9 MiB）：超过目录的上限。
		"目录很大": {manyEntries(200000, uint16(200000%65536), -1), "目录太大"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			var err error
			grow := heapGrowth(func() { _, err = inspectZip(bytes.NewReader(c.data), int64(len(c.data))) })
			if !IsRejected(err) || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("应在交给 archive/zip 之前拒收（%s）：%v", c.want, err)
			}
			if grow > maxCheckGrowth {
				t.Fatalf("检查分配了 %d 字节，上限 %d", grow, maxCheckGrowth)
			}
		})
	}
	// 对照：同一个包交给 archive/zip，内存远不止这些（这正是要挡在前面的原因）。
	data := manyEntries(65536+7, 7, -1)
	grow := heapGrowth(func() { _, _ = zip.NewReader(bytes.NewReader(data), int64(len(data))) })
	if grow <= 2*maxCheckGrowth {
		t.Fatalf("对照：archive/zip 读这个包只分配了 %d 字节，这个测试量不出差别了", grow)
	}
	t.Logf("对照：archive/zip 读同一个包分配了 %d MiB", grow>>20)
}

// 末尾带假的目录结束记录：真的结束记录的注释里藏着一个假的（条目 7、目录 47 字节、偏移随便写）。两边都按 archive/zip 的
// 规则从后往前找，看到的是同一个（假的那个），它和目录接不上，拒收。
func TestZipFakeEndRecord(t *testing.T) {
	real := zipBytes(t, map[string]string{"a.txt": "1", "b.txt": "2"})
	fake := zipEnd(7, 47, 1, "")
	// 把真的结束记录的注释长度改成正好盖住后面的假记录。
	data := append(append([]byte(nil), real...), fake...)
	eocd := bytes.LastIndex(real, []byte("PK\x05\x06"))
	binary.LittleEndian.PutUint16(data[eocd+20:], uint16(len(fake)))
	var err error
	grow := heapGrowth(func() { _, err = inspectZip(bytes.NewReader(data), int64(len(data))) })
	if !IsRejected(err) || grow > maxCheckGrowth {
		t.Fatalf("应拒收：%v（分配 %d）", err, grow)
	}
	// 签名落在最后 21 字节里（放不下一个结束记录）的：两边都不认它，按真的那个走，合格。
	tail := append(append([]byte(nil), real...), []byte("PK\x05\x06xyz")...)
	binary.LittleEndian.PutUint16(tail[eocd+20:], 7)
	if _, err := inspectZip(bytes.NewReader(tail), int64(len(tail))); err != nil {
		t.Fatalf("注释里有半个签名的合格包：%v", err)
	}
	// 结束记录的注释长度比后面剩下的长：archive/zip 认为没找到，这里也一样。
	bad := append([]byte(nil), real...)
	binary.LittleEndian.PutUint16(bad[eocd+20:], 100)
	if _, err := inspectZip(bytes.NewReader(bad), int64(len(bad))); !IsRejected(err) {
		t.Fatalf("注释放不下的应拒收：%v", err)
	}
	// 前面带别的数据（自解压包那样）：目录起点和偏移对不上，不收。
	prefixed := append([]byte("PK\x03\x04前面多了一段"), real...)
	if _, err := inspectZip(bytes.NewReader(prefixed), int64(len(prefixed))); !IsRejected(err) {
		t.Fatalf("前面带数据的应拒收：%v", err)
	}
}

// toZip64 把一个普通的 zip 改成带 zip64 目录结束记录的写法（目录后面接 zip64 结束记录、定位记录，再接字段写满 0xFF 的普通
// 结束记录）。
func toZip64(t *testing.T, plain []byte, records uint64) []byte {
	t.Helper()
	eocd := bytes.LastIndex(plain, []byte("PK\x05\x06"))
	dirSize := uint64(binary.LittleEndian.Uint32(plain[eocd+12:]))
	dirOff := uint64(binary.LittleEndian.Uint32(plain[eocd+16:]))
	out := append([]byte(nil), plain[:eocd]...)
	z64 := make([]byte, zip64EndLen)
	binary.LittleEndian.PutUint32(z64[0:], zip64EndSig)
	binary.LittleEndian.PutUint64(z64[4:], zip64EndLen-12)
	binary.LittleEndian.PutUint64(z64[24:], records)
	binary.LittleEndian.PutUint64(z64[32:], records)
	binary.LittleEndian.PutUint64(z64[40:], dirSize)
	binary.LittleEndian.PutUint64(z64[48:], dirOff)
	z64Off := uint64(len(out))
	out = append(out, z64...)
	loc := make([]byte, zip64LocLen)
	binary.LittleEndian.PutUint32(loc[0:], zip64LocSig)
	binary.LittleEndian.PutUint64(loc[8:], z64Off)
	binary.LittleEndian.PutUint32(loc[16:], 1)
	out = append(out, loc...)
	end := zipEnd(0xffff, 0xffffffff, 0xffffffff, "")
	return append(out, end...)
}

// zip64 的合格包能过（archive/zip 也读得出同样的条目）；zip64 里写的条目数很多、和目录对不上的拒收。
func TestZip64Directory(t *testing.T) {
	plain := zipBytes(t, map[string]string{"manifest.json": manifest("包", "u"), "a/b.txt": "x"})
	data := toZip64(t, plain, 2)
	if _, err := zip.NewReader(bytes.NewReader(data), int64(len(data))); err != nil {
		t.Fatalf("构造的 zip64 包 archive/zip 都读不了：%v", err)
	}
	m, err := inspectZip(bytes.NewReader(data), int64(len(data)))
	if err != nil || m.Entries != 2 || len(m.Manifests) != 1 {
		t.Fatalf("zip64 的合格包：%+v %v", m, err)
	}
	for records, want := range map[uint64]string{70000: "条目太多", 3: "目录结束记录写的是 3 个"} {
		bad := toZip64(t, plain, records)
		var err error
		grow := heapGrowth(func() { _, err = inspectZip(bytes.NewReader(bad), int64(len(bad))) })
		if !IsRejected(err) || !strings.Contains(err.Error(), want) || grow > maxCheckGrowth {
			t.Fatalf("zip64 写了 %d 个：%v（分配 %d）", records, err, grow)
		}
	}
}

// 评审 M1：600 个名字是 1000 个汉字的条目，meta 不超过 MaxMetaBytes、标出截断、给出真实的条目数；库里已有的超大 meta 读出来
// 也按上限给。
func TestZipMetaCapped(t *testing.T) {
	entries := map[string]string{}
	for i := 0; i < 600; i++ {
		entries[itoa(int64(i))+strings.Repeat("长", 1000)] = "x"
	}
	entries["pack/manifest.json"] = `{"header": {"name": "` + strings.Repeat("名", 500) + `", "uuid": "` + strings.Repeat("u", 200) +
		`", "version": [1, 0, 0]}, "modules": [` + strings.Repeat(`{"type": "data"},`, 30) + `{"type": "` + strings.Repeat("模", 100) + `"}]}`
	data := zipBytes(t, entries)
	m, err := inspectZip(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	raw := fitZipMeta(m)
	if len(raw) > MaxMetaBytes || !m.Truncated || m.Entries != 601 || len(m.Files) == 0 {
		t.Fatalf("meta %d 字节，截断=%v，条目 %d，列出 %d", len(raw), m.Truncated, m.Entries, len(m.Files))
	}
	for _, f := range m.Files {
		if n := len([]rune(f.Path)); n > MaxMetaPathRunes {
			t.Fatalf("路径 %d 个字", n)
		}
	}
	if len(m.Manifests) != 1 || len([]rune(m.Manifests[0].Name)) > maxManifestNameRunes || len(m.Manifests[0].Modules) > maxManifestModules ||
		len(m.Manifests[0].UUID) > 64 {
		t.Fatalf("manifest：%+v", m.Manifests)
	}
	// 库里已有的（上限之前写进去的）：500 个 1000 字的路径，读出来不超过上限。
	old := zipMeta{Entries: 500, Files: make([]zipFile, 500), Manifests: []manifestInfo{}}
	for i := range old.Files {
		old.Files[i] = zipFile{Path: strings.Repeat("旧", 1000), Size: 1}
	}
	big := fitZipMetaRaw(t, old)
	if got := capMeta(big); len(got) > MaxMetaBytes || !strings.Contains(string(got), `"truncated":true`) ||
		!strings.Contains(string(got), `"entries":500`) {
		t.Fatalf("库里的超大 meta：%d 字节", len(got))
	}
	if got := capMeta([]byte(strings.Repeat("x", MaxMetaBytes+1))); string(got) != `{"truncated":true}` {
		t.Fatalf("认不出的超大 meta：%s", got[:40])
	}
	small := []byte(`{"format":"png","width":1,"height":1}`)
	if got := capMeta(small); string(got) != string(small) {
		t.Fatal("小的原样给")
	}
}

// fitZipMetaRaw 是不经过上限的原样编码（模拟上限之前写进库的行）。
func fitZipMetaRaw(t *testing.T, m zipMeta) []byte {
	t.Helper()
	var b strings.Builder
	b.WriteString(`{"entries":500,"unpacked_size":500,"files":[`)
	for i, f := range m.Files {
		if i > 0 {
			b.WriteString(",")
		}
		b.WriteString(`{"path":"` + f.Path + `","size":1}`)
	}
	b.WriteString(`],"manifests":[]}`)
	if b.Len() <= MaxMetaBytes {
		t.Fatal("构造的 meta 应超过上限")
	}
	return []byte(b.String())
}
