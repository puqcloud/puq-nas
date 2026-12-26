// SPDX-License-Identifier: GPL-3.0-or-later

package vm

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/puqcloud/puq-nas/internal/hwclaim"
)

type memVaultClient struct {
	mu         sync.Mutex
	files      map[string][]byte
	writeCalls int
}

func newMemVaultClient() *memVaultClient {
	return &memVaultClient{files: map[string][]byte{}}
}

func (c *memVaultClient) ReadVaultFile(name string) ([]byte, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	b, ok := c.files[name]
	if !ok {
		return nil, os.ErrNotExist
	}
	return append([]byte(nil), b...), nil
}

func (c *memVaultClient) WriteVaultFile(name string, data []byte) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.writeCalls++
	c.files[name] = append([]byte(nil), data...)
	return nil
}

func (c *memVaultClient) WriteVaultFiles(files map[string][]byte) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.writeCalls++
	for name, data := range files {
		c.files[name] = append([]byte(nil), data...)
	}
	return nil
}

func newTestManager(t *testing.T) (*Manager, string) {
	t.Helper()
	tmp := t.TempDir()
	vc := newMemVaultClient()
	dsDir := filepath.Join(tmp, "ds")
	if err := ensureDatastoreLayout(dsDir, false); err != nil {
		t.Fatal(err)
	}
	mgr := &Manager{
		runDir:   filepath.Join(tmp, "run"),
		nodeID:   "node-test-1",
		store:    NewVaultMetadataStore(vc),
		claims:   hwclaim.NewBroker(filepath.Join(tmp, "claims.json")),
		vms:      map[string]*VMConfig{},
		secrets:  VMSecrets{CloudInitPasswords: map[string]string{}, PBSSecrets: map[string]string{}, PBSEncryptKeys: map[string]string{}},
		settings: defaultVMSettings(),
		datastores: map[string]*VMDatastore{
			"ds-default": {
				ID:        "ds-default",
				Name:      "Test Datastore",
				Type:      "folder",
				Scope:     "local",
				IsDefault: true,
				Path:      dsDir,
				Mounted:   true,
				Status:    "healthy",
			},
		},
		bridges:  map[string]*VMBridge{},
		pbsRepos: map[string]*PBSRepository{},
		running:  map[string]*vmRuntimeState{},
		vmQueues: map[string]chan func(){},
	}
	mgr.settings.DefaultStorageID = "ds-default"
	return mgr, dsDir
}

func TestBuildQEMUArgsSeaBIOSOVMFAndTCG(t *testing.T) {
	cfg := &VMConfig{
		VMID: 100,
		UUID: "11111111-2222-4333-8444-555555555555",
		Name: "win11-test",
		Hardware: VMHardware{
			MemoryMB: 4096,
			Sockets:  1,
			Cores:    4,
			CPUType:  "host",
			BIOS:     "ovmf",
			Machine:  "q35",
			SCSIHW:   "virtio-scsi-single",
			EFIDisk:  &VMEFIDisk{PreEnrolledKeys: true},
			TPM:      &VMTPMState{Version: "2.0"},
			Display:  VMDisplay{Type: "virtio-gpu", Keymap: "en-us"},
			Disks: []VMDisk{
				{ID: "scsi0", Format: "qcow2", Controller: "virtio-scsi-single", Discard: true, Cache: "none"},
			},
			Networks: []VMNIC{
				{ID: "net0", Bridge: "vmbr0", Model: "virtio", MAC: "02:50:51:01:02:03"},
			},
			USBController: "usb3",
			USBDevices:    []VMUSBDevice{{ID: "usb0", Mode: "vendor_product", VendorProduct: "046d:c52b"}},
			PCIDevices:    []VMPCIDevice{{ID: "hostpci0", BDF: "0000:01:00.0", ROMBar: true, PrimaryGPU: true}},
			VirtioFS:      []VMVirtioFS{{ID: "vfs0", HostPath: "/mnt/volumes/v1/@shares/Public", MountTag: "public"}},
		},
		Options: VMOptions{
			OSType:              "win11",
			KVM:                 true,
			ACPI:                true,
			TabletPointer:       true,
			GuestAgent:          VMGuestAgentOpts{Enabled: true},
			BootSplash:          "puq-lockup",
			BootSplashTimeoutMs: 3000,
		},
	}

	paths := ResolvedVMPaths{
		VMDir:         "/tmp/vm100",
		DiskPaths:     map[string]string{"scsi0": "/tmp/vm100/disks/scsi0.qcow2"},
		EFIVarsPath:   "/tmp/vm100/efivars.fd",
		QMPSock:       "/tmp/vm100/qmp.sock",
		QGASock:       "/tmp/vm100/qga.sock",
		VNCSock:       "/tmp/vm100/vnc.sock",
		TPMSock:       "/tmp/vm100/swtpm.sock",
		VirtioFSSocks: map[string]string{"vfs0": "/tmp/vm100/vfs-0.sock"},
		TapNames:      map[string]string{"net0": "tap100i0"},
		KVMAvailable:  true,
		VhostNetAvail: true,
	}

	args := BuildQEMUArgs(cfg, paths)
	joined := strings.Join(args, " ")

	for _, want := range []string{
		"type=pc-q35-10.0,accel=kvm,memory-backend=mem-ram",
		"pcie-pci-bridge,id=pci.1,bus=pcie.0,addr=0x1e",
		"hv_relaxed,hv_spinlocks=0x1fff,hv_vapic,hv_time",
		ovmfCodePUQSecboot,
		"tpm-tis,tpmdev=tpm0",
		"virtio-vga,id=vga0",
		"discard=unmap",
		"vhost=on",
		"vfio-pci,host=0000:01:00.0,id=hostpci0,x-vga=on",
		"vhost-user-fs-pci,chardev=charvfs0,tag=public",
		"org.qemu.guest_agent.0",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("expected QEMU args to contain %q\ngot: %s", want, joined)
		}
	}

	// SeaBIOS + TCG fallback checks
	cfg.Hardware.BIOS = "seabios"
	cfg.Hardware.VirtioFS = nil
	cfg.Options.KVM = false
	argsTCG := BuildQEMUArgs(cfg, paths)
	joinedTCG := strings.Join(argsTCG, " ")
	if !strings.Contains(joinedTCG, "accel=tcg") || !strings.Contains(joinedTCG, "-cpu max") {
		t.Fatalf("expected TCG fallback with -cpu max, got: %s", joinedTCG)
	}
	if !slices.Contains(argsTCG, "strict=on,menu=on,splash="+seabiosSplashLockup+",splash-time=3000") {
		t.Fatalf("expected SeaBIOS splash argument, got: %s", joinedTCG)
	}
}

