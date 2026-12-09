package v380

import (
	"io"
	"log"
	"testing"
	"time"
)

func TestCameraPTSUsesOneSharedClockAcrossReconnectGap(t *testing.T) {
	mux := newVideoMuxer(io.Discard, 640, 480, 0, log.New(io.Discard, "", 0))
	const firstAudioTS = uint64(1796824635170)
	base := time.Now()
	mux.noteStart(base)

	for _, tc := range []struct {
		name string
		ts   uint64
		want time.Duration
	}{
		{name: "first audio packet", ts: firstAudioTS, want: 0},
		{name: "next audio packet", ts: firstAudioTS + 60, want: 60 * time.Millisecond},
		{name: "video packet", ts: firstAudioTS + 90, want: 90 * time.Millisecond},
		{name: "after reconnect gap", ts: firstAudioTS + 12_090, want: 12_090 * time.Millisecond},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := mux.cameraPTS(tc.ts, base)
			if err != nil {
				t.Fatal(err)
			}
			if got != tc.want {
				t.Fatalf("cameraPTS(%d) = %s, want %s", tc.ts, got, tc.want)
			}
		})
	}
}

func TestCameraPTSFallbackAndClockReset(t *testing.T) {
	mux := newVideoMuxer(io.Discard, 640, 480, 0, log.New(io.Discard, "", 0))
	base := time.Now()
	mux.noteStart(base)

	got, err := mux.cameraPTS(0, base.Add(250*time.Millisecond))
	if err != nil || got != 250*time.Millisecond {
		t.Fatalf("zero timestamp fallback = %s, %v; want 250ms, nil", got, err)
	}

	got, err = mux.cameraPTS(10_000, base.Add(500*time.Millisecond))
	if err != nil || got != 500*time.Millisecond {
		t.Fatalf("first camera timestamp = %s, %v; want 500ms, nil", got, err)
	}

	got, err = mux.cameraPTS(100, base.Add(5*time.Second))
	if err != nil || got != 5*time.Second {
		t.Fatalf("clock reset re-anchor = %s, %v; want 5s, nil", got, err)
	}

	got, err = mux.cameraPTS(160, base.Add(5*time.Second+60*time.Millisecond))
	if err != nil || got != 5*time.Second+60*time.Millisecond {
		t.Fatalf("post-reset progression = %s, %v; want 5.06s, nil", got, err)
	}
}
