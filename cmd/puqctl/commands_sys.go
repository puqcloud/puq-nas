// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"
	"time"
)

func cmdWhoami(c *apiClient, p *printer) error {
	var res map[string]any
	if err := c.doJSON(context.Background(), "GET", "/api/v1/auth/whoami", nil, &res); err != nil {
		return err
	}
	if p.jsonMode {
		return p.printJSON(res)
	}
	if p.quiet {
		fmt.Fprintln(p.out, strVal(res["username"]))
		return nil
	}
	fmt.Fprintf(p.out, "User: %s (uid=%v, role=%s, is_admin=%v, auth=%s, locked=%v)\n",
		strVal(res["username"]), res["uid"], strVal(res["role"]), res["is_admin"], strVal(res["auth_source"]), res["locked"])
	return nil
}

func cmdLogin(c *apiClient, p *printer, opts globalOptions, args []string) error {
	if opts.Host == "" {
		return errors.New("login is only needed for remote --host; local connections authenticate automatically via SO_PEERCRED")
	}
	username := "admin"
	password := ""
	for i := 0; i < len(args); i++ {
		switch {
		case (args[i] == "--user" || args[i] == "-u") && i+1 < len(args):
			i++
			username = args[i]
		case (args[i] == "--password" || args[i] == "-p") && i+1 < len(args):
			i++
			password = args[i]
		}
	}
	if password == "" {
		fmt.Fprintf(os.Stderr, "Password for %s@%s: ", username, opts.Host)
		rd := bufio.NewReader(os.Stdin)
		line, _ := rd.ReadString('\n')
		password = strings.TrimRight(line, "\r\n")
	}
	var res struct {
		Token    string `json:"token"`
		Username string `json:"username"`
		Role     string `json:"role"`
	}
	if err := c.doJSON(context.Background(), "POST", "/api/v1/auth/login", map[string]any{
		"username": username,
		"password": password,
	}, &res); err != nil {
		return err
	}
	if res.Token == "" {
		return errors.New("server did not return a session token")
	}
	if err := saveToken(res.Token); err != nil {
		return err
	}
	if p.jsonMode {
		return p.printJSON(map[string]any{"authenticated": true, "username": res.Username, "role": res.Role, "token_saved": tokenConfigPath()})
	}
	fmt.Fprintf(p.out, "Authenticated as %s (%s). Token saved to %s\n", res.Username, res.Role, tokenConfigPath())
	return nil
}

func cmdStatus(c *apiClient, p *printer) error {
	ctx := context.Background()
	var state map[string]any
	if err := c.doJSON(ctx, "GET", "/api/v1/system/state", nil, &state); err != nil {
		return err
	}
	var servicesResp struct {
		Services []map[string]any `json:"services"`
	}
	_ = c.doJSON(ctx, "GET", "/api/v1/services", nil, &servicesResp)
	var storageResp map[string]any
	_ = c.doJSON(ctx, "GET", "/api/v1/storage/overview", nil, &storageResp)
	var telResp map[string]any
	_ = c.doJSON(ctx, "GET", "/api/v1/system/telemetry", nil, &telResp)

	if p.jsonMode {
		return p.printJSON(map[string]any{
			"system":    state,
			"services":  servicesResp.Services,
			"storage":   storageResp,
			"telemetry": telResp,
		})
	}

	runningCount := 0
	for _, s := range servicesResp.Services {
		if strVal(s["state"]) == "running" {
			runningCount++
		}
	}
	fmt.Fprintf(p.out, "%s  %s  (OS %s, active=%s, pending=%s, stage=%v, md0_ro=%v)\n",
		p.bold(strVal(state["hostname"])),
		p.colorState(func() string {
			if boolVal(state["locked"]) {
				return "locked"
			}
			return "healthy"
		}()),
		strVal(state["os_version"]),
		strVal(state["active_slot"]),
		nonEmpty(strVal(state["pending_slot"]), "none"),
		state["stage"],
		state["md0_ro"],
	)
	if len(servicesResp.Services) > 0 {
		fmt.Fprintf(p.out, "Services: %d/%d running\n", runningCount, len(servicesResp.Services))
	}
	if storageResp != nil {
		fmt.Fprintf(p.out, "Storage:  %s (%s)\n",
			p.colorState(nonEmpty(strVal(storageResp["health_status"]), "unknown")),
			nonEmpty(strVal(storageResp["health_summary"]), "-"),
		)
	}
	if telResp != nil {
		fmt.Fprintf(p.out, "CPU/RAM:  CPU %.1f%% | RAM %s / %s\n",
			floatVal(telResp["cpu_percent"]),
			formatBytes(uint64(floatVal(telResp["mem_used_bytes"]))),
			formatBytes(uint64(floatVal(telResp["mem_total_bytes"]))),
		)
	}
	return nil
}

