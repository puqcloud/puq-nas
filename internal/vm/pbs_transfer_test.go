// SPDX-License-Identifier: GPL-3.0-or-later

package vm

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/puqcloud/puq-nas/internal/remotestorage/providers"
)

func TestParsePBSBackupURI(t *testing.T) {
	ref, err := parsePBSBackupURI("pbs://ds-pbs-1/vm/100/1798448402")
	if err != nil {
		t.Fatalf("parsePBSBackupURI failed: %v", err)
	}
	if ref.DatastoreID != "ds-pbs-1" || ref.BackupType != "vm" || ref.BackupID != "100" || ref.BackupTime != 1798448402 {
		t.Fatalf("unexpected parsed ref: %+v", ref)
	}
	if ref.SnapRef != "vm/100/2026-12-28T09:00:02Z" {
		t.Fatalf("unexpected SnapRef %q", ref.SnapRef)
	}
	if _, err := parsePBSBackupURI("/mnt/pool/backups/test.vma.zst"); err == nil {
		t.Fatal("expected local path to fail parsePBSBackupURI")
	}
}

func TestFilterPBSArchivedDisks_SkipsBackupZeroAndEfi(t *testing.T) {
	files := []pbsIndexFile{
		{Filename: "qemu-server.conf.blob", Size: 576},
		{Filename: "drive-scsi0.img.fidx", Size: 2132803584},
		{Filename: "drive-efidisk0.img.fidx", Size: 540672},
		{Filename: "index.json.blob", Size: 399},
	}
	conf := `
name: nas-hdd
scsi0: local-zfs:vm-103-disk-0,size=2034M
scsi1: /dev/disk/by-id/usb-test,backup=0
#qmdump#map:scsi0:drive-scsi0:local-zfs:raw:
`
	orig := []VMDisk{
		{ID: "scsi0", Backup: true},
		{ID: "scsi1", Backup: false},
	}
	targets := filterPBSArchivedDisks(files, conf, orig)
	if len(targets) != 1 {
		t.Fatalf("expected 1 archived disk (skipping backup=0 and efidisk0), got %d: %+v", len(targets), targets)
	}
	if targets[0].Slot != "scsi0" || targets[0].ArchiveName != "drive-scsi0.img.fidx" {
		t.Fatalf("unexpected target: %+v", targets[0])
	}
}

func TestRemapMissingBridges(t *testing.T) {
	nics := []VMNIC{
		{ID: "net0", Bridge: "vmbr0"},
		{ID: "net1", Bridge: "vmbr2"},
	}
	remapped := remapMissingBridges(nics, []VMBridge{{Name: "vmbr0"}})
	if remapped[0].Bridge != "vmbr0" || remapped[1].Bridge != "vmbr0" {
		t.Fatalf("expected missing bridge vmbr2 remapped to vmbr0, got %+v", remapped)
	}
	disconnected := remapMissingBridges(nics, nil)
	if !disconnected[0].Disconnected || disconnected[0].Bridge != "" {
		t.Fatalf("expected disconnected NIC when no host bridges exist, got %+v", disconnected)
	}
}

func TestPBSBackupIDAndVMMatching(t *testing.T) {
	uuid := "f983662e-57d9-4b33-afde-0df43083ed65"
	if got := pbsBackupIDForVM(uuid); got != "puq-f983662e" {
		t.Fatalf("expected puq-f983662e, got %q", got)
	}

	m := NewManager("", "", "", t.TempDir())
	m.vms[uuid] = &VMConfig{UUID: uuid, VMID: 100, Name: "puq-vm-1"}

	ds := VMDatastore{ID: "pbs", Name: "pbs", Type: "pbs"}
	snaps := []providers.PBSSnapshot{
		{BackupType: "vm", BackupID: "100", BackupTime: 1798448400, Size: 1024},
		{BackupType: "vm", BackupID: "puq-f983662e", BackupTime: 1798448500, Size: 2048, Protected: true, Comment: "manual"},
	}

	all := m.mapPBSSnapshotsToRecords(ds, snaps, "")
	if len(all) != 2 {
		t.Fatalf("expected 2 records, got %d", len(all))
	}
	if all[0].VMUUID != "" || all[0].VMExists || all[0].VMName != "100" {
		t.Fatalf("Proxmox vm/100 must NOT falsely match puq-vm-1 with VMID=100: %+v", all[0])
	}
	if all[1].VMUUID != uuid || !all[1].VMExists || all[1].VMName != "puq-vm-1" || !all[1].Protected || all[1].Notes != "manual" {
		t.Fatalf("expected puq-f983662e to match puq-vm-1: %+v", all[1])
	}

	filtered := m.mapPBSSnapshotsToRecords(ds, snaps, uuid)
	if len(filtered) != 1 || filtered[0].ID != "pbs-pbs-puq-f983662e-1798448500" {
		t.Fatalf("expected only puq-vm-1 snapshot when filtering by uuid, got %+v", filtered)
	}
}

