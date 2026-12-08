//go:build windows

package v380

import (
	"context"
	"fmt"
	"net"
	"strings"
	"syscall"
	"time"
)

type DeviceInfo struct {
	MAC      string
	DeviceID string
	IP       string
	Subnet   string
	Gateway  string
}

func Discover() ([]DeviceInfo, error) {
	listenConfig := net.ListenConfig{
		Control: func(network, address string, raw syscall.RawConn) error {
			var sockErr error

			if err := raw.Control(func(fd uintptr) {
				// Windows uses syscall.Handle instead of int for socket handles.
				sockErr = syscall.SetsockoptInt(
					syscall.Handle(fd),
					syscall.SOL_SOCKET,
					syscall.SO_BROADCAST,
					1,
				)
			}); err != nil {
				return err
			}

			return sockErr
		},
	}

	packetConn, err := listenConfig.ListenPacket(
		context.Background(),
		"udp4",
		":10009",
	)
	if err != nil {
		return nil, fmt.Errorf("listen UDP :10009: %w", err)
	}
	defer packetConn.Close()

	conn, ok := packetConn.(*net.UDPConn)
	if !ok {
		return nil, fmt.Errorf(
			"UDP listener returned unexpected connection type %T",
			packetConn,
		)
	}

	_ = conn.SetReadBuffer(1 << 20)

	broadcast := &net.UDPAddr{
		IP:   net.IPv4bcast,
		Port: 10008,
	}

	query := []byte("NVDEVSEARCH^100")
	seen := make(map[string]DeviceInfo)
	buf := make([]byte, 4096)

	for attempt := 0; attempt < 5; attempt++ {
		if _, err := conn.WriteToUDP(query, broadcast); err != nil {
			return nil, err
		}

		deadline := time.Now().Add(250 * time.Millisecond)

		for time.Now().Before(deadline) {
			_ = conn.SetReadDeadline(deadline)

			n, from, err := conn.ReadFromUDP(buf)
			if err != nil {
				if ne, ok := err.(net.Error); ok && ne.Timeout() {
					break
				}
				return nil, err
			}

			parts := strings.Split(string(buf[:n]), "^")
			if len(parts) < 13 || parts[0] != "NVDEVRESULT" {
				continue
			}

			mac := parts[2]
			if _, ok := seen[mac]; ok {
				continue
			}

			ip := parts[3]
			if ip == "" {
				ip = from.IP.String()
			}

			seen[mac] = DeviceInfo{
				MAC:      mac,
				DeviceID: parts[12],
				IP:       ip,
				Subnet:   parts[4],
				Gateway:  parts[5],
			}
		}
	}

	out := make([]DeviceInfo, 0, len(seen))
	for _, d := range seen {
		out = append(out, d)
	}

	return out, nil
}
