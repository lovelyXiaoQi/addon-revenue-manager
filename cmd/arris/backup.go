package main

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"arris/internal/bjtime"
	"arris/internal/config"
	"arris/internal/db"
	"arris/internal/secret"
)

// backup 在线备份数据库（服务运行时也可以做），结果是一个独立的 SQLite 文件。
// 不给目标文件时放到数据目录的 backups/ 下，文件名带北京时间。
//
// 先写到目标所在目录里的随机临时名（.arris-backup-随机.partial，不是 .db 结尾，不会被当成备份），完整性检查、外键检查、
// 结构版本和应用标识都通过之后才改成目标名；目标已经存在时不覆盖（检查之前、改名的那一刻都核对）。中途失败、被打断时
// 目标名不会出现：检查没通过的临时文件删掉，被杀掉的进程留下的临时文件只会是 .partial。
func (a *app) backup(ctx context.Context, args []string) error {
	positional, err := parseArgs(a.newFlagSet("backup"), args)
	if err != nil {
		return err
	}
	if len(positional) > 1 {
		return errUsage
	}
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	dest := filepath.Join(cfg.DataDir, "backups", "arris-"+a.clock().In(bjtime.Zone).Format("20060102-150405")+".db")
	if len(positional) == 1 {
		dest = positional[0]
	}
	if dest, err = filepath.Abs(dest); err != nil {
		return err
	}
	if _, err := os.Lstat(dest); err == nil {
		return fmt.Errorf("目标文件已存在: %s", dest)
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	// 数据库不存在时不新建一个空的再备份（不迁移：备份的是库原来的样子）；不是这个平台的库不打开（见 existingdb.go）。
	if err := existingDatabase(ctx, cfg.DBPath()); err != nil {
		return err
	}
	conn, err := db.OpenExisting(cfg.DBPath())
	if errors.Is(err, db.ErrNoDatabase) {
		return fmt.Errorf("数据库不存在：%s", cfg.DBPath())
	}
	if err != nil {
		return err
	}
	defer conn.Close()
	if err := backupTo(ctx, conn, dest); err != nil {
		return fmt.Errorf("备份数据库: %w", err)
	}
	fmt.Fprintf(a.stdout, "已备份到 %s\n", dest)
	// 两步验证密钥和网易凭据是用服务器密钥加密的：只有数据库、没有密钥的备份恢复不出它们。
	if cfg.SecretKey != "" {
		fmt.Fprintln(a.stdout, "数据库备份不含服务器密钥（ARRIS_SECRET_KEY），需另行保存")
	} else if _, err := os.Stat(cfg.SecretKeyFile()); err == nil {
		fmt.Fprintf(a.stdout, "数据库备份不含 %s，需另行备份\n", filepath.Base(cfg.SecretKeyFile()))
	}
	// 备份不需要密钥，也不生成密钥；顺带核对一下手上的密钥，免得以为备份连同密钥都齐了。
	if warning := backupKeyWarning(ctx, cfg, conn); warning != "" {
		fmt.Fprintln(a.stderr, "注意："+warning)
	}
	return nil
}

// backupTo 把 conn 的库备份成 dest（见 backup）：临时名 → 检查 → 落盘 → 不覆盖地改名。
func backupTo(ctx context.Context, conn *sql.DB, dest string) error {
	dir := filepath.Dir(dest)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	var nonce [8]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return err
	}
	tmp := filepath.Join(dir, ".arris-backup-"+hex.EncodeToString(nonce[:])+".partial")
	published := false
	defer func() {
		if !published {
			os.Remove(tmp)
		}
	}()
	if err := db.Backup(ctx, conn, tmp); err != nil {
		return err
	}
	if err := checkBackup(ctx, tmp); err != nil {
		return err
	}
	if err := syncFile(tmp); err != nil {
		return err
	}
	if err := publishNoReplace(tmp, dest); err != nil {
		return err
	}
	published = true
	syncDir(dir)
	return nil
}

// checkBackup 只读检查刚写出来的备份：完整性和外键、是这个平台的库、结构版本不是 0。
func checkBackup(ctx context.Context, path string) error {
	conn, err := db.OpenReadOnly(path)
	if err != nil {
		return err
	}
	defer conn.Close()
	v, err := db.Identify(ctx, conn)
	if err != nil {
		return fmt.Errorf("备份的检查：%w", err)
	}
	if v == 0 {
		return errors.New("备份的检查：结构版本是 0")
	}
	problems, err := db.CheckIntegrity(ctx, conn, integrityLimit)
	if err != nil {
		return fmt.Errorf("备份的检查：%w", err)
	}
	if len(problems) > 0 {
		return errors.New("备份的检查：" + strings.Join(problems, "；"))
	}
	return nil
}

// publishNoReplace 把 tmp 改名成 dest，dest 已经存在时不覆盖：先建硬链接（dest 已存在时失败），再删掉 tmp；文件系统
// 不支持硬链接时，核对 dest 不存在之后改名。
func publishNoReplace(tmp, dest string) error {
	err := os.Link(tmp, dest)
	switch {
	case err == nil:
		return os.Remove(tmp)
	case errors.Is(err, fs.ErrExist):
		return fmt.Errorf("目标文件已存在: %s", dest)
	}
	if _, serr := os.Lstat(dest); serr == nil {
		return fmt.Errorf("目标文件已存在: %s", dest)
	} else if !errors.Is(serr, fs.ErrNotExist) {
		return serr
	}
	return os.Rename(tmp, dest)
}

// syncFile 把文件的内容落盘。
func syncFile(path string) error {
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// syncDir 尽量把目录项（改名）落盘；有的系统不支持对目录 Sync，不支持时忽略。
func syncDir(dir string) {
	if f, err := os.Open(dir); err == nil {
		_ = f.Sync()
		f.Close()
	}
}

// backupKeyWarning 核对手上的服务器密钥和库里的密文：找不到密钥、或者密钥解不开库里的数据时返回一句提醒。
// 核对出错不影响备份，只是不提醒。
func backupKeyWarning(ctx context.Context, cfg config.Config, conn *sql.DB) string {
	box, _, err := secret.Load(cfg.SecretKey, cfg.SecretKeyFile())
	if err != nil {
		return ""
	}
	if box == nil {
		if has, err := hasEncryptedData(ctx, conn); err == nil && has {
			return keyMissingWarning + "。这份备份里的加密数据要用原来的服务器密钥才能解开"
		}
		return ""
	}
	if warning, err := keyWarning(ctx, conn, box); err == nil && warning != "" {
		return warning + "。这份备份里的加密数据要用原来的服务器密钥才能解开"
	}
	return ""
}

func (a *app) clock() time.Time {
	if a.now != nil {
		return a.now()
	}
	return time.Now()
}
