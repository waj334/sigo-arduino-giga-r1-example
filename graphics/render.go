package graphics

import (
	"asset"
	"unsafe"

	"pkg.si-go.dev/chip/arm/cortexm/platform/st/stm32h7x7/cm7/hal/dma2d"
	regdma2d "pkg.si-go.dev/chip/arm/cortexm/platform/st/stm32h7x7/cm7/reg/dma2d"
	"pkg.si-go.dev/chip/core/hal"
	"pkg.si-go.dev/drivers/core/display"
)

// DrawAssetCentered draws src in the middle of dst.
func DrawAssetCentered(dst display.Surface, src asset.Asset) error {
	x := (dst.Width - int(src.Width())) / 2
	y := (dst.Height - int(src.Height())) / 2
	return DrawAsset(dst, src, x, y)
}

// DrawAsset draws src on dst with its top-left corner at (x, y), ignoring any
// rotation. The asset must lie entirely inside dst.
func DrawAsset(dst display.Surface, src asset.Asset, x, y int) error {
	return drawAssetRegion(dst, src, display.Rect{W: src.Width(), H: src.Height()}, x, y)
}

// DrawImageCentered draws img in the middle of the canvas.
func DrawImageCentered(dst Canvas, img *Image) error {
	x := (dst.Width() - img.Width()) / 2
	y := (dst.Height() - img.Height()) / 2
	return DrawImage(dst, img, x, y)
}

// DrawImage draws img upright on the canvas with its top-left corner at the
// logical position (x, y), using the variant of img that matches the
// canvas rotation. Parts outside the canvas are clipped.
func DrawImage(dst Canvas, img *Image, x, y int) error {
	w, h := img.Width(), img.Height()
	d, sx, sy, ok := dst.clip(display.Rect{X: x, Y: y, W: w, H: h})
	if !ok {
		return nil
	}

	src := dst.Rotation.MapRect(display.Rect{X: sx, Y: sy, W: d.W, H: d.H}, w, h)
	p := dst.physical(d)
	return drawAssetRegion(dst.Surface, img[dst.Rotation&3], src, p.X, p.Y)
}

// drawAssetRegion copies (or blends, when src has alpha) the region r of src
// to dst at (x, y). Both rectangles must lie inside their surfaces.
func drawAssetRegion(dst display.Surface, src asset.Asset, r display.Rect, x, y int) error {
	if r.X < 0 || r.Y < 0 || r.W <= 0 || r.H <= 0 ||
		r.X+r.W > src.Width() || r.Y+r.H > src.Height() {
		return display.ErrInvalidSurface
	}
	if x < 0 || y < 0 || x+r.W > dst.Width || y+r.H > dst.Height {
		return display.ErrInvalidSurface
	}

	dstFmt, dstBPP, err := surfaceDMA2DFormat(dst.Format)
	if err != nil {
		return err
	}

	srcFmt, srcBPP, hasAlpha, err := assetDMA2DFormat(src.Format())
	if err != nil {
		return err
	}

	w := uint16(r.W)
	h := uint16(r.H)

	srcData := src.Data()
	if len(srcData) == 0 {
		return asset.ErrInvalidData
	}

	srcAddr := uintptr(unsafe.Pointer(&srcData[0])) +
		uintptr(r.Y*src.Stride()) +
		uintptr(r.X*srcBPP)
	dstAddr := uintptr(dst.Ptr) +
		uintptr(y*dst.Stride) +
		uintptr(x*dstBPP)

	srcStridePixels := int(src.Stride()) / srcBPP
	dstStridePixels := dst.Stride / dstBPP

	srcLineOffset := uint16(srcStridePixels - r.W)
	dstLineOffset := uint16(dstStridePixels - r.W)

	// DMA2D rejects a new transfer while one is still in flight.
	if err := dma2d.DMA2D.Wait(); err != hal.NoError {
		return err
	}

	dstTarget := dma2d.Target{
		Addr:       dstAddr,
		Format:     dstFmt,
		LineOffset: dstLineOffset,
	}

	if hasAlpha {
		if err := dma2d.DMA2D.Blend(
			dma2d.BlendSource{
				Addr:       srcAddr,
				Format:     srcFmt,
				LineOffset: srcLineOffset,
				AlphaMode:  dma2d.AlphaNoModify,
				Alpha:      0xFF,
			},
			dma2d.BlendSource{
				Addr:       dstAddr,
				Format:     dstFmt,
				LineOffset: dstLineOffset,
				AlphaMode:  dma2d.AlphaNoModify,
				Alpha:      0xFF,
			},
			dstTarget,
			w,
			h,
		); err != hal.NoError {
			return err
		}
		return nil
	}

	srcSource := dma2d.Source{
		Addr:       srcAddr,
		Format:     srcFmt,
		LineOffset: srcLineOffset,
	}

	if srcFmt == dstFmt {
		if err := dma2d.DMA2D.Copy(srcSource, dstTarget, w, h); err != hal.NoError {
			return err
		}
		return nil
	}

	if err := dma2d.DMA2D.Convert(srcSource, dstTarget, w, h); err != hal.NoError {
		return err
	}
	return nil
}


