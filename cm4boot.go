package main

import (
	"unsafe"

	stm32h7x7 "pkg.si-go.dev/chip/arm/cortexm/platform/st/stm32h7x7/cm7"
)

// __cm4_image_start is the start of the Cortex-M4's image, its vector table:
// target.ld puts it CM4_TEXT_OFFSET (target.yaml) into flash, where the cm4
// core links.
//
//sigo:extern __cm4_image_start
var __cm4_image_start byte

// bootCM4 starts the Cortex-M4 from its image. The first time after the
// image moves, it points the option byte BOOT_CM4_ADD0 at the image, and the
// board resets once.
func bootCM4() {
	stm32h7x7.SetCM4BootAddress(uintptr(unsafe.Pointer(&__cm4_image_start)))
	stm32h7x7.BootCM4()
}
