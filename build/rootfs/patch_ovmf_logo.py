#!/usr/bin/env python3
# SPDX-License-Identifier: GPL-3.0-or-later

"""Patch EDK2 OVMF firmware LogoDxe HII image with a PUQ-NAS boot BMP logo."""

import argparse
import lzma
import os
import struct
import uuid

LZMA_GUID = uuid.UUID("EE4E5898-3914-4259-9D6E-DC7BD79403CF").bytes_le
LOGO_DXE_GUID = uuid.UUID("F74D20EE-37E7-48FC-97F7-9B1047749C69").bytes_le

EFI_FV_FILETYPE_PAD = 0xF0
EFI_SECTION_COMPRESSION_NONE = 0x00
EFI_SECTION_GUID_DEFINED = 0x02
EFI_SECTION_PE32 = 0x10
EFI_SECTION_VERSION = 0x14
EFI_SECTION_USER_INTERFACE = 0x15
EFI_SECTION_FIRMWARE_VOLUME_IMAGE = 0x17
EFI_SECTION_RAW = 0x19

FFS_ATTRIB_CHECKSUM = 0x40
HII_PACKAGE_IMAGES = 0x06
HII_PACKAGE_END = 0xDF
HII_IIBT_END = 0x00
HII_IIBT_IMAGE_8BIT = 0x14


def _u24_pack(val: int) -> bytes:
    return struct.pack("<I", val)[:3]


def _u24_unpack(b: bytes) -> int:
    return struct.unpack_from("<I", b[:3] + b"\x00", 0)[0]


def _ffs_header_checksum(hdr: bytes) -> int:
    s = 0
    for i in range(24):
        if i in (17, 23):  # IntegrityCheck.File (17) and State (23)
            continue
        s = (s + hdr[i]) & 0xFF
    # IntegrityCheck.Header (16) is included; solve so sum(hdr[0:23] excl State) == 0
    # Recompute excluding byte 16 as well:
    s_no_hdr_chk = (s - hdr[16]) & 0xFF
    return (-s_no_hdr_chk) & 0xFF


def _build_ffs_file(guid_le: bytes, ftype: int, attr: int, state: int, body: bytes) -> bytes:
    total_size = 24 + len(body)
    if total_size >= 0x1000000:
        raise ValueError(f"FFS file too large for 24-bit size: {total_size}")
    file_chk = ((-sum(body)) & 0xFF) if (attr & FFS_ATTRIB_CHECKSUM) else 0xAA
    hdr = bytearray(24)
    hdr[0:16] = guid_le
    hdr[16] = 0  # Header checksum placeholder
    hdr[17] = file_chk
    hdr[18] = ftype
    hdr[19] = attr
    hdr[20:23] = _u24_pack(total_size)
    hdr[23] = state
    hdr[16] = _ffs_header_checksum(bytes(hdr))
    return bytes(hdr) + body


def _recompute_fv_header_checksum(fv: bytearray, fv_off: int) -> None:
    hdr_len, = struct.unpack_from("<H", fv, fv_off + 48)
    struct.pack_into("<H", fv, fv_off + 50, 0)
    words = struct.unpack_from(f"<{hdr_len // 2}H", fv, fv_off)
    chk = (-sum(words)) & 0xFFFF
    struct.pack_into("<H", fv, fv_off + 50, chk)