func surfaceDMA2DFormat(format display.PixelFormat) (dma2d.Format, int, error) {
	switch format {
	case display.RGB565:
		return dma2d.FormatRGB565, 2, nil
	case display.RGB888:
		return dma2d.FormatRGB888, 3, nil
	case display.XRGB8888, display.ARGB8888:
		return dma2d.FormatARGB8888, 4, nil
	default:
		return 0, 0, display.ErrInvalidSurface
	}
}

func assetDMA2DFormat(format asset.Format) (fmt dma2d.Format, bpp int, hasAlpha bool, err error) {
	switch format {
	case asset.FormatRGB565:
		return dma2d.FormatRGB565, 2, false, nil
	case asset.FormatRGB888:
		return dma2d.FormatRGB888, 3, false, nil
	case asset.FormatARGB8888:
		return dma2d.FormatARGB8888, 4, true, nil
	case asset.FormatARGB4444:
		return dma2d.FormatARGB4444, 2, true, nil
	case asset.FormatARGB1555:
		return dma2d.FormatARGB1555, 2, true, nil
	default:
		return 0, 0, false, asset.ErrInvalidFormat
	}
}

// Font is a fixed-width bitmap font backed by an A8 glyph atlas. The upright
// atlas is a grid of CellWidth x CellHeight cells, Columns cells per row,
// holding the glyphs First..Last in code point order; the other Atlas
// entries are that sheet rotated, so text can be drawn in any orientation.
type Font struct {
	Atlas      Image
	CellWidth  int
	CellHeight int
	Columns    int
	First      byte
	Last       byte

	// Fallback is drawn for bytes outside First..Last. Zero skips them.
	Fallback byte

	// An optional RAM copy of one atlas rotation, see CacheAtlas.
	cache    []byte
	cacheRot Rotation
}

// CacheAtlas copies the atlas variant for rotation r into buf, which should
// be fast CPU-readable RAM, and uses that copy whenever the CPU reads glyphs
// for r (as AlphaLayer.DrawText does). Reading the atlas straight from
// memory-mapped QSPI flash is far slower. It reports false, leaving any
// previous cache in place, if buf is too small.
func (f *Font) CacheAtlas(r Rotation, buf []byte) bool {
	r &= 3
	src := f.Atlas[r].Data()
	n := f.Atlas[r].Stride() * f.Atlas[r].Height()
	if len(buf) < n || len(src) < n {
		return false
	}
	copy(buf, src[:n])
	f.cache = buf[:n]
	f.cacheRot = r
	return true
}

