package graphics

import (
	"unsafe"

	"pkg.si-go.dev/chip/arm/cortexm"
	"pkg.si-go.dev/drivers/core/display"
)

// AlphaLayer is an A8 coverage buffer for a logical rectangle of a canvas.
// It is stored in the canvas' physical orientation, so the CPU draws into it
// once and DMA2D can then blend any part of it onto the canvas in a single
// transfer. Use it for content that changes less often than it is drawn,
// such as text.
//
// The buffer must be readable by DMA2D (not DTCM). When modified, BlendAt
// cleans the buffer from D-cache before starting DMA2D so heap-allocated
// layers in cached SDRAM remain coherent.
type AlphaLayer struct {
	canvas Canvas
	rect   display.Rect // logical, on canvas
	phys   display.Rect // rect on the physical surface
	buf    []byte       // phys.W * phys.H, row-major
	dirty  bool
}

// NewAlphaLayer returns a cleared layer covering rect of c. rect must lie
// inside the canvas.
func NewAlphaLayer(c Canvas, rect display.Rect) *AlphaLayer {
	if clipped, _, _, ok := c.clip(rect); !ok || clipped != rect {
		return nil
	}
	p := c.physical(rect)
	return &AlphaLayer{
		canvas: c,
		rect:   rect,
		phys:   p,
		buf:    make([]byte, p.W*p.H),
		dirty:  true,
	}
}

// NewAlphaLayerWithBuffer returns a cleared layer covering rect of c, backed
// by buf. buf must be at least rect.W*rect.H bytes and reside in DMA2D-readable
// memory (not DTCM).
func NewAlphaLayerWithBuffer(c Canvas, rect display.Rect, buf []byte) *AlphaLayer {
	if clipped, _, _, ok := c.clip(rect); !ok || clipped != rect {
		return nil
	}
	p := c.physical(rect)
	n := p.W * p.H
	if len(buf) < n {
		return nil
	}
	b := buf[:n]
	clearBytes(unsafe.Pointer(&b[0]), n)
	return &AlphaLayer{
		canvas: c,
		rect:   rect,
		phys:   p,
		buf:    b,
		dirty:  true,
	}
}

// Matches reports whether the layer was made for rect of a canvas with the
// same geometry and rotation as c, so it can be blended onto c.
func (l *AlphaLayer) Matches(c Canvas, rect display.Rect) bool {
	return l != nil && l.rect == rect &&
		l.canvas.Rotation == c.Rotation &&
		l.canvas.Surface.Width == c.Surface.Width &&
		l.canvas.Surface.Height == c.Surface.Height
}

// local maps a logical canvas rectangle inside the layer to its physical
// rectangle relative to the start of the buffer.
func (l *AlphaLayer) local(r display.Rect) display.Rect {
	p := l.canvas.physical(r)
	p.X -= l.phys.X
	p.Y -= l.phys.Y
	return p
}

// clearBytes zeroes n bytes starting at ptr using 32-bit stores where aligned.
func clearBytes(ptr unsafe.Pointer, n int) {
	for n > 0 && uintptr(ptr)&3 != 0 {
		*(*byte)(ptr) = 0
		ptr = unsafe.Add(ptr, 1)
		n--
	}
	for n >= 16 {
		*(*uint32)(ptr) = 0
		*(*uint32)(unsafe.Add(ptr, 4)) = 0
		*(*uint32)(unsafe.Add(ptr, 8)) = 0
		*(*uint32)(unsafe.Add(ptr, 12)) = 0
		ptr = unsafe.Add(ptr, 16)
		n -= 16
	}
	for n >= 4 {
		*(*uint32)(ptr) = 0
		ptr = unsafe.Add(ptr, 4)
		n -= 4
	}
	for n > 0 {
		*(*byte)(ptr) = 0
		ptr = unsafe.Add(ptr, 1)
		n--
	}
}

