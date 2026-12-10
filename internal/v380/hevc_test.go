package v380

import "testing"

type bitWriter struct{ bits []byte }

func (w *bitWriter) put(v uint64, n int) {
	for i := n - 1; i >= 0; i-- {
		w.bits = append(w.bits, byte((v>>uint(i))&1))
	}
}
func (w *bitWriter) ue(v uint64) {
	code := v + 1
	width := 0
	for x := code; x > 0; x >>= 1 {
		width++
	}
	for i := 0; i < width-1; i++ {
		w.bits = append(w.bits, 0)
	}
	for i := width - 1; i >= 0; i-- {
		w.bits = append(w.bits, byte((code>>uint(i))&1))
	}
}
func (w *bitWriter) bytes() []byte {
	w.bits = append(w.bits, 1)
	for len(w.bits)%8 != 0 {
		w.bits = append(w.bits, 0)
	}
	out := make([]byte, len(w.bits)/8)
	for i, b := range w.bits {
		out[i/8] |= b << uint(7-i%8)
	}
	return out
}
func TestBuildHEVCCodecPrivate(t *testing.T) {
	var w bitWriter
	w.put(0, 4) // VPS id
	w.put(0, 3) // max sublayers minus one
	w.put(1, 1) // temporal nesting
	w.put(0, 2)
	w.put(0, 1)
	w.put(1, 5) // profile space, tier, profile IDC
	w.put(0x60000000, 32)
	w.put(0, 48)
	w.put(120, 8)
	w.ue(0) // SPS id
	w.ue(1) // chroma format
	w.ue(1280)
	w.ue(720)
	w.put(0, 1) // no conformance window
	w.ue(0)
	w.ue(0) // 8-bit luma/chroma
	sps := append([]byte{0x42, 0x01}, w.bytes()...)
	vps := []byte{0x40, 0x01, 0x80}
	pps := []byte{0x44, 0x01, 0x80}
	hvcC, err := buildHEVCCodecPrivate(vps, sps, pps)
	if err != nil {
		t.Fatal(err)
	}
	if len(hvcC) < 23 || hvcC[0] != 1 {
		t.Fatalf("bad hvcC header: %x", hvcC)
	}
	if hvcC[1]&0x1f != 1 || hvcC[12] != 120 {
		t.Fatalf("unexpected profile/level: %x", hvcC[:13])
	}
	if hvcC[22] != 3 {
		t.Fatalf("expected 3 parameter arrays, got %d", hvcC[22])
	}
	if hvcC[21]&3 != 3 {
		t.Fatalf("expected four-byte NAL lengths, byte 21=%02x", hvcC[21])
	}
}
func TestIsHEVCKeyframe(t *testing.T) {
	for _, typ := range []byte{16, 17, 18, 19, 20, 21} {
		if !isHEVCKeyframe([][]byte{{typ << 1, 1}}) {
			t.Fatalf("NAL type %d not recognized as keyframe", typ)
		}
	}
	if isHEVCKeyframe([][]byte{{(byte(1) << 1), 1}}) {
		t.Fatal("non-IRAP NAL recognized as keyframe")
	}
}
