// SPDX-License-Identifier: GPL-3.0-or-later

package docker

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestContainerInspectStatsLogsTopAndNetworks(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/containers/c1/json":
			_, _ = w.Write([]byte(`{"Id":"c1","Name":"/web","State":{"Status":"running","Running":true,"Pid":42},"Config":{"Image":"nginx:1.27","Labels":{"puqnas.scope":"user"}}}`))
		case r.Method == http.MethodPost && r.URL.Path == "/containers/c1/start":
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodPost && r.URL.Path == "/containers/c1/stop":
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodGet && r.URL.Path == "/containers/c1/stats":
			_, _ = w.Write([]byte(`{
				"cpu_stats":{"cpu_usage":{"total_usage":300000000,"percpu_usage":[150000000,150000000]},"system_cpu_usage":2000000000,"online_cpus":2},
				"precpu_stats":{"cpu_usage":{"total_usage":100000000},"system_cpu_usage":1000000000},
				"memory_stats":{"usage":104857600,"limit":1073741824,"stats":{"inactive_file":4857600}},
				"networks":{"eth0":{"rx_bytes":1024,"tx_bytes":2048}},
				"pids_stats":{"current":7}
			}`))
		case r.Method == http.MethodGet && r.URL.Path == "/containers/c1/top":
			_, _ = w.Write([]byte(`{"Titles":["PID","CMD"],"Processes":[["42","nginx"]]}`))
		case r.Method == http.MethodGet && r.URL.Path == "/containers/c1/logs":
			var buf bytes.Buffer
			msg := []byte("hello world\n")
			hdr := make([]byte, 8)
			hdr[0] = 1
			binary.BigEndian.PutUint32(hdr[4:8], uint32(len(msg)))
			buf.Write(hdr)
			buf.Write(msg)
			_, _ = w.Write(buf.Bytes())
		case r.Method == http.MethodGet && r.URL.Path == "/networks":
			_, _ = w.Write([]byte(`[{"Id":"n1","Name":"bridge","Driver":"bridge"}]`))
		case r.Method == http.MethodPost && r.URL.Path == "/networks/create":
			var body NetworkCreateRequest
			_ = json.NewDecoder(r.Body).Decode(&body)
			_, _ = w.Write([]byte(`{"Id":"net-new-1"}`))
		case r.Method == http.MethodDelete && r.URL.Path == "/networks/net-new-1":
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodPost && r.URL.Path == "/images/prune":
			_, _ = w.Write([]byte(`{"SpaceReclaimed":4096}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	client := &EngineClient{
		httpClient: &http.Client{
			Transport: rewriteHostTransport{targetURL: srv.URL, base: srv.Client().Transport},
		},
	}
	ctx := context.Background()

	ins, err := client.InspectContainer(ctx, "c1")
	if err != nil || ins.ID != "c1" || !ins.State.Running {
		t.Fatalf("InspectContainer: %+v, err=%v", ins, err)
	}
	if err := client.StartContainer(ctx, "c1"); err != nil {
		t.Fatalf("StartContainer: %v", err)
	}
	if err := client.StopContainer(ctx, "c1", 5); err != nil {
		t.Fatalf("StopContainer: %v", err)
	}
	st, err := client.ContainerStatsOnce(ctx, "c1")
	if err != nil || st.CPUPercent <= 0 || st.MemoryBytes != 100000000 || st.NetTxBytes != 2048 || st.PIDs != 7 {
		t.Fatalf("ContainerStatsOnce: %+v, err=%v", st, err)
	}
	top, err := client.ContainerTop(ctx, "c1")
	if err != nil || len(top.Processes) != 1 {
		t.Fatalf("ContainerTop: %+v, err=%v", top, err)
	}
	logs, err := client.ContainerLogs(ctx, "c1", 100, true, true, false)
	if err != nil || strings.TrimSpace(logs) != "hello world" {
		t.Fatalf("ContainerLogs: %q, err=%v", logs, err)
	}
	nets, err := client.ListNetworks(ctx)
	if err != nil || len(nets) != 1 || nets[0].Name != "bridge" {
		t.Fatalf("ListNetworks: %+v, err=%v", nets, err)
	}
	nid, err := client.CreateNetwork(ctx, NetworkCreateRequest{Name: "mynet", Driver: "bridge"})
	if err != nil || nid != "net-new-1" {
		t.Fatalf("CreateNetwork: %q, err=%v", nid, err)
	}
	if err := client.RemoveNetwork(ctx, nid); err != nil {
		t.Fatalf("RemoveNetwork: %v", err)
	}
	prune, err := client.PruneImages(ctx, true)
	if err != nil || prune.SpaceReclaimed != 4096 {
		t.Fatalf("PruneImages: %+v, err=%v", prune, err)
	}
}

func TestContainerPortBindingUnmarshalAndLayerFilter(t *testing.T) {
	raw := `{"Ports":{"8080/tcp":[{"HostIp":"0.0.0.0","HostPort":"8080"},{"HostIp":"::","HostPort":"8080"}]}}`
	var ns struct {
		Ports map[string][]ContainerPortBinding `json:"Ports"`
	}
	if err := json.Unmarshal([]byte(raw), &ns); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	bindings := ns.Ports["8080/tcp"]
	if len(bindings) != 2 || bindings[0].HostIP != "0.0.0.0" || bindings[0].HostPort != "8080" || bindings[1].HostIP != "::" || bindings[1].HostPort != "8080" {
		t.Fatalf("unexpected port bindings: %+v", bindings)
	}
	if !isComposeLayerProgressLine("49ec2dab01d9 Extracting [====> ] 89.13MB/129.4MB") {
		t.Fatal("expected Extracting line to match layer progress filter")
	}
	if isComposeLayerProgressLine("Error response from daemon: Conflict.") {
		t.Fatal("expected daemon error not to match layer progress filter")
	}
}
