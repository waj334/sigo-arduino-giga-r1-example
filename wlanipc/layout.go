// Package wlanipc splits the CYW4343W Wi-Fi driver onto the Cortex-M4 while
// lwIP, TLS and the application stay on the Cortex-M7.
//
// SKETCH: not wired into the build yet. See README.md in this directory.
//
// Data path (zero-copy RX, single-copy TX):
//
//	CM7 lwIP ──SendEthernet──▶ Proxy ──copy──▶ TxBuffers[i] ──KindTx──▶ Server ──▶ drv.SendEthernet
//	                                   ◀──KindTxDone(i)──
//	drv rx callback ──▶ Server ──KindRx(addr,len,tok)──▶ Proxy ──▶ net.RxFrame (points into CM4 RX pool)
//	                    ◀──KindRxRelease(tok)── (when lwIP frees the pbuf)
//
// Control path: one outstanding RPC at a time. Arguments and results live in
// Shared.Call; KindCall / KindReturn carry only the op and sequence number.
package wlanipc

import (
	"unsafe"

	"pkg.si-go.dev/drivers/ipc"
)

// Fixed addresses shared by both images. Using absolute addresses instead of
// linker sections means the CM7 and CM4 ELFs cannot disagree on placement.
const (
	// SharedAddr is the start of D3 SRAM4. The CM7 maps it non-cacheable with
	// cm7.ConfigureSharedSRAM4MPU (MPU region 7).
	SharedAddr uintptr = 0x38000000

	// NetWindowBase..+NetWindowSize is the top 128 KiB of AXI SRAM, reserved
	// for the CM4. It must be in the D1 domain because the SDMMC1 IDMA cannot
	// reach D2/D3 SRAM, and it is non-cacheable on the CM7 (MPU region 4) so
	// the CM7 can read RX frames in place. The CM7 image must not link anything
	// at or above NetWindowBase.
	NetWindowBase uintptr = 0x24060000
	NetWindowSize uintptr = 128 * 1024

	// Layout inside the net window.
	TxBuffersAddr = NetWindowBase
	cm4PoolBase   = TxBuffersAddr + unsafe.Sizeof(TxBuffers{})

	// CM4 driver pools (same sizes as the current pools.go).
	TxPoolSlotSize   = 2048
	TxPoolSlotCount  = 12
	RxPoolSlotSize   = 4096
	RxPoolSlotCount  = 16
	CtrlPoolSlotSize = 512
	CtrlPoolCount    = 4

	TxPoolAddr   = cm4PoolBase
	RxPoolAddr   = TxPoolAddr + TxPoolSlotSize*TxPoolSlotCount
	CtrlPoolAddr = RxPoolAddr + RxPoolSlotSize*RxPoolSlotCount

	// TransferBufAddr is the driver's staging buffer for short CMD53
	// transfers (wifi.SDIOBusConfig.TransferBuffer): its default lives in .bss,
	// which on the CM4 is D2 SRAM that SDMMC1 cannot reach.
	TransferBufSize = 64
	TransferBufAddr = (CtrlPoolAddr + CtrlPoolSlotSize*CtrlPoolCount + 31) &^ 31

	netWindowEnd = TransferBufAddr + TransferBufSize // must be <= NetWindowBase+NetWindowSize
)

// HSEM channels. Channel 0 is pulsed by cm7.BootCM4.
const (
	SemCM7ToCM4 = 1
	SemCM4ToCM7 = 2
)

const (
	MaxFrame   = 1536 // 1514-byte Ethernet frame, rounded to 32 bytes.
	TxBufCount = 8
	ScanMax    = 32
	ErrTextLen = 64 // CallBlock.Err and RemoteError buffer size

	// RxInflight is how many RX frames the CM7 may hold at once. It equals
	// the CM4 RX pool size: the pool, not this table, is the real limit.
	RxInflight = RxPoolSlotCount

	// RingLen is sized so that TrySend on either ring can only fail if a
	// protocol invariant is broken:
	//   Up   ≥ RxInflight + TxBufCount + 1 return + link wakeups
	//   Down ≥ RxInflight releases + TxBufCount + 1 call
	RingLen = 64
)

// Kind tags a Msg.
type Kind uint8

