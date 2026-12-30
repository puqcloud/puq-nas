// SPDX-License-Identifier: GPL-3.0-or-later

package vm

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// ErrTemplateInUse is returned when deleting or modifying a VM template that still has linked clones.
var ErrTemplateInUse = errors.New("template is referenced by linked clones")

// TemplateRefCountLocked counts how many VMs depend on templateUUID as a linked-clone parent.
func (m *Manager) TemplateRefCountLocked(templateUUID string) int {
	count := 0
	for _, vm := range m.vms {
		if vm != nil && vm.TemplateParentUUID == templateUUID {
			count++
		}
	}
	return count
}

// ConvertToTemplate marks a stopped VM as a read-only template for fast linked cloning.
func (m *Manager) ConvertToTemplate(ctx context.Context, vmUUID, actor string) (*VMConfig, error) {
	m.runMu.RLock()
	rs := m.running[vmUUID]
	m.runMu.RUnlock()
	if rs != nil && (rs.Status == "running" || rs.Status == "starting" || rs.Status == "paused") {
		return nil, errors.New("stop the virtual machine before converting it to a template")
	}

	m.mu.Lock()
	cfg := m.vms[vmUUID]
	if cfg == nil {
		m.mu.Unlock()
		return nil, fmt.Errorf("VM %s not found", vmUUID)
	}
	if err := m.checkVMEditAllowedLocked(cfg); err != nil {
		m.mu.Unlock()
		return nil, err
	}
	if cfg.Template {
		cp := cloneVMConfig(cfg)
		m.mu.Unlock()
		return cp, nil
	}
	vmDir, _ := m.resolveVMDirLocked(cfg)
	for i := range cfg.Hardware.Disks {
		d := cfg.Hardware.Disks[i]
		p, perr := m.resolveDiskHostPathLocked(cfg, d)
		if perr == nil && p != "" {
			_ = os.Chmod(p, 0o444)
		}
		cfg.Hardware.Disks[i].ReadOnly = true
	}
	if vmDir != "" {
		_ = os.Remove(filepath.Join(vmDir, "efivars.fd"))
		_ = os.RemoveAll(filepath.Join(vmDir, "tpm"))
	}
	cfg.Template = true
	cfg.Options.Autostart = "no"
	cfg.Generation++
	cfg.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	vmsCopy := cloneVMsMap(m.vms)
	cp := cloneVMConfig(cfg)
	m.mu.Unlock()

	_ = m.store.SaveVMs(vmsCopy)
	if vmDir != "" {
		_ = m.store.WriteFolderVMConfig(vmDir, cp)
	}
	m.appendLog("Information", actor, vmUUID, fmt.Sprintf("Converted VM %q to read-only template.", cp.Name))
	return cp, nil
}

// FlattenVM converts a linked-clone VM's qcow2 backing chains into standalone disks.
func (m *Manager) FlattenVM(vmUUID, actor string) (*VMOperation, error) {
	m.runMu.RLock()
	rs := m.running[vmUUID]
	m.runMu.RUnlock()
	if rs != nil && (rs.Status == "running" || rs.Status == "starting" || rs.Status == "paused") {
		return nil, errors.New("stop the virtual machine before flattening linked disks")
	}

	m.mu.RLock()
	cfg := m.vms[vmUUID]
	if cfg == nil {
		m.mu.RUnlock()
		return nil, fmt.Errorf("VM %s not found", vmUUID)
	}
	if err := m.checkVMEditAllowedLocked(cfg); err != nil {
		m.mu.RUnlock()
		return nil, err
	}
	vmName := cfg.Name
	storageID := cfg.StorageID
	m.mu.RUnlock()

	return m.enqueueTrackedOperation("vm_flatten", fmt.Sprintf("Flatten linked disks (%s)", vmName), "flatten", storageID, "vm", vmUUID, storageID, vmUUID, vmName, actor, true, true, func(opID string, opCtx context.Context) (string, error) {
		m.mu.RLock()
		cur := m.vms[vmUUID]
		if cur == nil {
			m.mu.RUnlock()
			return "", fmt.Errorf("VM %s not found", vmUUID)
		}
		disks := append([]VMDisk(nil), cur.Hardware.Disks...)
		paths := make([]string, len(disks))
		for i, d := range disks {
			p, err := m.resolveDiskHostPathLocked(cur, d)
			if err != nil {
				m.mu.RUnlock()
				return "", err
			}
			paths[i] = p
		}
		m.mu.RUnlock()

		for i, p := range paths {
			if opCtx.Err() != nil {
				return "", opCtx.Err()
			}
			pct := float64(i*100) / float64(max(1, len(paths)))
			m.updateOperation(opID, fmt.Sprintf("Flattening %s", disks[i].ID), pct, -1, -1, -1, -1, "")
			tmpPath := p + ".flatten.tmp"
			_ = os.Remove(tmpPath)
			cmd := exec.CommandContext(opCtx, "qemu-img", "convert", "-O", "qcow2", p, tmpPath)
			if out, err := cmd.CombinedOutput(); err != nil {
				_ = os.Remove(tmpPath)
				return "", fmt.Errorf("flatten %s: %w (%s)", disks[i].ID, err, strings.TrimSpace(string(out)))
			}
			if err := os.Rename(tmpPath, p); err != nil {
				_ = os.Remove(tmpPath)
				return "", err
			}
		}

		m.mu.Lock()
		if cur := m.vms[vmUUID]; cur != nil {
			cur.TemplateParentUUID = ""
			cur.Generation++
			cur.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
			vmDir, _ := m.resolveVMDirLocked(cur)
			vmsCopy := cloneVMsMap(m.vms)
			cp := cloneVMConfig(cur)
			m.mu.Unlock()
			_ = m.store.SaveVMs(vmsCopy)
			if vmDir != "" {
				_ = m.store.WriteFolderVMConfig(vmDir, cp)
			}
		} else {
			m.mu.Unlock()
		}
		return fmt.Sprintf("Flattened %d disk(s)", len(paths)), nil
	})
}

