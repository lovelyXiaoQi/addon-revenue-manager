package promotions

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	"image/draw"
	"image/jpeg"
	"image/png"
	"math"
	"net/http"

	"arris/internal/apperr"
	"arris/internal/db"
	"arris/internal/submissions/filecheck"
)

// 宣传图的尺寸：解码前按文件头估内存，只解码一次，给出去的一律是平台重新编码的图。
//
// 网易手机版资源中心的推广位成图是 940×450（94:45）。平台只解码一次上传的原图：检查文件头 → 解码 → 整张缩到工作尺寸 →
// 从工作图按取景框生成 940×450 的成图。原图不留，库里存工作图（之后重新裁剪、给裁剪界面预览都用它）和成图（预览、核对单、
// 上传网易都用它），两张都是平台重新编码的，不带原文件的元数据和附加在文件后面的字节。
const (
	BannerWidth  = 940
	BannerHeight = 450
	// MaxImageBytes 是上传文件的大小上限（网易页面标的也是 10 MB）。工作图、成图编码后也不超过它（库里的约束）。
	MaxImageBytes = 10 << 20
	// MaxImageSide、MaxImagePixels 是原图的长边、总像素上限。4096 × 2048、3840 × 2160（4K 截图，829 万像素）都收；
	// 成图只有 940 像素宽，工作图的取景框只要 1880，原图再大也用不上，只会多占解码的内存。
	MaxImageSide   = 4096
	MaxImagePixels = 8 << 20
	// maxDecodeBytes 是按文件头估出来的解码分配上限（见 readHeader）。8 位的图到 MaxImagePixels 都在 32 MiB 内；
	// 16 位、隔行扫描、渐进式 JPEG 的同样大小要多占一到四倍：16 位 PNG 到 500 多万像素（2880×1800）、渐进式 4:2:0 的 JPEG
	// 到 550 万像素左右，再大的请导出成 8 位、非隔行的 PNG 或普通 JPEG。线上服务的内存软上限是 300 MiB，登录算密码哈希
	// 最多占 128 MiB，图片处理两个位子各占这么多再加十来 MiB 的工作图和编码缓冲，合起来不超过它。
	maxDecodeBytes = 40 << 20
	// workFrame 是工作图里 94:45 取景框的最大宽度：成图的 2 倍，放大到两倍裁剪时成图仍是原像素。
	workFrame = 2 * BannerWidth
	// maxWorkPixels 是工作图的总像素上限。4:3、方图、竖图这类取景框之外还有很多像素的照样封顶；最坏的 RGBA 噪点图编成 PNG
	// 也不超过 MaxImageBytes。
	maxWorkPixels = 2_500_000
	jpegQuality   = 95
)

type ImageInfo struct {
	SHA256 string `json:"sha256"`
	Format string `json:"format"`
	Width  int    `json:"width"`
	Height int    `json:"height"`
	Size   int    `json:"size"`
	// Normalized：平台生成的工作图或成图（迁移 0050 之后保存的）。旧版本原样存下的上传文件是假，给出去之前要重新编码。
	Normalized bool `json:"-"`
}

type Upload struct {
	Name string
	Data []byte
}

