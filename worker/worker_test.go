package main

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ulikunitz/xz"
	"golang.org/x/sys/unix"
	"google.golang.org/protobuf/encoding/protowire"
)

func fieldInt(data []byte, number protowire.Number, value uint64) []byte {
	return protowire.AppendVarint(protowire.AppendTag(data, number, protowire.VarintType), value)
}

func fieldBytes(data []byte, number protowire.Number, value []byte) []byte {
	return protowire.AppendBytes(protowire.AppendTag(data, number, protowire.BytesType), value)
}

func testOp(kind, offset, length, block uint64, data []byte) []byte {
	proto := fieldInt(nil, 1, kind)
	proto = fieldInt(proto, 2, offset)
	proto = fieldInt(proto, 3, length)
	extent := fieldInt(nil, 1, block)
	proto = fieldBytes(proto, 6, fieldInt(extent, 2, 1))
	if len(data) != 0 {
		hash := sha256.Sum256(data)
		proto = fieldBytes(proto, 8, hash[:])
	}
	return proto
}

func TestUnpackFullOTA(t *testing.T) {
	raw := bytes.Repeat([]byte("apk!"), 1024)
	other := bytes.Repeat([]byte("test"), 1024)
	want := append(append(append([]byte(nil), raw...), make([]byte, 4096)...), other...)

	var compressed bytes.Buffer
	stream, err := xz.NewWriter(&compressed)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := stream.Write(other); err != nil {
		t.Fatal(err)
	}
	if err := stream.Close(); err != nil {
		t.Fatal(err)
	}

	hash := sha256.Sum256(want)
	partition := fieldBytes(nil, 1, []byte("system"))
	partition = fieldBytes(partition, 7, fieldBytes(fieldInt(nil, 1, uint64(len(want))), 2, hash[:]))
	partition = fieldBytes(partition, 8, testOp(8, uint64(len(raw)), uint64(compressed.Len()), 2, compressed.Bytes()))
	partition = fieldBytes(partition, 8, testOp(0, 0, uint64(len(raw)), 0, raw))
	partition = fieldBytes(partition, 8, testOp(6, 0, 0, 1, nil))
	manifest := fieldInt(nil, 3, 4096)
	manifest = fieldBytes(manifest, 13, partition)
	boot := bytes.Repeat([]byte("boot"), 1024)
	bootHash := sha256.Sum256(boot)
	bootPartition := fieldBytes(nil, 1, []byte("boot"))
	bootPartition = fieldBytes(bootPartition, 7, fieldBytes(fieldInt(nil, 1, uint64(len(boot))), 2, bootHash[:]))
	bootPartition = fieldBytes(bootPartition, 8, testOp(0, uint64(len(raw)+compressed.Len()), uint64(len(boot)), 0, boot))
	manifest = fieldBytes(manifest, 13, bootPartition)

	work := t.TempDir()
	path := filepath.Join(work, "ota.zip")
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	archive := zip.NewWriter(file)
	entry, err := archive.Create("payload.bin")
	if err != nil {
		t.Fatal(err)
	}
	var payload bytes.Buffer
	payload.WriteString("CrAU")
	for _, value := range []any{uint64(2), uint64(len(manifest)), uint32(0)} {
		if err := binary.Write(&payload, binary.BigEndian, value); err != nil {
			t.Fatal(err)
		}
	}
	payload.Write(manifest)
	payload.Write(raw)
	payload.Write(compressed.Bytes())
	payload.Write(boot)
	if _, err := entry.Write(payload.Bytes()); err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(archive.Close(), file.Close()); err != nil {
		t.Fatal(err)
	}
	if err := unpack(work); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(work, "raw", "system.img"))
	if err != nil || !bytes.Equal(want, got) {
		t.Fatalf("unpacked image differs: %v", err)
	}
	got, err = os.ReadFile(filepath.Join(work, "raw", "boot.img"))
	if err != nil || !bytes.Equal(boot, got) {
		t.Fatalf("unpacked boot image differs: %v", err)
	}
	for _, temp := range []string{"payload.bin", "ota.zip"} {
		if _, err := os.Stat(filepath.Join(work, temp)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s was retained: %v", temp, err)
		}
	}
}

