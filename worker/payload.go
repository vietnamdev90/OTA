package main

import (
	"bytes"
	"compress/bzip2"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"hash"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"

	"otaslot/worker/xzdecode"

	"google.golang.org/protobuf/encoding/protowire"
)

var validName = regexp.MustCompile(`^[a-zA-Z0-9_]{1,36}$`)

const (
	opReplace uint64 = iota
	opReplaceBZ
	opMove
	opBSDiff
	opSourceCopy
	opSourceBSDiff
	opZero
	opDiscard
	opReplaceXZ
	opPuffDiff
	opBrotliBSDiff
	opZucchini
	opLZ4BSDiff
	opLZ4PuffDiff
)

var operationNames = [...]string{"REPLACE", "REPLACE_BZ", "MOVE", "BSDIFF", "SOURCE_COPY", "SOURCE_BSDIFF", "ZERO", "DISCARD", "REPLACE_XZ", "PUFFDIFF", "BROTLI_BSDIFF", "ZUCCHINI", "LZ4DIFF_BSDIFF", "LZ4DIFF_PUFFDIFF"}

type imageExtent struct{ start, count uint64 }
type operation struct {
	kind, offset, length uint64
	extents, source      []imageExtent
	sourceSize, destSize uint64
	hash, sourceHash     []byte
}
type imageDescription struct {
	name          string
	size, oldSize uint64
	hash, oldHash []byte
	operations    []operation
	verity        verityInfo
}
type payloadDescription struct {
	block     uint64
	dataStart int64
	dataEnd   int64
	images    []imageDescription
}

func scanProto(data []byte, visit func(protowire.Number, uint64, []byte) error) error {
	for len(data) > 0 {
		number, wire, tagLength := protowire.ConsumeTag(data)
		if tagLength < 0 {
			return protowire.ParseError(tagLength)
		}
		data = data[tagLength:]
		var size int
		var v uint64
		var b []byte
		switch wire {
		case protowire.VarintType:
			v, size = protowire.ConsumeVarint(data)
		case protowire.BytesType:
			b, size = protowire.ConsumeBytes(data)
		default:
			size = protowire.ConsumeFieldValue(number, wire, data)
		}
		if size < 0 {
			return protowire.ParseError(size)
		}
		if err := visit(number, v, b); err != nil {
			return err
		}
		data = data[size:]
	}
	return nil
}

func parseOp(data []byte) (operation, error) {
	op := operation{kind: ^uint64(0)}
	err := scanProto(data, func(n protowire.Number, v uint64, b []byte) error {
		switch n {
		case 1:
			op.kind = v
		case 2:
			op.offset = v
		case 3:
			op.length = v
		case 4, 6:
			extent, err := parseExtent(b)
			if err != nil {
				return err
			}
			if n == 4 {
				op.source = append(op.source, extent)
			} else {
				op.extents = append(op.extents, extent)
			}
		case 5:
			op.sourceSize = v
		case 7:
			op.destSize = v
		case 8:
			op.hash = b
		case 9:
			op.sourceHash = b
		}
		return nil
	})
	return op, err
}

func parseExtent(data []byte) (imageExtent, error) {
	var extent imageExtent
	err := scanProto(data, func(n protowire.Number, v uint64, _ []byte) error {
		switch n {
		case 1:
			extent.start = v
		case 2:
			extent.count = v
		}
		return nil
	})
	return extent, err
}

