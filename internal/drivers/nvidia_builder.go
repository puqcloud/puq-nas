// SPDX-License-Identifier: GPL-3.0-or-later

package drivers

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/puqcloud/puq-nas/internal/docker"
)

const nvidiaBuilderImage = "debian:trixie-slim"

// OnlineBuildResult summarizes the compiled artifacts staged into @puq-system/drivers/<id>/<version>/.
type OnlineBuildResult struct {
	Version       string
	KernelRelease string
	InstallDir    string
	Modules       []string
}

// OnlinePackageBuilderFunc downloads and builds an out-of-tree driver package (used by NVIDIA online installer and unit tests).
type OnlinePackageBuilderFunc func(
	ctx context.Context,
	item CatalogItem,
	opt DriverVersionOption,
	kernelRelease, sysAppsDir, tempDir, dockerSock string,
	report func(phase, msg string, step, totalSteps, pct int, dlBytes, totBytes, speed int64, logLine string),
) (OnlineBuildResult, error)

func defaultOnlineNVIDIABuilder(
	ctx context.Context,
	item CatalogItem,
	opt DriverVersionOption,
	kernelRelease, sysAppsDir, tempDir, dockerSock string,
	report func(phase, msg string, step, totalSteps, pct int, dlBytes, totBytes, speed int64, logLine string),
) (OnlineBuildResult, error) {
	if strings.TrimSpace(tempDir) == "" {
		return OnlineBuildResult{}, errors.New("Temporary Storage (@puq-temp) volume must be configured in Control Panel -> Storage Locations before downloading and compiling NVIDIA drivers")
	}
	if strings.TrimSpace(dockerSock) == "" {
		dockerSock = docker.DefaultDockerSocket
	}
	engine := docker.NewEngineClient(dockerSock)
	if err := engine.Ping(ctx); err != nil {
		return OnlineBuildResult{}, errors.New("Docker Engine (@puq-docker) must be configured and running in Storage Locations to compile NVIDIA kernel modules cleanly")
	}

	// Verify at least 3.5 GiB free space on @puq-temp for .run + extraction + kernel build.
	var stfs syscall.Statfs_t
	if err := syscall.Statfs(tempDir, &stfs); err == nil {
		freeBytes := stfs.Bavail * uint64(stfs.Bsize)
		const minFree = uint64(3500) * 1024 * 1024
		if freeBytes < minFree {
			return OnlineBuildResult{}, fmt.Errorf("Temporary Storage (@puq-temp) requires at least 3.5 GiB free space for NVIDIA kernel module compilation (available: %.1f GiB)", float64(freeBytes)/(1024*1024*1024))
		}
	}

	downloadsDir := filepath.Join(tempDir, "downloads")
	aptCacheDir := filepath.Join(tempDir, "apt-cache")
	workRoot := filepath.Join(tempDir, "driver-builds", fmt.Sprintf("nvidia-%s-%s", opt.Version, kernelRelease))
	for _, dir := range []string{downloadsDir, aptCacheDir, workRoot} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return OnlineBuildResult{}, fmt.Errorf("prepare build workspace in @puq-temp: %w", err)
		}
	}
	// Clean up ephemeral extracted sources & stage dir on exit; preserve cached downloads/ and apt-cache/!
	defer func() {
		_ = os.RemoveAll(filepath.Join(workRoot, "extracted"))
		_ = os.RemoveAll(filepath.Join(workRoot, "stage"))
		_ = os.Remove(filepath.Join(workRoot, "build.sh"))
	}()

	runFileName := fmt.Sprintf("NVIDIA-Linux-x86_64-%s.run", opt.Version)
	runFilePath := filepath.Join(downloadsDir, runFileName)
	legacyWorkRunPath := filepath.Join(workRoot, runFileName)

	// Migrate any previously downloaded .run from legacy workRoot into persistent @puq-temp/downloads/.
	if _, err := os.Stat(runFilePath); err != nil {
		if fi, lErr := os.Stat(legacyWorkRunPath); lErr == nil && fi.Size() > 0 {
			_ = os.Rename(legacyWorkRunPath, runFilePath)
		}
	}

	// STEP 2 of 6: Download official NVIDIA .run archive into @puq-temp/downloads (with HTTP Range resume & retries).
	needDownload := true
	if fi, err := os.Stat(runFilePath); err == nil && fi.Size() > 100*1024*1024 {
		if opt.SizeBytes <= 0 || fi.Size() == opt.SizeBytes {
			needDownload = false
			report("downloading", fmt.Sprintf("Using cached %s in @puq-temp/downloads...", runFileName), 2, 6, 45, fi.Size(), fi.Size(), 0,
				fmt.Sprintf("Found cached %s (%d MiB) in @puq-temp/downloads", runFileName, fi.Size()/(1024*1024)))
		}
	}
	if needDownload {
		var startBytes int64
		if pfi, pErr := os.Stat(runFilePath + ".part"); pErr == nil && pfi.Size() > 0 {
			startBytes = pfi.Size()
		}
		initPct := 6
		if opt.SizeBytes > 0 && startBytes > 0 {
			initPct = 6 + int((startBytes*39)/opt.SizeBytes)
			if initPct > 44 {
				initPct = 44
			}
		}
		report("downloading", fmt.Sprintf("Downloading %s from download.nvidia.com...", runFileName), 2, 6, initPct, startBytes, opt.SizeBytes, 0,
			fmt.Sprintf("Connecting to %s", opt.DownloadURL))

		err := StreamDownloadResumable(ctx, opt.DownloadURL, runFilePath, ResumableDownloadOptions{
			ExpectedSize: opt.SizeBytes,
			MaxAttempts:  8,
			StallTimeout: 45 * time.Second,
			OnProgress: func(dl, tot, speed int64) {
				pct := 6
				if tot > 0 {
					pct = 6 + int((dl*39)/tot)
					if pct > 45 {
						pct = 45
					}
				}
				report("downloading", fmt.Sprintf("Downloading NVIDIA %s installer...", opt.Version), 2, 6, pct, dl, tot, speed, "")
			},
			OnLog: func(logMsg string) {
				report("downloading", logMsg, 2, 6, initPct, startBytes, opt.SizeBytes, 0, logMsg)
			},
		})
		if err != nil {
			return OnlineBuildResult{}, err
		}
		if fi, sErr := os.Stat(runFilePath); sErr == nil {
			report("downloading", fmt.Sprintf("Downloaded %s (%.1f MiB)", runFileName, float64(fi.Size())/(1024*1024)), 2, 6, 45, fi.Size(), fi.Size(), 0,
				fmt.Sprintf("Download completed and cached in @puq-temp/downloads: %s (%d bytes)", runFileName, fi.Size()))
		}
	}

	// STEP 3 of 6: Prepare ephemeral Debian trixie builder image (with retry on slow links).
	report("preparing_builder", "Preparing isolated kernel module builder container (debian:trixie-slim)...", 3, 6, 48, 0, 0, 0,
		"Checking Docker builder image "+nvidiaBuilderImage)
	if !engine.ImageExists(ctx, nvidiaBuilderImage) {
		var pullErr error
		for attempt := 1; attempt <= 3; attempt++ {
			if ctx.Err() != nil {
				return OnlineBuildResult{}, ctx.Err()
			}
			if attempt > 1 {
				retryMsg := fmt.Sprintf("Retrying builder image pull %s (attempt %d/3)...", nvidiaBuilderImage, attempt)
				report("preparing_builder", retryMsg, 3, 6, 48, 0, 0, 0, retryMsg)
				if !sleepWithContext(ctx, retryBackoff(attempt)) {
					return OnlineBuildResult{}, ctx.Err()
				}
			}
			pullErr = engine.PullImageWithProgress(ctx, nvidiaBuilderImage, func(pp docker.PullProgress) {
				pct := 48 + (pp.Percent * 10 / 100)
				report("preparing_builder", fmt.Sprintf("Pulling builder image %s (%d%%)...", nvidiaBuilderImage, pp.Percent),
					3, 6, pct, pp.DownloadedBytes, pp.TotalBytes, 0, "")
			})
			if pullErr == nil {
				break
			}
		}
		if pullErr != nil {
			return OnlineBuildResult{}, fmt.Errorf("pull builder image %s: %w", nvidiaBuilderImage, pullErr)
		}
	}

	// STEP 4 of 6: Compile NVIDIA kernel modules inside ephemeral container against exact host kernel headers.
	scriptPath := filepath.Join(workRoot, "build.sh")
	if err := os.WriteFile(scriptPath, []byte(nvidiaContainerBuildScript), 0o755); err != nil {
		return OnlineBuildResult{}, fmt.Errorf("write build.sh: %w", err)
	}
	_ = os.RemoveAll(filepath.Join(workRoot, "extracted"))
	_ = os.RemoveAll(filepath.Join(workRoot, "stage"))

	cliConfigDir := "/run/puqnas/docker/cli-config"
	_ = os.MkdirAll(cliConfigDir, 0o700)

	containerName := fmt.Sprintf("puqnas-drvbuild-nvidia-%d", time.Now().Unix())
	report("compiling_modules", fmt.Sprintf("Compiling NVIDIA %s kernel modules for Linux %s...", opt.Version, kernelRelease),
		4, 6, 60, 0, 0, 0, fmt.Sprintf("Starting ephemeral builder container %s (flavor=%s, apt-cache=@puq-temp/apt-cache)", containerName, opt.KernelFlavor))

	dockerBin, err := exec.LookPath("docker")
	if err != nil {
		return OnlineBuildResult{}, fmt.Errorf("docker CLI not found: %w", err)
	}
	args := []string{
		"--host", "unix://" + dockerSock,
		"run", "--rm",
		"--network=host",
		"--name", containerName,
		"-e", "HOME=/tmp",
		"-e", "DEBIAN_FRONTEND=noninteractive",
		"-e", "INITRD=No",
		"-e", "KREL=" + kernelRelease,
		"-e", "NV_VER=" + opt.Version,
		"-e", "RUN_FILE=" + runFileName,
		"-e", "KERNEL_FLAVOR=" + opt.KernelFlavor,
		"-v", downloadsDir + ":/downloads:ro",
		"-v", aptCacheDir + ":/var/cache/apt/archives",
		"-v", workRoot + ":/work",
		nvidiaBuilderImage,
		"/bin/sh", "/work/build.sh",
	}
	cmd := exec.CommandContext(ctx, dockerBin, args...)
	cmd.Env = append(os.Environ(), "DOCKER_CONFIG="+cliConfigDir, "HOME=/tmp")
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return OnlineBuildResult{}, err
	}
	cmd.Stderr = cmd.Stdout
	if err := cmd.Start(); err != nil {
		return OnlineBuildResult{}, fmt.Errorf("start builder container: %w", err)
	}

	// Ensure container is forcefully stopped if context is cancelled.
	doneWatch := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			rmCmd := exec.Command(dockerBin, "--host", "unix://"+dockerSock, "rm", "-f", containerName)
			rmCmd.Env = append(os.Environ(), "DOCKER_CONFIG="+cliConfigDir, "HOME=/tmp")
			_ = rmCmd.Run()
		case <-doneWatch:
		}
	}()

	curPct := 60
	var tailLines []string
	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 64*1024), 512*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		tailLines = append(tailLines, line)
		if len(tailLines) > 30 {
			tailLines = tailLines[len(tailLines)-30:]
		}
		switch {
		case strings.HasPrefix(line, "[PUQ-STEP:HEADERS]"):
			curPct = 62
			msg := strings.TrimSpace(strings.TrimPrefix(line, "[PUQ-STEP:HEADERS]"))
			report("compiling_modules", msg, 4, 6, curPct, 0, 0, 0, msg)
		case strings.HasPrefix(line, "Get:") || strings.HasPrefix(line, "Unpacking ") || strings.HasPrefix(line, "Setting up "):
			if curPct < 71 {
				curPct++
			}
			report("compiling_modules", "Installing kernel headers & compiler: "+line, 4, 6, curPct, 0, 0, 0, "")
		case strings.HasPrefix(line, "[PUQ-STEP:EXTRACT]"):
			curPct = 73
			msg := strings.TrimSpace(strings.TrimPrefix(line, "[PUQ-STEP:EXTRACT]"))
			report("extracting", msg, 4, 6, curPct, 0, 0, 0, msg)
		case strings.HasPrefix(line, "[PUQ-STEP:COMPILE]"):
			curPct = 77
			msg := strings.TrimSpace(strings.TrimPrefix(line, "[PUQ-STEP:COMPILE]"))
			report("compiling_modules", msg, 4, 6, curPct, 0, 0, 0, msg)
		case strings.HasPrefix(line, "[PUQ-STEP:STAGE]"):
			curPct = 87
			msg := strings.TrimSpace(strings.TrimPrefix(line, "[PUQ-STEP:STAGE]"))
			report("staging", msg, 4, 6, curPct, 0, 0, 0, msg)
		case strings.Contains(line, "CONFTEST:") || strings.Contains(line, "CC [M]") || strings.Contains(line, "LD [M]") || strings.Contains(line, "BTF [M]"):
			if curPct < 86 && (strings.Contains(line, "CC [M]") || strings.Contains(line, "LD [M]")) {
				curPct++
			}
			report("compiling_modules", fmt.Sprintf("Building kernel module: %s", line), 4, 6, curPct, 0, 0, 0, "")
		}
	}
	waitErr := cmd.Wait()
	close(doneWatch)
	if ctx.Err() != nil {
		return OnlineBuildResult{}, ctx.Err()
	}
	if waitErr != nil {
		summary := strings.Join(tailLines, " | ")
		if len(summary) > 700 {
			summary = summary[len(summary)-700:]
		}
		return OnlineBuildResult{}, fmt.Errorf("NVIDIA %s kernel module build failed for kernel %s: %v (%s)", opt.Version, kernelRelease, waitErr, summary)
	}

	// STEP 5 of 6: Write manifest & SHA256SUMS and stage atomically onto @puq-system.
	stageDir := filepath.Join(workRoot, "stage")
	modDir := filepath.Join(stageDir, "modules", kernelRelease)
	wantedOrder := []string{"nvidia.ko", "nvidia-modeset.ko", "nvidia-uvm.ko", "nvidia-drm.ko"}
	var builtModules []string
	for _, mName := range wantedOrder {
		if fi, err := os.Stat(filepath.Join(modDir, mName)); err == nil && fi.Size() > 0 {
			builtModules = append(builtModules, mName)
		}
	}
	if len(builtModules) == 0 {
		return OnlineBuildResult{}, fmt.Errorf("builder finished without producing nvidia.ko under %s", modDir)
	}

	man := PuqDrvManifest{
		ID:            item.ID,
		Name:          item.Name,
		Version:       opt.Version,
		Vendor:        item.Vendor,
		Category:      item.Category,
		SPDXLicense:   item.SPDXLicense,
		KernelRelease: kernelRelease,
		Arch:          runtime.GOARCH,
		CDIDevice:     item.CDIDevice,
		Modules:       builtModules,
	}
	manRaw, _ := json.MarshalIndent(man, "", "  ")
	if err := os.WriteFile(filepath.Join(stageDir, "manifest.json"), append(manRaw, '\n'), 0o644); err != nil {
		return OnlineBuildResult{}, err
	}
	if _, err := os.Stat(filepath.Join(stageDir, "LICENSE.txt")); err != nil {
		_ = os.WriteFile(filepath.Join(stageDir, "LICENSE.txt"), []byte(item.EULAText+"\n"), 0o644)
	}
	if err := writeDirectorySHA256Sums(stageDir); err != nil {
		return OnlineBuildResult{}, err
	}

	report("staging", fmt.Sprintf("Staging NVIDIA %s modules and runtime libraries onto @puq-system...", opt.Version),
		5, 6, 92, 0, 0, 0, fmt.Sprintf("Built modules: %s", strings.Join(builtModules, ", ")))

	driversRoot := filepath.Clean(filepath.Join(sysAppsDir, "drivers"))
	installDir := filepath.Clean(filepath.Join(driversRoot, item.ID, opt.Version))
	if !strings.HasPrefix(installDir, driversRoot+string(os.PathSeparator)) {
		return OnlineBuildResult{}, fmt.Errorf("unsafe driver install path for %q", item.ID)
	}
	_ = os.RemoveAll(installDir)
	if err := os.MkdirAll(filepath.Dir(installDir), 0o755); err != nil {
		return OnlineBuildResult{}, err
	}
	if err := copyDirRecursive(stageDir, installDir); err != nil {
		return OnlineBuildResult{}, fmt.Errorf("copy compiled NVIDIA driver to @puq-system: %w", err)
	}

	// Remove ephemeral build workspace; keep @puq-temp/downloads/*.run and @puq-temp/apt-cache/*.deb cached!
	_ = os.RemoveAll(workRoot)

	return OnlineBuildResult{
		Version:       opt.Version,
		KernelRelease: kernelRelease,
		InstallDir:    installDir,
		Modules:       builtModules,
	}, nil
}

