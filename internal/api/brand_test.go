package api

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"hash/crc32"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"net/http"
	"strings"
	"testing"

	"arris/internal/brand"
)

// ───── 样本图片 ─────

// brandPNG 是一张 w×h 的 PNG，IHDR 后面塞了一个 tEXt 元数据块（"Comment" = META-SECRET）。
func brandPNG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			img.SetNRGBA(x, y, color.NRGBA{R: uint8(x * 7), G: uint8(y * 3), B: 0x80, A: 0xFF})
		}
	}
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		t.Fatal(err)
	}
	raw := b.Bytes()
	const ihdrEnd = 8 + 25 // 文件头 8 字节 + IHDR（长度 4、类型 4、数据 13、CRC 4）
	return append(append(append([]byte(nil), raw[:ihdrEnd]...), pngChunk("tEXt", []byte("Comment\x00META-SECRET"))...), raw[ihdrEnd:]...)
}

func pngChunk(typ string, data []byte) []byte {
	out := binary.BigEndian.AppendUint32(nil, uint32(len(data)))
	out = append(out, typ...)
	out = append(out, data...)
	return binary.BigEndian.AppendUint32(out, crc32.ChecksumIEEE(append([]byte(typ), data...)))
}

// pngHeaderOnly 是只有文件头、IHDR（声明 w×h）、一段 IDAT（idat）和 IEND 的 PNG。
func pngHeaderOnly(w, h uint32, idat []byte) []byte {
	ihdr := binary.BigEndian.AppendUint32(nil, w)
	ihdr = binary.BigEndian.AppendUint32(ihdr, h)
	ihdr = append(ihdr, 8, 6, 0, 0, 0) // 8 位 RGBA
	out := append([]byte("\x89PNG\r\n\x1a\n"), pngChunk("IHDR", ihdr)...)
	if idat != nil {
		out = append(out, pngChunk("IDAT", idat)...)
	}
	return append(out, pngChunk("IEND", nil)...)
}

func brandJPEG(t *testing.T, w, h int) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := jpeg.Encode(&b, image.NewGray(image.Rect(0, 0, w, h)), nil); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func brandGIF(t *testing.T) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := gif.Encode(&b, image.NewPaletted(image.Rect(0, 0, 64, 64), color.Palette{color.Black, color.White}), nil); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// ───── 帮手 ─────

func (c *client) putIcon(data []byte, contentType string) *response {
	c.h.t.Helper()
	return c.do(http.MethodPut, "/api/brand/icon", data, func(r *http.Request) { r.Header.Set("Content-Type", contentType) })
}

func (c *client) brand() brandView {
	c.h.t.Helper()
	var v brandView
	c.get("/api/brand").wantStatus(http.StatusOK).decode(&v)
	return v
}

func pngVersion(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])[:12]
}

// ───── 测试 ─────

