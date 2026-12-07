package v380

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log"
	"net"
	"testing"
	"time"
)

func TestStartupFallbackSends2101AfterSilence(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	port := ln.Addr().(*net.TCPAddr).Port

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	serverErr := make(chan error, 1)

	go func() {
		fail := func(err error) {
			serverErr <- err
		}

		// Authentication connection.
		authConn, err := ln.Accept()
		if err != nil {
			fail(err)
			return
		}
		authReq := make([]byte, 520)
		if _, err := io.ReadFull(authConn, authReq); err != nil {
			_ = authConn.Close()
			fail(err)
			return
		}
		authResp := make([]byte, 256)
		putU32(authResp, 0, cmdAuthResponse)
		putU32(authResp, 4, 1001)
		authResp[12] = 30 // No media decryption required for this startup test.
		putU32(authResp, 13, 0x12345678)
		if err := writeAllConn(authConn, authResp); err != nil {
			_ = authConn.Close()
			fail(err)
			return
		}
		_ = authConn.Close()

		// Stream connection.
		streamConn, err := ln.Accept()
		if err != nil {
			fail(err)
			return
		}
		defer streamConn.Close()

		login := make([]byte, 256)
		if _, err := io.ReadFull(streamConn, login); err != nil {
			fail(err)
			return
		}
		if getU32(login, 0) != cmdStreamLogin {
			fail(errors.New("wrong stream login command"))
			return
		}

		resp := make([]byte, 32)
		putU32(resp, 0, 401)
		putU16(resp, 8, 20)
		putU32(resp, 10, 32)
		putU32(resp, 14, 24)
		if err := writeAllConn(streamConn, resp); err != nil {
			fail(err)
			return
		}

		start := make([]byte, 256)
		if _, err := io.ReadFull(streamConn, start); err != nil {
			fail(err)
			return
		}
		if getU32(start, 0) != cmdStartStream {
			fail(errors.New("wrong command 303 request"))
			return
		}

		// No media is sent. The client should issue the 16-byte fallback request
		// only after its startup grace period has elapsed.
		fallbackWaitStarted := time.Now()
		_ = streamConn.SetReadDeadline(time.Now().Add(streamStartupFallbackDelay + 2*time.Second))
		fallback := make([]byte, 16)
		if _, err := io.ReadFull(streamConn, fallback); err != nil {
			fail(err)
			return
		}
		if time.Since(fallbackWaitStarted) < streamStartupFallbackDelay-100*time.Millisecond {
			fail(errors.New("0x2101 fallback sent before startup grace period elapsed"))
			return
		}
		if getU32(fallback, 0) != cmdStartMedia || getU32(fallback, 8) != 0x1000 {
			fail(errors.New("wrong 0x2101 fallback request"))
			return
		}

		cancel()
		serverErr <- nil
	}()

	var output bytes.Buffer
	client := NewClient(
		Config{IP: "127.0.0.1", Port: port, DeviceID: 1234, Username: "admin", Password: "test"},
		log.New(io.Discard, "", 0),
	)
	runErr := client.Run(ctx, &output)
	if !errors.Is(runErr, context.Canceled) {
		t.Fatalf("Run() error=%v, want context.Canceled", runErr)
	}
}
