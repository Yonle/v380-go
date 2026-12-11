package v380

import (
	"encoding/binary"
	"fmt"
	"io"
	"math"
	"time"
)

type mediaCodec int

const (
	codecUnknown mediaCodec = iota
	codecMJPEG
	codecH264
	codecHEVC
	codecPCMA     // G.711 A-law (PCMA), carried as A_MS/ACM in Matroska.
	codecIMAADPCM // Microsoft IMA ADPCM, carried as A_MS/ACM in Matroska.
)

type mkvTrackSpec struct {
	Number          uint64
	Codec           mediaCodec
	Width           int
	Height          int
	FPS             int
	AVCC            []byte
	HVCC            []byte
	SampleRate      int
	Channels        int
	BitDepth        int
	BlockAlign      int
	SamplesPerBlock int
}

type mkvWriter struct {
	w      io.Writer
	closed bool
}

func newMKVWriter(w io.Writer, tracks ...mkvTrackSpec) (*mkvWriter, error) {
	if w == nil {
		return nil, fmt.Errorf("Matroska output writer is nil")
	}
	if len(tracks) == 0 {
		return nil, fmt.Errorf("Matroska requires at least one track")
	}
	seenTracks := make(map[uint64]struct{}, len(tracks))
	for _, spec := range tracks {
		if spec.Number == 0 {
			return nil, fmt.Errorf("Matroska track number cannot be zero")
		}
		if _, exists := seenTracks[spec.Number]; exists {
			return nil, fmt.Errorf("duplicate Matroska track number %d", spec.Number)
		}
		seenTracks[spec.Number] = struct{}{}

		switch spec.Codec {
		case codecMJPEG:
		case codecH264:
			if len(spec.AVCC) == 0 {
				return nil, fmt.Errorf("H.264 Matroska track requires SPS/PPS CodecPrivate")
			}
		case codecHEVC:
			if len(spec.HVCC) == 0 {
				return nil, fmt.Errorf("HEVC Matroska track requires VPS/SPS/PPS CodecPrivate")
			}
		case codecPCMA:
			if spec.SampleRate <= 0 || spec.SampleRate > 192000 {
				return nil, fmt.Errorf("invalid PCMA sample rate %d", spec.SampleRate)
			}
			if spec.Channels <= 0 || spec.Channels > 8 {
				return nil, fmt.Errorf("invalid PCMA channel count %d", spec.Channels)
			}
			if spec.BitDepth != 8 {
				return nil, fmt.Errorf("PCMA requires 8-bit samples, got %d", spec.BitDepth)
			}
		case codecIMAADPCM:
			if spec.SampleRate <= 0 || spec.SampleRate > 192000 {
				return nil, fmt.Errorf("invalid IMA ADPCM sample rate %d", spec.SampleRate)
			}
			if spec.Channels <= 0 || spec.Channels > 2 {
				return nil, fmt.Errorf("IMA ADPCM supports 1 or 2 channels, got %d", spec.Channels)
			}
			if spec.BitDepth != 4 {
				return nil, fmt.Errorf("IMA ADPCM requires 4-bit samples, got %d", spec.BitDepth)
			}
			if spec.BlockAlign <= spec.Channels*4 || spec.BlockAlign > 0xffff {
				return nil, fmt.Errorf("invalid IMA ADPCM block alignment %d", spec.BlockAlign)
			}
			expectedSamples := imaADPCMSamplesPerBlock(spec.BlockAlign, spec.Channels)
			if expectedSamples <= 1 || spec.SamplesPerBlock != expectedSamples {
				return nil, fmt.Errorf(
					"invalid IMA ADPCM samples per block %d (expected %d)",
					spec.SamplesPerBlock,
					expectedSamples,
				)
			}
		default:
			return nil, fmt.Errorf("unsupported Matroska codec %d", spec.Codec)
		}
	}

	// EBML header.
	ebml := master(0x1A45DFA3,
		uintElement(0x4286, 1), // EBMLVersion
		uintElement(0x42F7, 1), // EBMLReadVersion
		uintElement(0x42F2, 4), // EBMLMaxIDLength
		uintElement(0x42F3, 8), // EBMLMaxSizeLength
		stringElement(0x4282, "matroska"),
		uintElement(0x4287, 4), // DocTypeVersion
		uintElement(0x4285, 2), // DocTypeReadVersion
	)
	if err := writeFull(w, ebml); err != nil {
		return nil, fmt.Errorf("write EBML header: %w", err)
	}

	// Unknown-size Segment makes this a pipe-friendly stream. It intentionally
	// has no SeekHead/Cues because stdout is not seekable.
	if err := writeFull(w, idBytes(0x18538067)); err != nil {
		return nil, err
	}
	if err := writeFull(w, []byte{0x01, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff}); err != nil {
		return nil, err
	}

	info := master(0x1549A966,
		uintElement(0x2AD7B1, 1_000_000), // TimecodeScale: 1 ms
		stringElement(0x4D80, "v380-go"),
		stringElement(0x5741, "v380-go"),
	)

	trackEntries := make([][]byte, 0, len(tracks))
	for _, spec := range tracks {
		codecID := ""
		trackType := uint64(1)
		trackChildren := [][]byte{
			uintElement(0xD7, spec.Number),   // TrackNumber
			uintElement(0x73C5, spec.Number), // TrackUID
			uintElement(0x83, trackType),     // TrackType
			uintElement(0x9C, 0),             // FlagLacing
		}

		switch spec.Codec {
		case codecMJPEG:
			codecID = "V_MJPEG"
		case codecH264:
			codecID = "V_MPEG4/ISO/AVC"
		case codecHEVC:
			codecID = "V_MPEGH/ISO/HEVC"
		case codecPCMA:
			trackType = 2
			codecID = "A_MS/ACM"
			trackChildren[2] = uintElement(0x83, trackType)
		case codecIMAADPCM:
			trackType = 2
			codecID = "A_MS/ACM"
			trackChildren[2] = uintElement(0x83, trackType)
		}

		trackChildren = append(trackChildren, stringElement(0x86, codecID))
		switch spec.Codec {
		case codecH264:
			trackChildren = append(trackChildren, binaryElement(0x63A2, spec.AVCC))
		case codecHEVC:
			trackChildren = append(trackChildren, binaryElement(0x63A2, spec.HVCC))
		case codecPCMA:
			trackChildren = append(trackChildren,
				binaryElement(0x63A2, waveFormatExPCMA(spec.SampleRate, spec.Channels)),
				master(0xE1,
					floatElement(0xB5, float64(spec.SampleRate)), // SamplingFrequency
					uintElement(0x9F, uint64(spec.Channels)),     // Channels
					uintElement(0x6264, uint64(spec.BitDepth)),   // BitDepth
				),
			)
		case codecIMAADPCM:
			trackChildren = append(trackChildren,
				binaryElement(0x63A2, waveFormatExIMAADPCM(
					spec.SampleRate,
					spec.Channels,
					spec.BlockAlign,
					spec.SamplesPerBlock,
				)),
				master(0xE1,
					floatElement(0xB5, float64(spec.SampleRate)),
					uintElement(0x9F, uint64(spec.Channels)),
					uintElement(0x6264, uint64(spec.BitDepth)),
				),
			)
		}
		if spec.Codec == codecMJPEG || spec.Codec == codecH264 || spec.Codec == codecHEVC {
			width, height := spec.Width, spec.Height
			if width <= 0 {
				width = 1280
			}
			if height <= 0 {
				height = 720
			}
			fps := spec.FPS
			if fps <= 0 {
				fps = 4
			}
			if fps > 240 {
				fps = 240
			}
			trackChildren = append(trackChildren,
				uintElement(0x23E383, uint64(time.Second/time.Duration(fps))), // DefaultDuration
				master(0xE0,
					uintElement(0xB0, uint64(width)),
					uintElement(0xBA, uint64(height)),
				),
			)
		}
		trackEntries = append(trackEntries, master(0xAE, trackChildren...))
	}

	tracksElement := master(0x1654AE6B, trackEntries...)
	if err := writeFull(w, info); err != nil {
		return nil, fmt.Errorf("write Matroska Info: %w", err)
	}
	if err := writeFull(w, tracksElement); err != nil {
		return nil, fmt.Errorf("write Matroska Tracks: %w", err)
	}

	return &mkvWriter{w: w}, nil
}

