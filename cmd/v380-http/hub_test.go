package main

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestFindMatroskaHeaderEnd(t *testing.T) {
	header := testMatroskaHeader()
	cluster := testMatroskaCluster(1)

	if _, found, err := findMatroskaHeaderEnd(header); err != nil {
		t.Fatalf("findMatroskaHeaderEnd(header): %v", err)
	} else if found {
		t.Fatal("header without a Cluster should not be ready")
	}

	stream := append(append([]byte(nil), header...), cluster...)

	got, found, err := findMatroskaHeaderEnd(stream)
	if err != nil {
		t.Fatalf("findMatroskaHeaderEnd(stream): %v", err)
	}
	if !found {
		t.Fatal("expected to find the first Cluster")
	}
	if got != len(header) {
		t.Fatalf("header ends at %d, want %d", got, len(header))
	}
	if !bytes.Equal(stream[:got], header) {
		t.Fatal("captured initialization segment differs from expected header")
	}
}

func TestBroadcastHubCapturesHeaderAndStreamsSplitCluster(t *testing.T) {
	hub := newBroadcastHub()
	header := testMatroskaHeader()
	cluster := testMatroskaCluster(1)

	// Feed the initialization segment one byte at a time.
	for _, b := range header {
		writeHub(t, hub, []byte{b})

		if hub.IsReady() {
			t.Fatal("hub became ready before receiving the first Cluster")
		}
	}

	// The Cluster ID marks the end of the initialization segment.
	// Its remaining bytes have not arrived yet.
	writeHub(t, hub, cluster[:4])

	if !hub.IsReady() {
		t.Fatal("hub did not become ready after receiving the Cluster ID")
	}

	if err := hub.WaitReady(context.Background()); err != nil {
		t.Fatalf("WaitReady: %v", err)
	}

	gotHeader, sub, err := hub.Subscribe()
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	defer sub.Close()

	if !bytes.Equal(gotHeader, header) {
		t.Fatal("subscriber received an incorrect initialization segment")
	}

	// Feed the rest of the Cluster one byte at a time.
	// It must not be broadcast until the entire element is available.
	for i := 4; i < len(cluster)-1; i++ {
		writeHub(t, hub, []byte{cluster[i]})

		select {
		case packet := <-sub.C:
			t.Fatalf("incomplete Cluster was broadcast after byte %d: %x", i, packet)
		default:
		}
	}

	writeHub(t, hub, cluster[len(cluster)-1:])
	if got := receiveElement(t, sub.C); !bytes.Equal(got, cluster) {
		t.Fatal("broadcast Cluster differs from original")
	}

	// Subsequent elements should be broadcast normally.
	second := testMatroskaCluster(2)
	writeHub(t, hub, second)

	if got := receiveElement(t, sub.C); !bytes.Equal(got, second) {
		t.Fatal("received incorrect second Cluster")
	}
}

func TestBroadcastHubBroadcastsToMultipleSubscribers(t *testing.T) {
	hub, _, cluster := readyTestHub(t)

	_, first, err := hub.Subscribe()
	if err != nil {
		t.Fatalf("first Subscribe: %v", err)
	}
	defer first.Close()

	_, second, err := hub.Subscribe()
	if err != nil {
		t.Fatalf("second Subscribe: %v", err)
	}
	defer second.Close()

	writeHub(t, hub, cluster[4:])

	for name, sub := range map[string]*streamSubscription{
		"first":  first,
		"second": second,
	} {
		t.Run(name, func(t *testing.T) {
			got := receiveElement(t, sub.C)
			if !bytes.Equal(got, cluster) {
				t.Fatal("subscriber received incorrect Cluster")
			}
		})
	}
}

func TestBroadcastHubLateSubscriberGetsHeaderAndFutureChunks(t *testing.T) {
	hub := newBroadcastHub()
	header := testMatroskaHeader()
	first := testMatroskaCluster(1)

	// The first Cluster arrives before any HTTP subscriber exists.
	stream := append(append([]byte(nil), header...), first...)
	writeHub(t, hub, stream)

	if !hub.IsReady() {
		t.Fatal("hub should be ready")
	}

	gotHeader, sub, err := hub.Subscribe()
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	defer sub.Close()

	if !bytes.Equal(gotHeader, header) {
		t.Fatal("late subscriber received incorrect initialization segment")
	}

	// No historical media is replayed. Only future elements are delivered.
	second := testMatroskaCluster(2)
	writeHub(t, hub, second)

	got := receiveElement(t, sub.C)
	if !bytes.Equal(got, second) {
		t.Fatal("late subscriber received an old or incorrect Cluster")
	}

	select {
	case packet := <-sub.C:
		t.Fatalf("unexpected historical element: %x", packet)
	default:
	}
}

