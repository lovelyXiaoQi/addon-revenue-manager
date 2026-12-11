package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"

	"arris/internal/db"
)

// 库只能由 init 和 user create（首次安装时人显式执行的两步）新建。别的要用库的命令（serve、user 的其余子命令、backup、
// reset-encrypted）在库不存在时回答"数据库不存在：路径"、退出码 1，什么文件、目录都不新建——不然一条打错了
// 数据目录的维护命令就会在那里悄悄建出一个空库，之后的服务、备份都对着它做。

// 打开之前还要核对库是这个平台的（db.Identify：应用标识，没有应用标识的老库核对那个版本该有的表）：别的程序的库
// （哪怕结构版本和表名看起来对）不能被当成这个平台的库迁移、写入。核对只读，不是的什么都不改。

// existingDatabase 检查 path 处的库存在、是这个平台的、结构版本不是 0（不是空文件）：只读打开，不写库文件。
func existingDatabase(ctx context.Context, path string) error {
	v, err := identifyFile(ctx, path)
	if err != nil {
		return err
	}
	if v == 0 {
		return fmt.Errorf("数据库 %s 的结构版本是 0（空文件，或者不是这个平台的数据库）", path)
	}
	return nil
}

// identifyFile 只读打开 path 处已有的库、核对它是这个平台的（db.Identify），返回结构版本（0 = 一张表都没有的空库）。
// 库不存在时回答"数据库不存在：路径"。
func identifyFile(ctx context.Context, path string) (int, error) {
	conn, err := db.OpenReadOnly(path)
	if errors.Is(err, db.ErrNoDatabase) {
		return 0, fmt.Errorf("数据库不存在：%s", path)
	}
	if err != nil {
		return 0, err
	}
	defer conn.Close()
	v, err := db.Identify(ctx, conn)
	if errors.Is(err, db.ErrForeignDatabase) {
		return v, fmt.Errorf("数据库 %s %w，没有打开", path, err)
	}
	if err != nil {
		return v, fmt.Errorf("读数据库 %s：%w", path, err)
	}
	return v, nil
}

// checkBeforeCreate 是会新建库的命令（init、user create）在打开之前的核对：path 不存在时什么都不做（照常新建）；
// 存在时只读核对它是这个平台的库或者空库，不是的不打开（读写打开会改它的库头、照常迁移会往里建表）。
func checkBeforeCreate(ctx context.Context, path string) error {
	if _, err := os.Lstat(path); errors.Is(err, fs.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	_, err := identifyFile(ctx, path)
	return err
}

// openExistingDB 打开 path 处已有的库（见 existingDatabase；查完之后到打开之间文件被删掉了也不会新建）。不迁移：要升级的由
// 调用方 Migrate。
func openExistingDB(ctx context.Context, path string) (*sql.DB, error) {
	if err := existingDatabase(ctx, path); err != nil {
		return nil, err
	}
	conn, err := db.OpenExisting(path)
	if errors.Is(err, db.ErrNoDatabase) {
		return nil, fmt.Errorf("数据库不存在：%s", path)
	}
	return conn, err
}
