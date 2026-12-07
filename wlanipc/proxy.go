package wlanipc

import (
	"context"
	"net/device"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"pkg.si-go.dev/drivers/cypress/cyw4343w/wifi"
	"pkg.si-go.dev/drivers/ipc"
)

// Proxy runs on the Cortex-M7. It implements device.NetDevice, so
// lwip.RegisterNetDevice(proxy) replaces lwip.RegisterNetDevice(WifiHost), and
// it mirrors the parts of the wifi driver API that main.go uses.
//
// B is the core's doorbell type (*cm7.Doorbell on the GIGA). It is a type
// parameter so the rings ring it with direct calls.
type Proxy[B ipc.Doorbell] struct {
	sh *Shared
	tx *TxBuffers

	// The rings are single-producer. Several CM7 goroutines send on Down (lwIP
	// TX, pbuf release, control calls), so every push goes through downMu.
	downMu sync.Mutex
	down   ipc.Channel[Msg, B]
	up     ipc.Channel[Msg, B]

	callMu    sync.Mutex // one outstanding RPC (Shared.Call has one owner)
	seq       uint32
	ret       chan Msg
	remoteErr RemoteError // returned by call on StatusError; guarded by callMu

	txFree chan uint8

	rxCb   func(device.RxFrame)
	linkCb func(up bool)
	mac    [6]byte
}

// Init prepares shared memory and the CM7→CM4 ring. Call it before
// cm7.BootCM4, and only after QSPI is memory-mapped (the CM4 reads the
// firmware blobs from there).
func (p *Proxy[B]) Init(bell B, firmware, nvram, clm []byte) error {
	p.sh = SharedBlock()
	p.tx = TxBlock()

	// SRAM4 survives warm resets. Clear it so a stale Up-ring magic from the
	// last run cannot make AttachConsumer return before the CM4 is ready.
	clear(unsafe.Slice((*byte)(unsafe.Pointer(p.sh)), unsafe.Sizeof(*p.sh)))

	p.sh.Boot = BootInfo{
		FirmwareAddr: addrOf(firmware), FirmwareLen: uint32(len(firmware)),
		NvramAddr: addrOf(nvram), NvramLen: uint32(len(nvram)),
		ClmAddr: addrOf(clm), ClmLen: uint32(len(clm)),
	}
	atomic.StoreUint32(&p.sh.Boot.Magic, BootMagic)

	p.ret = make(chan Msg, 1)
	p.txFree = make(chan uint8, TxBufCount)
	for i := 0; i < TxBufCount; i++ {
		p.txFree <- uint8(i)
	}
	return p.down.InitProducer(&p.sh.Down.Header, p.sh.Down.Slots[:], bell)
}

// Attach waits for the CM4 to publish the Up ring, then starts the receive
// loop. Call it after cm7.BootCM4.
func (p *Proxy[B]) Attach(ctx context.Context, bell B) error {
	if err := p.up.AttachConsumer(&p.sh.Up.Header, p.sh.Up.Slots[:], bell); err != nil {
		return err
	}
	go p.dispatch(ctx)
	return nil
}

func (p *Proxy[B]) dispatch(ctx context.Context) {
	for {
		m, err := p.up.Recv(ctx)
		if err != nil {
			return
		}
		switch m.Kind {
		case KindRx:
			frame := device.RxFrame{
				// The frame stays in the CM4's RX pool (non-cacheable on the CM7).
				Data:         unsafe.Slice((*byte)(unsafe.Pointer(uintptr(m.A))), m.B),
				ReleaseFn:    releaseRx[B],
				ReleaseOwner: unsafe.Pointer(p),
				ReleaseGen:   m.C,
			}
			if cb := p.rxCb; cb != nil {
				cb(frame) // net drops and calls Release itself when it is full
			} else {
				frame.Release()
			}
		case KindTxDone:
			p.txFree <- uint8(m.A) // never blocks: TxBufCount indices exist
		case KindReturn:
			if m.A == atomic.LoadUint32(&p.seq) {
				p.ret <- m
			} // else: the reply to a call that timed out on this side
		case KindLink:
			if cb := p.linkCb; cb != nil {
				cb(atomic.LoadUint32(&p.sh.LinkUp) != 0)
			}
		}
	}
}

// releaseRx is the device.RxFrame.ReleaseFn for proxied frames. It is a plain
// function (not a closure) so building an RxFrame allocates nothing.
func releaseRx[B ipc.Doorbell](owner, _ unsafe.Pointer, token uint32) {
	p := (*Proxy[B])(owner)
	_ = p.send(Msg{Kind: KindRxRelease, A: token})
}

func (p *Proxy[B]) send(m Msg) error {
	p.downMu.Lock()
	ok := p.down.TrySend(m)
	p.downMu.Unlock()
	if !ok {
		return ErrRingFull
	}
	return nil
}

// ---- device.NetDevice ----

func (p *Proxy[B]) SendEthernet(frame []byte) error {
	if len(frame) > MaxFrame {
		return ErrFrameTooLarge
	}
	var idx uint8
	select {
	case idx = <-p.txFree:
	default:
		// Same behavior as the driver's errPoolExhausted: lwIP drops the
		// frame and TCP retransmits.
		return ErrTxBusy
	}
	n := copy(p.tx[idx][:], frame)
	if err := p.send(Msg{Kind: KindTx, A: uint32(idx), B: uint32(n)}); err != nil {
		p.txFree <- idx
		return err
	}
	return nil
}

