// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/puqcloud/puq-nas/internal/version"
)

const defaultCLISocket = "/run/puqnas/puqctl.sock"

type apiClient struct {
	baseURL string
	token   string
	http    *http.Client
	sseHTTP *http.Client
	isUnix  bool
}

func newClient(opts globalOptions) *apiClient {
	token := strings.TrimSpace(opts.Token)
	if token == "" {
		token = readSavedToken()
	}

	if opts.Host != "" {
		base := strings.TrimRight(opts.Host, "/")
		if !strings.HasPrefix(base, "http://") && !strings.HasPrefix(base, "https://") {
			base = "https://" + base
		}
		tr := &http.Transport{
			TLSClientConfig: &tls.Config{
				InsecureSkipVerify: opts.Insecure, //nolint:gosec
			},
			IdleConnTimeout: 60 * time.Second,
		}
		return &apiClient{
			baseURL: base,
			token:   token,
			http:    &http.Client{Transport: tr, Timeout: 60 * time.Second},
			sseHTTP: &http.Client{Transport: tr},
		}
	}

	sock := opts.Sock
	if sock == "" {
		sock = defaultCLISocket
	}
	dialer := &net.Dialer{Timeout: 5 * time.Second}
	tr := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return dialer.DialContext(ctx, "unix", sock)
		},
		DisableCompression: true,
		IdleConnTimeout:    60 * time.Second,
	}
	return &apiClient{
		baseURL: "http://unix",
		token:   token,
		http:    &http.Client{Transport: tr, Timeout: 60 * time.Second},
		sseHTTP: &http.Client{Transport: tr},
		isUnix:  true,
	}
}

func tokenConfigPath() string {
	dir, err := os.UserConfigDir()
	if err != nil || dir == "" {
		home, _ := os.UserHomeDir()
		dir = filepath.Join(home, ".config")
	}
	return filepath.Join(dir, "puqctl", "token")
}

func readSavedToken() string {
	raw, err := os.ReadFile(tokenConfigPath())
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(raw))
}

func saveToken(tok string) error {
	p := tokenConfigPath()
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	return os.WriteFile(p, []byte(strings.TrimSpace(tok)+"\n"), 0o600)
}

func (c *apiClient) doRaw(ctx context.Context, method, path string, body io.Reader, contentType string) (int, []byte, error) {
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, body)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("User-Agent", "puqctl/"+version.Current().OSVersion)
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	res, err := c.http.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer func() { _ = res.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(res.Body, 16<<20))
	if err != nil {
		return res.StatusCode, nil, err
	}
	return res.StatusCode, raw, nil
}

func (c *apiClient) doJSON(ctx context.Context, method, path string, payload any, out any) error {
	var body io.Reader
	ct := ""
	if payload != nil {
		switch v := payload.(type) {
		case []byte:
			body = bytes.NewReader(v)
		case string:
			body = strings.NewReader(v)
		default:
			raw, err := json.Marshal(v)
			if err != nil {
				return err
			}
			body = bytes.NewReader(raw)
		}
		ct = "application/json"
	}
	status, raw, err := c.doRaw(ctx, method, path, body, ct)
	if err != nil {
		return err
	}
	if status >= 400 {
		return parseAPIError(status, raw)
	}
	if out != nil && len(bytes.TrimSpace(raw)) > 0 {
		if err := json.Unmarshal(raw, out); err != nil {
			return fmt.Errorf("decode %s response: %w", path, err)
		}
	}
	return nil
}

func (c *apiClient) uploadFile(ctx context.Context, path, fieldName, filePath string, extraFields map[string]string, out any) error {
	f, err := os.Open(filePath)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()

	pr, pw := io.Pipe()
	mw := multipart.NewWriter(pw)
	go func() {
		defer func() { _ = pw.Close() }()
		for k, v := range extraFields {
			_ = mw.WriteField(k, v)
		}
		fw, err := mw.CreateFormFile(fieldName, filepath.Base(filePath))
		if err != nil {
			_ = pw.CloseWithError(err)
			return
		}
		if _, err := io.Copy(fw, f); err != nil {
			_ = pw.CloseWithError(err)
			return
		}
		_ = mw.Close()
	}()

	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+path, pr)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "puqctl/"+version.Current().OSVersion)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	// Uploads of .puqos images can take several minutes.
	upClient := &http.Client{Transport: c.http.Transport, Timeout: 20 * time.Minute}
	res, err := upClient.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = res.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(res.Body, 4<<20))
	if err != nil {
		return err
	}
	if res.StatusCode >= 400 {
		return parseAPIError(res.StatusCode, raw)
	}
	if out != nil && len(bytes.TrimSpace(raw)) > 0 {
		return json.Unmarshal(raw, out)
	}
	return nil
}

type sseEvent struct {
	Type      string          `json:"type"`
	Timestamp string          `json:"timestamp"`
	Payload   json.RawMessage `json:"payload"`
}

func (c *apiClient) streamSSE(ctx context.Context, path string, handler func(sseEvent) error) error {
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+path, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "text/event-stream")
	req.Header.Set("User-Agent", "puqctl/"+version.Current().OSVersion)
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	res, err := c.sseHTTP.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode >= 400 {
		raw, _ := io.ReadAll(io.LimitReader(res.Body, 32*1024))
		return parseAPIError(res.StatusCode, raw)
	}

	scanner := bufio.NewScanner(res.Body)
	scanner.Buffer(make([]byte, 64*1024), 2*1024*1024)
	var eventName string
	var dataLines []string
	for scanner.Scan() {
		line := scanner.Text()
		if line == "" {
			if len(dataLines) > 0 {
				rawData := strings.Join(dataLines, "\n")
				var evt sseEvent
				if json.Unmarshal([]byte(rawData), &evt) != nil {
					evt = sseEvent{Type: eventName, Payload: json.RawMessage(rawData)}
				}
				if evt.Type == "" {
					evt.Type = eventName
				}
				if err := handler(evt); err != nil {
					if errors.Is(err, io.EOF) {
						return nil
					}
					return err
				}
			}
			eventName = ""
			dataLines = nil
			continue
		}
		if strings.HasPrefix(line, ":") {
			continue
		}
		if strings.HasPrefix(line, "event:") {
			eventName = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
		} else if strings.HasPrefix(line, "data:") {
			dataLines = append(dataLines, strings.TrimSpace(strings.TrimPrefix(line, "data:")))
		}
	}
	return scanner.Err()
}

func parseAPIError(status int, raw []byte) error {
	var obj struct {
		Error   string `json:"error"`
		Message string `json:"message"`
	}
	if json.Unmarshal(raw, &obj) == nil {
		if strings.TrimSpace(obj.Error) != "" {
			return fmt.Errorf("HTTP %d: %s", status, strings.TrimSpace(obj.Error))
		}
		if strings.TrimSpace(obj.Message) != "" {
			return fmt.Errorf("HTTP %d: %s", status, strings.TrimSpace(obj.Message))
		}
	}
	msg := strings.TrimSpace(string(raw))
	if msg == "" {
		msg = http.StatusText(status)
	}
	return fmt.Errorf("HTTP %d: %s", status, msg)
}
