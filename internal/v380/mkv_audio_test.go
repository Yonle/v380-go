package v380

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"math"
	"testing"

	_ "embed"
)

// The fixtures are encoded audio payloads, not decoded PCM.
//
//go:embed testdata/g711-alaw-8khz-mono.alaw
var testG711ALaw8kMono []byte

//go:embed testdata/ima-adpcm-8khz-mono.block
var testIMAADPCM8kMono []byte

func TestMKVAudioTracksPreserveCompressedPayloads(t *testing.T) {
	tests := []struct {
		name       string
		codec      mediaCodec
		payload    []byte
		private    []byte
		bitDepth   uint64
		blockAlign int
		samples    int
	}{
		{
			name:    "G711 A-law",
			codec:   codecPCMA,
			payload: testG711ALaw8kMono,
			private: []byte{
				0x06, 0x00, // WAVE_FORMAT_ALAW
				0x01, 0x00, // channels
				0x40, 0x1f, 0x00, 0x00, // sample rate: 8000
				0x40, 0x1f, 0x00, 0x00, // average bytes/sec: 8000
				0x01, 0x00, // block alignment
				0x08, 0x00, // bits per sample
				0x00, 0x00, // cbSize
			},
			bitDepth: 8,
		},
		{
			name:    "IMA ADPCM",
			codec:   codecIMAADPCM,
			payload: testIMAADPCM8kMono,
			private: []byte{
				0x11, 0x00, // WAVE_FORMAT_IMA_ADPCM
				0x01, 0x00, // channels
				0x40, 0x1f, 0x00, 0x00, // sample rate: 8000
				0xd7, 0x0f, 0x00, 0x00, // average bytes/sec: 4055
				0x00, 0x01, // block alignment: 256
				0x04, 0x00, // bits per sample
				0x02, 0x00, // cbSize
				0xf9, 0x01, // samples per block: 505
			},
			bitDepth:   4,
			blockAlign: 256,
			samples:    505,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var output bytes.Buffer

			track := mkvTrackSpec{
				Number:     1,
				Codec:      tc.codec,
				SampleRate: 8000,
				Channels:   1,
				BitDepth:   int(tc.bitDepth),
			}
			if tc.codec == codecIMAADPCM {
				track.BlockAlign = tc.blockAlign
				track.SamplesPerBlock = tc.samples
			}

			writer, err := newMKVWriter(&output, track)
			if err != nil {
				t.Fatalf("newMKVWriter() error = %v", err)
			}
			if err := writer.WriteAudio(1, 0, tc.payload); err != nil {
				t.Fatalf("WriteAudio() error = %v", err)
			}
			if err := writer.Close(); err != nil {
				t.Fatalf("Close() error = %v", err)
			}

			segment := testMKVSegment(t, output.Bytes())
			tracks := testElementByID(t, segment, 0x1654AE6B)
			trackEntries, err := parseTestEBML(tracks.data)
			if err != nil {
				t.Fatalf("parse Tracks: %v", err)
			}
			trackEntry := testElementByID(t, trackEntries, 0xAE)
			trackChildren, err := parseTestEBML(trackEntry.data)
			if err != nil {
				t.Fatalf("parse TrackEntry: %v", err)
			}

			if got := string(testElementByID(t, trackChildren, 0x86).data); got != "A_MS/ACM" {
				t.Fatalf("CodecID = %q, want A_MS/ACM", got)
			}
			if got := testElementUint(t, trackChildren, 0x83); got != 2 {
				t.Fatalf("TrackType = %d, want audio (2)", got)
			}
			if got := testElementByID(t, trackChildren, 0x63A2).data; !bytes.Equal(got, tc.private) {
				t.Fatalf("CodecPrivate = %x, want %x", got, tc.private)
			}

			audio := testElementByID(t, trackChildren, 0xE1)
			audioChildren, err := parseTestEBML(audio.data)
			if err != nil {
				t.Fatalf("parse Audio settings: %v", err)
			}
			if got := testFloatElement(t, audioChildren, 0xB5); got != 8000 {
				t.Fatalf("SamplingFrequency = %v, want 8000", got)
			}
			if got := testElementUint(t, audioChildren, 0x9F); got != 1 {
				t.Fatalf("Channels = %d, want 1", got)
			}
			if got := testElementUint(t, audioChildren, 0x6264); got != tc.bitDepth {
				t.Fatalf("BitDepth = %d, want %d", got, tc.bitDepth)
			}

			clusters := testElementsByID(t, segment, 0x1F43B675)
			var audioPackets [][]byte
			for _, cluster := range clusters {
				children, err := parseTestEBML(cluster.data)
				if err != nil {
					t.Fatalf("parse Cluster: %v", err)
				}
				for _, block := range testElementsByID(t, children, 0xA3) {
					trackNumber, payload, err := parseTestSimpleBlock(block.data)
					if err != nil {
						t.Fatalf("parse SimpleBlock: %v", err)
					}
					if trackNumber == 1 {
						audioPackets = append(audioPackets, payload)
					}
				}
			}
			if len(audioPackets) != 1 {
				t.Fatalf("audio packet count = %d, want 1", len(audioPackets))
			}
			if !bytes.Equal(audioPackets[0], tc.payload) {
				t.Fatalf("audio packet changed during muxing: got %d bytes, want original %d bytes", len(audioPackets[0]), len(tc.payload))
			}
		})
	}
}

