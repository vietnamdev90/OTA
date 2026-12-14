package main

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"golang.org/x/sys/unix"
)

const maxImageSize = 1 << 40

type imageRange struct {
	start int64
	disk  int64
	size  int64
}

type imageRanges struct {
	spans []imageRange
	size  int64
}

func extentRanges(extents []imageExtent, block, imageSize uint64, source bool) (imageRanges, error) {
	var ranges imageRanges
	if len(extents) == 0 {
		return ranges, errors.New("Thiếu extent trong manifest")
	}
	blocks := (imageSize + block - 1) / block
	for _, extent := range extents {
		if extent.count == 0 || extent.count > maxImageSize/block {
			return ranges, errors.New("Độ dài extent không hợp lệ")
		}
		disk := int64(-1)
		size := extent.count * block
		if !source || extent.start != ^uint64(0) {
			if extent.start >= blocks || extent.count > blocks-extent.start {
				return ranges, errors.New("Extent nằm ngoài ảnh phân vùng")
			}
			offset := extent.start * block
			disk = int64(offset)
			size = min(size, imageSize-offset)
		}
		if int64(size) > maxImageSize-ranges.size {
			return ranges, errors.New("Tổng độ dài extent vượt giới hạn")
		}
		ranges.spans = append(ranges.spans, imageRange{start: ranges.size, disk: disk, size: int64(size)})
		ranges.size += int64(size)
	}
	return ranges, nil
}

type extentReader struct {
	from io.ReaderAt
	imageRanges
}

func (r extentReader) ReadAt(data []byte, offset int64) (int, error) {
	if offset < 0 {
		return 0, errors.New("Offset nguồn âm")
	}
	first := sort.Search(len(r.spans), func(i int) bool { return r.spans[i].start+r.spans[i].size > offset })
	total := 0
	for _, span := range r.spans[first:] {
		if len(data) == 0 {
			break
		}
		local := offset - span.start
		chunk := data[:min(int64(len(data)), span.size-local)]
		if span.disk < 0 {
			clear(chunk)
		} else if n, err := r.from.ReadAt(chunk, span.disk+local); n != len(chunk) || (err != nil && err != io.EOF) {
			return total + n, errors.Join(io.ErrUnexpectedEOF, err)
		}
		total += len(chunk)
		offset += int64(len(chunk))
		data = data[len(chunk):]
	}
	if len(data) != 0 {
		return total, io.EOF
	}
	return total, nil
}

type extentWriter struct {
	to io.WriterAt
	imageRanges
	index    int
	position int64
	report   *byteProgress
}

func (w *extentWriter) Write(data []byte) (int, error) {
	written := 0
	for len(data) != 0 && w.index < len(w.spans) {
		span := w.spans[w.index]
		local := w.position - span.start
		chunk := data[:min(int64(len(data)), span.size-local)]
		n, err := w.to.WriteAt(chunk, span.disk+local)
		written += n
		w.position += int64(n)
		if err != nil {
			return written, err
		}
		if n != len(chunk) {
			return written, io.ErrShortWrite
		}
		data = data[n:]
		if local+int64(n) == span.size {
			w.index++
		}
	}
	if len(data) != 0 {
		return written, io.ErrShortWrite
	}
	w.report.add(int64(written))
	return written, nil
}

func (op operation) needsBase() bool {
	switch op.kind {
	case opMove, opBSDiff, opSourceCopy, opSourceBSDiff, opPuffDiff, opBrotliBSDiff, opZucchini, opLZ4BSDiff, opLZ4PuffDiff:
		return true
	}
	return false
}

type imageBase struct {
	io.ReaderAt
	io.Closer
	size int64
}

type baseOpener func(imageDescription) (imageBase, error)

