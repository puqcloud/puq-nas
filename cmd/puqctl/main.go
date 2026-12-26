// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/puqcloud/puq-nas/internal/version"
)

type globalOptions struct {
	Host     string
	Token    string
	Sock     string
	Insecure bool
	JSON     bool
	Quiet    bool
	Watch    bool
	Yes      bool
	NoColor  bool
}

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	opts, rest, showVer, err := parseGlobalFlags(args)
	if err != nil {
		fmt.Fprintf(stderr, "puqctl: %v\n", err)
		return 2
	}
	if showVer {
		info := version.Current()
		fmt.Fprintf(stdout, "puqctl os=%s commit=%s date=%s\n", info.OSVersion, info.Commit, info.BuildDate)
		return 0
	}
	if len(rest) == 0 || rest[0] == "help" || rest[0] == "-h" || rest[0] == "--help" {
		printUsage(stdout)
		return 0
	}

	sub := rest[0]
	subArgs := rest[1:]

	if sub == "completion" {
		return cmdCompletion(subArgs, stdout, stderr)
	}

	client := newClient(opts)
	out := newPrinter(opts, stdout, stderr)

	if sub == "__complete" {
		return cmdDynamicComplete(client, subArgs, stdout)
	}

	var cmdErr error
	switch sub {
	case "api":
		cmdErr = cmdAPI(client, out, subArgs)
	case "login":
		cmdErr = cmdLogin(client, out, opts, subArgs)
	case "whoami":
		cmdErr = cmdWhoami(client, out)
	case "status":
		cmdErr = cmdStatus(client, out)
	case "info":
		cmdErr = cmdInfo(client, out)
	case "service", "services", "svc":
		cmdErr = cmdService(client, out, opts, subArgs)
	case "update":
		cmdErr = cmdUpdate(client, out, opts, subArgs)
	case "power":
		cmdErr = cmdPower(client, out, opts, subArgs)
	case "disk", "disks":
		cmdErr = cmdDisk(client, out, opts, subArgs)
	case "pool", "pools":
		cmdErr = cmdPool(client, out, opts, subArgs)
	case "volume", "volumes", "vol":
		cmdErr = cmdVolume(client, out, opts, subArgs)
	case "share", "shares":
		cmdErr = cmdShare(client, out, opts, subArgs)
	case "user", "users":
		cmdErr = cmdUser(client, out, opts, subArgs)
	case "group", "groups":
		cmdErr = cmdGroup(client, out)
	case "network", "net":
		cmdErr = cmdNetwork(client, out, opts, subArgs)
	case "firewall", "fw":
		cmdErr = cmdFirewall(client, out, subArgs)
	case "ssh":
		cmdErr = cmdSSH(client, out, subArgs)
	case "app", "apps":
		cmdErr = cmdApp(client, out, opts, subArgs)
	case "vm", "vms":
		cmdErr = cmdVM(client, out, opts, subArgs)
	case "job", "jobs":
		cmdErr = cmdJob(client, out, opts, subArgs)
	case "logs", "log":
		cmdErr = cmdLogs(client, out, subArgs)
	case "tui":
		cmdErr = cmdTUI(client, opts, subArgs, stdout, stderr)
	default:
		fmt.Fprintf(stderr, "puqctl: unknown command %q (run 'puqctl help')\n", sub)
		return 2
	}

	if cmdErr != nil {
		fmt.Fprintf(stderr, "error: %v\n", cmdErr)
		return 1
	}
	return 0
}

