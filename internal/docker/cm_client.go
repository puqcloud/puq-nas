// SPDX-License-Identifier: GPL-3.0-or-later

package docker

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// ContainerPortBinding describes a host port mapping on a Docker container.
type ContainerPortBinding struct {
	HostIP   string `json:"HostIp"`
	HostPort string `json:"HostPort"`
}

// ContainerMountInfo describes a volume or bind mount on a Docker container.
type ContainerMountInfo struct {
	Type        string `json:"Type"`
	Name        string `json:"Name,omitempty"`
	Source      string `json:"Source"`
	Destination string `json:"Destination"`
	Mode        string `json:"Mode"`
	RW          bool   `json:"RW"`
}

// ContainerNetworkEndpoint describes an attached Docker network on a container.
type ContainerNetworkEndpoint struct {
	NetworkID  string `json:"NetworkID"`
	Gateway    string `json:"Gateway"`
	IPAddress  string `json:"IPAddress"`
	MacAddress string `json:"MacAddress"`
}

// ContainerDeviceMapping describes a host-to-container device mapping.
type ContainerDeviceMapping struct {
	PathOnHost        string `json:"PathOnHost"`
	PathInContainer   string `json:"PathInContainer"`
	CgroupPermissions string `json:"CgroupPermissions"`
}

// ContainerHealthLogEntry is one Docker healthcheck probe result.
type ContainerHealthLogEntry struct {
	Start    string `json:"Start"`
	End      string `json:"End"`
	ExitCode int    `json:"ExitCode"`
	Output   string `json:"Output"`
}

// ContainerHealthState describes Docker's healthcheck status and recent probes.
type ContainerHealthState struct {
	Status        string                    `json:"Status"`
	FailingStreak int                       `json:"FailingStreak"`
	Log           []ContainerHealthLogEntry `json:"Log,omitempty"`
}

// ContainerHealthcheckConfig describes the configured healthcheck on a container.
type ContainerHealthcheckConfig struct {
	Test          []string `json:"Test"`
	Interval      int64    `json:"Interval"`
	Timeout       int64    `json:"Timeout"`
	Retries       int      `json:"Retries"`
	StartPeriod   int64    `json:"StartPeriod"`
	StartInterval int64    `json:"StartInterval"`
}

// ContainerInspect represents key fields from GET /containers/{id}/json.
type ContainerInspect struct {
	ID           string   `json:"Id"`
	Name         string   `json:"Name"`
	Created      string   `json:"Created"`
	Path         string   `json:"Path"`
	Args         []string `json:"Args"`
	RestartCount int      `json:"RestartCount"`
	State        struct {
		Status     string                `json:"Status"`
		Running    bool                  `json:"Running"`
		Paused     bool                  `json:"Paused"`
		Restarting bool                  `json:"Restarting"`
		OOMKilled  bool                  `json:"OOMKilled"`
		Dead       bool                  `json:"Dead"`
		Pid        int                   `json:"Pid"`
		ExitCode   int                   `json:"ExitCode"`
		Error      string                `json:"Error"`
		StartedAt  string                `json:"StartedAt"`
		FinishedAt string                `json:"FinishedAt"`
		Health     *ContainerHealthState `json:"Health,omitempty"`
	} `json:"State"`
	Image  string `json:"Image"`
	Config struct {
		Hostname    string                      `json:"Hostname"`
		User        string                      `json:"User"`
		Env         []string                    `json:"Env"`
		Cmd         []string                    `json:"Cmd"`
		Entrypoint  []string                    `json:"Entrypoint"`
		Image       string                      `json:"Image"`
		Labels      map[string]string           `json:"Labels"`
		WorkingDir  string                      `json:"WorkingDir"`
		Tty         bool                        `json:"Tty"`
		Healthcheck *ContainerHealthcheckConfig `json:"Healthcheck,omitempty"`
	} `json:"Config"`
	HostConfig struct {
		Memory            int64                    `json:"Memory"`
		MemoryReservation int64                    `json:"MemoryReservation"`
		MemorySwap        int64                    `json:"MemorySwap"`
		NanoCpus          int64                    `json:"NanoCpus"`
		CPUShares         int64                    `json:"CpuShares"`
		CpusetCpus        string                   `json:"CpusetCpus"`
		PidsLimit         *int64                   `json:"PidsLimit"`
		ShmSize           int64                    `json:"ShmSize"`
		Privileged        bool                     `json:"Privileged"`
		ReadonlyRootfs    bool                     `json:"ReadonlyRootfs"`
		CapAdd            []string                 `json:"CapAdd"`
		CapDrop           []string                 `json:"CapDrop"`
		Devices           []ContainerDeviceMapping `json:"Devices"`
		RestartPolicy     struct {
			Name              string `json:"Name"`
			MaximumRetryCount int    `json:"MaximumRetryCount"`
		} `json:"RestartPolicy"`
		PortBindings map[string][]struct {
			HostIP   string `json:"HostIp"`
			HostPort string `json:"HostPort"`
		} `json:"PortBindings"`
		LogConfig struct {
			Type   string            `json:"Type"`
			Config map[string]string `json:"Config"`
		} `json:"LogConfig"`
	} `json:"HostConfig"`
	NetworkSettings struct {
		Ports    map[string][]ContainerPortBinding   `json:"Ports"`
		Networks map[string]ContainerNetworkEndpoint `json:"Networks"`
	} `json:"NetworkSettings"`
	Mounts []ContainerMountInfo `json:"Mounts"`
}

