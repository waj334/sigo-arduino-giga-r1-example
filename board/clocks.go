// Package board holds the Arduino GIGA R1 clock configuration, shared by
// the Cortex-M7 and Cortex-M4 images.
//
// ConfigureClocks programs the clock tree and is called by the Cortex-M7 only,
// from preinit. PublishFrequencies records the resulting frequencies in the
// HAL; each image has its own copy of those variables, so both call it.
package board

import (
	cortexm "pkg.si-go.dev/chip/arm/cortexm"
	"pkg.si-go.dev/chip/arm/cortexm/platform/st/stm32h7x7/hal"

	"pkg.si-go.dev/chip/arm/cortexm/platform/st/stm32h7x7/reg/flash"
	"pkg.si-go.dev/chip/arm/cortexm/platform/st/stm32h7x7/reg/pwr"
	"pkg.si-go.dev/chip/arm/cortexm/platform/st/stm32h7x7/reg/rcc"
	"pkg.si-go.dev/chip/arm/cortexm/platform/st/stm32h7x7/reg/syscfg"
)

const (
	hsiHz = 64_000_000
	hseHz = 16_000_000
	lseHz = 32_768

	// Set true only if HSE is fed by an external clock source instead of a crystal/resonator.
	hseBypass = false

	// PLL1:
	//   HSE / 2 * 120 = 960 MHz VCO
	//   PLL1P = 480 MHz SYSCLK
	//   PLL1Q = 120 MHz SDMMC kernel
	//   PLL1R = 480 MHz
	pll1M = 2
	pll1N = 120
	pll1P = 2
	pll1Q = 8
	pll1R = 2

	// PLL2:
	//   HSE / 8 * 300 = 600 MHz VCO
	//   PLL2P = 300 MHz
	//   PLL2Q = 300 MHz
	//   PLL2R = 200 MHz FMC/QSPI kernel
	pll2M = 8
	pll2N = 300
	pll2P = 2
	pll2Q = 2
	pll2R = 3

	// PLL3:
	//   HSE / 4 * 95 = 380 MHz VCO
	//   PLL3R = 38 MHz LTDC pixel clock (480x800 ST7701)
	pll3M = 4
	pll3N = 95
	pll3P = 2
	pll3Q = 7
	pll3R = 10

	pll1VCOHz = (hseHz / pll1M) * pll1N
	pll2VCOHz = (hseHz / pll2M) * pll2N
	pll3VCOHz = (hseHz / pll3M) * pll3N

	pll1PHz = pll1VCOHz / pll1P
	pll1QHz = pll1VCOHz / pll1Q
	pll1RHz = pll1VCOHz / pll1R

	pll2PHz = pll2VCOHz / pll2P
	pll2QHz = pll2VCOHz / pll2Q
	pll2RHz = pll2VCOHz / pll2R

	pll3PHz = pll3VCOHz / pll3P
	pll3QHz = pll3VCOHz / pll3Q
	pll3RHz = pll3VCOHz / pll3R

	cpuHz  = pll1PHz
	hclkHz = cpuHz / 2
	pclkHz = hclkHz / 2

	fmcKernelHz   = pll2RHz
	qspiKernelHz  = pll2RHz
	sdmmcKernelHz = pll1QHz
	ltdcPixelHz   = pll3RHz

	// DSI wrapper PLL:
	//   HSE / IDF * NDIV / ODF = PHY clock
	//   16 MHz / 4 * 125 / 1 = 500 MHz PHY
	//   lane byte clock = 500 / 8 = 62.5 MHz
	//   TX escape clock = 62.5 / 4 = 15.625 MHz
	dsiHostPLLIDF        = 4
	dsiHostPLLNDIV       = 125
	dsiHostPLLODF        = 1
	dsiHostTxEscapeCkdiv = 4

	dsiHostReferenceHz = hseHz
	dsiHostPhyHz       = hseHz / dsiHostPLLIDF * dsiHostPLLNDIV / dsiHostPLLODF
	dsiHostLaneByteHz  = dsiHostPhyHz / 8
	dsiHostTxEscapeHz  = dsiHostLaneByteHz / dsiHostTxEscapeCkdiv
)

