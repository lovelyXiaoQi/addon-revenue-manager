package api

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"arris/internal/brand"
)

// 接口组「团队名称和图标」（b150，internal/brand；界面主色 b160）：读的两个登录了就能用，不要求任何权限节点，受限会话（还在改初始密码、绑定
// 双因素身份认证）也能用；没登录 401。登录页故意不显示站名和图标（见 frontend.go 的放行规则），所以它们不公开。个人访问令牌
// 不放行（不在 tokenWhitelist 里）。改的要 settings.brand，照常过来源和 CSRF 检查，不要求身份确认。
// 审计由 internal/brand 写：settings.brand_updated（改前、改后的名称）、settings.brand_icon_updated（宽高、规范化后的字节数、
// 新版本号，不记图片内容）、settings.brand_icon_removed（去掉的版本号）、settings.brand_accent_updated（改前、改后的主色）。
const groupBrand = "团队名称和图标"

// brandIconPath 是取图标的地址：它的 Cache-Control 由处理函数按版本号定（见 securityHeaders 的例外）。
const brandIconPath = "/api/brand/icon"

// brandIconCSP 是图标响应的内容安全策略：只是一张图，什么都不许加载、执行。
const brandIconCSP = "default-src 'none'"

func (s *Server) routesBrand(api huma.API) {
	huma.Register(api, s.op(huma.Operation{
		Method: http.MethodGet, Path: "/api/brand", Summary: "团队名称、图标的版本和界面主色", Tags: []string{groupBrand},
		Description: "登录了就能取（受限会话也能）。name 没设过时是空字符串，界面显示「组件管理平台」。icon_version 是图标的版本号：" +
			"上传过图标时是规范化 PNG 的 SHA-256 前 12 位十六进制，没传过是 default；取图标时带上它（GET /api/brand/icon?v=版本）就能长期缓存。" +
			"accent 是界面主色：没设过（用默认那一套）是空字符串，否则是小写的 #rrggbb。",
	}, signedIn()), s.getBrand)
	huma.Register(api, s.op(huma.Operation{
		Method: http.MethodGet, Path: brandIconPath, Summary: "图标", Tags: []string{groupBrand},
		Description: "登录了就能取（受限会话也能）。PNG：上传过就是上传的（重新编码过的），否则是内置的默认图标。v 等于现在的版本号时 " +
			"Cache-Control: private, max-age=31536000, immutable（要登录的资源，不让共享缓存存）；不带 v 或者 v 不对时 Cache-Control: no-cache，带 ETag，" +
			"If-None-Match 对得上时回 304。一律带 X-Content-Type-Options: nosniff 和 Content-Security-Policy: default-src 'none'。",
		Responses: map[string]*huma.Response{
			"200": {Description: "图标", Content: map[string]*huma.MediaType{"image/png": {}}},
			"304": {Description: "If-None-Match 对得上：浏览器手上的就是现在的"},
		},
	}, signedIn()), s.getBrandIcon)
	huma.Register(api, s.op(huma.Operation{
		Method: http.MethodPut, Path: "/api/brand", Summary: "改团队名称", Tags: []string{groupBrand},
		Description: "name 去掉首尾空白后 1–20 个字符（按 Unicode 字符计），不能含控制字符、格式字符（双向控制符、零宽字符都算），" +
			"不能换行；不合规 400 invalid_input（说明里是 名称（body.name） 和哪一条不合格）。回答同 GET /api/brand。" +
			"飞书消息标题的前缀、新绑定的验证器里的发行方马上跟着变。审计 settings.brand_updated（改前、改后的名称；和现在一样时不写）。",
	}, need("settings.brand")), s.putBrand)
	huma.Register(api, s.op(huma.Operation{
		Method: http.MethodPut, Path: brandIconPath, Summary: "换图标", Tags: []string{groupBrand},
		MaxBodyBytes: brand.MaxIconBytes,
		// 1 MiB 在慢的网络上几秒传不完：读请求体的期限放到 30 秒（Huma 默认 5 秒）。
		BodyReadTimeout: 30 * time.Second,
		Description: "请求体就是图片文件本身（不用 multipart，Content-Type 不看），不超过 1 MiB（超了 413 body_too_large；" +
			"没有请求体 400 invalid_input「缺少请求内容」）。" +
			"按文件头认 PNG 或 JPEG；先只读文件头里的宽高，宽、高都要在 32–2048 像素之间，通过了才完整解码；存库前重新编码成 PNG" +
			"（去掉元数据和拼接在图片后面的内容；重新编码后超过 4 MiB 的不收）。认不出、解不开、尺寸不对 400 bad_image，说明里写是哪一条。" +
			"回答同 GET /api/brand。审计 settings.brand_icon_updated（宽高、规范化后的字节数、新版本号，不记图片内容）。",
	}, need("settings.brand")), s.putBrandIcon)
	huma.Register(api, s.op(huma.Operation{
		Method: http.MethodDelete, Path: brandIconPath, Summary: "回到默认图标", Tags: []string{groupBrand},
		Description: "没传过图标也回 200（什么都不写）。回答同 GET /api/brand。审计 settings.brand_icon_removed（去掉的版本号）。",
	}, need("settings.brand")), s.deleteBrandIcon)
	huma.Register(api, s.op(huma.Operation{
		Method: http.MethodPut, Path: "/api/brand/accent", Summary: "改界面主色", Tags: []string{groupBrand},
		Description: "accent 是 # 加 6 位十六进制（大小写都收，存成小写），空字符串回到默认那一套；不合规（含首尾带空白的）" +
			"400 invalid_input（说明里是 主色（body.accent） 和哪一条不合格）。后端不认识预设的名字。回答同 GET /api/brand。" +
			"审计 settings.brand_accent_updated（{from, to}，空字符串是默认；和现在一样时不写）。",
	}, need("settings.brand")), s.putBrandAccent)
}