// ContainerStatsSnapshot holds computed resource utilization for a container.
type ContainerStatsSnapshot struct {
	CPUPercent    float64 `json:"cpu_percent"`
	MemoryBytes   uint64  `json:"memory_bytes"`
	MemoryLimit   uint64  `json:"memory_limit"`
	MemoryPercent float64 `json:"memory_percent"`
	NetRxBytes    uint64  `json:"net_rx_bytes"`
	NetTxBytes    uint64  `json:"net_tx_bytes"`
	NetRxBps      float64 `json:"net_rx_bps"`
	NetTxBps      float64 `json:"net_tx_bps"`
	BlockRead     uint64  `json:"block_read"`
	BlockWrite    uint64  `json:"block_write"`
	BlockReadBps  float64 `json:"block_read_bps"`
	BlockWriteBps float64 `json:"block_write_bps"`
	PIDs          uint64  `json:"pids"`
	RawTotalCPU   uint64  `json:"-"`
	RawSystemCPU  uint64  `json:"-"`
	OnlineCPUs    uint32  `json:"-"`
}

// ContainerTopResult holds running process rows from /containers/{id}/top.
type ContainerTopResult struct {
	Titles    []string   `json:"Titles"`
	Processes [][]string `json:"Processes"`
}

// NetworkSummary represents a Docker network from /networks.
type NetworkSummary struct {
	ID         string            `json:"Id"`
	Name       string            `json:"Name"`
	Created    string            `json:"Created"`
	Scope      string            `json:"Scope"`
	Driver     string            `json:"Driver"`
	EnableIPv6 bool              `json:"EnableIPv6"`
	Internal   bool              `json:"Internal"`
	Attachable bool              `json:"Attachable"`
	Options    map[string]string `json:"Options"`
	Labels     map[string]string `json:"Labels"`
	IPAM       struct {
		Driver string `json:"Driver"`
		Config []struct {
			Subnet  string `json:"Subnet"`
			IPRange string `json:"IPRange,omitempty"`
			Gateway string `json:"Gateway,omitempty"`
		} `json:"Config"`
	} `json:"IPAM"`
	Containers map[string]struct {
		Name        string `json:"Name"`
		EndpointID  string `json:"EndpointID"`
		MacAddress  string `json:"MacAddress"`
		IPv4Address string `json:"IPv4Address"`
		IPv6Address string `json:"IPv6Address"`
	} `json:"Containers"`
}

// NetworkCreateRequest configures POST /networks/create.
type NetworkCreateRequest struct {
	Name       string            `json:"Name"`
	Driver     string            `json:"Driver"`
	Internal   bool              `json:"Internal"`
	EnableIPv6 bool              `json:"EnableIPv6,omitempty"`
	Attachable bool              `json:"Attachable,omitempty"`
	Options    map[string]string `json:"Options,omitempty"`
	Labels     map[string]string `json:"Labels,omitempty"`
	IPAM       *NetworkIPAM      `json:"IPAM,omitempty"`
}