func parseGlobalFlags(args []string) (globalOptions, []string, bool, error) {
	opts := globalOptions{
		Host:  strings.TrimSpace(os.Getenv("PUQCTL_HOST")),
		Token: strings.TrimSpace(os.Getenv("PUQCTL_TOKEN")),
		Sock:  strings.TrimSpace(os.Getenv("PUQCTL_SOCK")),
	}
	if opts.Sock == "" {
		opts.Sock = defaultCLISocket
	}
	if os.Getenv("NO_COLOR") != "" {
		opts.NoColor = true
	}

	var rest []string
	var showVer bool
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			rest = append(rest, args[i+1:]...)
			break
		}
		switch {
		case a == "--version" || a == "-V":
			showVer = true
		case a == "--json":
			opts.JSON = true
		case a == "-o" && i+1 < len(args):
			i++
			if strings.EqualFold(args[i], "json") {
				opts.JSON = true
			} else {
				return opts, nil, false, fmt.Errorf("unsupported output format %q", args[i])
			}
		case strings.HasPrefix(a, "--output="):
			if strings.EqualFold(strings.TrimPrefix(a, "--output="), "json") {
				opts.JSON = true
			}
		case a == "--quiet" || a == "-q":
			opts.Quiet = true
		case a == "--watch" || a == "-w":
			opts.Watch = true
		case a == "--yes" || a == "-y":
			opts.Yes = true
		case a == "--no-color":
			opts.NoColor = true
		case a == "--insecure" || a == "-k":
			opts.Insecure = true
		case a == "--host" && i+1 < len(args):
			i++
			opts.Host = strings.TrimSpace(args[i])
		case strings.HasPrefix(a, "--host="):
			opts.Host = strings.TrimSpace(strings.TrimPrefix(a, "--host="))
		case a == "--token" && i+1 < len(args):
			i++
			opts.Token = strings.TrimSpace(args[i])
		case strings.HasPrefix(a, "--token="):
			opts.Token = strings.TrimSpace(strings.TrimPrefix(a, "--token="))
		case a == "--sock" && i+1 < len(args):
			i++
			opts.Sock = strings.TrimSpace(args[i])
		case strings.HasPrefix(a, "--sock="):
			opts.Sock = strings.TrimSpace(strings.TrimPrefix(a, "--sock="))
		default:
			rest = append(rest, a)
		}
	}
	return opts, rest, showVer, nil
}

func printUsage(w io.Writer) {
	fmt.Fprint(w, `puqctl - PUQ-NAS management console & TUI (PUQ Software)

Usage:
  puqctl [global flags] <command> [subcommand] [args]

Global Flags:
  --json, -o json       Output strict JSON
  --quiet, -q           Output IDs/names only
  --watch, -w           Watch live SSE progress for long operations
  --yes, -y             Skip confirmation prompts
  --no-color            Disable ANSI colors
  --host <url>          Remote NAS HTTPS URL (e.g. https://192.168.1.10:3035)
  --token <tok>         API session token (or PUQCTL_TOKEN)
  --insecure, -k        Skip TLS certificate verification on remote host
  --sock <path>         Local CLI socket (default /run/puqnas/puqctl.sock)
  --version, -V         Print puqctl version

Commands:
  status                Show NAS summary (hostname, version, slots, pools, services)
  info                  Show detailed hardware & system info
  whoami                Show authenticated identity (SO_PEERCRED or token)
  login                 Authenticate to remote NAS and save token
  tui                   Launch interactive terminal dashboard (--once for snapshot)
  api                   Universal REST/SSE client (get, post, put, patch, delete, watch)
  service               Manage puqnasd services (list, status, start, stop, restart, logs)
  disk                  Manage physical drives (list, smart, locate, benchmark, wipe)
  pool                  Manage storage pools (list, status, scrub, repair)
  volume                Manage Btrfs volumes (list, status, usage, balance, defrag, dedup, benchmark)
  share                 Manage shared folders (list, create, delete)
  user / group          Manage users and groups
  network               Manage network interfaces & emergency DHCP recovery
  firewall              Manage firewall rules
  ssh                   Manage root SSH authorized keys
  app                   Manage PUQ Apps (list, catalog, install, update, start, stop, restart, repair, uninstall)
  vm                    Manage KVM virtual machines (list, info, start, shutdown, stop, reboot)
  job                   Manage Task Scheduler & background jobs
  logs                  Tail Log Center entries
  update                Check & stage OS updates
  power                 Reboot or shut down the NAS
  completion bash       Output bash completion script
`)
}
