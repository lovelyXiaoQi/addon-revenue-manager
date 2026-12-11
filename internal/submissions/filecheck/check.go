package filecheck

import (
	"archive/zip"
	"bytes"
	"compress/flate"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"image/png"
	"io"
	"path"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"
)

// 文件进门时的检查（文件还在临时位置时做；不合格的回 422 file_rejected，detail 说清为什么，临时文件删掉、会话结束）：
//
//   - 都要：扩展名和文件头对得上；实际大小在这种用途的上限内；
//   - 图片（宣传图、视频封面、授权证明、详情插图）：PNG 或 JPEG，只读文件头拿宽高（image.DecodeConfig，不解码整张图），
//     宽高都不超过 MaxImageSide；视频封面必须是 VideoCoverWidth × VideoCoverHeight；宣传图按图位的尺寸查（SlotSource，
//     现在总是不知道，不知道就不查）；
//   - 视频：MP4，用自己的小解析器读时长、视频轨的编码和宽高（mp4.go）；≤ MaxVideoSeconds 秒、H.264（avc1 / avc3）、
//     横的 16:9（容差 5%）；读不出来的按不合格；
//   - 资源包：扩展名 zip、mcpack、mcaddon、mcworld，都当 zip 打开，只读目录、不解压到盘上：先自己核对、数一遍目录
//     （zipdir.go：目录和结束记录接得上、目录 ≤ MaxZipDirectory、条目 ≤ MaxZipEntries），目录里声明的解压后总大小
//     ≤ MaxZipUnpacked、路径里有 ..、绝对路径、盘符的条目拒；清单摘要记进 meta（≤ MaxMetaBytes，见 meta.go）。

// Result 是检查认出来的东西：ContentType 和存进库的 meta（ImageMeta、*VideoMeta、*ZipMeta）。
type Result struct {
	ContentType string
	Meta        any
}

var (
	pngMagic  = []byte("\x89PNG\r\n\x1a\n")
	jpegMagic = []byte{0xFF, 0xD8, 0xFF}
	zipMagic  = []byte("PK\x03\x04")
)

// PNGMagic 是 PNG 文件头的一份副本（不导出可变的切片：谁改了它都会影响进门检查）。
func PNGMagic() []byte { return bytes.Clone(pngMagic) }

// Extension 是文件名的扩展名（小写，不带点）。
func Extension(name string) string {
	i := strings.LastIndexByte(name, '.')
	if i < 0 || i == len(name)-1 {
		return ""
	}
	return strings.ToLower(name[i+1:])
}

// AllowedExts 是每种用途认的扩展名。
func AllowedExts(role string) []string {
	switch role {
	case RolePackage:
		return []string{"zip", "mcpack", "mcaddon", "mcworld"}
	case RoleVideo:
		return []string{"mp4"}
	case RoleImage, RoleVideoCover, RoleProof, RoleDetailImage, RolePCImage:
		return []string{"png", "jpg", "jpeg"}
	}
	return nil
}

func ExtAllowed(role, ext string) bool {
	for _, e := range AllowedExts(role) {
		if e == ext {
			return true
		}
	}
	return false
}

func readHead(r io.ReaderAt, size int64, n int) []byte {
	n = int(min(int64(n), size))
	buf := make([]byte, n)
	got, _ := r.ReadAt(buf, 0)
	return buf[:got]
}

// SlotCheck 是宣传图此刻要对的图位：Known 为假时不查（图位配置还没读到）；Found 为假时 Missing 是"没有这个图位"的说明；
// Label 是写进说明的图位（编号加名字）。
type SlotCheck struct {
	Known, Found  bool
	Width, Height int
	Label         string
	Missing       string
}

// CheckSlot 是宣传图对图位：配置读到了（Known）时，图位要在、宽高要等于图位的。
func CheckSlot(img ImageMeta, sl SlotCheck) error {
	switch {
	case sl.Known && !sl.Found:
		return rejected("%s", sl.Missing)
	case sl.Known && (img.Width != sl.Width || img.Height != sl.Height):
		return rejected("%s要 %d×%d，传的是 %d×%d", sl.Label, sl.Width, sl.Height, img.Width, img.Height)
	}
	return nil
}

