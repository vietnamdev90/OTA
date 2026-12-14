//go:build !cgo

package puffcodec

import "errors"

func Convert(bool, []byte, []byte, []uint64) error {
	return errors.New("Bản build này thiếu bộ giải mã Puffin")
}
