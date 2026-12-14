package main

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

func mountNamespace() error {
	if err := unix.Unshare(unix.CLONE_NEWNS); err != nil {
		return fmt.Errorf("Không tạo được mount namespace riêng: %w", err)
	}
	return unix.Mount("", "/", "", unix.MS_REC|unix.MS_PRIVATE, "")
}

func imageFS(path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	var super [60]byte
	if _, err := file.ReadAt(super[:], 1024); err != nil {
		return "", err
	}
	switch {
	case binary.LittleEndian.Uint32(super[:4]) == 0xe0f5e1e2:
		return "erofs", nil
	case binary.LittleEndian.Uint16(super[56:58]) == 0xef53:
		return "ext4", nil
	default:
		return "", errors.New("Ảnh không có hệ thống tệp ext4 hoặc EROFS được hỗ trợ")
	}
}

func withImage(image, dir, kind string, readOnly bool, action func() error) (err error) {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	defer func() { err = errors.Join(err, os.Remove(dir)) }()
	flags := uintptr(unix.MS_NODEV | unix.MS_NOSUID | unix.MS_NOEXEC)
	mountOptions := ""
	if readOnly {
		flags |= unix.MS_RDONLY
		if kind == "ext4" {
			mountOptions = "noload"
		}
	}
	loop, err := attachLoop(image, readOnly)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, loop.Close()) }()
	if err := unix.Mount("/proc/self/fd/"+strconv.FormatUint(uint64(loop.Fd()), 10), dir, kind, flags, mountOptions); err != nil {
		return fmt.Errorf("Không mở được ảnh %s qua loop: %w", kind, err)
	}
	defer func() { err = errors.Join(err, unix.Unmount(dir, 0)) }()
	return action()
}

func attachLoop(image string, readOnly bool) (*os.File, error) {
	control, err := os.OpenFile("/dev/loop-control", os.O_RDWR, 0)
	if err != nil {
		return nil, fmt.Errorf("Không truy cập được /dev/loop-control: %w", err)
	}
	defer control.Close()
	mode := os.O_RDWR
	loFlags := uint32(unix.LO_FLAGS_AUTOCLEAR)
	if readOnly {
		mode = os.O_RDONLY
		loFlags |= unix.LO_FLAGS_READ_ONLY
	}
	file, err := os.OpenFile(image, mode, 0)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	for i := 0; i < 10; i++ {
		number, err := unix.IoctlRetInt(int(control.Fd()), unix.LOOP_CTL_GET_FREE)
		if err != nil {
			return nil, err
		}
		var loop *os.File
		for wait := 0; wait < 15; wait++ {
			for _, dir := range []string{"/dev/block", "/dev"} {
				loop, err = os.OpenFile(filepath.Join(dir, fmt.Sprintf("loop%d", number)), mode, 0)
				if err == nil {
					break
				}
			}
			if loop != nil {
				break
			}
			time.Sleep(35 * time.Millisecond)
		}
		if loop == nil {
			return nil, fmt.Errorf("Không mở được loop%d: %w", number, err)
		}
		fd := int(loop.Fd())
		config := unix.LoopConfig{Fd: uint32(file.Fd()), Info: unix.LoopInfo64{Flags: loFlags}}
		err = unix.IoctlLoopConfigure(fd, &config)
		if errors.Is(err, unix.EINVAL) || errors.Is(err, unix.ENOTTY) || errors.Is(err, unix.ENOSYS) {
			err = unix.IoctlSetInt(fd, unix.LOOP_SET_FD, int(file.Fd()))
			if err == nil {
				err = unix.IoctlLoopSetStatus64(fd, &config.Info)
				if err != nil {
					_ = unix.IoctlSetInt(fd, unix.LOOP_CLR_FD, 0)
				}
			}
		}
		if err == nil {
			return loop, nil
		}
		loop.Close()
		if !errors.Is(err, unix.EBUSY) {
			return nil, err
		}
	}
	return nil, errors.New("Không tìm được loop device còn trống")
}