func TestCheckReservedHostMemoryGuard(t *testing.T) {
	meminfo := filepath.Join(t.TempDir(), "meminfo")
	err := os.WriteFile(meminfo, []byte("MemTotal:        8388608 kB\nMemAvailable:    4194304 kB\n"), 0o644)
	if err != nil {
		t.Fatal(err)
	}
	// 4096 MB available - 3500 MB VM = 596 MB < 1024 MB reserved -> must reject
	err = CheckReservedHostMemory("db-vm", 3500, 1024, meminfo)
	if !errors.Is(err, ErrReservedHostMemoryExceeded) {
		t.Fatalf("expected ErrReservedHostMemoryExceeded, got %v", err)
	}
	if !strings.Contains(err.Error(), "Virtual Machine Manager → Settings → General → Reserved Host Memory") {
		t.Fatalf("expected UI path hint in error message, got: %v", err)
	}

	// 4096 MB available - 2048 MB VM = 2048 MB >= 1024 MB -> allowed
	if err := CheckReservedHostMemory("db-vm", 2048, 1024, meminfo); err != nil {
		t.Fatalf("unexpected error when memory is sufficient: %v", err)
	}
}

func TestDialQMPRoundTrip(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "qmp.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()

	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		_, _ = conn.Write([]byte(`{"QMP":{"version":{"qemu":{"micro":0,"minor":0,"major":10}},"capabilities":[]}}` + "\n"))
		sc := bufio.NewScanner(conn)
		for sc.Scan() {
			var req struct {
				Execute string `json:"execute"`
			}
			_ = json.Unmarshal(sc.Bytes(), &req)
			switch req.Execute {
			case "qmp_capabilities":
				_, _ = conn.Write([]byte(`{"return":{}}` + "\n"))
			case "query-status":
				_, _ = conn.Write([]byte(`{"return":{"running":true,"status":"running"}}` + "\n"))
				_, _ = conn.Write([]byte(`{"event":"SHUTDOWN","data":{"guest":true}}` + "\n"))
			}
		}
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	qmp, err := DialQMP(ctx, sock)
	if err != nil {
		t.Fatalf("DialQMP failed: %v", err)
	}
	defer func() { _ = qmp.Close() }()

	st, err := qmp.QueryStatus(ctx)
	if err != nil || st != "running" {
		t.Fatalf("expected running status, got %q err=%v", st, err)
	}
	select {
	case evt := <-qmp.Events():
		if evt.Event != "SHUTDOWN" {
			t.Fatalf("expected SHUTDOWN event, got %q", evt.Event)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for QMP event")
	}
}

func TestVMCRUDDualPersistenceProtectionAndRBAC(t *testing.T) {
	mgr, dsDir := newTestManager(t)
	ctx := context.Background()

	created, err := mgr.CreateVM(ctx, VMConfig{
		Name: "Alpine Lab",
		Hardware: VMHardware{
			MemoryMB: 1024,
			Sockets:  1,
			Cores:    2,
			BIOS:     "ovmf",
			Disks: []VMDisk{
				{ID: "scsi0", Format: "qcow2", Controller: "virtio-scsi-single", SizeBytes: 0},
			},
		},
		Options: VMOptions{
			Protection: true,
		},
		Permissions: VMPermissions{
			AllowedUsers: []string{"alice"},
		},
	}, "admin")
	if err != nil {
		t.Fatalf("CreateVM failed: %v", err)
	}
	if created.UUID == "" || created.Generation != 1 {
		t.Fatalf("unexpected created VM metadata: %+v", created)
	}

	// Verify folder vm.json & efivars.fd exist alongside vault persistence
	vmJSONPath := filepath.Join(dsDir, created.VMDirRel, "vm.json")
	if _, err := os.Stat(vmJSONPath); err != nil {
		t.Fatalf("expected vm.json at %s: %v", vmJSONPath, err)
	}
	if _, err := os.Stat(filepath.Join(dsDir, created.VMDirRel, "efivars.fd")); err != nil {
		t.Fatalf("expected efivars.fd to be initialized: %v", err)
	}

	// RBAC check
	if len(mgr.ListVMs("alice", false, nil)) != 1 {
		t.Fatal("expected alice to see permitted VM")
	}
	if len(mgr.ListVMs("bob", false, nil)) != 0 {
		t.Fatal("expected bob not to see unpermitted VM")
	}

	// Protection check
	if err := mgr.DeleteVM(created.UUID, true, "admin"); err == nil || !strings.Contains(err.Error(), "Protection") {
		t.Fatalf("expected Protection error on delete, got %v", err)
	}

	created.Options.Protection = false
	updated, err := mgr.UpdateVM(ctx, created.UUID, *created, "admin")
	if err != nil || updated.Generation != 2 {
		t.Fatalf("UpdateVM failed: err=%v gen=%d", err, updated.Generation)
	}
	if err := mgr.DeleteVM(created.UUID, true, "admin"); err != nil {
		t.Fatalf("DeleteVM failed after disabling Protection: %v", err)
	}
}

func TestVMABinaryWriteInspectExtractRoundTrip(t *testing.T) {
	tmp := t.TempDir()
	srcDisk := filepath.Join(tmp, "disk0.raw")
	// 256 KiB sparse disk with non-zero patterns at cluster 0 and cluster 3
	diskData := make([]byte, 256*1024)
	copy(diskData[0:16], []byte("PUQNAS-BOOT-HDR!"))
	copy(diskData[196608+4096:196608+4096+12], []byte("CLUSTER-3-S1"))
	if err := os.WriteFile(srcDisk, diskData, 0o644); err != nil {
		t.Fatal(err)
	}

	vmaPath := filepath.Join(tmp, "backup.vma")
	vf, err := os.Create(vmaPath)
	if err != nil {
		t.Fatal(err)
	}
	configs := map[string]string{
		"qemu-server.conf": "name: pve-migrated\nmemory: 2048\nsockets: 1\ncores: 2\nbios: ovmf\nmachine: q35\nscsihw: virtio-scsi-single\nscsi0: local-lvm:vm-100-disk-0,discard=on,iothread=1,size=256K\nnet0: virtio=AA:BB:CC:DD:EE:FF,bridge=vmbr0,tag=20,firewall=1\n",
	}
	devs := []VMADeviceInfo{
		{DevID: 1, Name: "drive-scsi0", Size: uint64(len(diskData)), OutPath: srcDisk},
	}
	if err := WriteVMA(vf, configs, devs); err != nil {
		_ = vf.Close()
		t.Fatalf("WriteVMA failed: %v", err)
	}
	_ = vf.Close()

	insp, err := InspectVMA(vmaPath)
	if err != nil {
		t.Fatalf("InspectVMA failed: %v", err)
	}
	if insp.ParsedVM == nil || insp.ParsedVM.Name != "pve-migrated" || insp.ParsedVM.Hardware.BIOS != "ovmf" || insp.ParsedVM.Hardware.Machine != "q35" {
		t.Fatalf("unexpected ParsedVM from VMA: %+v", insp.ParsedVM)
	}
	if len(insp.ParsedVM.Hardware.Networks) != 1 || insp.ParsedVM.Hardware.Networks[0].VLANTag != 20 || !insp.ParsedVM.Hardware.Networks[0].Firewall {
		t.Fatalf("unexpected parsed NIC from VMA: %+v", insp.ParsedVM.Hardware.Networks)
	}

	extDir := filepath.Join(tmp, "extracted")
	extRes, err := ExtractVMA(vmaPath, extDir, nil)
	if err != nil {
		t.Fatalf("ExtractVMA failed: %v", err)
	}
	if len(extRes.Devices) != 1 {
		t.Fatalf("expected 1 extracted device, got %d", len(extRes.Devices))
	}
	gotData, err := os.ReadFile(extRes.Devices[0].OutPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(gotData) != len(diskData) {
		t.Fatalf("extracted disk length mismatch: %d != %d", len(gotData), len(diskData))
	}
	if string(gotData[0:16]) != "PUQNAS-BOOT-HDR!" || string(gotData[196608+4096:196608+4096+12]) != "CLUSTER-3-S1" {
		t.Fatal("extracted disk content mismatch")
	}
}

func TestBuildVMFirewallNFTAndCloudInitISO(t *testing.T) {
	testUUID := "11111111-2222-4333-8444-555555555555"
	vms := map[string]*VMConfig{
		testUUID: {
			UUID: testUUID,
			Hardware: VMHardware{
				Networks: []VMNIC{
					{ID: "net0", Bridge: "vmbr0", Firewall: true},
				},
			},
			Firewall: VMFirewallConfig{
				Options: VMFirewallOptions{
					Enabled:      true,
					DHCP:         true,
					NDP:          true,
					InputPolicy:  "DROP",
					OutputPolicy: "ACCEPT",
				},
				Aliases: []VMFirewallAlias{
					{Name: "admin_lan", CIDR: "192.168.131.0/24"},
				},
				Rules: []VMFirewallRule{
					{ID: "r1", Enabled: true, Direction: "IN", Action: "ACCEPT", Protocol: "tcp", DPort: "22", Source: "admin_lan", Log: true},
				},
			},
		},
	}

	nft := BuildVMFirewallNFT(vms)
	for _, want := range []string{
		"table bridge puqnas_vm_fw",
		`iifname "tap11111111i0" jump vm_11111111_out`,
		`oifname "tap11111111i0" jump vm_11111111_in`,
		`ip saddr 192.168.131.0/24 tcp dport 22 log prefix "PUQVMFW:11111111: " accept`,
	} {
		if !strings.Contains(nft, want) {
			t.Fatalf("expected nftables script to contain %q\ngot:\n%s", want, nft)
		}
	}

	iso := BuildCIDataISO("cidata", []isoFileEntry{
		{Name: "meta-data", Data: []byte("instance-id: vm-100\n")},
		{Name: "user-data", Data: []byte("#cloud-config\nuser: ubuntu\n")},
		{Name: "network-config", Data: []byte("version: 2\n")},
	})
	if len(iso) < 24*isoSectorSize {
		t.Fatalf("expected ISO >= 24 sectors, got %d bytes", len(iso))
	}
	pvd := iso[16*isoSectorSize : 17*isoSectorSize]
	if string(pvd[1:6]) != "CD001" || !strings.HasPrefix(string(pvd[40:72]), "cidata") {
		t.Fatalf("invalid ISO9660 PVD header: magic=%q label=%q", string(pvd[1:6]), string(pvd[40:72]))
	}
	svd := iso[17*isoSectorSize : 18*isoSectorSize]
	if svd[0] != 2 || string(svd[1:6]) != "CD001" || svd[88] != 0x25 || svd[89] != 0x2F || svd[90] != 0x45 {
		t.Fatal("invalid Joliet SVD header")
	}
}

func TestManagerHandlerNoMuxPanic(t *testing.T) {
	mgr, _ := newTestManager(t)
	h := mgr.Handler()
	if h == nil {
		t.Fatal("expected non-nil http.Handler")
	}

	// Unauthenticated request must be rejected with 401
	unauthReq := httptest.NewRequest(http.MethodGet, "/api/v1/vms/operations", nil)
	unauthRec := httptest.NewRecorder()
	h.ServeHTTP(unauthRec, unauthReq)
	if unauthRec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated GET /api/v1/vms/operations status=%d, want 401", unauthRec.Code)
	}

	// Verify operations list & clear-completed pre-mux routes respond cleanly
	req := httptest.NewRequest(http.MethodGet, "/api/v1/vms/operations", nil)
	req.Header.Set("X-PUQ-User", "admin")
	req.Header.Set("X-PUQ-Is-Admin", "true")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/vms/operations status=%d body=%s", rec.Code, rec.Body.String())
	}

	req2 := httptest.NewRequest(http.MethodPost, "/api/v1/vms/operations/clear-completed", nil)
	req2.Header.Set("X-PUQ-User", "admin")
	req2.Header.Set("X-PUQ-Is-Admin", "true")
	rec2 := httptest.NewRecorder()
	h.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusOK {
		t.Fatalf("POST /api/v1/vms/operations/clear-completed status=%d body=%s", rec2.Code, rec2.Body.String())
	}
}

