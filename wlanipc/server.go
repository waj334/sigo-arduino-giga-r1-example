package wlanipc

import (
	"context"
	"event"
	"net/device"
	"runtime"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"pkg.si-go.dev/drivers/cypress/cyw4343w/wifi"
	"pkg.si-go.dev/drivers/ipc"
)

// Driver is the type constraint for Server's driver: the subset of
// *wifi.Cyw4343w[BusT, CacheT] the server uses. It is only a constraint, so
// this package does not depend on a core's SDIO HAL, yet Server[D, B, P] holds the
// concrete driver type and calls its methods directly, not through an
// interface.
type Driver interface {
	device.NetDevice
	Poll() error
	Start(opts wifi.StartOptions) error
	FirmwareVersion() (string, error)
	CLMVersion() (string, error)
	ScanNetworks(ctx context.Context, opts *wifi.ScanOptions) ([]wifi.ScanResult, error)
	Join(ctx context.Context, ssid string, security wifi.Security, key []byte) error
	Leave() error
	RSSI() (int32, error)
	SetLinkCallback(fn func(up bool))
}

// WakePin is the type constraint for Server's WL_HOST_WAKE input. Get
// reports the pin's level; pin.Pin from the STM32H7 HAL satisfies it.
type WakePin interface {
	Get() bool
}

// NoHostWake is a WakePin for boards without WL_HOST_WAKE (or with the
// out-of-band interrupt disabled): Server[D, B, NoHostWake] polls the driver
// every millisecond instead of waiting for the pin.
type NoHostWake struct{}

func (NoHostWake) Get() bool { return false }

// Server runs on the Cortex-M4 and owns the SDIO bus and the CYW4343W. D is
// the driver type, B the core's doorbell type (*cm4.Doorbell on the GIGA)
// and P the WL_HOST_WAKE pin type (pin.Pin). All three are type parameters,
// so calls on them are direct, not through interfaces or function values.
type Server[D Driver, B ipc.Doorbell, P WakePin] struct {
	sh  *Shared
	tx  *TxBuffers
	drv D

	// BringUp runs for OpInit: configure SDIO, drv.Configure (using the blobs
	// from Firmware/Nvram/Clm and the pools from Pools), the SDIO bus's
	// InitializeCard, switch SDIO to 4-bit/50 MHz, then drv.Initialize.
	// Board-specific, so the CM4 main package supplies it.
	BringUp func() error

	// HostWake is the WL_HOST_WAKE input, which the chip drives high while it
	// has an interrupt pending for the host (wifi.SDIOBusConfig.HostWakeOOB). The
	// poll goroutine keeps polling while it is high and otherwise sleeps
	// until the pin's rising-edge interrupt handler calls Wake. With P =
	// NoHostWake the poll goroutine polls every millisecond instead.
	HostWake P

	// HostWakeFallback bounds the sleep while WL_HOST_WAKE is low, so the
	// driver still makes progress if the chip never raises the pin (OOB not
	// configured or not wired). Zero means 10 ms.
	HostWakeFallback time.Duration

	// Several CM4 goroutines produce on Up (poll: RX and link; dispatch:
	// TxDone; worker: Return), so every push goes through upMu.
	upMu sync.Mutex
	up   ipc.Channel[Msg, B]
	down ipc.Channel[Msg, B]

	rxMu     sync.Mutex
	inflight [RxInflight]device.RxFrame
	used     uint32 // bitmap of inflight slots

	calls chan Msg

	callCtx deadlineContext // reused for every call; owned by the worker

	hostWake event.Event // signaled on WL_HOST_WAKE rising edges and on stop

	// stopped is set once Run's context ends. The poll loop checks it on
	// every iteration instead of ctx.Err(), which is an interface call.
	stopped atomic.Bool
}

// stop runs once, from context.AfterFunc, when Run's context ends. The
// Signal makes a poll goroutine sleeping in WaitTimeout see the flag now
// rather than after the fallback interval.
func (s *Server[D, B, P]) stop() {
	s.stopped.Store(true)
	s.hostWake.Signal()
}

// Wake wakes the poll goroutine. Call it from the WL_HOST_WAKE rising-edge
// interrupt handler. Safe from interrupt context and does not allocate.
func (s *Server[D, B, P]) Wake() { s.hostWake.Signal() }

// deadlineContext is a context.Context with a deadline that a goroutine can
// reuse, so control calls do not allocate. context.WithTimeout allocates a
// timerCtx, two closures and a time.Timer on every call, and in sigo the
// Timer also starts goroutines.
//
// It never closes Done when the deadline passes: Done returns the parent's
// channel, and only Err notices the deadline. That is enough for the CYW4343W
// driver: Join (waitForJoin) and Scan (scanLocked, NextEventUntil) only call
// Deadline and Err and never select on Done. Re-check this before passing
// the context to any other code.
type deadlineContext struct {
	parent   context.Context
	deadline time.Time
}

