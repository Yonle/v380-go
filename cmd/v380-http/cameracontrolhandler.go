package main

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
)

type cameraControlRequest struct {
	Command string `json:"command"`
}

type cameraControlResponse struct {
	Alias   string `json:"alias"`
	Command string `json:"command"`
	Status  string `json:"status"`
}

type cameraControlHandler struct {
	camera *cameraRuntime
}

func (h cameraControlHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/"+h.camera.alias+"/control" {
		http.NotFound(w, r)
		return
	}

	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	// Reject requests after the camera session has stopped.
	select {
	case <-h.camera.done:
		http.Error(w, "camera is not available", http.StatusServiceUnavailable)
		return
	default:
	}

	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)

	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()

	var request cameraControlRequest
	if err := decoder.Decode(&request); err != nil {
		http.Error(w, "invalid JSON request: "+err.Error(), http.StatusBadRequest)
		return
	}

	// Reject multiple JSON values in the same request.
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		http.Error(w, "request must contain exactly one JSON object", http.StatusBadRequest)
		return
	}

	command := strings.ToLower(strings.TrimSpace(request.Command))
	if command == "" {
		http.Error(w, "command is required", http.StatusBadRequest)
		return
	}

	if err := h.camera.handleControlCommand(command); err != nil {
		if errors.Is(err, errInvalidControlCommand) {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}

		http.Error(w, "camera control failed: "+err.Error(), http.StatusServiceUnavailable)
		return
	}

	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(cameraControlResponse{
		Alias:   h.camera.alias,
		Command: command,
		Status:  "ok",
	})
}
