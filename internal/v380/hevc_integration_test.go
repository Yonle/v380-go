package v380

import (
	"bytes"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func readHEVCFixture(t *testing.T) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "frame.hevc"))
	if err != nil {
		t.Fatalf("read HEVC fixture: %v", err)
	}
	if len(data) == 0 {
		t.Fatal("HEVC fixture is empty")
	}
	return data
}

func TestHEVCFixtureContainsRequiredParameterSets(t *testing.T) {
	nals, err := splitAnnexB(readHEVCFixture(t))
	if err != nil {
		t.Fatalf("split HEVC Annex-B fixture: %v", err)
	}

	vps, sps, pps := hevcParameterSets(nals)
	if len(vps) == 0 || len(sps) == 0 || len(pps) == 0 {
		t.Fatalf("fixture parameter sets missing: VPS=%d SPS=%d PPS=%d", len(vps), len(sps), len(pps))
	}

	hvcc, err := buildHEVCCodecPrivate(vps, sps, pps)
	if err != nil {
		t.Fatalf("build hvcC from real encoder output: %v", err)
	}
	if len(hvcc) < 23 || hvcc[0] != 1 {
		t.Fatalf("invalid hvcC generated from fixture: %x", hvcc)
	}
}

func TestHEVCMatroskaReadableAndDecodable(t *testing.T) {
	ffprobe, err := exec.LookPath("ffprobe")
	if err != nil {
		t.Skip("ffprobe not installed")
	}
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg not installed")
	}

	var output bytes.Buffer
	mux := newVideoMuxer(&output, 64, 48, 2, log.New(io.Discard, "", 0))
	if err := mux.WriteH265(readHEVCFixture(t), true, 0); err != nil {
		t.Fatalf("WriteH265() error: %v", err)
	}
	if err := mux.Close(); err != nil {
		t.Fatalf("Close() error: %v", err)
	}

	path := filepath.Join(t.TempDir(), "hevc.mkv")
	if err := os.WriteFile(path, output.Bytes(), 0o600); err != nil {
		t.Fatalf("write Matroska output: %v", err)
	}

	probe := exec.Command(ffprobe, "-v", "error", "-select_streams", "v:0",
		"-show_entries", "stream=codec_name,width,height", "-of", "default=noprint_wrappers=1", path)
	probeOutput, err := probe.CombinedOutput()
	if err != nil {
		t.Fatalf("ffprobe rejected HEVC Matroska: %v\n%s", err, probeOutput)
	}
	for _, want := range []string{"codec_name=hevc", "width=64", "height=48"} {
		if !strings.Contains(string(probeOutput), want) {
			t.Fatalf("ffprobe output missing %q:\n%s", want, probeOutput)
		}
	}

	decode := exec.Command(ffmpeg, "-v", "error", "-i", path, "-map", "0:v:0", "-f", "null", "-")
	if decoded, err := decode.CombinedOutput(); err != nil {
		t.Fatalf("ffmpeg could not decode HEVC Matroska: %v\n%s", err, decoded)
	}
}
