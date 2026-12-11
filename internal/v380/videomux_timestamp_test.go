package v380

import (
	"io"
	"log"
	"testing"
	"time"
)

func newTestMuxer() *videoMuxer {
	return newVideoMuxer(
		io.Discard,
		640,
		480,
		0,
		log.New(io.Discard, "", 0),
	)
}

func TestCameraPTSUsesOneSharedClockWithinSession(t *testing.T) {
	mux := newTestMuxer()

	base := time.Now()
	mux.BeginSession()
	mux.sessionStarted = base

	const firstAudioTS = uint64(1796824635170)

	for _, tc := range []struct {
		name string
		ts   uint64
		want time.Duration
	}{
		{
			name: "first audio packet",
			ts:   firstAudioTS,
			want: 0,
		},
		{
			name: "next audio packet",
			ts:   firstAudioTS + 60,
			want: 60 * time.Millisecond,
		},
		{
			name: "video packet",
			ts:   firstAudioTS + 90,
			want: 90 * time.Millisecond,
		},
		{
			name: "late-arriving earlier video packet",
			ts:   firstAudioTS + 30,
			want: 30 * time.Millisecond,
		},
		{
			name: "long-running camera clock",
			ts:   firstAudioTS + 12_090,
			want: 12_090 * time.Millisecond,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := mux.cameraPTS(tc.ts, base)
			if err != nil {
				t.Fatal(err)
			}
			if got != tc.want {
				t.Fatalf(
					"cameraPTS(%d) = %s, want %s",
					tc.ts,
					got,
					tc.want,
				)
			}
		})
	}
}

func TestCameraPTSRebasesAcrossReconnect(t *testing.T) {
	mux := newTestMuxer()

	base := time.Now()
	mux.BeginSession()
	mux.sessionStarted = base

	const firstCameraTS = uint64(1796824635170)

	// First session.
	for _, tc := range []struct {
		ts   uint64
		want time.Duration
	}{
		{firstCameraTS, 0},
		{firstCameraTS + 60, 60 * time.Millisecond},
		{firstCameraTS + 90, 90 * time.Millisecond},
	} {
		got, err := mux.cameraPTS(tc.ts, base)
		if err != nil {
			t.Fatal(err)
		}
		if got != tc.want {
			t.Fatalf("first session PTS = %s, want %s", got, tc.want)
		}
	}

	// Simulate successfully written packets from both tracks.
	// Video ends later than audio.
	mux.noteOutput(0, 90*time.Millisecond, 250*time.Millisecond)
	mux.noteOutput(1, 60*time.Millisecond, 32*time.Millisecond)

	const wantBase = 340 * time.Millisecond

	// Reconnect. The camera timestamp restarts from a lower value.
	mux.BeginSession()
	mux.sessionStarted = base.Add(10 * time.Second)

	if mux.sessionBasePTS != wantBase {
		t.Fatalf(
			"new session base = %s, want %s",
			mux.sessionBasePTS,
			wantBase,
		)
	}

	// First packet anchors the new camera clock to the previous output end.
	for _, tc := range []struct {
		name string
		ts   uint64
		want time.Duration
	}{
		{
			name: "first packet after reconnect",
			ts:   100,
			want: wantBase,
		},
		{
			name: "next packet after reconnect",
			ts:   160,
			want: wantBase + 60*time.Millisecond,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := mux.cameraPTS(tc.ts, base.Add(10*time.Second))
			if err != nil {
				t.Fatal(err)
			}
			if got != tc.want {
				t.Fatalf(
					"cameraPTS(%d) = %s, want %s",
					tc.ts,
					got,
					tc.want,
				)
			}
		})
	}
}

