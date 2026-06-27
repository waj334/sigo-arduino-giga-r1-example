package main

import (
	"time"

	"pkg.si-go.dev/chip/arm/cortexm/platform/st/stm32h7x7/cm7/hal/qspi"
)

func enableQuadMode() error {
	// Read SR2. QE is bit 1.
	sr2 := [1]byte{}
	if err := QSPI.Execute(&qspi.Command{
		Instruction: 0x35,
		InstrLines:  qspi.LinesSingle,
		DataLines:   qspi.LinesSingle,
		Direction:   qspi.DirRead,
		Data:        sr2[:],
	}); err != nil {
		return err
	}

	if sr2[0]&0x02 != 0 {
		return nil // already set
	}

	// Write Enable.
	if err := QSPI.Execute(&qspi.Command{
		Instruction: 0x06,
		InstrLines:  qspi.LinesSingle,
	}); err != nil {
		return err
	}

	// Write SR2 with QE set (AT25SF series uses 0x31 for SR2-only write).
	if err := QSPI.Execute(&qspi.Command{
		Instruction: 0x31,
		InstrLines:  qspi.LinesSingle,
		DataLines:   qspi.LinesSingle,
		Direction:   qspi.DirWrite,
		Data:        []byte{sr2[0] | 0x02},
	}); err != nil {
		return err
	}

	// Wait for BUSY to clear.
	return QSPI.AutoPoll(&qspi.Command{
		Instruction: 0x05,
		InstrLines:  qspi.LinesSingle,
		DataLines:   qspi.LinesSingle,
		Direction:   qspi.DirRead,
		Data:        []byte{0},
	}, 0x00, 0x01, 16, 100*time.Millisecond)
}
