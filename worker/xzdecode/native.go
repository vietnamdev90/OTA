//go:build fastxz && cgo

package xzdecode

/*
#include <lzma.h>
#include <stdlib.h>

static lzma_stream *open_decoder(void) {
	lzma_stream *stream = malloc(sizeof(*stream));
	if (!stream) return NULL;
	lzma_stream init = LZMA_STREAM_INIT;
	*stream = init;
	if (lzma_stream_decoder(stream, 80U << 20, 0) != LZMA_OK) {
		free(stream);
		return NULL;
	}
	return stream;
}

static lzma_ret decode(lzma_stream *stream, const uint8_t *src, size_t *available,
		uint8_t *dst, size_t *capacity, int finish) {
	stream->next_in = src;
	stream->avail_in = *available;
	stream->next_out = dst;
	stream->avail_out = *capacity;
	lzma_ret result = lzma_code(stream, finish ? LZMA_FINISH : LZMA_RUN);
	*available -= stream->avail_in;
	*capacity -= stream->avail_out;
	stream->next_in = NULL;
	stream->next_out = NULL;
	return result;
}
*/
import "C"

import (
	"errors"
	"fmt"
	"io"
	"unsafe"
)

type decoder struct {
	source    io.Reader
	state     *C.lzma_stream
	buffer    []byte
	input     []byte
	sourceEnd error
	streamEnd error
}

func Open(source io.Reader) (io.ReadCloser, error) {
	state := C.open_decoder()
	if state == nil {
		return nil, errors.New("Không khởi tạo được bộ giải nén XZ")
	}
	return &decoder{source: source, state: state, buffer: make([]byte, 128<<10)}, nil
}

func (d *decoder) Read(out []byte) (int, error) {
	if len(out) == 0 {
		return 0, nil
	}
	if d.streamEnd != nil {
		return 0, d.streamEnd
	}
	for {
		if len(d.input) == 0 && d.sourceEnd == nil {
			n, err := d.source.Read(d.buffer)
			d.sourceEnd = err
			d.input = d.buffer[:n]
		}
		if len(d.input) == 0 && d.sourceEnd != nil && d.sourceEnd != io.EOF {
			return 0, d.sourceEnd
		}
		available, capacity := C.size_t(len(d.input)), C.size_t(len(out))
		finish := C.int(0)
		if d.sourceEnd == io.EOF {
			finish = 1
		}
		code := C.decode(d.state, ptr(d.input), &available, ptr(out), &capacity, finish)
		d.input = d.input[int(available):]
		n := int(capacity)
		switch code {
		case C.LZMA_STREAM_END:
			d.streamEnd = d.checkEnd()
			return n, d.streamEnd
		case C.LZMA_OK:
			if n > 0 {
				return n, nil
			}
		default:
			return n, fmt.Errorf("Dữ liệu XZ bị hỏng hoặc vượt giới hạn bộ nhớ (liblzma %d)", code)
		}
	}
}

func (d *decoder) checkEnd() error {
	if len(d.input) != 0 {
		return errors.New("Dữ liệu thừa sau luồng XZ")
	}
	if d.sourceEnd != nil {
		return d.sourceEnd
	}
	var probe [1]byte
	if n, err := io.ReadFull(d.source, probe[:]); n != 0 {
		return errors.New("Dữ liệu thừa sau luồng XZ")
	} else {
		return err
	}
}

func (d *decoder) Close() error {
	C.lzma_end(d.state)
	C.free(unsafe.Pointer(d.state))
	return nil
}

func ptr(data []byte) *C.uint8_t {
	if len(data) == 0 {
		return nil
	}
	return (*C.uint8_t)(unsafe.Pointer(unsafe.SliceData(data)))
}
