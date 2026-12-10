package v380

import (
	"encoding/binary"
	"fmt"
)

type hevcSPSConfig struct {
	profileSpace         byte
	tierFlag             byte
	profileIDC           byte
	compatibilityFlags   uint32
	constraintFlags      [6]byte
	levelIDC             byte
	numTemporalLayers    byte
	temporalIDNested     bool
	chromaFormat         byte
	bitDepthLumaMinus8   byte
	bitDepthChromaMinus8 byte
}

func hevcNALType(nal []byte) (byte, bool) {
	if len(nal) < 2 {
		return 0, false
	}
	return (nal[0] >> 1) & 0x3f, true
}

func hevcParameterSets(nals [][]byte) (vps, sps, pps []byte) {
	for _, nal := range nals {
		typ, ok := hevcNALType(nal)
		if !ok {
			continue
		}
		switch typ {
		case 32:
			if vps == nil {
				vps = append([]byte(nil), nal...)
			}
		case 33:
			if sps == nil {
				sps = append([]byte(nil), nal...)
			}
		case 34:
			if pps == nil {
				pps = append([]byte(nil), nal...)
			}
		}
	}
	return
}

// buildHEVCCodecPrivate creates an HEVCDecoderConfigurationRecord (hvcC)
// from the camera's VPS/SPS/PPS NAL units. The profile and bit-depth fields
// are read from the SPS rather than guessed from the camera model.
func buildHEVCCodecPrivate(vps, sps, pps []byte) ([]byte, error) {
	for _, item := range []struct {
		name string
		nal  []byte
		typ  byte
	}{
		{name: "VPS", nal: vps, typ: 32},
		{name: "SPS", nal: sps, typ: 33},
		{name: "PPS", nal: pps, typ: 34},
	} {
		if len(item.nal) < 2 {
			return nil, fmt.Errorf("HEVC %s is missing or too short", item.name)
		}
		typ, _ := hevcNALType(item.nal)
		if typ != item.typ {
			return nil, fmt.Errorf("HEVC %s has NAL type %d, expected %d", item.name, typ, item.typ)
		}
		if len(item.nal) > 0xffff {
			return nil, fmt.Errorf("HEVC %s is too large: %d bytes", item.name, len(item.nal))
		}
	}

	config, err := parseHEVCSPSConfig(sps)
	if err != nil {
		return nil, fmt.Errorf("parse HEVC SPS: %w", err)
	}

	// HEVCDecoderConfigurationRecord has a fixed 23-byte header followed by
	// arrays of length-prefixed NAL units. lengthSizeMinusOne=3 means that
	// samples use four-byte big-endian NAL lengths.
	out := make([]byte, 0, 23+len(vps)+len(sps)+len(pps)+18)
	out = append(out, 1) // configurationVersion
	out = append(out,
		(config.profileSpace<<6)|
			(config.tierFlag<<5)|
			(config.profileIDC&0x1f),
	)
	var u32 [4]byte
	binary.BigEndian.PutUint32(u32[:], config.compatibilityFlags)
	out = append(out, u32[:]...)
	out = append(out, config.constraintFlags[:]...)
	out = append(out, config.levelIDC)
	out = append(out, 0xf0, 0x00) // reserved=1111, min_spatial_segmentation_idc=0
	out = append(out, 0xfc)       // reserved=111111, parallelismType=0 (unknown)
	out = append(out, 0xfc|config.chromaFormat)
	out = append(out, 0xf8|config.bitDepthLumaMinus8)
	out = append(out, 0xf8|config.bitDepthChromaMinus8)
	out = append(out, 0x00, 0x00) // avgFrameRate unknown

	temporalIDNested := byte(0)
	if config.temporalIDNested {
		temporalIDNested = 1
	}
	packed := (config.numTemporalLayers&0x07)<<3 | temporalIDNested<<2 | 0x03
	out = append(out, packed, 3) // constantFrameRate=0, lengthSizeMinusOne=3, three arrays

	// array_completeness is left clear: the camera may repeat or update
	// parameter sets in-band, and this record caches the first set of each type.
	for _, item := range []struct {
		typ byte
		nal []byte
	}{
		{typ: 32, nal: vps},
		{typ: 33, nal: sps},
		{typ: 34, nal: pps},
	} {
		out = append(out, item.typ) // array_completeness=0, reserved=0, NAL_unit_type
		var count [2]byte
		binary.BigEndian.PutUint16(count[:], 1)
		out = append(out, count[:]...)
		binary.BigEndian.PutUint16(count[:], uint16(len(item.nal)))
		out = append(out, count[:]...)
		out = append(out, item.nal...)
	}

	return out, nil
}

