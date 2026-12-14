package main

import (
	"bytes"
	"encoding/binary"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

const xmlLimit = 2 << 20

type xmlFile struct {
	Partition string `json:"partition"`
	Path      string `json:"path"`
	Bytes     int64  `json:"bytes"`
}

func editableXML(path string) bool {
	if !filepath.IsLocal(path) || filepath.Clean(path) != path || !utf8.ValidString(path) ||
		strings.ContainsAny(path, "\x00\r\n") || !strings.EqualFold(filepath.Ext(path), ".xml") {
		return false
	}
	parts := strings.Split(filepath.Dir(path), "/")
	for i := 0; i+1 < len(parts); i++ {
		if parts[i] == "etc" && (parts[i+1] == "config" || parts[i+1] == "extension") {
			return true
		}
	}
	return false
}

func xmlFilesIn(root, partition string) ([]xmlFile, error) {
	var result []xmlFile
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !entry.Type().IsRegular() || !strings.EqualFold(filepath.Ext(path), ".xml") {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil || !editableXML(rel) {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		result = append(result, xmlFile{partition, rel, info.Size()})
		return nil
	})
	return result, err
}

func withXMLImage(work, name string, action func(string) error) error {
	image := filepath.Join(work, "raw", name+".img")
	kind, err := imageFS(image)
	if err != nil {
		return err
	}
	dir := filepath.Join(work, "mounts", name)
	return withImage(image, dir, kind, true, func() error { return action(dir) })
}

func inspectXML(work string) error {
	raw, err := rawImages(work)
	if err != nil {
		return err
	}
	files := make([]xmlFile, 0)
	if slices.ContainsFunc(partitions, func(name string) bool { return raw[name] > 0 }) {
		if err := mountNamespace(); err != nil {
			return err
		}
		defer os.Remove(filepath.Join(work, "mounts"))
	}
	for _, name := range partitions {
		if raw[name] == 0 {
			continue
		}
		progress("Quét XML · " + name)
		err := withXMLImage(work, name, func(dir string) error {
			found, err := xmlFilesIn(dir, name)
			files = append(files, found...)
			return err
		})
		if err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
	}
	emit("xml_review", map[string]any{"files": files})
	return nil
}

func openXML(work, partition, path string) error {
	if !slices.Contains(partitions, partition) || !editableXML(path) {
		return errors.New("Đường dẫn XML ngoài etc/config hoặc etc/extension")
	}
	if err := mountNamespace(); err != nil {
		return err
	}
	defer os.Remove(filepath.Join(work, "mounts"))
	var text string
	var format xmlFormat
	err := withXMLImage(work, partition, func(dir string) error {
		root, err := os.OpenRoot(dir)
		if err != nil {
			return err
		}
		defer root.Close()
		info, err := root.Lstat(path)
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return errors.New("Mục XML không phải tệp thường")
		}
		file, err := root.Open(path)
		if err != nil {
			return err
		}
		defer file.Close()
		data, err := boundedXML(file)
		if err != nil {
			return err
		}
		text, format, err = decodeXML(data)
		return err
	})
	if err != nil {
		return err
	}
	emit("xml_text", map[string]any{"text": text, "encoding": format.encoding})
	return nil
}

func boundedXML(file io.Reader) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(file, xmlLimit+1))
	if err != nil {
		return nil, err
	}
	if len(data) > xmlLimit {
		return nil, errors.New("Tệp XML vượt giới hạn chỉnh sửa 2 MiB")
	}
	return data, nil
}

func validateXMLDraft(work, encoding string) error {
	switch encoding {
	case "UTF-8", "UTF-16LE", "UTF-16BE":
	default:
		return errors.New("Mã hóa XML không hợp lệ")
	}
	file, err := os.Open(filepath.Join(work, "xml-draft"))
	if err != nil {
		return err
	}
	defer file.Close()
	data, err := boundedXML(file)
	if err != nil {
		return err
	}
	if !utf8.Valid(data) {
		return errors.New("Bản sửa XML chứa ký tự UTF-8 không hợp lệ")
	}
	if _, err := (xmlFormat{encoding: encoding}).encode(string(data)); err != nil {
		return fmt.Errorf("XML chưa hợp lệ: %w", err)
	}
	return nil
}

type xmlFormat struct {
	encoding string
	bom      []byte
}

