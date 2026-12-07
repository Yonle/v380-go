package v380

import "encoding/binary"

// decodeG711ALaw converts G.711 A-law bytes into signed 16-bit LE PCM.
func decodeG711ALaw(src []byte) []byte {
	dst := make([]byte, len(src)*2)

	for i, b := range src {
		// A-law bit inversion.
		a := b ^ 0x55

		sample := int(a&0x0F) << 4
		segment := int((a & 0x70) >> 4)

		switch segment {
		case 0:
			sample += 8
		case 1:
			sample += 0x108
		default:
			sample += 0x108
			sample <<= segment - 1
		}

		if a&0x80 == 0 {
			sample = -sample
		}

		binary.LittleEndian.PutUint16(
			dst[i*2:i*2+2],
			uint16(int16(sample)),
		)
	}

	return dst
}
