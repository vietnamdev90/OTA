package xzdecode

import (
	"bytes"
	"encoding/binary"
	"io"
	"testing"

	"github.com/ulikunitz/xz"
)

func compressedFixture(t testing.TB, size int) ([]byte, []byte) {
	t.Helper()
	page := bytes.Repeat([]byte("Android sparse partition data"), 160)
	plain := make([]byte, 0, size+len(page))
	for len(plain) < size {
		binary.LittleEndian.PutUint32(page, uint32(len(plain)))
		plain = append(plain, page...)
	}
	var zipped bytes.Buffer
	w, err := xz.NewWriter(&zipped)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(plain); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return plain, zipped.Bytes()
}

func TestDecodeAndDetectTruncatedOrTrailingData(t *testing.T) {
	want, zipped := compressedFixture(t, 512<<10)
	for _, sample := range []struct {
		name string
		data []byte
		good bool
	}{
		{"valid", zipped, true},
		{"truncated", zipped[:len(zipped)-8], false},
		{"trailing", append(append([]byte(nil), zipped...), 1), false},
	} {
		t.Run(sample.name, func(t *testing.T) {
			r, err := Open(bytes.NewReader(sample.data))
			if err != nil {
				if sample.good {
					t.Fatal(err)
				}
				return
			}
			defer r.Close()
			got, err := io.ReadAll(r)
			if sample.good && (err != nil || !bytes.Equal(got, want)) {
				t.Fatalf("valid data decoded incorrectly: %v", err)
			}
			if !sample.good && err == nil {
				t.Fatal("damaged XZ accepted")
			}
		})
	}
}

func BenchmarkXZDecode(b *testing.B) {
	plain, zipped := compressedFixture(b, 16<<20)
	buffer := make([]byte, 1<<20)
	w := struct{ io.Writer }{io.Discard}
	b.SetBytes(int64(len(plain)))
	b.ResetTimer()
	for range b.N {
		r, err := Open(bytes.NewReader(zipped))
		if err != nil {
			b.Fatal(err)
		}
		if _, err := io.CopyBuffer(w, r, buffer); err != nil {
			r.Close()
			b.Fatal(err)
		}
		if err := r.Close(); err != nil {
			b.Fatal(err)
		}
	}
}
