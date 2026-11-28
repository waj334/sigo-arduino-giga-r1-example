package main

import (
	"time"
	"unsafe"

	"github.com/waj334/sigo-arduino-giga-r1-example/assets"
	"github.com/waj334/sigo-arduino-giga-r1-example/graphics"
	"pkg.si-go.dev/chip/arm/cortexm"
	"pkg.si-go.dev/chip/arm/cortexm/platform/st/stm32h7x7/cm7/hal/dma2d"
	"pkg.si-go.dev/chip/arm/cortexm/platform/st/stm32h7x7/cm7/hal/pin"
	"pkg.si-go.dev/chip/arm/cortexm/platform/st/stm32h7x7/cm7/hal/rng"
	"pkg.si-go.dev/chip/core/hal"
	gigadisplay "pkg.si-go.dev/drivers/arduino/giga/display"
	coredisplay "pkg.si-go.dev/drivers/core/display"
)

const (
	DisplayWidth  = 480
	DisplayHeight = 800
	DisplayBPP    = 3
	DisplayStride = (DisplayWidth * DisplayBPP) + (12 * 128)
	DisplaySize   = DisplayStride * DisplayHeight

	LaneByteClockHz = 62_500_000
)

var (
	frontBuffer = 0
	backBuffer  = 1
)

// backgroundFadeDuration is how long a transition between two randomly
// chosen background colors takes.
const backgroundFadeDuration = 2 * time.Second

// minColorDistance is the minimum Manhattan distance (sum of per-channel
// differences, max 765) a freshly picked color must have from the color it
// is replacing. Candidates closer than this are rejected as "too similar"
// and re-rolled, so consecutive fades stay visually distinct.
const minColorDistance = 180

// maxColorAttempts bounds the re-roll loop in nextDistinctColor so a run of
// unlucky draws can't stall rendering.
const maxColorAttempts = 32

var (
	fadeFromColor uint32
	fadeToColor   uint32
	fadeStartTime time.Time
	fadeStarted   bool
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

// currentBackgroundColor advances the background fade state based on elapsed
// time and returns the color that should be drawn for this frame. Every
// backgroundFadeDuration, it settles on the previously chosen target color
// and picks a new random target to fade toward.
func currentBackgroundColor() uint32 {
	now := time.Now()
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
func updateLogoPosition(dst coredisplay.Surface) (x, y int) {
	now := time.Now()
	w := float32(assets.Logo.Width())
	h := float32(assets.Logo.Height())

	if !logoStarted {
		logoX = (float32(dst.Width) - w) / 2
		logoY = (float32(dst.Height) - h) / 2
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

	maxX := float32(dst.Width) - w
	maxY := float32(dst.Height) - h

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

//sigo:section framebuffers .sdram_framebuffer
//sigo:attribute retain
//sigo:align 64
var framebuffers [2][DisplaySize]byte

var Screen *gigadisplay.GigaDisplay

func framebufferSurface(index int) coredisplay.Surface {
	return coredisplay.Surface{
		Ptr:    unsafe.Pointer(&framebuffers[index][0]),
		Len:    DisplaySize,
		Width:  DisplayWidth,
		Height: DisplayHeight,
		Stride: DisplayStride,
		Format: coredisplay.RGB888,
	}
}

func initializeDisplay() error {
	surface := framebufferSurface(frontBuffer)
	pipelineConfig, err := gigadisplay.PipelineConfigForSurface(surface, LaneByteClockHz, pll3RHz)
	if err != nil {
		return err
	}

	Screen = gigadisplay.New(gigadisplay.Config{
		Surface:        surface,
		ResetPin:       pin.PC6,
		TEPin:          pin.PI0,
		BacklightPin:   pin.PB12,
		PipelineConfig: pipelineConfig,
		FillColor:      0xFFFFFFFF,
	})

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

	if err := fillRect(
		back,
		0,
		0,
		back.Width,
		back.Height,
		currentBackgroundColor(),
	); err != hal.NoError {
		return err
	}

	logoDrawX, logoDrawY := updateLogoPosition(back)
	if err := graphics.DrawAsset(back, assets.Logo, logoDrawX, logoDrawY); err != nil {
		return hal.ErrInvalidState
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
