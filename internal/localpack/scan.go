// Package localpack 是命令行客户端本地这一侧：扫素材目录（读盘都关在目录里）、本地检查（和平台进门检查同一份代码，
// internal/submissions/filecheck）、Markdown 转详情 HTML、清单 arris.json、折扣的人话、把 blockers 变成"要问的项"、上传任务。
// 只给客户端用；不引用服务端的包（数据库、账号、网易……），也没有任何接触网易凭据的代码。
package localpack

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"arris/internal/client"
	"arris/internal/submissions/filecheck"
)

// 素材目录里认的扩展名；别的一律不读。
var allowedExts = map[string]bool{"zip": true, "mcaddon": true, "mcpack": true, "png": true, "jpg": true, "jpeg": true, "mp4": true,
	"md": true, "txt": true, "json": true}

// 文本类文件的用途（不传，只读内容）。
const (
	RoleIntro     = "intro"     // 简介（详情）
	RoleChangelog = "changelog" // 更新纪要
	RoleManifest  = "manifest"  // arris.json
	RolePCBrief   = "pc_brief"  // 电脑版简介（同步生成电脑版）
	RolePCIntro   = "pc_intro"  // 电脑版介绍
)

const maxTextBytes = 1 << 20 // 简介、更新纪要、清单最多读多少

// ScanFile 是认出来的一个文件。
type ScanFile struct {
	Path      string `json:"path"` // 相对素材目录，用 /
	Size      int64  `json:"size"`
	SHA256    string `json:"sha256"`
	Role      string `json:"role"` // package、image、video、video_cover、proof、detail_image、intro、changelog、manifest
	Slot      *int   `json:"slot,omitempty"`
	SlotTitle string `json:"slot_title,omitempty"`
	Width     int    `json:"width,omitempty"`
	Height    int    `json:"height,omitempty"`
	Problem   string `json:"problem,omitempty"` // 本地检查不合格的原因：不传
}

// Uploadable：要传到平台的文件（本地检查合格的、不是文本类）。
func (f ScanFile) Uploadable() bool {
	return f.Problem == "" && !textRole(f.Role)
}

func textRole(role string) bool {
	return role == RoleIntro || role == RoleChangelog || role == RoleManifest || role == RolePCBrief || role == RolePCIntro
}

// Skipped 是没认出用途、或者不读的文件。
type Skipped struct {
	Path   string `json:"path"`
	Reason string `json:"reason"`
}

// ScanResult 是扫一个素材目录的结果。
type ScanResult struct {
	Dir          string     `json:"dir"`
	Files        []ScanFile `json:"files"`
	Unclassified []Skipped  `json:"unclassified"`
	Packages     []string   `json:"packages,omitempty"` // 根目录里不止一个资源包时：让人选一个（--package）
	Missing      []string   `json:"missing"`            // 缺的：必填图位、视频封面……
	SlotsKnown   bool       `json:"slots_known"`        // 图位配置读到了（没读到时不按图位查）
}

// ScanOptions 是扫目录的参数。
type ScanOptions struct {
	Slots      []client.Slot   // 这个账号、平台的图位（form-config）
	SlotsKnown bool            // 图位配置读到了
	Package    string          // 根目录里有几个资源包时选哪个（相对路径）
	Kind       string          // new / update：新建时查必填图位
	PCSlots    []client.PCSlot // 电脑版图位（form-config 的 options.pc.slots）
	SyncPC     bool            // 同步生成电脑版开着：按电脑版图位核对、查必填的电脑版图
}

