// SPDX-License-Identifier: GPL-3.0-or-later

package docker

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"time"
)

// EngineClient communicates with dockerd over its Unix domain socket and runs docker compose v2.
type EngineClient struct {
	socketPath string
	httpClient *http.Client
}

// NewEngineClient returns an EngineClient for socketPath.
func NewEngineClient(socketPath string) *EngineClient {
	if socketPath == "" {
		socketPath = DefaultDockerSocket
	}
	return &EngineClient{
		socketPath: socketPath,
		httpClient: NewUnixClient(socketPath, 60*time.Second),
	}
}

// VersionInfo holds Docker Engine version fields.
type VersionInfo struct {
	Version    string `json:"Version"`
	APIVersion string `json:"ApiVersion"`
	Os         string `json:"Os"`
	Arch       string `json:"Arch"`
}

// SystemInfo holds Docker Engine /info fields.
type SystemInfo struct {
	Driver     string `json:"Driver"`
	Containers int    `json:"Containers"`
	Images     int    `json:"Images"`
}

// ContainerSummary represents a Docker container from /containers/json.
type ContainerSummary struct {
	ID      string            `json:"Id"`
	Names   []string          `json:"Names"`
	Image   string            `json:"Image"`
	ImageID string            `json:"ImageID"`
	State   string            `json:"State"`
	Status  string            `json:"Status"`
	Labels  map[string]string `json:"Labels"`
}

// ImageSummary represents a Docker image from /images/json.
type ImageSummary struct {
	ID          string            `json:"Id"`
	RepoTags    []string          `json:"RepoTags"`
	RepoDigests []string          `json:"RepoDigests"`
	Created     int64             `json:"Created"`
	Size        int64             `json:"Size"`
	Labels      map[string]string `json:"Labels"`
	Containers  int64             `json:"Containers"`
}

// PullProgress describes real-time download/extract progress for a single Docker image pull.
type PullProgress struct {
	Image           string `json:"image"`
	Status          string `json:"status"`
	DownloadedBytes int64  `json:"downloaded_bytes"`
	TotalBytes      int64  `json:"total_bytes"`
	LayersDone      int    `json:"layers_done"`
	LayersTotal     int    `json:"layers_total"`
	Percent         int    `json:"percent"`
}

// Ping checks dockerd responsiveness.
func (c *EngineClient) Ping(ctx context.Context) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://unix/_ping", nil)
	if err != nil {
		return err
	}
	res, err := c.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("docker _ping returned HTTP %d", res.StatusCode)
	}
	return nil
}

// Version queries GET /version.
func (c *EngineClient) Version(ctx context.Context) (VersionInfo, error) {
	var out VersionInfo
	err := c.getJSON(ctx, "/version", &out)
	return out, err
}

// Info queries GET /info.
func (c *EngineClient) Info(ctx context.Context) (SystemInfo, error) {
	var out SystemInfo
	err := c.getJSON(ctx, "/info", &out)
	return out, err
}

// ListContainers returns containers matching optional label filters.
func (c *EngineClient) ListContainers(ctx context.Context, all bool, labelFilter string) ([]ContainerSummary, error) {
	q := url.Values{}
	if all {
		q.Set("all", "true")
	}
	if strings.TrimSpace(labelFilter) != "" {
		filters, _ := json.Marshal(map[string][]string{"label": {labelFilter}})
		q.Set("filters", string(filters))
	}
	var out []ContainerSummary
	err := c.getJSON(ctx, "/containers/json?"+q.Encode(), &out)
	return out, err
}

// ListImages returns all Docker images stored in the engine.
func (c *EngineClient) ListImages(ctx context.Context) ([]ImageSummary, error) {
	var out []ImageSummary
	err := c.getJSON(ctx, "/images/json?all=0", &out)
	return out, err
}

// ImageExists checks whether imageRef is already present in local Docker storage.
func (c *EngineClient) ImageExists(ctx context.Context, imageRef string) bool {
	ref := strings.TrimSpace(imageRef)
	if ref == "" {
		return false
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://unix/images/"+url.PathEscape(ref)+"/json", nil)
	if err != nil {
		return false
	}
	res, err := c.httpClient.Do(req)
	if err != nil {
		return false
	}
	defer func() { _ = res.Body.Close() }()
	_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 64*1024))
	return res.StatusCode == http.StatusOK
}

