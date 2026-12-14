package main

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/andybalholm/brotli"
	"otaslot/worker/lz4codec"
)

func brotliBytes(data []byte) []byte {
	var out bytes.Buffer
	w := brotli.NewWriter(&out)
	_, _ = w.Write(data)
	_ = w.Close()
	return out.Bytes()
}

func makeBSDiff(diff, extra []byte) []byte {
	var entry [24]byte
	binary.LittleEndian.PutUint64(entry[:8], uint64(len(diff)))
	binary.LittleEndian.PutUint64(entry[8:16], uint64(len(extra)))
	ctrl, delta, more := brotliBytes(entry[:]), brotliBytes(diff), brotliBytes(extra)
	header := make([]byte, 32)
	copy(header, []byte{'B', 'S', 'D', 'F', '2', 2, 2, 2})
	binary.LittleEndian.PutUint64(header[8:16], uint64(len(ctrl)))
	binary.LittleEndian.PutUint64(header[16:24], uint64(len(delta)))
	binary.LittleEndian.PutUint64(header[24:32], uint64(len(diff)+len(extra)))
	return append(append(append(header, ctrl...), delta...), more...)
}

func partitionInfo(image []byte) []byte {
	sum := sha256.Sum256(image)
	return fieldBytes(fieldInt(nil, 1, uint64(len(image))), 2, sum[:])
}

func operationWithSource(op []byte, start uint64, data []byte) []byte {
	src := fieldInt(fieldInt(nil, 1, start), 2, 1)
	op = fieldBytes(op, 4, src)
	sum := sha256.Sum256(data)
	return fieldBytes(op, 9, sum[:])
}

func writeFixtureZIP(t *testing.T, dir string, manifest, blobs []byte) {
	t.Helper()
	writeFixtureZIPMethod(t, filepath.Join(dir, "ota.zip"), manifest, blobs, zip.Deflate)
}

