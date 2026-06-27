# Build the AT25SF128A flash loader for Arduino GIGA R1 WiFi.
#
# Requires arm-none-eabi-gcc on PATH. Outputs both .elf (debuggable) and .FLM
# (the conventional CMSIS Flash Algorithm extension — just a renamed ELF).

TARGET  = at25sf128a_giga_r1

CC      = arm-none-eabi-gcc
OBJCOPY = arm-none-eabi-objcopy
OBJDUMP = arm-none-eabi-objdump
SIZE    = arm-none-eabi-size

# Target: STM32H747XI Cortex-M7 with FPU. -mfloat-abi=soft because the loader
# doesn't use floating point and softfloat is what J-Link's RAMCode harness
# expects across all M7 variants.
CFLAGS  = -mcpu=cortex-m7 -mthumb -mfloat-abi=soft \
          -Os -g -Wall -Wextra -Wpedantic -std=c11 \
          -ffunction-sections -fdata-sections \
          -fno-builtin -fomit-frame-pointer \
          -nostdlib -nostartfiles

LDFLAGS = -T $(TARGET).ld \
          -Wl,--gc-sections \
          -Wl,--no-warn-rwx-segments \
          -nostartfiles -nostdlib

.PHONY: all clean inspect symbols

all: $(TARGET).FLM

# .FLM is just the ELF under a different name — the convention used by CMSIS
# packs, STM32CubeProgrammer, and J-Link's CMSIS loader type.
$(TARGET).FLM: $(TARGET).elf
	cp $< $@

$(TARGET).elf: $(TARGET).c $(TARGET).ld
	$(CC) $(CFLAGS) $(LDFLAGS) -o $@ $(TARGET).c
	@echo
	@$(SIZE) $@

# Inspect the loader's section layout and exported symbols. Useful for
# debugging — confirm Init/UnInit/EraseSector/ProgramPage/EraseChip and
# FlashDevice are all present with global linkage.
inspect: $(TARGET).elf
	@echo "=== Sections ==="
	@$(OBJDUMP) -h $< | grep -v debug
	@echo
	@echo "=== Exported symbols ==="
	@$(OBJDUMP) -t $< | awk '/g     [FO]/ {print}'

symbols: $(TARGET).elf
	@$(OBJDUMP) -t $< | grep -v 'd  \.'

clean:
	rm -f $(TARGET).elf $(TARGET).FLM
