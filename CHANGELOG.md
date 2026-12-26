# Changelog

All notable changes to **PUQ-NAS** are documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [0.15.0] - 2026-12-26

### Added
- **KVM/QEMU Virtual Machine Manager (`puqnas-vm`):** Built-in single-node hypervisor supporting `Q35` and `i440fx` machine types, `OVMF` UEFI with branded `PUQ-NAS` boot splash and `swtpm` TPM 2.0, `SeaBIOS`, `UUID`-based portable VM configs, `noVNC` graphical and `xterm.js` serial consoles with pop-out mode, standalone draggable `VM Detail` windows, 4-tier binary RRD historical resource charts (`Hour`–`Year`), live QMP hotplug and disk/NIC bandwidth/IOPS throttling, unused/orphan disk management and cross-VM disk reassignment, live online `drive-mirror` disk and OVMF/TPM config storage relocation across `local_btrfs`, NAS `folder`, remote `NFS` (with export scanner and `NFSv4.2`/`4.1`/`4.0`/`3` protocol auto-negotiation), and on-demand backup repository datastores, full VM cloning, live RAM + Btrfs/reflink snapshots, pure-Go `.vma` / `.vma.zst` / `OVA` / disk import & backup with `.protected` locks and cron backup scheduler, pure-Go ISO9660+Joliet `Cloud-Init` generator, per-VM `nftables` bridge firewall, `Virtual Machines` category in `Log Center`, and `puqctl vm` CLI commands.
- **Hardware Sensors, IPMI/BMC Telemetry & Zone-Based Acoustic Fan Controller:** Added `lm-sensors`, `ipmitool`, CPU/RAPL, motherboard Super-I/O, memory, power-meter, GPU, and zero-wake `drivetemp` / `smartctl -n standby` drive thermal collector; `Thermal & Sensors` desktop widget; `Resource Monitor -> Sensors & Thermal` historical charts and configurable warning/critical/RPM alarm thresholds with hysteresis and cooldown; `Control Panel -> Hardware & Power` featuring an interactive SVG fan curve editor, 4-stage acoustic smoother, `hwmon-pwm` and IPMI (`Dell`, `Supermicro`, `ASRock`, plus read-only platform detection) backends, Dry-Run simulator, cooling presets, fan `Identify`, and automatic `Fail-Safe` hardware `AUTO` restoration on critical temperatures or host shutdown; `Wake on LAN`, RAID-resync-aware `HDD Hibernation`, `Chassis LEDs`, and `IPMI / BMC` SDR & System Event Log inspector.
- **Boot USB `0.3.0` & Enterprise SAS/RAID HBA Support:** Added enterprise SAS/RAID HBA drivers (`megaraid_sas`, `mpt3sas`, `smartpqi`, `hpsa`, `aacraid`) to Boot USB and OS `initrd.img`, embedded CA root bundle (`/etc/ssl/certs/ca-certificates.crt`) in Boot USB `initrd.img` for TLS verification of GitHub Release manifests, added 20-second complete-cohort `md0` settle wait for slow HBAs, and added HTTP clipboard fallback for copying the Master Recovery Key in the Network Installer.
- **`App Center` Configuration, Cancellations & Galleries:** Added post-install `config_schema` form & API (`PUT /api/v1/apps/{id}/config`), active operation cancellation (`POST /api/v1/apps/{id}/cancel`), package `screenshots` gallery and `Recommended Packages`, plus email and desktop update notification toggles.

### Changed
- **System Branding, Unified Design System & Staged Networking:** Integrated official `PUQ-NAS` visual branding (favicons, `PuqLogo`, animated `PuqLoader`, UEFI `efi_gop` GRUB splash, pure-Go `/dev/fb0` framebuffer PNG splash), unified Light/Dark `--puq-*` theme tokens (`PuqModal` with `WindowLoaderOverlay` + `:inert`, `PuqConfirmModal`, bottom-right `DesktopToastHost` notifications, instant list removal at `100%`), and staged `Network` configuration with automatic default-gateway bridge handover (`eth0 -> br0`), teleported confirmation countdown modal, and live preservation of running VM `tap` ports.
- **Deterministic Clean Host Shutdown & Resilient RAID Lifecycle:** Added `Flock`-serialized `ExecuteCleanHostShutdown` intercepting `/sbin/{reboot,poweroff,halt,shutdown}` (ordered teardown of VMs, Apps/Docker, File Services, Stage 2 daemons, Quota loop disks, Btrfs volumes, swap/`md1`, LUKS2, LVM, `mdadm --wait-clean`, `md0` read-only, and hardware `AUTO` fan restore), monotonic slice-weighted multi-layer RAID progress/ETA, online pool capacity expansion, and automatic pruning of resolved missing-disk records.

### Fixed
- Preserved backward and forward Ed25519 signature verification compatibility across `manifest.json` schema evolutions (`rawJSON` verification fallback and clean baseline `min_boot_version` omission).
- Fixed non-root SSH `AuthorizedKeysFile` permissions (`0755` parent directory, `0644 root:root` per-user key files, `0600` for `root`) for `sshd` `StrictModes yes`.
- Changed scheduled `Log Center Rotation & Prune` to return a clean `skipped` status when `@puq-logs` is not yet assigned to a volume, and switched default imported VM display adapter from `vmware` to `std` to prevent guest DRM boot hangs on Linux kernel 6.12+.

### Security
- Enforced gateway and service-level RBAC (`virtual_machine_manager`, `401`/`403`) across `Virtual Machine Manager` APIs and WebSockets, strict 802.1Q bridge port `PVID Egress Untagged` VLAN isolation for guest VM NICs, and full desktop session/SSE/toast/window state teardown on logout or session expiry.

