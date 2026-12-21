# PUQ-NAS Read-Only Boot USB Builder

Rootless builder that downloads `Debian main` (`bookworm`) kernel, `busybox-static`, `kexec-tools`, and `mdadm` with SHA256 verification, embeds the static `puqnas-installer` Go binary (with Vue 3 SPA), and creates a 256 MiB GPT + FAT32 (`PUQBOOT`) UEFI boot image.

## Usage

```bash
make build-boot-usb
./bin/puqnas-usb verify --image dist/boot-usb.img
```