// Scan 扫一个素材目录：读盘都经 os.Root（挡 ..、绝对路径、符号链接逃出去）；跳过隐藏的；只认几种扩展名；单个文件先按平台的
// 上限判大小再读；认出来的做本地检查（和平台同一份代码），算 SHA-256。
func Scan(dir string, opt ScanOptions) (*ScanResult, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, fmt.Errorf("打不开素材目录：%w", errors.Unwrap(err))
	}
	defer root.Close()
	res := &ScanResult{Dir: dir, Files: []ScanFile{}, Unclassified: []Skipped{}, Missing: []string{}, SlotsKnown: opt.SlotsKnown}
	var packages []ScanFile
	var videos []string
	err = fs.WalkDir(root.FS(), ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			res.Unclassified = append(res.Unclassified, Skipped{Path: p, Reason: "读不了"})
			return nil
		}
		if p == "." {
			return nil
		}
		if strings.HasPrefix(d.Name(), ".") {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if d.Type()&fs.ModeSymlink != 0 {
			res.Unclassified = append(res.Unclassified, Skipped{Path: p, Reason: "符号链接不认"})
			return nil
		}
		if d.IsDir() {
			if strings.Count(p, "/") >= 1 {
				res.Unclassified = append(res.Unclassified, Skipped{Path: p + "/", Reason: "只认两层目录"})
				return fs.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() {
			return nil
		}
		ext := filecheck.Extension(d.Name())
		if !allowedExts[ext] {
			res.Unclassified = append(res.Unclassified, Skipped{Path: p, Reason: "扩展名不认"})
			return nil
		}
		role, reason := classify(p, ext)
		if role == "" {
			res.Unclassified = append(res.Unclassified, Skipped{Path: p, Reason: reason})
			return nil
		}
		if role == filecheck.RoleVideo {
			videos = append(videos, p)
		}
		f := ScanFile{Path: p, Role: role}
		if role == filecheck.RolePackage {
			packages = append(packages, f)
			return nil
		}
		res.Files = append(res.Files, f)
		return nil
	})
	if err != nil {
		return nil, err
	}
	if len(videos) > 1 {
		res.Files = dropRole(res.Files, filecheck.RoleVideo, res, "视频目录里不止一个 mp4")
	}
	if len(packages) == 1 && opt.Package == "" {
		res.Files = append(res.Files, packages[0])
	} else {
		for _, p := range packages {
			res.Packages = append(res.Packages, p.Path)
			if p.Path == opt.Package {
				res.Files = append(res.Files, p)
			}
		}
	}
	for i := range res.Files {
		check(root, &res.Files[i], opt)
	}
	matchSlots(res, opt)
	matchPCSlots(res, opt)
	sort.Slice(res.Files, func(i, j int) bool { return res.Files[i].Path < res.Files[j].Path })
	res.Missing = missing(res, opt)
	return res, nil
}

func dropRole(files []ScanFile, role string, res *ScanResult, reason string) []ScanFile {
	var out []ScanFile
	for _, f := range files {
		if f.Role == role {
			res.Unclassified = append(res.Unclassified, Skipped{Path: f.Path, Reason: reason})
			continue
		}
		out = append(out, f)
	}
	return out
}

// classify 按位置和名字认用途（中文名、英文名都认）；认不出的说为什么。
func classify(p, ext string) (string, string) {
	dir, name := path.Split(p)
	dir = strings.TrimSuffix(dir, "/")
	stem := strings.ToLower(strings.TrimSuffix(name, "."+ext))
	image := ext == "png" || ext == "jpg" || ext == "jpeg"
	switch dir {
	case "":
		switch {
		case name == "arris.json":
			return RoleManifest, ""
		case (stem == "简介" || stem == "intro") && (ext == "md" || ext == "txt"):
			return RoleIntro, ""
		case (stem == "更新纪要" || stem == "changelog") && ext == "txt":
			return RoleChangelog, ""
		case (stem == "简介-电脑版" || stem == "brief-pc") && ext == "txt":
			return RolePCBrief, ""
		case (stem == "介绍-电脑版" || stem == "info-pc") && (ext == "md" || ext == "txt"):
			return RolePCIntro, ""
		case (stem == "授权证明" || stem == "proof") && image:
			return filecheck.RoleProof, ""
		case ext == "zip" || ext == "mcaddon" || ext == "mcpack":
			return filecheck.RolePackage, ""
		}
	case "宣传图", "images":
		if image {
			return filecheck.RoleImage, ""
		}
	case "宣传图-电脑版", "images-pc":
		if image {
			return filecheck.RolePCImage, ""
		}
	case "详情图", "detail":
		if image {
			return filecheck.RoleDetailImage, ""
		}
	case "视频", "video":
		switch {
		case ext == "mp4":
			return filecheck.RoleVideo, ""
		case image && (strings.Contains(stem, "封面") || strings.Contains(stem, "cover")):
			return filecheck.RoleVideoCover, ""
		}
	}
	return "", "认不出用途（不猜）"
}

// check 对一个文件做本地检查：先按上限判大小（超了不读），再读一遍算 SHA-256、交给 filecheck。
func check(root *os.Root, f *ScanFile, opt ScanOptions) {
	fh, err := root.Open(f.Path)
	if err != nil {
		f.Problem = "打不开"
		return
	}
	defer fh.Close()
	st, err := fh.Stat()
	if err != nil || !st.Mode().IsRegular() {
		f.Problem = "不是普通文件"
		return
	}
	f.Size = st.Size()
	limit := filecheck.FileLimit(f.Role)
	if textRole(f.Role) {
		limit = maxTextBytes
	}
	if f.Size > limit {
		f.Problem = fmt.Sprintf("太大：上限 %s（这个文件 %s）", filecheck.SizeText(limit), filecheck.SizeText(f.Size))
		return
	}
	// 只读 Stat 时的大小（超了上限的上面已经判掉、不读）；读完再看一眼：后面还有东西就是扫描时文件还在变。
	h := sha256.New()
	if _, err := io.CopyN(h, fh, f.Size); err != nil {
		f.Problem = "读不完"
		return
	}
	if n, _ := fh.Read(make([]byte, 1)); n > 0 {
		f.Problem = "扫描时文件还在变（比如正在同步），等它写完再扫"
		return
	}
	f.SHA256 = hex.EncodeToString(h.Sum(nil))
	if !f.Uploadable() {
		return
	}
	res, err := filecheck.Inspect(f.Role, path.Base(f.Path), fh, f.Size, nil)
	if err != nil {
		f.Problem = errText(err)
		return
	}
	if m, ok := res.Meta.(filecheck.ImageMeta); ok {
		f.Width, f.Height = m.Width, m.Height
	}
}

