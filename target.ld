#define EXTRA_MEMORY_REGIONS \
    SDRAM_BANK1 (rwx) : ORIGIN = 0xC0000000, LENGTH = 8M \
    QSPI_FLASH  (r)   : ORIGIN = 0x90000000, LENGTH = 16M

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