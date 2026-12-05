# GIGA R1 WiFi / ATECC608A example

The touch display includes a provisioning console based on
[the omibyte eccConfig example](https://github.com/waj334/omibyte-firmware/blob/main/omigateway/rev0/cmd/eccConfig/main.go).
It uses the onboard secure element on I2C4 (PH12 SDA, PB6 SCL, address 0x60),
shared with the display's touch controller.

## Build and run

`make` builds with `enable_tls,atecc_provision` and opens the provisioner at
boot. The display/report call chains use 32 KiB fixed goroutine stacks
(`stack_size=32768`, the Makefile default). Hardware locking is **disabled in this default build**. Programming and
inspection work; pressing Lock reports that no lock command was sent.

`make TAGS=enable_tls` runs the normal HTTPS demo on a locked device and enters
provision mode automatically if either zone is unlocked or inspection fails.

To build firmware with the real Lock action enabled, deliberately include the
separate tag:

```sh
make TAGS=enable_tls,atecc_provision,atecc_lock
```

To build and flash a lock-capable image in one command:

```sh
make flash-lock
```

This builds with `enable_tls,atecc_provision,atecc_lock` and uploads the
separate `bin/firmware-lock.elf` image, leaving `bin/firmware.elf` intact.
Override `LOCK_FIRMWARE` to choose its output path. Flashing enables the
on-screen Lock action; locking still requires the five-second hold and
release on the touch display.

Use `make flash` to upload both images (`bin/cm7.elf`, `bin/cm4.elf`). Implementation/hardware tests
use firmware **without `atecc_lock`**. Do not upload the lock-enabled artifact
as part of automated tests.

## Touch controls

- **PROGRAM** writes changed configuration words and verifies the entire zone
  by reading it back. It preserves the identity, reserved bits, UserExtra,
  zone lock bytes and individual slot locks. It never locks a zone or creates
  a private key, and refuses to program a locked configuration.
- **LOCK** requires holding inside the button for at least five seconds, then
  releasing inside it. A short hold or dragging out cancels it. With the
  `atecc_lock` tag, it rechecks the profile, locks the configuration using its
  CRC, locks the data/OTP zones, then generates private P-256 keys in slots
  0, 2, 3 and 7, as in the reference. Locking is permanent. An already locked
  data zone is never re-keyed; errors after locking are reported, not retried
  by regenerating existing identities.
- **INFO / KEYS** rereads device identity, revision, all 128 configuration
  bytes, decoded slot/key policies, counters, chip options and lock states.
  After provisioning, it also retrieves the four public keys again.
- **RUN HTTPS** becomes available when both zones are locked. It initializes
  Wi-Fi and continues the existing HTTPS and TLS deadline checks.

All reports and progress go to the on-screen terminal and UART1. Swipe the
terminal **down** to view older rows and **up** for newer rows; 256 rows of
scrollback are retained. Info returns the viewport to live output. Buttons
remain visible while commands run, with busy/disabled state and lock progress.

## Configuration and key policy

`provision/profile.go` carries the reference's sixteen slot policies and key
policies, counters, secure-boot settings and chip options. The deliberate
GIGA change is using the factory I2C address source instead of selecting
UserExtraAdd. The transport temporarily uses 100 kHz for wake pulses and
restores the bus speed afterward.

The reference's IO-protection and AES slot policies are retained. Programming
this profile does not initialize symmetric secrets in slots such as 4/5;
those must be provisioned separately before using the corresponding protected
operations. The TLS example uses clear-output ephemeral ECDH, rather than
those protected operations.

Private ECC keys are generated inside the ATECC608A and never leave it. There
is no private-key export or one-time private-key capture. Public keys remain
retrievable after locking because PubInfo is enabled for slots 0/2/3/7. No
persistent keys are created during Program or implementation tests.

## UART capture to this machine

Install the dependencies with `python3 -m pip install -r requirements.txt`.
Connect UART1 (PA9 TX, PB7 RX) at 115200 baud, 8N1, then start:

```sh
python3 tools/capture_atecc.py /dev/serial/by-id/YOUR_UART --output ./atecc-capture
```

Start capture before boot, or tap **INFO / KEYS** after connecting. The utility
only receives; it sends no commands and cannot program or lock the device.
It saves a complete timestamped UART log and, under the device serial:

- `config.bin`: the raw 128-byte configuration;
- `device.json`: configuration, zone lock states and public key coordinates;
- `slot-0-public.pem`, `slot-2-public.pem`, `slot-3-public.pem`,
  `slot-7-public.pem`: standard P-256 SubjectPublicKeyInfo PEM files, once
  available from the secure element.

`--duration 60` bounds capture time; `--until-ready` captures one inspection
report. Captures are local and excluded from git.

## TLS and validation

TLS uses the secure element for entropy, P-256 verification and ephemeral
ECDH, plus STM32 hardware packet CRCs. SHA-256 stays in Mbed TLS. Unlocked
configuration produces test-pattern RNG output, so TLS refuses it. The first
HTTPS trace response supplies wall-clock time, after which certificate time
verification is enabled. Provisioning and TLS share a single driver instance;
provisioning is inactive while TLS uses TempKey.

Public HTTPS endpoints need no client identity. For mutual TLS, pair a matching
certificate chain with `tlsadapter.NewSigner(dev, slot)`; private keys remain
inside the secure element. Compressed certificate reconstruction is not part
of this example.

Run the hardware-independent checks without touching any real lock flags:

```sh
go test ./provision
python3 -m unittest discover -s tools -p 'test_capture_atecc.py'
```

The mock secure element covers write/read-back errors, lock ordering, partial
failures, protected-byte preservation and refusal to regenerate locked keys.
Touch tests cover release, five-second hold and drag cancellation. UART tests
validate captured key files with an independent PEM parser.


## HTTPS root bundle

Generate `assets/roots.pem` from this machine's trusted CA bundle:

```sh
make roots
# Alias: make roots.pem
```

To use a specific PEM bundle or your own CA instead:

```sh
make roots ROOTS_SOURCE=/path/to/trusted-ca-bundle.pem
# For servers certified by the local device CA:
make roots ROOTS_SOURCE=assets/root-ca.pem
```

The helper validates public CA certificates, removes duplicates and replaces
the output only after validation succeeds. It copies no private keys and
does not download certificates. Normal builds preserve an existing bundle
and generate one from the host only when `assets/roots.pem` is missing.
The complete host bundle can be much larger than a selected set of roots;
use `ROOTS_SOURCE` to keep firmware trust and size limited to the CAs needed.
Rebuild firmware after changing this asset. These targets do not flash it.

## Device identity CA

Place your public CA certificate at `assets/root-ca.pem` before building. It
must contain exactly one currently valid CA certificate in PEM format, with
no private key. Each firmware build validates it and embeds it, along with
its public subject, issuer, validity dates and SHA-256 fingerprint. Provision
mode prints that information on the touch terminal and UART for every Info
report. The separate `assets/roots.pem` HTTPS trust bundle is unchanged.

If `assets/root-ca.pem` is absent, `make` generates a local P-256 root CA
automatically. You can also run `make certificates` without compiling. The
generated private key stays on this machine at
`certs/private/root-ca-key.pem`, mode 0600, excluded from git and firmware
assets. Back it up securely if you need this CA identity again. Repeated
builds preserve the CA; `make clean` preserves certificates and keys. If a
key already exists but the public CA asset is missing, generation reuses
that key. Missing or invalid supplied certificates/keys are never silently
replaced. A generated local CA must be installed as a trusted CA by your
verifier; it does not have public trust automatically.

When providing your own CA, replace the public asset before building; you
do not need its private key to build firmware. To issue device certificates
locally, supply its matching private key outside `assets`, using `CA_KEY`.
An offline CA can instead certify the captured public key separately.

After deliberate provisioning and public-key capture, issue a certificate
for a signing slot (0, 2, 3 or 7):

```sh
make device-certificate DEVICE_SERIAL=0123badfc92d6306ee DEVICE_SLOT=0
# For your own local CA key:
make device-certificate DEVICE_SERIAL=0123badfc92d6306ee DEVICE_SLOT=0 CA_KEY=/secure/path/ca-key.pem
```

These are alternatives; the helper refuses to overwrite existing output.
It reads `atecc-capture/<serial>/slot-<slot>-public.pem` and writes
`atecc-capture/<serial>/slot-<slot>-cert.pem`. Override `DEVICE_PUBLIC_KEY` or
`DEVICE_CERT` for other locations. It verifies the CA key matches the public
CA and certifies the captured P-256 key for digital signatures, with the
serial and slot in its subject and URI. It never generates or accesses the
device private key. There is no public key to certify until the device has
generated its persistent key; development tests keep the real chip unlocked.

For signed JWTs, the ATECC private key signs and the issued device certificate
can accompany the signature as a JWS `x5c` chain (leaf first). The receiver
must explicitly trust your CA and authorize that device identity.

Certificate checks run entirely on this machine:

```sh
python3 -m unittest discover -s tools -p 'test_certificates.py'
```

## MQTT LED control with ATECC608A JWT authentication

After SNTP time sync and the HTTPS/TLS checks pass, the firmware enters
`AppStateMQTT` ([mqtt.go](mqtt.go)):

1. Signs an ES256 JWT (`iss`, `sub`, `aud`, `iat`, `exp`) on the ATECC608A
   (slot 0 by default) using `pkg.si-go.dev/drivers/microchip/cryptoauth/jwt`
   (ported from `cryptoauthlib`'s `atca_jwt`).
2. Connects to the custom [wind-c/comqtt](https://github.com/wind-c/comqtt)
   MQTT 5.0 broker configured in [mqtt_config.go](mqtt_config.go) using the
   signed JWT.
3. Subscribes to `led/color` and `devices/<serial>/pwm`, decodes JSON commands
   with SiGo's zero-allocation `encoding/json` (`json.Warmup`, `json.UnmarshalPtr`),
   writes every received message (`MQTT [led/color]: #RRGGBB`) to the on-screen
   terminal and UART1, and smoothly cross-fades both the onboard RGB LED (via
   gamma-corrected `TIM5` software PWM in [led.go](led.go) and [pwm.go](pwm.go))
   and the display background ([display.go](display.go)).
4. Publishes retained JSON birth/Last-Will status on `devices/<serial>/status`
   and periodic JSON device telemetry every 5s on `devices/<serial>/telemetry`
   using `json.MarshalAppend` into static `.bss` buffers.

Start the custom CoMQTT broker on this machine (it automatically discovers
captured device public keys and CA-issued certificates under `atecc-capture/`
and publishes a random vivid `#RRGGBB` color to `led/color` every second):

```sh
make broker
# Or directly:
go run -C cmd/broker . -addr :1883 -topic led/color -interval 1s
```

### PWM Pin Control & LED Brightness / Transitions

[pwm.go](pwm.go) exposes `DrivePWM(pin, PinPWMConfig)` built on `pkg.si-go.dev/chip/core/hal/pwm`
and `pkg.si-go.dev/chip/arm/cortexm/platform/st/stm32h7x7/hal/pwm`:

- **Hardware Timer PWM (`D2`–`D13` and STM32H747 `TIM1`–`TIM5`, `TIM8`, `TIM12`–`TIM17`):**
  Zero-CPU buffered PWM (`ARPE` + `OCxPE`) supporting edge-aligned and center-aligned
  motor modes, 50 Hz servo pulse widths (`SetPulseWidth`), complementary half-bridge
  outputs (`ComplementaryPin`), and hardware dead-time insertion (`DeadTime`).
- **Software PWM Fallback (`TIM5` `core/hal/pwm.SoftwareGroup`):**
  Drives GPIO-only pins without hardware timer alternate functions (including the
  onboard common-anode RGB LED `LEDR`/`PI12`, `LEDG`/`PJ13`, `LEDB`/`PE3`) using
  coalesced edge interrupts and zero interrupts when static (`0%` or `100%`).

Supported JSON payloads on `led/color` or `devices/<serial>/pwm`:

```json
{"color": "#FF6000", "brightness": 128, "transition_ms": 400}
{"brightness": 64}
{"pin": "D9", "duty": 750, "max": 1000, "freq": 25000}
{"pin": "D3", "pulse_us": 1500, "freq": 50}
```