func decodeXML(data []byte) (string, xmlFormat, error) {
	format := xmlFormat{encoding: "UTF-8"}
	switch {
	case bytes.HasPrefix(data, []byte{0xef, 0xbb, 0xbf}):
		format.bom, data = data[:3], data[3:]
	case bytes.HasPrefix(data, []byte{0xff, 0xfe}):
		format.encoding, format.bom, data = "UTF-16LE", data[:2], data[2:]
	case bytes.HasPrefix(data, []byte{0xfe, 0xff}):
		format.encoding, format.bom, data = "UTF-16BE", data[:2], data[2:]
	case bytes.HasPrefix(data, []byte{'<', 0}):
		format.encoding = "UTF-16LE"
	case bytes.HasPrefix(data, []byte{0, '<'}):
		format.encoding = "UTF-16BE"
	}
	if format.encoding == "UTF-8" {
		if !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 {
			return "", format, errors.New("Trình sửa XML hỗ trợ tệp văn bản UTF-8 hoặc UTF-16")
		}
		return string(data), format, nil
	}
	if len(data)%2 != 0 {
		return "", format, errors.New("Tệp XML UTF-16 bị cắt ngắn")
	}
	units := make([]uint16, len(data)/2)
	for i := range units {
		units[i] = format.byteOrder().Uint16(data[2*i : 2*i+2])
	}
	return string(utf16.Decode(units)), format, nil
}

func (f xmlFormat) byteOrder() binary.ByteOrder {
	if f.encoding == "UTF-16LE" {
		return binary.LittleEndian
	}
	return binary.BigEndian
}

var xmlDeclarationEncoding = regexp.MustCompile(`\bencoding\s*=\s*["']([A-Za-z][A-Za-z0-9._-]*)["']`)

func (f xmlFormat) accepts(label string) bool {
	return strings.EqualFold(f.encoding, label) || (f.encoding != "UTF-8" && strings.EqualFold(label, "UTF-16"))
}

func (f xmlFormat) encode(text string) ([]byte, error) {
	decoder := xml.NewDecoder(strings.NewReader(text))
	decoder.CharsetReader = func(label string, r io.Reader) (io.Reader, error) {
		if f.accepts(label) {
			return r, nil
		}
		return nil, fmt.Errorf("Hãy giữ mã hóa XML gốc %s", f.encoding)
	}
	depth, roots := 0, 0
	for {
		token, err := decoder.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		switch t := token.(type) {
		case xml.ProcInst:
			if t.Target == "xml" {
				if encoding := xmlDeclarationEncoding.FindSubmatch(t.Inst); len(encoding) > 0 && !f.accepts(string(encoding[1])) {
					return nil, fmt.Errorf("Hãy giữ mã hóa XML gốc %s", f.encoding)
				}
			}
		case xml.StartElement:
			if depth == 0 {
				roots++
			}
			depth++
		case xml.EndElement:
			depth--
		case xml.CharData:
			if depth == 0 && len(bytes.TrimSpace(t)) != 0 {
				return nil, errors.New("Có văn bản nằm ngoài phần tử gốc")
			}
		}
	}
	if roots != 1 {
		return nil, errors.New("XML cần đúng một phần tử gốc")
	}
	output := append([]byte(nil), f.bom...)
	if f.encoding == "UTF-8" {
		output = append(output, text...)
	} else {
		order := f.byteOrder()
		units := utf16.Encode([]rune(text))
		start := len(output)
		output = append(output, make([]byte, 2*len(units))...)
		for i, unit := range units {
			order.PutUint16(output[start+2*i:], unit)
		}
	}
	return output, nil
}

func readXMLChanges(work string, raw map[string]int64) (map[string]map[string]string, error) {
	edits := make(map[string]map[string]string)
	root := filepath.Join(work, "xml-edits")
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if path == root && errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil || entry.IsDir() {
			return err
		}
		if !strings.EqualFold(filepath.Ext(path), ".xml") {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		partition, subpath, _ := strings.Cut(rel, "/")
		if !entry.Type().IsRegular() || !slices.Contains(partitions, partition) || raw[partition] == 0 || !editableXML(subpath) {
			return fmt.Errorf("Bản sửa XML không khớp ảnh: %s", rel)
		}
		if edits[partition] == nil {
			edits[partition] = make(map[string]string)
		}
		edits[partition][subpath] = path
		return nil
	})
	return edits, err
}

func writeEditedXML(item copyEntry, editPath string) error {
	original, err := os.Open(item.source)
	if err != nil {
		return err
	}
	data, err := boundedXML(original)
	if err = errors.Join(err, original.Close()); err != nil {
		return err
	}
	_, format, err := decodeXML(data)
	if err != nil {
		return err
	}
	edit, err := os.Open(editPath)
	if err != nil {
		return err
	}
	replacement, err := boundedXML(edit)
	if err = errors.Join(err, edit.Close()); err != nil {
		return err
	}
	data, err = format.encode(string(replacement))
	if err != nil {
		return err
	}
	out, err := os.OpenFile(item.destination, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	_, err = out.Write(data)
	return errors.Join(err, out.Close())
}
