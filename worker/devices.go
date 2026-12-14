package main

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

const (
	sectorSize          = 512
	superGeometryRegion = 4096
	superMetadataOffset = 3 * superGeometryRegion
)

var little = binary.LittleEndian

type linearExtent struct{ Start, Count uint64 }
type lpPartition struct {
	Flags   uint32
	Extents []linearExtent
}
type lpTable struct {
	Partitions map[string]lpPartition
	Flags      uint32
}

func command(name string, args ...string) (string, error) {
	data, err := exec.Command("/system/bin/"+name, args...).Output()
	return strings.TrimSpace(string(data)), err
}

func prop(name string) string {
	value, _ := command("getprop", name)
	return value
}

func currentSlot() (string, error) {
	slot := strings.TrimPrefix(prop("ro.boot.slot_suffix"), "_")
	if slot == "" {
		slot = strings.TrimPrefix(prop("ro.boot.slot"), "_")
	}
	if slot != "a" && slot != "b" {
		return "", errors.New("Không xác định được slot A/B từ Android")
	}
	return slot, nil
}

func inactive(active string) string {
	if active == "a" {
		return "b"
	}
	return "a"
}

func byName(name string) (string, error) {
	for _, dir := range []string{"/dev/block/by-name", "/dev/block/bootdevice/by-name"} {
		path := filepath.Join(dir, name)
		resolved, err := filepath.EvalSymlinks(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return "", err
		}
		if !strings.HasPrefix(resolved, "/dev/block/") {
			return "", fmt.Errorf("Block device nằm ngoài /dev/block: %s", name)
		}
		return resolved, nil
	}
	return "", os.ErrNotExist
}

func blockInfo(file *os.File) (uint64, int64, error) {
	var stat unix.Stat_t
	if err := unix.Fstat(int(file.Fd()), &stat); err != nil {
		return 0, 0, err
	}
	if stat.Mode&unix.S_IFMT != unix.S_IFBLK {
		return 0, 0, errors.New("Đích không phải block device")
	}
	var size uint64
	_, _, errno := unix.Syscall(unix.SYS_IOCTL, file.Fd(), unix.BLKGETSIZE64, uintptr(unsafe.Pointer(&size)))
	if errno != 0 {
		return 0, 0, errno
	}
	if size == 0 || size > 1<<40 {
		return 0, 0, errors.New("Kích thước block device không hợp lệ")
	}
	return uint64(stat.Rdev), int64(size), nil
}

func physical(path, name string) (uint64, int64, error) {
	file, err := os.Open(path)
	if err != nil {
		return 0, 0, err
	}
	defer file.Close()
	id, size, err := blockInfo(file)
	if err != nil {
		return 0, 0, err
	}
	sysPath := "/sys/dev/block/" + deviceID(id)
	if _, err := os.Stat(sysPath + "/partition"); err != nil {
		return 0, 0, fmt.Errorf("%s không phải phân vùng GPT vật lý: %w", path, err)
	}
	uevent, err := os.ReadFile(sysPath + "/uevent")
	if err != nil {
		return 0, 0, err
	}
	if !slices.Contains(strings.Split(string(uevent), "\n"), "PARTNAME="+name) {
		return 0, 0, fmt.Errorf("Tên GPT của %s không khớp %s", path, name)
	}
	return id, size, nil
}

func deviceID(id uint64) string { return fmt.Sprintf("%d:%d", unix.Major(id), unix.Minor(id)) }

func checksum(data []byte, offset int) bool {
	expected := append([]byte(nil), data[offset:offset+32]...)
	copyData := append([]byte(nil), data...)
	clear(copyData[offset : offset+32])
	sum := sha256.Sum256(copyData)
	return bytes.Equal(sum[:], expected)
}

func readSuperGeometry(device io.ReaderAt) (metadataSize, metadataSlots int64, err error) {
	var geometry [52]byte
	var causes error
	for _, offset := range []int64{superGeometryRegion, 2 * superGeometryRegion} {
		if _, err := device.ReadAt(geometry[:], offset); err != nil {
			causes = errors.Join(causes, fmt.Errorf("đọc tại offset %d: %w", offset, err))
			continue
		}
		if little.Uint32(geometry[:4]) != 0x616c4467 || little.Uint32(geometry[4:8]) != uint32(len(geometry)) {
			causes = errors.Join(causes, fmt.Errorf("header geometry lỗi tại offset %d", offset))
			continue
		}
		if !checksum(geometry[:], 8) {
			causes = errors.Join(causes, fmt.Errorf("SHA-256 geometry không khớp tại offset %d", offset))
			continue
		}
		return int64(little.Uint32(geometry[40:44])), int64(little.Uint32(geometry[44:48])), nil
	}
	return 0, 0, fmt.Errorf("Không đọc được geometry phân vùng super: %w", causes)
}

