package provision

import (
	"errors"
	"fmt"
	"io"

	"pkg.si-go.dev/drivers/microchip/cryptoauth"
	"pkg.si-go.dev/drivers/microchip/cryptoauth/atecc608/config"
)

// Element is implemented by the ATECC608 driver and by the test device.
type Element interface {
	ReadConfigZone() ([config.Size]byte, error)
	WriteBytes(cryptoauth.Zone, uint16, int, []byte) error
	Initialize() error
	LockConfigZoneCRC(uint16) error
	LockDataZone() error
	GenKey(uint16) ([64]byte, error)
	PublicKey(uint16) ([64]byte, error)
}

type Engine struct {
	Device Element
	Output io.Writer
}

func (e *Engine) log(format string, args ...any) {
	_, _ = fmt.Fprintf(e.Output, format+"\n", args...)
}

// Program writes only changed configuration words, never lock bytes or keys.
// A fresh read-back must match before the UI may offer locking.
func (e *Engine) Program() error {
	raw, err := e.Device.ReadConfigZone()
	if err != nil {
		return err
	}
	c := config.Decode(raw)
	if c.ConfigLocked() {
		return errors.New("configuration is locked; programming refused")
	}
	if c.DataLocked() {
		return errors.New("inconsistent lock state; programming refused")
	}
	target := Profile(raw)
	e.log("PROGRAM: writing reference configuration; zones stay UNLOCKED")
	for off := 16; off < config.Size; off += 4 {
		// UserExtra and the lock bytes share this word. Never write it.
		if off == 84 {
			continue
		}
		same := true
		for j := 0; j < 4; j++ {
			if raw[off+j] != target[off+j] {
				same = false
			}
		}
		if same {
			continue
		}
		e.log("PROGRAM: config bytes %d-%d", off, off+3)
		if err := e.Device.WriteBytes(cryptoauth.ZoneConfig, 0, off, target[off:off+4]); err != nil {
			return fmt.Errorf("config word %d: %w", off, err)
		}
	}
	if err := e.Device.Initialize(); err != nil {
		return err
	}
	got, err := e.Device.ReadConfigZone()
	if err != nil {
		return err
	}
	if got != target {
		return errors.New("configuration read-back mismatch; locking is blocked")
	}
	e.log("PROGRAM VERIFIED: configuration matches; neither zone was locked")
	e.log("Private keys are created only by the separate LOCK action")
	return nil
}

// Lock follows the reference: config lock, data/OTP lock, GenKey in 0/2/3/7.
// The config lock uses a CRC of the freshly verified complete zone. Already
// locked devices are never re-keyed. A partial key-generation failure is
// reported and must not silently regenerate any existing identity on retry.
// The application additionally gates this entry point behind a build flag
// and a deliberate five-second hold/release gesture.
func (e *Engine) Lock() error {
	raw, err := e.Device.ReadConfigZone()
	if err != nil {
		return err
	}
	if !Matches(raw) {
		return errors.New("profile mismatch; program and verify before locking")
	}
	c := config.Decode(raw)
	if c.DataLocked() {
		return errors.New("data zone already locked; private keys will not be regenerated")
	}
	if !c.ConfigLocked() {
		e.log("LOCK: permanently locking verified configuration zone")
		if err := e.Device.LockConfigZoneCRC(cryptoauth.CRC16Value(raw[:])); err != nil {
			return err
		}
		raw, err = e.Device.ReadConfigZone()
		if err != nil {
			return err
		}
		c = config.Decode(raw)
		if !c.ConfigLocked() || !Matches(raw) {
			return errors.New("configuration lock verification failed")
		}
	}
	e.log("LOCK: permanently locking data and OTP zones")
	if err := e.Device.LockDataZone(); err != nil {
		return err
	}
	raw, err = e.Device.ReadConfigZone()
	if err != nil {
		return err
	}
	c = config.Decode(raw)
	if !c.ConfigLocked() || !c.DataLocked() {
		return errors.New("zone lock verification failed")
	}
	for _, slot := range KeySlots {
		e.log("KEYGEN: creating non-exportable P-256 private key in slot %d", slot)
		pub, err := e.Device.GenKey(slot)
		if err != nil {
			return fmt.Errorf("key generation in slot %d failed after zone locks: %w", slot, err)
		}
		e.PrintPublicKey(slot, pub)
	}
	e.log("PROVISIONED: zones locked, private keys generated, public keys captured")
	return nil
}

// Hex uses scalar formatting because SiGo fmt does not format byte slices.
func Hex(data []byte) string {
	const digits = "0123456789abcdef"
	out := make([]byte, len(data)*2)
	for i, b := range data {
		out[2*i], out[2*i+1] = digits[b>>4], digits[b&15]
	}
	return string(out)
}