// atlasData returns the atlas pixels and row stride for rotation r,
// preferring the RAM cache.
func (f *Font) atlasData(r Rotation) ([]byte, int) {
	if f.cache != nil && f.cacheRot == r {
		return f.cache, f.Atlas[r].Stride()
	}
	return f.Atlas[r].Data(), f.Atlas[r].Stride()
}

// glyph returns the position of c's cell in the upright atlas, or ok=false
// when c has no glyph (or is a space, which draws nothing).
func (f *Font) glyph(c byte) (x, y int, ok bool) {
	if c < f.First || c > f.Last {
		if f.Fallback == 0 {
			return 0, 0, false
		}
		c = f.Fallback
	}
	if c == ' ' {
		return 0, 0, false
	}

	i := int(c - f.First)
	return (i % f.Columns) * f.CellWidth, (i / f.Columns) * f.CellHeight, true
}

// DrawText draws text upright on the canvas with its top-left corner at the
// logical position (x, y), one byte per glyph cell. color is ARGB8888: the
// RGB part is the text color and the alpha byte scales the glyphs' own
// antialiased coverage, so 0xFF... is opaque and lower values draw
// translucent text over whatever is already on the canvas. Glyphs that fall
// partly outside the canvas are clipped. It returns the logical x position
// just after the last cell.
func DrawText(dst Canvas, f *Font, x, y int, text string, color uint32) (int, error) {
	atlas := f.Atlas[dst.Rotation&3]
	if atlas.Format() != asset.FormatA8 {
		return x, asset.ErrInvalidFormat
	}
	data := atlas.Data()
	if len(data) == 0 {
		return x, asset.ErrInvalidData
	}
	base := uintptr(unsafe.Pointer(&data[0]))
	stride := atlas.Stride()
	aw, ah := f.Atlas.Width(), f.Atlas.Height()

	for i := 0; i < len(text); i++ {
		gx, gy, ok := f.glyph(text[i])
		if ok {
			d, sx, sy, visible := dst.clip(display.Rect{X: x, Y: y, W: f.CellWidth, H: f.CellHeight})
			if visible {
				src := dst.Rotation.MapRect(display.Rect{X: gx + sx, Y: gy + sy, W: d.W, H: d.H}, aw, ah)
				addr := base + uintptr(src.Y*stride+src.X)
				if err := blendA8(dst.Surface, addr, stride, dst.physical(d), color); err != nil {
					return x, err
				}
			}
		}
		x += f.CellWidth
	}
	return x, nil
}

// FillRect fills the logical w x h rectangle at (x, y) of the canvas with
// an opaque color, given as 0x00RRGGBB.
func FillRect(dst Canvas, x, y, w, h int, color uint32) error {
	d, _, _, ok := dst.clip(display.Rect{X: x, Y: y, W: w, H: h})
	if !ok {
		return nil
	}
	p := dst.physical(d)
	s := dst.Surface

	dstFmt, dstBPP, err := surfaceDMA2DFormat(s.Format)
	if err != nil {
		return err
	}

	if err := dma2d.DMA2D.Wait(); err != hal.NoError {
		return err
	}
	if err := dma2d.DMA2D.Fill(
		dma2d.Target{
			Addr:       uintptr(s.Ptr) + uintptr(p.Y*s.Stride) + uintptr(p.X*dstBPP),
			Format:     dstFmt,
			LineOffset: uint16(s.Stride/dstBPP - p.W),
		},
		uint16(p.W), uint16(p.H), color,
	); err != hal.NoError {
		return err
	}
	return nil
}

// BlendColor returns the opaque color (0x00RRGGBB) that results from
// blending the ARGB8888 color fg over the opaque color bg, using the same
// arithmetic as DMA2D. Filling with it gives the same pixels as FillRectAlpha
// over a solid bg, without reading the framebuffer.
func BlendColor(fg, bg uint32) uint32 {
	a := fg >> 24
	var out uint32
	for shift := 0; shift <= 16; shift += 8 {
		f := (fg >> shift) & 0xFF
		b := (bg >> shift) & 0xFF
		out |= ((f*a + b*(255-a)) / 255) << shift
	}
	return out
}

