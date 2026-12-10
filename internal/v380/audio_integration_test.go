package v380

import (
	"bytes"
	"context"
	"crypto/aes"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"io"
	"log"
	"net"
	"sync"
	"testing"
	"time"
)

func TestLANHandshakePreservesCompressedAudioTracks(t *testing.T) {
	tests := []struct {
		name       string
		mediaType  byte
		payload    []byte
		codecTag   uint16
		bitDepth   uint64
		blockAlign int
		samples    int
	}{
		{
			name:      "G711 A-law",
			mediaType: 0x1A,
			payload:   testG711ALaw8kMono,
			codecTag:  0x0006,
			bitDepth:  8,
		},
		{
			name:       "IMA ADPCM",
			mediaType:  0x16,
			payload:    testIMAADPCM8kMono,
			codecTag:   0x0011,
			bitDepth:   4,
			blockAlign: 256,
			samples:    505,
		},
	}

	for _, tc := range tests {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			output, jpegFrame := runLANAudioIntegration(t, tc.mediaType, tc.payload)
			assertLANAudioMatroska(t, output, jpegFrame, tc.payload, tc.codecTag, tc.bitDepth)
		})
	}
}

func runLANAudioIntegration(t *testing.T, audioType byte, audioPayload []byte) ([]byte, []byte) {
	t.Helper()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	port := ln.Addr().(*net.TCPAddr).Port

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	jpegFrame := makeLANTestJPEG(t)
	serverErr := make(chan error, 1)
	go func() {
		serverErr <- serveLANAudioIntegration(ln, audioType, audioPayload, jpegFrame)
		cancel()
	}()

	var output bytes.Buffer
	logger := log.New(&cancelLANClientAfterAudioLog{cancel: cancel, marker: "[AUDIO]"}, "", 0)
	client := NewClient(Config{
		IP:       "127.0.0.1",
		Port:     port,
		DeviceID: 1234,
		Username: "admin",
		Password: "test",
		FPS:      4,
		Debug:    true,
	}, logger)

	runErr := client.Run(ctx, &output)
	if !errors.Is(runErr, context.Canceled) {
		t.Fatalf("Run() error = %v, want context.Canceled", runErr)
	}
	if err := <-serverErr; err != nil {
		t.Fatal(err)
	}
	if output.Len() == 0 {
		t.Fatal("client wrote no Matroska bytes")
	}

	return append([]byte(nil), output.Bytes()...), jpegFrame
}

// cancelLANClientAfterAudioLog cancels only after receive() has handed the
// compressed audio packet to the muxer. That lets Close() flush pending tracks
// without waiting for the receive watchdog or an external media utility.
type cancelLANClientAfterAudioLog struct {
	cancel context.CancelFunc
	marker string
	once   sync.Once
}

func (w *cancelLANClientAfterAudioLog) Write(p []byte) (int, error) {
	if bytes.Contains(p, []byte(w.marker)) {
		w.once.Do(w.cancel)
	}
	return len(p), nil
}

