// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"time"
)

func cmdVM(c *apiClient, p *printer, opts globalOptions, args []string) error {
	if len(args) == 0 {
		args = []string{"list"}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	switch args[0] {
	case "list", "ls":
		var resp struct {
			VMs []map[string]any `json:"vms"`
		}
		if err := c.doJSON(ctx, "GET", "/api/v1/vms", nil, &resp); err != nil {
			return err
		}
		if opts.JSON {
			return p.printJSON(resp.VMs)
		}
		if opts.Quiet {
			for _, vm := range resp.VMs {
				cfg, _ := vm["config"].(map[string]any)
				fmt.Fprintln(p.out, strVal(cfg["uuid"]))
			}
			return nil
		}
		rows := make([][]string, 0, len(resp.VMs))
		for _, vm := range resp.VMs {
			cfg, _ := vm["config"].(map[string]any)
			hw, _ := cfg["hardware"].(map[string]any)
			sockets := int(floatVal(hw["sockets"]))
			cores := int(floatVal(hw["cores"]))
			vcpus := sockets * cores
			if vcpus < 1 {
				vcpus = 1
			}
			rows = append(rows, []string{
				strVal(cfg["name"]),
				p.colorState(strVal(vm["status"])),
				fmt.Sprintf("%d", vcpus),
				fmt.Sprintf("%d MB", int(floatVal(hw["memory_mb"]))),
				strVal(cfg["storage_id"]),
				strVal(cfg["uuid"]),
			})
		}
		p.printTable([]string{"NAME", "STATUS", "VCPU", "MEMORY", "STORAGE", "UUID"}, rows)
		return nil

	case "info", "status":
		if len(args) < 2 {
			return errors.New("usage: puqctl vm info <uuid>")
		}
		var out map[string]any
		if err := c.doJSON(ctx, "GET", "/api/v1/vms/"+url.PathEscape(args[1]), nil, &out); err != nil {
			return err
		}
		return p.printJSON(out)

	case "start", "shutdown", "stop", "reboot":
		if len(args) < 2 {
			return fmt.Errorf("usage: puqctl vm %s <uuid>", args[0])
		}
		var out map[string]any
		path := fmt.Sprintf("/api/v1/vms/%s/%s", url.PathEscape(args[1]), args[0])
		if err := c.doJSON(ctx, "POST", path, map[string]any{}, &out); err != nil {
			return err
		}
		if opts.JSON {
			return p.printJSON(out)
		}
		fmt.Fprintf(p.out, "vm %s: %s\n", args[1], args[0])
		return nil

	default:
		return fmt.Errorf("unknown vm subcommand %q (expected: list, info, start, shutdown, stop, reboot)", args[0])
	}
}
