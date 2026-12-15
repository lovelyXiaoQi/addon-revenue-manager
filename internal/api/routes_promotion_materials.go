package api

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"arris/internal/apperr"
	"arris/internal/promotions"
)

const (
	promotionMetadataLimit = 512 << 10
	promotionBodyLimit     = promotions.MaxImageBytes + promotionMetadataLimit + (64 << 10)
)

func promotionEditor(ctx context.Context) promotions.Editor {
	scope := scopeOf(ctx, "promotions.materials")
	return promotions.Editor{UserID: principalOf(ctx).UserID, All: scope.All, MemberID: scope.MemberID}
}

func (s *Server) routesPromotionMaterials(api huma.API) {
	const base = "/api/promotions/{account_id}"
	const materials = base + "/materials"
	const component = materials + "/{component_id}"
	edit := needScope("promotions.materials")
	op := func(method, path, title, desc string) huma.Operation {
		return s.op(huma.Operation{Method: method, Path: path, Summary: title, Description: desc, Tags: []string{"推广位"}}, edit)
	}
	huma.Register(api, op(http.MethodGet, materials, "推广素材列表", "按手机版上架项和当前负责人过滤。读取本地资料，不访问网易。"), s.listPromotionMaterials)
	huma.Register(api, op(http.MethodGet, component, "推广素材详情", "省略 version 或填 0 读取最新版本。还未保存时返回版本 0 的空白草稿。"), s.getPromotionMaterial)
	image := op(http.MethodGet, component+"/image", "推广宣传图预览", "按组件和素材版本鉴权。默认给成图（940×450）；original=true 给裁剪用的源图"+
		"（保存时从原图缩出的工作图，94:45 取景框最宽 1880 像素；没有源图时也给成图）。"+promotionPictureDoc)
	huma.Register(api, pictureOp(image), s.getPromotionImage)
	save := op(http.MethodPut, component, "保存推广素材", "week_scope 为 every（每周）、selected（仅 overrides 中的展示周）或 range（valid_from 至 valid_until）。活动和更新说明分别沿用默认文案，只有非空的当周内容会替换默认值。保留原 version、item_id、mode 和图文，image_action 为 keep、remove 或 replace。原版本变化时返回 409。")
	save.MaxBodyBytes = promotionBodyLimit
	save.BodyReadTimeout = 90 * time.Second
	save.RequestBody = &huma.RequestBody{Required: true, Content: map[string]*huma.MediaType{
		"multipart/form-data": {Schema: &huma.Schema{Type: "string", Format: "binary", Description: "material 为推广素材 JSON，可选 crop 为 x、y、width、height 像素矩形（换图时是这次上传的原图的坐标，重新裁剪时是 source_image 的坐标）。" +
			"image 为 PNG 或 JPEG，最大 10 MB，长边不超过 4096、总像素不超过 838 万，16 位、隔行扫描、渐进式这类解码占内存多的另有上限（422 bad_promotion_image）。" +
			"默认按 94:45 居中裁剪。原图不留：解码一次就缩成工作图存为 source_image，成图是 940×450。图片处理排不上时 503 busy（带 Retry-After 和 retry_after）。"}},
	}}
	huma.Register(api, save, s.putPromotionMaterial)
	huma.Register(api, s.op(huma.Operation{Method: http.MethodPut, Path: base + "/rule", Tags: []string{"推广位"}, Summary: "保存账号的预演规则",
		Description: "只改变本地预演。通过 version 防止覆盖其他人的修改。weekday 为 1 到 7，1 代表周一，run_time 按北京时间 HH:MM。"},
		need("promotions.materials.all")), s.putPromotionRule)
}

type materialRead struct {
	AccountID   int64 `path:"account_id" minimum:"1"`
	ComponentID int64 `path:"component_id" minimum:"1"`
	Version     int64 `query:"version" minimum:"0"`
}

type materialImageRead struct {
	AccountID   int64  `path:"account_id" minimum:"1"`
	ComponentID int64  `path:"component_id" minimum:"1"`
	Version     int64  `query:"version" minimum:"0"`
	Original    bool   `query:"original"`
	V           string `query:"v" maxLength:"64" doc:"这张图 SHA-256 的前 12 位：对得上时长期缓存"`
	IfNoneMatch string `header:"If-None-Match" maxLength:"1024"`
}

// pictureQuery 是取宣传图时的缓存参数（同取团队图标）。
type pictureQuery struct{ V, IfNoneMatch string }

type materialWrite struct {
	AccountID   int64  `path:"account_id" minimum:"1"`
	ComponentID int64  `path:"component_id" minimum:"1"`
	ContentType string `header:"Content-Type"`
	RawBody     []byte `contentType:"multipart/form-data"`
}

// promotionPictureDoc 是两个取宣传图的接口共同的说明。
const promotionPictureDoc = "都是平台重新编码过的 PNG 或 JPEG（格式同上传的原图），不含原文件的元数据和附加数据。v 等于这张图 SHA-256 的前 12 位时" +
	"长期缓存（Cache-Control: private, max-age=31536000, immutable），ETag 同 v，If-None-Match 对得上回 304；没带 v 或对不上时不缓存。" +
	"旧版本里原样存下的图要先重新编码，图片处理排不上时 503 busy（带 Retry-After 和 retry_after）。"

