package v380

import (
	"encoding/binary"
	"fmt"
	"time"
)

const (
	cmdAuthRequest     = 1167
	cmdAuthResponse    = 1168
	cmdSessionRequest  = 377
	cmdSessionResponse = 477
	cmdStreamLogin     = 301
	cmdStartStream     = 303
	cmdStartMedia      = 0x2101
	cmdFlowAck         = 0x138D
	cmdHeartbeat       = 188
	fragmentMagic      = 0x7F
)

func putU16(b []byte, off int, v uint16) { binary.LittleEndian.PutUint16(b[off:off+2], v) }
func putU32(b []byte, off int, v uint32) { binary.LittleEndian.PutUint32(b[off:off+4], v) }
func putU64(b []byte, off int, v uint64) { binary.LittleEndian.PutUint64(b[off:off+8], v) }
func getU16(b []byte, off int) uint16    { return binary.LittleEndian.Uint16(b[off : off+2]) }
func getU32(b []byte, off int) uint32    { return binary.LittleEndian.Uint32(b[off : off+4]) }
func getU64(b []byte, off int) uint64    { return binary.LittleEndian.Uint64(b[off : off+8]) }

func buildAuthRequest(deviceID uint32, username string, encryptedPassword []byte) []byte {
	p := make([]byte, 520)
	putU32(p, 0, cmdAuthRequest)
	putU32(p, 4, 120)
	p[8] = 31
	putU32(p, 9, 10)
	putU32(p, 13, deviceID)
	timestamp := time.Now().Format("2006-01-02 15:04:05")
	copy(p[17:37], timestamp)
	user := asciiBytes(username)
	copy(p[49:81], user[:min(len(user), 32)])
	copy(p[81:145], encryptedPassword[:min(len(encryptedPassword), 64)])
	return p
}

func buildStreamLogin(deviceID, ticket uint32) []byte {
	p := make([]byte, 256)
	putU32(p, 0, cmdStreamLogin)
	putU32(p, 4, deviceID)
	putU32(p, 8, 0)
	putU16(p, 12, 20)
	putU32(p, 14, ticket)

	// stream param
	// 22: Audio toggle (0x1000->OFF; 0x1001->ON). The same as what 0x2101 (cmdStartMedia) accepts
	// 26: Video quality toggle (0->LO; 1->HI; <none>->LO)
	// based from PCAP observation
	putU32(p, 22, 0x1001) // enable audio
	putU32(p, 26, 1)      // highest video quality

	// Observed fixed bytes in command 301 captures.
	// Their meaning is still unknown.
	copy(p[30:33], []byte{0x01, 0x01, 0x01})
	return p
}

func buildStartStream() ([]byte, []byte) {
	start := make([]byte, 256)
	putU32(start, 0, cmdStartStream)
	putU16(start, 4, 0x3001)

	media := make([]byte, 16)
	putU32(media, 0, cmdStartMedia)
	putU32(media, 8, 0x1001) // 0x1000: video only; 0x1001: with audio
	return start, media
}

func buildHeartbeat() []byte {
	p := make([]byte, 16)
	putU32(p, 0, cmdHeartbeat)
	return p
}

func buildSessionRequest(deviceID, ticket uint32) []byte {
	p := make([]byte, 256)
	putU32(p, 0, cmdSessionRequest)
	putU32(p, 4, deviceID)
	putU32(p, 8, ticket)
	return p
}

func parseSessionResponse(p []byte) error {
	if len(p) < 8 {
		return fmt.Errorf("session response too short: %d bytes", len(p))
	}
	if got := getU32(p, 0); got != cmdSessionResponse {
		return fmt.Errorf("unexpected session response command %d", got)
	}

	result := getU32(p, 4)
	if result != 1001 {
		return fmt.Errorf("unexpected session response result %d", result)
	}
	return nil
}

type authResponse struct {
	Ticket        uint32
	SessionID     uint32
	DeviceVersion byte
	ResultValue   uint32
}

