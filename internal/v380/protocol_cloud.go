package v380

import (
	"encoding/binary"
	"fmt"
	"io"
)

type cloudMediaInfo struct {
	Width  int
	Height int
	Value  byte
}

func buildAuthRequest_cloud(
	deviceID uint32,
	port uint32,
	username string,
	encryptedPassword []byte,
) []byte {
	buf := make([]byte, 520)

	hostname := fmt.Sprintf("%d.nvdvr.net", deviceID)

	binary.LittleEndian.PutUint32(buf[0:4], 1167)
	binary.LittleEndian.PutUint32(buf[4:8], 1022)
	buf[8] = 31
	binary.LittleEndian.PutUint32(buf[9:13], 1)
	binary.LittleEndian.PutUint32(buf[13:17], deviceID)

	copy(buf[17:67], hostname)
	binary.LittleEndian.PutUint32(buf[67:71], port)
	copy(buf[71:103], username)
	copy(buf[103:167], encryptedPassword)

	return buf
}

func buildStreamLogin_cloud(
	deviceID uint32,
	port uint32,
	ticket []byte,
	sessionID []byte,
) []byte {
	buf := make([]byte, 256)

	hostname := fmt.Sprintf("%d.nvdvr.net", deviceID)

	binary.LittleEndian.PutUint32(buf[0:4], 301)
	binary.LittleEndian.PutUint32(buf[4:8], 1002)

	copy(buf[8:58], hostname)
	binary.LittleEndian.PutUint32(buf[58:62], port)
	binary.LittleEndian.PutUint32(buf[62:66], deviceID)
	copy(buf[66:70], ticket)
	copy(buf[70:74], sessionID)

	binary.LittleEndian.PutUint32(buf[74:78], 1)
	buf[78] = 20
	binary.LittleEndian.PutUint32(buf[79:83], 1)

	return buf
}

func checkStreamLoginResponse_cloud(resp []byte) error {
	if len(resp) < 8 {
		return io.ErrUnexpectedEOF
	}

	cmd := binary.LittleEndian.Uint32(resp[0:4])
	if cmd != 401 {
		return fmt.Errorf("unexpected stream login response: %d", cmd)
	}

	result := int32(binary.LittleEndian.Uint32(resp[4:8]))

	// Apply the same result-code validation as the existing LAN parser.
	// Do not parse bytes 8 onward as LAN metadata.
	return checkStreamLoginResult(result)
}

func parseCloudMediaInfo(p []byte) (cloudMediaInfo, error) {
	if len(p) != 12 {
		return cloudMediaInfo{}, fmt.Errorf(
			"invalid Cloud media info size: %d", len(p),
		)
	}

	if p[0] != 0x1f {
		return cloudMediaInfo{}, fmt.Errorf(
			"invalid Cloud media info marker: 0x%02x", p[0],
		)
	}

	width := int(getU16(p, 1))
	height := int(getU16(p, 3))

	if width == 0 || width > 16384 || height == 0 || height > 16384 {
		return cloudMediaInfo{}, fmt.Errorf(
			"invalid Cloud dimensions: %dx%d", width, height,
		)
	}

	return cloudMediaInfo{
		Width:  width,
		Height: height,
		Value:  p[5],
	}, nil
}
