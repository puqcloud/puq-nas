#!/usr/bin/env python3
# SPDX-License-Identifier: GPL-3.0-or-later

"""Rootless builder for the PUQ-NAS Read-Only Boot USB image (x86_64 UEFI)."""

import argparse
import glob
import gzip
import hashlib
import io
import json
import lzma
import os
import re
import shutil
import stat
import struct
import subprocess
import sys
import tempfile
import time
import urllib.error
import urllib.request
from datetime import datetime, timezone

_REPO_ROOT_DIR = os.path.dirname(os.path.dirname(os.path.dirname(os.path.abspath(__file__))))
_ROOTFS_DIR = os.path.join(_REPO_ROOT_DIR, "build", "rootfs")
if _ROOTFS_DIR not in sys.path:
    sys.path.insert(0, _ROOTFS_DIR)
from puqnas_logo import (
    PUQNAS_COLOR_ASCII_LINES,
    PUQNAS_LOGO_LINES,
    PUQNAS_SUBTITLE,
    PUQNAS_VT_PALETTE_INIT,
)

DEBIAN_MIRROR = "https://deb.debian.org/debian"
DEBIAN_SUITE = "trixie"
ARCH = "amd64"

WANTED_MODULES = [
    "atkbd",
    "i8042",
    "virtio",
    "virtio_ring",
    "virtio_pci_modern_dev",
    "virtio_pci_legacy_dev",
    "virtio_pci",
    "scsi_common",
    "scsi_mod",
    "sd_mod",
    "virtio_scsi",
    "virtio_blk",
    "crc16",
    "crc32c_generic",
    "crc32c_intel",
    "libcrc32c",
    "dm_bufio",
    "dm_bio_prison",
    "dm_persistent_data",
    "dm_cache",
    "dm_cache_smq",
    "md_mod",
    "raid0",
    "raid1",
    "raid10",
    "raid6_pq",
    "async_tx",
    "async_memcpy",
    "async_xor",
    "async_pq",
    "async_raid6_recov",
    "raid456",
    "dm_raid",
    "libahci",
    "ahci",
    "nvme_core",
    "nvme",
    "megaraid_sas",
    "mpt3sas",
    "smartpqi",
    "hpsa",
    "aacraid",
    "usb_common",
    "usbcore",
    "xhci_hcd",
    "xhci_pci",
    "ehci_hcd",
    "ehci_pci",
    "usb_storage",
    "uas",
    "hid",
    "hid_generic",
    "usbhid",
    "failover",
    "net_failover",
    "virtio_net",
    "e1000",
    "e1000e",
    "igb",
    "igc",
    "tg3",
    "ixgbe",
    "r8169",
    "r8152",
    "cdc_ether",
    "ax88179_178a",
    "af_packet",
    "8021q",
    "nls_cp437",
    "nls_iso8859_1",
    "nls_ascii",
    "nls_utf8",
    "fat",
    "vfat",
    "mbcache",
    "jbd2",
    "ext4",
    "linear",
    "dm_mod",
    "dm_crypt",
    "dm_mirror",
    "dm_snapshot",
    "loop",
    "crypto_simd",
    "cryptd",
    "aesni_intel",
    "sha256_ssse3",
    "sha512_generic",
    "sha512_ssse3",
    "ecb",
    "cbc",
    "xts",
    "af_alg",
    "algif_hash",
    "algif_skcipher",
    "algif_rng",
    "algif_aead",
    "essiv",
    "squashfs",
    "overlay",
    "btrfs",
    "ntfs3",
    "exfat",
    "xfs",
]


def run(cmd, **kwargs):
    print("+", " ".join(cmd), flush=True)
    subprocess.run(cmd, check=True, **kwargs)


def fetch_file(url, dest, expected_sha256=None):
    os.makedirs(os.path.dirname(dest), exist_ok=True)
    if os.path.exists(dest):
        if expected_sha256 is None or sha256_file(dest) == expected_sha256:
            return dest
        os.remove(dest)

    print(f"Downloading {url} -> {dest}", flush=True)
    tmp = dest + ".part"
    last_err = None
    for attempt in range(1, 7):
        offset = os.path.getsize(tmp) if os.path.exists(tmp) else 0
        req = urllib.request.Request(url)
        if offset > 0:
            req.add_header("Range", f"bytes={offset}-")
        try:
            with urllib.request.urlopen(req, timeout=60) as resp:
                code = getattr(resp, "status", 200)
                mode = "ab" if (offset > 0 and code == 206) else "wb"
                with open(tmp, mode) as out:
                    while True:
                        chunk = resp.read(256 * 1024)
                        if not chunk:
                            break
                        out.write(chunk)
            if expected_sha256:
                actual = sha256_file(tmp)
                if actual != expected_sha256:
                    os.remove(tmp)
                    raise RuntimeError(f"SHA-256 mismatch for {url}: expected {expected_sha256}, got {actual}")
            os.replace(tmp, dest)
            return dest
        except urllib.error.HTTPError as exc:
            last_err = exc
            if exc.code == 416 and os.path.exists(tmp):
                os.remove(tmp)
            elif 400 <= exc.code < 500 and exc.code not in (408, 429):
                raise
        except Exception as exc:
            last_err = exc
        if attempt < 6:
            wait_s = min(15, attempt * 2)
            print(f"  retrying download ({attempt}/6) in {wait_s}s after: {last_err}", flush=True)
            time.sleep(wait_s)
    raise RuntimeError(f"Failed to download {url} after 6 attempts: {last_err}")


def sha256_file(path):
    h = hashlib.sha256()
    with open(path, "rb") as f:
        while chunk := f.read(1024 * 1024):
            h.update(chunk)
    return h.hexdigest()


def parse_packages_index(packages_xz_path):
    print(f"Parsing Debian main index: {packages_xz_path}", flush=True)
    pkgs = {}
    with lzma.open(packages_xz_path, "rt", encoding="utf-8", errors="replace") as f:
        cur = {}
        for line in f:
            line = line.rstrip("\n")
            if not line:
                if "Package" in cur:
                    pkgs[cur["Package"]] = cur
                cur = {}
                continue
            if not line.startswith(" ") and ":" in line:
                k, v = line.split(":", 1)
                cur[k.strip()] = v.strip()
        if "Package" in cur:
            pkgs[cur["Package"]] = cur
    return pkgs


