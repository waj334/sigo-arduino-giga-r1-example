package main

import (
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
		uint32(rng.RNG.Uint64()),
	); err != hal.NoError {
		return err
	}

	if err := graphics.DrawAssetCentered(back, assets.Logo); err != nil {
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
