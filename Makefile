.DEFAULT_GOAL := all

SIGOC ?= sigoc
PYTHON ?= python3
ROOTS_SOURCE ?=
CA_KEY ?= certs/private/root-ca-key.pem
DEVICE_SERIAL ?=
DEVICE_SLOT ?= 0
DEVICE_PUBLIC_KEY ?= atecc-capture/$(DEVICE_SERIAL)/slot-$(DEVICE_SLOT)-public.pem
DEVICE_CERT ?= atecc-capture/$(DEVICE_SERIAL)/slot-$(DEVICE_SLOT)-cert.pem
stack_size ?= 32768
OPT ?= z
TAGS ?= enable_tls
# FIRMWARE is the combined image (both cores) that gets flashed; the per-core
# images stay next to it for debugging.
FIRMWARE ?= ./bin/firmware.elf
CM7_FIRMWARE ?= ./bin/cm7.elf
CM4_FIRMWARE ?= ./bin/cm4.elf
PROVISION_FIRMWARE ?= ./bin/firmware-provision.elf
LOCK_FIRMWARE ?= ./bin/firmware-lock.elf
# LOADER is the CMSIS flash loader for the QSPI flash, built in Go from the
# board package (pkg.si-go.dev/board/arduino/gigar1wifi/qspiloader). Debug
# probes run it to program the 0x90000000 window; target.yaml names it.
LOADER ?= ./bin/qspiloader.flm
LOADER_DIR := $(shell go list -e -tags stm32h747xi_cm7 -f '{{.Dir}}' pkg.si-go.dev/board/arduino/gigar1wifi/qspiloader)
OPTS ?=

JLINK ?= JLinkExe
JLINK_DEVICE ?= STM32H747XI_M7
JLINK_SPEED ?= 4000

GO ?= go
HOST_GOROOT ?= /snap/go/current
BROKER_ARGS ?=

.PHONY: all cm7 cm4 combine loader all-dump debug-passes debug-sigoc flash flash-lock clean dump-regions certificates device-certificate roots roots.pem broker

# Two images (see target.yaml): the application on the Cortex-M7 and the Wi-Fi
# driver on the Cortex-M4. --core picks the core's package and CPU from
# target.yaml; flags given here override its other settings. `combine` merges
# them into $(FIRMWARE) and fails if they overlap.
all: combine loader

combine: cm7 cm4
	$(SIGOC) combine -o $(FIRMWARE) cm7=$(CM7_FIRMWARE) cm4=$(CM4_FIRMWARE)

cm7: certificates assets/roots.pem
	$(SIGOC) build --core=cm7 --dump-ir --work --tags=$(TAGS) -g -O$(OPT) --float=hardfp --stack-size=$(stack_size) -o$(CM7_FIRMWARE)

cm4:
	$(SIGOC) build --core=cm4 -g -O$(OPT) --float=hardfp -o$(CM4_FIRMWARE)

# A loader is a package without main: a .flm output builds it freestanding
# for --cpu. It depends on the board package too, for the pins and geometry.
loader: $(LOADER)

$(LOADER): $(wildcard $(LOADER_DIR)/*.go $(LOADER_DIR)/../*.go)
	$(SIGOC) build --cpu stm32h747xi-cm7 --float hardfp --tags= -Oz -o $@ $(LOADER_DIR)

all-dump: certificates assets/roots.pem
	$(SIGOC) build --core=cm7 --dump-ir --tags=$(TAGS) -g -O$(OPT) --float hardfp --stack-size=$(stack_size) -o$(CM7_FIRMWARE)

debug-passes: certificates assets/roots.pem
	$(SIGOC) build --core=cm7 --debug-lowering --dump-ir --tags=$(TAGS) -g -O$(OPT) --float hardfp --stack-size=$(stack_size) -o$(CM7_FIRMWARE) > out.txt 2>&1

debug-sigoc: certificates assets/roots.pem
	dlv --listen=:2346 --headless=true --api-version=2 --accept-multiclient exec "$$(command -v $(SIGOC))" -- build --core=cm7 --work --dump-ir --tags=$(TAGS) -g -O$(OPT) --float hardfp --stack-size=$(stack_size) -o$(CM7_FIRMWARE)

# Programs both cores from the combined image in one pass. The Cortex-M4
# waits for BOOT_C2, which the CM7 sets, so the order does not matter.
flash: $(LOADER)
	$(SIGOC) flash $(OPTS) $(FIRMWARE)

flash-provision:
	$(MAKE) all TAGS=enable_tls,atecc_provision FIRMWARE="$(PROVISION_FIRMWARE)"
	$(MAKE) flash FIRMWARE="$(PROVISION_FIRMWARE)"

# Build and upload a separate lock-capable image; keep the default image intact.
# Separate recursive invocations guarantee build-before-flash, including make -j.
flash-lock:
	$(MAKE) all TAGS=enable_tls,atecc_provision,atecc_lock FIRMWARE="$(LOCK_FIRMWARE)"
	$(MAKE) flash FIRMWARE="$(LOCK_FIRMWARE)"

clean:
	rm -rf ./bin

dump-regions:
	readelf -S $(CM7_FIRMWARE)

# Preserve a supplied public CA; create a local CA only when the asset is absent.
# The identity CA is distinct from assets/roots.pem (public HTTPS trust).
certificates:
	$(PYTHON) tools/certificates.py ensure-root --cert assets/root-ca.pem --key "$(CA_KEY)" --info assets/root-ca-info.txt

device-certificate: certificates
	@test -n "$(DEVICE_SERIAL)" || { echo 'Set DEVICE_SERIAL to the captured 18-digit ATECC serial'; exit 1; }
	$(PYTHON) tools/certificates.py issue-device --cert assets/root-ca.pem --key "$(CA_KEY)" --public-key "$(DEVICE_PUBLIC_KEY)" --serial "$(DEVICE_SERIAL)" --slot "$(DEVICE_SLOT)" --out "$(DEVICE_CERT)"

# Explicit targets refresh public HTTPS trust; builds only generate a missing asset.
roots: roots.pem

roots.pem assets/roots.pem:
	$(PYTHON) tools/certificates.py bundle-roots $(if $(ROOTS_SOURCE),--source "$(ROOTS_SOURCE)") --out assets/roots.pem

broker:
	GOROOT="$(HOST_GOROOT)" $(GO) run -C cmd/broker . $(BROKER_ARGS)
