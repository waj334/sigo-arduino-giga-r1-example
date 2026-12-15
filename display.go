package main

import (
	"sync"
	"time"
	"unsafe"

	"github.com/waj334/sigo-arduino-giga-r1-example/assets"
	"github.com/waj334/sigo-arduino-giga-r1-example/board"
	"github.com/waj334/sigo-arduino-giga-r1-example/graphics"
	"pkg.si-go.dev/board/arduino/gigar1wifi"
	"pkg.si-go.dev/chip/arm/cortexm"
	"pkg.si-go.dev/chip/arm/cortexm/platform/st/stm32h7/hal/dma2d"
	"pkg.si-go.dev/chip/arm/cortexm/platform/st/stm32h7/hal/rng"
	"pkg.si-go.dev/chip/core/hal"
	gigadisplay "pkg.si-go.dev/drivers/arduino/giga/display"
	coredisplay "pkg.si-go.dev/drivers/core/display"
	"pkg.si-go.dev/drivers/core/primitives/color"
)

const (
	DisplayWidth  = 480
	DisplayHeight = 800
	DisplayBPP    = 3
	// 512 pixels = 1536 bytes = 24 * 64-byte AXI bursts = 3 * 512-byte SDRAM rows.
	// At 1536 * 800 = 1.17 MiB (< 2 MiB), each framebuffer fits inside its own
	// internal SDRAM bank (Bank 0 and Bank 1) so LTDC scanout and DMA2D drawing
	// never contend for the same open SDRAM row.
	DisplayStride = 512 * DisplayBPP
	DisplaySize   = DisplayStride * DisplayHeight

	LaneByteClockHz = board.DSILaneByteHz
)

// displayRotation sets the screen orientation. The panel is physically
// 480x800 portrait; Rotate90 and Rotate270 give an 800x480 landscape view
// (the logical top edge along the physical right or left edge respectively)
// and Rotate180 is upside-down portrait.
const displayRotation = graphics.Rotate90

var (
	frontBuffer = 0
	backBuffer  = 1
)

// backgroundFadeDuration is how long a transition between two randomly
// chosen background colors takes before MQTT takes over background control.
const backgroundFadeDuration = 2 * time.Second

// mqttBackgroundFadeDuration is the default transition duration when blending
// toward a newly received MQTT color command on both the screen and RGB LED.
const mqttBackgroundFadeDuration = 250 * time.Millisecond

// minColorDistance is the minimum Manhattan distance (sum of per-channel
// differences, max 765) a freshly picked color must have from the color it
// is replacing. Candidates closer than this are rejected as "too similar"
// and re-rolled, so consecutive fades stay visually distinct.
const minColorDistance = 180

// maxColorAttempts bounds the re-roll loop in nextDistinctColor so a run of
// unlucky draws can't stall rendering.
const maxColorAttempts = 32

var (
	deviceIPText       [len("IP: 255.255.255.255")]byte
	deviceIPTextLen    int
	bgMu               sync.Mutex
	fadeFromColor      uint32
	fadeToColor        uint32
	fadeStartTime      time.Time
	activeFadeDuration time.Duration = mqttBackgroundFadeDuration
	fadeStarted        bool
	bgMQTTControlled   bool
)

// randomColor returns a random opaque RGB888 color (0x00RRGGBB).
func randomColor() uint32 {
	return uint32(rng.RNG.Uint64()) & 0x00FFFFFF
}

// colorDistance returns the Manhattan distance between two RGB888 colors'
// channels: |Δr| + |Δg| + |Δb|, ranging from 0 (identical) to 765 (e.g.
// black vs. white).
func colorDistance(a, b uint32) int {
	ar, ag, ab := int(uint8(a>>16)), int(uint8(a>>8)), int(uint8(a))
	br, bg, bb := int(uint8(b>>16)), int(uint8(b>>8)), int(uint8(b))

	dr, dg, db := ar-br, ag-bg, ab-bb
	if dr < 0 {
		dr = -dr
	}
	if dg < 0 {
		dg = -dg
	}
	if db < 0 {
		db = -db
	}
	return dr + dg + db
}

// nextDistinctColor picks a random color that differs from avoid by at least
// minColorDistance, re-rolling similar candidates up to maxColorAttempts
// times before giving up and accepting the last draw.
func nextDistinctColor(avoid uint32) uint32 {
	c := randomColor()
	for i := 0; i < maxColorAttempts && colorDistance(c, avoid) < minColorDistance; i++ {
		c = randomColor()
	}
	return c
}

