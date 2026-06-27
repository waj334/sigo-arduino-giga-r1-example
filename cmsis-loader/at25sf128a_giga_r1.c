/*
 * AT25SF128A QSPI Flash Algorithm for Arduino GIGA R1 WiFi
 *
 * CMSIS Flash Algorithm format. Builds to a standalone ELF that runs from
 * SRAM. Compatible with J-Link (FLASH_ALGO_TYPE_CMSIS), OpenOCD's
 * cmsis_flash driver, STM32CubeProgrammer (as .stldr), and pyOCD.
 *
 * Hardware
 *   STM32H747XI on Arduino GIGA R1 WiFi
 *   Adesto AT25SF128A 128 Mbit / 16 MB NOR flash
 *
 * QUADSPI Pin Map (Bank 1)
 *   CLK    PF10  AF9
 *   nCS    PG6   AF10
 *   IO0    PD11  AF9
 *   IO1    PD12  AF9
 *   IO2    PE2   AF9   (configured but unused — single-line ops only)
 *   IO3    PF6   AF10  (configured but unused — single-line ops only)
 *
 * Design notes
 *   - All flash operations run single-line. The QE bit in SR2 is not
 *     required, so the loader works regardless of prior chip state.
 *   - QSPI prescaler is set high (slow) for reliability; flashing 16 MB
 *     this way takes ~30s — acceptable for a build-cycle tool.
 *   - All waits are bounded spin loops; the loader has no scheduler and
 *     no concept of wall time.
 */

#include <stdint.h>

/* ========================= Peripheral addresses ========================= */

#define QUADSPI_BASE    0x52005000UL
#define RCC_BASE        0x58024400UL
#define GPIOD_BASE      0x58020C00UL
#define GPIOE_BASE      0x58021000UL
#define GPIOF_BASE      0x58021400UL
#define GPIOG_BASE      0x58021800UL

#define REG32(addr)     (*(volatile uint32_t *)(addr))

#define QUADSPI_CR      REG32(QUADSPI_BASE + 0x00)
#define QUADSPI_DCR     REG32(QUADSPI_BASE + 0x04)
#define QUADSPI_SR      REG32(QUADSPI_BASE + 0x08)
#define QUADSPI_FCR     REG32(QUADSPI_BASE + 0x0C)
#define QUADSPI_DLR     REG32(QUADSPI_BASE + 0x10)
#define QUADSPI_CCR     REG32(QUADSPI_BASE + 0x14)
#define QUADSPI_AR      REG32(QUADSPI_BASE + 0x18)
#define QUADSPI_DR      REG32(QUADSPI_BASE + 0x20)
/* Byte-wide access to DR for single-byte FIFO push/pop */
#define QUADSPI_DR_BYTE (*(volatile uint8_t *)(QUADSPI_BASE + 0x20))

#define RCC_AHB3RSTR    REG32(RCC_BASE + 0x7C)
#define RCC_AHB3ENR     REG32(RCC_BASE + 0xD4)
#define RCC_AHB4ENR     REG32(RCC_BASE + 0xE0)

/* QUADSPI CR bits */
#define CR_EN           (1U << 0)
#define CR_ABORT        (1U << 1)
#define CR_SSHIFT       (1U << 4)
#define CR_PRESCALER_SHIFT  24

/* QUADSPI SR bits */
#define SR_TEF          (1U << 0)
#define SR_TCF          (1U << 1)
#define SR_FTF          (1U << 2)
#define SR_BUSY         (1U << 5)

/* QUADSPI FCR bits (all write-1-to-clear) */
#define FCR_CTEF        (1U << 0)
#define FCR_CTCF        (1U << 1)
#define FCR_CSMF        (1U << 3)
#define FCR_CTOF        (1U << 4)
#define FCR_ALL         (FCR_CTEF | FCR_CTCF | FCR_CSMF | FCR_CTOF)

/* QUADSPI CCR field shifts */
#define CCR_IMODE_SHIFT     8
#define CCR_ADMODE_SHIFT    10
#define CCR_ADSIZE_SHIFT    12
#define CCR_DMODE_SHIFT     24
#define CCR_FMODE_SHIFT     26

/* Line counts */
#define LINES_NONE      0
#define LINES_SINGLE    1

