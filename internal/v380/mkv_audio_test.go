package v380

import (
	"bytes"
	"image"
	"image/color"
	"image/jpeg"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestVideoMuxerWritesJPEGAndPCMAAudioTracks(t *testing.T) {
	if _, err := exec.LookPath("ffprobe"); err != nil {
		t.Skip("ffprobe not installed")
	}
	img := image.NewRGBA(image.Rect(0, 0, 32, 24))
	for y := 0; y < 24; y++ {
		for x := 0; x < 32; x++ {
			img.Set(x, y, color.RGBA{R: uint8(x * 5), G: uint8(y * 7), B: 90, A: 255})
		}
	}
	var jpg bytes.Buffer
	if err := jpeg.Encode(&jpg, img, &jpeg.Options{Quality: 75}); err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	mux := newVideoMuxer(&out, 32, 24, 4, log.New(os.Stderr, "", 0))
	if err := mux.SetAudioFormat(8000, 1, 8); err != nil {
		t.Fatal(err)
	}
	if err := mux.WriteJPEG(jpg.Bytes(), 0); err != nil {
		t.Fatal(err)
	}
	if err := mux.WriteAudio(bytes.Repeat([]byte{0xD5}, 160)); err != nil {
		t.Fatal(err)
	}
	if err := mux.Close(); err != nil {
		t.Fatal(err)
	}

	path := filepath.Join(t.TempDir(), "video-audio.mkv")
	if err := os.WriteFile(path, out.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("ffprobe", "-v", "error", "-show_entries", "stream=codec_name,codec_type,width,height,sample_rate,channels", "-of", "default=noprint_wrappers=1", path)
	data, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("ffprobe rejected audio/video Matroska: %v\n%s", err, data)
	}
	got := string(data)
	for _, want := range []string{"codec_name=mjpeg", "codec_type=video", "width=32", "height=24", "codec_name=pcm_alaw", "codec_type=audio", "sample_rate=8000", "channels=1"} {
		if !strings.Contains(got, want) {
			t.Fatalf("ffprobe output missing %q:\n%s", want, got)
		}
	}
	if _, err := exec.LookPath("ffmpeg"); err == nil {
		decode := exec.Command("ffmpeg", "-v", "error", "-i", path, "-map", "0:a:0", "-f", "null", "-")
		if data, err := decode.CombinedOutput(); err != nil {
			t.Fatalf("ffmpeg could not decode Matroska PCMA track: %v\n%s", err, data)
		}
	}
}