// b150：读名称和图标要登录，不要求任何权限节点，受限会话（还在改初始密码）也能读；没登录 401（同别的接口），个人访问令牌 403
// token_not_allowed（不在白名单里）。没设过时名称是空串、图标是内置的默认图标（128×128、四角透明、底色灰蓝、小方块白色）。
// 写操作要 settings.brand：没有的 403，管理员（*）和只有这个节点的角色都能改；令牌也不行。
func TestBrandReadsNeedASession(t *testing.T) {
	e := newAdminEnv(t)
	anon := e.client()
	for _, path := range []string{"/api/brand", "/api/brand/icon", "/api/brand/icon?v=default"} {
		anon.get(path).wantError(http.StatusUnauthorized, "not_authenticated")
	}
	if anon.do(http.MethodHead, "/api/brand/icon", nil).status != http.StatusUnauthorized {
		t.Fatal("HEAD 没登录也是 401")
	}
	nobody := e.loggedIn(e.makeUser("nobody", userOpts{}))
	fresh := e.loggedIn(e.makeUser("fresh", userOpts{roles: []string{"viewer"}, mustChange: true}))
	fresh.get("/api/members").wantError(http.StatusForbidden, "password_change_required")
	if v := fresh.brand(); v != (brandView{Name: "", IconVersion: brand.DefaultIconVersion()}) {
		t.Fatalf("没设过：%+v", v)
	}
	res := nobody.get("/api/brand/icon").wantStatus(http.StatusOK)
	if !bytes.Equal(fresh.get("/api/brand/icon").wantStatus(http.StatusOK).body, res.body) {
		t.Fatal("受限会话也能取图标")
	}
	if !bytes.Equal(res.body, brand.DefaultIcon()) || res.header.Get("Content-Type") != "image/png" {
		t.Fatalf("默认图标：%s %d 字节", res.header.Get("Content-Type"), len(res.body))
	}
	img, err := png.Decode(bytes.NewReader(res.body))
	if err != nil || img.Bounds() != image.Rect(0, 0, 128, 128) {
		t.Fatalf("默认图标：%v %v", img.Bounds(), err)
	}
	if _, _, _, a := img.At(0, 0).RGBA(); a != 0 {
		t.Fatal("四角应透明")
	}
	if r, g, b, a := img.At(64, 4).RGBA(); a != 0xFFFF || r == g && g == b {
		t.Fatalf("边上应是不透明的灰蓝色：%d %d %d %d", r, g, b, a)
	}
	if r, g, b, _ := img.At(45, 45).RGBA(); r != 0xFFFF || g != 0xFFFF || b != 0xFFFF {
		t.Fatalf("左上的小方块应是白色：%d %d %d", r, g, b)
	}
	if again := nobody.get("/api/brand/icon").body; !bytes.Equal(again, res.body) {
		t.Fatal("默认图标每次都一样")
	}

	viewer := e.loggedIn(e.makeUser("viewer", userOpts{roles: []string{"viewer"}}))
	viewer.do(http.MethodPut, "/api/brand", map[string]string{"name": "x"}).wantError(http.StatusForbidden, "forbidden")
	viewer.putIcon(brandPNG(t, 64, 64), "image/png").wantError(http.StatusForbidden, "forbidden")
	viewer.delete("/api/brand/icon").wantError(http.StatusForbidden, "forbidden")
	anon.do(http.MethodPut, "/api/brand", map[string]string{"name": "x"}).wantError(http.StatusUnauthorized, "not_authenticated")
	anon.delete("/api/brand/icon").wantError(http.StatusUnauthorized, "not_authenticated")

	e.makeRole("门面", "settings.brand")
	designer := e.loggedIn(e.makeUser("designer", userOpts{roles: []string{"门面"}, totp: true}))
	designer.do(http.MethodPut, "/api/brand", map[string]string{"name": "星河工作室"}).wantStatus(http.StatusOK)
	e.c.do(http.MethodPut, "/api/brand", map[string]string{"name": "银河工作室"}).wantStatus(http.StatusOK)
	if v := fresh.brand(); v.Name != "银河工作室" {
		t.Fatalf("改了以后：%+v", v)
	}

	secret, _ := e.issueToken(e.admin, "上传", "uploads.write")
	e.bearer(secret).get("/api/brand").wantError(http.StatusForbidden, "token_not_allowed")
	e.bearer(secret).get("/api/brand/icon").wantError(http.StatusForbidden, "token_not_allowed")
	e.bearer(secret).do(http.MethodPut, "/api/brand", map[string]string{"name": "x"}).wantError(http.StatusForbidden, "token_not_allowed")
}

