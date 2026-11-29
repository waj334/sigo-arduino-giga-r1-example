package provision

import (
	"bytes"
	"errors"
	"strings"
	"testing"
	"time"

	"pkg.si-go.dev/drivers/microchip/cryptoauth"
	"pkg.si-go.dev/drivers/microchip/cryptoauth/atecc608/config"
)

type fakeElement struct {
	raw         [128]byte
	calls       []string
	writes      []int
	failWrite   bool
	badReadback bool
	failData    bool
	failKey     bool
}

func factory() *fakeElement {
	d := &fakeElement{}
	d.raw[0], d.raw[1], d.raw[12] = 1, 0x23, 0xEE
	d.raw[6], d.raw[7], d.raw[13], d.raw[14], d.raw[16] = 0x60, 2, 1, 1, 0xC0
	d.raw[86], d.raw[87], d.raw[88], d.raw[89] = 0x55, 0x55, 0xFF, 0xFF
	return d
}
func (d *fakeElement) ReadConfigZone() ([128]byte, error) {
	raw := d.raw
	if d.badReadback && len(d.writes) > 0 {
		raw[20] ^= 1
	}
	return raw, nil
}
func (d *fakeElement) WriteBytes(z cryptoauth.Zone, slot uint16, off int, data []byte) error {
	if d.failWrite {
		return errors.New("write failed")
	}
	if z != cryptoauth.ZoneConfig || slot != 0 || off == 84 || off < 16 || len(data) != 4 {
		panic("invalid write")
	}
	d.writes = append(d.writes, off)
	copy(d.raw[off:], data)
	return nil
}
func (d *fakeElement) Initialize() error { return nil }
func (d *fakeElement) LockConfigZoneCRC(crc uint16) error {
	if crc != cryptoauth.CRC16Value(d.raw[:]) {
		panic("wrong CRC")
	}
	d.calls = append(d.calls, "config")
	d.raw[87] = 0
	return nil
}
func (d *fakeElement) LockDataZone() error {
	d.calls = append(d.calls, "data")
	if d.failData {
		return errors.New("data lock failed")
	}
	d.raw[86] = 0
	return nil
}
func (d *fakeElement) GenKey(slot uint16) ([64]byte, error) {
	d.calls = append(d.calls, "key")
	if d.raw[86] != 0 || d.raw[87] != 0 {
		panic("keygen before locks")
	}
	if d.failKey {
		return [64]byte{}, errors.New("keygen failed")
	}
	var pub [64]byte
	pub[0] = byte(slot)
	return pub, nil
}
func (d *fakeElement) PublicKey(slot uint16) ([64]byte, error) {
	var pub [64]byte
	pub[0] = byte(slot)
	return pub, nil
}

