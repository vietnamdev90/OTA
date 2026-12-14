package main

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"golang.org/x/sys/unix"
)

type apkAddition struct {
	apk
	ID      string `json:"id"`
	Package string `json:"package"`
	source  string
}

var validAPKID = regexp.MustCompile(`^[0-9a-f]{32}$`)

func appFolder(dir string) bool {
	return dir == "app" || dir == "priv-app" || dir == "del-app"
}

func cleanAPKPath(path string) bool {
	return filepath.IsLocal(path) && filepath.Clean(path) == path && utf8.ValidString(path) && !strings.ContainsAny(path, "\x00\n\r")
}

func underApp(rel string) bool {
	return cleanAPKPath(rel) && slices.ContainsFunc(strings.Split(filepath.Dir(rel), "/"), appFolder)
}

func isAPK(path string) bool { return strings.EqualFold(filepath.Ext(path), ".apk") }

func scanAPKs(root, partition string) (apks, folders []apk, err error) {
	err = filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		if apkEntry(entry) && isAPK(rel) && underApp(rel) {
			apks = append(apks, apk{partition, rel})
		}
		if entry.IsDir() && rel != "." && appFolder(entry.Name()) && cleanAPKPath(rel) {
			folders = append(folders, apk{partition, rel})
		}
		return nil
	})
	return apks, folders, err
}

func readAPKAdditions(work string, raw map[string]int64) (map[string][]apkAddition, map[string]bool, error) {
	var items []apkAddition
	err := readJSON(filepath.Join(work, "apk-additions.json"), &items)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, nil, err
	}
	byPartition := make(map[string][]apkAddition)
	packages := make(map[string]bool)
	for _, item := range items {
		if !slices.Contains(partitions, item.Partition) || raw[item.Partition] == 0 ||
			!cleanAPKPath(item.Path) || !appFolder(filepath.Base(item.Path)) {
			return nil, nil, errors.New("Thông tin APK thêm vào không hợp lệ")
		}
		if packages[item.Package] {
			return nil, nil, fmt.Errorf("Đã chọn thêm gói %s", item.Package)
		}
		item.source, err = checkedAPK(work, item.ID, item.Package)
		if err != nil {
			return nil, nil, err
		}
		byPartition[item.Partition] = append(byPartition[item.Partition], item)
		packages[item.Package] = true
	}
	return byPartition, packages, nil
}

func checkedAPK(work, id, packageName string) (string, error) {
	if !validAPKID.MatchString(id) || len(packageName) > 255 || !validAPKPackage.MatchString(packageName) {
		return "", errors.New("Thông tin APK thêm vào không hợp lệ")
	}
	path := filepath.Join(work, "added-apks", id+".apk")
	info, err := os.Lstat(path)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("APK đã chọn không phải tệp thường: %s", packageName)
	}
	manifest, err := readAPKIdentity(path)
	if err != nil {
		return "", fmt.Errorf("%s: %w", packageName, err)
	}
	if manifest.name != packageName || manifest.requiresSplits {
		return "", fmt.Errorf("%s cần một tệp APK độc lập khớp tên gói", packageName)
	}
	return path, nil
}

func checkAPKConflict(source, rel string, entry fs.DirEntry, packages map[string]bool) error {
	if len(packages) == 0 || !entry.Type().IsRegular() || !isAPK(rel) || !underApp(rel) {
		return nil
	}
	id, err := readAPKIdentity(source)
	if err == nil && packages[id.name] {
		return fmt.Errorf("Gói %s đã có trong %s. Hãy bỏ APK thêm trùng hoặc chọn gỡ APK gốc.", id.name, rel)
	}
	return nil
}

func addAPKToTree(source, destination string, addition apkAddition, labels *selinuxJournal) error {
	// Check every path component before creating the new package directory.
	srcFolder, dstFolder := source, destination
	var owner unix.Stat_t
	for _, component := range strings.Split(addition.Path, "/") {
		srcFolder = filepath.Join(srcFolder, component)
		dstFolder = filepath.Join(dstFolder, component)
		for _, folder := range []string{srcFolder, dstFolder} {
			if err := unix.Lstat(folder, &owner); err != nil {
				return err
			}
			if owner.Mode&unix.S_IFMT != unix.S_IFDIR {
				return fmt.Errorf("Thư mục đích APK không hợp lệ: %s", addition.Path)
			}
		}
	}
	appDir := filepath.Join(dstFolder, addition.Package)
	dstAPK := filepath.Join(appDir, addition.Package+".apk")
	if err := os.Mkdir(appDir, 0755); err != nil {
		return fmt.Errorf("Tạo thư mục APK %s: %w", addition.Package, err)
	}
	in, err := os.Open(addition.source)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dstAPK, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0644)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	if err = errors.Join(err, out.Close()); err != nil {
		return err
	}
	for _, entry := range []struct {
		path string
		mode os.FileMode
	}{{appDir, 0755}, {dstAPK, 0644}} {
		if err := os.Chown(entry.path, int(owner.Uid), int(owner.Gid)); err != nil {
			return err
		}
		if err := os.Chmod(entry.path, entry.mode); err != nil {
			return err
		}
	}
	if labels == nil {
		return nil
	}
	dirLabel, fileLabel, err := apkLabels(srcFolder)
	if err != nil {
		return err
	}
	if err := labels.record(appDir, dirLabel); err != nil {
		return err
	}
	return labels.record(dstAPK, fileLabel)
}

func apkLabels(folder string) (dirLabel, fileLabel []byte, err error) {
	dirLabel, err = readLabel(folder)
	if err != nil {
		return nil, nil, err
	}
	fileLabel = dirLabel
	entries, err := os.ReadDir(folder)
	if err != nil {
		return nil, nil, err
	}
	for _, entry := range entries {
		child := filepath.Join(folder, entry.Name())
		if entry.Type().IsRegular() && isAPK(entry.Name()) {
			fileLabel, err = readLabel(child)
			return dirLabel, fileLabel, err
		}
		if !entry.IsDir() {
			continue
		}
		files, err := os.ReadDir(child)
		if err != nil {
			return nil, nil, err
		}
		for _, file := range files {
			if !file.Type().IsRegular() || !isAPK(file.Name()) {
				continue
			}
			dirLabel, err = readLabel(child)
			if err != nil {
				return nil, nil, err
			}
			fileLabel, err = readLabel(filepath.Join(child, file.Name()))
			return dirLabel, fileLabel, err
		}
	}
	return dirLabel, fileLabel, nil
}

func readLabel(path string) ([]byte, error) {
	label := make([]byte, 65536)
	bytes, err := unix.Lgetxattr(path, selinuxAttribute, label)
	if errors.Is(err, unix.ENODATA) || errors.Is(err, unix.ENOTSUP) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return label[:bytes], nil
}
