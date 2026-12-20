package main

import (
	"pkg.si-go.dev/board/arduino/gigar1wifi"
	"pkg.si-go.dev/chip/arm/cortexm/platform/st/stm32h7/hal/sdram"
)

// SDRAM bring-up for the Arduino GIGA R1.
//
// AS4C4M16SA-7 or M12L64164A (4M × 16, 8 MB total) on FMC Bank 1, mapped at
// gigar1wifi.SDRAMAddress (0xC0000000).
func initSDRAM() {
	// Pins and geometry (16-bit bus, 12 row and 8 column bits, 4 internal
	// banks) come from the board; the rest follows the FMC clock.
	config := gigar1wifi.SDRAMConfig
	bank := &config.Bank[0]
	bank.Enable = true
	bank.BurstRead = true
	bank.WriteProtection = false
	bank.ReadPipeDelay = sdram.NoDelay
	bank.CASLatency = sdram.CAS3
	bank.ClockPeriod = sdram.Period2Cycles
	bank.LoadMode = 0x230
	bank.Timing = sdram.TimingConfig{
		TRCD: 3,
		TRP:  3,
		TWR:  3,
		TRC:  7,
		TRAS: 5,
		TXSR: 7,
		TMRD: 2,
	}
	config.RT = 1542 // FMC_SDRTR.COUNT, in SDCLK cycles (was 0xC0C, pre-shifted)
	config.PowerUpDelayCycles = 200_000
	_ = sdram.Configure(config)
}