// NetworkIPAM configures subnet/gateway pools for network creation.
type NetworkIPAM struct {
	Driver string              `json:"Driver,omitempty"`
	Config []NetworkIPAMConfig `json:"Config,omitempty"`
}

// NetworkIPAMConfig defines a single IPv4 or IPv6 pool.
type NetworkIPAMConfig struct {
	Subnet  string `json:"Subnet,omitempty"`
	IPRange string `json:"IPRange,omitempty"`
	Gateway string `json:"Gateway,omitempty"`
}

// ImagePruneResult holds the response of POST /images/prune.
type ImagePruneResult struct {
	ImagesDeleted  []map[string]string `json:"ImagesDeleted"`
	SpaceReclaimed uint64              `json:"SpaceReclaimed"`
}

// InspectContainer queries GET /containers/{id}/json.
func (c *EngineClient) InspectContainer(ctx context.Context, id string) (ContainerInspect, error) {
	var out ContainerInspect
	err := c.getJSON(ctx, "/containers/"+url.PathEscape(id)+"/json", &out)
	return out, err
}

// StartContainer starts a container via POST /containers/{id}/start.
func (c *EngineClient) StartContainer(ctx context.Context, id string) error {
	return c.postEmpty(ctx, "/containers/"+url.PathEscape(id)+"/start")
}

// StopContainer stops a container via POST /containers/{id}/stop.
func (c *EngineClient) StopContainer(ctx context.Context, id string, timeoutSec int) error {
	q := ""
	if timeoutSec > 0 {
		q = "?t=" + strconv.Itoa(timeoutSec)
	}
	return c.postEmpty(ctx, "/containers/"+url.PathEscape(id)+"/stop"+q)
}

// KillContainer forcefully kills a container via POST /containers/{id}/kill.
func (c *EngineClient) KillContainer(ctx context.Context, id string) error {
	return c.postEmpty(ctx, "/containers/"+url.PathEscape(id)+"/kill")
}

// RestartContainer restarts a container via POST /containers/{id}/restart.
func (c *EngineClient) RestartContainer(ctx context.Context, id string, timeoutSec int) error {
	q := ""
	if timeoutSec > 0 {
		q = "?t=" + strconv.Itoa(timeoutSec)
	}
	return c.postEmpty(ctx, "/containers/"+url.PathEscape(id)+"/restart"+q)
}

// ContainerStatsOnce fetches a single non-streaming stats snapshot.
func (c *EngineClient) ContainerStatsOnce(ctx context.Context, id string) (ContainerStatsSnapshot, error) {
	return c.fetchContainerStats(ctx, id, false)
}

// ContainerStatsOneShot fetches an immediate one-shot stats snapshot without Docker's 1s pre-cpu wait.
func (c *EngineClient) ContainerStatsOneShot(ctx context.Context, id string) (ContainerStatsSnapshot, error) {
	return c.fetchContainerStats(ctx, id, true)
}