// Clear sets the logical rectangle r (canvas coordinates) to transparent.
// Parts outside the layer are ignored.
func (l *AlphaLayer) Clear(r display.Rect) {
	r, ok := intersect(r, l.rect)
	if !ok {
		return
	}
	l.dirty = true
	p := l.local(r)
	base := unsafe.Pointer(&l.buf[0])
	stride := l.phys.W
	if p.X == 0 && p.W == stride {
		clearBytes(unsafe.Add(base, p.Y*stride), p.H*stride)
		return
	}
	rowPtr := unsafe.Add(base, p.Y*stride+p.X)
	for y := 0; y < p.H; y++ {
		clearBytes(rowPtr, p.W)
		rowPtr = unsafe.Add(rowPtr, stride)
	}
}

// DrawText writes the glyph coverage of text into the layer with the top-left
// corner of the first cell at logical canvas position (x, y), replacing what
// was there. Spaces and other glyph-less bytes clear their cell. Cells that
// do not fit entirely inside the layer are skipped.
func (l *AlphaLayer) DrawText(f *Font, x, y int, text string) {
	n := len(text)
	cw, ch := f.CellWidth, f.CellHeight
	if n == 0 || cw <= 0 || ch <= 0 {
		return
	}
	if y < l.rect.Y || y+ch > l.rect.Y+l.rect.H {
		return
	}

	// Clip the character span to cells that lie completely inside l.rect.
	start := 0
	if x < l.rect.X {
		skip := (l.rect.X - x + cw - 1) / cw
		start = skip
		x += skip * cw
	}
	if start >= n {
		return
	}
	maxChars := (l.rect.X + l.rect.W - x) / cw
	if maxChars <= 0 {
		return
	}
	end := start + maxChars
	if end > n {
		end = n
	}

	l.dirty = true
	rot := l.canvas.Rotation & 3
	data, srcStride := f.atlasData(rot)
	if len(data) == 0 {
		return
	}
	aw, ah := f.Atlas.Width(), f.Atlas.Height()

	p := l.local(display.Rect{X: x, Y: y, W: cw, H: ch})
	px, py, pw, ph := p.X, p.Y, p.W, p.H
	dstStride := l.phys.W

	var dpx, dpy int
	switch rot {
	case Rotate0:
		dpx = cw
	case Rotate90:
		dpy = cw
	case Rotate180:
		dpx = -cw
	case Rotate270:
		dpy = -cw
	}

	dstBase := unsafe.Pointer(&l.buf[0])
	srcBase := unsafe.Pointer(&data[0])
	textPtr := unsafe.Pointer(unsafe.StringData(text))
	first, last, fallback, cols := f.First, f.Last, f.Fallback, f.Columns
	aligned4 := (uintptr(dstBase)|uintptr(srcBase)|uintptr(dstStride)|uintptr(srcStride))&3 == 0

	for i := start; i < end; i++ {
		c := *(*byte)(unsafe.Add(textPtr, i))
		if c < first || c > last {
			c = fallback
		}
		dstRow := unsafe.Add(dstBase, py*dstStride+px)
		if c == 0 || c == ' ' {
			if aligned4 && px&3 == 0 && pw == 16 {
				for row := 0; row < ph; row++ {
					*(*uint32)(dstRow) = 0
					*(*uint32)(unsafe.Add(dstRow, 4)) = 0
					*(*uint32)(unsafe.Add(dstRow, 8)) = 0
					*(*uint32)(unsafe.Add(dstRow, 12)) = 0
					dstRow = unsafe.Add(dstRow, dstStride)
				}
			} else if aligned4 && px&3 == 0 && pw == 8 {
				for row := 0; row < ph; row++ {
					*(*uint32)(dstRow) = 0
					*(*uint32)(unsafe.Add(dstRow, 4)) = 0
					dstRow = unsafe.Add(dstRow, dstStride)
				}
			} else {
				for row := 0; row < ph; row++ {
					clearBytes(dstRow, pw)
					dstRow = unsafe.Add(dstRow, dstStride)
				}
			}
		} else {
			idx := int(c - first)
			gx := (idx % cols) * cw
			gy := (idx / cols) * ch
			var sx, sy int
			switch rot {
			case Rotate90:
				sx, sy = ah-gy-ch, gx
			case Rotate180:
				sx, sy = aw-gx-cw, ah-gy-ch
			case Rotate270:
				sx, sy = gy, aw-gx-cw
			default:
				sx, sy = gx, gy
			}
			srcRow := unsafe.Add(srcBase, sy*srcStride+sx)
			if aligned4 && (px|sx)&3 == 0 && pw == 16 {
				for row := 0; row < ph; row++ {
					*(*uint32)(dstRow) = *(*uint32)(srcRow)
					*(*uint32)(unsafe.Add(dstRow, 4)) = *(*uint32)(unsafe.Add(srcRow, 4))
					*(*uint32)(unsafe.Add(dstRow, 8)) = *(*uint32)(unsafe.Add(srcRow, 8))
					*(*uint32)(unsafe.Add(dstRow, 12)) = *(*uint32)(unsafe.Add(srcRow, 12))
					dstRow = unsafe.Add(dstRow, dstStride)
					srcRow = unsafe.Add(srcRow, srcStride)
				}
			} else if aligned4 && (px|sx)&3 == 0 && pw == 8 {
				for row := 0; row < ph; row++ {
					*(*uint32)(dstRow) = *(*uint32)(srcRow)
					*(*uint32)(unsafe.Add(dstRow, 4)) = *(*uint32)(unsafe.Add(srcRow, 4))
					dstRow = unsafe.Add(dstRow, dstStride)
					srcRow = unsafe.Add(srcRow, srcStride)
				}
			} else {
				for row := 0; row < ph; row++ {
					for k := 0; k < pw; k++ {
						*(*byte)(unsafe.Add(dstRow, k)) = *(*byte)(unsafe.Add(srcRow, k))
					}
					dstRow = unsafe.Add(dstRow, dstStride)
					srcRow = unsafe.Add(srcRow, srcStride)
				}
			}
		}
		px += dpx
		py += dpy
	}
}