func TestBackupProtectionLockAndRetention(t *testing.T) {
	mgr, dsDir := newTestManager(t)
	bkpDir := filepath.Join(dsDir, "backups")
	if err := os.MkdirAll(bkpDir, 0o755); err != nil {
		t.Fatal(err)
	}
	b1 := filepath.Join(bkpDir, "puqdump-qemu-100-2026_01_01-01_00_00.vma.zst")
	b2 := filepath.Join(bkpDir, "puqdump-qemu-100-2026_01_02-01_00_00.vma.zst")
	_ = os.WriteFile(b1, []byte("old-protected"), 0o644)
	_ = os.WriteFile(b2, []byte("new"), 0o644)
	oldTime := time.Now().Add(-48 * time.Hour)
	_ = os.Chtimes(b1, oldTime, oldTime)

	if err := mgr.SetBackupProtected(b1, true, "admin"); err != nil {
		t.Fatalf("SetBackupProtected: %v", err)
	}
	if err := mgr.DeleteVMBackup(b1, "admin"); err == nil || !strings.Contains(strings.ToLower(err.Error()), "protected") {
		t.Fatalf("expected protected error on delete, got: %v", err)
	}
	PruneVMBackupsRetention(bkpDir, "", 100, VMBackupRetention{KeepLast: 1})
	if _, err := os.Stat(b1); err != nil {
		t.Fatalf("protected backup %s must survive retention pruning: %v", b1, err)
	}
	if err := mgr.SetBackupProtected(b1, false, "admin"); err != nil {
		t.Fatalf("unprotect: %v", err)
	}
	if err := mgr.DeleteVMBackup(b1, "admin"); err != nil {
		t.Fatalf("delete after unprotect: %v", err)
	}
}

