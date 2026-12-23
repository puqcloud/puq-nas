// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
)

func cmdAPI(c *apiClient, p *printer, args []string) error {
	if len(args) < 1 {
		return errors.New("usage: puqctl api <get|post|put|patch|delete|watch> <path> [flags]")
	}
	verb := strings.ToLower(args[0])
	rest := args[1:]

	if verb == "watch" {
		path := "/api/v1/events"
		topic := ""
		for i := 0; i < len(rest); i++ {
			switch rest[i] {
			case "--topic":
				if i+1 < len(rest) {
					i++
					topic = rest[i]
				}
			default:
				if !strings.HasPrefix(rest[i], "-") {
					path = normalizeAPIPath(rest[i])
				}
			}
		}
		return c.streamSSE(context.Background(), path, func(evt sseEvent) error {
			if topic != "" && !strings.HasPrefix(evt.Type, topic) {
				return nil
			}
			if p.jsonMode {
				raw, _ := json.Marshal(evt)
				fmt.Fprintln(p.out, string(raw))
			} else {
				fmt.Fprintf(p.out, "[%s] %s %s\n", evt.Timestamp, p.bold(evt.Type), string(evt.Payload))
			}
			return nil
		})
	}

	var method string
	switch verb {
	case "get":
		method = http.MethodGet
	case "post":
		method = http.MethodPost
	case "put":
		method = http.MethodPut
	case "patch":
		method = http.MethodPatch
	case "delete":
		method = http.MethodDelete
	default:
		return fmt.Errorf("unsupported api method %q", verb)
	}

	var targetPath string
	var rawData string
	var fileData string
	fields := map[string]any{}
	query := url.Values{}

	for i := 0; i < len(rest); i++ {
		a := rest[i]
		switch {
		case a == "--data" && i+1 < len(rest):
			i++
			rawData = rest[i]
		case a == "--file" && i+1 < len(rest):
			i++
			fileData = rest[i]
		case a == "--field" && i+1 < len(rest):
			i++
			k, v, ok := strings.Cut(rest[i], "=")
			if !ok {
				return fmt.Errorf("invalid --field %q (expected key=val)", rest[i])
			}
			fields[k] = parseScalar(v)
		case a == "--query" && i+1 < len(rest):
			i++
			k, v, ok := strings.Cut(rest[i], "=")
			if !ok {
				return fmt.Errorf("invalid --query %q (expected key=val)", rest[i])
			}
			query.Add(k, v)
		case !strings.HasPrefix(a, "-") && targetPath == "":
			targetPath = normalizeAPIPath(a)
		default:
			return fmt.Errorf("unexpected argument %q", a)
		}
	}
	if targetPath == "" {
		return errors.New("API path is required")
	}
	if len(query) > 0 {
		sep := "?"
		if strings.Contains(targetPath, "?") {
			sep = "&"
		}
		targetPath += sep + query.Encode()
	}

	var payload any
	if rawData != "" {
		payload = rawData
	} else if fileData != "" {
		b, err := os.ReadFile(fileData)
		if err != nil {
			return err
		}
		payload = b
	} else if len(fields) > 0 {
		payload = fields
	}

	var bodyStr []byte
	var ct string
	if payload != nil {
		switch v := payload.(type) {
		case string:
			bodyStr = []byte(v)
		case []byte:
			bodyStr = v
		default:
			b, err := json.Marshal(v)
			if err != nil {
				return err
			}
			bodyStr = b
		}
		ct = "application/json"
	}

	var rdr *strings.Reader
	if len(bodyStr) > 0 {
		rdr = strings.NewReader(string(bodyStr))
		status, raw, err := c.doRaw(context.Background(), method, targetPath, rdr, ct)
		if err != nil {
			return err
		}
		if status >= 400 {
			return parseAPIError(status, raw)
		}
		return p.printRawJSON(raw)
	}
	status, raw, err := c.doRaw(context.Background(), method, targetPath, nil, "")
	if err != nil {
		return err
	}
	if status >= 400 {
		return parseAPIError(status, raw)
	}
	if len(raw) == 0 {
		return nil
	}
	return p.printRawJSON(raw)
}

func normalizeAPIPath(raw string) string {
	s := strings.TrimSpace(raw)
	if strings.HasPrefix(s, "/api/") || strings.HasPrefix(s, "/healthz") || strings.HasPrefix(s, "/app/") {
		return s
	}
	s = strings.TrimPrefix(s, "/")
	if strings.HasPrefix(s, "api/") {
		return "/" + s
	}
	return "/api/v1/" + s
}

func parseScalar(v string) any {
	if v == "true" {
		return true
	}
	if v == "false" {
		return false
	}
	if n, err := strconv.ParseInt(v, 10, 64); err == nil {
		return n
	}
	return v
}
