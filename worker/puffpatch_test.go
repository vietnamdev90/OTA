//go:build cgo

package main

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestAOSPPuffDiff(t *testing.T) {
	load := func(name string) []byte {
		t.Helper()
		data, err := os.ReadFile(filepath.Join("testdata", "puffin", name+".bin"))
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	source, target, patch := load("source"), load("target"), load("patch")
	var result bytes.Buffer
	if err := applyPuffDiff(bytes.NewReader(patch), int64(len(patch)), bytes.NewReader(source), int64(len(source)), &result, int64(len(target))); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(result.Bytes(), target) {
		t.Fatalf("PUFFDIFF output differs: %x", result.Bytes())
	}
}
