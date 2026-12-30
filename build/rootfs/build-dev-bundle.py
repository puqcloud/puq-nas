#!/usr/bin/env python3
# SPDX-License-Identifier: GPL-3.0-or-later

"""Rootless builder for a bootable development .puqos OS bundle (x86_64)."""

import argparse
import glob
import gzip
import hashlib
import importlib.util
import json
import lzma
import os
import shutil
import subprocess
import sys
import tarfile
import tempfile
from datetime import datetime, timezone

_THIS_DIR = os.path.dirname(os.path.abspath(__file__))
if _THIS_DIR not in sys.path:
    sys.path.insert(0, _THIS_DIR)
from puqnas_logo import (
    PUQNAS_COLOR_ASCII_LINES,
    PUQNAS_LOGO_LINES,
    PUQNAS_SUBTITLE,
    PUQNAS_VT_PALETTE_INIT,
)
import patch_ovmf_logo


def load_usb_builder_module(repo_root):
    usb_script = os.path.join(repo_root, "build", "boot-usb", "build-boot-usb.py")
    spec = importlib.util.spec_from_file_location("puqnas_usb_builder", usb_script)
    mod = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(mod)
    return mod


def sha256_file(path):
    h = hashlib.sha256()
    with open(path, "rb") as f:
        while chunk := f.read(1024 * 1024):
            h.update(chunk)
    return h.hexdigest()


def copy_pkg_libs(extracted, lib_pkgs, tool_pkg_set, target_root):
    keep_libs_from = {
        "dmsetup", "dmeventd", "lvm2", "btrfs-progs", "smartmontools",
        "samba", "samba-common-bin", "nfs-kernel-server", "rpcbind", "nfs-common",
        "openssh-server", "openssh-sftp-server", "openssh-client", "acl",
        "iptables", "i965-va-driver", "intel-media-va-driver", "intel-gpu-tools",
        "ocl-icd-libopencl1",
        "qemu-system-x86", "qemu-system-common", "qemu-utils", "swtpm", "swtpm-libs", "swtpm-tools",
        "gnutls-bin", "virtiofsd", "zstd", "lzop",
        "lm-sensors", "ipmitool",
    }
    lib_subs = [
        "lib/x86_64-linux-gnu",
        "usr/lib/x86_64-linux-gnu",
        "usr/lib/x86_64-linux-gnu/ceph",
        "usr/lib/x86_64-linux-gnu/samba",
        "usr/lib/x86_64-linux-gnu/ldb",
        "usr/lib/x86_64-linux-gnu/swtpm",
        "lib64",
        "usr/lib64",
    ]
    for pkg in lib_pkgs:
        if pkg in tool_pkg_set and pkg not in keep_libs_from:
            continue
        ext = extracted[pkg]
        for base_sub in lib_subs:
            src_dir = os.path.join(ext, base_sub)
            if not os.path.isdir(src_dir):
                continue
            dst_dir = os.path.join(target_root, base_sub)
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
        for mod_sub in [
            "usr/lib/x86_64-linux-gnu/samba/vfs",
            "usr/lib/x86_64-linux-gnu/samba/pdb",
            "usr/lib/x86_64-linux-gnu/samba/idmap",
            "usr/lib/x86_64-linux-gnu/samba/ldb",
            "usr/lib/x86_64-linux-gnu/samba/auth",
            "usr/lib/x86_64-linux-gnu/samba/gensec",
            "usr/lib/x86_64-linux-gnu/ldb/modules",
            "usr/lib/x86_64-linux-gnu/xtables",
            "lib/x86_64-linux-gnu/xtables",
            "usr/lib/x86_64-linux-gnu/dri",
            "usr/lib/x86_64-linux-gnu/qemu",
            "etc/OpenCL/vendors",
        ]:
            src_mod = os.path.join(ext, mod_sub)
            if os.path.isdir(src_mod):
                shutil.copytree(src_mod, os.path.join(target_root, mod_sub), symlinks=True, dirs_exist_ok=True)
    ld_linux = os.path.join(target_root, "lib64", "ld-linux-x86-64.so.2")
    if not os.path.exists(ld_linux):
        if os.path.islink(ld_linux):
            os.unlink(ld_linux)
        usr_ld = os.path.join(target_root, "usr", "lib", "x86_64-linux-gnu", "ld-linux-x86-64.so.2")
        lib_ld = os.path.join(target_root, "lib", "x86_64-linux-gnu", "ld-linux-x86-64.so.2")
        if os.path.exists(usr_ld):
            os.symlink("../usr/lib/x86_64-linux-gnu/ld-linux-x86-64.so.2", ld_linux)
        elif os.path.exists(lib_ld):
            os.symlink("../lib/x86_64-linux-gnu/ld-linux-x86-64.so.2", ld_linux)


def stage_optional_modules(kernel_ext, root_dir, boot_loaded_mods):
    """Stage optional GPU/NIC/HBA kernel modules in /lib/modules/optional for on-demand Driver Manager loading."""
    mod_roots = glob.glob(os.path.join(kernel_ext, "usr", "lib", "modules", "*"))
    if not mod_roots:
        mod_roots = glob.glob(os.path.join(kernel_ext, "lib", "modules", "*"))
    if not mod_roots:
        return
    kdir = mod_roots[0]
    kver = os.path.basename(kdir)
    dep_file = os.path.join(kdir, "modules.dep")
    if not os.path.isfile(dep_file):
        return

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

    existing_boot = set(boot_loaded_mods)
    opt_dir = os.path.join(root_dir, "lib", "modules", "optional")
    os.makedirs(opt_dir, exist_ok=True)
    staged_files = set()

    def decomp_one(rel_path):
        base_ko = os.path.basename(rel_path)
        if base_ko.endswith(".xz"):
            out_name = base_ko[:-3]
        elif base_ko.endswith(".zst"):
            out_name = base_ko[:-4]
        else:
            out_name = base_ko
        if out_name in existing_boot:
            return f"/lib/modules/{out_name}"
        dst_path = os.path.join(opt_dir, out_name)
        if out_name not in staged_files:
            src_path = os.path.join(kdir, rel_path)
            if not os.path.exists(src_path):
                return ""
            if base_ko.endswith(".xz"):
                with open(src_path, "rb") as fin, open(dst_path, "wb") as fout:
                    fout.write(lzma.decompress(fin.read()))
            elif base_ko.endswith(".zst"):
                with open(dst_path, "wb") as fout:
                    subprocess.run(["zstd", "-dc", src_path], stdout=fout, check=True)
            else:
                shutil.copy2(src_path, dst_path)
            staged_files.add(out_name)
        return f"/lib/modules/optional/{out_name}"

    driver_groups = {
        "bochs": ["bochs"],
        "virtio_gpu": ["virtio_gpu"],
        "qxl": ["qxl"],
        "mgag200": ["mgag200"],
        "ast": ["ast"],
        "i915": [
            "mei", "mei_me", "mei_hdcp", "mei_pxp", "mei_gsc", "mei_gsc_proxy",
            "intel_vsec", "pmt_class", "pmt_telemetry", "i915",
        ],
        "xe": [
            "mei", "mei_me", "mei_gsc", "mei_gsc_proxy",
            "intel_vsec", "pmt_class", "pmt_telemetry", "xe",
        ],
        "amdgpu": ["amdgpu"],
        "drm_prereqs": [
            "drm", "drm_kms_helper", "drm_shmem_helper", "drm_ttm_helper",
            "ttm", "gpu_sched", "drm_buddy", "drm_exec", "drm_gpuvm", "drm_suballoc_helper",
            "drm_display_helper", "i2c_algo_bit", "video", "cec",
            "ecdh_generic", "ipmi_msghandler",
        ],
        "r8169": ["r8169"],
        "igc": ["igc"],
        "ixgbe": ["ixgbe"],
        "mlx5_core": ["mlx5_core"],
        "mpt3sas": ["mpt3sas"],
        "megaraid_sas": ["megaraid_sas"],
        "kvm_virt": [
            "kvm", "kvm_intel", "kvm_amd",
            "vhost", "vhost_net", "vhost_scsi", "vhost_vsock",
            "tap", "vfio", "vfio_iommu_type1", "vfio_pci",
        ],
        "wireguard": ["wireguard"],
    }

    manifest = {"kernel_release": kver, "drivers": {}}
    for key, roots in driver_groups.items():
        ordered = []
        seen = set()

        def visit(rp):
            if rp in seen:
                return
            seen.add(rp)
            for dep in dep_map.get(rp, []):
                visit(dep)
            ordered.append(rp)

        for mod in roots:
            norm = mod.replace("-", "_")
            if norm in base_to_rel:
                visit(base_to_rel[norm])

        paths = []
        for rp in ordered:
            p = decomp_one(rp)
            if p:
                paths.append(p)
        manifest["drivers"][key] = paths

    with open(os.path.join(opt_dir, "manifest.json"), "w", encoding="utf-8") as mf:
        json.dump(manifest, mf, indent=2)
        mf.write("\n")


def build_kmod_metadata(kernel_ext, root_dir):
    """Create /lib/modules/<kver>/ symlinks and run depmod so libkmod, lspci -nnk, modinfo, and Device Manager work."""
    mod_roots = glob.glob(os.path.join(kernel_ext, "usr", "lib", "modules", "*"))
    if not mod_roots:
        mod_roots = glob.glob(os.path.join(kernel_ext, "lib", "modules", "*"))
    if not mod_roots:
        return
    kdir = mod_roots[0]
    kver = os.path.basename(kdir)
    dep_file = os.path.join(kdir, "modules.dep")
    if not os.path.isfile(dep_file):
        return

    base_to_rel = {}
    with open(dep_file, "r", encoding="utf-8") as f:
        for line in f:
            line = line.strip()
            if not line or ":" not in line:
                continue
            mod_rel = line.split(":", 1)[0].strip()
            if mod_rel.endswith(".xz"):
                mod_rel_ko = mod_rel[:-3]
            elif mod_rel.endswith(".zst"):
                mod_rel_ko = mod_rel[:-4]
            else:
                mod_rel_ko = mod_rel
            base_to_rel[os.path.basename(mod_rel_ko)] = mod_rel_ko

    kver_dir = os.path.join(root_dir, "lib", "modules", kver)
    os.makedirs(kver_dir, exist_ok=True)

    for src_subdir, is_opt in [(os.path.join(root_dir, "lib", "modules"), False), (os.path.join(root_dir, "lib", "modules", "optional"), True)]:
        if not os.path.isdir(src_subdir):
            continue
        for fname in sorted(os.listdir(src_subdir)):
            if not fname.endswith(".ko"):
                continue
            src_abs = os.path.join(src_subdir, fname)
            if not os.path.isfile(src_abs):
                continue
            rel_in_kver = base_to_rel.get(fname, os.path.join("extra", fname))
            dst_abs = os.path.join(kver_dir, rel_in_kver)
            os.makedirs(os.path.dirname(dst_abs), exist_ok=True)
            if not os.path.exists(dst_abs):
                rel_target = os.path.relpath(src_abs, os.path.dirname(dst_abs))
                os.symlink(rel_target, dst_abs)

    for meta_name in ("modules.builtin", "modules.builtin.modinfo"):
        src_meta = os.path.join(kdir, meta_name)
        if os.path.isfile(src_meta):
            shutil.copy2(src_meta, os.path.join(kver_dir, meta_name))
    src_order = os.path.join(kdir, "modules.order")
    if os.path.isfile(src_order):
        with open(src_order, "r", encoding="utf-8") as fin, open(os.path.join(kver_dir, "modules.order"), "w", encoding="utf-8") as fout:
            for line in fin:
                s = line.strip()
                if s.endswith(".ko.xz"):
                    s = s[:-3]
                elif s.endswith(".ko.zst"):
                    s = s[:-4]
                fout.write(s + "\n")

    usr_mod_parent = os.path.join(root_dir, "usr", "lib")
    os.makedirs(usr_mod_parent, exist_ok=True)
    usr_mods = os.path.join(usr_mod_parent, "modules")
    if not os.path.exists(usr_mods) and not os.path.islink(usr_mods):
        os.symlink("../../lib/modules", usr_mods)

    depmod_bin = shutil.which("depmod") or "/sbin/depmod"
    subprocess.run([depmod_bin, "-a", "-b", root_dir, kver], check=True)
    for req_file in ("modules.dep", "modules.dep.bin", "modules.alias", "modules.alias.bin"):
        req_path = os.path.join(kver_dir, req_file)
        if not os.path.isfile(req_path) or os.path.getsize(req_path) == 0:
            raise RuntimeError(f"depmod did not generate {req_path}")


