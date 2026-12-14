package main

import (
	"compress/bzip2"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"

	"github.com/andybalholm/brotli"
)

func signedOffset(value []byte) int64 {
	number := binary.LittleEndian.Uint64(value)
	offset := int64(number & math.MaxInt64)
	if number>>63 != 0 {
		return -offset
	}
	return offset
}

func patchStream(codec byte, stream io.Reader) (io.Reader, error) {
	switch codec {
	case 1:
		return bzip2.NewReader(stream), nil
	case 2:
		return brotli.NewReader(stream), nil
	default:
		return nil, fmt.Errorf("Kiểu nén BSDIFF %d chưa được hỗ trợ", codec)
	}
}

func applyBSDiff(patch io.ReaderAt, patchSize int64, old io.ReaderAt, oldSize int64, out io.Writer, expectedSize int64) error {
	var header [32]byte
	if _, err := patch.ReadAt(header[:], 0); err != nil {
		return err
	}
	types := []byte{1, 1, 1}
	switch {
	case string(header[:8]) == "BSDIFF40":
	case string(header[:5]) == "BSDF2":
		copy(types, header[5:8])
	default:
		return errors.New("Header BSDIFF40/BSDF2 không hợp lệ")
	}
	controlSize, diffSize, newSize := signedOffset(header[8:16]), signedOffset(header[16:24]), signedOffset(header[24:32])
	if controlSize < 0 || diffSize < 0 || newSize != expectedSize || patchSize < 32 ||
		controlSize > patchSize-32 || diffSize > patchSize-32-controlSize {
		return errors.New("Kích thước BSDIFF không khớp thao tác")
	}
	offset := int64(32)
	streams := make([]io.Reader, 3)
	for i, size := range []int64{controlSize, diffSize, patchSize - 32 - controlSize - diffSize} {
		stream, err := patchStream(types[i], io.NewSectionReader(patch, offset, size))
		if err != nil {
			return err
		}
		streams[i] = stream
		offset += size
	}
	control, diff, extra := streams[0], streams[1], streams[2]
	var entry [24]byte
	buffer, original := make([]byte, 128<<10), make([]byte, 128<<10)
	var oldPos, written int64
	for written < newSize {
		if _, err := io.ReadFull(control, entry[:]); err != nil {
			return err
		}
		add, insert, seek := signedOffset(entry[:8]), signedOffset(entry[8:16]), signedOffset(entry[16:])
		if add < 0 || insert < 0 || add > newSize-written || insert > newSize-written-add ||
			oldPos > math.MaxInt64-add {
			return errors.New("Vùng ghi BSDIFF vượt ảnh đích")
		}
		for remaining := add; remaining != 0; {
			chunk := buffer[:min(int64(len(buffer)), remaining)]
			if _, err := io.ReadFull(diff, chunk); err != nil {
				return err
			}
			start, end := max(0, oldPos), min(oldSize, oldPos+int64(len(chunk)))
			if start < end {
				originalBytes := original[:end-start]
				if _, err := old.ReadAt(originalBytes, start); err != nil {
					return err
				}
				for i, value := range originalBytes {
					chunk[start-oldPos+int64(i)] += value
				}
			}
			if _, err := out.Write(chunk); err != nil {
				return err
			}
			oldPos += int64(len(chunk))
			remaining -= int64(len(chunk))
		}
		if _, err := io.CopyN(out, extra, insert); err != nil {
			return err
		}
		written += add + insert
		if (seek > 0 && oldPos > math.MaxInt64-seek) || (seek < 0 && oldPos < math.MinInt64-seek) {
			return errors.New("Offset nguồn BSDIFF bị tràn")
		}
		oldPos += seek
	}
	return nil
}
