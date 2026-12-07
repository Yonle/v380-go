package v380

import (
	"encoding/binary"
	"fmt"
)

var imaStepTable = [...]int{
	7, 8, 9, 10, 11, 12, 13, 14,
	16, 17, 19, 21, 23, 25, 28, 31,
	34, 37, 41, 45, 50, 55, 60, 66,
	73, 80, 88, 97, 107, 118, 130, 143,
	157, 173, 190, 209, 230, 253, 279, 307,
	337, 371, 408, 449, 494, 544, 598, 658,
	724, 796, 876, 963, 1060, 1166, 1282, 1411,
	1552, 1707, 1878, 2066, 2272, 2499, 2749, 3024,
	3327, 3660, 4026, 4428, 4871, 5358, 5894, 6484,
	7132, 7845, 8630, 9493, 10442, 11487, 12635, 13899,
	15289, 16818, 18500, 20350, 22385, 24623, 27086, 29794,
	32767,
}

var imaIndexTable = [...]int{
	-1, -1, -1, -1, 2, 4, 6, 8,
	-1, -1, -1, -1, 2, 4, 6, 8,
}

type imaADPCMDecoder struct {
	predictor int
	stepIndex int
}

// decodeIMAADPCMBlock decodes one independent mono IMA ADPCM block.
//
// Block layout:
//   - 2 bytes: initial predictor, signed 16-bit little-endian
//   - 1 byte: initial step index
//   - 1 byte: reserved
//   - remaining bytes: IMA ADPCM nibbles, low nibble first
//
// Output: signed 16-bit little-endian PCM.
func decodeIMAADPCMBlock(src []byte) ([]byte, error) {
	if len(src) < 4 {
		return nil, fmt.Errorf("IMA ADPCM block too short: %d", len(src))
	}

	predictor := int(int16(binary.LittleEndian.Uint16(src[0:2])))
	stepIndex := int(src[2])

	if stepIndex > 88 {
		return nil, fmt.Errorf("invalid IMA ADPCM step index: %d", stepIndex)
	}

	// Each packet carries its own decoder state.
	d := imaADPCMDecoder{
		predictor: predictor,
		stepIndex: stepIndex,
	}

	compressed := src[4:]

	// Include the initial predictor sample.
	pcm := make([]byte, 2+len(compressed)*4)

	binary.LittleEndian.PutUint16(
		pcm[:2],
		uint16(int16(d.predictor)),
	)

	offset := 2

	for _, b := range compressed {
		// Standard IMA ADPCM: low nibble first.
		d.decodeNibble(pcm, &offset, b&0x0F)
		d.decodeNibble(pcm, &offset, b>>4)
	}

	return pcm, nil
}

func (d *imaADPCMDecoder) decodeNibble(
	dst []byte,
	offset *int,
	nibble byte,
) {
	step := imaStepTable[d.stepIndex]

	delta := step >> 3

	if nibble&1 != 0 {
		delta += step >> 2
	}
	if nibble&2 != 0 {
		delta += step >> 1
	}
	if nibble&4 != 0 {
		delta += step
	}

	if nibble&8 != 0 {
		d.predictor -= delta
	} else {
		d.predictor += delta
	}

	if d.predictor > 32767 {
		d.predictor = 32767
	} else if d.predictor < -32768 {
		d.predictor = -32768
	}

	d.stepIndex += imaIndexTable[nibble&0x0F]

	if d.stepIndex < 0 {
		d.stepIndex = 0
	} else if d.stepIndex > 88 {
		d.stepIndex = 88
	}

	binary.LittleEndian.PutUint16(
		dst[*offset:*offset+2],
		uint16(int16(d.predictor)),
	)

	*offset += 2
}
