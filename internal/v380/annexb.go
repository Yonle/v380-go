package v380

import (
	"encoding/binary"
	"errors"
)

var errNoAnnexB = errors.New("no Annex-B start code found")

func splitAnnexB(b []byte) ([][]byte, error) {
	var starts []int
	for i := 0; i+3 <= len(b); {
		if i+4 <= len(b) && b[i] == 0 && b[i+1] == 0 && b[i+2] == 0 && b[i+3] == 1 {
			starts = append(starts, i)
			i += 4
			continue
		}
		if b[i] == 0 && b[i+1] == 0 && b[i+2] == 1 {
			starts = append(starts, i)
			i += 3
			continue
		}
		i++
	}
	if len(starts) == 0 {
		return nil, errNoAnnexB
	}
	if starts[0] > 16 {
		return nil, errors.New("Annex-B start code not found within the first 16 bytes")
	}
	nals := make([][]byte, 0, len(starts))
	for i, start := range starts {
		headerLen := 3
		if start+4 <= len(b) && b[start+2] == 0 && b[start+3] == 1 {
			headerLen = 4
		}
		begin := start + headerLen
		end := len(b)
		if i+1 < len(starts) {
			end = starts[i+1]
		}
		for end > begin && b[end-1] == 0 {
			end--
		}
		if end > begin {
			nals = append(nals, b[begin:end])
		}
	}
	if len(nals) == 0 {
		return nil, errNoAnnexB
	}
	return nals, nil
}

func h264ParameterSets(nals [][]byte) (sps, pps []byte) {
	for _, n := range nals {
		if len(n) == 0 {
			continue
		}
		switch n[0] & 0x1f {
		case 7:
			if sps == nil {
				sps = append([]byte(nil), n...)
			}
		case 8:
			if pps == nil {
				pps = append([]byte(nil), n...)
			}
		}
	}
	return
}

func makeAVCC(sps, pps []byte) []byte {
	if len(sps) < 4 || len(pps) == 0 || len(sps) > 65535 || len(pps) > 65535 {
		return nil
	}
	out := []byte{1, sps[1], sps[2], sps[3], 0xff, 0xe1}
	var size [2]byte
	binary.BigEndian.PutUint16(size[:], uint16(len(sps)))
	out = append(out, size[:]...)
	out = append(out, sps...)
	out = append(out, 1)
	binary.BigEndian.PutUint16(size[:], uint16(len(pps)))
	out = append(out, size[:]...)
	out = append(out, pps...)
	return out
}

func annexBToAVCC(nals [][]byte) []byte {
	return annexBToLengthPrefixed(nals)
}

// annexBToLengthPrefixed converts Annex-B NAL units to four-byte length-prefixed
// samples. AVC and HEVC use the same sample framing in Matroska.
func annexBToLengthPrefixed(nals [][]byte) []byte {
	var out []byte
	var size [4]byte
	for _, n := range nals {
		if len(n) == 0 {
			continue
		}
		binary.BigEndian.PutUint32(size[:], uint32(len(n)))
		out = append(out, size[:]...)
		out = append(out, n...)
	}
	return out
}

func isH264Keyframe(nals [][]byte) bool {
	for _, n := range nals {
		if len(n) > 0 && n[0]&0x1f == 5 {
			return true
		}
	}
	return false
}
