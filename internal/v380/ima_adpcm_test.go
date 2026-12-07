package v380

import (
	"encoding/binary"
	"testing"
)

func TestDecodeIMAADPCMBlockLowNibbleFirst(t *testing.T) {
	// Predictor=0, step index=0, reserved=0, compressed byte=0x71.
	// Low nibble 1 produces 1; high nibble 7 then produces 12.
	got, err := decodeIMAADPCMBlock([]byte{0x00, 0x00, 0x00, 0x00, 0x71})
	if err != nil {
		t.Fatal(err)
	}

	if len(got) != 6 {
		t.Fatalf("PCM length=%d, want 6", len(got))
	}
	want := []int16{0, 1, 12}
	for i, expected := range want {
		actual := int16(binary.LittleEndian.Uint16(got[i*2 : i*2+2]))
		if actual != expected {
			t.Errorf("sample %d=%d, want %d", i, actual, expected)
		}
	}
}

func TestDecodeIMAADPCMBlockRejectsInvalidHeader(t *testing.T) {
	if _, err := decodeIMAADPCMBlock([]byte{0, 0, 0}); err == nil {
		t.Fatal("expected short block error")
	}
	if _, err := decodeIMAADPCMBlock([]byte{0, 0, 89, 0}); err == nil {
		t.Fatal("expected invalid step-index error")
	}
}

func TestDecodeIMAADPCMBlockPacketSampleCount(t *testing.T) {
	// A 256-byte decrypted payload has a 4-byte header and 252 compressed bytes.
	pcm, err := decodeIMAADPCMBlock(make([]byte, 256))
	if err != nil {
		t.Fatal(err)
	}
	if got, want := len(pcm)/2, 505; got != want {
		t.Fatalf("decoded samples=%d, want %d", got, want)
	}
}
