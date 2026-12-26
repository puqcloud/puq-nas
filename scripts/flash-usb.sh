#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-or-later

# Build a bootable Read-Only PUQ-NAS Boot USB image with the .puqos OS bundle
# embedded on the PUQBOOT FAT32 partition (/images/*.puqos) and optionally flash
# it safely to a physical USB flash drive for bare-metal installation.

set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT_DIR"

VERSION="$(sed -nE 's/^VERSION \?= (.*)$/\1/p' "$ROOT_DIR/Makefile" | head -n1)"
VERSION="${VERSION:-dev}"
BOOT_VERSION="$(sed -nE 's/^BOOT_VERSION \?= (.*)$/\1/p' "$ROOT_DIR/Makefile" | head -n1)"
BOOT_VERSION="${BOOT_VERSION:-0.3.0}"
DEVICE=""
BUNDLE=""
OUTPUT=""
SKIP_BUILD=0
BUILD_ONLY=0
LIST_ONLY=0
ASSUME_YES=0
FORCE=0

usage() {
  cat <<'EOF'
PUQ-NAS Bare-Metal USB Flasher (Boot USB + Embedded .puqos OS Bundle)

Usage:
  scripts/flash-usb.sh --list
  scripts/flash-usb.sh --device /dev/sdX [options]
  scripts/flash-usb.sh --build-only [options]

Options:
  --device <dev>        Target whole USB block device (e.g. /dev/sdb)
  --version <ver>       OS bundle version (default: value from Makefile)
  --boot-version <ver>  Boot USB version (default: value from Makefile)
  --bundle <path>       Explicit .puqos bundle path (default: dist/puqnas-<version>-amd64.puqos)
  --output <path>       Combined Boot USB image output (default: dist/puq-nas-boot-usb-<boot-version>-os-<version>-amd64-full.img)
  --skip-build          Reuse existing .puqos bundle instead of running make build-dev-bundle
  --build-only          Build the combined Boot USB + .puqos image without flashing
  --list                List detected block/USB drives and exit
  --yes                 Skip interactive YES confirmation prompt
  --force               Allow flashing non-removable devices (still blocks root OS disk)
  -h, --help            Show this help message
EOF
}

list_drives() {
  echo "Detected whole block devices:"
  if command -v lsblk >/dev/null 2>&1; then
    lsblk -d -o NAME,PATH,SIZE,MODEL,TRAN,RM,TYPE | grep -E "NAME|disk" || true
  else
    echo "  (lsblk not installed)"
  fi
}

while [[ $# -gt 0 ]]; do
  case "$1" in
    --device)
      [[ $# -ge 2 ]] || { echo "Error: --device requires an argument" >&2; exit 1; }
      DEVICE="$2"
      shift 2
      ;;
    --version)
      [[ $# -ge 2 ]] || { echo "Error: --version requires an argument" >&2; exit 1; }
      VERSION="$2"
      shift 2
      ;;
    --boot-version)
      [[ $# -ge 2 ]] || { echo "Error: --boot-version requires an argument" >&2; exit 1; }
      BOOT_VERSION="$2"
      shift 2
      ;;
    --bundle)
      [[ $# -ge 2 ]] || { echo "Error: --bundle requires an argument" >&2; exit 1; }
      BUNDLE="$2"
      shift 2
      ;;
    --output)
      [[ $# -ge 2 ]] || { echo "Error: --output requires an argument" >&2; exit 1; }
      OUTPUT="$2"
      shift 2
      ;;
    --skip-build)
      SKIP_BUILD=1
      shift
      ;;
    --build-only)
      BUILD_ONLY=1
      shift
      ;;
    --list)
      LIST_ONLY=1
      shift
      ;;
    --yes)
      ASSUME_YES=1
      shift
      ;;
    --force)
      FORCE=1
      shift
      ;;
    -h|--help)
      usage
      exit 0
      ;;
    *)
      echo "Error: unknown option '$1'" >&2
      usage >&2
      exit 1
      ;;
  esac