/* Functional modes */
#define FMODE_IWRITE    0
#define FMODE_IREAD     1

/* Address size encoding */
#define ADSIZE_24BIT    2

/* AT25SF128A command set */
#define CMD_WREN        0x06    /* Write Enable */
#define CMD_RDSR1       0x05    /* Read Status Register 1 */
#define CMD_RDID        0x9F    /* JEDEC ID — returns 1F 89 01 */
#define CMD_PP          0x02    /* Page Program (1-1-1) */
#define CMD_SE          0x20    /* Sector Erase, 4 KB */
#define CMD_CE          0xC7    /* Chip Erase */
#define CMD_RST_EN      0x66    /* Enable Reset */
#define CMD_RST         0x99    /* Reset */
#define CMD_READ        0x03    /* Read data bytes, 1-1-1 */

/* AT25SF128A SR1 bits */
#define SR1_BUSY        (1U << 0)

/* Geometry */
#define FLASH_BASE      0x90000000UL
#define FLASH_SIZE      0x01000000UL    /* 16 MB */
#define FLASH_PAGE_SIZE 256
#define HOST_PAGE_SIZE  4096
#define SECTOR_SIZE     4096

/* JEDEC ID expected from AT25SF128A */
#define JEDEC_MFR       0x1F
#define JEDEC_TYPE      0x89
#define JEDEC_CAPACITY  0x01

/* Spin counts — generous bounds, runs from RAM at unknown CPU freq */
#define SPIN_QSPI       10000000UL
#define SPIN_TCF        10000000UL
#define SPIN_FTF        1000000UL

/* ========================= Helpers ========================= */

static void delay_cycles(uint32_t count)
{
    volatile uint32_t i;
    for (i = 0; i < count; i++) {
        __asm volatile ("nop");
    }
}

/* Configure a GPIO pin as alternate function, very high speed, no pull. */
static void config_pin(uint32_t gpio_base, int pin, int af)
{
    volatile uint32_t *moder   = (volatile uint32_t *)(gpio_base + 0x00);
    volatile uint32_t *ospeedr = (volatile uint32_t *)(gpio_base + 0x08);
    volatile uint32_t *pupdr   = (volatile uint32_t *)(gpio_base + 0x0C);
    volatile uint32_t *afrl    = (volatile uint32_t *)(gpio_base + 0x20);
    volatile uint32_t *afrh    = (volatile uint32_t *)(gpio_base + 0x24);

    *moder   = (*moder   & ~(3U << (pin * 2))) | (2U << (pin * 2));
    *ospeedr = (*ospeedr & ~(3U << (pin * 2))) | (3U << (pin * 2));
    *pupdr   =  *pupdr   & ~(3U << (pin * 2));

    if (pin < 8) {
        *afrl = (*afrl & ~(0xFU << (pin * 4))) | ((uint32_t)af << (pin * 4));
    } else {
        int p = pin - 8;
        *afrh = (*afrh & ~(0xFU << (p * 4))) | ((uint32_t)af << (p * 4));
    }
}

static int wait_qspi_idle(void)
{
    uint32_t spin = SPIN_QSPI;
    while ((QUADSPI_SR & SR_BUSY) && --spin) {
        /* spin */
    }
    return spin ? 0 : 1;
}

static int wait_tcf(void)
{
    uint32_t spin = SPIN_TCF;
    while (!(QUADSPI_SR & SR_TCF) && --spin) {
        if (QUADSPI_SR & SR_TEF) {
            QUADSPI_FCR = FCR_CTEF;
            return 1;
        }
    }
    if (!spin) return 1;
    QUADSPI_FCR = FCR_CTCF;
    return 0;
}

static void clear_flags(void)
{
    QUADSPI_FCR = FCR_ALL;
}

/* Issue an instruction-only QSPI command (no address, no data). */
static int qspi_cmd(uint8_t op)
{
    if (wait_qspi_idle()) return 1;
    clear_flags();
    QUADSPI_CCR = ((uint32_t)FMODE_IWRITE << CCR_FMODE_SHIFT)
                | ((uint32_t)LINES_SINGLE << CCR_IMODE_SHIFT)
                | op;
    return wait_tcf();
}

