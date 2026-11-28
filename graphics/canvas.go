package graphics

import (
	"asset"

	"pkg.si-go.dev/drivers/core/display"
)

// Rotation is how far, clockwise, logical content is turned to land on the
// physical surface. The panel itself has no rotation support, so the
// drawing functions map every logical rectangle onto the physical
// framebuffer and source pixels from pre-rotated assets instead.
type Rotation uint8

const (
	Rotate0   Rotation = iota // no rotation
	Rotate90                  // logical top edge runs down the physical right edge
	Rotate180                 // upside down
	Rotate270                 // logical top edge runs up the physical left edge
)

// Swapped reports whether r exchanges width and height.
func (r Rotation) Swapped() bool {
	return r&1 != 0
}

// MapRect maps rc, a rectangle inside an upright w x h space, to the same
// rectangle in that space turned r clockwise (which is h x w for Rotate90 and
// Rotate270).
func (r Rotation) MapRect(rc display.Rect, w, h int) display.Rect {
	switch r & 3 {
	case Rotate90:
		return display.Rect{X: h - rc.Y - rc.H, Y: rc.X, W: rc.H, H: rc.W}
	case Rotate180:
		return display.Rect{X: w - rc.X - rc.W, Y: h - rc.Y - rc.H, W: rc.W, H: rc.H}
	case Rotate270:
		return display.Rect{X: rc.Y, Y: w - rc.X - rc.W, W: rc.H, H: rc.W}
	default:
		return rc
	}
}

// PointToLogical maps a point on the physical pw x ph surface (such as a
// touch coordinate) back to logical coordinates. It is the inverse of
// MapRect for a single pixel.
func (r Rotation) PointToLogical(px, py, pw, ph int) (x, y int) {
	switch r & 3 {
	case Rotate90:
		return py, pw - 1 - px
	case Rotate180:
		return pw - 1 - px, ph - 1 - py
	case Rotate270:
		return ph - 1 - py, px
	default:
		return px, py
	}
}

// Canvas is a physical surface viewed through a rotation. Coordinates given
// to the drawing functions that take a Canvas are logical: (0, 0) is the
// top-left corner as the viewer sees it and the size is Width x Height.
type Canvas struct {
	Surface  display.Surface
	Rotation Rotation
}

// Width returns the logical width.
func (c Canvas) Width() int {
	if c.Rotation.Swapped() {
		return c.Surface.Height
	}
	return c.Surface.Width
}

// Height returns the logical height.
func (c Canvas) Height() int {
	if c.Rotation.Swapped() {
		return c.Surface.Width
	}
	return c.Surface.Height
}

// physical maps a logical rectangle onto the surface.
func (c Canvas) physical(rc display.Rect) display.Rect {
	return c.Rotation.MapRect(rc, c.Width(), c.Height())
}

// clip intersects rc with the canvas' logical bounds. It also returns the
// offset of the clipped rectangle's top-left corner within rc, and
// ok=false when nothing remains.
func (c Canvas) clip(rc display.Rect) (clipped display.Rect, sx, sy int, ok bool) {
	if rc.X < 0 {
		sx = -rc.X
		rc.W += rc.X
		rc.X = 0
	}
	if rc.Y < 0 {
		sy = -rc.Y
		rc.H += rc.Y
		rc.Y = 0
	}
	if w := c.Width(); rc.X+rc.W > w {
		rc.W = w - rc.X
	}
	if h := c.Height(); rc.Y+rc.H > h {
		rc.H = h - rc.Y
	}
	if rc.W <= 0 || rc.H <= 0 {
		return display.Rect{}, 0, 0, false
	}
	return rc, sx, sy, true
}

// Image is one picture stored once per Rotation, indexed by Rotation: entry
// r holds the upright image turned r clockwise (see tools/rotate_image.py).
// All entries must share a pixel format.
type Image [4]asset.Asset

// Width returns the upright width.
func (img *Image) Width() int {
	return img[Rotate0].Width()
}

// Height returns the upright height.
func (img *Image) Height() int {
	return img[Rotate0].Height()
}
