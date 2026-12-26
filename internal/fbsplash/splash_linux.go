// SPDX-License-Identifier: GPL-3.0-or-later
//go:build linux

package fbsplash

import (
	"encoding/binary"
	"fmt"
	"os"
	"strconv"
	"strings"
	"syscall"
	"unsafe"
)

const (
	fbGetVScreenInfo = 0x4600
	fbGetFScreenInfo = 0x4602
)

// RenderDefault draws the embedded PUQ-NAS logo onto /dev/fb0 at (24, 12)
// when tty1/tty0 is the active console.
func RenderDefault() error {
	if active, err := os.ReadFile("/sys/class/tty/tty0/active"); err == nil {
		vt := strings.TrimSpace(string(active))
		if vt != "" && vt != "tty1" && vt != "tty0" {
			return nil
		}
	}

	fb, err := os.OpenFile("/dev/fb0", os.O_RDWR, 0)
	if err != nil {
		return err
	}
	defer func() { _ = fb.Close() }()

	fmtInfo, err := queryFBFormat(fb.Fd())
	if err != nil {
		return err
	}

	img, err := decodeEmbeddedLogo()
	if err != nil {
		return err
	}

	b := img.Bounds()
	xOff, yOff := 24, 12
	if xOff+b.Dx() > fmtInfo.Width || yOff+b.Dy() > fmtInfo.Height {
		return fmt.Errorf("framebuffer %dx%d too small for %dx%d logo", fmtInfo.Width, fmtInfo.Height, b.Dx(), b.Dy())
	}

	bpp := fmtInfo.BitsPerPx / 8
	if bpp <= 0 {
		return fmt.Errorf("unsupported bpp %d", fmtInfo.BitsPerPx)
	}

	for y := 0; y < b.Dy(); y++ {
		row := encodeScanline(img, y, fmtInfo)
		if len(row) == 0 {
			continue
		}
		fileOff := int64(yOff+y)*int64(fmtInfo.LineLength) + int64(xOff)*int64(bpp)
		if _, err := fb.WriteAt(row, fileOff); err != nil {
			return err
		}
	}
	return nil
}

func queryFBFormat(fd uintptr) (PixelFormat, error) {
	var varBuf [160]byte
	var fixBuf [80]byte

	_, _, e1 := syscall.Syscall(syscall.SYS_IOCTL, fd, fbGetVScreenInfo, uintptr(unsafe.Pointer(&varBuf[0])))
	_, _, e2 := syscall.Syscall(syscall.SYS_IOCTL, fd, fbGetFScreenInfo, uintptr(unsafe.Pointer(&fixBuf[0])))

	if e1 == 0 && e2 == 0 {
		width := int(binary.LittleEndian.Uint32(varBuf[0:4]))
		height := int(binary.LittleEndian.Uint32(varBuf[4:8]))
		bpp := int(binary.LittleEndian.Uint32(varBuf[24:28]))
		redOff := int(binary.LittleEndian.Uint32(varBuf[32:36]))
		greenOff := int(binary.LittleEndian.Uint32(varBuf[44:48]))
		blueOff := int(binary.LittleEndian.Uint32(varBuf[56:60]))
		// On 64-bit Linux fb_fix_screeninfo has line_length at offset 48 (after 16B id + 8B smem_start + 4B smem_len + 4B type + 4B type_aux + 4B visual + 2B xpanstep + 2B ypanstep + 2B ywrapstep + 2B pad = 48).
		lineLen := int(binary.LittleEndian.Uint32(fixBuf[48:52]))
		if lineLen == 0 && width > 0 && bpp > 0 {
			lineLen = width * (bpp / 8)
		}
		if redOff == 0 && greenOff == 0 && blueOff == 0 && bpp == 32 {
			redOff, greenOff, blueOff = 16, 8, 0
		}
		return PixelFormat{
			Width:       width,
			Height:      height,
			BitsPerPx:   bpp,
			LineLength:  lineLen,
			RedOffset:   redOff,
			GreenOffset: greenOff,
			BlueOffset:  blueOff,
		}, nil
	}

	// Sysfs fallback.
	vsizeRaw, err := os.ReadFile("/sys/class/graphics/fb0/virtual_size")
	if err != nil {
		return PixelFormat{}, err
	}
	parts := strings.Split(strings.TrimSpace(string(vsizeRaw)), ",")
	if len(parts) != 2 {
		return PixelFormat{}, fmt.Errorf("unexpected fb0 virtual_size %q", string(vsizeRaw))
	}
	w, _ := strconv.Atoi(parts[0])
	h, _ := strconv.Atoi(parts[1])
	bppRaw, _ := os.ReadFile("/sys/class/graphics/fb0/bits_per_pixel")
	bpp, _ := strconv.Atoi(strings.TrimSpace(string(bppRaw)))
	if bpp == 0 {
		bpp = 32
	}
	strideRaw, _ := os.ReadFile("/sys/class/graphics/fb0/stride")
	stride, _ := strconv.Atoi(strings.TrimSpace(string(strideRaw)))
	if stride == 0 {
		stride = w * (bpp / 8)
	}
	return PixelFormat{
		Width:       w,
		Height:      h,
		BitsPerPx:   bpp,
		LineLength:  stride,
		RedOffset:   16,
		GreenOffset: 8,
		BlueOffset:  0,
	}, nil
}
