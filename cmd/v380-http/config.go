package main

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/yonle/v380-go/internal/v380"
	"gopkg.in/yaml.v3"
)

const maxConfigSize = 1 << 20 // 1 MiB

var aliasPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,62}$`)

type fileConfig struct {
	Server struct {
		Listen    string `yaml:"listen"`
		PlayerDir string `yaml:"playerdir"`
	} `yaml:"server"`
	Cameras map[string]cameraFileConfig `yaml:"cameras"`
}

type cameraFileConfig struct {
	Source   string   `yaml:"source"`
	IP       string   `yaml:"ip"`
	Port     int      `yaml:"port"`
	DeviceID deviceID `yaml:"device_id"`
	Username string   `yaml:"username"`
	Password string   `yaml:"password"`
	FPS      int      `yaml:"fps"`
	Debug    bool     `yaml:"debug"`
}

type deviceID uint32

// UnmarshalYAML accepts both decimal IDs and explicitly prefixed hexadecimal
// IDs. Quoted decimal values are accepted too, which is useful when copying an
// ID from device-discovery output.
func (id *deviceID) UnmarshalYAML(node *yaml.Node) error {
	if node.Kind != yaml.ScalarNode || node.Tag == "!!null" {
		return fmt.Errorf("device_id must be a decimal or 0x-prefixed integer")
	}

	raw := strings.TrimSpace(node.Value)
	base := 10
	if strings.HasPrefix(raw, "0x") || strings.HasPrefix(raw, "0X") {
		base = 0
	}

	value, err := strconv.ParseUint(raw, base, 32)
	if err != nil {
		return fmt.Errorf("invalid device_id %q: %w", raw, err)
	}
	*id = deviceID(value)
	return nil
}

type cameraConfig struct {
	Alias string
	V380  v380.Config
}

type appConfig struct {
	Listen    string
	PlayerDir string
	Cameras   []cameraConfig
}

func loadConfig(path string) (appConfig, error) {
	file, err := os.Open(path)
	if err != nil {
		return appConfig{}, fmt.Errorf("open config: %w", err)
	}
	defer file.Close()

	data, err := io.ReadAll(io.LimitReader(file, maxConfigSize+1))
	if err != nil {
		return appConfig{}, fmt.Errorf("read config: %w", err)
	}
	if len(data) > maxConfigSize {
		return appConfig{}, fmt.Errorf("config exceeds %d-byte limit", maxConfigSize)
	}

	var raw fileConfig
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	decoder.KnownFields(true)
	if err := decoder.Decode(&raw); err != nil {
		return appConfig{}, fmt.Errorf("parse YAML config: %w", err)
	}

	var extra yaml.Node
	if err := decoder.Decode(&extra); err != io.EOF {
		if err == nil {
			return appConfig{}, fmt.Errorf("config must contain exactly one YAML document")
		}
		return appConfig{}, fmt.Errorf("parse trailing YAML document: %w", err)
	}

	listen := strings.TrimSpace(raw.Server.Listen)
	if listen == "" {
		listen = ":8080"
	}
	if len(raw.Cameras) == 0 {
		return appConfig{}, fmt.Errorf("config must define at least one camera")
	}

	playerdir := strings.TrimSpace(raw.Server.PlayerDir)
	if playerdir == "" {
		playerdir = "playerdir/"
	}

	aliases := make([]string, 0, len(raw.Cameras))
	for alias := range raw.Cameras {
		aliases = append(aliases, alias)
	}
	sort.Strings(aliases)

	cameras := make([]cameraConfig, 0, len(aliases))
	for _, alias := range aliases {
		if !aliasPattern.MatchString(alias) {
			return appConfig{}, fmt.Errorf(
				"invalid camera alias %q: use 1-63 letters, digits, underscores, or hyphens; the first character must be alphanumeric",
				alias,
			)
		}
		if alias == "healthz" {
			return appConfig{}, fmt.Errorf("camera alias %q is reserved", alias)
		}

		entry := raw.Cameras[alias]
		entry.IP = strings.TrimSpace(entry.IP)
		entry.Username = strings.TrimSpace(entry.Username)

		var ConnSource v380.Source

		switch entry.Source {
		case "lan":
			ConnSource = v380.SourceLAN
		case "cloud":
			ConnSource = v380.SourceCloud
		}

		if ConnSource == v380.SourceLAN && entry.IP == "" {
			return appConfig{}, fmt.Errorf("camera %q requires IP address", alias)
		}
		if entry.Username == "" || entry.Password == "" {
			return appConfig{}, fmt.Errorf("camera %q requires username, and password", alias)
		}
		if entry.DeviceID == 0 {
			return appConfig{}, fmt.Errorf("camera %q requires a non-zero device_id", alias)
		}
		if entry.Port < 0 || entry.Port > 65535 {
			return appConfig{}, fmt.Errorf("camera %q has invalid port %d", alias, entry.Port)
		}
		if entry.FPS < 0 || entry.FPS > 240 {
			return appConfig{}, fmt.Errorf("camera %q has invalid fps %d (expected 0-240)", alias, entry.FPS)
		}

		cameras = append(cameras, cameraConfig{
			Alias: alias,
			V380: v380.Config{
				Source:   ConnSource,
				IP:       entry.IP,
				Port:     entry.Port,
				DeviceID: uint32(entry.DeviceID),
				Username: entry.Username,
				Password: entry.Password,
				FPS:      entry.FPS,
				Debug:    entry.Debug,
			},
		})
	}

	return appConfig{Listen: listen, PlayerDir: playerdir, Cameras: cameras}, nil
}