func TestDatastoreContentTypesAndInspect(t *testing.T) {
	mgr, dsDir := newTestManager(t)
	ctx := context.Background()
	isoRoot := filepath.Join(dsDir, "iso-store")
	if err := ensureDatastoreLayout(isoRoot, false); err != nil {
		t.Fatal(err)
	}
	mgr.mu.Lock()
	mgr.datastores["iso-only"] = &VMDatastore{
		ID:           "iso-only",
		Name:         "ISO Vault",
		Type:         "folder",
		Scope:        "local",
		Enabled:      true,
		Path:         isoRoot,
		Mounted:      true,
		Status:       "healthy",
		ContentTypes: []string{"iso"},
	}
	mgr.mu.Unlock()
	ds, err := mgr.UpdateDatastore(ctx, "iso-only", AddDatastoreRequest{
		Name:         "ISO Vault",
		ContentTypes: []string{"iso"},
	})
	if err != nil {
		t.Fatalf("UpdateDatastore: %v", err)
	}
	if len(ds.ContentTypes) != 1 || ds.ContentTypes[0] != "iso" {
		t.Fatalf("unexpected content types: %+v", ds.ContentTypes)
	}
	_ = os.WriteFile(filepath.Join(ds.Path, "isos", "alpine.iso"), []byte("iso-data"), 0o644)
	contents, err := mgr.InspectDatastoreContents(ctx, "iso-only")
	if err != nil {
		t.Fatalf("InspectDatastoreContents: %v", err)
	}
	if len(contents.ISOs) != 1 || contents.ISOs[0].Name != "alpine.iso" {
		t.Fatalf("expected alpine.iso in contents, got %+v", contents.ISOs)
	}
}

func TestBackupSchedulerAndLiveColdPlugGuard(t *testing.T) {
	mgr, dsDir := newTestManager(t)
	bkpRoot := filepath.Join(dsDir, "bkp-store")
	if err := ensureDatastoreLayout(bkpRoot, false); err != nil {
		t.Fatal(err)
	}
	mgr.mu.Lock()
	mgr.datastores["bkp-store"] = &VMDatastore{
		ID:           "bkp-store",
		Name:         "Backups",
		Type:         "folder",
		Scope:        "local",
		Enabled:      true,
		Path:         bkpRoot,
		Mounted:      true,
		Status:       "healthy",
		ContentTypes: []string{"backup"},
	}
	mgr.mu.Unlock()
	job, err := mgr.UpsertBackupJob(VMBackupScheduleJob{
		Enabled:       true,
		StorageID:     "bkp-store",
		Schedule:      "sun 04:00",
		SelectionMode: "all",
		Mode:          "snapshot",
		Compress:      "zstd",
		NoteTemplate:  "{{guestname}}-{{vmid}}",
	}, "admin")
	if err != nil {
		t.Fatalf("UpsertBackupJob: %v", err)
	}
	if job.NextRunAt == "" {
		t.Fatal("expected NextRunAt to be computed")
	}
	note := expandBackupNoteTemplate(job.NoteTemplate, "11111111-2222-4333-8444-555555555555", "alpine", "nas1")
	if note != "alpine-11111111" {
		t.Fatalf("unexpected expanded note: %q", note)
	}
	if got := mgr.ListBackupJobs(); len(got) != 1 {
		t.Fatalf("expected 1 backup job, got %d", len(got))
	}

	cur := &VMConfig{Hardware: VMHardware{Sockets: 1, Cores: 2, MemoryMB: 1024}}
	next := cloneVMConfig(cur)
	next.Hardware.MemoryMB = 2048
	if err := validateLiveVMUpdate(cur, next); err == nil {
		t.Fatal("expected cold-plug guard to reject memory change while running")
	}
	next.Hardware.MemoryMB = 1024
	if err := validateLiveVMUpdate(cur, next); err != nil {
		t.Fatalf("expected identical hardware to pass live update check, got: %v", err)
	}
}

func TestUnusedDisksDetachAttachDeleteAndOrphanDiscovery(t *testing.T) {
	mgr, dsDir := newTestManager(t)
	ctx := context.Background()
	vmDir := filepath.Join(dsDir, "vms/105-unused-test")
	_ = os.MkdirAll(filepath.Join(vmDir, "disks"), 0o755)
	d0Path := filepath.Join(vmDir, "disks/scsi0.qcow2")
	orphanPath := filepath.Join(vmDir, "disks/orphan.qcow2")
	_ = os.WriteFile(d0Path, []byte("qcow-stub-0"), 0o644)
	_ = os.WriteFile(orphanPath, []byte("qcow-stub-orphan"), 0o644)

	vmUUID105 := "11111111-2222-4333-8444-555555555555"
	cfg := VMConfig{
		VMID:      105,
		UUID:      vmUUID105,
		Name:      "unused-test",
		PathMode:  "datastore",
		StorageID: defaultVMDatastoreID,
		VMDirRel:  "vms/105-unused-test",
		Hardware: VMHardware{
			MemoryMB: 1024,
			Sockets:  1,
			Cores:    2,
			SCSIHW:   "virtio-scsi-single",
			Disks: []VMDisk{
				{
					ID:         "scsi0",
					StorageID:  defaultVMDatastoreID,
					VolumeRef:  "vms/105-unused-test/disks/scsi0.qcow2",
					Format:     "qcow2",
					SizeBytes:  10 * 1024 * 1024 * 1024,
					Controller: "virtio-scsi-single",
					Backup:     true,
				},
			},
		},
	}
	mgr.mu.Lock()
	mgr.vms[vmUUID105] = &cfg
	mgr.mu.Unlock()

	mgr.reconcileAllUnusedDisks()
	mgr.mu.RLock()
	if len(mgr.vms[vmUUID105].Hardware.UnusedDisks) != 1 || mgr.vms[vmUUID105].Hardware.UnusedDisks[0].ID != "unused0" {
		t.Fatalf("expected orphan.qcow2 to be discovered as unused0, got %+v", mgr.vms[vmUUID105].Hardware.UnusedDisks)
	}
	mgr.mu.RUnlock()

	if _, err := mgr.DetachVMDisk(ctx, vmUUID105, "scsi0", "admin"); err != nil {
		t.Fatalf("DetachVMDisk: %v", err)
	}
	if _, err := os.Stat(d0Path); err != nil {
		t.Fatalf("DetachVMDisk must keep backing file on disk: %v", err)
	}
	mgr.mu.RLock()
	if len(mgr.vms[vmUUID105].Hardware.Disks) != 0 || len(mgr.vms[vmUUID105].Hardware.UnusedDisks) != 2 {
		t.Fatalf("expected 0 disks & 2 unused, got disks=%d unused=%d", len(mgr.vms[vmUUID105].Hardware.Disks), len(mgr.vms[vmUUID105].Hardware.UnusedDisks))
	}
	mgr.mu.RUnlock()

	if _, err := mgr.AttachUnusedDisk(ctx, vmUUID105, "unused1", AttachUnusedDiskRequest{Controller: "virtio-blk", Backup: true}, "admin"); err != nil {
		t.Fatalf("AttachUnusedDisk: %v", err)
	}
	mgr.mu.RLock()
	if len(mgr.vms[vmUUID105].Hardware.Disks) != 1 || mgr.vms[vmUUID105].Hardware.Disks[0].ID != "virtio0" {
		t.Fatalf("expected re-attached disk at virtio0, got %+v", mgr.vms[vmUUID105].Hardware.Disks)
	}
	mgr.mu.RUnlock()

	if _, err := mgr.DeleteUnusedDisk(ctx, vmUUID105, "unused0", "admin"); err != nil {
		t.Fatalf("DeleteUnusedDisk: %v", err)
	}
	if _, err := os.Stat(orphanPath); !os.IsNotExist(err) {
		t.Fatalf("expected orphan.qcow2 to be physically deleted, stat err=%v", err)
	}
}

