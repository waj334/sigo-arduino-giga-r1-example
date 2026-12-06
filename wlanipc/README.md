# wlanipc — Wi-Fi driver on the Cortex-M4

The CYW4343W driver and SDIO bus move to the CM4. lwIP, TLS, MQTT, SNTP, the
display and the ATECC608A stay on the CM7. On the CM7, `Proxy` implements
`net.NetDevice`, so the network stack does not change.

Status: wired in, both images build (`make`, or `sigoc build` with the
`cores:` list in `target.yaml`). **Not yet run on hardware.**

## Memory map

| Region | Address | Size | Contents | Cache (CM7) |
|---|---|---|---|---|
| SRAM4 (D3) | `0x38000000` | ~4.3 KiB of 64 | `Shared`: BootInfo, LinkUp, Down ring, Up ring, CallBlock | non-cacheable (MPU region 7, `configureMPUForSharedSRAM4` in `mpu.go`) |
| AXI SRAM net window | `0x24060000` | 102 of 128 KiB | `TxBuffers` 8×1536 B, CM4 driver TX/RX/ctrl pools (24 K + 64 K + 2 K) | non-cacheable (existing MPU region 4) |
| AXI SRAM below window | `0x24000000` | ≤ 384 KiB | CM7 `.sram_axi`, `.data`, `.bss` | non-cacheable |
| D2 SRAM1–3 | `0x10000000` | 288 KiB | CM4 `.data`/`.bss`/heap/stack (linker default) | — |
| QSPI | `0x90000000` | — | Wi-Fi firmware blobs, linked into the CM7 image only; the CM4 reads them through `BootInfo` | — |

Shared objects use fixed addresses (`SharedBlock()`, `TxBlock()`, `Pools()`), not
linker sections, so the two ELFs cannot disagree about where they are.

The window must be in AXI SRAM because the SDMMC1 IDMA can reach only D1
memory (AXI SRAM, FMC/SDRAM, QSPI), not D2 or D3 SRAM.

The CM7 uses 0x24000000–0x24050300 (`.sram_axi` 225 K terminal layer +
`.data` + `.bss`), which leaves ~63 K of headroom below the window.
`target.ld` fails the link if `__bss_end` passes 0x24060000.

The CM4 image links into flash bank 2 (0x08100000) and D2 SRAM, so the only
memory the images share is SRAM4 and the net window.

## Rings

The `ipc.Channel` rings are single-producer, single-consumer (SPSC), and each
core has only 4 doorbell handler slots (`cm7BellSlots` / `cm4BellSlots`). So
there are exactly two rings, each carrying a 16-byte tagged `Msg`, and each
producer side serializes pushes with a mutex (`Proxy.downMu`, `Server.upMu`).

Doorbells: HSEM 1 rings the CM4 and HSEM 2 rings the CM7. HSEM 0 is pulsed
by `BootCM4`.

| Ring | Producer | Kind | A | B | C | Status |
|---|---|---|---|---|---|---|
| Down (64) | CM7 | `KindTx` | TX buffer index | length | | |
| | | `KindRxRelease` | RX token | | | |
| | | `KindCall` + Op | sequence | | | |
| Up (64) | CM4 | `KindRx` | frame address | length | RX token | |
| | | `KindTxDone` | TX buffer index | | | ok/err |
| | | `KindReturn` + Op | sequence | | | ok/err/timeout |
| | | `KindLink` | (wakeup; state in `Shared.LinkUp`) | | | |

The ring depth (64) is at least RX inflight (16) + TX buffers (8) + 1 call +
link wakeups. Under those limits `TrySend` cannot fail, so no path blocks a
core on a full ring.

## Data path

- **RX is zero-copy.** The driver's `RxFrame` points into the CM4 RX pool.
  The server parks it in `inflight[tok]` and sends `KindRx{addr,len,tok}`.
  The proxy builds a `net.RxFrame` over the same memory, with a static
  `releaseRx` function (no closure, no allocation). When lwIP frees the pbuf,
  the proxy sends `KindRxRelease{tok}` and the CM4 calls the driver's
  original `Release`.
- **TX is one copy.** The proxy takes a free index from `txFree`, copies the
  frame into `TxBuffers[i]` and sends `KindTx`. The CM4 calls
  `drv.SendEthernet`, which copies into the driver pool anyway, then returns
  the index with `KindTxDone`. If no buffer is free, `SendEthernet` returns
  `ErrTxBusy`, the same as the driver's pool-exhausted case.

