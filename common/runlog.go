package common

import (
	"fmt"
	"os"
	"strings"
	"sync"
	"time"
)

const maxRunLogLines = 2000

// RunLogEntry represents a single in-memory runtime log entry for live tailing in the console.
type RunLogEntry struct {
	ID        uint64 `json:"id"`
	Timestamp string `json:"timestamp"`
	Level     string `json:"level"`
	Source    string `json:"source"`
	Message   string `json:"message"`
	Line      string `json:"line"`
}

// RunLogStore keeps the most recent 2000 runtime log lines in a ring buffer while teeing to stdout.
type RunLogStore struct {
	mu     sync.Mutex
	nextID uint64
	lines  []RunLogEntry
}

var RuntimeLogs = &RunLogStore{
	lines: make([]RunLogEntry, 0, maxRunLogLines),
}

// Write implements io.Writer so standard logger or Gin output is captured transparently.
func (s *RunLogStore) Write(p []byte) (int, error) {
	text := strings.TrimRight(string(p), "\r\n")
	if text != "" {
		for _, line := range strings.Split(text, "\n") {
			line = strings.TrimSpace(line)
			if line != "" {
				s.Append("INFO", "http", line)
			}
		}
	}
	return len(p), nil
}

// Append stores one entry in the ring buffer and prints it to stdout.
func (s *RunLogStore) Append(level, source, message string) {
	now := NowBeijing()
	ts := now.Format("2006-01-02 15:04:05.000")
	lvl := strings.ToUpper(strings.TrimSpace(level))
	if lvl == "" {
		lvl = "INFO"
	}
	src := strings.TrimSpace(source)
	if src == "" {
		src = "app"
	}
	formatted := fmt.Sprintf("%s %-5s [%s] %s", ts, lvl, src, message)

	s.mu.Lock()
	s.nextID++
	entry := RunLogEntry{
		ID:        s.nextID,
		Timestamp: ts,
		Level:     lvl,
		Source:    src,
		Message:   message,
		Line:      formatted,
	}
	if len(s.lines) >= maxRunLogLines {
		copy(s.lines, s.lines[1:])
		s.lines[maxRunLogLines-1] = entry
	} else {
		s.lines = append(s.lines, entry)
	}
	s.mu.Unlock()

	_, _ = fmt.Fprintln(os.Stdout, formatted)
}

// Since returns all buffered entries with ID > sinceID alongside the newest cursor ID.
func (s *RunLogStore) Since(sinceID uint64) ([]RunLogEntry, uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()

	latest := s.nextID
	if len(s.lines) == 0 {
		return []RunLogEntry{}, latest
	}
	out := make([]RunLogEntry, 0, len(s.lines))
	for _, entry := range s.lines {
		if entry.ID > sinceID {
			out = append(out, entry)
		}
	}
	return out, latest
}

// SysInfo writes an INFO runtime log entry.
func SysInfo(source, format string, args ...any) {
	RuntimeLogs.Append("INFO", source, fmt.Sprintf(format, args...))
}

// SysWarn writes a WARN runtime log entry.
func SysWarn(source, format string, args ...any) {
	RuntimeLogs.Append("WARN", source, fmt.Sprintf(format, args...))
}

// SysError writes an ERROR runtime log entry.
func SysError(source, format string, args ...any) {
	RuntimeLogs.Append("ERROR", source, fmt.Sprintf(format, args...))
}

// SysDebug writes a DEBUG runtime log entry (gated when PADDOCK_DEBUG is disabled if desired, kept lightweight).
func SysDebug(source, format string, args ...any) {
	if os.Getenv("PADDOCK_LOG_DEBUG") == "1" || os.Getenv("GIN_MODE") != "release" {
		RuntimeLogs.Append("DEBUG", source, fmt.Sprintf(format, args...))
	}
}

// FormatDurationMs returns human-readable millisecond latency string.
func FormatDurationMs(d time.Duration) string {
	return fmt.Sprintf("%.2fms", float64(d.Microseconds())/1000.0)
}