done

if [[ "$LIST_ONLY" -eq 1 ]]; then
  list_drives
  exit 0
fi

if [[ -z "$DEVICE" && "$BUILD_ONLY" -eq 0 ]]; then
  usage
  echo ""
  list_drives
  exit 0
fi

if [[ -z "$BUNDLE" ]]; then
  BUNDLE="dist/puqnas-${VERSION}-amd64.puqos"
fi

if [[ -z "$OUTPUT" ]]; then
  OUTPUT="dist/puq-nas-boot-usb-${BOOT_VERSION}-os-${VERSION}-amd64-full.img"
fi

RUN_BUILD=()
if [[ "${EUID:-$(id -u)}" -eq 0 && -n "${SUDO_USER:-}" && "$SUDO_USER" != "root" ]]; then
  RUN_BUILD=(sudo -u "$SUDO_USER" -H env "PATH=$PATH")
fi

# 1. Build or reuse the .puqos OS bundle.
if [[ "$SKIP_BUILD" -eq 1 && -f "$BUNDLE" ]]; then
  echo "==> Reusing existing OS bundle: $BUNDLE"
else
  echo "==> Building PUQ-NAS OS bundle (VERSION=$VERSION BOOT_VERSION=$BOOT_VERSION)..."
  "${RUN_BUILD[@]}" make build-dev-bundle VERSION="$VERSION" BOOT_VERSION="$BOOT_VERSION"
fi

if [[ ! -f "$BUNDLE" ]]; then
  echo "Error: OS bundle not found at '$BUNDLE'" >&2
  exit 1
fi

# 2. Build the combined Boot USB image with the .puqos bundle inside PUQBOOT (/images/).
"${RUN_BUILD[@]}" mkdir -p "$(dirname "$OUTPUT")"
echo "==> Building combined Boot USB image: $OUTPUT (embedding $(basename "$BUNDLE"))..."
"${RUN_BUILD[@]}" python3 ./build/boot-usb/build-boot-usb.py \
  --output "$OUTPUT" \
  --version "$VERSION" \
  --boot-version "$BOOT_VERSION" \
  --os-bundle "$BUNDLE"
"${RUN_BUILD[@]}" ln -sf "$(basename "$OUTPUT")" "$(dirname "$OUTPUT")/boot-usb-full.img"

# 3. Verify the generated GPT layout, PUQBOOT label, and /images/*.puqos payload.
if [[ -x "bin/puqnas-usb" ]]; then
  bin/puqnas-usb verify --image "$OUTPUT"
fi

if command -v mdir >/dev/null 2>&1; then
  # Partition 2 (PUQBOOT) starts at sector 4096 (4096 * 512 = 2097152 bytes).
  echo "==> Embedded /images content inside PUQBOOT:"
  mdir -i "${OUTPUT}@@2097152" ::/images
fi

IMG_SIZE_MIB=$(( $(stat -c%s "$OUTPUT") / 1024 / 1024 ))
if [[ "$BUILD_ONLY" -eq 1 ]]; then
  echo "==> Build complete (--build-only): $OUTPUT (${IMG_SIZE_MIB} MiB)"
  exit 0
fi

# 4. Validate target block device before any destructive write.
if [[ ! -b "$DEVICE" ]]; then
  echo "Error: target '$DEVICE' is not a block device" >&2
  list_drives >&2
  exit 1
fi

DEV_REAL="$(readlink -f "$DEVICE")"
DEV_TYPE="$(lsblk -no TYPE "$DEV_REAL" 2>/dev/null | head -n 1 || true)"
if [[ "$DEV_TYPE" != "disk" ]]; then
  echo "Error: target '$DEV_REAL' has type '$DEV_TYPE' (expected whole 'disk', not a partition)" >&2
  exit 1
fi