func metadata(device io.ReaderAt, slot string, deviceBytes int64) (lpTable, error) {
	maxSize, slots, err := readSuperGeometry(device)
	if err != nil {
		return lpTable{}, err
	}
	// An Android A/B super can reserve a third metadata slot. Boot slots A and B still use indices 0 and 1.
	if slots < 2 {
		return lpTable{}, fmt.Errorf("Super chỉ có %d slot metadata, cần tối thiểu 2 cho A/B", slots)
	}
	if maxSize < sectorSize || maxSize > 4<<20 || maxSize%sectorSize != 0 {
		return lpTable{}, fmt.Errorf("Kích thước mỗi slot metadata super không được hỗ trợ: %d byte", maxSize)
	}
	metadataEnd := superMetadataOffset + maxSize*slots*2
	if metadataEnd > deviceBytes {
		return lpTable{}, fmt.Errorf("%d slot metadata vượt dung lượng super (%d > %d byte)", slots, metadataEnd, deviceBytes)
	}
	var index int64
	switch slot {
	case "a":
	case "b":
		index = 1
	default:
		return lpTable{}, fmt.Errorf("Slot khởi động không hợp lệ: %q", slot)
	}
	content := make([]byte, maxSize)
	var causes error
	for _, start := range []int64{superMetadataOffset + index*maxSize, superMetadataOffset + (slots+index)*maxSize} {
		if _, err := device.ReadAt(content, start); err != nil {
			causes = errors.Join(causes, err)
			continue
		}
		table, err := parseLP(content, uint64(metadataEnd)/sectorSize, uint64(deviceBytes))
		if err == nil {
			return table, nil
		}
		causes = errors.Join(causes, err)
	}
	return lpTable{}, fmt.Errorf("Không xác thực được metadata super slot %s: %w", slot, causes)
}

func parseLP(data []byte, minimumSector, deviceBytes uint64) (lpTable, error) {
	var lp lpTable
	if len(data) < 128 || little.Uint32(data[:4]) != 0x414c5030 || little.Uint16(data[4:6]) != 10 {
		return lp, errors.New("Header liblp không hợp lệ")
	}
	minor := little.Uint16(data[6:8])
	header := little.Uint32(data[8:12])
	if minor > 2 || (minor < 2 && header != 128) || (minor == 2 && header != 256) || header > uint32(len(data)) || !checksum(data[:header], 12) {
		return lp, errors.New("Phiên bản hoặc SHA-256 header liblp không hợp lệ")
	}
	if minor == 2 {
		lp.Flags = little.Uint32(data[128:132])
	}
	if lp.Flags&2 != 0 {
		return lp, errors.New("Super đang có overlayfs hoạt động")
	}
	tableSize := little.Uint32(data[44:48])
	if tableSize > uint32(len(data))-header {
		return lp, errors.New("Bảng liblp bị cắt ngắn")
	}
	tables := data[header : header+tableSize]
	sum := sha256.Sum256(tables)
	if !bytes.Equal(sum[:], data[48:80]) {
		return lp, errors.New("SHA-256 bảng liblp không khớp")
	}
	table := func(descriptor, entrySize int) ([]byte, error) {
		p := data[descriptor : descriptor+12]
		start := uint64(little.Uint32(p[:4]))
		count := uint64(little.Uint32(p[4:8]))
		width := little.Uint32(p[8:12])
		end := start + count*uint64(entrySize)
		if width != uint32(entrySize) || end > uint64(len(tables)) {
			return nil, errors.New("Chỉ mục bảng liblp không hợp lệ")
		}
		return tables[start:end], nil
	}
	parts, err := table(80, 52)
	if err != nil {
		return lp, err
	}
	extents, err := table(92, 24)
	if err != nil {
		return lp, err
	}
	if _, err := table(104, 48); err != nil {
		return lp, err
	}
	disks, err := table(116, 64)
	if err != nil {
		return lp, err
	}
	if len(disks) != 64 || little.Uint32(disks[60:64]) != 0 || strings.TrimRight(string(disks[24:60]), "\x00") != "super" {
		return lp, errors.New("Chỉ hỗ trợ dynamic partitions trên một phân vùng super vật lý")
	}
	first := little.Uint64(disks[:8])
	physicalSize := little.Uint64(disks[16:24])
	if first < minimumSector || physicalSize > deviceBytes || first >= physicalSize/sectorSize {
		return lp, errors.New("Geometry block device super không khớp")
	}
	lp.Partitions = make(map[string]lpPartition)
	for i := 0; i < len(parts); i += 52 {
		row := parts[i : i+52]
		name := strings.TrimRight(string(row[:36]), "\x00")
		flags := little.Uint32(row[36:40])
		firstExtent := uint64(little.Uint32(row[40:44]))
		count := uint64(little.Uint32(row[44:48]))
		if !validName.MatchString(name) || flags&2 != 0 || flags&^uint32(15) != 0 || firstExtent+count > uint64(len(extents)/24) {
			return lp, fmt.Errorf("Layout phân vùng logic không được hỗ trợ: %q", name)
		}
		if _, ok := lp.Partitions[name]; ok {
			return lp, fmt.Errorf("Tên phân vùng logic trùng: %s", name)
		}
		partition := lpPartition{Flags: flags}
		for index := firstExtent; index < firstExtent+count; index++ {
			extent := extents[index*24 : index*24+24]
			sectors := little.Uint64(extent[:8])
			kind := little.Uint32(extent[8:12])
			start := little.Uint64(extent[12:20])
			device := little.Uint32(extent[20:24])
			if kind != 0 || device != 0 || sectors == 0 || start < first || start >= physicalSize/sectorSize || sectors > physicalSize/sectorSize-start {
				return lp, fmt.Errorf("Extent logic không hợp lệ hoặc không tuyến tính: %s", name)
			}
			partition.Extents = append(partition.Extents, linearExtent{start, sectors})
		}
		lp.Partitions[name] = partition
	}
	return lp, nil
}

