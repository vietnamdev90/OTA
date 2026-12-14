package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

func rawImages(work string) (map[string]int64, error) {
	entries, err := os.ReadDir(filepath.Join(work, "raw"))
	if err != nil {
		return nil, err
	}
	images := make(map[string]int64)
	for _, entry := range entries {
		name, ok := strings.CutSuffix(entry.Name(), ".img")
		if !ok {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			return nil, err
		}
		if !validName.MatchString(name) || !info.Mode().IsRegular() || info.Size() <= 0 {
			return nil, fmt.Errorf("Ảnh OTA rỗng hoặc không hợp lệ: %s", entry.Name())
		}
		images[name] = info.Size()
	}
	if len(images) == 0 {
		return nil, errors.New("Không có ảnh IMG đã tách từ payload.bin")
	}
	return images, nil
}

func imageSources(p *plan, raw map[string]int64) error {
	if len(p.Images) != len(raw) {
		return errors.New("Danh sách phân vùng đích chưa bao gồm toàn bộ ảnh OTA")
	}
	for i := range p.Images {
		image := &p.Images[i]
		size, ok := raw[image.Name]
		if !ok {
			return fmt.Errorf("Thiếu ảnh OTA gốc: %s.img", image.Name)
		}
		image.Rebuilt = slices.Contains(partitions, image.Name)
		image.ImageBytes = size
		if image.Rebuilt {
			image.ImageBytes = image.Bytes
		}
		if image.ImageBytes > image.Bytes {
			return fmt.Errorf("%s.img lớn hơn phân vùng %s_%s (%d > %d byte)", image.Name, image.Name, p.Slot, image.ImageBytes, image.Bytes)
		}
	}
	return nil
}

func (t target) imagePath(work string) string {
	dir := "raw"
	if t.Rebuilt {
		dir = "rebuilt"
	}
	return filepath.Join(work, dir, t.Name+".img")
}