// GCReport summarizes orphan temporary artifacts and qcow2 disk health checks.
type GCReport struct {
	RemovedPaths []string `json:"removed_paths"`
	CheckedDisks int      `json:"checked_disks"`
	CorruptDisks []string `json:"corrupt_disks,omitempty"`
	DryRun       bool     `json:"dry_run"`
}

// RunMaintenanceGC removes stale temporary VM/backup/PBS files older than minAge and audits stopped qcow2 disks.
func (m *Manager) RunMaintenanceGC(ctx context.Context, minAge time.Duration, dryRun bool, actor string) GCReport {
	if minAge <= 0 {
		minAge = 24 * time.Hour
	}
	cutoff := time.Now().Add(-minAge)
	report := GCReport{DryRun: dryRun, RemovedPaths: []string{}}

	m.mu.RLock()
	var scanDirs []string
	for _, ds := range m.datastores {
		if ds != nil && ds.Mounted && ds.Path != "" {
			scanDirs = append(scanDirs, ds.Path)
		}
	}
	type diskAudit struct {
		vmUUID string
		path   string
	}
	var disks []diskAudit
	for uuid, cfg := range m.vms {
		if cfg == nil {
			continue
		}
		m.runMu.RLock()
		rs := m.running[uuid]
		isRunning := rs != nil && (rs.Status == "running" || rs.Status == "starting")
		m.runMu.RUnlock()
		if isRunning {
			continue
		}
		for _, d := range cfg.Hardware.Disks {
			if strings.EqualFold(d.Format, "qcow2") {
				if p, err := m.resolveDiskHostPathLocked(cfg, d); err == nil && p != "" {
					disks = append(disks, diskAudit{vmUUID: uuid, path: p})
				}
			}
		}
	}
	m.mu.RUnlock()

	if m.runDir != "" {
		scanDirs = append(scanDirs, m.runDir)
	}
	orphanPrefixes := []string{".backup-tmp-", ".vma-extract-", ".swtpm-", "pbs-"}
	for _, root := range scanDirs {
		entries, err := os.ReadDir(root)
		if err != nil {
			continue
		}
		for _, ent := range entries {
			name := ent.Name()
			matched := false
			for _, pfx := range orphanPrefixes {
				if strings.HasPrefix(name, pfx) {
					matched = true
					break
				}
			}
			if !matched {
				continue
			}
			info, err := ent.Info()
			if err != nil || info.ModTime().After(cutoff) {
				continue
			}
			full := filepath.Join(root, name)
			report.RemovedPaths = append(report.RemovedPaths, full)
			if !dryRun {
				_ = os.RemoveAll(full)
			}
		}
	}

	for _, d := range disks {
		if ctx.Err() != nil {
			break
		}
		if _, err := os.Stat(d.path); err != nil {
			continue
		}
		report.CheckedDisks++
		if err := exec.CommandContext(ctx, "qemu-img", "check", "-q", d.path).Run(); err != nil {
			report.CorruptDisks = append(report.CorruptDisks, d.path)
		}
	}
	if !dryRun && len(report.RemovedPaths) > 0 {
		m.appendLog("Information", actor, "", fmt.Sprintf("Orphan GC removed %d stale artifact(s); checked %d qcow2 disks.", len(report.RemovedPaths), report.CheckedDisks))
	}
	return report
}

