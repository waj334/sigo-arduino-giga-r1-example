package main

import (
	"unsafe"

	"pkg.si-go.dev/chip/arm/cortexm/platform/st/stm32h7x7/cm7/hal/dma2d"
	"pkg.si-go.dev/chip/core/hal"
	coredisplay "pkg.si-go.dev/drivers/core/display"
	// coredisplay is your existing surface package — keep your current import.
	// rgb565 is assumed to already exist in this package.
)

// bytesPerPixel for the RGB565 framebuffers these helpers operate on.
const bytesPerPixel = 2

// fillRect fills the w×h rectangle at (x, y) of the RGB565 surface with color
// using the DMA2D register-to-memory engine, then waits for completion, so the
// peripheral is free for the next fill.
//
// dma2d.DMA2D.Configure must have been called once during init. The surface
// memory must be coherent with respect to DMA2D (non-cacheable, or cleaned by
// the caller) — see the DMA2D package documentation.
func fillRect(s coredisplay.Surface, x, y, w, h int, color uint32) hal.Error {
	if w <= 0 || h <= 0 {
		return hal.NoError
	}

	fb := s.Bytes()
	base := uintptr(unsafe.Pointer(&fb[0]))
	bpp, err := coredisplay.BytesPerPixel(s.Format)
	if err != nil {
		return hal.NoError
	}

	dst := dma2d.Target{
		Addr:       base + uintptr(y*s.Stride+x*bpp),
		LineOffset: uint16(s.Stride/bpp - w),
	}

	switch s.Format {
	case coredisplay.RGB565:
		dst.Format = dma2d.FormatRGB565
	case coredisplay.RGB888:
		dst.Format = dma2d.FormatRGB888
	case coredisplay.XRGB8888, coredisplay.ARGB8888:
		dst.Format = dma2d.FormatARGB8888
	default:
		return coredisplay.ErrInvalidSurface
	}

	if err := dma2d.DMA2D.Fill(dst, uint16(w), uint16(h), color); err != hal.NoError {
		return err
	}

	dma2d.DMA2D.Wait()
	return hal.NoError
}

// fillTestPattern draws four full-height vertical colour bars: red, green,
// blue, white from left to right.
func fillTestPattern(surface coredisplay.Surface) error {
	red := rgb565(255, 0, 0)
	green := rgb565(0, 255, 0)
	blue := rgb565(0, 0, 255)
	white := rgb565(255, 255, 255)

	x1 := surface.Width / 4
	x2 := surface.Width / 2
	x3 := 3 * surface.Width / 4

	if err := fillRect(surface, 0, 0, x1, surface.Height, uint32(red)); err != hal.NoError {
		return err
	}

	if err := fillRect(surface, x1, 0, x2-x1, surface.Height, uint32(green)); err != hal.NoError {
		return err
	}

	if err := fillRect(surface, x2, 0, x3-x2, surface.Height, uint32(blue)); err != hal.NoError {
		return err
	}

	if err := fillRect(surface, x3, 0, surface.Width-x3, surface.Height, uint32(white)); err != hal.NoError {
		return err
	}

	return nil
}

// fillQuadrants draws the four screen quadrants: red top-left, green
// top-right, blue bottom-left, white bottom-right.
func fillQuadrants(s coredisplay.Surface) error {
	hw := s.Width / 2
	hh := s.Height / 2

	if err := fillRect(s, 0, 0, hw, hh, 0xf800); err != hal.NoError {
		return err
	}

	if err := fillRect(s, hw, 0, s.Width-hw, hh, 0x07e0); err != hal.NoError {
		return err
	}

	if err := fillRect(s, 0, hh, hw, s.Height-hh, 0x001f); err != hal.NoError {
		return err
	}

	if err := fillRect(s, hw, hh, s.Width-hw, s.Height-hh, 0xffff); err != hal.NoError {
		return err
	}

	return nil
}

// fillColumnRuler draws a blue/green split with red tick marks every 60
// columns and white edge markers on the first and last columns.
//
// The pattern is built by overdrawing, the lowest priority first: the two half-width
// background fills, then the single-column red ticks, then the single-column
// white edges. Later fills win, reproducing the original switch precedence
// (edge > tick > half).
func fillColumnRuler(s coredisplay.Surface) error {
	hw := s.Width / 2

	// Background halves.
	if err := fillRect(s, 0, 0, hw, s.Height, 0x001f); err != hal.NoError {
		return err
	}

	if err := fillRect(s, hw, 0, s.Width-hw, s.Height, 0x07e0); err != hal.NoError {
		return err
	}

	// Red ticks every 60 columns. Column 0 is a multiple of 60 but is left to
	// the edge marker below, so the loop starts at 60.
	for x := 60; x < s.Width; x += 60 {
		if err := fillRect(s, x, 0, 1, s.Height, 0xf800); err != hal.NoError {
			return err
		}
	}

	// White edge markers on the first and last columns.
	if err := fillRect(s, 0, 0, 1, s.Height, 0xfff4); err != hal.NoError {
		return err
	}

	if err := fillRect(s, s.Width-1, 0, 1, s.Height, 0xfff4); err != hal.NoError {
		return err
	}

	return nil
}

func rgb565(r, g, b byte) uint16 {
	return (uint16(r&0xF8) << 8) |
		(uint16(g&0xFC) << 3) |
		(uint16(b) >> 3)
}