func (e *Engine) PrintPublicKey(slot uint16, pub [64]byte) {
	e.log("PUBLIC KEY slot %d (P-256, X || Y)", slot)
	e.log("X: %s", Hex(pub[:32]))
	e.log("Y: %s", Hex(pub[32:]))
	// A single machine-readable line for the host UART capture utility.
	e.log("ATECC_PUBLIC_KEY %d %s", slot, Hex(pub[:]))
}

// Inspect prints the entire configuration and decoded policies. It reads no
// secret slot contents and changes no persistent device state.
func (e *Engine) Inspect() ([config.Size]byte, error) {
	raw, err := e.Device.ReadConfigZone()
	if err != nil {
		return raw, err
	}
	c := config.Decode(raw)
	e.log("=== ATECC608A secure element / I2C4 SDA PH12 SCL PB6 ===")
	e.log("Serial: %s  Revision: %s", Hex(c.SerialNumber[:]), Hex(c.Revision[:]))
	e.log("ATECC_DEVICE %s", Hex(c.SerialNumber[:]))
	e.log("Address: 0x%02x (7-bit); config locked=%t data/OTP locked=%t", c.I2CAddress>>1, c.ConfigLocked(), c.DataLocked())
	e.log("Profile matches=%t; slot lock mask=0x%04x", Matches(raw), c.SlotLocked)
	e.log("AES enabled=%t I2C enabled=%t; ChipMode=0x%02x divider=%d watchdogLong=%t", c.AESEnable, c.I2CEnable, raw[19], c.ChipMode.ClockDivider, c.ChipMode.WatchdogLong)
	e.log("CountMatch enabled=%t key=%d; UseLock enabled=%t key=%d", c.CountMatchEnable, c.CountMatchKey, c.UseLockEnable, c.UseLockKey)
	e.log("Counters raw: %s / %s", Hex(c.Counter0[:]), Hex(c.Counter1[:]))
	e.log("Volatile key enabled=%t slot=%d; SecureBoot mode=%d persistent=%t nonce=%t", c.VolatileKeyEnable, c.VolatileKeySlot, c.SecureBoot.Mode, c.SecureBoot.Persistent, c.SecureBoot.RandNonce)
	e.log("KDF IV loc=%d value=%s; UserExtra=%02x UserExtraAdd=%02x", c.KdfIvLoc, Hex(c.KdfIvStr[:]), c.UserExtra, c.UserExtraAdd)
	e.log("ChipOptions=0x%02x%02x IO protection=%t key=%d KDF-AES=%t self-test=%t", raw[91], raw[90], c.ChipOptions.IOProtectionKeyEnable, c.ChipOptions.IOProtectionKey, c.ChipOptions.KDFAESEnable, c.ChipOptions.PowerOnSelfTest)
	e.log("ECDH protection=%d KDF protection=%d X509 formats=%s", c.ChipOptions.ECDHProtection, c.ChipOptions.KDFProtection, Hex(c.X509Format[:]))
	for off := 0; off < config.Size; off += 16 {
		e.log("CFG %03d: %s", off, Hex(raw[off:off+16]))
	}
	e.log("ATECC_CONFIG %s", Hex(raw[:]))
	for i := 0; i < 16; i++ {
		s, k := c.SlotConfigs[i], c.KeyConfigs[i]
		e.log("Slot %02d: slot=0x%04x key=0x%04x locked=%t private=%t type=%d", i, s.Encode(), k.Encode(), c.SlotLocked&(1<<i) == 0, k.Private, k.KeyType)
		e.log("  read=%x secret=%t encryptRead=%t noMAC=%t limited=%t writeKey=%d writeCfg=%x", s.ReadKey, s.IsSecret, s.EncryptRead, s.NoMac, s.LimitedUse, s.WriteKey, s.WriteConfig)
		e.log("  pubInfo=%t lockable=%t random=%t auth=%t authKey=%d persistentDisable=%t x509=%d", k.PubInfo, k.Lockable, k.ReqRandom, k.ReqAuth, k.AuthKey, k.PersistentDisable, k.X509ID)
	}
	if !c.ConfigLocked() {
		e.log("Entropy: NOT READY (unlocked configuration produces test-pattern RNG)")
	}
	if c.ConfigLocked() && c.DataLocked() {
		for _, slot := range KeySlots {
			pub, err := e.Device.PublicKey(slot)
			if err != nil {
				e.log("PUBLIC KEY slot %d unavailable: %v", slot, err)
				continue
			}
			e.PrintPublicKey(slot, pub)
		}
	}
	e.log("Private keys cannot be read; public keys can be retrieved again")
	return raw, nil
}