/* Read 1..4 bytes from a status-style register (no address phase). */
static int qspi_read_reg(uint8_t op, uint8_t *buf, int len)
{
    if (wait_qspi_idle()) return 1;
    clear_flags();
    QUADSPI_DLR = (uint32_t)(len - 1);
    QUADSPI_CCR = ((uint32_t)FMODE_IREAD   << CCR_FMODE_SHIFT)
                | ((uint32_t)LINES_SINGLE  << CCR_DMODE_SHIFT)
                | ((uint32_t)LINES_SINGLE  << CCR_IMODE_SHIFT)
                | op;

    for (int i = 0; i < len; i++) {
        uint32_t spin = SPIN_FTF;
        while (!(QUADSPI_SR & SR_FTF) && --spin) {
            if (QUADSPI_SR & SR_TEF) {
                QUADSPI_FCR = FCR_CTEF;
                return 1;
            }
        }
        if (!spin) return 1;
        buf[i] = QUADSPI_DR_BYTE;
    }
    return wait_tcf();
}

/* Poll AT25SF128A SR1 until BUSY clears. timeout_iters is a coarse bound;
 * each iteration runs one QSPI command. */
static int wait_flash_idle(uint32_t timeout_iters)
{
    while (timeout_iters--) {
        uint8_t sr1;
        if (qspi_read_reg(CMD_RDSR1, &sr1, 1)) return 1;
        if (!(sr1 & SR1_BUSY)) return 0;
    }
    return 1;
}

/* ========================= CMSIS entry points ========================= */

/*
 * Init: bring up QSPI, verify chip identity, leave peripheral ready for
 * indirect-mode commands.
 *
 * adr  — base address of the flash bank (0x90000000); informational
 * clk  — CPU clock as detected by host tool; ignored (we use slow prescaler)
 * func — operation type the host is about to perform; ignored
 *
 * Returns 0 on success, non-zero on any failure (host will abort).
 *
 * All entry points carry __attribute__((used)) because the host tool calls
 * them by symbol name; nothing in the loader references them, so linker
 * --gc-sections would otherwise discard them.
 */
__attribute__((used))
int Init(uint32_t adr, uint32_t clk, uint32_t func)
{
    (void)adr;
    (void)clk;
    (void)func;

    /* 1. Enable QSPI and required GPIO clocks. */
    RCC_AHB3ENR |= (1U << 14);                  /* QSPIEN */
    RCC_AHB4ENR |= (1U << 3)                    /* GPIODEN */
                 | (1U << 4)                    /* GPIOEEN */
                 | (1U << 5)                    /* GPIOFEN */
                 | (1U << 6);                   /* GPIOGEN */

    /* 2. Reset QSPI peripheral to a clean state. */
    RCC_AHB3RSTR |=  (1U << 14);
    RCC_AHB3RSTR &= ~(1U << 14);

    /* 3. Configure GPIOs for QUADSPI alternate function. */
    config_pin(GPIOD_BASE, 11, 9);              /* IO0 — AF9 */
    config_pin(GPIOD_BASE, 12, 9);              /* IO1 — AF9 */
    config_pin(GPIOE_BASE,  2, 9);              /* IO2 — AF9 */
    config_pin(GPIOF_BASE,  6, 10);             /* IO3 — AF10 */
    config_pin(GPIOF_BASE, 10, 9);              /* CLK — AF9 */
    config_pin(GPIOG_BASE,  6, 10);             /* nCS — AF10 */

    /* 4. Configure QUADSPI.
     *    DCR: FSIZE = 23 (16 MB), CSHT = 2, CKMODE = 0
     *    CR:  PRESCALER = 7 (slow), SSHIFT = 1, EN = 1
     */
    QUADSPI_DCR = (23U << 16) | (2U << 8);
    QUADSPI_CR  = (7U << CR_PRESCALER_SHIFT) | CR_SSHIFT | CR_EN;

    delay_cycles(1000);                         /* Let peripheral settle. */

    /* 5. Verify chip identity. */
    uint8_t id[3];
    if (qspi_read_reg(CMD_RDID, id, 3)) {
        return 1;
    }
    if (id[0] != JEDEC_MFR ||
        id[1] != JEDEC_TYPE ||
        id[2] != JEDEC_CAPACITY) {
        return 1;
    }

    /* 6. Software reset for a known starting state. */
    if (qspi_cmd(CMD_RST_EN)) return 1;
    if (qspi_cmd(CMD_RST))    return 1;
    delay_cycles(10000);                        /* tRST ≥ 30 µs */

    return 0;
}