## [0.14.0-beta] - 2026-12-24

### Added
- **Boot USB `0.2.0` Live Progress & Combined Online Updates:** Manifest-driven Boot USB lifecycle checks (`min_boot_version`, `up_to_date` / `update_available` / `update_required` / `no_boot_usb` / `read_only`), one-click combined online `Boot USB + OS` download and flash workflow, local `.img` / `.img.gz` in-place flashing (`--image` / `--boot-img`), and chunked live write progress (`written`, `total`, `%`, transfer speed, and ETA via SSE and `/api/v1/system/boot-usb/progress`).
- **`Container Manager` Project Import, Service Naming & Live Overview:** Multi-source Compose project import (`compose.yaml` + `.env` from uploaded files, `.tar`/`.tar.gz`/`.zip` archives, NAS shared folders, or pasted YAML with `/import/inspect` preview and path-traversal/symlink guards), canonical `<project>_<service>` service naming with automatic idempotent migration, unified Container Detail modal (live sparklines, healthchecks, ports, networks, mounts, environment, labels, processes), sortable live CPU/RAM/Network/Block I/O list metrics, 2-second cached live `Overview` dashboard, and context-menu log selection/copy preserved across live refreshes.
- **Stage 1/2 `tty1` Console Dashboard & Volumetric `PUQ-NAS` Emblem:** Auto-refreshing ANSI appliance banner on `tty1` displaying the 3D volumetric `PUQ-NAS` ASCII logo, OS/slot/Boot USB versions, DMI hardware summary, active NIC/IPv4 addresses, Web UI HTTPS URL, and Stage 1/2 vault status (diagnostic shell relocated to `tty2` and serial console).
- **NFS Server Telemetry & Split Read/Write IOPS:** Real-time `/proc/net/rpc/nfsd` telemetry in `Resource Monitor` (RPC/s, Read/Write throughput and IOPS, `nfsd` thread utilization, operation breakdown, active `/etc/exports`) plus split `Read IOPS` / `Write IOPS` metrics across Disk and Volume views.
- **Extended `/etc/os-release` & In-App Support Modal:** Standard OS identification fields in `/etc/os-release` and an offline-rendered PayPal QR donation modal (`Support PUQ-NAS`) in the `About` dialog.

### Changed
- **Always-On Resilient Storage Mounting & System RAID Auto-Heal:** Operable degraded or partially missing storage pools now assemble and mount automatically (`mdadm --assemble --force --run`, degraded/partial LVM activation, Btrfs RW mount fallbacks, and 10-second background self-healing), while degraded `md1` encrypted swap RAID 1 mirrors auto-heal onto initialized internal drives on Stage 2 unlock and via `Repair System RAID` (`warning` health status when only `md1` is degraded).
- **Timeout-Free Always-On Docker Engine Supervisor:** Removed artificial `dockerd` startup kill timeouts in favor of a continuous supervisor loop in `puqnas-apps`, `NOCOW` (`chattr +C`) on Docker BoltDB databases (`local-kv.db`, `meta.db`), `nfnetlink` and `nf_conntrack_netlink` kernel modules in SquashFS, 45-second graceful shutdown, queued Compose operations while `dockerd` starts, `--pull=missing` on `compose up` (no unnecessary image re-pulls on `start`/`restart`), and a theme-aware HTML status/auto-retry screen for starting `PUQ Apps` windows.
- **High-Performance Cached `StorageOverview` & `Log Center` Queries:** Background storage snapshot collector (`<= 1s` idle latency with graceful stale/degraded fallback during heavy LVM operations), asynchronous `Remove SSD Cache` / `Force Remove SSD Cache` background jobs, serialized LVM locking, incremental per-file `Log Center` tail caching with `.gz` archive search and Docker noise controls, and file-scoped `fsync`/`syncfs` on `md0` configuration writes.
- **Hardware-Adaptive `vm.max_map_count` Alignment:** Updated default `vm.max_map_count` target to `1048576` with live drift detection and one-click `Reapply`.

### Fixed
- Resolved Stage 2 unlock race condition when starting or reloading `sshd` and `snmpd` via serialized daemon management and port-conflict diagnostics.
- Guaranteed non-null JSON arrays (`[]`) across `Log Center` queries, GPU telemetry, and storage overview responses.
- Auto-cleared stale Compose `LastError` banners when stacks reach healthy running state, persisted dismissal of completed service-name migration banners, refined the icon-only `Main Menu` top-bar button, and standardized alert bottom spacing in `Update & Restore`.

### Security
- **Strict `App Center` & `Container Manager` RBAC:** Enforced live `app_center` and `container_manager` permission checks (`404` on unauthorized endpoints, administrator-only package installation/updates/removal, and filtered `/api/v1/apps` visibility for non-admin Desktop sessions).
- **RFC 6238 TOTP Replay Protection:** Added persistent per-user `lastUsedStep` tracking in `vault.luks` to block setup-code reuse and same-window TOTP replay attempts with audit logging and rate limiting.
- **Password-Change Session Rotation & Revocation:** Rotates the active session token while immediately revoking all other sessions, trusted-device cookies, and open WebSocket/SSE connections on password change or 2FA activation (requiring TOTP verification when 2FA is active).
- **Configuration Input Validation Hardening:** Added strict control-character, CRLF, port-range, RFC email, hostname/IP, SSRF, and `sshd -t` / `ssh -Q` cipher validation across `Terminal & SNMP`, `Notification`, and `Regional Options` APIs with field-level errors.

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