func serveLANAudioIntegration(ln net.Listener, audioType byte, audioPayload, jpegFrame []byte) error {
	const (
		deviceID = uint32(1234)
		ticket   = uint32(0x12345678)
	)

	// Connection 1: authentication.
	authConn, err := ln.Accept()
	if err != nil {
		return err
	}

	authReq := make([]byte, 520)
	if _, err := io.ReadFull(authConn, authReq); err != nil {
		_ = authConn.Close()
		return fmt.Errorf("read auth request: %w", err)
	}
	if getU32(authReq, 0) != cmdAuthRequest {
		_ = authConn.Close()
		return fmt.Errorf("auth command = %d, want %d", getU32(authReq, 0), cmdAuthRequest)
	}

	authResp := make([]byte, 256)
	putU32(authResp, 0, cmdAuthResponse)
	putU32(authResp, 4, 1001)
	authResp[12] = 31
	putU32(authResp, 13, ticket)

	if err := writeAllConn(authConn, authResp); err != nil {
		_ = authConn.Close()
		return fmt.Errorf("write auth response: %w", err)
	}
	_ = authConn.Close()

	// Connection 2: command 377 session setup and command 188 heartbeat.
	controlConn, err := ln.Accept()
	if err != nil {
		return err
	}
	defer controlConn.Close()

	sessionReq := make([]byte, 256)
	if _, err := io.ReadFull(controlConn, sessionReq); err != nil {
		return fmt.Errorf("read session request: %w", err)
	}
	if got := getU32(sessionReq, 0); got != 377 {
		return fmt.Errorf("session command = %d, want 377", got)
	}
	if got := getU32(sessionReq, 4); got != deviceID {
		return fmt.Errorf("session device ID = %#x, want %#x", got, deviceID)
	}
	if got := getU32(sessionReq, 8); got != ticket {
		return fmt.Errorf("session ticket = %#x, want %#x", got, ticket)
	}

	sessionResp := make([]byte, 16)
	putU32(sessionResp, 0, 477)
	putU32(sessionResp, 4, 1001)
	if err := writeAllConn(controlConn, sessionResp); err != nil {
		return fmt.Errorf("write session response: %w", err)
	}

	// Connection 3: stream login and media.
	streamConn, err := ln.Accept()
	if err != nil {
		return err
	}
	defer streamConn.Close()

	streamReq := make([]byte, 256)
	if _, err := io.ReadFull(streamConn, streamReq); err != nil {
		return fmt.Errorf("read stream login: %w", err)
	}

	if got := getU32(streamReq, 0); got != cmdStreamLogin {
		return fmt.Errorf("stream login command = %d, want %d", got, cmdStreamLogin)
	}
	if got := getU32(streamReq, 4); got != deviceID {
		return fmt.Errorf("stream device ID = %#x, want %#x", got, deviceID)
	}
	if got := getU32(streamReq, 14); got != ticket {
		return fmt.Errorf("stream ticket = %#x, want %#x", got, ticket)
	}

	// Command 301:
	// Offset 22: audio selector (0x1000 off, 0x1001 on).
	// Offset 26: video quality (0 lowest, 1 high).
	if got := getU32(streamReq, 22); got != 0x1001 {
		return fmt.Errorf("stream audio selector = %#x, want 0x1001 (enabled)", got)
	}
	if got := getU32(streamReq, 26); got != 1 {
		return fmt.Errorf("stream video quality = %d, want 1 (high)", got)
	}
	if !bytes.Equal(streamReq[30:33], []byte{1, 1, 1}) {
		return fmt.Errorf("stream bytes 30-32 = %x, want 010101", streamReq[30:33])
	}

	streamResp := make([]byte, 32)
	putU32(streamResp, 0, 401)
	putU32(streamResp, 4, 0)
	putU16(streamResp, 8, 20)
	putU32(streamResp, 10, 32)
	putU32(streamResp, 14, 24)
	if err := writeAllConn(streamConn, streamResp); err != nil {
		return fmt.Errorf("write stream login response: %w", err)
	}

	// Command 303: start stream.
	start := make([]byte, 256)
	if _, err := io.ReadFull(streamConn, start); err != nil {
		return fmt.Errorf("read start-stream request: %w", err)
	}
	if got := getU32(start, 0); got != cmdStartStream {
		return fmt.Errorf("start-stream command = %d, want %d", got, cmdStartStream)
	}
	if got := getU32(start, 4); got != 0x3001 {
		return fmt.Errorf("start-stream parameter = %#x, want 0x3001", got)
	}

	// Command 0x2101: independently select audio mode.
	mediaMode := make([]byte, 16)
	if _, err := io.ReadFull(streamConn, mediaMode); err != nil {
		return fmt.Errorf("read audio-mode command: %w", err)
	}
	if got := getU32(mediaMode, 0); got != cmdStartMedia {
		return fmt.Errorf("audio-mode command = %#x, want %#x", got, cmdStartMedia)
	}
	if got := getU32(mediaMode, 8); got != 0x1001 {
		return fmt.Errorf("audio-mode selector = %#x, want 0x1001 (enabled)", got)
	}
	if got := getU32(mediaMode, 12); got != 0 {
		return fmt.Errorf("audio-mode trailing field = %#x, want 0", got)
	}

	key := mediaKey(ticket)
	videoCipher := encryptLANVideoForTest(jpegFrame, key)
	audioCipher := encryptLANAudioForTest(audioPayload, key)

	if err := writeLANMediaFrame(streamConn, 0x09, 1, videoCipher); err != nil {
		return fmt.Errorf("write JPEG media frame: %w", err)
	}
	if err := writeLANMediaFrame(streamConn, audioType, 2, audioCipher); err != nil {
		return fmt.Errorf("write audio media frame type 0x%02x: %w", audioType, err)
	}

	// The logger cancels the client after the compressed audio reaches the
	// muxer. There should be no further command sent on the media connection.
	_ = streamConn.SetReadDeadline(time.Now().Add(5 * time.Second))
	extra := make([]byte, 16)
	n, readErr := streamConn.Read(extra)
	if n > 0 {
		return fmt.Errorf("unexpected post-start command on media connection: %x", extra[:n])
	}
	if !errors.Is(readErr, io.EOF) && !errors.Is(readErr, net.ErrClosed) {
		if readErr == nil {
			return errors.New("zero-byte read while waiting for client close")
		}
		return fmt.Errorf("waiting for client close: %w", readErr)
	}

	return nil
}

