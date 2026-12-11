//go:build ignore

// mkzip 把目录打成 zip，给 scripts/release.sh 出 Windows 上本机运行用的包（Git Bash 里没有 zip 命令）。同样的文件出同样的字节：
// 条目按名字排序，时间一律用 -mtime 给的（提交时间，UTC），不记属主；目录 0755，*.exe 0755，别的 0644。
// 名字里有中文（启动.bat）的条目，archive/zip 自己标上 UTF-8，Windows 的资源管理器认得。
//
//	go run scripts/mkzip.go -o 输出.zip -mtime Unix秒 -C 目录 条目…
package main

import (
	"archive/zip"
	"compress/flate"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

func main() {
	out := flag.String("o", "", "输出的 zip 文件")
	mtime := flag.Int64("mtime", -1, "条目的修改时间（Unix 秒）")
	dir := flag.String("C", ".", "条目相对于这个目录")
	flag.Parse()
	if *out == "" || *mtime < 0 || flag.NArg() == 0 {
		fmt.Fprintln(os.Stderr, "用法：go run scripts/mkzip.go -o 输出.zip -mtime Unix秒 -C 目录 条目…")
		os.Exit(2)
	}
	if err := run(*out, time.Unix(*mtime, 0).UTC(), *dir, flag.Args()); err != nil {
		fmt.Fprintln(os.Stderr, "mkzip："+err.Error())
		os.Exit(1)
	}
}

type entry struct {
	name string // zip 里的名字（/ 分隔，目录以 / 结尾）
	path string // 磁盘上的路径
	dir  bool
}

func run(out string, mtime time.Time, dir string, roots []string) (err error) {
	var entries []entry
	for _, root := range roots {
		walkErr := filepath.WalkDir(filepath.Join(dir, root), func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			rel, err := filepath.Rel(dir, p)
			if err != nil {
				return err
			}
			name := filepath.ToSlash(rel)
			switch {
			case d.IsDir():
				entries = append(entries, entry{name: name + "/", path: p, dir: true})
			case d.Type().IsRegular():
				entries = append(entries, entry{name: name, path: p})
			default:
				return fmt.Errorf("%s 不是普通文件或目录", p)
			}
			return nil
		})
		if walkErr != nil {
			return walkErr
		}
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].name < entries[j].name })

	f, err := os.Create(out)
	if err != nil {
		return err
	}
	defer func() {
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			os.Remove(out)
		}
	}()
	zw := zip.NewWriter(f)
	zw.RegisterCompressor(zip.Deflate, func(w io.Writer) (io.WriteCloser, error) {
		return flate.NewWriter(w, flate.BestCompression)
	})
	for _, e := range entries {
		h := &zip.FileHeader{Name: e.name, Modified: mtime, Method: zip.Deflate}
		switch {
		case e.dir:
			h.Method = zip.Store
			h.SetMode(fs.ModeDir | 0o755)
		case strings.HasSuffix(e.name, ".exe"):
			h.SetMode(0o755)
		default:
			h.SetMode(0o644)
		}
		w, err := zw.CreateHeader(h)
		if err != nil {
			return err
		}
		if e.dir {
			continue
		}
		if err := copyFile(w, e.path); err != nil {
			return err
		}
	}
	return zw.Close()
}

func copyFile(w io.Writer, path string) error {
	src, err := os.Open(path)
	if err != nil {
		return err
	}
	_, err = io.Copy(w, src)
	return errors.Join(err, src.Close())
}