func parseHEVCSPSConfig(sps []byte) (hevcSPSConfig, error) {
	var config hevcSPSConfig
	typ, ok := hevcNALType(sps)
	if !ok || typ != 33 {
		return config, fmt.Errorf("expected SPS NAL, got type %d", typ)
	}
	if sps[0]&0x80 != 0 || sps[1]&0x07 == 0 {
		return config, fmt.Errorf("invalid HEVC NAL header")
	}

	rbsp := make([]byte, 0, len(sps)-2)
	zeroCount := 0
	for _, b := range sps[2:] {
		if zeroCount >= 2 && b == 0x03 {
			zeroCount = 0
			continue
		}
		rbsp = append(rbsp, b)
		if b == 0 {
			zeroCount++
		} else {
			zeroCount = 0
		}
	}

	br := hevcBitReader{data: rbsp}
	if _, err := br.readBits(4); err != nil { // sps_video_parameter_set_id
		return config, err
	}
	maxSubLayersMinus1, err := br.readBits(3)
	if err != nil {
		return config, err
	}
	if maxSubLayersMinus1 > 6 {
		return config, fmt.Errorf("invalid sps_max_sub_layers_minus1=%d", maxSubLayersMinus1)
	}
	temporalIDNested, err := br.readBits(1)
	if err != nil {
		return config, err
	}
	config.temporalIDNested = temporalIDNested != 0
	config.numTemporalLayers = byte(maxSubLayersMinus1 + 1)

	profileSpace, err := br.readBits(2)
	if err != nil {
		return config, err
	}
	tierFlag, err := br.readBits(1)
	if err != nil {
		return config, err
	}
	profileIDC, err := br.readBits(5)
	if err != nil {
		return config, err
	}
	compatibilityFlags, err := br.readBits(32)
	if err != nil {
		return config, err
	}
	constraintFlags, err := br.readBits(48)
	if err != nil {
		return config, err
	}
	levelIDC, err := br.readBits(8)
	if err != nil {
		return config, err
	}
	config.profileSpace = byte(profileSpace)
	config.tierFlag = byte(tierFlag)
	config.profileIDC = byte(profileIDC)
	config.compatibilityFlags = uint32(compatibilityFlags)
	for i := 0; i < len(config.constraintFlags); i++ {
		shift := uint(8 * (len(config.constraintFlags) - 1 - i))
		config.constraintFlags[i] = byte(constraintFlags >> shift)
	}
	config.levelIDC = byte(levelIDC)

	profilePresent := make([]bool, int(maxSubLayersMinus1))
	levelPresent := make([]bool, int(maxSubLayersMinus1))
	for i := range profilePresent {
		v, err := br.readBits(1)
		if err != nil {
			return config, err
		}
		profilePresent[i] = v != 0
		v, err = br.readBits(1)
		if err != nil {
			return config, err
		}
		levelPresent[i] = v != 0
	}
	if maxSubLayersMinus1 > 0 {
		for i := int(maxSubLayersMinus1); i < 8; i++ {
			if err := br.skipBits(2); err != nil { // reserved_zero_2bits
				return config, err
			}
		}
	}
	for i := range profilePresent {
		if profilePresent[i] {
			// sub_layer_profile_space/tier/profile_idc, compatibility flags,
			// and the 48-bit constraint indicator flags.
			if err := br.skipBits(2 + 1 + 5 + 32 + 48); err != nil {
				return config, err
			}
		}
		if levelPresent[i] {
			if err := br.skipBits(8); err != nil {
				return config, err
			}
		}
	}

	if _, err := br.readUE(); err != nil { // sps_seq_parameter_set_id
		return config, err
	}
	chromaFormat, err := br.readUE()
	if err != nil {
		return config, err
	}
	if chromaFormat > 3 {
		return config, fmt.Errorf("invalid chroma_format_idc=%d", chromaFormat)
	}
	if chromaFormat == 3 {
		if err := br.skipBits(1); err != nil { // separate_colour_plane_flag
			return config, err
		}
	}
	if _, err := br.readUE(); err != nil { // pic_width_in_luma_samples
		return config, err
	}
	if _, err := br.readUE(); err != nil { // pic_height_in_luma_samples
		return config, err
	}
	conformanceWindow, err := br.readBits(1)
	if err != nil {
		return config, err
	}
	if conformanceWindow != 0 {
		for i := 0; i < 4; i++ {
			if _, err := br.readUE(); err != nil {
				return config, err
			}
		}
	}
	bitDepthLumaMinus8, err := br.readUE()
	if err != nil {
		return config, err
	}
	bitDepthChromaMinus8, err := br.readUE()
	if err != nil {
		return config, err
	}
	if bitDepthLumaMinus8 > 7 || bitDepthChromaMinus8 > 7 {
		return config, fmt.Errorf("unsupported HEVC bit depth offsets: luma=%d chroma=%d", bitDepthLumaMinus8, bitDepthChromaMinus8)
	}
	config.chromaFormat = byte(chromaFormat)
	config.bitDepthLumaMinus8 = byte(bitDepthLumaMinus8)
	config.bitDepthChromaMinus8 = byte(bitDepthChromaMinus8)
	return config, nil
}

type hevcBitReader struct {
	data []byte
	bit  int
}

func (r *hevcBitReader) readBits(n uint) (uint64, error) {
	if n > 64 || int(n) > len(r.data)*8-r.bit {
		return 0, fmt.Errorf("truncated HEVC SPS bitstream at bit %d (need %d bits)", r.bit, n)
	}
	var value uint64
	for i := uint(0); i < n; i++ {
		shift := 7 - (r.bit & 7)
		value = (value << 1) | uint64((r.data[r.bit>>3]>>shift)&1)
		r.bit++
	}
	return value, nil
}

func (r *hevcBitReader) skipBits(n uint) error {
	if int(n) > len(r.data)*8-r.bit {
		return fmt.Errorf("truncated HEVC SPS bitstream at bit %d (need to skip %d bits)", r.bit, n)
	}
	r.bit += int(n)
	return nil
}

func (r *hevcBitReader) readUE() (uint64, error) {
	var leadingZeroBits uint
	for {
		bit, err := r.readBits(1)
		if err != nil {
			return 0, err
		}
		if bit != 0 {
			break
		}
		leadingZeroBits++
		if leadingZeroBits > 31 {
			return 0, fmt.Errorf("HEVC SPS Exp-Golomb value is too large")
		}
	}
	suffix, err := r.readBits(leadingZeroBits)
	if err != nil {
		return 0, err
	}
	return (uint64(1) << leadingZeroBits) - 1 + suffix, nil
}

func isHEVCKeyframe(nals [][]byte) bool {
	for _, nal := range nals {
		typ, ok := hevcNALType(nal)
		if ok && typ >= 16 && typ <= 21 { // BLA, IDR, or CRA picture
			return true
		}
	}
	return false
}
