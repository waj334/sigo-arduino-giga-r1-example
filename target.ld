/* The last 64 KiB of the QSPI flash (0x90FF0000) hold the saved Wi-Fi
 * settings (settings.go), outside the image so flashing keeps them. */
#define EXTRA_MEMORY_REGIONS \
    SDRAM_BANK1 (rwx) : ORIGIN = 0xC0000000, LENGTH = 8M \
    QSPI_FLASH  (r)   : ORIGIN = 0x90000000, LENGTH = 16M - 64K

/* The stm32h747xi-cm7 CPU passes default regions with -D; replace them. */
#undef HEAP_REGION
#undef STACK_REGION
#define HEAP_REGION SDRAM_BANK1
#define STACK_REGION DTCM

#define HEAP_RESERVED_SECTIONS \
    .sdram_framebuffer (NOLOAD) : ALIGN(0x200000) \
    { \
        __sdram_framebuffer_start = .; \
        KEEP(*(.sdram_framebuffer.bank0)) \
        . = ALIGN(0x200000); \
        KEEP(*(.sdram_framebuffer.bank1)) \
        KEEP(*(.sdram_framebuffer)) \
        KEEP(*(.sdram_framebuffer.*)) \
        . = ALIGN(0x200000); \
        __sdram_framebuffer_end = .; \
    } > SDRAM_BANK1 \
    .sdram_bank1 (NOLOAD) : ALIGN(32) \
    { \
        __sdram_bank1_start = .; \
        KEEP(*(.sdram_bank1)) \
        KEEP(*(.sdram_bank1.*)) \
        . = ALIGN(32); \
        __sdram_bank1_end = .; \
    } > SDRAM_BANK1

#include <linker_stm32h747xi.ld>

SECTIONS
{
    .qspi_flash :
    {
        __qspi_flash_start = .;
        KEEP(*(.qspi_flash))
        KEEP(*(.qspi_flash.*))
        . = ALIGN(4);
        __qspi_flash_end = .;
    } > QSPI_FLASH
}

/* Code and .data load images go in FLASH (target.yaml), up to the Cortex-M4's
 * image, which starts CM4_TEXT_OFFSET into it. main.go boots the Cortex-M4
 * from __cm4_image_start (stm32h7x7.SetCM4BootAddress). */
__cm4_image_start = ORIGIN(FLASH) + (CM4_TEXT_OFFSET);
ASSERT(__cm4_image_start % 0x20000 == 0, "CM4_TEXT_OFFSET (target.yaml) isn't on a 128 KiB flash sector boundary")
ASSERT(__data_source + __data_size <= __cm4_image_start, "CM7 image overlaps the CM4 image (CM4_TEXT_OFFSET in target.yaml)")

/* The top 128 KiB of AXI SRAM (0x24060000) belongs to the Cortex-M4's Wi-Fi
 * driver: shared TX buffers and its SDIO DMA pools (wlanipc.NetWindowBase).
 * Nothing the Cortex-M7 links may reach into it. */
ASSERT(__bss_end <= 0x24060000, "CM7 AXI SRAM overlaps the CM4 net window (wlanipc.NetWindowBase)")
