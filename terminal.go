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
	terminalTabs = 8

	terminalPanelColor = 0x90000000 // ARGB8888: translucent black
	terminalTextColor  = 0xFFE8E8E8 // ARGB8888: opaque off-white
)

// terminalAtlasRAM holds a RAM copy of the font atlas for the current
// rotation, so rasterizing text doesn't read glyphs from QSPI flash.
var terminalAtlasRAM [16 * 1024]byte

var terminalFont = graphics.Font{
	Atlas:      assets.Font8x16,
	CellWidth:  8,
	CellHeight: 16,
	Columns:    16,
	First:      0x20,
	Last:       0x7E,
	Fallback:   '?',
}

// Terminal is a fixed-size, scrolling text console. Writes are interpreted
// as a byte stream with minimal control handling: \n starts a new line, \r
// returns to column 0, \t advances to the next tab stop, \b moves back one
// column, ANSI escape sequences are discarded and each non-ASCII UTF-8 code
// point is shown as one fallback glyph. Lines longer than the terminal wrap.
//
// Text is rasterized into a cached coverage layer, and only rows that
// changed since the previous Draw are rasterized again.
//
// Write and Draw may be called from different goroutines.
type Terminal struct {
	mu           sync.Mutex
	cells        []byte // rows*cols, row-major
	cols         int
	rows         int
	history      []byte
	historyStart int
	historyCount int
	scrollLines  int
	col          int
	row          int
	wrap         bool // cursor is past the last column; wrap before the next glyph
	escape       byte // ANSI escape parser state

	layer    *graphics.AlphaLayer
	dirty    []bool // row changed since it was last rasterized
	drawnLen []int  // cells of each row currently rasterized in layer
}

// Escape parser states.
const (
	escNone  = 0
	escStart = 1 // saw ESC
	escCSI   = 2 // inside ESC [ ... final byte
)

// newTerminal returns a blank cols x rows terminal.
func newTerminal(cols, rows int) *Terminal {
	t := &Terminal{
		cells:    make([]byte, cols*rows),
		cols:     cols,
		rows:     rows,
		history:  make([]byte, 256*cols),
		dirty:    make([]bool, rows),
		drawnLen: make([]int, rows),
	}
	for r := 0; r < rows; r++ {
		t.clearRow(r)
	}
	return t
}

// newScreenTerminal returns a terminal spanning the full width of c and
// terminalHeightPercent of its height, in whole font cells.
func newScreenTerminal(c graphics.Canvas) *Terminal {
	cols := c.Width() / terminalFont.CellWidth
	rows := c.Height() * terminalHeightPercent / 100 / terminalFont.CellHeight
	return newTerminal(cols, rows)
}

// Size returns the terminal's size in pixels.
func (t *Terminal) Size() (w, h int) {
	return t.cols * terminalFont.CellWidth, t.rows * terminalFont.CellHeight
}

func (t *Terminal) line(r int) []byte {
	return t.cells[r*t.cols : (r+1)*t.cols]
}

func (t *Terminal) clearRow(r int) {
	line := t.line(r)
	for c := range line {
		line[c] = ' '
	}
	t.dirty[r] = true
}

func (t *Terminal) markAllDirty() {
	for r := range t.dirty {
		t.dirty[r] = true
	}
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
	// Retain scrolled-off rows so provisioning reports can be reviewed.
	index := (t.historyStart + t.historyCount) % 256
	if t.historyCount == 256 {
		t.historyStart = (t.historyStart + 1) % 256
	} else {
		t.historyCount++
	}
	copy(t.history[index*t.cols:(index+1)*t.cols], t.line(0))
	if t.scrollLines > 0 && t.scrollLines < t.historyCount {
		t.scrollLines++
	}
	copy(t.cells, t.cells[t.cols:])
	t.clearRow(t.rows - 1)
	t.markAllDirty()
}

func (t *Terminal) put(c byte) {
	if t.wrap {
		t.newline()
	}
	t.cells[t.row*t.cols+t.col] = c
	t.dirty[t.row] = true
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
			t.dirty[t.row] = true
			for t.col < next && t.col < t.cols-1 {
				t.cells[t.row*t.cols+t.col] = ' '
				t.col++
			}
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
	t.markAllDirty()
}

func (t *Terminal) visibleLine(row int) []byte {
	index := t.historyCount - t.scrollLines + row
	if index < t.historyCount {
		i := (t.historyStart + index) % 256
		return t.history[i*t.cols : (i+1)*t.cols]
	}
	return t.line(index - t.historyCount)
}

// Draw renders the terminal's text onto dst with its top-left corner at the
// logical position (x, y). Rows changed since the previous call are
// rasterized into the cached layer first, then each non-empty row is blended
// in a single DMA2D transfer covering just its text. The panel behind the
// text (terminalPanelColor) is drawn by the caller.
func (t *Terminal) Draw(dst graphics.Canvas, x, y int) error {
	t.mu.Lock()
	defer t.mu.Unlock()

	cw, ch := terminalFont.CellWidth, terminalFont.CellHeight
	w, h := t.Size()
	rect := coredisplay.Rect{X: x, Y: y, W: w, H: h}
	if !t.layer.Matches(dst, rect) {
		t.layer = graphics.NewAlphaLayer(dst, rect)
		if t.layer == nil {
			return coredisplay.ErrInvalidSurface
		}
		terminalFont.CacheAtlas(dst.Rotation, terminalAtlasRAM[:])
		for r := range t.drawnLen {
			t.drawnLen[r] = 0
		}
		t.markAllDirty()
	}

	for r := 0; r < t.rows; r++ {
		line := t.visibleLine(r)
		n := len(line)
		for n > 0 && line[n-1] == ' ' {
			n--
		}
		ry := y + r*ch

		if t.dirty[r] {
			t.layer.DrawText(&terminalFont, x, ry, unsafe.String(&line[0], n))
			if old := t.drawnLen[r]; old > n {
				t.layer.Clear(coredisplay.Rect{X: x + n*cw, Y: ry, W: (old - n) * cw, H: ch})
			}
			t.drawnLen[r] = n
			t.dirty[r] = false
		}

		if n > 0 {
			if err := t.layer.Blend(dst, coredisplay.Rect{X: x, Y: ry, W: n * cw, H: ch}, terminalTextColor); err != nil {
				return err
			}
		}
	}
	return nil
}

// Console is the on-screen terminal. It receives everything written to
// standard output once stdout is wrapped by newConsoleStream.
var Console = newScreenTerminal(displayCanvas(0))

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
