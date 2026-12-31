package repository

import (
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/DR-lin-eng/sub2api-no2api/internal/shared/usagestats"
	"github.com/tidwall/gjson"
)

const upstreamMetricBodyLimit = 64 << 10

func observeUpstreamHTTPResponse(req *http.Request, resp *http.Response, accountID int64) {
	if accountID <= 0 || req == nil || req.Method != http.MethodPost || resp == nil {
		return
	}
	now := time.Now()
	switch resp.StatusCode {
	case http.StatusBadRequest, http.StatusUnprocessableEntity, http.StatusBadGateway:
		if resp.Body != nil && resp.Body != http.NoBody && resp.ContentLength <= upstreamMetricBodyLimit {
			resp.Body = &upstreamMetricBody{
				ReadCloser: resp.Body, accountID: accountID, status: resp.StatusCode,
				received: now, length: resp.ContentLength,
			}
			return
		}
	}
	usagestats.RecordAccountTransportHTTP(accountID, resp.StatusCode, now)
}

// 只旁观网关正常读取的错误正文，不预读、不排空。不完整或超限正文按原状态码计数。
type upstreamMetricBody struct {
	io.ReadCloser
	accountID int64
	status    int
	received  time.Time
	length    int64
	mu        sync.Mutex
	done      bool
	data      []byte
}

func (b *upstreamMetricBody) Read(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	n, err := b.ReadCloser.Read(p)
	if !b.done {
		if n > upstreamMetricBodyLimit-len(b.data) {
			b.finish(false)
		} else {
			b.data = append(b.data, p[:n]...)
			if err != nil {
				b.finish(err == io.EOF && (b.length < 0 || int64(len(b.data)) == b.length))
			}
		}
	}
	return n, err
}

func (b *upstreamMetricBody) Close() error {
	// 必须先向内层发出 Close，由 cancelOnCloseBody 取消阻塞中的读，再等统计锁。
	err := b.ReadCloser.Close()
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.done {
		b.finish(err == nil && b.length > 0 && int64(len(b.data)) == b.length)
	}
	return err
}

func (b *upstreamMetricBody) finish(complete bool) {
	if !complete || !upstreamMetricInputTooLarge(b.data) {
		usagestats.RecordAccountTransportHTTP(b.accountID, b.status, b.received)
	}
	b.done = true
	b.data = nil
}

// 仅匹配错误字段，不在整段 JSON 或回显的 input 中搜索关键词。
func upstreamMetricInputTooLarge(data []byte) bool {
	if !gjson.ValidBytes(data) {
		return false
	}
	for _, prefix := range []string{"error.", "response.error.", ""} {
		for _, name := range []string{"code", "type"} {
			field := gjson.GetBytes(data, prefix+name)
			if field.Type != gjson.String {
				continue
			}
			switch strings.ToLower(strings.TrimSpace(field.Str)) {
			case "context_length_exceeded", "context_too_large", "request_too_large", "request_body_too_large", "payload_too_large", "prompt_too_long":
				return true
			}
		}
		msg := gjson.GetBytes(data, prefix+"message")
		if msg.Type != gjson.String {
			continue
		}
		message := strings.ToLower(strings.TrimSpace(msg.Str))
		if strings.HasPrefix(message, "prompt is too long") || strings.HasPrefix(message, "request body too large") ||
			strings.HasPrefix(message, "request entity too large") || strings.HasPrefix(message, "payload too large") ||
			strings.HasPrefix(message, "this model's maximum context length is") ||
			strings.HasPrefix(message, "your input exceeds the context window") {
			return true
		}
	}
	return false
}
