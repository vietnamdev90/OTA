package main

import (
	"archive/zip"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

func unpack(work string) error { return unpackWithBase(work, openActiveBase) }

func unpackWithBase(work string, openBase baseOpener) error {
	path := filepath.Join(work, "ota.zip")
	archive, err := os.Open(path)
	if err != nil {
		return err
	}
	defer archive.Close()
	defer os.Remove(path)
	info, err := archive.Stat()
	if err != nil {
		return err
	}
	return unpackZIP(work, archive, info.Size(), openBase, func() {
		archive.Close()
		_ = os.Remove(path)
	})
}

func unpackDescriptor(work, descriptor string) error {
	pid, fd, ok := strings.Cut(descriptor, ":")
	pidValue, pidErr := strconv.ParseUint(pid, 10, 31)
	fdValue, fdErr := strconv.ParseUint(fd, 10, 31)
	if !ok || pidErr != nil || fdErr != nil || pidValue == 0 {
		return errors.New("Mô tả ZIP không hợp lệ")
	}
	path := fmt.Sprintf("/proc/%d/fd/%d", pidValue, fdValue)
	archive, err := os.OpenFile(path, os.O_RDONLY|unix.O_NONBLOCK, 0)
	if err == nil {
		defer archive.Close()
		info, statErr := archive.Stat()
		if statErr == nil && info.Mode().IsRegular() && info.Size() > 0 {
			var probe [1]byte
			if _, readErr := archive.ReadAt(probe[:], info.Size()-1); readErr == nil {
				return unpackZIP(work, archive, info.Size(), openActiveBase, nil)
			}
		}
	}
	emit("zip_fallback", map[string]any{})
	return nil
}

func unpackZIP(work string, archive io.ReaderAt, size int64, openBase baseOpener, closeStaged func()) (err error) {
	progress("Đọc danh sách tệp trong ZIP OTA")
	z, err := zip.NewReader(archive, size)
	if err != nil {
		return err
	}
	var payload *zip.File
	for _, entry := range z.File {
		if entry.Name != "payload.bin" {
			continue
		}
		if payload != nil {
			return errors.New("ZIP chứa nhiều mục payload.bin")
		}
		payload = entry
	}
	if payload == nil || payload.UncompressedSize64 > maxImageSize {
		return errors.New("ZIP không có payload.bin hợp lệ ở thư mục gốc")
	}
	length := int64(payload.UncompressedSize64)
	var data io.ReaderAt
	if payload.Method == zip.Store {
		offset, err := payload.DataOffset()
		if err != nil {
			return err
		}
		if payload.CompressedSize64 != payload.UncompressedSize64 || offset > size || length > size-offset {
			return errors.New("payload.bin nằm ngoài phạm vi ZIP")
		}
		// Verify the ZIP CRC but keep the stored payload in place.
		if err := copyPayload(payload, io.Discard, "Kiểm tra CRC của payload.bin"); err != nil {
			return err
		}
		data = io.NewSectionReader(archive, offset, length)
	} else {
		path := filepath.Join(work, "payload.bin")
		file, err := os.OpenFile(path, os.O_CREATE|os.O_TRUNC|os.O_RDWR, 0600)
		if err != nil {
			return err
		}
		defer os.Remove(path)
		defer file.Close()
		if err := copyPayload(payload, file, "Giải nén payload.bin từ ZIP"); err != nil {
			return err
		}
		if closeStaged != nil {
			closeStaged()
		}
		data = file
	}
	p, err := readPayload(data, length)
	if err != nil {
		return err
	}
	raw := filepath.Join(work, "raw")
	if err := os.RemoveAll(raw); err != nil {
		return err
	}
	if err := os.Mkdir(raw, 0700); err != nil {
		return err
	}
	defer func() {
		if err != nil {
			_ = os.RemoveAll(raw)
		}
	}()
	for index, img := range p.images {
		title := fmt.Sprintf("%d/%d · %s.img", index+1, len(p.images), img.name)
		if err := extractImage(data, p, img, raw, title, openBase); err != nil {
			return fmt.Errorf("%s.img: %w", img.name, err)
		}
	}
	return nil
}

func copyPayload(payload *zip.File, destination io.Writer, message string) error {
	source, err := payload.Open()
	if err != nil {
		return err
	}
	total := int64(payload.UncompressedSize64)
	meter := newByteProgress(message, total)
	n, err := copyOTA(destination, progressReader{source, meter})
	if err = errors.Join(err, source.Close()); err != nil {
		return err
	}
	if n != total {
		return errors.New("payload.bin bị thiếu dữ liệu")
	}
	return nil
}
