package v380

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"io"
	"log"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestLANHandshakeAndJPEGOutput(t *testing.T) {
	if _, err := exec.LookPath("ffprobe"); err != nil {
		t.Skip("ffprobe not installed")
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	port := ln.Addr().(*net.TCPAddr).Port

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	serverErr := make(chan error, 1)
	go func() {
		const (
			deviceID = uint32(1234)
			ticket   = uint32(0x12345678)
		)

		// Connection 1: authentication.
		authConn, err := ln.Accept()
		if err != nil {
			serverErr <- err
			return
		}

		authReq := make([]byte, 520)
		if _, err := io.ReadFull(authConn, authReq); err != nil {
			_ = authConn.Close()
			serverErr <- err
			return
		}
		if getU32(authReq, 0) != cmdAuthRequest {
			_ = authConn.Close()
			serverErr <- errors.New("wrong auth command")
			return
		}

		authResp := make([]byte, 256)
		putU32(authResp, 0, cmdAuthResponse)
		putU32(authResp, 4, 1001)
		authResp[12] = 30 // old firmware: no media decryption
		putU32(authResp, 13, ticket)
		putU32(authResp, 17, 0x87654321)
		if err := writeAllConn(authConn, authResp); err != nil {
			_ = authConn.Close()
			serverErr <- err
			return
		}
		_ = authConn.Close()

		// Connection 2: command 377 / 477 session handshake.
		controlConn, err := ln.Accept()
		if err != nil {
			serverErr <- err
			return
		}
		defer controlConn.Close()

		sessionReq := make([]byte, 256)
		if _, err := io.ReadFull(controlConn, sessionReq); err != nil {
			serverErr <- fmt.Errorf("read command 377: %w", err)
			return
		}
		if getU32(sessionReq, 0) != 377 {
			serverErr <- fmt.Errorf("session command = %d, want 377", getU32(sessionReq, 0))
			return
		}
		if getU32(sessionReq, 4) != deviceID {
			serverErr <- fmt.Errorf("session device ID = %#x, want %#x", getU32(sessionReq, 4), deviceID)
			return
		}
		if getU32(sessionReq, 8) != ticket {
			serverErr <- fmt.Errorf("session ticket = %#x, want %#x", getU32(sessionReq, 8), ticket)
			return
		}

		sessionResp := make([]byte, 16)
		putU32(sessionResp, 0, 477)
		putU32(sessionResp, 4, 1001)
		if err := writeAllConn(controlConn, sessionResp); err != nil {
			serverErr <- fmt.Errorf("write command 477: %w", err)
			return
		}

		// Connection 3: stream login and media.
		streamConn, err := ln.Accept()
		if err != nil {
			serverErr <- err
			return
		}
		defer streamConn.Close()

		streamReq := make([]byte, 256)
		if _, err := io.ReadFull(streamConn, streamReq); err != nil {
			serverErr <- err
			return
		}
		if getU32(streamReq, 0) != cmdStreamLogin {
			serverErr <- errors.New("wrong stream login command")
			return
		}
		if getU32(streamReq, 4) != deviceID {
			serverErr <- fmt.Errorf("stream device ID = %#x, want %#x", getU32(streamReq, 4), deviceID)
			return
		}
		if getU32(streamReq, 14) != ticket {
			serverErr <- fmt.Errorf("stream ticket = %#x, want %#x", getU32(streamReq, 14), ticket)
			return
		}

		// Command 301: audio enabled, high video quality.
		if got := getU32(streamReq, 22); got != 0x1001 {
			serverErr <- fmt.Errorf("command 301 audio selector = %#x, want 0x1001", got)
			return
		}
		if got := getU32(streamReq, 26); got != 1 {
			serverErr <- fmt.Errorf("command 301 video quality = %d, want 1", got)
			return
		}
		if !bytes.Equal(streamReq[30:33], []byte{1, 1, 1}) {
			serverErr <- fmt.Errorf("command 301 bytes 30-32 = %x, want 010101", streamReq[30:33])
			return
		}

		streamResp := make([]byte, 32)
		putU32(streamResp, 0, 401)
		putU32(streamResp, 4, 0)
		putU16(streamResp, 8, 20)
		putU32(streamResp, 10, 32)
		putU32(streamResp, 14, 24)
		if err := writeAllConn(streamConn, streamResp); err != nil {
			serverErr <- err
			return
		}

		// Command 303: start stream.
		start := make([]byte, 256)
		if _, err := io.ReadFull(streamConn, start); err != nil {
			serverErr <- fmt.Errorf("read command 303: %w", err)
			return
		}
		if getU32(start, 0) != cmdStartStream {
			serverErr <- errors.New("wrong start-stream command")
			return
		}
		if getU32(start, 4) != 0x3001 {
			serverErr <- fmt.Errorf("command 303 parameter = %#x, want 0x3001", getU32(start, 4))
			return
		}

		// Command 0x2101: audio enabled.
		mediaMode := make([]byte, 16)
		if _, err := io.ReadFull(streamConn, mediaMode); err != nil {
			serverErr <- fmt.Errorf("read command 0x2101: %w", err)
			return
		}
		if getU32(mediaMode, 0) != cmdStartMedia {
			serverErr <- fmt.Errorf("media command = %#x, want %#x", getU32(mediaMode, 0), cmdStartMedia)
			return
		}
		if getU32(mediaMode, 8) != 0x1001 {
			serverErr <- fmt.Errorf("command 0x2101 audio selector = %#x, want 0x1001", getU32(mediaMode, 8))
			return
		}
		if getU32(mediaMode, 12) != 0 {
			serverErr <- fmt.Errorf("command 0x2101 trailing field = %#x, want 0", getU32(mediaMode, 12))
			return
		}

		// Send one unencrypted JPEG frame.
		img := image.NewRGBA(image.Rect(0, 0, 32, 24))
		for y := 0; y < 24; y++ {
			for x := 0; x < 32; x++ {
				img.Set(x, y, color.RGBA{
					R: uint8(x * 5),
					G: uint8(y * 7),
					B: 90,
					A: 255,
				})
			}
		}

		var jpegData bytes.Buffer
		if err := jpeg.Encode(&jpegData, img, &jpeg.Options{Quality: 75}); err != nil {
			serverErr <- err
			return
		}

		inner := make([]byte, 16+jpegData.Len())
		binary.LittleEndian.PutUint32(inner[0:4], 1)
		binary.LittleEndian.PutUint16(inner[4:6], 1)
		binary.LittleEndian.PutUint16(inner[6:8], 4)
		copy(inner[16:], jpegData.Bytes())

		fragHeader := make([]byte, 12)
		fragHeader[0], fragHeader[1] = 0x7f, 0x09
		putU16(fragHeader, 3, 1)
		putU16(fragHeader, 5, 0)
		putU16(fragHeader, 7, uint16(len(inner)))

		if err := writeAllConn(streamConn, append(fragHeader, inner...)); err != nil {
			serverErr <- err
			return
		}

		time.Sleep(100 * time.Millisecond)
		cancel()
		serverErr <- nil
	}()

	var output bytes.Buffer
	logger := log.New(io.Discard, "", 0)
	client := NewClient(Config{IP: "127.0.0.1", Port: port, DeviceID: 1234, Username: "admin", Password: "test", FPS: 4}, logger)
	runErr := client.Run(ctx, &output)
	if !errors.Is(runErr, context.Canceled) {
		t.Fatalf("Run() error=%v, want context.Canceled", runErr)
	}
	if err := <-serverErr; err != nil {
		t.Fatal(err)
	}
	if output.Len() == 0 {
		t.Fatal("no Matroska bytes were written")
	}

	path := filepath.Join(t.TempDir(), "lan.mkv")
	if err := os.WriteFile(path, output.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	probe := exec.Command("ffprobe", "-v", "error", "-select_streams", "v:0", "-show_entries", "stream=codec_name,width,height", "-of", "default=noprint_wrappers=1", path)
	data, err := probe.CombinedOutput()
	if err != nil {
		t.Fatalf("ffprobe rejected LAN output: %v\n%s", err, data)
	}
	for _, want := range []string{"codec_name=mjpeg", "width=32", "height=24"} {
		if !strings.Contains(string(data), want) {
			t.Fatalf("ffprobe output missing %q:\n%s", want, data)
		}
	}
}
