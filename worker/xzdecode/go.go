//go:build !fastxz

package xzdecode

import (
	"io"

	"github.com/ulikunitz/xz"
)

func Open(input io.Reader) (io.ReadCloser, error) {
	reader, err := (xz.ReaderConfig{DictCap: 64 << 20, SingleStream: true}).NewReader(input)
	if err != nil {
		return nil, err
	}
	return io.NopCloser(reader), nil
}