func (d *deadlineContext) reset(parent context.Context, timeout time.Duration) {
	d.parent = parent
	d.deadline = time.Now().Add(timeout)
}

func (d *deadlineContext) Deadline() (time.Time, bool) {
	if pd, ok := d.parent.Deadline(); ok && pd.Before(d.deadline) {
		return pd, true
	}
	return d.deadline, true
}

func (d *deadlineContext) Done() <-chan struct{} { return d.parent.Done() }

func (d *deadlineContext) Err() error {
	if err := d.parent.Err(); err != nil {
		return err
	}
	if !time.Now().Before(d.deadline) {
		return context.DeadlineExceeded
	}
	return nil
}

func (d *deadlineContext) Value(key any) any { return d.parent.Value(key) }

// WaitBoot blocks until the CM7 has published BootInfo and returns the
// firmware blobs (read in place from memory-mapped QSPI).
func WaitBoot() (firmware, nvram, clm []byte) {
	sh := SharedBlock()
	for atomic.LoadUint32(&sh.Boot.Magic) != BootMagic {
	}
	b := &sh.Boot
	return bytesAt(b.FirmwareAddr, b.FirmwareLen), bytesAt(b.NvramAddr, b.NvramLen), bytesAt(b.ClmAddr, b.ClmLen)
}

// Pools returns the DMA-reachable pool backings in the AXI SRAM net window.
func Pools() (tx, rx, ctrl []byte) {
	return bytesAt(uint32(TxPoolAddr), TxPoolSlotSize*TxPoolSlotCount),
		bytesAt(uint32(RxPoolAddr), RxPoolSlotSize*RxPoolSlotCount),
		bytesAt(uint32(CtrlPoolAddr), CtrlPoolSlotSize*CtrlPoolCount)
}

// TransferBuffer returns the driver's DMA-reachable staging buffer in the
// AXI SRAM net window.
func TransferBuffer() []byte {
	return bytesAt(uint32(TransferBufAddr), TransferBufSize)
}

// Run publishes the Up ring, attaches to the Down ring and serves forever.
func (s *Server[D, B, P]) Run(ctx context.Context, drv D, bell B) error {
	s.sh = SharedBlock()
	s.tx = TxBlock()
	s.drv = drv
	s.calls = make(chan Msg, 1)

	if err := s.up.InitProducer(&s.sh.Up.Header, s.sh.Up.Slots[:], bell); err != nil {
		return err
	}
	if err := s.down.AttachConsumer(&s.sh.Down.Header, s.sh.Down.Slots[:], bell); err != nil {
		return err
	}

	drv.SetRxCallback(s.onRx)
	drv.SetLinkCallback(s.onLink)

	// Turn cancellation into the stopped flag once, here, so the poll loop
	// never touches ctx. With context.Background (as on the GIGA) Done is nil
	// and AfterFunc registers nothing.
	unregister := context.AfterFunc(ctx, s.stop)
	defer unregister()

	go s.worker(ctx)
	go s.poll()
	s.dispatch(ctx)
	return ctx.Err()
}

func (s *Server[D, B, P]) push(m Msg) bool {
	s.upMu.Lock()
	ok := s.up.TrySend(m)
	s.upMu.Unlock()
	return ok
}

// dispatch handles CM7 → CM4 traffic. Calls go to the worker so a long Join
// or Scan does not stall TX or RX releases.
func (s *Server[D, B, P]) dispatch(ctx context.Context) {
	for {
		m, err := s.down.Recv(ctx)
		if err != nil {
			return
		}
		switch m.Kind {
		case KindTx:
			st := StatusOK
			// The driver copies into its own TX pool, so the shared buffer is
			// free again as soon as SendEthernet returns.
			if s.drv.SendEthernet(s.tx[m.A][:m.B]) != nil {
				st = StatusError
			}
			s.push(Msg{Kind: KindTxDone, A: m.A, Status: st})
		case KindRxRelease:
			s.releaseRx(m.A)
		case KindCall:
			s.calls <- m // the CM7 allows one outstanding call
		}
	}
}

func (s *Server[D, B, P]) poll() {
	if _, none := any(s.HostWake).(NoHostWake); none {
		for !s.stopped.Load() {
			_ = s.drv.Poll()
			time.Sleep(time.Millisecond)
		}
		return
	}

	fallback := s.HostWakeFallback
	if fallback <= 0 {
		fallback = 10 * time.Millisecond
	}
	for !s.stopped.Load() {
		_ = s.drv.Poll()

		// WL_HOST_WAKE is level-signalled: while it is high the chip still
		// has work for us, so poll again (yielding to dispatch and the
		// worker first).
		if s.HostWake.Get() {
			runtime.Gosched()
			continue
		}

		// An edge after the level check stays pending in the Event, so
		// WaitTimeout returns at once rather than missing it. Edges that
		// arrived while polling can leave a stale signal; that only costs one
		// extra Poll.
		s.hostWake.WaitTimeout(fallback)
	}
}

