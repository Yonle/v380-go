package v380

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"sync"
	"time"
)

type Config struct {
	IP       string
	Port     int
	DeviceID uint32
	Username string
	Password string
	FPS      int
	Debug    bool
}

type Client struct {
	cfg Config
	log *log.Logger

	streamMu sync.RWMutex
	writeMu  sync.Mutex
	stream   net.Conn
}

type authenticationError struct{ err error }

func (e *authenticationError) Error() string { return e.err.Error() }
func (e *authenticationError) Unwrap() error { return e.err }

type outputError struct{ err error }

func (e *outputError) Error() string { return e.err.Error() }
func (e *outputError) Unwrap() error { return e.err }

func NewClient(cfg Config, logger *log.Logger) *Client {
	if cfg.Port == 0 {
		cfg.Port = 8800
	}
	if cfg.FPS <= 0 {
		cfg.FPS = 4
	}
	if logger == nil {
		logger = log.New(io.Discard, "", 0)
	}
	return &Client{cfg: cfg, log: logger}
}

func (c *Client) Run(ctx context.Context, stdout io.Writer) (runErr error) {
	if c.cfg.IP == "" || c.cfg.Username == "" || c.cfg.Password == "" {
		return fmt.Errorf("IP, username and password are required")
	}
	if c.cfg.DeviceID == 0 {
		return fmt.Errorf("device ID must be non-zero")
	}
	if stdout == nil {
		return fmt.Errorf("stdout writer is nil")
	}

	mux := newVideoMuxer(stdout, 1280, 720, c.cfg.FPS, c.log)
	defer func() {
		if err := mux.Close(); err != nil {
			c.log.Printf("[MUX] close: %v", err)
			if runErr == nil {
				runErr = err
			}
		}
	}()
	attempt := 0
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		attempt++
		c.log.Printf("[CONNECT] attempt %d to %s:%d", attempt, c.cfg.IP, c.cfg.Port)
		err := c.runSession(ctx, mux)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		var authErr *authenticationError
		var outErr *outputError
		if errors.As(err, &authErr) || errors.As(err, &outErr) {
			return err
		}
		if err != nil {
			c.log.Printf("[SESSION] %v", err)
		}
		if err := sleepContext(ctx, 2*time.Second); err != nil {
			return err
		}
	}
}

func (c *Client) runSession(ctx context.Context, mux *videoMuxer) error {
	ticket, version, err := c.getAuthTicket(ctx)
	if err != nil {
		return fmt.Errorf("auth: %w", err)
	}
	c.log.Printf("[AUTH] success ticket=%d deviceVersion=%d", ticket, version)

	conn, err := c.dial(ctx)
	if err != nil {
		return fmt.Errorf("stream connect: %w", err)
	}
	defer conn.Close()
	c.setStreamConn(conn)
	defer c.clearStreamConn(conn)
	if tcp, ok := conn.(*net.TCPConn); ok {
		_ = tcp.SetNoDelay(true)
		_ = tcp.SetReadBuffer(0x20000)
		_ = tcp.SetWriteBuffer(0x10000)
	}

	login := buildStreamLogin(c.cfg.DeviceID, ticket)
	if err := c.writeStream(conn, login); err != nil {
		return fmt.Errorf("send command 301: %w", err)
	}
	resp, err := readReply(ctx, conn, 412, 5*time.Second, 60*time.Millisecond)
	if err != nil {
		return fmt.Errorf("receive command 401: %w", err)
	}
	streamInfo, err := parseStreamLoginResponse(resp)
	if err != nil {
		return err
	}
	mux.SetDimensions(streamInfo.Width, streamInfo.Height)
	c.log.Printf("[STREAM] login OK commVersion=%d size=%dx%d maxPacket=%d audio=%dHz/%dbit/%dch",
		streamInfo.CommunicationVersion, streamInfo.Width, streamInfo.Height,
		streamInfo.MaxPacketSize, streamInfo.AudioFrequency, streamInfo.AudioBits, streamInfo.AudioChannels)

	var key []byte
	if version > 30 {
		key = mediaKey(ticket)
		if c.cfg.Debug {
			c.log.Printf("[KEY] media AES key derived (value hidden)")
		}
	}

	start, media := buildStartStream()
	if err := c.writeStream(conn, start); err != nil {
		return fmt.Errorf("send command 303: %w", err)
	}
	if err := c.writeStream(conn, media); err != nil {
		return fmt.Errorf("send command 0x2101: %w", err)
	}
	c.log.Printf("[STREAM] media requested")

	return c.receive(ctx, conn, mux, version, streamInfo, key)
}