func TestCloudInitOverhaulAndNoIDECollision(t *testing.T) {
	mgr, dsDir := newTestManager(t)
	vmDir := filepath.Join(dsDir, "vms/106-ci")
	_ = os.MkdirAll(vmDir, 0o755)
	mgr.mu.Lock()
	mgr.secrets.CloudInitPasswords["22222222-3333-4444-8555-666666666666"] = "SuperSecret123!"
	mgr.mu.Unlock()

	cfg := &VMConfig{
		VMID:       106,
		UUID:       "22222222-3333-4444-8555-666666666666",
		Generation: 3,
		Name:       "ci-ubuntu",
		Hardware: VMHardware{
			MemoryMB: 2048,
			Sockets:  1,
			Cores:    2,
			Machine:  "i440fx",
			BIOS:     "seabios",
			CDROMs: []VMCDROM{
				{Slot: "ide2", ISOPath: "/tmp/boot.iso", Role: "boot"},
				{Slot: "ide3", ISOPath: "/tmp/extra.iso", Role: "driver"},
			},
			Networks: []VMNIC{
				{ID: "net0", Bridge: "vmbr0", Model: "virtio", MAC: "02:50:51:AA:BB:CC"},
			},
			CloudInit: &VMCloudInit{
				Enabled:       true,
				Slot:          "ide3",
				Hostname:      "web01",
				Username:      "deploy",
				SSHPublicKeys: "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAItest",
				IPConfigs:     map[string]string{"net0": "ip=10.10.0.50/24,gw=10.10.0.1"},
				DNSServers:    "1.1.1.1,8.8.8.8",
				DNSDomain:     "internal.lan",
			},
		},
	}

	isoPath, err := mgr.EnsureCloudInitISO(cfg, vmDir)
	if err != nil {
		t.Fatalf("EnsureCloudInitISO: %v", err)
	}
	if _, err := os.Stat(isoPath); err != nil {
		t.Fatalf("cloudinit.iso missing: %v", err)
	}
	prev := mgr.PreviewCloudInit(cfg, vmDir)
	if !strings.Contains(prev.UserData, "users:") || !strings.Contains(prev.UserData, "passwd: <REDACTED-HASH>") {
		t.Fatalf("unexpected redacted preview user-data:\n%s", prev.UserData)
	}
	if !strings.Contains(prev.NetworkConfig, "set-name: eth0") || !strings.Contains(prev.NetworkConfig, "10.10.0.50/24") {
		t.Fatalf("unexpected network-config:\n%s", prev.NetworkConfig)
	}

	args := BuildQEMUArgs(cfg, ResolvedVMPaths{
		VMDir:     vmDir,
		ISOPaths:  map[string]string{"ide2": "/tmp/boot.iso", "ide3": "/tmp/extra.iso"},
		CloudInit: isoPath,
	})
	joined := strings.Join(args, " ")
	if strings.Contains(joined, "bus=ide.1,unit=1,drive=drive-ide3") && strings.Contains(joined, "bus=ide.1,unit=1,drive=drive-cloudinit") {
		t.Fatalf("IDE unit collision detected between CD-ROM and Cloud-Init:\n%s", joined)
	}
}

func TestStorageContentMoveISOAndPersistentOperations(t *testing.T) {
	mgr, dsDir := newTestManager(t)
	ctx := context.Background()
	srcRoot := filepath.Join(dsDir, "src-iso")
	dstRoot := filepath.Join(dsDir, "dst-iso")
	_ = ensureDatastoreLayout(srcRoot, false)
	_ = ensureDatastoreLayout(dstRoot, false)

	mgr.mu.Lock()
	mgr.datastores["src-iso"] = &VMDatastore{ID: "src-iso", Name: "SrcISO", Type: "folder", Enabled: true, Path: srcRoot, Mounted: true, Status: "healthy", ContentTypes: []string{"iso"}}
	mgr.datastores["dst-iso"] = &VMDatastore{ID: "dst-iso", Name: "DstISO", Type: "folder", Enabled: true, Path: dstRoot, Mounted: true, Status: "healthy", ContentTypes: []string{"iso"}}
	mgr.mu.Unlock()

	srcFile := filepath.Join(srcRoot, "isos", "debian.iso")
	if err := os.WriteFile(srcFile, []byte("debian-iso-bytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	op, err := mgr.StartMoveStorageContent(MoveStorageContentRequest{
		Kind:            "iso",
		SourceStorageID: "src-iso",
		FilePath:        srcFile,
		TargetStorageID: "dst-iso",
		DeleteSource:    true,
	}, "admin")
	if err != nil {
		t.Fatalf("StartMoveStorageContent: %v", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		cur, ok := mgr.GetOperation(op.ID)
		if ok && cur.Status == "completed" {
			break
		}
		if ok && cur.Status == "failed" {
			t.Fatalf("move failed: %s", cur.Error)
		}
		time.Sleep(25 * time.Millisecond)
	}
	dstFile := filepath.Join(dstRoot, "isos", "debian.iso")
	if _, err := os.Stat(dstFile); err != nil {
		t.Fatalf("expected %s to exist after move: %v", dstFile, err)
	}
	if _, err := os.Stat(srcFile); !os.IsNotExist(err) {
		t.Fatalf("expected %s to be removed when DeleteSource=true", srcFile)
	}
	_ = ctx
}

func TestBackupScheduleCalendarAndCronParser(t *testing.T) {
	base := time.Date(2026, 3, 10, 12, 10, 0, 0, time.UTC) // Tuesday 12:10 UTC
	cases := []struct {
		expr string
		want time.Time
	}{
		{"*:00/30", time.Date(2026, 3, 10, 12, 30, 0, 0, time.UTC)},
		{"00/2:00", time.Date(2026, 3, 10, 14, 0, 0, 0, time.UTC)},
		{"21:00", time.Date(2026, 3, 10, 21, 0, 0, 0, time.UTC)},
		{"02:30, 22:30", time.Date(2026, 3, 10, 22, 30, 0, 0, time.UTC)},
		{"2,22:30", time.Date(2026, 3, 10, 22, 30, 0, 0, time.UTC)},
		{"mon..fri 00:00", time.Date(2026, 3, 11, 0, 0, 0, 0, time.UTC)},
		{"mon..fri 00/1:00", time.Date(2026, 3, 10, 13, 0, 0, 0, time.UTC)},
		{"mon..fri 07..18:00/15", time.Date(2026, 3, 10, 12, 15, 0, 0, time.UTC)},
		{"sun 01:00", time.Date(2026, 3, 15, 1, 0, 0, 0, time.UTC)},
		{"*-01 00:00", time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC)},
		{"sat *-1..7 15:00", time.Date(2026, 4, 4, 15, 0, 0, 0, time.UTC)},
		{"*-01-01 00:00", time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)},
		{"0 3 * * 1-5", time.Date(2026, 3, 11, 3, 0, 0, 0, time.UTC)},
		{"tue,thu 14:45", time.Date(2026, 3, 10, 14, 45, 0, 0, time.UTC)},
	}
	for _, tc := range cases {
		got, err := ComputeNextBackupRunChecked(tc.expr, base)
		if err != nil {
			t.Fatalf("ComputeNextBackupRunChecked(%q): unexpected err: %v", tc.expr, err)
		}
		if !got.Equal(tc.want) {
			t.Fatalf("ComputeNextBackupRunChecked(%q) = %s, want %s", tc.expr, got.Format(time.RFC3339), tc.want.Format(time.RFC3339))
		}
	}

	mgr, _ := newTestManager(t)
	if _, err := mgr.UpsertBackupJob(VMBackupScheduleJob{
		StorageID: "ds-default",
		Schedule:  "invalid-schedule-xyz",
		Enabled:   true,
	}, "admin"); err == nil {
		t.Fatal("expected UpsertBackupJob to reject invalid schedule expression")
	}
	job, err := mgr.UpsertBackupJob(VMBackupScheduleJob{
		StorageID: "ds-default",
		Schedule:  "mon..fri 00:00",
		Enabled:   true,
	}, "admin")
	if err != nil {
		t.Fatalf("UpsertBackupJob valid preset: %v", err)
	}
	if job.NextRunAt == "" {
		t.Fatal("expected NextRunAt to be populated")
	}
}