func overlaps(a, b linearExtent) bool { return a.Start < b.Start+b.Count && b.Start < a.Start+a.Count }

func validateLogical(name, slot string, extents []linearExtent, activeTable, inactiveTable lpTable) error {
	for i, a := range extents {
		for _, b := range extents[:i] {
			if overlaps(a, b) {
				return fmt.Errorf("Extents nội bộ bị chồng lấn: %s", name)
			}
		}
		for partName, p := range inactiveTable.Partitions {
			if partName == name {
				continue
			}
			for _, b := range p.Extents {
				if overlaps(a, b) {
					return fmt.Errorf("%s chồng lấn với %s trong metadata slot đích", name, partName)
				}
			}
		}
		for partName, p := range activeTable.Partitions {
			if strings.HasSuffix(partName, "_"+slot) {
				continue
			}
			for _, b := range p.Extents {
				if overlaps(a, b) {
					return fmt.Errorf("%s chồng lấn với %s trong metadata slot đang chạy", name, partName)
				}
			}
		}
	}
	return nil
}

func devicePlan(names []string) (plan, error) {
	active, err := currentSlot()
	if err != nil {
		return plan{}, err
	}
	p := plan{Active: active, Slot: inactive(active)}
	superPath, err := byName("super")
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return p, err
	}
	physicalNames := make(map[string]bool)
	for _, name := range names {
		if !validName.MatchString(name) {
			return p, errors.New("Tên phân vùng không hợp lệ")
		}
		dest, err := byName(name + "_" + p.Slot)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return p, err
		}
		if strings.HasPrefix(filepath.Base(dest), "dm-") {
			continue
		}
		source, err := byName(name + "_" + p.Active)
		if err != nil {
			return p, fmt.Errorf("Không tìm thấy cặp A/B vật lý của %s", name)
		}
		id, size, err := physical(dest, name+"_"+p.Slot)
		if err != nil {
			return p, err
		}
		activeID, _, err := physical(source, name+"_"+p.Active)
		if err != nil {
			return p, err
		}
		if id == activeID {
			return p, fmt.Errorf("Hai slot của %s trỏ tới cùng thiết bị", name)
		}
		p.Images = append(p.Images, target{Name: name, Bytes: size, Kind: "physical", Identity: deviceID(id), path: dest})
		physicalNames[name] = true
	}
	if len(p.Images) == len(names) {
		return checkAliases(p)
	}
	if superPath == "" {
		var missing []string
		for _, name := range names {
			if !physicalNames[name] {
				missing = append(missing, name+"_"+p.Slot)
			}
		}
		return p, fmt.Errorf("Thiếu phân vùng đích được hỗ trợ: %s", strings.Join(missing, ", "))
	}
	diskID, diskBytes, err := physical(superPath, "super")
	if err != nil {
		return p, err
	}
	disk, err := os.Open(superPath)
	if err != nil {
		return p, err
	}
	defer disk.Close()
	from, err := metadata(disk, p.Active, diskBytes)
	if err != nil {
		return p, err
	}
	to, err := metadata(disk, p.Slot, diskBytes)
	if err != nil {
		return p, err
	}
	for _, name := range names {
		if physicalNames[name] {
			continue
		}
		key := name + "_" + p.Slot
		partition, ok := to.Partitions[key]
		if !ok {
			return p, fmt.Errorf("Không tìm thấy phân vùng đích %s cho %s.img", key, name)
		}
		if len(partition.Extents) == 0 || partition.Flags&8 != 0 {
			return p, fmt.Errorf("Slot %s chưa có dung lượng cấp phát cho %s", strings.ToUpper(p.Slot), name)
		}
		if err := validateLogical(key, p.Slot, partition.Extents, from, to); err != nil {
			return p, err
		}
		var sectors uint64
		hash := sha256.New()
		fmt.Fprintln(hash, deviceID(diskID))
		for _, extent := range partition.Extents {
			sectors += extent.Count
			fmt.Fprintln(hash, extent.Start, extent.Count)
		}
		if sectors > uint64(diskBytes)/sectorSize {
			return p, fmt.Errorf("Dung lượng extents bất thường: %s", name)
		}
		p.Images = append(p.Images, target{Name: name, Bytes: int64(sectors * sectorSize), Kind: "logical", Identity: hex.EncodeToString(hash.Sum(nil)), path: superPath, extents: partition.Extents})
	}
	if (from.Flags|to.Flags)&1 != 0 {
		p.Virtual = true
	}
	return checkAliases(p)
}

