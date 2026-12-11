package api

import (
	"context"
	"net/http"
	"net/url"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"arris/internal/clientdist"
	"arris/internal/submissions"
)

// 接口组「命令行工具」：平台带的命令行客户端 arrisctl（发布包里的 clients/，见 internal/clientdist）的版本与下载。网页的会话和
// 个人访问令牌（任何范围）都能用——arrisctl update 凭令牌取；网页在「设置 · 工具」里给下载。
//
//   - GET /api/client/latest：这一版带的客户端；没带时 files 为空数组。
//   - GET /api/client/download/{name}：下载一个，name 只认四个文件名（不拼路径；别的名字、大小写不同、.. 一律 404）。和 SHA256SUMS
//     对不上的不给（latest 里也不列，服务日志记 ERROR）。支持 Range；ETag 是强校验的 "sha256-<摘要>"；每人每分钟 6 次。
const groupClient = "命令行工具"

// 下载命令行工具：每人每分钟 6 次（桶 6 个，每 10 秒补 1 个），超了 429 rate_limited（带 retry_after）。
const (
	clientDownloadBurst  = 6
	clientDownloadRefill = 0.1 // 每秒
)

func (s *Server) routesClient(api huma.API) {
	r := fullSession().viaAnyToken()
	huma.Register(api, s.op(huma.Operation{
		Method: http.MethodGet, Path: "/api/client/latest", Summary: "命令行工具的版本与下载", Tags: []string{groupClient},
		Description: "这一版平台带的命令行工具（arrisctl）：版本（和平台同一个版本号）和各系统的文件（名字、大小、SHA-256）。" +
			"这一版没有带、或者文件和 SHA256SUMS 对不上时 files 是空数组（对不上的不列）。",
	}, r), s.clientLatest)
	s.rawRoute(huma.Operation{
		Method: http.MethodGet, Path: "/api/client/download/{name}", Summary: "下载命令行工具", Tags: []string{groupClient},
		Description: "原样给出文件（application/octet-stream，Content-Disposition: attachment，X-Content-Type-Options: nosniff，" +
			"Cache-Control: private, no-cache）。ETag 是强校验的 \"sha256-<摘要>\"，支持 Range、If-Range、If-None-Match。" +
			"name 只认 latest 里列的文件名，别的（含大小写不同、带路径的）、这一版没带的、和 SHA256SUMS 对不上的 404 not_found。" +
			"每人每分钟 6 次，超了 429 rate_limited（带 retry_after）。低于 16 KiB/s 持续 30 秒断开。",
		Parameters: []*huma.Param{
			{Name: "name", In: "path", Required: true, Schema: &huma.Schema{Type: "string", Enum: clientNames()}},
		},
		Responses: map[string]*huma.Response{"200": {Description: "文件内容"}, "206": {Description: "Range 请求的那一段"}},
	}, r, s.downloadClient)
}

func clientNames() []any {
	out := make([]any, 0, len(clientdist.Names))
	for _, n := range clientdist.Names {
		out = append(out, n.Name)
	}
	return out
}

type clientFileView struct {
	OS     string `json:"os" enum:"windows,darwin,linux"`
	Arch   string `json:"arch" enum:"amd64,arm64"`
	Name   string `json:"name" doc:"文件名，下载用 GET /api/client/download/{name}"`
	Size   int64  `json:"size" doc:"字节数"`
	SHA256 string `json:"sha256" doc:"小写十六进制"`
}

type clientLatestView struct {
	Version string           `json:"version" doc:"这一版命令行工具的版本（发布包 clients/VERSION；读不到时是平台的版本）"`
	Files   []clientFileView `json:"files" doc:"能下载的文件，顺序固定：windows/amd64、darwin/arm64、darwin/amd64、linux/amd64（没带的不列）；没带时为空数组"`
}

func (s *Server) clientLatest(ctx context.Context, _ *struct{}) (*body[clientLatestView], error) {
	version, files := s.deps.Clients.Manifest()
	out := clientLatestView{Version: version, Files: make([]clientFileView, 0, len(files))}
	for _, f := range files {
		out.Files = append(out.Files, clientFileView{OS: f.OS, Arch: f.Arch, Name: f.Name, Size: f.Size, SHA256: f.SHA256})
	}
	return respond(out), nil
}

func (s *Server) downloadClient(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	fh, f, ok := s.deps.Clients.Open(r.PathValue("name"))
	if !ok {
		return newHTTPError(http.StatusNotFound, "not_found", "没有这个文件")
	}
	defer fh.Close()
	// 按人限速只算真的下载（名字不对的 404 不占次数）。
	if ok, wait := s.clientDownloads.take(principalOf(ctx).UserID); !ok {
		return errRateLimited(wait)
	}
	h := w.Header()
	h.Set("Content-Type", "application/octet-stream")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Cache-Control", "private, no-cache")
	h.Set("Content-Disposition", "attachment; filename=\""+f.Name+"\"; filename*=UTF-8''"+url.PathEscape(f.Name))
	h.Set("ETag", `"sha256-`+f.SHA256+`"`)
	// 写期限按最低速率续（同取提交里的文件）：经中转下载一个十几 MB 的文件可能超过服务的写超时。
	out := newMinRateWriter(w, http.NewResponseController(w).SetWriteDeadline, s.downloadIdle, submissions.DownloadIdleBytes)
	http.ServeContent(out, r, "", time.Time{}, fh)
	return nil
}