func pictureOp(op huma.Operation) huma.Operation {
	op.Responses = map[string]*huma.Response{
		"200": {Description: "宣传图", Content: map[string]*huma.MediaType{"image/png": {}, "image/jpeg": {}}},
		"304": {Description: "浏览器缓存里的还能用"},
	}
	return op
}

type pictureOut struct {
	Status       int
	ContentType  string `header:"Content-Type"`
	CacheControl string `header:"Cache-Control"`
	ETag         string `header:"ETag"`
	CSP          string `header:"Content-Security-Policy"`
	NoSniff      string `header:"X-Content-Type-Options"`
	Body         []byte
}

// promotionPicture 按 v 和 If-None-Match 给出宣传图（同取团队图标）：浏览器缓存里有的不读库里的图片字节。
func promotionPicture(q pictureQuery, load func(skip func(string) bool) (*promotions.Picture, error)) (*pictureOut, error) {
	p, err := load(func(tag string) bool { return etagMatches(q.IfNoneMatch, `"`+tag+`"`) })
	if err != nil {
		return nil, err
	}
	out := &pictureOut{Status: http.StatusOK, ETag: `"` + p.Tag() + `"`, CSP: "default-src 'none'", NoSniff: "nosniff"}
	if q.V == p.Tag() {
		out.CacheControl = "private, max-age=31536000, immutable"
	}
	if p.Data == nil {
		out.Status = http.StatusNotModified
		return out, nil
	}
	out.ContentType, out.Body = "image/"+p.Format, p.Data
	return out, nil
}

type ruleWrite struct {
	AccountID int64 `path:"account_id" minimum:"1"`
	Body      promotions.Rule
}

func (s *Server) listPromotionMaterials(ctx context.Context, in *promotionInput) (*body[[]promotions.MaterialSummary], error) {
	list, err := s.deps.Promotions.List(ctx, promotionEditor(ctx), in.AccountID)
	if err != nil {
		return nil, err
	}
	return respond(list), nil
}
func (s *Server) getPromotionMaterial(ctx context.Context, in *materialRead) (*body[promotions.Material], error) {
	m, err := s.deps.Promotions.Get(ctx, promotionEditor(ctx), in.AccountID, in.ComponentID, in.Version)
	if err != nil {
		return nil, err
	}
	return respond(*m), nil
}
func (s *Server) getPromotionImage(ctx context.Context, in *materialImageRead) (*pictureOut, error) {
	return promotionPicture(pictureQuery{in.V, in.IfNoneMatch}, func(skip func(string) bool) (*promotions.Picture, error) {
		return s.deps.Promotions.Picture(ctx, promotionEditor(ctx), in.AccountID, in.ComponentID, in.Version, in.Original, skip)
	})
}

func (s *Server) putPromotionMaterial(ctx context.Context, in *materialWrite) (*body[promotions.Material], error) {
	input, file, err := parseMaterial(in)
	if err != nil {
		return nil, err
	}
	m, err := s.deps.Promotions.Save(ctx, promotionEditor(ctx), in.AccountID, in.ComponentID, input, file)
	if err != nil {
		return nil, err
	}
	return respond(*m), nil
}

// 图和文案在一个请求、一个版本里保存。逐段限制字段大小，只接收一份 JSON 和至多一张图，绝不落临时文件。
func parseMaterial(in *materialWrite) (promotions.SaveInput, *promotions.Upload, error) {
	var result promotions.SaveInput
	var file *promotions.Upload
	bad := apperr.BadRequest("invalid_input", "推广素材表单不完整或格式不对")
	typ, params, err := mime.ParseMediaType(in.ContentType)
	if err != nil || typ != "multipart/form-data" || params["boundary"] == "" {
		return result, nil, bad
	}
	r := multipart.NewReader(bytes.NewReader(in.RawBody), params["boundary"])
	found := false
	for {
		p, err := r.NextRawPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			return result, nil, bad
		}
		switch p.FormName() {
		case "material":
			if found || p.FileName() != "" {
				return result, nil, bad
			}
			b, err := io.ReadAll(io.LimitReader(p, promotionMetadataLimit+1))
			if err != nil {
				return result, nil, bad
			}
			if len(b) > promotionMetadataLimit {
				return result, nil, errBodyTooLarge()
			}
			dec := json.NewDecoder(bytes.NewReader(b))
			dec.DisallowUnknownFields()
			if dec.Decode(&result) != nil || dec.Decode(&struct{}{}) != io.EOF {
				return result, nil, bad
			}
			found = true
		case "image":
			if file != nil || p.FileName() == "" {
				return result, nil, bad
			}
			b, err := io.ReadAll(io.LimitReader(p, promotions.MaxImageBytes+1))
			if err != nil {
				return result, nil, bad
			}
			if len(b) > promotions.MaxImageBytes {
				return result, nil, errBodyTooLarge()
			}
			file = &promotions.Upload{Name: p.FileName(), Data: b}
		default:
			return result, nil, bad
		}
	}
	if !found {
		return result, nil, bad
	}
	return result, file, nil
}

func (s *Server) putPromotionRule(ctx context.Context, in *ruleWrite) (*body[promotions.Rule], error) {
	r, err := s.deps.Promotions.SaveRule(ctx, promotionEditor(ctx), in.AccountID, in.Body)
	if err != nil {
		return nil, err
	}
	return respond(r), nil
}
