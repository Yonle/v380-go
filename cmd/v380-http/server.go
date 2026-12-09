package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"sort"
	"sync"
	"time"

	"github.com/yonle/v380-go/internal/v380"
)

type cameraRuntime struct {
	alias  string
	hub    *broadcastHub
	client *v380.Client
	cancel context.CancelFunc
	done   chan struct{}

	mu  sync.RWMutex
	err error

	logger *log.Logger

	controlMu      sync.Mutex
	activePTZ      string
	ptzTimer       *time.Timer
	ptzGeneration  uint64
	sirenOn        bool
	controlsClosed bool

	controlStop chan struct{}
	controlDone chan struct{}
}

func startCamera(parent context.Context, cfg cameraConfig) *cameraRuntime {
	ctx, cancel := context.WithCancel(parent)
	hub := newBroadcastHub()
	logger := logForCamera(cfg.Alias)
	client := v380.NewClient(cfg.V380, logger)

	runtime := &cameraRuntime{
		alias:       cfg.Alias,
		hub:         hub,
		client:      client,
		cancel:      cancel,
		done:        make(chan struct{}),
		logger:      logger,
		controlStop: make(chan struct{}),
		controlDone: make(chan struct{}),
	}

	go func() {
		err := client.Run(ctx, hub)

		// Release any active controls when the camera session terminates.
		runtime.shutdownControls()

		runtime.mu.Lock()
		runtime.err = err
		runtime.mu.Unlock()

		hub.Close(err)

		if err != nil && !errors.Is(err, context.Canceled) {
			logger.Printf("[CAMERA] stopped: %v", err)
		} else {
			logger.Printf("[CAMERA] stopped")
		}

		close(runtime.done)
	}()

	go runtime.runSirenRefresh()

	return runtime
}

func (c *cameraRuntime) Stop() {
	c.cancel()
	<-c.done
}

func (c *cameraRuntime) status() (string, string) {
	select {
	case <-c.done:
		c.mu.RLock()
		err := c.err
		c.mu.RUnlock()
		if err != nil && !errors.Is(err, context.Canceled) {
			return "failed", err.Error()
		}
		return "stopped", ""
	default:
		if c.hub.IsReady() {
			return "streaming", ""
		}
		return "connecting", ""
	}
}

type cameraManager struct {
	byAlias map[string]*cameraRuntime
	ordered []*cameraRuntime
}

func startCameras(parent context.Context, configs []cameraConfig) *cameraManager {
	manager := &cameraManager{
		byAlias: make(map[string]*cameraRuntime, len(configs)),
		ordered: make([]*cameraRuntime, 0, len(configs)),
	}
	for _, cfg := range configs {
		runtime := startCamera(parent, cfg)
		manager.byAlias[cfg.Alias] = runtime
		manager.ordered = append(manager.ordered, runtime)
	}
	return manager
}

func (m *cameraManager) Stop() {
	var wg sync.WaitGroup
	for _, camera := range m.ordered {
		wg.Add(1)
		go func(camera *cameraRuntime) {
			defer wg.Done()
			camera.Stop()
		}(camera)
	}
	wg.Wait()
}

type httpService struct {
	cameras   *cameraManager
	playerdir string
}

func (s *httpService) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", s.handleHealth)
	for alias, camera := range s.cameras.byAlias {
		mux.Handle("/"+alias+"/control", cameraControlHandler{camera: camera})
		mux.Handle("/"+alias, cameraHandler{camera: camera})
	}

	mux.HandleFunc("/", s.handleIndex)
	if s.playerdir != "" {
		playerFS := http.FileServer(http.Dir(s.playerdir))
		mux.Handle("/player/", http.StripPrefix("/player/", playerFS))
		mux.Handle("/player", http.RedirectHandler("/player/", http.StatusMovedPermanently))
	} else {
		mux.Handle("/player", http.NotFoundHandler())
		mux.Handle("/player/", http.NotFoundHandler())
	}
	return mux
}

func (s *httpService) handleCameras(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	w.Header().Set("Content-Type", "text/plain; charset=utf-8")

	for alias, _ := range s.cameras.byAlias {
		if _, err := fmt.Fprintln(w, alias); err != nil {
			return
		}
	}
}

type cameraHandler struct {
	camera *cameraRuntime
}

func (h cameraHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/"+h.camera.alias {
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "HTTP streaming is not supported by this ResponseWriter", http.StatusInternalServerError)
		return
	}

	if err := h.camera.hub.WaitReady(r.Context()); err != nil {
		if r.Context().Err() != nil {
			return
		}
		http.Error(w, "camera stream is not available: "+err.Error(), http.StatusServiceUnavailable)
		return
	}

	header, subscription, err := h.camera.hub.Subscribe()
	if err != nil {
		http.Error(w, "camera stream is not available: "+err.Error(), http.StatusServiceUnavailable)
		return
	}
	defer subscription.Close()

	w.Header().Set("Content-Type", "video/x-matroska")
	w.Header().Set("Content-Disposition", "inline; filename=\""+h.camera.alias+".mkv\"")
	w.Header().Set("Cache-Control", "no-store, no-cache, must-revalidate")
	w.Header().Set("Pragma", "no-cache")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("X-Accel-Buffering", "no")

	if err := writeHTTPChunk(w, header); err != nil {
		return
	}
	flusher.Flush()

	for {
		select {
		case <-r.Context().Done():
			return
		case <-subscription.Done:
			return
		case element := <-subscription.C:
			if err := writeHTTPChunk(w, element); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}

func writeHTTPChunk(w io.Writer, p []byte) error {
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

type indexResponse struct {
	Streams []string `json:"streams"`
	Health  string   `json:"health"`
}

func (s *httpService) handleIndex(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	aliases := make([]string, 0, len(s.cameras.byAlias))
	for alias := range s.cameras.byAlias {
		aliases = append(aliases, "/"+alias)
	}
	sort.Strings(aliases)
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(indexResponse{Streams: aliases, Health: "/healthz"})
}

type cameraHealth struct {
	Alias  string `json:"alias"`
	Status string `json:"status"`
	Error  string `json:"error,omitempty"`
	URL    string `json:"url"`
}

type healthResponse struct {
	Status  string         `json:"status"`
	Cameras []cameraHealth `json:"cameras"`
}

func (s *httpService) handleHealth(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/healthz" {
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	response := healthResponse{Status: "ok"}
	for _, camera := range s.cameras.ordered {
		status, message := camera.status()
		response.Cameras = append(response.Cameras, cameraHealth{
			Alias:  camera.alias,
			Status: status,
			Error:  message,
			URL:    "/" + camera.alias,
		})
		if status == "failed" || status == "stopped" {
			response.Status = "degraded"
		}
	}

	statusCode := http.StatusOK
	if response.Status != "ok" {
		statusCode = http.StatusServiceUnavailable
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(statusCode)
	_ = json.NewEncoder(w).Encode(response)
}

func logForCamera(alias string) *log.Logger {
	return log.New(os.Stderr, "["+alias+"] ", log.LstdFlags|log.Lmicroseconds)
}