func writeDirectorySHA256Sums(rootDir string) error {
	var lines []string
	err := filepath.Walk(rootDir, func(path string, info os.FileInfo, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return nil
		}
		rel, err := filepath.Rel(rootDir, path)
		if err != nil || rel == "." || rel == "SHA256SUMS" {
			return nil
		}
		sum, err := sha256HexFile(path)
		if err != nil {
			return err
		}
		lines = append(lines, fmt.Sprintf("%s  %s", sum, filepath.ToSlash(rel)))
		return nil
	})
	if err != nil {
		return err
	}
	sort.Strings(lines)
	return os.WriteFile(filepath.Join(rootDir, "SHA256SUMS"), []byte(strings.Join(lines, "\n")+"\n"), 0o644)
}

const nvidiaContainerBuildScript = `#!/bin/sh
set -eu

echo "[PUQ-STEP:HEADERS] Installing Debian trixie kernel headers and GCC toolchain for Linux ${KREL}..."
# Preserve downloaded .deb packages in @puq-temp/apt-cache across retries and driver upgrades.
rm -f /etc/apt/apt.conf.d/docker-clean 2>/dev/null || true
mkdir -p /var/cache/apt/archives/partial

cat >/etc/apt/sources.list.d/puqnas-trixie.list <<'EOF'
deb http://deb.debian.org/debian trixie main
deb http://deb.debian.org/debian trixie-updates main
deb http://security.debian.org/debian-security trixie-security main
EOF
rm -f /etc/apt/sources.list.d/debian.sources /etc/apt/sources.list 2>/dev/null || true

APT_OPTS="-o Acquire::Retries=5 -o Acquire::http::Timeout=60 -o Acquire::https::Timeout=60"
apt-get ${APT_OPTS} update
INITRD=No apt-get ${APT_OPTS} install -y --no-install-recommends \
  "linux-headers-${KREL}" \
  gcc gcc-14 libgcc-14-dev libc6-dev make bc kmod xz-utils binutils ca-certificates

if [ ! -d "/lib/modules/${KREL}/build" ]; then
  echo "Kernel build directory /lib/modules/${KREL}/build missing after installing linux-headers-${KREL}" >&2
  exit 1
fi

RUN_SRC="/downloads/${RUN_FILE}"
if [ ! -f "${RUN_SRC}" ] && [ -f "/work/${RUN_FILE}" ]; then
  RUN_SRC="/work/${RUN_FILE}"
fi

echo "[PUQ-STEP:EXTRACT] Extracting ${RUN_FILE} in @puq-temp..."
rm -rf /work/extracted /work/stage
sh "${RUN_SRC}" --extract-only --target /work/extracted

KMOD_DIR=""
if [ "${KERNEL_FLAVOR:-proprietary}" = "open" ] && [ -d "/work/extracted/kernel-open" ]; then
  KMOD_DIR="/work/extracted/kernel-open"
elif [ -d "/work/extracted/kernel" ]; then
  KMOD_DIR="/work/extracted/kernel"
elif [ -d "/work/extracted/kernel-open" ]; then
  KMOD_DIR="/work/extracted/kernel-open"
else
  echo "No kernel or kernel-open directory found in ${RUN_FILE}" >&2
  exit 1
fi

JOBS="$(nproc 2>/dev/null || echo 2)"
echo "[PUQ-STEP:COMPILE] Compiling NVIDIA ${NV_VER} kernel modules ($(basename "${KMOD_DIR}"), -j${JOBS})..."
# Pass KERNEL_UNAME (do NOT override SYSSRC/SYSOUT) so NVIDIA's Makefile resolves Debian's split
# /lib/modules/${KREL}/source (linux-headers-*-common) and /lib/modules/${KREL}/build (linux-headers-*-amd64).
make -j"${JOBS}" -C "${KMOD_DIR}" \
  KERNEL_UNAME="${KREL}" \
  CC=gcc-14 \
  NV_VERBOSE=0 \
  IGNORE_CC_MISMATCH=1 \
  modules

echo "[PUQ-STEP:STAGE] Stripping debug symbols and packaging runtime libraries..."
mkdir -p "/work/stage/modules/${KREL}" "/work/stage/firmware/nvidia/${NV_VER}" "/work/stage/bin" "/work/stage/lib"

for ko in nvidia.ko nvidia-modeset.ko nvidia-uvm.ko nvidia-drm.ko; do
  if [ -f "${KMOD_DIR}/${ko}" ]; then
    cp -f "${KMOD_DIR}/${ko}" "/work/stage/modules/${KREL}/${ko}"
    strip --strip-debug "/work/stage/modules/${KREL}/${ko}" 2>/dev/null || true
  fi
done

if [ -d "/work/extracted/firmware" ]; then
  for fw in /work/extracted/firmware/*.bin; do
    if [ -f "${fw}" ]; then
      cp -f "${fw}" "/work/stage/firmware/nvidia/${NV_VER}/"
      cp -f "${fw}" "/work/stage/firmware/nvidia/" 2>/dev/null || true
    fi
  done
fi

for b in nvidia-smi nvidia-modprobe nvidia-debugdump; do
  if [ -f "/work/extracted/${b}" ]; then
    cp -f "/work/extracted/${b}" "/work/stage/bin/${b}"
    chmod 0755 "/work/stage/bin/${b}"
  fi
done

for libprefix in \
  libnvidia-ml.so \
  libcuda.so \
  libnvcuvid.so \
  libnvidia-encode.so \
  libnvidia-opticalflow.so \
  libnvidia-ptxjitcompiler.so \
  libnvidia-nvvm.so \
  libnvidia-cfg.so \
  libnvidia-allocator.so \
  libnvidia-pkcs11-openssl3.so \
  libnvidia-pkcs11.so; do
  for f in /work/extracted/${libprefix}*; do
    if [ -f "${f}" ] && [ ! -L "${f}" ]; then
      base="$(basename "${f}")"
      cp -f "${f}" "/work/stage/lib/${base}"
      chmod 0755 "/work/stage/lib/${base}"
      soname="$(readelf -d "${f}" 2>/dev/null | awk -F'[][]' '/SONAME/{print $2; exit}')"
      if [ -z "${soname}" ]; then
        soname="$(echo "${base}" | sed -E 's/^(.+\.so)\..*$/\1.1/')"
      fi
      plain="$(echo "${base}" | sed -E 's/^(.+\.so)\..*$/\1/')"
      if [ -n "${soname}" ] && [ "${soname}" != "${base}" ]; then
        ln -sf "${base}" "/work/stage/lib/${soname}"
      fi
      if [ -n "${plain}" ] && [ "${plain}" != "${base}" ] && [ "${plain}" != "${soname}" ]; then
        ln -sf "${soname}" "/work/stage/lib/${plain}"
      fi
    fi
  done
done

if [ -f "/work/extracted/LICENSE" ]; then
  cp -f "/work/extracted/LICENSE" "/work/stage/LICENSE.txt"
fi
rm -rf /work/extracted
echo "[PUQ-STEP:DONE] NVIDIA ${NV_VER} package staged."
`
