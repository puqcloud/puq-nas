// SPDX-License-Identifier: GPL-3.0-or-later

package drivers

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/puqcloud/puq-nas/internal/boot"
	"github.com/puqcloud/puq-nas/internal/installer"
	puqruntime "github.com/puqcloud/puq-nas/internal/runtime"
	"github.com/puqcloud/puq-nas/internal/system"
)

func newTestRuntime(t *testing.T) *puqruntime.Manager {
	t.Helper()
	md0 := t.TempDir()
	_ = os.MkdirAll(filepath.Join(md0, "config"), 0o755)
	_ = boot.AtomicWriteBootState(md0, boot.BootState{ActiveSlot: "slot-a", OSVersion: "0.10.0-dev"})
	rt := puqruntime.NewManager(md0, "slot-a")
	hash, _ := installer.HashPasswordPBKDF2("Secret123!")
	var mu sync.Mutex
	files := map[string][]byte{}
	rt.ConfigureMemoryAuth(
		hash,
		func(rel string) ([]byte, error) {
			mu.Lock()
			defer mu.Unlock()
			b, ok := files[rel]
			if !ok {
				return nil, os.ErrNotExist
			}
			return append([]byte(nil), b...), nil
		},
		func(rel string, data []byte) error {
			mu.Lock()
			defer mu.Unlock()
			files[rel] = append([]byte(nil), data...)
			return nil
		},
	)
	return rt
}