// matchSlots 给宣传图对图位：先按文件名（图位名或编号），对不上再按宽高（唯一对上一个时）；对上之后按图位再查一遍
// （同平台进门检查）。对不上的移到"未归类"。
func matchSlots(res *ScanResult, opt ScanOptions) {
	var kept []ScanFile
	used := map[int]string{}
	for _, f := range res.Files {
		if f.Role != filecheck.RoleImage || f.Problem != "" {
			kept = append(kept, f)
			continue
		}
		stem := strings.ToLower(strings.TrimSuffix(path.Base(f.Path), path.Ext(f.Path)))
		var hit *client.Slot
		for i, s := range opt.Slots {
			if strings.ToLower(s.Title) == stem || strconv.Itoa(s.ID) == stem {
				hit = &opt.Slots[i]
			}
		}
		if hit == nil {
			var bySize []int
			for i, s := range opt.Slots {
				if s.Width == f.Width && s.Height == f.Height {
					bySize = append(bySize, i)
				}
			}
			if len(bySize) == 1 {
				hit = &opt.Slots[bySize[0]]
			}
		}
		switch {
		case hit == nil:
			res.Unclassified = append(res.Unclassified, Skipped{Path: f.Path, Reason: "对不上图位（文件名用图位名或编号）"})
			continue
		case used[hit.ID] != "":
			res.Unclassified = append(res.Unclassified, Skipped{Path: f.Path, Reason: "和 " + used[hit.ID] + " 是同一个图位"})
			continue
		}
		used[hit.ID] = f.Path
		id := hit.ID
		f.Slot, f.SlotTitle = &id, hit.Title
		// 和平台进门检查同一个判断、同一句说明（filecheck.CheckSlot）。
		if err := filecheck.CheckSlot(filecheck.ImageMeta{Width: f.Width, Height: f.Height}, filecheck.SlotCheck{Known: opt.SlotsKnown,
			Found: true, Width: hit.Width, Height: hit.Height, Label: filecheck.SlotLabel(hit.ID, hit.Title)}); err != nil {
			f.Problem = errText(err)
		}
		kept = append(kept, f)
	}
	res.Files = kept
}

// missing 是缺的：新建作品的必填图位、只有视频没封面（或反过来）。
func missing(res *ScanResult, opt ScanOptions) []string {
	out := []string{}
	have := map[string]bool{}
	slots := map[int]bool{}
	for _, f := range res.Files {
		if f.Problem == "" {
			have[f.Role] = true
			if f.Slot != nil {
				slots[*f.Slot] = true
			}
		}
	}
	if opt.Kind != "update" {
		if !have[filecheck.RolePackage] {
			out = append(out, "资源包")
		}
		for _, s := range opt.Slots {
			if s.Required && !slots[s.ID] {
				out = append(out, fmt.Sprintf("宣传图 %d %s（%d×%d）", s.ID, s.Title, s.Width, s.Height))
			}
		}
	}
	if opt.SyncPC && opt.Kind != "update" {
		pcHave := map[int]bool{}
		for _, f := range res.Files {
			if f.Role == filecheck.RolePCImage && f.Problem == "" && f.Slot != nil {
				pcHave[*f.Slot] = true
			}
		}
		for _, s := range opt.PCSlots {
			if s.Required && !pcHave[s.ID] {
				out = append(out, fmt.Sprintf("电脑版宣传图 %d %s（%d×%d）", s.ID, s.Title, s.Width, s.Height))
			}
		}
	}
	if have[filecheck.RoleVideo] != have[filecheck.RoleVideoCover] {
		if have[filecheck.RoleVideo] {
			out = append(out, "视频封面（992×558）")
		} else {
			out = append(out, "视频")
		}
	}
	return out
}

// errText 是进门检查不合格的说明（平台给人看的那句）。
func errText(err error) string { return err.Error() }

