#!/usr/bin/env python3
# SPDX-License-Identifier: GPL-3.0-or-later

"""Unit tests for OVMF LogoDxe boot splash patcher."""

import glob
import os
import sys
import tempfile
import unittest

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import patch_ovmf_logo


class TestPatchOVMFLogo(unittest.TestCase):
    def test_patch_and_verify_ovmf_variants(self):
        repo_root = os.path.abspath(os.path.join(os.path.dirname(__file__), "..", ".."))
        bmps = [
            os.path.join(repo_root, "docs", "branding-logo-pack", "05-kvm-hypervisor-boot", "puq-nas-ovmf-1024x768.bmp"),
            os.path.join(repo_root, "docs", "branding-logo-pack", "05-kvm-hypervisor-boot", "puq-cube-boot-1024x768.bmp"),
        ]
        ovmf_cache = os.path.join(repo_root, "build", ".cache", "debian-trixie", "extracted", "ovmf")
        if not os.path.isdir(ovmf_cache):
            self.skipTest("OVMF cache not extracted yet")
        fds = []
        for target in ("OVMF_CODE_4M.fd", "OVMF_CODE_4M.secboot.fd"):
            matches = glob.glob(os.path.join(ovmf_cache, "**", target), recursive=True)
            if matches:
                fds.append(matches[0])
        if not fds:
            self.skipTest("OVMF_CODE_4M*.fd not found in cache")

        with tempfile.TemporaryDirectory() as tmp:
            for fd_in in fds:
                for bmp in bmps:
                    out_fd = os.path.join(tmp, f"{os.path.basename(fd_in)}.{os.path.basename(bmp)}.fd")
                    patch_ovmf_logo.patch_ovmf_fd(fd_in, bmp, out_fd)
                    w, h, sz = patch_ovmf_logo.verify_ovmf_fd(out_fd)
                    self.assertGreater(w, 100)
                    self.assertGreater(h, 100)
                    self.assertEqual(sz, os.path.getsize(fd_in))


if __name__ == "__main__":
    unittest.main()