const (
	KindNone Kind = iota

	// CM7 → CM4
	KindTx        // A = TX buffer index, B = length
	KindRxRelease // A = RX token
	KindCall      // Op, A = sequence

	// CM4 → CM7
	KindRx     // A = frame address, B = length, C = RX token
	KindTxDone // A = TX buffer index, Status
	KindReturn // Op, A = sequence, Status (+ results in Shared.Call)
	KindLink   // wakeup only; read Shared.LinkUp
)

// Op names a control RPC.
type Op uint8

const (
	OpNone Op = iota
	OpInit     // SDIO bring-up, Configure, InitializeCard, Initialize
	OpStart    // Start(StartOptions{Country})
	OpInfo     // MAC address, firmware and CLM version strings
	OpScan     // ScanNetworks → Call.Scan[:Call.ScanCount]
	OpJoin     // Join(ssid, security, key)
	OpLeave    // Leave
	OpRSSI     // RSSI → Call.RSSI
)

// Status is an error code carried across cores. Error values cannot cross
// images, so details go in Call.Err.
type Status int16

const (
	StatusOK Status = iota
	StatusError
	StatusTimeout
	StatusBusy
)

// Msg is the only thing that travels through the rings. 16 bytes.
type Msg struct {
	Kind   Kind
	Op     Op
	Status Status
	A, B, C uint32
}

// ScanEntry is a fixed-size wifi.ScanResult.
type ScanEntry struct {
	SSIDLen  uint8
	Channel  uint8
	RSSI     int16
	BSSID    [6]byte
	_        [2]byte
	Security uint32
	SSID     [32]byte
}

// CallBlock holds RPC arguments and results. The CM7 owns it from writing
// the arguments until it receives the matching KindReturn; the CM4 owns it
// in between.
type CallBlock struct {
	TimeoutMs uint32 // deadline enforced on the CM4

	// Arguments.
	Country  [2]byte
	SSIDLen  uint8
	KeyLen   uint8
	SSID     [32]byte
	Key      [64]byte
	Security uint32

	// Results.
	MAC       [6]byte
	_         [2]byte
	RSSI      int32
	FWVerLen  uint8
	CLMVerLen uint8
	ErrLen    uint8
	_         uint8
	FWVer     [96]byte
	CLMVer    [96]byte
	Err       [ErrTextLen]byte
	ScanCount uint32
	Scan      [ScanMax]ScanEntry
}

// BootInfo tells the CM4 where the CM7 image placed the firmware blobs in
// memory-mapped QSPI, so they are flashed once (with the CM7 image).
type BootInfo struct {
	Magic                    uint32
	FirmwareAddr, FirmwareLen uint32
	NvramAddr, NvramLen       uint32
	ClmAddr, ClmLen           uint32
}

const BootMagic uint32 = 0x574C4E34 // "WLN4"

// Shared is placed at SharedAddr (SRAM4).
type Shared struct {
	Boot   BootInfo
	LinkUp uint32 // atomic; written by the CM4 only
	_      [7]uint32

	Down ipc.SharedRing64[Msg] // CM7 → CM4; CM7 calls InitProducer
	Up   ipc.SharedRing64[Msg] // CM4 → CM7; CM4 calls InitProducer
	Call CallBlock
}

// TxBuffers is placed at TxBuffersAddr (AXI SRAM net window).
type TxBuffers [TxBufCount][MaxFrame]byte

// SharedBlock returns the shared SRAM4 block.
func SharedBlock() *Shared { return (*Shared)(unsafe.Pointer(SharedAddr)) }

// TxBlock returns the shared TX frame buffers.
func TxBlock() *TxBuffers { return (*TxBuffers)(unsafe.Pointer(TxBuffersAddr)) }

// Compile-time layout checks.
var (
	_ [64*1024 - unsafe.Sizeof(Shared{})]byte           // fits in SRAM4
	_ [NetWindowBase + NetWindowSize - netWindowEnd]byte // fits in the net window
	_ [16 - unsafe.Sizeof(Msg{})]byte                   // Msg is at most 16 bytes
	_ [unsafe.Sizeof(Msg{}) - 16]byte                   // and at least 16 bytes
)

func setBytes(dst []byte, s string) uint8 {
	return uint8(copy(dst, s))
}
