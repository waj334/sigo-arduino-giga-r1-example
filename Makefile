SIGOC ?= sigoc
stack_size ?= 8192
FIRMWARE ?= ./bin/firmware.elf

JLINK ?= JLinkExe
JLINK_DEVICE ?= STM32H747XI_M7
JLINK_SPEED ?= 4000

.PHONY: all all-dump debug-passes debug-sigoc flash clean dump-regions

all:
	$(SIGOC) build --dump-ir --work --cpu=stm32h747xi -g -O0 --float=hardfp --stack-size=$(stack_size) -o$(FIRMWARE) .

all-dump:
	$(SIGOC) build --dump-ir --cpu stm32h747xi -g -O0 --float hardfp --stack-size=$(stack_size) -o$(FIRMWARE) .

debug-passes:
	$(SIGOC) build --debug-lowering --dump-ir --cpu stm32h747xi -g -O0 --float hardfp --stack-size=$(stack_size) -o$(FIRMWARE) . > out.txt 2>&1

debug-sigoc:
	dlv --listen=:2346 --headless=true --api-version=2 --accept-multiclient exec "$$(command -v $(SIGOC))" -- build --work --dump-ir --cpu stm32h747xi -g -O0 --float hardfp --stack-size=$(stack_size) -o$(FIRMWARE) .

flash:
	printf 'r\nh\nloadfile %s\nr\ng\nq\n' "$(FIRMWARE)" | \
		$(JLINK) -device $(JLINK_DEVICE) -if SWD -speed $(JLINK_SPEED) -autoconnect 1 -ExitOnError 1 -NoGui 1

clean:
	rm -rf ./bin

dump-regions:
	readelf -S $(FIRMWARE)