# Proxmox VE Test VM Specification for PUQ-NAS

This test VM setup lets us swap the Read-Only Boot USB `.img` between reboots without touching physical USB drives, and inspect boot/initramfs/installer logs directly over `serial0`.

---

## 1. Recommended VM Profile

- **Architecture:** `x86_64` (`q35` machine type)
- **Firmware:** `OVMF (UEFI)` with **Pre-Enrolled Keys / Secure Boot DISABLED** (create a small `efidisk0` without secure keys; optional second VM with `SeaBIOS` for Legacy BIOS verification)
- **CPU:** `host`, `2` to `4` vCPUs (exposes `AES-NI` for `LUKS2` performance)
- **Memory:** `4096 MiB` (ballooning disabled; temporarily test with `2048 MiB` to verify the installer `< 4 GiB` RAM warning)
- **Virtual RO Boot USB (`bootindex=1`):** raw image file on the Proxmox host (e.g. `/var/lib/puqnas-test/boot-usb.img`) attached via QEMU XHCI USB 3.0 controller with `readonly=on`
- **Data Disks (4 different sizes on `VirtIO SCSI single`):**
  - `scsi0`: `20G`
  - `scsi1`: `20G`
  - `scsi2`: `30G`
  - `scsi3`: `40G`
  *(Allows testing `12 GiB` system partition layout, `PUQ-HR1` layered arrays, empty 1st disk recovery, and foreign-key pools.)*
- **Network (`2` NICs):**
  - `net0`: `virtio`, bridged to LAN with DHCP (used for network Web Installer & `:3035` Web UI)
  - `net1`: `virtio`, second interface (used for Bond/LACP and VLAN testing)
- **Serial Console:** `serial0: socket` (plus standard `vga` display) so `qm terminal <VMID>` captures full kernel and `initramfs` output.

---

## 2. Example Proxmox Host Setup Commands

Replace `<VMID>` (e.g. `900`) and `<STORAGE>` (e.g. `local-lvm` or `local-zfs`) with your Proxmox values:

```bash
# 1. Create a directory and placeholder Boot USB image on the Proxmox host
mkdir -p /var/lib/puqnas-test
truncate -s 2G /var/lib/puqnas-test/boot-usb.img

# 2. Create the VM (UEFI, q35, 4 GiB RAM, host CPU, serial0)
qm create <VMID> \
  --name puqnas-test \
  --machine q35 \
  --bios ovmf \
  --ostype l26 \
  --cpu host \
  --cores 4 \
  --memory 4096 \
  --balloon 0 \
  --scsihw virtio-scsi-single \
  --serial0 socket \
  --vga std \
  --net0 virtio,bridge=vmbr0 \
  --net1 virtio,bridge=vmbr0

# 3. Attach EFI disk (without pre-enrolled Secure Boot keys) and 4 storage disks
qm set <VMID> --efidisk0 <STORAGE>:1,efitype=4m,pre-enrolled-keys=0
qm set <VMID> --scsi0 <STORAGE>:20,iothread=1,discard=on
qm set <VMID> --scsi1 <STORAGE>:20,iothread=1,discard=on
qm set <VMID> --scsi2 <STORAGE>:30,iothread=1,discard=on
qm set <VMID> --scsi3 <STORAGE>:40,iothread=1,discard=on

# 4. Attach /var/lib/puqnas-test/boot-usb.img as a Read-Only USB 3.0 drive (boot priority 1)
qm set <VMID> --args "-device qemu-xhci,id=xhci -drive if=none,id=puq_usb,file=/var/lib/puqnas-test/boot-usb.img,format=raw,readonly=on -device usb-storage,bus=xhci.0,drive=puq_usb,bootindex=1,removable=on"
```

---

## 3. Iteration Workflow (Swapping the Boot USB Image)

1. Stop the test VM: `qm stop <VMID>`
2. Replace `/var/lib/puqnas-test/boot-usb.img` with the newly built Boot USB image.
3. Start the VM and watch logs: `qm start <VMID> && qm terminal <VMID>`
4. Connect to the Web UI / Installer at `https://<VM_DHCP_IP>:3035` (or `http://<VM_DHCP_IP>:3035` in early dev builds).