def load_bmp_as_hii_8bit(bmp_path: str) -> tuple[int, int, bytes, bytes]:
    """Read a 24-bit uncompressed BMP, crop black margins, and quantize to <=256 RGB palette."""
    with open(bmp_path, "rb") as f:
        raw = f.read()
    if raw[:2] != b"BM":
        raise ValueError(f"Not a BMP file: {bmp_path}")
    offbits, = struct.unpack_from("<I", raw, 10)
    bisize, w, h, _, bpp, comp = struct.unpack_from("<IiiHHI", raw, 14)
    if bpp != 24 or comp != 0 or bisize < 40:
        raise ValueError(f"Unsupported BMP format in {bmp_path}: bpp={bpp} comp={comp}")
    top_down = h < 0
    abs_h = abs(h)
    stride = ((w * 3) + 3) & ~3

    # Extract top-down RGB rows
    rows = []
    for y in range(abs_h):
        src_y = y if top_down else (abs_h - 1 - y)
        row_off = offbits + src_y * stride
        rows.append(raw[row_off : row_off + w * 3])

    # Find non-black bounding box
    min_x, min_y, max_x, max_y = w, abs_h, -1, -1
    for y in range(abs_h):
        row = rows[y]
        for x in range(w):
            b, g, r = row[x * 3], row[x * 3 + 1], row[x * 3 + 2]
            if r > 3 or g > 3 or b > 3:
                if x < min_x:
                    min_x = x
                if x > max_x:
                    max_x = x
                if y < min_y:
                    min_y = y
                if y > max_y:
                    max_y = y
    if max_x < min_x:
        min_x, min_y, max_x, max_y = 0, 0, min(w - 1, 63), min(abs_h - 1, 63)

    cw = max_x - min_x + 1
    ch = max_y - min_y + 1

    # Quantize to 256-color palette (index 0 reserved for pure black)
    palette = [(0, 0, 0)]
    color_to_idx = {(0, 0, 0): 0}
    pixels = bytearray(cw * ch)

    # First pass: collect exact 5-bit quantized buckets if >255 exact colors
    exact_colors = set()
    for y in range(ch):
        row = rows[min_y + y]
        for x in range(cw):
            px = (min_x + x) * 3
            b, g, r = row[px], row[px + 1], row[px + 2]
            if r <= 3 and g <= 3 and b <= 3:
                continue
            exact_colors.add((r, g, b))
            if len(exact_colors) > 255:
                break
        if len(exact_colors) > 255:
            break

    use_quant = len(exact_colors) > 255
    shift = 3 if use_quant else 0
    # If 5-bit still exceeds 255, widen to 4-bit
    if use_quant:
        q5 = {(r >> 3, g >> 3, b >> 3) for (r, g, b) in exact_colors}
        if len(q5) > 255:
            shift = 4

    for y in range(ch):
        row = rows[min_y + y]
        base = y * cw
        for x in range(cw):
            px = (min_x + x) * 3
            b, g, r = row[px], row[px + 1], row[px + 2]
            if r <= 3 and g <= 3 and b <= 3:
                pixels[base + x] = 0
                continue
            key = (r >> shift, g >> shift, b >> shift) if shift else (r, g, b)
            idx = color_to_idx.get(key)
            if idx is None:
                if len(palette) < 256:
                    idx = len(palette)
                    rep = (
                        ((key[0] << shift) | (1 << (shift - 1)) if shift else key[0]),
                        ((key[1] << shift) | (1 << (shift - 1)) if shift else key[1]),
                        ((key[2] << shift) | (1 << (shift - 1)) if shift else key[2]),
                    )
                    palette.append((min(255, rep[0]), min(255, rep[1]), min(255, rep[2])))
                    color_to_idx[key] = idx
                else:
                    # Nearest Euclidean fallback
                    best_i = 0
                    best_d = 1 << 30
                    for pi, (pr, pg, pb) in enumerate(palette):
                        d = (r - pr) ** 2 + (g - pg) ** 2 + (b - pb) ** 2
                        if d < best_d:
                            best_d = d
                            best_i = pi
                    idx = best_i
            pixels[base + x] = idx

    pal_bytes = bytearray(256 * 3)
    for i, (r, g, b) in enumerate(palette[:256]):
        # UEFI EFI_HII_RGB_PIXEL stores { UINT8 b; UINT8 g; UINT8 r; }.
        pal_bytes[i * 3 : i * 3 + 3] = bytes((b, g, r))
    return cw, ch, bytes(pixels), bytes(pal_bytes)


