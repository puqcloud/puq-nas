// SPDX-License-Identifier: GPL-3.0-or-later

package events

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"time"
)

// Event represents a real-time server-sent notification delivered to connected Web UI clients.
type Event struct {
	Type      string `json:"type"`
	Timestamp string `json:"timestamp"`
	Payload   any    `json:"payload,omitempty"`
}

// Hub broadcasts real-time events across all active Web UI browser sessions via SSE.
type Hub struct {
	mu          sync.RWMutex
	subscribers map[chan Event]struct{}
	onPublish   func(Event)
}

// NewHub constructs an initialized real-time Event Hub.
func NewHub() *Hub {
	return &Hub{
		subscribers: make(map[chan Event]struct{}),
	}
}

// SetOnPublish registers a callback invoked whenever an event is published.
func (h *Hub) SetOnPublish(fn func(Event)) {
	h.mu.Lock()
	h.onPublish = fn
	h.mu.Unlock()
}

// Subscribe registers a listener channel and returns a cleanup callback.
func (h *Hub) Subscribe() (<-chan Event, func()) {
	ch := make(chan Event, 32)
	h.mu.Lock()
	h.subscribers[ch] = struct{}{}
	h.mu.Unlock()

	return ch, func() {
		h.mu.Lock()
		if _, ok := h.subscribers[ch]; ok {
			delete(h.subscribers, ch)
			close(ch)
		}
		h.mu.Unlock()
	}
}

// Publish emits eventType to all active SSE subscribers without blocking slow clients.
func (h *Hub) Publish(eventType string, payload any) {
	evt := Event{
		Type:      eventType,
		Timestamp: time.Now().UTC().Format(time.RFC3339),
		Payload:   payload,
	}

	h.mu.RLock()
	hook := h.onPublish
	for ch := range h.subscribers {
		select {
		case ch <- evt:
		default:
			// Drop overflow event rather than stalling server state mutations.
		}
	}
	h.mu.RUnlock()
	if hook != nil {
		hook(evt)
	}
}

// ServeSSE streams real-time Event frames to an authenticated browser EventSource client.
func (h *Hub) ServeSSE(w http.ResponseWriter, r *http.Request) {
	h.ServeSSEWithFilter(w, r, nil)
}

// ServeSSEWithFilter streams real-time Event frames filtered and optionally redacted per caller.
func (h *Hub) ServeSSEWithFilter(w http.ResponseWriter, r *http.Request, filter func(Event) (Event, bool)) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}

	// Clear http.Server.WriteTimeout so long-lived SSE connections stay open.
	rc := http.NewResponseController(w)
	_ = rc.SetWriteDeadline(time.Time{})

	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache, no-transform")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	_, _ = fmt.Fprintf(w, "event: connected\ndata: {\"status\":\"ok\",\"timestamp\":%q}\n\n", time.Now().UTC().Format(time.RFC3339))
	flusher.Flush()

	ch, unsubscribe := h.Subscribe()
	defer unsubscribe()

	keepalive := time.NewTicker(15 * time.Second)
	defer keepalive.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case evt, open := <-ch:
			if !open {
				return
			}
			if filter != nil {
				filtered, keep := filter(evt)
				if !keep {
					continue
				}
				evt = filtered
			}
			raw, err := json.Marshal(evt)
			if err != nil {
				continue
			}
			_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", evt.Type, raw)
			flusher.Flush()
		case <-keepalive.C:
			_, _ = fmt.Fprint(w, ": ping\n\n")
			flusher.Flush()
		}
	}
}