func digest(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func invalidImage(reason string) error {
	return apperr.New(http.StatusUnprocessableEntity, "bad_promotion_image", reason)
}

func decode(data []byte, format string) (image.Image, error) {
	switch format {
	case "png":
		return png.Decode(bytes.NewReader(data))
	case "jpeg":
		return jpeg.Decode(bytes.NewReader(data))
	}
	return nil, invalidImage("图片格式不支持")
}

// Crop 以源图（新保存的是工作图）像素记录可见矩形。按 94:45 取景，允许边长取整时的半个像素误差。
type Crop struct {
	X      int `json:"x"`
	Y      int `json:"y"`
	Width  int `json:"width"`
	Height int `json:"height"`
}

func centered(width, height int) Crop {
	w, h := width, height
	if w*45 > h*94 {
		w = (h*94 + 22) / 45
	} else {
		h = (w*45 + 47) / 94
	}
	return Crop{X: (width - w) / 2, Y: (height - h) / 2, Width: w, Height: h}
}

func (c Crop) fits(w, h int) bool {
	return c.X >= 0 && c.Y >= 0 && c.Width >= 2 && c.Height >= 1 && c.Width <= w && c.Height <= h &&
		c.X <= w-c.Width && c.Y <= h-c.Height && math.Abs(float64(c.Width*45-c.Height*94)) <= 47
}

func (c Crop) rect() image.Rectangle { return image.Rect(c.X, c.Y, c.X+c.Width, c.Y+c.Height) }

// workSize 是 w×h 的原图缩到工作尺寸后的宽高：94:45 的最大取景框不超过 workFrame 宽，总像素不超过 maxWorkPixels，
// 只缩不放。只差 1% 以内的不缩：工作图取整后可能多出一两个像素，重新裁剪时不再为此缩一遍（缩一遍就糊一点）。
func workSize(w, h int) (int, int) {
	s := min(1, float64(workFrame)/float64(centered(w, h).Width), math.Sqrt(maxWorkPixels/(float64(w)*float64(h))))
	if s > 0.99 {
		return w, h
	}
	return max(int(math.Round(float64(w)*s)), 1), max(int(math.Round(float64(h)*s)), 1)
}

// scaleFrame 把原图坐标里的取景框换算到 ww×wh 的工作图上：宽度按比例，高度按 94:45 重新取整，以原框中心为准，不出边。
func scaleFrame(c Crop, w, h, ww, wh int) Crop {
	sx, sy := float64(ww)/float64(w), float64(wh)/float64(h)
	fw := min(max(int(math.Round(float64(c.Width)*sx)), 2), ww)
	fh := (fw*45 + 47) / 94
	if fh > wh {
		fh = wh
		fw = min((fh*94+22)/45, ww)
	}
	cx, cy := (float64(c.X)+float64(c.Width)/2)*sx, (float64(c.Y)+float64(c.Height)/2)*sy
	x := min(max(int(math.Round(cx-float64(fw)/2)), 0), ww-fw)
	y := min(max(int(math.Round(cy-float64(fh)/2)), 0), wh-fh)
	return Crop{X: x, Y: y, Width: fw, Height: fh}
}

type imageAsset struct {
	info  ImageInfo
	bytes []byte
}

// preparedImage 是一次保存要写进库的：成图、工作图和工作图上的取景框。
type preparedImage struct {
	banner imageAsset
	source imageAsset
	crop   Crop
}

// inspect 只读文件头：格式和扩展名对得上，宽高、总像素、估出来的解码分配都在上限内才往下走。
func (u Upload) inspect() (filecheck.ImageMeta, header, error) {
	if len(u.Data) == 0 || len(u.Data) > MaxImageBytes {
		return filecheck.ImageMeta{}, header{}, invalidImage("宣传图应为非空文件，最大 10 MB")
	}
	ext := filecheck.Extension(u.Name)
	if ext != "png" && ext != "jpg" && ext != "jpeg" {
		return filecheck.ImageMeta{}, header{}, invalidImage("宣传图只支持 PNG、JPG 或 JPEG")
	}
	meta, err := filecheck.InspectImage(bytes.NewReader(u.Data), int64(len(u.Data)), ext)
	if err != nil {
		return meta, header{}, err
	}
	h, err := readHeader(u.Data, meta.Format)
	if err != nil {
		return meta, h, err
	}
	if h.width != meta.Width || h.height != meta.Height {
		return meta, h, corrupt()
	}
	if err := h.within(MaxImageSide, MaxImagePixels); err != nil {
		return meta, h, err
	}
	return meta, h, nil
}

func (h header) within(side, pixels int) error {
	if h.width > side || h.height > side {
		return invalidImage(fmt.Sprintf("宣传图的长边不能超过 %d 像素（这张 %d×%d），请先缩小原图", side, h.width, h.height))
	}
	if h.width*h.height > pixels {
		return invalidImage(fmt.Sprintf("宣传图不能超过 %d 万像素（这张 %d×%d），请先缩小原图", pixels/10000, h.width, h.height))
	}
	if h.cost > maxDecodeBytes {
		kind := ""
		if h.note != "" {
			kind = "（" + h.note + "）"
		}
		return invalidImage("这张图片" + kind + "解码要占的内存太多，请导出成 8 位、非隔行的 PNG 或普通 JPEG，或者缩小尺寸")
	}
	return nil
}

// prepare 检查上传的原图，生成工作图和成图。crop 是原图像素坐标里的取景框，nil 时按 94:45 居中。
// 解码、缩放、编码在 gate 的位子里做（排不上回 503 busy），整个过程不碰库。
func (u Upload) prepare(ctx context.Context, gate *ImageGate, crop *Crop) (*preparedImage, error) {
	meta, _, err := u.inspect()
	if err != nil {
		return nil, err
	}
	frame := centered(meta.Width, meta.Height)
	if crop != nil {
		frame = *crop
	}
	if !frame.fits(meta.Width, meta.Height) {
		return nil, invalidImage("裁剪区域超出原图或不符合 94:45 比例")
	}
	release, err := gate.enter(ctx)
	if err != nil {
		return nil, err
	}
	defer release()
	img, err := decode(u.Data, meta.Format)
	if err != nil || img.Bounds().Dx() != meta.Width || img.Bounds().Dy() != meta.Height {
		return nil, invalidImage("宣传图解码失败，请检查图片是否完整")
	}
	return derive(img, meta.Format, frame)
}

// derive 从解出来的原图生成工作图和成图：先整张缩到工作尺寸，之后只用工作图；成图从工作图的取景框缩放成 940×450。
func derive(img image.Image, format string, frame Crop) (*preparedImage, error) {
	b := img.Bounds()
	ww, wh := workSize(b.Dx(), b.Dy())
	var work image.Image
	if ww != b.Dx() || wh != b.Dy() {
		work = resample(img, b, ww, wh)
		frame = scaleFrame(frame, b.Dx(), b.Dy(), ww, wh)
	} else {
		work = eightBit(img)
	}
	// 原图到这里就用不上了：之后只引用工作图，解码出来的那份可以被回收。
	source, err := encodeAsset(work, format)
	if err != nil {
		return nil, err
	}
	banner, err := encodeAsset(resample(work, frame.rect().Add(work.Bounds().Min), BannerWidth, BannerHeight), format)
	if err != nil {
		return nil, err
	}
	return &preparedImage{banner: banner, source: source, crop: frame}, nil
}

// eightBit 原样留下编码器能直接写成 8 位的图，16 位、CMYK 等其余的转成 8 位 NRGBA。
func eightBit(img image.Image) image.Image {
	switch img.(type) {
	case *image.NRGBA, *image.RGBA, *image.Gray, *image.Paletted, *image.YCbCr:
		return img
	}
	b := img.Bounds()
	out := image.NewNRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
	draw.Draw(out, out.Bounds(), img, b.Min, draw.Src)
	return out
}

func encodeAsset(img image.Image, format string) (imageAsset, error) {
	var buf bytes.Buffer
	var err error
	if format == "png" {
		err = png.Encode(&buf, img)
	} else {
		err = jpeg.Encode(&buf, img, &jpeg.Options{Quality: jpegQuality})
	}
	if err != nil || buf.Len() > MaxImageBytes {
		return imageAsset{}, invalidImage("生成的宣传图过大，请调整裁剪范围或压缩原图")
	}
	data := buf.Bytes()
	b := img.Bounds()
	return imageAsset{info: ImageInfo{SHA256: digest(data), Format: format, Width: b.Dx(), Height: b.Dy(), Size: len(data), Normalized: true}, bytes: data}, nil
}

func (a imageAsset) save(ctx context.Context, tx *sql.Tx, now int64) error {
	i := a.info
	_, err := tx.ExecContext(ctx, `INSERT INTO promotion_images(sha256,format,width,height,size,data,created_at,normalized)
		VALUES(?,?,?,?,?,?,?,1) ON CONFLICT(sha256) DO UPDATE SET normalized=1`, i.SHA256, i.Format, i.Width, i.Height, i.Size, a.bytes, now)
	return err
}

// loadImage 读出库里的一张图并核对大小和 SHA-256。读素材和读图片不在一个事务里，中间被定期清理删掉的当成不存在。
func loadImage(ctx context.Context, q db.Querier, info ImageInfo) ([]byte, error) {
	var data []byte
	err := q.QueryRowContext(ctx, `SELECT data FROM promotion_images WHERE sha256=?`, info.SHA256).Scan(&data)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, apperr.NotFound("宣传图")
	}
	if err != nil {
		return nil, err
	}
	if len(data) != info.Size || digest(data) != info.SHA256 {
		return nil, invalidImage("宣传图校验失败，请重新选择图片")
	}
	return data, nil
}

