package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"strings"
	"time"

	"github.com/yonle/v380-go/internal/v380"
	"golang.org/x/term"
)

var errControlQuit = errors.New("keyboard requested shutdown")

const ptzReleaseTimeout = 800 * time.Millisecond

type keyboardEvent struct {
	key string
	err error
}

func runWithKeyboardControl(
	parent context.Context,
	client *v380.Client,
	logger *log.Logger,
) error {
	fd := int(os.Stdin.Fd())

	if !term.IsTerminal(fd) {
		return fmt.Errorf("-control requires an interactive terminal on stdin")
	}

	state, err := term.MakeRaw(fd)
	if err != nil {
		return fmt.Errorf("enable terminal raw mode: %w", err)
	}

	defer func() {
		if err := term.Restore(fd, state); err != nil {
			logger.Printf("[CONTROL] restore terminal: %v", err)
		}
		resetTerminal()
	}()

	ctx, cancel := context.WithCancel(parent)
	defer cancel()

	runDone := make(chan error, 1)

	go func() {
		runDone <- client.Run(ctx, os.Stdout)
	}()

	controlDone := make(chan error, 1)

	go func() {
		controlDone <- runKeyboardControls(ctx, client, logger)
	}()

	select {
	case runErr := <-runDone:
		cancel()
		<-controlDone
		return runErr

	case controlErr := <-controlDone:
		cancel()
		runErr := <-runDone

		if controlErr != nil &&
			!errors.Is(controlErr, errControlQuit) &&
			!errors.Is(controlErr, context.Canceled) {
			return controlErr
		}

		return runErr

	case <-parent.Done():
		cancel()
		runErr := <-runDone
		<-controlDone
		return runErr
	}
}

func readKeyboardKey(r io.Reader) (string, error) {
	var first [1]byte

	if _, err := io.ReadFull(r, first[:]); err != nil {
		return "", err
	}

	switch first[0] {
	case 0x1b:
		// ANSI escape sequence.
		var seq [2]byte

		if _, err := io.ReadFull(r, seq[:]); err != nil {
			return "", err
		}

		if seq[0] != '[' && seq[0] != 'O' {
			return "", nil
		}

		switch seq[1] {
		case 'A':
			return "up", nil
		case 'B':
			return "down", nil
		case 'C':
			return "right", nil
		case 'D':
			return "left", nil
		}

		return "", nil

	case '\r', '\n':
		return "", nil

	case 0x20:
		return " ", nil

	default:
		return string(first[0]), nil
	}
}

func runKeyboardControls(
	ctx context.Context,
	client *v380.Client,
	logger *log.Logger,
) error {
	printControlHelp()

	keys := make(chan keyboardEvent)

	// Read keyboard input independently so the control loop can also
	// handle timers and context cancellation.
	go func() {
		defer close(keys)

		for {
			key, err := readKeyboardKey(os.Stdin)

			select {
			case keys <- keyboardEvent{key: key, err: err}:
			case <-ctx.Done():
				return
			}

			if err != nil {
				return
			}
		}
	}()

	var (
		stopTimer *time.Timer
		stopC     <-chan time.Time

		moving    bool
		activePTZ string
		lightOn   bool
		sirenOn   bool
	)

	sirenTicker := time.NewTicker(500 * time.Millisecond)
	defer sirenTicker.Stop()

	send := func(command string) bool {
		if err := client.SendControl(command); err != nil {
			logger.Printf("[CONTROL] %s: %v", command, err)
			return false
		}

		return true
	}

	stopPTZ := func(force bool) {
		if stopTimer != nil {
			if !stopTimer.Stop() {
				select {
				case <-stopTimer.C:
				default:
				}
			}

			stopTimer = nil
		}

		stopC = nil

		if moving || force {
			send("ptz-stop")
		}

		moving = false
		activePTZ = ""
	}

	resetPTZTimer := func() {
		if stopTimer == nil {
			stopTimer = time.NewTimer(ptzReleaseTimeout)
		} else {
			if !stopTimer.Stop() {
				select {
				case <-stopTimer.C:
				default:
				}
			}

			stopTimer.Reset(ptzReleaseTimeout)
		}

		stopC = stopTimer.C
	}

	defer func() {
		stopPTZ(false)

		if sirenOn {
			send("siren-off")
		}
	}()

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()

		case <-stopC:
			stopTimer = nil
			stopC = nil

			if moving {
				logger.Printf("[CONTROL] PTZ idle; stopping")
				stopPTZ(true)
			}

		case <-sirenTicker.C:
			// Some camera firmware expects the ON command to be
			// periodically repeated while the siren is active.
			if sirenOn {
				send("siren-on")
			}

		case event, ok := <-keys:
			if !ok {
				return io.EOF
			}

			if event.err != nil {
				return fmt.Errorf("read keyboard input: %w", event.err)
			}

			key := strings.ToLower(event.key)

			switch key {
			case "":
				continue

			case "q", "\x03":
				return errControlQuit
			}

			// PTZ directional controls.
			var direction string

			switch key {
			case "up":
				direction = "ptz-up"
			case "down":
				direction = "ptz-down"
			case "left":
				direction = "ptz-left"
			case "right":
				direction = "ptz-right"
			}

			if direction != "" {
				// Avoid sending the same movement command for every
				// keyboard auto-repeat event. We only need to refresh
				// the inactivity timer.
				if direction != activePTZ {
					if !send(direction) {
						continue
					}

					activePTZ = direction
					moving = true
				}

				resetPTZTimer()
				continue
			}

			// Stop movement before processing another control.
			stopPTZ(false)

			switch key {
			case " ":
				stopPTZ(true)

			case "l":
				command := "light-on"

				if lightOn {
					command = "light-off"
				}

				if send(command) {
					lightOn = !lightOn
					logger.Printf("[CONTROL] light %s",
						map[bool]string{true: "ON", false: "OFF"}[lightOn])
				}

			case "s":
				if sirenOn {
					if send("siren-off") {
						sirenOn = false
						logger.Printf("[CONTROL] siren OFF")
					}
				} else {
					if send("siren-on") {
						sirenOn = true
						logger.Printf("[CONTROL] siren ON")
					}
				}

			case "c":
				send("image-color")

			case "b":
				send("image-bw")

			case "a":
				send("image-auto")

			case "f":
				send("image-flip")

			case "h", "?":
				printControlHelp()
			}
		}
	}
}

func printControlHelp() {
	fmt.Fprintln(crlfWriter{w: os.Stderr}, `
V380 KEYBOARD CONTROL

  Arrow keys   PTZ movement
  Space        Stop PTZ

  L            Toggle light
  S            Toggle siren

  C            Image color
  B            Black & white
  A            Image auto
  F            Flip image

  H / ?        Show help
  Q / Ctrl+C   Quit

PTZ movement stops automatically after keyboard input becomes idle.
`)
}