// ReadText 读素材目录里的一个文本文件（简介、更新纪要），同样关在目录里、有上限。
func ReadText(dir, rel string) (string, error) {
	data, err := ReadFile(dir, rel, maxTextBytes)
	return string(data), err
}

// ReadFile 读素材目录里的一个文件（关在目录里；超过 limit 不读）。
func ReadFile(dir, rel string, limit int64) ([]byte, error) {
	clean, err := CleanRel(rel)
	if err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, fmt.Errorf("打不开素材目录：%w", errors.Unwrap(err))
	}
	defer root.Close()
	f, err := root.Open(clean)
	if err != nil {
		return nil, fmt.Errorf("打不开 %s（不在素材目录里，或者不存在）", clean)
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("%s 太大", clean)
	}
	return data, nil
}

// windowsReserved 是 Windows 的保留设备名（不分大小写，带不带扩展名都算）。
var windowsReserved = map[string]bool{"con": true, "prn": true, "aux": true, "nul": true, "conin$": true, "conout$": true, "clock$": true}

// reservedName：Windows 上不能当文件名用的一段：保留设备名（含 COM1–9、LPT1–9 和上标数字的写法）、结尾是点或空格的。
func reservedName(seg string) bool {
	if strings.HasSuffix(seg, ".") || strings.HasSuffix(seg, " ") {
		return true
	}
	base := strings.ToLower(seg)
	if i := strings.IndexByte(base, '.'); i >= 0 {
		base = base[:i]
	}
	base = strings.TrimRight(base, " ")
	if windowsReserved[base] {
		return true
	}
	for _, p := range []string{"com", "lpt"} {
		if rest, ok := strings.CutPrefix(base, p); ok && (len(rest) == 1 && rest[0] >= '0' && rest[0] <= '9' || rest == "¹" || rest == "²" || rest == "³") {
			return true
		}
	}
	return false
}

// CleanRel 检查一个相对素材目录的路径：不能是绝对路径、带盘符、带 ..、反斜杠、Windows 的保留名或结尾是点、空格的段、隐藏的段。
func CleanRel(p string) (string, error) {
	bad := func() (string, error) { return "", fmt.Errorf("路径 %q 不在素材目录里", p) }
	if p == "" || strings.ContainsAny(p, "\\:\x00") || strings.HasPrefix(p, "/") || !filepath.IsLocal(filepath.FromSlash(p)) {
		return bad()
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == "" || seg == "." || seg == ".." || strings.HasPrefix(seg, ".") || reservedName(seg) {
			return bad()
		}
	}
	return p, nil
}

// matchPCSlots 给电脑版宣传图对电脑版的图位（和手机版的图位表分开）：先按文件名（图位名或编号），对不上再按宽高唯一对上的；
// 对上之后按图位查宽高（同平台进门检查的那句话）。对不上的移到"未归类"。
func matchPCSlots(res *ScanResult, opt ScanOptions) {
	var kept []ScanFile
	used := map[int]string{}
	for _, f := range res.Files {
		if f.Role != filecheck.RolePCImage || f.Problem != "" {
			kept = append(kept, f)
			continue
		}
		stem := strings.ToLower(strings.TrimSuffix(path.Base(f.Path), path.Ext(f.Path)))
		var hit *client.PCSlot
		for i, s := range opt.PCSlots {
			if strings.ToLower(s.Title) == stem || strconv.Itoa(s.ID) == stem {
				hit = &opt.PCSlots[i]
			}
		}
		if hit == nil {
			var bySize []int
			for i, s := range opt.PCSlots {
				if s.Width == f.Width && s.Height == f.Height {
					bySize = append(bySize, i)
				}
			}
			if len(bySize) == 1 {
				hit = &opt.PCSlots[bySize[0]]
			}
		}
		switch {
		case hit == nil:
			res.Unclassified = append(res.Unclassified, Skipped{Path: f.Path, Reason: "对不上电脑版图位（文件名用电脑版图位名或编号）"})
			continue
		case used[hit.ID] != "":
			res.Unclassified = append(res.Unclassified, Skipped{Path: f.Path, Reason: "和 " + used[hit.ID] + " 是同一个电脑版图位"})
			continue
		}
		used[hit.ID] = f.Path
		id := hit.ID
		f.Slot, f.SlotTitle = &id, hit.Title
		if err := filecheck.CheckSlot(filecheck.ImageMeta{Width: f.Width, Height: f.Height}, filecheck.SlotCheck{Known: true, Found: true,
			Width: hit.Width, Height: hit.Height, Label: "电脑版" + filecheck.SlotLabel(hit.ID, hit.Title)}); err != nil {
			f.Problem = errText(err)
		}
		kept = append(kept, f)
	}
	res.Files = kept
}