func buildTestPuqDrv(t *testing.T, man PuqDrvManifest, extraFiles map[string]string) string {
	t.Helper()
	out := filepath.Join(t.TempDir(), "test.puqdrv")
	f, err := os.Create(out)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)

	files := map[string][]byte{}
	manBytes, _ := json.Marshal(man)
	files["manifest.json"] = manBytes
	for k, v := range extraFiles {
		files[k] = []byte(v)
	}
	var sumBuf strings.Builder
	for k, data := range files {
		s := sha256.Sum256(data)
		sumBuf.WriteString(hex.EncodeToString(s[:]) + "  " + k + "\n")
	}
	files["SHA256SUMS"] = []byte(sumBuf.String())

	for name, data := range files {
		hdr := &tar.Header{
			Name: name,
			Mode: 0o644,
			Size: int64(len(data)),
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	_ = tw.Close()
	_ = gz.Close()
	return out
}

func TestDriverManagerEULAInstallCDIAndQuarantine(t *testing.T) {
	rt := newTestRuntime(t)
	tmp := t.TempDir()
	sysApps := filepath.Join(tmp, "puq-system")
	cdiDir := filepath.Join(tmp, "cdi")
	sysRoot := filepath.Join(tmp, "sys")
	procRoot := filepath.Join(tmp, "proc")
	devRoot := filepath.Join(tmp, "dev")

	_ = os.MkdirAll(filepath.Join(procRoot, "sys/kernel"), 0o755)
	_ = os.WriteFile(filepath.Join(procRoot, "sys/kernel/osrelease"), []byte("6.12.117+deb13-amd64\n"), 0o644)
	_ = os.WriteFile(filepath.Join(procRoot, "modules"), []byte("bochs 32768 1 - Live 0x0\n"), 0o644)
	_ = os.MkdirAll(filepath.Join(sysRoot, "class/drm/card0/device"), 0o755)
	_ = os.WriteFile(filepath.Join(sysRoot, "class/drm/card0/device/vendor"), []byte("0x1234\n"), 0o644)
	_ = os.MkdirAll(filepath.Join(devRoot, "dri"), 0o755)
	_ = os.WriteFile(filepath.Join(devRoot, "dri/card0"), []byte{}, 0o644)
	_ = os.MkdirAll(filepath.Join(devRoot, "nvidia0"), 0o755)

	optManPath := filepath.Join(tmp, "optional-manifest.json")
	_ = os.WriteFile(optManPath, []byte(`{"kernel_release":"6.12.117+deb13-amd64","drivers":{"bochs":["/lib/modules/optional/bochs.ko"]}}`), 0o644)

	var loadedMods []string
	var removedMods []string
	mgr := NewManager(rt, ManagerOptions{
		OptionalManifestPath: optManPath,
		FirmwareParamPath:    filepath.Join(tmp, "fw_path"),
		CDIDir:               cdiDir,
		SysRoot:              sysRoot,
		ProcRoot:             procRoot,
		DevRoot:              devRoot,
		RuntimeBinDir:        filepath.Join(tmp, "bin"),
		ResolveSystemAppsDir: func() (string, error) { return sysApps, nil },
		InsmodRunner: func(_ context.Context, modPath string) error {
			loadedMods = append(loadedMods, modPath)
			return nil
		},
		RmmodRunner: func(_ context.Context, modName string) error {
			removedMods = append(removedMods, modName)
			return nil
		},
		DeviceCollector: system.NewDeviceCollector(),
	})

	// 1. Install without EULA acceptance must fail
	if _, err := mgr.InstallDriver(context.Background(), "virtio-qemu-guest", "admin", "127.0.0.1"); err == nil || !strings.Contains(err.Error(), "license acceptance") {
		t.Fatalf("expected license acceptance error, got: %v", err)
	}

	// 2. Accept license and install built-in driver
	item, _ := CatalogByID("virtio-qemu-guest")
	if _, err := mgr.AcceptLicense(item.ID, item.Version, "admin", "192.0.2.10"); err != nil {
		t.Fatalf("AcceptLicense: %v", err)
	}
	view, err := mgr.InstallDriver(context.Background(), item.ID, "admin", "192.0.2.10")
	if err != nil {
		t.Fatalf("InstallDriver: %v", err)
	}
	if !view.Installed || !view.Enabled || !view.Loaded || view.Status != "loaded" {
		t.Fatalf("unexpected installed driver view: %+v", view)
	}
	if len(loadedMods) == 0 || loadedMods[0] != "/lib/modules/optional/bochs.ko" {
		t.Fatalf("expected bochs.ko loaded, got %v", loadedMods)
	}

	// 3. CDI spec generated for /dev/dri/card0
	specs := ListCDISpecs(cdiDir)
	if len(specs) != 1 || specs[0].Kind != "puqnas.io/gpu" || len(specs[0].HostNodes) != 1 {
		t.Fatalf("unexpected CDI specs: %+v", specs)
	}

	// 4. Disable -> CDI removed, Rmmod called
	if err := mgr.DisableDriver(context.Background(), item.ID); err != nil {
		t.Fatalf("DisableDriver: %v", err)
	}
	if len(ListCDISpecs(cdiDir)) != 0 || len(removedMods) == 0 {
		t.Fatalf("expected CDI removed and rmmod called, specs=%v rmmod=%v", ListCDISpecs(cdiDir), removedMods)
	}

	// 5. Install .puqdrv (NVIDIA) v1 & v2 + Rollback
	drvPath1 := buildTestPuqDrv(t, PuqDrvManifest{
		ID:            "nvidia-gpu-driver",
		Name:          "NVIDIA GPU Driver",
		Version:       "550.54.14",
		Vendor:        "NVIDIA Corporation",
		Category:      "gpu",
		SPDXLicense:   "LicenseRef-NVIDIA-Driver-EULA",
		EULAText:      "NVIDIA EULA",
		KernelRelease: "6.12.117+deb13-amd64",
		Arch:          runtime.GOARCH,
		CDIDevice:     "nvidia.com/gpu=all",
		Modules:       []string{"nvidia.ko"},
	}, map[string]string{
		"modules/6.12.117+deb13-amd64/nvidia.ko": "elf-stub",
		"firmware/gsp.bin":                       "fw-stub",
		"bin/nvidia-smi":                         "bin-stub",
	})
	v1, err := mgr.InstallFromPuqDrv(context.Background(), drvPath1, "admin", "192.0.2.10", true)
	if err != nil || v1.Version != "550.54.14" {
		t.Fatalf("InstallFromPuqDrv v1: %v %+v", err, v1)
	}

	drvPath2 := buildTestPuqDrv(t, PuqDrvManifest{
		ID:            "nvidia-gpu-driver",
		Name:          "NVIDIA GPU Driver",
		Version:       "550.90.07",
		Vendor:        "NVIDIA Corporation",
		Category:      "gpu",
		SPDXLicense:   "LicenseRef-NVIDIA-Driver-EULA",
		EULAText:      "NVIDIA EULA",
		KernelRelease: "6.12.117+deb13-amd64",
		Arch:          runtime.GOARCH,
		CDIDevice:     "nvidia.com/gpu=all",
		Modules:       []string{"nvidia.ko"},
	}, map[string]string{
		"modules/6.12.117+deb13-amd64/nvidia.ko": "elf-stub-v2",
	})
	v2, err := mgr.InstallFromPuqDrv(context.Background(), drvPath2, "admin", "192.0.2.10", true)
	if err != nil || v2.Version != "550.90.07" || v2.PreviousVersion != "550.54.14" {
		t.Fatalf("InstallFromPuqDrv v2: %v %+v", err, v2)
	}

	if err := mgr.RollbackDriver(context.Background(), "nvidia-gpu-driver"); err != nil {
		t.Fatalf("RollbackDriver: %v", err)
	}
	ov, _ := mgr.Overview(context.Background())
	for _, d := range ov.Drivers {
		if d.ID == "nvidia-gpu-driver" && d.Version != "550.54.14" {
			t.Fatalf("expected rollback to 550.54.14, got %s", d.Version)
		}
	}

	// 6. Boot-guard crash simulation: loading -> quarantined on next Stage 2 startup
	mgr.mu.Lock()
	st, _ := mgr.loadStateUnlocked()
	rec := st.Installed["nvidia-gpu-driver"]
	rec.BootGuard = "loading"
	st.Installed["nvidia-gpu-driver"] = rec
	_ = mgr.saveStateUnlocked(st)
	mgr.mu.Unlock()

	mgr.ActivateInstalledDrivers(context.Background())
	ovAfter, _ := mgr.Overview(context.Background())
	for _, d := range ovAfter.Drivers {
		if d.ID == "nvidia-gpu-driver" && d.Status != "quarantined" {
			t.Fatalf("expected quarantined status after boot crash guard, got %+v", d)
		}
	}
	if !bytes.Contains([]byte(ovAfter.AcceptedLicenses[0].PackageID), []byte("virtio-qemu-guest")) {
		t.Fatalf("expected license audit entries, got %+v", ovAfter.AcceptedLicenses)
	}
}

func TestDriverPackageSecurityAndRepositoryValidation(t *testing.T) {
	rt := newTestRuntime(t)
	tmpRoot := t.TempDir()
	sysAppsDir := filepath.Join(tmpRoot, "@puq-system")
	mgr := NewManager(rt, ManagerOptions{
		OptionalManifestPath: filepath.Join(tmpRoot, "missing.json"),
		FirmwareParamPath:    filepath.Join(tmpRoot, "fw-param"),
		CDIDir:               filepath.Join(tmpRoot, "cdi"),
		SysRoot:              filepath.Join(tmpRoot, "sys"),
		ProcRoot:             filepath.Join(tmpRoot, "proc"),
		DevRoot:              filepath.Join(tmpRoot, "dev"),
		RuntimeBinDir:        filepath.Join(tmpRoot, "bin"),
		ResolveSystemAppsDir: func() (string, error) { return sysAppsDir, nil },
		InsmodRunner:         func(context.Context, string) error { return nil },
		RmmodRunner:          func(context.Context, string) error { return nil },
	})

	for _, bad := range []PuqDrvManifest{
		{ID: "../qa-trav-id", Version: "1.0.0", Arch: runtime.GOARCH, KernelRelease: "any"},
		{ID: "qa-trav-ver", Version: "../../qa-escape", Arch: runtime.GOARCH, KernelRelease: "any"},
		{ID: "qa;id;#", Version: "1.0.0", Arch: runtime.GOARCH, KernelRelease: "any"},
		{ID: "qa-bad-mod", Version: "1.0.0", Arch: runtime.GOARCH, KernelRelease: "any", Modules: []string{"../evil.ko"}},
	} {
		pkg := buildTestPuqDrv(t, bad, nil)
		if _, err := mgr.InstallFromPuqDrv(context.Background(), pkg, "admin", "127.0.0.1", true); err == nil {
			t.Fatalf("expected rejection for manifest %+v", bad)
		}
	}

	eulaText := "QA Custom Proprietary EULA v1.0"
	pkgEULA := buildTestPuqDrv(t, PuqDrvManifest{
		ID:            "qa-eula-probe",
		Name:          "QA EULA Probe",
		Version:       "1.0.0",
		Arch:          runtime.GOARCH,
		KernelRelease: "any",
		EULAText:      eulaText,
	}, nil)
	if _, err := mgr.InstallFromPuqDrv(context.Background(), pkgEULA, "admin", "127.0.0.1", true); err != nil {
		t.Fatalf("InstallFromPuqDrv custom EULA: %v", err)
	}
	ov, err := mgr.Overview(context.Background())
	if err != nil {
		t.Fatalf("Overview: %v", err)
	}
	expectedHash := EULASHA256(eulaText)
	found := false
	for _, a := range ov.AcceptedLicenses {
		if a.PackageID == "qa-eula-probe" && a.Version == "1.0.0" {
			found = true
			if a.EULASHA256 != expectedHash {
				t.Fatalf("expected EULASHA256 %s, got %s", expectedHash, a.EULASHA256)
			}
		}
	}
	if !found {
		t.Fatalf("expected license acceptance record for qa-eula-probe")
	}

	// Re-uploading the same (id, version) with updated EULA replaces any stale acceptance record.
	eulaText2 := "QA Custom Proprietary EULA v2.0"
	pkgEULA2 := buildTestPuqDrv(t, PuqDrvManifest{
		ID:            "qa-eula-probe",
		Name:          "QA EULA Probe",
		Version:       "1.0.0",
		Arch:          runtime.GOARCH,
		KernelRelease: "any",
		EULAText:      eulaText2,
	}, nil)
	if _, err := mgr.InstallFromPuqDrv(context.Background(), pkgEULA2, "admin", "127.0.0.1", true); err != nil {
		t.Fatalf("InstallFromPuqDrv updated EULA: %v", err)
	}
	ov2, _ := mgr.Overview(context.Background())
	matches := 0
	for _, a := range ov2.AcceptedLicenses {
		if a.PackageID == "qa-eula-probe" && a.Version == "1.0.0" {
			matches++
			if a.EULASHA256 != EULASHA256(eulaText2) {
				t.Fatalf("expected updated EULASHA256 %s, got %s", EULASHA256(eulaText2), a.EULASHA256)
			}
		}
	}
	if matches != 1 {
		t.Fatalf("expected single upserted acceptance record, got %d", matches)
	}

	for _, badRepo := range []string{
		"http://127.0.0.1:8080/index.json",
		"https://127.0.0.1/index.json",
		"https://localhost/index.json",
		"https://169.254.169.254/index.json",
		"ftp://drivers.puq.info/index.json",
	} {
		if err := mgr.SetRepositoryURL(badRepo); err == nil {
			t.Fatalf("expected SetRepositoryURL(%q) to fail", badRepo)
		}
	}
	if err := mgr.SetRepositoryURL("https://drivers.puq.info/index.json"); err != nil {
		t.Fatalf("expected valid https repository URL to succeed: %v", err)
	}
}

func TestMultiGPUCDIPerCardAndOnlineNVIDIAVersionInstall(t *testing.T) {
	rt := newTestRuntime(t)
	tmp := t.TempDir()
	sysApps := filepath.Join(tmp, "@puq-system")
	tempStorage := filepath.Join(tmp, "@puq-temp")
	cdiDir := filepath.Join(tmp, "cdi")
	sysRoot := filepath.Join(tmp, "sys")
	procRoot := filepath.Join(tmp, "proc")
	devRoot := filepath.Join(tmp, "dev")

	_ = os.MkdirAll(sysApps, 0o755)
	_ = os.MkdirAll(tempStorage, 0o755)
	_ = os.MkdirAll(filepath.Join(procRoot, "sys/kernel"), 0o755)
	_ = os.WriteFile(filepath.Join(procRoot, "sys/kernel/osrelease"), []byte("6.12.117+deb13-amd64\n"), 0o644)
	_ = os.WriteFile(filepath.Join(procRoot, "modules"), []byte("nvidia 4096 0 - Live 0x0\n"), 0o644)

	// Simulate 2 NVIDIA GPUs (nvidia0 on 0000:01:00.0, nvidia1 on 0000:02:00.0) + shared control nodes.
	_ = os.MkdirAll(devRoot, 0o755)
	for _, fn := range []string{"nvidia0", "nvidia1", "nvidiactl", "nvidia-modeset", "nvidia-uvm"} {
		_ = os.WriteFile(filepath.Join(devRoot, fn), []byte{}, 0o666)
	}
	_ = os.MkdirAll(filepath.Join(procRoot, "driver/nvidia/gpus/0000:01:00.0"), 0o755)
	_ = os.WriteFile(filepath.Join(procRoot, "driver/nvidia/gpus/0000:01:00.0/information"),
		[]byte("Model: Quadro P2000\nDevice Minor: 0\n"), 0o644)
	_ = os.MkdirAll(filepath.Join(procRoot, "driver/nvidia/gpus/0000:02:00.0"), 0o755)
	_ = os.WriteFile(filepath.Join(procRoot, "driver/nvidia/gpus/0000:02:00.0/information"),
		[]byte("Model: RTX 4060\nDevice Minor: 1\n"), 0o644)

	var progressPhases []string
	var pMu sync.Mutex

	mgr := NewManager(rt, ManagerOptions{
		OptionalManifestPath:  filepath.Join(tmp, "missing-opt.json"),
		FirmwareParamPath:     filepath.Join(tmp, "fw_path"),
		CDIDir:                cdiDir,
		SysRoot:               sysRoot,
		ProcRoot:              procRoot,
		DevRoot:               devRoot,
		RuntimeBinDir:         filepath.Join(tmp, "bin"),
		ResolveSystemAppsDir:  func() (string, error) { return sysApps, nil },
		ResolveTempStorageDir: func() (string, error) { return tempStorage, nil },
		OnlinePackageBuilder: func(
			_ context.Context,
			item CatalogItem,
			opt DriverVersionOption,
			kernelRelease, sysAppsDir, tempDir, _ string,
			report func(phase, msg string, step, totalSteps, pct int, dlBytes, totBytes, speed int64, logLine string),
		) (OnlineBuildResult, error) {
			if tempDir != tempStorage {
				t.Fatalf("expected tempStorage %s, got %s", tempStorage, tempDir)
			}
			report("downloading", "Downloading NVIDIA .run...", 2, 6, 30, 150<<20, 300<<20, 40<<20, "Downloading")
			report("compiling_modules", "Compiling kernel modules...", 4, 6, 80, 0, 0, 0, "Compiling")
			instDir := filepath.Join(sysAppsDir, "drivers", item.ID, opt.Version)
			modDir := filepath.Join(instDir, "modules", kernelRelease)
			_ = os.MkdirAll(modDir, 0o755)
			_ = os.WriteFile(filepath.Join(modDir, "nvidia.ko"), []byte("ko"), 0o644)
			return OnlineBuildResult{
				Version:       opt.Version,
				KernelRelease: kernelRelease,
				InstallDir:    instDir,
				Modules:       []string{"nvidia.ko"},
			}, nil
		},
		InsmodRunner: func(_ context.Context, _ string) error { return nil },
		RmmodRunner:  func(_ context.Context, _ string) error { return nil },
		OnProgress: func(op DriverOperationProgress) {
			pMu.Lock()
			progressPhases = append(progressPhases, op.Phase)
			pMu.Unlock()
		},
	})

	// Verify NVIDIA catalog exposes multiple selectable stable branches (535, 550, 570, 580, 620).
	nvItem, ok := CatalogByID("nvidia-gpu-driver")
	if !ok || len(nvItem.AvailableVersions) < 4 {
		t.Fatalf("expected multiple NVIDIA driver versions, got %+v", nvItem.AvailableVersions)
	}

	// Accept license for 535.274.02 LTS branch and install online.
	if _, err := mgr.AcceptLicense("nvidia-gpu-driver", "535.274.02", "admin", "127.0.0.1"); err != nil {
		t.Fatalf("AcceptLicense 535.274.02: %v", err)
	}
	view, err := mgr.InstallDriverWithVersion(context.Background(), "nvidia-gpu-driver", "535.274.02", "admin", "127.0.0.1")
	if err != nil {
		t.Fatalf("InstallDriverWithVersion 535.274.02: %v", err)
	}
	if !view.Installed || view.Version != "535.274.02" || view.Status != "loaded" {
		t.Fatalf("unexpected installed NVIDIA view: %+v", view)
	}

	// Verify CDI spec contains nvidia.com/gpu=0, nvidia.com/gpu=1, and nvidia.com/gpu=all,
	// and that GPU 0 does NOT include /dev/nvidia1 while GPU 1 does NOT include /dev/nvidia0.
	targets := DiscoverHostGPUTargets(sysRoot, devRoot, procRoot, cdiDir)
	if len(targets) != 3 {
		t.Fatalf("expected 3 CDI GPU targets (0, 1, all), got %+v", targets)
	}
	byCDI := map[string]HostGPUTarget{}
	for _, tgt := range targets {
		byCDI[tgt.CDIDevice] = tgt
	}
	gpu0, ok0 := byCDI["nvidia.com/gpu=0"]
	gpu1, ok1 := byCDI["nvidia.com/gpu=1"]
	gpuAll, okAll := byCDI["nvidia.com/gpu=all"]
	if !ok0 || !ok1 || !okAll || !gpuAll.IsAll || !gpu0.SharedReady || !gpu1.SharedReady {
		t.Fatalf("missing expected CDI targets: %+v", byCDI)
	}
	for _, n := range gpu0.DeviceNodes {
		if filepath.Base(n) == "nvidia1" {
			t.Fatalf("gpu=0 must not expose nvidia1: %v", gpu0.DeviceNodes)
		}
	}
	for _, n := range gpu1.DeviceNodes {
		if filepath.Base(n) == "nvidia0" {
			t.Fatalf("gpu=1 must not expose nvidia0: %v", gpu1.DeviceNodes)
		}
	}

	op, found := mgr.GetOperation("nvidia-gpu-driver")
	if !found || op.State != "completed" || op.Percent != 100 {
		t.Fatalf("expected completed DriverOperationProgress, got found=%v op=%+v", found, op)
	}
	pMu.Lock()
	defer pMu.Unlock()
	if len(progressPhases) < 4 {
		t.Fatalf("expected live progress phases emitted, got %v", progressPhases)
	}
}

func TestStreamDownloadResumableRangeRetry(t *testing.T) {
	payload := bytes.Repeat([]byte("PUQ-NAS-RESUMABLE-DRIVER-CHUNK-0123456789ABCDEF"), 4096)
	sum := sha256.Sum256(payload)
	expectedSHA := hex.EncodeToString(sum[:])

	var reqCount atomic.Int32
	var sawRangeHeader atomic.Bool

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempt := reqCount.Add(1)
		rangeHdr := r.Header.Get("Range")
		if attempt == 1 {
			// Simulate slow/unstable internet dropping halfway through a large download.
			w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
			w.WriteHeader(http.StatusOK)
			half := len(payload) / 2
			_, _ = w.Write(payload[:half])
			if hj, ok := w.(http.Hijacker); ok {
				if conn, _, err := hj.Hijack(); err == nil {
					_ = conn.Close()
					return
				}
			}
			return
		}
		if strings.HasPrefix(rangeHdr, "bytes=") {
			sawRangeHeader.Store(true)
			offStr := strings.TrimSuffix(strings.TrimPrefix(rangeHdr, "bytes="), "-")
			off, _ := strconv.Atoi(offStr)
			if off > 0 && off < len(payload) {
				rem := payload[off:]
				w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", off, len(payload)-1, len(payload)))
				w.Header().Set("Content-Length", strconv.Itoa(len(rem)))
				w.WriteHeader(http.StatusPartialContent)
				_, _ = w.Write(rem)
				return
			}
		}
		w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(payload)
	}))
	defer srv.Close()

	dest := filepath.Join(t.TempDir(), "downloads", "NVIDIA-Test.run")
	var logs []string
	err := StreamDownloadResumable(context.Background(), srv.URL+"/NVIDIA-Test.run", dest, ResumableDownloadOptions{
		ExpectedSize: int64(len(payload)),
		ExpectedSHA:  expectedSHA,
		MaxAttempts:  4,
		StallTimeout: 5 * time.Second,
		OnLog:        func(msg string) { logs = append(logs, msg) },
	})
	if err != nil {
		t.Fatalf("StreamDownloadResumable failed: %v (logs=%v)", err, logs)
	}
	if !sawRangeHeader.Load() {
		t.Fatalf("expected HTTP Range header on retry attempt, reqCount=%d logs=%v", reqCount.Load(), logs)
	}
	got, err := os.ReadFile(dest)
	if err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("downloaded file mismatch: err=%v len=%d want=%d", err, len(got), len(payload))
	}

	// Second call must hit cached verified file without making new HTTP requests.
	beforeReqs := reqCount.Load()
	if err := StreamDownloadResumable(context.Background(), srv.URL+"/NVIDIA-Test.run", dest, ResumableDownloadOptions{
		ExpectedSize: int64(len(payload)),
		ExpectedSHA:  expectedSHA,
	}); err != nil {
		t.Fatalf("cached StreamDownloadResumable failed: %v", err)
	}
	if reqCount.Load() != beforeReqs {
		t.Fatalf("expected cached file fast-path without HTTP request, before=%d after=%d", beforeReqs, reqCount.Load())
	}
}