func (m *mkvWriter) WriteVideo(track uint64, pts time.Duration, payload []byte, keyframe bool) error {
	return m.writeBlock(track, pts, payload, keyframe)
}

func (m *mkvWriter) WriteAudio(track uint64, pts time.Duration, payload []byte) error {
	// Audio packets are independently decodable; mark each SimpleBlock as a keyframe.
	return m.writeBlock(track, pts, payload, true)
}

func (m *mkvWriter) writeBlock(track uint64, pts time.Duration, payload []byte, keyframe bool) error {
	if m == nil || m.closed {
		return fmt.Errorf("Matroska writer is closed")
	}
	if pts < 0 {
		return fmt.Errorf("negative Matroska PTS: %s", pts)
	}
	if len(payload) == 0 {
		return nil
	}
	ms := pts.Milliseconds()
	flags := byte(0)
	if keyframe {
		flags = 0x80
	}

	trackVINT := vintSize(track)
	block := make([]byte, len(trackVINT)+3+len(payload))
	copy(block, trackVINT)
	block[len(trackVINT)] = 0
	block[len(trackVINT)+1] = 0 // signed relative timecode within this cluster
	block[len(trackVINT)+2] = flags
	copy(block[len(trackVINT)+3:], payload)

	// One complete Cluster per access unit keeps each write self-contained and
	// lets readers recover all completed frames when stdout is interrupted.
	cluster := master(0x1F43B675,
		uintElement(0xE7, uint64(ms)),
		binaryElement(0xA3, block),
	)
	return writeFull(m.w, cluster)
}

