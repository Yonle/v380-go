package v380

import (
	"fmt"
	"io"
	"log"
	"strings"
	"time"
)

const (
	muxProbeWindow  = 750 * time.Millisecond
	maxPendingBytes = 16 * 1024 * 1024
)

type muxFrame struct {
	codec mediaCodec
	jpeg  []byte
	nals  [][]byte
	audio []byte
	key   bool
	pts   time.Duration
}

type videoMuxer struct {
	out    io.Writer
	width  int
	height int
	logger *log.Logger

	started time.Time
	writer  *mkvWriter

	trackEnd       [2]time.Duration
	lastOutputPTS  [2]time.Duration
	trackHasOutput [2]bool
	sessionBasePTS time.Duration
	sessionStarted time.Time

	// Camera timestamps share one A/V clock within a media session.
	// BeginSession establishes a new origin after each reconnect.
	cameraClockStarted bool
	cameraOriginTS     uint64
	cameraOriginPTS    time.Duration

	hasH264   bool
	hasHEVC   bool
	hasJPEG   bool
	trackH264 uint64
	trackHEVC uint64
	trackJPEG uint64

	hasAudio             bool
	audioCodec           mediaCodec
	audioRate            int
	audioChannels        int
	audioBitDepth        int
	audioBlockAlign      int
	audioSamplesPerBlock int
	trackAudio           uint64

	pending  []muxFrame
	pendingB int
}

func newVideoMuxer(out io.Writer, width, height int, logger *log.Logger) *videoMuxer {
	if logger == nil {
		logger = log.New(io.Discard, "", 0)
	}

	now := time.Now()

	return &videoMuxer{
		out:            out,
		width:          width,
		height:         height,
		logger:         logger,
		sessionStarted: now,
	}
}

func (m *videoMuxer) BeginSession() {
	base := m.timelineEnd()

	// Ensure video timestamps advance across reconnects even when
	// the previous session's final frame duration is unknown.
	if m.trackHasOutput[0] && base <= m.lastOutputPTS[0] {
		base = m.lastOutputPTS[0] + time.Millisecond
	}

	m.sessionBasePTS = base
	m.sessionStarted = time.Now()

	m.cameraClockStarted = false
	m.cameraOriginTS = 0
	m.cameraOriginPTS = base

	m.logger.Printf("[MUX] new timestamp segment at %s", base)
}

