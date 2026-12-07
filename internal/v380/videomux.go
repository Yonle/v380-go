package v380

import (
	"fmt"
	"io"
	"log"
	"time"
)

const (
	muxProbeWindow  = 750 * time.Millisecond
	maxPendingBytes = 16 * 1024 * 1024
)

type muxFrame struct {
	codec videoCodec
	jpeg  []byte
	nals  [][]byte
	key   bool
	at    time.Time
}

type videoMuxer struct {
	out    io.Writer
	width  int
	height int
	fps    int
	logger *log.Logger

	started time.Time
	writer  *mkvWriter

	hasH264   bool
	hasJPEG   bool
	trackH264 uint64
	trackJPEG uint64

	pending  []muxFrame
	pendingB int
}

func newVideoMuxer(out io.Writer, width, height, fps int, logger *log.Logger) *videoMuxer {
	if logger == nil {
		logger = log.New(io.Discard, "", 0)
	}
	return &videoMuxer{out: out, width: width, height: height, fps: fps, logger: logger}
}

func (m *videoMuxer) SetDimensions(width, height int) {
	if m.writer != nil {
		return
	}
	if width > 0 {
		m.width = width
	}
	if height > 0 {
		m.height = height
	}
}

func (m *videoMuxer) WriteJPEG(jpeg []byte, cameraTS uint64) error {
	_ = cameraTS // The C# source does not establish the timestamp's unit.
	var err error
	jpeg, _, err = normalizeJPEG(jpeg)
	if err != nil {
		return fmt.Errorf("invalid JPEG frame: %w", err)
	}
	now := time.Now()
	m.noteStart(now)
	if m.writer != nil {
		if m.trackJPEG == 0 {
			return fmt.Errorf("received JPEG after Matroska header was written without an MJPEG track")
		}
		return m.writer.WriteVideo(m.trackJPEG, m.pts(now), jpeg, true)
	}

	if len(jpeg) > maxPendingBytes-m.pendingB {
		return fmt.Errorf("video startup probe exceeded %d MiB before Matroska header initialization", maxPendingBytes/(1024*1024))
	}
	frame := muxFrame{codec: codecMJPEG, jpeg: append([]byte(nil), jpeg...), key: true, at: now}
	m.appendPending(frame, len(jpeg))
	m.hasJPEG = true
	return m.maybeStart(now, false)
}

func (m *videoMuxer) WriteH264(annexB []byte, keyHint bool, cameraTS uint64) error {
	_ = cameraTS
	nals, err := splitAnnexB(annexB)
	if err != nil {
		return fmt.Errorf("H.264 frame: %w", err)
	}
	return m.writeH264Nals(nals, keyHint)
}

func (m *videoMuxer) WriteAlternateVideo(annexB []byte, keyHint bool, cameraTS uint64) error {
	_ = cameraTS
	nals, err := splitAnnexB(annexB)
	if err != nil {
		return fmt.Errorf("alternate video frame: %w", err)
	}
	for _, n := range nals {
		if len(n) == 0 {
			continue
		}
		nt := (n[0] >> 1) & 0x3f
		if nt == 32 || nt == 33 || nt == 34 {
			return fmt.Errorf("V380 alternate-video type appears to be HEVC (NAL type %d); HEVC Matroska CodecPrivate is not implemented yet", nt)
		}
	}
	return m.writeH264Nals(nals, keyHint)
}

func (m *videoMuxer) writeH264Nals(nals [][]byte, keyHint bool) error {
	now := time.Now()
	m.noteStart(now)
	key := keyHint || isH264Keyframe(nals)
	if m.writer != nil {
		if m.trackH264 == 0 {
			return fmt.Errorf("received H.264 after Matroska header was written without an AVC track")
		}
		return m.writeH264Sample(nals, key, now)
	}

	size := totalNALBytes(nals)
	if size > maxPendingBytes-m.pendingB {
		return fmt.Errorf("video startup probe exceeded %d MiB before AVC SPS/PPS arrived", maxPendingBytes/(1024*1024))
	}
	m.appendPending(muxFrame{codec: codecH264, nals: cloneNALs(nals), key: key, at: now}, size)
	m.hasH264 = true
	return m.maybeStart(now, false)
}

func (m *videoMuxer) noteStart(now time.Time) {
	if m.started.IsZero() {
		m.started = now
	}
}

func (m *videoMuxer) appendPending(frame muxFrame, size int) {
	m.pending = append(m.pending, frame)
	m.pendingB += size
}