func (c *Client) setStreamConn(conn net.Conn) {
	c.streamMu.Lock()
	c.stream = conn
	c.streamMu.Unlock()
}

func (c *Client) clearStreamConn(conn net.Conn) {
	c.streamMu.Lock()
	if c.stream == conn {
		c.stream = nil
	}
	c.streamMu.Unlock()
}

func (c *Client) writeStream(conn net.Conn, p []byte) error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	return writeAllConn(conn, p)
}

func (c *Client) dial(ctx context.Context) (net.Conn, error) {
	d := net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}
	return d.DialContext(ctx, "tcp", net.JoinHostPort(c.cfg.IP, fmt.Sprint(c.cfg.Port)))
}

func (c *Client) getAuthTicket(ctx context.Context) (uint32, byte, error) {
	conn, err := c.dial(ctx)
	if err != nil {
		return 0, 0, err
	}
	defer conn.Close()

	password, err := makePassword(c.cfg.Password)
	if err != nil {
		return 0, 0, err
	}
	request := buildAuthRequest(c.cfg.DeviceID, c.cfg.Username, password)
	if err := writeAllConn(conn, request); err != nil {
		return 0, 0, err
	}
	resp, err := readReply(ctx, conn, 256, 5*time.Second, 60*time.Millisecond)
	if err != nil {
		return 0, 0, err
	}
	auth, err := parseAuthResponse(resp)
	if err != nil {
		if len(resp) >= 8 && getU32(resp, 0) == cmdAuthResponse && getU32(resp, 4) != 1001 {
			return 0, 0, &authenticationError{err: err}
		}
		return 0, 0, err
	}
	return auth.Ticket, auth.DeviceVersion, nil
}

func (c *Client) receive(ctx context.Context, conn net.Conn, mux *videoMuxer, deviceVersion byte, info streamLoginResponse, key []byte) error {
	assembler := newFragmentAssembler()

	var fragmentCount uint32
	ackTimer := time.Now()
	header := make([]byte, 12)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := readExact(ctx, conn, header, 15*time.Second); err != nil {
			return err
		}
		fh, err := parseFragmentHeader(header)
		if err != nil {
			c.log.Printf("[SKIP] %v", err)
			continue
		}
		payload := make([]byte, int(fh.Length))
		if err := readExact(ctx, conn, payload, 15*time.Second); err != nil {
			return err
		}

		fragmentCount++
		if fragmentCount%30 == 0 {
			ack := make([]byte, 16)
			putU32(ack, 0, cmdFlowAck)
			putU16(ack, 4, uint16(fragmentCount))
			elapsed := time.Since(ackTimer).Milliseconds()
			if elapsed > 65535 {
				elapsed = 65535
			}
			putU16(ack, 6, uint16(elapsed))
			ackTimer = time.Now()
			if err := c.writeStream(conn, ack); err != nil {
				return fmt.Errorf("flow-control ACK: %w", err)
			}
		}

		if fh.Type == 0x5B {
			continue
		}
		if fh.Type != 0x00 && fh.Type != 0x01 && fh.Type != 0x28 && fh.Type != 0x29 && fh.Type != 0x09 && fh.Type != 0x1A {
			c.log.Printf("[FRAME] unknown type=0x%02x len=%d", fh.Type, fh.Length)
			continue
		}

		assembled, complete, err := assembler.push(fh, payload)
		if err != nil {
			c.log.Printf("[FRAG] %v", err)
			continue
		}
		if !complete {
			continue
		}

		frame, err := parseMediaFrame(fh.Type, assembled)
		if err != nil {
			c.log.Printf("[FRAME] %v", err)
			continue
		}
		if c.cfg.Debug {
			c.log.Printf("[FRAME] type=0x%02x id=%d kind=%d rate=%d timestamp=%d bytes=%d", fh.Type, frame.FrameID, frame.FrameType, frame.FrameRate, frame.Timestamp, len(frame.Payload))
		}
		var rawJPEGHead, rawJPEGTail []byte
		if fh.Type == 0x09 {
			rawJPEGHead = append([]byte(nil), frame.Payload[:min(len(frame.Payload), 8)]...)
			rawJPEGTail = append([]byte(nil), frame.Payload[max(0, len(frame.Payload)-8):]...)
		}
		decryptPath := "none"
		if deviceVersion > 30 {
			if info.CommunicationVersion == 21 {
				decryptPath = "pre2k"
				err = decryptMediaPre2k(frame.Payload, key, 1)
			} else if fh.Type == 0x1A {
				decryptPath = "audio-ecb"
				err = decryptAudioFrame(frame.Payload, key)
			} else {
				decryptPath = "video-4-of-5-blocks"
				err = decryptVideoFrame(frame.Payload, key)
			}
			if err != nil {
				return fmt.Errorf("decrypt frame type 0x%02x: %w", fh.Type, err)
			}
		}

		switch fh.Type {
		case 0x09:
			jpeg, trimmed, err := normalizeJPEG(frame.Payload)
			if err != nil {
				head := frame.Payload[:min(len(frame.Payload), 8)]
				tail := frame.Payload[max(0, len(frame.Payload)-8):]
				c.log.Printf("[JPEG] invalid frame: %v len=%d decryptedHead=%x decryptedTail=%x rawHead=%x rawTail=%x decrypt=%s deviceVersion=%d commVersion=%d",
					err, len(frame.Payload), head, tail, rawJPEGHead, rawJPEGTail, decryptPath, deviceVersion, info.CommunicationVersion)
				continue
			}
			if trimmed > 0 && c.cfg.Debug {
				c.log.Printf("[JPEG] trimmed %d trailing padding bytes", trimmed)
			}
			if err := mux.WriteJPEG(jpeg, frame.Timestamp); err != nil {
				return &outputError{err: err}
			}
		case 0x00, 0x01:
			if err := mux.WriteH264(frame.Payload, fh.Type == 0x00, frame.Timestamp); err != nil {
				return &outputError{err: err}
			}
		case 0x28, 0x29:
			// These are the firmware's alternate-video types. The original client
			// forwards their Annex-B payload unchanged, but the source does not
			// establish whether they are AVC or HEVC. Only accept them when the
			// payload proves it is AVC; otherwise fail loudly instead of tagging
			// arbitrary bytes as H.264 in the MKV header.
			if err := mux.WriteAlternateVideo(frame.Payload, fh.Type == 0x28, frame.Timestamp); err != nil {
				return &outputError{err: err}
			}
		case 0x1A:
			// Audio type 0x1A is still decrypted using the original transform.
			// Its codec is not identified by the current source, so no false
			// Matroska audio CodecID is written here.
			c.log.Printf("[AUDIO] received decoded payload len=%d; muxing skipped (codec not identified)", len(frame.Payload))
		}
	}
}

