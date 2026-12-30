// SPDX-License-Identifier: GPL-3.0-or-later

package sysexec

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestRunRejectsShellAndBoundsTimeout(t *testing.T) {
	if _, err := Run(context.Background(), time.Second, "sh", "-c", "echo hi"); err == nil || !strings.Contains(err.Error(), "prohibited") {
		t.Fatalf("expected shell prohibition error, got %v", err)
	}
	if _, err := Run(context.Background(), time.Second, "/bin/bash", "-c", "echo hi"); err == nil {
		t.Fatal("expected bash prohibition error")
	}

	res, err := Run(context.Background(), 5*time.Second, "echo", WithDoubleDash([]string{"-n"}, "hello-puq")...)
	if err != nil {
		t.Fatalf("Run(echo): %v", err)
	}
	if !strings.Contains(res.Stdout, "hello-puq") {
		t.Fatalf("unexpected stdout: %q", res.Stdout)
	}

	if _, err := Run(context.Background(), 50*time.Millisecond, "sleep", "2"); err == nil {
		t.Fatal("expected timeout error on sleep 2")
	}
}
