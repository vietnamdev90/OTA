package main

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"

	"google.golang.org/protobuf/encoding/protowire"

	"otaslot/worker/lz4codec"
)

const maxLZ4PatchImage = 256 << 20

type lz4Cluster struct {
	offset, plain, compressed uint64
	hash, postfix             []byte
}

type lz4Layout struct {
	clusters          []lz4Cluster
	plain, compressed uint64
	leadingZeros      bool
	algorithm, level  int
}

func parseLZ4Layout(data []byte) (lz4Layout, error) {
	var layout lz4Layout
	err := scanProto(data, func(n protowire.Number, v uint64, b []byte) error {
		switch n {
		case 1:
			return scanProto(b, func(n protowire.Number, v uint64, _ []byte) error {
				switch n {
				case 1:
					layout.algorithm = int(v)
				case 2:
					layout.level = int(int32(v))
				}
				return nil
			})
		case 2:
			var cluster lz4Cluster
			err := scanProto(b, func(n protowire.Number, v uint64, b []byte) error {
				switch n {
				case 1:
					cluster.offset = v
				case 2:
					cluster.plain = v
				case 3:
					cluster.compressed = v
				case 4:
					cluster.hash = b
				case 5:
					cluster.postfix = b
				}
				return nil
			})
			if err != nil {
				return err
			}
			if cluster.offset != layout.plain || cluster.compressed == 0 || cluster.compressed > cluster.plain ||
				cluster.plain > maxLZ4PatchImage-layout.plain {
				return errors.New("Vùng nén LZ4 được mô tả sai")
			}
			layout.clusters = append(layout.clusters, cluster)
			layout.plain += cluster.plain
			layout.compressed += cluster.compressed
		case 3:
			layout.leadingZeros = v != 0
		}
		return nil
	})
	return layout, err
}

func applyLZ4Diff(patch io.ReaderAt, patchSize int64, old io.ReaderAt, oldSize int64, out io.Writer, newSize int64) error {
	var head [16]byte
	if _, err := patch.ReadAt(head[:], 0); err != nil {
		return err
	}
	if string(head[:7]) != "LZ4DIFF" || binary.BigEndian.Uint32(head[7:11]) != 1 {
		return errors.New("Header LZ4DIFF v1 không hợp lệ")
	}
	headerSize := int64(binary.BigEndian.Uint32(head[11:15]))
	if headerSize <= 0 || headerSize > 64<<20 || headerSize > patchSize-int64(len(head)) {
		return errors.New("Manifest LZ4DIFF bị cắt ngắn hoặc vượt giới hạn")
	}
	header := make([]byte, headerSize)
	if _, err := patch.ReadAt(header, int64(len(head))); err != nil {
		return err
	}
	var from, to lz4Layout
	var innerType uint64
	err := scanProto(header, func(n protowire.Number, v uint64, b []byte) error {
		var err error
		switch n {
		case 1:
			from, err = parseLZ4Layout(b)
		case 2:
			to, err = parseLZ4Layout(b)
		case 3:
			if v > 1 {
				return errors.New("Kiểu bản vá bên trong LZ4DIFF chưa được hỗ trợ")
			}
			innerType = v
		}
		return err
	})
	if err != nil {
		return err
	}
	if len(from.clusters) == 0 || len(to.clusters) == 0 ||
		oldSize > maxLZ4PatchImage || newSize > maxLZ4PatchImage ||
		from.compressed > uint64(oldSize) || to.compressed > uint64(newSize) {
		return errors.New("Kích thước LZ4DIFF vượt vùng nguồn hoặc đích")
	}
	oldPlainSize := from.plain + uint64(oldSize) - from.compressed
	newPlainSize := to.plain + uint64(newSize) - to.compressed
	if oldPlainSize > maxLZ4PatchImage || newPlainSize > maxLZ4PatchImage {
		return errors.New("Dữ liệu LZ4DIFF vượt giới hạn bộ nhớ cho mỗi thao tác")
	}
	unpacked := make([]byte, oldPlainSize)
	if err := from.decode(old, unpacked); err != nil {
		return err
	}
	start := int64(len(head)) + headerSize
	inner := io.NewSectionReader(patch, start, patchSize-start)
	var patched bytes.Buffer
	patched.Grow(int(newPlainSize))
	apply := applyBSDiff
	if innerType == 1 {
		apply = applyPuffDiff
	}
	if err := apply(inner, inner.Size(), bytes.NewReader(unpacked), int64(oldPlainSize), &patched, int64(newPlainSize)); err != nil {
		return err
	}
	return to.encode(patched.Bytes(), out)
}

func (l lz4Layout) decode(source io.ReaderAt, out []byte) error {
	var offset int64
	var buffer []byte
	for _, cluster := range l.clusters {
		destination := out[cluster.offset : cluster.offset+cluster.plain]
		if cluster.plain == cluster.compressed {
			if _, err := source.ReadAt(destination, offset); err != nil {
				return err
			}
		} else {
			if uint64(cap(buffer)) < cluster.compressed {
				buffer = make([]byte, cluster.compressed)
			}
			compressed := buffer[:cluster.compressed]
			if _, err := source.ReadAt(compressed, offset); err != nil {
				return err
			}
			margin := 0
			if l.leadingZeros {
				for margin < min(4096, len(compressed)) && compressed[margin] == 0 {
					margin++
				}
			}
			if err := lz4codec.Decode(compressed[margin:], destination); err != nil {
				return err
			}
		}
		offset += int64(cluster.compressed)
	}
	if l.plain < uint64(len(out)) {
		_, err := source.ReadAt(out[l.plain:], offset)
		return err
	}
	return nil
}

func (l lz4Layout) encode(plain []byte, out io.Writer) error {
	encoder, err := lz4codec.NewEncoder(l.algorithm, l.level)
	if err != nil {
		return err
	}
	defer encoder.Close()
	var buffer []byte
	for _, cluster := range l.clusters {
		compressed := plain[cluster.offset : cluster.offset+cluster.plain]
		if cluster.compressed < cluster.plain {
			if uint64(cap(buffer)) < cluster.compressed {
				buffer = make([]byte, cluster.compressed)
			}
			compressed = buffer[:cluster.compressed]
			n, err := encoder.Encode(plain[cluster.offset:l.plain], compressed)
			if err != nil {
				return err
			}
			if l.leadingZeros {
				copy(compressed[len(compressed)-n:], compressed[:n])
				clear(compressed[:len(compressed)-n])
			} else {
				clear(compressed[n:])
			}
		}
		if len(cluster.postfix) != 0 {
			if len(cluster.hash) != 0 {
				if err := verifyDigest(bytes.NewReader(compressed), cluster.hash); err != nil {
					return fmt.Errorf("Block EROFS tái nén khác dữ liệu mà OTA yêu cầu: %w", err)
				}
			}
			patch := bytes.NewReader(cluster.postfix)
			if err := applyBSDiff(patch, patch.Size(), bytes.NewReader(compressed), int64(len(compressed)), out, int64(cluster.compressed)); err != nil {
				return err
			}
		} else if _, err := out.Write(compressed); err != nil {
			return err
		}
	}
	_, err = out.Write(plain[l.plain:])
	return err
}
