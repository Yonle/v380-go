package v380

import (
	"bytes"
	"testing"
)

func TestNormalizeJPEGTrimsTrailingPadding(t *testing.T) {
	frame := []byte{0xff, 0xd8, 0xff, 0xdb, 0x01, 0x02, 0xff, 0xd9, 0x00, 0x00, 0x7f}
	got, trimmed, err := normalizeJPEG(frame)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, frame[:8]) {
		t.Fatalf("normalized JPEG=%x, want %x", got, frame[:8])
	}
	if trimmed != 3 {
		t.Fatalf("trimmed=%d, want 3", trimmed)
	}
}

func TestNormalizeJPEGRejectsMissingSOI(t *testing.T) {
	if _, _, err := normalizeJPEG([]byte{0, 0, 0xff, 0xd9}); err == nil {
		t.Fatal("expected missing SOI error")
	}
}

func TestNormalizeJPEGRejectsMissingEOI(t *testing.T) {
	if _, _, err := normalizeJPEG([]byte{0xff, 0xd8, 1, 2, 3, 4}); err == nil {
		t.Fatal("expected missing EOI error")
	}
}
