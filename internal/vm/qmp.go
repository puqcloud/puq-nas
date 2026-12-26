// SPDX-License-Identifier: GPL-3.0-or-later

package vm

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"sync"
	"time"
)

// QMPEvent represents an asynchronous event emitted by QEMU over QMP.
type QMPEvent struct {
	Event string          `json:"event"`
	Data  json.RawMessage `json:"data,omitempty"`
}

// QMPClient manages a thread-safe QMP JSON-RPC session over a Unix domain socket.
type QMPClient struct {
	conn      net.Conn
	mu        sync.Mutex
	respCh    chan qmpResponse
	events    chan QMPEvent
	closed    chan struct{}
	closeOnce sync.Once
}

type qmpResponse struct {
	Return json.RawMessage `json:"return"`
	Error  *struct {
		Class string `json:"class"`
		Desc  string `json:"desc"`
	} `json:"error,omitempty"`
}

// DialQMP connects to a QEMU QMP Unix socket and negotiates qmp_capabilities.
func DialQMP(ctx context.Context, sockPath string) (*QMPClient, error) {
	var d net.Dialer
	conn, err := d.DialContext(ctx, "unix", sockPath)
	if err != nil {
		return nil, err
	}
	c := &QMPClient{
		conn:   conn,
		respCh: make(chan qmpResponse, 1),
		events: make(chan QMPEvent, 16),
		closed: make(chan struct{}),
	}
	sc := bufio.NewScanner(conn)
	sc.Buffer(make([]byte, 64*1024), 4*1024*1024)

	// Read initial QMP greeting.
	if !sc.Scan() {
		_ = conn.Close()
		if err := sc.Err(); err != nil {
			return nil, err
		}
		return nil, errors.New("qmp greeting EOF")
	}
	var greet map[string]any
	if err := json.Unmarshal(sc.Bytes(), &greet); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("invalid qmp greeting: %w", err)
	}
	if _, ok := greet["QMP"]; !ok {
		_ = conn.Close()
		return nil, errors.New("missing QMP greeting object")
	}

	go c.readLoop(sc)

	if _, err := c.Execute(ctx, "qmp_capabilities", nil); err != nil {
		_ = c.Close()
		return nil, fmt.Errorf("qmp_capabilities: %w", err)
	}
	return c, nil
}

func (c *QMPClient) readLoop(sc *bufio.Scanner) {
	defer c.Close()
	for sc.Scan() {
		line := sc.Bytes()
		if len(line) == 0 {
			continue
		}
		var raw map[string]json.RawMessage
		if json.Unmarshal(line, &raw) != nil {
			continue
		}
		if _, isEvt := raw["event"]; isEvt {
			var evt QMPEvent
			if json.Unmarshal(line, &evt) == nil {
				select {
				case c.events <- evt:
				default:
				}
			}
			continue
		}
		var resp qmpResponse
		if json.Unmarshal(line, &resp) == nil {
			select {
			case c.respCh <- resp:
			case <-c.closed:
				return
			}
		}
	}
}

// Events returns a read-only channel of asynchronous QMP events.
func (c *QMPClient) Events() <-chan QMPEvent {
	return c.events
}

// Closed is closed when the underlying QMP socket disconnects.
func (c *QMPClient) Closed() <-chan struct{} {
	return c.closed
}

// Close closes the QMP connection.
func (c *QMPClient) Close() error {
	c.closeOnce.Do(func() {
		close(c.closed)
		_ = c.conn.Close()
	})
	return nil
}

// Execute sends a serialized QMP command and waits for its return/error response.
func (c *QMPClient) Execute(ctx context.Context, cmd string, args any) (json.RawMessage, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	select {
	case <-c.closed:
		return nil, errors.New("qmp connection closed")
	default:
	}

	payload := map[string]any{"execute": cmd}
	if args != nil {
		payload["arguments"] = args
	}
	b, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	b = append(b, '\n')
	if dl, ok := ctx.Deadline(); ok {
		_ = c.conn.SetWriteDeadline(dl)
	} else {
		_ = c.conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
	}
	if _, err := c.conn.Write(b); err != nil {
		return nil, err
	}
	_ = c.conn.SetWriteDeadline(time.Time{})

	select {
	case resp := <-c.respCh:
		if resp.Error != nil {
			return nil, fmt.Errorf("qmp %s: %s: %s", cmd, resp.Error.Class, resp.Error.Desc)
		}
		return resp.Return, nil
	case <-c.closed:
		return nil, errors.New("qmp connection closed")
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// QueryStatus returns the QEMU VM runstate (e.g. "running", "paused", "shutdown").
func (c *QMPClient) QueryStatus(ctx context.Context) (string, error) {
	raw, err := c.Execute(ctx, "query-status", nil)
	if err != nil {
		return "", err
	}
	var res struct {
		Running bool   `json:"running"`
		Status  string `json:"status"`
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		return "", err
	}
	return res.Status, nil
}

// QMPBlockStat captures read/write bytes from query-blockstats.
type QMPBlockStat struct {
	Device string `json:"device"`
	QDev   string `json:"qdev"`
	Stats  struct {
		RdBytes      uint64 `json:"rd_bytes"`
		WrBytes      uint64 `json:"wr_bytes"`
		RdOperations uint64 `json:"rd_operations"`
		WrOperations uint64 `json:"wr_operations"`
	} `json:"stats"`
}

// QueryBlockStats returns per-device block I/O byte counters.
func (c *QMPClient) QueryBlockStats(ctx context.Context) ([]QMPBlockStat, error) {
	raw, err := c.Execute(ctx, "query-blockstats", nil)
	if err != nil {
		return nil, err
	}
	var out []QMPBlockStat
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// Screendump writes a PPM screenshot of the guest display to outPath.
func (c *QMPClient) Screendump(ctx context.Context, outPath string) error {
	_, err := c.Execute(ctx, "screendump", map[string]any{"filename": outPath})
	return err
}
