package main

import (
	"pkg.si-go.dev/chip/arm/cortexm"
	"pkg.si-go.dev/chip/arm/cortexm/platform/st/stm32h7x7/cm7/reg/rcc"
	"pkg.si-go.dev/chip/arm/cortexm/reg/mpu"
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
}

//sigo:export postinit _postinit
func postinit() {
	setBoardFrequencies()
}