func TestBroadcastHubBuffersSlowSubscriber(t *testing.T) {
	hub, _, firstCluster := readyTestHub(t)

	_, sub, err := hub.Subscribe()
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	defer sub.Close()

	// Deliberately do not read from the subscriber while publishing more than
	// the delivery channel can hold. The subscriber must remain connected.
	const backlogSize = subscriberDeliveryBuffer*4 + 17
	expected := make([][]byte, 0, backlogSize+1)

	writeHub(t, hub, firstCluster[4:])
	expected = append(expected, firstCluster)

	for i := 0; i < backlogSize; i++ {
		element := testMatroskaCluster(byte(i + 2))
		writeHub(t, hub, element)
		expected = append(expected, element)
	}

	select {
	case <-sub.Done:
		t.Fatal("slow subscriber was disconnected while chunks were queued")
	default:
	}

	// Once the reader catches up, every queued element must arrive in order.
	for i, want := range expected {
		got := receiveElement(t, sub.C)
		if !bytes.Equal(got, want) {
			t.Fatalf("element %d differs from queued element (got %x, want %x)", i, got, want)
		}
	}

	select {
	case <-sub.Done:
		t.Fatal("subscriber disconnected after catching up")
	default:
	}

	// The subscriber must continue receiving new media after catching up.
	later := testMatroskaCluster(250)
	writeHub(t, hub, later)
	if got := receiveElement(t, sub.C); !bytes.Equal(got, later) {
		t.Fatal("subscriber did not receive media published after catching up")
	}
}

func TestBroadcastHubCloseWakesWaitReady(t *testing.T) {
	hub := newBroadcastHub()
	result := make(chan error, 1)

	go func() {
		result <- hub.WaitReady(context.Background())
	}()

	hub.Close(errors.New("camera disconnected"))

	select {
	case err := <-result:
		if !errors.Is(err, errHubClosed) {
			t.Fatalf("WaitReady error = %v, want errHubClosed", err)
		}
	case <-time.After(time.Second):
		t.Fatal("WaitReady was not released by Close")
	}
}

func TestBroadcastHubCloseDisconnectsSubscribers(t *testing.T) {
	hub, _, _ := readyTestHub(t)

	_, sub, err := hub.Subscribe()
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	defer sub.Close()

	hub.Close(nil)

	select {
	case <-sub.Done:
	default:
		t.Fatal("subscriber was not disconnected by Close")
	}

	if _, _, err := hub.Subscribe(); !errors.Is(err, errHubClosed) {
		t.Fatalf("Subscribe after Close error = %v, want errHubClosed", err)
	}
}

func TestBroadcastHubWaitReadyHonorsContext(t *testing.T) {
	hub := newBroadcastHub()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	err := hub.WaitReady(ctx)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("WaitReady error = %v, want context.Canceled", err)
	}
}

func TestBroadcastHubRejectsOversizedInitializationSegment(t *testing.T) {
	hub := newBroadcastHub()

	// Declare an Info element larger than the allowed initialization segment.
	// The payload itself does not need to be allocated.
	data := testEBMLHeaderPrefix()
	data = append(data, []byte{0x15, 0x49, 0xA9, 0x66}...)
	data = append(data, encodeTestEBMLSize(maxMatroskaHeader)...)

	_, err := hub.Write(data)
	if !errors.Is(err, errHeaderTooLarge) {
		t.Fatalf("Write error = %v, want errHeaderTooLarge", err)
	}
}

func TestBroadcastHubRejectsOversizedElement(t *testing.T) {
	hub, _, _ := readyTestHub(t)

	// The first four bytes of the Cluster ID are already buffered.
	// Its declared payload size exceeds the configured element limit.
	size := encodeTestEBMLSize(maxMatroskaElement + 1)

	_, err := hub.Write(size)
	if err == nil {
		t.Fatal("expected oversized element to be rejected")
	}
	if !strings.Contains(err.Error(), "exceeds") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestBroadcastHubRejectsUnknownSizedElementAfterHeader(t *testing.T) {
	hub, _, _ := readyTestHub(t)

	// 0xFF represents an unknown-sized EBML element.
	_, err := hub.Write([]byte{0xFF})
	if err == nil {
		t.Fatal("expected unknown-sized element to be rejected")
	}
	if !strings.Contains(err.Error(), "unknown-sized") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestBroadcastHubWriteAfterClose(t *testing.T) {
	hub := newBroadcastHub()
	hub.Close(nil)

	_, err := hub.Write([]byte{0x01})
	if !errors.Is(err, errHubClosed) {
		t.Fatalf("Write error = %v, want errHubClosed", err)
	}
}

// readyTestHub creates a hub with its initialization segment captured and
// the first Cluster ID buffered, but not its size or payload.
func readyTestHub(t *testing.T) (*broadcastHub, []byte, []byte) {
	t.Helper()

	hub := newBroadcastHub()
	header := testMatroskaHeader()
	cluster := testMatroskaCluster(1)

	writeHub(t, hub, header)
	writeHub(t, hub, cluster[:4])

	if !hub.IsReady() {
		t.Fatal("test hub did not become ready")
	}

	return hub, header, cluster
}

func writeHub(t *testing.T, hub *broadcastHub, p []byte) {
	t.Helper()

	n, err := hub.Write(p)
	if err != nil {
		t.Fatalf("hub.Write: %v", err)
	}
	if n != len(p) {
		t.Fatalf("hub.Write returned %d bytes, want %d", n, len(p))
	}
}

func receiveElement(t *testing.T, ch <-chan []byte) []byte {
	t.Helper()

	select {
	case packet := <-ch:
		return packet
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for broadcast element")
		return nil
	}
}

// testMatroskaHeader constructs an EBML header followed by an unknown-sized
// Segment containing Info and Tracks elements.
func testMatroskaHeader() []byte {
	return append(testEBMLHeaderPrefix(), testMatroskaMetadata()...)
}

func testEBMLHeaderPrefix() []byte {
	ebmlVersion := testEBMLElement(
		[]byte{0x42, 0x86},
		[]byte{0x01},
	)
	ebmlHeader := testEBMLElement(
		[]byte{0x1A, 0x45, 0xDF, 0xA3},
		ebmlVersion,
	)

	// Unknown-sized Segment.
	segment := []byte{
		0x18, 0x53, 0x80, 0x67,
		0xFF,
	}

	return append(ebmlHeader, segment...)
}

func testMatroskaMetadata() []byte {
	timecodeScale := testEBMLElement(
		[]byte{0x2A, 0xD7, 0xB1},
		[]byte{0x0F, 0x42, 0x40},
	)
	info := testEBMLElement(
		[]byte{0x15, 0x49, 0xA9, 0x66},
		timecodeScale,
	)

	trackEntry := testEBMLElement(
		[]byte{0xAE},
		[]byte{0xD7, 0x81, 0x01},
	)
	tracks := testEBMLElement(
		[]byte{0x16, 0x54, 0xAE, 0x6B},
		trackEntry,
	)

	return append(info, tracks...)
}

func testMatroskaCluster(index byte) []byte {
	timestamp := testEBMLElement(
		[]byte{0xE7},
		[]byte{index},
	)
	block := testEBMLElement(
		[]byte{0xA3},
		[]byte{0x81, 0x00, 0x00, 0x80, index},
	)

	payload := append(timestamp, block...)

	return testEBMLElement(
		[]byte{0x1F, 0x43, 0xB6, 0x75},
		payload,
	)
}

func testEBMLElement(id, payload []byte) []byte {
	element := append([]byte(nil), id...)
	element = append(element, encodeTestEBMLSize(uint64(len(payload)))...)
	element = append(element, payload...)
	return element
}

// encodeTestEBMLSize emits the shortest valid EBML size VINT.
func encodeTestEBMLSize(size uint64) []byte {
	for width := 1; width <= 8; width++ {
		bits := uint(7 * width)
		max := (uint64(1) << bits) - 2

		if size > max {
			continue
		}

		value := size | (uint64(1) << bits)
		encoded := make([]byte, width)

		for i := width - 1; i >= 0; i-- {
			encoded[i] = byte(value)
			value >>= 8
		}

		return encoded
	}

	panic("test EBML size is too large")
}
