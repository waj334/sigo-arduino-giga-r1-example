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

	"pkg.si-go.dev/board/arduino/gigar1wifi"
	"pkg.si-go.dev/chip/arm/cortexm"
	cm4 "pkg.si-go.dev/chip/arm/cortexm/platform/st/stm32h7x7/cm4"
	"pkg.si-go.dev/chip/arm/cortexm/platform/st/stm32h7x7/hal/pin"
	"pkg.si-go.dev/chip/arm/cortexm/platform/st/stm32h7x7/hal/sdmmc"
	"pkg.si-go.dev/drivers/cypress/cyw4343w/wifi"

	"github.com/waj334/sigo-arduino-giga-r1-example/board"
	"github.com/waj334/sigo-arduino-giga-r1-example/wlanipc"
)

// Cache is the driver's cache maintenance, as the board package's driver
// types take it: cache.NoCache here, as the CM4 has no D-cache.
type Cache = cortexm.DCache

const sdioFrequency = 50_000_000

var (
	WifiHost = gigar1wifi.NewWiFi()
	wifiBus  gigar1wifi.WiFiBus
)

func main() {
	// The Cortex-M7 programmed the clock tree before releasing this core;
	// record the frequencies in this image's HAL (the SDIO clock divider
	// reads SdmmcSourceFrequencyHz) and set SysTick to HCLK.
	board.PublishFrequencies()

	bell := &cm4.Doorbell{TxSemID: wlanipc.SemCM4ToCM7, RxSemID: wlanipc.SemCM7ToCM4}

	firmware, nvram, clm := wlanipc.WaitBoot()
	txBuf, rxBuf, ctrlBuf := wlanipc.Pools()

	srv := &wlanipc.Server[*gigar1wifi.WiFi, *cm4.Doorbell, pin.Pin]{
		HostWake: gigar1wifi.WLHostWake,
	}
	srv.BringUp = func() error {
		host := gigar1wifi.WiFiHostConfig
		host.Enable = true
		host.DMA = true

		// SDIO lines: pull-ups, very high speed.
		for _, p := range append([]pin.Pin{host.CK, host.CMD}, host.Dn[:4]...) {
			p.SetSpeedMode(pin.VeryHighSpeed)
			p.SetPullMode(pin.PullUp)
		}
		gigar1wifi.WLHostWake.SetMode(pin.Input)
		gigar1wifi.WLRegOn.SetMode(pin.Output)
		gigar1wifi.WLRegOn.High()
		gigar1wifi.BTRegOn.SetMode(pin.Output)
		gigar1wifi.BTRegOn.High()
		time.Sleep(250 * time.Millisecond)

		cm4.IrqSdmmc1.SetPriority(2)
		if err := gigar1wifi.WiFiHost.Configure(host); err != nil {
			return err
		}
		if wifiBus == nil {
			busConfig := gigar1wifi.WiFiBusConfig
			busConfig.TransferBuffer = wlanipc.TransferBuffer()
			bus, err := wifi.NewSDIOBus(gigar1wifi.WiFiHost, busConfig)
			if err != nil {
				return err
			}
			wifiBus = bus
		}
		if err := WifiHost.Configure(gigar1wifi.WiFiConfig{
			Bus:         wifiBus,
			Firmware:    firmware,
			Nvram:       nvram,
			Clm:         clm,
			TxPool:      pool.MustNewFixed[Cache](txBuf, wlanipc.TxPoolSlotSize, 32),
			RxPool:      pool.MustNewFixed[Cache](rxBuf, wlanipc.RxPoolSlotSize, 32),
			ControlPool: pool.MustNewFixed[Cache](ctrlBuf, wlanipc.CtrlPoolSlotSize, 32),
		}); err != nil {
			return err
		}
		if err := wifiBus.InitializeCard(); err != nil {
			return err
		}
		if err := gigar1wifi.WiFiHost.Reconfigure(sdmmc.SecondaryConfig{
			BusWidth: sdmmc.Width4Bit,
			BusSpeed: sdmmc.Hs,
		}); err != nil {
			return err
		}
		if err := gigar1wifi.WiFiHost.SetClockFrequency(sdioFrequency); err != nil {
			return err
		}
		if err := WifiHost.Initialize(); err != nil {
			return err
		}

		// The chip now drives WL_HOST_WAKE. EXTI8 → EXTI9_5 on this core's
		// NVIC; the HAL unmasks it in EXTI_C2IMR1 (CPU2), not CPU1's IMR.
		gigar1wifi.WLHostWake.SetInterrupt(pin.RisingEdge, func(pin.Pin) { srv.Wake() })
		return nil
	}

	if err := srv.Run(context.Background(), WifiHost, bell); err != nil {
		panic(err)
	}
}
