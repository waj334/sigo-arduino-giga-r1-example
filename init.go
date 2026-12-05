package main

import (
	"pkg.si-go.dev/chip/arm/cortexm"
	"pkg.si-go.dev/chip/arm/cortexm/reg/cmo"
	"pkg.si-go.dev/chip/arm/cortexm/reg/mpu"
	"pkg.si-go.dev/chip/arm/cortexm/reg/scb"

	"github.com/waj334/sigo-arduino-giga-r1-example/board"
)

//sigo:export preinit _preinit
func preinit() {
	// The Cortex-M4 stays held until stm32h7x7.BootCM4 sets RCC_GCR.BOOT_C2,
	// which a system reset clears (see configureNetworkHardware). With option
	// byte BCM4=1 the Cortex-M4 starts at reset, and the sigo Cortex-M4
	// runtime then waits for BOOT_C2 before running.

	// ----- Configure the MPU.
	mpu.Mpu.Ctrl.SetEnable(false)
	cortexm.DSB()
	cortexm.ISB()

	configureMPUForSDRAM()
	configureMPUForQSPI()
	configureMPUForSharedSRAM4()

	mpu.Mpu.Ctrl.SetPrivdefena(true)
	mpu.Mpu.Ctrl.SetEnable(true)
	cortexm.DSB()
	cortexm.ISB()
	// ---------------------------

	board.ConfigureClocks()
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
	board.PublishFrequencies()
}
