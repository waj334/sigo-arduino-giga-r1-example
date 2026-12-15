package main

import (
	"encoding/binary"
	"errors"
	"sync"
	"time"
	"unsafe"

	"pkg.si-go.dev/chip/arm/cortexm/platform/st/stm32h7/hal/qspi"
	"pkg.si-go.dev/drivers/cypress/cyw4343w/wifi"
)

// Saved settings live in the last 64 KiB of the QSPI flash, which target.ld
// keeps out of the firmware image, so flashing the firmware leaves them in
// place. A chip erase (sigoc flash --erase chip) clears them.
//
// Two 4 KiB sectors hold alternate copies of the settings record. A save
// erases and writes the sector that does not hold the newest valid record,
// so power lost in the middle of a save leaves the previous record intact.
const (
	settingsAddress    = 0x90FF0000
	settingsSectorSize = 4 << 10
	settingsSectors    = 2

	settingsMagic   = 0x49464957 // "WIFI"
	settingsVersion = 1

	// Record layout, little endian.
	recMagic     = 0   // u32
	recVersion   = 4   // u16
	recSeq       = 8   // u32: higher is newer
	recSecurity  = 12  // u32: wifi.Security
	recSSIDLen   = 16  // u8
	recPassLen   = 17  // u8
	recSSID      = 20  // [32]byte
	recPass      = 52  // [64]byte
	recCRC       = 116 // u32: CRC-32 of bytes 0..115
	settingsSize = 120

	maxSSIDLen = 32
	maxPassLen = 64
)

// wifiSettings is the network the board joins at startup. The passphrase is
// stored in the clear: anyone with the board can read it back.
type wifiSettings struct {
	SSID       string
	Security   wifi.Security
	Passphrase string
}

// qspiMu serializes memory-mapped reads of the QSPI flash with writes to it.
// While a save erases or programs the flash it is out of memory-mapped mode,
// and a read of 0x9000_0000 then faults. The render loop holds qspiMu around
// each frame, since frames read the logo and fonts from the flash. Nothing
// else reads it while Wi-Fi setup runs: the HTTP server and MQTT start
// later, and the Cortex-M4 reads the Wi-Fi firmware and CLM blobs only while
// the radio starts, before setup.
var qspiMu sync.Mutex

// qspiMapCommand is the read command the flash is memory-mapped with: Fast
// Read Quad Output (6Bh), 8 dummy cycles.
var qspiMapCommand = qspi.Command{
	Instruction: 0x6B,
	InstrLines:  qspi.LinesSingle,
	AddrLines:   qspi.LinesSingle,
	AddrSize:    qspi.AddrSize24,
	DummyCycles: 8,
	DataLines:   qspi.LinesQuad,
	Direction:   qspi.DirRead,
}

// settingsRecord is the record being written. The QUADSPI interrupt reads it
// while a program command runs, so it is not on the stack.
var settingsRecord [settingsSize]byte

var errSettingsVerify = errors.New("settings: read-back does not match")

// settingsSector returns sector i of the settings area, read through the
// memory-mapped window.
func settingsSector(i int) []byte {
	return unsafe.Slice((*byte)(unsafe.Pointer(uintptr(settingsAddress)+uintptr(i*settingsSectorSize))), settingsSize)
}

// decodeSettings returns the settings in rec and its sequence number, or
// ok=false if rec is not a valid record (an erased sector is not).
func decodeSettings(rec []byte) (s wifiSettings, seq uint32, ok bool) {
	if len(rec) < settingsSize ||
		binary.LittleEndian.Uint32(rec[recMagic:]) != settingsMagic ||
		binary.LittleEndian.Uint16(rec[recVersion:]) != settingsVersion ||
		binary.LittleEndian.Uint32(rec[recCRC:]) != crc32(rec[:recCRC]) {
		return s, 0, false
	}
	ssidLen, passLen := int(rec[recSSIDLen]), int(rec[recPassLen])
	if ssidLen == 0 || ssidLen > maxSSIDLen || passLen > maxPassLen {
		return s, 0, false
	}
	s.SSID = string(rec[recSSID : recSSID+ssidLen])
	s.Passphrase = string(rec[recPass : recPass+passLen])
	s.Security = wifi.Security(binary.LittleEndian.Uint32(rec[recSecurity:]))
	return s, binary.LittleEndian.Uint32(rec[recSeq:]), true
}

// encodeSettings writes s into rec as a record with sequence number seq.
func encodeSettings(rec []byte, s wifiSettings, seq uint32) error {
	if len(s.SSID) == 0 || len(s.SSID) > maxSSIDLen || len(s.Passphrase) > maxPassLen {
		return errors.New("settings: SSID must be 1 to 32 bytes and the passphrase at most 64")
	}
	clear(rec)
	binary.LittleEndian.PutUint32(rec[recMagic:], settingsMagic)
	binary.LittleEndian.PutUint16(rec[recVersion:], settingsVersion)
	binary.LittleEndian.PutUint32(rec[recSeq:], seq)
	binary.LittleEndian.PutUint32(rec[recSecurity:], uint32(s.Security))
	rec[recSSIDLen] = byte(len(s.SSID))
	rec[recPassLen] = byte(len(s.Passphrase))
	copy(rec[recSSID:], s.SSID)
	copy(rec[recPass:], s.Passphrase)
	binary.LittleEndian.PutUint32(rec[recCRC:], crc32(rec[:recCRC]))
	return nil
}

