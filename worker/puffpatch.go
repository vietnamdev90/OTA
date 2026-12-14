package main

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"

	"google.golang.org/protobuf/encoding/protowire"

	"otaslot/worker/puffcodec"
)

const maxPuffImage = 256 << 20

type bitRange struct{ offset, length uint64 }
type puffLayout struct {
	deflates, puffs []bitRange
	size            uint64
}

func parsePuffLayout(data []byte) (puffLayout, error) {
	var layout puffLayout
	err := scanProto(data, func(n protowire.Number, v uint64, b []byte) error {
		switch n {
		case 1, 2:
			var span bitRange
			err := scanProto(b, func(k protowire.Number, v uint64, _ []byte) error {
				switch k {
				case 1:
					span.offset = v
				case 2:
					span.length = v
				}
				return nil
			})
			if err != nil {
				return err
			}
			if n == 1 {
				layout.deflates = append(layout.deflates, span)
			} else {
				if span.offset%8 != 0 || span.length%8 != 0 {
					return errors.New("Offset luồng puff không thẳng hàng theo byte")
				}
				layout.puffs = append(layout.puffs, bitRange{span.offset / 8, span.length / 8})
			}
		case 3:
			layout.size = v
		}
		return nil
	})
	return layout, err
}

func (layout puffLayout) spans(compressedSize int64) ([]uint64, error) {
	if compressedSize <= 0 || compressedSize > maxPuffImage || layout.size == 0 || layout.size > maxPuffImage ||
		len(layout.deflates) != len(layout.puffs) {
		return nil, errors.New("Kích thước luồng PUFFDIFF vượt vùng đã khai báo")
	}
	spans := make([]uint64, 0, 4*len(layout.deflates))
	var deflateEnd, puffEnd uint64
	for i, span := range layout.deflates {
		puff := layout.puffs[i]
		if span.length == 0 || span.length > maxPuffImage/8 ||
			span.offset < deflateEnd || span.offset > uint64(compressedSize)*8 || span.length > uint64(compressedSize)*8-span.offset ||
			puff.length == 0 || puff.offset < puffEnd || puff.offset > layout.size || puff.length > layout.size-puff.offset {
			return nil, errors.New("Các vùng PUFFDIFF không hợp lệ")
		}
		spans = append(spans, span.offset, span.length, puff.offset, puff.length)
		deflateEnd = span.offset + span.length
		puffEnd = puff.offset + puff.length
	}
	return spans, nil
}

func applyPuffDiff(patch io.ReaderAt, patchSize int64, old io.ReaderAt, oldSize int64, out io.Writer, newSize int64) error {
	var head [8]byte
	if _, err := patch.ReadAt(head[:], 0); err != nil {
		return err
	}
	if string(head[:4]) != "PUF1" {
		return errors.New("Header PUFFDIFF không hợp lệ")
	}
	headerSize := int64(binary.BigEndian.Uint32(head[4:8]))
	if headerSize <= 0 || headerSize > 64<<20 || headerSize > patchSize-int64(len(head)) {
		return errors.New("Manifest PUFFDIFF bị cắt ngắn hoặc vượt giới hạn")
	}
	header := make([]byte, headerSize)
	if _, err := patch.ReadAt(header, int64(len(head))); err != nil {
		return err
	}
	var from, to puffLayout
	err := scanProto(header, func(n protowire.Number, v uint64, b []byte) error {
		var err error
		switch n {
		case 2:
			from, err = parsePuffLayout(b)
		case 3:
			to, err = parsePuffLayout(b)
		case 4:
			if v != 0 {
				return errors.New("Chưa hỗ trợ kiểu ZUCCHINI bên trong PUFFDIFF")
			}
		}
		return err
	})
	if err != nil {
		return err
	}
	srcSpans, err := from.spans(oldSize)
	if err != nil {
		return err
	}
	dstSpans, err := to.spans(newSize)
	if err != nil {
		return err
	}
	compressed := make([]byte, oldSize)
	if _, err := old.ReadAt(compressed, 0); err != nil {
		return err
	}
	puffed := make([]byte, from.size)
	if err := puffcodec.Convert(true, compressed, puffed, srcSpans); err != nil {
		return err
	}
	start := int64(len(head)) + headerSize
	inner := io.NewSectionReader(patch, start, patchSize-start)
	var changed bytes.Buffer
	changed.Grow(int(to.size))
	if err := applyBSDiff(inner, inner.Size(), bytes.NewReader(puffed), int64(len(puffed)), &changed, int64(to.size)); err != nil {
		return err
	}
	result := make([]byte, newSize)
	if err := puffcodec.Convert(false, changed.Bytes(), result, dstSpans); err != nil {
		return err
	}
	_, err = out.Write(result)
	return err
}