// b150：名称去掉首尾空白后 1–20 个字符（按 Unicode 字符计），不能有控制字符、格式字符（双向控制符、零宽字符），不能换行；
// 不合规 400 invalid_input，说明里有"名称（body.name）"和哪一条。和现在一样的不写审计。
func TestBrandNameRules(t *testing.T) {
	e := newAdminEnv(t)
	put := func(name string) *response {
		t.Helper()
		return e.c.do(http.MethodPut, "/api/brand", map[string]string{"name": name})
	}
	twenty := strings.Repeat("星", 20)
	for _, ok := range []struct{ in, want string }{
		{"星", "星"},
		{twenty, twenty},
		{"  \t" + twenty + "\u3000 ", twenty}, // 首尾的空白（含全角空格）不算
		{"A 工作室", "A 工作室"},                    // 中间的空格可以
		{"😀" + strings.Repeat("a", 19), "😀" + strings.Repeat("a", 19)},
	} {
		var v brandView
		put(ok.in).wantStatus(http.StatusOK).decode(&v)
		if v.Name != ok.want || e.c.brand().Name != ok.want {
			t.Fatalf("%q：%+v", ok.in, v)
		}
	}
	for _, bad := range []struct{ in, why string }{
		{"", "1–20 个字符"},
		{"   ", "1–20 个字符"},
		{strings.Repeat("星", 21), "1–20 个字符"},
		{"星\x07河", "控制字符"},
		{"星\t河", "控制字符"},
		{"星\u202e河", "控制字符"}, // 从右到左的覆盖（双向控制符）
		{"星\u2066河", "控制字符"}, // 双向隔离
		{"星\u200b河", "控制字符"}, // 零宽空格
		{"星\u200d河", "控制字符"}, // 零宽连接符
		{"星\ufeff河", "控制字符"},
		{"星\n河", "不能换行"},
		{"星\r\n河", "不能换行"},
		{"星\u2028河", "不能换行"},
	} {
		eb := put(bad.in).wantError(http.StatusBadRequest, "invalid_input")
		if !strings.HasPrefix(eb.Detail, "请求参数不正确：名称（body.name），") || !strings.Contains(eb.Detail, bad.why) {
			t.Errorf("%q：%s", bad.in, eb.Detail)
		}
	}
	if got := e.c.brand().Name; got != "😀"+strings.Repeat("a", 19) {
		t.Fatalf("不合规的没改动：%q", got)
	}
	e.c.do(http.MethodPut, "/api/brand", map[string]any{"name": 3}).wantError(http.StatusBadRequest, "invalid_input")
	e.c.do(http.MethodPut, "/api/brand", map[string]any{}).wantError(http.StatusBadRequest, "invalid_input")

	before := e.auditCount("settings.brand_updated")
	put("星河工作室").wantStatus(http.StatusOK)
	e.wantAudit(e.admin, "settings.brand_updated", "", `{"from":"😀aaaaaaaaaaaaaaaaaaa","to":"星河工作室"}`)
	put(" 星河工作室 ").wantStatus(http.StatusOK)
	if e.auditCount("settings.brand_updated") != before+1 {
		t.Fatal("和现在一样的不写审计")
	}
}