func (p *Proxy[B]) MACAddress() ([6]byte, error) { return p.mac, nil }

func (p *Proxy[B]) SetRxCallback(fn func(frame device.RxFrame)) { p.rxCb = fn }

// ---- control API (mirrors the wifi driver calls in main.go) ----

// SetLinkCallback registers fn for link changes. fn runs on the dispatch
// goroutine and must not block.
func (p *Proxy[B]) SetLinkCallback(fn func(up bool)) { p.linkCb = fn }

// Initialize performs SDIO and card bring-up on the CM4 (the work that
// configureSDIO and configureWifiHost do today).
func (p *Proxy[B]) Initialize(ctx context.Context) error {
	return p.call(ctx, OpInit, nil, nil)
}

func (p *Proxy[B]) Start(ctx context.Context, opts wifi.StartOptions) error {
	return p.call(ctx, OpStart, func(c *CallBlock) {
		copy(c.Country[:], opts.Country)
	}, nil)
}

// Info fetches the MAC address and version strings and caches the MAC for
// MACAddress.
func (p *Proxy[B]) Info(ctx context.Context) (fw, clm string, mac [6]byte, err error) {
	err = p.call(ctx, OpInfo, nil, func(c *CallBlock) {
		mac = c.MAC
		fw = string(c.FWVer[:c.FWVerLen])
		clm = string(c.CLMVer[:c.CLMVerLen])
	})
	if err == nil {
		p.mac = mac
	}
	return
}

func (p *Proxy[B]) ScanNetworks(ctx context.Context) ([]wifi.ScanResult, error) {
	var out []wifi.ScanResult
	err := p.call(ctx, OpScan, nil, func(c *CallBlock) {
		out = make([]wifi.ScanResult, c.ScanCount)
		for i := range out {
			e := &c.Scan[i]
			out[i] = wifi.ScanResult{
				SSID:     string(e.SSID[:e.SSIDLen]),
				BSSID:    e.BSSID,
				RSSI:     e.RSSI,
				Channel:  e.Channel,
				Security: wifi.Security(e.Security),
			}
		}
	})
	return out, err
}

func (p *Proxy[B]) Join(ctx context.Context, ssid string, security wifi.Security, key []byte) error {
	return p.call(ctx, OpJoin, func(c *CallBlock) {
		c.SSIDLen = setBytes(c.SSID[:], ssid)
		c.KeyLen = uint8(copy(c.Key[:], key))
		c.Security = uint32(security)
	}, nil)
}

func (p *Proxy[B]) Leave(ctx context.Context) error { return p.call(ctx, OpLeave, nil, nil) }

func (p *Proxy[B]) RSSI(ctx context.Context) (int32, error) {
	var rssi int32
	err := p.call(ctx, OpRSSI, nil, func(c *CallBlock) { rssi = c.RSSI })
	return rssi, err
}

// call runs one RPC. The CM4 enforces the deadline itself (TimeoutMs) so the
// CallBlock is never written after the CM7 gives up waiting; the extra
// grace period here only covers a hung CM4.
func (p *Proxy[B]) call(ctx context.Context, op Op, args, results func(*CallBlock)) error {
	p.callMu.Lock()
	defer p.callMu.Unlock()

	timeout := 10 * time.Second
	if dl, ok := ctx.Deadline(); ok {
		timeout = time.Until(dl)
	}

	c := &p.sh.Call
	*c = CallBlock{TimeoutMs: uint32(timeout / time.Millisecond)}
	if args != nil {
		args(c)
	}
	seq := atomic.AddUint32(&p.seq, 1)
	if err := p.send(Msg{Kind: KindCall, Op: op, A: seq}); err != nil {
		return err
	}

	m, ok := p.awaitReturn(timeout + 2*time.Second)
	if !ok {
		// Bumping seq makes dispatch drop the late reply. A CM4 still inside
		// this call may write the CallBlock later; treat this as fatal.
		atomic.AddUint32(&p.seq, 1)
		return ErrTimeout
	}
	switch m.Status {
	case StatusOK:
		if results != nil {
			results(c)
		}
		return nil
	case StatusTimeout:
		return context.DeadlineExceeded
	default:
		p.remoteErr.set(c.Err[:c.ErrLen])
		return &p.remoteErr
	}
}

// awaitReturn waits up to limit for the reply to the current call.
//
// It deliberately avoids time.Timer: in sigo every NewTimer and Reset
// allocates a goroutine, and a reused Timer can fire early from an old
// Reset. The guard only detects a hung CM4 (the CM4 enforces the real
// deadline), so checking every millisecond is precise enough.
func (p *Proxy[B]) awaitReturn(limit time.Duration) (Msg, bool) {
	start := time.Now()
	for {
		select {
		case m := <-p.ret:
			return m, true
		default:
		}
		if time.Since(start) >= limit {
			return Msg{}, false
		}
		time.Sleep(awaitPollInterval)
	}
}

const awaitPollInterval = time.Millisecond

func addrOf(b []byte) uint32 {
	if len(b) == 0 {
		return 0
	}
	return uint32(uintptr(unsafe.Pointer(&b[0])))
}