func TestProgramPreservesIdentityLocksAndNeverGeneratesKeys(t *testing.T) {
	d := factory()
	before := d.raw
	var out bytes.Buffer
	e := Engine{d, &out}
	if err := e.Program(); err != nil {
		t.Fatal(err)
	}
	if !Matches(d.raw) {
		t.Fatal("profile mismatch")
	}
	if len(d.calls) != 0 {
		t.Fatal("program issued lock/keygen commands")
	}
	for _, i := range append([]int{84, 85, 86, 87, 88, 89}, 0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15) {
		if before[i] != d.raw[i] {
			t.Fatalf("changed protected byte %d", i)
		}
	}
	n := len(d.writes)
	if err := e.Program(); err != nil {
		t.Fatal(err)
	}
	if len(d.writes) != n {
		t.Fatal("program should skip unchanged words")
	}
	c := config.Decode(d.raw)
	for _, slot := range KeySlots {
		if !c.KeyConfigs[slot].Private || !c.KeyConfigs[slot].PubInfo {
			t.Fatal("private/public key policy")
		}
	}
	if c.ChipMode.UserExtraAddIsI2CAddress {
		t.Fatal("must keep GIGA address source")
	}
	if c.SlotConfigs[0].Encode() != 0x208F || c.KeyConfigs[7].Encode() != 0x0033 {
		t.Fatal("reference profile")
	}
}
func TestProgramFailureAndLockedDevice(t *testing.T) {
	for _, kind := range []string{"write", "readback", "locked"} {
		t.Run(kind, func(t *testing.T) {
			d := factory()
			d.failWrite = kind == "write"
			d.badReadback = kind == "readback"
			if kind == "locked" {
				d.raw[87] = 0
			}
			e := Engine{d, &bytes.Buffer{}}
			if e.Program() == nil {
				t.Fatal("expected error")
			}
			if len(d.calls) != 0 {
				t.Fatal("program attempted irreversible command")
			}
		})
	}
}
func TestLockOrderAndNoRegeneration(t *testing.T) {
	d := factory()
	d.raw = Profile(d.raw)
	var out bytes.Buffer
	e := Engine{d, &out}
	if err := e.Lock(); err != nil {
		t.Fatal(err)
	}
	if strings.Join(d.calls, ",") != "config,data,key,key,key,key" {
		t.Fatal(d.calls)
	}
	if e.Lock() == nil || len(d.calls) != 6 {
		t.Fatal("must never re-key locked device")
	}
	if strings.Count(out.String(), "ATECC_PUBLIC_KEY ") != 4 {
		t.Fatal("public key records missing")
	}
}
func TestLockRefusesWrongProfileAndStopsOnFailures(t *testing.T) {
	d := factory()
	e := Engine{d, &bytes.Buffer{}}
	if e.Lock() == nil || len(d.calls) != 0 {
		t.Fatal("locked unverified config")
	}
	d.raw = Profile(d.raw)
	d.failData = true
	if e.Lock() == nil || strings.Join(d.calls, ",") != "config,data" {
		t.Fatal("did not stop on lock failure")
	}
	d.failData = false
	d.failKey = true
	d.calls = nil
	if e.Lock() == nil || strings.Join(d.calls, ",") != "data,key" {
		t.Fatal("did not stop on key failure")
	}
	before := len(d.calls)
	if e.Lock() == nil || len(d.calls) != before {
		t.Fatal("retry regenerated a key")
	}
}
func TestInspectIsReadOnlyAndPublicKeysRemainReadable(t *testing.T) {
	d := factory()
	d.raw = Profile(d.raw)
	d.raw[86], d.raw[87] = 0, 0
	var out bytes.Buffer
	e := Engine{d, &out}
	if _, err := e.Inspect(); err != nil {
		t.Fatal(err)
	}
	if len(d.calls) != 0 || len(d.writes) != 0 {
		t.Fatal("inspect wrote to device")
	}
	if strings.Count(out.String(), "ATECC_PUBLIC_KEY ") != 4 || !strings.Contains(out.String(), "Slot 15:") {
		t.Fatal("inspection incomplete")
	}
}
func TestTouchLockNeedsHoldAndReleaseAndCannotSlideIn(t *testing.T) {
	start := time.Unix(100, 0)
	var g Gesture
	const width = 800
	if g.Update(240, 90, width, true, start) != NoAction {
		t.Fatal("activated on press")
	}
	if g.Update(240, 90, width, false, start.Add(4*time.Second)) != LockCanceled {
		t.Fatal("short press locked")
	}
	g.Update(240, 90, width, true, start)
	if g.Update(240, 90, width, true, start.Add(6*time.Second)) != NoAction {
		t.Fatal("activated before release")
	}
	if g.Update(240, 90, width, false, start.Add(6*time.Second)) != Lock {
		t.Fatal("long release not recognized")
	}
	g.Update(30, 90, width, true, start)
	g.Update(240, 90, width, true, start.Add(time.Second))
	if g.Update(240, 90, width, false, start.Add(10*time.Second)) != NoAction {
		t.Fatal("slide armed lock")
	}
	g.Update(30, 90, width, true, start)
	if g.Update(30, 90, width, false, start.Add(time.Second)) != Program {
		t.Fatal("program tap")
	}
	if g.Update(30, 90, width, false, start.Add(2*time.Second)) != NoAction {
		t.Fatal("repeated action")
	}
	g.Update(240, 90, width, true, start)
	g.Cancel()
	if g.Update(240, 90, width, false, start.Add(6*time.Second)) != NoAction {
		t.Fatal("canceled touch activated")
	}
}

func TestBlockedTouchMustReleaseBeforeArming(t *testing.T) {
	start := time.Unix(100, 0)
	var g Gesture
	g.Block()
	g.Update(240, 90, 800, true, start)
	if g.Update(240, 90, 800, false, start.Add(10*time.Second)) != NoAction {
		t.Fatal("disabled contact armed a lock")
	}
	g.Update(240, 90, 800, true, start.Add(11*time.Second))
	if g.Update(240, 90, 800, false, start.Add(17*time.Second)) != Lock {
		t.Fatal("fresh hold/release should work")
	}
}