func inspect(work string) error {
	raw, err := rawImages(work)
	if err != nil {
		return err
	}
	names := make([]string, 0, len(partitions))
	for _, name := range partitions {
		if _, ok := raw[name]; ok {
			names = append(names, name)
		}
	}
	apks := make([]apk, 0)
	folders := make([]apk, 0)
	mounts := filepath.Join(work, "mounts")
	if len(names) > 0 {
		if err := mountNamespace(); err != nil {
			return err
		}
		defer os.Remove(mounts)
	}
	for _, name := range names {
		progress("Quét APK · " + name)
		image := filepath.Join(work, "raw", name+".img")
		kind, err := imageFS(image)
		if err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		dir := filepath.Join(mounts, name)
		err = withImage(image, dir, kind, true, func() error {
			found, targets, err := scanAPKs(dir, name)
			apks = append(apks, found...)
			folders = append(folders, targets...)
			return err
		})
		if err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
	}
	emit("review", map[string]any{"apks": apks, "apk_targets": folders, "partitions": names, "image_count": len(raw)})
	return nil
}

func apkEntry(entry fs.DirEntry) bool {
	return entry.Type().IsRegular() || entry.Type()&fs.ModeSymlink != 0
}

func build(work string) error {
	var removals []apk
	if err := readJSON(filepath.Join(work, "selection.json"), &removals); err != nil {
		return err
	}
	raw, err := rawImages(work)
	if err != nil {
		return err
	}
	byPartition := make(map[string]map[string]bool)
	for _, item := range removals {
		if raw[item.Partition] == 0 || !slices.Contains(partitions, item.Partition) || !underApp(item.Path) || !isAPK(item.Path) {
			return fmt.Errorf("Đường dẫn APK không hợp lệ: %q", item.Path)
		}
		if byPartition[item.Partition] == nil {
			byPartition[item.Partition] = make(map[string]bool)
		}
		byPartition[item.Partition][item.Path] = true
	}
	xmlChanges, err := readXMLChanges(work, raw)
	if err != nil {
		return err
	}
	added, packages, err := readAPKAdditions(work, raw)
	if err != nil {
		return err
	}
	p, err := devicePlan(slices.Sorted(maps.Keys(raw)))
	if err != nil {
		return err
	}
	if err := imageSources(&p, raw); err != nil {
		return err
	}
	p.Version = flashPlanVersion
	_ = os.Remove(filepath.Join(work, "plan.json"))
	_ = os.Remove(filepath.Join(work, "flash.json"))
	out := filepath.Join(work, "rebuilt")
	if err := os.RemoveAll(out); err != nil {
		return err
	}
	if slices.ContainsFunc(p.Images, func(image target) bool { return image.Rebuilt }) {
		if err := mountNamespace(); err != nil {
			return err
		}
		if err := os.MkdirAll(out, 0700); err != nil {
			return err
		}
		defer os.Remove(filepath.Join(work, "mounts"))
	}
	for i := range p.Images {
		image := &p.Images[i]
		if image.Rebuilt {
			progress(fmt.Sprintf("Tạo EXT4 %d/%d · %s", i+1, len(p.Images), image.Name))
			if err := buildImage(work, *image, byPartition[image.Name], xmlChanges[image.Name], added[image.Name], packages); err != nil {
				return fmt.Errorf("%s: %w", image.Name, err)
			}
		} else {
			progress(fmt.Sprintf("Kiểm tra ảnh OTA gốc %d/%d · %s", i+1, len(p.Images), image.Name))
		}
		image.Hash, err = fileHash(image.imagePath(work))
		if err != nil {
			return err
		}
	}
	if err := saveJSON(filepath.Join(work, "plan.json"), p); err != nil {
		return err
	}
	emit("ready", map[string]any{"plan": p})
	return nil
}

