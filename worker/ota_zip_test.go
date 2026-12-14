package main

import (
	"archive/zip"
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestStoredZIPDescriptorAndCRC(t *testing.T) {
	boot := bytes.Repeat([]byte{0x73}, 4096)
	partition := fieldBytes(nil, 1, []byte("boot"))
	partition = fieldBytes(partition, 7, partitionInfo(boot))
	partition = fieldBytes(partition, 8, testOp(opReplace, 0, uint64(len(boot)), 0, boot))
	manifest := fieldBytes(fieldInt(nil, 3, 4096), 13, partition)
	original := filepath.Join(t.TempDir(), "selected.zip")
	writeFixtureZIPMethod(t, original, manifest, boot, zip.Store)

	file, err := os.OpenFile(original, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	work := t.TempDir()
	descriptor := fmt.Sprintf("%d:%d", os.Getpid(), file.Fd())
	if err := unpackDescriptor(work, descriptor); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(work, "raw", "boot.img")
	if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, boot) {
		t.Fatalf("direct ZIP descriptor did not produce boot.img: %v", err)
	}
	for _, staged := range []string{"ota.zip", "payload.bin"} {
		if _, err := os.Stat(filepath.Join(work, staged)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("unexpected temporary copy %s: %v", staged, err)
		}
	}

	z, err := zip.OpenReader(original)
	if err != nil {
		t.Fatal(err)
	}
	offset, err := z.File[0].DataOffset()
	z.Close()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.WriteAt([]byte{0}, offset+int64(24+len(manifest))); err != nil {
		t.Fatal(err)
	}
	if err := unpackDescriptor(t.TempDir(), descriptor); !errors.Is(err, zip.ErrChecksum) {
		t.Fatalf("invalid CRC accepted or was not reported: %v", err)
	}
}

func TestNonSeekableZIPDescriptorFallback(t *testing.T) {
	pipe, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer pipe.Close()
	defer writer.Close()
	if err := unpackDescriptor(t.TempDir(), fmt.Sprintf("%d:%d", os.Getpid(), pipe.Fd())); err != nil {
		t.Fatalf("nonseekable ZIP did not request fallback: %v", err)
	}
}
