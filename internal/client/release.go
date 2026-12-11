package client

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// ClientFile 是平台带的一个命令行工具文件（GET /api/client/latest）。
type ClientFile struct {
	OS     string `json:"os"`
	Arch   string `json:"arch"`
	Name   string `json:"name"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

// ClientRelease 是平台这一版带的命令行工具：版本和各系统的文件（没带时 Files 为空）。
type ClientRelease struct {
	Version string       `json:"version"`
	Files   []ClientFile `json:"files"`
}

// ClientLatest 读平台这一版带的命令行工具。
func (c *Client) ClientLatest(ctx context.Context) (*ClientRelease, error) {
	var out ClientRelease
	return &out, c.do(ctx, http.MethodGet, "/api/client/latest", nil, nil, &out)
}

// DownloadClient 下载平台带的命令行工具 name，原样写进 w，正好 size 字节（多了、少了都算错）。只从登录的那个平台地址下载，不跟随
// 跳转。超时按"多久没收到数据"算（idle，0 = 60 秒），不按总时长：慢线路上十几 MB 要几分钟。
func (c *Client) DownloadClient(ctx context.Context, name string, w io.Writer, size int64, idle time.Duration) error {
	if idle <= 0 {
		idle = 60 * time.Second
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	watchdog := time.AfterFunc(idle, cancel)
	defer watchdog.Stop()
	u := *c.base
	u.Path = strings.TrimRight(c.base.Path, "/") + "/api/client/download/" + url.PathEscape(name)
	u.RawQuery = ""
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return &APIError{Detail: "请求地址不对"}
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Accept", "application/octet-stream")
	req.Header.Set("User-Agent", c.UserAgent)
	hc := *c.http
	hc.Timeout = 0 // 由上面的 idle 管
	resp, err := hc.Do(req)
	if err != nil {
		return &APIError{Detail: netReason(err)}
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 && resp.StatusCode <= 399 {
		return &APIError{Status: resp.StatusCode, Detail: "平台回了跳转（不跟随；请检查平台地址）"}
	}
	if resp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		return c.errorOf(resp, raw)
	}
	if resp.ContentLength >= 0 && resp.ContentLength != size {
		return fmt.Errorf("平台给的大小（%d 字节）和清单里的（%d 字节）不一样", resp.ContentLength, size)
	}
	n, err := io.Copy(w, &idleReader{r: io.LimitReader(resp.Body, size+1), timer: watchdog, idle: idle})
	if err != nil {
		if ctx.Err() != nil {
			return fmt.Errorf("下载中断：%s 没有收到数据", idle)
		}
		return &APIError{Status: resp.StatusCode, Detail: "下载中断：" + netReason(err)}
	}
	if n != size {
		return fmt.Errorf("下载的大小（%d 字节）和清单里的（%d 字节）不一样", n, size)
	}
	return nil
}

// idleReader 每读到数据就把看门狗推后 idle。
type idleReader struct {
	r     io.Reader
	timer *time.Timer
	idle  time.Duration
}

func (r *idleReader) Read(p []byte) (int, error) {
	n, err := r.r.Read(p)
	if n > 0 {
		r.timer.Reset(r.idle)
	}
	return n, err
}
