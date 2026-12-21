# PUQ-NAS RootFS Builder

Builds the minimal Read-Only `Debian main` (`bookworm`, DFSG-free) `rootfs.squashfs` image, extracts `vmlinuz` and `initrd.img`, generates `manifest.json` (`SHA-256`), and produces `sbom.spdx.json` and `THIRD_PARTY_LICENSES`.

## Usage

```bash
make build-web build-go
sudo ./build/rootfs/build-rootfs.sh
```

Output artifacts are written to `dist/rootfs/`.
