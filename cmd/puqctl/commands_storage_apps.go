// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"strings"
	"time"
)

func cmdDisk(c *apiClient, p *printer, opts globalOptions, args []string) error {
	if len(args) == 0 {
		args = []string{"list"}
	}
	ctx := context.Background()
	switch args[0] {
	case "list", "ls":
		var ov struct {
			Disks []map[string]any `json:"disks"`
		}
		if err := c.doJSON(ctx, "GET", "/api/v1/storage/overview", nil, &ov); err != nil {
			return err
		}
		if p.jsonMode {
			return p.printJSON(ov.Disks)
		}
		if p.quiet {
			for _, d := range ov.Disks {
				fmt.Fprintln(p.out, strVal(d["name"]))
			}
			return nil
		}
		rows := make([][]string, 0, len(ov.Disks))
		for _, d := range ov.Disks {
			rows = append(rows, []string{
				strVal(d["name"]),
				strVal(d["model"]),
				formatBytes(uint64(floatVal(d["size_bytes"]))),
				strVal(d["media_type"]),
				strVal(d["allocation_role"]),
				p.colorState(strVal(d["status"])),
			})
		}
		p.printTable([]string{"DEV", "MODEL", "SIZE", "TYPE", "ROLE", "STATUS"}, rows)
		return nil
	case "smart":
		if len(args) < 2 {
			return errors.New("usage: puqctl disk smart <dev>")
		}
		var out map[string]any
		if err := c.doJSON(ctx, "GET", "/api/v1/storage/disks/"+url.PathEscape(args[1])+"/smart", nil, &out); err != nil {
			return err
		}
		return p.printJSON(out)
	case "locate":
		if len(args) < 2 {
			return errors.New("usage: puqctl disk locate <dev>")
		}
		var out map[string]any
		if err := c.doJSON(ctx, "POST", "/api/v1/storage/disks/"+url.PathEscape(args[1])+"/locate", map[string]any{"seconds": 15}, &out); err != nil {
			return err
		}
		return p.printJSON(out)
	case "benchmark":
		if len(args) < 2 {
			return errors.New("usage: puqctl disk benchmark <dev>")
		}
		var out map[string]any
		if err := c.doJSON(ctx, "POST", "/api/v1/storage/disks/"+url.PathEscape(args[1])+"/benchmark", map[string]any{}, &out); err != nil {
			return err
		}
		return p.printJSON(out)
	case "wipe":
		if len(args) < 2 {
			return errors.New("usage: puqctl disk wipe <dev> [--yes]")
		}
		if !confirmAction(opts.Yes, "ERASE ALL DATA on disk "+args[1]) {
			return errors.New("aborted")
		}
		var out map[string]any
		if err := c.doJSON(ctx, "POST", "/api/v1/storage/disks/"+url.PathEscape(args[1])+"/secure-erase", map[string]any{"confirm": "ERASE"}, &out); err != nil {
			return err
		}
		return p.printJSON(out)
	default:
		return fmt.Errorf("unknown disk subcommand %q", args[0])
	}
}

func cmdPool(c *apiClient, p *printer, opts globalOptions, args []string) error {
	if len(args) == 0 {
		args = []string{"list"}
	}
	ctx := context.Background()
	switch args[0] {
	case "list", "ls":
		var ov struct {
			Pools []map[string]any `json:"pools"`
		}
		if err := c.doJSON(ctx, "GET", "/api/v1/storage/overview", nil, &ov); err != nil {
			return err
		}
		if p.jsonMode {
			return p.printJSON(ov.Pools)
		}
		if p.quiet {
			for _, pl := range ov.Pools {
				fmt.Fprintln(p.out, strVal(pl["id"]))
			}
			return nil
		}
		rows := make([][]string, 0, len(ov.Pools))
		for _, pl := range ov.Pools {
			rows = append(rows, []string{
				strVal(pl["id"]),
				strVal(pl["name"]),
				strVal(pl["raid_type"]),
				p.colorState(strVal(pl["health_status"])),
				formatBytes(uint64(floatVal(pl["vg_total_bytes"]))),
				formatBytes(uint64(floatVal(pl["vg_free_bytes"]))),
			})
		}
		p.printTable([]string{"ID", "NAME", "RAID", "HEALTH", "TOTAL", "FREE"}, rows)
		return nil
	case "status":
		if len(args) < 2 {
			return errors.New("usage: puqctl pool status <id>")
		}
		var ov struct {
			Pools []map[string]any `json:"pools"`
		}
		if err := c.doJSON(ctx, "GET", "/api/v1/storage/overview", nil, &ov); err != nil {
			return err
		}
		for _, pl := range ov.Pools {
			if strVal(pl["id"]) == args[1] || strVal(pl["name"]) == args[1] {
				return p.printJSON(pl)
			}
		}
		return fmt.Errorf("pool %q not found", args[1])
	case "scrub":
		if len(args) < 2 {
			return errors.New("usage: puqctl pool scrub <id>")
		}
		var out map[string]any
		if err := c.doJSON(ctx, "POST", "/api/v1/storage/pools/"+url.PathEscape(args[1])+"/scrub", map[string]any{}, &out); err != nil {
			return err
		}
		return p.printJSON(out)
	case "repair":
		if len(args) < 3 {
			return errors.New("usage: puqctl pool repair <id> <disk...>")
		}
		var out map[string]any
		if err := c.doJSON(ctx, "POST", "/api/v1/storage/pools/"+url.PathEscape(args[1])+"/repair", map[string]any{"target_disks": args[2:]}, &out); err != nil {
			return err
		}
		return p.printJSON(out)
	default:
		return fmt.Errorf("unknown pool subcommand %q", args[0])
	}
}

