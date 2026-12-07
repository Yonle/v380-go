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
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestLANHandshakeAndG711AProducesPCMTrack(t *testing.T) {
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
		// Auth connection.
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
		ticket := uint32(0x12345678)
		authResp := make([]byte, 256)
		putU32(authResp, 0, cmdAuthResponse)
		putU32(authResp, 4, 1001)
		authResp[12] = 31
		putU32(authResp, 13, ticket)
		if _, err := authConn.Write(authResp); err != nil {
			_ = authConn.Close()
			serverErr <- err
			return
		}
		_ = authConn.Close()

		// Stream connection and login.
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
		if getU32(streamReq, 0) != cmdStreamLogin || getU32(streamReq, 22) != 4097 {
			serverErr <- errors.New("wrong stream login command or audio flag")
			return
		}
		streamResp := make([]byte, 32)
		putU32(streamResp, 0, 401)
		putU32(streamResp, 4, 0)
		putU16(streamResp, 8, 20) // non-21 communication version
		putU32(streamResp, 10, 32)
		putU32(streamResp, 14, 24)
		if _, err := streamConn.Write(streamResp); err != nil {
			serverErr <- err
			return
		}

		start := make([]byte, 256)
		if _, err := io.ReadFull(streamConn, start); err != nil {
			serverErr <- err
			return
		}
		if getU32(start, 0) != cmdStartStream {
			serverErr <- errors.New("wrong command 303 request")
			return
		}

		// Build a small valid JPEG frame, then apply the inverse of the
		// reference 4-of-5-block video transform so the client decrypts it.
		img := image.NewRGBA(image.Rect(0, 0, 32, 24))
		for y := 0; y < 24; y++ {
			for x := 0; x < 32; x++ {
				img.Set(x, y, color.RGBA{R: uint8(x * 5), G: uint8(y * 7), B: 90, A: 255})
			}
		}
		var jpegData bytes.Buffer
		if err := jpeg.Encode(&jpegData, img, &jpeg.Options{Quality: 75}); err != nil {
			serverErr <- err
			return
		}
		key := mediaKey(ticket)
		videoCipher := encryptVideoForTest(jpegData.Bytes(), key)
		audioPlain := bytes.Repeat([]byte{0xD5, 0x55, 0xAA, 0x2A}, 40)
		audioCipher := encryptAlignedForTest(audioPlain, key)

		if err := writeTestMediaFrame(streamConn, 0x09, 1, videoCipher); err != nil {
			serverErr <- err
			return
		}
		if err := writeTestMediaFrame(streamConn, 0x1A, 2, audioCipher); err != nil {
			serverErr <- err
			return
		}
		// Media has arrived. Keep the connection alive beyond the startup
		// fallback window and verify that 0x2101 is not sent unnecessarily.
		_ = streamConn.SetReadDeadline(time.Now().Add(streamStartupFallbackDelay + 300*time.Millisecond))
		extra := make([]byte, 16)
		n, readErr := streamConn.Read(extra)
		if n > 0 {
			serverErr <- fmt.Errorf("unexpected startup command after media arrived: %x", extra[:n])
			return
		}
		if readErr == nil {
			serverErr <- errors.New("zero-byte read while checking startup fallback")
			return
		}
		if ne, ok := readErr.(net.Error); !ok || !ne.Timeout() {
			serverErr <- fmt.Errorf("waiting for unexpected startup command: %w", readErr)
			return
		}
		cancel()
		serverErr <- nil
	}()

	var output bytes.Buffer
	client := NewClient(Config{IP: "127.0.0.1", Port: port, DeviceID: 1234, Username: "admin", Password: "test", FPS: 4}, log.New(io.Discard, "", 0))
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

	path := filepath.Join(t.TempDir(), "lan-audio.mkv")
	if err := os.WriteFile(path, output.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	probe := exec.Command("ffprobe", "-v", "error", "-show_entries", "stream=codec_name,codec_type,width,height,sample_rate,channels", "-of", "default=noprint_wrappers=1", path)
	data, err := probe.CombinedOutput()
	if err != nil {
		t.Fatalf("ffprobe rejected LAN audio output: %v\n%s", err, data)
	}
	got := string(data)
	for _, want := range []string{"codec_name=mjpeg", "codec_type=video", "codec_name=pcm_s16le", "codec_type=audio", "sample_rate=8000", "channels=1"} {
		if !strings.Contains(got, want) {
			t.Fatalf("ffprobe output missing %q:\n%s", want, got)
		}
	}
}

func writeTestMediaFrame(w io.Writer, typ byte, frameID uint32, payload []byte) error {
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

func encryptAlignedForTest(plain, key []byte) []byte {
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

func encryptVideoForTest(plain, key []byte) []byte {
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