def resolve_kernel_pkg(pkgs):
    meta = pkgs["linux-image-amd64"]
    deps = meta.get("Depends", "")
    m = re.search(r"(linux-image-[0-9]+\.[0-9]+\.[0-9]+[^,\s]*-amd64)", deps)
    if not m:
        raise RuntimeError(f"Cannot find concrete kernel package in Depends: {deps}")
    return m.group(1)


def extract_deb(deb_path, dest_dir):
    os.makedirs(dest_dir, exist_ok=True)
    run(["dpkg-deb", "-x", deb_path, dest_dir])


def collect_modules_and_deps(kernel_extract_dir, target_dir, extra_modules=None):
    mods_root = os.path.join(kernel_extract_dir, "lib", "modules")
    if not os.path.isdir(mods_root):
        mods_root = os.path.join(kernel_extract_dir, "usr", "lib", "modules")
    kvers = os.listdir(mods_root)
    if not kvers:
        raise RuntimeError("No kernel modules directory found in kernel package")
    kver = kvers[0]
    kdir = os.path.join(mods_root, kver)

    dep_file = os.path.join(kdir, "modules.dep")
    if not os.path.exists(dep_file):
        depmod_base = kernel_extract_dir
        if mods_root.startswith(os.path.join(kernel_extract_dir, "usr")):
            depmod_base = os.path.join(kernel_extract_dir, "usr")
        run(["/sbin/depmod", "-b", depmod_base, kver])
    dep_map = {}
    base_to_rel = {}
    with open(dep_file, "r", encoding="utf-8") as f:
        for line in f:
            line = line.strip()
            if not line or ":" not in line:
                continue
            mod_rel, deps_str = line.split(":", 1)
            mod_rel = mod_rel.strip()
            deps = [d.strip() for d in deps_str.split() if d.strip()]
            dep_map[mod_rel] = deps
            base = os.path.basename(mod_rel).split(".")[0].replace("-", "_")
            base_to_rel[base] = mod_rel

    ordered = []
    seen = set()

    def visit(rel_path):
        if rel_path in seen:
            return
        seen.add(rel_path)
        for dep in dep_map.get(rel_path, []):
            visit(dep)
        ordered.append(rel_path)

    missing = []
    wanted = list(WANTED_MODULES)
    if extra_modules:
        wanted.extend(extra_modules)
    for mod in wanted:
        norm = mod.replace("-", "_")
        if norm not in base_to_rel:
            missing.append(mod)
            continue
        visit(base_to_rel[norm])

    if missing:
        print(f"Note: skipped built-in or absent modules: {missing}", flush=True)

    out_mods = os.path.join(target_dir, "lib", "modules")
    os.makedirs(out_mods, exist_ok=True)
    loaded_names = []
    for rel_path in ordered:
        src = os.path.join(kdir, rel_path)
        if not os.path.exists(src):
            continue
        base_ko = os.path.basename(rel_path)
        if base_ko.endswith(".xz"):
            out_name = base_ko[:-3]
            with open(src, "rb") as f_in, open(os.path.join(out_mods, out_name), "wb") as f_out:
                f_out.write(lzma.decompress(f_in.read()))
        elif base_ko.endswith(".zst"):
            out_name = base_ko[:-4]
            with open(os.path.join(out_mods, out_name), "wb") as f_out:
                subprocess.run(["zstd", "-dc", src], stdout=f_out, check=True)
        else:
            out_name = base_ko
            shutil.copy2(src, os.path.join(out_mods, out_name))
        loaded_names.append(out_name)

    return kver, loaded_names


def find_needed_libs(elf_path):
    res = subprocess.run(["objdump", "-p", elf_path], capture_output=True, text=True, check=True)
    libs = []
    for line in res.stdout.splitlines():
        line = line.strip()
        if line.startswith("NEEDED "):
            libs.append(line.split()[1])
    return libs


def build_cpio_newc(root_dir):
    buf = io.BytesIO()
    ino = 1

    def write_entry(name, mode, nlink, filesize, devmajor=0, devminor=0, rdevmajor=0, rdevminor=0, data=b""):
        nonlocal ino
        name_bytes = name.encode("utf-8") + b"\x00"
        header = (
            f"070701"
            f"{ino:08x}"
            f"{mode:08x}"
            f"{0:08x}"
            f"{0:08x}"
            f"{nlink:08x}"
            f"{0:08x}"
            f"{filesize:08x}"
            f"{devmajor:08x}"
            f"{devminor:08x}"
            f"{rdevmajor:08x}"
            f"{rdevminor:08x}"
            f"{len(name_bytes):08x}"
            f"{0:08x}"
        ).encode("ascii")
        ino += 1
        buf.write(header)
        buf.write(name_bytes)
        pad = (4 - (len(header) + len(name_bytes)) % 4) % 4
        buf.write(b"\x00" * pad)
        if filesize > 0:
            buf.write(data)
            dpad = (4 - filesize % 4) % 4
            buf.write(b"\x00" * dpad)

    # Device nodes required before devtmpfs mounts.
    write_entry("dev", stat.S_IFDIR | 0o755, 2, 0)
    write_entry("dev/console", stat.S_IFCHR | 0o600, 1, 0, rdevmajor=5, rdevminor=1)
    write_entry("dev/null", stat.S_IFCHR | 0o666, 1, 0, rdevmajor=1, rdevminor=3)

    for dirpath, dirnames, filenames in os.walk(root_dir):
        dirnames.sort()
        filenames.sort()
        rel_dir = os.path.relpath(dirpath, root_dir)
        if rel_dir != ".":
            if rel_dir == "dev":
                continue
            st = os.lstat(dirpath)
            write_entry(rel_dir, stat.S_IFDIR | (st.st_mode & 0o777), 2, 0)

        for name in filenames:
            full = os.path.join(dirpath, name)
            rel = name if rel_dir == "." else os.path.join(rel_dir, name)
            if rel in {"dev/console", "dev/null"}:
                continue
            st = os.lstat(full)
            if stat.S_ISLNK(st.st_mode):
                target = os.readlink(full).encode("utf-8")
                write_entry(rel, stat.S_IFLNK | 0o777, 1, len(target), data=target)
            else:
                with open(full, "rb") as f:
                    data = f.read()
                write_entry(rel, stat.S_IFREG | (st.st_mode & 0o777), 1, len(data), data=data)

    write_entry("TRAILER!!!", 0, 1, 0)
    return buf.getvalue()