// ConfigureClocks programs the H7x7 clock tree.
//
// This function is called from preinit, so avoid heap allocation and avoid
// depending on package globals that require .data/.bss initialization.
// ConfigureClocks programs the clock tree. Cortex-M7 only: call it from
// preinit, before releasing the Cortex-M4.
func ConfigureClocks() {
	state := cortexm.DisableInterrupts()

	configurePower()

	// Required for the DSI wrapper PLL reference.
	enableHSE(hseBypass)

	configurePLLSource()
	configurePLLs()
	configureBusPrescalers()
	configureFlashFor480MHz()

	enablePLLs()
	switchSystemClockToPLL1()

	configurePeripheralKernelClocks()
	enablePeripheralClocks()

	cortexm.DSB()
	cortexm.EnableInterrupts(state)
}

func configurePower() {
	pwr.Pwr.Cr3.SetSden(false)
	for !pwr.Pwr.Csr1.GetActvosrdy() {
	}

	rcc.Rcc.Apb4enr.SetSyscfgen(true)
	_ = rcc.Rcc.Apb4enr.GetSyscfgen()
	cortexm.DSB()

	pwr.Pwr.D3cr.SetVos(pwr.RegisterD3crFieldVosEnumScale1)
	for !pwr.Pwr.D3cr.GetVosrdy() {
	}

	syscfg.Syscfg.Pwrcr.SetOden(true)
	for !pwr.Pwr.D3cr.GetVosrdy() {
	}
}

func enableHSE(bypass bool) {
	rcc.Rcc.Cr.SetHseon(false)

	rcc.Rcc.Cr.SetHsebyp(bypass)
	rcc.Rcc.Cr.SetHseon(true)

	for !rcc.Rcc.Cr.GetHserdy() {
	}
}

func configurePLLSource() {
	// RCC PLL1/2/3 and the DSIHOST wrapper PLL all share the 16 MHz HSE crystal
	// so the LTDC pixel clock and DSI lane-byte clock stay frequency-locked.
	rcc.Rcc.Pllckselr.SetPllsrc(rcc.RegisterPllckselrFieldPllsrcEnumHse)

	rcc.Rcc.Pllckselr.SetDivm1(pll1M)
	rcc.Rcc.Pllckselr.SetDivm2(pll2M)
	rcc.Rcc.Pllckselr.SetDivm3(pll3M)
}