def build_hii_package_list(pkg_guid: bytes, w: int, h: int, pixels: bytes, palette_rgb: bytes) -> bytes:
    """Build an EFI_HII_PACKAGE_LIST containing one 8-bit palette image and palette info."""
    # EFI_HII_IIBT_IMAGE_8BIT: BlockType(1)=0x14, Width(2), Height(2), PaletteIndex(1)=1, Data(w*h)
    img_block = struct.pack("<BHHB", HII_IIBT_IMAGE_8BIT, w, h, 1) + pixels + bytes([HII_IIBT_END])
    # EFI_HII_IMAGE_PALETTE_INFO_HEADER: PaletteCount(2)=1, PaletteSize(2)=768, Palette(768)
    pal_block = struct.pack("<HH", 1, len(palette_rgb)) + palette_rgb
    img_info_off = 12  # sizeof(EFI_HII_IMAGE_PACKAGE_HDR)
    pal_info_off = img_info_off + len(img_block)
    img_pkg_len = 12 + len(img_block) + len(pal_block)
    img_pkg_hdr = _u24_pack(img_pkg_len) + bytes([HII_PACKAGE_IMAGES]) + struct.pack("<II", img_info_off, pal_info_off)
    end_pkg = _u24_pack(4) + bytes([HII_PACKAGE_END])
    total_len = 20 + img_pkg_len + 4
    return pkg_guid + struct.pack("<I", total_len) + img_pkg_hdr + img_block + pal_block + end_pkg


def patch_logodxe_pe(pe: bytes, w: int, h: int, pixels: bytes, palette_rgb: bytes) -> bytes:
    """Replace the HII resource in LogoDxe.efi PE32 image and relocate .reloc cleanly."""
    pe_off, = struct.unpack_from("<I", pe, 0x3C)
    num_sec, = struct.unpack_from("<H", pe, pe_off + 6)
    opt_sz, = struct.unpack_from("<H", pe, pe_off + 20)
    opt_magic, = struct.unpack_from("<H", pe, pe_off + 24)
    sec_align, file_align = struct.unpack_from("<II", pe, pe_off + 24 + 32)
    dd_base = pe_off + 24 + (112 if opt_magic == 0x020B else 96)
    sec_tbl = pe_off + 24 + opt_sz

    secs = []
    for i in range(num_sec):
        s_off = sec_tbl + i * 40
        name = pe[s_off : s_off + 8].rstrip(b"\x00").decode("ascii", errors="ignore")
        vsize, vaddr, rsize, raddr = struct.unpack_from("<IIII", pe, s_off + 8)
        secs.append({"idx": i, "off": s_off, "name": name, "vsize": vsize, "vaddr": vaddr, "rsize": rsize, "raddr": raddr})

    rsrc_sec = next(s for s in secs if s["name"] == ".rsrc")
    reloc_sec = next((s for s in secs if s["name"] == ".reloc"), None)
    if reloc_sec is not None and reloc_sec["idx"] != rsrc_sec["idx"] + 1:
        raise ValueError("Unexpected section layout in LogoDxe.efi")

    # Resource Data Entry is at .rsrc + 0x60; HII payload starts at DataRVA
    data_rva, old_hii_sz, cp, res = struct.unpack_from("<IIII", pe, rsrc_sec["raddr"] + 0x60)
    hii_rel_off = data_rva - rsrc_sec["vaddr"]
    old_hii = pe[rsrc_sec["raddr"] + hii_rel_off : rsrc_sec["raddr"] + hii_rel_off + old_hii_sz]
    pkg_guid = old_hii[:16]
    new_hii = build_hii_package_list(pkg_guid, w, h, pixels, palette_rgb)

    rsrc_prefix = bytearray(pe[rsrc_sec["raddr"] : rsrc_sec["raddr"] + hii_rel_off])
    struct.pack_into("<IIII", rsrc_prefix, 0x60, data_rva, len(new_hii), cp, res)
    new_rsrc_unaligned = bytes(rsrc_prefix) + new_hii
    new_rsrc_vsize = len(new_rsrc_unaligned)
    new_rsrc_rsize = (new_rsrc_vsize + file_align - 1) & ~(file_align - 1)
    new_rsrc_raw = new_rsrc_unaligned.ljust(new_rsrc_rsize, b"\x00")

    # Rebuild PE preserving sections before .rsrc
    out = bytearray(pe[: rsrc_sec["raddr"]])
    out.extend(new_rsrc_raw)

    # Align next section virtual/raw address to max(file_align, sec_align) as original
    def align_up(val: int, al: int) -> int:
        return (val + al - 1) & ~(al - 1)

    next_vaddr = align_up(rsrc_sec["vaddr"] + new_rsrc_vsize, sec_align)
    next_raddr = len(out)

    # Update .rsrc section header
    struct.pack_into("<II", out, rsrc_sec["off"] + 8, new_rsrc_vsize, rsrc_sec["vaddr"])
    struct.pack_into("<I", out, rsrc_sec["off"] + 16, new_rsrc_rsize)
    # Update Resource DataDirectory entry (index 2)
    struct.pack_into("<II", out, dd_base + 2 * 8, rsrc_sec["vaddr"], new_rsrc_vsize)

    if reloc_sec is not None:
        reloc_bytes = pe[reloc_sec["raddr"] : reloc_sec["raddr"] + reloc_sec["rsize"]]
        out.extend(reloc_bytes)
        struct.pack_into("<IIII", out, reloc_sec["off"] + 8, reloc_sec["vsize"], next_vaddr, reloc_sec["rsize"], next_raddr)
        # Update BaseReloc DataDirectory entry (index 5)
        struct.pack_into("<II", out, dd_base + 5 * 8, next_vaddr, reloc_sec["vsize"])
        end_vaddr = align_up(next_vaddr + reloc_sec["vsize"], sec_align)
    else:
        end_vaddr = next_vaddr

    # Update SizeOfImage (+56 in OptionalHeader) and clear CheckSum (+64)
    struct.pack_into("<I", out, pe_off + 24 + 56, end_vaddr)
    struct.pack_into("<I", out, pe_off + 24 + 64, 0)
    return bytes(out)