func TestFullFlashUsesRawAndRebuiltImages(t *testing.T) {
	work := t.TempDir()
	files := map[string][]byte{
		"raw/boot.img":       bytes.Repeat([]byte{0x31}, 4096),
		"raw/vbmeta.img":     bytes.Repeat([]byte{0x41}, 512),
		"raw/system.img":     bytes.Repeat([]byte{0x51}, 4096),
		"rebuilt/system.img": bytes.Repeat([]byte{0x61}, 8192),
	}
	for name, data := range files {
		path := filepath.Join(work, name)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	raw, err := rawImages(work)
	if err != nil {
		t.Fatal(err)
	}
	p := plan{Active: "a", Slot: "b", Images: []target{
		{Name: "boot", Bytes: 8192, Kind: "physical"},
		{Name: "vbmeta", Bytes: 8192, Kind: "physical"},
		{Name: "system", Bytes: 8192, Kind: "logical"},
	}}
	if err := imageSources(&p, raw); err != nil {
		t.Fatal(err)
	}
	wantPaths := []string{"raw/boot.img", "raw/vbmeta.img", "rebuilt/system.img"}
	for i, image := range p.Images {
		path := image.imagePath(work)
		want := files[wantPaths[i]]
		if path != filepath.Join(work, wantPaths[i]) || int64(len(want)) != image.ImageBytes {
			t.Fatalf("incorrect image source for %+v: %s", image, path)
		}
		image.Hash, err = fileHash(path)
		if err != nil {
			t.Fatal(err)
		}
		source, err := openPlanImage(work, image)
		if err != nil {
			t.Fatal(err)
		}
		block := filepath.Join(work, image.Name+"_b")
		original := bytes.Repeat([]byte{0x79}, int(image.Bytes))
		if err := os.WriteFile(block, original, 0600); err != nil {
			t.Fatal(err)
		}
		dest, err := os.OpenFile(block, os.O_RDWR, 0)
		if err != nil {
			t.Fatal(err)
		}
		err = writeAndVerify(writeTarget{image: image, source: source, fd: dest})
		if err := errors.Join(err, source.Close(), dest.Close()); err != nil {
			t.Fatal(err)
		}
		got, err := os.ReadFile(block)
		if err != nil || !bytes.Equal(got, append(want, original[len(want):]...)) {
			t.Fatalf("incorrect write length or content for %s: %v", image.Name, err)
		}
	}

	partial := p
	partial.Images = partial.Images[:2]
	if err := imageSources(&partial, raw); err == nil {
		t.Fatal("accepted plan missing a payload image")
	}
	if err := sameImagePlan(partial, p); err == nil {
		t.Fatal("accepted a previous partial flash plan")
	}
	p.Images[0].Bytes = 1024
	if err := imageSources(&p, raw); err == nil {
		t.Fatal("accepted raw image larger than destination")
	}
}

func TestRejectInvalidPayloadOperations(t *testing.T) {
	layout := payloadDescription{block: 4096, dataEnd: 4096}
	data := imageDescription{size: 4096}
	data.operations = []operation{{kind: 6, extents: []imageExtent{{0, 1}}}, {kind: 7, extents: []imageExtent{{0, 1}}}}
	if err := validateOperations(layout, data); err == nil {
		t.Fatal("overlapping operations accepted")
	}
	data.operations = []operation{{kind: 4, extents: []imageExtent{{0, 1}}}}
	if err := validateOperations(layout, data); err == nil {
		t.Fatal("incremental operation accepted")
	}
}

func TestLogicalProtection(t *testing.T) {
	active := lpTable{Partitions: map[string]lpPartition{
		"system_a": {Extents: []linearExtent{{100, 10}}},
		"system_b": {Extents: []linearExtent{{110, 10}}},
	}}
	dest := lpTable{Partitions: map[string]lpPartition{
		"system_b": {Extents: []linearExtent{{110, 10}}},
		"vendor_b": {Extents: []linearExtent{{120, 10}}},
	}}
	if err := validateLogical("system_b", "b", []linearExtent{{110, 10}}, active, dest); err != nil {
		t.Fatalf("dedicated inactive extent rejected: %v", err)
	}
	for _, extent := range []linearExtent{{109, 10}, {119, 10}} {
		if err := validateLogical("system_b", "b", []linearExtent{extent}, active, dest); err == nil {
			t.Fatalf("overlapping extent accepted: %+v", extent)
		}
	}
	if err := validateLogical("system_b", "b", []linearExtent{{110, 4}, {113, 3}}, active, dest); err == nil {
		t.Fatal("internally overlapping extents accepted")
	}
}

func metadataFixture(name string, firstSector, extentStart, superSize uint64) []byte {
	header := make([]byte, 128)
	little.PutUint32(header[:4], 0x414c5030)
	little.PutUint16(header[4:6], 10)
	little.PutUint32(header[8:12], uint32(len(header)))
	entries := []struct{ size, count uint32 }{{52, 1}, {24, 1}, {48, 1}, {64, 1}}
	table := make([]byte, 0)
	for i, entry := range entries {
		descriptor := header[80+i*12:]
		little.PutUint32(descriptor[:4], uint32(len(table)))
		little.PutUint32(descriptor[4:8], entry.count)
		little.PutUint32(descriptor[8:12], entry.size)
		table = append(table, make([]byte, entry.size*entry.count)...)
	}
	copy(table, name)
	little.PutUint32(table[44:48], 1)
	little.PutUint64(table[52:60], 16)
	little.PutUint64(table[64:72], extentStart)
	disk := table[52+24+48:]
	little.PutUint64(disk[:8], firstSector)
	little.PutUint64(disk[16:24], superSize)
	copy(disk[24:60], "super")
	little.PutUint32(header[44:48], uint32(len(table)))
	tableHash := sha256.Sum256(table)
	copy(header[48:80], tableHash[:])
	headerHash := sha256.Sum256(header)
	copy(header[12:44], headerHash[:])

	return append(header, table...)
}

func TestMetadataChecksums(t *testing.T) {
	const firstSector = 32
	const superSize = 2 << 20
	data := metadataFixture("system_b", firstSector, firstSector, superSize)
	lp, err := parseLP(data, firstSector, superSize)
	if err != nil || lp.Partitions["system_b"].Extents[0] != (linearExtent{firstSector, 16}) {
		t.Fatalf("valid metadata rejected: %v", err)
	}
	data[len(data)-1] ^= 1
	if _, err := parseLP(data, firstSector, superSize); err == nil {
		t.Fatal("invalid table checksum accepted")
	}
}

func TestCopyTreeKeepsMetadataAndOnlyRemovesSelectedAPK(t *testing.T) {
	src, dst := t.TempDir(), t.TempDir()
	if err := os.MkdirAll(filepath.Join(src, "system", "priv-app"), 0750); err != nil {
		t.Fatal(err)
	}
	base := "system/priv-app/"
	keep := filepath.Join(src, base+"Keep.apk")
	if err := os.WriteFile(keep, []byte("keep contents"), 0640); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(keep, 0640); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, base+"Remove.apk"), []byte("remove"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(keep, filepath.Join(src, base+"KeepLink.apk")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("Keep.apk", filepath.Join(src, base+"Reference")); err != nil {
		t.Fatal(err)
	}
	if err := unix.Setxattr(keep, "user.ota_test", []byte("label"), 0); err != nil {
		t.Fatal(err)
	}

	if err := copyTree(src, dst, map[string]bool{base + "Remove.apk": true}, nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dst, base+"Remove.apk")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("selected APK survived: %v", err)
	}
	path := filepath.Join(dst, base+"Keep.apk")
	got, err := os.ReadFile(path)
	if err != nil || string(got) != "keep contents" {
		t.Fatalf("retained APK differs: %v", err)
	}
	meta, err := os.Stat(path)
	if err != nil || meta.Mode().Perm() != 0640 {
		t.Fatalf("mode differs: %v", err)
	}
	link, err := os.Stat(filepath.Join(dst, base+"KeepLink.apk"))
	if err != nil || !os.SameFile(meta, link) {
		t.Fatalf("hardlink not preserved: %v", err)
	}
	ref, err := os.Readlink(filepath.Join(dst, base+"Reference"))
	if err != nil || ref != "Keep.apk" {
		t.Fatalf("symlink not preserved: %v", err)
	}
	buffer := make([]byte, 32)
	n, err := unix.Getxattr(path, "user.ota_test", buffer)
	if err != nil || string(buffer[:n]) != "label" {
		t.Fatalf("xattr not preserved: %v", err)
	}
	if !underApp(base+"Keep.apk") || underApp("../"+base+"Keep.apk") || underApp(strings.ReplaceAll(base, "priv-app", "framework")+"Keep.apk") {
		t.Fatal("APK path filter is incorrect")
	}
}
