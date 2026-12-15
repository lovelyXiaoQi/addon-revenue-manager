package promotions

import (
	"image"
	"image/draw"
	"math"
)

// tap 是一个目标像素在源图一个方向上用到的那一段：从 start 起的 len(w) 个像素，权重之和为 1。
type tap struct {
	start int
	w     []float32
}

// taps 给出把长 n 的一段缩放成 m 个像素时每个目标像素的权重。三角形滤波：放大时就是双线性；缩小时窗口按倍数放宽，
// 等于按覆盖面积加权平均，不会因为跳着取样出摩尔纹。超出这一段的取样点按最边上的像素算（不从裁剪框外面借像素）。
func taps(n, m int) []tap {
	scale := float64(n) / float64(m)
	radius := max(scale, 1)
	out := make([]tap, m)
	for i := range out {
		center := (float64(i)+0.5)*scale - 0.5
		lo, hi := int(math.Ceil(center-radius)), int(math.Floor(center+radius))
		lo, hi = max(lo, 0), min(hi, n-1)
		w := make([]float32, 0, hi-lo+1)
		var sum float64
		for j := lo; j <= hi; j++ {
			v := 1 - math.Abs(float64(j)-center)/radius
			if v < 0 {
				v = 0
			}
			w = append(w, float32(v))
			sum += v
		}
		if sum == 0 { // 窗口全落在边外：取最近的那个像素
			lo, w, sum = min(max(int(math.Round(center)), 0), n-1), []float32{1}, 1
		}
		for k := range w {
			w[k] /= float32(sum)
		}
		out[i] = tap{start: lo, w: w}
	}
	return out
}

// resample 把 src 中 r 这一块缩放成 dw×dh。逐行转成预乘的 8 位 RGBA（draw.Draw 对常见的图都有快速路径），先横向、
// 再纵向；纵向只缓存窗口里的那几行横向结果，不分配整张的浮点中间图。整张不透明时给 *image.RGBA，否则给 *image.NRGBA。
func resample(src image.Image, r image.Rectangle, dw, dh int) image.Image {
	xs, ys := taps(r.Dx(), dw), taps(r.Dy(), dh)
	row := image.NewRGBA(image.Rect(0, 0, r.Dx(), 1))
	type line struct {
		y   int
		pix []float32
	}
	var window []line // 按源行号递增
	first := 0        // 当前目标行用到的第一行源行；更早的行不会再用到，缓冲区留给新行
	horizontal := func(y int) []float32 {
		for _, l := range window {
			if l.y == y {
				return l.pix
			}
		}
		draw.Draw(row, row.Bounds(), src, image.Pt(r.Min.X, r.Min.Y+y), draw.Src)
		var pix []float32
		if len(window) > 0 && window[0].y < first {
			pix, window = window[0].pix, window[1:]
		} else {
			pix = make([]float32, 4*dw)
		}
		for x, t := range xs {
			var cr, cg, cb, ca float32
			p := row.Pix[4*t.start:]
			for k, w := range t.w {
				cr += w * float32(p[4*k])
				cg += w * float32(p[4*k+1])
				cb += w * float32(p[4*k+2])
				ca += w * float32(p[4*k+3])
			}
			pix[4*x], pix[4*x+1], pix[4*x+2], pix[4*x+3] = cr, cg, cb, ca
		}
		window = append(window, line{y, pix})
		return pix
	}
	out := image.NewNRGBA(image.Rect(0, 0, dw, dh))
	opaque := true
	acc := make([]float32, 4*dw)
	for y, t := range ys {
		first = t.start
		clear(acc)
		for k, w := range t.w {
			p := horizontal(t.start + k)
			for i := range acc {
				acc[i] += w * p[i]
			}
		}
		dst := out.Pix[y*out.Stride:]
		for x := range dw {
			alpha := acc[4*x+3]
			a := clamp8(alpha)
			if a != 255 {
				opaque = false
			}
			dst[4*x+3] = a
			if a == 0 {
				dst[4*x], dst[4*x+1], dst[4*x+2] = 0, 0, 0
				continue
			}
			k := 255 / alpha // 预乘还原成直通（用没取整的透明度，半透明的边缘不偏暗）
			dst[4*x], dst[4*x+1], dst[4*x+2] = clamp8(acc[4*x]*k), clamp8(acc[4*x+1]*k), clamp8(acc[4*x+2]*k)
		}
	}
	if opaque {
		return &image.RGBA{Pix: out.Pix, Stride: out.Stride, Rect: out.Rect}
	}
	return out
}

func clamp8(v float32) uint8 {
	switch {
	case v <= 0:
		return 0
	case v >= 255:
		return 255
	}
	return uint8(v + 0.5)
}
