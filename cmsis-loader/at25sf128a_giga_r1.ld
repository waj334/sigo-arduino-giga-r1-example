/*
 * Linker script for AT25SF128A flash loader.
 *
 * Produces an ELF in CMSIS Flash Algorithm format. The host tool's parser
 * (J-Link, OpenOCD, etc.) requires specific section names:
 *   PrgCode  — executable code
 *   PrgData  — initialized data
 *   DevDscr  — the FlashDevice descriptor struct
 *
 * Standard ELF names (.text, .data, .bss) cause J-Link to reject the file
 * with "Algo error: Cannot find PrgData section."
 *
 * Links at AXI SRAM (0x24000000). Host tool overwrites whatever was there;
 * the loader's bytes get replaced by user .data/.axi_sram contents on the
 * next download step, which is fine — by then the loader has done its job.
 */

ENTRY(Init)

EXTERN(Init)
EXTERN(UnInit)
EXTERN(EraseSector)
EXTERN(EraseChip)
EXTERN(ProgramPage)
EXTERN(BlankCheck)
EXTERN(Verify)
EXTERN(FlashDevice)

MEMORY {
    SRAM (rwx) : ORIGIN = 0x24040000, LENGTH = 0x20000
}

SECTIONS
{
    PrgCode ORIGIN(SRAM) : ALIGN(4)
    {
        *(.text)
        *(.text.*)
        *(.rodata)
        *(.rodata.*)
        . = ALIGN(4);
    } > SRAM

    PrgData : ALIGN(4)
    {
        *(.data)
        *(.data.*)
        *(.bss)
        *(.bss.*)
        *(COMMON)
        . = ALIGN(4);
    } > SRAM

    DevDscr : ALIGN(4)
    {
        KEEP(*(DevDscr))
    } > SRAM
}
