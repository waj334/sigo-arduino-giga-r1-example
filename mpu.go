package main

import (
	"pkg.si-go.dev/chip/arm/cortexm"
	"pkg.si-go.dev/chip/arm/cortexm/reg/mpu"
)

const (
	// Region 0: Entire 8 MiB SDRAM at 0xC0000000 — Write-Back, Read/Write-Allocate.
	// Region 2 overrides the first 4 MiB (SDRAM internal Banks 0 & 1, holding
	// framebuffer0 and framebuffer1) as non-cacheable so LTDC and DMA2D remain
	// coherent without cache maintenance, while .heap (Banks 2 & 3, 4 MiB) stays
	// WBWA D-cached.
	sdramBase   = 0xC0000000
	sdramRegion = uint8(0)
	sdramSize   = uint8(22)    // 8 MiB
	sdramAp     = uint8(0b011) // FullAccess
	sdramTex    = uint8(0b001) // Normal memory (C=1,B=1 => WBWA; C=0,B=0 => Non-Cacheable)

	// Region 1: 16 MiB QSPI Flash at 0x90000000 — Normal, Non-Cacheable.
	qspiBase   = 0x90000000
	qspiRegion = uint8(1)
	qspiSize   = uint8(23)    // 16 MiB: log2(16MiB)-1
	qspiAp     = uint8(0b011) // full access while debugging
	qspiTex    = uint8(0b001) // Normal memory, non-cacheable

	// Region 2: First 4 MiB of SDRAM (0xC0000000..0xC03FFFFF, internal Banks 0 & 1)
	// for double-buffered LTDC/DMA2D framebuffers — Normal, Non-Cacheable.
	fbBase   = 0xC0000000
	fbRegion = uint8(2)
	fbSize   = uint8(21) // 4 MiB

	// Region 4: 512 KiB AXI SRAM at 0x24000000 — Normal, Non-Cacheable.
	// Holds DMA2D terminalLayerRAM and, in the top 128 KiB (wlanipc net
	// window), the Cortex-M4's Wi-Fi DMA pools and the shared TX buffers. The
	// Cortex-M7 reads received frames there in place, so it must stay
	// non-cacheable.
	axiSramBase   = 0x24000000
	axiSramRegion = uint8(4)
	axiSramSize   = uint8(18) // 512 KiB

	// Region 7: 64 KiB D3 SRAM4 at 0x38000000 — Normal, Non-Cacheable,
	// non-shareable, execute-never. Holds the wlanipc rings and call block
	// shared with the Cortex-M4 (same attributes as
	// stm32h7x7.ConfigureSharedSRAM4MPU, which this replaces so all regions
	// are set up in one place).
	sram4Base   = 0x38000000
	sram4Region = uint8(7)
	sram4Size   = uint8(15) // 64 KiB
)