func getTestVMConfig(mgr *Manager, vmUUID string) (*VMConfig, bool) {
	mgr.mu.RLock()
	defer mgr.mu.RUnlock()
	cfg, ok := mgr.vms[vmUUID]
	if !ok || cfg == nil {
		return nil, false
	}
	cp := *cfg
	cp.Hardware.Disks = append([]VMDisk(nil), cfg.Hardware.Disks...)
	cp.Hardware.UnusedDisks = append([]VMUnusedDisk(nil), cfg.Hardware.UnusedDisks...)
	return &cp, true
}

func TestAsyncUpdateDeduplicationAndVaultCoalescing(t *testing.T) {
	mgr, _ := newTestManager(t)
	ctx := context.Background()
	cfg := VMConfig{
		VMID: 200,
		Name: "perm-burst-vm",
		Hardware: VMHardware{
			MemoryMB: 512,
			Sockets:  1,
			Cores:    1,
			Machine:  "q35",
			BIOS:     "seabios",
			SCSIHW:   "virtio-scsi-single",
		},
	}
	created, err := mgr.CreateVM(ctx, cfg, "admin")
	if err != nil {
		t.Fatalf("CreateVM: %v", err)
	}

	var acceptedOp *VMOperation
	var conflicts int
	for i := 0; i < 25; i++ {
		mod := *created
		mod.Permissions.AllowedUsers = []string{"alice"}
		_, op, err := mgr.StartUpdateVMAsync(created.UUID, mod, "permissions", "admin")
		if errors.Is(err, ErrOperationConflict) {
			conflicts++
			continue
		}
		if err != nil {
			t.Fatalf("unexpected error on StartUpdateVMAsync #%d: %v", i, err)
		}
		acceptedOp = op
	}
	if acceptedOp == nil {
		t.Fatal("expected at least 1 accepted async update operation")
	}

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		cur, ok := mgr.GetOperation(acceptedOp.ID)
		if ok && cur.Status == "completed" {
			break
		}
		if ok && cur.Status == "failed" {
			t.Fatalf("async update failed: %s", cur.Error)
		}
		time.Sleep(15 * time.Millisecond)
	}
	if cur, _ := mgr.GetOperation(acceptedOp.ID); cur.Status != "completed" {
		t.Fatalf("expected operation completed, got %+v", cur)
	}
	if flusher, ok := mgr.store.(interface{ Flush() error }); ok {
		if err := flusher.Flush(); err != nil {
			t.Fatalf("store.Flush: %v", err)
		}
	}
	gotVM, ok := getTestVMConfig(mgr, created.UUID)
	if !ok {
		t.Fatal("getTestVMConfig returned false")
	}
	if !slices.Contains(gotVM.Permissions.AllowedUsers, "alice") {
		t.Fatalf("expected Permissions.AllowedUsers updated with alice, got %+v (conflicts=%d)", gotVM.Permissions, conflicts)
	}
}

