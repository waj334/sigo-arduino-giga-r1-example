package wlanipc

import "unsafe"

// Error is a static, allocation-free error. Sentinels are package-level
// values exposed by pointer, so converting one to the error interface stores
// the address of a global instead of boxing a value on the heap.
type Error struct{ msg string }

func (e *Error) Error() string { return e.msg }

var (
	errFrameTooLarge = Error{"wlanipc: frame too large"}
	errTxBusy        = Error{"wlanipc: no free TX buffer"}
	errTimeout       = Error{"wlanipc: remote timeout"}
	errRingFull      = Error{"wlanipc: ring full (protocol invariant broken)"}

	ErrFrameTooLarge error = &errFrameTooLarge
	ErrTxBusy        error = &errTxBusy
	ErrTimeout       error = &errTimeout
	ErrRingFull      error = &errRingFull
)

// RemoteError carries the error text a CM4 call returned. Each Proxy holds
// exactly one, and call fills it in place, so returning it allocates nothing.
//
// The value is only valid until the next call on the same Proxy, which
// overwrites the text. Copy Error() first if you need to keep it.
type RemoteError struct {
	n   uint8
	msg [ErrTextLen]byte
}

func (e *RemoteError) Error() string {
	if e.n == 0 {
		return "wlanipc: remote error"
	}
	return unsafe.String(&e.msg[0], int(e.n))
}

// set copies the text out of shared SRAM4 into memory the Proxy owns, so the
// next call cannot change it underneath an error the caller still holds.
func (e *RemoteError) set(src []byte) {
	e.n = uint8(copy(e.msg[:], src))
}
