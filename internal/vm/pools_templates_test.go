// SPDX-License-Identifier: GPL-3.0-or-later

package vm

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestResourcePoolsQuotasRBACAndNonEmptyGuard(t *testing.T) {
	mgr := NewManager("", "", "", t.TempDir())
	pool, err := mgr.CreatePool(VMPool{
		Name:   "prod-pool",
		Quotas: VMPoolQuotas{MaxVMs: 1, MaxVCPU: 4, MaxRAMMB: 4096},
		RBACBindings: []VMPoolRBACBinding{
			{Principal: "alice", Role: "operator"},
		},
	}, "admin")
	if err != nil {
		t.Fatalf("CreatePool: %v", err)
	}

	mgr.mu.Lock()
	mgr.vms["vm-1"] = &VMConfig{
		UUID: "vm-1", Name: "vm-1",
		Hardware: VMHardware{Sockets: 1, Cores: 2, MemoryMB: 2048},
	}
	mgr.vms["vm-2"] = &VMConfig{
		UUID: "vm-2", Name: "vm-2",
		Hardware: VMHardware{Sockets: 1, Cores: 2, MemoryMB: 2048},
	}
	mgr.mu.Unlock()

	if err := mgr.AssignVMToPool("vm-1", pool.ID, "admin"); err != nil {
		t.Fatalf("AssignVMToPool(vm-1): %v", err)
	}

	// Pool quota MaxVMs=1 must reject assigning vm-2
	if err := mgr.AssignVMToPool("vm-2", pool.ID, "admin"); !errors.Is(err, ErrPoolQuotaExceeded) {
		t.Fatalf("expected ErrPoolQuotaExceeded, got %v", err)
	}

	// Deleting non-empty pool without forceDetach must return ErrPoolNotEmpty
	if err := mgr.DeletePool(pool.ID, false, "admin"); !errors.Is(err, ErrPoolNotEmpty) {
		t.Fatalf("expected ErrPoolNotEmpty, got %v", err)
	}

	// RBAC: alice has pool operator access to vm-1
	req := httptest.NewRequest(http.MethodGet, "/api/v1/vms/vm-1", nil)
	req.Header.Set("X-PUQ-User", "alice")
	req.Header.Set("X-PUQ-Is-Admin", "false")
	if !mgr.callerCanAccessVM(req, "vm-1") {
		t.Fatal("expected alice to access vm-1 via pool RBAC binding")
	}

	// forceDetach=true succeeds and clears PoolID
	if err := mgr.DeletePool(pool.ID, true, "admin"); err != nil {
		t.Fatalf("DeletePool(force=true): %v", err)
	}
	if mgr.vms["vm-1"].PoolID != "" {
		t.Fatalf("expected vm-1 PoolID cleared, got %q", mgr.vms["vm-1"].PoolID)
	}
}

func TestTemplatesRefCountProtectionGCAndDiagnosticBundle(t *testing.T) {
	runDir := t.TempDir()
	mgr := NewManager("", "", "", runDir)
	mgr.mu.Lock()
	mgr.vms["tpl-1"] = &VMConfig{
		UUID: "tpl-1", Name: "debian-tpl", Template: true,
		Options: VMOptions{Protection: false},
	}
	mgr.vms["clone-1"] = &VMConfig{
		UUID: "clone-1", Name: "web-01", TemplateParentUUID: "tpl-1",
		Options: VMOptions{Protection: true},
	}
	mgr.mu.Unlock()

	// Template cannot be started
	if err := mgr.StartVM(context.Background(), "tpl-1", "admin"); err == nil || !strings.Contains(err.Error(), "Template") {
		t.Fatalf("expected template start rejection, got %v", err)
	}
	// Template with linked clone cannot be deleted
	if err := mgr.DeleteVMWithOptions("tpl-1", false, false, "admin"); !errors.Is(err, ErrTemplateInUse) {
		t.Fatalf("expected ErrTemplateInUse, got %v", err)
	}
	// Protected VM cannot be deleted or relocated
	if err := mgr.DeleteVMWithOptions("clone-1", false, false, "admin"); err == nil || !strings.Contains(err.Error(), "Protection") {
		t.Fatalf("expected Protection rejection on delete, got %v", err)
	}

	// Orphan GC removes stale .backup-tmp-* directory
	staleDir := filepath.Join(runDir, ".backup-tmp-stale")
	if err := os.MkdirAll(staleDir, 0o755); err != nil {
		t.Fatalf("mkdir staleDir: %v", err)
	}
	rep := mgr.RunMaintenanceGC(context.Background(), 1, false, "admin")
	if len(rep.RemovedPaths) != 1 || rep.RemovedPaths[0] != staleDir {
		t.Fatalf("expected GC to remove %s, got %+v", staleDir, rep.RemovedPaths)
	}

	// Cloud-Init snippets include built-ins + custom CRUD
	sn, err := mgr.SaveCloudInitSnippet(VMCloudInitSnippet{Name: "custom-motd", Kind: "user-data", Content: "#cloud-config\n"}, "admin")
	if err != nil {
		t.Fatalf("SaveCloudInitSnippet: %v", err)
	}
	if len(mgr.ListCloudInitSnippets()) < 4 {
		t.Fatalf("expected >= 4 snippets (built-in + custom)")
	}
	if err := mgr.DeleteCloudInitSnippet(sn.ID); err != nil {
		t.Fatalf("DeleteCloudInitSnippet: %v", err)
	}

	// Diagnostic bundle returns valid tar.gz with operation.json and operation.log
	op, err := mgr.runTrackedSync("vm_options", "Update options", "update", "", "vm", "clone-1", "", "clone-1", "web-01", "admin", func(opID string) (string, error) {
		return "ok", nil
	})
	if err != nil {
		t.Fatalf("runTrackedSync: %v", err)
	}
	bundleBytes, err := mgr.BuildOperationDiagnosticBundle(op.ID)
	if err != nil {
		t.Fatalf("BuildOperationDiagnosticBundle: %v", err)
	}
	gr, err := gzip.NewReader(strings.NewReader(string(bundleBytes)))
	if err != nil {
		t.Fatalf("gzip.NewReader: %v", err)
	}
	tr := tar.NewReader(gr)
	files := map[string]bool{}
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("tar.Next: %v", err)
		}
		files[hdr.Name] = true
	}
	if !files["operation.json"] || !files["operation.log"] || !files["vm.json"] {
		t.Fatalf("missing expected bundle entries, got %+v", files)
	}
}