def install_busybox(bb_src, target_root, cmds):
    bb_dst = os.path.join(target_root, "bin", "busybox")
    shutil.copy2(bb_src, bb_dst)
    os.chmod(bb_dst, 0o755)
    for cmd in cmds:
        link_path = os.path.join(target_root, "bin", cmd)
        if not os.path.exists(link_path):
            os.symlink("busybox", link_path)


def main():
    parser = argparse.ArgumentParser(description="Build rootless bootable dev .puqos bundle")
    parser.add_argument("--version", default="0.1.0-dev")
    parser.add_argument("--min-boot-version", default="0.1.0-dev")
    parser.add_argument("--output", default="")
    args = parser.parse_args()

    repo_root = os.path.abspath(os.path.join(os.path.dirname(__file__), "..", ".."))
    ub = load_usb_builder_module(repo_root)
    cache_dir = os.path.join(repo_root, "build", ".cache", f"debian-{ub.DEBIAN_SUITE}")
    out_path = args.output or os.path.join(repo_root, "dist", f"puqnas-{args.version}-amd64.puqos")
    out_path = os.path.abspath(out_path)
    os.makedirs(os.path.dirname(out_path), exist_ok=True)

    puqnasd_bin = os.path.join(repo_root, "bin", "puqnasd")
    puqnas_system_bin = os.path.join(repo_root, "bin", "puqnas-system")
    puqnas_gateway_bin = os.path.join(repo_root, "bin", "puqnas-gateway")
    puqnas_storage_bin = os.path.join(repo_root, "bin", "puqnas-storage")
    puqnas_jobs_bin = os.path.join(repo_root, "bin", "puqnas-jobs")
    puqnas_monitor_bin = os.path.join(repo_root, "bin", "puqnas-monitor")
    puqnas_apps_bin = os.path.join(repo_root, "bin", "puqnas-apps")
    puqnas_vm_bin = os.path.join(repo_root, "bin", "puqnas-vm")
    puqnas_hello_app_bin = os.path.join(repo_root, "bin", "puqnas-hello-app")
    puqnas_usb_bin = os.path.join(repo_root, "bin", "puqnas-usb")
    puqctl_bin = os.path.join(repo_root, "bin", "puqctl")
    required_bins = [
        puqnasd_bin,
        puqnas_system_bin,
        puqnas_gateway_bin,
        puqnas_storage_bin,
        puqnas_jobs_bin,
        puqnas_monitor_bin,
        puqnas_apps_bin,
        puqnas_vm_bin,
        puqnas_hello_app_bin,
        puqnas_usb_bin,
        puqctl_bin,
    ]
    if any(not os.path.isfile(b) for b in required_bins):
        raise RuntimeError("Missing PUQ-NAS binaries in bin/; run make build-go first")

    os.makedirs(cache_dir, exist_ok=True)
    pkg_index_path = ub.fetch_file(
        f"{ub.DEBIAN_MIRROR}/dists/{ub.DEBIAN_SUITE}/main/binary-{ub.ARCH}/Packages.xz",
        os.path.join(cache_dir, "Packages.xz"),
    )
    pkgs = ub.parse_packages_index(pkg_index_path)

    kernel_pkg_name = ub.resolve_kernel_pkg(pkgs)
    tool_pkgs = [
        "kexec-tools", "mdadm", "gdisk", "e2fsprogs", "cryptsetup-bin",
        "util-linux", "mount", "dmsetup", "lvm2", "dmeventd", "btrfs-progs",
        "smartmontools", "nvme-cli", "exfatprogs", "ntfs-3g",
        "fio", "hdparm", "sdparm", "ledmon", "rsync",
        "samba", "samba-common-bin",
        "nfs-kernel-server", "rpcbind", "nfs-common",
        "openssh-server", "openssh-sftp-server", "openssh-client",
        "acl", "libtirpc-common", "netbase",
        "iproute2", "ethtool", "nftables", "snmpd", "sudo", "bash", "ncurses-base", "libpam-modules", "libpam-modules-bin",
        "htop", "nano", "atop", "mc", "mc-data", "screen",
        "pci.ids", "usb.ids", "pciutils", "usbutils", "ca-certificates", "tzdata",
        "lm-sensors", "ipmitool",
        "vainfo", "clinfo", "ocl-icd-libopencl1", "i965-va-driver", "intel-media-va-driver", "intel-gpu-tools",
        "containerd", "runc", "tini", "docker.io", "docker-cli", "docker-compose", "iptables",
        "qemu-system-x86", "qemu-system-common", "qemu-system-data", "qemu-utils",
        "ovmf", "seabios", "ipxe-qemu", "swtpm", "swtpm-libs", "swtpm-tools", "gnutls-bin",
        "virtiofsd", "zstd", "lzop",
    ]
    lib_pkgs = ub.resolve_lib_packages(pkgs, tool_pkgs)
    for extra_pkg in ["libtirpc-common", "netbase", "ncurses-base", "mc-data", "pci.ids", "usb.ids", "ca-certificates", "tzdata", "libsensors-config", "freeipmi-common"]:
        if extra_pkg in pkgs and extra_pkg not in lib_pkgs:
            lib_pkgs.append(extra_pkg)
    needed_pkgs = [kernel_pkg_name, "busybox-static"] + [
        p for p in lib_pkgs if p not in {kernel_pkg_name, "busybox-static"}
    ]

    extracted = {}
    for pname in needed_pkgs:
        meta = pkgs[pname]
        deb_dest = os.path.join(cache_dir, os.path.basename(meta["Filename"]))
        ub.fetch_file(f"{ub.DEBIAN_MIRROR}/{meta['Filename']}", deb_dest, expected_sha256=meta["SHA256"])
        ext_dir = os.path.join(cache_dir, "extracted", pname)
        if not os.path.exists(ext_dir):
            ub.extract_deb(deb_dest, ext_dir)
        extracted[pname] = ext_dir

    bb_src = ub.find_pkg_binary(extracted["busybox-static"], ["busybox"])
    kernel_ext = extracted[kernel_pkg_name]

    with tempfile.TemporaryDirectory() as tmpdir:
        # 1. Build Stage 0 OS initrd.img (mounts md0/slot/rootfs.squashfs + tmpfs OverlayFS -> switch_root).
        initrd_root = os.path.join(tmpdir, "os_initrd")
        for d in [
            "bin", "sbin", "usr/bin", "usr/sbin", "etc", "proc", "sys", "dev", "run",
            "mnt/md0", "mnt/squash", "mnt/overlay", "newroot",
            "lib/x86_64-linux-gnu", "usr/lib/x86_64-linux-gnu", "lib64", "usr/lib64",
        ]:
            os.makedirs(os.path.join(initrd_root, d), exist_ok=True)

        install_busybox(bb_src, initrd_root, [
            "sh", "ash", "mount", "umount", "mkdir", "cat", "cp", "ls", "grep",
            "awk", "test", "[", "sleep", "echo", "insmod", "switch_root", "poweroff", "reboot",
        ])

        initrd_tools = [
            ("mdadm", ["mdadm"], "mdadm"),
            ("mount", ["losetup"], "losetup"),
        ]
        for pkg_key, cands, dst_name in initrd_tools:
            src_bin = ub.find_pkg_binary(extracted[pkg_key], cands)
            dst_bin = os.path.join(initrd_root, "sbin", dst_name)
            shutil.copy2(src_bin, dst_bin)
            os.chmod(dst_bin, 0o755)

        initrd_lib_pkgs = ub.resolve_lib_packages(pkgs, ["mdadm", "mount"])
        copy_pkg_libs(extracted, initrd_lib_pkgs, {"mdadm", "mount"}, initrd_root)
        ub.verify_initrd_elf_deps(initrd_root)

        kver, all_mods = ub.collect_modules_and_deps(kernel_ext, initrd_root)
        vmlinuz_src = os.path.join(kernel_ext, "boot", f"vmlinuz-{kver}")
        initrd_insmod = "\n".join(f"insmod /lib/modules/{m} >/dev/null 2>&1 || true" for m in all_mods)

        with open(os.path.join(initrd_root, "init"), "w", encoding="utf-8") as f:
            f.write(f"""#!/bin/sh
export PATH=/bin:/sbin:/usr/bin:/usr/sbin
mount -t proc proc /proc
mount -t sysfs sysfs /sys
mount -t devtmpfs devtmpfs /dev
mkdir -p /mnt/md0 /mnt/squash /mnt/overlay /newroot /run

{initrd_insmod}

SLOT="slot-a"
SYS_UUID=""
for arg in $(cat /proc/cmdline); do
  case "$arg" in
    puqnas.slot=*) SLOT="${{arg#puqnas.slot=}}" ;;
    puqnas.sys_uuid=*) SYS_UUID="${{arg#puqnas.sys_uuid=}}" ;;
  esac
done

echo "[PUQ-NAS OS Initrd] Mounting slot=$SLOT uuid=$SYS_UUID..."
sleep 2

assemble_md0_resilient() {{
  ALLOW_DEGRADED="${{1:-0}}"

  BEST_EV=""
  BEST_RD=""
  CANDS=""
  for p in /dev/sd*[0-9] /dev/vd*[0-9] /dev/nvme*p[0-9]; do
    [ -b "$p" ] || continue
    meta=$(mdadm --examine "$p" 2>/dev/null | awk '
      /^[ \\t]*Array UUID[ \\t]*:/ {{ sub(/^[ \\t]*Array UUID[ \\t]*:[ \\t]*/, ""); sub(/[ \\t].*$/, ""); u=$0 }}
      /^[ \\t]*Raid Devices[ \\t]*:/ {{ sub(/^[ \\t]*Raid Devices[ \\t]*:[ \\t]*/, ""); sub(/[^0-9].*$/, ""); rd=$0 }}
      /^[ \\t]*Events[ \\t]*:/ {{ sub(/^[ \\t]*Events[ \\t]*:[ \\t]*/, ""); sub(/[^0-9].*$/, ""); ev=$0 }}
      END {{ if (u != "" && rd+0 > 0) print u, rd+0, ev+0 }}
    ')
    [ -n "$meta" ] || continue
    set -- $meta
    u="$1"; rd="$2"; ev="$3"
    [ "$u" = "$SYS_UUID" ] || continue
    CANDS="$CANDS $p:$rd:$ev"
    if [ -z "$BEST_EV" ] || [ "$ev" -gt "$BEST_EV" ] || {{ [ "$ev" -eq "$BEST_EV" ] && [ "$rd" -gt "$BEST_RD" ]; }}; then
      BEST_EV="$ev"
      BEST_RD="$rd"
    fi
  done

  if [ -n "$BEST_EV" ]; then
    BEST_PARTS=""
    BEST_COUNT=0
    for entry in $CANDS; do
      p="${{entry%%:*}}"
      rest="${{entry#*:}}"
      rd="${{rest%%:*}}"
      ev="${{rest#*:}}"
      if [ "$rd" = "$BEST_RD" ] && [ "$ev" = "$BEST_EV" ]; then
        BEST_PARTS="$BEST_PARTS $p"
        BEST_COUNT=$((BEST_COUNT + 1))
      fi
    done

    if [ -n "$BEST_PARTS" ]; then
      if [ "$ALLOW_DEGRADED" != "1" ] && [ "$BEST_COUNT" -lt "$BEST_RD" ]; then
        echo "[PUQ-NAS OS Initrd] Waiting for md0 RAID members ($BEST_COUNT/$BEST_RD)..."
        return 1
      fi
      echo "[PUQ-NAS OS Initrd] Assembling md0 from:$BEST_PARTS ($BEST_COUNT/$BEST_RD, events=$BEST_EV)"
      mdadm --stop /dev/md0 >/dev/null 2>&1 || true
      if mdadm --assemble /dev/md0 --run $BEST_PARTS >/dev/null 2>&1; then
        return 0
      fi
      if [ "$ALLOW_DEGRADED" = "1" ]; then
        mdadm --assemble /dev/md0 --force --run $BEST_PARTS
        return $?
      fi
      return 1
    fi
  fi

  if [ "$ALLOW_DEGRADED" = "1" ]; then
    mdadm --assemble /dev/md0 --uuid="$SYS_UUID" --run >/dev/null 2>&1
    return $?
  fi

  if mdadm --assemble /dev/md0 --uuid="$SYS_UUID" >/dev/null 2>&1; then
    return 0
  fi
  mdadm --stop /dev/md0 >/dev/null 2>&1 || true
  return 1
}}

ASSEMBLED=0
for _try in 1 2 3 4 5 6 7 8 9 10 11 12 13 14 15 16 17 18 19 20; do
  if [ -n "$SYS_UUID" ]; then
    ALLOW_DEGRADED=0
    [ "$_try" -eq 20 ] && ALLOW_DEGRADED=1
    assemble_md0_resilient "$ALLOW_DEGRADED" && ASSEMBLED=1 && break
  fi
  sleep 1
done
if [ "$ASSEMBLED" -ne 1 ]; then
  echo "[PUQ-NAS OS Initrd] ERROR: failed to assemble md0 ($SYS_UUID)"
  while true; do
  if [ -c /dev/tty1 ]; then
    /bin/sh </dev/tty1 >/dev/tty1 2>&1
  else
    /bin/sh </dev/console >/dev/console 2>&1
  fi
  sleep 2
done
fi

mount -o ro -t ext4 /dev/md0 /mnt/md0 || {{
  echo "[PUQ-NAS OS Initrd] Replaying ext4 journal on /dev/md0..."
  mdadm --readwrite /dev/md0 >/dev/null 2>&1 || true
  if mount -o rw -t ext4 /dev/md0 /mnt/md0 >/dev/null 2>&1; then
    sync
    umount /mnt/md0 >/dev/null 2>&1 || true
  fi
  mount -o ro -t ext4 /dev/md0 /mnt/md0 || mount -o ro,noload -t ext4 /dev/md0 /mnt/md0 || {{ echo "Failed to mount md0"; while true; do
  if [ -c /dev/tty1 ]; then
    /bin/sh </dev/tty1 >/dev/tty1 2>&1
  else
    /bin/sh </dev/console >/dev/console 2>&1
  fi
  sleep 2
done; }}
}}

SQFS="/mnt/md0/${{SLOT}}/rootfs.squashfs"
LDEV=$(losetup -f)
losetup -r "$LDEV" "$SQFS" || {{ echo "Failed to attach SquashFS loop"; while true; do
  if [ -c /dev/tty1 ]; then
    /bin/sh </dev/tty1 >/dev/tty1 2>&1
  else
    /bin/sh </dev/console >/dev/console 2>&1
  fi
  sleep 2
done; }}
mount -o ro -t squashfs "$LDEV" /mnt/squash || {{ echo "Failed to mount SquashFS"; while true; do
  if [ -c /dev/tty1 ]; then
    /bin/sh </dev/tty1 >/dev/tty1 2>&1
  else
    /bin/sh </dev/console >/dev/console 2>&1
  fi
  sleep 2
done; }}

mount -t tmpfs -o size=512m,mode=0755 tmpfs /mnt/overlay
mkdir -p /mnt/overlay/upper /mnt/overlay/work
mount -t overlay overlay -o lowerdir=/mnt/squash,upperdir=/mnt/overlay/upper,workdir=/mnt/overlay/work,index=on,nfs_export=on /newroot || mount -t overlay overlay -o lowerdir=/mnt/squash,upperdir=/mnt/overlay/upper,workdir=/mnt/overlay/work /newroot || {{
  echo "Failed to mount OverlayFS"
  while true; do
  if [ -c /dev/tty1 ]; then
    /bin/sh </dev/tty1 >/dev/tty1 2>&1
  else
    /bin/sh </dev/console >/dev/console 2>&1
  fi
  sleep 2
done
}}

mkdir -p /newroot/mnt/md0 /newroot/mnt/vault /newroot/proc /newroot/sys /newroot/dev /newroot/run /newroot/tmp
mount --move /mnt/md0 /newroot/mnt/md0
mount --move /proc /newroot/proc
mount --move /sys /newroot/sys
mount --move /dev /newroot/dev

exec switch_root /newroot /sbin/init
""")
        os.chmod(os.path.join(initrd_root, "init"), 0o755)

        cpio_raw = ub.build_cpio_newc(initrd_root)
        initrd_path = os.path.join(tmpdir, "initrd.img")
        with gzip.open(initrd_path, "wb", compresslevel=6) as gz:
            gz.write(cpio_raw)

        # 2. Build Read-Only rootfs.squashfs (zstd).
        root_dir = os.path.join(tmpdir, "rootfs")
        for sub in [
            "bin", "sbin", "usr/bin", "usr/sbin", "usr/local/bin", "usr/libexec/puqnas", "usr/libexec/samba", "usr/libexec/sudo", "usr/libexec/docker/cli-plugins", "usr/lib/openssh",
            "usr/share/puqnas/seed-apps/hello-puq-app/locales", "usr/share/puqnas/seed-apps/hello-puq-app/assets",
            "usr/share/puqnas/seed-apps/puq-cloud-workspace/locales", "usr/share/puqnas/seed-apps/puq-cloud-workspace/assets",
            "usr/share/puqnas/seed-apps/puq-notes-stack/locales", "usr/share/puqnas/seed-apps/puq-notes-stack/assets",
            "usr/share/puqnas/seed-apps/puq-port-probe/locales", "usr/share/puqnas/seed-apps/puq-port-probe/assets",
            "usr/share/puqnas/seed-apps/puq-nas-app-backup-center/locales", "usr/share/puqnas/seed-apps/puq-nas-app-backup-center/assets",
            "usr/share/puqnas/vm-boot", "usr/share/puqnas/ovmf", "usr/share/OVMF",
            "usr/share/qemu", "usr/share/seabios", "usr/share/ipxe", "usr/libexec/qemu",
            "etc", "etc/lvm", "etc/samba", "etc/security", "etc/sudoers.d", "etc/pam.d", "etc/puqnas/services.d", "etc/bash_completion.d", "export",
            "proc", "sys", "dev", "run", "run/sshd", "run/rpcbind", "run/puqnas/sockets", "run/puqnas/ssh", "run/puqnas/snmp", "run/puqnas/apps", "run/puqnas/docker", "run/puqnas/vm", "tmp", "var/log", "var/log/puqnas", "var/log/puqnas/apps", "var/lib/snmp",
            "var/lib/nfs/v4recovery", "var/lib/nfs/sm", "var/lib/nfs/sm.bak",
            "mnt/md0", "mnt/vault", "mnt/volumes", "mnt/foreign", "mnt/external",
            "lib", "lib/x86_64-linux-gnu", "usr/lib/x86_64-linux-gnu", "usr/lib/x86_64-linux-gnu/security", "usr/share", "lib64", "usr/lib64",
        ]:
            os.makedirs(os.path.join(root_dir, sub), exist_ok=True)
        os.symlink("/run", os.path.join(root_dir, "var", "run"))

        install_busybox(bb_src, root_dir, [
            "sh", "ash", "mkdir", "rmdir", "cat", "cp", "ls", "grep", "egrep", "fgrep", "awk",
            "sed", "sleep", "echo", "udhcpc", "uname",
            "dmesg", "insmod", "lsmod", "ps", "df", "du", "head", "tail", "tr", "cut",
            "sort", "uniq", "wc", "printf", "test", "[", "chmod", "chown", "chgrp", "ln", "rm", "mv", "touch", "hostname",
            "clear", "whoami", "who", "id", "groups", "env", "top", "free", "vi", "less", "more", "which", "find", "xargs",
            "pwd", "w", "uptime", "date", "ping", "netstat", "kill", "killall", "pidof",
            "stat", "readlink", "realpath", "basename", "dirname", "tee", "tar", "gzip", "gunzip", "unzip",
            "ar", "xz", "unxz", "zcat", "rmmod", "modprobe", "depmod", "mknod",
            "md5sum", "sha256sum", "watch", "nproc", "tty", "stty", "reset", "dd", "diff", "mktemp", "timeout",
        ])

        shutil.copy2(puqnasd_bin, os.path.join(root_dir, "usr/local/bin/puqnasd"))
        os.chmod(os.path.join(root_dir, "usr/local/bin/puqnasd"), 0o755)
        for name, src in [
            ("puqnas-system", puqnas_system_bin),
            ("puqnas-gateway", puqnas_gateway_bin),
            ("puqnas-storage", puqnas_storage_bin),
            ("puqnas-jobs", puqnas_jobs_bin),
            ("puqnas-monitor", puqnas_monitor_bin),
            ("puqnas-apps", puqnas_apps_bin),
            ("puqnas-vm", puqnas_vm_bin),
        ]:
            dst = os.path.join(root_dir, "usr/libexec/puqnas", name)
            shutil.copy2(src, dst)
            os.chmod(dst, 0o755)
        for alias in ("puqnas-storage-maint", "puqnas-files", "puqnas-logs"):
            os.symlink("puqnas-storage", os.path.join(root_dir, "usr/libexec/puqnas", alias))
        shutil.copy2(puqctl_bin, os.path.join(root_dir, "usr/local/bin/puqctl"))
        os.chmod(os.path.join(root_dir, "usr/local/bin/puqctl"), 0o755)
        comp_out = subprocess.check_output([puqctl_bin, "completion", "bash"], text=True)
        with open(os.path.join(root_dir, "etc/bash_completion.d/puqctl"), "w", encoding="utf-8") as cf:
            cf.write(comp_out)
        seed_bin_dst = os.path.join(root_dir, "usr/libexec/puqnas/puqnas-seed-app")
        shutil.copy2(puqnas_hello_app_bin, seed_bin_dst)
        os.chmod(seed_bin_dst, 0o755)
        for seed_name in ("hello-puq-app", "puq-cloud-workspace", "puq-notes-stack", "puq-port-probe", "puq-nas-app-backup-center"):
            seed_src_dir = os.path.join(repo_root, "internal", "apps", "testdata", "seed-apps", seed_name)
            seed_dst_dir = os.path.join(root_dir, "usr/share/puqnas/seed-apps", seed_name)
            for rel_seed in ("puq-app.json", "compose.json", "locales/en.json", "assets/icon.svg", "assets/app-icon.svg", "assets/admin-icon.svg", "assets/restore-icon.svg", "assets/tray-idle.svg", "assets/tray-running.svg", "assets/tray-warning.svg", "assets/tray-error.svg"):
                src_f = os.path.join(seed_src_dir, rel_seed)
                if os.path.isfile(src_f):
                    shutil.copy2(src_f, os.path.join(seed_dst_dir, rel_seed))
        shutil.copy2(puqnas_usb_bin, os.path.join(root_dir, "usr/local/bin/puqnas-usb"))
        os.chmod(os.path.join(root_dir, "usr/local/bin/puqnas-usb"), 0o755)
        for pwr_cmd in ("reboot", "poweroff", "halt", "shutdown"):
            os.symlink("/usr/libexec/puqnas/puqnas-system", os.path.join(root_dir, "sbin", pwr_cmd))
        for pwr_cmd in ("reboot", "poweroff"):
            os.symlink("/usr/libexec/puqnas/puqnas-system", os.path.join(root_dir, "bin", pwr_cmd))

        service_manifests = [
            (
                "01-system.json",
                {
                    "id": "system",
                    "name": "System & Vault Service",
                    "description": "Stage 1/2 LUKS2 vault unlock, auth sessions, A/B updates, and host power",
                    "binary": "/usr/libexec/puqnas/puqnas-system",
                    "stage": 1,
                    "startup_priority": 10,
                    "critical": True,
                    "depends_on": [],
                    "socket_path": "/run/puqnas/sockets/system.sock",
                    "health_url": "http://unix/healthz",
                    "restart_policy": "always",
                    "enabled": True,
                    "nice": -5,
                    "io_class": "best-effort",
                    "io_priority": 1,
                    "oom_score_adj": -700,
                },
            ),
            (
                "02-gateway.json",
                {
                    "id": "gateway",
                    "name": "Web Gateway & Event Hub",
                    "description": "Public HTTPS ingress, CLI SO_PEERCRED socket, Vue SPA assets, and SSE event hub",
                    "binary": "/usr/libexec/puqnas/puqnas-gateway",
                    "stage": 1,
                    "startup_priority": 20,
                    "critical": True,
                    "depends_on": ["system"],
                    "socket_path": "/run/puqnas/sockets/gateway.sock",
                    "health_url": "http://unix/healthz",
                    "restart_policy": "always",
                    "enabled": True,
                    "nice": -2,
                    "io_class": "best-effort",
                    "io_priority": 2,
                    "oom_score_adj": -500,
                },
            ),
            (
                "03-storage.json",
                {
                    "id": "storage",
                    "name": "Storage Core",
                    "description": "Stage 2 disk, RAID, LVM/LUKS2/Btrfs pools, SSD cache, hot spares, shared folders, and SMB/NFS/SFTP",
                    "binary": "/usr/libexec/puqnas/puqnas-storage",
                    "args": ["-role", "core"],
                    "stage": 2,
                    "startup_priority": 10,
                    "critical": True,
                    "depends_on": ["system", "gateway"],
                    "socket_path": "/run/puqnas/sockets/storage.sock",
                    "health_url": "http://unix/healthz",
                    "restart_policy": "always",
                    "enabled": True,
                    "nice": -5,
                    "io_class": "best-effort",
                    "io_priority": 0,
                    "oom_score_adj": -500,
                },
            ),
            (
                "09-logs.json",
                {
                    "id": "logs",
                    "name": "Log Center",
                    "description": "Autonomous OS, file services, applications, and Docker log ingestion and rotation",
                    "binary": "/usr/libexec/puqnas/puqnas-logs",
                    "args": ["-role", "logs"],
                    "stage": 2,
                    "startup_priority": 20,
                    "critical": False,
                    "depends_on": ["system", "gateway", "storage"],
                    "socket_path": "/run/puqnas/sockets/logs.sock",
                    "health_url": "http://unix/healthz",
                    "restart_policy": "always",
                    "enabled": True,
                    "nice": 0,
                    "io_class": "best-effort",
                    "io_priority": 4,
                    "oom_score_adj": -200,
                },
            ),
            (
                "04-jobs.json",
                {
                    "id": "jobs",
                    "name": "Job Queue Service",
                    "description": "Prioritized background task queue, Task Scheduler, per-target locking, progress, and cancellation",
                    "binary": "/usr/libexec/puqnas/puqnas-jobs",
                    "stage": 2,
                    "startup_priority": 30,
                    "critical": False,
                    "depends_on": ["system", "gateway", "storage"],
                    "socket_path": "/run/puqnas/sockets/jobs.sock",
                    "health_url": "http://unix/healthz",
                    "restart_policy": "always",
                    "enabled": True,
                    "nice": 0,
                    "io_class": "best-effort",
                    "io_priority": 4,
                    "oom_score_adj": 0,
                },
            ),
            (
                "05-monitor.json",
                {
                    "id": "monitor",
                    "name": "Automation & Monitoring Service",
                    "description": "Periodic storage reconciliation, health alerts, and debounced auto-replacement triggers",
                    "binary": "/usr/libexec/puqnas/puqnas-monitor",
                    "stage": 2,
                    "startup_priority": 35,
                    "critical": False,
                    "depends_on": ["system", "gateway", "storage", "jobs"],
                    "socket_path": "/run/puqnas/sockets/monitor.sock",
                    "health_url": "http://unix/healthz",
                    "restart_policy": "always",
                    "enabled": True,
                    "nice": 2,
                    "io_class": "best-effort",
                    "io_priority": 5,
                    "oom_score_adj": 0,
                },
            ),
            (
                "08-files.json",
                {
                    "id": "files",
                    "name": "Files & Discovery",
                    "description": "File Manager, embedded FTP/FTPS server, mDNS, WS-Discovery, and external USB drives",
                    "binary": "/usr/libexec/puqnas/puqnas-files",
                    "args": ["-role", "files"],
                    "stage": 2,
                    "startup_priority": 40,
                    "critical": False,
                    "depends_on": ["system", "gateway", "storage"],
                    "socket_path": "/run/puqnas/sockets/files.sock",
                    "health_url": "http://unix/healthz",
                    "restart_policy": "always",
                    "enabled": True,
                    "nice": 5,
                    "io_class": "best-effort",
                    "io_priority": 5,
                    "oom_score_adj": 100,
                },
            ),
            (
                "06-apps.json",
                {
                    "id": "apps",
                    "name": "Apps & Docker Service",
                    "description": "Stage 2 docker.io engine, PUQ Apps runtime, UDS IPC, and reverse proxy",
                    "binary": "/usr/libexec/puqnas/puqnas-apps",
                    "stage": 2,
                    "startup_priority": 45,
                    "critical": False,
                    "depends_on": ["system", "gateway", "storage", "jobs"],
                    "socket_path": "/run/puqnas/sockets/apps.sock",
                    "health_url": "http://unix/healthz",
                    "restart_policy": "always",
                    "enabled": True,
                    "nice": 0,
                    "io_class": "best-effort",
                    "io_priority": 2,
                    "oom_score_adj": 200,
                },
            ),
            (
                "07-storage-maint.json",
                {
                    "id": "storage-maint",
                    "name": "Storage Maintenance",
                    "description": "Low-priority scrub, defrag, balance, dedup/wipe child workers, benchmarks, and storage locations",
                    "binary": "/usr/libexec/puqnas/puqnas-storage-maint",
                    "args": ["-role", "maint"],
                    "stage": 2,
                    "startup_priority": 90,
                    "critical": False,
                    "depends_on": ["system", "gateway", "storage"],
                    "socket_path": "/run/puqnas/sockets/storage-maint.sock",
                    "health_url": "http://unix/healthz",
                    "restart_policy": "always",
                    "enabled": True,
                    "nice": 10,
                    "io_class": "idle",
                    "io_priority": 7,
                    "oom_score_adj": 500,
                },
            ),
            (
                "10-vm.json",
                {
                    "id": "vm",
                    "name": "Virtual Machine Manager",
                    "description": "Stage 2 KVM/QEMU hypervisor, virtual switches, snapshots, backups, Cloud-Init, and VM firewall",
                    "binary": "/usr/libexec/puqnas/puqnas-vm",
                    "stage": 2,
                    "startup_priority": 50,
                    "critical": False,
                    "depends_on": ["system", "gateway", "storage", "jobs"],
                    "socket_path": "/run/puqnas/sockets/vm.sock",
                    "health_url": "http://unix/healthz",
                    "restart_policy": "always",
                    "enabled": True,
                    "memlock_unlimited": True,
                    "nice": -2,
                    "io_class": "best-effort",
                    "io_priority": 2,
                    "oom_score_adj": -300,
                },
            ),
        ]
        for fname, manifest in service_manifests:
            with open(os.path.join(root_dir, "etc/puqnas/services.d", fname), "w", encoding="utf-8") as mf:
                json.dump(manifest, mf, indent=2)
                mf.write("\n")

        runtime_tools = [
            ("kexec-tools", ["kexec"], "kexec"),
            ("mdadm", ["mdadm"], "mdadm"),
            ("gdisk", ["sgdisk"], "sgdisk"),
            ("e2fsprogs", ["mke2fs"], "mke2fs"),
            ("cryptsetup-bin", ["cryptsetup"], "cryptsetup"),
            ("util-linux", ["wipefs"], "wipefs"),
            ("util-linux", ["blockdev"], "blockdev"),
            ("util-linux", ["mkswap"], "mkswap"),
            ("mount", ["losetup"], "losetup"),
            ("mount", ["swapon"], "swapon"),
            ("mount", ["swapoff"], "swapoff"),
            ("dmsetup", ["dmsetup"], "dmsetup"),
            ("lvm2", ["lvm"], "lvm"),
            ("btrfs-progs", ["btrfs"], "btrfs"),
            ("btrfs-progs", ["mkfs.btrfs"], "mkfs.btrfs"),
            ("smartmontools", ["smartctl"], "smartctl"),
            ("util-linux", ["partx"], "partx"),
            ("util-linux", ["blkid"], "blkid"),
            ("util-linux", ["fstrim"], "fstrim"),
            ("nvme-cli", ["nvme"], "nvme"),
            ("fio", ["fio"], "fio"),
            ("hdparm", ["hdparm"], "hdparm"),
            ("sdparm", ["sdparm"], "sdparm"),
            ("rsync", ["rsync"], "rsync"),
            ("ledmon", ["ledctl"], "ledctl"),
            ("nfs-kernel-server", ["exportfs"], "exportfs"),
            ("nfs-kernel-server", ["rpc.nfsd"], "rpc.nfsd"),
            ("nfs-kernel-server", ["rpc.mountd"], "rpc.mountd"),
            ("nfs-common", ["rpc.statd"], "rpc.statd"),
            ("nfs-common", ["mount.nfs"], "mount.nfs"),
            ("nfs-common", ["showmount"], "showmount"),
            ("rpcbind", ["rpcbind"], "rpcbind"),
            ("iproute2", ["ip"], "ip"),
            ("iproute2", ["bridge"], "bridge"),
            ("iproute2", ["tc"], "tc"),
            ("nftables", ["nft"], "nft"),
        ]
        for pkg_key, cands, dst_name in runtime_tools:
            src_bin = ub.find_pkg_binary(extracted[pkg_key], cands)
            dst_bin = os.path.join(root_dir, "sbin", dst_name)
            shutil.copy2(src_bin, dst_bin)
            os.chmod(dst_bin, 0o755)
        bash_src = ub.find_pkg_binary(extracted["bash"], ["bash"])
        bash_dst = os.path.join(root_dir, "bin", "bash")
        shutil.copy2(bash_src, bash_dst)
        os.chmod(bash_dst, 0o755)
        for util_name in ("mount", "umount"):
            util_src = ub.find_pkg_binary(extracted["mount"], [util_name])
            util_dst = os.path.join(root_dir, "bin", util_name)
            shutil.copy2(util_src, util_dst)
            os.chmod(util_dst, 0o755)
        terminfo_src = os.path.join(extracted["ncurses-base"], "lib", "terminfo")
        if not os.path.isdir(terminfo_src):
            terminfo_src = os.path.join(extracted["ncurses-base"], "usr", "share", "terminfo")
        if os.path.isdir(terminfo_src):
            shutil.copytree(terminfo_src, os.path.join(root_dir, "usr", "share", "terminfo"), symlinks=True, dirs_exist_ok=True)
            lib_ti = os.path.join(root_dir, "lib", "terminfo")
            if not os.path.exists(lib_ti) and not os.path.islink(lib_ti):
                os.symlink("/usr/share/terminfo", lib_ti)
        zoneinfo_src = os.path.join(extracted.get("tzdata", ""), "usr", "share", "zoneinfo")
        if os.path.isdir(zoneinfo_src):
            shutil.copytree(zoneinfo_src, os.path.join(root_dir, "usr", "share", "zoneinfo"), symlinks=True, dirs_exist_ok=True)
        localtime_dst = os.path.join(root_dir, "etc", "localtime")
        if not os.path.exists(localtime_dst) and not os.path.islink(localtime_dst):
            os.symlink("/usr/share/zoneinfo/Etc/UTC", localtime_dst)
        tz_dst = os.path.join(root_dir, "etc", "timezone")
        if not os.path.exists(tz_dst):
            with open(tz_dst, "w", encoding="utf-8") as f:
                f.write("UTC\n")

        usr_runtime_tools = [
            ("samba", ["smbd"], "usr/sbin/smbd"),
            ("samba-common-bin", ["testparm"], "usr/bin/testparm"),
            ("samba-common-bin", ["smbpasswd"], "usr/bin/smbpasswd"),
            ("openssh-server", ["sshd"], "usr/sbin/sshd"),
            ("openssh-client", ["ssh-keygen"], "usr/bin/ssh-keygen"),
            ("snmpd", ["snmpd"], "usr/sbin/snmpd"),
            ("sudo", ["sudo"], "usr/bin/sudo"),
            ("libpam-modules-bin", ["unix_chkpwd"], "usr/sbin/unix_chkpwd"),
            ("acl", ["setfacl"], "usr/bin/setfacl"),
            ("acl", ["getfacl"], "usr/bin/getfacl"),
            ("e2fsprogs", ["chattr"], "usr/bin/chattr"),
            ("e2fsprogs", ["lsattr"], "usr/bin/lsattr"),
            ("ethtool", ["ethtool"], "usr/sbin/ethtool"),
            ("htop", ["htop"], "usr/bin/htop"),
            ("nano", ["nano"], "usr/bin/nano"),
            ("atop", ["atop"], "usr/bin/atop"),
            ("mc", ["mc"], "usr/bin/mc"),
            ("screen", ["screen"], "usr/bin/screen"),
            ("pciutils", ["lspci"], "usr/bin/lspci"),
            ("usbutils", ["lsusb"], "usr/bin/lsusb"),
            ("vainfo", ["vainfo"], "usr/bin/vainfo"),
            ("clinfo", ["clinfo"], "usr/bin/clinfo"),
            ("intel-gpu-tools", ["intel_gpu_top"], "usr/bin/intel_gpu_top"),
            ("containerd", ["containerd"], "usr/bin/containerd"),
            ("containerd", ["containerd-shim-runc-v2"], "usr/bin/containerd-shim-runc-v2"),
            ("runc", ["runc"], "usr/sbin/runc"),
            ("tini", ["tini-static", "tini"], "usr/bin/docker-init"),
            ("docker.io", ["dockerd"], "usr/bin/dockerd"),
            ("docker.io", ["docker-proxy"], "usr/bin/docker-proxy"),
            ("docker-cli", ["docker"], "usr/bin/docker"),
            ("iptables", ["xtables-nft-multi"], "usr/sbin/xtables-nft-multi"),
            ("qemu-system-x86", ["qemu-system-x86_64"], "usr/bin/qemu-system-x86_64"),
            ("qemu-utils", ["qemu-img"], "usr/bin/qemu-img"),
            ("qemu-utils", ["qemu-nbd"], "usr/bin/qemu-nbd"),
            ("qemu-utils", ["qemu-io"], "usr/bin/qemu-io"),
            ("swtpm", ["swtpm"], "usr/bin/swtpm"),
            ("swtpm-tools", ["swtpm_setup"], "usr/bin/swtpm_setup"),
            ("swtpm-tools", ["swtpm_ioctl"], "usr/bin/swtpm_ioctl"),
            ("swtpm-tools", ["swtpm_cert"], "usr/bin/swtpm_cert"),
            ("gnutls-bin", ["certtool"], "usr/bin/certtool"),
            ("zstd", ["zstd"], "usr/bin/zstd"),
            ("lzop", ["lzop"], "usr/bin/lzop"),
            ("lm-sensors", ["sensors"], "usr/bin/sensors"),
            ("ipmitool", ["ipmitool"], "usr/bin/ipmitool"),
        ]
        for pkg_key, cands, dst_rel in usr_runtime_tools:
            src_bin = ub.find_pkg_binary(extracted[pkg_key], cands)
            dst_bin = os.path.join(root_dir, dst_rel)
            shutil.copy2(src_bin, dst_bin)
            os.chmod(dst_bin, 0o4755 if dst_rel in ("usr/bin/sudo", "usr/sbin/unix_chkpwd") else 0o755)
        os.symlink("/usr/sbin/runc", os.path.join(root_dir, "usr/bin/runc"))
        os.symlink("docker-init", os.path.join(root_dir, "usr/bin/tini"))
        dc_cands = [
            os.path.join(extracted["docker-compose"], "usr/libexec/docker/cli-plugins/docker-compose"),
            os.path.join(extracted["docker-compose"], "usr/bin/docker-compose"),
        ]
        dc_src = next((p for p in dc_cands if os.path.isfile(p)), "")
        if not dc_src:
            raise RuntimeError("Could not locate docker-compose binary in docker-compose package")
        dc_dst = os.path.join(root_dir, "usr/libexec/docker/cli-plugins/docker-compose")
        shutil.copy2(dc_src, dc_dst)
        os.chmod(dc_dst, 0o755)
        os.symlink("/usr/libexec/docker/cli-plugins/docker-compose", os.path.join(root_dir, "usr/bin/docker-compose"))
        for ipt_name in ("iptables", "iptables-save", "iptables-restore", "ip6tables", "ip6tables-save", "ip6tables-restore"):
            os.symlink("/usr/sbin/xtables-nft-multi", os.path.join(root_dir, "usr/sbin", ipt_name))
            sbin_link = os.path.join(root_dir, "sbin", ipt_name)
            if not os.path.exists(sbin_link) and not os.path.islink(sbin_link):
                os.symlink("/usr/sbin/xtables-nft-multi", sbin_link)
        for vfs_cand in (
            os.path.join(extracted["virtiofsd"], "usr/libexec/virtiofsd"),
            os.path.join(extracted["virtiofsd"], "usr/lib/qemu/virtiofsd"),
        ):
            if os.path.isfile(vfs_cand):
                os.makedirs(os.path.join(root_dir, "usr/libexec"), exist_ok=True)
                shutil.copy2(vfs_cand, os.path.join(root_dir, "usr/libexec/virtiofsd"))
                os.chmod(os.path.join(root_dir, "usr/libexec/virtiofsd"), 0o755)
                break
        for share_pkg, share_rel in (
            ("qemu-system-data", "usr/share/qemu"),
            ("qemu-system-common", "usr/share/qemu"),
            ("qemu-system-common", "usr/lib/x86_64-linux-gnu/qemu"),
            ("seabios", "usr/share/seabios"),
            ("ipxe-qemu", "usr/share/ipxe"),
            ("ipxe-qemu", "usr/share/qemu"),
            ("ovmf", "usr/share/qemu"),
        ):
            src_sh = os.path.join(extracted[share_pkg], share_rel)
            if os.path.isdir(src_sh):
                shutil.copytree(src_sh, os.path.join(root_dir, share_rel), symlinks=True, dirs_exist_ok=True)
        for etc_cfg in ("etc/swtpm_setup.conf", "etc/swtpm-localca.conf", "etc/swtpm-localca.options"):
            src_cfg = os.path.join(extracted["swtpm-tools"], etc_cfg)
            if os.path.isfile(src_cfg):
                shutil.copy2(src_cfg, os.path.join(root_dir, etc_cfg))
        for fd_path in glob.glob(os.path.join(extracted["ovmf"], "**", "OVMF_*.fd"), recursive=True):
            shutil.copy2(fd_path, os.path.join(root_dir, "usr/share/OVMF", os.path.basename(fd_path)))
        boot_assets_dir = os.path.join(repo_root, "docs", "branding-logo-pack", "05-kvm-hypervisor-boot")
        if os.path.isdir(boot_assets_dir):
            for fn in sorted(os.listdir(boot_assets_dir)):
                src_a = os.path.join(boot_assets_dir, fn)
                if os.path.isfile(src_a):
                    shutil.copy2(src_a, os.path.join(root_dir, "usr/share/puqnas/vm-boot", fn))
        ovmf_std = os.path.join(root_dir, "usr/share/OVMF/OVMF_CODE_4M.fd")
        ovmf_sec = os.path.join(root_dir, "usr/share/OVMF/OVMF_CODE_4M.secboot.fd")
        bmp_lockup = os.path.join(root_dir, "usr/share/puqnas/vm-boot/puq-nas-ovmf-1024x768.bmp")
        bmp_cube = os.path.join(root_dir, "usr/share/puqnas/vm-boot/puq-cube-boot-1024x768.bmp")
        for src_fd, bmp, out_name in (
            (ovmf_std, bmp_lockup, "OVMF_CODE_PUQ_4M.fd"),
            (ovmf_sec, bmp_lockup, "OVMF_CODE_PUQ_4M.secboot.fd"),
            (ovmf_std, bmp_cube, "OVMF_CODE_PUQ_CUBE_4M.fd"),
            (ovmf_sec, bmp_cube, "OVMF_CODE_PUQ_CUBE_4M.secboot.fd"),
        ):
            if os.path.isfile(src_fd) and os.path.isfile(bmp):
                out_fd = os.path.join(root_dir, "usr/share/puqnas/ovmf", out_name)
                patch_ovmf_logo.patch_ovmf_fd(src_fd, bmp, out_fd)
                patch_ovmf_logo.verify_ovmf_fd(out_fd)
        for mc_pkg in ("mc-data", "mc"):
            for sub_rel in ("usr/share/mc", "etc/mc", "usr/lib/mc"):
                src_mc = os.path.join(extracted[mc_pkg], sub_rel)
                if os.path.isdir(src_mc):
                    shutil.copytree(src_mc, os.path.join(root_dir, sub_rel), symlinks=True, dirs_exist_ok=True)
        src_nanorc = os.path.join(extracted["nano"], "etc/nanorc")
        if os.path.isfile(src_nanorc):
            shutil.copy2(src_nanorc, os.path.join(root_dir, "etc/nanorc"))
        src_nano_share = os.path.join(extracted["nano"], "usr/share/nano")
        if os.path.isdir(src_nano_share):
            shutil.copytree(src_nano_share, os.path.join(root_dir, "usr/share/nano"), symlinks=True, dirs_exist_ok=True)
        os.makedirs(os.path.join(root_dir, "usr/share/misc"), exist_ok=True)
        for ids_pkg, ids_name in (("pci.ids", "pci.ids"), ("usb.ids", "usb.ids")):
            for cand in (
                os.path.join(extracted[ids_pkg], "usr/share/misc", ids_name),
                os.path.join(extracted[ids_pkg], "usr/share/hwdata", ids_name),
            ):
                if os.path.isfile(cand):
                    shutil.copy2(cand, os.path.join(root_dir, "usr/share/misc", ids_name))
                    break
        with open(os.path.join(root_dir, "etc/sudoers"), "w", encoding="utf-8") as sf:
            sf.write("Defaults env_reset\nroot ALL=(ALL:ALL) ALL\n%administrators ALL=(ALL:ALL) NOPASSWD: ALL\n#includedir /etc/sudoers.d\n")
        os.chmod(os.path.join(root_dir, "etc/sudoers"), 0o440)
        mtab_link = os.path.join(root_dir, "etc/mtab")
        if os.path.lexists(mtab_link):
            os.unlink(mtab_link)
        os.symlink("/proc/self/mounts", mtab_link)
        with open(os.path.join(root_dir, "etc/sudoers.d/puqnas-admins"), "w", encoding="utf-8") as sf:
            sf.write("%administrators ALL=(ALL:ALL) NOPASSWD: ALL\n")
        os.chmod(os.path.join(root_dir, "etc/sudoers.d/puqnas-admins"), 0o440)
        sudo_libexec = os.path.join(extracted["sudo"], "usr/libexec/sudo")
        if os.path.isdir(sudo_libexec):
            for fname in sorted(os.listdir(sudo_libexec)):
                src_p = os.path.join(sudo_libexec, fname)
                dst_p = os.path.join(root_dir, "usr/libexec/sudo", fname)
                if os.path.islink(src_p):
                    os.symlink(os.readlink(src_p), dst_p)
                elif os.path.isfile(src_p):
                    shutil.copy2(src_p, dst_p)
                    os.chmod(dst_p, 0o644 if fname.endswith(".so") or ".so." in fname else 0o755)
            for fname in sorted(os.listdir(sudo_libexec)):
                src_p = os.path.join(sudo_libexec, fname)
                if fname.startswith("libsudo_util.so.0") and os.path.isfile(src_p) and not os.path.islink(src_p):
                    shutil.copy2(src_p, os.path.join(root_dir, "usr/lib/x86_64-linux-gnu/libsudo_util.so.0"))
        for pam_mod in ("pam_unix.so", "pam_permit.so", "pam_deny.so", "pam_env.so", "pam_limits.so"):
            for pam_sub in ("usr/lib/x86_64-linux-gnu/security", "lib/x86_64-linux-gnu/security"):
                src_pam = os.path.join(extracted["libpam-modules"], pam_sub, pam_mod)
                if os.path.isfile(src_pam):
                    dst_pam = os.path.join(root_dir, "usr/lib/x86_64-linux-gnu/security", pam_mod)
                    shutil.copy2(src_pam, dst_pam)
                    os.chmod(dst_pam, 0o644)
                    break
        pam_sec_link = os.path.join(root_dir, "lib/x86_64-linux-gnu/security")
        if not os.path.exists(pam_sec_link) and not os.path.islink(pam_sec_link):
            os.symlink("/usr/lib/x86_64-linux-gnu/security", pam_sec_link)
        for ssh_pkg in ("openssh-server", "openssh-sftp-server"):
            for ssh_sub in ("usr/lib/openssh", "usr/libexec/openssh"):
                ssh_libexec = os.path.join(extracted[ssh_pkg], ssh_sub)
                if os.path.isdir(ssh_libexec):
                    for fname in sorted(os.listdir(ssh_libexec)):
                        src_p = os.path.join(ssh_libexec, fname)
                        dst_p = os.path.join(root_dir, "usr/lib/openssh", fname)
                        if os.path.exists(dst_p) or os.path.islink(dst_p):
                            continue
                        if os.path.islink(src_p):
                            os.symlink(os.readlink(src_p), dst_p)
                        elif os.path.isfile(src_p):
                            shutil.copy2(src_p, dst_p)
                            os.chmod(dst_p, 0o755)
        with open(os.path.join(root_dir, "etc/pam.d/sudo"), "w", encoding="utf-8") as pf:
            pf.write("auth    required   pam_unix.so\naccount required   pam_permit.so\nsession required   pam_permit.so\n")
        with open(os.path.join(root_dir, "etc/pam.d/other"), "w", encoding="utf-8") as pf:
            pf.write("auth     required  pam_deny.so\naccount  required  pam_deny.so\npassword required  pam_deny.so\nsession  required  pam_deny.so\n")
        with open(os.path.join(root_dir, "etc/security/limits.conf"), "w", encoding="utf-8") as lf:
            lf.write(
                "* soft nofile 262144\n"
                "* hard nofile 1048576\n"
                "root soft nofile 524288\n"
                "root hard nofile 1048576\n"
                "root soft memlock unlimited\n"
                "root hard memlock unlimited\n"
            )
        for pkg_key in ("samba", "samba-common-bin"):
            libexec_src = os.path.join(extracted[pkg_key], "usr/libexec/samba")
            if os.path.isdir(libexec_src):
                for fname in sorted(os.listdir(libexec_src)):
                    src_p = os.path.join(libexec_src, fname)
                    if os.path.isfile(src_p):
                        dst_p = os.path.join(root_dir, "usr/libexec/samba", fname)
                        shutil.copy2(src_p, dst_p)
                        os.chmod(dst_p, 0o755)
        os.symlink("mke2fs", os.path.join(root_dir, "sbin", "mkfs.ext4"))

        sensors_conf = os.path.join(extracted.get("libsensors-config", ""), "etc", "sensors3.conf")
        if os.path.isfile(sensors_conf):
            shutil.copy2(sensors_conf, os.path.join(root_dir, "etc", "sensors3.conf"))
        sensors_d = os.path.join(extracted.get("libsensors-config", ""), "etc", "sensors.d")
        if os.path.isdir(sensors_d):
            shutil.copytree(sensors_d, os.path.join(root_dir, "etc", "sensors.d"), symlinks=True, dirs_exist_ok=True)
        for pkg_key, etc_rel in [
            ("libtirpc-common", "etc/netconfig"),
            ("netbase", "etc/services"),
            ("netbase", "etc/protocols"),
            ("netbase", "etc/rpc"),
        ]:
            src_etc = os.path.join(extracted[pkg_key], etc_rel)
            if os.path.isfile(src_etc):
                shutil.copy2(src_etc, os.path.join(root_dir, etc_rel))

        with open(os.path.join(root_dir, "etc/hosts"), "w", encoding="utf-8") as f:
            f.write("127.0.0.1\tlocalhost\n::1\t\tlocalhost\n")
        with open(os.path.join(root_dir, "etc/shells"), "w", encoding="utf-8") as f:
            f.write("/bin/bash\n/bin/sh\n/bin/ash\n")
        with open(os.path.join(root_dir, "etc/profile"), "w", encoding="utf-8") as f:
            f.write(
                'export PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin\n'
                'export TERM="${TERM:-xterm-256color}"\n'
                'if [ -n "${BASH_VERSION:-}" ] && [ -f /etc/bash.bashrc ]; then\n'
                '  . /etc/bash.bashrc\n'
                'else\n'
                '  export PS1="\\u@\\h:\\w\\$ "\n'
                'fi\n'
                "alias ll='ls -la'\n"
            )
        with open(os.path.join(root_dir, "etc/bash.bashrc"), "w", encoding="utf-8") as f:
            f.write(
                'export PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin\n'
                'export TERM="${TERM:-xterm-256color}"\n'
                'export PS1="\\[\\033[01;32m\\]\\u@\\h\\[\\033[00m\\]:\\[\\033[01;34m\\]\\w\\[\\033[00m\\]\\$ "\n'
                "alias ll='ls -la'\n"
            )
        with open(os.path.join(root_dir, "etc/nsswitch.conf"), "w", encoding="utf-8") as f:
            f.write("passwd:         files\ngroup:          files\nshadow:         files\nhosts:          files dns\nservices:       files\nprotocols:      files\nrpc:            files\n")
        with open(os.path.join(root_dir, "etc/passwd"), "w", encoding="utf-8") as f:
            f.write(
                "root:x:0:0:root:/root:/bin/sh\n"
                "sshd:x:100:65534::/run/sshd:/usr/sbin/nologin\n"
                "_rpc:x:101:65534::/run/rpcbind:/usr/sbin/nologin\n"
                "statd:x:102:65534::/var/lib/nfs:/usr/sbin/nologin\n"
                "nobody:x:65534:65534:nobody:/nonexistent:/usr/sbin/nologin\n"
            )
        with open(os.path.join(root_dir, "etc/group"), "w", encoding="utf-8") as f:
            f.write("root:x:0:\ntty:x:5:\nvideo:x:44:\nrender:x:993:\ndocker:x:995:\nnogroup:x:65534:\n")
        with open(os.path.join(root_dir, "etc/shadow"), "w", encoding="utf-8") as f:
            f.write(
                "root:!:19000:0:99999:7:::\n"
                "sshd:*:19000:0:99999:7:::\n"
                "_rpc:*:19000:0:99999:7:::\n"
                "statd:*:19000:0:99999:7:::\n"
                "nobody:*:19000:0:99999:7:::\n"
            )
        os.chmod(os.path.join(root_dir, "etc/shadow"), 0o600)

        mke2fs_conf = os.path.join(extracted["e2fsprogs"], "etc", "mke2fs.conf")
        if os.path.isfile(mke2fs_conf):
            shutil.copy2(mke2fs_conf, os.path.join(root_dir, "etc", "mke2fs.conf"))

        with open(os.path.join(root_dir, "etc", "lvm", "lvm.conf"), "w", encoding="utf-8") as f:
            f.write("activation {\n\tudev_sync = 0\n\tudev_rules = 0\n\tmonitoring = 0\n}\nglobal {\n\tuse_lvmlockd = 0\n}\n")

        os.makedirs(os.path.join(root_dir, "etc/ssl/certs"), exist_ok=True)
        ca_bundle_out = os.path.join(root_dir, "etc/ssl/certs/ca-certificates.crt")
        ca_src_root = os.path.join(extracted["ca-certificates"], "usr/share/ca-certificates")
        if os.path.isdir(ca_src_root):
            crt_files = sorted(glob.glob(os.path.join(ca_src_root, "**", "*.crt"), recursive=True))
            with open(ca_bundle_out, "wb") as out_f:
                for cf in crt_files:
                    with open(cf, "rb") as in_f:
                        out_f.write(in_f.read())
                        out_f.write(b"\n")
            os.chmod(ca_bundle_out, 0o644)

        copy_pkg_libs(extracted, lib_pkgs, set(tool_pkgs), root_dir)
        ub.verify_initrd_elf_deps(root_dir)
        _, rootfs_mods = ub.collect_modules_and_deps(
            kernel_ext, root_dir, extra_modules=[
                "nfsd", "nfsv4", "nfsv3", "nfs", "lockd", "sunrpc", "bonding", "bridge", "8021q",
                "nf_tables", "nft_ct", "nft_fib", "nft_fib_ipv4", "nft_fib_ipv6", "nft_fib_inet",
                "nf_conntrack_bridge", "nft_meta_bridge", "nft_reject_bridge",
                "nft_reject", "nft_reject_ipv4", "nft_reject_ipv6", "nft_reject_inet",
                "nft_limit", "nft_log", "nf_conntrack", "nfnetlink", "nf_conntrack_netlink",
                "overlay", "veth", "br_netfilter", "nf_nat", "nft_nat", "nft_chain_nat", "nft_masq", "nft_compat",
                "x_tables", "ip_tables", "iptable_nat", "iptable_filter", "ip6_tables", "ip6table_nat", "ip6table_filter",
                "xt_nat", "xt_MASQUERADE", "xt_conntrack", "xt_addrtype", "xt_tcpudp", "xt_mark", "vxlan",
                "tcp_bbr", "sch_fq", "sch_tbf", "sch_ingress", "cls_u32", "cls_basic", "act_police",
                "bfq", "kyber_iosched", "zram", "lz4", "zstd", "tun", "nbd", "drivetemp",
                "blake2b_generic", "xxhash_generic", "crc32_pclmul", "ghash_clmulni_intel",
                "chacha_x86_64", "poly1305_x86_64", "aegis128_aesni",
                "coretemp", "k10temp", "jc42", "intel_rapl_common", "intel_rapl_msr",
                "button", "evdev", "lpc_ich",
                "nct6775_core", "nct6775", "nct6683", "it87", "w83627ehf", "w83627hf", "f71882fg",
                "lm75", "lm78", "lm85", "asus_ec_sensors", "asus_wmi_sensors", "dell_smm_hwmon",
                "thinkpad_acpi", "hp_wmi", "leds_gpio",
                "ipmi_msghandler", "ipmi_devintf", "ipmi_si", "ipmi_ssif", "acpi_ipmi",
                "acpi_power_meter",
            ]
        )
        stage_optional_modules(kernel_ext, root_dir, rootfs_mods)
        build_kmod_metadata(kernel_ext, root_dir)
        rootfs_insmod = "\n".join(
            (
                f"insmod /lib/modules/{m}"
                f"{' max_bonds=0' if m.endswith('/bonding.ko') or m == 'bonding.ko' else ''}"
                f"{' nlm_tcpport=20051 nlm_udpport=20051' if m.endswith('/lockd.ko') or m == 'lockd.ko' else ''}"
                " >/dev/null 2>&1 || true"
            )
            for m in rootfs_mods
        )

        build_date = datetime.now(timezone.utc).strftime("%Y-%m-%d")
        os_release = (
            'NAME="PUQ-NAS"\n'
            f'PRETTY_NAME="PUQ-NAS {args.version} (Debian 13 trixie main)"\n'
            "ID=puqnas\n"
            "ID_LIKE=debian\n"
            f'VERSION="{args.version}"\n'
            f'VERSION_ID="{args.version}"\n'
            "VERSION_CODENAME=trixie\n"
            'VARIANT="PUQ-NAS"\n'
            "VARIANT_ID=puqnas\n"
            'HOME_URL="https://puqsoftware.com/"\n'
            'SUPPORT_URL="https://github.com/puqcloud/puq-nas/issues"\n'
            'BUG_REPORT_URL="https://github.com/puqcloud/puq-nas/issues"\n'
            'DOCUMENTATION_URL="https://github.com/puqcloud/puq-nas"\n'
            "LOGO=puqnas\n"
            'ANSI_COLOR="0;38;2;0;119;230"\n'
            f'BUILD_ID="{args.version}-{build_date}"\n'
        )
        with open(os.path.join(root_dir, "etc/os-release"), "w", encoding="utf-8") as f:
            f.write(os_release)

        udhcpc_path = os.path.join(root_dir, "etc/udhcpc.script")
        with open(udhcpc_path, "w", encoding="utf-8") as f:
            f.write("""#!/bin/sh
IP="/sbin/ip"
[ -x "$IP" ] || IP="ip"
[ -r /run/puqnas/net-policy.env ] && . /run/puqnas/net-policy.env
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
        if [ -z "${DEFAULT_GW_IFACE:-}" ] || [ "$interface" = "$DEFAULT_GW_IFACE" ]; then
          "$IP" route replace default via "$r" dev "$interface"
        else
          "$IP" route replace default via "$r" dev "$interface" metric 600 2>/dev/null || true
        fi
        break
      done
    fi
    if [ -n "$dns" ] && [ "${MANUAL_DNS:-0}" != "1" ]; then
      if [ -z "${DEFAULT_GW_IFACE:-}" ] || [ "$interface" = "$DEFAULT_GW_IFACE" ]; then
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
    fi
    if [ -n "${tzdbstr:-}" ]; then
      printf '%s\n' "$tzdbstr" > /run/dhcp_timezone
    fi
    if [ -n "${tzstr:-}" ]; then
      printf '%s\n' "$tzstr" > /run/dhcp_tz_posix
    fi
    if [ -f /run/puqnasd.ready ] && [ -x /etc/show-stage1-banner.sh ]; then
      /etc/show-stage1-banner.sh vga-only
    fi
    ;;
esac
exit 0
""")
        os.chmod(udhcpc_path, 0o755)

        banner_path = os.path.join(root_dir, "etc/show-stage1-banner.sh")
        banner_script = r"""#!/bin/sh
# PUQ-NAS ANSI console splash (VGA tty1 + diagnostic serial console).
PLAIN=0
WATCH=0
MODE_ARG=""
for arg in "$@"; do
  case "$arg" in
    --watch) WATCH=1 ;;
    --plain|ttyS0) PLAIN=1 ;;
    vga-only) MODE_ARG="vga-only" ;;
  esac
done
SIG_FILE=/run/puqnas-console-splash.sig

os_field() {
  grep -m1 "^$1=" /etc/os-release 2>/dev/null | cut -d= -f2- | tr -d '"'
}

build_screen() {
  OS_VER=$(os_field VERSION_ID)
  [ -n "$OS_VER" ] || OS_VER="@VERSION@"
  HOST_VAL=$(hostname 2>/dev/null || echo "puq-nas")
  SLOT_VAL="slot-a"
  for arg in $(cat /proc/cmdline 2>/dev/null); do
    case "$arg" in
      puqnas.slot=*) SLOT_VAL="${arg#puqnas.slot=}" ;;
    esac
  done
  BOOT_VER="unknown"
  if [ -f /boot/boot.json ]; then
    PARSED_BOOT=$(grep '"boot_version"' /boot/boot.json 2>/dev/null | cut -d'"' -f4)
    [ -n "$PARSED_BOOT" ] && BOOT_VER="$PARSED_BOOT"
  fi
  if [ "$BOOT_VER" = "unknown" ]; then
    for arg in $(cat /proc/cmdline 2>/dev/null); do
      case "$arg" in
        puqnas.boot_ver=*) BOOT_VER="${arg#puqnas.boot_ver=}" ;;
      esac
    done
  fi
  STAGE_STATE="Stage 1 Locked"
  if [ -S /run/puqnas/sockets/storage.sock ] || { [ -f /run/puqnas/tls/webui.crt ] && [ -f /run/puqnas/tls/webui.key ]; }; then
    STAGE_STATE="Stage 2 Ready"
  fi

  VENDOR=$(cat /sys/class/dmi/id/sys_vendor 2>/dev/null || true)
  PRODUCT=$(cat /sys/class/dmi/id/product_name 2>/dev/null || true)
  BIOS_VER=$(cat /sys/class/dmi/id/bios_version 2>/dev/null || true)
  BIOS_DATE=$(cat /sys/class/dmi/id/bios_date 2>/dev/null || true)
  CPU_MODEL=$(grep -m1 'model name' /proc/cpuinfo 2>/dev/null | cut -d: -f2- | sed 's/^ //')
  [ -n "$CPU_MODEL" ] || CPU_MODEL=$(uname -m)
  CPU_CORES=$(grep -c '^processor' /proc/cpuinfo 2>/dev/null || echo 1)
  MEM_KB=$(awk '/^MemTotal:/ {print $2}' /proc/meminfo 2>/dev/null)
  if [ -n "$MEM_KB" ] && [ "$MEM_KB" -ge 1048576 ] 2>/dev/null; then
    MEM_HUMAN=$(awk -v kb="$MEM_KB" 'BEGIN { printf "%.1f GiB", kb / 1048576 }')
  elif [ -n "$MEM_KB" ]; then
    MEM_HUMAN="$((MEM_KB / 1024)) MiB"
  else
    MEM_HUMAN="unknown"
  fi
  KERNEL_VER=$(uname -sr 2>/dev/null || echo unknown)
  LOAD_AVG=$(awk '{print $1" "$2" "$3}' /proc/loadavg 2>/dev/null || echo "-")

  NIC_COUNT=0
  NIC_LINES=""
  IP_LINES=""
  for netpath in /sys/class/net/*; do
    [ -d "$netpath" ] || continue
    iface=$(basename "$netpath")
    case "$iface" in
      lo|docker*|veth*|br-*|virbr*) continue ;;
    esac
    ips=$(ip -4 -o addr show dev "$iface" 2>/dev/null | awk '{ split($4, a, "/"); printf "%s ", a[1] }')
    operstate=$(cat "$netpath/operstate" 2>/dev/null || echo unknown)
    speed=$(cat "$netpath/speed" 2>/dev/null || true)
    case "$speed" in ''|*[!0-9]*) speed="Unknown" ;; *) [ "$speed" -gt 0 ] && speed="${speed}Mb/s" || speed="Unknown" ;; esac
    if [ -n "$ips" ]; then
      ip_disp="$ips"
      for ip in $ips; do
        IP_LINES="${IP_LINES}  https://${ip}:3035
"
      done
    elif [ "$operstate" = "up" ]; then
      ip_disp="LINK LOCAL (no IPv4 address)"
    else
      ip_disp="no link"
    fi
    NIC_COUNT=$((NIC_COUNT + 1))
    NIC_LINES="${NIC_LINES}  ${iface} (${speed}, ${operstate}): ${ip_disp}
"
  done

  SIG="${HOST_VAL}|${SLOT_VAL}|${STAGE_STATE}|${OS_VER}|${NIC_LINES}"
  if [ "$WATCH" = "1" ] && [ -f "$SIG_FILE" ] && [ "$(cat "$SIG_FILE" 2>/dev/null)" = "$SIG" ]; then
    return 1
  fi
  if [ "$PLAIN" != "1" ]; then
    printf '%s' "$SIG" > "$SIG_FILE" 2>/dev/null || true
  fi

  if [ "$PLAIN" = "1" ]; then
    ESC=""
  else
    ESC=$(printf '\033')
  fi
  PURPLE="${ESC}[1;95m"
  WHITE="${ESC}[1;97m"
  SKY="${ESC}[0;96m"
  GREEN="${ESC}[0;92m"
  AMBER="${ESC}[0;93m"
  DIM="${ESC}[0;37m"
  BOLD="${ESC}[1m"
  NC="${ESC}[0m"

  if [ "$PLAIN" = "1" ]; then
    printf '%s' "${ESC}[2J${ESC}[H"
    if [ -f /etc/puqnas-logo.txt ]; then
      cat /etc/puqnas-logo.txt
    else
      printf '%s\n' "  PUQ-NAS Appliance"
    fi
  else
    printf '%s' "@VT_PALETTE_INIT@"
    printf '%s' "${ESC}[2J${ESC}[H${ESC}[?25l"
    if [ -c /dev/fb0 ] && [ -x /usr/local/bin/puqnas-usb ]; then
      printf '\n\n\n\n\n\n\n\n\n\n'
    elif [ -f /etc/puqnas-logo-color.ans ]; then
      cat /etc/puqnas-logo-color.ans
    elif [ -f /etc/puqnas-logo.txt ]; then
      cat /etc/puqnas-logo.txt
    fi
    printf '  %sPUQ-NAS Appliance%s  ·  %sMandatory LUKS2 Storage Operating System%s\n' "$PURPLE" "$NC" "$DIM" "$NC"
  fi
  printf '\n'
  printf '  %sVersion:%s %s (%s)   %sBoot USB:%s %s   %sHost:%s %s\n' "$BOLD" "$NC" "$OS_VER" "$SLOT_VAL" "$BOLD" "$NC" "$BOOT_VER" "$BOLD" "$NC" "$HOST_VAL"
  if [ "$STAGE_STATE" = "Stage 2 Ready" ]; then
    printf '  %sMode:%s %s%s%s  %sPUQ-NAS is ready. Open the Web UI to sign in.%s\n\n' "$BOLD" "$NC" "$GREEN" "$STAGE_STATE" "$NC" "$DIM" "$NC"
  else
    printf '  %sMode:%s %s%s%s  %sOpen the Web UI and unlock the LUKS2 vault to start services.%s\n\n' "$BOLD" "$NC" "$AMBER" "$STAGE_STATE" "$NC" "$DIM" "$NC"
  fi
  printf '%sSystem:%s\n' "$BOLD" "$NC"
  printf '  Platform : %s\n' "$(printf '%s %s' "$VENDOR" "$PRODUCT" | sed 's/^ *//;s/ *$//')"
  printf '  BIOS     : %s %s\n' "$BIOS_VER" "$BIOS_DATE"
  printf '  CPU      : %s (%s cores)\n' "$CPU_MODEL" "$CPU_CORES"
  printf '  Memory   : %s\n' "$MEM_HUMAN"
  printf '  Kernel   : %s   Load: %s\n' "$KERNEL_VER" "$LOAD_AVG"
  printf '  Status   : %s\n\n' "$STAGE_STATE"
  printf 'Detected %s NIC:\n' "$NIC_COUNT"
  if [ -n "$NIC_LINES" ]; then
    printf '%s' "$NIC_LINES"
  else
    printf '  (no network interfaces detected)\n'
  fi
  printf '\n'
  if [ -n "$IP_LINES" ]; then
    printf 'Use %shttps://<address>:3035%s to open the PUQ-NAS Web UI:\n' "$SKY" "$NC"
    printf '%b' "$IP_LINES" | while IFS= read -r line; do printf '  %s%s%s\n' "$SKY" "$line" "$NC"; done
  else
    printf 'Waiting for a DHCP lease... Connect a network cable or configure an address.\n'
  fi
  printf '\n'
  if [ "$STAGE_STATE" = "Stage 2 Ready" ]; then
    printf '%sStorage pools and services are active. Diagnostics: tty2 and serial console.%s\n' "$DIM" "$NC"
  else
    printf '%sStorage pools start automatically after Stage 1 unlock in the Web UI.%s\n' "$DIM" "$NC"
  fi
  printf '%sPUQ Software - https://puqsoftware.com/%s' "$DIM" "$NC"
}

render_vga() {
  VGA_TTY=""
  if [ -c /dev/tty1 ]; then
    VGA_TTY="/dev/tty1"
  elif [ -c /dev/tty0 ]; then
    VGA_TTY="/dev/tty0"
  else
    return 0
  fi
  if build_screen <"$VGA_TTY" >"$VGA_TTY" 2>/dev/null || build_screen >"$VGA_TTY" 2>/dev/null; then
    if [ -c /dev/fb0 ] && [ -x /usr/local/bin/puqnas-usb ]; then
      /usr/local/bin/puqnas-usb fb-splash >/dev/null 2>&1 || true
    fi
  fi
}

if [ "$WATCH" = "1" ]; then
  while true; do
    render_vga
    sleep 5
  done
fi

if [ "$MODE_ARG" = "vga-only" ]; then
  render_vga
else
  render_vga
  if [ -c /dev/ttyS0 ]; then
    PLAIN=1 build_screen >/dev/ttyS0 2>/dev/null || true
  fi
fi
"""
        if len(PUQNAS_LOGO_LINES) < 5 or len(PUQNAS_COLOR_ASCII_LINES) < 5:
            raise RuntimeError("puqnas_logo.py logo assets are incomplete")
        with open(os.path.join(root_dir, "etc/puqnas-logo.txt"), "w", encoding="utf-8") as f:
            f.write("\n".join(PUQNAS_LOGO_LINES) + f"\n                      {PUQNAS_SUBTITLE}\n")
        with open(os.path.join(root_dir, "etc/puqnas-logo-color.ans"), "w", encoding="utf-8") as f:
            for left_part, right_part in PUQNAS_COLOR_ASCII_LINES:
                f.write(f"\x1b[1;95m{left_part}\x1b[1;97m{right_part}\x1b[0m\n")
        with open(banner_path, "w", encoding="utf-8") as f:
            f.write(banner_script.replace("@VERSION@", args.version).replace("@VT_PALETTE_INIT@", PUQNAS_VT_PALETTE_INIT))
        os.chmod(banner_path, 0o755)

        sbin_init = os.path.join(root_dir, "sbin/init")
        with open(sbin_init, "w", encoding="utf-8") as f:
            f.write(f"""#!/bin/sh
export PATH=/bin:/sbin:/usr/bin:/usr/sbin:/usr/local/bin

trap '/usr/libexec/puqnas/puqnas-system -power-exec=reboot' INT
trap '/usr/libexec/puqnas/puqnas-system -power-exec=poweroff' USR1 USR2 TERM

mkdir -p /dev/pts /dev/shm /dev/mapper /run /tmp /var/log /mnt/vault /tmp/puqnas-update
mount -t devpts -o gid=5,mode=620,ptmxmode=0666 devpts /dev/pts || mount -t devpts devpts /dev/pts
mount -t tmpfs -o size=25%,nosuid,nodev,mode=1777 tmpfs /dev/shm
chmod 666 /dev/ptmx 2>/dev/null || true
mount -t tmpfs -o size=25%,nosuid,nodev,mode=0755 tmpfs /run
mount -t tmpfs -o size=50%,nosuid,nodev,mode=1777 tmpfs /tmp
mount -t tmpfs -o size=256m,nosuid,nodev,noexec,mode=0755 tmpfs /var/log
mkdir -p /sys/fs/cgroup /var/run/cdi
mount -t cgroup2 none /sys/fs/cgroup 2>/dev/null || true
mkdir -p /run/screen /var/log/atop
chmod 1777 /run/screen
: > /run/utmp
: > /var/log/wtmp
: > /var/log/lastlog
chmod 664 /run/utmp /var/log/wtmp /var/log/lastlog

{rootfs_insmod}

HOST_NAME="puq-nas"
if [ -f /mnt/md0/config/system.json ]; then
  PARSED_HOST=$(grep '"hostname"' /mnt/md0/config/system.json 2>/dev/null | cut -d'"' -f4)
  if [ -n "$PARSED_HOST" ]; then
    HOST_NAME="$PARSED_HOST"
  fi
fi
hostname "$HOST_NAME"
printf '127.0.0.1\\tlocalhost %s\\n::1\\t\\tlocalhost\\n' "$HOST_NAME" > /etc/hosts

DHCP_HOST="${{HOST_NAME:-PUQ-NAS}}"
ip link set lo up
for netpath in /sys/class/net/*; do
  ifname=$(basename "$netpath")
  [ "$ifname" = "lo" ] && continue
  ip link set "$ifname" up >/dev/null 2>&1 || true
  udhcpc -i "$ifname" -b -t 4 -T 2 -O 100 -O 101 -x hostname:"$DHCP_HOST" -p /run/udhcpc."$ifname".pid -s /etc/udhcpc.script >/dev/null 2>&1 &
done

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
echo 1 > /proc/sys/kernel/dmesg_restrict 2>/dev/null || true
echo 1 > /proc/sys/kernel/kptr_restrict 2>/dev/null || true
echo 1 > /proc/sys/fs/protected_symlinks 2>/dev/null || true
echo 1 > /proc/sys/fs/protected_hardlinks 2>/dev/null || true
echo 1 > /proc/sys/net/ipv4/tcp_syncookies 2>/dev/null || true
echo 2097152 > /proc/sys/fs/nr_open 2>/dev/null || true
ulimit -Hn 1048576 2>/dev/null || true
ulimit -Sn 524288 2>/dev/null || true
/usr/local/bin/puqnasd -addr :3035 -md0 /mnt/md0 >/var/log/puqnasd.log 2>&1 &
sleep 1
: > /run/puqnasd.ready
/etc/show-stage1-banner.sh
if [ -x /etc/show-stage1-banner.sh ]; then
  /etc/show-stage1-banner.sh --watch >/dev/null 2>&1 &
fi

# Keep tty1 dedicated to the ANSI splash screen; diagnostics login shell lives on tty2 / console.
while true; do
  if [ -c /dev/tty2 ]; then
    /bin/sh </dev/tty2 >/dev/tty2 2>&1
  elif [ -c /dev/console ]; then
    /bin/sh </dev/console >/dev/console 2>&1
  else
    sleep 3600
  fi
  sleep 2
done
""")
        os.chmod(sbin_init, 0o755)

        squashfs_path = os.path.join(tmpdir, "rootfs.squashfs")
        subprocess.run(
            ["mksquashfs", root_dir, squashfs_path, "-comp", "zstd", "-all-root", "-noappend"],
            check=True,
        )

        vmlinuz_path = os.path.join(tmpdir, "vmlinuz")
        shutil.copy2(vmlinuz_src, vmlinuz_path)

        manifest = {
            "os_version": args.version,
            "min_boot_version": args.min_boot_version,
            "build_date": datetime.now(timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ"),
            "arch": "amd64",
            "sha256": {
                "rootfs.squashfs": sha256_file(squashfs_path),
                "vmlinuz": sha256_file(vmlinuz_path),
                "initrd.img": sha256_file(initrd_path),
            },
        }
        manifest_path = os.path.join(tmpdir, "manifest.json")
        with open(manifest_path, "w", encoding="utf-8") as f:
            json.dump(manifest, f, indent=2)

        with tarfile.open(out_path, "w") as tf:
            for name in ["manifest.json", "rootfs.squashfs", "vmlinuz", "initrd.img"]:
                tf.add(os.path.join(tmpdir, name), arcname=name)

    print(f"Built bootable dev OS bundle: {out_path} ({os.path.getsize(out_path) // (1024 * 1024)} MiB)")


if __name__ == "__main__":
    main()