type testEBMLElement struct {
	id   uint64
	data []byte
}

func testMKVSegment(t *testing.T, data []byte) []testEBMLElement {
	t.Helper()
	top, err := parseTestEBML(data)
	if err != nil {
		t.Fatalf("parse Matroska document: %v", err)
	}
	segment := testElementByID(t, top, 0x18538067)
	children, err := parseTestEBML(segment.data)
	if err != nil {
		t.Fatalf("parse Segment: %v", err)
	}
	return children
}

func parseTestEBML(data []byte) ([]testEBMLElement, error) {
	var elements []testEBMLElement
	for offset := 0; offset < len(data); {
		id, idWidth, err := readTestVINT(data, offset, false)
		if err != nil {
			return nil, err
		}
		size, sizeWidth, err := readTestVINT(data, offset+idWidth, true)
		if err != nil {
			return nil, err
		}
		bodyOffset := offset + idWidth + sizeWidth
		unknownSize := size == (uint64(1)<<(7*sizeWidth))-1
		if unknownSize {
			size = uint64(len(data) - bodyOffset)
		}
		if size > uint64(len(data)-bodyOffset) {
			return nil, fmtTestEBMLError("element 0x%x declares %d bytes, only %d remain", id, size, len(data)-bodyOffset)
		}
		end := bodyOffset + int(size)
		elements = append(elements, testEBMLElement{
			id:   id,
			data: data[bodyOffset:end],
		})
		offset = end
		if unknownSize && offset != len(data) {
			return nil, fmtTestEBMLError("unknown-sized element 0x%x is not the final element", id)
		}
	}
	return elements, nil
}

func readTestVINT(data []byte, offset int, stripMarker bool) (uint64, int, error) {
	if offset < 0 || offset >= len(data) {
		return 0, 0, fmtTestEBMLError("VINT starts outside input")
	}
	first := data[offset]
	mask := byte(0x80)
	width := 1
	for first&mask == 0 {
		mask >>= 1
		width++
		if width > 8 {
			return 0, 0, fmtTestEBMLError("invalid VINT marker 0x%02x", first)
		}
	}
	if offset+width > len(data) {
		return 0, 0, fmtTestEBMLError("truncated %d-byte VINT", width)
	}
	var value uint64
	if stripMarker {
		value = uint64(first &^ mask)
	} else {
		value = uint64(first)
	}
	for i := 1; i < width; i++ {
		value = value<<8 | uint64(data[offset+i])
	}
	return value, width, nil
}

func parseTestSimpleBlock(data []byte) (uint64, []byte, error) {
	track, width, err := readTestVINT(data, 0, true)
	if err != nil {
		return 0, nil, err
	}
	if len(data) < width+3 {
		return 0, nil, fmtTestEBMLError("SimpleBlock is shorter than its track/timecode/flags header")
	}
	return track, data[width+3:], nil
}

func testElementByID(t *testing.T, elements []testEBMLElement, id uint64) testEBMLElement {
	t.Helper()
	for _, element := range elements {
		if element.id == id {
			return element
		}
	}
	t.Fatalf("EBML element 0x%x not found", id)
	return testEBMLElement{}
}

func testElementsByID(t *testing.T, elements []testEBMLElement, id uint64) []testEBMLElement {
	t.Helper()
	var found []testEBMLElement
	for _, element := range elements {
		if element.id == id {
			found = append(found, element)
		}
	}
	if len(found) == 0 {
		t.Fatalf("EBML element 0x%x not found", id)
	}
	return found
}

func testElementUint(t *testing.T, elements []testEBMLElement, id uint64) uint64 {
	t.Helper()
	data := testElementByID(t, elements, id).data
	if len(data) == 0 || len(data) > 8 {
		t.Fatalf("EBML uint element 0x%x has invalid width %d", id, len(data))
	}
	var value uint64
	for _, b := range data {
		value = value<<8 | uint64(b)
	}
	return value
}

func testFloatElement(t *testing.T, elements []testEBMLElement, id uint64) float64 {
	t.Helper()
	data := testElementByID(t, elements, id).data
	switch len(data) {
	case 4:
		return float64(math.Float32frombits(binary.BigEndian.Uint32(data)))
	case 8:
		return math.Float64frombits(binary.BigEndian.Uint64(data))
	default:
		t.Fatalf("EBML float element 0x%x has invalid width %d", id, len(data))
		return 0
	}
}

func fmtTestEBMLError(format string, args ...any) error {
	return fmt.Errorf(format, args...)
}
