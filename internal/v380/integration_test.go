package v380

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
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
		// Connection 1: ticket/auth exchange.
		authConn, err := ln.Accept()
		if err != nil {
			serverErr <- err
			return
		}
		authReq := make([]byte, 520)
		if _, err := io.ReadFull(authConn, authReq); err != nil {
			authConn.Close()
			serverErr <- err
			return
		}
		if getU32(authReq, 0) != cmdAuthRequest {
			authConn.Close()
			serverErr <- errors.New("wrong auth command")
			return
		}
		authResp := make([]byte, 256)
		putU32(authResp, 0, cmdAuthResponse)
		putU32(authResp, 4, 1001)
		authResp[12] = 30 // old firmware: no media decryption
		putU32(authResp, 13, 0x12345678)
		putU32(authResp, 17, 0x87654321)
		if _, err := authConn.Write(authResp); err != nil {
			authConn.Close()
			serverErr <- err
			return
		}
		authConn.Close()

		// Connection 2: LAN stream login and media start.
		streamConn, err := ln.Accept()
		if err != nil {
			serverErr <- err
			return
		}
		streamReq := make([]byte, 256)
		if _, err := io.ReadFull(streamConn, streamReq); err != nil {
			streamConn.Close()
			serverErr <- err
			return
		}
		if getU32(streamReq, 0) != cmdStreamLogin {
			streamConn.Close()
			serverErr <- errors.New("wrong stream login command")
			return
		}
		streamResp := make([]byte, 32) // version-31 style short reply shape
		putU32(streamResp, 0, 401)
		putU32(streamResp, 4, 0)
		putU16(streamResp, 8, 20)
		putU32(streamResp, 10, 32)
		putU32(streamResp, 14, 24)
		if _, err := streamConn.Write(streamResp); err != nil {
			streamConn.Close()
			serverErr <- err
			return
		}

		start := make([]byte, 272)
		if _, err := io.ReadFull(streamConn, start); err != nil {
			streamConn.Close()
			serverErr <- err
			return
		}
		if getU32(start, 0) != cmdStartStream || getU32(start[256:], 0) != cmdStartMedia {
			streamConn.Close()
			serverErr <- errors.New("wrong media start sequence")
			return
		}

		img := image.NewRGBA(image.Rect(0, 0, 32, 24))
		for y := 0; y < 24; y++ {
			for x := 0; x < 32; x++ {
				img.Set(x, y, color.RGBA{R: uint8(x * 5), G: uint8(y * 7), B: 90, A: 255})
			}
		}
		var jpegData bytes.Buffer
		if err := jpeg.Encode(&jpegData, img, &jpeg.Options{Quality: 75}); err != nil {
			streamConn.Close()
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
		if _, err := streamConn.Write(append(fragHeader, inner...)); err != nil {
			streamConn.Close()
			serverErr <- err
			return
		}
		time.Sleep(100 * time.Millisecond) // let the client consume the complete media packet
		cancel()
		streamConn.Close()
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