func TestCameraPTSAllowsEarlierTimestampFromOtherTrack(t *testing.T) {
	mux := newTestMuxer()

	// Give the session some existing timeline so an earlier packet
	// can map before the first packet without producing negative PTS.
	mux.trackEnd[0] = time.Second

	base := time.Now()
	mux.BeginSession()
	mux.sessionStarted = base

	// Audio arrives first.
	got, err := mux.cameraPTS(1000, base)
	if err != nil || got != time.Second {
		t.Fatalf("first audio PTS = %s, %v; want 1s, nil", got, err)
	}

	// Video arrives later, but has an earlier camera timestamp.
	got, err = mux.cameraPTS(940, base.Add(20*time.Millisecond))
	if err != nil || got != 940*time.Millisecond {
		t.Fatalf("late video PTS = %s, %v; want 940ms, nil", got, err)
	}

	// Both tracks must still use the original camera clock origin.
	got, err = mux.cameraPTS(1060, base.Add(40*time.Millisecond))
	if err != nil || got != 1060*time.Millisecond {
		t.Fatalf("subsequent audio PTS = %s, %v; want 1.06s, nil", got, err)
	}
}

func TestCameraPTSFallbackUsesSessionElapsedTime(t *testing.T) {
	mux := newTestMuxer()

	// Simulate a previous session ending at 3 seconds.
	mux.trackEnd[0] = 3 * time.Second

	base := time.Now()
	mux.BeginSession()
	mux.sessionStarted = base

	// Make process-wide elapsed time deliberately unrelated.
	mux.started = base.Add(-time.Hour)

	for _, tc := range []struct {
		elapsed time.Duration
		want    time.Duration
	}{
		{
			elapsed: 250 * time.Millisecond,
			want:    3250 * time.Millisecond,
		},
		{
			elapsed: 500 * time.Millisecond,
			want:    3500 * time.Millisecond,
		},
	} {
		got, err := mux.cameraPTS(0, base.Add(tc.elapsed))
		if err != nil {
			t.Fatal(err)
		}
		if got != tc.want {
			t.Fatalf(
				"zero timestamp fallback = %s, want %s",
				got,
				tc.want,
			)
		}
	}
}

func TestCameraPTSRebasesAfterPendingFrames(t *testing.T) {
	mux := newTestMuxer()

	base := time.Now()
	mux.BeginSession()
	mux.sessionStarted = base

	if mux.writer != nil {
		t.Fatal("expected Matroska writer to remain uninitialized")
	}

	// Simulate pending video and audio from the first session.
	// At the default 4 FPS, the video frame lasts 250 ms.
	mux.appendPending(muxFrame{
		codec: codecMJPEG,
		jpeg:  []byte{1},
		pts:   500 * time.Millisecond,
	}, 1)

	// One 256-byte PCMA packet at 8 kHz mono lasts 32 ms.
	mux.audioRate = 8000
	mux.audioChannels = 1

	mux.appendPending(muxFrame{
		codec: codecPCMA,
		audio: make([]byte, 256),
		pts:   800 * time.Millisecond,
	}, 256)

	// Video ends at 750 ms; audio ends at 832 ms.
	const wantBase = 832 * time.Millisecond

	if got := mux.timelineEnd(); got != wantBase {
		t.Fatalf("timelineEnd() = %s, want %s", got, wantBase)
	}

	// Reconnect before the Matroska header has been initialized.
	mux.BeginSession()
	mux.sessionStarted = base.Add(10 * time.Second)

	if mux.writer != nil {
		t.Fatal("BeginSession unexpectedly initialized Matroska writer")
	}

	if len(mux.pending) != 2 {
		t.Fatalf("pending frames = %d, want 2", len(mux.pending))
	}

	if mux.sessionBasePTS != wantBase {
		t.Fatalf(
			"sessionBasePTS = %s, want %s",
			mux.sessionBasePTS,
			wantBase,
		)
	}

	// The new session must start after the end of the pending media.
	got, err := mux.cameraPTS(100, base.Add(10*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if got != wantBase {
		t.Fatalf("first packet after reconnect = %s, want %s", got, wantBase)
	}

	// Subsequent packets must continue from the same new origin.
	got, err = mux.cameraPTS(160, base.Add(10*time.Second+60*time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	if got != wantBase+60*time.Millisecond {
		t.Fatalf(
			"next packet after reconnect = %s, want %s",
			got,
			wantBase+60*time.Millisecond,
		)
	}
}