func buildImage(work string, t target, skip map[string]bool, xmlChanges map[string]string, added []apkAddition, packages map[string]bool) error {
	in := filepath.Join(work, "raw", t.Name+".img")
	out := filepath.Join(work, "rebuilt", t.Name+".img")
	temp := out + ".part"
	kind, err := imageFS(in)
	if err != nil {
		return err
	}
	if err := os.Remove(temp); !errors.Is(err, os.ErrNotExist) && err != nil {
		return err
	}
	defer os.Remove(temp)
	file, err := os.OpenFile(temp, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	if err := errors.Join(file.Truncate(t.Bytes), file.Close()); err != nil {
		return err
	}
	labels, err := newSELinuxJournal(filepath.Dir(temp))
	if err != nil {
		return err
	}
	defer labels.close()
	mounts := filepath.Join(work, "mounts")
	source := filepath.Join(mounts, t.Name)
	destination := filepath.Join(mounts, t.Name+".ext4")
	err = withImage(in, source, kind, true, func() error {
		inodes := 0
		matched := 0
		err := filepath.WalkDir(source, func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			rel, err := filepath.Rel(source, path)
			if err != nil {
				return err
			}
			if skip[rel] {
				if !apkEntry(entry) {
					return fmt.Errorf("Mục APK không phải tệp hoặc symlink: %s", rel)
				}
				matched++
				return nil
			}
			inodes++
			return checkAPKConflict(path, rel, entry, packages)
		})
		if err != nil {
			return err
		}
		if matched != len(skip) {
			return errors.New("Danh sách APK đã chọn không còn khớp ảnh")
		}
		inodes += 2 * len(added)
		if t.Bytes%4096 != 0 || t.Bytes < 4<<20 {
			return errors.New("Dung lượng đích không phù hợp EXT4 4 KiB")
		}
		if err := formatImage(temp, max(256, inodes+inodes/10+128)); err != nil {
			return err
		}
		return withImage(temp, destination, "ext4", false, func() error {
			if err := os.Remove(filepath.Join(destination, "lost+found")); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
			if err := copyTree(source, destination, skip, xmlChanges, labels); err != nil {
				return err
			}
			for _, item := range added {
				progress("Thêm APK · " + t.Name + "/" + item.Package)
				if err := addAPKToTree(source, destination, item, labels); err != nil {
					return fmt.Errorf("%s: %w", item.Package, err)
				}
			}
			return nil
		})
	})
	if err != nil {
		return err
	}
	progress("Ghi và xác minh nhãn SELinux · " + t.Name)
	if err := labels.apply(temp); err != nil {
		return err
	}
	if err := extTool("e2fsck", "-f", "-n", temp); err != nil {
		return err
	}
	file, err = os.OpenFile(temp, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	if err := errors.Join(file.Sync(), file.Close()); err != nil {
		return err
	}
	return os.Rename(temp, out)
}

func formatImage(path string, inodes int) error {
	features := "sparse_super,large_file,filetype,dir_index,ext_attr,extent,huge_file,flex_bg,metadata_csum,64bit,dir_nlink,extra_isize,^has_journal,^orphan_file,^metadata_csum_seed"
	return extTool("mke2fs", "-q", "-F", "-t", "ext4", "-b", "4096", "-I", "256", "-m", "0", "-N", strconv.Itoa(inodes),
		"-O", features, "-E", "nodiscard,lazy_itable_init=0,root_owner=0:0", path)
}

func extTool(name string, args ...string) error {
	return extToolInput(name, nil, args...)
}

func extToolInput(name string, input io.Reader, args ...string) error {
	self, err := os.Executable()
	if err != nil {
		return err
	}
	tool := filepath.Join(filepath.Dir(self), "lib"+name+".so")
	cmd := exec.Command(tool, args...)
	cmd.Stdin = input
	cmd.Env = append(os.Environ(), "MKE2FS_CONFIG=/dev/null", "LC_ALL=C")
	output, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("%s: %w · %s", name, err, strings.TrimSpace(string(output)))
	}
	return nil
}

type copyEntry struct {
	source, destination string
	stat                unix.Stat_t
}

func copyTree(source, destination string, skip map[string]bool, xmlChanges map[string]string, labels *selinuxJournal) error {
	var dirs []copyEntry
	links := make(map[uint64]string)
	buffer := make([]byte, 1<<20)
	changed := 0
	err := filepath.WalkDir(source, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(source, path)
		if err != nil || skip[rel] {
			return err
		}
		item := copyEntry{source: path, destination: filepath.Join(destination, rel)}
		if err := unix.Lstat(path, &item.stat); err != nil {
			return err
		}
		if edit := xmlChanges[rel]; edit != "" {
			if item.stat.Mode&unix.S_IFMT != unix.S_IFREG {
				return fmt.Errorf("Mục XML không phải tệp thường: %s", rel)
			}
			if err := writeEditedXML(item, edit); err != nil {
				return fmt.Errorf("%s: %w", rel, err)
			}
			changed++
			return copyMetadata(item, labels)
		}
		switch item.stat.Mode & unix.S_IFMT {
		case unix.S_IFDIR:
			if rel != "." {
				if err := os.Mkdir(item.destination, 0700); err != nil {
					return err
				}
			}
			dirs = append(dirs, item)
			return nil
		case unix.S_IFREG:
			if first := links[item.stat.Ino]; first != "" {
				return os.Link(first, item.destination)
			}
			if err := copyFile(item, buffer); err != nil {
				return fmt.Errorf("%s: %w", rel, err)
			}
			if item.stat.Nlink > 1 {
				links[item.stat.Ino] = item.destination
			}
		case unix.S_IFLNK:
			ref, err := os.Readlink(path)
			if err != nil {
				return err
			}
			if err := os.Symlink(ref, item.destination); err != nil {
				return err
			}
		case unix.S_IFIFO, unix.S_IFBLK, unix.S_IFCHR:
			if err := unix.Mknod(item.destination, item.stat.Mode, int(item.stat.Rdev)); err != nil {
				return err
			}
		default:
			return fmt.Errorf("Kiểu tệp chưa hỗ trợ: %s", rel)
		}
		return copyMetadata(item, labels)
	})
	if err != nil {
		return err
	}
	if changed != len(xmlChanges) {
		return errors.New("Danh sách XML đã lưu không còn khớp ảnh nguồn")
	}
	for i := len(dirs) - 1; i >= 0; i-- {
		if err := copyMetadata(dirs[i], labels); err != nil {
			return err
		}
	}
	return nil
}

