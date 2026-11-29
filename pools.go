package main

import (
	"cache"
)

const (
	// SDPCM+BDC+ethernet maxframe (~1538 B), rounded up to 2 KiB.
	txSlotSize  = 2048
	txSlotCount = 12

	// IOCTL command + iovar name + payload, conservative.
	ctrlSlotSize  = 512
	ctrlSlotCount = 4

	// Size RX pool to hold both net.NetInterface.rx (8) and wifi event waiters (8)
	// concurrently without exhausting buffers and dropping frames/events.
	rxSlotSize  = 4096
	rxSlotCount = 16
)

type Cache = cache.NoCache

//sigo:section txBacking .axi_sram
//sigo:attribute retain
//sigo:align 32
var txBacking [txSlotCount * txSlotSize]byte

//sigo:section rxBacking .axi_sram
//sigo:attribute retain
//sigo:align 32
var rxBacking [rxSlotCount * rxSlotSize]byte

//sigo:section ctrlBacking .axi_sram
//sigo:attribute retain
//sigo:align 32
var ctrlBacking [ctrlSlotCount * ctrlSlotSize]byte