func configurePLLs() {
	rcc.Rcc.Cr.SetPll1on(false)
	rcc.Rcc.Cr.SetPll2on(false)
	rcc.Rcc.Cr.SetPll3on(false)

	rcc.Rcc.Pllcfgr.SetPll1fracen(false)
	rcc.Rcc.Pllcfgr.SetPll2fracen(false)
	rcc.Rcc.Pllcfgr.SetPll3fracen(false)

	rcc.Rcc.Pll1fracr.SetFracn1(0)
	rcc.Rcc.Pll2fracr.SetFracn2(0)
	rcc.Rcc.Pll3fracr.SetFracn3(0)

	// Wide VCO.
	rcc.Rcc.Pllcfgr.SetPll1vcosel(false)
	rcc.Rcc.Pllcfgr.SetPll2vcosel(false)
	rcc.Rcc.Pllcfgr.SetPll3vcosel(false)

	// PLL input ranges:
	//   PLL1: HSE / 2 = 8 MHz
	//   PLL2: HSE / 8 = 2 MHz
	//   PLL3: HSE / 4 = 4 MHz
	rcc.Rcc.Pllcfgr.SetPll1rge(rcc.RegisterPllcfgrFieldPll1rgeEnum8to16mhz)
	rcc.Rcc.Pllcfgr.SetPll2rge(rcc.RegisterPllcfgrFieldPll2rgeEnum2to4mhz)
	rcc.Rcc.Pllcfgr.SetPll3rge(rcc.RegisterPllcfgrFieldPll3rgeEnum4to8mhz)

	rcc.Rcc.Pll1divr.SetDivn1(pll1N - 1)
	rcc.Rcc.Pll1divr.SetDivp1(pll1P - 1)
	rcc.Rcc.Pll1divr.SetDivq1(pll1Q - 1)
	rcc.Rcc.Pll1divr.SetDivr1(pll1R - 1)

	rcc.Rcc.Pll2divr.SetDivn2(pll2N - 1)
	rcc.Rcc.Pll2divr.SetDivp2(pll2P - 1)
	rcc.Rcc.Pll2divr.SetDivq2(pll2Q - 1)
	rcc.Rcc.Pll2divr.SetDivr2(pll2R - 1)

	rcc.Rcc.Pll3divr.SetDivn3(pll3N - 1)
	rcc.Rcc.Pll3divr.SetDivp3(pll3P - 1)
	rcc.Rcc.Pll3divr.SetDivq3(pll3Q - 1)
	rcc.Rcc.Pll3divr.SetDivr3(pll3R - 1)

	rcc.Rcc.Pllcfgr.SetDivp1en(true)
	rcc.Rcc.Pllcfgr.SetDivq1en(true)
	rcc.Rcc.Pllcfgr.SetDivr1en(true)

	rcc.Rcc.Pllcfgr.SetDivp2en(true)
	rcc.Rcc.Pllcfgr.SetDivq2en(true)
	rcc.Rcc.Pllcfgr.SetDivr2en(true)

	rcc.Rcc.Pllcfgr.SetDivp3en(true)
	rcc.Rcc.Pllcfgr.SetDivq3en(true)
	rcc.Rcc.Pllcfgr.SetDivr3en(true)
}

func configureBusPrescalers() {
	// Apply before SYSCLK switches to PLL1.
	rcc.Rcc.D1cfgr.ClearBits(rcc.RegisterD1cfgrFieldD1cpreMask)

	rcc.Rcc.D1cfgr.SetHpre(rcc.RegisterD1cfgrFieldHpreEnumDiv2)
	rcc.Rcc.D1cfgr.SetD1ppre(rcc.RegisterD1cfgrFieldD1ppreEnumDiv2)

	rcc.Rcc.D2cfgr.SetD2ppre1(rcc.RegisterD2cfgrFieldD2ppre1EnumDiv2)
	rcc.Rcc.D2cfgr.SetD2ppre2(rcc.RegisterD2cfgrFieldD2ppre2EnumDiv2)

	rcc.Rcc.D3cfgr.SetD3ppre(rcc.RegisterD3cfgrFieldD3ppreEnumDiv2)
}

func configureFlashFor480MHz() {
	flash.Flash.Bank[0].Acr.SetLatency(4)
	for flash.Flash.Bank[0].Acr.GetLatency() != 4 {
	}

	flash.Flash.Bank[0].Acr.SetWrhighfreq(3)
	for flash.Flash.Bank[0].Acr.GetWrhighfreq() != 3 {
	}
}

func enablePLLs() {
	rcc.Rcc.Cr.SetRc48on(true)
	rcc.Rcc.Cr.SetPll1on(true)
	rcc.Rcc.Cr.SetPll2on(true)
	rcc.Rcc.Cr.SetPll3on(true)

	for !rcc.Rcc.Cr.GetPll1rdy() {
	}
	for !rcc.Rcc.Cr.GetPll2rdy() {
	}
	for !rcc.Rcc.Cr.GetPll3rdy() {
	}
	for !rcc.Rcc.Cr.GetRc48rdy() {
	}
}

func switchSystemClockToPLL1() {
	rcc.Rcc.Cfgr.SetSw(rcc.RegisterCfgrFieldSwEnumPll1)
	for rcc.Rcc.Cfgr.GetSws() != rcc.RegisterCfgrFieldSwsEnumPll1 {
	}
}