func openActiveBase(img imageDescription) (imageBase, error) {
	slot, err := currentSlot()
	if err != nil {
		return imageBase{}, err
	}
	name := img.name + "_" + slot
	path, err := byName(name)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return imageBase{}, err
	}
	if path != "" && !strings.HasPrefix(filepath.Base(path), "dm-") {
		device, _, err := physical(path, name)
		if err != nil {
			return imageBase{}, err
		}
		return openBaseBlock(path, device)
	}

	mapped := path
	if mapped == "" {
		mapped, err = filepath.EvalSymlinks(filepath.Join("/dev/block/mapper", name))
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return imageBase{}, err
	}
	if err == nil && strings.HasPrefix(mapped, "/dev/block/dm-") {
		file, err := os.OpenFile(mapped, os.O_RDONLY|unix.O_NOFOLLOW, 0)
		if err != nil {
			return imageBase{}, err
		}
		id, size, err := blockInfo(file)
		if err == nil {
			var dmName []byte
			dmName, err = os.ReadFile("/sys/dev/block/" + deviceID(id) + "/dm/name")
			if err == nil && strings.TrimSpace(string(dmName)) != name {
				err = errors.New("Tên block device không khớp phân vùng nguồn")
			}
		}
		if err == nil && uint64(size) >= img.oldSize {
			return imageBase{file, file, size}, nil
		}
		file.Close()
		if err != nil {
			return imageBase{}, err
		}
	}

	super, err := byName("super")
	if err != nil {
		return imageBase{}, fmt.Errorf("Không đọc được phân vùng nguồn %s: %w", name, err)
	}
	id, _, err := physical(super, "super")
	if err != nil {
		return imageBase{}, err
	}
	device, err := openBaseBlock(super, id)
	if err != nil {
		return imageBase{}, err
	}
	table, err := metadata(device, slot, device.size)
	if err != nil {
		device.Close()
		return imageBase{}, err
	}
	part, ok := table.Partitions[name]
	if !ok || len(part.Extents) == 0 || part.Flags&8 != 0 {
		device.Close()
		return imageBase{}, fmt.Errorf("Không có vùng dữ liệu nguồn cho %s", name)
	}
	extents := make([]imageExtent, 0, len(part.Extents))
	for _, ext := range part.Extents {
		extents = append(extents, imageExtent{start: ext.Start, count: ext.Count})
	}
	ranges, err := extentRanges(extents, sectorSize, uint64(device.size), false)
	if err != nil {
		device.Close()
		return imageBase{}, err
	}
	return imageBase{extentReader{device, ranges}, device, ranges.size}, nil
}

func openBaseBlock(path string, expectedID uint64) (imageBase, error) {
	file, err := os.OpenFile(path, os.O_RDONLY|unix.O_NOFOLLOW, 0)
	if err != nil {
		return imageBase{}, err
	}
	id, size, err := blockInfo(file)
	if err != nil || id != expectedID {
		file.Close()
		return imageBase{}, errors.Join(errors.New("Block device nguồn đã thay đổi"), err)
	}
	return imageBase{file, file, size}, nil
}

func verifyBase(img imageDescription, base imageBase, title string) error {
	if base.size < int64(img.oldSize) {
		return errors.New("Phân vùng nguồn nhỏ hơn kích thước yêu cầu của OTA")
	}
	if len(img.oldHash) == 0 {
		return nil
	}
	length := int64(img.oldSize)
	meter := newByteProgress("Kiểm tra dữ liệu gốc · "+title, length)
	if err := verifyDigest(progressReader{io.NewSectionReader(base, 0, length), meter}, img.oldHash); err != nil {
		return fmt.Errorf("Phân vùng nguồn trên slot đang chạy khác bản ROM gốc mà OTA yêu cầu: %w", err)
	}
	return nil
}

func verifyDigest(from io.Reader, want []byte) error {
	hash := sha256.New()
	if _, err := copyOTA(hash, from); err != nil {
		return err
	}
	if !bytes.Equal(hash.Sum(nil), want) {
		return errors.New("SHA-256 không khớp")
	}
	return nil
}