// PullImageWithProgress pulls imageRef from a registry via POST /images/create
// and invokes onProgress with aggregated byte/layer progress across all layers.
func (c *EngineClient) PullImageWithProgress(ctx context.Context, imageRef string, onProgress func(PullProgress)) error {
	fromImage, tag := splitImageRef(imageRef)
	if fromImage == "" {
		return errors.New("image reference is required")
	}
	q := url.Values{}
	q.Set("fromImage", fromImage)
	if tag != "" {
		q.Set("tag", tag)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://unix/images/create?"+q.Encode(), nil)
	if err != nil {
		return err
	}
	// Use a dedicated client with zero total timeout so large multi-minute downloads
	// do not time out mid-stream while still respecting ctx cancellation.
	streamClient := &http.Client{
		Transport: c.httpClient.Transport,
	}
	if streamClient.Transport == nil {
		streamClient.Transport = NewUnixClient(c.socketPath, 0).Transport
	}
	res, err := streamClient.Do(req)
	if err != nil {
		return fmt.Errorf("docker pull %s: %w", imageRef, err)
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode >= 400 {
		raw, _ := io.ReadAll(io.LimitReader(res.Body, 16*1024))
		return fmt.Errorf("docker pull %s failed (%d): %s", imageRef, res.StatusCode, strings.TrimSpace(string(raw)))
	}

	type layerState struct {
		current int64
		total   int64
		done    bool
	}
	layers := make(map[string]*layerState)
	var maxDownloaded, maxTotal int64

	scanner := bufio.NewScanner(res.Body)
	scanner.Buffer(make([]byte, 64*1024), 2*1024*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var frame struct {
			ID          string `json:"id"`
			Status      string `json:"status"`
			Error       string `json:"error"`
			ErrorDetail struct {
				Message string `json:"message"`
			} `json:"errorDetail"`
			ProgressDetail struct {
				Current int64 `json:"current"`
				Total   int64 `json:"total"`
			} `json:"progressDetail"`
		}
		if err := json.Unmarshal([]byte(line), &frame); err != nil {
			continue
		}
		if frame.Error != "" {
			return fmt.Errorf("docker pull %s: %s", imageRef, frame.Error)
		}
		if frame.ErrorDetail.Message != "" {
			return fmt.Errorf("docker pull %s: %s", imageRef, frame.ErrorDetail.Message)
		}

		if frame.ID != "" && frame.Status != "" {
			ls, exists := layers[frame.ID]
			if !exists {
				ls = &layerState{}
				layers[frame.ID] = ls
			}
			if frame.ProgressDetail.Total > ls.total {
				ls.total = frame.ProgressDetail.Total
			}
			if frame.ProgressDetail.Current > ls.current {
				ls.current = frame.ProgressDetail.Current
			}
			lowerStatus := strings.ToLower(frame.Status)
			if strings.Contains(lowerStatus, "pull complete") ||
				strings.Contains(lowerStatus, "already exists") ||
				strings.Contains(lowerStatus, "download complete") {
				ls.done = true
				if ls.total > 0 && ls.current < ls.total {
					ls.current = ls.total
				}
			}
		}

		var sumCur, sumTotal int64
		var doneCount int
		for _, ls := range layers {
			if ls.total > 0 {
				sumTotal += ls.total
				cur := ls.current
				if cur > ls.total {
					cur = ls.total
				}
				sumCur += cur
			}
			if ls.done {
				doneCount++
			}
		}
		if sumCur > maxDownloaded {
			maxDownloaded = sumCur
		}
		if sumTotal > maxTotal {
			maxTotal = sumTotal
		}
		pct := 0
		if maxTotal > 0 {
			pct = int((maxDownloaded * 100) / maxTotal)
		} else if len(layers) > 0 {
			pct = (doneCount * 100) / len(layers)
		}
		if pct > 100 {
			pct = 100
		}
		if onProgress != nil {
			statusText := strings.TrimSpace(frame.Status)
			if statusText == "" {
				statusText = "Pulling image"
			}
			onProgress(PullProgress{
				Image:           imageRef,
				Status:          statusText,
				DownloadedBytes: maxDownloaded,
				TotalBytes:      maxTotal,
				LayersDone:      doneCount,
				LayersTotal:     len(layers),
				Percent:         pct,
			})
		}
	}
	if err := scanner.Err(); err != nil {
		return fmt.Errorf("docker pull %s stream: %w", imageRef, err)
	}
	if onProgress != nil {
		onProgress(PullProgress{
			Image:           imageRef,
			Status:          "Pull complete",
			DownloadedBytes: maxDownloaded,
			TotalBytes:      maxTotal,
			LayersDone:      len(layers),
			LayersTotal:     len(layers),
			Percent:         100,
		})
	}
	return nil
}

func splitImageRef(imageRef string) (string, string) {
	ref := strings.TrimSpace(imageRef)
	if ref == "" {
		return "", ""
	}
	if idx := strings.Index(ref, "@"); idx >= 0 {
		return ref[:idx], ref[idx+1:]
	}
	lastSlash := strings.LastIndex(ref, "/")
	lastColon := strings.LastIndex(ref, ":")
	if lastColon > lastSlash {
		return ref[:lastColon], ref[lastColon+1:]
	}
	return ref, "latest"
}

// RemoveImage deletes a Docker image by ID or tag via DELETE /images/{id}.
func (c *EngineClient) RemoveImage(ctx context.Context, idOrRef string, force bool) error {
	q := url.Values{}
	q.Set("noprune", "false")
	if force {
		q.Set("force", "true")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, "http://unix/images/"+url.PathEscape(idOrRef)+"?"+q.Encode(), nil)
	if err != nil {
		return err
	}
	res, err := c.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode >= 400 {
		raw, _ := io.ReadAll(io.LimitReader(res.Body, 8*1024))
		return fmt.Errorf("docker DELETE /images/%s failed (%d): %s", idOrRef, res.StatusCode, strings.TrimSpace(string(raw)))
	}
	return nil
}

// RemoveContainer deletes a Docker container via DELETE /containers/{id}.
func (c *EngineClient) RemoveContainer(ctx context.Context, id string, force bool) error {
	q := url.Values{}
	if force {
		q.Set("force", "true")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, "http://unix/containers/"+url.PathEscape(id)+"?"+q.Encode(), nil)
	if err != nil {
		return err
	}
	res, err := c.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode >= 400 && res.StatusCode != http.StatusNotFound {
		raw, _ := io.ReadAll(io.LimitReader(res.Body, 8*1024))
		return fmt.Errorf("docker DELETE /containers/%s failed (%d): %s", id, res.StatusCode, strings.TrimSpace(string(raw)))
	}
	return nil
}

// LoadImageTar loads an uncompressed or gzipped Docker image tarball via POST /images/load.
func (c *EngineClient) LoadImageTar(ctx context.Context, tarBytes []byte) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://unix/images/load?quiet=1", bytes.NewReader(tarBytes))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-tar")
	res, err := c.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = res.Body.Close() }()
	raw, _ := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if res.StatusCode >= 400 {
		return fmt.Errorf("docker image load failed (%d): %s", res.StatusCode, strings.TrimSpace(string(raw)))
	}
	if strings.Contains(string(raw), `"error"`) {
		return fmt.Errorf("docker image load error: %s", strings.TrimSpace(string(raw)))
	}
	return nil
}

