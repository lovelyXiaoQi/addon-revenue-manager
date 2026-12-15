package promotions

import (
	"context"
	"net/http"
	"strconv"
	"time"

	"arris/internal/apperr"
)

const (
	// ImageSlots 是全站同时解码、缩放、编码宣传图的上限。一份最多占 maxDecodeBytes 加几 MiB 的工作图和编码缓冲，
	// 两份同时做，再多的请求排队：峰值内存不随同时保存的人数增长。
	ImageSlots = 2
	// ImageQueueWait 是网页上的请求排不上时最多等多久；再排不上回 503 busy。一份最大的原图从解码到编码完不到一秒，
	// 两个位子五秒内能消化掉十份左右。
	ImageQueueWait = 5 * time.Second
	// busyRetry 是 503 busy 建议的重试间隔（同登录排队算密码哈希时的「服务器正忙」）。
	busyRetry = 2
)

// ImageGate 限制同时处理的宣传图数量。Store 不指定时用进程内共享的一个（defaultGate）。
type ImageGate struct {
	slots chan struct{}
	wait  time.Duration
}

func NewImageGate(slots int, wait time.Duration) *ImageGate {
	return &ImageGate{slots: make(chan struct{}, max(slots, 1)), wait: wait}
}

var defaultGate = NewImageGate(ImageSlots, ImageQueueWait)

// enter 给网页上的请求用：最多等 wait，排不上回 503 busy（带 Retry-After）。拿到了要调用返回的 release。
func (g *ImageGate) enter(ctx context.Context) (func(), error) {
	select {
	case g.slots <- struct{}{}:
		return g.release, nil
	default:
	}
	t := time.NewTimer(g.wait)
	defer t.Stop()
	select {
	case g.slots <- struct{}{}:
		return g.release, nil
	case <-t.C:
		return nil, errImageBusy()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// Acquire 一直排到有位子或 ctx 结束（后台发送用它；测试用它占住位子）。拿到了要调用返回的 release。
func (g *ImageGate) Acquire(ctx context.Context) (func(), error) {
	select {
	case g.slots <- struct{}{}:
		return g.release, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (g *ImageGate) release() { <-g.slots }

// busyError 是 503 busy：错误链里有 *apperr.Error，接口层据 RetryAfterSeconds 加 Retry-After 头和 retry_after。
type busyError struct{ app *apperr.Error }

func errImageBusy() error {
	return &busyError{apperr.New(http.StatusServiceUnavailable, "busy", "服务器正忙，请稍后再试")}
}

func (e *busyError) Error() string            { return e.app.Message }
func (e *busyError) Unwrap() error            { return e.app }
func (e *busyError) RetryAfterSeconds() int64 { return busyRetry }

// GetHeaders 让 Huma 在响应上加 Retry-After（huma.HeadersError，同 iam.RetryError）。
func (e *busyError) GetHeaders() http.Header {
	return http.Header{"Retry-After": []string{strconv.Itoa(busyRetry)}}
}

func (s *Store) gate() *ImageGate {
	if s.Images != nil {
		return s.Images
	}
	return defaultGate
}
