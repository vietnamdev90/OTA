//go:build cgo

package puffcodec

/*
#cgo CXXFLAGS: -std=c++17 -I${SRCDIR}/upstream -I${SRCDIR}/upstream/puffin/src/include -include cstring -include unistd.h
#cgo LDFLAGS: -lstdc++
#include "codec.h"
*/
import "C"

import (
	"errors"
	"unsafe"
)

func Convert(puff bool, input, output []byte, spans []uint64) error {
	mode := C.int(0)
	if puff {
		mode = 1
	}
	ok := C.ota_puff_convert(mode, (*C.uint8_t)(unsafe.Pointer(unsafe.SliceData(input))), C.size_t(len(input)),
		(*C.uint8_t)(unsafe.Pointer(unsafe.SliceData(output))), C.size_t(len(output)),
		(*C.uint64_t)(unsafe.Pointer(unsafe.SliceData(spans))), C.size_t(len(spans)/4))
	if ok == 0 {
		return errors.New("Không dựng được luồng PUFFDIFF theo manifest")
	}
	return nil
}
