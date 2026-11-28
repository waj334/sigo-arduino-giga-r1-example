package graphics

import (
	"unsafe"

	"pkg.si-go.dev/drivers/core/display"
)

// AlphaLayer is an A8 coverage buffer for a logical rectangle of a canvas.
// It is stored in the canvas' physical orientation, so the CPU draws into it
// once and DMA2D can then blend any part of it onto the canvas in a single
// transfer. Use it for content that changes less often than it is drawn,
// such as text.
//
// The buffer must be readable by DMA2D (not DTCM) and, if it is in
// cacheable memory, cleaned before blending; the SDRAM heap is neither.
type AlphaLayer struct {
	canvas Canvas
	rect   display.Rect // logical, on canvas
	phys   display.Rect // rect on the physical surface
	buf    []byte       // phys.W * phys.H, row-major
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

// inside reports whether the logical rectangle r lies within the layer.
func (l *AlphaLayer) inside(r display.Rect) bool {
	return r.W > 0 && r.H > 0 &&
		r.X >= l.rect.X && r.Y >= l.rect.Y &&
		r.X+r.W <= l.rect.X+l.rect.W && r.Y+r.H <= l.rect.Y+l.rect.H
}

// Clear sets the logical rectangle r (canvas coordinates) to transparent.
// Parts outside the layer are ignored.
func (l *AlphaLayer) Clear(r display.Rect) {
	r, ok := intersect(r, l.rect)
	if !ok {
		return
	}
	p := l.local(r)
	for y := p.Y; y < p.Y+p.H; y++ {
		clear(l.buf[y*l.phys.W+p.X : y*l.phys.W+p.X+p.W])
	}
}

// DrawText writes the glyph coverage of text into the layer with the top-left
// corner of the first cell at logical canvas position (x, y), replacing what
// was there. Spaces and other glyph-less bytes clear their cell. Cells that
// do not fit entirely inside the layer are skipped.
func (l *AlphaLayer) DrawText(f *Font, x, y int, text string) {
	rot := l.canvas.Rotation & 3
	data, stride := f.atlasData(rot)
	if len(data) == 0 {
		return
	}
	aw, ah := f.Atlas.Width(), f.Atlas.Height()

	for i := 0; i < len(text); i++ {
		cell := display.Rect{X: x, Y: y, W: f.CellWidth, H: f.CellHeight}
		x += f.CellWidth
		if !l.inside(cell) {
			continue
		}

		p := l.local(cell)
		gx, gy, ok := f.glyph(text[i])
		if !ok {
			for row := p.Y; row < p.Y+p.H; row++ {
				clear(l.buf[row*l.phys.W+p.X : row*l.phys.W+p.X+p.W])
			}
			continue
		}

		s := rot.MapRect(display.Rect{X: gx, Y: gy, W: f.CellWidth, H: f.CellHeight}, aw, ah)
		for row := 0; row < p.H; row++ {
			d := (p.Y+row)*l.phys.W + p.X
			o := (s.Y+row)*stride + s.X
			copy(l.buf[d:d+p.W], data[o:o+s.W])
		}
	}
}

// Blend blends the logical rectangle r of the layer (canvas coordinates) onto
// dst at the same position, tinted with the ARGB8888 color as in DrawText.
// dst must have the layer's geometry and rotation (see Matches).
func (l *AlphaLayer) Blend(dst Canvas, r display.Rect, color uint32) error {
	r, ok := intersect(r, l.rect)
	if !ok {
		return nil
	}
	p := l.local(r)
	addr := uintptr(unsafe.Pointer(&l.buf[0])) + uintptr(p.Y*l.phys.W+p.X)
	return blendA8(dst.Surface, addr, l.phys.W, dst.physical(r), color)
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
