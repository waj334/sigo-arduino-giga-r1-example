package main

import (
	"fmt"

	"pkg.si-go.dev/chip/arm/cortexm/platform/st/stm32h7x7/cm7/hal/crc"
	"pkg.si-go.dev/chip/arm/cortexm/platform/st/stm32h7x7/cm7/hal/i2c"
	"pkg.si-go.dev/chip/core/hal/hash"
	"pkg.si-go.dev/drivers/microchip/cryptoauth"
	"pkg.si-go.dev/drivers/microchip/cryptoauth/atecc608"
	"pkg.si-go.dev/drivers/microchip/cryptoauth/atecc608/config"
	cryptoauthi2c "pkg.si-go.dev/drivers/microchip/cryptoauth/i2c"
)

type secureElementDevice = atecc608.Device[*cryptoauthi2c.Transport[*i2c.I2C], crc.Engine, hash.Software]

// Provisioning and TLS share one driver instance on the touch controller's bus.
var secureElement *secureElementDevice

func openSecureElement() (*secureElementDevice, error) {
	if secureElement != nil {
		return secureElement, nil
	}
	packetCRC, err := crc.New(cryptoauth.CRCParams)
	if err != nil {
		return nil, fmt.Errorf("ATECC608A CRC init: %w", err)
	}
	dev, err := atecc608.New(cryptoauthi2c.New(I2C4, cryptoauthi2c.Config{}), packetCRC, hash.Software{})
	if err != nil {
		return nil, err
	}
	if err := dev.Initialize(); err != nil {
		return nil, err
	}
	secureElement = dev
	return dev, nil
}

// provisionElement gives the mockable engine a non-generic interface while
// keeping every generic hardware call explicit. This avoids relying on SiGo
// to discover interface-only methods of an instantiated generic device.
type provisionElement struct{ dev *secureElementDevice }

func (e *provisionElement) ReadConfigZone() ([config.Size]byte, error) { return e.dev.ReadConfigZone() }
func (e *provisionElement) WriteBytes(zone cryptoauth.Zone, slot uint16, offset int, data []byte) error {
	return e.dev.WriteBytes(zone, slot, offset, data)
}
func (e *provisionElement) Initialize() error                       { return e.dev.Initialize() }
func (e *provisionElement) LockConfigZoneCRC(crc uint16) error      { return e.dev.LockConfigZoneCRC(crc) }
func (e *provisionElement) LockDataZone() error                     { return e.dev.LockDataZone() }
func (e *provisionElement) GenKey(slot uint16) ([64]byte, error)    { return e.dev.GenKey(slot) }
func (e *provisionElement) PublicKey(slot uint16) ([64]byte, error) { return e.dev.PublicKey(slot) }