// lerpChannel linearly interpolates a single 8-bit color channel from a to b
// by t, where t is in [0, 1].
func lerpChannel(a, b uint8, t float32) uint8 {
	return uint8(float32(a) + (float32(b)-float32(a))*t)
}

// lerpColor linearly interpolates between two RGB888 colors by t, where t is
// in [0, 1].
func lerpColor(a, b uint32, t float32) uint32 {
	ar, ag, ab := uint8(a>>16), uint8(a>>8), uint8(a)
	br, bg, bb := uint8(b>>16), uint8(b>>8), uint8(b)

	r := lerpChannel(ar, br, t)
	g := lerpChannel(ag, bg, t)
	bl := lerpChannel(ab, bb, t)

	return uint32(r)<<16 | uint32(g)<<8 | uint32(bl)
}

// setBackgroundColor switches the display background and RGB LED from
// autonomous random fades to tracking colors received over MQTT using the
// default smooth cross-fade duration.
func setBackgroundColor(c color.Color) {
	setBackgroundColorTransition(c, mqttBackgroundFadeDuration)
}

// setBackgroundColorTransition transitions the display background and RGB LED
// toward c over duration (0 snaps immediately).
func setBackgroundColorTransition(c color.Color, duration time.Duration) {
	target := c.RGB()
	now := time.Now()
	bgMu.Lock()
	if duration <= 0 || !fadeStarted {
		fadeFromColor = target
		fadeStarted = true
	} else {
		fadeFromColor = currentBackgroundColorLocked(now)
	}
	fadeToColor = target
	fadeStartTime = now
	activeFadeDuration = duration
	bgMQTTControlled = true
	bgMu.Unlock()

	if duration <= 0 {
		applyLEDPackedRGB(target)
	}
}

// currentBackgroundColor advances the background fade state based on elapsed
// time and returns the color that should be drawn for this frame. Before MQTT
// commands arrive, it cycles through random colors; once setBackgroundColor is
// called, it transitions to and holds the latest commanded color.
func currentBackgroundColor() uint32 {
	now := time.Now()
	bgMu.Lock()
	c := currentBackgroundColorLocked(now)
	bgMu.Unlock()
	return c
}

func currentBackgroundColorLocked(now time.Time) uint32 {
	if currentColorMode() == colorModeManual && bgMQTTControlled {
		return fadeToColor
	}
	if bgMQTTControlled {
		if activeFadeDuration <= 0 {
			fadeFromColor = fadeToColor
			return fadeToColor
		}
		elapsed := now.Sub(fadeStartTime)
		if elapsed >= activeFadeDuration {
			fadeFromColor = fadeToColor
			return fadeToColor
		}
		if elapsed <= 0 {
			return fadeFromColor
		}
		t := float32(elapsed) / float32(activeFadeDuration)
		return lerpColor(fadeFromColor, fadeToColor, t)
	}

	if !fadeStarted {
		fadeFromColor = randomColor()
		fadeToColor = nextDistinctColor(fadeFromColor)
		fadeStartTime = now
		fadeStarted = true
	}

	elapsed := now.Sub(fadeStartTime)
	if elapsed >= backgroundFadeDuration {
		// Settle on the target color and start a new transition toward a
		// freshly chosen random color that isn't too close to it.
		fadeFromColor = fadeToColor
		fadeToColor = nextDistinctColor(fadeFromColor)
		fadeStartTime = now
		elapsed = 0
	}

	t := float32(elapsed) / float32(backgroundFadeDuration)
	if t > 1 {
		t = 1
	}
	return lerpColor(fadeFromColor, fadeToColor, t)
}

// logoSpeed is how fast the bouncing logo travels, in pixels per second
// along each axis.
const logoSpeed = 220

var (
	logoX, logoY   float32
	logoVX, logoVY float32
	logoLastUpdate time.Time
	logoStarted    bool
)

