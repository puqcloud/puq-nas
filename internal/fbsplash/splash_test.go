// SPDX-License-Identifier: GPL-3.0-or-later

package fbsplash

import (
	"image"
	"image/color"
	"testing"
)

func TestDecodeEmbeddedLogoAndEncodeScanline(t *testing.T) {
	img, err := decodeEmbeddedLogo()
	if err != nil {
		t.Fatalf("decodeEmbeddedLogo failed: %v", err)
	}
	b := img.Bounds()
	if b.Dx() < 200 || b.Dy() < 60 {
		t.Fatalf("unexpected embedded logo dimensions: %dx%d", b.Dx(), b.Dy())
	}

	// Verify 32bpp BGRA scanline encoding with a known pixel.
	testImg := image.NewRGBA(image.Rect(0, 0, 2, 1))
	testImg.SetRGBA(0, 0, color.RGBA{R: 0x11, G: 0x22, B: 0x33, A: 0xff})
	testImg.SetRGBA(1, 0, color.RGBA{R: 0x8b, G: 0x5c, B: 0xf6, A: 0xff})

	row32 := encodeScanline(testImg, 0, PixelFormat{
		Width: 2, Height: 1, BitsPerPx: 32, LineLength: 8,
		RedOffset: 16, GreenOffset: 8, BlueOffset: 0,
	})
	if len(row32) != 8 {
		t.Fatalf("expected 8 bytes, got %d", len(row32))
	}
	// Pixel 0 little-endian BGRA: B=0x33, G=0x22, R=0x11, A=0x00
	if row32[0] != 0x33 || row32[1] != 0x22 || row32[2] != 0x11 {
		t.Fatalf("unexpected 32bpp pixel 0: %x %x %x", row32[0], row32[1], row32[2])
	}
	if row32[4] != 0xf6 || row32[5] != 0x5c || row32[6] != 0x8b {
		t.Fatalf("unexpected 32bpp pixel 1: %x %x %x", row32[4], row32[5], row32[6])
	}

	row16 := encodeScanline(testImg, 0, PixelFormat{
		Width: 2, Height: 1, BitsPerPx: 16, LineLength: 4,
	})
	if len(row16) != 4 {
		t.Fatalf("expected 4 bytes for 16bpp, got %d", len(row16))
	}
}
