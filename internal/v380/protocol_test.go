package v380

import (
	"bytes"
	"encoding/binary"
	"testing"
)

func TestBuildAuthRequestLANLayout(t *testing.T) {
	pw := bytes.Repeat([]byte{0x5a}, 64)
	p := buildAuthRequest(0x12345678, "camera-user", pw)
	if len(p) != 520 {
		t.Fatalf("request length=%d", len(p))
	}
	if got := binary.LittleEndian.Uint32(p[0:4]); got != 1167 {
		t.Fatalf("command=%d", got)
	}
	if got := binary.LittleEndian.Uint32(p[4:8]); got != 120 {
		t.Fatalf("unknown1=%d", got)
	}
	if p[8] != 31 {
		t.Fatalf("version byte=%d", p[8])
	}
	if got := binary.LittleEndian.Uint32(p[9:13]); got != 10 {
		t.Fatalf("unknown3=%d", got)
	}
	if got := binary.LittleEndian.Uint32(p[13:17]); got != 0x12345678 {
		t.Fatalf("device ID=%x", got)
	}
	if string(bytes.TrimRight(p[49:81], "\x00")) != "camera-user" {
		t.Fatalf("username field=%q", p[49:81])
	}
	if !bytes.Equal(p[81:145], pw) {
		t.Fatal("password field was not copied at offset 81")
	}
}

func TestParseAuthResponse(t *testing.T) {
	p := make([]byte, 256)
	binary.LittleEndian.PutUint32(p[0:4], 1168)
	binary.LittleEndian.PutUint32(p[4:8], 1001)
	binary.LittleEndian.PutUint32(p[8:12], 0xaabbccdd)
	p[12] = 31
	binary.LittleEndian.PutUint32(p[13:17], 0x11223344)
	binary.LittleEndian.PutUint32(p[17:21], 0x55667788)
	r, err := parseAuthResponse(p)
	if err != nil {
		t.Fatal(err)
	}
	if r.Ticket != 0x11223344 || r.SessionID != 0x55667788 || r.DeviceVersion != 31 || r.ResultValue != 0xaabbccdd {
		t.Fatalf("unexpected parsed auth response: %+v", r)
	}
}

func TestFragmentAssemblerInOrder(t *testing.T) {
	a := newFragmentAssembler()
	first := FragmentHeader{Type: 0x09, Total: 2, Index: 0, Length: 3}
	second := FragmentHeader{Type: 0x09, Total: 2, Index: 1, Length: 2}
	if _, done, err := a.push(first, []byte{1, 2, 3}); err != nil || done {
		t.Fatalf("first fragment: done=%v err=%v", done, err)
	}
	got, done, err := a.push(second, []byte{4, 5})
	if err != nil || !done {
		t.Fatalf("second fragment: done=%v err=%v", done, err)
	}
	if !bytes.Equal(got, []byte{1, 2, 3, 4, 5}) {
		t.Fatalf("assembled=%v", got)
	}
}

func TestPasswordPayloadShape(t *testing.T) {
	p, err := makePassword("demo-password")
	if err != nil {
		t.Fatal(err)
	}
	if len(p) != 64 {
		t.Fatalf("password payload length=%d", len(p))
	}
	for _, b := range p[:16] {
		if !bytes.ContainsRune([]byte(passwordAlphabet), rune(b)) {
			t.Fatalf("random key contains non-alphanumeric byte %q", b)
		}
	}
}

func TestBuildStreamLoginLANLayout(t *testing.T) {
	p := buildStreamLogin(0x12345678, 0xaabbccdd)
	if len(p) != 256 {
		t.Fatalf("stream login length=%d", len(p))
	}

	if getU32(p, 0) != 301 ||
		getU32(p, 4) != 0x12345678 ||
		getU32(p, 8) != 0 ||
		getU16(p, 12) != 20 ||
		getU32(p, 14) != 0xaabbccdd ||
		getU32(p, 22) != 0x1001 ||
		getU32(p, 26) != 1 {
		t.Fatalf("stream login command layout mismatch: %x", p[:33])
	}

	if !bytes.Equal(p[30:33], []byte{0x01, 0x01, 0x01}) {
		t.Fatalf("stream login bytes 30-32 = %x, want 010101", p[30:33])
	}
}

func TestBuildStartStream(t *testing.T) {
	start, media := buildStartStream()
	if len(start) != 256 || getU32(start, 0) != 303 || getU16(start, 4) != 0x3001 {
		t.Fatal("bad 303 request")
	}
	if len(media) != 16 ||
		getU32(media, 0) != 0x2101 ||
		getU32(media, 8) != 0x1001 {
		t.Fatal("bad 0x2101 request")
	}
}

func TestControlPayloadCopies(t *testing.T) {
	p, err := ControlPayload("ptz-up")
	if err != nil {
		t.Fatal(err)
	}
	p[0] = 0
	again, err := ControlPayload("ptz-up")
	if err != nil {
		t.Fatal(err)
	}
	if again[0] != 0xaa {
		t.Fatal("caller mutated shared control payload")
	}
}