func (c *EngineClient) fetchContainerStats(ctx context.Context, id string, oneShot bool) (ContainerStatsSnapshot, error) {
	var raw struct {
		CPUStats struct {
			CPUUsage struct {
				TotalUsage  uint64   `json:"total_usage"`
				PercpuUsage []uint64 `json:"percpu_usage"`
			} `json:"cpu_usage"`
			SystemCPUUsage uint64 `json:"system_cpu_usage"`
			OnlineCPUs     uint32 `json:"online_cpus"`
		} `json:"cpu_stats"`
		PreCPUStats struct {
			CPUUsage struct {
				TotalUsage uint64 `json:"total_usage"`
			} `json:"cpu_usage"`
			SystemCPUUsage uint64 `json:"system_cpu_usage"`
		} `json:"precpu_stats"`
		MemoryStats struct {
			Usage uint64            `json:"usage"`
			Limit uint64            `json:"limit"`
			Stats map[string]uint64 `json:"stats"`
		} `json:"memory_stats"`
		Networks map[string]struct {
			RxBytes uint64 `json:"rx_bytes"`
			TxBytes uint64 `json:"tx_bytes"`
		} `json:"networks"`
		BlkioStats struct {
			IoServiceBytesRecursive []struct {
				Op    string `json:"op"`
				Value uint64 `json:"value"`
			} `json:"io_service_bytes_recursive"`
		} `json:"blkio_stats"`
		PidsStats struct {
			Current uint64 `json:"current"`
		} `json:"pids_stats"`
	}
	endpoint := "/containers/" + url.PathEscape(id) + "/stats?stream=false"
	if oneShot {
		endpoint += "&one-shot=true"
	}
	if err := c.getJSON(ctx, endpoint, &raw); err != nil {
		return ContainerStatsSnapshot{}, err
	}

	var out ContainerStatsSnapshot
	out.RawTotalCPU = raw.CPUStats.CPUUsage.TotalUsage
	out.RawSystemCPU = raw.CPUStats.SystemCPUUsage
	online := raw.CPUStats.OnlineCPUs
	if online == 0 {
		online = uint32(len(raw.CPUStats.CPUUsage.PercpuUsage))
	}
	if online == 0 {
		online = 1
	}
	out.OnlineCPUs = online
	cpuDelta := float64(0)
	if raw.CPUStats.CPUUsage.TotalUsage >= raw.PreCPUStats.CPUUsage.TotalUsage {
		cpuDelta = float64(raw.CPUStats.CPUUsage.TotalUsage - raw.PreCPUStats.CPUUsage.TotalUsage)
	}
	sysDelta := float64(0)
	if raw.CPUStats.SystemCPUUsage >= raw.PreCPUStats.SystemCPUUsage {
		sysDelta = float64(raw.CPUStats.SystemCPUUsage - raw.PreCPUStats.SystemCPUUsage)
	}
	if sysDelta > 0 && cpuDelta > 0 {
		out.CPUPercent = (cpuDelta / sysDelta) * float64(online) * 100.0
	}

	memUsage := raw.MemoryStats.Usage
	if cache := raw.MemoryStats.Stats["inactive_file"]; cache > 0 && memUsage > cache {
		memUsage -= cache
	} else if cache := raw.MemoryStats.Stats["cache"]; cache > 0 && memUsage > cache {
		memUsage -= cache
	}
	out.MemoryBytes = memUsage
	out.MemoryLimit = raw.MemoryStats.Limit
	if out.MemoryLimit > 0 {
		out.MemoryPercent = (float64(out.MemoryBytes) / float64(out.MemoryLimit)) * 100.0
	}
	for _, n := range raw.Networks {
		out.NetRxBytes += n.RxBytes
		out.NetTxBytes += n.TxBytes
	}
	for _, b := range raw.BlkioStats.IoServiceBytesRecursive {
		switch strings.ToLower(b.Op) {
		case "read":
			out.BlockRead += b.Value
		case "write":
			out.BlockWrite += b.Value
		}
	}
	out.PIDs = raw.PidsStats.Current
	return out, nil
}

// ContainerTop queries GET /containers/{id}/top.
func (c *EngineClient) ContainerTop(ctx context.Context, id string) (ContainerTopResult, error) {
	var out ContainerTopResult
	err := c.getJSON(ctx, "/containers/"+url.PathEscape(id)+"/top", &out)
	return out, err
}

// ContainerLogs fetches recent container logs, demultiplexing Docker's 8-byte stream frames when present.
func (c *EngineClient) ContainerLogs(ctx context.Context, id string, tail int, stdout, stderr, timestamps bool) (string, error) {
	if tail <= 0 {
		tail = 500
	}
	if !stdout && !stderr {
		stdout = true
		stderr = true
	}
	q := url.Values{}
	q.Set("tail", strconv.Itoa(tail))
	q.Set("stdout", strconv.FormatBool(stdout))
	q.Set("stderr", strconv.FormatBool(stderr))
	q.Set("timestamps", strconv.FormatBool(timestamps))

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://unix/containers/"+url.PathEscape(id)+"/logs?"+q.Encode(), nil)
	if err != nil {
		return "", err
	}
	res, err := c.httpClient.Do(req)
	if err != nil {
		return "", err
	}
	defer func() { _ = res.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(res.Body, 4<<20))
	if err != nil {
		return "", err
	}
	if res.StatusCode >= 400 {
		return "", fmt.Errorf("docker logs failed (%d): %s", res.StatusCode, strings.TrimSpace(string(raw)))
	}
	return demuxDockerStream(raw), nil
}