type brandView struct {
	Name        string `json:"name" doc:"团队名称；没设过时是空字符串（界面显示「组件管理平台」）"`
	IconVersion string `json:"icon_version" doc:"图标的版本号：规范化 PNG 的 SHA-256 前 12 位十六进制；没传过图标时是 default- 加默认图标 SHA-256 的前 8 位（随默认图标变）"`
	Accent      string `json:"accent" doc:"界面主色：没设过（用默认那一套）是空字符串，否则是小写的 #rrggbb"`
}

func toBrandView(i brand.Info) brandView {
	return brandView{Name: i.Name, IconVersion: i.IconVersion, Accent: i.Accent}
}

func (s *Server) getBrand(ctx context.Context, _ *struct{}) (*body[brandView], error) {
	info, err := s.deps.Brand.Info(ctx)
	if err != nil {
		return nil, err
	}
	return respond(toBrandView(info)), nil
}

type brandIconInput struct {
	V           string `query:"v" maxLength:"64" doc:"图标的版本号（GET /api/brand 的 icon_version）：等于现在的版本时可以长期缓存"`
	IfNoneMatch string `header:"If-None-Match" maxLength:"1024"`
}

type brandIconOut struct {
	Status       int
	ContentType  string `header:"Content-Type"`
	CacheControl string `header:"Cache-Control"`
	ETag         string `header:"ETag"`
	CSP          string `header:"Content-Security-Policy"`
	NoSniff      string `header:"X-Content-Type-Options"`
	Body         []byte
}

func (s *Server) getBrandIcon(ctx context.Context, in *brandIconInput) (*brandIconOut, error) {
	data, version, err := s.deps.Brand.Icon(ctx)
	if err != nil {
		return nil, err
	}
	etag := `"` + version + `"`
	out := &brandIconOut{Status: http.StatusOK, CacheControl: "no-cache", ETag: etag, CSP: brandIconCSP, NoSniff: "nosniff"}
	if in.V == version {
		out.CacheControl = "private, max-age=31536000, immutable"
	}
	if etagMatches(in.IfNoneMatch, etag) {
		out.Status = http.StatusNotModified
		return out, nil
	}
	out.ContentType, out.Body = "image/png", data
	return out, nil
}

// etagMatches：If-None-Match（逗号隔开的一串，可以带 W/，或者是 *）里有没有 etag。
func etagMatches(header, etag string) bool {
	for part := range strings.SplitSeq(header, ",") {
		part = strings.TrimSpace(part)
		if part == "*" || strings.TrimPrefix(part, "W/") == etag {
			return true
		}
	}
	return false
}

type brandNameInput struct {
	Body struct {
		Name string `json:"name" maxLength:"200" doc:"团队名称：去掉首尾空白后 1–20 个字符"`
	}
}

func (s *Server) putBrand(ctx context.Context, in *brandNameInput) (*body[brandView], error) {
	name, problem := brand.CheckName(in.Body.Name)
	if problem != "" {
		return nil, errInvalidInput("请求参数不正确：" + paramText("body.name") + "，" + problem)
	}
	info, err := s.deps.Brand.SetName(ctx, name, principalOf(ctx).UserID)
	if err != nil {
		return nil, err
	}
	return respond(toBrandView(info)), nil
}

type brandIconUpload struct {
	RawBody []byte `doc:"图片文件本身（PNG 或 JPEG）"`
}

func (s *Server) putBrandIcon(ctx context.Context, in *brandIconUpload) (*body[brandView], error) {
	info, err := s.deps.Brand.SetIcon(ctx, in.RawBody, principalOf(ctx).UserID)
	if err != nil {
		return nil, err
	}
	return respond(toBrandView(info)), nil
}

func (s *Server) deleteBrandIcon(ctx context.Context, _ *struct{}) (*body[brandView], error) {
	info, err := s.deps.Brand.RemoveIcon(ctx, principalOf(ctx).UserID)
	if err != nil {
		return nil, err
	}
	return respond(toBrandView(info)), nil
}

type brandAccentInput struct {
	Body struct {
		Accent string `json:"accent" maxLength:"64" doc:"界面主色：# 加 6 位十六进制（如 #3b82f6），或者空字符串（回到默认）"`
	}
}

func (s *Server) putBrandAccent(ctx context.Context, in *brandAccentInput) (*body[brandView], error) {
	accent, problem := brand.CheckAccent(in.Body.Accent)
	if problem != "" {
		return nil, errInvalidInput("请求参数不正确：" + paramText("body.accent") + "，" + problem)
	}
	info, err := s.deps.Brand.SetAccent(ctx, accent, principalOf(ctx).UserID)
	if err != nil {
		return nil, err
	}
	return respond(toBrandView(info)), nil
}
