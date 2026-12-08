package main

import (
	"io"
	"os"
)

type crlfWriter struct {
	w io.Writer
}

func (w crlfWriter) Write(p []byte) (int, error) {
	out := make([]byte, 0, len(p)*2)

	for i, b := range p {
		if b == '\n' && (i == 0 || p[i-1] != '\r') {
			out = append(out, '\r')
		}
		out = append(out, b)
	}

	n, err := w.w.Write(out)
	if err != nil {
		return 0, err
	}
	if n != len(out) {
		return 0, io.ErrShortWrite
	}

	return len(p), nil
}

func resetTerminal() {
	_, _ = io.WriteString(os.Stderr,
		"\x1b[0m"+ // Reset colors and text attributes.
			"\x1b[?25h"+ // Ensure cursor is visible.
			"\r\n",
	)
}
