# PUQ-NAS

**PUQ-NAS** is an open-source, security-first, read-only Debian-based Network Attached Storage (NAS) operating system developed by **PUQ Software** ([puqsoftware.com](https://puqsoftware.com/)).

It combines **mandatory full-disk `LUKS2` encryption**, an **immutable read-only SquashFS OS with atomic A/B updates**, **Btrfs + Hybrid RAID (`PUQ-HR1` / `PUQ-HR2`)**, and a **modern, user-friendly windowed Web Desktop** (Go + Vue 3) designed for effortless daily management without needing a terminal.

- **Repository:** <https://github.com/puqcloud/puq-nas>
- **License:** [GNU General Public License v3.0](./LICENSE)
- **Changelog:** [CHANGELOG.md](./CHANGELOG.md)
- **Security Policy:** [SECURITY.md](./SECURITY.md)
- **Contributing:** [CONTRIBUTING.md](./CONTRIBUTING.md)

![PUQ-NAS Web Desktop Launcher](./assets/screenshots/02-web-desktop-launcher.png)

---

## Why PUQ-NAS?

### 1. Mandatory Full Encryption by Design (`LUKS2`)
Security is not an optional checkbox in PUQ-NAS — **everything is encrypted from day one**:
- **Stage 1 Vault Lock:** On every boot, the system pauses in Stage 1 (`System Vault Locked`). The encrypted configuration vault (`vault.luks`) and all storage pools remain completely locked until the administrator provides the **256-bit Master Recovery Key** (passphrase or `.key` file upload).
- **Encrypted Data Pools:** Every storage pool (`p3+`) is built on `mdadm -> LVM -> LUKS2 -> Btrfs`. Unencrypted data volumes are not permitted.
- **Encrypted Ephemeral Swap:** System swap (`md1` RAID 1) is encrypted on every boot using a fresh ephemeral random key (`/dev/mapper/puq_swap`).
- **Immutable Read-Only OS:** The operating system runs from a `zstd`-compressed SquashFS image on a read-only system RAID 1 (`md0`) with an in-memory `OverlayFS` and dual **A/B slots (`slot-a` / `slot-b`)** with automatic rollback protection.
- **Manual-Only Signed Updates:** Automatic OS updates are intentionally disabled. Online update checks verify **Ed25519** manifest signatures and **SHA-256** digests, and installations are always reviewed and triggered manually by the administrator.

### 2. User-Friendly Windowed Web Desktop
PUQ-NAS brings a clean, responsive, desktop-class browser interface (`:3035` HTTPS) so you can manage storage, files, users, drivers, and apps intuitively:
- **Multi-window Web Desktop:** Draggable/resizable app windows, Light & Dark themes, live system widgets, Top Taskbar tray indicators, and real-time SSE updates.
- **Guided Wizards & Visual Hardware Map:** Interactive 4-bay enclosure view (`Drive 1..N`), step-by-step wizards for creating pools, expanding RAID, replacing drives, repairing degraded arrays, and configuring SSD cache.
- **Zero-CLI Daily Administration:** Built-in Web File Manager (drag-and-drop folders, upload/download task monitor), Driver Manager (one-click NVIDIA/Intel/AMD/VirtIO drivers & Docker CDI), Device Manager, Resource Monitor, Log Center, and Task Scheduler.

---

## Screenshots

| Stage 1 `LUKS2` Vault Unlock | Storage Manager — Drive Enclosure & Health |
| :---: | :---: |
| ![Stage 1 Vault Unlock](./assets/screenshots/01-stage1-luks-unlock.png) | ![Storage Manager Overview](./assets/screenshots/03-storage-manager-overview.png) |

| Hybrid RAID (`PUQ-HR2`) & SSD Read-Write Cache | Control Panel — Info Center & Read-Only Boot USB |
| :---: | :---: |
| ![Storage Pool Hybrid RAID & SSD Cache](./assets/screenshots/04-storage-pool-hybrid-raid-cache.png) | ![Control Panel Info Center](./assets/screenshots/05-control-panel-info-center.png) |

| Shared Folders (`LUKS2` + `Btrfs` + POSIX ACLs) | File Services (`SMB`, `NFS`, `FTP`, `rsync`) |
| :---: | :---: |
| ![Shared Folders](./assets/screenshots/06-shared-folders.png) | ![File Services](./assets/screenshots/07-file-services.png) |

| Users, Groups, 2FA & Fine-Grained RBAC | Driver Manager (NVIDIA, Intel, AMD, Docker CDI) |
| :---: | :---: |
| ![Users and Groups](./assets/screenshots/08-users-groups-rbac.png) | ![Driver Manager](./assets/screenshots/09-driver-manager.png) |

| Device Manager (Hardware Topology & Kernel Modules) |
| :---: |
| ![Device Manager](./assets/screenshots/10-device-manager.png) |

---

## Implemented Features

### Encryption, Boot & System Security
- **Mandatory `LUKS2` Encryption:** All data volumes, configuration vault (`vault.luks`), and ephemeral swap (`md1`).
- **Read-Only OS + A/B Slots:** Dual `slot-a` / `slot-b` atomic OS updates with boot-attempt tracking and automatic rollback.
- **Read-Only Boot USB (`kexec`):** Boots the kernel/initrd from `md0` while keeping the USB stick strictly read-only.
- **Online Updates (Manual Only):** GitHub Releases integration with `ETag` polling, Ed25519 signature verification, `SHA-256` verification, resumable `HTTP Range` downloads, 3x/day staggered checks, and online Installer support.
- **Access Hardening:** RFC 6238 `TOTP` 2FA (QR onboarding), fine-grained RBAC (`Allow`/`Deny` per app and endpoint), `nftables` Firewall profiles, `Auto-Block`, `DoS Protection`, session revocation on password reset, and SSH key management (`root` key-only + per-user keys).

### Storage & Hybrid RAID
- **Hybrid & Standard RAID:** `PUQ-HR1` (1-disk fault tolerance), `PUQ-HR2` (2-disk fault tolerance), `RAID 0/1/5/6/10`, `Basic`, and `JBOD` on mixed-size drives.
- **Btrfs Volumes & Quotas:** Subvolume management, `qgroup` quotas, online expansion, defragmentation, balance, 2-phase data scrubbing, and Volume Benchmarks.
- **SSD Cache & Advisor:** Read-only and Read-Write SSD Cache (`raid0`/`raid1`/`raid5`) plus a 7–30 day background `SSD Cache Advisor` with hit-rate projections and CSV export.
- **Drive Lifecycle & Safety:** Hot Spare auto-replace, `Degraded` / `Repair` / `Replace` / `Add Drive` / `Change RAID` wizards, `USB` External Device vs Internal Storage modes, Write Cache control, and Secure Drive Wipe (Zero / One / Random / DoD 5220.22-M).

### File Sharing & Web File Manager
- **Protocols:** `SMB` (with `WS-Discovery` and `mDNS / DNS-SD`), `NFS` (5 squash modes), `FTP` / `Explicit FTPS`, `SFTP` (chrooted), and `rsync`.
- **Shared Folders:** Per-folder POSIX ACLs, Btrfs quotas, `#recycle` retention policies, and `User Home` service.
- **Web File Manager:** Tree/list browser, drag-and-drop file & folder uploads, multi-file download queue, and background File Task Monitor.

### Apps, Containers & Hardware
- **Docker-Isolated PUQ Apps & App Center:** Unprivileged containers behind an authenticated reverse proxy with remote `index.json` catalogs, custom Package Sources, one-click & scheduled updates, unified `EULA`/Licenses ledger, per-endpoint RBAC, Taskbar Tray API, and container image pruning.
- **Compose-First Container Manager & Quota Volumes:** Full Docker Compose stack management (`compose.yaml` + Visual Compose Editor), Quick Host Mounts, graphical Docker networks, interactive `xterm.js` container terminals, `Container Task Monitor`, and NOCOW `Quota Volumes` (custom save folder, sparse background move, `Mount`/`Unmount`, external `.img` detection & relink, `Import Existing Disk`, and scheduled cron `fstrim`).
- **Interactive Host & CLI Access:** Browser-based `NAS Web Shell` (`xterm.js`) over HTTPS `:3035` (per-user RBAC + `sudo`) and local `puqctl` CLI/TUI over `/run/puqnas/puqctl.sock` (`SO_PEERCRED` auth, SSE `--watch`, Bash completion).
- **Driver Manager & Multi-GPU Telemetry:** Optional kernel modules, NVIDIA/Intel/AMD GPU packages, offline `.puqdrv` archives, and Docker CDI spec generation (`/var/run/cdi/`).
- **Device Manager & Kernel Tuning:** Live PCI/USB/Storage/CPU tree (`sysfs`) and hardware-adaptive kernel tuning profiles.

### Monitoring, Logs & Automation
- **Resource Monitor:** Real-time CPU, RAM, swap, network, per-disk IOPS, per-volume throughput, GPU utilization/VRAM/temperature, and active process manager.
- **Log Center:** Centralized service, kernel (`dmesg`), audit, and container logs with retention/rotation, `.tar.gz` export, and remote `Syslog` forwarding.
- **Notification Center & Task Scheduler:** Email (SMTP), Webhook, and in-app alerts plus cron-like and Boot/Shutdown event-triggered tasks.

---

## Architecture & Repository Layout

- `cmd/` — Isolated Go daemons (`puqnasd` supervisor, `puqnas-gateway`, `puqnas-system`, `puqnas-storage`, `puqnas-storage-maint`, `puqnas-files`, `puqnas-logs`, `puqnas-jobs`, `puqnas-monitor`, `puqnas-apps`, `puqnas-installer`, `puqnas-usb`, `puqnas-core`, `puqctl`)
- `internal/` — Go packages (**Go standard library only** — zero third-party Go module dependencies)
- `web/` — Vue 3 + TypeScript + Tailwind CSS Web Desktop SPA (embedded into Go binaries)
- `build/` — Rootless Read-Only Boot USB (`boot-usb/`) and Debian `trixie` SquashFS OS (`rootfs/`) builders
- `scripts/` — Compliance checks (`check-compliance.sh`), USB flashing (`flash-usb.sh`), and driver packaging (`build-nvidia-puqdrv.py`)
- `assets/screenshots/` — UI screenshots for documentation

---

## Building from Source

### 1. Host Prerequisites (Debian / Ubuntu `x86_64`)

```bash
sudo apt-get update
sudo apt-get install -y \
  dosfstools mtools gdisk parted grub-efi-amd64-bin grub-pc-bin \
  squashfs-tools cpio xz-utils zstd binutils python3 \
  golang-go nodejs npm git
```

### 2. Build & Verification Commands

```bash
make help                 # List all available build targets
make check                # Run repository compliance checks (English-only, Clean-Room, GPLv3, SPDX)
make test-go              # Run go vet and unit tests with race detector
make build-web            # Typecheck and build the Vue 3 SPA into internal/webui/dist
make build-go             # Build all Go binaries into ./bin/
make build-dev-bundle     # Build .puqos OS bundle in ./dist/
make build-boot-usb       # Build Read-Only Boot USB image (dist/boot-usb.img)
make build-boot-usb-full  # Build Boot USB image with embedded .puqos OS bundle
make clean                # Remove build artifacts
```

---

## Bare-Metal Boot USB & Installation

### Option A: Flash Prebuilt Release Images (Recommended)

Download the latest available `puq-nas-boot-usb-*-amd64.img.gz` and its `.sha256` checksum from [GitHub Releases](https://github.com/puqcloud/puq-nas/releases/latest) and flash it to a USB drive (`>= 1 GiB`):

```bash
# Verify checksum
sha256sum -c puq-nas-boot-usb-*.img.gz.sha256

# Decompress and flash directly to your USB stick (replace /dev/sdX with your USB disk)
gzip -dc puq-nas-boot-usb-*-amd64.img.gz | sudo dd of=/dev/sdX bs=4M status=progress conv=fsync
```

### Option B: Build & Flash from Source

```bash
./scripts/flash-usb.sh --list
make flash-usb USB=/dev/sdX
```

### First-Time Hardware Installation

1. Insert the Boot USB and internal target drives (`>= 14 GiB` each; `2+` drives recommended for `md0`/`md1` RAID 1). Both **UEFI** (Secure Boot disabled) and **Legacy BIOS / CSM** are supported.
2. Boot from the USB drive, note the IP address on the Stage 0 console banner, and open `https://<NAS-IP>:3035` in a browser.
3. In the **Network Installer**:
   - Choose **Download from GitHub** (automatically fetches the latest available release and verifies its Ed25519 signature and `SHA-256` checksum), **Boot USB**, or **Upload from PC** (`.puqos`).
   - Select target disks, set your hostname, and **download/save the Master Recovery Key**.
4. Wait for partitioning (`10 GiB md0 + 2 GiB md1`, `vault.luks`, `slot-a`) and reboot.
5. Keep the Boot USB plugged in (it remains strictly Read-Only and hands off boot via `kexec` to `md0`), open `https://<NAS-IP>:3035`, and enter your **Master Recovery Key** to unlock Stage 1.
