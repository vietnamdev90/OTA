package main

import (
	"io"
	"sync"
	"time"
)

var otaBuffers = sync.Pool{New: func() any {
	buffer := make([]byte, 1<<20)
	return &buffer
}}

func copyOTA(to io.Writer, from io.Reader) (int64, error) {
	buffer := otaBuffers.Get().(*[]byte)
	defer otaBuffers.Put(buffer)
	return io.CopyBuffer(struct{ io.Writer }{to}, from, *buffer)
}

type byteProgress struct {
	sync.Mutex
	message     string
	done, total int64
	last        time.Time
}

func newByteProgress(message string, total int64) *byteProgress {
	p := &byteProgress{message: message, total: total}
	p.report()
	return p
}

func (p *byteProgress) report() {
	p.last = time.Now()
	emit("progress", map[string]any{"message": p.message, "done": p.done, "total": p.total})
}

func (p *byteProgress) add(bytes int64) {
	p.Lock()
	defer p.Unlock()
	previous := p.done
	p.done = min(p.total, p.done+bytes)
	if (p.done == p.total && previous != p.total) || time.Since(p.last) >= time.Second {
		p.report()
	}
}

type progressReader struct {
	io.Reader
	progress *byteProgress
}

func (r progressReader) Read(buffer []byte) (int, error) {
	n, err := r.Reader.Read(buffer)
	r.progress.add(int64(n))
	return n, err
}
