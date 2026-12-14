package main

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"strings"
	"testing"
)

func putSuperGeometry(image []byte, offset int, metadataSize, metadataSlots uint32) {
	geometry := image[offset : offset+52]
	clear(geometry)
	little.PutUint32(geometry[:4], 0x616c4467)
	little.PutUint32(geometry[4:8], uint32(len(geometry)))
	little.PutUint32(geometry[40:44], metadataSize)
	little.PutUint32(geometry[44:48], metadataSlots)
	little.PutUint32(geometry[48:52], 4096)
	sum := sha256.Sum256(geometry)
	copy(geometry[8:40], sum[:])
}

func TestSuperGeometryReadsBothBootSlots(t *testing.T) {
	const metadataSize = 65536
	const diskBytes = 2 << 20
	for _, slots := range []int{2, 3} {
		t.Run(fmt.Sprintf("%d_metadata_slots", slots), func(t *testing.T) {
			disk := make([]byte, diskBytes)
			putSuperGeometry(disk, superGeometryRegion, metadataSize, uint32(slots))
			putSuperGeometry(disk, 2*superGeometryRegion, metadataSize, uint32(slots))
			firstSector := uint64(superMetadataOffset+slots*metadataSize*2) / sectorSize

			for i, slot := range []string{"a", "b"} {
				name := "system_" + slot
				primary := superMetadataOffset + i*metadataSize
				backup := superMetadataOffset + (slots+i)*metadataSize
				copy(disk[primary:], metadataFixture(name, firstSector, firstSector+uint64(i+1)*16, diskBytes))
				copy(disk[backup:], metadataFixture(name, firstSector, firstSector+uint64(i+3)*16, diskBytes))
			}
			check := func(slot string, start uint64) {
				t.Helper()
				table, err := metadata(bytes.NewReader(disk), slot, diskBytes)
				if err != nil {
					t.Fatal(err)
				}
				entry, ok := table.Partitions["system_"+slot]
				if !ok || len(entry.Extents) != 1 || entry.Extents[0].Start != start {
					t.Fatalf("slot %s: read unexpected metadata %+v", slot, table)
				}
			}
			check("a", firstSector+16)
			check("b", firstSector+32)

			// Force the backup geometry and backup slot B table to be read.
			disk[superGeometryRegion+8] ^= 1
			disk[superMetadataOffset+metadataSize+12] ^= 1
			check("b", firstSector+64)
		})
	}
}

func TestSuperGeometryRejectsUnusableLayouts(t *testing.T) {
	const diskBytes = 2 << 20
	const metadataSize = 65536
	for _, test := range []struct {
		name        string
		size, slots uint32
		corrupt     bool
		message     string
	}{
		{"one metadata slot", metadataSize, 1, false, "cần tối thiểu 2"},
		{"oversized metadata region", 4 << 20, 0xffffffff, false, "vượt dung lượng super"},
		{"unaligned metadata size", 4097, 3, false, "Kích thước mỗi slot"},
		{"bad geometry checksum", metadataSize, 3, true, "SHA-256 geometry không khớp"},
	} {
		t.Run(test.name, func(t *testing.T) {
			disk := make([]byte, diskBytes)
			for _, offset := range []int{superGeometryRegion, 2 * superGeometryRegion} {
				putSuperGeometry(disk, offset, test.size, test.slots)
				if test.corrupt {
					disk[offset+8] ^= 1
				}
			}
			_, err := metadata(bytes.NewReader(disk), "b", diskBytes)
			if err == nil || !strings.Contains(err.Error(), test.message) {
				t.Fatalf("wanted %q, got %v", test.message, err)
			}
		})
	}
}
