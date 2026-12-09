package main

import (
	"context"
	"errors"
	"flag"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"
)

func main() {
	configPath := flag.String("config", "v380-http.yaml", "YAML configuration file")
	flag.Parse()

	logger := log.New(os.Stderr, "[HTTP] ", log.LstdFlags|log.Lmicroseconds)
	if err := run(*configPath, logger); err != nil {
		logger.Printf("fatal: %v", err)
		os.Exit(1)
	}
}

func run(configPath string, logger *log.Logger) error {
	cfg, err := loadConfig(configPath)
	if err != nil {
		return err
	}

	ctx, stopSignals := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stopSignals()

	cameras := startCameras(ctx, cfg.Cameras)
	service := &httpService{cameras: cameras, playerdir: cfg.PlayerDir}
	server := &http.Server{
		Addr:              cfg.Listen,
		Handler:           service.Handler(),
		ReadHeaderTimeout: 5 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    1 << 20,
		// No WriteTimeout: camera endpoints are intentionally long-lived streams.
	}

	serveErr := make(chan error, 1)
	go func() {
		logger.Printf("listening on %s", cfg.Listen)
		serveErr <- server.ListenAndServe()
	}()

	var runErr error
	select {
	case <-ctx.Done():
		logger.Printf("shutdown requested")
	case err := <-serveErr:
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			runErr = err
		}
	}

	// Stop upstream camera sessions first. Closing each broadcast hub unblocks
	// its HTTP subscribers, allowing graceful HTTP shutdown to finish.
	stopSignals()
	cameras.Stop()

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := server.Shutdown(shutdownCtx); err != nil {
		logger.Printf("graceful HTTP shutdown failed: %v", err)
		_ = server.Close()
		if runErr == nil {
			runErr = err
		}
	}

	return runErr
}