func TestAsyncDeleteImageBackupAndInFlightInspection(t *testing.T) {
	root := t.TempDir()
	dsPath := filepath.Join(root, "ds-main")
	for _, sub := range []string{"images", "isos", "dump"} {
		if err := os.MkdirAll(filepath.Join(dsPath, sub), 0o750); err != nil {
			t.Fatal(err)
		}
	}
	imgZeta := filepath.Join(dsPath, "images", "zeta.qcow2")
	imgAlpha := filepath.Join(dsPath, "images", "alpha.qcow2")
	imgTmp := filepath.Join(dsPath, "images", "moving.qcow2")
	isoZeta := filepath.Join(dsPath, "isos", "zeta.iso")
	isoAlpha := filepath.Join(dsPath, "isos", "alpha.iso")
	bkpA := filepath.Join(dsPath, "dump", "vm-test-20261230.vma.zst")
	for _, p := range []string{imgZeta, imgAlpha, imgTmp, isoZeta, isoAlpha, bkpA} {
		if err := os.WriteFile(p, []byte("test-data"), 0o640); err != nil {
			t.Fatal(err)
		}
	}

	m := NewManager("", "", "", t.TempDir())
	m.datastores["ds-main"] = &VMDatastore{
		ID:           "ds-main",
		Name:         "Main",
		Type:         "local",
		Path:         dsPath,
		ContentTypes: []string{"images", "iso", "backup"},
		Enabled:      true,
	}
	m.inFlightPaths.Store(imgTmp, struct{}{})

	contents, err := m.InspectDatastoreContents(context.Background(), "ds-main")
	if err != nil {
		t.Fatalf("InspectDatastoreContents: %v", err)
	}
	if len(contents.Disks) != 2 || contents.Disks[0].FileName != "alpha.qcow2" || contents.Disks[1].FileName != "zeta.qcow2" {
		t.Fatalf("expected deterministic sorted disks excluding in-flight path, got %+v", contents.Disks)
	}
	if len(contents.ISOs) != 2 || contents.ISOs[0].Name != "alpha.iso" || contents.ISOs[1].Name != "zeta.iso" {
		t.Fatalf("expected deterministic sorted ISOs, got %+v", contents.ISOs)
	}

	opISO, err := m.StartDeleteImageOperation(isoAlpha, "ds-main", "admin")
	if err != nil {
		t.Fatalf("StartDeleteImageOperation: %v", err)
	}
	opBkp, err := m.StartDeleteVMBackupOperation(bkpA, "admin")
	if err != nil {
		t.Fatalf("StartDeleteVMBackupOperation: %v", err)
	}

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		o1, _ := m.GetOperation(opISO.ID)
		o2, _ := m.GetOperation(opBkp.ID)
		if o1 != nil && o2 != nil && o1.Status == "completed" && o2.Status == "completed" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if _, err := os.Stat(isoAlpha); !os.IsNotExist(err) {
		t.Fatalf("expected isoAlpha removed, err=%v", err)
	}
	if _, err := os.Stat(bkpA); !os.IsNotExist(err) {
		t.Fatalf("expected bkpA removed, err=%v", err)
	}
}

func TestAsyncDeleteVMOperationStatusAndRemoval(t *testing.T) {
	root := t.TempDir()
	dsPath := filepath.Join(root, "ds-main")
	vmUUID := "11111111-2222-4333-8444-555555555555"
	vmDir := filepath.Join(dsPath, "vms", vmUUID)
	if err := os.MkdirAll(vmDir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(vmDir, "puqnas-vm.json"), []byte(`{"name":"del-test"}`), 0o640); err != nil {
		t.Fatal(err)
	}

	m := NewManager("", "", "", t.TempDir())
	m.datastores["ds-main"] = &VMDatastore{
		ID:      "ds-main",
		Name:    "Main",
		Type:    "local_btrfs",
		Path:    dsPath,
		Enabled: true,
		Mounted: true,
	}
	m.vms[vmUUID] = &VMConfig{
		UUID:      vmUUID,
		Name:      "del-test",
		StorageID: "ds-main",
		PathMode:  "datastore",
		VMDirRel:  filepath.ToSlash(filepath.Join("vms", vmUUID)),
	}

	// Simulate active vm_delete operation and verify effectiveVMLockAndStatus reports "deleting".
	m.opMu.Lock()
	m.operations["vmop-del-1"] = &VMOperation{
		ID:     "vmop-del-1",
		Kind:   "vm_delete",
		VMUUID: vmUUID,
		Status: "running",
	}
	m.opMu.Unlock()
	_, eff := m.effectiveVMLockAndStatus(m.vms[vmUUID], "stopped")
	if eff != "deleting" {
		t.Fatalf("expected effective status 'deleting' during vm_delete, got %q", eff)
	}
	m.opMu.Lock()
	delete(m.operations, "vmop-del-1")
	m.opMu.Unlock()

	op, err := m.StartDeleteVMOperation(vmUUID, true, false, false, "admin")
	if err != nil {
		t.Fatalf("StartDeleteVMOperation: %v", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		cur, ok := m.GetOperation(op.ID)
		if ok && (cur.Status == "completed" || cur.Status == "failed") {
			if cur.Status != "completed" {
				t.Fatalf("StartDeleteVMOperation failed: %s", cur.Error)
			}
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	m.mu.RLock()
	_, stillExists := m.vms[vmUUID]
	m.mu.RUnlock()
	if stillExists {
		t.Fatal("expected VM removed after StartDeleteVMOperation completion")
	}
	if _, err := os.Stat(vmDir); !os.IsNotExist(err) {
		t.Fatalf("expected VM dir %s removed, err=%v", vmDir, err)
	}
}