func checkAliases(p plan) (plan, error) {
	seen := map[string]bool{}
	for _, t := range p.Images {
		if seen[t.Identity] {
			return p, fmt.Errorf("Phân vùng đích bị trùng: %s", t.Name)
		}
		seen[t.Identity] = true
	}
	return p, nil
}

var idleSnapshot = regexp.MustCompile(`(?mi)^Update state:[ \t]*(none|0)[ \t]*$`)

func flashAllowed(p plan) error {
	active, err := currentSlot()
	if err != nil {
		return err
	}
	if active != p.Active || inactive(active) != p.Slot {
		return errors.New("Slot hiện tại đã đổi kể từ lúc tạo ảnh")
	}
	unlocked := prop("ro.boot.vbmeta.device_state") == "unlocked" || prop("ro.boot.flash.locked") == "0" || prop("ro.boot.verifiedbootstate") == "orange"
	if !unlocked {
		return errors.New("Không xác nhận được bootloader đã mở khóa")
	}
	requested, err := command("bootctl", "get-active-boot-slot")
	if err == nil && ((active == "a" && requested == "1") || (active == "b" && requested == "0")) {
		return errors.New("Máy đang lên lịch khởi động vào slot đích")
	}
	if p.Virtual || prop("ro.virtual_ab.enabled") == "true" || prop("ro.virtual_ab.compression.enabled") == "true" {
		state, err := command("snapshotctl", "dump")
		if err != nil || !idleSnapshot.MatchString(state) || strings.Contains(state, "Snapshot:") {
			return errors.New("Virtual A/B có snapshot hoặc chưa xác nhận được snapshot đang rảnh")
		}
	}
	if status, err := command("update_engine_client", "--status"); err == nil &&
		strings.Contains(status, "CURRENT_OP=") && !strings.Contains(status, "CURRENT_OP=UPDATE_STATUS_IDLE") {
		return errors.New("Android Update Engine đang thực hiện một cập nhật")
	}
	return nil
}

type writeTarget struct {
	image  target
	source *os.File
	fd     *os.File
}