// b150：图标按文件头认 PNG、JPEG（Content-Type 不看），GIF、SVG、WebP 不收；不超过 1 MiB（超了 413）；宽、高 32–2048；
// 文件头坏了、内容坏了、文件头声明得特别大（只读头就挡住）都是 400 bad_image，说明里写是哪一条。存的是重新编码的 PNG：
// 元数据、拼接在后面的内容都没了。审计只记宽高、字节数、版本号。
func TestBrandIconUploadRules(t *testing.T) {
	e := newAdminEnv(t)
	icon := brandPNG(t, 64, 48)
	// 拼接在图片后面的内容（凑到正好 1 MiB）：解码时不看，重新编码以后没了。
	padded := append(append([]byte(nil), icon...), []byte("TRAILING-PAYLOAD")...)
	padded = append(padded, bytes.Repeat([]byte{'z'}, brand.MaxIconBytes-len(padded))...)
	var v brandView
	e.c.putIcon(padded, "text/plain").wantStatus(http.StatusOK).decode(&v)
	stored := e.c.get("/api/brand/icon?v=" + v.IconVersion).wantStatus(http.StatusOK).body
	if v.IconVersion != pngVersion(stored) || len(v.IconVersion) != 12 || e.c.brand().IconVersion != v.IconVersion {
		t.Fatalf("版本号：%+v", v)
	}
	if bytes.Contains(stored, []byte("TRAILING-PAYLOAD")) || bytes.Contains(stored, []byte("META-SECRET")) ||
		bytes.Contains(stored, []byte("zzzz")) || len(stored) >= len(padded) {
		t.Fatalf("重新编码以后不该带原文件的元数据和拼接的内容：%d 字节", len(stored))
	}
	img, err := png.Decode(bytes.NewReader(stored))
	if err != nil || img.Bounds() != image.Rect(0, 0, 64, 48) {
		t.Fatalf("存的图：%v %v", img.Bounds(), err)
	}
	e.wantAudit(e.admin, "settings.brand_icon_updated", "", fmt.Sprintf(`{"bytes":%d,"height":48,"version":"%s","width":64}`,
		len(stored), v.IconVersion))

	jpg := brandJPEG(t, 2048, 32)
	e.c.putIcon(jpg, "application/octet-stream").wantStatus(http.StatusOK).decode(&v)
	if got, _ := png.Decode(bytes.NewReader(e.c.get("/api/brand/icon").body)); got == nil || got.Bounds().Dx() != 2048 {
		t.Fatal("JPEG 存成 PNG")
	}

	webp := append([]byte("RIFF\x24\x00\x00\x00WEBPVP8 \x18\x00\x00\x00"), bytes.Repeat([]byte{0}, 24)...)
	svg := []byte(`<svg xmlns="http://www.w3.org/2000/svg" width="64" height="64"><rect width="64" height="64"/></svg>`)
	badIDAT := pngHeaderOnly(64, 64, []byte("not zlib at all, definitely not"))
	for _, c := range []struct {
		name, ct string
		data     []byte
		why      string
	}{
		{"GIF", "image/gif", brandGIF(t), "只能是 PNG 或 JPEG"},
		{"SVG", "image/svg+xml", svg, "只能是 PNG 或 JPEG"},
		{"WebP", "image/webp", webp, "只能是 PNG 或 JPEG"},
		{"写成 PNG 的 SVG", "image/png", svg, "只能是 PNG 或 JPEG"},
		{"只有文件头的前几个字节", "image/png", []byte("\x89PN"), "只能是 PNG 或 JPEG"},
		{"31 像素宽", "image/png", brandPNG(t, 31, 64), "这张是 31×64"},
		{"31 像素高", "image/jpeg", brandJPEG(t, 64, 31), "这张是 64×31"},
		{"2049 像素宽", "image/png", brandPNG(t, 2049, 32), "这张是 2049×32"},
		{"2049 像素高", "image/jpeg", brandJPEG(t, 40, 2049), "这张是 40×2049"},
		{"文件头声明 10 万像素见方", "image/png", pngHeaderOnly(100000, 100000, nil), "这张是 100000×100000"},
		{"文件头坏了", "image/png", append([]byte("\x89PNG\r\n\x1a\n"), bytes.Repeat([]byte{0xAB}, 64)...), "读不出宽高"},
		{"PNG 内容坏了", "image/png", badIDAT, "PNG 内容坏了"},
		{"JPEG 只有开头", "image/jpeg", jpg[:len(jpg)/3], "JPEG 内容坏了"},
	} {
		eb := e.c.putIcon(c.data, c.ct).wantError(http.StatusBadRequest, "bad_image")
		if !strings.Contains(eb.Detail, c.why) {
			t.Errorf("%s：%s", c.name, eb.Detail)
		}
	}
	// 没有请求体：Huma 自己的"缺少请求内容"（同别的接口），不是 bad_image。
	e.c.putIcon(nil, "image/png").wantError(http.StatusBadRequest, "invalid_input")
	tooBig := append(append([]byte(nil), icon...), bytes.Repeat([]byte{'z'}, brand.MaxIconBytes+1-len(icon))...)
	e.c.putIcon(tooBig, "image/png").wantError(http.StatusRequestEntityTooLarge, "body_too_large")
	if e.c.brand().IconVersion != v.IconVersion {
		t.Fatal("不合格的不该改动图标")
	}

	// 审计里没有图片内容：每一行都很短，不含 PNG、JPEG 的文件头，也不含 base64 的样子。
	rows, err := e.conn.Query(`SELECT COALESCE(detail, '') FROM audit_log WHERE action LIKE 'settings.brand%'`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		var detail string
		if err := rows.Scan(&detail); err != nil {
			t.Fatal(err)
		}
		n++
		if len(detail) > 120 || strings.Contains(detail, "PNG") || strings.Contains(detail, "iVBOR") || strings.Contains(detail, "/9j/") {
			t.Errorf("审计详情：%s", detail)
		}
	}
	if n != 2 {
		t.Fatalf("两次成功的上传，两行审计：%d", n)
	}
}