func cmdInfo(c *apiClient, p *printer) error {
	var info map[string]any
	if err := c.doJSON(context.Background(), "GET", "/api/v1/system/info", nil, &info); err != nil {
		return err
	}
	if p.jsonMode {
		return p.printJSON(info)
	}
	keys := []string{"hostname", "os_version", "kernel_release", "architecture", "cpu_model", "cpu_cores", "memory_total_bytes", "uptime_sec", "system_vendor", "system_product"}
	rows := make([][]string, 0, len(keys))
	for _, k := range keys {
		if v, ok := info[k]; ok {
			rows = append(rows, []string{k, fmt.Sprintf("%v", v)})
		}
	}
	p.printTable([]string{"FIELD", "VALUE"}, rows)
	return nil
}

func cmdService(c *apiClient, p *printer, opts globalOptions, args []string) error {
	if len(args) == 0 {
		args = []string{"list"}
	}
	ctx := context.Background()
	sub := args[0]
	switch sub {
	case "list", "ls":
		var resp struct {
			Services []map[string]any `json:"services"`
		}
		if err := c.doJSON(ctx, "GET", "/api/v1/services", nil, &resp); err != nil {
			return err
		}
		if p.jsonMode {
			return p.printJSON(resp.Services)
		}
		if p.quiet {
			for _, s := range resp.Services {
				fmt.Fprintln(p.out, strVal(s["id"]))
			}
			return nil
		}
		rows := make([][]string, 0, len(resp.Services))
		for _, s := range resp.Services {
			rss := uint64(floatVal(s["rss_bytes"]))
			rows = append(rows, []string{
				strVal(s["id"]),
				p.colorState(strVal(s["state"])),
				fmt.Sprintf("%v", s["stage"]),
				fmt.Sprintf("%v", s["pid"]),
				formatBytes(rss),
				fmt.Sprintf("%v", s["nice"]),
				nonEmpty(strVal(s["io_class"]), "-"),
				fmt.Sprintf("%v", s["oom_score_adj"]),
				strVal(s["name"]),
			})
		}
		p.printTable([]string{"ID", "STATE", "STAGE", "PID", "RSS", "NICE", "IO", "OOM", "NAME"}, rows)
		return nil
	case "status":
		if len(args) < 2 {
			return errors.New("usage: puqctl service status <id>")
		}
		var svc map[string]any
		if err := c.doJSON(ctx, "GET", "/api/v1/services/"+url.PathEscape(args[1]), nil, &svc); err != nil {
			return err
		}
		return p.printJSON(svc)
	case "start", "stop", "restart":
		if len(args) < 2 {
			return fmt.Errorf("usage: puqctl service %s <id>", sub)
		}
		path := fmt.Sprintf("/api/v1/services/%s/%s", url.PathEscape(args[1]), sub)
		if sub == "stop" && (opts.Yes || hasFlag(args[2:], "--force")) {
			path += "?force=true"
		}
		var out map[string]any
		if err := c.doJSON(ctx, "POST", path, map[string]any{}, &out); err != nil {
			return err
		}
		if p.jsonMode {
			return p.printJSON(out)
		}
		fmt.Fprintf(p.out, "Service %s: %s\n", args[1], sub)
		return nil
	case "logs":
		if len(args) < 2 {
			return errors.New("usage: puqctl service logs <id> [-n 100]")
		}
		limit := "100"
		for i := 2; i < len(args); i++ {
			if args[i] == "-n" && i+1 < len(args) {
				i++
				limit = args[i]
			}
		}
		var resp struct {
			Entries []map[string]any `json:"entries"`
		}
		if err := c.doJSON(ctx, "GET", fmt.Sprintf("/api/v1/services/%s/logs?limit=%s", url.PathEscape(args[1]), url.QueryEscape(limit)), nil, &resp); err != nil {
			return err
		}
		if p.jsonMode {
			return p.printJSON(resp.Entries)
		}
		for _, e := range resp.Entries {
			fmt.Fprintf(p.out, "%s [%s] %s\n", strVal(e["timestamp"]), strVal(e["level"]), strVal(e["message"]))
		}
		return nil
	default:
		return fmt.Errorf("unknown service subcommand %q", sub)
	}
}

