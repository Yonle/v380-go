package v380

import (
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const (
	cloudDispatchURL              = "http://dispa1.av380.net:8001/api/v1/get_stream_server"
	cloudDispatchPlatform  uint32 = 10001
	cloudRelayProbePort           = 8800
	cloudDispatchTimeout          = 10 * time.Second
	cloudRelayProbeTimeout        = 3 * time.Second
	cloudDispatchMaxBody          = 1 << 20 // 1 MiB
)

const cloudDispatchSecretSuffix = "hsdata2022"

type cloudDispatchRequest struct {
	DeviceID  uint32 `json:"dev_id"`
	Platform  uint32 `json:"platform"`
	Timestamp int64  `json:"timestamp"`
	Sign      string `json:"sign"`
}

type cloudDispatchResponse struct {
	Code int `json:"code"`
	Data []struct {
		IP string `json:"ip"`
	} `json:"data"`
}

// buildCloudDispatchSignature creates the signature expected by the dispatch
// endpoint. The suffix is appended directly to the timestamp, with no extra
// separator.
func buildCloudDispatchSignature(deviceID, platform uint32, timestamp int64) string {
	plain := fmt.Sprintf(
		"dev_id=%d&platform=%d&timestamp=%d%s",
		deviceID,
		platform,
		timestamp,
		cloudDispatchSecretSuffix,
	)
	sum := sha1.Sum([]byte(plain))
	return hex.EncodeToString(sum[:])
}

// fetchCloudRelayCandidates asks the dispatch service for relay addresses.
// It returns the IP fields in the order supplied by the service; it does not
// probe them or decide which port should be used for the actual media session.
func fetchCloudRelayCandidates(ctx context.Context, deviceID uint32) ([]string, error) {
	requestCtx, cancel := context.WithTimeout(ctx, cloudDispatchTimeout)
	defer cancel()

	timestamp := time.Now().Unix()
	payload := cloudDispatchRequest{
		DeviceID:  deviceID,
		Platform:  cloudDispatchPlatform,
		Timestamp: timestamp,
		Sign:      buildCloudDispatchSignature(deviceID, cloudDispatchPlatform, timestamp),
	}

	body, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("marshal Cloud dispatch request: %w", err)
	}

	req, err := http.NewRequestWithContext(
		requestCtx,
		http.MethodPost,
		cloudDispatchURL,
		bytes.NewReader(body),
	)
	if err != nil {
		return nil, fmt.Errorf("create Cloud dispatch request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("request Cloud dispatch service: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return nil, fmt.Errorf("Cloud dispatch service returned HTTP %s", resp.Status)
	}

	responseBody, err := io.ReadAll(io.LimitReader(resp.Body, cloudDispatchMaxBody+1))
	if err != nil {
		return nil, fmt.Errorf("read Cloud dispatch response: %w", err)
	}
	if len(responseBody) > cloudDispatchMaxBody {
		return nil, fmt.Errorf("Cloud dispatch response exceeds %d bytes", cloudDispatchMaxBody)
	}

	var result cloudDispatchResponse
	if err := json.Unmarshal(responseBody, &result); err != nil {
		return nil, fmt.Errorf("decode Cloud dispatch response: %w", err)
	}
	if result.Code != 2000 {
		return nil, fmt.Errorf("Cloud dispatch rejected request: code=%d", result.Code)
	}

	candidates := make([]string, 0, len(result.Data))
	seen := make(map[string]struct{}, len(result.Data))
	for _, item := range result.Data {
		ip := normalizeCloudRelayHost(item.IP)
		if ip == "" {
			continue
		}
		if _, ok := seen[ip]; ok {
			continue
		}
		seen[ip] = struct{}{}
		candidates = append(candidates, ip)
	}
	if len(candidates) == 0 {
		return nil, errors.New("Cloud dispatch returned no relay IPs")
	}

	return candidates, nil
}

// probeCloudRelay checks the dispatch candidate using the TCP port used by
// the older client for its reachability test. A successful probe only proves
// that this probe port is reachable; it does not determine the media port.
func probeCloudRelay(ctx context.Context, ip string) error {
	host := normalizeCloudRelayHost(ip)
	if host == "" {
		return errors.New("empty Cloud relay IP")
	}

	probeCtx, cancel := context.WithTimeout(ctx, cloudRelayProbeTimeout)
	defer cancel()

	address := net.JoinHostPort(host, strconv.Itoa(cloudRelayProbePort))
	conn, err := (&net.Dialer{}).DialContext(probeCtx, "tcp", address)
	if err != nil {
		return err
	}
	_ = conn.Close()
	return nil
}

// selectCloudRelay returns the first candidate accepting a TCP connection on
// the probe port, preserving the dispatch service's candidate order.
func selectCloudRelay(ctx context.Context, candidates []string) (string, error) {
	var failures []error

	for _, candidate := range candidates {
		ip := normalizeCloudRelayHost(candidate)
		if ip == "" {
			continue
		}

		if err := probeCloudRelay(ctx, ip); err != nil {
			failures = append(failures, fmt.Errorf("%s: %w", ip, err))
			if ctx.Err() != nil {
				return "", ctx.Err()
			}
			continue
		}
		return ip, nil
	}

	if len(failures) == 0 {
		return "", errors.New("no Cloud relay candidates to probe")
	}
	return "", fmt.Errorf(
		"no Cloud relay accepted a TCP connection on port %d: %w",
		cloudRelayProbePort,
		errors.Join(failures...),
	)
}

// getCloudRelay fetches relay candidates and returns the first reachable one.
// It returns only the relay host; the actual stream connection port remains
// a separate configuration decision for the caller.
func getCloudRelay(ctx context.Context, deviceID uint32) (string, error) {
	candidates, err := fetchCloudRelayCandidates(ctx, deviceID)
	if err != nil {
		return "", err
	}
	return selectCloudRelay(ctx, candidates)
}

func normalizeCloudRelayHost(host string) string {
	host = strings.TrimSpace(host)
	if len(host) >= 2 && host[0] == '[' && host[len(host)-1] == ']' {
		host = host[1 : len(host)-1]
	}
	return host
}
