package v380

import (
	"bytes"
	"image"
	"image/color"
	"image/jpeg"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestMJPEGMatroskaReadableByFFprobe(t *testing.T) {
	if _, err := exec.LookPath("ffprobe"); err != nil {
		t.Skip("ffprobe not installed")
	}
	img := image.NewRGBA(image.Rect(0, 0, 32, 24))
	for y := 0; y < 24; y++ {
		for x := 0; x < 32; x++ {
			img.Set(x, y, color.RGBA{R: uint8(x * 7), G: uint8(y * 9), B: 80, A: 255})
		}
	}
	var jpg bytes.Buffer
	if err := jpeg.Encode(&jpg, img, &jpeg.Options{Quality: 75}); err != nil {
		t.Fatal(err)
	}

	var mkv bytes.Buffer
	w, err := newMKVWriter(&mkv, mkvTrackSpec{Number: 1, Codec: codecMJPEG, Width: 32, Height: 24, FPS: 4})
	if err != nil {
		t.Fatal(err)
	}
	if err := w.WriteVideo(1, 0, jpg.Bytes(), true); err != nil {
		t.Fatal(err)
	}
	if err := w.WriteVideo(1, 250*time.Millisecond, jpg.Bytes(), true); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}

	path := filepath.Join(t.TempDir(), "stream.mkv")
	if err := os.WriteFile(path, mkv.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("ffprobe", "-v", "error", "-select_streams", "v:0", "-show_entries", "stream=codec_name,width,height", "-of", "default=noprint_wrappers=1", path)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("ffprobe rejected Matroska: %v\n%s", err, out)
	}
	text := string(out)
	for _, want := range []string{"codec_name=mjpeg", "width=32", "height=24"} {
		if !strings.Contains(text, want) {
			t.Fatalf("ffprobe output missing %q:\n%s", want, text)
		}
	}
}

func TestH264MatroskaReadableByFFprobe(t *testing.T) {
	if _, err := exec.LookPath("ffprobe"); err != nil {
		t.Skip("ffprobe not installed")
	}
	annexB, err := os.ReadFile("testdata/frame.h264")
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	logger := log.New(io.Discard, "", 0)
	mux := newVideoMuxer(&out, 32, 24, 4, logger)
	if err := mux.WriteH264(annexB, true, 0); err != nil {
		t.Fatal(err)
	}
	if err := mux.Close(); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "stream.mkv")
	if err := os.WriteFile(path, out.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("ffprobe", "-v", "error", "-select_streams", "v:0", "-show_entries", "stream=codec_name,width,height", "-of", "default=noprint_wrappers=1", path)
	data, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("ffprobe rejected AVC Matroska: %v\n%s", err, data)
	}
	for _, want := range []string{"codec_name=h264", "width=32", "height=24"} {
		if !strings.Contains(string(data), want) {
			t.Fatalf("ffprobe output missing %q:\n%s", want, data)
		}
	}
}

func TestMatroskaCanCarryAVCAndMJPEGTracks(t *testing.T) {
	if _, err := exec.LookPath("ffprobe"); err != nil {
		t.Skip("ffprobe not installed")
	}
	annexB, err := os.ReadFile("testdata/frame.h264")
	if err != nil {
		t.Fatal(err)
	}
	img := image.NewRGBA(image.Rect(0, 0, 32, 24))
	for y := 0; y < 24; y++ {
		for x := 0; x < 32; x++ {
			img.Set(x, y, color.RGBA{R: uint8(x * 3), G: uint8(y * 5), B: 110, A: 255})
		}
	}
	var jpg bytes.Buffer
	if err := jpeg.Encode(&jpg, img, &jpeg.Options{Quality: 75}); err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	mux := newVideoMuxer(&out, 32, 24, 4, log.New(io.Discard, "", 0))
	if err := mux.WriteJPEG(jpg.Bytes(), 0); err != nil {
		t.Fatal(err)
	}
	if err := mux.WriteH264(annexB, true, 0); err != nil {
		t.Fatal(err)
	}
	if err := mux.Close(); err != nil {
		t.Fatal(err)
	}

	path := filepath.Join(t.TempDir(), "dual-track.mkv")
	if err := os.WriteFile(path, out.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("ffprobe", "-v", "error", "-show_entries", "stream=codec_name,codec_type", "-of", "csv=p=0", path)
	data, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("ffprobe rejected dual-track Matroska: %v\n%s", err, data)
	}
	got := string(data)
	if !strings.Contains(got, "h264,video") || !strings.Contains(got, "mjpeg,video") {
		t.Fatalf("expected AVC and MJPEG tracks, got:\n%s", got)
	}
}
