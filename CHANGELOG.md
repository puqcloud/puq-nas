# Changelog

All notable changes to **PUQ-NAS** are documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [0.12.0-beta] - 2026-12-21

First public beta release of **PUQ-NAS** (`puqcloud/puq-nas`) by **PUQ Software** ([puqsoftware.com](https://puqsoftware.com/)).

### Added
- **Mandatory Full Encryption (`LUKS2`):** Stage 1 vault unlock (`vault.luks` + 256-bit Master Recovery Key), encrypted `mdadm -> LVM -> LUKS2 -> Btrfs` data pools, and ephemeral encrypted swap (`md1`).
- **Read-Only OS & Manual-Only Signed Updates:** `zstd` SquashFS root with `OverlayFS`, atomic `slot-a` / `slot-b` A/B updates with rollback counter, `kexec` Read-Only Boot USB (`img.gz`), Ed25519-signed `manifest.json` + `SHA-256` verification, resumable `HTTP Range` downloads, 3x/day staggered checks, and online GitHub installation in the Network Installer.
- **Storage & Hybrid RAID:** `PUQ-HR1`, `PUQ-HR2`, `RAID 0/1/5/6/10`, `Basic`, `JBOD`, Btrfs subvolumes & `qgroup` quotas, SSD Read/Write Cache, 7–30 day `SSD Cache Advisor`, Hot Spare auto-replace, Volume Benchmarks, Secure Drive Wipe (Zero / One / Random / DoD 5220.22-M), Write Cache control, and External USB storage.
- **File Sharing & Web File Manager:** `SMB` (`WS-Discovery`, `mDNS`), `NFS` (5 squash modes), `FTP`/`Explicit FTPS`, `SFTP`, `rsync`, Shared Folders with POSIX ACLs and `#recycle` retention, User Home, and drag-and-drop Web File Manager.
- **Apps, Drivers & Monitoring:** Docker-isolated `PUQ Apps` & App Center, Multi-GPU `Driver Manager` (NVIDIA/Intel/AMD/VirtIO + Docker CDI), `Device Manager`, Hardware-Adaptive Kernel Tuning, `Resource Monitor`, centralized `Log Center` (`Syslog` + rotation), `Notification Center` (Email/Webhook), and `Task Scheduler`.
- **Security Hardening:** RFC 6238 `TOTP` 2FA, fine-grained per-app/endpoint RBAC, `nftables` Firewall, `Auto-Block`, `DoS Protection`, session revocation on password reset, and SSH key management.