func cmdUpdate(c *apiClient, p *printer, opts globalOptions, args []string) error {
	if len(args) == 0 {
		args = []string{"status"}
	}
	ctx := context.Background()
	switch args[0] {
	case "status":
		var st map[string]any
		if err := c.doJSON(ctx, "GET", "/api/v1/system/update/online", nil, &st); err != nil {
			return err
		}
		if p.jsonMode {
			return p.printJSON(st)
		}
		fmt.Fprintf(p.out, "Current: %s (slot=%s) | Pending: %s | Latest: %s\n",
			strVal(st["current_version"]), strVal(st["active_slot"]),
			nonEmpty(strVal(st["pending_version"]), "none"), nonEmpty(strVal(st["latest_version"]), "-"))
		return nil
	case "check":
		var st map[string]any
		if err := c.doJSON(ctx, "POST", "/api/v1/system/update/online/check", map[string]any{}, &st); err != nil {
			return err
		}
		return p.printJSON(st)
	case "clear-pending":
		var st map[string]any
		if err := c.doJSON(ctx, "DELETE", "/api/v1/system/update/pending", nil, &st); err != nil {
			return err
		}
		return p.printJSON(st)
	case "stage":
		if len(args) < 2 {
			return errors.New("usage: puqctl update stage <file.puqos>")
		}
		var out map[string]any
		if err := c.uploadFile(ctx, "/api/v1/system/update/apply", "image", args[1], nil, &out); err != nil {
			return err
		}
		return p.printJSON(out)
	default:
		return fmt.Errorf("unknown update subcommand %q", args[0])
	}
}

func cmdPower(c *apiClient, p *printer, opts globalOptions, args []string) error {
	if len(args) == 0 || (args[0] != "reboot" && args[0] != "shutdown") {
		return errors.New("usage: puqctl power <reboot|shutdown> [--yes] [--force]")
	}
	if !confirmAction(opts.Yes, "Confirm NAS "+args[0]) {
		return errors.New("aborted")
	}
	endpoint := "/api/v1/system/reboot"
	if args[0] == "shutdown" {
		endpoint = "/api/v1/system/poweroff"
	}
	force := hasFlag(args[1:], "--force")
	var out map[string]any
	if err := c.doJSON(context.Background(), "POST", endpoint, map[string]any{"force": force}, &out); err != nil {
		return err
	}
	return p.printJSON(out)
}

