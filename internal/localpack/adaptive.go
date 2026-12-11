package localpack

import (
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"arris/internal/client"
)

// 慢线路上传：片大小自适应、被断开后自己接着传。
//
// 平台对"传一片"有最低速率（internal/submissions/limits.go 的 ChunkIdle、ChunkIdleBytes）：每 10 秒要收满 320 KiB（32 KiB/s），
// 没收满就断开（400 upload_interrupted，这一片不收）；片本身不到 320 KiB 时只要求 10 秒内收完这一片——片越小，要求的速率越低
// （128 KiB 要 12.8 KiB/s，64 KiB 要 6.4 KiB/s）。丢包多的线路（境外经公网入口）只有 30～50 KB/s，2 MiB 的一片常被断开。
//
// 片大小（chunkSizer）：
//   - 起步：平台建议的大小（chunk_size，2 MiB），不超过 max_chunk_size；同一个任务接着传时从上次的大小起；
//   - 减半，最小 64 KiB：这一片没传上去（upload_interrupted、网络错误、超时、5xx），或者传上去了、但实测速率不到这一片要求的
//     1.25 倍；
//   - 加倍，最大回到平台建议的大小：在现在的大小上连续传成 4 片，并且最近 4 片的实测速率至少是加倍后那一片要求的 2 倍；
//   - 实测速率是最近 4 片（传成了的）字节数之和 ÷ 耗时之和。
//
// 没传上去以后：等一会儿（1、2、4……秒，最多 30 秒），问平台已经收到多少（GET /api/uploads/{id}），从那里接着传，任务不变成
// 暂停。片已经是最小、同一偏移上又连续 8 次没有进展才停下（*StallError；任务记成 paused，可以续传）。

const (
	defaultChunk      int64 = 2 << 20
	minChunk          int64 = 64 << 10
	rateWindowBytes   int64 = 320 << 10 // submissions.ChunkIdleBytes
	defaultRateWindow       = 10 * time.Second
	growAfter               = 4
	rateSamples             = 4
	shrinkMargin            = 1.25
	growMargin              = 2.0
	maxStuck                = 8
	maxRetryWait            = 30 * time.Second
)

type chunkSample struct {
	bytes int64
	dur   time.Duration
}

// chunkSizer 是一次上传（一个任务的一次运行，各文件共用：同一条线路）的片大小。
type chunkSizer struct {
	size, min, max int64
	window         time.Duration // 平台判最低速率的时间窗
	streak         int           // 在现在的大小上连续传成的片数
	samples        []chunkSample // 最近传成的几片
}

// newChunkSizer：start 是起步的大小（0 = 平台建议的大小）；window 是平台判最低速率的时间窗。
func newChunkSizer(start int64, window time.Duration) *chunkSizer {
	s := &chunkSizer{size: start, window: window}
	s.limit(0, 0)
	return s
}

// limit 按平台给的建议大小（suggested，0 = 2 MiB）和一片的上限（hardMax，0 = 不限）定范围：上限是建议的大小、不超过 hardMax；
// 下限 64 KiB（上限更小时就是上限）。现在的大小夹进范围里（还没定时取上限）。
func (s *chunkSizer) limit(suggested, hardMax int64) {
	top := defaultChunk
	if suggested > 0 {
		top = suggested
	}
	if hardMax > 0 && top > hardMax {
		top = hardMax
	}
	s.max, s.min = top, min(minChunk, top)
	if s.size <= 0 || s.size > s.max {
		s.size = s.max
	}
	s.size = max(s.size, s.min)
}

// need 是平台对 n 字节的一片要求的最低速率（字节/秒）。
func (s *chunkSizer) need(n int64) float64 {
	return float64(min(n, rateWindowBytes)) / s.window.Seconds()
}

// rate 是最近几片的实测速率（字节/秒）：还没传成过时为 0；耗时量不出来（太快）时为 +Inf。
func (s *chunkSizer) rate() float64 {
	var b int64
	var d time.Duration
	for _, x := range s.samples {
		b, d = b+x.bytes, d+x.dur
	}
	switch {
	case b == 0:
		return 0
	case d <= 0:
		return math.Inf(1)
	}
	return float64(b) / d.Seconds()
}

// ok 记下传成的一片（n 字节，用了 d）。
func (s *chunkSizer) ok(n int64, d time.Duration) {
	s.samples = append(s.samples, chunkSample{n, d})
	if len(s.samples) > rateSamples {
		s.samples = s.samples[len(s.samples)-rateSamples:]
	}
	if d > 0 && float64(n)/d.Seconds() < shrinkMargin*s.need(n) {
		s.shrink() // 传上去了，但离被断开不远
		return
	}
	s.streak++
	if s.streak >= growAfter && s.size < s.max {
		if next := min(s.size*2, s.max); s.rate() >= growMargin*s.need(next) {
			s.size, s.streak = next, 0
		}
	}
}

