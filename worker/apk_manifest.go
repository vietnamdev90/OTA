package main

import (
	"archive/zip"
	"errors"
	"io"
	"regexp"
	"unicode/utf16"
	"unicode/utf8"
)

const maxAPKManifest = 4 << 20

var (
	errAPKManifest  = errors.New("AndroidManifest.xml của APK không hợp lệ")
	validAPKPackage = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]*(\.[A-Za-z][A-Za-z0-9_]*)+$`)
)

type apkIdentity struct {
	name           string
	requiresSplits bool
}

func readAPKIdentity(path string) (apkIdentity, error) {
	reader, err := zip.OpenReader(path)
	if err != nil {
		return apkIdentity{}, err
	}
	defer reader.Close()
	var manifest *zip.File
	for _, f := range reader.File {
		if f.Name != "AndroidManifest.xml" {
			continue
		}
		if manifest != nil || f.UncompressedSize64 > maxAPKManifest {
			return apkIdentity{}, errAPKManifest
		}
		manifest = f
	}
	if manifest == nil {
		return apkIdentity{}, errAPKManifest
	}
	input, err := manifest.Open()
	if err != nil {
		return apkIdentity{}, err
	}
	defer input.Close()
	data, err := io.ReadAll(io.LimitReader(input, maxAPKManifest+1))
	if err != nil {
		return apkIdentity{}, err
	}
	if uint64(len(data)) != manifest.UncompressedSize64 {
		return apkIdentity{}, errAPKManifest
	}
	return parseAPKManifest(data)
}

// Read the root <manifest> attributes from Android's binary XML resource.
func parseAPKManifest(data []byte) (apkIdentity, error) {
	if len(data) < 8 || little.Uint16(data[:2]) != 0x0003 || int(little.Uint32(data[4:8])) != len(data) {
		return apkIdentity{}, errAPKManifest
	}
	start := int(little.Uint16(data[2:4]))
	if start < 8 || start > len(data) {
		return apkIdentity{}, errAPKManifest
	}
	var pool []byte
	for data = data[start:]; len(data) >= 8; {
		header, size := int(little.Uint16(data[2:4])), int(little.Uint32(data[4:8]))
		if header < 8 || size < header || size > len(data) {
			return apkIdentity{}, errAPKManifest
		}
		chunk := data[:size]
		switch little.Uint16(chunk[:2]) {
		case 0x0001:
			if pool != nil || header < 28 {
				return apkIdentity{}, errAPKManifest
			}
			pool = chunk
		case 0x0102:
			if pool == nil || header < 16 || size-header < 20 {
				return apkIdentity{}, errAPKManifest
			}
			return manifestAttributes(pool, chunk[header:])
		}
		data = data[size:]
	}
	return apkIdentity{}, errAPKManifest
}

func manifestAttributes(pool, element []byte) (apkIdentity, error) {
	var id apkIdentity
	tag, err := apkString(pool, little.Uint32(element[4:8]))
	if err != nil || tag != "manifest" {
		return id, errAPKManifest
	}
	start, width, count := int(little.Uint16(element[8:10])), int(little.Uint16(element[10:12])), int(little.Uint16(element[12:14]))
	if start < 20 || start > len(element) || width < 20 || count > (len(element)-start)/width {
		return id, errAPKManifest
	}
	for i := 0; i < count; i++ {
		a := element[start+i*width:][:20]
		key, err := apkString(pool, little.Uint32(a[4:8]))
		if err != nil {
			return id, err
		}
		switch key {
		case "package", "split":
			if little.Uint32(a[:4]) != 0xffffffff {
				continue
			}
			value := little.Uint32(a[8:12])
			if value == 0xffffffff && a[15] == 3 {
				value = little.Uint32(a[16:20])
			}
			text, err := apkString(pool, value)
			if err != nil {
				return id, err
			}
			if key == "package" {
				id.name = text
			} else {
				id.requiresSplits = id.requiresSplits || text != ""
			}
		case "isSplitRequired":
			id.requiresSplits = id.requiresSplits || (a[15] == 0x12 && little.Uint32(a[16:20]) != 0)
		}
	}
	if id.name == "" {
		return id, errAPKManifest
	}
	return id, nil
}

func apkString(pool []byte, index uint32) (string, error) {
	header := int(little.Uint16(pool[2:4]))
	count := little.Uint32(pool[8:12])
	stringsAt := int(little.Uint32(pool[20:24]))
	if index >= count || stringsAt < header || stringsAt >= len(pool) || uint64(count)*4 > uint64(stringsAt-header) {
		return "", errAPKManifest
	}
	entry := header + int(index)*4
	offset := int(little.Uint32(pool[entry : entry+4]))
	if offset >= len(pool)-stringsAt {
		return "", errAPKManifest
	}
	s := pool[stringsAt+offset:]
	if little.Uint32(pool[16:20])&0x100 != 0 {
		_, first := apkUTF8Length(s)
		length, second := apkUTF8Length(s[first:])
		if first == 0 || second == 0 || length >= len(s)-first-second {
			return "", errAPKManifest
		}
		data := s[first+second : first+second+length]
		if !utf8.Valid(data) || s[first+second+length] != 0 {
			return "", errAPKManifest
		}
		return string(data), nil
	}
	if len(s) < 2 {
		return "", errAPKManifest
	}
	length, prefix := int(little.Uint16(s[:2])), 2
	if length&0x8000 != 0 {
		if len(s) < 4 {
			return "", errAPKManifest
		}
		length = ((length & 0x7fff) << 16) | int(little.Uint16(s[2:4]))
		prefix = 4
	}
	if length >= (len(s)-prefix)/2 || length > 4096 {
		return "", errAPKManifest
	}
	if little.Uint16(s[prefix+2*length:]) != 0 {
		return "", errAPKManifest
	}
	units := make([]uint16, length)
	for i := range units {
		units[i] = little.Uint16(s[prefix+i*2 : prefix+i*2+2])
	}
	return string(utf16.Decode(units)), nil
}

func apkUTF8Length(data []byte) (length, prefix int) {
	if len(data) == 0 {
		return 0, 0
	}
	if data[0]&0x80 == 0 {
		return int(data[0]), 1
	}
	if len(data) < 2 {
		return 0, 0
	}
	return int(data[0]&0x7f)<<8 | int(data[1]), 2
}