func makeLANTestJPEG(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 32, 24))
	for y := 0; y < 24; y++ {
		for x := 0; x < 32; x++ {
			img.Set(x, y, color.RGBA{R: uint8(x * 5), G: uint8(y * 7), B: 90, A: 255})
		}
	}
	var encoded bytes.Buffer
	if err := jpeg.Encode(&encoded, img, &jpeg.Options{Quality: 75}); err != nil {
		t.Fatalf("encode test JPEG: %v", err)
	}
	return encoded.Bytes()
}

func writeLANMediaFrame(w io.Writer, typ byte, frameID uint32, payload []byte) error {
	inner := make([]byte, 16+len(payload))
	binary.LittleEndian.PutUint32(inner[0:4], frameID)
	binary.LittleEndian.PutUint16(inner[4:6], 1)
	binary.LittleEndian.PutUint16(inner[6:8], 20)
	binary.LittleEndian.PutUint64(inner[8:16], uint64(frameID)*20)
	copy(inner[16:], payload)

	header := make([]byte, 12)
	header[0], header[1] = fragmentMagic, typ
	putU16(header, 3, 1)
	putU16(header, 5, 0)
	putU16(header, 7, uint16(len(inner)))
	if err := writeAllConn(w, header); err != nil {
		return err
	}
	return writeAllConn(w, inner)
}

func encryptLANAudioForTest(plain, key []byte) []byte {
	out := append([]byte(nil), plain...)
	block, err := aes.NewCipher(key)
	if err != nil {
		panic(err)
	}
	for off := 0; off+aes.BlockSize <= len(out); off += aes.BlockSize {
		block.Encrypt(out[off:off+aes.BlockSize], out[off:off+aes.BlockSize])
	}
	return out
}

func encryptLANVideoForTest(plain, key []byte) []byte {
	out := append([]byte(nil), plain...)
	block, err := aes.NewCipher(key)
	if err != nil {
		panic(err)
	}
	for off := 0; off+64 <= len(out); off += 80 {
		for i := 0; i < 4; i++ {
			pos := off + i*aes.BlockSize
			block.Encrypt(out[pos:pos+aes.BlockSize], out[pos:pos+aes.BlockSize])
		}
	}
	return out
}

