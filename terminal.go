package main

import (
	"io"
	"sync"
	"unsafe"

	"github.com/waj334/sigo-arduino-giga-r1-example/assets"
	"github.com/waj334/sigo-arduino-giga-r1-example/graphics"
	coredisplay "pkg.si-go.dev/drivers/core/display"
)

// terminalHeightPercent is how much of the screen height, from the bottom,
// the terminal covers. The rest is left clear for the bouncing logo.
const terminalHeightPercent = 60

const (
	terminalTabs       = 8
	terminalHistoryCap = 256

	terminalPanelColor = 0x90000000 // ARGB8888: translucent black
	terminalTextColor  = 0xFFE8E8E8 // ARGB8888: opaque off-white
)

// terminalAtlasRAM holds a RAM copy of the font atlas for the current
// rotation, so rasterizing text doesn't read glyphs from QSPI flash.
//
//sigo:align 32
var terminalAtlasRAM [16 * 1024]byte

// terminalLayerRAM holds the Console's A8 coverage layer in internal AXI SRAM
// (DMA2D-readable, 240 MHz) instead of uncached SDRAM. Both landscape
// (800x288) and portrait (480x480) terminal sizes fit in 230,400 bytes.
//
//sigo:section terminalLayerRAM .sram_axi
//sigo:attribute retain
//sigo:align 32
var terminalLayerRAM [800 * 288]byte

var terminalFont = graphics.Font{
	Atlas:      assets.Font8x16,
	CellWidth:  8,
	CellHeight: 16,
	Columns:    16,
	First:      0x20,
	Last:       0x7E,
	Fallback:   '?',
}

type terminalRowBlend struct {
	slot int
	n    int
}

// Terminal is a fixed-size, scrolling text console. Writes are interpreted
// as a byte stream with minimal control handling: \n starts a new line, \r
// returns to column 0, \t advances to the next tab stop, \b moves back one
// column, ANSI escape sequences are discarded and each non-ASCII UTF-8 code
// point is shown as one fallback glyph. Lines longer than the terminal wrap.
//
// Lines live in a ring buffer addressed by monotonic logical line IDs. Each
// visible line maps to a slot (id % rows) in a cached coverage layer, so
// scrolling moves rows via DMA2D BlendAt without shifting cell memory or
// re-rasterizing unchanged rows.
//
// Write and Draw may be called from different goroutines.
type Terminal struct {
	mu           sync.Mutex
	cols         int
	rows         int
	capLines     int      // terminalHistoryCap + rows
	lines        []byte   // capLines * cols, ring-indexed by id % capLines
	lineVer      []uint32 // generation per ring entry; 0 means uninitialized
	nextVer      uint32   // monotonic non-zero version counter
	screenStart  uint64   // logical ID of top active screen row (scrollLines == 0)
	historyCount int      // retained scrolled-off lines (0..terminalHistoryCap)
	scrollLines  int      // lines scrolled back into history (0..historyCount)
	col          int
	row          int  // cursor row relative to screenStart (0..rows-1)
	wrap         bool // cursor is past the last column; wrap before the next glyph
	escape       byte // ANSI escape parser state

	// Cached coverage layer and per-slot rasterization metadata.
	// Only accessed from Draw (single render goroutine).
	layerBuf []byte
	layer    *graphics.AlphaLayer
	slotID   []uint64           // logical line ID currently rasterized in slot s
	slotVer  []uint32           // version rasterized in slot s (0 = invalid)
	slotLen  []int              // trimmed character length rasterized in slot s
	blends   []terminalRowBlend // per-row blend plan snapshotted under mu
}

// Escape parser states.
const (
	escNone  = 0
	escStart = 1 // saw ESC
	escCSI   = 2 // inside ESC [ ... final byte
)