func TestUniqueDiskFilenamesFormatMigrationReassignAndKeepDisksDelete(t *testing.T) {
	if _, err := exec.LookPath("qemu-img"); err != nil {
		t.Skip("qemu-img not installed")
	}
	mgr, dsDir := newTestManager(t)
	ctx := context.Background()

	vmA, err := mgr.CreateVM(ctx, VMConfig{
		Name: "vm-alpha",
		Hardware: VMHardware{
			MemoryMB: 512,
			Sockets:  1,
			Cores:    1,
			Machine:  "q35",
			BIOS:     "seabios",
			SCSIHW:   "virtio-scsi-single",
			Disks:    []VMDisk{{ID: "scsi0", StorageID: "ds-default", SizeBytes: 1 << 30, Format: "qcow2", Controller: "virtio-scsi-single"}},
		},
	}, "admin")
	if err != nil {
		t.Fatalf("CreateVM alpha: %v", err)
	}
	vmB, err := mgr.CreateVM(ctx, VMConfig{
		Name: "vm-beta",
		Hardware: VMHardware{
			MemoryMB: 512,
			Sockets:  1,
			Cores:    1,
			Machine:  "q35",
			BIOS:     "seabios",
			SCSIHW:   "virtio-scsi-single",
			Disks:    []VMDisk{{ID: "scsi0", StorageID: "ds-default", SizeBytes: 1 << 30, Format: "qcow2", Controller: "virtio-scsi-single"}},
		},
	}, "admin")
	if err != nil {
		t.Fatalf("CreateVM beta: %v", err)
	}

	d0 := vmA.Hardware.Disks[0]
	if d0.DiskUUID == "" || !strings.HasPrefix(filepath.Base(d0.VolumeRef), "disk-") || !strings.HasSuffix(d0.VolumeRef, ".qcow2") {
		t.Fatalf("expected unique disk-<uuid>.qcow2 naming, got DiskUUID=%q VolumeRef=%q", d0.DiskUUID, d0.VolumeRef)
	}

	if err := mgr.MoveVMDisk(ctx, vmA.UUID, "scsi0", "ds-default", "qcow2", true, "admin"); err == nil {
		t.Fatal("expected same-storage + same-format MoveVMDisk to be rejected")
	}
	if err := mgr.MoveVMDisk(ctx, vmA.UUID, "scsi0", "ds-default", "raw", true, "admin"); err != nil {
		t.Fatalf("same-storage qcow2->raw MoveVMDisk failed: %v", err)
	}
	gotA, _ := getTestVMConfig(mgr, vmA.UUID)
	if gotA.Hardware.Disks[0].Format != "raw" || !strings.HasSuffix(gotA.Hardware.Disks[0].VolumeRef, ".raw") {
		t.Fatalf("expected scsi0 converted to raw, got %+v", gotA.Hardware.Disks[0])
	}

	// Add second disk scsi1 on vmA, detach to unused0, and reassign to vmB.
	modA := *gotA
	modA.Hardware.Disks = append(modA.Hardware.Disks, VMDisk{ID: "scsi1", StorageID: "ds-default", SizeBytes: 1 << 30, Format: "qcow2", Controller: "virtio-scsi-single"})
	if _, err := mgr.UpdateVM(ctx, vmA.UUID, modA, "admin"); err != nil {
		t.Fatalf("UpdateVM add scsi1: %v", err)
	}
	if _, err := mgr.DetachVMDisk(ctx, vmA.UUID, "scsi1", "admin"); err != nil {
		t.Fatalf("DetachVMDisk scsi1: %v", err)
	}
	gotA, _ = getTestVMConfig(mgr, vmA.UUID)
	if len(gotA.Hardware.UnusedDisks) != 1 || gotA.Hardware.UnusedDisks[0].ID != "unused0" {
		t.Fatalf("expected unused0 after detach, got %+v", gotA.Hardware.UnusedDisks)
	}

	reassignOp, err := mgr.StartReassignDiskOperation(ReassignDiskRequest{
		SourceVMUUID: vmA.UUID,
		UnusedID:     "unused0",
		TargetVMUUID: vmB.UUID,
		Attach:       true,
		Controller:   "virtio-scsi-single",
	}, "admin")
	if err != nil {
		t.Fatalf("StartReassignDiskOperation unused0: %v", err)
	}
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); {
		cur, ok := mgr.GetOperation(reassignOp.ID)
		if ok && cur.Status == "completed" {
			break
		}
		if ok && cur.Status == "failed" {
			t.Fatalf("reassign failed: %s", cur.Error)
		}
		time.Sleep(25 * time.Millisecond)
	}
	gotA, _ = getTestVMConfig(mgr, vmA.UUID)
	gotB, _ := getTestVMConfig(mgr, vmB.UUID)
	if len(gotA.Hardware.UnusedDisks) != 0 || len(gotB.Hardware.Disks) != 2 {
		t.Fatalf("expected vmA unused=0 and vmB disks=2, got vmA=%d vmB=%d", len(gotA.Hardware.UnusedDisks), len(gotB.Hardware.Disks))
	}

	// Delete vmA with purge=false -> disk preserved in dsDir/images/ as orphan, then reassigned to vmB.
	if err := mgr.DeleteVM(vmA.UUID, false, "admin"); err != nil {
		t.Fatalf("DeleteVM(vmA, purge=false): %v", err)
	}
	contents, err := mgr.InspectDatastoreContents(ctx, "ds-default")
	if err != nil {
		t.Fatalf("InspectDatastoreContents: %v", err)
	}
	var orphanPath string
	for _, d := range contents.Disks {
		if d.Orphan && strings.HasPrefix(d.FileName, "disk-") {
			orphanPath = d.FilePath
			break
		}
	}
	if orphanPath == "" || !strings.HasPrefix(orphanPath, filepath.Join(dsDir, "images")) {
		t.Fatalf("expected orphan disk preserved in %s/images, got %+v", dsDir, contents.Disks)
	}
	orphanOp, err := mgr.StartReassignDiskOperation(ReassignDiskRequest{
		SourceStorageID: "ds-default",
		FilePath:        orphanPath,
		TargetVMUUID:    vmB.UUID,
		Attach:          false,
	}, "admin")
	if err != nil {
		t.Fatalf("StartReassignDiskOperation orphan: %v", err)
	}
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); {
		cur, ok := mgr.GetOperation(orphanOp.ID)
		if ok && cur.Status == "completed" {
			break
		}
		if ok && cur.Status == "failed" {
			t.Fatalf("orphan reassign failed: %s", cur.Error)
		}
		time.Sleep(25 * time.Millisecond)
	}
	gotB, _ = getTestVMConfig(mgr, vmB.UUID)
	if len(gotB.Hardware.UnusedDisks) != 1 {
		t.Fatalf("expected 1 unused disk on vmB after orphan reassign, got %+v", gotB.Hardware.UnusedDisks)
	}
}

func TestLegacyVMIDToUUIDMigrationAndValidationAndPBSRemoval(t *testing.T) {
	// 1. Snapshot name strict validation
	for _, bad := range []string{"", "   ", "\u0441\u043d\u0438\u043c\u043e\u043a", "snap shot", "-bad", "bad/name"} {
		if _, err := validateSnapshotName(bad); err == nil {
			t.Fatalf("expected validateSnapshotName(%q) to fail", bad)
		}
	}
	for _, good := range []string{"pre-upgrade", "snap_01.ok"} {
		if got, err := validateSnapshotName(good); err != nil || got != good {
			t.Fatalf("expected validateSnapshotName(%q) to succeed, got %q, err=%v", good, got, err)
		}
	}

	// 2. initialPhaseForOperation never returns "Starting" for non-start operations
	for _, tc := range []struct {
		kind   string
		action string
	}{
		{"vm_options", "update"},
		{"vm_permissions", "update"},
		{"vm_snapshot", "snapshot"},
		{"disk_move", "move"},
	} {
		ph := initialPhaseForOperation(tc.kind, tc.action, false)
		if strings.EqualFold(ph, "Starting") {
			t.Fatalf("initialPhaseForOperation(%q, %q) must not return Starting, got %q", tc.kind, tc.action, ph)
		}
	}

	// 3. Legacy VMID -> UUID migration in VaultMetadataStore.LoadAll
	vc := newMemVaultClient()
	store := NewVaultMetadataStore(vc)
	legacyUUID := "eab47581-aa37-4131-820e-74a7e029752e"
	legacyRegistry := fmt.Sprintf(`[{
		"schema_version": 1,
		"vmid": 111,
		"uuid": %q,
		"name": "puq-vm-1",
		"vm_dir_rel": "vms/111-puq-vm-1"
	}]`, legacyUUID)
	legacySecrets := `{"cloud_init_passwords": {"111": "pass123"}}`
	legacyJobs := `[{"id": "job1", "selection_mode": "include", "vmids": [111]}]`
	legacyLogs := `[{"id": "l1", "level": "Information", "time": "2026-01-01T00:00:00Z", "user": "admin", "vmid": 111, "event": "Boot"}]`
	_ = vc.WriteVaultFile(vmRegistryVaultFile, []byte(legacyRegistry))
	_ = vc.WriteVaultFile(vmSecretsVaultFile, []byte(legacySecrets))
	_ = vc.WriteVaultFile(vmBackupJobsVaultFile, []byte(legacyJobs))
	_ = vc.WriteVaultFile(vmLogsVaultFile, []byte(legacyLogs))

	st, err := store.LoadAll()
	if err != nil {
		t.Fatalf("LoadAll: %v", err)
	}
	if st.VMs[legacyUUID] == nil || st.VMs[legacyUUID].VMDirRel != "vms/111-puq-vm-1" {
		t.Fatalf("expected legacy VM 111 migrated under UUID %s with preserved vm_dir_rel, got %+v", legacyUUID, st.VMs)
	}
	if st.Secrets.CloudInitPasswords[legacyUUID] != "pass123" {
		t.Fatalf("expected CloudInitPasswords migrated to UUID, got %+v", st.Secrets.CloudInitPasswords)
	}
	if len(st.BackupJobs["job1"].VMUUIDs) != 1 || st.BackupJobs["job1"].VMUUIDs[0] != legacyUUID {
		t.Fatalf("expected BackupJob VMUUIDs migrated to UUID, got %+v", st.BackupJobs["job1"])
	}
	if len(st.Logs) != 1 || st.Logs[0].VMUUID != legacyUUID {
		t.Fatalf("expected log VMUUID migrated to UUID, got %+v", st.Logs)
	}

	// 4. Permanent PBS datastore removal does not resurrect on sync/reload
	mgr, _ := newTestManager(t)
	ctx := context.Background()
	ds, err := mgr.AddDatastore(ctx, AddDatastoreRequest{
		Name:         "qa-pbs-test",
		Type:         "pbs",
		PBSServer:    "10.0.0.2:8007",
		PBSDatastore: "store1",
		PBSAuthID:    "backup@pbs!tok",
		PBSSecret:    "sec-123",
	})
	if err != nil {
		t.Fatalf("AddDatastore(pbs): %v", err)
	}
	if err := mgr.RemoveDatastore(ds.ID); err != nil {
		t.Fatalf("RemoveDatastore(pbs): %v", err)
	}
	mgr.mu.Lock()
	mgr.syncPBSReposToDatastoresLocked()
	mgr.mu.Unlock()
	for _, item := range mgr.ListDatastores(ctx) {
		if item.ID == ds.ID {
			t.Fatalf("deleted PBS datastore %s resurrected after syncPBSReposToDatastoresLocked", ds.ID)
		}
	}
}