// updateLogoPosition advances the DVD-screensaver-style ricochet animation
// based on elapsed time and returns the top-left position the logo should be
// drawn at for this frame. It reverses the relevant velocity component
// whenever the logo reaches an edge of dst.
func updateLogoPosition(dst graphics.Canvas) (x, y int) {
	now := time.Now()
	w := float32(assets.Logo.Width())
	h := float32(assets.Logo.Height())

	if !logoStarted {
		logoX = (float32(dst.Width()) - w) / 2
		logoY = (float32(dst.Height()) - h) / 2
		logoVX = logoSpeed
		logoVY = logoSpeed

		// Randomize the initial heading so the bounce pattern isn't
		// identical on every boot.
		dir := rng.RNG.Uint64()
		if dir&1 != 0 {
			logoVX = -logoVX
		}
		if dir&2 != 0 {
			logoVY = -logoVY
		}

		logoLastUpdate = now
		logoStarted = true
	}

	dt := float32(now.Sub(logoLastUpdate)) / float32(time.Second)
	logoLastUpdate = now

	logoX += logoVX * dt
	logoY += logoVY * dt

	maxX := float32(dst.Width()) - w
	maxY := float32(dst.Height()) - h

	if logoX < 0 {
		logoX = 0
		logoVX = -logoVX
	} else if logoX > maxX {
		logoX = maxX
		logoVX = -logoVX
	}

	if logoY < 0 {
		logoY = 0
		logoVY = -logoVY
	} else if logoY > maxY {
		logoY = maxY
		logoVY = -logoVY
	}

	return int(logoX), int(logoY)
}

// Each framebuffer lives in its own 2 MiB internal SDRAM bank (Bank 0 at
// 0xC0000000 and Bank 1 at 0xC0200000) while .heap occupies Banks 2 & 3
// (0xC0400000..0xC07FFFFF), so LTDC scanout, DMA2D drawing, and CPU heap
// traffic do not fight over open rows in the same internal bank.

//sigo:section framebuffer0 .sdram_framebuffer.bank0
//sigo:attribute retain
//sigo:align 64
var framebuffer0 [DisplaySize]byte

//sigo:section framebuffer1 .sdram_framebuffer.bank1
//sigo:attribute retain
//sigo:align 64
var framebuffer1 [DisplaySize]byte

var Screen *gigadisplay.GigaDisplay

func framebufferSurface(index int) coredisplay.Surface {
	ptr := unsafe.Pointer(&framebuffer0[0])
	if index != 0 {
		ptr = unsafe.Pointer(&framebuffer1[0])
	}
	return coredisplay.Surface{
		Ptr:    ptr,
		Len:    DisplaySize,
		Width:  DisplayWidth,
		Height: DisplayHeight,
		Stride: DisplayStride,
		Format: coredisplay.RGB888,
	}
}

// displayCanvas returns framebuffer index viewed in the configured
// orientation.
func displayCanvas(index int) graphics.Canvas {
	return graphics.Canvas{
		Surface:  framebufferSurface(index),
		Rotation: displayRotation,
	}
}

func initializeDisplay() error {
	surface := framebufferSurface(frontBuffer)
	pipelineConfig, err := gigadisplay.PipelineConfigForSurface(surface, LaneByteClockHz, board.PLL3RHz)
	if err != nil {
		return err
	}

	config := gigar1wifi.DisplayConfig // reset, TE and backlight pins
	config.Surface = surface
	config.PipelineConfig = pipelineConfig
	config.FillColor = 0xFFFFFFFF
	Screen = gigadisplay.New(config)

	if err := Screen.Init(); err != nil {
		return err
	}

	// Render the logo image to the frame buffer.
	if err := renderFrame(); err != hal.NoError {
		return err
	}

	return nil
}

