//go:build !embedweb

// Package web 提供编译好的前端文件。
//
// 发布构建带 embedweb 标签（go build -tags embedweb），把 web/dist 编译进程序（见 embed.go）。
// 不带这个标签时用这里的替身：从 ARRIS_FRONTEND_DIST 指定的目录读，这样没构建前端也能编译和测试后端。
package web

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"
)

// Dist 返回前端构建产物的根目录（index.html、login.html、assets/、.vite/manifest.json）：
// 读环境变量 ARRIS_FRONTEND_DIST 指定的目录。没设置时报错，调用方可以只提供接口。
// 用 os.Root 打开，目录里的符号链接指不到目录外面去。
func Dist() (fs.FS, error) {
	dir := strings.TrimSpace(os.Getenv("ARRIS_FRONTEND_DIST"))
	if dir == "" {
		return nil, errors.New("这个程序没有内嵌前端（不是用 -tags embedweb 构建的），也没有用 ARRIS_FRONTEND_DIST 指定前端目录")
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, fmt.Errorf("打开前端目录: %w", err)
	}
	return root.FS(), nil
}