def _rebuild_logodxe_ffs(old_ffs: bytes, new_pe: bytes) -> bytes:
    """Rebuild LogoDxe FFS keeping non-PE32 sections intact."""
    old_size = _u24_unpack(old_ffs[20:23])
    attr = old_ffs[19]
    state = old_ffs[23]
    sections = []
    s = 24
    while s + 4 <= old_size:
        ss = _u24_unpack(old_ffs[s : s + 3])
        st = old_ffs[s + 3]
        if ss < 4 or s + ss > old_size:
            break
        payload = old_ffs[s + 4 : s + ss]
        if st == EFI_SECTION_PE32:
            payload = new_pe
        sec_hdr = _u24_pack(4 + len(payload)) + bytes([st])
        sections.append(sec_hdr + payload)
        s = (s + ss + 3) & ~3

    body = bytearray()
    for i, sec in enumerate(sections):
        body.extend(sec)
        if i + 1 < len(sections):
            pad = (-len(body)) & 3
            body.extend(b"\x00" * pad)
    return _build_ffs_file(LOGO_DXE_GUID, 0x07, attr, state, bytes(body))


def patch_ovmf_fd(input_fd: str, bmp_path: str, output_fd: str) -> None:
    """Patch OVMF_CODE_4M*.fd with the given BMP splash image."""
    w, h, pixels, palette_rgb = load_bmp_as_hii_8bit(bmp_path)
    with open(input_fd, "rb") as f:
        fd = bytearray(f.read())

    lzma_pos = fd.find(LZMA_GUID)
    if lzma_pos < 4:
        raise RuntimeError(f"LZMA GUID_DEFINED section not found in {input_fd}")
    sec_off = lzma_pos - 4
    outer_ffs_off = sec_off - 24
    outer_ffs_size = _u24_unpack(fd[outer_ffs_off + 20 : outer_ffs_off + 23])
    outer_ffs_guid = bytes(fd[outer_ffs_off : outer_ffs_off + 16])
    outer_ffs_attr = fd[outer_ffs_off + 19]
    outer_ffs_state = fd[outer_ffs_off + 23]
    doff, sattr = struct.unpack_from("<HH", fd, sec_off + 20)
    old_sec_size = _u24_unpack(fd[sec_off : sec_off + 3])

    outer_fv_len, = struct.unpack_from("<Q", fd, 32)
    comp = bytes(fd[sec_off + doff : sec_off + old_sec_size])
    dec = bytearray(lzma.decompress(comp, format=lzma.FORMAT_ALONE))

    # Locate DXEFV containing LogoDxe
    logo_pos = dec.find(LOGO_DXE_GUID)
    if logo_pos < 0:
        raise RuntimeError(f"LogoDxe FFS not found in {input_fd}")

    # Find enclosing inner FV
    dxefv_off = -1
    p = 0
    while True:
        fvh = dec.find(b"_FVH", p)
        if fvh < 0:
            break
        cand = fvh - 40
        cand_len, = struct.unpack_from("<Q", dec, cand + 32)
        cand_hdr_len, = struct.unpack_from("<H", dec, cand + 48)
        if 48 <= cand_hdr_len <= 256 and cand <= logo_pos < cand + cand_len:
            dxefv_off = cand
            break
        p = fvh + 4
    if dxefv_off < 0:
        raise RuntimeError("Could not locate enclosing DXEFV for LogoDxe")

    dxefv_len, = struct.unpack_from("<Q", dec, dxefv_off + 32)
    dxefv_hdr_len, = struct.unpack_from("<H", dec, dxefv_off + 48)

    # Extract LogoDxe PE32
    logo_size = _u24_unpack(dec[logo_pos + 20 : logo_pos + 23])
    old_logo_ffs = bytes(dec[logo_pos : logo_pos + logo_size])
    pe_bytes = None
    s = logo_pos + 24
    while s + 4 <= logo_pos + logo_size:
        ss = _u24_unpack(dec[s : s + 3])
        if dec[s + 3] == EFI_SECTION_PE32:
            pe_bytes = bytes(dec[s + 4 : s + ss])
            break
        s = (s + ss + 3) & ~3
    if pe_bytes is None:
        raise RuntimeError("PE32 section missing in LogoDxe")

    new_pe = patch_logodxe_pe(pe_bytes, w, h, pixels, palette_rgb)
    new_logo_ffs = _rebuild_logodxe_ffs(old_logo_ffs, new_pe)

    # Find free space at end of DXEFV
    ext_off, = struct.unpack_from("<H", dec, dxefv_off + 52)
    if ext_off > 0:
        ext_size, = struct.unpack_from("<I", dec, dxefv_off + ext_off + 16)
        walk = (dxefv_off + ext_off + ext_size + 7) & ~7
    else:
        walk = (dxefv_off + dxefv_hdr_len + 7) & ~7
    dxefv_end = dxefv_off + dxefv_len
    free_off = -1
    while walk + 24 <= dxefv_end:
        if dec[walk : walk + 16] == b"\xFF" * 16:
            free_off = walk
            break
        fs = _u24_unpack(dec[walk + 20 : walk + 23])
        if fs < 24:
            break
        walk = (walk + fs + 7) & ~7
    if free_off < 0 or free_off + len(new_logo_ffs) > dxefv_end:
        raise RuntimeError("Insufficient free space in DXEFV for patched LogoDxe")

    # Replace old LogoDxe with an exact-size PAD FFS file so no other FFS offsets shift
    pad_ffs = _build_ffs_file(
        b"\x00" * 16,
        EFI_FV_FILETYPE_PAD,
        0x00,
        old_logo_ffs[23],
        b"\xFF" * (logo_size - 24),
    )
    dec[logo_pos : logo_pos + logo_size] = pad_ffs
    dec[free_off : free_off + len(new_logo_ffs)] = new_logo_ffs
    _recompute_fv_header_checksum(dec, dxefv_off)

    # Recompress FVMAIN_COMPACT with EDK2 LZMA-Alone header (explicit 64-bit uncompressed size)
    raw_lzma = lzma.compress(bytes(dec), format=lzma.FORMAT_ALONE)
    edk2_lzma = raw_lzma[:5] + struct.pack("<Q", len(dec)) + raw_lzma[13:]

    new_sec_hdr = _u24_pack(doff + len(edk2_lzma)) + bytes([EFI_SECTION_GUID_DEFINED]) + LZMA_GUID + struct.pack("<HH", doff, sattr)
    new_outer_body = new_sec_hdr + edk2_lzma
    new_outer_ffs = _build_ffs_file(outer_ffs_guid, 0x0B, outer_ffs_attr, outer_ffs_state, new_outer_body)

    if outer_ffs_off + len(new_outer_ffs) > outer_fv_len:
        raise RuntimeError(
            f"Patched outer FV payload ({len(new_outer_ffs)} bytes) exceeds FV capacity ({outer_fv_len} bytes)"
        )

    # Fill outer FV region from outer_ffs_off to outer_fv_len with 0xFF and write new_outer_ffs
    fd[outer_ffs_off:outer_fv_len] = b"\xFF" * (outer_fv_len - outer_ffs_off)
    fd[outer_ffs_off : outer_ffs_off + len(new_outer_ffs)] = new_outer_ffs
    _recompute_fv_header_checksum(fd, 0)

    os.makedirs(os.path.dirname(os.path.abspath(output_fd)), exist_ok=True)
    with open(output_fd, "wb") as f:
        f.write(fd)


