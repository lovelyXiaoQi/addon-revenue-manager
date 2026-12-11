package api

import (
	"context"
	"net/http"

	"github.com/danielgtaylor/huma/v2"
)

// routesSystem：健康检查。不需要登录（部署脚本用它确认程序已经起来），只回答 {"ok": true}，不透露版本等信息。
func (s *Server) routesSystem(api huma.API) {
	huma.Register(api, s.op(huma.Operation{
		Method: http.MethodGet, Path: "/api/health", Summary: "健康检查", Hidden: true,
	}, public()), func(context.Context, *struct{}) (*body[okBody], error) {
		return okResponse(), nil
	})
}