func cmdVolume(c *apiClient, p *printer, opts globalOptions, args []string) error {
	if len(args) == 0 {
		args = []string{"list"}
	}
	ctx := context.Background()
	switch args[0] {
	case "list", "ls":
		var ov struct {
			Volumes []map[string]any `json:"volumes"`
		}
		if err := c.doJSON(ctx, "GET", "/api/v1/storage/overview", nil, &ov); err != nil {
			return err
		}
		if p.jsonMode {
			return p.printJSON(ov.Volumes)
		}
		if p.quiet {
			for _, v := range ov.Volumes {
				fmt.Fprintln(p.out, strVal(v["id"]))
			}
			return nil
		}
		rows := make([][]string, 0, len(ov.Volumes))
		for _, v := range ov.Volumes {
			rows = append(rows, []string{
				strVal(v["id"]),
				strVal(v["name"]),
				strVal(v["pool_id"]),
				p.colorState(strVal(v["state"])),
				formatBytes(uint64(floatVal(v["used_bytes"]))),
				formatBytes(uint64(floatVal(v["total_bytes"]))),
				strVal(v["mount_path"]),
			})
		}
		p.printTable([]string{"ID", "NAME", "POOL", "STATE", "USED", "TOTAL", "MOUNT"}, rows)
		return nil
	case "status":
		if len(args) < 2 {
			return errors.New("usage: puqctl volume status <id>")
		}
		var ov struct {
			Volumes []map[string]any `json:"volumes"`
		}
		if err := c.doJSON(ctx, "GET", "/api/v1/storage/overview", nil, &ov); err != nil {
			return err
		}
		for _, v := range ov.Volumes {
			if strVal(v["id"]) == args[1] || strVal(v["name"]) == args[1] {
				return p.printJSON(v)
			}
		}
		return fmt.Errorf("volume %q not found", args[1])
	case "usage":
		if len(args) < 2 {
			return errors.New("usage: puqctl volume usage <id>")
		}
		var out map[string]any
		if err := c.doJSON(ctx, "GET", "/api/v1/storage/volumes/"+url.PathEscape(args[1])+"/usage", nil, &out); err != nil {
			return err
		}
		return p.printJSON(out)
	case "balance", "defrag", "scrub", "benchmark":
		if len(args) < 2 {
			return fmt.Errorf("usage: puqctl volume %s <id>", args[0])
		}
		var out map[string]any
		if err := c.doJSON(ctx, "POST", fmt.Sprintf("/api/v1/storage/volumes/%s/%s", url.PathEscape(args[1]), args[0]), map[string]any{}, &out); err != nil {
			return err
		}
		return p.printJSON(out)
	case "dedup":
		if len(args) < 2 {
			return errors.New("usage: puqctl volume dedup <id> [--watch]")
		}
		var out map[string]any
		if err := c.doJSON(ctx, "POST", fmt.Sprintf("/api/v1/storage/volumes/%s/dedup", url.PathEscape(args[1])), map[string]any{}, &out); err != nil {
			return err
		}
		if !opts.Watch {
			return p.printJSON(out)
		}
		return watchDedupProgress(c, p, args[1])
	default:
		return fmt.Errorf("unknown volume subcommand %q", args[0])
	}
}

