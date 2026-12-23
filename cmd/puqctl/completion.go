// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"context"
	"fmt"
	"io"
)

func cmdCompletion(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 || args[0] == "bash" {
		fmt.Fprint(stdout, bashCompletionScript)
		return 0
	}
	fmt.Fprintf(stderr, "puqctl: unsupported shell %q (supported: bash)\n", args[0])
	return 2
}

func cmdDynamicComplete(c *apiClient, args []string, stdout io.Writer) int {
	if len(args) == 0 {
		return 0
	}
	ctx := context.Background()
	switch args[0] {
	case "services":
		var resp struct {
			Services []struct {
				ID string `json:"id"`
			} `json:"services"`
		}
		if c.doJSON(ctx, "GET", "/api/v1/services", nil, &resp) == nil {
			for _, s := range resp.Services {
				fmt.Fprintln(stdout, s.ID)
			}
		}
	case "pools", "volumes", "disks":
		var ov struct {
			Pools   []struct{ ID string `json:"id"` }   `json:"pools"`
			Volumes []struct{ ID string `json:"id"` }   `json:"volumes"`
			Disks   []struct{ Name string `json:"name"` } `json:"disks"`
		}
		if c.doJSON(ctx, "GET", "/api/v1/storage/overview", nil, &ov) == nil {
			switch args[0] {
			case "pools":
				for _, p := range ov.Pools {
					fmt.Fprintln(stdout, p.ID)
				}
			case "volumes":
				for _, v := range ov.Volumes {
					fmt.Fprintln(stdout, v.ID)
				}
			case "disks":
				for _, d := range ov.Disks {
					fmt.Fprintln(stdout, d.Name)
				}
			}
		}
	case "apps":
		var resp struct {
			Apps []struct{ ID string `json:"id"` } `json:"apps"`
		}
		if c.doJSON(ctx, "GET", "/api/v1/apps", nil, &resp) == nil {
			for _, a := range resp.Apps {
				fmt.Fprintln(stdout, a.ID)
			}
		}
	}
	return 0
}

const bashCompletionScript = `# bash completion for puqctl (PUQ-NAS)
_puqctl_complete() {
    local cur prev words cword
    cur="${COMP_WORDS[COMP_CWORD]}"
    prev="${COMP_WORDS[COMP_CWORD-1]}"

    local cmds="status info whoami login tui api service disk pool volume share user group network firewall ssh app job logs update power completion"
    if [[ ${COMP_CWORD} -eq 1 ]]; then
        COMPREPLY=( $(compgen -W "${cmds}" -- "${cur}") )
        return 0
    fi

    case "${COMP_WORDS[1]}" in
        service|svc)
            if [[ ${COMP_CWORD} -eq 2 ]]; then
                COMPREPLY=( $(compgen -W "list status start stop restart logs" -- "${cur}") )
            elif [[ ${COMP_CWORD} -eq 3 ]]; then
                COMPREPLY=( $(compgen -W "$(puqctl __complete services 2>/dev/null)" -- "${cur}") )
            fi
            ;;
        pool)
            if [[ ${COMP_CWORD} -eq 2 ]]; then
                COMPREPLY=( $(compgen -W "list status scrub repair" -- "${cur}") )
            elif [[ ${COMP_CWORD} -eq 3 ]]; then
                COMPREPLY=( $(compgen -W "$(puqctl __complete pools 2>/dev/null)" -- "${cur}") )
            fi
            ;;
        volume|vol)
            if [[ ${COMP_CWORD} -eq 2 ]]; then
                COMPREPLY=( $(compgen -W "list status usage balance defrag dedup scrub benchmark" -- "${cur}") )
            elif [[ ${COMP_CWORD} -eq 3 ]]; then
                COMPREPLY=( $(compgen -W "$(puqctl __complete volumes 2>/dev/null)" -- "${cur}") )
            fi
            ;;
        disk)
            if [[ ${COMP_CWORD} -eq 2 ]]; then
                COMPREPLY=( $(compgen -W "list smart locate benchmark wipe" -- "${cur}") )
            elif [[ ${COMP_CWORD} -eq 3 ]]; then
                COMPREPLY=( $(compgen -W "$(puqctl __complete disks 2>/dev/null)" -- "${cur}") )
            fi
            ;;
        app)
            if [[ ${COMP_CWORD} -eq 2 ]]; then
                COMPREPLY=( $(compgen -W "list catalog install update start stop restart repair uninstall" -- "${cur}") )
            elif [[ ${COMP_CWORD} -eq 3 ]]; then
                COMPREPLY=( $(compgen -W "$(puqctl __complete apps 2>/dev/null)" -- "${cur}") )
            fi
            ;;
        api)
            if [[ ${COMP_CWORD} -eq 2 ]]; then
                COMPREPLY=( $(compgen -W "get post put patch delete watch" -- "${cur}") )
            fi
            ;;
        network|net)
            if [[ ${COMP_CWORD} -eq 2 ]]; then
                COMPREPLY=( $(compgen -W "status interfaces apply reset-dhcp" -- "${cur}") )
            fi
            ;;
        power)
            if [[ ${COMP_CWORD} -eq 2 ]]; then
                COMPREPLY=( $(compgen -W "reboot shutdown" -- "${cur}") )
            fi
            ;;
    esac
}
complete -F _puqctl_complete puqctl
`