def resolve_lib_packages(pkgs, roots):
    result = []
    seen = set()

    def visit(pkg_name):
        if pkg_name in seen or pkg_name not in pkgs:
            return
        seen.add(pkg_name)
        result.append(pkg_name)
        combined = ",".join(
            part for part in (
                pkgs[pkg_name].get("Pre-Depends", ""),
                pkgs[pkg_name].get("Depends", ""),
            ) if part
        )
        for part in combined.split(","):
            alt = part.split("|")[0].strip()
            dep_name = alt.split()[0].strip() if alt else ""
            if dep_name and (
                dep_name.startswith("lib")
                or dep_name in {"zlib1g", "dmsetup", "util-linux-extra", "dmeventd", "samba-libs"}
            ):
                visit(dep_name)

    for root in roots:
        visit(root)
    return result


def verify_initrd_elf_deps(initrd_root):
    lib_dirs = [
        os.path.join(initrd_root, "lib", "x86_64-linux-gnu"),
        os.path.join(initrd_root, "usr", "lib", "x86_64-linux-gnu"),
        os.path.join(initrd_root, "usr", "lib", "x86_64-linux-gnu", "ceph"),
        os.path.join(initrd_root, "usr", "lib", "x86_64-linux-gnu", "samba"),
        os.path.join(initrd_root, "usr", "lib", "x86_64-linux-gnu", "ldb"),
        os.path.join(initrd_root, "usr", "lib", "x86_64-linux-gnu", "swtpm"),
        os.path.join(initrd_root, "lib64"),
        os.path.join(initrd_root, "usr", "lib64"),
    ]
    available = set()
    elf_files = []

    for d in lib_dirs:
        if not os.path.isdir(d):
            continue
        for fn in os.listdir(d):
            p = os.path.join(d, fn)
            if ".so" in fn and (os.path.isfile(p) or os.path.islink(p)):
                available.add(fn)
                if os.path.isfile(p) and not os.path.islink(p):
                    elf_files.append(p)

    for bdir in [
        "bin",
        "sbin",
        "usr/bin",
        "usr/sbin",
        "usr/lib/openssh",
        "usr/libexec/samba",
        "usr/libexec/sudo",
        "usr/lib/x86_64-linux-gnu/security",
        "usr/lib/x86_64-linux-gnu/dri",
    ]:
        full_dir = os.path.join(initrd_root, bdir)
        if not os.path.isdir(full_dir):
            continue
        for fn in os.listdir(full_dir):
            p = os.path.join(full_dir, fn)
            if os.path.isfile(p) and not os.path.islink(p):
                with open(p, "rb") as f:
                    if f.read(4) == b"\x7fELF":
                        elf_files.append(p)

    missing = []
    for elf in elf_files:
        for needed in find_needed_libs(elf):
            if needed not in available:
                missing.append(f"{os.path.relpath(elf, initrd_root)} -> {needed}")

    ld_linux = os.path.join(initrd_root, "lib64", "ld-linux-x86-64.so.2")
    if not (os.path.exists(ld_linux) or os.path.islink(ld_linux)):
        missing.append("lib64/ld-linux-x86-64.so.2")

    if missing:
        raise RuntimeError("Missing shared libraries in initrd: " + ", ".join(missing))


def find_pkg_binary(ext_dir, names):
    for sub in ["sbin", "usr/sbin", "bin", "usr/bin"]:
        for name in names:
            p = os.path.join(ext_dir, sub, name)
            if os.path.islink(p):
                target = os.readlink(p)
                resolved = os.path.join(ext_dir, target.lstrip("/")) if target.startswith("/") else os.path.normpath(os.path.join(os.path.dirname(p), target))
                if resolved.startswith(os.path.abspath(ext_dir)) and os.path.isfile(resolved):
                    return resolved
            elif os.path.isfile(p):
                return p
    raise RuntimeError(f"Could not locate {names} inside {ext_dir}")