// newTerminal returns a blank cols x rows terminal.
func newTerminal(cols, rows int) *Terminal {
	capLines := terminalHistoryCap + rows
	t := &Terminal{
		cols:     cols,
		rows:     rows,
		capLines: capLines,
		lines:    make([]byte, capLines*cols),
		lineVer:  make([]uint32, capLines),
		slotID:   make([]uint64, rows),
		slotVer:  make([]uint32, rows),
		slotLen:  make([]int, rows),
		blends:   make([]terminalRowBlend, rows),
	}
	for r := 0; r < rows; r++ {
		t.clearLine(uint64(r))
	}
	return t
}

// newScreenTerminal returns a terminal spanning the full width of c and
// terminalHeightPercent of its height, in whole font cells.
func newScreenTerminal(c graphics.Canvas, layerBuf []byte) *Terminal {
	cols := c.Width() / terminalFont.CellWidth
	rows := c.Height() * terminalHeightPercent / 100 / terminalFont.CellHeight
	t := newTerminal(cols, rows)
	t.layerBuf = layerBuf
	return t
}

// Size returns the terminal's size in pixels.
func (t *Terminal) Size() (w, h int) {
	return t.cols * terminalFont.CellWidth, t.rows * terminalFont.CellHeight
}

func (t *Terminal) bumpVer() uint32 {
	t.nextVer++
	if t.nextVer == 0 {
		t.nextVer = 1
	}
	return t.nextVer
}

func (t *Terminal) ringIndex(id uint64) int {
	return int(id % uint64(t.capLines))
}

func (t *Terminal) clearLine(id uint64) {
	ri := t.ringIndex(id)
	line := t.lines[ri*t.cols : (ri+1)*t.cols]
	for c := range line {
		line[c] = ' '
	}
	t.lineVer[ri] = t.bumpVer()
}

// newline moves the cursor to the start of the next line, scrolling the
// contents up by one line when it is already on the last one.
func (t *Terminal) newline() {
	t.col = 0
	t.wrap = false
	if t.row < t.rows-1 {
		t.row++
		return
	}
	// Retain scrolled-off rows in-place inside the ring buffer so provisioning
	// reports can be reviewed without copying cells or re-rasterizing old rows.
	if t.historyCount < terminalHistoryCap {
		t.historyCount++
	}
	t.screenStart++
	if t.scrollLines > 0 && t.scrollLines < t.historyCount {
		t.scrollLines++
	}
	t.clearLine(t.screenStart + uint64(t.rows-1))
}

func (t *Terminal) put(c byte) {
	if t.wrap {
		t.newline()
	}
	ri := t.ringIndex(t.screenStart + uint64(t.row))
	t.lines[ri*t.cols+t.col] = c
	t.lineVer[ri] = t.bumpVer()
	if t.col++; t.col == t.cols {
		t.col = t.cols - 1
		t.wrap = true
	}
}

// Write implements io.Writer. It never fails.
func (t *Terminal) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()

	for _, c := range p {
		switch t.escape {
		case escStart:
			if c == '[' {
				t.escape = escCSI
			} else {
				t.escape = escNone
			}
			continue
		case escCSI:
			if c >= 0x40 && c <= 0x7E {
				t.escape = escNone
			}
			continue
		}

		switch {
		case c == 0x1B:
			t.escape = escStart
		case c == '\n':
			t.newline()
		case c == '\r':
			t.col = 0
			t.wrap = false
		case c == '\t':
			if t.wrap {
				t.newline()
			}
			next := (t.col/terminalTabs + 1) * terminalTabs
			ri := t.ringIndex(t.screenStart + uint64(t.row))
			base := ri * t.cols
			for t.col < next && t.col < t.cols-1 {
				t.lines[base+t.col] = ' '
				t.col++
			}
			t.lineVer[ri] = t.bumpVer()
		case c == '\b':
			if t.wrap {
				t.wrap = false
			} else if t.col > 0 {
				t.col--
			}
		case c >= 0x80 && c < 0xC0:
			// UTF-8 continuation byte: already accounted for by its
			// lead byte.
		case c >= 0xC0:
			t.put(terminalFont.Fallback)
		case c >= 0x20 && c < 0x7F:
			t.put(c)
		}
	}
	return len(p), nil
}