func (m *mkvWriter) Close() error {
	if m == nil || m.closed {
		return nil
	}
	m.closed = true
	// The Segment uses unknown size, so no trailer or seek-back is needed.
	return nil
}

// WAVEFORMATEX for WAVE_FORMAT_ALAW (0x0006). Matroska's A_MS/ACM mapping
// stores the complete little-endian WAVEFORMATEX structure in CodecPrivate.
func waveFormatExPCMA(sampleRate, channels int) []byte {
	const bitsPerSample = 8
	blockAlign := channels * bitsPerSample / 8
	avgBytesPerSec := sampleRate * blockAlign
	out := make([]byte, 18)
	binary.LittleEndian.PutUint16(out[0:2], 0x0006) // WAVE_FORMAT_ALAW
	binary.LittleEndian.PutUint16(out[2:4], uint16(channels))
	binary.LittleEndian.PutUint32(out[4:8], uint32(sampleRate))
	binary.LittleEndian.PutUint32(out[8:12], uint32(avgBytesPerSec))
	binary.LittleEndian.PutUint16(out[12:14], uint16(blockAlign))
	binary.LittleEndian.PutUint16(out[14:16], bitsPerSample)
	binary.LittleEndian.PutUint16(out[16:18], 0) // cbSize
	return out
}

// WAVEFORMATEX for WAVE_FORMAT_IMA_ADPCM (0x0011). The extra two bytes are
// wSamplesPerBlock, as required by the Microsoft IMA ADPCM format.
func waveFormatExIMAADPCM(sampleRate, channels, blockAlign, samplesPerBlock int) []byte {
	const bitsPerSample = 4
	avgBytesPerSec := sampleRate * blockAlign / samplesPerBlock
	out := make([]byte, 20)
	binary.LittleEndian.PutUint16(out[0:2], 0x0011) // WAVE_FORMAT_IMA_ADPCM
	binary.LittleEndian.PutUint16(out[2:4], uint16(channels))
	binary.LittleEndian.PutUint32(out[4:8], uint32(sampleRate))
	binary.LittleEndian.PutUint32(out[8:12], uint32(avgBytesPerSec))
	binary.LittleEndian.PutUint16(out[12:14], uint16(blockAlign))
	binary.LittleEndian.PutUint16(out[14:16], bitsPerSample)
	binary.LittleEndian.PutUint16(out[16:18], 2) // cbSize
	binary.LittleEndian.PutUint16(out[18:20], uint16(samplesPerBlock))
	return out
}

// imaADPCMSamplesPerBlock returns the number of decoded sample frames per
// channel in one standard Microsoft IMA ADPCM block.
func imaADPCMSamplesPerBlock(blockAlign, channels int) int {
	if channels <= 0 || blockAlign <= channels*4 {
		return 0
	}
	return ((blockAlign - channels*4) * 2 / channels) + 1
}

func writeFull(w io.Writer, b []byte) error {
	for len(b) > 0 {
		n, err := w.Write(b)
		if err != nil {
			return err
		}
		if n == 0 {
			return io.ErrShortWrite
		}
		b = b[n:]
	}
	return nil
}

func idBytes(id uint32) []byte {
	var b [4]byte
	binary.BigEndian.PutUint32(b[:], id)
	i := 0
	for i < 3 && b[i] == 0 {
		i++
	}
	return append([]byte(nil), b[i:]...)
}

func vintSize(n uint64) []byte {
	for width := 1; width <= 8; width++ {
		bits := uint(width * 7)
		max := (uint64(1) << bits) - 2 // all-ones value is reserved for unknown size
		if n <= max {
			v := n | (uint64(1) << bits)
			out := make([]byte, width)
			for i := width - 1; i >= 0; i-- {
				out[i] = byte(v)
				v >>= 8
			}
			return out
		}
	}
	panic("EBML element exceeds 56-bit size")
}

func element(id uint32, data []byte) []byte {
	out := idBytes(id)
	out = append(out, vintSize(uint64(len(data)))...)
	out = append(out, data...)
	return out
}

func master(id uint32, children ...[]byte) []byte {
	var data []byte
	for _, child := range children {
		data = append(data, child...)
	}
	return element(id, data)
}

func uintElement(id uint32, value uint64) []byte {
	var tmp [8]byte
	binary.BigEndian.PutUint64(tmp[:], value)
	start := 0
	for start < 7 && tmp[start] == 0 {
		start++
	}
	return element(id, tmp[start:])
}

func floatElement(id uint32, value float64) []byte {
	var tmp [8]byte
	binary.BigEndian.PutUint64(tmp[:], math.Float64bits(value))
	return element(id, tmp[:])
}

func stringElement(id uint32, value string) []byte { return element(id, []byte(value)) }
func binaryElement(id uint32, value []byte) []byte { return element(id, value) }