def main():
    parser = argparse.ArgumentParser(description="Build PUQ-NAS RO Boot USB image")
    parser.add_argument("--output", default="dist/boot-usb.img")
    parser.add_argument("--version", default="0.1.0-dev")
    parser.add_argument("--boot-version", default="0.1.0-dev")
    parser.add_argument("--os-bundle", default="", help="Optional .puqos bundle to embed on PUQBOOT")
    args = parser.parse_args()

    repo_root = os.path.abspath(os.path.join(os.path.dirname(__file__), "..", ".."))
    cache_dir = os.path.join(repo_root, "build", ".cache", f"debian-{DEBIAN_SUITE}")
    os.makedirs(cache_dir, exist_ok=True)
    out_img = os.path.abspath(args.output)
    os.makedirs(os.path.dirname(out_img), exist_ok=True)

    # 1. Fetch Debian main package index.
    pkg_index_url = f"{DEBIAN_MIRROR}/dists/{DEBIAN_SUITE}/main/binary-{ARCH}/Packages.xz"
    pkg_index_path = fetch_file(pkg_index_url, os.path.join(cache_dir, "Packages.xz"))
    pkgs = parse_packages_index(pkg_index_path)

    kernel_pkg_name = resolve_kernel_pkg(pkgs)
    tool_pkgs = ["kexec-tools", "mdadm", "gdisk", "e2fsprogs", "cryptsetup-bin", "util-linux", "mount", "dmsetup"]
    lib_pkgs = resolve_lib_packages(pkgs, tool_pkgs)
    if "ca-certificates" in pkgs and "ca-certificates" not in lib_pkgs:
        lib_pkgs.append("ca-certificates")
    needed_pkgs = [kernel_pkg_name, "busybox-static"] + [
        p for p in lib_pkgs if p not in {kernel_pkg_name, "busybox-static"}
    ]
    print(f"Resolved packages: {needed_pkgs}", flush=True)

    extracted = {}
    for pname in needed_pkgs:
        meta = pkgs[pname]
        rel_url = meta["Filename"]
        checksum = meta["SHA256"]
        deb_dest = os.path.join(cache_dir, os.path.basename(rel_url))
        fetch_file(f"{DEBIAN_MIRROR}/{rel_url}", deb_dest, expected_sha256=checksum)
        ext_dir = os.path.join(cache_dir, "extracted", pname)
        if not os.path.exists(ext_dir):
            extract_deb(deb_dest, ext_dir)
        extracted[pname] = ext_dir

    # 2. Build static puqnas-installer binary (embeds web/dist).
    installer_bin = os.path.join(cache_dir, "puqnas-installer")
    env = os.environ.copy()
    env["CGO_ENABLED"] = "0"
    env["GOOS"] = "linux"
    env["GOARCH"] = "amd64"
    ldflags = (
        f"-s -w "
        f"-X github.com/puqcloud/puq-nas/internal/version.OSVersion={args.version} "
        f"-X github.com/puqcloud/puq-nas/internal/version.BootVersion={args.boot_version} "
        f"-X github.com/puqcloud/puq-nas/internal/version.MinBootVersion={args.boot_version}"
    )
    run(
        ["go", "build", "-ldflags", ldflags, "-o", installer_bin, "./cmd/puqnas-installer"],
        cwd=repo_root,
        env=env,
    )

    with tempfile.TemporaryDirectory() as tmpdir:
        initrd_root = os.path.join(tmpdir, "initrd")
        for d in [
            "bin",
            "sbin",
            "usr/bin",
            "usr/sbin",
            "etc",
            "proc",
            "sys",
            "dev",
            "run",
            "tmp",
            "boot",
            "mnt/boot",
            "mnt/md0",
            "mnt/vault",
            "var/log",
            "lib/x86_64-linux-gnu",
            "usr/lib/x86_64-linux-gnu",
            "lib64",
            "usr/lib64",
        ]:
            os.makedirs(os.path.join(initrd_root, d), exist_ok=True)

        # Install busybox-static and symlinks.
        bb_src = find_pkg_binary(extracted["busybox-static"], ["busybox"])
        bb_dst = os.path.join(initrd_root, "bin", "busybox")
        shutil.copy2(bb_src, bb_dst)
        os.chmod(bb_dst, 0o755)
        for cmd in [
            "sh", "ash", "mount", "umount", "mkdir", "cat", "cp", "ls", "grep", "awk",
            "sed", "sleep", "echo", "ip", "ifconfig", "route", "udhcpc", "poweroff",
            "reboot", "uname", "dmesg", "insmod", "lsmod", "ps", "df", "head", "tail",
            "tr", "cut", "sort", "wc", "printf", "test", "[", "chmod", "ln", "rm",
            "hostname",
        ]:
            link_path = os.path.join(initrd_root, "bin", cmd)
            if not os.path.exists(link_path):
                os.symlink("busybox", link_path)

        # Install static puqnas-installer.
        inst_dst = os.path.join(initrd_root, "usr", "bin", "puqnas-installer")
        shutil.copy2(installer_bin, inst_dst)
        os.chmod(inst_dst, 0o755)

        # Install kexec, mdadm, sgdisk, mke2fs/mkfs.ext4, cryptsetup, wipefs, blockdev, losetup, dmsetup.
        sbin_tools = [
            ("kexec-tools", ["kexec"], "kexec"),
            ("mdadm", ["mdadm"], "mdadm"),
            ("gdisk", ["sgdisk"], "sgdisk"),
            ("e2fsprogs", ["mke2fs"], "mke2fs"),
            ("cryptsetup-bin", ["cryptsetup"], "cryptsetup"),
            ("util-linux", ["wipefs"], "wipefs"),
            ("util-linux", ["blockdev"], "blockdev"),
            ("mount", ["losetup"], "losetup"),
            ("dmsetup", ["dmsetup"], "dmsetup"),
        ]
        for pkg_key, candidates, dst_name in sbin_tools:
            src_bin = find_pkg_binary(extracted[pkg_key], candidates)
            dst_bin = os.path.join(initrd_root, "sbin", dst_name)
            shutil.copy2(src_bin, dst_bin)
            os.chmod(dst_bin, 0o755)
        os.symlink("mke2fs", os.path.join(initrd_root, "sbin", "mkfs.ext4"))

        mke2fs_conf = os.path.join(extracted["e2fsprogs"], "etc", "mke2fs.conf")
        if os.path.isfile(mke2fs_conf):
            shutil.copy2(mke2fs_conf, os.path.join(initrd_root, "etc", "mke2fs.conf"))

        os.makedirs(os.path.join(initrd_root, "etc", "ssl", "certs"), exist_ok=True)
        ca_bundle_out = os.path.join(initrd_root, "etc", "ssl", "certs", "ca-certificates.crt")
        ca_src_root = os.path.join(extracted["ca-certificates"], "usr", "share", "ca-certificates")
        crt_files = sorted(glob.glob(os.path.join(ca_src_root, "**", "*.crt"), recursive=True))
        if not crt_files:
            raise RuntimeError(f"No CA certificate files found under {ca_src_root}")
        with open(ca_bundle_out, "wb") as out_f:
            for cf in crt_files:
                with open(cf, "rb") as in_f:
                    out_f.write(in_f.read())
                    out_f.write(b"\n")
        os.chmod(ca_bundle_out, 0o644)

        # Copy shared libraries from resolved Debian packages (preserving package symlinks).
        tool_pkg_set = set(tool_pkgs)
        for pkg in lib_pkgs:
            if pkg in tool_pkg_set and pkg != "dmsetup":
                continue
            ext = extracted[pkg]
            for base_sub in ["lib/x86_64-linux-gnu", "usr/lib/x86_64-linux-gnu", "lib64", "usr/lib64"]:
                src_dir = os.path.join(ext, base_sub)
                if not os.path.isdir(src_dir):
                    continue
                dst_dir = os.path.join(initrd_root, base_sub)
                os.makedirs(dst_dir, exist_ok=True)
                for fn in os.listdir(src_dir):
                    if ".so" not in fn:
                        continue
                    src_f = os.path.join(src_dir, fn)
                    dst_f = os.path.join(dst_dir, fn)
                    if os.path.exists(dst_f) or os.path.islink(dst_f):
                        continue
                    if os.path.islink(src_f):
                        os.symlink(os.readlink(src_f), dst_f)
                    elif os.path.isfile(src_f):
                        shutil.copy2(src_f, dst_f)

        ld_linux = os.path.join(initrd_root, "lib64", "ld-linux-x86-64.so.2")
        if not os.path.exists(ld_linux):
            if os.path.islink(ld_linux):
                os.unlink(ld_linux)
            usr_ld = os.path.join(initrd_root, "usr", "lib", "x86_64-linux-gnu", "ld-linux-x86-64.so.2")
            lib_ld = os.path.join(initrd_root, "lib", "x86_64-linux-gnu", "ld-linux-x86-64.so.2")
            if os.path.exists(usr_ld):
                os.symlink("../usr/lib/x86_64-linux-gnu/ld-linux-x86-64.so.2", ld_linux)
            elif os.path.exists(lib_ld):
                os.symlink("../lib/x86_64-linux-gnu/ld-linux-x86-64.so.2", ld_linux)

        verify_initrd_elf_deps(initrd_root)

        # Kernel and minimal modules.
        kernel_ext = extracted[kernel_pkg_name]
        kver, loaded_mods = collect_modules_and_deps(kernel_ext, initrd_root)
        vmlinuz_src = os.path.join(kernel_ext, "boot", f"vmlinuz-{kver}")
        print(f"Selected kernel {kver} with {len(loaded_mods)} modules", flush=True)

        # DHCP script for busybox udhcpc.
        udhcpc_script = os.path.join(initrd_root, "etc", "udhcpc.script")
        with open(udhcpc_script, "w", encoding="utf-8") as f:
            f.write("""#!/bin/sh
IP="/sbin/ip"
[ -x "$IP" ] || IP="ip"
case "$1" in
  deconfig)
    "$IP" link set dev "$interface" up 2>/dev/null || true
    ;;
  bound|renew)
    PREFIX="${mask:-$subnet}"
    "$IP" -4 addr replace "${ip}/${PREFIX}" dev "$interface"
    for old_cidr in $("$IP" -4 -o addr show dev "$interface" 2>/dev/null | awk '{print $4}'); do
      old_ip="${old_cidr%%/*}"
      if [ "$old_ip" != "$ip" ] || { [ -n "${mask:-}" ] && [ "$old_cidr" != "${ip}/${mask}" ]; }; then
        "$IP" -4 addr del "$old_cidr" dev "$interface" 2>/dev/null || true
      fi
    done
    if [ -n "$router" ]; then
      for r in $router; do
        "$IP" route replace default via "$r" dev "$interface"
        break
      done
    fi
    if [ -n "$dns" ]; then
      TMP_RESOLV="/run/resolv.conf.${interface}.$$"
      : > "$TMP_RESOLV"
      for d in $dns; do
        echo "nameserver $d" >> "$TMP_RESOLV"
      done
      if [ "$(cat "$TMP_RESOLV" 2>/dev/null)" != "$(cat /etc/resolv.conf 2>/dev/null)" ]; then
        mv -f "$TMP_RESOLV" /etc/resolv.conf
      else
        rm -f "$TMP_RESOLV"
      fi
    fi
    if [ -n "${tzdbstr:-}" ]; then
      printf '%s\n' "$tzdbstr" > /run/dhcp_timezone
    fi
    if [ -n "${tzstr:-}" ]; then
      printf '%s\n' "$tzstr" > /run/dhcp_tz_posix
    fi
    if [ -f /run/installer.ready ] && [ -x /etc/show-banner.sh ]; then
      /etc/show-banner.sh vga-only
    fi
    ;;
esac
exit 0
""")
        os.chmod(udhcpc_script, 0o755)

        # Console status banner script for VGA (tty0) and serial (ttyS0).
        with open(os.path.join(initrd_root, "etc", "puqnas-logo.txt"), "w", encoding="utf-8") as lf:
            lf.write("\n".join(PUQNAS_LOGO_LINES) + f"\n                      {PUQNAS_SUBTITLE}\n")
        with open(os.path.join(initrd_root, "etc", "puqnas-logo-color.ans"), "w", encoding="utf-8") as lf:
            for left_part, right_part in PUQNAS_COLOR_ASCII_LINES:
                lf.write(f"\x1b[1;95m{left_part}\x1b[1;97m{right_part}\x1b[0m\n")
        banner_script = os.path.join(initrd_root, "etc", "show-banner.sh")
        with open(banner_script, "w", encoding="utf-8") as f:
            f.write(f"""#!/bin/sh
MODE_ARG="$1"
BOOT_VER="{args.boot_version}"
if [ -f /boot/boot.json ]; then
  PARSED_VER=$(grep '"boot_version"' /boot/boot.json 2>/dev/null | cut -d'"' -f4)
  if [ -n "$PARSED_VER" ]; then
    BOOT_VER="$PARSED_VER"
  fi
fi

BOOT_SRC="not detected"
if [ -f /run/boot_dev ]; then
  BOOT_DEV_VAL=$(cat /run/boot_dev 2>/dev/null)
  if [ -n "$BOOT_DEV_VAL" ]; then
    BOOT_SRC="$BOOT_DEV_VAL (read-only)"
  fi
fi

BANNER_TITLE="PUQ-NAS Network Installer"
if [ -f /run/banner_title ]; then
  BT_VAL=$(cat /run/banner_title 2>/dev/null)
  if [ -n "$BT_VAL" ]; then
    BANNER_TITLE="$BT_VAL"
  fi
fi

IP_LINES=$(ip -4 -o addr show 2>/dev/null | awk '$2 != "lo" {{ split($4, a, "/"); printf "    %-8s ->  http://%s:3035\\n", $2, a[1] }}')

render_banner() {{
  PLAIN_MODE="$1"
  if [ "$PLAIN_MODE" = "1" ]; then
    [ -f /etc/puqnas-logo.txt ] && cat /etc/puqnas-logo.txt
    echo "========================================================================"
    echo "  $BANNER_TITLE"
    echo "  boot_version : $BOOT_VER ({ARCH})"
    echo "  Boot USB     : $BOOT_SRC"
    echo "------------------------------------------------------------------------"
    echo "  Open the Web UI in your browser:"
    if [ -n "$IP_LINES" ]; then
      printf "%s\\n" "$IP_LINES"
    else
      echo "    (waiting for DHCP lease on network interfaces...)"
    fi
    echo "------------------------------------------------------------------------"
    echo "  Serial shell available on ttyS0 | Local healthcheck: :3035/healthz"
    echo "========================================================================"
    return
  fi

  ESC=$(printf '\\033')
  PURPLE="${{ESC}}[1;95m"
  WHITE="${{ESC}}[1;97m"
  SKY="${{ESC}}[0;96m"
  DIM="${{ESC}}[0;37m"
  NC="${{ESC}}[0m"
  printf '%s' "{PUQNAS_VT_PALETTE_INIT}"
  printf '\\033[2J\\033[H\\033[?25l'
  if [ -c /dev/fb0 ] && [ -x /usr/bin/puqnas-installer ]; then
    printf '\\n\\n\\n\\n\\n\\n\\n\\n\\n\\n'
  elif [ -f /etc/puqnas-logo-color.ans ]; then
    cat /etc/puqnas-logo-color.ans
  elif [ -f /etc/puqnas-logo.txt ]; then
    cat /etc/puqnas-logo.txt
  fi
  printf "  %s{PUQNAS_SUBTITLE}%s  ·  %sRead-Only Boot USB%s\\n" "$PURPLE" "$NC" "$DIM" "$NC"
  printf "  %s======================================================================%s\\n" "$DIM" "$NC"
  printf "  %s%s%s\\n" "$WHITE" "$BANNER_TITLE" "$NC"
  printf "  %sboot_version%s : %s%s ({ARCH})%s\\n" "$DIM" "$NC" "$WHITE" "$BOOT_VER" "$NC"
  printf "  %sBoot USB%s     : %s\\n" "$DIM" "$NC" "$BOOT_SRC"
  printf "  %s----------------------------------------------------------------------%s\\n" "$DIM" "$NC"
  printf "  %sOpen the Web UI in your browser:%s\\n" "$WHITE" "$NC"
  if [ -n "$IP_LINES" ]; then
    printf "%s\\n" "$IP_LINES" | while IFS= read -r line; do printf "  %s%s%s\\n" "$SKY" "$line" "$NC"; done
  else
    printf "    %s(waiting for DHCP lease on network interfaces...)%s\\n" "$DIM" "$NC"
  fi
  printf "  %s----------------------------------------------------------------------%s\\n" "$DIM" "$NC"
  printf "  %sSerial shell available on ttyS0 | Local healthcheck: :3035/healthz%s\\n" "$DIM" "$NC"
  printf "  %s======================================================================%s\\n" "$DIM" "$NC"
}}

if [ -c /dev/tty1 ]; then
  render_banner 0 </dev/tty1 >/dev/tty1 2>/dev/null || render_banner 0 >/dev/tty1 2>/dev/null || true
  if [ -c /dev/fb0 ] && [ -x /usr/bin/puqnas-installer ]; then
    /usr/bin/puqnas-installer -mode fb-splash >/dev/null 2>&1 || true
  fi
elif [ -c /dev/tty0 ]; then
  render_banner 0 </dev/tty0 >/dev/tty0 2>/dev/null || render_banner 0 >/dev/tty0 2>/dev/null || true
  if [ -c /dev/fb0 ] && [ -x /usr/bin/puqnas-installer ]; then
    /usr/bin/puqnas-installer -mode fb-splash >/dev/null 2>&1 || true
  fi
fi

if [ "$MODE_ARG" != "vga-only" ] && [ -c /dev/ttyS0 ]; then
  render_banner 1 >/dev/ttyS0 2>/dev/null || true
fi
""")
        os.chmod(banner_script, 0o755)

        # Boot USB /init script.
        insmod_lines = "\n".join(f'insmod /lib/modules/{m} >/dev/null 2>&1 || true' for m in loaded_mods)
        init_script = os.path.join(initrd_root, "init")
        with open(init_script, "w", encoding="utf-8") as f:
            f.write(f"""#!/bin/sh
export PATH=/bin:/sbin:/usr/bin:/usr/sbin

run_shell() {{
  while true; do
    if [ -c /dev/tty1 ]; then
      /bin/sh </dev/tty1 >/dev/tty1 2>&1
    else
      /bin/sh </dev/console >/dev/console 2>&1
    fi
    sleep 2
  done
}}

mount -t proc proc /proc
mount -t sysfs sysfs /sys
mount -t devtmpfs devtmpfs /dev
mkdir -p /dev/pts /dev/mapper /run /tmp /var/log /boot /mnt/boot /mnt/md0 /mnt/vault /tmp/puqnas-install
mount -t tmpfs tmpfs /run
mount -t tmpfs tmpfs /tmp
hostname puq-nas-installer

echo "[PUQ-NAS Boot USB] Kernel $(uname -r) starting..."
{insmod_lines}

echo "[PUQ-NAS Boot USB] Waiting for USB and SCSI block devices..."
sleep 3

# Locate Read-Only Boot USB partition containing /boot/boot.json.
BOOT_DEV=""
for attempt in 1 2 3 4 5; do
  for sysblk in /sys/block/*; do
    devname=$(basename "$sysblk")
    for part in /dev/${{devname}}[0-9]* /dev/${{devname}}p[0-9]*; do
      [ -b "$part" ] || continue
      if mount -o ro -t vfat "$part" /mnt/boot >/dev/null 2>&1; then
        if [ -f /mnt/boot/boot/boot.json ]; then
          BOOT_DEV="$part"
          cp /mnt/boot/boot/boot.json /boot/boot.json
          break 3
        fi
        umount /mnt/boot >/dev/null 2>&1 || true
      fi
    done
  done
  sleep 1
done

if [ -n "$BOOT_DEV" ]; then
  printf '%s' "$BOOT_DEV" > /run/boot_dev
  echo "[PUQ-NAS Boot USB] Mounted PUQBOOT read-only from $BOOT_DEV"
else
  echo "[PUQ-NAS Boot USB] WARNING: PUQBOOT partition not found"
fi

CMDLINE=$(cat /proc/cmdline)
MODE="auto"
for arg in $CMDLINE; do
  case "$arg" in
    puqnas.mode=*) MODE="${{arg#puqnas.mode=}}" ;;
  esac
done

echo "[PUQ-NAS Boot USB] Boot mode=$MODE"

LAUNCH_MODE=""
BANNER_TITLE="PUQ-NAS Network Installer"

if [ "$MODE" = "auto" ]; then
  /usr/bin/puqnas-installer -mode boot-select
  BS_RC=$?
  if [ "$BS_RC" -eq 20 ]; then
    echo "[PUQ-NAS Boot USB] Boot blocked due to Boot USB version incompatibility."
    run_shell
  elif [ "$BS_RC" -eq 10 ]; then
    echo "[PUQ-NAS Installer] No active PUQ-NAS system found; starting Network Installer."
    LAUNCH_MODE="install"
  else
    echo "[PUQ-NAS Boot USB] System boot error (rc=$BS_RC); halting in diagnostic shell."
    run_shell
  fi
elif [ "$MODE" = "recovery" ]; then
  LAUNCH_MODE="recovery"
  BANNER_TITLE="PUQ-NAS Recovery Mode"
else
  LAUNCH_MODE="install"
fi

if [ -n "$LAUNCH_MODE" ]; then
  printf '%s' "$BANNER_TITLE" > /run/banner_title
  echo "[$BANNER_TITLE] Bringing up DHCP on all network interfaces..."
  ip link set lo up
  for netpath in /sys/class/net/*; do
    ifname=$(basename "$netpath")
    [ "$ifname" = "lo" ] && continue
    ip link set "$ifname" up >/dev/null 2>&1 || true
    udhcpc -i "$ifname" -b -t 4 -T 2 -O 100 -O 101 -x hostname:PUQ-NAS -p /run/udhcpc."$ifname".pid -s /etc/udhcpc.script >/dev/null 2>&1 &
  done

  # Wait up to 8 seconds for at least one non-loopback IPv4 DHCP lease, then let sibling NICs settle.
  _wait=0
  while [ "$_wait" -lt 8 ]; do
    if ip -4 -o addr show | grep -v ' 127\\.' | grep -q 'inet '; then
      sleep 1
      break
    fi
    sleep 1
    _wait=$((_wait + 1))
  done

  echo 3 > /proc/sys/kernel/printk 2>/dev/null || true
  /usr/bin/puqnas-installer -mode "$LAUNCH_MODE" -addr :3035 >/var/log/installer.log 2>&1 &
  sleep 1
  : > /run/installer.ready
  /etc/show-banner.sh
fi

echo "[PUQ-NAS Boot USB] Dropping to diagnostic serial shell on ttyS0/console."
run_shell
""")
        os.chmod(init_script, 0o755)

        # Pack initrd.img.
        cpio_raw = build_cpio_newc(initrd_root)
        initrd_img = os.path.join(tmpdir, "initrd.img")
        with gzip.open(initrd_img, "wb", compresslevel=6) as gz:
            gz.write(cpio_raw)

        # Write boot.json metadata.
        boot_meta = {
            "boot_version": args.boot_version,
            "os_version": args.version,
            "arch": ARCH,
            "kernel": kver,
            "build_date": datetime.now(timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ"),
        }
        boot_json = os.path.join(tmpdir, "boot.json")
        with open(boot_json, "w", encoding="utf-8") as f:
            json.dump(boot_meta, f, indent=2)

        # Build GRUB UEFI standalone binary with embedded grub.cfg + splash.png.
        grub_splash_src = os.path.join(repo_root, "build", "boot-usb", "grub-splash-1024x768.png")
        grub_font_src = "/usr/share/grub/unicode.pf2"
        grub_cfg = os.path.join(tmpdir, "grub.cfg")
        with open(grub_cfg, "w", encoding="utf-8") as f:
            f.write("""insmod part_gpt
insmod part_msdos
insmod fat
insmod search_fs_file
insmod search_label
insmod linux
if [ "$grub_platform" = "efi" ]; then
    insmod efi_gop
else
    insmod vbe
    insmod vga
    insmod video_bochs
    insmod video_cirrus
fi
insmod gfxterm
insmod gfxterm_background
insmod png

search --no-floppy --label --set=root PUQBOOT
if [ -z "$root" -o "$root" = "memdisk" ]; then
    search --no-floppy --file --set=root /boot/boot.json
fi

if loadfont ($root)/boot/grub/unicode.pf2; then
    set gfxmode=auto
    if [ "$grub_platform" = "pc" ]; then
        set gfxpayload=text
    else
        set gfxpayload=keep
    fi
    if serial --unit=0 --speed=115200; then
        terminal_input console serial
        terminal_output gfxterm serial
    else
        terminal_input console
        terminal_output gfxterm
    fi
    background_color 0,0,0
    background_image -m stretch ($root)/boot/grub/splash.png
    set color_normal=light-gray/black
    set menu_color_normal=light-gray/black
    set menu_color_highlight=white/magenta
elif serial --unit=0 --speed=115200; then
    terminal_input console serial
    terminal_output console serial
fi
set timeout=3
set default=0

menuentry "PUQ-NAS Boot" {
    linux /boot/vmlinuz console=ttyS0,115200n8 console=tty0 transparent_hugepage=madvise nvme_core.default_ps_max_latency_us=0 usbcore.autosuspend=-1 intel_iommu=on amd_iommu=on iommu=pt kvm.ignore_msrs=1 kvm.report_ignored_msrs=0 panic=10
    initrd /boot/initrd.img
}

menuentry "PUQ-NAS Network Installer" {
    linux /boot/vmlinuz console=ttyS0,115200n8 console=tty0 puqnas.mode=install
    initrd /boot/initrd.img
}

menuentry "PUQ-NAS Recovery Mode" {
    linux /boot/vmlinuz console=ttyS0,115200n8 console=tty0 puqnas.mode=recovery
    initrd /boot/initrd.img
}
""")

        bootx64_efi = os.path.join(tmpdir, "BOOTX64.EFI")
        grub_standalone_cmd = [
            "grub-mkstandalone",
            "-O", "x86_64-efi",
            "--modules=part_gpt part_msdos fat search search_fs_file search_label linux normal boot serial terminal efi_gop gfxterm gfxterm_background png font",
            "-o", bootx64_efi,
            f"boot/grub/grub.cfg={grub_cfg}",
        ]
        if os.path.isfile(grub_splash_src):
            grub_standalone_cmd.append(f"boot/grub/splash.png={grub_splash_src}")
        if os.path.isfile(grub_font_src):
            grub_standalone_cmd.append(f"boot/grub/unicode.pf2={grub_font_src}")
        run(grub_standalone_cmd)

        # Assemble GPT disk image + FAT32 ESP (PUQBOOT), dynamically sized if --os-bundle is given.
        bundle_path = os.path.abspath(args.os_bundle) if args.os_bundle else ""
        if bundle_path:
            if not os.path.isfile(bundle_path):
                raise RuntimeError(f"OS bundle not found: {bundle_path}")
            bundle_mib = (os.path.getsize(bundle_path) // (1024 * 1024)) + 192
            total_mib = max(256, bundle_mib)
        else:
            total_mib = 256
        total_bytes = total_mib * 1024 * 1024
        with open(out_img, "wb") as f:
            f.truncate(total_bytes)

        # Partition 1: BIOS boot (1 MiB, sectors 2048..4095)
        # Partition 2: EFI System Partition PUQBOOT (sectors 4096..end-2048)
        run([
            "sgdisk",
            "-Z",
            "-n", "1:2048:4095", "-t", "1:EF02", "-c", "1:BIOSBOOT",
            "-n", "2:4096:-2048", "-t", "2:EF00", "-c", "2:PUQBOOT",
            out_img,
        ])

        p2_offset_bytes = 4096 * 512
        p2_size_bytes = total_bytes - (4096 + 2048) * 512
        esp_img = os.path.join(tmpdir, "esp.fat32")
        with open(esp_img, "wb") as f:
            f.truncate(p2_size_bytes)

        run(["mformat", "-i", esp_img, "-F", "-v", "PUQBOOT", "::"])
        run(["mmd", "-i", esp_img, "::/EFI", "::/EFI/BOOT", "::/boot", "::/boot/grub", "::/boot/grub/i386-pc", "::/images"])
        run(["mcopy", "-i", esp_img, bootx64_efi, "::/EFI/BOOT/BOOTX64.EFI"])
        run(["mcopy", "-i", esp_img, grub_cfg, "::/boot/grub/grub.cfg"])
        if os.path.isfile(grub_splash_src):
            run(["mcopy", "-i", esp_img, grub_splash_src, "::/boot/grub/splash.png"])
        if os.path.isfile(grub_font_src):
            run(["mcopy", "-i", esp_img, grub_font_src, "::/boot/grub/unicode.pf2"])
        i386_mod_dir = "/usr/lib/grub/i386-pc"
        if os.path.isdir(i386_mod_dir):
            for mod_name in (
                "all_video.mod", "vbe.mod", "vga.mod", "video.mod", "video_fb.mod",
                "video_bochs.mod", "video_cirrus.mod", "gfxterm.mod", "gfxterm_background.mod",
                "png.mod", "bitmap.mod", "bitmap_scale.mod", "font.mod", "terminal.mod",
            ):
                mod_src = os.path.join(i386_mod_dir, mod_name)
                if os.path.isfile(mod_src):
                    run(["mcopy", "-i", esp_img, mod_src, f"::/boot/grub/i386-pc/{mod_name}"])
        run(["mcopy", "-i", esp_img, vmlinuz_src, "::/boot/vmlinuz"])
        run(["mcopy", "-i", esp_img, initrd_img, "::/boot/initrd.img"])
        run(["mcopy", "-i", esp_img, boot_json, "::/boot/boot.json"])
        if bundle_path:
            run(["mcopy", "-i", esp_img, bundle_path, f"::/images/{os.path.basename(bundle_path)}"])

        with open(out_img, "r+b") as dst, open(esp_img, "rb") as src:
            dst.seek(p2_offset_bytes)
            shutil.copyfileobj(src, dst)

        bios_boot_img = "/usr/lib/grub/i386-pc/boot.img"
        if os.path.isfile(bios_boot_img):
            bios_early_cfg = os.path.join(tmpdir, "bios_early.cfg")
            with open(bios_early_cfg, "w", encoding="utf-8") as f:
                f.write("""search --no-floppy --label --set=root PUQBOOT
if [ -z "$root" ]; then
    search --no-floppy --file --set=root /boot/boot.json
fi
set prefix=($root)/boot/grub
configfile ($root)/boot/grub/grub.cfg
""")
            core_img = os.path.join(tmpdir, "core.img")
            run([
                "grub-mkimage",
                "-O", "i386-pc",
                "-c", bios_early_cfg,
                "-p", "/boot/grub",
                "-o", core_img,
                "biosdisk", "part_gpt", "part_msdos", "fat",
                "search", "search_fs_file", "search_label",
                "normal", "configfile", "linux", "boot", "serial", "terminal",
            ])
            with open(core_img, "rb") as f:
                core_bytes = bytearray(f.read())
            if len(core_bytes) > 2048 * 512:
                raise RuntimeError(f"GRUB i386-pc core.img too large for 1 MiB BIOSBOOT partition ({len(core_bytes)} bytes)")
            with open(bios_boot_img, "rb") as f:
                boot_bytes = bytearray(f.read())
            if len(boot_bytes) != 512:
                raise RuntimeError(f"Unexpected GRUB boot.img size: {len(boot_bytes)}")
            struct.pack_into("<Q", boot_bytes, 0x5C, 2048)
            struct.pack_into("<Q", core_bytes, 0x1F4, 2049)
            with open(out_img, "r+b") as dst:
                dst.seek(0)
                dst.write(boot_bytes[:440])
                dst.seek(2048 * 512)
                dst.write(core_bytes)
            print(f"Installed Legacy BIOS GRUB (i386-pc) into MBR + BIOSBOOT (core.img: {len(core_bytes) // 1024} KiB)")

    print(f"Built Read-Only Boot USB image: {out_img} ({os.path.getsize(out_img) // (1024 * 1024)} MiB)")


if __name__ == "__main__":
    main()
