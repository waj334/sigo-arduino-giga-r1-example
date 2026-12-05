// Cortex-M4 image: owns SDIO1 and the CYW4343W and serves wlanipc to the
// Cortex-M7 (see wlanipc/README.md). Built as the cm4 core in target.yaml.
//
// Interrupts used on this core only: SDMMC1 (SDIO) and EXTI9_5 (PI8,
// WL_HOST_WAKE, via EXTI_C2IMR1). The Cortex-M7 image enables neither.
package main

import (
	"context"
	"pool"
	"time"

	cm4 "pkg.si-go.dev/chip/arm/cortexm/platform/st/stm32h7x7/cm4"
	"pkg.si-go.dev/chip/arm/cortexm/platform/st/stm32h7x7/hal/pin"
	"pkg.si-go.dev/chip/arm/cortexm/platform/st/stm32h7x7/hal/sdio"
	"pkg.si-go.dev/drivers/cypress/cyw4343w/wifi"

	"cache"

	"github.com/waj334/sigo-arduino-giga-r1-example/board"
	"github.com/waj334/sigo-arduino-giga-r1-example/wlanipc"
)

type Cache = cache.NoCache // the CM4 has no D-cache

const (
	sdioFrequency = 50_000_000

	wlHostWake = pin.PI8
	wlOn       = pin.PB10
	btOn       = pin.PA10
)

var (
	SDIO1    = sdio.SDIO1
	WifiHost = wifi.New[sdio.SDIO, Cache]()
)

func main() {
	// The Cortex-M7 programmed the clock tree before releasing this core;
	// record the frequencies in this image's HAL (the SDIO clock divider
	// reads SdmmcSourceFrequencyHz) and set SysTick to HCLK.
	board.PublishFrequencies()

	bell := &cm4.Doorbell{TxSemID: wlanipc.SemCM4ToCM7, RxSemID: wlanipc.SemCM7ToCM4}

	firmware, nvram, clm := wlanipc.WaitBoot()
	txBuf, rxBuf, ctrlBuf := wlanipc.Pools()

	srv := &wlanipc.Server[*wifi.Cyw4343w[sdio.SDIO, Cache], *cm4.Doorbell, pin.Pin]{
		HostWake: wlHostWake,
	}
	srv.BringUp = func() error {
		// SDIO lines: pull-ups, very high speed.
		for _, p := range []pin.Pin{pin.PC8, pin.PC9, pin.PC10, pin.PC11, pin.PC12, pin.PD2} {
			p.SetSpeedMode(pin.VeryHighSpeed)
			p.SetPullMode(pin.PullUp)
		}
		wlHostWake.SetMode(pin.Input)
		wlOn.SetMode(pin.Output)
		wlOn.High()
		btOn.SetMode(pin.Output)
		btOn.High()
		time.Sleep(250 * time.Millisecond)

		cm4.IrqSdmmc1.SetPriority(2)
		if err := SDIO1.Configure(sdio.Config{
			Enable: true,
			CK:     pin.PC12,
			Dn:     [8]pin.Pin{pin.PC8, pin.PC9, pin.PC10, pin.PC11},
			CMD:    pin.PD2,
			DMA:    true,
		}); err != nil {
			return err
		}
		if err := WifiHost.Configure(wifi.Config[sdio.SDIO, Cache]{
			Host:        SDIO1,
			Firmware:    firmware,
			Nvram:       nvram,
			Clm:         clm,
			TxPool:      pool.MustNewFixed[Cache](txBuf, wlanipc.TxPoolSlotSize, 32),
			RxPool:      pool.MustNewFixed[Cache](rxBuf, wlanipc.RxPoolSlotSize, 32),
			ControlPool: pool.MustNewFixed[Cache](ctrlBuf, wlanipc.CtrlPoolSlotSize, 32),
			HostWakeOOB:    true,
			TransferBuffer: wlanipc.TransferBuffer(),
		}); err != nil {
			return err
		}
		if err := WifiHost.InitializeCard(); err != nil {
			return err
		}
		if err := SDIO1.Reconfigure(sdio.SecondaryConfig{
			BusWidth: sdio.Width4Bit,
			BusSpeed: sdio.Hs,
		}); err != nil {
			return err
		}
		if err := SDIO1.SetClockFrequency(sdioFrequency); err != nil {
			return err
		}
		if err := WifiHost.Initialize(); err != nil {
			return err
		}

		// The chip now drives WL_HOST_WAKE. EXTI8 → EXTI9_5 on this core's
		// NVIC; the HAL unmasks it in EXTI_C2IMR1 (CPU2), not CPU1's IMR.
		wlHostWake.SetInterrupt(pin.RisingEdge, func(pin.Pin) { srv.Wake() })
		return nil
	}

	if err := srv.Run(context.Background(), WifiHost, bell); err != nil {
		panic(err)
	}
}