func TestBuildNVIDIACDIMountsAndOutOfTreeRmmod(t *testing.T) {
	tmp := t.TempDir()
	instDir := filepath.Join(tmp, "nvidia-550.163.01")
	libDir := filepath.Join(instDir, "lib")
	binDir := filepath.Join(instDir, "bin")
	_ = os.MkdirAll(libDir, 0o755)
	_ = os.MkdirAll(binDir, 0o755)

	realLib := filepath.Join(libDir, "libnvidia-ml.so.550.163.01")
	_ = os.WriteFile(realLib, []byte("ELF"), 0o755)
	_ = os.Symlink("libnvidia-ml.so.550.163.01", filepath.Join(libDir, "libnvidia-ml.so.1"))
	_ = os.WriteFile(filepath.Join(binDir, "nvidia-smi"), []byte("ELF"), 0o755)

	mounts := BuildNVIDIACDIMounts(instDir)
	byDest := map[string]string{}
	for _, m := range mounts {
		byDest[m.ContainerPath] = m.HostPath
	}
	if byDest["/usr/lib/x86_64-linux-gnu/libnvidia-ml.so.1"] != realLib {
		t.Fatalf("expected symlink resolved to regular host file %s, got %+v", realLib, byDest)
	}
	if byDest["/usr/bin/nvidia-smi"] != filepath.Join(binDir, "nvidia-smi") {
		t.Fatalf("expected /usr/bin/nvidia-smi mount, got %+v", byDest)
	}

	cdiDir := filepath.Join(tmp, "cdi")
	cards := []DiscoveredGPUCard{
		{Index: 0, Nodes: []string{"/dev/nvidia0", "/dev/nvidiactl"}},
		{Index: 1, Nodes: []string{"/dev/nvidia1", "/dev/nvidiactl"}},
	}
	specPath, err := WriteMultiGPUCDISpecDetailed(
		cdiDir,
		"puqnas-nvidia.json",
		"nvidia.com/gpu",
		cards,
		[]string{"/dev/nvidia0", "/dev/nvidia1", "/dev/nvidiactl"},
		mounts,
		[]string{"NVIDIA_VISIBLE_DEVICES=all", "NVIDIA_DRIVER_CAPABILITIES=all"},
	)
	if err != nil {
		t.Fatalf("WriteMultiGPUCDISpecDetailed: %v", err)
	}
	raw, _ := os.ReadFile(specPath)
	var sp cdiSpec
	if err := json.Unmarshal(raw, &sp); err != nil {
		t.Fatalf("unmarshal cdi spec: %v", err)
	}
	envByDev := map[string]string{}
	for _, d := range sp.Devices {
		envByDev[d.Name] = strings.Join(d.ContainerEdits.Env, ";")
	}
	if !strings.Contains(envByDev["0"], "NVIDIA_VISIBLE_DEVICES=0") ||
		!strings.Contains(envByDev["1"], "NVIDIA_VISIBLE_DEVICES=1") ||
		!strings.Contains(envByDev["all"], "NVIDIA_VISIBLE_DEVICES=all") {
		t.Fatalf("unexpected per-card NVIDIA_VISIBLE_DEVICES env: %+v", envByDev)
	}
}

