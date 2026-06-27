package main

import (
	"pkg.si-go.dev/chip/arm/cortexm"
	"pkg.si-go.dev/chip/arm/cortexm/reg/mpu"
)

const (
	sdramBase   = 0xC0000000
	sdramRegion = uint8(0)
	sdramSize   = uint8(22)    // 8MB
	sdramAp     = uint8(0b011) // FullAccess
	sdramTex    = uint8(0b001) // Normal memory, non-cacheable

	qspiBase   = 0x90000000
	qspiRegion = uint8(1)
	qspiSize   = uint8(23)    // 16 MiB: log2(16MiB)-1
	qspiAp     = uint8(0b011) // full access while debugging
	qspiTex    = uint8(0b001) // Normal memory, non-cacheable
)

func configureMPUForSDRAM() {
	// Region 0: SDRAM 8MB at 0xC0000000.
	mpu.Mpu.Rnr.SetRegion(sdramRegion)

	// Base address for selected region.
	mpu.Mpu.Rbar.SetAddr(sdramBase >> 5)

	// Region attributes.
	mpu.Mpu.Rasr.SetXn(false) // allow execution
	mpu.Mpu.Rasr.SetAp(sdramAp)
	mpu.Mpu.Rasr.SetTex(sdramTex)
	mpu.Mpu.Rasr.SetS(false) // non-shareable
	mpu.Mpu.Rasr.SetC(false) // non-cacheable
	mpu.Mpu.Rasr.SetB(false) // non-bufferable
	mpu.Mpu.Rasr.SetSrd(0)   // no subregions disabled
	mpu.Mpu.Rasr.SetSize(sdramSize)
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