func demuxDockerStream(raw []byte) string {
	if len(raw) < 8 {
		return string(raw)
	}
	// Heuristic: Docker multiplexed stream headers have stream type 0..3 and bytes [1..3] == 0.
	if (raw[0] <= 3) && raw[1] == 0 && raw[2] == 0 && raw[3] == 0 {
		var out bytes.Buffer
		pos := 0
		for pos+8 <= len(raw) {
			if raw[pos] > 3 || raw[pos+1] != 0 || raw[pos+2] != 0 || raw[pos+3] != 0 {
				return string(raw)
			}
			sz := int(binary.BigEndian.Uint32(raw[pos+4 : pos+8]))
			pos += 8
			if sz < 0 || pos+sz > len(raw) {
				out.Write(raw[pos:])
				break
			}
			out.Write(raw[pos : pos+sz])
			pos += sz
		}
		return out.String()
	}
	return string(raw)
}

// ListNetworks queries GET /networks.
func (c *EngineClient) ListNetworks(ctx context.Context) ([]NetworkSummary, error) {
	var out []NetworkSummary
	err := c.getJSON(ctx, "/networks", &out)
	return out, err
}

// InspectNetwork queries GET /networks/{id}.
func (c *EngineClient) InspectNetwork(ctx context.Context, id string) (NetworkSummary, error) {
	var out NetworkSummary
	err := c.getJSON(ctx, "/networks/"+url.PathEscape(id), &out)
	return out, err
}

// CreateNetwork creates a Docker network via POST /networks/create.
func (c *EngineClient) CreateNetwork(ctx context.Context, body NetworkCreateRequest) (string, error) {
	rawBody, err := json.Marshal(body)
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://unix/networks/create", bytes.NewReader(rawBody))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := c.httpClient.Do(req)
	if err != nil {
		return "", err
	}
	defer func() { _ = res.Body.Close() }()
	raw, _ := io.ReadAll(io.LimitReader(res.Body, 64*1024))
	if res.StatusCode >= 400 {
		return "", fmt.Errorf("docker POST /networks/create failed (%d): %s", res.StatusCode, strings.TrimSpace(string(raw)))
	}
	var out struct {
		ID string `json:"Id"`
	}
	_ = json.Unmarshal(raw, &out)
	return out.ID, nil
}

// RemoveNetwork deletes a Docker network via DELETE /networks/{id}.
func (c *EngineClient) RemoveNetwork(ctx context.Context, id string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, "http://unix/networks/"+url.PathEscape(id), nil)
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
		return fmt.Errorf("docker DELETE /networks/%s failed (%d): %s", id, res.StatusCode, strings.TrimSpace(string(raw)))
	}
	return nil
}

// PruneImages removes dangling/unused images via POST /images/prune.
func (c *EngineClient) PruneImages(ctx context.Context, danglingOnly bool) (ImagePruneResult, error) {
	q := url.Values{}
	filters, _ := json.Marshal(map[string][]string{"dangling": {strconv.FormatBool(danglingOnly)}})
	q.Set("filters", string(filters))
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://unix/images/prune?"+q.Encode(), nil)
	if err != nil {
		return ImagePruneResult{}, err
	}
	res, err := c.httpClient.Do(req)
	if err != nil {
		return ImagePruneResult{}, err
	}
	defer func() { _ = res.Body.Close() }()
	raw, _ := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if res.StatusCode >= 400 {
		return ImagePruneResult{}, fmt.Errorf("docker POST /images/prune failed (%d): %s", res.StatusCode, strings.TrimSpace(string(raw)))
	}
	var out ImagePruneResult
	_ = json.Unmarshal(raw, &out)
	return out, nil
}

// PruneBuildCache removes unused Docker builder cache via POST /build/prune.
func (c *EngineClient) PruneBuildCache(ctx context.Context) (int64, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://unix/build/prune?all=1", nil)
	if err != nil {
		return 0, err
	}
	res, err := c.httpClient.Do(req)
	if err != nil {
		return 0, err
	}
	defer func() { _ = res.Body.Close() }()
	raw, _ := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if res.StatusCode >= 400 {
		return 0, fmt.Errorf("docker POST /build/prune failed (%d): %s", res.StatusCode, strings.TrimSpace(string(raw)))
	}
	var out struct {
		SpaceReclaimed int64 `json:"SpaceReclaimed"`
	}
	_ = json.Unmarshal(raw, &out)
	return out.SpaceReclaimed, nil
}