func cmdNetwork(c *apiClient, p *printer, opts globalOptions, args []string) error {
	if len(args) == 0 {
		args = []string{"status"}
	}
	ctx := context.Background()
	switch args[0] {
	case "status", "interfaces", "ls":
		var cfg map[string]any
		if err := c.doJSON(ctx, "GET", "/api/v1/system/network", nil, &cfg); err != nil {
			return err
		}
		if p.jsonMode {
			return p.printJSON(cfg)
		}
		ifaces, _ := cfg["interfaces"].([]any)
		rows := make([][]string, 0, len(ifaces))
		for _, item := range ifaces {
			m, _ := item.(map[string]any)
			rows = append(rows, []string{
				strVal(m["name"]),
				strVal(m["type"]),
				strVal(m["state"]),
				strVal(m["ipv4_mode"]),
				nonEmpty(strVal(m["ipv4_address"]), strVal(m["current_ipv4"])),
				strVal(m["mac"]),
			})
		}
		p.printTable([]string{"IFACE", "TYPE", "STATE", "MODE", "IPV4", "MAC"}, rows)
		return nil
	case "apply":
		filePath := flagValue(args[1:], "--file")
		if filePath == "" {
			return errors.New("usage: puqctl network apply --file <network.json>")
		}
		raw, err := os.ReadFile(filePath)
		if err != nil {
			return err
		}
		var out map[string]any
		if err := c.doJSON(ctx, "PUT", "/api/v1/system/network", raw, &out); err != nil {
			return err
		}
		var conf map[string]any
		_ = c.doJSON(ctx, "POST", "/api/v1/system/network/confirm", map[string]any{}, &conf)
		return p.printJSON(out)
	case "reset-dhcp":
		if len(args) < 2 {
			return errors.New("usage: puqctl network reset-dhcp <iface> [--yes]")
		}
		ifaceName := args[1]
		if !confirmAction(opts.Yes, "Reset interface "+ifaceName+" to DHCP and confirm immediately") {
			return errors.New("aborted")
		}
		var cfg map[string]any
		if err := c.doJSON(ctx, "GET", "/api/v1/system/network", nil, &cfg); err != nil {
			return err
		}
		ifaces, _ := cfg["interfaces"].([]any)
		found := false
		for _, item := range ifaces {
			if m, ok := item.(map[string]any); ok && strVal(m["name"]) == ifaceName {
				m["ipv4_mode"] = "dhcp"
				m["ipv4_address"] = ""
				m["ipv4_netmask"] = ""
				m["ipv4_gateway"] = ""
				found = true
				break
			}
		}
		if !found {
			return fmt.Errorf("interface %q not found", ifaceName)
		}
		var out map[string]any
		if err := c.doJSON(ctx, "PUT", "/api/v1/system/network", cfg, &out); err != nil {
			return err
		}
		var conf map[string]any
		_ = c.doJSON(ctx, "POST", "/api/v1/system/network/confirm", map[string]any{}, &conf)
		if p.jsonMode {
			return p.printJSON(out)
		}
		fmt.Fprintf(p.out, "Interface %s reset to DHCP and confirmed.\n", ifaceName)
		return nil
	default:
		return fmt.Errorf("unknown network subcommand %q", args[0])
	}
}

func cmdFirewall(c *apiClient, p *printer, args []string) error {
	if len(args) == 0 {
		args = []string{"status"}
	}
	ctx := context.Background()
	var sec map[string]any
	if err := c.doJSON(ctx, "GET", "/api/v1/system/security", nil, &sec); err != nil {
		return err
	}
	fw, _ := sec["firewall"].(map[string]any)
	switch args[0] {
	case "status", "list":
		if p.jsonMode {
			return p.printJSON(fw)
		}
		fmt.Fprintf(p.out, "Firewall enabled: %v | Default policy: %s\n", fw["enabled"], nonEmpty(strVal(fw["default_policy"]), "allow"))
		rules, _ := fw["rules"].([]any)
		rows := make([][]string, 0, len(rules))
		for _, r := range rules {
			m, _ := r.(map[string]any)
			rows = append(rows, []string{strVal(m["id"]), strVal(m["action"]), strVal(m["protocol"]), strVal(m["ports"]), strVal(m["source_ip"])})
		}
		p.printTable([]string{"ID", "ACTION", "PROTO", "PORTS", "SOURCE"}, rows)
		return nil
	case "enable", "disable":
		if fw == nil {
			fw = map[string]any{}
		}
		fw["enabled"] = args[0] == "enable"
		sec["firewall"] = fw
		var out map[string]any
		if err := c.doJSON(ctx, "PUT", "/api/v1/system/security", sec, &out); err != nil {
			return err
		}
		fmt.Fprintf(p.out, "Firewall %sd.\n", args[0])
		return nil
	default:
		return fmt.Errorf("unknown firewall subcommand %q", args[0])
	}
}

