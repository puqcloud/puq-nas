# Changelog

All notable changes to **PUQ-NAS** are documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [0.13.0-beta] - 2026-12-23

### Added
- **Compose-First `Container Manager`:** Full Docker Compose stack management (`compose.yaml` + Visual Compose Editor, Quick Host Mounts for Host Timezone, Docker Socket, and Host CA Certificates, graphical Docker Network attachment, custom registries, interactive `xterm.js` container terminal, live container metrics, and project/container log filtering).
- **NOCOW `Quota Volumes` Lifecycle:** Quota-enforced virtual block disks (`df -h` inside containers matches exact quota) with custom save folder browser, sparse background move with automatic rollback, online resize, manual `Mount` / `Unmount`, automatic pre-`dockerd` mounting and background reconciliation, external `.img` missing/orphan detection with `Locate .img` relink, `Inspect` & `Import Existing Disk` from another NAS, manual `TRIM` / `TRIM All`, and scheduled cron `fstrim` (`Task Scheduler` integration).
- **Unified `Container Task Monitor`:** Windowed background operation manager with per-layer image pull progress, transfer speed, ETA, cancel/remove/clear controls, top-bar & taskbar indicators, and real-time SSE updates.
- **Interactive `NAS Web Shell` & `puqctl` CLI/TUI:** Browser-based `xterm.js` host terminal over `:3035` running as the authenticated Linux user (`SSH & Web Shell` RBAC + passwordless `sudo` for `administrators`), plus local `/usr/local/bin/puqctl` CLI & interactive TUI over `/run/puqnas/puqctl.sock` with kernel `SO_PEERCRED` authentication, RBAC enforcement, `AUDIT` logging, SSE `--watch`, and Bash completion.
- **`App Center` Remote Catalogs, Updates, EULA Ledger & Tray API:** Built-in `PUQ Software Official` and `Developer` remote `index.json` repositories, custom `Package Sources`, one-click `Update` / `Update All`, scheduled `sys-app-auto-update`, unified `EULA` / `Licenses` acceptance store in `vault.luks`, and Per-User Taskbar Tray API (`/api/v1/desktop/tray`).
- **Pending A/B Update Management:** Inspection and one-click cancellation (`Clear Pending`) of staged A/B OS updates prior to reboot, plus live online download speed and ETA telemetry.

### Changed
- **9-Service Supervised Architecture & Priority Isolation:** Split the storage subsystem under `puqnasd` into dedicated `puqnas-storage` (core), `puqnas-storage-maint` (scrub, deduplication, and drive wipe child workers), `puqnas-files` (SMB, NFS, FTP/FTPS, SFTP, rsync, and Web File Manager), and `puqnas-logs` (`Log Center` and remote `Syslog`) daemons with startup ordering, CPU `nice`, Disk `ionice`, `oom_score_adj`, and `GOMEMLIMIT`.
- **Unified Web Desktop UX & Theme Consistency:** Standardized Light/Dark theme CSS tokens (`--puq-*`), draggable modal headers, inline error alerts, confirmation modals, and animated busy spinners across all `Container Manager` actions and sub-modals.

### Fixed
- Normalized dotted Docker Compose project names (e.g. `app.example.com`) for Docker Compose v2 CLI compatibility while preserving original display and folder names.
- Fixed A/B update staging vs. reboot countdown timer overlap (`MM:SS` formatting), 1-second live uptime/session ticks, and reliable task-monitor window focus/un-minimize restoration.
- Added `tzdata` and `/etc/localtime` symlink management in the read-only SquashFS rootfs for container timezone bind mounts.

### Security
- **Real-Time WebSocket & SSE Session Revocation:** Added a server-side session watchdog (`Origin` CSWSH validation + immediate socket closure, PTY process-group `SIGKILL`, and Desktop window unmounting on logout, token expiry, or RBAC permission revocation).
- **Container USB Passthrough Guard:** Filtered USB hubs, USB mass-storage devices, and host block-backing USB drives (including the Read-Only `PUQBOOT` USB drive) out of container hardware passthrough discovery.

## [0.12.0-beta] - 2026-12-21

Initial public starting release of **PUQ-NAS** (`puqcloud/puq-nas`) by **PUQ Software** ([puqsoftware.com](https://puqsoftware.com/)). This baseline entry summarizes the capabilities already present in the starting release; subsequent releases record incremental additions, changes, fixes, removals, and security updates.

### Included in Initial Release
- **Mandatory Full Encryption (`LUKS2`):** Stage 1 vault unlock (`vault.luks` + 256-bit Master Recovery Key), encrypted `mdadm -> LVM -> LUKS2 -> Btrfs` data pools, and ephemeral encrypted swap (`md1`).
- **Read-Only OS & Manual-Only Signed Updates:** `zstd` SquashFS root with `OverlayFS`, atomic `slot-a` / `slot-b` A/B updates with rollback counter, `kexec` Read-Only Boot USB (`img.gz`), Ed25519-signed `manifest.json` + `SHA-256` verification, resumable `HTTP Range` downloads, 3x/day staggered checks, and online GitHub installation in the Network Installer.
- **Storage & Hybrid RAID:** `PUQ-HR1`, `PUQ-HR2`, `RAID 0/1/5/6/10`, `Basic`, `JBOD`, Btrfs subvolumes & `qgroup` quotas, SSD Read/Write Cache, 7–30 day `SSD Cache Advisor`, Hot Spare auto-replace, Volume Benchmarks, Secure Drive Wipe (Zero / One / Random / DoD 5220.22-M), Write Cache control, and External USB storage.
- **File Sharing & Web File Manager:** `SMB` (`WS-Discovery`, `mDNS`), `NFS` (5 squash modes), `FTP`/`Explicit FTPS`, `SFTP`, `rsync`, Shared Folders with POSIX ACLs and `#recycle` retention, User Home, and drag-and-drop Web File Manager.
- **Apps, Drivers & Monitoring:** Docker-isolated `PUQ Apps` & App Center, Multi-GPU `Driver Manager` (NVIDIA/Intel/AMD/VirtIO + Docker CDI), `Device Manager`, Hardware-Adaptive Kernel Tuning, `Resource Monitor`, centralized `Log Center` (`Syslog` + rotation), `Notification Center` (Email/Webhook), and `Task Scheduler`.
- **Security Hardening:** RFC 6238 `TOTP` 2FA, fine-grained per-app/endpoint RBAC, `nftables` Firewall, `Auto-Block`, `DoS Protection`, session revocation on password reset, and SSH key management.