// InspectImage queries GET /images/{id}/json.
func (c *EngineClient) InspectImage(ctx context.Context, idOrRef string) (map[string]any, error) {
	var out map[string]any
	err := c.getJSON(ctx, "/images/"+url.PathEscape(idOrRef)+"/json", &out)
	return out, err
}

// PullImageWithAuthProgress pulls imageRef with optional base64 X-Registry-Auth header.
func (c *EngineClient) PullImageWithAuthProgress(ctx context.Context, imageRef, authHeaderBase64 string, onProgress func(PullProgress)) error {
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
	if strings.TrimSpace(authHeaderBase64) != "" {
		req.Header.Set("X-Registry-Auth", strings.TrimSpace(authHeaderBase64))
	}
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
	return consumePullStream(res.Body, imageRef, onProgress)
}

func consumePullStream(r io.Reader, imageRef string, onProgress func(PullProgress)) error {
	type layerState struct {
		current int64
		total   int64
		done    bool
	}
	layers := make(map[string]*layerState)
	var maxDownloaded, maxTotal int64

	scanner := bufio.NewScanner(r)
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

var composeLayerProgressRe = regexp.MustCompile(`^(?:\x1b\[[0-9;?]*[a-zA-Z])*[0-9a-f]{12}\s+(Waiting|Pulling fs layer|Downloading|Verifying Checksum|Download complete|Extracting|Pull complete|Already exists)\b`)

func isComposeLayerProgressLine(line string) bool {
	return composeLayerProgressRe.MatchString(strings.TrimSpace(line))
}

// ComposeStream runs docker compose with optional envFile and streams combined stdout/stderr lines.
func (c *EngineClient) ComposeStream(ctx context.Context, project, composePath, envFile string, extraEnv []string, onLine func(string), subArgs ...string) error {
	bin, baseArgs, err := resolveComposeCommand()
	if err != nil {
		return err
	}
	args := append([]string{}, baseArgs...)
	args = append(args, "-p", project, "-f", composePath)
	if strings.TrimSpace(envFile) != "" {
		if _, err := os.Stat(envFile); err == nil {
			args = append(args, "--env-file", envFile)
		}
	}
	args = append(args, subArgs...)
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process != nil && cmd.Process.Pid > 0 {
			return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		}
		return nil
	}
	cmd.WaitDelay = 3 * time.Second
	cmd.Env = append(os.Environ(), "DOCKER_HOST=unix://"+c.socketPath)
	if len(extraEnv) > 0 {
		cmd.Env = append(cmd.Env, extraEnv...)
	}

	pr, pw := io.Pipe()
	cmd.Stdout = pw
	cmd.Stderr = pw

	if err := cmd.Start(); err != nil {
		_ = pw.Close()
		_ = pr.Close()
		return fmt.Errorf("docker compose %s start failed: %w", strings.Join(subArgs, " "), err)
	}

	var tailBuf []string
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		sc := bufio.NewScanner(pr)
		sc.Buffer(make([]byte, 16*1024), 512*1024)
		for sc.Scan() {
			line := sc.Text()
			if !isComposeLayerProgressLine(line) {
				if len(tailBuf) >= 30 {
					tailBuf = tailBuf[1:]
				}
				tailBuf = append(tailBuf, line)
			}
			if onLine != nil {
				onLine(line)
			}
		}
	}()

	waitErr := cmd.Wait()
	_ = pw.Close()
	wg.Wait()
	_ = pr.Close()
	if waitErr != nil {
		return fmt.Errorf("docker compose %s failed: %w (%s)", strings.Join(subArgs, " "), waitErr, strings.Join(tailBuf, " | "))
	}
	return nil
}