func parseImage(data []byte) (imageDescription, error) {
	img := imageDescription{verity: verityInfo{roots: 2}}
	err := scanProto(data, func(n protowire.Number, v uint64, b []byte) error {
		switch n {
		case 1:
			img.name = string(b)
		case 6, 7:
			size, hash := &img.oldSize, &img.oldHash
			if n == 7 {
				size, hash = &img.size, &img.hash
			}
			return scanProto(b, func(field protowire.Number, v uint64, b []byte) error {
				switch field {
				case 1:
					*size = v
				case 2:
					*hash = b
				}
				return nil
			})
		case 8:
			op, err := parseOp(b)
			if err != nil {
				return err
			}
			img.operations = append(img.operations, op)
		case 10, 11, 14, 15:
			extent, err := parseExtent(b)
			if err != nil {
				return err
			}
			switch n {
			case 10:
				img.verity.hashData = extent
			case 11:
				img.verity.hashTree = extent
			case 14:
				img.verity.fecData = extent
			case 15:
				img.verity.fec = extent
			}
		case 12:
			img.verity.algorithm = string(b)
		case 13:
			img.verity.salt = b
		case 16:
			img.verity.roots = v
		}
		return nil
	})
	return img, err
}

func readPayload(data io.ReaderAt, size int64) (payloadDescription, error) {
	file := io.NewSectionReader(data, 0, size)
	p := payloadDescription{block: 4096}
	var header [24]byte
	if _, err := io.ReadFull(file, header[:]); err != nil {
		return p, err
	}
	if string(header[:4]) != "CrAU" || binary.BigEndian.Uint64(header[4:12]) != 2 {
		return p, errors.New("Chỉ hỗ trợ payload.bin CrAU phiên bản 2")
	}
	mSize := binary.BigEndian.Uint64(header[12:20])
	sigSize := binary.BigEndian.Uint32(header[20:24])
	if mSize == 0 || mSize > 64<<20 || uint64(size) < 24+mSize+uint64(sigSize) {
		return p, errors.New("Kích thước manifest payload không hợp lệ")
	}
	p.dataStart = int64(24 + mSize + uint64(sigSize))
	p.dataEnd = size
	manifest := make([]byte, int(mSize))
	if _, err := io.ReadFull(file, manifest); err != nil {
		return p, err
	}
	err := scanProto(manifest, func(n protowire.Number, v uint64, b []byte) error {
		switch n {
		case 3:
			p.block = v
		case 4:
			if v == 0 {
				break
			}
			if v > uint64(size-p.dataStart) {
				return errors.New("Vị trí chữ ký payload không hợp lệ")
			}
			p.dataEnd = p.dataStart + int64(v)
		case 13:
			img, err := parseImage(b)
			if err != nil {
				return err
			}
			p.images = append(p.images, img)
		}
		return nil
	})
	if err != nil {
		return p, err
	}
	if p.block < 512 || p.block > 65536 || p.block&(p.block-1) != 0 || len(p.images) == 0 {
		return p, errors.New("Manifest payload không chứa danh sách ảnh hợp lệ")
	}
	seen := make(map[string]bool)
	for _, img := range p.images {
		if !validName.MatchString(img.name) || seen[img.name] || img.size > 1<<40 || img.oldSize > 1<<40 || len(img.hash) != sha256.Size ||
			(len(img.oldHash) != 0 && len(img.oldHash) != sha256.Size) {
			return p, fmt.Errorf("Mô tả ảnh không hợp lệ: %q", img.name)
		}
		seen[img.name] = true
		if err := validateOperations(p, img); err != nil {
			return p, fmt.Errorf("%s: %w", img.name, err)
		}
	}
	return p, nil
}

