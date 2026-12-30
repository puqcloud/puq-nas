#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-or-later

set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
OUT_DIR="${OUT_DIR:-$ROOT_DIR/dist/rootfs}"
WORK_DIR="${WORK_DIR:-$ROOT_DIR/build/.cache/rootfs-work}"
OS_VERSION="${VERSION:-0.1.0-dev}"
MIN_BOOT_VERSION="${MIN_BOOT_VERSION:-0.1.0-dev}"
DEBIAN_SUITE="${DEBIAN_SUITE:-trixie}"
DEBIAN_MIRROR="${DEBIAN_MIRROR:-https://deb.debian.org/debian}"

if [[ "${EUID}" -ne 0 ]]; then
  echo "ERROR: build-rootfs.sh must run as root (debootstrap chroot requirement)." >&2
  exit 1
fi

for cmd in debootstrap mksquashfs dpkg-query python3 sha256sum; do
  if ! command -v "$cmd" >/dev/null 2>&1; then
    echo "ERROR: missing required tool: $cmd" >&2
    exit 1
  fi
done

echo "[1/6] Preparing clean Debian main rootfs workdir..."
rm -rf "$WORK_DIR"
mkdir -p "$WORK_DIR" "$OUT_DIR"

PACKAGES=(
  linux-image-amd64
  systemd
  systemd-sysv
  udev
  kmod
  kexec-tools
  mdadm
  lvm2
  btrfs-progs
  cryptsetup
  fuse3
  libfuse3-4
  smartmontools
  hdparm
  nvme-cli
  ledmon
  gdisk
  parted
  nfs-kernel-server
  rpcbind
  samba
  wsdd
  vsftpd
  openssh-server
  rsync
  docker.io
  containerd
  iproute2
  ethtool
  nftables
  vlan
  ifenslave
  chrony
  avahi-daemon
  nut
  ca-certificates
  bash
  sudo
  nano
  procps
  curl
  jq
  less
  iputils-ping
)

INCLUDE_CSV="$(IFS=,; echo "${PACKAGES[*]}")"

echo "[2/6] Running debootstrap (suite=${DEBIAN_SUITE}, components=main)..."
debootstrap \
  --arch=amd64 \
  --variant=minbase \
  --components=main \
  --include="$INCLUDE_CSV" \
  "$DEBIAN_SUITE" \
  "$WORK_DIR" \
  "$DEBIAN_MIRROR"

echo "[3/6] Generating SPDX SBOM and THIRD_PARTY_LICENSES..."
mkdir -p "$WORK_DIR/usr/share/puqnas"
dpkg-query --admindir="$WORK_DIR/var/lib/dpkg" -W -f='${Package}\t${Version}\t${Architecture}\t${Source}\n' \
  | python3 - "$OUT_DIR/sbom.spdx.json" "$OS_VERSION" <<'PYEOF'
import json
import sys
from datetime import datetime, timezone

out_path, os_version = sys.argv[1], sys.argv[2]
packages = []
for idx, line in enumerate(sys.stdin, start=1):
    parts = line.rstrip("\n").split("\t")
    if len(parts) < 3:
        continue
    pkg, ver, arch = parts[0], parts[1], parts[2]
    src = parts[3] if len(parts) > 3 and parts[3] else pkg
    packages.append({
        "SPDXID": f"SPDXRef-Package-{idx}",
        "name": pkg,
        "versionInfo": ver,
        "supplier": "Organization: Debian Project (main)",
        "downloadLocation": f"https://deb.debian.org/debian/pool/main/",
        "sourceInfo": f"Debian source package: {src} ({arch})",
        "licenseConcluded": "NOASSERTION",
        "licenseDeclared": "NOASSERTION",
    })

