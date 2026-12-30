// SPDX-License-Identifier: GPL-3.0-or-later

package sysexec

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

const (
	defaultTimeout    = 30 * time.Second
	maxCapturedStderr = 4096
)

// Result holds sanitized command output from a bounded system execution.
type Result struct {
	Stdout string
	Stderr string
}

// Run executes bin directly (never via a shell) with a mandatory timeout and sanitized stderr.
func Run(ctx context.Context, timeout time.Duration, bin string, args ...string) (Result, error) {
	return RunInDir(ctx, timeout, "", nil, nil, bin, args...)
}

// RunInDir executes bin in workDir with optional env, stdin, and timeout.
func RunInDir(ctx context.Context, timeout time.Duration, workDir string, env []string, stdin io.Reader, bin string, args ...string) (Result, error) {
	cleanBin := strings.TrimSpace(bin)
	if cleanBin == "" {
		return Result{}, errors.New("sysexec: binary name is required")
	}
	base := strings.ToLower(filepath.Base(cleanBin))
	if base == "sh" || base == "bash" || base == "dash" || base == "zsh" {
		return Result{}, fmt.Errorf("sysexec: shell invocation (%s) is prohibited", base)
	}
	if timeout <= 0 {
		timeout = defaultTimeout
	}
	if ctx == nil {
		ctx = context.Background()
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cmd := exec.CommandContext(runCtx, cleanBin, args...)
	if workDir != "" {
		cmd.Dir = workDir
	}
	if len(env) > 0 {
		cmd.Env = env
	}
	if stdin != nil {
		cmd.Stdin = stdin
	}
	var stdoutBuf, stderrBuf bytes.Buffer
	cmd.Stdout = &stdoutBuf
	cmd.Stderr = &stderrBuf

	err := cmd.Run()
	stderrStr := sanitizeOutput(stderrBuf.String(), maxCapturedStderr)
	res := Result{
		Stdout: stdoutBuf.String(),
		Stderr: stderrStr,
	}
	if err != nil {
		if stderrStr != "" {
			return res, fmt.Errorf("%s failed: %w (%s)", base, err, stderrStr)
		}
		return res, fmt.Errorf("%s failed: %w", base, err)
	}
	return res, nil
}

// WithDoubleDash builds argument slices inserting "--" before positional paths so filenames starting with "-" are never parsed as flags.
func WithDoubleDash(flags []string, positional ...string) []string {
	out := make([]string, 0, len(flags)+1+len(positional))
	out = append(out, flags...)
	out = append(out, "--")
	out = append(out, positional...)
	return out
}

func sanitizeOutput(raw string, maxBytes int) string {
	s := strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' || (r >= 32 && r != 127) {
			return r
		}
		return ' '
	}, raw)
	s = strings.TrimSpace(s)
	if maxBytes > 0 && len(s) > maxBytes {
		s = s[:maxBytes] + "...[truncated]"
	}
	return s
}