func validateOperations(p payloadDescription, img imageDescription) error {
	var all []imageExtent
	for _, op := range img.operations {
		switch op.kind {
		case opReplace, opReplaceBZ, opReplaceXZ, opBSDiff, opSourceBSDiff, opBrotliBSDiff, opPuffDiff, opLZ4BSDiff, opLZ4PuffDiff:
			available := uint64(p.dataEnd - p.dataStart)
			if op.length == 0 || op.offset > available || op.length > available-op.offset {
				return errors.New("Dữ liệu thao tác nằm ngoài payload")
			}
			if len(op.hash) != 0 && len(op.hash) != sha256.Size {
				return errors.New("SHA-256 thao tác không hợp lệ")
			}
		case opZero, opDiscard, opMove, opSourceCopy:
			if op.length != 0 {
				return errors.New("Thao tác không được có dữ liệu đính kèm")
			}
		default:
			if op.kind < uint64(len(operationNames)) {
				return fmt.Errorf("Chưa hỗ trợ kiểu bản vá %s trong OTA này", operationNames[op.kind])
			}
			return fmt.Errorf("Loại thao tác OTA %d chưa được hỗ trợ", op.kind)
		}
		dest, err := extentRanges(op.extents, p.block, img.size, false)
		if err != nil {
			return fmt.Errorf("Vùng ghi không hợp lệ: %w", err)
		}
		if op.destSize > uint64(dest.size) {
			return errors.New("Kích thước dữ liệu đích vượt vùng ghi")
		}
		if op.needsBase() {
			base, err := extentRanges(op.source, p.block, img.oldSize, true)
			if err != nil {
				return fmt.Errorf("Vùng đọc OTA incremental không hợp lệ: %w", err)
			}
			if op.sourceSize > uint64(base.size) || (len(op.sourceHash) != 0 && len(op.sourceHash) != sha256.Size) {
				return errors.New("Kích thước hoặc SHA-256 dữ liệu gốc không hợp lệ")
			}
			if (op.kind == opMove || op.kind == opSourceCopy) && base.size != dest.size {
				return errors.New("Vùng nguồn và đích của thao tác sao chép khác kích thước")
			}
		}
		all = append(all, op.extents...)
	}
	if err := img.verity.validate(p.block, img.size); err != nil {
		return err
	}
	for _, e := range []imageExtent{img.verity.hashTree, img.verity.fec} {
		if e.count > 0 {
			all = append(all, e)
		}
	}
	sort.Slice(all, func(i, j int) bool { return all[i].start < all[j].start })
	var end uint64
	for _, extent := range all {
		if extent.start < end {
			return errors.New("Các vùng ghi ảnh chồng lấn")
		}
		end = extent.start + extent.count
	}
	return nil
}

