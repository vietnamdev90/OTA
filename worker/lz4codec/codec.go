//go:build cgo

package lz4codec

/*
#include "lz4.h"
#include "lz4hc.h"
*/
import "C"

import (
	"errors"
	"unsafe"
)

func Decode(source, out []byte) error {
	n := C.LZ4_decompress_safe_partial(
		ptr(source), ptr(out), C.int(len(source)), C.int(len(out)), C.int(len(out)))
	if int(n) != len(out) {
		return errors.New("Dữ liệu LZ4 không khớp kích thước block")
	}
	return nil
}

type Encoder struct {
	hc        *C.LZ4_streamHC_t
	algorithm int
	level     int
}

func NewEncoder(algorithm, level int) (*Encoder, error) {
	encoder := &Encoder{algorithm: algorithm, level: level}
	switch algorithm {
	case 0, 1:
	case 2:
		encoder.hc = C.LZ4_createStreamHC()
		if encoder.hc == nil {
			return nil, errors.New("Không khởi tạo được bộ nén LZ4HC")
		}
	default:
		return nil, errors.New("Kiểu nén EROFS chưa được hỗ trợ")
	}
	return encoder, nil
}

func (e *Encoder) Close() {
	if e.hc != nil {
		C.LZ4_freeStreamHC(e.hc)
	}
}

func (e *Encoder) Encode(source, out []byte) (int, error) {
	size := C.int(len(source))
	var n C.int
	switch e.algorithm {
	case 1:
		n = C.LZ4_compress_destSize(ptr(source), ptr(out), &size, C.int(len(out)))
	case 2:
		n = C.LZ4_compress_HC_destSize(unsafe.Pointer(e.hc), ptr(source), ptr(out), &size, C.int(len(out)), C.int(e.level))
	}
	if n <= 0 || int(n) > len(out) {
		return 0, errors.New("Không tái tạo được block nén LZ4")
	}
	return int(n), nil
}

func ptr(data []byte) *C.char { return (*C.char)(unsafe.Pointer(unsafe.SliceData(data))) }