func copyFile(item copyEntry, buffer []byte) (err error) {
	in, err := os.Open(item.source)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(item.destination, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, out.Close()) }()
	if err := out.Truncate(item.stat.Size); err != nil {
		return err
	}
	for offset := int64(0); offset < item.stat.Size; {
		data, err := unix.Seek(int(in.Fd()), offset, unix.SEEK_DATA)
		if errors.Is(err, unix.ENXIO) {
			return nil
		}
		if errors.Is(err, unix.EINVAL) || errors.Is(err, unix.ENOTSUP) {
			_, err = io.CopyBuffer(io.NewOffsetWriter(out, offset), io.NewSectionReader(in, offset, item.stat.Size-offset), buffer)
			return err
		}
		if err != nil {
			return err
		}
		hole, err := unix.Seek(int(in.Fd()), data, unix.SEEK_HOLE)
		if err != nil {
			return err
		}
		if hole <= data {
			return errors.New("Vùng dữ liệu file không hợp lệ")
		}
		if _, err := io.CopyBuffer(io.NewOffsetWriter(out, data), io.NewSectionReader(in, data, hole-data), buffer); err != nil {
			return err
		}
		offset = hole
	}
	return nil
}

func copyMetadata(item copyEntry, labels *selinuxJournal) error {
	if err := os.Lchown(item.destination, int(item.stat.Uid), int(item.stat.Gid)); err != nil {
		return err
	}
	if item.stat.Mode&unix.S_IFMT != unix.S_IFLNK {
		if err := unix.Chmod(item.destination, item.stat.Mode&07777); err != nil {
			return err
		}
	}
	if err := copyXattrs(item.source, item.destination, labels); err != nil {
		return fmt.Errorf("%s: %w", item.source, err)
	}
	return unix.UtimesNanoAt(unix.AT_FDCWD, item.destination, []unix.Timespec{item.stat.Atim, item.stat.Mtim}, unix.AT_SYMLINK_NOFOLLOW)
}

func copyXattrs(source, destination string, labels *selinuxJournal) error {
	list := func(path string) (string, error) {
		size, err := unix.Llistxattr(path, nil)
		if err != nil || size == 0 {
			return "", err
		}
		buffer := make([]byte, size)
		n, err := unix.Llistxattr(path, buffer)
		return string(buffer[:max(0, n)]), err
	}
	src, err := list(source)
	if err != nil {
		return err
	}
	var label []byte
	for _, name := range strings.Split(strings.TrimSuffix(src, "\x00"), "\x00") {
		if name == "" {
			continue
		}
		size, err := unix.Lgetxattr(source, name, nil)
		if err != nil {
			return err
		}
		data := make([]byte, size)
		if size > 0 {
			n, err := unix.Lgetxattr(source, name, data)
			if err != nil || n != size {
				return fmt.Errorf("Không đọc được xattr %s: %v", name, err)
			}
		}
		if labels != nil && name == selinuxAttribute {
			label = data
			continue
		}
		if err := unix.Lsetxattr(destination, name, data, 0); err != nil {
			return fmt.Errorf("Không giữ được xattr %s: %w", name, err)
		}
	}
	if labels != nil {
		return labels.record(destination, label)
	}
	return nil
}

func fileHash(path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return "", err
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}
