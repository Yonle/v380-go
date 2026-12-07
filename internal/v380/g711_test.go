package v380

import (
	"encoding/binary"
	"testing"
)

func TestDecodeG711ALawToS16LE(t *testing.T) {
	got := decodeG711ALaw([]byte{0xD5, 0x55, 0xAA, 0x2A})
	want := []int16{8, -8, 32256, -32256}

	if len(got) != len(want)*2 {
		t.Fatalf("decoded length=%d, want %d", len(got), len(want)*2)
	}
	for i, expected := range want {
		actual := int16(binary.LittleEndian.Uint16(got[i*2 : i*2+2]))
		if actual != expected {
			t.Errorf("sample %d=%d, want %d", i, actual, expected)
		}
	}
}
