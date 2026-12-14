//go:build !cgo

package lz4codec

import "errors"

var unavailable = errors.New("Bản build này thiếu bộ nén LZ4")

type Encoder struct{}

func Decode([]byte, []byte) error                   { return unavailable }
func NewEncoder(int, int) (*Encoder, error)         { return nil, unavailable }
func (*Encoder) Close()                             {}
func (*Encoder) Encode([]byte, []byte) (int, error) { return 0, unavailable }
