// SPDX-License-Identifier: GPL-3.0-or-later

package supervisor

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/puqcloud/puq-nas/internal/svc"
)

const (
	defaultLogCapacity = 1000
	defaultMaxFileSize = 5 * 1024 * 1024
	defaultMaxBackups  = 3
)

// LogEntry represents one captured service log line stored by the supervisor.
type LogEntry struct {
	Seq       int64  `json:"seq"`
	Timestamp string `json:"timestamp"`
	Level     string `json:"level"`
	Stream    string `json:"stream"`
	Message   string `json:"message"`
}

// LogBuffer retains a bounded in-memory ring of redacted log entries with optional file rotation.
type LogBuffer struct {
	mu          sync.Mutex
	serviceID   string
	capacity    int
	entries     []LogEntry
	nextSeq     int64
	subscribers map[chan LogEntry]struct{}

	logPath     string
	file        *os.File
	fileSize    int64
	maxFileSize int64
	maxBackups  int
}

// NewLogBuffer creates a ring log buffer and optional rotating log file under logDir/<serviceID>.log.
func NewLogBuffer(serviceID, logDir string, capacity int) *LogBuffer {
	if capacity <= 0 {
		capacity = defaultLogCapacity
	}
	lb := &LogBuffer{
		serviceID:   serviceID,
		capacity:    capacity,
		entries:     make([]LogEntry, 0, capacity),
		subscribers: make(map[chan LogEntry]struct{}),
		maxFileSize: defaultMaxFileSize,
		maxBackups:  defaultMaxBackups,
	}
	if strings.TrimSpace(logDir) != "" {
		if err := os.MkdirAll(logDir, 0o750); err == nil {
			lb.logPath = filepath.Join(logDir, serviceID+".log")
			_ = lb.openFileLocked()
		}
	}
	return lb
}

func (b *LogBuffer) openFileLocked() error {
	if b.logPath == "" {
		return nil
	}
	f, err := os.OpenFile(b.logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o640)
	if err != nil {
		return err
	}
	info, err := f.Stat()
	if err == nil {
		b.fileSize = info.Size()
	}
	b.file = f
	return nil
}

func (b *LogBuffer) rotateLocked() {
	if b.logPath == "" {
		return
	}
	if b.file != nil {
		_ = b.file.Close()
		b.file = nil
	}
	for i := b.maxBackups; i >= 1; i-- {
		src := b.logPath
		if i > 1 {
			src = fmt.Sprintf("%s.%d", b.logPath, i-1)
		}
		dst := fmt.Sprintf("%s.%d", b.logPath, i)
		_ = os.Rename(src, dst)
	}
	b.fileSize = 0
	_ = b.openFileLocked()
}

// Append records one sanitized log line, rotates the backing file if needed, and notifies subscribers.
func (b *LogBuffer) Append(stream, rawLine string) LogEntry {
	clean := svc.Redact(strings.TrimRight(rawLine, "\r\n"))
	level := detectLogLevel(clean, stream)

	b.mu.Lock()
	b.nextSeq++
	entry := LogEntry{
		Seq:       b.nextSeq,
		Timestamp: time.Now().UTC().Format(time.RFC3339),
		Level:     level,
		Stream:    stream,
		Message:   clean,
	}
	if len(b.entries) >= b.capacity {
		copy(b.entries, b.entries[1:])
		b.entries[len(b.entries)-1] = entry
	} else {
		b.entries = append(b.entries, entry)
	}

	if b.file != nil {
		line := fmt.Sprintf("%s [%s] (%s) %s\n", entry.Timestamp, entry.Level, entry.Stream, entry.Message)
		if b.fileSize+int64(len(line)) > b.maxFileSize {
			b.rotateLocked()
		}
		if b.file != nil {
			if n, err := b.file.WriteString(line); err == nil {
				b.fileSize += int64(n)
			}
		}
	}

	subs := make([]chan LogEntry, 0, len(b.subscribers))
	for ch := range b.subscribers {
		subs = append(subs, ch)
	}
	b.mu.Unlock()

	for _, ch := range subs {
		select {
		case ch <- entry:
		default:
		}
	}
	return entry
}

// List returns the most recent log entries, optionally filtered by severity level.
func (b *LogBuffer) List(limit int, level string) []LogEntry {
	if limit <= 0 {
		limit = 200
	}
	wantLevel := strings.ToUpper(strings.TrimSpace(level))
	if wantLevel == "ALL" {
		wantLevel = ""
	}

	b.mu.Lock()
	defer b.mu.Unlock()

	out := make([]LogEntry, 0, len(b.entries))
	for _, ent := range b.entries {
		if wantLevel != "" && ent.Level != wantLevel {
			continue
		}
		out = append(out, ent)
	}
	if len(out) > limit {
		out = out[len(out)-limit:]
	}
	return out
}

// Subscribe registers a live log entry subscriber channel and returns an unsubscribe callback.
func (b *LogBuffer) Subscribe() (<-chan LogEntry, func()) {
	ch := make(chan LogEntry, 64)
	b.mu.Lock()
	b.subscribers[ch] = struct{}{}
	b.mu.Unlock()

	return ch, func() {
		b.mu.Lock()
		if _, ok := b.subscribers[ch]; ok {
			delete(b.subscribers, ch)
			close(ch)
		}
		b.mu.Unlock()
	}
}

// Close closes any backing log file and active subscriber channels.
func (b *LogBuffer) Close() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.file != nil {
		_ = b.file.Close()
		b.file = nil
	}
	for ch := range b.subscribers {
		delete(b.subscribers, ch)
		close(ch)
	}
}

func detectLogLevel(line, stream string) string {
	trimmed := strings.TrimSpace(line)
	if strings.HasPrefix(trimmed, "{") {
		var parsed struct {
			Level string `json:"level"`
		}
		if err := json.Unmarshal([]byte(trimmed), &parsed); err == nil && parsed.Level != "" {
			lvl := strings.ToUpper(strings.TrimSpace(parsed.Level))
			switch lvl {
			case "WARNING":
				return "WARN"
			case "ERROR", "WARN", "INFO", "DEBUG":
				return lvl
			default:
				return lvl
			}
		}
	}
	upper := strings.ToUpper(trimmed)
	switch {
	case strings.Contains(upper, "ERROR") || strings.Contains(upper, "FATAL") || strings.Contains(upper, "PANIC"):
		return "ERROR"
	case strings.Contains(upper, "WARN"):
		return "WARN"
	case strings.Contains(upper, "DEBUG"):
		return "DEBUG"
	case stream == "stderr" && strings.Contains(upper, "FAILED"):
		return "ERROR"
	default:
		return "INFO"
	}
}