func cmdSSH(c *apiClient, p *printer, args []string) error {
	if len(args) < 2 || args[0] != "root-keys" {
		return errors.New("usage: puqctl ssh root-keys <list|add|remove> [args]")
	}
	ctx := context.Background()
	switch args[1] {
	case "list", "ls":
		var resp struct {
			Keys []map[string]any `json:"keys"`
		}
		if err := c.doJSON(ctx, "GET", "/api/v1/ssh/keys/root", nil, &resp); err != nil {
			return err
		}
		if p.jsonMode {
			return p.printJSON(resp.Keys)
		}
		rows := make([][]string, 0, len(resp.Keys))
		for _, k := range resp.Keys {
			rows = append(rows, []string{strVal(k["id"]), strVal(k["label"]), strVal(k["fingerprint"]), strVal(k["created_at"])})
		}
		p.printTable([]string{"ID", "LABEL", "FINGERPRINT", "CREATED"}, rows)
		return nil
	case "add":
		if len(args) < 3 {
			return errors.New("usage: puqctl ssh root-keys add <public-key> [--label name]")
		}
		var out map[string]any
		if err := c.doJSON(ctx, "POST", "/api/v1/ssh/keys/root", map[string]any{
			"public_key": args[2],
			"label":      flagValue(args[3:], "--label"),
		}, &out); err != nil {
			return err
		}
		return p.printJSON(out)
	case "remove", "rm", "delete":
		if len(args) < 3 {
			return errors.New("usage: puqctl ssh root-keys remove <id>")
		}
		var out map[string]any
		if err := c.doJSON(ctx, "DELETE", "/api/v1/ssh/keys/root/"+url.PathEscape(args[2]), nil, &out); err != nil {
			return err
		}
		return p.printJSON(out)
	default:
		return fmt.Errorf("unknown ssh root-keys subcommand %q", args[1])
	}
}

func cmdUser(c *apiClient, p *printer, opts globalOptions, args []string) error {
	if len(args) == 0 {
		args = []string{"list"}
	}
	ctx := context.Background()
	switch args[0] {
	case "list", "ls":
		var resp struct {
			Users []map[string]any `json:"users"`
		}
		if err := c.doJSON(ctx, "GET", "/api/v1/users", nil, &resp); err != nil {
			return err
		}
		if p.jsonMode {
			return p.printJSON(resp.Users)
		}
		if p.quiet {
			for _, u := range resp.Users {
				fmt.Fprintln(p.out, strVal(u["username"]))
			}
			return nil
		}
		rows := make([][]string, 0, len(resp.Users))
		for _, u := range resp.Users {
			rows = append(rows, []string{
				strVal(u["username"]),
				fmt.Sprintf("%v", u["uid"]),
				strVal(u["role"]),
				fmt.Sprintf("%v", u["disabled"]),
				strVal(u["email"]),
			})
		}
		p.printTable([]string{"USERNAME", "UID", "ROLE", "DISABLED", "EMAIL"}, rows)
		return nil
	case "delete", "rm":
		if len(args) < 2 {
			return errors.New("usage: puqctl user delete <username> [--yes]")
		}
		if !confirmAction(opts.Yes, "Delete user "+args[1]) {
			return errors.New("aborted")
		}
		return c.doJSON(ctx, "DELETE", "/api/v1/users/"+url.PathEscape(args[1]), nil, nil)
	case "ssh-keys":
		if len(args) < 2 {
			return errors.New("usage: puqctl user ssh-keys <username>")
		}
		var resp map[string]any
		if err := c.doJSON(ctx, "GET", "/api/v1/users/"+url.PathEscape(args[1])+"/ssh-keys", nil, &resp); err != nil {
			return err
		}
		return p.printJSON(resp)
	default:
		return fmt.Errorf("unknown user subcommand %q", args[0])
	}
}

func cmdGroup(c *apiClient, p *printer) error {
	var resp struct {
		Groups []map[string]any `json:"groups"`
	}
	if err := c.doJSON(context.Background(), "GET", "/api/v1/groups", nil, &resp); err != nil {
		return err
	}
	if p.jsonMode {
		return p.printJSON(resp.Groups)
	}
	rows := make([][]string, 0, len(resp.Groups))
	for _, g := range resp.Groups {
		rows = append(rows, []string{strVal(g["name"]), fmt.Sprintf("%v", g["gid"]), strVal(g["description"])})
	}
	p.printTable([]string{"NAME", "GID", "DESCRIPTION"}, rows)
	return nil
}

