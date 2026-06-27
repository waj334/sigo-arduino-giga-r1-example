SIGOC ?= sigoc
stack_size ?= 32000

all:
	$(SIGOC) build --dump-ir --work --cpu=stm32h747xi -g -O0 --float=hardfp --stack-size=$(stack_size) -o./bin/firmware.elf .

all-dump:
	$(SIGOC) build --dump-ir --cpu stm32h747xi -g -O0 --float hardfp --stack-size=$(stack_size) -o./bin/firmware.elf .

debug-passes:
	$(SIGOC) build --debug-lowering --dump-ir --cpu stm32h747xi -g -O0 --float hardfp --stack-size=$(stack_size) -o./bin/firmware.elf . > out.txt 2>&1

debug-sigoc:
	dlv --listen=:2346 --headless=true --api-version=2 --accept-multiclient exec "$$(command -v $(SIGOC))" -- build --work --dump-ir --cpu stm32h747xi -g -O0 --float hardfp --stack-size=$(stack_size) -o./bin/firmware.elf .

clean:
	rm -rf ./bin

dump-regions:
	readelf -S ./bin/firmware.elf