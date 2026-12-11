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

type Source uint8

const (
	SourceLAN Source = iota
	SourceCloud
)

func u32LEBytes(v uint32) []byte {
	b := make([]byte, 4)
	putU32(b, 0, v)
	return b
}

type Config struct {
	Source   Source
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

const (
	streamReceiveWatchdog       = 3 * time.Second
	streamStartupReceiveTimeout = 6 + streamReceiveWatchdog
	heartbeatInterval           = 3 * time.Second
)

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

func (c *Client) resolveConnectionTarget(ctx context.Context) error {
	switch c.cfg.Source {
	case SourceLAN:
		return nil

	case SourceCloud:
		relayIP, err := getCloudRelay(ctx, c.cfg.DeviceID)
		if err != nil {
			return fmt.Errorf("cloud relay discovery: %w", err)
		}

		// Reuse the existing connection configuration.
		c.cfg.IP = relayIP

		c.log.Printf(
			"[CLOUD] selected relay %s:%d",
			c.cfg.IP,
			c.cfg.Port,
		)

		return nil

	default:
		return fmt.Errorf("unsupported stream source %d", c.cfg.Source)
	}
}

func (c *Client) Run(ctx context.Context, stdout io.Writer) (runErr error) {
	switch c.cfg.Source {
	case SourceLAN:
		if c.cfg.IP == "" {
			return fmt.Errorf("IP is required for LAN source")
		}
	case SourceCloud:
		// Relay IP is obtained through Cloud dispatch.
	default:
		return fmt.Errorf("unsupported stream source %d", c.cfg.Source)
	}

	if c.cfg.Username == "" || c.cfg.Password == "" {
		return fmt.Errorf("username and password are required")
	}
	if c.cfg.DeviceID == 0 {
		return fmt.Errorf("device ID must be non-zero")
	}
	if stdout == nil {
		return fmt.Errorf("stdout writer is nil")
	}

	target := net.JoinHostPort(c.cfg.IP, fmt.Sprint(c.cfg.Port))
	if c.cfg.Source == SourceCloud {
		target = "Cloud dispatch"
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
	totalAttempts := 0
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		attempt++
		totalAttempts++
		c.log.Printf("[CONNECT] attempt %d (total=%d) to %s", attempt, totalAttempts, target)
		onMedia := func() { attempt = 0 }
		err := c.runSession(ctx, mux, onMedia)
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

func (c *Client) runSession(
	ctx context.Context,
	mux *videoMuxer,
	onMedia func(),
) (runErr error) {
	if err := c.resolveConnectionTarget(ctx); err != nil {
		return err
	}

	auth, err := c.getAuthTicket(ctx)
	if err != nil {
		return fmt.Errorf("auth: %w", err)
	}

	c.log.Printf("[AUTH] success deviceVersion=%d", auth.DeviceVersion)

	sessionCtx, cancelSession := context.WithCancel(ctx)
	defer cancelSession()

	if c.cfg.Source == SourceLAN {
		if err := c.establishLANControlSession(
			sessionCtx,
			auth.Ticket,
		); err != nil {
			return err
		}
	}

	// Open media connection.
	conn, err := c.dial(sessionCtx)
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

	// Stream login.
	login, err := c.makeStreamLoginPacket(auth)
	if err != nil {
		return err
	}

	if err := c.writeStream(conn, login); err != nil {
		return fmt.Errorf("send command 301: %w", err)
	}

	resp, err := readReply(
		sessionCtx,
		conn,
		412,
		5*time.Second,
		60*time.Millisecond,
	)
	if err != nil {
		return fmt.Errorf("receive command 401: %w", err)
	}

	if c.cfg.Debug {
		c.log.Printf("[RX-401] len=%d hex=% x", len(resp), resp)
	}

	streamInfo, err := c.parseStreamLoginReply(resp)
	if err != nil {
		return err
	}

	mux.SetDimensions(streamInfo.Width, streamInfo.Height)
	mux.BeginSession()

	if c.cfg.Source == SourceLAN {
		c.log.Printf(
			"[STREAM] login OK commVersion=%d size=%dx%d maxPacket=%d audio=%dHz/%dbit/%dch",
			streamInfo.CommunicationVersion,
			streamInfo.Width,
			streamInfo.Height,
			streamInfo.MaxPacketSize,
			streamInfo.AudioFrequency,
			streamInfo.AudioBits,
			streamInfo.AudioChannels,
		)
	} else {
		c.log.Printf(
			"[STREAM] Cloud login OK size=%dx%d",
			streamInfo.Width,
			streamInfo.Height,
		)
	}

	var key []byte
	if auth.DeviceVersion > 30 {
		key = mediaKey(auth.Ticket)

		if c.cfg.Debug {
			c.log.Printf("[KEY] media AES key derived (value hidden)")
		}
	}

	// 303 and 2101 are shared by LAN and Cloud.
	start, mediaRequest := buildStartStream()

	if err := c.writeStream(conn, start); err != nil {
		return fmt.Errorf("send command 303: %w", err)
	}

	if err := c.writeStream(conn, mediaRequest); err != nil {
		return fmt.Errorf("send command 2101: %w", err)
	}

	heartbeatErr, heartbeatDone := c.startHeartbeat(
		sessionCtx,
		conn,
		cancelSession,
	)

	defer func() {
		cancelSession()
		<-heartbeatDone

		select {
		case err := <-heartbeatErr:
			if runErr == nil || errors.Is(runErr, context.Canceled) {
				runErr = err
			}
		default:
		}
	}()

	return c.receive(
		sessionCtx,
		conn,
		mux,
		auth.DeviceVersion,
		streamInfo,
		key,
		onMedia,
	)
}

func (c *Client) startHeartbeat(
	ctx context.Context,
	conn net.Conn,
	cancel context.CancelFunc,
) (<-chan error, <-chan struct{}) {
	errCh := make(chan error, 1)
	done := make(chan struct{})

	go func() {
		defer close(done)

		ticker := time.NewTicker(heartbeatInterval)
		defer ticker.Stop()

		for {
			select {
			case <-ctx.Done():
				return

			case <-ticker.C:
				// Bound a potentially stalled socket write.
				_ = conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
				err := c.writeStream(conn, buildHeartbeat())
				_ = conn.SetWriteDeadline(time.Time{})

				if err != nil {
					errCh <- fmt.Errorf("send heartbeat command 188: %w", err)
					cancel()
					return
				}

				if c.cfg.Debug {
					c.log.Printf("[HEARTBEAT] command 188 sent")
				}
			}
		}
	}()

	return errCh, done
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

func (c *Client) getAuthTicket(ctx context.Context) (authResponse, error) {
	conn, err := c.dial(ctx)
	if err != nil {
		return authResponse{}, err
	}
	defer conn.Close()

	password, err := makePassword(c.cfg.Password)
	if err != nil {
		return authResponse{}, err
	}

	request, err := c.makeAuthPacket(password)
	if err != nil {
		return authResponse{}, err
	}

	if err := writeAllConn(conn, request); err != nil {
		return authResponse{}, err
	}

	resp, err := readReply(ctx, conn, 256, 5*time.Second, 60*time.Millisecond)
	if err != nil {
		return authResponse{}, err
	}

	auth, err := parseAuthResponse(resp)
	if err != nil {
		if len(resp) >= 8 &&
			getU32(resp, 0) == cmdAuthResponse &&
			getU32(resp, 4) != 1001 {
			return authResponse{}, &authenticationError{err: err}
		}
		return authResponse{}, err
	}

	return auth, nil
}

func (c *Client) makeAuthPacket(password []byte) ([]byte, error) {
	switch c.cfg.Source {
	case SourceLAN:
		return buildAuthRequest(
			c.cfg.DeviceID,
			c.cfg.Username,
			password,
		), nil

	case SourceCloud:
		return buildAuthRequest_cloud(
			c.cfg.DeviceID,
			uint32(c.cfg.Port),
			c.cfg.Username,
			password,
		), nil

	default:
		return nil, fmt.Errorf("unsupported stream source %d", c.cfg.Source)
	}
}

func (c *Client) makeStreamLoginPacket(auth authResponse) ([]byte, error) {
	switch c.cfg.Source {
	case SourceLAN:
		return buildStreamLogin(c.cfg.DeviceID, auth.Ticket), nil

	case SourceCloud:
		return buildStreamLogin_cloud(
			c.cfg.DeviceID,
			uint32(c.cfg.Port),
			u32LEBytes(auth.Ticket),
			u32LEBytes(auth.SessionID),
		), nil

	default:
		return nil, fmt.Errorf("unsupported stream source %d", c.cfg.Source)
	}
}

func (c *Client) parseStreamLoginReply(p []byte) (streamLoginResponse, error) {
	switch c.cfg.Source {
	case SourceLAN:
		return parseStreamLoginResponse(p)

	case SourceCloud:
		if err := checkStreamLoginResponse_cloud(p); err != nil {
			return streamLoginResponse{}, err
		}

		// Cloud 401 does not expose verified LAN metadata.
		// Actual dimensions arrive in the 0x1f media record.
		return streamLoginResponse{
			Width:  1280,
			Height: 720,
		}, nil

	default:
		return streamLoginResponse{}, fmt.Errorf(
			"unsupported stream source %d",
			c.cfg.Source,
		)
	}
}

func (c *Client) establishLANControlSession(
	ctx context.Context,
	ticket uint32,
) error {
	conn, err := c.dial(ctx)
	if err != nil {
		return fmt.Errorf("session connect: %w", err)
	}
	defer conn.Close()

	if tcp, ok := conn.(*net.TCPConn); ok {
		_ = tcp.SetNoDelay(true)
		_ = tcp.SetReadBuffer(0x20000)
		_ = tcp.SetWriteBuffer(0x10000)
	}

	request := buildSessionRequest(c.cfg.DeviceID, ticket)
	if err := c.writeStream(conn, request); err != nil {
		return fmt.Errorf("send command 377: %w", err)
	}

	response, err := readReply(
		ctx,
		conn,
		16,
		5*time.Second,
		60*time.Millisecond,
	)
	if err != nil {
		return fmt.Errorf("receive command 477: %w", err)
	}

	if err := parseSessionResponse(response); err != nil {
		return err
	}

	c.log.Printf("[SESSION] LAN control connection established")
	return nil
}

func (c *Client) receive(
	ctx context.Context,
	conn net.Conn,
	mux *videoMuxer,
	deviceVersion byte,
	info streamLoginResponse,
	key []byte,
	onMedia func(),
) error {
	assembler := newFragmentAssembler()

	// Allow extra time for the first media fragment to arrive.
	// After media starts, enforce the shorter inactivity watchdog.
	mediaSeen := false

	receiveReadTimeout := func() time.Duration {
		if mediaSeen {
			return streamReceiveWatchdog
		}
		return streamStartupReceiveTimeout
	}

	reportWatchdog := func(stage string, err error) {
		var netErr net.Error
		if mediaSeen && errors.As(err, &netErr) && netErr.Timeout() {
			c.log.Printf(
				"[WATCHDOG] no incoming data for %s while reading %s; reconnecting",
				streamReceiveWatchdog,
				stage,
			)
		}
	}

	var fragmentCount uint32
	ackTimer := time.Now()
	header := make([]byte, 12)

	for {
		if err := ctx.Err(); err != nil {
			return err
		}

		if err := readExactIdle(ctx, conn, header, receiveReadTimeout()); err != nil {
			reportWatchdog("fragment header", err)
			return err
		}
		if header[0] == 0x1f && c.cfg.Source == SourceCloud {
			info, err := parseCloudMediaInfo(header)
			if err != nil {
				return fmt.Errorf("Cloud media info: %w", err)
			}

			mux.SetDimensions(info.Width, info.Height)

			if c.cfg.Debug {
				c.log.Printf(
					"[CLOUD-MEDIA] dimensions=%dx%d value=0x%02x",
					info.Width,
					info.Height,
					info.Value,
				)
			}

			continue
		}
		fh, err := parseFragmentHeader(header)
		if err != nil {
			c.log.Printf("[SKIP] %v raw=%x", err, header)
			continue
		}
		payload := make([]byte, int(fh.Length))
		if err := readExactIdle(ctx, conn, payload, receiveReadTimeout()); err != nil {
			reportWatchdog("fragment payload", err)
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

		if c.cfg.Debug && (fh.Type == 0x16 || fh.Type == 0x1A) {
			c.log.Printf(
				"[RX-AUDIO] type=0x%02x total=%d index=%d len=%d head=%x",
				fh.Type,
				fh.Total,
				fh.Index,
				fh.Length,
				payload[:min(len(payload), 12)],
			)
		}

		if fh.Type == 0x5B {
			continue
		}
		if fh.Type != 0x00 &&
			fh.Type != 0x01 &&
			fh.Type != 0x28 &&
			fh.Type != 0x29 &&
			fh.Type != 0x09 &&
			fh.Type != 0x16 &&
			fh.Type != 0x1A {
			c.log.Printf("[FRAME] unknown type=0x%02x len=%d", fh.Type, fh.Length)
			continue
		}

		assembled, complete, err := assembler.push(fh, payload)
		if err != nil {
			c.log.Printf("[FRAG] %v", err)
			continue
		}

		// The first accepted frame fragment establishes that this session
		// is working. Ignore orphan continuation fragments (Index != 0).
		if fh.Index == 0 && !mediaSeen {
			mediaSeen = true

			if onMedia != nil {
				onMedia()
				onMedia = nil
			}
		}

		if !complete {
			continue
		}

		// 0x16 carries the same 16-byte media header as video. Parse it before
		// stripping the header so audio uses the camera's shared A/V timestamp.
		if fh.Type == 0x16 {
			const mediaHeaderSize = 16

			if len(assembled) <= mediaHeaderSize {
				c.log.Printf("[AUDIO] invalid frame size=%d", len(assembled))
				continue
			}

			frame, err := parseMediaFrame(fh.Type, assembled)
			if err != nil {
				c.log.Printf("[AUDIO] invalid IMA ADPCM frame: %v", err)
				continue
			}
			audioData := frame.Payload

			// Decrypt the entire audio payload, including its IMA header.
			if deviceVersion > 30 {
				if info.CommunicationVersion == 21 {
					err = decryptMediaPre2k(audioData, key, 1)
				} else {
					err = decryptAudioFrame(audioData, key)
				}

				if err != nil {
					return fmt.Errorf("decrypt audio frame 0x16: %w", err)
				}
			}

			// Identify the audio codec from the actual incoming frame type.
			// IMA ADPCM uses Microsoft block-aligned encoding.
			if err := mux.SetIMAADPCMFormat(
				8000,
				1,
				len(audioData),
			); err != nil {
				return &outputError{err: fmt.Errorf("configure IMA ADPCM track: %w", err)}
			}

			// Preserve the original compressed audio.
			if err := mux.WriteIMAADPCM(audioData, frame.Timestamp); err != nil {
				return &outputError{err: err}
			}

			if c.cfg.Debug {
				c.log.Printf(
					"[AUDIO] IMA ADPCM: timestamp=%d compressed=%d blockAlign=%d",
					frame.Timestamp,
					len(audioData),
					len(audioData),
				)
			}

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
			// V380Decoder identifies 0x28/0x29 as H.265; 0x28 is the I-frame type.
			if err := mux.WriteH265(frame.Payload, fh.Type == 0x28, frame.Timestamp); err != nil {
				return &outputError{err: err}
			}
		case 0x1A:
			// G.711 A-law (PCMA).
			// Codec selection is based on the actual incoming media type.

			if err := mux.SetG711ALawFormat(
				8000,
				1,
			); err != nil {
				return &outputError{err: fmt.Errorf("configure PCMA track: %w", err)}
			}

			// Preserve the original G.711 A-law payload.
			if err := mux.WriteG711ALaw(frame.Payload, frame.Timestamp); err != nil {
				return &outputError{err: err}
			}

			if c.cfg.Debug {
				c.log.Printf(
					"[AUDIO] PCMA: compressed=%d",
					len(frame.Payload),
				)
			}
		}
	}
}

// readExactIdle reads exactly len(p) bytes while applying an inactivity
// deadline to each individual network read. Unlike a single deadline around
// io.ReadFull, this permits a fragmented TCP read to make slow but continuous
// progress without disabling the inactivity watchdog.
func readExactIdle(ctx context.Context, conn net.Conn, p []byte, idleTimeout time.Duration) error {
	stopCancel := context.AfterFunc(ctx, func() { _ = conn.SetReadDeadline(time.Now()) })
	defer stopCancel()

	want := len(p)
	for len(p) > 0 {
		if err := ctx.Err(); err != nil {
			return err
		}

		deadline := time.Now().Add(idleTimeout)
		if ctxDeadline, ok := ctx.Deadline(); ok && ctxDeadline.Before(deadline) {
			deadline = ctxDeadline
		}
		if err := conn.SetReadDeadline(deadline); err != nil {
			return fmt.Errorf("set read deadline: %w", err)
		}
		if err := ctx.Err(); err != nil {
			_ = conn.SetReadDeadline(time.Now())
			return err
		}

		n, err := conn.Read(p)
		if n > 0 {
			p = p[n:]
		}
		if len(p) == 0 {
			return nil
		}
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return fmt.Errorf("read %d bytes: %w", want, err)
		}
		if n == 0 {
			return fmt.Errorf("read %d bytes: %w", want, io.ErrNoProgress)
		}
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