func cmdShare(c *apiClient, p *printer, opts globalOptions, args []string) error {
	if len(args) == 0 {
		args = []string{"list"}
	}
	ctx := context.Background()
	switch args[0] {
	case "list", "ls":
		var resp struct {
			Folders []map[string]any `json:"folders"`
		}
		if err := c.doJSON(ctx, "GET", "/api/v1/storage/shared-folders", nil, &resp); err != nil {
			return err
		}
		if p.jsonMode {
			return p.printJSON(resp.Folders)
		}
		rows := make([][]string, 0, len(resp.Folders))
		for _, f := range resp.Folders {
			rows = append(rows, []string{strVal(f["id"]), strVal(f["name"]), strVal(f["volume_id"]), strVal(f["mount_path"])})
		}
		p.printTable([]string{"ID", "NAME", "VOLUME", "PATH"}, rows)
		return nil
	case "create":
		if len(args) < 2 {
			return errors.New("usage: puqctl share create <name> --volume <volume_id>")
		}
		volID := flagValue(args[2:], "--volume")
		if volID == "" {
			return errors.New("--volume <volume_id> is required")
		}
		var out map[string]any
		if err := c.doJSON(ctx, "POST", "/api/v1/storage/shared-folders", map[string]any{
			"name":      args[1],
			"volume_id": volID,
		}, &out); err != nil {
			return err
		}
		return p.printJSON(out)
	case "delete", "rm":
		if len(args) < 2 {
			return errors.New("usage: puqctl share delete <id> [--yes]")
		}
		if !confirmAction(opts.Yes, "Delete shared folder "+args[1]) {
			return errors.New("aborted")
		}
		return c.doJSON(ctx, "DELETE", "/api/v1/storage/shared-folders/"+url.PathEscape(args[1]), nil, nil)
	default:
		return fmt.Errorf("unknown share subcommand %q", args[0])
	}
}

func cmdApp(c *apiClient, p *printer, opts globalOptions, args []string) error {
	if len(args) == 0 {
		args = []string{"list"}
	}
	ctx := context.Background()
	switch args[0] {
	case "list", "ls":
		var resp struct {
			Apps []map[string]any `json:"apps"`
		}
		if err := c.doJSON(ctx, "GET", "/api/v1/apps", nil, &resp); err != nil {
			return err
		}
		if p.jsonMode {
			return p.printJSON(resp.Apps)
		}
		if p.quiet {
			for _, a := range resp.Apps {
				fmt.Fprintln(p.out, strVal(a["id"]))
			}
			return nil
		}
		rows := make([][]string, 0, len(resp.Apps))
		for _, a := range resp.Apps {
			rows = append(rows, []string{
				strVal(a["id"]),
				strVal(a["version"]),
				p.colorState(strVal(a["status"])),
				p.colorState(strVal(a["health"])),
				nonEmpty(strVal(a["source"]), "-"),
				strVal(a["name"]),
			})
		}
		p.printTable([]string{"ID", "VERSION", "STATUS", "HEALTH", "SOURCE", "NAME"}, rows)
		return nil
	case "catalog":
		path := "/api/v1/apps/catalog"
		if hasFlag(args[1:], "--refresh") {
			path += "?refresh=1"
		}
		var resp struct {
			Packages []map[string]any `json:"packages"`
		}
		if err := c.doJSON(ctx, "GET", path, nil, &resp); err != nil {
			return err
		}
		if p.jsonMode {
			return p.printJSON(resp.Packages)
		}
		rows := make([][]string, 0, len(resp.Packages))
		for _, pk := range resp.Packages {
			rows = append(rows, []string{
				strVal(pk["id"]),
				strVal(pk["version"]),
				strVal(pk["category"]),
				fmt.Sprintf("%v", pk["installed"]),
				fmt.Sprintf("%v", pk["update_available"]),
				strVal(pk["source"]),
			})
		}
		p.printTable([]string{"ID", "VERSION", "CATEGORY", "INSTALLED", "UPDATE", "SOURCE"}, rows)
		return nil
	case "install":
		if len(args) < 2 {
			return errors.New("usage: puqctl app install <id|file.puqapp> [--watch] [--accept-eula]")
		}
		target := args[1]
		acceptEULA := hasFlag(args[2:], "--accept-eula")
		var out map[string]any
		var stopWatch func()
		if _, statErr := os.Stat(target); statErr == nil {
			reqOpts, _ := json.Marshal(map[string]any{"accept_eula": acceptEULA})
			if err := c.uploadFile(ctx, "/api/v1/apps/install", "package", target, map[string]string{"options": string(reqOpts)}, &out); err != nil {
				return err
			}
		} else {
			if opts.Watch {
				stopWatch = startAppOpWatch(c, p, target)
			}
			err := c.doJSON(ctx, "POST", "/api/v1/apps/install", map[string]any{
				"catalog_id":  target,
				"accept_eula": acceptEULA,
			}, &out)
			if stopWatch != nil {
				stopWatch()
			}
			if err != nil {
				return err
			}
		}
		return p.printJSON(out)
	case "update":
		acceptEULA := hasFlag(args[1:], "--accept-eula")
		if hasFlag(args[1:], "--all") || len(args) == 1 {
			var out map[string]any
			if err := c.doJSON(ctx, "POST", "/api/v1/apps/update-all", map[string]any{"accept_eula": acceptEULA}, &out); err != nil {
				return err
			}
			return p.printJSON(out)
		}
		var stopWatch func()
		if opts.Watch {
			stopWatch = startAppOpWatch(c, p, args[1])
		}
		var out map[string]any
		err := c.doJSON(ctx, "POST", "/api/v1/apps/"+url.PathEscape(args[1])+"/update", map[string]any{"accept_eula": acceptEULA}, &out)
		if stopWatch != nil {
			stopWatch()
		}
		if err != nil {
			return err
		}
		return p.printJSON(out)
	case "start", "stop", "restart", "repair":
		if len(args) < 2 {
			return fmt.Errorf("usage: puqctl app %s <id>", args[0])
		}
		var out map[string]any
		if err := c.doJSON(ctx, "POST", fmt.Sprintf("/api/v1/apps/%s/%s", url.PathEscape(args[1]), args[0]), map[string]any{}, &out); err != nil {
			return err
		}
		return p.printJSON(out)
	case "uninstall", "rm":
		if len(args) < 2 {
			return errors.New("usage: puqctl app uninstall <id> [--yes]")
		}
		if !confirmAction(opts.Yes, "Uninstall app "+args[1]) {
			return errors.New("aborted")
		}
		var out map[string]any
		if err := c.doJSON(ctx, "DELETE", "/api/v1/apps/"+url.PathEscape(args[1]), nil, &out); err != nil {
			return err
		}
		return p.printJSON(out)
	default:
		return fmt.Errorf("unknown app subcommand %q", args[0])
	}
}

