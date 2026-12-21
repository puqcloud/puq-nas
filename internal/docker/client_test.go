// SPDX-License-Identifier: GPL-3.0-or-later

package docker

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type rewriteHostTransport struct {
	targetURL string
	base      http.RoundTripper
}

func (t rewriteHostTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	clone := req.Clone(req.Context())
	parsed, err := http.NewRequest(req.Method, t.targetURL+req.URL.RequestURI(), req.Body)
	if err != nil {
		return nil, err
	}
	parsed.Header = clone.Header
	return t.base.RoundTrip(parsed)
}

func TestSplitImageRef(t *testing.T) {
	cases := []struct {
		in      string
		wantImg string
		wantTag string
	}{
		{"nginx", "nginx", "latest"},
		{"nginx:1.27-alpine", "nginx", "1.27-alpine"},
		{"ghcr.io/puqcloud/hello:1.0.0", "ghcr.io/puqcloud/hello", "1.0.0"},
		{"registry:5000/org/app", "registry:5000/org/app", "latest"},
		{"registry:5000/org/app:v2", "registry:5000/org/app", "v2"},
		{"repo/app@sha256:abcdef", "repo/app", "sha256:abcdef"},
	}
	for _, tc := range cases {
		gotImg, gotTag := splitImageRef(tc.in)
		if gotImg != tc.wantImg || gotTag != tc.wantTag {
			t.Fatalf("splitImageRef(%q) = (%q, %q), want (%q, %q)", tc.in, gotImg, gotTag, tc.wantImg, tc.wantTag)
		}
	}
}

func TestImageExistsAndPullImageWithProgress(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/images/cached:1.0/json":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"Id":"sha256:abc"}`))
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/images/"):
			w.WriteHeader(http.StatusNotFound)
		case r.Method == http.MethodPost && r.URL.Path == "/images/create":
			if r.URL.Query().Get("fromImage") == "fail/img" {
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`{"errorDetail":{"message":"manifest unknown"},"error":"manifest unknown"}` + "\n"))
				return
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(strings.Join([]string{
				`{"status":"Pulling from library/nginx","id":"1.27"}`,
				`{"status":"Downloading","id":"layer1","progressDetail":{"current":500,"total":1000}}`,
				`{"status":"Downloading","id":"layer2","progressDetail":{"current":1000,"total":3000}}`,
				`{"status":"Pull complete","id":"layer1","progressDetail":{}}`,
				`{"status":"Pull complete","id":"layer2","progressDetail":{}}`,
				`{"status":"Status: Downloaded newer image for nginx:1.27"}`,
			}, "\n") + "\n"))
		default:
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer srv.Close()

	client := &EngineClient{
		httpClient: &http.Client{
			Transport: rewriteHostTransport{
				targetURL: srv.URL,
				base:      srv.Client().Transport,
			},
		},
	}

	ctx := context.Background()
	if !client.ImageExists(ctx, "cached:1.0") {
		t.Fatalf("expected cached:1.0 to exist")
	}
	if client.ImageExists(ctx, "missing:1.0") {
		t.Fatalf("expected missing:1.0 not to exist")
	}

	var events []PullProgress
	if err := client.PullImageWithProgress(ctx, "nginx:1.27", func(p PullProgress) {
		events = append(events, p)
	}); err != nil {
		t.Fatalf("PullImageWithProgress: %v", err)
	}
	if len(events) == 0 {
		t.Fatalf("expected progress events")
	}
	last := events[len(events)-1]
	if last.Percent != 100 || last.TotalBytes != 4000 || last.DownloadedBytes != 4000 {
		t.Fatalf("unexpected final progress: %+v", last)
	}

	if err := client.PullImageWithProgress(ctx, "fail/img:latest", nil); err == nil || !strings.Contains(err.Error(), "manifest unknown") {
		t.Fatalf("expected manifest unknown error, got %v", err)
	}
}
