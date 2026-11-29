package main

import (
	"pkg.si-go.dev/chip/arm/cortexm"
	"pkg.si-go.dev/chip/arm/cortexm/platform/st/stm32h7x7/cm7/reg/rcc"
	"pkg.si-go.dev/chip/arm/cortexm/reg/cmo"
	"pkg.si-go.dev/chip/arm/cortexm/reg/mpu"
	"pkg.si-go.dev/chip/arm/cortexm/reg/scb"
)

//sigo:export preinit _preinit
func preinit() {
	// Disable the CM4.
	rcc.Rcc.Gcr.SetBootc2(false)

	// ----- Configure the MPU.
	mpu.Mpu.Ctrl.SetEnable(false)
	cortexm.DSB()
	cortexm.ISB()

	configureMPUForSDRAM()
	configureMPUForQSPI()

	mpu.Mpu.Ctrl.SetPrivdefena(true)
	mpu.Mpu.Ctrl.SetEnable(true)
	cortexm.DSB()
	cortexm.ISB()
	// ---------------------------

	configureClocks()
	initSDRAM()
	enableCaches()
}

func enableCaches() {
	// Invalidate and enable L1 I-Cache.
	cmo.Cmo.Iciallu.Store(0)
	cortexm.DSB()
	cortexm.ISB()
	scb.Scb.Ccr.SetIc(true)
	cortexm.DSB()
	cortexm.ISB()

	// Select L1 D-Cache (level 0, data) and invalidate all sets/ways before enabling.
	scb.Scb.Csselr.Store(0)
	cortexm.DSB()

	ccsidr := scb.Scb.Ccsidr.Load()
	sets := (ccsidr >> 13) & 0x7FFF
	ways := (ccsidr >> 3) & 0x3FF

	for s := uint32(0); s <= sets; s++ {
		for w := uint32(0); w <= ways; w++ {
			cmo.Cmo.Dcisw.Store((w << 30) | (s << 5))
		}
	}
	cortexm.DSB()

	scb.Scb.Ccr.SetDc(true)
	cortexm.DSB()
	cortexm.ISB()
}

//sigo:export postinit _postinit
func postinit() {
	setBoardFrequencies()
}