// ComposeUp runs `docker compose -p <project> -f <composePath> up -d --remove-orphans`.
func (c *EngineClient) ComposeUp(ctx context.Context, project, composePath string, env []string) error {
	return c.runCompose(ctx, project, composePath, env, "up", "-d", "--remove-orphans")
}

// ComposeStop runs `docker compose -p <project> -f <composePath> stop`.
func (c *EngineClient) ComposeStop(ctx context.Context, project, composePath string) error {
	return c.runCompose(ctx, project, composePath, nil, "stop")
}

// ComposeStart runs `docker compose -p <project> -f <composePath> start`.
func (c *EngineClient) ComposeStart(ctx context.Context, project, composePath string) error {
	return c.runCompose(ctx, project, composePath, nil, "start")
}

// ComposeRestart runs `docker compose -p <project> -f <composePath> restart`.
func (c *EngineClient) ComposeRestart(ctx context.Context, project, composePath string) error {
	return c.runCompose(ctx, project, composePath, nil, "restart")
}

// ComposeDown runs `docker compose -p <project> -f <composePath> down --remove-orphans`.
func (c *EngineClient) ComposeDown(ctx context.Context, project, composePath string, removeVolumes bool) error {
	args := []string{"down", "--remove-orphans"}
	if removeVolumes {
		args = append(args, "-v")
	}
	return c.runCompose(ctx, project, composePath, nil, args...)
}

func (c *EngineClient) runCompose(ctx context.Context, project, composePath string, extraEnv []string, subArgs ...string) error {
	bin, baseArgs, err := resolveComposeCommand()
	if err != nil {
		return err
	}
	args := append([]string{}, baseArgs...)
	args = append(args, "-p", project, "-f", composePath)
	args = append(args, subArgs...)
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Env = append(os.Environ(), "DOCKER_HOST=unix://"+c.socketPath)
	if len(extraEnv) > 0 {
		cmd.Env = append(cmd.Env, extraEnv...)
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("docker compose %s failed: %w (%s)", strings.Join(subArgs, " "), err, strings.TrimSpace(string(out)))
	}
	return nil
}

func resolveComposeCommand() (string, []string, error) {
	if p, err := exec.LookPath("docker-compose"); err == nil {
		return p, nil, nil
	}
	const pluginPath = "/usr/libexec/docker/cli-plugins/docker-compose"
	if _, err := os.Stat(pluginPath); err == nil {
		return pluginPath, nil, nil
	}
	if p, err := exec.LookPath("docker"); err == nil {
		return p, []string{"compose"}, nil
	}
	return "", nil, errors.New("docker-compose binary not found")
}

func (c *EngineClient) getJSON(ctx context.Context, path string, dst any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://unix"+path, nil)
	if err != nil {
		return err
	}
	res, err := c.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode >= 400 {
		raw, _ := io.ReadAll(io.LimitReader(res.Body, 8*1024))
		return fmt.Errorf("docker GET %s failed (%d): %s", path, res.StatusCode, strings.TrimSpace(string(raw)))
	}
	return json.NewDecoder(io.LimitReader(res.Body, 8<<20)).Decode(dst)
}