__attribute__((used))
int UnInit(uint32_t func)
{
    (void)func;
    /* Leave peripheral enabled — host may verify by reading back through
     * the loader's read path (which goes through Init again on next call). */
    return 0;
}

__attribute__((used))
int EraseSector(uint32_t adr)
{
    uint32_t offset = adr - FLASH_BASE;

    if (qspi_cmd(CMD_WREN)) return 1;

    if (wait_qspi_idle()) return 1;
    clear_flags();
    QUADSPI_CCR = ((uint32_t)FMODE_IWRITE  << CCR_FMODE_SHIFT)
                | ((uint32_t)ADSIZE_24BIT  << CCR_ADSIZE_SHIFT)
                | ((uint32_t)LINES_SINGLE  << CCR_ADMODE_SHIFT)
                | ((uint32_t)LINES_SINGLE  << CCR_IMODE_SHIFT)
                | CMD_SE;
    QUADSPI_AR = offset;

    if (wait_tcf()) return 1;

    /* tSE: max 400 ms, typical ~45 ms. ~5000 polls is generous. */
    return wait_flash_idle(50000);
}

__attribute__((used))
int EraseChip(void)
{
    if (qspi_cmd(CMD_WREN)) return 1;
    if (qspi_cmd(CMD_CE))   return 1;

    /* tCE: max ~80 s. ~10M polls is generous. */
    return wait_flash_idle(10000000);
}

__attribute__((used))
int ProgramPage(uint32_t adr, uint32_t sz, const uint8_t *buf)
{
    if (adr < FLASH_BASE || sz == 0 || sz > FLASH_SIZE ||
        (adr - FLASH_BASE) > (FLASH_SIZE - sz)) {
        return 1;
    }

    uint32_t offset = adr - FLASH_BASE;

    while (sz > 0) {
        uint32_t page_off = offset & (FLASH_PAGE_SIZE - 1);
        uint32_t chunk    = FLASH_PAGE_SIZE - page_off;
        if (chunk > sz) {
            chunk = sz;
        }

        if (qspi_cmd(CMD_WREN)) {
            return 1;
        }

        if (wait_qspi_idle()) {
            return 1;
        }

        clear_flags();

        QUADSPI_DLR = chunk - 1;
        QUADSPI_CCR = ((uint32_t)FMODE_IWRITE << CCR_FMODE_SHIFT)
                    | ((uint32_t)LINES_SINGLE << CCR_DMODE_SHIFT)
                    | ((uint32_t)ADSIZE_24BIT << CCR_ADSIZE_SHIFT)
                    | ((uint32_t)LINES_SINGLE << CCR_ADMODE_SHIFT)
                    | ((uint32_t)LINES_SINGLE << CCR_IMODE_SHIFT)
                    | CMD_PP;
        QUADSPI_AR = offset;

        for (uint32_t i = 0; i < chunk; i++) {
            uint32_t spin = SPIN_FTF;
            while (!(QUADSPI_SR & SR_FTF) && --spin) {
                if (QUADSPI_SR & SR_TEF) {
                    QUADSPI_FCR = FCR_CTEF;
                    return 1;
                }
            }
            if (!spin) {
                return 1;
            }

            QUADSPI_DR_BYTE = buf[i];
        }

        if (wait_tcf()) {
            return 1;
        }

        if (wait_flash_idle(10000)) {
            return 1;
        }

        offset += chunk;
        buf    += chunk;
        sz     -= chunk;
    }

    return 0;
}

#define VERIFY_CHUNK    32