// recrop 按新的取景框从这个版本的源图（没有源图时是成图）重新生成。坐标是源图的像素。
func (s *Store) recrop(ctx context.Context, e Editor, account, component, version int64, crop *Crop) (*preparedImage, error) {
	var src ImageInfo
	var data []byte
	err := db.ReadTx(ctx, s.DB, func(tx *sql.Tx) error {
		m, err := one(ctx, tx, e, account, component, version)
		if err != nil {
			return err
		}
		if m.Image == nil {
			return badInput("没有可裁剪的宣传图")
		}
		src = *m.Image
		if m.Source != nil {
			src = *m.Source
		}
		data, err = loadImage(ctx, tx, src)
		return err
	})
	if err != nil {
		return nil, err
	}
	// 旧版本存的是上传的原文件：同样按新的上限检查，超了要重新上传。
	return (Upload{Name: "source." + src.Format, Data: data}).prepare(ctx, s.gate(), crop)
}

// Picture 是给浏览器看的一张宣传图。平台生成的工作图、成图原样给出；旧版本原样存下的上传文件重新编码后给出
// （成图缩到 940×450，源图缩到工作尺寸），不带原文件的元数据和附加字节。
type Picture struct {
	SHA256 string // 库里那张图的 SHA-256；地址里的 v、ETag 用它的前 12 位
	Format string
	Data   []byte // skip 说不用取时为空
}

