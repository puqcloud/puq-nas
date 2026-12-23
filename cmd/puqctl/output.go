// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
)

type printer struct {
	jsonMode bool
	quiet    bool
	color    bool
	out      io.Writer
	err      io.Writer
}

func newPrinter(opts globalOptions, out, errW io.Writer) *printer {
	useColor := !opts.NoColor && !opts.JSON
	if useColor {
		if f, ok := out.(*os.File); ok {
			if fi, err := f.Stat(); err != nil || (fi.Mode()&os.ModeCharDevice) == 0 {
				useColor = false
			}
		} else {
			useColor = false
		}
	}
	return &printer{
		jsonMode: opts.JSON,
		quiet:    opts.Quiet,
		color:    useColor,
		out:      out,
		err:      errW,
	}
}

func (p *printer) printJSON(v any) error {
	enc := json.NewEncoder(p.out)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

func (p *printer) printRawJSON(raw []byte) error {
	var parsed any
	if json.Unmarshal(raw, &parsed) == nil {
		return p.printJSON(parsed)
	}
	_, err := fmt.Fprintln(p.out, string(raw))
	return err
}

func (p *printer) printTable(headers []string, rows [][]string) {
	if len(rows) == 0 {
		return
	}
	widths := make([]int, len(headers))
	for i, h := range headers {
		widths[i] = len(h)
	}
	for _, r := range rows {
		for i := 0; i < len(headers) && i < len(r); i++ {
			if len(r[i]) > widths[i] {
				widths[i] = len(r[i])
			}
		}
	}
	for i, h := range headers {
		if i > 0 {
			fmt.Fprint(p.out, "  ")
		}
		fmt.Fprintf(p.out, "%-*s", widths[i], p.bold(h))
	}
	fmt.Fprintln(p.out)
	for _, r := range rows {
		for i := 0; i < len(headers); i++ {
			val := ""
			if i < len(r) {
				val = r[i]
			}
			if i > 0 {
				fmt.Fprint(p.out, "  ")
			}
			fmt.Fprintf(p.out, "%-*s", widths[i], val)
		}
		fmt.Fprintln(p.out)
	}
}

func (p *printer) bold(s string) string {
	if !p.color {
		return s
	}
	return "\033[1m" + s + "\033[0m"
}

func (p *printer) green(s string) string {
	if !p.color {
		return s
	}
	return "\033[32m" + s + "\033[0m"
}

func (p *printer) yellow(s string) string {
	if !p.color {
		return s
	}
	return "\033[33m" + s + "\033[0m"
}

func (p *printer) red(s string) string {
	if !p.color {
		return s
	}
	return "\033[31m" + s + "\033[0m"
}

func (p *printer) colorState(state string) string {
	low := strings.ToLower(strings.TrimSpace(state))
	switch low {
	case "running", "healthy", "ok", "active", "mounted", "completed", "up":
		return p.green(state)
	case "degraded", "warning", "starting", "stopping", "resyncing", "repairing", "scrubbing", "updating":
		return p.yellow(state)
	case "failed", "error", "crashed", "critical", "stopped", "down":
		return p.red(state)
	default:
		return state
	}
}

func formatBytes(b uint64) string {
	const unit = 1024
	if b < unit {
		return fmt.Sprintf("%d B", b)
	}
	div, exp := uint64(unit), 0
	for n := b / unit; n >= unit && exp < 5; n /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(b)/float64(div), "KMGTPE"[exp])
}

func confirmAction(yes bool, prompt string) bool {
	if yes {
		return true
	}
	fmt.Fprintf(os.Stderr, "%s [y/N]: ", prompt)
	rd := bufio.NewReader(os.Stdin)
	line, _ := rd.ReadString('\n')
	ans := strings.ToLower(strings.TrimSpace(line))
	return ans == "y" || ans == "yes"
}