// newestSettings returns the newest valid record and the sector holding it,
// or sector -1 if neither sector holds one. The flash must be mapped.
func newestSettings() (s wifiSettings, seq uint32, sector int) {
	sector = -1
	for i := 0; i < settingsSectors; i++ {
		if si, n, ok := decodeSettings(settingsSector(i)); ok && (sector < 0 || n > seq) {
			s, seq, sector = si, n, i
		}
	}
	return s, seq, sector
}

// loadWiFiSettings returns the saved network, if there is one.
func loadWiFiSettings() (wifiSettings, bool) {
	qspiMu.Lock()
	s, _, sector := newestSettings()
	qspiMu.Unlock()
	return s, sector >= 0
}

// saveWiFiSettings saves s as the network to join at startup and reads it
// back. The flash is unmapped while it is written (see qspiMu).
func saveWiFiSettings(s wifiSettings) error {
	qspiMu.Lock()
	defer qspiMu.Unlock()

	_, seq, sector := newestSettings()
	next := (sector + 1) % settingsSectors // sector 0 when there is none
	if err := encodeSettings(settingsRecord[:], s, seq+1); err != nil {
		return err
	}

	offset := uint32(settingsAddress-qspiFlashAddress) + uint32(next*settingsSectorSize)
	setQSPIStronglyOrdered(true)
	err := flashEraseSector(offset)
	if err == nil {
		err = flashProgram(offset, settingsRecord[:])
	}
	// Map the flash again whatever happened: the rest of the app reads it.
	if mapErr := QSPI.MapMemory(&qspiMapCommand); err == nil {
		err = mapErr
	}
	setQSPIStronglyOrdered(false)
	if err != nil {
		return err
	}
	if string(settingsSector(next)) != string(settingsRecord[:]) {
		return errSettingsVerify
	}
	return nil
}

const qspiFlashAddress = 0x90000000

// AT25SF128A commands. Erase and program use single-line transfers, which
// work whatever the QE bit says.
const (
	flashCmdWriteEnable = 0x06
	flashCmdReadStatus1 = 0x05
	flashCmdSectorErase = 0x20
	flashCmdPageProgram = 0x02
	flashStatusBusy     = 0x01
)

// flashEraseSector erases the 4 KiB sector at offset. Execute leaves
// memory-mapped mode first.
func flashEraseSector(offset uint32) error {
	if err := flashWriteEnable(); err != nil {
		return err
	}
	if err := QSPI.Execute(&qspi.Command{
		Instruction: flashCmdSectorErase,
		InstrLines:  qspi.LinesSingle,
		Address:     offset,
		AddrLines:   qspi.LinesSingle,
		AddrSize:    qspi.AddrSize24,
	}); err != nil {
		return err
	}
	return flashWaitReady(time.Second) // tSE: up to 400 ms
}

// flashProgram writes data, at most one 256-byte page, at offset.
func flashProgram(offset uint32, data []byte) error {
	if err := flashWriteEnable(); err != nil {
		return err
	}
	if err := QSPI.Execute(&qspi.Command{
		Instruction: flashCmdPageProgram,
		InstrLines:  qspi.LinesSingle,
		Address:     offset,
		AddrLines:   qspi.LinesSingle,
		AddrSize:    qspi.AddrSize24,
		DataLines:   qspi.LinesSingle,
		Direction:   qspi.DirWrite,
		Data:        data,
	}); err != nil {
		return err
	}
	return flashWaitReady(50 * time.Millisecond) // tPP: up to 2.5 ms
}

func flashWriteEnable() error {
	return QSPI.Execute(&qspi.Command{
		Instruction: flashCmdWriteEnable,
		InstrLines:  qspi.LinesSingle,
	})
}

// flashStatus receives status register 1 while flashWaitReady polls it.
var flashStatus [1]byte

// flashWaitReady waits for the flash's BUSY bit to clear.
func flashWaitReady(timeout time.Duration) error {
	return QSPI.AutoPoll(&qspi.Command{
		Instruction: flashCmdReadStatus1,
		InstrLines:  qspi.LinesSingle,
		DataLines:   qspi.LinesSingle,
		Direction:   qspi.DirRead,
		Data:        flashStatus[:],
	}, 0, flashStatusBusy, 16, timeout)
}

// crc32 returns the IEEE CRC-32 of b.
func crc32(b []byte) uint32 {
	crc := ^uint32(0)
	for _, c := range b {
		crc ^= uint32(c)
		for i := 0; i < 8; i++ {
			crc = crc>>1 ^ 0xEDB88320&-(crc&1)
		}
	}
	return ^crc
}