func cmdJob(c *apiClient, p *printer, opts globalOptions, args []string) error {
	if len(args) == 0 {
		args = []string{"list"}
	}
	ctx := context.Background()
	switch args[0] {
	case "list", "ls":
		var resp struct {
			Jobs []map[string]any `json:"jobs"`
		}
		if err := c.doJSON(ctx, "GET", "/api/v1/jobs", nil, &resp); err != nil {
			return err
		}
		if p.jsonMode {
			return p.printJSON(resp.Jobs)
		}
		rows := make([][]string, 0, len(resp.Jobs))
		for _, j := range resp.Jobs {
			rows = append(rows, []string{strVal(j["id"]), strVal(j["type"]), strVal(j["target"]), p.colorState(strVal(j["state"])), fmt.Sprintf("%v%%", j["progress"])})
		}
		p.printTable([]string{"ID", "TYPE", "TARGET", "STATE", "PROGRESS"}, rows)
		return nil
	case "status":
		if len(args) < 2 {
			return errors.New("usage: puqctl job status <id>")
		}
		var j map[string]any
		if err := c.doJSON(ctx, "GET", "/api/v1/jobs/"+url.PathEscape(args[1]), nil, &j); err != nil {
			return err
		}
		return p.printJSON(j)
	case "cancel":
		if len(args) < 2 {
			return errors.New("usage: puqctl job cancel <id>")
		}
		return c.doJSON(ctx, "POST", "/api/v1/jobs/"+url.PathEscape(args[1])+"/cancel", map[string]any{}, nil)
	case "run":
		if len(args) < 2 {
			return errors.New("usage: puqctl job run <task-id>")
		}
		var out map[string]any
		if err := c.doJSON(ctx, "POST", "/api/v1/jobs/tasks/"+url.PathEscape(args[1])+"/run", map[string]any{}, &out); err != nil {
			return err
		}
		return p.printJSON(out)
	case "watch":
		if len(args) < 2 {
			return errors.New("usage: puqctl job watch <id>")
		}
		return watchJobProgress(c, p, args[1])
	default:
		return fmt.Errorf("unknown job subcommand %q", args[0])
	}
}

func cmdLogs(c *apiClient, p *printer, args []string) error {
	if len(args) > 0 && args[0] == "tail" {
		args = args[1:]
	}
	cat := flagValue(args, "--category")
	lvl := flagValue(args, "--level")
	limit := nonEmpty(flagValue(args, "-n"), "50")
	follow := hasFlag(args, "-f") || hasFlag(args, "--follow")
	ctx := context.Background()

	fetchAndPrint := func(seen map[string]bool) error {
		q := url.Values{}
		q.Set("limit", limit)
		if cat != "" {
			q.Set("category", cat)
		}
		if lvl != "" {
			q.Set("level", lvl)
		}
		var resp struct {
			Entries []map[string]any `json:"entries"`
		}
		if err := c.doJSON(ctx, "GET", "/api/v1/logs/entries?"+q.Encode(), nil, &resp); err != nil {
			return err
		}
		if p.jsonMode && !follow {
			return p.printJSON(resp.Entries)
		}
		for _, e := range resp.Entries {
			line := fmt.Sprintf("%s [%s/%s] %s", strVal(e["timestamp"]), strVal(e["category"]), strVal(e["level"]), strVal(e["message"]))
			key := line + strVal(e["id"])
			if seen != nil {
				if seen[key] {
					continue
				}
				seen[key] = true
			}
			if p.jsonMode {
				raw, _ := json.Marshal(e)
				fmt.Fprintln(p.out, string(raw))
			} else {
				fmt.Fprintln(p.out, line)
			}
		}
		return nil
	}

	if !follow {
		return fetchAndPrint(nil)
	}
	seen := map[string]bool{}
	for {
		if err := fetchAndPrint(seen); err != nil {
			return err
		}
		time.Sleep(2 * time.Second)
	}
}

func strVal(v any) string {
	if v == nil {
		return ""
	}
	return fmt.Sprintf("%v", v)
}

func boolVal(v any) bool {
	b, _ := v.(bool)
	return b
}

func floatVal(v any) float64 {
	f, _ := v.(float64)
	return f
}

func nonEmpty(s, fallback string) string {
	if strings.TrimSpace(s) == "" {
		return fallback
	}
	return s
}

func hasFlag(args []string, flag string) bool {
	for _, a := range args {
		if a == flag {
			return true
		}
	}
	return false
}

func flagValue(args []string, flag string) string {
	for i := 0; i < len(args); i++ {
		if args[i] == flag && i+1 < len(args) {
			return args[i+1]
		}
		if strings.HasPrefix(args[i], flag+"=") {
			return strings.TrimPrefix(args[i], flag+"=")
		}
	}
	return ""
}