func TestBuildQEMUArgsProxmoxHardwareParity(t *testing.T) {
	// Legacy integer read_mbps / write_mbps JSON unmarshaling compatibility
	var legacyDisk VMDisk
	if err := json.Unmarshal([]byte(`{"id":"scsi0","format":"qcow2","controller":"virtio-scsi-single","read_mbps":120,"write_mbps":80}`), &legacyDisk); err != nil {
		t.Fatalf("unmarshal legacy disk JSON: %v", err)
	}
	if legacyDisk.ReadMBps != 120 || legacyDisk.WriteMBps != 80 {
		t.Fatalf("expected legacy int rates 120/80, got %v/%v", legacyDisk.ReadMBps, legacyDisk.WriteMBps)
	}

	allowKSM := false
	cfg := &VMConfig{
		VMID: 200,
		UUID: "22222222-3333-4444-8555-666666666666",
		Name: "proxmox-parity",
		Hardware: VMHardware{
			MemoryMB:  4096,
			AllowKSM:  &allowKSM,
			Sockets:   2,
			Cores:     2,
			VCPUs:     2,
			CPUType:   "x86-64-v3",
			CPUFlags:  map[string]string{"aes": "on", "pcid": "off", "nested-virt": "on"},
			BIOS:      "seabios",
			Machine:   "q35",
			SCSIHW:    "virtio-scsi-single",
			Display:   VMDisplay{Type: "std"},
			USBController: "usb2",
			Disks: []VMDisk{
				{
					ID:               "scsi0",
					Format:           "qcow2",
					Controller:       "virtio-scsi-single",
					Cache:            "directsync",
					AIO:              "native",
					ReadOnly:         true,
					SSDEmulation:     true,
					ReadMBps:         10.5,
					WriteMBps:        5,
					ReadMaxBurstMB:   20,
					WriteMaxBurstMB:  15,
					ReadIOPS:         1000,
					WriteIOPS:        500,
					ReadMaxBurstIOPS: 2000,
					WriteMaxBurstIOPS: 1200,
				},
				{
					ID:         "virtio0",
					Format:     "raw",
					Controller: "virtio-blk",
					IOThread:   true,
				},
			},
			Networks: []VMNIC{
				{ID: "net0", Bridge: "vmbr0", Model: "virtio", MAC: "52:54:00:aa:bb:cc", Multiqueues: 4, MTU: 9000},
				{ID: "net1", Bridge: "vmbr0", Model: "e1000e", MAC: "52:54:00:aa:bb:dd"},
			},
			USBDevices: []VMUSBDevice{
				{ID: "usb0", Mode: "spice", USB3: true},
			},
		},
		Options: VMOptions{
			ACPI:   true,
			KVM:    true,
			OSType: "linux",
			SMBIOS: VMSMBIOS{SKU: "PUQ-SKU", Family: "PUQ-FAM"},
		},
	}

	args := BuildQEMUArgs(cfg, ResolvedVMPaths{
		VMDir:         "/tmp/vm200",
		DiskPaths:     map[string]string{"scsi0": "/tmp/scsi0.qcow2", "virtio0": "/tmp/virtio0.raw"},
		TapNames:      map[string]string{"net0": "tap2222i0", "net1": "tap2222i1"},
		KVMAvailable:  true,
		VhostNetAvail: true,
	})
	joined := strings.Join(args, " ")

	for _, want := range []string{
		"mem-merge=off",
		"cpus=2,maxcpus=4,sockets=2,cores=2,threads=1",
		"x86-64-v3,+aes,",
		",-pcid",
		"sku=PUQ-SKU,family=PUQ-FAM",
		"cache=directsync,readonly=on,aio=native",
		"throttling.bps-read=11010048",
		"throttling.bps-write=5242880",
		"throttling.bps-read-max=20971520",
		"throttling.bps-write-max=15728640",
		"throttling.iops-read=1000",
		"throttling.iops-write=500",
		"throttling.iops-read-max=2000",
		"throttling.iops-write-max=1200",
		"scsi-hd,bus=scsihw-scsi0.0,drive=drive-scsi0,id=scsi0,rotation_rate=1",
		"iothread,id=iothread-virtio0",
		"virtio-blk-pci,bus=pci.1,drive=drive-virtio0,id=virtio0,iothread=iothread-virtio0",
		"queues=4",
		"mq=on,vectors=10,host_mtu=9000",
		"e1000e,bus=pci.1,netdev=hostnet1",
		"spicevmc,id=charredir0,name=usbredir",
		"usb-redir,chardev=charredir0,id=usb0,bus=xhci.0",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("expected QEMU args to contain %q\nfull args: %s", want, joined)
		}
	}
}
