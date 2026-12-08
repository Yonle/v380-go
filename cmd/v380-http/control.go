package main

import (
	"errors"
	"fmt"
	"strings"
	"time"
)

const (
	ptzReleaseTimeout    = 800 * time.Millisecond
	sirenRefreshInterval = 500 * time.Millisecond
)

var errInvalidControlCommand = errors.New("unsupported camera control command")

func (c *cameraRuntime) handleControlCommand(command string) error {
	command = strings.ToLower(strings.TrimSpace(command))

	switch command {
	case "ptz-up", "ptz-down", "ptz-left", "ptz-right",
		"ptz-stop",
		"light-on", "light-off",
		"siren-on", "siren-off",
		"image-color", "image-bw", "image-auto", "image-flip":
	default:
		return fmt.Errorf("%w: %q", errInvalidControlCommand, command)
	}

	c.controlMu.Lock()
	defer c.controlMu.Unlock()

	if c.controlsClosed {
		return errors.New("camera controls are unavailable")
	}

	switch command {
	case "ptz-up", "ptz-down", "ptz-left", "ptz-right":
		// Don't send duplicate movement commands. Repeated HTTP requests
		// simply refresh the inactivity timer.
		if command != c.activePTZ {
			if err := c.client.SendControl(command); err != nil {
				return fmt.Errorf("send %s: %w", command, err)
			}

			c.activePTZ = command
		}

		c.resetPTZTimerLocked()
		return nil

	case "ptz-stop":
		return c.stopPTZLocked(true)
	}

	// Match the CLI behavior: stop ongoing PTZ movement before processing
	// another control command.
	if err := c.stopPTZLocked(false); err != nil {
		c.logControlError("ptz-stop", err)
	}

	// Once OFF is requested, stop periodically refreshing the ON command,
	// even when the actual OFF request fails.
	if command == "siren-off" {
		c.sirenOn = false
	}

	if err := c.client.SendControl(command); err != nil {
		return fmt.Errorf("send %s: %w", command, err)
	}

	if command == "siren-on" {
		c.sirenOn = true
	}

	return nil
}

func (c *cameraRuntime) resetPTZTimerLocked() {
	if c.ptzTimer != nil {
		c.ptzTimer.Stop()
	}

	c.ptzGeneration++
	generation := c.ptzGeneration

	c.ptzTimer = time.AfterFunc(ptzReleaseTimeout, func() {
		c.releasePTZ(generation)
	})
}

func (c *cameraRuntime) releasePTZ(generation uint64) {
	c.controlMu.Lock()
	defer c.controlMu.Unlock()

	// Ignore an expired timer if a newer directional command has already
	// refreshed it.
	if c.controlsClosed ||
		generation != c.ptzGeneration ||
		c.activePTZ == "" {
		return
	}

	c.ptzTimer = nil

	err := c.client.SendControl("ptz-stop")
	c.activePTZ = ""

	if err != nil {
		c.logControlError("ptz-stop", err)
	} else if c.logger != nil {
		c.logger.Printf("[CONTROL] PTZ idle; stopping")
	}
}

func (c *cameraRuntime) stopPTZLocked(force bool) error {
	if c.ptzTimer != nil {
		c.ptzTimer.Stop()
		c.ptzTimer = nil
	}

	// Invalidate any timer callback that might already be waiting for
	// controlMu.
	c.ptzGeneration++

	moving := c.activePTZ != ""
	c.activePTZ = ""

	if moving || force {
		return c.client.SendControl("ptz-stop")
	}

	return nil
}

func (c *cameraRuntime) runSirenRefresh() {
	defer close(c.controlDone)

	ticker := time.NewTicker(sirenRefreshInterval)
	defer ticker.Stop()

	for {
		select {
		case <-c.controlStop:
			return

		case <-ticker.C:
			c.controlMu.Lock()

			if !c.controlsClosed && c.sirenOn {
				if err := c.client.SendControl("siren-on"); err != nil {
					c.logControlError("siren-on", err)
				}
			}

			c.controlMu.Unlock()
		}
	}
}

// shutdownControls stops timers and best-effort releases active controls
// when the camera session exits.
func (c *cameraRuntime) shutdownControls() {
	c.controlMu.Lock()

	if !c.controlsClosed {
		c.controlsClosed = true
		close(c.controlStop)

		if c.ptzTimer != nil {
			c.ptzTimer.Stop()
			c.ptzTimer = nil
		}

		c.ptzGeneration++

		if c.activePTZ != "" {
			if err := c.client.SendControl("ptz-stop"); err != nil {
				c.logControlError("ptz-stop", err)
			}
			c.activePTZ = ""
		}

		if c.sirenOn {
			if err := c.client.SendControl("siren-off"); err != nil {
				c.logControlError("siren-off", err)
			}
			c.sirenOn = false
		}
	}

	c.controlMu.Unlock()

	// Don't leave the siren refresh goroutine behind.
	<-c.controlDone
}

func (c *cameraRuntime) logControlError(command string, err error) {
	if c.logger != nil {
		c.logger.Printf("[CONTROL] %s: %v", command, err)
	}
}