static int qspi_read_flash(uint32_t adr, uint8_t *buf, uint32_t len)
{
    uint32_t offset = adr - FLASH_BASE;

    if (len == 0) {
        return 0;
    }

    if (adr < FLASH_BASE || (adr + len) > (FLASH_BASE + FLASH_SIZE)) {
        return 1;
    }

    while (len > 0) {
        uint32_t chunk = len;
        if (chunk > 0x10000U) {
            chunk = 0x10000U;
        }

        if (wait_qspi_idle()) return 1;
        clear_flags();

        QUADSPI_DLR = chunk - 1;
        QUADSPI_CCR = ((uint32_t)FMODE_IREAD  << CCR_FMODE_SHIFT)
                    | ((uint32_t)LINES_SINGLE << CCR_DMODE_SHIFT)
                    | ((uint32_t)ADSIZE_24BIT << CCR_ADSIZE_SHIFT)
                    | ((uint32_t)LINES_SINGLE << CCR_ADMODE_SHIFT)
                    | ((uint32_t)LINES_SINGLE << CCR_IMODE_SHIFT)
                    | CMD_READ;
        QUADSPI_AR = offset;

        for (uint32_t i = 0; i < chunk; i++) {
            uint32_t spin = SPIN_FTF;
            while (!(QUADSPI_SR & SR_FTF) && --spin) {
                if (QUADSPI_SR & SR_TEF) {
                    QUADSPI_FCR = FCR_CTEF;
                    return 1;
                }
            }
            if (!spin) return 1;
            buf[i] = QUADSPI_DR_BYTE;
        }

        if (wait_tcf()) return 1;

        offset += chunk;
        buf    += chunk;
        len    -= chunk;
    }

    return 0;
}

__attribute__((used))
int BlankCheck(uint32_t adr, uint32_t sz, uint8_t pat)
{
    uint8_t tmp[VERIFY_CHUNK];

    while (sz > 0) {
        uint32_t chunk = sz;
        if (chunk > VERIFY_CHUNK) {
            chunk = VERIFY_CHUNK;
        }

        if (qspi_read_flash(adr, tmp, chunk)) {
            return 1;
        }

        for (uint32_t i = 0; i < chunk; i++) {
            if (tmp[i] != pat) {
                return 1;
            }
        }

        adr += chunk;
        sz  -= chunk;
    }

    return 0;
}

__attribute__((used))
uint32_t Verify(uint32_t adr, uint32_t sz, const uint8_t *buf)
{
    uint8_t tmp[VERIFY_CHUNK];

    while (sz > 0) {
        uint32_t chunk = sz;
        if (chunk > VERIFY_CHUNK) {
            chunk = VERIFY_CHUNK;
        }

        if (qspi_read_flash(adr, tmp, chunk)) {
            return adr;
        }

        for (uint32_t i = 0; i < chunk; i++) {
            if (tmp[i] != buf[i]) {
                return adr + i;
            }
        }

        adr += chunk;
        buf += chunk;
        sz  -= chunk;
    }

    return adr; /* CMSIS success value: original adr + original sz */
}

/* ========================= Flash Device Descriptor ========================= */

/* CMSIS Flash Algorithm v1.01 FlashDevice layout. The struct must be at a
 * symbol named "FlashDevice" so host tools can read the geometry from the
 * ELF without executing code. */

#define FLASH_ALGO_VERSION  0x0101
#define DEVICE_TYPE_EXTSPI  5

struct FlashSector {
    uint32_t size;
    uint32_t offset;
};

struct FlashDevice {
    uint16_t version;
    char     name[128];
    uint16_t type;
    uint32_t addr;
    uint32_t size;
    uint32_t page_size;
    uint32_t reserved;
    uint8_t  empty_value;
    uint32_t prog_timeout_ms;
    uint32_t erase_timeout_ms;
    struct FlashSector sectors[2];
};

const struct FlashDevice FlashDevice
    __attribute__((section("DevDscr"), used)) = {
        .version          = FLASH_ALGO_VERSION,
        .name             = "AT25SF128A QSPI on Arduino GIGA R1 WiFi",
        .type             = DEVICE_TYPE_EXTSPI,
        .addr             = FLASH_BASE,
        .size             = FLASH_SIZE,

        /* Host transfer size. ProgramPage still chunks to 256 internally. */
        .page_size        = HOST_PAGE_SIZE,

        .reserved         = 0,
        .empty_value      = 0xFF,

        /* Give J-Link breathing room. */
        .prog_timeout_ms  = 1000,
        .erase_timeout_ms = 6000,

        .sectors          = {
            { .size = SECTOR_SIZE, .offset = 0 },
            { .size = 0xFFFFFFFF,  .offset = 0xFFFFFFFF },
        },
    };