func assertLANAudioMatroska(t *testing.T, output, wantJPEG, wantAudio []byte, codecTag uint16, bitDepth uint64) {
	t.Helper()
	segment := testMKVSegment(t, output)

	tracksElement := testElementByID(t, segment, 0x1654AE6B)
	trackEntries, err := parseTestEBML(tracksElement.data)
	if err != nil {
		t.Fatalf("parse Matroska Tracks: %v", err)
	}
	entries := testElementsByID(t, trackEntries, 0xAE)
	if len(entries) != 2 {
		t.Fatalf("track count = %d, want 2 (MJPEG + audio)", len(entries))
	}

	var videoTrack, audioTrack uint64
	wantPrivate := testExpectedAudioCodecPrivate(codecTag)
	for _, entry := range entries {
		children, err := parseTestEBML(entry.data)
		if err != nil {
			t.Fatalf("parse TrackEntry: %v", err)
		}
		trackNumber := testElementUint(t, children, 0xD7)
		trackType := testElementUint(t, children, 0x83)
		codecID := string(testElementByID(t, children, 0x86).data)
		if trackType == 1 && codecID == "V_MJPEG" {
			videoTrack = trackNumber
			continue
		}
		if trackType == 2 && codecID == "A_MS/ACM" {
			audioTrack = trackNumber
			if got := testElementByID(t, children, 0x63A2).data; !bytes.Equal(got, wantPrivate) {
				t.Fatalf("audio CodecPrivate = %x, want %x", got, wantPrivate)
			}
			audio := testElementByID(t, children, 0xE1)
			audioChildren, err := parseTestEBML(audio.data)
			if err != nil {
				t.Fatalf("parse audio track settings: %v", err)
			}
			if got := testFloatElement(t, audioChildren, 0xB5); got != 8000 {
				t.Fatalf("audio sample rate = %v, want 8000", got)
			}
			if got := testElementUint(t, audioChildren, 0x9F); got != 1 {
				t.Fatalf("audio channels = %d, want 1", got)
			}
			if got := testElementUint(t, audioChildren, 0x6264); got != bitDepth {
				t.Fatalf("audio bit depth = %d, want %d", got, bitDepth)
			}
		}
	}
	if videoTrack == 0 || audioTrack == 0 {
		t.Fatalf("missing expected tracks: MJPEG=%d audio=%d", videoTrack, audioTrack)
	}

	var gotVideo, gotAudio [][]byte
	for _, cluster := range testElementsByID(t, segment, 0x1F43B675) {
		children, err := parseTestEBML(cluster.data)
		if err != nil {
			t.Fatalf("parse Cluster: %v", err)
		}
		for _, block := range testElementsByID(t, children, 0xA3) {
			trackNumber, payload, err := parseTestSimpleBlock(block.data)
			if err != nil {
				t.Fatalf("parse SimpleBlock: %v", err)
			}
			switch trackNumber {
			case videoTrack:
				gotVideo = append(gotVideo, payload)
			case audioTrack:
				gotAudio = append(gotAudio, payload)
			}
		}
	}
	if len(gotVideo) != 1 || !bytes.Equal(gotVideo[0], wantJPEG) {
		t.Fatalf("MJPEG packet mismatch: got %d packet(s), first packet size %d, want one %d-byte original JPEG", len(gotVideo), firstTestPacketSize(gotVideo), len(wantJPEG))
	}
	if len(gotAudio) != 1 || !bytes.Equal(gotAudio[0], wantAudio) {
		t.Fatalf("compressed audio packet mismatch: got %d packet(s), first packet size %d, want one unchanged %d-byte packet", len(gotAudio), firstTestPacketSize(gotAudio), len(wantAudio))
	}
}

func testExpectedAudioCodecPrivate(formatTag uint16) []byte {
	switch formatTag {
	case 0x0006:
		return []byte{
			0x06, 0x00, 0x01, 0x00,
			0x40, 0x1f, 0x00, 0x00,
			0x40, 0x1f, 0x00, 0x00,
			0x01, 0x00, 0x08, 0x00,
			0x00, 0x00,
		}
	case 0x0011:
		return []byte{
			0x11, 0x00, 0x01, 0x00,
			0x40, 0x1f, 0x00, 0x00,
			0xd7, 0x0f, 0x00, 0x00,
			0x00, 0x01, 0x04, 0x00,
			0x02, 0x00, 0xf9, 0x01,
		}
	default:
		panic(fmt.Sprintf("unexpected WAVE format tag 0x%04x", formatTag))
	}
}

func firstTestPacketSize(packets [][]byte) int {
	if len(packets) == 0 {
		return 0
	}
	return len(packets[0])
}