doc = {
    "spdxVersion": "SPDX-2.3",
    "dataLicense": "CC0-1.0",
    "SPDXID": "SPDXRef-DOCUMENT",
    "name": f"PUQ-NAS-{os_version}",
    "documentNamespace": f"https://puqsoftware.com/spdx/puq-nas/{os_version}",
    "creationInfo": {
        "created": datetime.now(timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ"),
        "creators": ["Tool: puqnas-build-rootfs"],
    },
    "packages": packages,
}

with open(out_path, "w", encoding="utf-8") as f:
    json.dump(doc, f, indent=2)
PYEOF

{
  echo "PUQ-NAS Third-Party Debian Main Packages (${OS_VERSION})"
  echo "Corresponding Debian source packages are available from: ${DEBIAN_MIRROR}"
  echo ""
  dpkg-query --admindir="$WORK_DIR/var/lib/dpkg" -W -f='${Package} ${Version} (${Architecture})\n'
} > "$OUT_DIR/THIRD_PARTY_LICENSES"

echo "[4/6] Disabling idle file/container services and stripping runtime apt..."
CHROOT_SERVICES=(
  smbd nmbd winbind wsdd nfs-server rpcbind vsftpd rsync docker containerd nut-server nut-monitor avahi-daemon
)
for svc in "${CHROOT_SERVICES[@]}"; do
  chroot "$WORK_DIR" systemctl disable "$svc" >/dev/null 2>&1 || true
done

# Enforce immutable runtime policy: remove apt tools and caches from runtime SquashFS.
rm -rf "$WORK_DIR/var/cache/apt"/* "$WORK_DIR/var/lib/apt/lists"/* "$WORK_DIR/usr/share/doc"/* "$WORK_DIR/usr/share/man"/*
rm -f "$WORK_DIR/usr/bin/apt" "$WORK_DIR/usr/bin/apt-get" "$WORK_DIR/usr/bin/apt-cache"

echo "[5/6] Copying PUQ-NAS Go binaries, systemd unit, and extracting kernel + initrd..."
if [[ -f "$ROOT_DIR/bin/puqnasd" ]]; then
  install -m 0755 "$ROOT_DIR/bin/puqnasd" "$WORK_DIR/usr/local/bin/puqnasd"
fi
mkdir -p "$WORK_DIR/usr/libexec/puqnas" "$WORK_DIR/etc/puqnas/services.d" "$WORK_DIR/var/log/puqnas" "$WORK_DIR/run/puqnas/sockets"
if [[ -f "$ROOT_DIR/bin/puqnas-system" ]]; then
  install -m 0755 "$ROOT_DIR/bin/puqnas-system" "$WORK_DIR/usr/libexec/puqnas/puqnas-system"
  cat <<'EOF' > "$WORK_DIR/etc/puqnas/services.d/01-system.json"
{
  "id": "system",
  "name": "System & Vault Service",
  "description": "Stage 1/2 LUKS2 vault unlock, auth sessions, A/B updates, and host power",
  "binary": "/usr/libexec/puqnas/puqnas-system",
  "stage": 1,
  "startup_priority": 10,
  "critical": true,
  "depends_on": [],
  "socket_path": "/run/puqnas/sockets/system.sock",
  "health_url": "http://unix/healthz",
  "restart_policy": "always",
  "enabled": true,
  "nice": -5,
  "io_class": "best-effort",
  "io_priority": 1,
  "oom_score_adj": -700
}
EOF
fi
if [[ -f "$ROOT_DIR/bin/puqnas-gateway" ]]; then
  install -m 0755 "$ROOT_DIR/bin/puqnas-gateway" "$WORK_DIR/usr/libexec/puqnas/puqnas-gateway"
  cat <<'EOF' > "$WORK_DIR/etc/puqnas/services.d/02-gateway.json"
{
  "id": "gateway",
  "name": "Web Gateway & Event Hub",
  "description": "Public HTTPS ingress, Vue SPA assets, service control API, and SSE event hub",
  "binary": "/usr/libexec/puqnas/puqnas-gateway",
  "stage": 1,
  "startup_priority": 20,
  "critical": true,
  "depends_on": ["system"],
  "socket_path": "/run/puqnas/sockets/gateway.sock",
  "health_url": "http://unix/healthz",
  "restart_policy": "always",
  "enabled": true,
  "nice": -2,
  "io_class": "best-effort",
  "io_priority": 2,
  "oom_score_adj": -500
}
EOF
fi
if [[ -f "$ROOT_DIR/bin/puqnas-storage" ]]; then
  install -m 0755 "$ROOT_DIR/bin/puqnas-storage" "$WORK_DIR/usr/libexec/puqnas/puqnas-storage"
  ln -sf puqnas-storage "$WORK_DIR/usr/libexec/puqnas/puqnas-storage-maint"
  ln -sf puqnas-storage "$WORK_DIR/usr/libexec/puqnas/puqnas-files"
  ln -sf puqnas-storage "$WORK_DIR/usr/libexec/puqnas/puqnas-logs"
  cat <<'EOF' > "$WORK_DIR/etc/puqnas/services.d/03-storage.json"
{
  "id": "storage",
  "name": "Storage Core",
  "description": "Stage 2 disk, RAID, LVM/LUKS2/Btrfs pools, SSD cache, hot spares, shared folders, and SMB/NFS/SFTP",
  "binary": "/usr/libexec/puqnas/puqnas-storage",
  "args": ["-role", "core"],
  "stage": 2,
  "startup_priority": 10,
  "critical": true,
  "depends_on": ["system", "gateway"],
  "socket_path": "/run/puqnas/sockets/storage.sock",
  "health_url": "http://unix/healthz",
  "restart_policy": "always",
  "enabled": true,
  "nice": -5,
  "io_class": "best-effort",
  "io_priority": 0,
  "oom_score_adj": -500
}
EOF
  cat <<'EOF' > "$WORK_DIR/etc/puqnas/services.d/09-logs.json"
{
  "id": "logs",
  "name": "Log Center",
  "description": "Autonomous OS, file services, applications, and Docker log ingestion and rotation",
  "binary": "/usr/libexec/puqnas/puqnas-logs",
  "args": ["-role", "logs"],
  "stage": 2,
  "startup_priority": 20,
  "critical": false,
  "depends_on": ["system", "gateway", "storage"],
  "socket_path": "/run/puqnas/sockets/logs.sock",
  "health_url": "http://unix/healthz",
  "restart_policy": "always",
  "enabled": true,
  "nice": 0,
  "io_class": "best-effort",
  "io_priority": 4,
  "oom_score_adj": -200
}
EOF
  cat <<'EOF' > "$WORK_DIR/etc/puqnas/services.d/08-files.json"
{
  "id": "files",
  "name": "Files & Discovery",
  "description": "File Manager, embedded FTP/FTPS server, mDNS, WS-Discovery, and external USB drives",
  "binary": "/usr/libexec/puqnas/puqnas-files",
  "args": ["-role", "files"],
  "stage": 2,
  "startup_priority": 40,
  "critical": false,
  "depends_on": ["system", "gateway", "storage"],
  "socket_path": "/run/puqnas/sockets/files.sock",
  "health_url": "http://unix/healthz",
  "restart_policy": "always",
  "enabled": true,
  "nice": 5,
  "io_class": "best-effort",
  "io_priority": 5,
  "oom_score_adj": 100
}
EOF
  cat <<'EOF' > "$WORK_DIR/etc/puqnas/services.d/07-storage-maint.json"
{
  "id": "storage-maint",
  "name": "Storage Maintenance",
  "description": "Low-priority scrub, defrag, balance, dedup/wipe child workers, benchmarks, and storage locations",
  "binary": "/usr/libexec/puqnas/puqnas-storage-maint",
  "args": ["-role", "maint"],
  "stage": 2,
  "startup_priority": 90,
  "critical": false,
  "depends_on": ["system", "gateway", "storage"],
  "socket_path": "/run/puqnas/sockets/storage-maint.sock",
  "health_url": "http://unix/healthz",
  "restart_policy": "always",
  "enabled": true,
  "nice": 10,
  "io_class": "idle",
  "io_priority": 7,
  "oom_score_adj": 500
}
EOF
fi
if [[ -f "$ROOT_DIR/bin/puqnas-jobs" ]]; then
  install -m 0755 "$ROOT_DIR/bin/puqnas-jobs" "$WORK_DIR/usr/libexec/puqnas/puqnas-jobs"
  cat <<'EOF' > "$WORK_DIR/etc/puqnas/services.d/04-jobs.json"
{
  "id": "jobs",
  "name": "Job Queue Service",
  "description": "Prioritized background task queue, per-target locking, progress, and cancellation",
  "binary": "/usr/libexec/puqnas/puqnas-jobs",
  "stage": 2,
  "critical": false,
  "depends_on": ["system", "gateway", "storage"],
  "socket_path": "/run/puqnas/sockets/jobs.sock",
  "health_url": "http://unix/healthz",
  "restart_policy": "always",
  "enabled": true
}
EOF
fi
if [[ -f "$ROOT_DIR/bin/puqnas-monitor" ]]; then
  install -m 0755 "$ROOT_DIR/bin/puqnas-monitor" "$WORK_DIR/usr/libexec/puqnas/puqnas-monitor"
  cat <<'EOF' > "$WORK_DIR/etc/puqnas/services.d/05-monitor.json"
{
  "id": "monitor",
  "name": "Automation & Monitoring Service",
  "description": "Periodic storage reconciliation, health alerts, and debounced auto-replacement triggers",
  "binary": "/usr/libexec/puqnas/puqnas-monitor",
  "stage": 2,
  "critical": false,
  "depends_on": ["system", "gateway", "storage", "jobs"],
  "socket_path": "/run/puqnas/sockets/monitor.sock",
  "health_url": "http://unix/healthz",
  "restart_policy": "always",
  "enabled": true
}
EOF
fi
if [[ -f "$ROOT_DIR/bin/puqnas-usb" ]]; then
  install -m 0755 "$ROOT_DIR/bin/puqnas-usb" "$WORK_DIR/usr/local/bin/puqnas-usb"
fi
if [[ -f "$ROOT_DIR/bin/puqctl" ]]; then
  install -m 0755 "$ROOT_DIR/bin/puqctl" "$WORK_DIR/usr/local/bin/puqctl"
  mkdir -p "$WORK_DIR/etc/bash_completion.d"
  "$ROOT_DIR/bin/puqctl" completion bash > "$WORK_DIR/etc/bash_completion.d/puqctl"
fi

cat <<'EOF' > "$WORK_DIR/etc/systemd/system/puqnasd.service"
[Unit]
Description=PUQ-NAS Management Daemon
After=network.target

[Service]
Type=simple
ExecStart=/usr/local/bin/puqnasd -addr :3035 -md0 /mnt/md0
Restart=always
RestartSec=2

[Install]
WantedBy=multi-user.target
EOF
chroot "$WORK_DIR" systemctl enable puqnasd.service >/dev/null 2>&1 || true

VMLINUZ_PATH="$(ls -1 "$WORK_DIR"/boot/vmlinuz-* | sort | tail -n 1)"
INITRD_PATH="$(ls -1 "$WORK_DIR"/boot/initrd.img-* | sort | tail -n 1)"
cp "$VMLINUZ_PATH" "$OUT_DIR/vmlinuz"
cp "$INITRD_PATH" "$OUT_DIR/initrd.img"
rm -f "$WORK_DIR"/boot/vmlinuz-* "$WORK_DIR"/boot/initrd.img-*

echo "[6/6] Packing rootfs.squashfs (zstd) and writing manifest.json..."
mksquashfs "$WORK_DIR" "$OUT_DIR/rootfs.squashfs" -comp zstd -Xcompression-level 15 -noappend

python3 - "$OUT_DIR" "$OS_VERSION" "$MIN_BOOT_VERSION" <<'PYEOF'
import hashlib
import json
import os
import sys
from datetime import datetime, timezone

out_dir, os_ver, min_boot_ver = sys.argv[1], sys.argv[2], sys.argv[3]

def sha256_file(path):
    h = hashlib.sha256()
    with open(path, "rb") as f:
        while chunk := f.read(1024 * 1024):
            h.update(chunk)
    return h.hexdigest()

manifest = {
    "os_version": os_ver,
    "min_boot_version": min_boot_ver,
    "build_date": datetime.now(timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ"),
    "arch": "amd64",
    "sha256": {
        "rootfs.squashfs": sha256_file(os.path.join(out_dir, "rootfs.squashfs")),
        "vmlinuz": sha256_file(os.path.join(out_dir, "vmlinuz")),
        "initrd.img": sha256_file(os.path.join(out_dir, "initrd.img")),
    },
}

with open(os.path.join(out_dir, "manifest.json"), "w", encoding="utf-8") as f:
    json.dump(manifest, f, indent=2)
PYEOF

BUNDLE_PATH="$OUT_DIR/puqnas-${OS_VERSION}-amd64.puqos"
echo "[7/7] Packing OS bundle $BUNDLE_PATH..."
tar -C "$OUT_DIR" -cf "$BUNDLE_PATH" manifest.json rootfs.squashfs vmlinuz initrd.img

echo "Done! Artifacts written to $OUT_DIR"
ls -lh "$OUT_DIR"
