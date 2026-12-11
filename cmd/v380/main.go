package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"strconv"
	"syscall"

	"github.com/yonle/v380-go/internal/v380"
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == "discover" {
		discover()
		return
	}

	fs := flag.NewFlagSet("v380", flag.ExitOnError)
	ip := fs.String("ip", env("V380_IP", ""), "camera IPv4 address")
	port := fs.Int("port", envInt("V380_PORT", 8800), "camera TCP port")
	source := fs.String("source", env("V380_SOURCE", "lan"), "source to connect camera from [lan|cloud]")
	deviceID := fs.Uint("device-id", envUint("V380_DEVICE_ID", 0), "numeric V380 device ID")
	username := fs.String("username", env("V380_USERNAME", ""), "camera username")
	password := fs.String("password", "", "camera password (or use V380_PASSWORD environment variable)")
	fps := fs.Int("fps", 4, "fallback/default video frame rate")
	debug := fs.Bool("debug", false, "enable protocol debug logs on stderr")
	control := fs.Bool("control", false, "enable interactive keyboard camera controls")
	_ = fs.Parse(os.Args[1:])

	if *deviceID > uint(^uint32(0)) {
		fatalf("device ID is larger than uint32")
	}
	logger := log.New(crlfWriter{w: os.Stderr}, "", log.LstdFlags|log.Lmicroseconds)
	passwordValue := *password
	if passwordValue == "" {
		passwordValue = os.Getenv("V380_PASSWORD")
	}
	var ConnSource v380.Source
	switch *source {
	case "lan":
		ConnSource = v380.SourceLAN
	case "cloud":
		ConnSource = v380.SourceCloud
	default:
		fatalf("unknown source: %s", source)
	}
	cfg := v380.Config{
		Source:   ConnSource,
		IP:       *ip,
		Port:     *port,
		DeviceID: uint32(*deviceID),
		Username: *username,
		Password: passwordValue,
		FPS:      *fps,
		Debug:    *debug,
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	client := v380.NewClient(cfg, logger)
	var err error

	if *control {
		err = runWithKeyboardControl(ctx, client, logger)
	} else {
		err = client.Run(ctx, os.Stdout)
	}

	if err != nil && !errors.Is(err, context.Canceled) {
		fatalf("%v", err)
	}
}

func discover() {
	devices, err := v380.Discover()
	if err != nil {
		fatalf("discovery: %v", err)
	}
	if len(devices) == 0 {
		fmt.Fprintln(os.Stderr, "No V380 devices responded to broadcast discovery.")
		return
	}
	fmt.Fprintln(os.Stdout, "MAC\tDEVICE_ID\tIP\tSUBNET\tGATEWAY")
	for _, d := range devices {
		fmt.Fprintf(os.Stdout, "%s\t%s\t%s\t%s\t%s\n", d.MAC, d.DeviceID, d.IP, d.Subnet, d.Gateway)
	}
}

func env(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func envInt(key string, fallback int) int {
	if v := os.Getenv(key); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
	}
	return fallback
}

func envUint(key string, fallback uint) uint {
	if v := os.Getenv(key); v != "" {
		if n, err := strconv.ParseUint(v, 10, 32); err == nil {
			return uint(n)
		}
	}
	return fallback
}

func fatalf(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "v380: "+format+"\n", args...)
	os.Exit(1)
}
