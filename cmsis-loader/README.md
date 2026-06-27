# AT25SF128A QSPI Flash Loader — Arduino GIGA R1 WiFi

A CMSIS-format flash algorithm for the 16 MB Adesto AT25SF128A NOR flash
connected via QUADSPI on the Arduino GIGA R1 WiFi (STM32H747XI).

Compatible with **J-Link** (FLASH_ALGO_TYPE_CMSIS), **OpenOCD**
(`cmsis_flash` driver), **STM32CubeProgrammer** (as `.stldr`), and
**pyOCD**.

## Files

| File | Purpose |
|---|---|
| `at25sf128a_giga_r1.c` | Loader source — Init/UnInit/EraseSector/EraseChip/ProgramPage + FlashDevice |
| `at25sf128a_giga_r1.ld` | Linker script — flat SRAM layout |
| `Makefile` | Build rules |
| `JLinkDevices.xml` | Device registration for J-Link |
| `at25sf128a_giga_r1.elf` | Built loader (ELF format) |
| `at25sf128a_giga_r1.FLM` | Built loader (output, same as ELF) |

## Build

```sh
make
```

Requires `arm-none-eabi-gcc` on `PATH`. The output `.FLM` is the same ELF
under a different extension, which is the CMSIS convention.

Verify the build:

```sh
make inspect
```

You should see `Init`, `UnInit`, `EraseSector`, `EraseChip`, `ProgramPage`,
`BlankCheck`, `Verify`, and `FlashDevice` all present as global symbols.

## Install (J-Link)

1. Build: `make`
2. Find your J-Link user device directory:
   - Linux: `~/.config/SEGGER/JLink/JLinkDevices/`
   - macOS: `~/Library/Application Support/SEGGER/JLink/JLinkDevices/`
   - Windows: `%APPDATA%\SEGGER\JLink\JLinkDevices\`
3. Create a subdirectory `STM32H747XI_GIGA_R1/` in that location.
4. Copy `JLinkDevices.xml` and `at25sf128a_giga_r1.FLM` into it.
5. In your IDE's J-Link config, select device **`STM32H747XI_GIGA_R1`**.

Now `loadfile your_app.elf` programs both internal flash and your
`.qspi_flash` section in one shot.

## Install (OpenOCD)

```tcl
# In your OpenOCD config:
flash bank qspi_flash cmsis_flash 0x90000000 0x01000000 1 1 $_TARGETNAME \
    /path/to/at25sf128a_giga_r1.FLM
```

## Install (STM32CubeProgrammer)

Rename to `.stldr` and place in `STM32CubeProgrammer/bin/ExternalLoader/`.

```sh
cp at25sf128a_giga_r1.FLM AT25SF128A_GIGA_R1.stldr
```

Then in CubeProgrammer's external loader list, select
`AT25SF128A_GIGA_R1`.

## How it works

The loader runs from on-chip SRAM (linked at `0x20000000`, DTCM-RAM). Host
tools (J-Link, OpenOCD, etc.) load the ELF, then call the entry points by
symbol name:

```c
int Init(uint32_t adr, uint32_t clk, uint32_t func);
int UnInit(uint32_t func);
int EraseSector(uint32_t adr);
int EraseChip(void);
int ProgramPage(uint32_t adr, uint32_t sz, const uint8_t *buf);
int BlankCheck(uint32_t adr, uint32_t sz, uint8_t pat);
uint32_t Verify(uint32_t adr, uint32_t sz, const uint8_t *buf);
```

The `FlashDevice` struct at section `DevDscr` describes flash geometry to
the host without it having to execute code.

All flash operations use single-line QSPI commands — no QE bit dance, no
chip-state assumptions, works regardless of how the flash was left by
prior firmware. The QSPI clock prescaler is set conservatively (divide by
8 from the `qspi_ker_ck`) for reliability across temperature and Vcc
corners. Programming 16 MB takes about 30 seconds, which is a fair
tradeoff for "always works."

## Pin map (informational)

| Signal | Pin | AF |
|---|---|---|
| CLK | PF10 | 9 |
| nCS | PG6 | 10 |
| IO0 | PD11 | 9 |
| IO1 | PD12 | 9 |
| IO2 | PE2 | 9 |
| IO3 | PF6 | 10 |

Single-line ops only need CLK, nCS, IO0 (MOSI), and IO1 (MISO). IO2 and IO3
are configured but unused — leaving them unconfigured would also work, but
configuring them keeps the GPIO state clean.

## Troubleshooting

**"RAMCode did not respond in time"** — the loader couldn't initialize.
Most likely causes:

- Wrong device selected — make sure you picked `STM32H747XI_GIGA_R1` and
  not the stock `STM32H747XI_M7`.
- Loader file not found — J-Link looks in the same directory as the XML
  by default. Check the path.
- Init returned non-zero — flash didn't ID correctly. Run with verbose
  J-Link logging (`-jlinklog jlink.log`) and check whether the loader
  even ran. If it ran and Init returned 1, suspect QSPI clocks, pin
  configuration, or a faulty flash chip.

**Programming hangs or times out per-sector** — the SR1 BUSY polling
isn't seeing the chip return to idle. Either the flash isn't being
addressed correctly (pin issue) or your `wait_flash_idle` budget is too
small. The defaults are generous for AT25SF128A spec timings.

**Verify fails after program** — possible signal integrity at the QSPI
clock. The loader uses a slow prescaler so this should be rare, but
particularly long traces or marginal Vcc can cause issues. Try with
prescaler 15 instead of 7 in `Init` to halve the clock again.

## License

Public domain. Use freely.