// SlotLabel 是图位写进说明的样子：编号加名字。
func SlotLabel(id int, title string) string {
	if title == "" {
		return fmt.Sprintf("图位 %d", id)
	}
	return fmt.Sprintf("图位 %d（%s）", id, title)
}

// Inspect 是文件进门的检查（不依赖数据库，平台收文件和命令行客户端在本地预查用同一份代码）：role 是用途，name 是文件名
// （只看扩展名），r、size 是内容。宣传图（RoleImage）要对图位时 slot 给出此刻的图位（只在图片本身合格之后才调）；别的
// 用途 slot 可以是 nil。不合格的返回 422 file_rejected（apperr），说明是给人看的中文。
func Inspect(role, name string, r io.ReaderAt, size int64, slot func() (SlotCheck, error)) (Result, error) {
	if limit := FileLimit(role); size > limit {
		return Result{}, rejected("%s不能超过 %s（这个文件 %s）", RoleLabel(role), SizeText(limit), SizeText(size))
	}
	ext := Extension(name)
	if !ExtAllowed(role, ext) {
		return Result{}, rejected("%s只能是 %s 文件", RoleLabel(role), strings.Join(AllowedExts(role), "、"))
	}
	switch role {
	case RolePackage:
		if !bytes.HasPrefix(readHead(r, size, 4), zipMagic) {
			return Result{}, rejected("文件内容不是 zip（扩展名是 .%s）", ext)
		}
		meta, err := InspectZip(r, size)
		if err != nil {
			return Result{}, err
		}
		return Result{ContentType: "application/zip", Meta: meta}, nil
	case RoleVideo:
		v, err := ParseMP4(r, size)
		if err != nil {
			return Result{}, err
		}
		if err := CheckVideo(v); err != nil {
			return Result{}, err
		}
		return Result{ContentType: "video/mp4", Meta: v}, nil
	}
	img, err := InspectImage(r, size, ext)
	if err != nil {
		return Result{}, err
	}
	switch role {
	case RoleVideoCover:
		if img.Width != VideoCoverWidth || img.Height != VideoCoverHeight {
			return Result{}, rejected("视频封面要 %d×%d（这张 %d×%d）", VideoCoverWidth, VideoCoverHeight, img.Width, img.Height)
		}
	case RoleImage, RolePCImage:
		// 按这一刻的图位配置查（还没读到时不查）。平台建会话时已经查过有没有这个图位，这里再查一遍：中间配置可能变了。
		if slot != nil {
			sl, err := slot()
			if err != nil {
				return Result{}, err
			}
			if err := CheckSlot(img, sl); err != nil {
				return Result{}, err
			}
		}
	}
	ct := "image/png"
	if img.Format == "jpeg" {
		ct = "image/jpeg"
	}
	return Result{ContentType: ct, Meta: img}, nil
}

// ImageMeta 是图片的 meta。
type ImageMeta struct {
	Format string `json:"format"`
	Width  int    `json:"width"`
	Height int    `json:"height"`
}

// InspectImage 认出 PNG、JPEG 并读宽高：文件头要和扩展名对得上（.png 是 PNG，.jpg / .jpeg 是 JPEG）。
func InspectImage(r io.ReaderAt, size int64, ext string) (ImageMeta, error) {
	head := readHead(r, size, len(pngMagic))
	var format string
	switch {
	case bytes.HasPrefix(head, pngMagic):
		format = "png"
	case bytes.HasPrefix(head, jpegMagic):
		format = "jpeg"
	default:
		return ImageMeta{}, rejected("文件内容不是 PNG 或 JPEG 图片（扩展名是 .%s）", ext)
	}
	if (format == "png") != (ext == "png") {
		return ImageMeta{}, rejected("扩展名 .%s 和文件内容（%s）对不上", ext, strings.ToUpper(format))
	}
	sr := io.NewSectionReader(r, 0, size)
	var cfg image.Config
	var err error
	if format == "png" {
		cfg, err = png.DecodeConfig(sr)
	} else {
		cfg, err = jpeg.DecodeConfig(sr)
	}
	if err != nil {
		return ImageMeta{}, rejected("读不出图片的尺寸：文件可能已损坏")
	}
	if cfg.Width <= 0 || cfg.Height <= 0 {
		return ImageMeta{}, rejected("图片的尺寸不对（%d×%d）", cfg.Width, cfg.Height)
	}
	if cfg.Width > MaxImageSide || cfg.Height > MaxImageSide {
		return ImageMeta{}, rejected("图片的宽高都不能超过 %d（这张 %d×%d）", MaxImageSide, cfg.Width, cfg.Height)
	}
	return ImageMeta{Format: format, Width: cfg.Width, Height: cfg.Height}, nil
}