// Tag 是图片地址里的版本号（v）和 ETag：库里那张图 SHA-256 的前 12 位十六进制。
func (p *Picture) Tag() string { return p.SHA256[:12] }

// picture 读出 info 这张图并变成可以给浏览器的。skip(版本号) 为真时不读字节（浏览器缓存里已经有了）。
func (s *Store) picture(ctx context.Context, info ImageInfo, banner bool, skip func(string) bool) (*Picture, error) {
	p := &Picture{SHA256: info.SHA256, Format: info.Format}
	if skip != nil && skip(p.Tag()) {
		return p, nil
	}
	data, err := loadImage(ctx, s.DB, info)
	if err != nil {
		return nil, err
	}
	if !info.Normalized {
		size := workSize
		if banner {
			size = func(int, int) (int, int) { return BannerWidth, BannerHeight }
		}
		if data, err = s.normalize(ctx, info, data, size, false); err != nil {
			return nil, err
		}
	}
	p.Data = data
	return p, nil
}

// errLegacyImage：迁移 0050 之前原样存下的图放不进现在的上限，重新编码不了。
func errLegacyImage() error { return invalidImage("这个旧版本的宣传图需要重新上传") }

// legacyFits 只看文件头，判断旧版本原样存下的图能不能按现在的上限重新编码：尺寸按旧的上限（8192 边长、1600 万像素），
// 解码内存的预算、JPEG 的扫描段数按现在的。
func legacyFits(data []byte, format string) error {
	h, err := readHeader(data, format)
	if err == nil {
		err = h.within(8192, 16<<20)
	}
	if err != nil {
		return errLegacyImage()
	}
	return nil
}

// checkLegacy 是核对单、每周授权预览里的提前检查：要用到的图是旧版本原样存下的（normalized=0）时读出来看一遍文件头，放不进
// 现在的上限就当场说要重新上传，不等到真正提交时才在上传那一步失败。平台生成的图不用查。
func checkLegacy(ctx context.Context, q db.Querier, info ImageInfo) error {
	if info.Normalized {
		return nil
	}
	data, err := loadImage(ctx, q, info)
	if err != nil {
		return err
	}
	return legacyFits(data, info.Format)
}

// normalize 把旧版本原样存下的上传文件解码后重新编码成 size 给的尺寸。wait 为真时一直排队（后台发送），否则最多等
// ImageQueueWait。超过新上限的旧图只要解码分配不超预算照样处理（旧的上限是 1600 万像素）。
func (s *Store) normalize(ctx context.Context, info ImageInfo, data []byte, size func(w, h int) (int, int), wait bool) ([]byte, error) {
	if err := legacyFits(data, info.Format); err != nil {
		return nil, err
	}
	enter := s.gate().enter
	if wait {
		enter = s.gate().Acquire
	}
	release, err := enter(ctx)
	if err != nil {
		return nil, err
	}
	defer release()
	img, err := decode(data, info.Format)
	if err != nil || img.Bounds().Dx() != info.Width || img.Bounds().Dy() != info.Height {
		return nil, invalidImage("宣传图无法显示，请重新选择图片")
	}
	w, hgt := size(info.Width, info.Height)
	out, err := encodeAsset(resample(img, img.Bounds(), w, hgt), info.Format)
	if err != nil {
		return nil, err
	}
	return out.bytes, nil
}