func TestHybridIntelIGPUVAAPIAndBIOSHiddenDetection(t *testing.T) {
	rt := newTestRuntime(t)
	tmp := t.TempDir()
	sysApps := filepath.Join(tmp, "@puq-system")
	cdiDir := filepath.Join(tmp, "cdi")
	sysRoot := filepath.Join(tmp, "sys")
	procRoot := filepath.Join(tmp, "proc")
	devRoot := filepath.Join(tmp, "dev")

	_ = os.MkdirAll(sysApps, 0o755)
	_ = os.MkdirAll(filepath.Join(procRoot, "sys/kernel"), 0o755)
	_ = os.WriteFile(filepath.Join(procRoot, "sys/kernel/osrelease"), []byte("6.12.117+deb13-amd64\n"), 0o644)
	_ = os.WriteFile(filepath.Join(procRoot, "modules"), []byte("i915 204800 0 - Live 0x0\nnvidia 409600 0 - Live 0x0\n"), 0o644)
	_ = os.WriteFile(filepath.Join(procRoot, "cpuinfo"), []byte("vendor_id\t: GenuineIntel\nmodel name\t: Intel(R) Core(TM) i7-8850H CPU @ 2.60GHz\n"), 0o644)
	_ = os.MkdirAll(filepath.Join(sysRoot, "class/dmi/id"), 0o755)
	_ = os.WriteFile(filepath.Join(sysRoot, "class/dmi/id/sys_vendor"), []byte("HP\n"), 0o644)
	_ = os.WriteFile(filepath.Join(sysRoot, "class/dmi/id/product_name"), []byte("HP ZBook 15 G5\n"), 0o644)

	// Case 1: Only NVIDIA discrete GPU on PCI (00:02.0 Intel iGPU disabled in BIOS Discrete mode).
	nvPCI := []system.SystemDevice{
		{
			ID:   "pci:0000:01:00.0",
			Name: "GP107GLM [Quadro P2000 Mobile]",
			Slot: "0000:01:00.0",
			HardwareIDs: system.DeviceHardwareIDs{
				VendorID: "10de",
				DeviceID: "1cba",
				ClassID:  "0300",
			},
		},
	}
	hint := DetectHiddenCPUIntegratedGPU(sysRoot, procRoot, nvPCI, nil)
	if hint == nil || hint.ExpectedVendor != "intel" || hint.DriverID != "intel-gpu-driver" || !strings.Contains(hint.BIOSInstruction, "Hybrid Graphics") {
		t.Fatalf("expected HP ZBook Intel iGPU BIOS hint, got %+v", hint)
	}

	// Non-iGPU Intel F-series CPU must NOT emit a false hint.
	_ = os.WriteFile(filepath.Join(procRoot, "cpuinfo"), []byte("vendor_id\t: GenuineIntel\nmodel name\t: Intel(R) Core(TM) i5-12400F\n"), 0o644)
	if badHint := DetectHiddenCPUIntegratedGPU(sysRoot, procRoot, nvPCI, nil); badHint != nil {
		t.Fatalf("expected nil BIOS hint for F-series CPU, got %+v", badHint)
	}

	// AMD Ryzen G APU without 1002 display device MUST emit amd-gpu-driver hint.
	_ = os.WriteFile(filepath.Join(procRoot, "cpuinfo"), []byte("vendor_id\t: AuthenticAMD\nmodel name\t: AMD Ryzen 7 5700G with Radeon Graphics\n"), 0o644)
	if amdHint := DetectHiddenCPUIntegratedGPU(sysRoot, procRoot, nvPCI, nil); amdHint == nil || amdHint.DriverID != "amd-gpu-driver" {
		t.Fatalf("expected AMD APU BIOS hint, got %+v", amdHint)
	}

	// Case 2: Hybrid mode enabled — PCI 0000:00:02.0 Intel UHD 630 (/dev/dri/card0 + renderD128 starting as 0600)
	// coexisting alongside PCI 0000:01:00.0 NVIDIA Quadro P2000 (/dev/nvidia0 + /dev/dri/card1 + renderD129).
	_ = os.WriteFile(filepath.Join(procRoot, "cpuinfo"), []byte("vendor_id\t: GenuineIntel\nmodel name\t: Intel(R) Core(TM) i7-8850H CPU @ 2.60GHz\n"), 0o644)
	intelDevDir := filepath.Join(sysRoot, "devices/pci0000:00/0000:00:02.0")
	nvDevDir := filepath.Join(sysRoot, "devices/pci0000:00/0000:01:00.0")
	_ = os.MkdirAll(intelDevDir, 0o755)
	_ = os.MkdirAll(nvDevDir, 0o755)
	_ = os.WriteFile(filepath.Join(intelDevDir, "vendor"), []byte("0x8086\n"), 0o644)
	_ = os.WriteFile(filepath.Join(nvDevDir, "vendor"), []byte("0x10de\n"), 0o644)

	_ = os.MkdirAll(filepath.Join(sysRoot, "class/drm/card0"), 0o755)
	_ = os.MkdirAll(filepath.Join(sysRoot, "class/drm/renderD128"), 0o755)
	_ = os.MkdirAll(filepath.Join(sysRoot, "class/drm/card1"), 0o755)
	_ = os.MkdirAll(filepath.Join(sysRoot, "class/drm/renderD129"), 0o755)
	_ = os.Symlink(intelDevDir, filepath.Join(sysRoot, "class/drm/card0/device"))
	_ = os.Symlink(intelDevDir, filepath.Join(sysRoot, "class/drm/renderD128/device"))
	_ = os.Symlink(nvDevDir, filepath.Join(sysRoot, "class/drm/card1/device"))
	_ = os.Symlink(nvDevDir, filepath.Join(sysRoot, "class/drm/renderD129/device"))

	_ = os.MkdirAll(filepath.Join(devRoot, "dri"), 0o755)
	for _, n := range []string{"card0", "renderD128", "card1", "renderD129"} {
		_ = os.WriteFile(filepath.Join(devRoot, "dri", n), []byte{}, 0o600)
	}
	_ = os.WriteFile(filepath.Join(devRoot, "nvidia0"), []byte{}, 0o666)
	_ = os.WriteFile(filepath.Join(devRoot, "nvidiactl"), []byte{}, 0o666)

	sampleVAInfo := `Trying display: drm
libva info: VA-API version 1.22.0
vainfo: Driver version: Intel iHD driver for Intel(R) Gen Graphics - 25.2.3
vainfo: Supported profile and entrypoints
      VAProfileH264Main               :	VAEntrypointVLD
      VAProfileH264Main               :	VAEntrypointEncSlice
      VAProfileH264Main               :	VAEntrypointEncSliceLP
      VAProfileHEVCMain               :	VAEntrypointVLD
      VAProfileHEVCMain               :	VAEntrypointEncSlice
      VAProfileHEVCMain10             :	VAEntrypointVLD
      VAProfileVP9Profile0            :	VAEntrypointVLD
      VAProfileJPEGBaseline           :	VAEntrypointVLD
      VAProfileJPEGBaseline           :	VAEntrypointEncPicture
`

	mgr := NewManager(rt, ManagerOptions{
		OptionalManifestPath: filepath.Join(tmp, "missing.json"),
		FirmwareParamPath:    filepath.Join(tmp, "fw_path"),
		CDIDir:               cdiDir,
		SysRoot:              sysRoot,
		ProcRoot:             procRoot,
		DevRoot:              devRoot,
		RuntimeBinDir:        filepath.Join(tmp, "bin"),
		ResolveSystemAppsDir: func() (string, error) { return sysApps, nil },
		InsmodRunner:         func(context.Context, string) error { return nil },
		RmmodRunner:          func(context.Context, string) error { return nil },
		VAInfoRunner: func(_ context.Context, renderNode, driverEnv string) (string, error) {
			if strings.HasSuffix(renderNode, "renderD128") && driverEnv == "iHD" {
				return sampleVAInfo, nil
			}
			return "", os.ErrNotExist
		},
		DeviceCollector: system.NewDeviceCollector(),
	})

	// Stage pre-built Intel iGPU .puqdrv (simulating installed intel-gpu-driver) so we avoid network in unit test.
	intelPkg := buildTestPuqDrv(t, PuqDrvManifest{
		ID:            "intel-gpu-driver",
		Name:          "Intel Graphics, QuickSync VA-API & Compute Pack (i915 / xe)",
		Version:       "2026.12-trixie",
		Vendor:        "Intel Corporation",
		Category:      "gpu",
		SPDXLicense:   "GPL-2.0-only AND LicenseRef-Intel-Firmware",
		EULAText:      "Intel EULA",
		KernelRelease: "any",
		Arch:          runtime.GOARCH,
		CDIDevice:     "intel.com/gpu=all",
	}, map[string]string{
		"firmware/i915/kbl_dmc_ver1_04.bin": "fw",
	})
	if _, err := mgr.InstallFromPuqDrv(context.Background(), intelPkg, "admin", "127.0.0.1", true); err != nil {
		t.Fatalf("InstallFromPuqDrv intel-gpu-driver: %v", err)
	}

	// Verify /dev/dri/renderD128 was upgraded from 0600 to 0666 for non-root containers.
	fi, err := os.Stat(filepath.Join(devRoot, "dri/renderD128"))
	if err != nil || fi.Mode().Perm() != 0o666 {
		t.Fatalf("expected /dev/dri/renderD128 permissions 0666, got err=%v mode=%v", err, fi.Mode().Perm())
	}

	ov, err := mgr.Overview(context.Background())
	if err != nil {
		t.Fatalf("Overview: %v", err)
	}
	var intel0 *HostGPUTarget
	for i := range ov.GPUTargets {
		if ov.GPUTargets[i].CDIDevice == "intel.com/gpu=0" {
			intel0 = &ov.GPUTargets[i]
			break
		}
	}
	if intel0 == nil {
		t.Fatalf("expected intel.com/gpu=0 in GPUTargets, got %+v", ov.GPUTargets)
	}
	if !strings.HasSuffix(intel0.RenderNode, "renderD128") || !strings.Contains(intel0.VAAPIDriver, "Intel iHD") {
		t.Fatalf("expected renderD128 and Intel iHD VAAPI driver, got %+v", intel0)
	}
	for _, n := range intel0.DeviceNodes {
		if strings.HasSuffix(n, "card1") || strings.HasSuffix(n, "renderD129") || strings.Contains(n, "nvidia") {
			t.Fatalf("intel.com/gpu=0 must not leak NVIDIA DRM/dev nodes: %v", intel0.DeviceNodes)
		}
	}
	if len(intel0.EncodeCodecs) < 3 || len(intel0.DecodeCodecs) < 4 {
		t.Fatalf("expected QuickSync encode/decode codecs parsed, got enc=%v dec=%v", intel0.EncodeCodecs, intel0.DecodeCodecs)
	}
}