func writeFixtureZIPMethod(t *testing.T, path string, manifest, blobs []byte, method uint16) {
	t.Helper()
	output, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	z := zip.NewWriter(output)
	p, err := z.CreateHeader(&zip.FileHeader{Name: "payload.bin", Method: method})
	if err != nil {
		t.Fatal(err)
	}
	header := make([]byte, 24)
	copy(header, "CrAU")
	binary.BigEndian.PutUint64(header[4:12], 2)
	binary.BigEndian.PutUint64(header[12:20], uint64(len(manifest)))
	for _, data := range [][]byte{header, manifest, blobs} {
		if _, err := p.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	if err := errors.Join(z.Close(), output.Close()); err != nil {
		t.Fatal(err)
	}
}

func TestIncrementalPayloadFromBase(t *testing.T) {
	systemOld := append(bytes.Repeat([]byte{0x21}, 4096), bytes.Repeat([]byte{0x33}, 4096)...)
	systemNew := append(bytes.Repeat([]byte{0x33}, 4096), bytes.Repeat([]byte{0x28}, 4096)...)
	patch := makeBSDiff(bytes.Repeat([]byte{7}, 3072), systemNew[4096+3072:])
	image := fieldBytes(nil, 1, []byte("system"))
	image = fieldBytes(image, 6, partitionInfo(systemOld))
	image = fieldBytes(image, 7, partitionInfo(systemNew))
	image = fieldBytes(image, 8, operationWithSource(testOp(opBrotliBSDiff, 0, uint64(len(patch)), 1, patch), 0, systemOld[:4096]))
	image = fieldBytes(image, 8, operationWithSource(testOp(opSourceCopy, 0, 0, 0, nil), 1, systemOld[4096:]))
	boot := bytes.Repeat([]byte{0x32}, 4096)
	independent := fieldBytes(nil, 1, []byte("boot"))
	independent = fieldBytes(independent, 6, partitionInfo(bytes.Repeat([]byte{0xff}, 4096)))
	independent = fieldBytes(independent, 7, partitionInfo(boot))
	independent = fieldBytes(independent, 8, testOp(opReplace, uint64(len(patch)), uint64(len(boot)), 0, boot))
	manifest := fieldInt(fieldInt(nil, 3, 4096), 12, 9)
	manifest = fieldBytes(fieldBytes(manifest, 13, independent), 13, image)

	for _, correct := range []bool{true, false} {
		t.Run(fmt.Sprintf("ROM nguồn hợp lệ=%t", correct), func(t *testing.T) {
			dir := t.TempDir()
			writeFixtureZIP(t, dir, manifest, append(patch, boot...))
			calls := 0
			err := unpackWithBase(dir, func(img imageDescription) (imageBase, error) {
				calls++
				if img.name != "system" {
					t.Fatalf("independent image unexpectedly used the base: %s", img.name)
				}
				original := append([]byte(nil), systemOld...)
				if !correct {
					original[0] ^= 1
				}
				return imageBase{bytes.NewReader(original), io.NopCloser(bytes.NewReader(nil)), int64(len(original))}, nil
			})
			if calls != 1 {
				t.Fatalf("opened base %d times", calls)
			}
			if !correct {
				if err == nil || !strings.Contains(err.Error(), "khác bản ROM gốc") {
					t.Fatalf("wrong base accepted or generic failure: %v", err)
				}
				if _, err := os.Stat(filepath.Join(dir, "raw")); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("incomplete images exposed after failed base validation: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			got, err := rawImages(dir)
			if err != nil || len(got) != 2 {
				t.Fatalf("expected only the two partitions present in payload, got %v: %v", got, err)
			}
			for name, want := range map[string][]byte{"system": systemNew, "boot": boot} {
				data, err := os.ReadFile(filepath.Join(dir, "raw", name+".img"))
				if err != nil || !bytes.Equal(data, want) {
					t.Fatalf("incorrect %s output: %v", name, err)
				}
			}
		})
	}
}

func TestVerityTreeAndFEC(t *testing.T) {
	const block = 4096
	file, err := os.CreateTemp(t.TempDir(), "image-*.img")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if err := file.Truncate(6 * block); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		if _, err := file.WriteAt(bytes.Repeat([]byte{byte(17 + i)}, block), int64(i*block)); err != nil {
			t.Fatal(err)
		}
	}
	verity := verityInfo{
		hashData:  imageExtent{0, 3},
		hashTree:  imageExtent{3, 1},
		fecData:   imageExtent{0, 4},
		fec:       imageExtent{4, 2},
		roots:     2,
		algorithm: "sha256",
		salt:      []byte("fixture"),
	}
	if err := verity.validate(block, 6*block); err != nil {
		t.Fatal(err)
	}
	if err := verity.generate(file, block); err != nil {
		t.Fatal(err)
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(file)
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(got[3*block:])
	const want = "a874bd6f9e2d4dbaa22f8fd6c2755291f909276727b4abd7b2c52b3058de8873"
	if fmt.Sprintf("%x", digest) != want {
		t.Fatalf("generated SHA-256: %x, expected %s", digest, want)
	}
}

func TestLZ4IncrementalPatch(t *testing.T) {
	encoder, err := lz4codec.NewEncoder(1, 0)
	if err != nil {
		t.Skip("LZ4 requires cgo")
	}
	defer encoder.Close()
	const plainSize, csize = 2048, 256
	old := bytes.Repeat([]byte("A"), plainSize)
	newBytes := bytes.Repeat([]byte("B"), plainSize)
	compress := func(data []byte) []byte {
		encoded := make([]byte, csize)
		n, err := encoder.Encode(data, encoded)
		if err != nil {
			t.Fatal(err)
		}
		copy(encoded[len(encoded)-n:], encoded[:n])
		clear(encoded[:len(encoded)-n])
		return encoded
	}
	encodedOld, want := compress(old), compress(newBytes)
	cluster := fieldInt(fieldInt(nil, 2, plainSize), 3, csize)
	layout := fieldBytes(nil, 1, fieldInt(nil, 1, 1))
	layout = fieldInt(fieldBytes(layout, 2, cluster), 3, 1)
	header := fieldBytes(fieldBytes(nil, 1, layout), 2, layout)
	patch := make([]byte, 16)
	copy(patch, "LZ4DIFF")
	binary.BigEndian.PutUint32(patch[7:11], 1)
	binary.BigEndian.PutUint32(patch[11:15], uint32(len(header)))
	patch = append(append(patch, header...), makeBSDiff(bytes.Repeat([]byte{1}, plainSize), nil)...)
	var out bytes.Buffer
	if err := applyLZ4Diff(bytes.NewReader(patch), int64(len(patch)), bytes.NewReader(encodedOld), csize, &out, csize); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(want, out.Bytes()) {
		t.Fatal("incorrect recompressed EROFS block")
	}
}
