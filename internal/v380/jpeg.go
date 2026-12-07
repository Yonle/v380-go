package v380

import (
	"bytes"
	"fmt"
)

var jpegSOI = []byte{0xff, 0xd8}
var jpegEOI = []byte{0xff, 0xd9}

// normalizeJPEG validates the JPEG start marker and trims bytes after the first
// EOI marker. Some V380 firmware pads the final media fragment, so EOI is not
// guaranteed to be the final two bytes of the assembled payload.
func normalizeJPEG(frame []byte) ([]byte, int, error) {
	if len(frame) < 4 {
		return nil, 0, fmt.Errorf("frame too short: %d bytes", len(frame))
	}
	if !bytes.HasPrefix(frame, jpegSOI) {
		return nil, 0, fmt.Errorf("missing SOI marker")
	}

	relativeEOI := bytes.Index(frame[len(jpegSOI):], jpegEOI)
	if relativeEOI < 0 {
		return nil, 0, fmt.Errorf("missing EOI marker")
	}
	end := len(jpegSOI) + relativeEOI + len(jpegEOI)
	return frame[:end], len(frame) - end, nil
}