func parseAuthResponse(p []byte) (authResponse, error) {
	if len(p) < 256 {
		return authResponse{}, fmt.Errorf("auth response too short: got %d bytes, need 256", len(p))
	}
	if getU32(p, 0) != cmdAuthResponse {
		return authResponse{}, fmt.Errorf("unexpected auth response command %d", getU32(p, 0))
	}
	result := getU32(p, 4)
	if result != 1001 {
		switch result {
		case 1011:
			return authResponse{}, fmt.Errorf("invalid username (result %d)", result)
		case 1012:
			return authResponse{}, fmt.Errorf("invalid password (result %d)", result)
		case 1018:
			return authResponse{}, fmt.Errorf("invalid device ID (result %d)", result)
		default:
			return authResponse{}, fmt.Errorf("login rejected (result %d)", result)
		}
	}
	return authResponse{
		ResultValue:   getU32(p, 8),
		DeviceVersion: p[12],
		Ticket:        getU32(p, 13),
		SessionID:     getU32(p, 17),
	}, nil
}

type streamLoginResponse struct {
	CommunicationVersion uint16
	Width                int
	Height               int
	MaxPacketSize        uint32
	AudioFrequency       byte
	AudioBits            byte
	AudioChannels        byte
}

func checkStreamLoginResult(result int32) error {
	if result == -11 || result == -12 {
		return fmt.Errorf("stream login rejected: result=%d", result)
	}
	return nil
}

func parseStreamLoginResponse(p []byte) (streamLoginResponse, error) {
	if len(p) < 8 {
		return streamLoginResponse{}, fmt.Errorf("stream login response too short: %d bytes", len(p))
	}
	if getU32(p, 0) != 401 {
		return streamLoginResponse{}, fmt.Errorf("unexpected stream login response command %d", getU32(p, 0))
	}
	if err := checkStreamLoginResult(int32(getU32(p, 4))); err != nil {
		return streamLoginResponse{}, err
	}

	r := streamLoginResponse{Width: 1280, Height: 720}
	if len(p) >= 25 {
		r.CommunicationVersion = getU16(p, 8)
		if w := getU32(p, 10); w > 0 && w <= 16384 {
			r.Width = int(w)
		}
		if h := getU32(p, 14); h > 0 && h <= 16384 {
			r.Height = int(h)
		}
		r.MaxPacketSize = getU32(p, 18)
		r.AudioFrequency, r.AudioBits, r.AudioChannels = p[22], p[23], p[24]
	}
	return r, nil
}

type FragmentHeader struct {
	Type   byte
	Total  uint16
	Index  uint16
	Length uint16
}

func parseFragmentHeader(p []byte) (FragmentHeader, error) {
	if len(p) != 12 {
		return FragmentHeader{}, fmt.Errorf("fragment header must be 12 bytes")
	}
	if p[0] != fragmentMagic {
		return FragmentHeader{}, fmt.Errorf("bad fragment magic 0x%02x", p[0])
	}
	h := FragmentHeader{Type: p[1], Total: getU16(p, 3), Index: getU16(p, 5), Length: getU16(p, 7)}
	if h.Total == 0 || h.Index >= h.Total || h.Length == 0 || h.Length > 20000 {
		return FragmentHeader{}, fmt.Errorf("invalid fragment: type=0x%02x total=%d index=%d len=%d", h.Type, h.Total, h.Index, h.Length)
	}
	return h, nil
}

type MediaFrame struct {
	RawType   byte
	FrameID   uint32
	FrameType uint16
	FrameRate uint16
	Timestamp uint64
	Payload   []byte
}

func parseMediaFrame(rawType byte, assembled []byte) (MediaFrame, error) {
	if len(assembled) < 16 {
		return MediaFrame{}, fmt.Errorf("assembled media frame shorter than inner header: %d", len(assembled))
	}
	return MediaFrame{
		RawType:   rawType,
		FrameID:   getU32(assembled, 0),
		FrameType: getU16(assembled, 4),
		FrameRate: getU16(assembled, 6),
		Timestamp: getU64(assembled, 8),
		Payload:   append([]byte(nil), assembled[16:]...),
	}, nil
}
