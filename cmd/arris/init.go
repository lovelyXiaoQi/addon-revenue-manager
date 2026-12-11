package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"

	"arris/internal/config"
	"arris/internal/db"
)

// initDB 是 init 命令（部署脚本和平台之间的约定，见 dbcheck.go 开头）：库不存在就新建并升到最新结构，已存在就只升级；
// 可以重复运行。已有的文件不是这个平台的库时拒绝，什么都不改。新建的库带着应用标识（迁移 0008）。不碰服务器密钥（安装脚本把它写在 arris.env 里；本机不设时 serve 第一次启动在全新的库上生成）。
func (a *app) initDB(ctx context.Context, args []string) error {
	positional, err := parseArgs(a.newFlagSet("init"), args)
	if err != nil {
		return err
	}
	if len(positional) != 0 {
		return errUsage
	}
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	path := cfg.DBPath()
	existed, before, after, err := createOrMigrate(ctx, path)
	if err != nil {
		return err
	}
	switch {
	case !existed:
		fmt.Fprintf(a.stdout, "已新建 %s，结构版本 %d\n", path, after)
	case before != after:
		fmt.Fprintf(a.stdout, "已升级 %s，结构版本 %d → %d\n", path, before, after)
	default:
		fmt.Fprintf(a.stdout, "%s 已是结构版本 %d\n", path, after)
	}
	return nil
}

// createOrMigrate 是 init 的核心（local 第一次运行也用它）：path 处没有库就新建，有就升到最新结构。返回原来有没有、
// 升级前后的结构版本。已有的文件不是这个平台的库时拒绝，什么都不改。
func createOrMigrate(ctx context.Context, path string) (existed bool, before, after int, err error) {
	_, err = os.Stat(path)
	existed = err == nil
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return false, 0, 0, err
	}
	// 已有的文件先只读核对是这个平台的库（或者空库）：别的程序的库不打开、不升级（见 existingdb.go）。
	if err := checkBeforeCreate(ctx, path); err != nil {
		return existed, 0, 0, err
	}
	conn, err := db.Open(path)
	if err != nil {
		return existed, 0, 0, err
	}
	defer conn.Close()
	if before, err = db.Version(ctx, conn); err != nil {
		return existed, 0, 0, err
	}
	if err := db.Migrate(ctx, conn); err != nil {
		return existed, before, 0, err
	}
	if after, err = db.Version(ctx, conn); err != nil {
		return existed, before, 0, err
	}
	return existed, before, after, nil
}