func readExact(ctx context.Context, conn net.Conn, p []byte, timeout time.Duration) error {
	stopCancel := context.AfterFunc(ctx, func() { _ = conn.SetReadDeadline(time.Now()) })
	defer stopCancel()
	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetReadDeadline(minTime(time.Now().Add(timeout), deadline))
	} else {
		_ = conn.SetReadDeadline(time.Now().Add(timeout))
	}
	_, err := io.ReadFull(conn, p)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("read %d bytes: %w", len(p), err)
	}
	return nil
}

func readReply(ctx context.Context, conn net.Conn, max int, totalTimeout, quietTimeout time.Duration) ([]byte, error) {
	stopCancel := context.AfterFunc(ctx, func() { _ = conn.SetReadDeadline(time.Now()) })
	defer stopCancel()
	buf := make([]byte, max)
	totalDeadline := time.Now().Add(totalTimeout)
	if d, ok := ctx.Deadline(); ok && d.Before(totalDeadline) {
		totalDeadline = d
	}
	n := 0
	for n < max {
		deadline := totalDeadline
		if n > 0 && time.Now().Add(quietTimeout).Before(deadline) {
			deadline = time.Now().Add(quietTimeout)
		}
		_ = conn.SetReadDeadline(deadline)
		got, err := conn.Read(buf[n:])
		if got > 0 {
			n += got
		}
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			if ne, ok := err.(net.Error); ok && ne.Timeout() {
				if n > 0 {
					break
				}
				if time.Now().After(totalDeadline) {
					return nil, fmt.Errorf("response timeout")
				}
				continue
			}
			if errors.Is(err, io.EOF) && n > 0 {
				break
			}
			return nil, err
		}
	}
	if n == 0 {
		return nil, fmt.Errorf("empty response")
	}
	return buf[:n], nil
}

func writeAllConn(w io.Writer, p []byte) error {
	for len(p) > 0 {
		n, err := w.Write(p)
		if err != nil {
			return err
		}
		if n == 0 {
			return io.ErrShortWrite
		}
		p = p[n:]
	}
	return nil
}

func sleepContext(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func minTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}