func configureMPUForSDRAM() {
	// Region 0: SDRAM 8 MiB at 0xC0000000 — Normal WBWA cacheable (for .heap).
	mpu.Mpu.Rnr.SetRegion(sdramRegion)
	mpu.Mpu.Rbar.SetAddr(sdramBase >> 5)
	mpu.Mpu.Rasr.SetXn(false)
	mpu.Mpu.Rasr.SetAp(sdramAp)
	mpu.Mpu.Rasr.SetTex(sdramTex)
	mpu.Mpu.Rasr.SetS(false)
	mpu.Mpu.Rasr.SetC(true)
	mpu.Mpu.Rasr.SetB(true)
	mpu.Mpu.Rasr.SetSrd(0)
	mpu.Mpu.Rasr.SetSize(sdramSize)
	mpu.Mpu.Rasr.SetEnable(true)

	// Region 2: Framebuffers (4 MiB @ 0xC0000000, Banks 0 & 1) — Non-Cacheable.
	mpu.Mpu.Rnr.SetRegion(fbRegion)
	mpu.Mpu.Rbar.SetAddr(fbBase >> 5)
	mpu.Mpu.Rasr.SetXn(true)
	mpu.Mpu.Rasr.SetAp(sdramAp)
	mpu.Mpu.Rasr.SetTex(sdramTex)
	mpu.Mpu.Rasr.SetS(false)
	mpu.Mpu.Rasr.SetC(false)
	mpu.Mpu.Rasr.SetB(false)
	mpu.Mpu.Rasr.SetSrd(0)
	mpu.Mpu.Rasr.SetSize(fbSize)
	mpu.Mpu.Rasr.SetEnable(true)

	// Region 4: AXI SRAM (512 KiB @ 0x24000000) — Non-Cacheable for DMA2D/SDIO.
	mpu.Mpu.Rnr.SetRegion(axiSramRegion)
	mpu.Mpu.Rbar.SetAddr(axiSramBase >> 5)
	mpu.Mpu.Rasr.SetXn(false)
	mpu.Mpu.Rasr.SetAp(sdramAp)
	mpu.Mpu.Rasr.SetTex(sdramTex)
	mpu.Mpu.Rasr.SetS(false)
	mpu.Mpu.Rasr.SetC(false)
	mpu.Mpu.Rasr.SetB(false)
	mpu.Mpu.Rasr.SetSrd(0)
	mpu.Mpu.Rasr.SetSize(axiSramSize)
	mpu.Mpu.Rasr.SetEnable(true)
}

func configureMPUForQSPI() {
	mpu.Mpu.Rnr.SetRegion(qspiRegion)

	mpu.Mpu.Rbar.SetAddr(qspiBase >> 5)

	mpu.Mpu.Rasr.SetXn(true) // no execute for assets
	mpu.Mpu.Rasr.SetAp(qspiAp)
	mpu.Mpu.Rasr.SetTex(qspiTex)
	mpu.Mpu.Rasr.SetS(false)
	mpu.Mpu.Rasr.SetC(false) // non-cacheable
	mpu.Mpu.Rasr.SetB(false)
	mpu.Mpu.Rasr.SetSrd(0)
	mpu.Mpu.Rasr.SetSize(qspiSize)
	mpu.Mpu.Rasr.SetEnable(true)

	cortexm.DSB()
	cortexm.ISB()
}

func configureMPUForSharedSRAM4() {
	mpu.Mpu.Rnr.SetRegion(sram4Region)
	mpu.Mpu.Rbar.SetAddr(sram4Base >> 5)
	mpu.Mpu.Rasr.SetXn(true)
	mpu.Mpu.Rasr.SetAp(sdramAp)
	mpu.Mpu.Rasr.SetTex(sdramTex)
	mpu.Mpu.Rasr.SetS(false) // S=1 makes AXI-to-AHB4 exclusive accesses fault
	mpu.Mpu.Rasr.SetC(false)
	mpu.Mpu.Rasr.SetB(false)
	mpu.Mpu.Rasr.SetSrd(0)
	mpu.Mpu.Rasr.SetSize(sram4Size)
	mpu.Mpu.Rasr.SetEnable(true)
}

// setQSPIStronglyOrdered switches the QSPI flash's MPU region between
// Strongly-ordered memory (on) and its usual Normal non-cacheable memory.
// The Cortex-M7 may read Normal memory speculatively, and a speculative read
// of the QSPI window while QUADSPI is not memory-mapped stalls the AXI bus,
// hanging the core and the debugger. Strongly-ordered memory is never read
// speculatively, so a settings save switches the region while the flash is
// unmapped. Nothing else changes the MPU after startup.
func setQSPIStronglyOrdered(on bool) {
	tex := qspiTex
	if on {
		tex = 0 // TEX=000, C=0, B=0: Strongly-ordered
	}
	cortexm.DSB()
	mpu.Mpu.Rnr.SetRegion(qspiRegion)
	mpu.Mpu.Rasr.SetTex(tex)
	cortexm.DSB()
	cortexm.ISB()
}