func (m *videoMuxer) timelineEnd() time.Duration {
	end := max(m.trackEnd[0], m.trackEnd[1])

	for _, frame := range m.pending {
		frameEnd := frame.pts + m.frameDuration(frame)
		if frameEnd > end {
			end = frameEnd
		}
	}

	return end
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

// SetG711ALawFormat declares raw G.711 A-law (PCMA) audio for
// WriteG711ALaw. The payload is stored unchanged in Matroska.
func (m *videoMuxer) SetG711ALawFormat(sampleRate, channels int) error {
	return m.setAudioFormat(codecPCMA, sampleRate, channels, 8, 0, 0)
}

// SetIMAADPCMFormat declares standard Microsoft IMA ADPCM audio for
// WriteIMAADPCM. blockAlign is the byte size of one encoded ADPCM block;
// samples-per-block is derived from the Microsoft IMA ADPCM block layout.
func (m *videoMuxer) SetIMAADPCMFormat(sampleRate, channels, blockAlign int) error {
	samplesPerBlock := imaADPCMSamplesPerBlock(blockAlign, channels)
	return m.setAudioFormat(codecIMAADPCM, sampleRate, channels, 4, blockAlign, samplesPerBlock)
}

func (m *videoMuxer) setAudioFormat(codec mediaCodec, sampleRate, channels, bitDepth, blockAlign, samplesPerBlock int) error {
	if sampleRate <= 0 || sampleRate > 192000 {
		return fmt.Errorf("invalid audio sample rate %d", sampleRate)
	}
	if channels <= 0 || channels > 8 {
		return fmt.Errorf("invalid audio channel count %d", channels)
	}
	switch codec {
	case codecPCMA:
		if bitDepth != 8 {
			return fmt.Errorf("G.711 A-law requires 8-bit samples, got %d", bitDepth)
		}
	case codecIMAADPCM:
		if channels > 2 {
			return fmt.Errorf("IMA ADPCM supports 1 or 2 channels, got %d", channels)
		}
		if bitDepth != 4 {
			return fmt.Errorf("IMA ADPCM requires 4-bit samples, got %d", bitDepth)
		}
		if blockAlign <= channels*4 || blockAlign > 0xffff {
			return fmt.Errorf("invalid IMA ADPCM block alignment %d", blockAlign)
		}
		if samplesPerBlock <= 1 || samplesPerBlock > 0xffff {
			return fmt.Errorf("invalid IMA ADPCM samples per block %d", samplesPerBlock)
		}
	default:
		return fmt.Errorf("unsupported audio codec %d", codec)
	}

	if m.writer != nil {
		if m.hasAudio &&
			m.audioCodec == codec &&
			m.audioRate == sampleRate &&
			m.audioChannels == channels &&
			m.audioBitDepth == bitDepth &&
			m.audioBlockAlign == blockAlign &&
			m.audioSamplesPerBlock == samplesPerBlock {
			return nil
		}
		return fmt.Errorf("cannot add or change audio track after Matroska header was written")
	}
	if m.hasAudio &&
		(m.audioCodec != codec ||
			m.audioRate != sampleRate ||
			m.audioChannels != channels ||
			m.audioBitDepth != bitDepth ||
			m.audioBlockAlign != blockAlign ||
			m.audioSamplesPerBlock != samplesPerBlock) {
		return fmt.Errorf("audio format changed during stream")
	}

	m.hasAudio = true
	m.audioCodec = codec
	m.audioRate = sampleRate
	m.audioChannels = channels
	m.audioBitDepth = bitDepth
	m.audioBlockAlign = blockAlign
	m.audioSamplesPerBlock = samplesPerBlock
	return nil
}

func (m *videoMuxer) WriteJPEG(jpeg []byte, cameraTS uint64) error {
	var err error
	jpeg, _, err = normalizeJPEG(jpeg)
	if err != nil {
		return fmt.Errorf("invalid JPEG frame: %w", err)
	}

	now := time.Now()
	m.noteStart(now)
	pts, err := m.cameraPTS(cameraTS, now)
	if err != nil {
		return fmt.Errorf("MJPEG timestamp: %w", err)
	}
	if m.writer != nil {
		if m.trackJPEG == 0 {
			return fmt.Errorf("received JPEG after Matroska header was written without an MJPEG track")
		}
		return m.writeFrame(muxFrame{
			codec: codecMJPEG,
			jpeg:  jpeg,
			key:   true,
			pts:   pts,
		})
	}

	if len(jpeg) > maxPendingBytes-m.pendingB {
		return fmt.Errorf("video startup probe exceeded %d MiB before Matroska header initialization", maxPendingBytes/(1024*1024))
	}
	frame := muxFrame{codec: codecMJPEG, jpeg: append([]byte(nil), jpeg...), key: true, pts: pts}
	m.appendPending(frame, len(jpeg))
	m.hasJPEG = true
	return m.maybeStart(now, false)
}

func (m *videoMuxer) WriteH264(annexB []byte, keyHint bool, cameraTS uint64) error {
	nals, err := splitAnnexB(annexB)
	if err != nil {
		return fmt.Errorf("H.264 frame: %w", err)
	}
	return m.writeH264Nals(nals, keyHint, cameraTS)
}

// WriteH265 accepts V380 frame types 0x28/0x29, whose payloads are HEVC Annex-B.
func (m *videoMuxer) WriteH265(annexB []byte, keyHint bool, cameraTS uint64) error {
	nals, err := splitAnnexB(annexB)
	if err != nil {
		return fmt.Errorf("H.265 frame: %w", err)
	}
	return m.writeH265Nals(nals, keyHint, cameraTS)
}

// WriteAlternateVideo is kept as a compatibility wrapper; V380Decoder identifies
// both alternate frame types as H.265.
func (m *videoMuxer) WriteAlternateVideo(annexB []byte, keyHint bool, cameraTS uint64) error {
	return m.WriteH265(annexB, keyHint, cameraTS)
}

func (m *videoMuxer) writeH265Nals(nals [][]byte, keyHint bool, cameraTS uint64) error {
	if len(nals) == 0 {
		return fmt.Errorf("H.265 frame contains no NAL units")
	}
	for _, nal := range nals {
		if len(nal) < 2 {
			return fmt.Errorf("H.265 NAL unit is shorter than its two-byte header")
		}
		if nal[0]&0x80 != 0 || nal[1]&0x07 == 0 {
			return fmt.Errorf("invalid H.265 NAL header (first bytes %02x %02x)", nal[0], nal[1])
		}
	}

	now := time.Now()
	m.noteStart(now)
	pts, err := m.cameraPTS(cameraTS, now)
	if err != nil {
		return fmt.Errorf("H.265 timestamp: %w", err)
	}
	key := keyHint || isHEVCKeyframe(nals)
	if m.writer != nil {
		if m.trackHEVC == 0 {
			return fmt.Errorf("received H.265 after Matroska header was written without an HEVC track")
		}
		return m.writeFrame(muxFrame{
			codec: codecHEVC,
			nals:  nals,
			key:   key,
			pts:   pts,
		})
	}

	size := totalNALBytes(nals)
	if size > maxPendingBytes-m.pendingB {
		return fmt.Errorf("video startup probe exceeded %d MiB before HEVC VPS/SPS/PPS arrived", maxPendingBytes/(1024*1024))
	}
	m.appendPending(muxFrame{codec: codecHEVC, nals: cloneNALs(nals), key: key, pts: pts}, size)
	m.hasHEVC = true
	return m.maybeStart(now, false)
}

func (m *videoMuxer) writeH264Nals(nals [][]byte, keyHint bool, cameraTS uint64) error {
	now := time.Now()
	m.noteStart(now)
	pts, err := m.cameraPTS(cameraTS, now)
	if err != nil {
		return fmt.Errorf("H.264 timestamp: %w", err)
	}
	key := keyHint || isH264Keyframe(nals)
	if m.writer != nil {
		if m.trackH264 == 0 {
			return fmt.Errorf("received H.264 after Matroska header was written without an AVC track")
		}
		return m.writeFrame(muxFrame{
			codec: codecH264,
			nals:  nals,
			key:   key,
			pts:   pts,
		})
	}

	size := totalNALBytes(nals)
	if size > maxPendingBytes-m.pendingB {
		return fmt.Errorf("video startup probe exceeded %d MiB before AVC SPS/PPS arrived", maxPendingBytes/(1024*1024))
	}
	m.appendPending(muxFrame{codec: codecH264, nals: cloneNALs(nals), key: key, pts: pts}, size)
	m.hasH264 = true
	return m.maybeStart(now, false)
}

// WriteG711ALaw writes one or more complete raw G.711 A-law audio frames.
// The encoded bytes are passed through unchanged; no PCM decoding occurs.
func (m *videoMuxer) WriteG711ALaw(payload []byte, cameraTS uint64) error {
	return m.writeAudio(codecPCMA, payload, cameraTS)
}

// WriteIMAADPCM writes one or more complete Microsoft IMA ADPCM blocks.
// The encoded bytes are passed through unchanged; no PCM decoding occurs.
func (m *videoMuxer) WriteIMAADPCM(payload []byte, cameraTS uint64) error {
	return m.writeAudio(codecIMAADPCM, payload, cameraTS)
}

func (m *videoMuxer) writeAudio(codec mediaCodec, payload []byte, cameraTS uint64) error {
	if len(payload) == 0 {
		return nil
	}
	if !m.hasAudio {
		return fmt.Errorf("audio frame received before audio format was configured")
	}
	if m.audioCodec != codec {
		return fmt.Errorf("audio writer does not match configured codec (configured=%d, requested=%d)", m.audioCodec, codec)
	}

	switch codec {
	case codecPCMA:
		if len(payload)%m.audioChannels != 0 {
			return fmt.Errorf(
				"invalid G.711 A-law payload size=%d (expected multiples of %d channels)",
				len(payload),
				m.audioChannels,
			)
		}
	case codecIMAADPCM:
		if len(payload)%m.audioBlockAlign != 0 {
			return fmt.Errorf(
				"invalid IMA ADPCM payload size=%d (expected multiples of %d-byte blocks)",
				len(payload),
				m.audioBlockAlign,
			)
		}
	default:
		return fmt.Errorf("unsupported audio codec %d", codec)
	}

	now := time.Now()
	m.noteStart(now)
	audioPTS, err := m.cameraPTS(cameraTS, now)
	if err != nil {
		return fmt.Errorf("audio timestamp: %w", err)
	}
	if m.writer != nil {
		if m.trackAudio == 0 {
			return fmt.Errorf("received audio without a Matroska audio track")
		}
		return m.writeFrame(muxFrame{
			codec: codec,
			audio: payload,
			key:   true,
			pts:   audioPTS,
		})
	}

	if len(payload) > maxPendingBytes-m.pendingB {
		return fmt.Errorf(
			"media startup probe exceeded %d MiB before Matroska header initialization",
			maxPendingBytes/(1024*1024),
		)
	}

	frame := muxFrame{
		codec: codec,
		audio: append([]byte(nil), payload...),
		key:   true,
		pts:   audioPTS,
	}

	m.appendPending(frame, len(payload))
	return m.maybeStart(now, false)
}

func (m *videoMuxer) noteStart(now time.Time) {
	if m.started.IsZero() {
		m.started = now
	}
}

func (m *videoMuxer) noteOutput(
	track int,
	pts time.Duration,
	duration time.Duration,
) {
	m.trackHasOutput[track] = true
	m.lastOutputPTS[track] = pts

	end := pts + duration
	if end > m.trackEnd[track] {
		m.trackEnd[track] = end
	}
}

func (m *videoMuxer) appendPending(frame muxFrame, size int) {
	m.pending = append(m.pending, frame)
	m.pendingB += size
}

// cameraPTS maps camera timestamps onto the current session's
// shared A/V timeline. BeginSession rebases the camera clock
// while preserving the continuous Matroska output timeline.
func (m *videoMuxer) cameraPTS(cameraTS uint64, receivedAt time.Time) (time.Duration, error) {
	if cameraTS == 0 {
		// Fallback for cameras that provide an unusable timestamp.
		elapsed := receivedAt.Sub(m.sessionStarted)
		if elapsed < 0 {
			elapsed = 0
		}
		return m.sessionBasePTS + elapsed, nil
	}

	if !m.cameraClockStarted {
		m.cameraClockStarted = true
		m.cameraOriginTS = cameraTS
		m.cameraOriginPTS = m.sessionBasePTS
		return m.cameraOriginPTS, nil
	}

	var delta time.Duration

	if cameraTS >= m.cameraOriginTS {
		deltaMS := cameraTS - m.cameraOriginTS
		maxMS := uint64((1<<63 - 1) / int64(time.Millisecond))

		if deltaMS > maxMS {
			return 0, fmt.Errorf("camera timestamp delta overflows time.Duration: %d ms", deltaMS)
		}

		delta = time.Duration(deltaMS) * time.Millisecond
	} else {
		deltaMS := m.cameraOriginTS - cameraTS
		maxMS := uint64((1<<63 - 1) / int64(time.Millisecond))

		if deltaMS > maxMS {
			return 0, fmt.Errorf("camera timestamp delta overflows time.Duration: %d ms", deltaMS)
		}

		delta = -time.Duration(deltaMS) * time.Millisecond
	}

	return m.cameraOriginPTS + delta, nil
}

func (m *videoMuxer) checkOutputPTS(track int, pts time.Duration) bool {
	if pts < 0 {
		m.logger.Printf("[MUX] dropping negative PTS on track %d: %s", track, pts)
		return false
	}

	if m.trackHasOutput[track] && pts < m.lastOutputPTS[track] {
		m.logger.Printf(
			"[MUX] dropping regressing track %d packet: %s < %s",
			track,
			pts,
			m.lastOutputPTS[track],
		)
		return false
	}

	return true
}

func (m *videoMuxer) frameDuration(frame muxFrame) time.Duration {
	switch frame.codec {
	case codecPCMA:
		if m.audioRate <= 0 || m.audioChannels <= 0 {
			return 0
		}

		samples := len(frame.audio) / m.audioChannels
		return time.Duration(samples) * time.Second / time.Duration(m.audioRate)

	case codecIMAADPCM:
		if m.audioRate <= 0 ||
			m.audioBlockAlign <= 0 ||
			m.audioSamplesPerBlock <= 0 {
			return 0
		}

		blocks := len(frame.audio) / m.audioBlockAlign
		samples := blocks * m.audioSamplesPerBlock
		return time.Duration(samples) * time.Second / time.Duration(m.audioRate)

	default:
		// Video frame duration is determined by subsequent PTS.
		// Do not assume a fixed frame rate.
		return 0
	}
}

// maybeStart waits briefly before committing the Matroska track table. If both
// V380 video types are seen during that window, both tracks are declared up
// front; configured audio is also declared before the Tracks element is written.
func (m *videoMuxer) maybeStart(now time.Time, force bool) error {
	if m.writer != nil || len(m.pending) == 0 {
		return nil
	}

	var h264SPS, h264PPS []byte
	var hevcVPS, hevcSPS, hevcPPS []byte
	for _, frame := range m.pending {
		switch frame.codec {
		case codecH264:
			fsps, fpps := h264ParameterSets(frame.nals)
			if h264SPS == nil && fsps != nil {
				h264SPS = fsps
			}
			if h264PPS == nil && fpps != nil {
				h264PPS = fpps
			}
		case codecHEVC:
			fvps, fsps, fpps := hevcParameterSets(frame.nals)
			if hevcVPS == nil && fvps != nil {
				hevcVPS = fvps
			}
			if hevcSPS == nil && fsps != nil {
				hevcSPS = fsps
			}
			if hevcPPS == nil && fpps != nil {
				hevcPPS = fpps
			}
		}
	}
	h264Ready := len(h264SPS) > 0 && len(h264PPS) > 0
	hevcReady := len(hevcVPS) > 0 && len(hevcSPS) > 0 && len(hevcPPS) > 0
	probeExpired := force || now.Sub(m.started) >= muxProbeWindow

	if m.hasH264 && !h264Ready {
		if force {
			return fmt.Errorf("stream ended before AVC SPS/PPS arrived; buffered %d bytes", m.pendingB)
		}
		return nil
	}
	if m.hasHEVC && !hevcReady {
		if force {
			return fmt.Errorf("stream ended before HEVC VPS/SPS/PPS arrived; buffered %d bytes", m.pendingB)
		}
		return nil
	}

	videoTypeCount := 0
	if m.hasH264 {
		videoTypeCount++
	}
	if m.hasHEVC {
		videoTypeCount++
	}
	if m.hasJPEG {
		videoTypeCount++
	}
	if videoTypeCount == 0 {
		return nil
	}
	// Preserve the startup probe: wait for a second video format unless the
	// probe window expires, allowing the Matroska track table to include all seen tracks.
	if !probeExpired && videoTypeCount < 2 {
		return nil
	}

	var tracks []mkvTrackSpec
	if m.hasH264 {
		avcc := makeAVCC(h264SPS, h264PPS)
		if len(avcc) == 0 {
			return fmt.Errorf("could not build AVCDecoderConfigurationRecord from SPS/PPS")
		}
		m.trackH264 = uint64(len(tracks) + 1)
		tracks = append(tracks, mkvTrackSpec{
			Number: m.trackH264, Codec: codecH264,
			Width: m.width, Height: m.height, AVCC: avcc,
		})
	}
	if m.hasHEVC {
		hvcc, err := buildHEVCCodecPrivate(hevcVPS, hevcSPS, hevcPPS)
		if err != nil {
			return fmt.Errorf("build HEVCDecoderConfigurationRecord: %w", err)
		}
		m.trackHEVC = uint64(len(tracks) + 1)
		tracks = append(tracks, mkvTrackSpec{
			Number: m.trackHEVC, Codec: codecHEVC,
			Width: m.width, Height: m.height, HVCC: hvcc,
		})
	}
	if m.hasJPEG {
		m.trackJPEG = uint64(len(tracks) + 1)
		tracks = append(tracks, mkvTrackSpec{
			Number: m.trackJPEG, Codec: codecMJPEG,
			Width: m.width, Height: m.height,
		})
	}

	if m.hasAudio {
		m.trackAudio = uint64(len(tracks) + 1)
		tracks = append(tracks, mkvTrackSpec{
			Number:          m.trackAudio,
			Codec:           m.audioCodec,
			SampleRate:      m.audioRate,
			Channels:        m.audioChannels,
			BitDepth:        m.audioBitDepth,
			BlockAlign:      m.audioBlockAlign,
			SamplesPerBlock: m.audioSamplesPerBlock,
		})
	}

	writer, err := newMKVWriter(m.out, tracks...)
	if err != nil {
		return err
	}
	m.writer = writer
	var videoCodecs []string
	if m.trackH264 != 0 {
		videoCodecs = append(videoCodecs, "AVC")
	}
	if m.trackHEVC != 0 {
		videoCodecs = append(videoCodecs, "HEVC")
	}
	if m.trackJPEG != 0 {
		videoCodecs = append(videoCodecs, "MJPEG")
	}
	m.logger.Printf("[MUX] Matroska initialized: %s video track(s) (%dx%d)", strings.Join(videoCodecs, " + "), m.width, m.height)
	if m.trackAudio != 0 {
		audioCodecName := "unknown"
		switch m.audioCodec {
		case codecPCMA:
			audioCodecName = "G.711 A-law"
		case codecIMAADPCM:
			audioCodecName = "IMA ADPCM"
		}
		m.logger.Printf(
			"[MUX] Matroska audio track: %s, %d Hz, %d channel(s)",
			audioCodecName,
			m.audioRate,
			m.audioChannels,
		)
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
	if m.writer == nil {
		return fmt.Errorf("Matroska writer is not initialized")
	}

	track := 0
	var err error

	switch frame.codec {
	case codecPCMA, codecIMAADPCM:
		track = 1

		if m.trackAudio == 0 {
			return fmt.Errorf("internal mux error: no audio track declared")
		}
		if frame.codec != m.audioCodec {
			return fmt.Errorf(
				"internal mux error: audio codec %d does not match track codec %d",
				frame.codec,
				m.audioCodec,
			)
		}

		if !m.checkOutputPTS(track, frame.pts) {
			return nil
		}

		err = m.writer.WriteAudio(m.trackAudio, frame.pts, frame.audio)

	case codecMJPEG:
		if m.trackJPEG == 0 {
			return fmt.Errorf("internal mux error: no MJPEG track declared")
		}
		if !m.checkOutputPTS(track, frame.pts) {
			return nil
		}

		err = m.writer.WriteVideo(m.trackJPEG, frame.pts, frame.jpeg, true)

	case codecH264:
		if m.trackH264 == 0 {
			return fmt.Errorf("internal mux error: no AVC track declared")
		}
		if !m.checkOutputPTS(track, frame.pts) {
			return nil
		}

		err = m.writeH264Sample(frame.nals, frame.key, frame.pts)

	case codecHEVC:
		if m.trackHEVC == 0 {
			return fmt.Errorf("internal mux error: no HEVC track declared")
		}
		if !m.checkOutputPTS(track, frame.pts) {
			return nil
		}

		err = m.writeH265Sample(frame.nals, frame.key, frame.pts)

	default:
		return fmt.Errorf("unsupported pending media codec %d", frame.codec)
	}

	if err != nil {
		return err
	}

	// Only update timeline state after the packet was successfully written.
	m.noteOutput(track, frame.pts, m.frameDuration(frame))
	return nil
}

func (m *videoMuxer) writeH264Sample(nals [][]byte, keyHint bool, pts time.Duration) error {
	sample := annexBToLengthPrefixed(nals)
	key := keyHint || isH264Keyframe(nals)
	return m.writer.WriteVideo(m.trackH264, pts, sample, key)
}

func (m *videoMuxer) writeH265Sample(nals [][]byte, keyHint bool, pts time.Duration) error {
	sample := annexBToLengthPrefixed(nals)
	key := keyHint || isHEVCKeyframe(nals)
	return m.writer.WriteVideo(m.trackHEVC, pts, sample, key)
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