// FillRectAlpha blends a solid color over the logical w x h rectangle at
// (x, y) of the canvas. color is ARGB8888, with the alpha byte giving the
// fill's opacity.
func FillRectAlpha(dst Canvas, x, y, w, h int, color uint32) error {
	d, _, _, ok := dst.clip(display.Rect{X: x, Y: y, W: w, H: h})
	if !ok {
		return nil
	}
	p := dst.physical(d)
	s := dst.Surface

	dstFmt, dstBPP, err := surfaceDMA2DFormat(s.Format)
	if err != nil {
		return err
	}

	dstAddr := uintptr(s.Ptr) + uintptr(p.Y*s.Stride) + uintptr(p.X*dstBPP)
	dstLineOffset := uint16(s.Stride/dstBPP - p.W)

	// AlphaReplace makes DMA2D ignore the A8 foreground's pixel values and
	// use the constant alpha with FGCOLR, so any readable memory of the
	// right geometry will do as the "mask". The destination rectangle itself
	// is used: read as A8 with this line offset it stays inside each row.
	return blend(
		dma2d.BlendSource{
			Addr:       dstAddr,
			Format:     dma2d.FormatA8,
			LineOffset: uint16(s.Stride - p.W),
			AlphaMode:  dma2d.AlphaReplace,
			Alpha:      uint8(color >> 24),
		},
		dstAddr, dstFmt, dstLineOffset, uint16(p.W), uint16(p.H), color,
	)
}

// blendA8 blends the A8 coverage mask at src (stride bytes per row) onto the
// physical rectangle r of dst, tinted with the ARGB8888 color. r must lie
// inside dst.
func blendA8(dst display.Surface, src uintptr, stride int, r display.Rect, color uint32) error {
	dstFmt, dstBPP, err := surfaceDMA2DFormat(dst.Format)
	if err != nil {
		return err
	}

	dstAddr := uintptr(dst.Ptr) + uintptr(r.Y*dst.Stride) + uintptr(r.X*dstBPP)

	return blend(
		dma2d.BlendSource{
			Addr:       src,
			Format:     dma2d.FormatA8,
			LineOffset: uint16(stride - r.W),
			AlphaMode:  dma2d.AlphaCombine,
			Alpha:      uint8(color >> 24),
		},
		dstAddr, dstFmt, uint16(dst.Stride/dstBPP-r.W), uint16(r.W), uint16(r.H), color,
	)
}

// blend runs an A8-foreground blend of fg over the destination region, using
// the RGB part of color as the foreground color. The destination doubles as
// the background layer.
func blend(fg dma2d.BlendSource, dstAddr uintptr, dstFmt dma2d.Format, dstLineOffset, w, h uint16, color uint32) error {
	// DMA2D runs one transfer at a time and rejects a new one while busy,
	// and FGCOLR must not change under an in-flight transfer.
	if err := dma2d.DMA2D.Wait(); err != hal.NoError {
		return err
	}

	// The HAL's BlendSource has no field for the A8/A4 foreground color, so
	// program FGCOLR directly. Blend does not touch it.
	regdma2d.Dma2d.Fgcolr.Store(color & 0x00FFFFFF)

	if err := dma2d.DMA2D.Blend(
		fg,
		dma2d.BlendSource{
			Addr:       dstAddr,
			Format:     dstFmt,
			LineOffset: dstLineOffset,
			AlphaMode:  dma2d.AlphaNoModify,
			Alpha:      0xFF,
		},
		dma2d.Target{
			Addr:       dstAddr,
			Format:     dstFmt,
			LineOffset: dstLineOffset,
		},
		w,
		h,
	); err != hal.NoError {
		return err
	}
	return nil
}