## Control path

There is one outstanding RPC at a time (`Proxy.callMu`). The CM7 writes its
arguments into `Shared.Call` and sends `KindCall{op,seq}`. A CM4 worker
goroutine runs the call so that a long Join or Scan does not stall the data
path. The worker writes the results and sends `KindReturn{op,seq,status}`.
Error text goes in `Call.Err`, because `error` values cannot cross images.

The CM4 enforces the deadline (`TimeoutMs`), so it never writes the
CallBlock after the CM7 has given up waiting. The CM7 adds a 2 s grace
period only to detect a hung CM4.

| Op | Replaces in main.go |
|---|---|
| `OpInit` | `configureSDIO` + `configureWifiHost` |
| `OpStart` | `WifiHost.Start` |
| `OpInfo` | `MACAddress`, `FirmwareVersion`, `CLMVersion` |
| `OpScan` | `ScanNetworks` (≤ 32 results) |
| `OpJoin` / `OpLeave` | `Join` / `Leave` |
| `OpRSSI` | `RSSI` (also used by mqtt.go) |

## Boot sequence

```
CM7 preinit       MPU: add region 7 (SRAM4) next to regions 0/1/2/4
                  stop clearing BOOT_C2 (init.go) — BootCM4 sets it
CM7 stateInit     RTC, I2C, touch, QSPI (memory-mapped), DMA2D, display
                  proxy.Init(bell, firmware, nvram, clm)   // clear SRAM4, BootInfo, Down ring
                  cm7.BootCM4()
                  proxy.Attach(ctx, bell)                  // waits for the Up ring
                  proxy.Initialize(ctx)                    // CM4 runs BringUp
CM4 main          WaitBoot → Pools → Server.Run → InitProducer(Up) → AttachConsumer(Down)
```

## Interrupts and host wake

The CM4 alone enables SDMMC1 and EXTI9_5 (PI8, WL_HOST_WAKE). The shared
pin HAL unmasks the line in EXTI_C2IMR1 on the CM4 build, so the CM7's
EXTI_CPUIMR1 is untouched.

The driver's SDIO bus is created with `wifi.SDIOBusConfig.HostWakeOOB`,
which sets the CYW4343W's separate-interrupt register so WL_HOST_WAKE goes
high while the chip has an interrupt pending. `Server.poll` keeps polling while the pin is high, and
otherwise parks in `event.Event.WaitTimeout` (sigo's `event` package) until
the rising-edge handler calls `Server.Wake`. An edge between the level check
and the wait stays pending in the Event, so none are lost. The wait is capped
at `HostWakeFallback` (10 ms) only so the driver still runs if a board never
raises the pin.

`Server` is generic over the driver, the doorbell and the pin
(`Server[*wifi.Cyw4343w[sdio.SDIO, Cache], *cm4.Doorbell, pin.Pin]`), so
`Poll`, `Notify` and `pin.Pin.Get` are direct calls. A board without the
pin uses `NoHostWake`, which polls every millisecond.

## Open items

1. ~~Port the HAL to the CM4.~~ Done in pkg.si-go.dev/chip: both cores use
   the shared `stm32h7x7/hal` and `stm32h7x7/reg` packages.
2. ~~Route SDMMC1 and EXTI8 to the CM4; wait on WL_HOST_WAKE.~~ Done; see
   above. Not verified on hardware that the GIGA's NVRAM and wiring deliver
   the OOB edge. If not, the 10 ms fallback still keeps everything working.
   The ipc doorbells park on `event.Event` too, so neither core spins while
   its rings are idle.
3. Pin and RCC registers are shared. The CM7 configures clocks before
   `BootCM4`; the CM4 should only touch the GPIOB/C/D/I pins it owns.
4. A CM7-side `ErrTimeout` (no reply within deadline + 2 s) means the CM4 is
   wedged and may still write the CallBlock; treat it as fatal (reset both
   cores) rather than issuing another call.
5. ~~Keep the CM4 halted in provisioning mode.~~ Done: `BootCM4` runs only
   from `configureNetworkHardware`, which provisioning mode reaches only
   after the ATECC608A zones are locked.