// ───────────────────────── 资源包 ─────────────────────────

// ZipMeta 是资源包的清单摘要（不超过 MaxMetaBytes，见 meta.go）。Entries、UnpackedSize 总是真实的；Files 只列按路径排的
// 前 ZipListedEntries 个，路径、manifest 的字段截过、或者为了压到上限去掉过一些时 Truncated 为真。
type ZipMeta struct {
	Entries      int            `json:"entries"`
	UnpackedSize int64          `json:"unpacked_size"`
	Files        []ZipFile      `json:"files"`
	Manifests    []ManifestInfo `json:"manifests"`
	Truncated    bool           `json:"truncated,omitempty"`
}

type ZipFile struct {
	Path string `json:"path"`
	Size int64  `json:"size"`
}

type ManifestInfo struct {
	Path    string          `json:"path"`
	Name    string          `json:"name"`
	UUID    string          `json:"uuid"`
	Version json.RawMessage `json:"version,omitempty"`
	Modules []string        `json:"modules"`
}

// InspectZip 只读 zip 的目录（和最多 MaxManifests 个 manifest.json 的开头），不解压到盘上。交给 archive/zip 之前先自己
// 核对、数一遍目录（zipdir.go）：它读进内存的条目不会超过 MaxZipEntries 个、目录不会超过 MaxZipDirectory。
func InspectZip(r io.ReaderAt, size int64) (*ZipMeta, error) {
	if _, err := checkZipDirectory(r, size); err != nil {
		return nil, err
	}
	zr, err := zip.NewReader(r, size)
	if errors.Is(err, zip.ErrInsecurePath) {
		return nil, rejected("资源包里有不安全的路径（..、绝对路径或盘符）")
	}
	if err != nil {
		return nil, rejected("资源包打不开：不是合规的 zip 文件")
	}
	if len(zr.File) > MaxZipEntries {
		return nil, rejected("资源包里的条目太多（%d 个，上限 %d）", len(zr.File), MaxZipEntries)
	}
	if len(zr.File) == 0 {
		return nil, rejected("资源包是空的")
	}
	meta := &ZipMeta{Entries: len(zr.File), Files: []ZipFile{}, Manifests: []ManifestInfo{}}
	all := make([]ZipFile, 0, len(zr.File))
	var manifests []*zip.File
	for _, f := range zr.File {
		if reason := BadZipPath(f.Name); reason != "" {
			return nil, rejected("资源包里有不安全的路径：%s（%s）", shortPath(f.Name), reason)
		}
		// 目录里声明的解压后大小：任何一个、或者加起来超过上限都拒（防压缩炸弹）。
		if f.UncompressedSize64 > MaxZipUnpacked || uint64(meta.UnpackedSize)+f.UncompressedSize64 > MaxZipUnpacked {
			return nil, rejected("资源包解压后太大（目录里声明的超过 %s）", SizeText(MaxZipUnpacked))
		}
		meta.UnpackedSize += int64(f.UncompressedSize64)
		p := strings.ReplaceAll(f.Name, "\\", "/")
		all = append(all, ZipFile{Path: p, Size: int64(f.UncompressedSize64)})
		if !f.FileInfo().IsDir() && strings.EqualFold(path.Base(p), "manifest.json") {
			manifests = append(manifests, f)
		}
	}
	sort.SliceStable(all, func(i, j int) bool { return all[i].Path < all[j].Path })
	if len(all) > ZipListedEntries {
		all, meta.Truncated = all[:ZipListedEntries], true
	}
	meta.Files = all
	sort.SliceStable(manifests, func(i, j int) bool { return manifests[i].Name < manifests[j].Name })
	for _, f := range manifests {
		if len(meta.Manifests) >= MaxManifests {
			break
		}
		if m, ok := readManifest(f); ok {
			meta.Manifests = append(meta.Manifests, m)
		}
	}
	FitZipMeta(meta) // 截断各字段、压到 MaxMetaBytes 以内（就地改 meta）
	return meta, nil
}

