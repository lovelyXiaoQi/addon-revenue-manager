package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"arris/internal/client"
	"arris/internal/clientdist"
)

// arrisctl update：换成平台带的那一版。命令行工具该和它连的平台同版，所以规则是"和平台不一样就换"（不比新旧：版本号前面可能带
// 标签，不按日期解析）；--check 只说一不一样。只从已登录的那个平台地址下载（不跟随跳转），下载到可执行文件同目录的随机名临时
// 文件（0600），核对大小和 SHA-256 之后改权限、替换自己：
//
//   - macOS / Linux：改名盖过去（原子的；正在跑的进程照用原来的那份）。
//   - Windows：正在运行的文件不能覆盖、不能删，但能改名：先把自己改名成 .old，再把新的放到原来的名字上；放不上就把 .old 改回来。
//     .old 在下次启动时删掉（cleanupOld）。
//
// 任何一步失败都恢复原样、删掉临时文件。

// updateResult 是 update 的结果（--json 打印它）。
type updateResult struct {
	Local    string `json:"local" doc:"本机的版本"`
	Platform string `json:"platform" doc:"平台带的版本"`
	Same     bool   `json:"same"`
	File     string `json:"file,omitempty" doc:"本机这个系统的文件名"`
	SHA256   string `json:"sha256,omitempty"`
	Updated  bool   `json:"updated"`
	Note     string `json:"note,omitempty"`
}

func (a *app) executable() (string, error) {
	exe, err := a.exePath()
	if err != nil {
		return "", err
	}
	if real, err := filepath.EvalSymlinks(exe); err == nil {
		exe = real
	}
	return exe, nil
}

// update 见文件开头。
func (a *app) update(ctx context.Context, c *client.Client, check bool, out func(any, func()) int) int {
	rel, err := c.ClientLatest(ctx)
	if err != nil {
		return a.fail(err)
	}
	name := clientdist.NameFor(a.goos, a.goarch)
	res := updateResult{Local: version, Platform: rel.Version, Same: rel.Version == version, File: name}
	var file *client.ClientFile
	for i := range rel.Files {
		if rel.Files[i].Name == name && name != "" {
			file = &rel.Files[i]
		}
	}
	switch {
	case len(rel.Files) == 0:
		res.Note = "平台这一版没有带命令行工具"
	case file == nil:
		res.Note = fmt.Sprintf("平台没有带 %s/%s 的命令行工具", a.goos, a.goarch)
	default:
		res.SHA256 = file.SHA256
	}
	text := func() {
		same := "不一样"
		if res.Same {
			same = "一样"
		}
		fmt.Fprintf(a.stdout, "本机 %s，平台 %s：%s", res.Local, res.Platform, same)
		if res.Note != "" {
			fmt.Fprint(a.stdout, "（"+res.Note+"）")
		}
		fmt.Fprintln(a.stdout)
		if res.Updated {
			fmt.Fprintf(a.stdout, "已换成平台带的 %s（%s，SHA-256 %s）。\n", res.Platform, res.File, res.SHA256)
		}
	}
	if check || res.Same {
		return out(res, text)
	}
	if file == nil {
		out(res, text)
		return 1
	}
	exe, err := a.executable()
	if err != nil {
		return a.fail(fmt.Errorf("找不到自己的可执行文件：%w", err))
	}
	if err := a.replaceSelf(ctx, c, exe, file); err != nil {
		return a.fail(err)
	}
	res.Updated = true
	return out(res, text)
}

// replaceSelf 下载 file、核对、替换 exe（见文件开头）。
func (a *app) replaceSelf(ctx context.Context, c *client.Client, exe string, file *client.ClientFile) error {
	st, err := os.Stat(exe)
	if err != nil {
		return err
	}
	dir := filepath.Dir(exe)
	tmp, err := os.CreateTemp(dir, ".arrisctl-update-*")
	if err != nil {
		return fmt.Errorf("没法在 %s 里写新的（要有写这个目录的权限）：%w", dir, err)
	}
	tmpPath := tmp.Name()
	ok := false
	defer func() {
		if !ok {
			_ = os.Remove(tmpPath)
		}
	}()
	h := sha256.New()
	err = c.DownloadClient(ctx, file.Name, io.MultiWriter(tmp, h), file.Size, 0)
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != file.SHA256 {
		return fmt.Errorf("下载的文件和平台给的 SHA-256 对不上（%s，应为 %s）：没有替换", got, file.SHA256)
	}
	if err := os.Chmod(tmpPath, st.Mode().Perm()|0o700); err != nil {
		return err
	}
	if err := swapExecutable(exe, tmpPath, a.goos == "windows"); err != nil {
		return err
	}
	ok = true
	return nil
}

// swapExecutable 把 tmp 放到 exe 的位置。windows 为真时先把 exe 改名成 .old（正在运行的文件只能改名），放不上就改回来。
func swapExecutable(exe, tmp string, windows bool) error {
	if !windows {
		return os.Rename(tmp, exe)
	}
	old := exe + ".old"
	if err := os.Remove(old); err != nil && !errors.Is(err, os.ErrNotExist) {
		// 上次换下来的还在跑（比如另一个窗口里的 arrisctl mcp）：删不掉，另起一个名字。
		old = fmt.Sprintf("%s.old-%d", exe, time.Now().UnixNano())
	}
	if err := os.Rename(exe, old); err != nil {
		return fmt.Errorf("没法把正在用的 %s 挪开：%w", filepath.Base(exe), err)
	}
	if err := os.Rename(tmp, exe); err != nil {
		if rerr := os.Rename(old, exe); rerr != nil {
			return fmt.Errorf("放新的失败（%v），也没能把原来的改回去（%v）：原来的在 %s", err, rerr, old)
		}
		return fmt.Errorf("放新的失败，已恢复原样：%w", err)
	}
	return nil
}

// cleanupOld 删掉 Windows 上 update 换下来的 .old（启动时；还在跑的删不掉，下次再删）。
func cleanupOld(exe string) {
	olds, _ := filepath.Glob(exe + ".old*")
	for _, p := range olds {
		_ = os.Remove(p)
	}
}

// versionNotice 是 mcp 启动时的提示：版本和平台带的不一样时在 stderr 说一行。取不到、平台没带客户端、开发版时不吭声；不挡启动。
func (a *app) versionNotice(ctx context.Context, c *client.Client) {
	if version == "dev" {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	rel, err := c.ClientLatest(ctx)
	if err != nil || len(rel.Files) == 0 || rel.Version == version {
		return
	}
	fmt.Fprintf(a.stderr, "提示：arrisctl %s 和平台带的 %s 不一样，运行 arrisctl update 换成平台那一版。\n", version, rel.Version)
}