// BackupVerifyReport describes multi-level verification results for a local VMA backup archive.
type BackupVerifyReport struct {
	FilePath      string `json:"file_path"`
	ArchiveValid  bool   `json:"archive_valid"`
	HeaderValid   bool   `json:"header_valid"`
	VMName        string `json:"vm_name,omitempty"`
	ConfigPresent bool   `json:"config_present"`
	DiskCount     int    `json:"disk_count"`
	Error         string `json:"error,omitempty"`
}

// VerifyBackupArchive checks archive compression integrity (zstd -t / gzip -t) and inspects the VMA header.
func (m *Manager) VerifyBackupArchive(ctx context.Context, filePath string) BackupVerifyReport {
	cleanPath, err := ValidateVMFolderPath(filePath)
	if err != nil {
		return BackupVerifyReport{FilePath: filePath, Error: err.Error()}
	}
	rep := BackupVerifyReport{FilePath: cleanPath}
	lower := strings.ToLower(cleanPath)
	var testCmd *exec.Cmd
	switch {
	case strings.HasSuffix(lower, ".zst"):
		testCmd = exec.CommandContext(ctx, "zstd", "-t", "-q", cleanPath)
	case strings.HasSuffix(lower, ".gz"):
		testCmd = exec.CommandContext(ctx, "gzip", "-t", cleanPath)
	}
	if testCmd != nil {
		if out, err := testCmd.CombinedOutput(); err != nil {
			rep.Error = fmt.Sprintf("archive integrity failed: %v (%s)", err, strings.TrimSpace(string(out)))
			return rep
		}
	}
	rep.ArchiveValid = true

	insp, err := m.InspectBackupArchive(cleanPath)
	if err != nil {
		rep.Error = fmt.Sprintf("VMA header inspect failed: %v", err)
		return rep
	}
	rep.HeaderValid = true
	if insp.ParsedVM != nil {
		rep.VMName = insp.ParsedVM.Name
	}
	rep.ConfigPresent = insp.ParsedVM != nil || len(insp.Configs) > 0
	rep.DiskCount = len(insp.Devices)
	return rep
}

func builtInCloudInitSnippets() []VMCloudInitSnippet {
	return []VMCloudInitSnippet{
		{
			ID:          "builtin-linux-qga",
			Name:        "Linux: Install & Enable QEMU Guest Agent",
			Kind:        "user-data",
			Description: "Installs qemu-guest-agent and enables the service on Debian/Ubuntu/Alpine/RHEL.",
			BuiltIn:     true,
			Content:     "#cloud-config\npackage_update: true\npackages:\n  - qemu-guest-agent\nruncmd:\n  - [ systemctl, enable, --now, qemu-guest-agent ]\n",
		},
		{
			ID:          "builtin-netplan-vlan-bond",
			Name:        "Netplan v2: Static IP + VLAN + MTU",
			Kind:        "network-config",
			Description: "Netplan v2 template with static IPv4, VLAN tag, and custom MTU.",
			BuiltIn:     true,
			Content:     "version: 2\nethernets:\n  eth0:\n    dhcp4: false\n    mtu: 1500\n    addresses:\n      - 192.168.131.50/24\n    routes:\n      - to: default\n        via: 192.168.131.1\n    nameservers:\n      addresses: [1.1.1.1, 8.8.8.8]\n",
		},
		{
			ID:          "builtin-ssh-hardening",
			Name:        "Linux: SSH Key-Only Hardening",
			Kind:        "user-data",
			Description: "Disables SSH password authentication and root password login.",
			BuiltIn:     true,
			Content:     "#cloud-config\nssh_pwauth: false\ndisable_root: false\nwrite_files:\n  - path: /etc/ssh/sshd_config.d/99-puq-hardening.conf\n    permissions: '0644'\n    content: |\n      PasswordAuthentication no\n      PubkeyAuthentication yes\n",
		},
	}
}