// ComposeConfigJSON runs `docker compose config --format json` to validate and normalize a Compose stack.
func (c *EngineClient) ComposeConfigJSON(ctx context.Context, project, composePath, envFile string) ([]byte, error) {
	bin, baseArgs, err := resolveComposeCommand()
	if err != nil {
		return nil, err
	}
	args := append([]string{}, baseArgs...)
	if strings.TrimSpace(project) != "" {
		args = append(args, "-p", project)
	}
	args = append(args, "-f", composePath)
	if strings.TrimSpace(envFile) != "" {
		if _, err := os.Stat(envFile); err == nil {
			args = append(args, "--env-file", envFile)
		}
	}
	args = append(args, "config", "--format", "json")
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process != nil && cmd.Process.Pid > 0 {
			return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		}
		return nil
	}
	cmd.WaitDelay = 3 * time.Second
	cmd.Env = append(os.Environ(), "DOCKER_HOST=unix://"+c.socketPath)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("docker compose config failed: %w (%s)", err, strings.TrimSpace(stderr.String()))
	}
	return stdout.Bytes(), nil
}

// CreateExec creates an interactive exec instance inside containerID.
func (c *EngineClient) CreateExec(ctx context.Context, containerID string, cmd []string, tty bool) (string, error) {
	if len(cmd) == 0 {
		cmd = []string{"/bin/sh"}
	}
	payload := map[string]any{
		"AttachStdin":  true,
		"AttachStdout": true,
		"AttachStderr": true,
		"Tty":          tty,
		"Cmd":          cmd,
	}
	rawBody, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://unix/containers/"+url.PathEscape(containerID)+"/exec", bytes.NewReader(rawBody))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := c.httpClient.Do(req)
	if err != nil {
		return "", err
	}
	defer func() { _ = res.Body.Close() }()
	raw, _ := io.ReadAll(io.LimitReader(res.Body, 16*1024))
	if res.StatusCode >= 400 {
		return "", fmt.Errorf("docker exec create failed (%d): %s", res.StatusCode, strings.TrimSpace(string(raw)))
	}
	var out struct {
		ID string `json:"Id"`
	}
	if err := json.Unmarshal(raw, &out); err != nil || out.ID == "" {
		return "", errors.New("docker exec create returned empty id")
	}
	return out.ID, nil
}

// StartExecHijack upgrades a raw Unix socket connection to Docker /exec/{id}/start for bidirectional PTY I/O.
func (c *EngineClient) StartExecHijack(ctx context.Context, execID string) (net.Conn, *bufio.Reader, error) {
	var d net.Dialer
	conn, err := d.DialContext(ctx, "unix", c.socketPath)
	if err != nil {
		return nil, nil, err
	}
	body := `{"Detach":false,"Tty":true}`
	reqStr := fmt.Sprintf(
		"POST /exec/%s/start HTTP/1.1\r\nHost: unix\r\nContent-Type: application/json\r\nConnection: Upgrade\r\nUpgrade: tcp\r\nContent-Length: %d\r\n\r\n%s",
		url.PathEscape(execID), len(body), body,
	)
	if _, err := io.WriteString(conn, reqStr); err != nil {
		_ = conn.Close()
		return nil, nil, err
	}
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, &http.Request{Method: http.MethodPost})
	if err != nil {
		_ = conn.Close()
		return nil, nil, err
	}
	if resp.StatusCode != http.StatusSwitchingProtocols && resp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		_ = conn.Close()
		return nil, nil, fmt.Errorf("docker exec start failed (%d): %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	return conn, br, nil
}

// ResizeExec resizes the TTY of a running exec instance.
func (c *EngineClient) ResizeExec(ctx context.Context, execID string, rows, cols int) error {
	if rows <= 0 || cols <= 0 {
		return nil
	}
	return c.postEmpty(ctx, fmt.Sprintf("/exec/%s/resize?h=%d&w=%d", url.PathEscape(execID), rows, cols))
}

func (c *EngineClient) postEmpty(ctx context.Context, path string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://unix"+path, nil)
	if err != nil {
		return err
	}
	res, err := c.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode >= 400 && res.StatusCode != http.StatusNotModified {
		raw, _ := io.ReadAll(io.LimitReader(res.Body, 8*1024))
		return fmt.Errorf("docker POST %s failed (%d): %s", path, res.StatusCode, strings.TrimSpace(string(raw)))
	}
	return nil
}