func renderFrame() hal.Error {
	back := framebufferSurface(backBuffer)
	canvas := displayCanvas(backBuffer)

	if provisionMode {
		if err := renderProvision(canvas); err != nil {
			return hal.ErrInvalidState
		}
	} else if wifiSetupActive() {
		if err := renderWiFiSetup(canvas); err != nil {
			return hal.ErrInvalidState
		}
	} else {
		bg := currentBackgroundColor()
		applyLEDPackedRGB(bg)
		w, h := canvas.Width(), canvas.Height()

		// The terminal sits along the bottom on a translucent panel. Over a
		// solid background that panel is itself a solid color, so it is filled
		// directly along with the background instead of blended afterwards,
		// which would cost a read and a write of every panel pixel. Only where
		// the logo passes under the panel does it need a real blend.
		termW, termH := Console.Size()
		term := coredisplay.Rect{X: 0, Y: h - termH, W: termW, H: termH}
		panel := graphics.BlendColor(terminalPanelColor, bg)

		logoDrawX, logoDrawY := updateLogoPosition(canvas)
		logo := coredisplay.Rect{X: logoDrawX, Y: logoDrawY, W: assets.Logo.Width(), H: assets.Logo.Height()}
		overlap, logoUnderPanel := graphics.Intersect(logo, term)

		fills := [...]struct {
			r     coredisplay.Rect
			color uint32
		}{
			{coredisplay.Rect{X: 0, Y: 0, W: w, H: term.Y}, bg},                                      // above the terminal
			{coredisplay.Rect{X: term.X + term.W, Y: term.Y, W: w - term.X - term.W, H: term.H}, bg}, // right of it
			{term, panel},
		}
		for _, f := range fills {
			if err := graphics.FillRect(canvas, f.r.X, f.r.Y, f.r.W, f.r.H, f.color); err != nil {
				return hal.ErrInvalidState
			}
		}
		if logoUnderPanel {
			// Restore the plain background under the logo so the panel can be
			// blended over logo and background together.
			if err := graphics.FillRect(canvas, overlap.X, overlap.Y, overlap.W, overlap.H, bg); err != nil {
				return hal.ErrInvalidState
			}
		}

		if err := graphics.DrawImage(canvas, &assets.Logo, logo.X, logo.Y); err != nil {
			return hal.ErrInvalidState
		}
		if logoUnderPanel {
			if err := graphics.FillRectAlpha(canvas, overlap.X, overlap.Y, overlap.W, overlap.H, terminalPanelColor); err != nil {
				return hal.ErrInvalidState
			}
		}

		if err := drawClock(canvas); err != nil {
			return hal.ErrInvalidState
		}
		if deviceIPTextLen > 0 {
			text := unsafe.String(&deviceIPText[0], deviceIPTextLen)
			if err := drawTopLabel(canvas, labelMargin, text); err != nil {
				return hal.ErrInvalidState
			}
		}

		// The terminal text goes on top of everything else.
		if err := Console.Draw(canvas, term.X, term.Y); err != nil {
			return hal.ErrInvalidState
		}

	}

	// This must occur after the final drawing operation, not merely after
	// the initial background fill.
	if err := dma2d.DMA2D.Wait(); err != hal.NoError {
		return err
	}

	// DMA2D transfer completion means its writes are complete. DSB ensures
	// subsequent peripheral programming is not reordered by the CPU.
	cortexm.DSB()

	if err := Screen.Present(back); err != nil {
		return hal.ErrInvalidState
	}

	frontBuffer, backBuffer = backBuffer, frontBuffer
	return hal.NoError
}

const (
	labelMargin  = 8
	labelPadding = 6
)

// clockText is the clock's "YYYY-MM-DD HH:MM:SS UTC" text, formatted in
// place each frame so drawing it allocates nothing.
var clockText = []byte("0000-00-00 00:00:00 UTC")

// putDigits writes v as n zero-padded decimal digits into b.
func putDigits(b []byte, v, n int) {
	for i := n - 1; i >= 0; i-- {
		b[i] = byte('0' + v%10)
		v /= 10
	}
}

// drawClock draws the current wall-clock date and time (UTC, seeded from the
// RTC and corrected by SNTP) centered along the top edge of the canvas, over
// the background and the logo.
func drawClock(canvas graphics.Canvas) error {
	now := time.Now().UTC()
	year, month, day := now.Date()
	h, m, s := now.Clock()
	putDigits(clockText[0:], year, 4)
	putDigits(clockText[5:], int(month), 2)
	putDigits(clockText[8:], day, 2)
	putDigits(clockText[11:], h, 2)
	putDigits(clockText[14:], m, 2)
	putDigits(clockText[17:], s, 2)
	w := len(clockText) * terminalFont.CellWidth
	panelX := (canvas.Width()-w)/2 - labelPadding
	return drawTopLabel(canvas, panelX, unsafe.String(&clockText[0], len(clockText)))
}

func drawTopLabel(canvas graphics.Canvas, panelX int, text string) error {
	width := len(text)*terminalFont.CellWidth + 2*labelPadding
	height := terminalFont.CellHeight + 2*labelPadding
	if err := graphics.FillRectAlpha(canvas, panelX, labelMargin, width, height, terminalPanelColor); err != nil {
		return err
	}
	_, err := graphics.DrawText(canvas, &terminalFont, panelX+labelPadding, labelMargin+labelPadding, text, terminalTextColor)
	return err
}
