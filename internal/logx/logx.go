// Package logx provides a tiny structured logger that writes to a file
// (when configured) and stderr. It also keeps an in-memory ring buffer
// of the last events for inspection (e.g. from a web UI).
package logx

import (
	"fmt"
	"io"
	"log"
	"os"
	"strings"
	"sync"
	"time"
)

var (
	mu       sync.Mutex
	out      io.Writer = os.Stderr
	flags              = log.LstdFlags

	// ring keeps the most recent N log lines for inspection.
	ringMu  sync.Mutex
	ring    []string
	ringCap = 200
)

func SetOutput(w io.Writer) {
	mu.Lock()
	defer mu.Unlock()
	out = w
}

// InitFile opens the log file (if non-empty) and routes logs there.
// Returns a closer and any error encountered. The file is appended to.
func InitFile(path string) (io.Closer, error) {
	if path == "" {
		return nil, nil
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return nil, err
	}
	SetOutput(f)
	return f, nil
}

func Printf(format string, args ...any) {
	emit(fmt.Sprintf(format, args...))
}

func Infof(format string, args ...any) {
	emit(fmt.Sprintf("%s INFO  %s", timestamp(), fmt.Sprintf(format, args...)))
}

func Errorf(format string, args ...any) {
	emit(fmt.Sprintf("%s ERROR %s", timestamp(), fmt.Sprintf(format, args...)))
}

func Warnf(format string, args ...any) {
	emit(fmt.Sprintf("%s WARN  %s", timestamp(), fmt.Sprintf(format, args...)))
}

// Tail returns the most recent n log lines (newest at the end).
func Tail(n int) []string {
	ringMu.Lock()
	defer ringMu.Unlock()
	if n <= 0 || n > len(ring) {
		n = len(ring)
	}
	out := make([]string, n)
	copy(out, ring[len(ring)-n:])
	return out
}

// ---- internals ----

func timestamp() string {
	return time.Now().Format("2006-01-02T15:04:05.000Z07:00")
}

func emit(line string) {
	mu.Lock()
	fmt.Fprintln(out, line)
	mu.Unlock()

	ringMu.Lock()
	ring = append(ring, line)
	if len(ring) > ringCap {
		// drop oldest
		ring = ring[len(ring)-ringCap:]
	}
	ringMu.Unlock()
}

// Event is a structured log line (used by web UI for parsing).
type Event struct {
	Time    string `json:"time"`
	Level   string `json:"level"`
	Message string `json:"message"`
}

// ParseRecent returns the most recent n log lines parsed into structured
// events. Best-effort — if a line doesn't match the standard format it
// is returned as a plain message.
func ParseRecent(n int) []Event {
	lines := Tail(n)
	out := make([]Event, 0, len(lines))
	for _, line := range lines {
		// Standard line: "2026-06-19T11:48:16.121+08:00 INFO  message"
		//              or "2026-06-19T11:48:16.121+08:00 WARN  message"
		//              or "2026-06-19T11:48:16.121+08:00 ERROR message"
		parts := strings.SplitN(line, " ", 3)
		if len(parts) >= 3 {
			level := strings.TrimRight(parts[1], " ")
			out = append(out, Event{Time: parts[0], Level: level, Message: parts[2]})
		} else {
			out = append(out, Event{Message: line})
		}
	}
	return out
}

// suppress unused import
var _ = io.Discard