// BadZipPath：条目路径不安全时说明原因（..、绝对路径、盘符、空字节、太长），没问题时为空。
func BadZipPath(name string) string {
	switch {
	case name == "":
		return "空路径"
	case strings.IndexByte(name, 0) >= 0:
		return "路径里有空字节"
	case utf8.RuneCountInString(name) > MaxZipPathRunes:
		return "路径太长"
	}
	p := strings.ReplaceAll(name, "\\", "/")
	if strings.HasPrefix(p, "/") {
		return "绝对路径"
	}
	if len(p) >= 2 && p[1] == ':' && (p[0]|0x20 >= 'a' && p[0]|0x20 <= 'z') {
		return "盘符"
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == ".." {
			return "路径里有 .."
		}
	}
	return ""
}

func shortPath(p string) string {
	p = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return '?'
		}
		return r
	}, p)
	if utf8.RuneCountInString(p) > 80 {
		return string([]rune(p)[:79]) + "…"
	}
	return p
}

// readManifest 读一个 manifest.json 的开头（最多 MaxManifestBytes）取 header 和 modules；读不出、不是 JSON（基岩版的
// manifest 有时带注释）就略过，不拒。
//
// 读进去的压缩数据也有上限（复查 N4）：目录里写的压缩后大小超过 MaxManifestCompressed 的不读；读的时候自己解压
// （OpenRaw 加 flate），底下只读 MaxManifestCompressed 字节——很长的"空 deflate 块"不出一个字节，只限解出来的字节挡不住。
// 不核对 CRC（读的只是开头，本来也不拒）。
func readManifest(f *zip.File) (ManifestInfo, bool) {
	if (f.Method != zip.Store && f.Method != zip.Deflate) || f.CompressedSize64 > MaxManifestCompressed {
		return ManifestInfo{}, false
	}
	compressed, err := f.OpenRaw()
	if err != nil {
		return ManifestInfo{}, false
	}
	src := io.LimitReader(compressed, MaxManifestCompressed)
	if f.Method == zip.Deflate {
		fr := flate.NewReader(src)
		defer fr.Close()
		src = fr
	}
	raw, err := io.ReadAll(io.LimitReader(src, MaxManifestBytes+1))
	if err != nil || len(raw) > MaxManifestBytes {
		return ManifestInfo{}, false
	}
	var doc struct {
		Header struct {
			Name    string          `json:"name"`
			UUID    string          `json:"uuid"`
			Version json.RawMessage `json:"version"`
		} `json:"header"`
		Modules []struct {
			Type string `json:"type"`
		} `json:"modules"`
	}
	if json.Unmarshal(raw, &doc) != nil {
		return ManifestInfo{}, false
	}
	// 各字段在 FitZipMeta 里截断（截过的标 truncated）；这里先把 modules 收到上限多一个，免得一个巨大的数组整个留着。
	m := ManifestInfo{Path: strings.ReplaceAll(f.Name, "\\", "/"), Name: doc.Header.Name, UUID: doc.Header.UUID, Modules: []string{}}
	if v := bytes.TrimSpace(doc.Header.Version); len(v) > 0 && len(v) <= 64 {
		var compact bytes.Buffer
		if json.Compact(&compact, v) == nil {
			m.Version = compact.Bytes()
		}
	}
	for _, mod := range doc.Modules {
		if len(m.Modules) > MaxManifestModules {
			break
		}
		m.Modules = append(m.Modules, mod.Type)
	}
	return m, true
}

func LimitRunes(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n])
}

// SizeText 把字节数写成给人看的样子（MiB、GiB 取整数或一位小数）。
func SizeText(n int64) string {
	switch {
	case n >= 1<<30 && n%(1<<30) == 0:
		return itoa(n>>30) + " GiB"
	case n >= 1<<20 && n%(1<<20) == 0:
		return itoa(n>>20) + " MiB"
	case n >= 1<<20:
		return itoa(n>>20) + "." + itoa((n%(1<<20))*10>>20) + " MiB"
	case n >= 1<<10:
		return itoa(n>>10) + " KiB"
	}
	return itoa(n) + " 字节"
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }
