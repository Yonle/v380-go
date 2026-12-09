package main

import (
	"context"
	"errors"
	"fmt"
	"sync"
)

const (
	subscriberDeliveryBuffer = 8
	maxMatroskaHeader        = 4 << 20
	maxMatroskaElement       = 64 << 20

	ebmlHeaderID uint64 = 0x1A45DFA3
	segmentID    uint64 = 0x18538067
	clusterID    uint64 = 0x1F43B675
)

var (
	errHubClosed      = errors.New("camera stream is closed")
	errHubNotReady    = errors.New("Matroska stream header is not ready")
	errHeaderTooLarge = errors.New("Matroska initialization segment exceeds size limit")
)

type broadcastSubscriber struct {
	queueMu sync.Mutex
	queue   [][]byte

	notify chan struct{}
	done   chan struct{}
	out    chan []byte

	closeOnce sync.Once
}

type broadcastHub struct {
	mu sync.Mutex

	header  []byte
	pending []byte

	ready     chan struct{}
	readyOnce bool
	closed    bool
	closeErr  error

	nextID      uint64
	subscribers map[uint64]*broadcastSubscriber
}

type streamSubscription struct {
	id   uint64
	Hub  *broadcastHub
	C    <-chan []byte
	Done <-chan struct{}
}

func newBroadcastSubscriber() *broadcastSubscriber {
	s := &broadcastSubscriber{
		notify: make(chan struct{}, 1),
		done:   make(chan struct{}),
		out:    make(chan []byte, subscriberDeliveryBuffer),
	}

	go s.run()

	return s
}

// enqueue adds a chunk without waiting for the subscriber to consume it.
func (s *broadcastSubscriber) enqueue(chunk []byte) bool {
	s.queueMu.Lock()

	select {
	case <-s.done:
		s.queueMu.Unlock()
		return false
	default:
	}

	s.queue = append(s.queue, chunk)
	s.queueMu.Unlock()

	// Coalesce notifications. The worker drains the entire queue.
	select {
	case s.notify <- struct{}{}:
	default:
	}

	return true
}

// run continuously delivers queued chunks to the subscriber.
func (s *broadcastSubscriber) run() {
	defer close(s.out)

	defer func() {
		s.queueMu.Lock()
		s.queue = nil
		s.queueMu.Unlock()
	}()

	for {
		s.queueMu.Lock()

		if len(s.queue) > 0 {
			chunk := s.queue[0]
			s.queue[0] = nil
			s.queue = s.queue[1:]

			if len(s.queue) == 0 {
				s.queue = nil
			}

			s.queueMu.Unlock()

			select {
			case s.out <- chunk:
			case <-s.done:
				return
			}

			continue
		}

		s.queueMu.Unlock()

		select {
		case <-s.notify:
		case <-s.done:
			return
		}
	}
}

func (s *broadcastSubscriber) close() {
	s.closeOnce.Do(func() {
		close(s.done)
	})
}

func newBroadcastHub() *broadcastHub {
	return &broadcastHub{
		ready:       make(chan struct{}),
		subscribers: make(map[uint64]*broadcastSubscriber),
	}
}

// Write captures the Matroska initialization segment up to the first Cluster.
// Every subsequent complete Segment-level element is broadcast as a chunk.
func (h *broadcastHub) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}

	h.mu.Lock()
	defer h.mu.Unlock()

	if h.closed {
		return 0, h.closedErrorLocked()
	}

	if !h.readyOnce {
		h.pending = append(h.pending, p...)

		headerEnd, found, err := findMatroskaHeaderEnd(h.pending)
		if err != nil {
			return 0, err
		}
		if !found {
			if len(h.pending) > maxMatroskaHeader {
				return 0, errHeaderTooLarge
			}
			return len(p), nil
		}
		if headerEnd > maxMatroskaHeader {
			return 0, errHeaderTooLarge
		}

		h.header = append([]byte(nil), h.pending[:headerEnd]...)
		media := h.pending[headerEnd:]
		h.pending = nil

		h.readyOnce = true
		close(h.ready)

		if err := h.appendElementsLocked(media); err != nil {
			return 0, err
		}
		return len(p), nil
	}

	if err := h.appendElementsLocked(p); err != nil {
		return 0, err
	}
	return len(p), nil
}

// appendElementsLocked assembles complete EBML elements from arbitrary writes.
// The initialization segment has already been removed, so these are normally
// Cluster elements.
func (h *broadcastHub) appendElementsLocked(p []byte) error {
	h.pending = append(h.pending, p...)

	for len(h.pending) > 0 {
		_, headerLen, size, unknown, complete, err := readElementHeader(h.pending)
		if err != nil {
			return err
		}
		if !complete {
			return nil
		}
		if unknown {
			return errors.New("unknown-sized Matroska element after initialization segment")
		}
		if size > maxMatroskaElement {
			return fmt.Errorf("Matroska element exceeds %d-byte limit", maxMatroskaElement)
		}

		end, err := checkedElementEnd(0, headerLen, size)
		if err != nil {
			return err
		}
		if len(h.pending) < end {
			return nil
		}

		element := append([]byte(nil), h.pending[:end]...)
		h.pending = h.pending[end:]
		h.publishLocked(element)
	}

	return nil
}

func (h *broadcastHub) publishLocked(element []byte) {
	for id, subscriber := range h.subscribers {
		if !subscriber.enqueue(element) {
			delete(h.subscribers, id)
		}
	}
}

func (h *broadcastHub) WaitReady(ctx context.Context) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-h.ready:
	}

	h.mu.Lock()
	defer h.mu.Unlock()

	if h.closed {
		return h.closedErrorLocked()
	}
	if !h.readyOnce {
		return errHubNotReady
	}
	return nil
}

func (h *broadcastHub) Subscribe() ([]byte, *streamSubscription, error) {
	h.mu.Lock()
	defer h.mu.Unlock()

	if h.closed {
		return nil, nil, h.closedErrorLocked()
	}
	if !h.readyOnce {
		return nil, nil, errHubNotReady
	}

	h.nextID++
	subscriber := newBroadcastSubscriber()
	h.subscribers[h.nextID] = subscriber

	return h.header, &streamSubscription{
		id:   h.nextID,
		Hub:  h,
		C:    subscriber.out,
		Done: subscriber.done,
	}, nil
}

func (s *streamSubscription) Close() {
	if s == nil || s.Hub == nil {
		return
	}
	s.Hub.unsubscribe(s.id)
}

func (h *broadcastHub) unsubscribe(id uint64) {
	h.mu.Lock()
	defer h.mu.Unlock()

	if subscriber, ok := h.subscribers[id]; ok {
		delete(h.subscribers, id)
		subscriber.close()
	}
}

func (h *broadcastHub) Close(err error) {
	h.mu.Lock()
	defer h.mu.Unlock()

	if h.closed {
		return
	}

	h.closed = true
	h.closeErr = err

	if !h.readyOnce {
		close(h.ready)
	}

	for id, subscriber := range h.subscribers {
		subscriber.close()
		delete(h.subscribers, id)
	}
}

func (h *broadcastHub) IsReady() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.readyOnce && !h.closed
}

func (h *broadcastHub) closedErrorLocked() error {
	if h.closeErr != nil {
		return fmt.Errorf("%w: %v", errHubClosed, h.closeErr)
	}
	return errHubClosed
}

// findMatroskaHeaderEnd returns the byte offset of the first Cluster ID.
// The returned header does not include that Cluster.
func findMatroskaHeaderEnd(p []byte) (int, bool, error) {
	pos := 0

	id, headerLen, size, unknown, complete, err := readElementHeader(p[pos:])
	if err != nil {
		return 0, false, err
	}
	if !complete {
		return 0, false, nil
	}
	if id != ebmlHeaderID || unknown {
		return 0, false, errors.New("invalid Matroska EBML header")
	}

	end, err := checkedElementEnd(pos, headerLen, size)
	if err != nil {
		return 0, false, err
	}
	if len(p) < end {
		return 0, false, nil
	}
	pos = end

	id, headerLen, size, unknown, complete, err = readElementHeader(p[pos:])
	if err != nil {
		return 0, false, err
	}
	if !complete {
		return 0, false, nil
	}
	if id != segmentID {
		return 0, false, errors.New("Matroska EBML header is not followed by a Segment")
	}

	var segmentEnd int
	if !unknown {
		segmentEnd, err = checkedElementEnd(pos, headerLen, size)
		if err != nil {
			return 0, false, err
		}
	}
	pos += headerLen

	for {
		if pos > maxMatroskaHeader {
			return 0, false, errHeaderTooLarge
		}
		if segmentEnd != 0 && pos >= segmentEnd {
			return 0, false, errors.New("Matroska Segment ended before its first Cluster")
		}

		id, idLen, complete, err := readElementID(p[pos:])
		if err != nil {
			return 0, false, err
		}
		if !complete {
			return 0, false, nil
		}

		if id == clusterID {
			return pos, true, nil
		}

		size, sizeLen, unknown, complete, err := readElementSize(p[pos+idLen:])
		if err != nil {
			return 0, false, err
		}
		if !complete {
			return 0, false, nil
		}
		if unknown {
			return 0, false, fmt.Errorf(
				"unexpected unknown-sized element 0x%X before first Cluster", id,
			)
		}

		elementHeaderLen := idLen + sizeLen
		end, err := checkedElementEnd(pos, elementHeaderLen, size)
		if err != nil {
			return 0, false, err
		}
		if end > maxMatroskaHeader {
			return 0, false, errHeaderTooLarge
		}
		if segmentEnd != 0 && end > segmentEnd {
			return 0, false, errors.New("Matroska element exceeds Segment boundary")
		}
		if len(p) < end {
			return 0, false, nil
		}

		pos = end
	}
}

// readElementHeader parses an EBML element ID and size.
func readElementHeader(p []byte) (
	id uint64,
	headerLen int,
	size uint64,
	unknown bool,
	complete bool,
	err error,
) {
	id, idLen, complete, err := readElementID(p)
	if err != nil || !complete {
		return 0, 0, 0, false, complete, err
	}

	size, sizeLen, unknown, complete, err := readElementSize(p[idLen:])
	if err != nil || !complete {
		return 0, 0, 0, false, complete, err
	}

	return id, idLen + sizeLen, size, unknown, true, nil
}

func readElementID(p []byte) (uint64, int, bool, error) {
	if len(p) == 0 {
		return 0, 0, false, nil
	}

	n, err := vintLength(p[0])
	if err != nil {
		return 0, 0, false, err
	}
	if n > 4 {
		return 0, 0, false, errors.New("invalid EBML element ID length")
	}
	if len(p) < n {
		return 0, 0, false, nil
	}

	var value uint64
	for _, b := range p[:n] {
		value = value<<8 | uint64(b)
	}
	return value, n, true, nil
}

func readElementSize(p []byte) (uint64, int, bool, bool, error) {
	if len(p) == 0 {
		return 0, 0, false, false, nil
	}

	n, err := vintLength(p[0])
	if err != nil {
		return 0, 0, false, false, err
	}
	if len(p) < n {
		return 0, 0, false, false, nil
	}

	marker := byte(0x80) >> (n - 1)
	value := uint64(p[0] & (marker - 1))
	for _, b := range p[1:n] {
		value = value<<8 | uint64(b)
	}

	unknown := value == (uint64(1)<<(7*n))-1
	return value, n, unknown, true, nil
}

func vintLength(first byte) (int, error) {
	if first == 0 {
		return 0, errors.New("invalid EBML variable-length integer")
	}

	mask := byte(0x80)
	for n := 1; n <= 8; n++ {
		if first&mask != 0 {
			return n, nil
		}
		mask >>= 1
	}
	return 0, errors.New("invalid EBML variable-length integer")
}

func checkedElementEnd(offset, headerLen int, size uint64) (int, error) {
	maxInt := int(^uint(0) >> 1)

	if offset < 0 || headerLen < 0 || offset > maxInt-headerLen {
		return 0, errors.New("Matroska element length overflow")
	}
	base := offset + headerLen
	if size > uint64(maxInt-base) {
		return 0, errors.New("Matroska element length overflow")
	}
	return base + int(size), nil
}
