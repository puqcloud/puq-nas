![PUQ-NAS](./assets/branding/puq-nas-banner.png)

# PUQ-NAS

[![Release](./assets/badges/release.svg)](https://github.com/puqcloud/puq-nas/releases/latest)
[![Boot USB](./assets/badges/boot-usb.svg)](https://github.com/puqcloud/puq-nas/releases/latest)
[![License: GPLv3](./assets/badges/license.svg)](./LICENSE)
[![OS: Debian 13 Trixie](./assets/badges/os.svg)](https://www.debian.org/)
[![Backend: Go 1.23 stdlib](./assets/badges/backend.svg)](https://go.dev/)
[![Frontend: Vue 3 + TypeScript](./assets/badges/frontend.svg)](https://vuejs.org/)
[![Storage: LUKS2 + Btrfs](./assets/badges/storage.svg)](https://btrfs.readthedocs.io/)
[![PUQ Apps SDK](./assets/badges/sdk.svg)](https://github.com/puqcloud/puq-nas-apps)
[![Donate via PayPal](./assets/badges/donate-paypal.svg)](https://www.paypal.com/donate/?hosted_button_id=2XZA9R384M7R6)

**PUQ-NAS** is an open-source, security-first, read-only Debian-based Network Attached Storage (NAS) operating system developed by **PUQ Software** ([puqsoftware.com](https://puqsoftware.com/)).

It combines **mandatory full-disk `LUKS2` encryption**, an **immutable read-only SquashFS OS with atomic A/B updates**, **Btrfs + Hybrid RAID (`PUQ-HR1` / `PUQ-HR2`)**, **Docker Compose & App Center isolation**, and a **modern windowed Web Desktop** (Go + Vue 3) designed for effortless daily management without needing a terminal.

[Releases & Downloads](https://github.com/puqcloud/puq-nas/releases/latest) · [Build Custom Apps (`puq-nas-apps`)](https://github.com/puqcloud/puq-nas-apps) · [Changelog](./CHANGELOG.md) · [Security Policy](./SECURITY.md) · [Contributing](./CONTRIBUTING.md) · [PUQ Software](https://puqsoftware.com/) · [Donate via PayPal](https://www.paypal.com/donate/?hosted_button_id=2XZA9R384M7R6)

![PUQ-NAS Web Desktop Launcher](./assets/screenshots/02-web-desktop-launcher.png)

---

## Why PUQ-NAS?

### 1. Mandatory Full Encryption by Design (`LUKS2`)
Security is not an optional checkbox in PUQ-NAS — **everything is encrypted from day one**:
- **Stage 1 Vault Lock:** On every boot, the system pauses in Stage 1 (`System Vault Locked`). The encrypted configuration vault (`vault.luks`) and all storage pools remain completely locked until the administrator provides the **256-bit Master Recovery Key** (passphrase or `.key` file upload).
- **Encrypted Data Pools:** Every storage pool (`p3+`) is built on `mdadm -> LVM -> LUKS2 -> Btrfs`. Unencrypted data volumes are not permitted, and operable degraded pools auto-mount resiliently so data stays accessible while arrays heal.
- **Encrypted Ephemeral Swap:** System swap (`md1` RAID 1) is encrypted on every boot using a fresh ephemeral random key (`/dev/mapper/puq_swap`) with automatic mirror self-healing.
- **Immutable Read-Only OS:** The operating system runs from a `zstd`-compressed SquashFS image on a read-only system RAID 1 (`md0`) with an in-memory `OverlayFS` and dual **A/B slots (`slot-a` / `slot-b`)** with automatic rollback protection.
- **Manual-Only Signed Updates:** Automatic OS updates are intentionally disabled. Online update checks verify **Ed25519** manifest signatures and **SHA-256** digests, supporting combined online `Boot USB + OS` updates with live chunked progress, and installations are always reviewed and triggered manually by the administrator.

### 2. User-Friendly Windowed Web Desktop
PUQ-NAS brings a clean, responsive, desktop-class browser interface (`:3035` HTTPS) so you can manage storage, files, users, containers, drivers, and apps intuitively:
- **Multi-Window Web Desktop:** Draggable/resizable app windows, Light & Dark themes, live system widgets, Top Taskbar tray indicators, and real-time SSE updates.
- **Guided Wizards & Visual Hardware Map:** Interactive 4-bay enclosure view (`Drive 1..N`), step-by-step wizards for creating pools, expanding RAID, replacing drives, repairing degraded arrays, and configuring SSD cache.
- **Zero-CLI Daily Administration:** Built-in Web File Manager (drag-and-drop folders, upload/download task monitor), Compose-first Container Manager with NOCOW `Quota Volumes`, Driver Manager (one-click NVIDIA/Intel/AMD/VirtIO drivers & Docker CDI), Device Manager, Resource Monitor, Log Center, and Task Scheduler.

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

## Build Custom Applications & Repositories (`PUQ-NAS Apps SDK`)

PUQ-NAS supports native, sandboxed applications (**`PUQ Apps`**) and self-hosted **`App Center`** repositories. All SDK documentation, JSON schemas, starter templates, and reference applications live in the companion repository:

> **Companion SDK & Catalog Repository:** **<https://github.com/puqcloud/puq-nas-apps>**

Whether you are a developer building a NAS integration or using an AI coding agent to scaffold a package, `puq-nas-apps` contains everything needed to build, validate, and distribute `.puqapp` packages:

- **Developer Specification & JSON Schemas:**
  - [`sdk/PUQ-APP-DEVELOPER-GUIDE.md`](https://github.com/puqcloud/puq-nas-apps/blob/main/sdk/PUQ-APP-DEVELOPER-GUIDE.md) — Complete AppSDK v1 architecture, reverse-proxy routing (`/app/<app_id>/`), Unix Domain Socket IPC (`app.sock` / `host.sock`), and lifecycle rules.
  - [`sdk/schema/puq-app.schema.json`](https://github.com/puqcloud/puq-nas-apps/blob/main/sdk/schema/puq-app.schema.json) & [`sdk/schema/index.schema.json`](https://github.com/puqcloud/puq-nas-apps/blob/main/sdk/schema/index.schema.json) — Draft 2020-12 JSON Schemas for `puq-app.json` and `index.json`.
- **AI-Ready App & Repository Builder Guides:**
  - [`ai/llms.txt`](https://github.com/puqcloud/puq-nas-apps/blob/main/ai/llms.txt) — Compact machine-readable entry point and invariants.
  - [`ai/AI-APP-BUILDER-GUIDE.md`](https://github.com/puqcloud/puq-nas-apps/blob/main/ai/AI-APP-BUILDER-GUIDE.md) & [`ai/AI-REPO-BUILDER-GUIDE.md`](https://github.com/puqcloud/puq-nas-apps/blob/main/ai/AI-REPO-BUILDER-GUIDE.md) — Step-by-step instructions to build an app or host your own `index.json` repository.
  - [`ai/PROMPT-TEMPLATE.md`](https://github.com/puqcloud/puq-nas-apps/blob/main/ai/PROMPT-TEMPLATE.md), [`ai/CHECKLIST.md`](https://github.com/puqcloud/puq-nas-apps/blob/main/ai/CHECKLIST.md), and [`ai/templates/`](https://github.com/puqcloud/puq-nas-apps/tree/main/ai/templates) — Ready-to-use prompts, verification checklist, and starter manifests.
- **3 Native Execution Modes:**
  - `shared-service` — Single or multi-container Compose stack shared across authorized NAS users.
  - `shared-personal` — User-aware application receiving authenticated `X-PUQ-*` identity headers and host IPC over Unix Domain Sockets.
  - `per-user-instance` — Dedicated isolated container and Btrfs storage slot per user with automatic idle `Auto-Sleep`.
- **Two Ways to Distribute & Install:**
  1. **Remote Repository (`index.json`):** Host a portable `index.json` catalog on GitHub, GitLab, or any HTTPS server and add its URL in **`App Center -> Settings -> Package Sources`**.
  2. **Offline Package (`.puqapp`):** Archive `apps/<app_id>/` (`puq-app.json`, `compose.json`, `locales/`, `assets/`) as a `.tar.gz` / `.puqapp` file and install via **`App Center -> Manual Install`**.

**Official Catalog URLs (`puq-nas-apps`):**
- Stable Catalog (`main`): `https://raw.githubusercontent.com/puqcloud/puq-nas-apps/main/index.json`
- Dev & Example Catalog (`dev`): `https://raw.githubusercontent.com/puqcloud/puq-nas-apps/dev/index.json`

---

## Technology Stack & Clean-Room Engineering

| Layer | Technologies & Implementation |
| :--- | :--- |
| **Base OS & Boot** | Debian 13 (`trixie` `main`), Linux Kernel `6.12 LTS`, GRUB2 (UEFI + Legacy BIOS), Read-Only `PUQBOOT` USB + `kexec`, `zstd` SquashFS + `tmpfs` `OverlayFS`, dual `slot-a` / `slot-b` A/B system partitions on `md0` |
| **Cryptography & Updates** | `LUKS2` (`cryptsetup`), per-boot ephemeral encrypted swap (`md1`), Ed25519-signed release manifests, `SHA-256` verification, RFC 6238 `TOTP` 2FA, `PUQ-NAS Local CA` + TLS 1.2/1.3 |
| **Storage Stack** | `mdadm` (`PUQ-HR1`, `PUQ-HR2`, `RAID 0/1/5/6/10`), `LVM2` (`dm-cache` `smq` RO/RW SSD Cache + 128 MiB HA reserve), `Btrfs` (subvolumes, `qgroup` quotas, `FICLONE` Fast Clone, `FIDEDUPERANGE` block deduplication, scrub/balance) |
| **Backend Control Plane** | **Go 1.23 (100% standard library — zero external Go module dependencies, `CGO_ENABLED=0`)**, 10 supervised daemons under `puqnasd` over Unix Domain Sockets (`SO_PEERCRED`), SSE event hub, and `puqctl` CLI/TUI |
| **Web Desktop SPA** | Vue 3 (Composition API), TypeScript, Tailwind CSS, Vite, `xterm.js` (`NAS Web Shell` & container consoles), embedded via `go:embed` |
| **Containers & File Protocols** | Docker Engine (`docker.io` + Compose v2 + NVIDIA/VA-API Docker CDI + NOCOW `Quota Volumes`), `Samba` (`vfs_btrfs`, `WS-Discovery`, `mDNS`), Kernel `NFSv3/v4.1/v4.2`, `FTP/FTPS`, `SFTP`, `rsync`, `nftables` |

PUQ-NAS is built as a **100% original Clean-Room implementation** under **GNU GPL v3.0** with automated compliance checks (`make check`) and continuous testing across both virtualized and bare-metal multi-drive / GPU hardware.

---

## Implemented Features

### Encryption, Boot & System Security
- **Mandatory `LUKS2` Encryption:** All data volumes, configuration vault (`vault.luks`), and ephemeral swap (`md1`).
- **Read-Only OS + A/B Slots:** Dual `slot-a` / `slot-b` atomic OS updates with boot-attempt tracking, pending-update cancellation, and automatic rollback.
- **Read-Only Boot USB (`0.3.1`, `kexec`):** Boots the kernel/initrd from `md0` while keeping the USB stick strictly read-only, with enterprise SAS/RAID HBA early-boot drivers (`megaraid_sas`, `mpt3sas`, `smartpqi`, `hpsa`, `aacraid`), embedded CA root certificates, non-flushing DHCP renewals, manifest-driven version checks, combined online `Boot USB + OS` updates, and live chunked flash progress.
- **Online Updates (Manual Only):** GitHub Releases integration with `ETag` polling, Ed25519 signature verification, `SHA-256` verification, resumable `HTTP Range` downloads, 3x/day staggered checks, and online Installer support.
- **Access Hardening:** RFC 6238 `TOTP` 2FA with replay protection (`lastUsedStep`), fine-grained RBAC (`Allow`/`Deny` per app and endpoint), `nftables` Firewall profiles, `Auto-Block`, `DoS Protection`, session rotation & revocation on password change/reset, strict config input validation, and SSH key management (`root` key-only + per-user keys).

### Storage & Hybrid RAID
- **Hybrid & Standard RAID:** `PUQ-HR1` (1-disk fault tolerance), `PUQ-HR2` (2-disk fault tolerance), `RAID 0/1/5/6/10`, `Basic`, and per-disk `JBOD` (supporting single-drive expansion with drives of any capacity) on mixed-size drives.
- **Resilient Always-On Mounting, Device-Shift Reconciliation & `md1` Self-Heal:** Automatic degraded/partial pool assembly and RW mounting, persistent UUID/LVM `/dev/sdX` device-shift reconciliation across `Basic`, `JBOD`, and MD RAID pools with `Conflict` protection, 10-second background pool reconciliation, and automatic `md1` encrypted swap mirror healing on unlock or via `Repair System RAID`.
- **Btrfs Volumes & Quotas:** Subvolume management, `qgroup` quotas, online expansion, defragmentation, balance, 2-phase data scrubbing, block deduplication (`FIDEDUPERANGE`), and Volume Benchmarks.
- **SSD Cache & Advisor:** Read-only and Read-Write SSD Cache (`raid0`/`raid1`/`raid5`) with automatic multi-TiB `--chunksize` scaling, asynchronous background removal, isolated data VG capacity accounting, plus a 7–30 day `SSD Cache Advisor` with hit-rate projections and CSV export.
- **Drive Lifecycle & Safety:** Hot Spare auto-replace, `Degraded` / `Repair` / `Replace` / `Add Drive` / `Change RAID` wizards, `USB` External Device vs Internal Storage modes, Write Cache control, and Secure Drive Wipe (Zero / One / Random / DoD 5220.22-M).

### File Sharing & Web File Manager
- **Protocols:** `SMB` (with `vfs_btrfs`, `WS-Discovery`, and `mDNS / DNS-SD`), `NFS` (5 squash modes, `NFSv3/v4.1/v4.2`), `FTP` / `Explicit FTPS`, `SFTP` (chrooted), and `rsync`.
- **Shared Folders:** Per-folder POSIX ACLs, Btrfs quotas, `#recycle` retention policies, and `User Home` service.
- **Web File Manager:** Tree/list browser, drag-and-drop file & folder uploads, multi-file download queue, and background File Task Monitor.

### Apps, Containers & Hardware
- **Always-On Docker Engine & Compose-First Container Manager:** Continuous `dockerd` supervisor (`NOCOW` BoltDB, `nf_conntrack_netlink`, 45s graceful shutdown), dedicated Container Manager storage pools with UUID/DAG dependency tracking, `.tar.zst` and PBS project backups, configurable FIFO migration/backup concurrency queues, multi-source project import (`Files` / `Archive` / `NAS Folder` / `Paste YAML`), canonical `<project>_<service>` naming, unified Container Detail view with sparklines & healthchecks, Visual Compose Editor, Quick Host Mounts, graphical Docker networks, interactive `xterm.js` container terminals, `Container Task Monitor`, VMM-style `Storage Content Inspector`, and NOCOW `Quota Volumes` (`Save Folder`, sparse move, `Mount`/`Unmount`, `Locate .img`, `Import Existing Disk`, and cron `fstrim`).
- **Docker-Isolated `PUQ Apps`, `App Center`, `PUQ Backup Center` & `PUQ Download Manager`:** Unprivileged containers behind an authenticated reverse proxy with `PUQ Seat & Hardware Broker` GPU/display delegation, live per-slot `Move Storage` with rollback, Desktop App Widgets, app-managed cron schedules (`scheduler.manage`), `puq:toast` notifications, remote `index.json` catalogs (including official [`PUQ Backup Center`](https://github.com/puqcloud/puq-nas-app-backup-center) via Backup Provider API v1 + `delta_v2` Btrfs CoW snapshots + `@homes` subvolume support, and [`PUQ Download Manager`](https://github.com/puqcloud/puq-nas-app-download-manager)), Top-Taskbar `App Update` indicator, encrypted `Orphaned Data` storage ledger & cleanup, custom Package Sources, one-click & scheduled updates, unified `EULA`/Licenses ledger, strict RBAC, Taskbar Tray API, and image pruning.
- **KVM/QEMU Virtual Machine Manager (`puqnas-vm`):** Single-node hypervisor with `OVMF` UEFI (branded boot splash + `swtpm` TPM 2.0) and `SeaBIOS`, `noVNC` + `xterm.js` serial consoles, standalone `VM Detail` windows, FIFO migration/backup concurrency queues, inline text progress & async queued deletion, datastore deduplication & `Detach & Delete` disk unblocking, concurrent multi-VM shared ISO booting (`file.locking=off`) & QEMU 10 QMP `blockdev-*` live optical swaps, VM Resource Pools, Linked Clones, full QEMU Guest Agent (`QGA`) integration, live QMP hotplug & throttling, live `drive-mirror` disk/config migration (`local_btrfs`, NAS `folder`, shared `Remote Storage` `NFS`/`PBS`), full cloning, live RAM snapshots, pure-Go `.vma.zst`/`OVA` import & backup with `.protected` locks, `Cloud-Init` Snippets, `nftables` VM firewall, VMM Garbage Collector & diagnostic bundles, and `puqctl vm` CLI.
- **Thermal, IPMI/BMC, Fan Control & `Hardware & Power`:** `lm-sensors`, `ipmitool`, CPU/RAPL, motherboard, GPU, `IPMI DCMI` power-meter, and zero-wake `drivetemp`/`smartctl -n standby` drive telemetry; `Thermal & Sensors` widget and historical charts with configurable alarms; interactive SVG fan curve editor with 4-stage acoustic smoother (`hwmon-pwm`, Dell/Supermicro/ASRock IPMI, read-only), Dry-Run simulator, `Fail-Safe` hardware `AUTO` restoration, AC `Power Recovery`, `Beep Control`, scheduled power-on/shutdown, `UPS (NUT)` support, `Wake on LAN`, RAID-aware `HDD Hibernation`, and `Chassis LEDs`.
- **Interactive Host & CLI Access:** Browser-based `NAS Web Shell` (`xterm.js`) over HTTPS `:3035` (per-user RBAC + `sudo`) and local `puqctl` CLI/TUI over `/run/puqnas/puqctl.sock` (`SO_PEERCRED` auth, SSE `--watch`, Bash completion).
- **Driver Manager & Multi-GPU Telemetry:** Optional kernel modules (including server BMC display drivers `mgag200` and `ast`), NVIDIA/Intel/AMD GPU packages, offline `.puqdrv` archives, and Docker CDI spec generation (`/var/run/cdi/`).
- **Device Manager & Kernel Tuning:** Live PCI/USB/Storage/CPU tree (`sysfs`) with full `/lib/modules` `depmod` metadata (`lspci -nnk`/`modinfo`), 5-state PCI driver diagnostics, and hardware-adaptive kernel tuning profiles (`vm.max_map_count = 1048576` alignment & live drift check).

### Monitoring, Logs & Automation
- **Resource Monitor:** Real-time CPU, RAM, swap, network, split `Read IOPS` / `Write IOPS` per disk and volume, NFS server RPC/throughput telemetry (`/proc/net/rpc/nfsd`), GPU utilization/VRAM/temperature, and active process manager.
- **Log Center:** Incremental tail-cached service, kernel (`dmesg`), audit, and container logs with `.gz` archive search, Docker noise controls, retention/rotation, `.tar.gz` export, and remote `Syslog` forwarding.
- **Notification Center, Task Scheduler & Unified `Task Monitor`:** Email (SMTP), Webhook, and in-app alerts, cron-like and Boot/Shutdown event-triggered tasks, unified Top-Taskbar `Task Monitor` (`820x540` across System, Files, Containers, and VMs), and system-wide `Temp & Garbage Cleanup` (`system_gc`).

---

## Architecture & Repository Layout

- `cmd/` — Isolated Go daemons (`puqnasd` supervisor, `puqnas-gateway`, `puqnas-system`, `puqnas-storage`, `puqnas-jobs`, `puqnas-monitor`, `puqnas-apps`, `puqnas-vm`, `puqnas-core`, `puqnas-installer`, `puqnas-usb`, `puqctl`)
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
6. Sign in to the Web Desktop using the default initial administrator credentials and set a new password when prompted:

> [!IMPORTANT]
> **Default First-Time Login Credentials**
> - **Username:** `admin`
> - **Password:** `puq-nas`
>
> On first sign-in, PUQ-NAS enforces a mandatory password change (minimum 8 characters; cannot remain `puq-nas`).

---

## Author, Support & Donations

If you find **PUQ-NAS** useful for your homelab, server, or infrastructure, consider supporting ongoing development:

[![Donate via PayPal](./assets/badges/donate-paypal-lg.svg)](https://www.paypal.com/donate/?hosted_button_id=2XZA9R384M7R6)

- **Developer:** **PUQ Software** ([puqsoftware.com](https://puqsoftware.com/)) — Ruslan Polovyi
- **Core OS Repository:** <https://github.com/puqcloud/puq-nas>
- **PUQ Apps & Developer SDK:** <https://github.com/puqcloud/puq-nas-apps>
- **Bug Reports & Feature Requests:** [GitHub Issues](https://github.com/puqcloud/puq-nas/issues)
- **Security Disclosures:** `security@puqsoftware.com` (see [SECURITY.md](./SECURITY.md))

## License

Licensed under the [GNU General Public License v3.0](./LICENSE).
