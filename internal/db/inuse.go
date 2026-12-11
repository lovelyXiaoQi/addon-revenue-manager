package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
)

// ErrInUse 表示库正被别的程序开着（多半是服务还在运行）。
var ErrInUse = errors.New("库正被别的程序打开着（服务是不是还在运行？）")

// EnsureNotInUse 确认没有别的程序开着 path 处的库（reset-encrypted 用：服务开着库时不清）。在打开库之前调用（自己开着的连接
// 也算"别的"）。
//
// 服务运行时它的连接池里一直留着读过库的空闲连接（启动时迁移、之后定时任务和请求都在读）：WAL 模式下读过库的连接一直持有库
// 文件的共享锁，空闲时也不放（只打开、还没读过库的连接不持有）。这里用一个独占模式（locking_mode=EXCLUSIVE）的连接试着开写
// 事务，要拿库文件的独占锁：有这样的连接开着就拿不到，等 2 秒后报 ErrInUse，而不是挂住。库文件还不存在时直接通过。
func EnsureNotInUse(ctx context.Context, path string) error {
	if _, err := os.Stat(path); errors.Is(err, fs.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	probe, err := sql.Open("sqlite", "file:"+escapePath(path)+"?_pragma=busy_timeout(2000)&_pragma=locking_mode(EXCLUSIVE)")
	if err != nil {
		return err
	}
	defer probe.Close()
	probe.SetMaxOpenConns(1)
	if _, err := probe.ExecContext(ctx, `BEGIN EXCLUSIVE`); err != nil {
		if isBusy(err) {
			return ErrInUse
		}
		return fmt.Errorf("检查库是否被占用：%w", err)
	}
	_, err = probe.ExecContext(ctx, `ROLLBACK`)
	return err
}

// isBusy：SQLITE_BUSY 或 SQLITE_LOCKED（驱动开着扩展错误码，低 8 位是主错误码）。
func isBusy(err error) bool {
	var coded interface{ Code() int }
	if !errors.As(err, &coded) {
		return false
	}
	switch coded.Code() & 0xff {
	case sqliteBusy, sqliteLocked:
		return true
	}
	return false
}