ROOT_SRC="$(findmnt -no SOURCE / 2>/dev/null || true)"
if [[ -n "$ROOT_SRC" ]]; then
  ROOT_REAL="$(readlink -f "$ROOT_SRC" 2>/dev/null || echo "$ROOT_SRC")"
  ROOT_DISK="$(lsblk -no PKNAME "$ROOT_REAL" 2>/dev/null | head -n 1 || true)"
  if [[ -n "$ROOT_DISK" && "/dev/${ROOT_DISK}" == "$DEV_REAL" ]] || [[ "$ROOT_REAL" == "$DEV_REAL" ]]; then
    echo "Error: refusing to overwrite active host root OS disk ($DEV_REAL)" >&2
    exit 1
  fi
fi

DEV_TRAN="$(lsblk -no TRAN "$DEV_REAL" 2>/dev/null | head -n 1 || true)"
DEV_RM="$(lsblk -no RM "$DEV_REAL" 2>/dev/null | head -n 1 || true)"
if [[ "$FORCE" -ne 1 && "$DEV_TRAN" != "usb" && "$DEV_RM" != "1" ]]; then
  echo "Error: '$DEV_REAL' does not look removable (TRAN='$DEV_TRAN', RM='$DEV_RM'). Pass --force to override." >&2
  list_drives >&2
  exit 1
fi

echo ""
echo "========================================================================"
echo "  TARGET USB DRIVE SUMMARY (ALL DATA WILL BE ERASED)"
echo "========================================================================"
lsblk -o NAME,PATH,SIZE,MODEL,TRAN,RM,TYPE,MOUNTPOINT "$DEV_REAL"
echo "------------------------------------------------------------------------"
echo "  Image  : $OUTPUT (${IMG_SIZE_MIB} MiB)"
echo "  Bundle : $(basename "$BUNDLE") -> /images/$(basename "$BUNDLE")"
echo "========================================================================"

if [[ "$ASSUME_YES" -ne 1 ]]; then
  read -r -p "Type YES to wipe and flash $DEV_REAL: " CONFIRM
  if [[ "$CONFIRM" != "YES" ]]; then
    echo "Aborted."
    exit 1
  fi
fi

RUN_PRIV=()
if [[ "${EUID:-$(id -u)}" -ne 0 ]]; then
  RUN_PRIV=(sudo)
fi

# 5. Unmount all mounted partitions on target device cleanly.
while IFS= read -r mpart; do
  [[ -n "$mpart" ]] || continue
  "${RUN_PRIV[@]}" umount "$mpart"
done < <(lsblk -nrpo NAME,MOUNTPOINT "$DEV_REAL" | awk '$2 != "" {print $1}' | tac)

echo "==> Flashing $OUTPUT to $DEV_REAL..."
"${RUN_PRIV[@]}" dd if="$OUTPUT" of="$DEV_REAL" bs=4M status=progress conv=fsync
sync

# Relocate GPT backup header to the physical end of the USB stick (required by strict UEFI firmware).
if command -v sgdisk >/dev/null 2>&1; then
  "${RUN_PRIV[@]}" sgdisk -e "$DEV_REAL" >/dev/null 2>&1 || true
fi

if command -v partprobe >/dev/null 2>&1; then
  "${RUN_PRIV[@]}" partprobe "$DEV_REAL" >/dev/null 2>&1 || true
elif command -v blockdev >/dev/null 2>&1; then
  "${RUN_PRIV[@]}" blockdev --rereadpt "$DEV_REAL" >/dev/null 2>&1 || true
fi

if [[ -x "bin/puqnas-usb" ]]; then
  "${RUN_PRIV[@]}" bin/puqnas-usb verify --image "$DEV_REAL"
fi

echo "==> Flash complete! Disable Secure Boot in BIOS/UEFI (or use Legacy BIOS/CSM), boot from $DEV_REAL, and open https://<NAS-IP>:3035."
