package logger

import (
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/gin-gonic/gin"
)

// SSEDebugEnabled is read from the existing in-memory option snapshot. Never
// enable global DEBUG, echo frames to stdout or store payloads in audit logs.
const (
	sseFileLimit  = 64 << 20
	sseQueueBytes = 16 << 20
	sseLineLimit  = 2 << 20
)

type sseRecord struct {
	Time      int64  `json:"time_ms"`
	Request   string `json:"request_id"`
	Upstream  string `json:"upstream_request_id,omitempty"`
	Channel   int    `json:"channel_id"`
	Direction string `json:"direction"`
	Line      string `json:"line"`
	Truncated bool   `json:"truncated,omitempty"`
}

type sseLog struct {
	mu      sync.Mutex
	closed  bool
	dir     string
	queue   chan sseRecord
	done    chan struct{}
	bytes   atomic.Int64
	dropped atomic.Int64
}

var sseFiles = &sseLog{}

// A capture belongs to one serialized reader or writer. Do not retain the
// pooled Gin context or any request body, URL or headers.
type SSECapture struct {
	log       *sseLog
	record    sseRecord
	pending   strings.Builder
	truncated bool
}

func NewSSECapture(c *gin.Context, direction string) *SSECapture {
	common.OptionMapRWMutex.RLock()
	enabled := common.OptionMap["SSEDebugEnabled"] == "true"
	common.OptionMapRWMutex.RUnlock()
	if !enabled || c == nil || *common.LogDir == "" {
		return nil
	}
	r := sseRecord{
		Direction: direction,
		Request:   c.GetString(common.RequestIdKey),
		Channel:   common.GetContextKeyInt(c, constant.ContextKeyChannelId),
	}
	if direction == "upstream" {
		r.Upstream = c.GetString(common.UpstreamRequestIdKey)
	}
	return &SSECapture{log: sseFiles, record: r}
}

type sseBody struct {
	io.ReadCloser
	capture *SSECapture
}

// CaptureUpstreamSSE observes only the response reader. Close can run
// concurrently with Read and must keep its original cancellation behavior.
func CaptureUpstreamSSE(c *gin.Context, resp *http.Response) {
	if resp == nil || resp.Body == nil {
		return
	}
	if _, ok := resp.Body.(*sseBody); ok {
		return
	}
	if capture := NewSSECapture(c, "upstream"); capture != nil {
		resp.Body = &sseBody{ReadCloser: resp.Body, capture: capture}
	}
}

func (b *sseBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	b.capture.Observe(string(p[:n]))
	if err != nil && b.capture.pending.Len() > 0 {
		b.capture.Observe("\n")
	}
	return n, err
}

// Reassemble lines across partial reads/writes, including comments and DONE.
// A non-SSE error response can share the same writer. Never record its body.
func (s *SSECapture) Observe(chunk string) {
	if s == nil {
		return
	}
	for chunk != "" {
		line, rest, complete := strings.Cut(chunk, "\n")
		chunk = rest
		n := min(len(line), sseLineLimit-s.pending.Len())
		s.pending.WriteString(line[:n])
		s.truncated = s.truncated || n < len(line)
		if !complete {
			return
		}
		r := s.record
		r.Line = strings.TrimSuffix(s.pending.String(), "\r")
		r.Truncated = s.truncated
		s.pending.Reset()
		s.truncated = false
		if r.Line == "" {
			continue
		}
		field, _, ok := strings.Cut(r.Line, ":")
		if r.Line != "[DONE]" {
			if !ok {
				continue
			}
			switch field {
			case "", "data", "event", "id", "retry":
			default:
				continue
			}
		}
		r.Time = time.Now().UnixMilli()
		s.log.offer(r)
	}
}

// Disk pressure must not hold up a model stream. Limit queued bytes as well
// as item count and report losses without printing any part of the payload.
func (l *sseLog) offer(r sseRecord) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return
	}
	if l.queue == nil {
		l.dir = *common.LogDir
		l.queue = make(chan sseRecord, 4096)
		l.done = make(chan struct{})
		go l.run()
	}
	size := int64(len(r.Line))
	if l.bytes.Add(size) <= sseQueueBytes {
		select {
		case l.queue <- r:
			return
		default:
		}
	}
	l.bytes.Add(-size)
	l.dropped.Add(1)
}

func (l *sseLog) run() {
	defer close(l.done)
	var f *os.File
	var written int64
	var retry time.Time
	warn := time.NewTicker(time.Minute)
	defer warn.Stop()
	report := func() {
		if n := l.dropped.Swap(0); n > 0 {
			LogWarn(nil, "SSE debug dropped %d lines due to queue or file pressure", n)
		}
	}
	defer report()
	for {
		select {
		case <-warn.C:
			report()
		case r, ok := <-l.queue:
			if !ok {
				if f != nil {
					_ = f.Close()
				}
				return
			}
			l.bytes.Add(-int64(len(r.Line)))
			if !retry.IsZero() && time.Now().Before(retry) {
				l.dropped.Add(1)
				continue
			}
			line, err := common.Marshal(r)
			if err != nil {
				l.dropped.Add(1)
				continue
			}
			line = append(line, '\n')
			if f != nil && written+int64(len(line)) > sseFileLimit {
				_ = f.Close()
				f = nil
			}
			if f == nil {
				f, err = os.CreateTemp(l.dir, "sse-"+time.Now().Format("20060102150405")+"-*.log")
				written = 0
			}
			if err == nil {
				_, err = f.Write(line)
			}
			if err != nil {
				if f != nil {
					_ = f.Close()
					f = nil
				}
				retry = time.Now().Add(5 * time.Second)
				l.dropped.Add(1)
				continue
			}
			written += int64(len(line))
		}
	}
}

func (l *sseLog) close() {
	l.mu.Lock()
	if !l.closed && l.queue != nil {
		close(l.queue)
	}
	l.closed = true
	done := l.done
	l.mu.Unlock()
	if done != nil {
		<-done
	}
}

func CloseSSELog() { sseFiles.close() }
