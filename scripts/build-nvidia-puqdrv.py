#!/usr/bin/env python3
# SPDX-License-Identifier: GPL-3.0-or-later

"""Package NVIDIA Linux kernel modules, firmware, nvidia-smi, and runtime libraries into a .puqdrv bundle."""

import argparse
import hashlib
import json
import os
import shutil
import subprocess
import tarfile
import tempfile


def sha256_file(path):
    h = hashlib.sha256()
    with open(path, "rb") as f:
        while chunk := f.read(1024 * 1024):
            h.update(chunk)
    return h.hexdigest()


def collect_from_dir(src_dir, stage_root, kver, drv_ver):
    mod_dst = os.path.join(stage_root, "modules", kver)
    fw_dst = os.path.join(stage_root, "firmware", "nvidia")
    fw_ver_dst = os.path.join(fw_dst, drv_ver)
    bin_dst = os.path.join(stage_root, "bin")
    lib_dst = os.path.join(stage_root, "lib")
    for d in (mod_dst, fw_dst, fw_ver_dst, bin_dst, lib_dst):
        os.makedirs(d, exist_ok=True)

    wanted_mods = ["nvidia.ko", "nvidia-modeset.ko", "nvidia-drm.ko", "nvidia-uvm.ko"]
    found_mods = []

    for root, _, files in os.walk(src_dir):
        for fn in files:
            full = os.path.join(root, fn)
            if fn in wanted_mods:
                shutil.copy2(full, os.path.join(mod_dst, fn))
                if fn not in found_mods:
                    found_mods.append(fn)
            elif fn.endswith(".bin") and "firmware" in root.lower():
                shutil.copy2(full, os.path.join(fw_dst, fn))
                shutil.copy2(full, os.path.join(fw_ver_dst, fn))
            elif fn == "nvidia-smi":
                dst = os.path.join(bin_dst, fn)
                shutil.copy2(full, dst)
                os.chmod(dst, 0o755)
            elif ".so" in fn and any(
                p in fn
                for p in (
                    "libnvidia-ml",
                    "libnvidia-encode",
                    "libnvcuvid",
                    "libcuda",
                    "libnvidia-cfg",
                    "libnvidia-glcore",
                )
            ):
                dst = os.path.join(lib_dst, fn)
                if not os.path.exists(dst):
                    shutil.copy2(full, dst)

    ordered = [m for m in wanted_mods if m in found_mods]
    if not ordered:
        raise RuntimeError(f"No compiled NVIDIA kernel modules ({', '.join(wanted_mods)}) found under {src_dir}")
    return ordered


def main():
    parser = argparse.ArgumentParser(description="Build a .puqdrv NVIDIA driver bundle for PUQ-NAS Driver Manager")
    parser.add_argument("--from-dir", default="", help="Directory containing extracted NVIDIA driver & built .ko modules")
    parser.add_argument("--nvidia-run", default="", help="Official NVIDIA-Linux-x86_64-*.run installer to extract")
    parser.add_argument("--kernel-version", required=True, help="Target PUQ-NAS kernel release (e.g. 6.12.117+deb13-amd64)")
    parser.add_argument("--version", default="550.0", help="Driver version string")
    parser.add_argument("--output", required=True, help="Output .puqdrv file path")
    args = parser.parse_args()

    if not args.from_dir and not args.nvidia_run:
        raise SystemExit("Either --from-dir or --nvidia-run must be specified")

    with tempfile.TemporaryDirectory() as tmp:
        src_dir = args.from_dir
        if args.nvidia_run:
            ext_dir = os.path.join(tmp, "nvidia-extracted")
            subprocess.run(["sh", args.nvidia_run, "--extract-only", "--target", ext_dir], check=True)
            src_dir = ext_dir

        stage_root = os.path.join(tmp, "stage")
        os.makedirs(stage_root, exist_ok=True)
        modules = collect_from_dir(src_dir, stage_root, args.kernel_version, args.version)

        lic_src = os.path.join(src_dir, "LICENSE")
        eula_text = "NVIDIA Linux Driver Software License Agreement."
        if os.path.isfile(lic_src):
            with open(lic_src, "r", encoding="utf-8", errors="replace") as lf:
                eula_text = lf.read()
        with open(os.path.join(stage_root, "LICENSE.txt"), "w", encoding="utf-8") as lf:
            lf.write(eula_text)

        manifest = {
            "id": "nvidia-gpu-driver",
            "name": "NVIDIA GPU Driver, NVML & Docker CDI Pack",
            "version": args.version,
            "vendor": "NVIDIA Corporation",
            "category": "gpu",
            "spdx_license": "LicenseRef-NVIDIA-Driver-EULA AND (MIT OR GPL-2.0-only)",
            "kernel_release": args.kernel_version,
            "arch": "amd64",
            "cdi_device": "nvidia.com/gpu=all",
            "modules": modules,
        }
        with open(os.path.join(stage_root, "manifest.json"), "w", encoding="utf-8") as mf:
            json.dump(manifest, mf, indent=2)
            mf.write("\n")

        sums = []
        for root, _, files in os.walk(stage_root):
            for fn in sorted(files):
                if fn == "SHA256SUMS":
                    continue
                full = os.path.join(root, fn)
                rel = os.path.relpath(full, stage_root)
                sums.append(f"{sha256_file(full)}  {rel}")
        with open(os.path.join(stage_root, "SHA256SUMS"), "w", encoding="utf-8") as sf:
            sf.write("\n".join(sorted(sums)) + "\n")

        out_abs = os.path.abspath(args.output)
        os.makedirs(os.path.dirname(out_abs), exist_ok=True)
        with tarfile.open(out_abs, "w:gz") as tf:
            tf.add(stage_root, arcname=".")
        print(f"Built PUQ-NAS driver package: {out_abs} (modules={modules})")


if __name__ == "__main__":
    main()