func configurePeripheralKernelClocks() {
	const (
		// Check these against your generated RCC enum docs.
		d1KernelPLL1Q = 0
		d1KernelPLL2R = 2
	)

	rcc.Rcc.D3ccipr.SetI2c4src(0) // PLK4

	// FMC = PLL2R = 200 MHz.
	rcc.Rcc.D1ccipr.SetFmcsrc(d1KernelPLL2R)

	// QSPI = PLL2R = 200 MHz.
	rcc.Rcc.D1ccipr.SetQspisrc(d1KernelPLL2R)

	// SDMMC = PLL1Q = 120 MHz.
	// Your generated field is bool: false = PLL1Q, true = PLL2R.
	rcc.Rcc.D1ccipr.SetSdmmcsrc(false)

	rcc.Rcc.D1ccipr.SetCkpersrc(0)

	rcc.Rcc.D2ccip1r.Store(0)
	rcc.Rcc.D2ccip2r.Store(0)
	rcc.Rcc.D3ccipr.Store(0)

	// LTDC pixel clock comes from PLL3R = 38 MHz.
	// DSIHOST byte clock comes from the DSI wrapper PLL using HSE = 16 MHz.
}

func enablePeripheralClocks() {
	rcc.Rcc.Ahb4enr.SetGpioaen(true)
	_ = rcc.Rcc.Ahb4enr.GetGpioaen()
	rcc.Rcc.Ahb4enr.SetGpioben(true)
	_ = rcc.Rcc.Ahb4enr.GetGpioben()
	rcc.Rcc.Ahb4enr.SetGpiocen(true)
	_ = rcc.Rcc.Ahb4enr.GetGpiocen()
	rcc.Rcc.Ahb4enr.SetGpioden(true)
	_ = rcc.Rcc.Ahb4enr.GetGpioden()
	rcc.Rcc.Ahb4enr.SetGpioeen(true)
	_ = rcc.Rcc.Ahb4enr.GetGpioeen()
	rcc.Rcc.Ahb4enr.SetGpiofen(true)
	_ = rcc.Rcc.Ahb4enr.GetGpiofen()
	rcc.Rcc.Ahb4enr.SetGpiogen(true)
	_ = rcc.Rcc.Ahb4enr.GetGpiogen()
	rcc.Rcc.Ahb4enr.SetGpiohen(true)
	_ = rcc.Rcc.Ahb4enr.GetGpiohen()
	rcc.Rcc.Ahb4enr.SetGpioien(true)
	_ = rcc.Rcc.Ahb4enr.GetGpioien()
	rcc.Rcc.Ahb4enr.SetGpiojen(true)
	_ = rcc.Rcc.Ahb4enr.GetGpiojen()
	rcc.Rcc.Ahb4enr.SetGpioken(true)
	_ = rcc.Rcc.Ahb4enr.GetGpioken()

	rcc.Rcc.Ahb3enr.SetFmcen(true)
	_ = rcc.Rcc.Ahb3enr.GetFmcen()

	rcc.Rcc.Ahb3enr.SetSdmmc1en(true)
	_ = rcc.Rcc.Ahb3enr.GetSdmmc1en()

	rcc.Rcc.Ahb3enr.SetQspien(true)
	_ = rcc.Rcc.Ahb3enr.GetQspien()

	rcc.Rcc.Ahb3enr.SetDma2den(true)
	_ = rcc.Rcc.Ahb3enr.GetDma2den()

	// LTDC/APB3 display block clock. Your generated RCC model exposes LTDCEN
	// but not a separate DSIEN.
	rcc.Rcc.Apb3enr.SetLtdcen(true)
	_ = rcc.Rcc.Apb3enr.GetLtdcen()

	rcc.Rcc.Apb2enr.SetUsart1en(true)
	_ = rcc.Rcc.Apb2enr.GetUsart1en()

	rcc.Rcc.Ahb2enr.SetRngen(true)
	_ = rcc.Rcc.Ahb2enr.GetRngen()
}