// b150：图标的缓存：v 等于现在的版本号时长期缓存（private、immutable：要登录的资源，共享缓存不存），不带或者不对时 no-cache 加
// ETag，If-None-Match 对得上回 304；一律带 nosniff 和 default-src 'none'。换了图标，旧版本号、旧 ETag 拿到的是新图（不是 304）；
// 删掉回到默认图标（审计记去掉的版本号），没传过也回 200。
func TestBrandIconCaching(t *testing.T) {
	e := newAdminEnv(t)
	c := e.loggedIn(e.makeUser("viewer", userOpts{roles: []string{"viewer"}}))
	check := func(res *response, cache, etag string) {
		t.Helper()
		if res.header.Get("Cache-Control") != cache || res.header.Get("ETag") != etag ||
			res.header.Get("X-Content-Type-Options") != "nosniff" || res.header.Get("Content-Security-Policy") != "default-src 'none'" {
			t.Fatalf("响应头：%v", res.header)
		}
	}
	const immutable = "private, max-age=31536000, immutable"
	// 默认图标的版本号随图片内容变（default- 加 SHA-256 前 8 位）。
	dv := brand.DefaultIconVersion()
	dtag := `"` + dv + `"`
	if !strings.HasPrefix(dv, "default-") || len(dv) != len("default-")+8 {
		t.Fatalf("默认图标的版本号：%q", dv)
	}
	check(c.get("/api/brand/icon").wantStatus(http.StatusOK), "no-cache", dtag)
	check(c.get("/api/brand/icon?v="+dv).wantStatus(http.StatusOK), immutable, dtag)
	check(c.get("/api/brand/icon?v=3f2a9c01b7de").wantStatus(http.StatusOK), "no-cache", dtag)
	// 以前固定的 default：不再长期缓存，旧的 ETag 也对不上（浏览器里存着的旧图会重新取）。
	check(c.get("/api/brand/icon?v=default").wantStatus(http.StatusOK), "no-cache", dtag)
	inm := func(tag string) func(*http.Request) {
		return func(r *http.Request) { r.Header.Set("If-None-Match", tag) }
	}
	c.get("/api/brand/icon", inm(`"default"`)).wantStatus(http.StatusOK)
	res := c.get("/api/brand/icon", inm(dtag)).wantStatus(http.StatusNotModified)
	if len(res.body) != 0 {
		t.Fatal("304 不带内容")
	}
	check(res, "no-cache", dtag)
	c.get("/api/brand/icon", inm(`W/"other", `+dtag)).wantStatus(http.StatusNotModified)
	c.get("/api/brand/icon", inm(`"other"`)).wantStatus(http.StatusOK)

	// 没传过图标也能删：200，什么都不写。
	var v brandView
	e.c.delete("/api/brand/icon").wantStatus(http.StatusOK).decode(&v)
	if v.IconVersion != dv || e.auditCount("settings.brand_icon_removed") != 0 {
		t.Fatalf("%+v", v)
	}

	e.c.putIcon(brandPNG(t, 32, 32), "image/png").wantStatus(http.StatusOK).decode(&v)
	tag := `"` + v.IconVersion + `"`
	res = c.get("/api/brand/icon?v=" + v.IconVersion).wantStatus(http.StatusOK)
	check(res, immutable, tag)
	if pngVersion(res.body) != v.IconVersion {
		t.Fatal("版本号是这份 PNG 的 SHA-256 前 12 位")
	}
	check(c.get("/api/brand/icon?v="+dv, inm(dtag)).wantStatus(http.StatusOK), "no-cache", tag)
	check(c.get("/api/brand/icon", inm(tag)).wantStatus(http.StatusNotModified), "no-cache", tag)
	if c.do(http.MethodHead, "/api/brand/icon", nil).status != http.StatusOK {
		t.Fatal("HEAD 也能取")
	}

	e.c.delete("/api/brand/icon").wantStatus(http.StatusOK).decode(&v)
	e.wantAudit(e.admin, "settings.brand_icon_removed", "", `{"version":"`+strings.Trim(tag, `"`)+`"}`)
	res = c.get("/api/brand/icon").wantStatus(http.StatusOK)
	if v.IconVersion != dv || c.brand().IconVersion != dv || !bytes.Equal(res.body, brand.DefaultIcon()) {
		t.Fatal("删掉以后回到默认图标")
	}
	check(res, "no-cache", dtag)
	// 别的接口照旧不缓存。
	if h := c.get("/api/brand").header.Get("Cache-Control"); h != "no-store" {
		t.Fatalf("GET /api/brand 的 Cache-Control：%q", h)
	}
}