// onRx runs on the poll goroutine. It parks the driver's frame in the
// inflight table and hands the CM7 its address; the CM7 reads it in place.
func (s *Server[D, B, P]) onRx(f device.RxFrame) {
	s.rxMu.Lock()
	tok := -1
	for i := 0; i < RxInflight; i++ {
		if s.used&(1<<i) == 0 {
			s.used |= 1 << i
			s.inflight[i] = f
			tok = i
			break
		}
	}
	s.rxMu.Unlock()
	if tok < 0 {
		f.Release()
		return
	}
	addr := uint32(uintptr(unsafe.Pointer(&f.Data[0])))
	if !s.push(Msg{Kind: KindRx, A: addr, B: uint32(len(f.Data)), C: uint32(tok)}) {
		s.releaseRx(uint32(tok))
	}
}

func (s *Server[D, B, P]) releaseRx(tok uint32) {
	if tok >= RxInflight {
		return
	}
	s.rxMu.Lock()
	f := s.inflight[tok]
	s.inflight[tok] = device.RxFrame{}
	s.used &^= 1 << tok
	s.rxMu.Unlock()
	f.Release()
}

// onLink runs on the poll goroutine. LinkUp holds the state; the message is
// only a wakeup, so a dropped one is harmless.
func (s *Server[D, B, P]) onLink(up bool) {
	var v uint32
	if up {
		v = 1
	}
	atomic.StoreUint32(&s.sh.LinkUp, v)
	s.push(Msg{Kind: KindLink})
}

func (s *Server[D, B, P]) worker(ctx context.Context) {
	for {
		var m Msg
		select {
		case <-ctx.Done():
			return
		case m = <-s.calls:
		}
		c := &s.sh.Call
		s.callCtx.reset(ctx, time.Duration(c.TimeoutMs)*time.Millisecond)
		err := s.exec(&s.callCtx, m.Op, c)

		st := StatusOK
		switch {
		case err == nil:
		case err == context.DeadlineExceeded:
			st = StatusTimeout
		default:
			st = StatusError
			c.ErrLen = setBytes(c.Err[:], err.Error())
		}
		s.push(Msg{Kind: KindReturn, Op: m.Op, A: m.A, Status: st})
	}
}

func (s *Server[D, B, P]) exec(ctx context.Context, op Op, c *CallBlock) error {
	switch op {
	case OpInit:
		return s.BringUp()
	case OpStart:
		country := ""
		if c.Country[0] != 0 {
			country = callString(c.Country[:])
		}
		return s.drv.Start(wifi.StartOptions{Country: country})
	case OpInfo:
		mac, err := s.drv.MACAddress()
		if err != nil {
			return err
		}
		c.MAC = mac
		if v, err := s.drv.FirmwareVersion(); err == nil {
			c.FWVerLen = setBytes(c.FWVer[:], v)
		}
		if v, err := s.drv.CLMVersion(); err == nil {
			c.CLMVerLen = setBytes(c.CLMVer[:], v)
		}
		return nil
	case OpScan:
		results, err := s.drv.ScanNetworks(ctx, nil)
		if err != nil {
			return err
		}
		n := 0
		for _, r := range results {
			if n == ScanMax {
				break
			}
			e := &c.Scan[n]
			e.SSIDLen = setBytes(e.SSID[:], r.SSID)
			e.BSSID, e.RSSI, e.Channel, e.Security = r.BSSID, r.RSSI, r.Channel, uint32(r.Security)
			n++
		}
		c.ScanCount = uint32(n)
		return nil
	case OpJoin:
		return s.drv.Join(ctx, callString(c.SSID[:c.SSIDLen]), wifi.Security(c.Security), c.Key[:c.KeyLen])
	case OpLeave:
		return s.drv.Leave()
	case OpRSSI:
		rssi, err := s.drv.RSSI()
		c.RSSI = rssi
		return err
	}
	return nil
}

// callString views a CallBlock argument as a string without copying it.
//
// This is safe only for the duration of exec: the CM7 does not touch the
// CallBlock until it receives KindReturn, and the driver calls given these
// strings (Join → finishJoinSSID, Start → SetCountry) copy them into ioctl
// buffers instead of keeping them. Re-check that before passing one to any
// other driver call.
func callString(b []byte) string {
	if len(b) == 0 {
		return ""
	}
	return unsafe.String(&b[0], len(b))
}

func bytesAt(addr, n uint32) []byte {
	if n == 0 {
		return nil
	}
	return unsafe.Slice((*byte)(unsafe.Pointer(uintptr(addr))), n)
}