// BlendAt blends the logical rectangle src of the layer (layer coordinates)
// onto dst with its top-left corner at logical position (dstX, dstY), tinted
// with the ARGB8888 color as in DrawText. dst must have the layer's geometry
// and rotation (see Matches).
func (l *AlphaLayer) BlendAt(dst Canvas, src display.Rect, dstX, dstY int, color uint32) error {
	clippedSrc, ok := intersect(src, l.rect)
	if !ok {
		return nil
	}
	dstX += clippedSrc.X - src.X
	dstY += clippedSrc.Y - src.Y
	d, sx, sy, ok := dst.clip(display.Rect{X: dstX, Y: dstY, W: clippedSrc.W, H: clippedSrc.H})
	if !ok {
		return nil
	}
	clippedSrc.X += sx
	clippedSrc.Y += sy
	clippedSrc.W = d.W
	clippedSrc.H = d.H
	if l.dirty {
		cortexm.DCache{}.Clean(unsafe.Pointer(&l.buf[0]), uintptr(len(l.buf)))
		l.dirty = false
	}
	p := l.local(clippedSrc)
	addr := uintptr(unsafe.Pointer(&l.buf[0])) + uintptr(p.Y*l.phys.W+p.X)
	return blendA8(dst.Surface, addr, l.phys.W, dst.physical(d), color)
}

// Blend blends the logical rectangle r of the layer (canvas coordinates) onto
// dst at the same position, tinted with the ARGB8888 color as in DrawText.
// dst must have the layer's geometry and rotation (see Matches).
func (l *AlphaLayer) Blend(dst Canvas, r display.Rect, color uint32) error {
	return l.BlendAt(dst, r, r.X, r.Y, color)
}

// intersect returns the overlap of a and b, and whether it is non-empty.
func intersect(a, b display.Rect) (display.Rect, bool) {
	x0, y0 := max(a.X, b.X), max(a.Y, b.Y)
	x1, y1 := min(a.X+a.W, b.X+b.W), min(a.Y+a.H, b.Y+b.H)
	if x1 <= x0 || y1 <= y0 {
		return display.Rect{}, false
	}
	return display.Rect{X: x0, Y: y0, W: x1 - x0, H: y1 - y0}, true
}

// Intersect returns the overlap of a and b, and whether it is non-empty.
func Intersect(a, b display.Rect) (display.Rect, bool) {
	return intersect(a, b)
}