func (m *videoMuxer) pts(at time.Time) time.Duration {
	pts := at.Sub(m.started)
	if pts < 0 {
		return 0
	}
	return pts
}

// maybeStart waits briefly before committing the Matroska track table. If both
// V380 video types are seen during that window, both tracks are declared up
// front; Matroska cannot add a new track after the Tracks element is written.
func (m *videoMuxer) maybeStart(now time.Time, force bool) error {
	if m.writer != nil || len(m.pending) == 0 {
		return nil
	}

	var sps, pps []byte
	for _, frame := range m.pending {
		if frame.codec != codecH264 {
			continue
		}
		fsps, fpps := h264ParameterSets(frame.nals)
		if sps == nil && fsps != nil {
			sps = fsps
		}
		if pps == nil && fpps != nil {
			pps = fpps
		}
	}
	h264Ready := len(sps) > 0 && len(pps) > 0
	probeExpired := force || now.Sub(m.started) >= muxProbeWindow

	var tracks []mkvTrackSpec
	switch {
	case m.hasH264 && h264Ready && (m.hasJPEG || probeExpired):
		avcc := makeAVCC(sps, pps)
		if len(avcc) == 0 {
			return fmt.Errorf("could not build AVCDecoderConfigurationRecord from SPS/PPS")
		}
		tracks = append(tracks, mkvTrackSpec{Number: 1, Codec: codecH264, Width: m.width, Height: m.height, FPS: m.fps, AVCC: avcc})
		m.trackH264 = 1
		if m.hasJPEG {
			tracks = append(tracks, mkvTrackSpec{Number: 2, Codec: codecMJPEG, Width: m.width, Height: m.height, FPS: m.fps})
			m.trackJPEG = 2
		}
	case !m.hasH264 && m.hasJPEG && probeExpired:
		tracks = append(tracks, mkvTrackSpec{Number: 1, Codec: codecMJPEG, Width: m.width, Height: m.height, FPS: m.fps})
		m.trackJPEG = 1
	case force && m.hasH264 && !h264Ready:
		return fmt.Errorf("stream ended before AVC SPS/PPS arrived; buffered %d bytes", m.pendingB)
	default:
		return nil
	}

	writer, err := newMKVWriter(m.out, tracks...)
	if err != nil {
		return err
	}
	m.writer = writer
	if m.trackH264 != 0 && m.trackJPEG != 0 {
		m.logger.Printf("[MUX] Matroska initialized: AVC + MJPEG tracks (%dx%d)", m.width, m.height)
	} else if m.trackH264 != 0 {
		m.logger.Printf("[MUX] Matroska initialized: H.264/AVC %dx%d", m.width, m.height)
	} else {
		m.logger.Printf("[MUX] Matroska initialized: MJPEG %dx%d", m.width, m.height)
	}

	for _, frame := range m.pending {
		if err := m.writeFrame(frame); err != nil {
			return err
		}
	}
	m.pending = nil
	m.pendingB = 0
	return nil
}

func (m *videoMuxer) writeFrame(frame muxFrame) error {
	switch frame.codec {
	case codecMJPEG:
		if m.trackJPEG == 0 {
			return fmt.Errorf("internal mux error: no MJPEG track declared")
		}
		return m.writer.WriteVideo(m.trackJPEG, m.pts(frame.at), frame.jpeg, true)
	case codecH264:
		if m.trackH264 == 0 {
			return fmt.Errorf("internal mux error: no AVC track declared")
		}
		return m.writeH264Sample(frame.nals, frame.key, frame.at)
	default:
		return fmt.Errorf("unsupported pending video codec %d", frame.codec)
	}
}

func (m *videoMuxer) writeH264Sample(nals [][]byte, keyHint bool, at time.Time) error {
	sample := annexBToAVCC(nals)
	key := keyHint || isH264Keyframe(nals)
	return m.writer.WriteVideo(m.trackH264, m.pts(at), sample, key)
}

func (m *videoMuxer) Close() error {
	if m.writer == nil {
		if err := m.maybeStart(time.Now(), true); err != nil {
			return err
		}
	}
	if m.writer != nil {
		return m.writer.Close()
	}
	if len(m.pending) > 0 {
		return fmt.Errorf("stream ended before a valid Matroska video track could be initialized")
	}
	return nil
}

func cloneNALs(nals [][]byte) [][]byte {
	out := make([][]byte, len(nals))
	for i := range nals {
		out[i] = append([]byte(nil), nals[i]...)
	}
	return out
}

func totalNALBytes(nals [][]byte) int {
	n := 0
	for _, p := range nals {
		n += len(p)
	}
	return n
}
