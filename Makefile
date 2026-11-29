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
TAGS ?= enable_tls
FIRMWARE ?= ./bin/firmware.elf
PROVISION_FIRMWARE ?= ./bin/firmware-provision.elf
LOCK_FIRMWARE ?= ./bin/firmware-lock.elf

JLINK ?= JLinkExe
JLINK_DEVICE ?= STM32H747XI_M7
JLINK_SPEED ?= 4000

.PHONY: all all-dump debug-passes debug-sigoc flash flash-lock clean dump-regions certificates device-certificate roots roots.pem

all: certificates assets/roots.pem
	$(SIGOC) build --dump-ir --work --cpu=stm32h747xi --tags=$(TAGS) -g -O0 --float=hardfp --stack-size=$(stack_size) -o$(FIRMWARE) .

all-dump: certificates assets/roots.pem
	$(SIGOC) build --dump-ir --cpu stm32h747xi --tags=$(TAGS) -g -O0 --float hardfp --stack-size=$(stack_size) -o$(FIRMWARE) .

debug-passes: certificates assets/roots.pem
	$(SIGOC) build --debug-lowering --dump-ir --cpu stm32h747xi --tags=$(TAGS) -g -O0 --float hardfp --stack-size=$(stack_size) -o$(FIRMWARE) . > out.txt 2>&1

debug-sigoc: certificates assets/roots.pem
	dlv --listen=:2346 --headless=true --api-version=2 --accept-multiclient exec "$$(command -v $(SIGOC))" -- build --work --dump-ir --cpu stm32h747xi --tags=$(TAGS) -g -O0 --float hardfp --stack-size=$(stack_size) -o$(FIRMWARE) .

flash:
	printf 'r\nh\nloadfile %s\nr\ng\nq\n' "$(FIRMWARE)" | \
		$(JLINK) -device $(JLINK_DEVICE) -if SWD -speed $(JLINK_SPEED) -autoconnect 1 -ExitOnError 1 -NoGui 1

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
	readelf -S $(FIRMWARE)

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
