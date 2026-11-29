package agent

import (
	"sync"
)

type shellOutputBuffer struct {
	mu        sync.Mutex
	limit     int
	buf       []byte
	head      []byte
	tail      []byte
	total     int64
	truncated bool
}

func (b *shellOutputBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	b.total += int64(len(p))
	if !b.truncated {
		if b.total <= int64(b.limit) {
			b.buf = append(b.buf, p...)
			return len(p), nil
		}
		b.truncated = true
		headLimit := b.limit / 2
		tailLimit := b.limit - headLimit
		if headLimit > len(b.buf) {
			headLimit = len(b.buf)
		}
		b.head = append(b.head, b.buf[:headLimit]...)
		combined := make([]byte, 0, len(b.buf)+len(p))
		combined = append(combined, b.buf...)
		combined = append(combined, p...)
		b.tail = appendTail(b.tail, combined, tailLimit)
		b.buf = nil
		return len(p), nil
	}

	headLimit := b.limit / 2
	tailLimit := b.limit - headLimit
	b.tail = appendTail(b.tail, p, tailLimit)
	return len(p), nil
}

func appendTail(tail, p []byte, limit int) []byte {
	if limit <= 0 {
		return nil
	}
	if len(p) >= limit {
		return append(tail[:0], p[len(p)-limit:]...)
	}
	if len(tail)+len(p) > limit {
		copy(tail, tail[len(tail)+len(p)-limit:])
		tail = tail[:limit-len(p)]
	}
	return append(tail, p...)
}

func (b *shellOutputBuffer) result() (string, bool, int64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.truncated {
		return string(b.buf), false, b.total
	}
	out := make([]byte, 0, len(b.head)+len(b.tail))
	out = append(out, b.head...)
	out = append(out, b.tail...)
	return string(out), true, b.total
}