// ListCloudInitSnippets returns built-in plus custom vault-saved Cloud-Init snippets.
func (m *Manager) ListCloudInitSnippets() []VMCloudInitSnippet {
	out := builtInCloudInitSnippets()
	m.mu.RLock()
	var custom []VMCloudInitSnippet
	for _, sn := range m.snippets {
		if sn != nil {
			custom = append(custom, *sn)
		}
	}
	m.mu.RUnlock()
	sort.Slice(custom, func(i, j int) bool { return strings.ToLower(custom[i].Name) < strings.ToLower(custom[j].Name) })
	return append(out, custom...)
}

// SaveCloudInitSnippet creates or updates a custom Cloud-Init snippet in vault.luks.
func (m *Manager) SaveCloudInitSnippet(req VMCloudInitSnippet, actor string) (*VMCloudInitSnippet, error) {
	name := strings.TrimSpace(req.Name)
	if name == "" || strings.TrimSpace(req.Content) == "" {
		return nil, errors.New("snippet name and content are required")
	}
	kind := strings.ToLower(strings.TrimSpace(req.Kind))
	if kind != "user-data" && kind != "network-config" && kind != "meta-data" {
		kind = "user-data"
	}
	m.mu.Lock()
	if m.snippets == nil {
		m.snippets = make(map[string]*VMCloudInitSnippet)
	}
	id := strings.TrimSpace(req.ID)
	if id == "" || strings.HasPrefix(id, "builtin-") {
		id = newShortID("ci")
	}
	sn := &VMCloudInitSnippet{
		ID:          id,
		Name:        name,
		Kind:        kind,
		Description: strings.TrimSpace(req.Description),
		Content:     req.Content,
		BuiltIn:     false,
		UpdatedAt:   time.Now().UTC().Format(time.RFC3339),
	}
	m.snippets[id] = sn
	cpMap := make(map[string]*VMCloudInitSnippet, len(m.snippets))
	for k, v := range m.snippets {
		cp := *v
		cpMap[k] = &cp
	}
	res := *sn
	m.mu.Unlock()
	_ = m.store.SaveSnippets(cpMap)
	m.appendLog("Information", actor, "", fmt.Sprintf("Saved Cloud-Init snippet %q (%s).", res.Name, res.ID))
	return &res, nil
}

// DeleteCloudInitSnippet removes a custom Cloud-Init snippet.
func (m *Manager) DeleteCloudInitSnippet(id string) error {
	if strings.HasPrefix(id, "builtin-") {
		return errors.New("built-in snippets cannot be deleted")
	}
	m.mu.Lock()
	if m.snippets == nil || m.snippets[id] == nil {
		m.mu.Unlock()
		return fmt.Errorf("snippet %q not found", id)
	}
	delete(m.snippets, id)
	cpMap := make(map[string]*VMCloudInitSnippet, len(m.snippets))
	for k, v := range m.snippets {
		cp := *v
		cpMap[k] = &cp
	}
	m.mu.Unlock()
	_ = m.store.SaveSnippets(cpMap)
	return nil
}

// BuildOperationDiagnosticBundle packages operation JSON, logs, and sanitized VM config into a .tar.gz archive.
func (m *Manager) BuildOperationDiagnosticBundle(opID string) ([]byte, error) {
	op, ok := m.GetOperation(opID)
	if !ok {
		return nil, fmt.Errorf("operation %q not found", opID)
	}
	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gw)
	addFile := func(name string, data []byte) error {
		hdr := &tar.Header{
			Name:    name,
			Mode:    0o640,
			Size:    int64(len(data)),
			ModTime: time.Now().UTC(),
		}
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
		_, err := tw.Write(data)
		return err
	}

	opJSON, _ := json.MarshalIndent(op, "", "  ")
	_ = addFile("operation.json", opJSON)
	_ = addFile("operation.log", []byte(strings.Join(op.Lines, "\n")+"\n"))

	if op.VMUUID != "" {
		m.mu.RLock()
		cfg := cloneVMConfig(m.vms[op.VMUUID])
		m.mu.RUnlock()
		if cfg != nil {
			vmJSON, _ := json.MarshalIndent(cfg, "", "  ")
			_ = addFile("vm.json", vmJSON)
		}
		if m.vmLogDir != "" {
			logPath := filepath.Join(m.vmLogDir, fmt.Sprintf("vm-%s.log", shortVMUUID(op.VMUUID)))
			if raw, err := os.ReadFile(logPath); err == nil {
				if len(raw) > 256*1024 {
					raw = raw[len(raw)-256*1024:]
				}
				_ = addFile("vm-history.log", raw)
			}
		}
	}
	_ = tw.Close()
	_ = gw.Close()
	return buf.Bytes(), nil
}