func startAppOpWatch(c *apiClient, p *printer, appID string) func() {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = c.streamSSE(ctx, "/api/v1/events", func(evt sseEvent) error {
			if evt.Type != "apps.progress" {
				return nil
			}
			var op struct {
				AppID   string `json:"app_id"`
				State   string `json:"state"`
				Message string `json:"message"`
				Percent int    `json:"percent"`
			}
			if json.Unmarshal(evt.Payload, &op) == nil && op.AppID == appID {
				renderProgressBar(p.err, op.Percent, op.Message)
				if op.State != "running" {
					fmt.Fprintln(p.err)
					return io.EOF
				}
			}
			return nil
		})
	}()
	return func() {
		cancel()
		<-done
	}
}

func watchJobProgress(c *apiClient, p *printer, jobID string) error {
	for {
		var j map[string]any
		if err := c.doJSON(context.Background(), "GET", "/api/v1/jobs/"+url.PathEscape(jobID), nil, &j); err != nil {
			return err
		}
		pct := int(floatVal(j["progress"]))
		state := strVal(j["state"])
		renderProgressBar(p.err, pct, state)
		if state != "running" && state != "queued" && state != "pending" {
			fmt.Fprintln(p.err)
			return p.printJSON(j)
		}
		time.Sleep(1 * time.Second)
	}
}

func watchDedupProgress(c *apiClient, p *printer, volID string) error {
	for {
		var rep map[string]any
		if err := c.doJSON(context.Background(), "GET", "/api/v1/storage/volumes/"+url.PathEscape(volID)+"/dedup", nil, &rep); err != nil {
			return err
		}
		pct := int(floatVal(rep["percent"]))
		state := strVal(rep["state"])
		renderProgressBar(p.err, pct, state+" "+strVal(rep["phase"]))
		if state != "running" {
			fmt.Fprintln(p.err)
			return p.printJSON(rep)
		}
		time.Sleep(1 * time.Second)
	}
}

func renderProgressBar(w io.Writer, pct int, msg string) {
	if pct < 0 {
		pct = 0
	}
	if pct > 100 {
		pct = 100
	}
	width := 24
	filled := (pct * width) / 100
	bar := strings.Repeat("█", filled) + strings.Repeat("░", width-filled)
	fmt.Fprintf(w, "\r[%s] %3d%% %s", bar, pct, msg)
}
