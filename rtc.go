package main

import (
	"errors"
	"time"

	"pkg.si-go.dev/chip/arm/cortexm"
	"pkg.si-go.dev/chip/arm/cortexm/platform/st/stm32h7x7/cm7/hal"
	"pkg.si-go.dev/chip/arm/cortexm/platform/st/stm32h7x7/cm7/reg/pwr"
	"pkg.si-go.dev/chip/arm/cortexm/platform/st/stm32h7x7/cm7/reg/rcc"
	"pkg.si-go.dev/chip/arm/cortexm/platform/st/stm32h7x7/cm7/reg/rtc"
)

var (
	rtcPredivA uint8  = 127
	rtcPredivS uint16 = 255
	rtcReady   bool
)

// initHardwareRTC enables the STM32H747 RTC using the 32.768 kHz LSE crystal
// when available, falling back to the 32 kHz LSI oscillator otherwise.
// If the RTC is already running (e.g. across a warm reset or VBAT retention),
// its existing configuration and calendar are preserved.
func initHardwareRTC() (string, error) {
	rcc.Rcc.Apb4enr.SetRtcapben(true)
	_ = rcc.Rcc.Apb4enr.Load()

	if err := unlockBackupDomain(); err != nil {
		return "", err
	}

	// Preserve an already-running RTC across warm resets.
	if rcc.Rcc.Bdcr.GetRtcen() {
		switch rcc.Rcc.Bdcr.GetRtcsrc() {
		case 1: // LSE
			if rcc.Rcc.Bdcr.GetLserdy() {
				rtcPredivA = 127
				rtcPredivS = 255
				hal.RtcSourceFrequencyHz = 32768
				rtcReady = true
				return "LSE", nil
			}
		case 2: // LSI
			if rcc.Rcc.Csr.GetLsirdy() {
				rtcPredivA = 127
				rtcPredivS = 249
				hal.RtcSourceFrequencyHz = 32000
				rtcReady = true
				return "LSI", nil
			}
		}
	}

	// RTCSRC can only be changed when unset or after a backup domain reset.
	if rcc.Rcc.Bdcr.GetRtcsrc() != 0 {
		rcc.Rcc.Bdcr.SetVswrst(true)
		cortexm.DSB()
		rcc.Rcc.Bdcr.SetVswrst(false)
		cortexm.DSB()
	}

	// Prefer the board's 32.768 kHz LSE crystal.
	rcc.Rcc.Bdcr.SetLsebyp(false)
	rcc.Rcc.Bdcr.SetLsedrv(1)
	rcc.Rcc.Bdcr.SetLseon(true)

	deadline := time.Now().Add(500 * time.Millisecond)
	for !rcc.Rcc.Bdcr.GetLserdy() {
		if time.Now().After(deadline) {
			break
		}
		time.Sleep(time.Millisecond)
	}

	if rcc.Rcc.Bdcr.GetLserdy() {
		rcc.Rcc.Bdcr.SetRtcsrc(1) // LSE
		rcc.Rcc.Bdcr.SetRtcen(true)
		rtcPredivA = 127
		rtcPredivS = 255
		hal.RtcSourceFrequencyHz = 32768
		rtcReady = true
		return "LSE", nil
	}

	// Fall back to the internal 32 kHz LSI oscillator.
	rcc.Rcc.Bdcr.SetLseon(false)
	rcc.Rcc.Csr.SetLsion(true)
	deadline = time.Now().Add(100 * time.Millisecond)
	for !rcc.Rcc.Csr.GetLsirdy() {
		if time.Now().After(deadline) {
			return "", errors.New("rtc: LSE and LSI failed to start")
		}
		time.Sleep(time.Millisecond)
	}

	rcc.Rcc.Bdcr.SetRtcsrc(2) // LSI
	rcc.Rcc.Bdcr.SetRtcen(true)
	rtcPredivA = 127
	rtcPredivS = 249
	hal.RtcSourceFrequencyHz = 32000
	rtcReady = true
	return "LSI", nil
}

func unlockBackupDomain() error {
	pwr.Pwr.Cr1.SetDbp(true)
	deadline := time.Now().Add(10 * time.Millisecond)
	for !pwr.Pwr.Cr1.GetDbp() {
		if time.Now().After(deadline) {
			return errors.New("rtc: failed to unlock backup domain")
		}
		time.Sleep(time.Millisecond)
	}
	return nil
}

