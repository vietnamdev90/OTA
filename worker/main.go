package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"golang.org/x/sys/unix"
)

var partitions = strings.Fields("my_bigball my_carrier my_company my_heytap my_manifest my_preload my_product my_region my_reserve my_stock odm product system system_dlkm system_dlkm_oki system_ext vendor vendor_dlkm")

const flashPlanVersion = 2

type apk struct {
	Partition string `json:"partition"`
	Path      string `json:"path"`
}

type target struct {
	Name       string `json:"name"`
	Bytes      int64  `json:"bytes"`
	ImageBytes int64  `json:"image_bytes"`
	Rebuilt    bool   `json:"rebuilt"`
	Kind       string `json:"kind"`
	Identity   string `json:"identity"`
	Hash       string `json:"hash,omitempty"`
	path       string
	extents    []linearExtent
}

type plan struct {
	Version int      `json:"version"`
	Active  string   `json:"active"`
	Slot    string   `json:"slot"`
	Images  []target `json:"images"`
	Virtual bool     `json:"virtual_ab"`
}

func emit(kind string, fields map[string]any) {
	fields["event"] = kind
	_ = json.NewEncoder(os.Stdout).Encode(fields)
}

func progress(message string) { emit("progress", map[string]any{"message": message}) }

func main() {
	runtime.LockOSThread()
	if err := run(os.Args[1:]); err != nil {
		emit("error", map[string]any{"message": err.Error()})
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) < 2 {
		return errors.New("Thiếu tác vụ hoặc thư mục công việc")
	}
	expected := 2
	switch args[0] {
	case "unpack-fd", "validate-xml":
		expected = 3
	case "open-xml", "check-apk":
		expected = 4
	}
	if len(args) != expected {
		return fmt.Errorf("Số tham số không hợp lệ cho %s", args[0])
	}
	if !filepath.IsAbs(args[1]) || filepath.Clean(args[1]) != args[1] || args[1] == "/" {
		return errors.New("Đường dẫn thư mục công việc không hợp lệ")
	}
	work := args[1]
	if os.Geteuid() != 0 {
		return errors.New("Ứng dụng cần quyền root qua su")
	}
	lock, err := os.OpenFile(filepath.Join(work, "job.lock"), os.O_RDWR|os.O_CREATE, 0600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		return errors.New("Một tác vụ OTA khác đang chạy")
	}
	switch args[0] {
	case "unpack":
		return unpack(work)
	case "unpack-fd":
		return unpackDescriptor(work, args[2])
	case "inspect":
		return inspect(work)
	case "inspect-xml":
		return inspectXML(work)
	case "open-xml":
		return openXML(work, args[2], args[3])
	case "validate-xml":
		return validateXMLDraft(work, args[2])
	case "check-apk":
		_, err := checkedAPK(work, args[2], args[3])
		return err
	case "build":
		return build(work)
	case "flash":
		return flash(work)
	case "clean":
		for _, name := range []string{"ota.zip", "ota.zip.part", "payload.bin", "raw", "rebuilt", "mounts", "selection.json", "added-apks", "apk-additions.json", "apk-additions.json.bak", "apk-additions.json.new", "xml-edits", "xml-draft", "plan.json", "plan.json.part", "flash.json", "flash.json.part"} {
			if err := os.RemoveAll(filepath.Join(work, name)); err != nil {
				return err
			}
		}
		return nil
	default:
		return fmt.Errorf("Tác vụ không hợp lệ: %s", args[0])
	}
}

func saveJSON(path string, data any) error {
	temp := path + ".part"
	f, err := os.OpenFile(temp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	err = errors.Join(json.NewEncoder(f).Encode(data), f.Sync(), f.Close())
	if err != nil {
		_ = os.Remove(temp)
		return err
	}
	if err := os.Rename(temp, path); err != nil {
		return err
	}
	dir, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	return errors.Join(dir.Sync(), dir.Close())
}

func readJSON(path string, data any) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	return json.NewDecoder(file).Decode(data)
}