func flash(work string) (err error) {
	var saved plan
	if err := readJSON(filepath.Join(work, "plan.json"), &saved); err != nil {
		return err
	}
	if saved.Version != flashPlanVersion {
		return errors.New("Hãy chuẩn bị lại danh sách ghi cho toàn bộ ảnh OTA")
	}
	if err := flashAllowed(saved); err != nil {
		return err
	}
	raw, err := rawImages(work)
	if err != nil {
		return err
	}
	names := slices.Sorted(maps.Keys(raw))
	current, err := devicePlan(names)
	if err != nil {
		return err
	}
	if err := imageSources(&current, raw); err != nil {
		return err
	}
	if err := sameImagePlan(saved, current); err != nil {
		return err
	}
	if err := flashAllowed(current); err != nil {
		return err
	}
	type journal struct {
		Slot      string   `json:"slot"`
		Completed []string `json:"completed"`
		Writing   string   `json:"writing,omitempty"`
	}
	record := journal{Slot: saved.Slot, Completed: []string{}}
	log := filepath.Join(work, "flash.json")
	var handles []writeTarget
	var mapper *os.File
	var maps []string
	defer func() {
		for _, h := range handles {
			err = errors.Join(err, h.source.Close())
			if h.fd != nil {
				err = errors.Join(err, h.fd.Close())
			}
		}
		if mapper != nil {
			for _, name := range maps {
				err = errors.Join(err, dmRemove(mapper, name))
			}
			err = errors.Join(err, mapper.Close())
		}
	}()
	for index, wanted := range saved.Images {
		detected := current.Images[index]
		progress("Kiểm tra ảnh và đích ghi · " + wanted.Name)
		source, err := openPlanImage(work, wanted)
		if err != nil {
			return fmt.Errorf("%s.img: %w", wanted.Name, err)
		}
		handles = append(handles, writeTarget{image: wanted, source: source})
		device := detected.path
		expectedID := detected.Identity
		if detected.Kind == "logical" {
			if mapper == nil {
				mapper, err = os.OpenFile("/dev/device-mapper", os.O_RDWR, 0)
				if err != nil {
					return err
				}
			}
			name, dev, err := dmLinear(mapper, detected)
			if name != "" {
				maps = append(maps, name)
			}
			if err != nil {
				return err
			}
			device = fmt.Sprintf("/dev/block/dm-%d", unix.Minor(dev))
			expectedID = deviceID(dev)
		}
		file, err := openFlash(device, expectedID, detected.Bytes)
		if err != nil {
			return fmt.Errorf("%s: %w", wanted.Name, err)
		}
		handles[len(handles)-1].fd = file
	}
	for _, h := range handles {
		if err := flashAllowed(current); err != nil {
			return fmt.Errorf("Đã xác minh %v · %w", record.Completed, err)
		}
		latest, err := devicePlan(names)
		if err != nil {
			return fmt.Errorf("Đã xác minh %v · %w", record.Completed, err)
		}
		if err := sameLayout(current, latest); err != nil {
			return fmt.Errorf("Đã xác minh %v · %w", record.Completed, err)
		}
		record.Writing = h.image.Name
		if err := saveJSON(log, record); err != nil {
			return err
		}
		progress("Đang ghi và đọc lại · " + h.image.Name + "_" + current.Slot)
		if err := writeAndVerify(h); err != nil {
			return fmt.Errorf("%s_%s có thể đã ghi một phần; đã xác minh %v: %w", h.image.Name, current.Slot, record.Completed, err)
		}
		record.Completed = append(record.Completed, h.image.Name)
		record.Writing = ""
		if err := saveJSON(log, record); err != nil {
			return err
		}
	}
	emit("flashed", map[string]any{"slot": current.Slot, "count": len(handles)})
	return nil
}

func sameLayout(wanted, detected plan) error {
	if wanted.Active != detected.Active || wanted.Slot != detected.Slot || len(wanted.Images) != len(detected.Images) {
		return errors.New("Slot hoặc danh sách phân vùng đích đã thay đổi")
	}
	for i, a := range wanted.Images {
		b := detected.Images[i]
		if a.Name != b.Name || a.Kind != b.Kind || a.Bytes != b.Bytes || a.Identity != b.Identity {
			return fmt.Errorf("Layout đích đã đổi: %s", a.Name)
		}
	}
	return nil
}

func sameImagePlan(wanted, detected plan) error {
	if err := sameLayout(wanted, detected); err != nil {
		return err
	}
	for i, a := range wanted.Images {
		b := detected.Images[i]
		if a.Rebuilt != b.Rebuilt || a.ImageBytes != b.ImageBytes {
			return fmt.Errorf("Nguồn hoặc kích thước của %s.img đã thay đổi", a.Name)
		}
	}
	return nil
}