// setHardwareRTC programs the STM32H747 RTC calendar registers with t (UTC).
func setHardwareRTC(t time.Time) error {
	if !rtcReady {
		return errors.New("rtc: not initialized")
	}
	if err := unlockBackupDomain(); err != nil {
		return err
	}

	t = t.UTC()
	year, month, day := t.Date()
	hour, min, sec := t.Clock()
	yr := year - 2000
	if yr < 0 || yr > 99 {
		return errors.New("rtc: year out of 2000..2099 range")
	}

	// STM32 WDU encoding: 1 = Monday .. 7 = Sunday.
	wdu := uint32(t.Weekday())
	if wdu == 0 {
		wdu = 7
	}

	// Disable RTC register write protection (RM0399).
	rtc.Rtc.Rtcwpr.Store(0xCA)
	rtc.Rtc.Rtcwpr.Store(0x53)

	// Enter initialization mode.
	rtc.Rtc.Rtcisr.SetInit(true)
	deadline := time.Now().Add(100 * time.Millisecond)
	for !rtc.Rtc.Rtcisr.GetInitf() {
		if time.Now().After(deadline) {
			rtc.Rtc.Rtcisr.SetInit(false)
			rtc.Rtc.Rtcwpr.Store(0xFF)
			return errors.New("rtc: timeout entering init mode")
		}
		time.Sleep(time.Millisecond)
	}

	// RM0399: program PREDIV_S first, then PREDIV_A in a second write.
	prer := (uint32(rtcPredivA) << 16) | uint32(rtcPredivS)
	rtc.Rtc.Rtcprer.Store(uint32(rtcPredivS))
	rtc.Rtc.Rtcprer.Store(prer)

	// Ensure 24-hour format (FMT = 0).
	rtc.Rtc.Rtccr.SetFmt(false)

	tr := (uint32(hour/10) << 20) | (uint32(hour%10) << 16) |
		(uint32(min/10) << 12) | (uint32(min%10) << 8) |
		(uint32(sec/10) << 4) | uint32(sec%10)
	dr := (uint32(yr/10) << 20) | (uint32(yr%10) << 16) |
		(wdu << 13) |
		(uint32(int(month)/10) << 12) | (uint32(int(month)%10) << 8) |
		(uint32(day/10) << 4) | uint32(day%10)

	rtc.Rtc.Rtctr.Store(tr)
	rtc.Rtc.Rtcdr.Store(dr)

	// Exit initialization mode and wait for shadow register synchronization.
	rtc.Rtc.Rtcisr.SetInit(false)
	if !rtc.Rtc.Rtccr.GetBypshad() {
		rtc.Rtc.Rtcisr.SetRsf(false)
		deadline = time.Now().Add(100 * time.Millisecond)
		for !rtc.Rtc.Rtcisr.GetRsf() {
			if time.Now().After(deadline) {
				rtc.Rtc.Rtcwpr.Store(0xFF)
				return errors.New("rtc: timeout waiting for RSF")
			}
			time.Sleep(time.Millisecond)
		}
	}

	rtc.Rtc.Rtcwpr.Store(0xFF)
	return nil
}

// readHardwareRTC reads the current UTC date/time from the STM32H747 RTC.
// Returns (zero, false) if the calendar has not been initialized yet.
func readHardwareRTC() (time.Time, bool) {
	if !rtcReady || !rtc.Rtc.Rtcisr.GetInits() {
		return time.Time{}, false
	}
	if !rtc.Rtc.Rtccr.GetBypshad() {
		deadline := time.Now().Add(50 * time.Millisecond)
		for !rtc.Rtc.Rtcisr.GetRsf() {
			if time.Now().After(deadline) {
				return time.Time{}, false
			}
			time.Sleep(time.Millisecond)
		}
	}

	// Reading TR locks shadow registers until DR is read, ensuring consistency.
	tr := rtc.Rtc.Rtctr.Load()
	dr := rtc.Rtc.Rtcdr.Load()

	hour := int(((tr>>20)&0x3)*10 + ((tr >> 16) & 0xf))
	min := int(((tr>>12)&0x7)*10 + ((tr >> 8) & 0xf))
	sec := int(((tr>>4)&0x7)*10 + (tr & 0xf))

	year := 2000 + int(((dr>>20)&0xf)*10+((dr>>16)&0xf))
	month := int(((dr>>12)&0x1)*10 + ((dr >> 8) & 0xf))
	day := int(((dr>>4)&0x3)*10 + (dr & 0xf))
	if month < 1 || month > 12 || day < 1 || day > 31 {
		return time.Time{}, false
	}

	return time.Date(year, time.Month(month), day, hour, min, sec, 0, time.UTC), true
}