// WriteString implements io.StringWriter.
func (t *Terminal) WriteString(s string) (int, error) {
	return t.Write(unsafe.Slice(unsafe.StringData(s), len(s)))
}

// Scroll moves the viewport toward older rows for positive lines, newer for
// negative lines. Output continues to be retained while reviewing history.
func (t *Terminal) Scroll(lines int) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.scrollLines += lines
	if t.scrollLines < 0 {
		t.scrollLines = 0
	}
	if t.scrollLines > t.historyCount {
		t.scrollLines = t.historyCount
	}
}

// Draw renders the terminal's text onto dst with its top-left corner at the
// logical position (x, y). Only rows whose logical line ID or version changed
// since their slot was last rasterized are drawn into the cached layer; each
// non-empty row is then blended from its ring slot via DMA2D BlendAt. The
// panel behind the text (terminalPanelColor) is drawn by the caller.
func (t *Terminal) Draw(dst graphics.Canvas, x, y int) error {
	cw, ch := terminalFont.CellWidth, terminalFont.CellHeight
	w, h := t.Size()
	rect := coredisplay.Rect{X: x, Y: y, W: w, H: h}
	if !t.layer.Matches(dst, rect) {
		if len(t.layerBuf) >= w*h {
			t.layer = graphics.NewAlphaLayerWithBuffer(dst, rect, t.layerBuf)
		} else {
			t.layer = graphics.NewAlphaLayer(dst, rect)
		}
		if t.layer == nil {
			return coredisplay.ErrInvalidSurface
		}
		terminalFont.CacheAtlas(dst.Rotation, terminalAtlasRAM[:])
		clear(t.slotVer)
	}

	t.mu.Lock()
	firstID := t.screenStart - uint64(t.scrollLines)
	for r := 0; r < t.rows; r++ {
		id := firstID + uint64(r)
		ri := t.ringIndex(id)
		ver := t.lineVer[ri]
		slot := int(id % uint64(t.rows))

		if t.slotID[slot] != id || t.slotVer[slot] != ver {
			line := t.lines[ri*t.cols : (ri+1)*t.cols]
			n := t.cols
			for n > 0 && line[n-1] == ' ' {
				n--
			}
			if n > 0 {
				t.layer.DrawText(&terminalFont, x, y+slot*ch, unsafe.String(&line[0], n))
			}
			t.slotID[slot] = id
			t.slotVer[slot] = ver
			t.slotLen[slot] = n
		}

		t.blends[r] = terminalRowBlend{slot: slot, n: t.slotLen[slot]}
	}
	t.mu.Unlock()

	for r := 0; r < t.rows; r++ {
		b := t.blends[r]
		if b.n > 0 {
			src := coredisplay.Rect{X: x, Y: y + b.slot*ch, W: b.n * cw, H: ch}
			if err := t.layer.BlendAt(dst, src, x, y+r*ch, terminalTextColor); err != nil {
				return err
			}
		}
	}
	return nil
}

// Console is the on-screen terminal. It receives everything written to
// standard output once stdout is wrapped by newConsoleStream.
var Console = newScreenTerminal(displayCanvas(0), terminalLayerRAM[:])

// consoleStream tees standard output to the on-screen Console while keeping
// the original stream (the UART) for input and as the primary output.
type consoleStream struct {
	io.Reader
	out io.Writer
}

func newConsoleStream(s interface {
	io.Reader
	io.Writer
}) *consoleStream {
	return &consoleStream{Reader: s, out: s}
}

func (c *consoleStream) Write(p []byte) (int, error) {
	_, _ = Console.Write(p)
	return c.out.Write(p)
}

func (c *consoleStream) WriteString(s string) (int, error) {
	return c.Write(unsafe.Slice(unsafe.StringData(s), len(s)))
}