func openFlash(path, expected string, size int64) (*os.File, error) {
	for wait := 0; wait < 20; wait++ {
		file, err := os.OpenFile(path, os.O_RDWR|unix.O_EXCL, 0)
		if errors.Is(err, os.ErrNotExist) {
			time.Sleep(60 * time.Millisecond)
			continue
		}
		if err != nil {
			return nil, err
		}
		id, bytes, err := blockInfo(file)
		if err != nil || expected != deviceID(id) || bytes != size {
			file.Close()
			return nil, errors.Join(errors.New("Block device đã đổi"), err)
		}
		return file, nil
	}
	return nil, fmt.Errorf("Không tìm thấy block device %s", path)
}

func openPlanImage(work string, image target) (*os.File, error) {
	source, err := os.OpenFile(image.imagePath(work), os.O_RDONLY|unix.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	info, err := source.Stat()
	if err != nil {
		source.Close()
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() != image.ImageBytes {
		source.Close()
		return nil, errors.New("Kích thước ảnh không khớp kế hoạch ghi")
	}
	hash := sha256.New()
	n, err := io.Copy(hash, io.NewSectionReader(source, 0, image.ImageBytes))
	if err != nil || n != image.ImageBytes || hex.EncodeToString(hash.Sum(nil)) != image.Hash {
		source.Close()
		return nil, errors.Join(errors.New("SHA-256 ảnh không khớp kế hoạch ghi"), err)
	}
	return source, nil
}

func writeAndVerify(h writeTarget) error {
	size := h.image.ImageBytes
	buf := make([]byte, 4<<20)
	n, err := io.CopyBuffer(h.fd, io.NewSectionReader(h.source, 0, size), buf)
	if err != nil {
		return err
	}
	if n != size {
		return io.ErrUnexpectedEOF
	}
	if err := h.fd.Sync(); err != nil {
		return err
	}
	_ = unix.Fadvise(int(h.fd.Fd()), 0, size, unix.FADV_DONTNEED)
	hash := sha256.New()
	n, err = io.CopyBuffer(hash, io.NewSectionReader(h.fd, 0, size), buf)
	if err != nil {
		return err
	}
	if n != size || hex.EncodeToString(hash.Sum(nil)) != h.image.Hash {
		return errors.New("SHA-256 đọc lại không khớp ảnh")
	}
	return nil
}

const dmHeader = 312

func dmRequest(control *os.File, command int, name string, table []byte, count int) (uint64, error) {
	buf := make([]byte, dmHeader+len(table))
	little.PutUint32(buf[0:4], 4)
	little.PutUint32(buf[12:16], uint32(len(buf)))
	little.PutUint32(buf[16:20], dmHeader)
	little.PutUint32(buf[20:24], uint32(count))
	copy(buf[48:176], name)
	copy(buf[dmHeader:], table)
	request := uintptr(3<<30 | dmHeader<<16 | 0xfd<<8 | command)
	_, _, errno := unix.Syscall(unix.SYS_IOCTL, control.Fd(), request, uintptr(unsafe.Pointer(&buf[0])))
	if errno != 0 {
		return 0, fmt.Errorf("Device Mapper ioctl %d: %w", command, errno)
	}
	return little.Uint64(buf[40:48]), nil
}

func dmLinear(control *os.File, t target) (string, uint64, error) {
	disk, _, err := physical(t.path, "super")
	if err != nil {
		return "", 0, err
	}
	var token [8]byte
	if _, err := rand.Read(token[:]); err != nil {
		return "", 0, err
	}
	name := "otaslot-" + hex.EncodeToString(token[:])
	if _, err := dmRequest(control, 3, name, nil, 0); err != nil {
		return "", 0, err
	}
	var table []byte
	var start uint64
	for _, e := range t.extents {
		parameters := fmt.Sprintf("%s %d", deviceID(disk), e.Start)
		width := (40 + len(parameters) + 1 + 7) &^ 7
		record := make([]byte, width)
		little.PutUint64(record[:8], start)
		little.PutUint64(record[8:16], e.Count)
		little.PutUint32(record[20:24], uint32(width))
		copy(record[24:40], "linear")
		copy(record[40:], parameters)
		table = append(table, record...)
		start += e.Count
	}
	if _, err := dmRequest(control, 9, name, table, len(t.extents)); err != nil {
		return name, 0, err
	}
	device, err := dmRequest(control, 6, name, nil, 0)
	return name, device, err
}

func dmRemove(control *os.File, name string) error {
	_, err := dmRequest(control, 4, name, nil, 0)
	return err
}