def verify_ovmf_fd(fd_path: str) -> tuple[int, int, int]:
    """Verify patched OVMF firmware LZMA decompression, FFS checksums, and HII 8-bit logo."""
    with open(fd_path, "rb") as f:
        fd = f.read()
    fv_hdr_len, = struct.unpack_from("<H", fd, 48)
    words = struct.unpack_from(f"<{fv_hdr_len // 2}H", fd, 0)
    if sum(words) & 0xFFFF != 0:
        raise AssertionError(f"Outer FV header checksum invalid in {fd_path}")

    lzma_pos = fd.find(LZMA_GUID)
    if lzma_pos < 4:
        raise AssertionError("Missing LZMA section")
    sec_off = lzma_pos - 4
    ssize = _u24_unpack(fd[sec_off : sec_off + 3])
    doff, _ = struct.unpack_from("<HH", fd, sec_off + 20)
    comp = fd[sec_off + doff : sec_off + ssize]
    uncomp_len, = struct.unpack_from("<Q", comp, 5)
    dec = lzma.decompress(comp, format=lzma.FORMAT_ALONE)
    if len(dec) != uncomp_len:
        raise AssertionError(f"LZMA size mismatch: header={uncomp_len} actual={len(dec)}")

    # Locate active LogoDxe (type 0x07, not PAD 0xF0)
    logo_pos = dec.find(LOGO_DXE_GUID)
    if logo_pos < 0:
        raise AssertionError("Patched LogoDxe missing")
    lsize = _u24_unpack(dec[logo_pos + 20 : logo_pos + 23])
    lffs = dec[logo_pos : logo_pos + lsize]
    hdr_sum = (sum(lffs[:23]) - lffs[17]) & 0xFF
    if hdr_sum != 0:
        raise AssertionError(f"LogoDxe FFS header checksum invalid: {hdr_sum}")

    pe = None
    s = 24
    while s + 4 <= len(lffs):
        ss = _u24_unpack(lffs[s : s + 3])
        if ss < 4 or s + ss > len(lffs):
            break
        if lffs[s + 3] == EFI_SECTION_PE32:
            pe = lffs[s + 4 : s + ss]
            break
        s = (s + ss + 3) & ~3
    if pe is None:
        raise AssertionError("PE32 missing in LogoDxe")

    pe_off, = struct.unpack_from("<I", pe, 0x3C)
    num_sec, = struct.unpack_from("<H", pe, pe_off + 6)
    opt_sz, = struct.unpack_from("<H", pe, pe_off + 20)
    opt_magic, = struct.unpack_from("<H", pe, pe_off + 24)
    dd_base = pe_off + 24 + (112 if opt_magic == 0x020B else 96)
    sec_tbl = pe_off + 24 + opt_sz
    rsrc_raddr = 0
    rsrc_vaddr = 0
    reloc_vaddr = 0
    for i in range(num_sec):
        so = sec_tbl + i * 40
        sname = pe[so : so + 8].rstrip(b"\x00")
        if sname == b".rsrc":
            _, rsrc_vaddr, _, rsrc_raddr = struct.unpack_from("<IIII", pe, so + 8)
        elif sname == b".reloc":
            _, reloc_vaddr, _, _ = struct.unpack_from("<IIII", pe, so + 8)
    dd2_rva, _ = struct.unpack_from("<II", pe, dd_base + 2 * 8)
    dd5_rva, _ = struct.unpack_from("<II", pe, dd_base + 5 * 8)
    if dd2_rva != rsrc_vaddr:
        raise AssertionError(f"DataDir[2] RVA mismatch: 0x{dd2_rva:x} != 0x{rsrc_vaddr:x}")
    if reloc_vaddr and dd5_rva != reloc_vaddr:
        raise AssertionError(f"DataDir[5] RVA mismatch: 0x{dd5_rva:x} != 0x{reloc_vaddr:x}")
    data_rva, data_sz, _, _ = struct.unpack_from("<IIII", pe, rsrc_raddr + 0x60)
    hii = pe[data_rva : data_rva + data_sz]
    img_off, pal_off = struct.unpack_from("<II", hii, 24)
    bt, w, h, _ = struct.unpack_from("<BHHB", hii, 20 + img_off)
    if bt != HII_IIBT_IMAGE_8BIT or w <= 0 or h <= 0:
        raise AssertionError(f"Invalid HII image block: type=0x{bt:02x} {w}x{h}")
    # Verify at least one blue-dominant pixel in palette (BGR order: b > r).
    pal_start = 20 + pal_off + 4
    has_blue = any(hii[pal_start + i * 3] > hii[pal_start + i * 3 + 2] + 40 for i in range(1, 256))
    if not has_blue:
        raise AssertionError("Expected blue-dominant BGR palette entry in PUQ-NAS HII logo")
    return w, h, len(fd)


def main() -> None:
    parser = argparse.ArgumentParser(description="Patch OVMF LogoDxe boot splash BMP")
    parser.add_argument("--input-fd", required=True)
    parser.add_argument("--bmp", default="")
    parser.add_argument("--output-fd", default="")
    parser.add_argument("--verify", action="store_true")
    args = parser.parse_args()

    if args.verify:
        w, h, sz = verify_ovmf_fd(args.input_fd)
        print(f"Verified {args.input_fd}: {w}x{h} HII 8-bit logo ({sz} bytes)")
        return
    if not args.bmp or not args.output_fd:
        raise SystemExit("--bmp and --output-fd are required unless --verify is passed")
    patch_ovmf_fd(args.input_fd, args.bmp, args.output_fd)
    w, h, sz = verify_ovmf_fd(args.output_fd)
    print(f"Patched {args.output_fd}: {w}x{h} HII 8-bit logo ({sz} bytes)")


if __name__ == "__main__":
    main()
