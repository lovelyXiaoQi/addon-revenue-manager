package api

import (
	"io"
	"net/http"
	"time"
)

// 传一片、取文件按最低速率判死（评审 L3、L4）：不一次性把读写期限放宽到几分钟、几小时，而是每读进 / 写出一块就把期限续到
// "现在 + idle"。慢慢挤牙膏的请求体、读得极慢的下载，在 idle 里没满一块就断，占着的名额、连接、打开的文件马上放掉；正常的
// 慢线路每 idle 里远不止一块，不受影响。

// deadlineFunc 设读或写的期限（http.ResponseController 的 SetReadDeadline / SetWriteDeadline；测试里换成记录用的）。
type deadlineFunc func(time.Time) error

// minRateReader 包住请求体：开始读之前设一次期限，之后每读满 block 字节续一次。
type minRateReader struct {
	r        io.Reader
	set      deadlineFunc
	now      func() time.Time
	idle     time.Duration
	block    int64
	pending  int64
	started  bool
	deadline time.Time
}

func newMinRateReader(r io.Reader, set deadlineFunc, idle time.Duration, block int64) *minRateReader {
	return &minRateReader{r: r, set: set, now: time.Now, idle: idle, block: max(block, 1)}
}

func (m *minRateReader) extend() {
	m.deadline = m.now().Add(m.idle)
	_ = m.set(m.deadline) // 设不了的（测试里的 ResponseRecorder）照旧
}

func (m *minRateReader) Read(p []byte) (int, error) {
	if !m.started {
		m.started = true
		m.extend()
	}
	n, err := m.r.Read(p)
	m.pending += int64(n)
	if m.pending >= m.block {
		m.pending = 0
		m.extend()
	}
	return n, err
}

// minRateWriter 包住取文件的响应：第一次写之前设一次写期限，之后每写满 block 字节续一次。只露出 Header、Write、
// WriteHeader（http.ServeContent 只用这些；也就不会绕过它走 sendfile）。
type minRateWriter struct {
	w        http.ResponseWriter
	set      deadlineFunc
	now      func() time.Time
	idle     time.Duration
	block    int64
	pending  int64
	started  bool
	deadline time.Time
}

func newMinRateWriter(w http.ResponseWriter, set deadlineFunc, idle time.Duration, block int64) *minRateWriter {
	return &minRateWriter{w: w, set: set, now: time.Now, idle: idle, block: max(block, 1)}
}

func (m *minRateWriter) extend() {
	m.deadline = m.now().Add(m.idle)
	_ = m.set(m.deadline)
}

func (m *minRateWriter) Header() http.Header { return m.w.Header() }

func (m *minRateWriter) WriteHeader(code int) {
	if !m.started {
		m.started = true
		m.extend()
	}
	m.w.WriteHeader(code)
}

func (m *minRateWriter) Write(p []byte) (int, error) {
	if !m.started {
		m.started = true
		m.extend()
	}
	n, err := m.w.Write(p)
	m.pending += int64(n)
	if m.pending >= m.block {
		m.pending = 0
		m.extend()
	}
	return n, err
}