func extractImage(payload io.ReaderAt, p payloadDescription, img imageDescription, dir, title string, openBase baseOpener) error {
	var base imageBase
	if slices.ContainsFunc(img.operations, operation.needsBase) {
		progress("Mở dữ liệu gốc · " + title)
		var err error
		base, err = openBase(img)
		if err != nil {
			return fmt.Errorf("Không mở được dữ liệu gốc cho OTA incremental: %w", err)
		}
		defer base.Close()
		if err := verifyBase(img, base, title); err != nil {
			return err
		}
	}
	path := filepath.Join(dir, img.name+".img")
	out, err := os.OpenFile(path+".part", os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer os.Remove(out.Name())
	defer out.Close()
	if err := out.Truncate(int64(img.size)); err != nil {
		return err
	}
	if err := extractOperations(payload, p, img, base, out, title); err != nil {
		return err
	}
	if err := img.verity.generate(out, p.block); err != nil {
		return err
	}
	if _, err := out.Seek(0, io.SeekStart); err != nil {
		return err
	}
	meter := newByteProgress("Kiểm tra SHA-256 · "+title, int64(img.size))
	if err := verifyDigest(progressReader{out, meter}, img.hash); err != nil {
		return fmt.Errorf("Ảnh dựng lại không khớp manifest: %w", err)
	}
	progress("Lưu ảnh đã xác minh · " + title)
	if err := errors.Join(out.Sync(), out.Close()); err != nil {
		return err
	}
	return os.Rename(path+".part", path)
}

func extractOperation(payload io.ReaderAt, p payloadDescription, img imageDescription, op operation, base imageBase, out io.WriterAt, meter *byteProgress) error {
	dest, err := extentRanges(op.extents, p.block, img.size, false)
	if err != nil {
		return err
	}
	if op.kind == opZero || op.kind == opDiscard {
		meter.add(dest.size)
		return nil
	}
	writer := &extentWriter{to: out, imageRanges: dest, report: meter}
	section := io.NewSectionReader(payload, p.dataStart+int64(op.offset), int64(op.length))
	if op.needsBase() {
		ranges, err := extentRanges(op.source, p.block, img.oldSize, true)
		if err != nil {
			return err
		}
		old := extentReader{base, ranges}
		if op.kind == opMove || op.kind == opSourceCopy {
			source := io.NewSectionReader(old, 0, old.size)
			input, digest := otaDigest(source, op.sourceHash)
			if err := copySized(writer, input, dest.size); err != nil {
				return err
			}
			return checkOTADigest(digest, op.sourceHash, "Dữ liệu gốc của thao tác")
		}
		if len(op.sourceHash) > 0 {
			if err := verifyDigest(io.NewSectionReader(old, 0, old.size), op.sourceHash); err != nil {
				return fmt.Errorf("Dữ liệu gốc của thao tác: %w", err)
			}
		}
		patch, err := checkedPatch(section, op.hash)
		if err != nil {
			return err
		}
		switch op.kind {
		case opBSDiff, opSourceBSDiff, opBrotliBSDiff:
			newSize, oldSize := dest.size, old.size
			if op.destSize != 0 {
				newSize = int64(op.destSize)
			}
			if op.sourceSize != 0 {
				oldSize = int64(op.sourceSize)
			}
			err := applyBSDiff(patch, section.Size(), old, oldSize, writer, newSize)
			if err == nil && newSize < dest.size {
				meter.add(dest.size - newSize)
			}
			return err
		case opPuffDiff:
			return applyPuffDiff(patch, section.Size(), old, old.size, writer, dest.size)
		case opLZ4BSDiff, opLZ4PuffDiff:
			return applyLZ4Diff(patch, section.Size(), old, old.size, writer, dest.size)
		}
	}
	blob, digest := otaDigest(section, op.hash)
	var reader = blob
	switch op.kind {
	case opReplaceBZ:
		reader = bzip2.NewReader(blob)
	case opReplaceXZ:
		xz, err := xzdecode.Open(blob)
		if err != nil {
			return err
		}
		defer xz.Close()
		reader = xz
	}
	if err := copySized(writer, reader, dest.size); err != nil {
		return err
	}
	var extra [1]byte
	if n, err := io.ReadFull(reader, extra[:]); n != 0 || err != io.EOF {
		return errors.New("Dữ liệu giải nén không khớp kích thước vùng ghi")
	}
	if digest != nil {
		if _, err := copyOTA(io.Discard, blob); err != nil {
			return err
		}
	}
	return checkOTADigest(digest, op.hash, "Dữ liệu OTA")
}

func copySized(to io.Writer, from io.Reader, size int64) error {
	written, err := copyOTA(to, io.LimitReader(from, size))
	if err == nil && written != size {
		return io.ErrUnexpectedEOF
	}
	return err
}

func otaDigest(from io.Reader, want []byte) (io.Reader, hash.Hash) {
	if len(want) == 0 {
		return from, nil
	}
	digest := sha256.New()
	return io.TeeReader(from, digest), digest
}

func checkOTADigest(digest hash.Hash, want []byte, label string) error {
	if digest != nil && !bytes.Equal(digest.Sum(nil), want) {
		return fmt.Errorf("%s: SHA-256 không khớp", label)
	}
	return nil
}

func checkedPatch(section *io.SectionReader, want []byte) (io.ReaderAt, error) {
	if len(want) == 0 {
		return section, nil
	}
	if section.Size() <= 8<<20 {
		blob := make([]byte, section.Size())
		if _, err := io.ReadFull(section, blob); err != nil {
			return nil, err
		}
		sum := sha256.Sum256(blob)
		if !bytes.Equal(sum[:], want) {
			return nil, errors.New("Bản vá OTA: SHA-256 không khớp")
		}
		return bytes.NewReader(blob), nil
	}
	if err := verifyDigest(io.NewSectionReader(section, 0, section.Size()), want); err != nil {
		return nil, fmt.Errorf("Bản vá OTA: %w", err)
	}
	return section, nil
}
