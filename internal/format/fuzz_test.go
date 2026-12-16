package format_test

import (
	"testing"

	"github.com/zystem/godepot/internal/format"
)

// FuzzParseRange: whatever a client puts in the Range header, an accepted range lies inside the body, and a whole body is from 0 to size-1.
func FuzzParseRange(f *testing.F) {
	for _, h := range []string{"", "bytes=0-", "bytes=0-9", "bytes=-5", "bytes=5-2", "bytes=1-2,4-5", "bytes=-0", "bytes=9223372036854775807-", "items=1-2", "bytes=a-b", "bytes=--1"} {
		f.Add(h, int64(10))
	}
	f.Add("bytes=0-", int64(0))
	f.Fuzz(func(t *testing.T, h string, size int64) {
		if size < 0 {
			return
		}
		from, to, partial, ok := format.ParseRange(h, size)
		if !ok || size == 0 {
			return
		}
		if from < 0 || from > to || to >= size {
			t.Fatalf("Range %q over %d bytes gave %d-%d", h, size, from, to)
		}
		if !partial && (from != 0 || to != size-1) {
			t.Fatalf("Range %q over %d bytes: a whole body is %d-%d", h, size, from, to)
		}
	})
}