// shrink：下一片减半（不小于下限）。
func (s *chunkSizer) shrink() {
	s.size, s.streak = max(s.size/2, s.min), 0
}

// retryable：这次没传上去，但问一下平台收到多少、接着传就行（不是请求本身不对）：upload_interrupted、没拿到回答（网络错误、
// 超时）、5xx、回答是成功的但没读完。ctx 已经取消的不算（那是要停下）。
func retryable(ctx interface{ Err() error }, err error) bool {
	if ctx.Err() != nil {
		return false
	}
	var ae *client.APIError
	if !errors.As(err, &ae) {
		return false
	}
	return ae.Code == "upload_interrupted" || ae.Status == 0 || ae.Status >= 500 || ae.Status >= 200 && ae.Status < 300
}

// slowSign：这次没传上去像是线路慢（被平台按最低速率断开、超时），而不是连不上、平台出错。
func slowSign(err error) bool {
	var ae *client.APIError
	return errors.As(err, &ae) && (ae.Code == "upload_interrupted" || ae.Status == 0 && ae.Detail == "超时")
}

// retryWait 是第 n 次（同一偏移上连续）没传上去之后等多久再问：1、2、4……秒，最多 30 秒。
func retryWait(n int) time.Duration {
	if n > 5 {
		return maxRetryWait
	}
	return min(time.Second<<max(n-1, 0), maxRetryWait)
}

// StallError：片已经是最小，同一偏移上连续 Tries 次没有进展，停下（任务记成 paused，可以续传）。Last 是最后一次的错误；Slow：
// 这几次里有被平台按最低速率断开或超时的（是线路慢，不是连不上）。
type StallError struct {
	Slow   bool
	Offset int64         // 卡在哪儿（平台已收到的字节数）
	Tries  int           // 片最小时连续没有进展的次数
	Chunk  int64         // 片的大小
	Window time.Duration // 平台判最低速率的时间窗
	Need   float64       // 这么大的一片平台要求的速率（字节/秒）
	Rate   float64       // 最近实测的速率（字节/秒）；0 或 +Inf：没测到
	Last   error
}

func (e *StallError) Error() string {
	at := fmt.Sprintf("在 %s 处连续 %d 次没有进展，已暂停", ByteText(e.Offset), e.Tries)
	if !e.Slow {
		return e.Last.Error() + "；" + at // 连不上、平台出错：不是线路慢
	}
	measured := "实测不到 " + RateText(e.Need)
	if e.Rate > 0 && !math.IsInf(e.Rate, 1) {
		measured = "实测 " + RateText(e.Rate)
	}
	return fmt.Sprintf("线路太慢：平台要求每片 %s内传完，%s 的片要 %s，%s；%s", secondsText(e.Window), ByteText(e.Chunk),
		RateText(e.Need), measured, at)
}

func (e *StallError) Unwrap() error { return e.Last }

// ByteText 是字节数的短写法：512 B、64 KiB、6.4 KiB、1.5 MiB。
func ByteText(n int64) string {
	switch {
	case n < 1<<10:
		return strconv.FormatInt(n, 10) + " B"
	case n < 1<<20:
		return oneDecimal(float64(n)/(1<<10)) + " KiB"
	case n < 1<<30:
		return oneDecimal(float64(n)/(1<<20)) + " MiB"
	}
	return oneDecimal(float64(n)/(1<<30)) + " GiB"
}

// RateText 是速率（字节/秒）的短写法：38.2 KiB/s。
func RateText(bps float64) string {
	return ByteText(int64(math.Round(bps))) + "/s"
}

// ETAText 是剩余时间（秒）的短写法：45 秒、12 分 30 秒、1 小时 5 分。
func ETAText(sec int64) string {
	switch {
	case sec < 60:
		return fmt.Sprintf("%d 秒", sec)
	case sec < 3600:
		return fmt.Sprintf("%d 分 %d 秒", sec/60, sec%60)
	}
	return fmt.Sprintf("%d 小时 %d 分", sec/3600, sec%3600/60)
}

func oneDecimal(v float64) string {
	return strings.TrimSuffix(strconv.FormatFloat(math.Round(v*10)/10, 'f', 1, 64), ".0")
}

func secondsText(d time.Duration) string {
	return strconv.FormatFloat(d.Seconds(), 'f', -1, 64) + " 秒"
}
