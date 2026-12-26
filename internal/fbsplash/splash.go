// SPDX-License-Identifier: GPL-3.0-or-later

package fbsplash

import (
	"bytes"
	_ "embed"
	"image"
	_ "image/png"
)

//go:embed logo.png
var logoPNG []byte

// PixelFormat describes the target framebuffer pixel layout.
type PixelFormat struct {
	Width       int
	Height      int
	BitsPerPx   int
	LineLength  int
	RedOffset   int
	GreenOffset int
	BlueOffset  int
}

func decodeEmbeddedLogo() (image.Image, error) {
	img, _, err := image.Decode(bytes.NewReader(logoPNG))
	return img, err
}

// encodeScanline converts row y of img into raw framebuffer bytes according to fmtInfo.
func encodeScanline(img image.Image, y int, fmtInfo PixelFormat) []byte {
	b := img.Bounds()
	w := b.Dx()
	bpp := fmtInfo.BitsPerPx / 8
	if bpp <= 0 {
		return nil
	}
	row := make([]byte, w*bpp)
	srcY := b.Min.Y + y

	for x := 0; x < w; x++ {
		r16, g16, b16, a16 := img.At(b.Min.X+x, srcY).RGBA()
		// Pre-composite onto black if alpha is present.
		var r, g, bl uint8
		if a16 == 0xffff {
			r = uint8(r16 >> 8)
			g = uint8(g16 >> 8)
			bl = uint8(b16 >> 8)
		} else if a16 > 0 {
			r = uint8((r16 * a16 / 0xffff) >> 8)
			g = uint8((g16 * a16 / 0xffff) >> 8)
			bl = uint8((b16 * a16 / 0xffff) >> 8)
		}

		off := x * bpp
		switch fmtInfo.BitsPerPx {
		case 32:
			var px uint32
			px |= uint32(r) << fmtInfo.RedOffset
			px |= uint32(g) << fmtInfo.GreenOffset
			px |= uint32(bl) << fmtInfo.BlueOffset
			row[off+0] = byte(px)
			row[off+1] = byte(px >> 8)
			row[off+2] = byte(px >> 16)
			row[off+3] = byte(px >> 24)
		case 24:
			if fmtInfo.RedOffset == 16 {
				row[off+0] = bl
				row[off+1] = g
				row[off+2] = r
			} else {
				row[off+0] = r
				row[off+1] = g
				row[off+2] = bl
			}
		case 16:
			v := uint16((uint16(r>>3) << 11) | (uint16(g>>2) << 5) | uint16(bl>>3))
			row[off+0] = byte(v)
			row[off+1] = byte(v >> 8)
		}
	}
	return row
}
