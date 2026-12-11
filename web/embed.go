//go:build embedweb

// Package web 提供编译好的前端文件。
//
// 发布构建带 embedweb 标签（go build -tags embedweb），把 web/dist 编译进程序：构建前要先 npm run build。
// 不带这个标签时（开发、跑后端测试）用 embed_dev.go 里的替身，从 ARRIS_FRONTEND_DIST 指定的目录读，
// 这样没构建前端也能编译和测试后端。
package web

import (
	"embed"
	"io/fs"
)

// all: 前缀让以点开头的 .vite/manifest.json 也编译进来（服务端靠它判断哪些文件属于登录页）。
//
//go:embed all:dist
var dist embed.FS

// Dist 返回前端构建产物的根目录（index.html、login.html、assets/、.vite/manifest.json）。
func Dist() (fs.FS, error) {
	return fs.Sub(dist, "dist")
}