// PublishFrequencies records the clock frequencies ConfigureClocks
// programs in the HAL's frequency variables, which peripheral drivers read
// (for example the SDIO bus divider), and sets SysTick for the calling core.
func PublishFrequencies() {
	hal.D1cpre = hal.Div1
	hal.Hpre = hal.Div2
	hal.D1ppre = hal.Div2
	hal.D2ppre1 = hal.Div2
	hal.D2ppre2 = hal.Div2
	hal.D3ppre = hal.Div2
	hal.DivRtcHse = hal.Div32

	hal.HseFrequencyHz = hseHz
	hal.LseFrequencyHz = lseHz

	hal.Cpu1FrequencyHz = cpuHz
	hal.HpreFrequencyHz = hclkHz

	hal.Hclk1FrequencyHz = hclkHz
	hal.Hclk2FrequencyHz = hclkHz
	hal.Hclk3FrequencyHz = hclkHz
	hal.Hclk4FrequencyHz = hclkHz

	hal.Pclk1FrequencyHz = pclkHz
	hal.Pclk2FrequencyHz = pclkHz
	hal.Pclk3FrequencyHz = pclkHz
	hal.Pclk4FrequencyHz = pclkHz

	hal.Divp1FrequencyHz = pll1PHz
	hal.Divq1FrequencyHz = pll1QHz
	hal.Divr1FrequencyHz = pll1RHz

	hal.Divp2FrequencyHz = pll2PHz
	hal.Divq2FrequencyHz = pll2QHz
	hal.Divr2FrequencyHz = pll2RHz

	hal.Divp3FrequencyHz = pll3PHz
	hal.Divq3FrequencyHz = pll3QHz
	hal.Divr3FrequencyHz = pll3RHz

	hal.PllSourceFrequencyHz = hseHz

	// RTC is not enabled in this bring-up.
	hal.RtcSourceFrequencyHz = 0

	hal.I2c13SourceFrequencyHz = hal.Pclk1FrequencyHz
	hal.I2c4SourceFrequencyHz = hal.Pclk4FrequencyHz

	hal.Usart16SourceFrequencyHz = hal.Pclk2FrequencyHz
	hal.Usart234578SourceFrequencyHz = hal.Pclk1FrequencyHz

	hal.Spi123SourceFrequencyHz = hal.Divq1FrequencyHz
	hal.Spi45SourceFrequencyHz = hal.HsiFrequencyHz
	hal.Spi6SourceFrequencyHz = hal.HsiFrequencyHz

	// SDMMC from PLL1Q = 120 MHz.
	hal.SdmmcSourceFrequencyHz = hal.Divq1FrequencyHz

	hal.RngSourceFrequencyHz = hal.Rc48FrequencyHz

	hal.FmcSourceFrequencyHz = fmcKernelHz
	hal.QspiSourceFrequencyHz = qspiKernelHz
	hal.LtdcSourceFrequencyHz = ltdcPixelHz

	hal.DsiHostReferenceFrequencyHz = dsiHostReferenceHz
	hal.DsiHostPhyFrequencyHz = dsiHostPhyHz
	hal.DsiHostLaneByteFrequencyHz = dsiHostLaneByteHz
	hal.DsiHostTxEscapeFrequencyHz = dsiHostTxEscapeHz

	// CPU1 clock on the Cortex-M7, HCLK on the Cortex-M4.
	cortexm.UpdateSysTickFrequency(uint32(hal.CoreFrequencyHz()))
}

// Clocks the display driver needs.
const (
	// PLL3RHz is PLL3's R output, the LTDC pixel clock.
	PLL3RHz = pll3RHz
	// DSILaneByteHz is the DSI host's lane byte clock.
	DSILaneByteHz = dsiHostLaneByteHz
)
