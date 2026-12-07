package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"pkg.si-go.dev/board/arduino/gigar1wifi"
	stm32h7x7 "pkg.si-go.dev/chip/arm/cortexm/platform/st/stm32h7x7/cm7"
	"pkg.si-go.dev/chip/arm/cortexm/platform/st/stm32h7x7/hal/pin"
	h7pwm "pkg.si-go.dev/chip/arm/cortexm/platform/st/stm32h7x7/hal/pwm"
	"pkg.si-go.dev/chip/arm/cortexm/platform/st/stm32h7x7/hal/timer"
	"pkg.si-go.dev/chip/core/hal"
	corepwm "pkg.si-go.dev/chip/core/hal/pwm"
)

// Arduino GIGA R1 WiFi dedicated hardware-PWM header pins (D2..D13).
// Each maps to an independent hardware timer channel without conflicting with
// TIM2 (runtime clock) or TIM5 (software PWM fallback).
const (
	PWM_D2  = gigar1wifi.D2  // PA3, TIM15_CH2
	PWM_D3  = gigar1wifi.D3  // PA2, TIM15_CH1
	PWM_D4  = gigar1wifi.D4  // PJ8, TIM8_CH1
	PWM_D5  = gigar1wifi.D5  // PA7, TIM3_CH2
	PWM_D6  = gigar1wifi.D6  // PD13, TIM4_CH2
	PWM_D7  = gigar1wifi.D7  // PB4, TIM3_CH1
	PWM_D8  = gigar1wifi.D8  // PB8, TIM16_CH1
	PWM_D9  = gigar1wifi.D9  // PB9, TIM17_CH1
	PWM_D10 = gigar1wifi.D10 // PK1, TIM1_CH1
	PWM_D11 = gigar1wifi.D11 // PJ10, TIM8_CH2
	PWM_D12 = gigar1wifi.D12 // PJ11, TIM1_CH2
	PWM_D13 = gigar1wifi.D13 // PH6, TIM12_CH1

	softPWMTimer       = timer.TIM5
	defaultSoftPWMHz   = 500
	defaultMotorPWMHz  = 25_000
	maxTrackedPWMSlots = 24
)

var errInvalidPinName = errors.New("invalid PWM pin name")

// PinPWMConfig configures hardware or software PWM on a GIGA R1 pin.
type PinPWMConfig struct {
	Frequency uint32
	Period    time.Duration
	Polarity  corepwm.Polarity
}

type pwmPinSlot struct {
	inUse      bool
	pin        pin.Pin
	isHardware bool
	hw         *h7pwm.Channel
	sw         *corepwm.SoftwareChannel[pin.Pin, timer.TIM]
}

var (
	pwmMu         sync.Mutex
	softGroup     corepwm.SoftwareGroup[pin.Pin, timer.TIM]
	softGroupInit bool
	pwmSlots      [maxTrackedPWMSlots]pwmPinSlot
)

func initPWMSubsystemLocked() error {
	if softGroupInit {
		return nil
	}
	if err := softPWMTimer.Configure(timer.Config{Enable: true}); err != nil {
		return err
	}
	// Keep software PWM IRQ below runtime clock (TIM2=1) and Wi-Fi SDIO (SDMMC1=2).
	stm32h7x7.IrqTim5.SetPriority(3)

	if err := softGroup.Configure(corepwm.SoftwareConfig[timer.TIM]{
		Timer:     softPWMTimer,
		Frequency: defaultSoftPWMHz,
	}); err != nil {
		return err
	}
	softGroupInit = true
	return nil
}

func activePWMChannelCount() uint8 {
	pwmMu.Lock()
	var n uint8
	for i := range pwmSlots {
		slot := &pwmSlots[i]
		if !slot.inUse {
			continue
		}
		if slot.isHardware && slot.hw != nil && slot.hw.Enabled() {
			n++
		} else if !slot.isHardware && slot.sw != nil && slot.sw.Enabled() {
			n++
		}
	}
	pwmMu.Unlock()
	return n
}

// DrivePWM configures or retrieves a PWM channel for p.
//
// If p supports a hardware timer output-compare alternate function on the
// STM32H747XI, DrivePWM configures zero-CPU hardware PWM via hal/pwm.
// Otherwise (for GPIO-only pins such as LEDR/PI12, LEDG/PJ13, LEDB/PE3), it
// falls back to the TIM5-scheduled core/hal/pwm.SoftwareGroup.
func DrivePWM(p pin.Pin, cfg PinPWMConfig) (ch corepwm.Channel, isHardware bool, err error) {
	if p == pin.NoPin {
		return nil, false, hal.ErrInvalidPinout
	}

	pwmMu.Lock()
	for i := range pwmSlots {
		slot := &pwmSlots[i]
		if !slot.inUse || slot.pin != p {
			continue
		}
		if slot.isHardware {
			t := slot.hw.Timer()
			if cfg.Period > 0 && t.Period() != cfg.Period {
				_ = t.SetPeriod(cfg.Period)
			} else if cfg.Frequency > 0 && t.Frequency() != cfg.Frequency {
				_ = t.SetFrequency(cfg.Frequency)
			}
			ch = slot.hw
		} else {
			if cfg.Period > 0 && softGroup.Period() != cfg.Period {
				_ = softGroup.SetPeriod(cfg.Period)
			} else if cfg.Frequency > 0 && softGroup.Frequency() != cfg.Frequency {
				_ = softGroup.SetFrequency(cfg.Frequency)
			}
			ch = slot.sw
		}
		isHardware = slot.isHardware
		pwmMu.Unlock()
		return ch, isHardware, nil
	}

	freeIdx := -1
	for i := range pwmSlots {
		if !pwmSlots[i].inUse {
			freeIdx = i
			break
		}
	}

	freq := cfg.Frequency
	if freq == 0 && cfg.Period == 0 {
		freq = defaultMotorPWMHz
	}

	hwCh, hwErr := h7pwm.ConfigurePin(p, h7pwm.PinConfig{
		Frequency: freq,
		Period:    cfg.Period,
		Polarity:  cfg.Polarity,
	})
	if hwErr == nil {
		if freeIdx >= 0 {
			pwmSlots[freeIdx] = pwmPinSlot{
				inUse:      true,
				pin:        p,
				isHardware: true,
				hw:         hwCh,
			}
		}
		pwmMu.Unlock()
		return hwCh, true, nil
	}
	if hwErr != hal.ErrInvalidPinout {
		pwmMu.Unlock()
		return nil, false, hwErr
	}

	// Pin has no hardware timer output compare route; use TIM5 software PWM.
	if err := initPWMSubsystemLocked(); err != nil {
		pwmMu.Unlock()
		return nil, false, err
	}
	p.SetOutputMode(pin.PushPull)
	p.SetPullMode(pin.PullNone)
	p.SetSpeedMode(pin.LowSpeed)
	p.SetMode(pin.Output)

	swCh, swErr := softGroup.AddChannel(corepwm.SoftwareChannelConfig[pin.Pin]{
		Pin:      p,
		Polarity: cfg.Polarity,
	})
	if swErr != nil {
		pwmMu.Unlock()
		return nil, false, swErr
	}
	if freeIdx >= 0 {
		pwmSlots[freeIdx] = pwmPinSlot{
			inUse:      true,
			pin:        p,
			isHardware: false,
			sw:         swCh,
		}
	}
	pwmMu.Unlock()
	return swCh, false, nil
}

// pinNameRef decodes an Arduino GIGA R1 pin label ("D2".."D13", "LEDR",
// "LEDG", "LEDB", "PA0".."PK15") directly from JSON string bytes via
// encoding.TextUnmarshaler without allocating a string.
type pinNameRef struct {
	Pin pin.Pin
	Set bool
}

func (r *pinNameRef) UnmarshalText(text []byte) error {
	p, ok := resolvePinByName(text)
	if !ok {
		return errInvalidPinName
	}
	r.Pin = p
	r.Set = true
	return nil
}

// pwmJSONPayload is the encoding/json schema for MQTT PWM pin commands:
//
//	{"pin":"D9","duty":500,"max":1000,"freq":25000}
//	{"pin":"D3","pulse_us":1500,"freq":50}
//	{"pin":"PB8","duty":128,"max":255,"invert":true}
//	{"pin":"D9","enable":false}
type pwmJSONPayload struct {
	Pin     pinNameRef  `json:"pin"`
	FreqHz  optUint32   `json:"freq"`
	Duty    optUint32   `json:"duty"`
	Max     optUint32   `json:"max"`
	PulseUs optUint32   `json:"pulse_us"`
	Invert  optBoolFlag `json:"invert"`
	Enable  optBoolFlag `json:"enable"`
}

type pwmCommand struct {
	Pin      pin.Pin
	FreqHz   uint32
	Duty     uint32
	Max      uint32
	PulseUs  uint32
	HasPulse bool
	Polarity corepwm.Polarity
	Disable  bool
}

func parsePWMCommand(payload []byte) (pwmCommand, bool) {
	s := trimASCIIWhitespace(payload)
	if len(s) < 2 || s[0] != '{' {
		return pwmCommand{}, false
	}

	var wire pwmJSONPayload
	if err := json.UnmarshalPtr(s, &wire); err != nil || !wire.Pin.Set {
		return pwmCommand{}, false
	}

	cmd := pwmCommand{
		Pin:    wire.Pin.Pin,
		FreqHz: wire.FreqHz.Val,
	}
	if wire.Invert.Set && wire.Invert.Val {
		cmd.Polarity = corepwm.ActiveLow
	}
	if wire.Enable.Set && !wire.Enable.Val {
		cmd.Disable = true
		return cmd, true
	}
	if wire.PulseUs.Set {
		cmd.PulseUs = wire.PulseUs.Val
		cmd.HasPulse = true
		if cmd.FreqHz == 0 {
			cmd.FreqHz = 50 // Standard 50 Hz (20 ms) servo frame default
		}
		return cmd, true
	}
	if !wire.Duty.Set {
		return pwmCommand{}, false
	}
	maxVal := wire.Max.Val
	if !wire.Max.Set || maxVal == 0 {
		maxVal = 1000
	}
	cmd.Duty = wire.Duty.Val
	cmd.Max = maxVal
	return cmd, true
}

func applyPWMCommand(cmd pwmCommand) bool {
	ch, hw, err := DrivePWM(cmd.Pin, PinPWMConfig{
		Frequency: cmd.FreqHz,
		Polarity:  cmd.Polarity,
	})
	if err != nil {
		fmt.Printf("PWM pin error: %v\n", err)
		return false
	}
	if cmd.Disable {
		ch.Enable(false)
		return true
	}
	ch.Enable(true)
	if cmd.HasPulse {
		_ = ch.SetPulseWidth(time.Duration(cmd.PulseUs) * time.Microsecond)
	} else {
		_ = ch.SetDuty(cmd.Duty, cmd.Max)
	}
	mode := "soft-TIM5"
	if hw {
		mode = "hw-TIM"
	}
	fmt.Printf("PWM (%s) freq=%dHz duty=%d/%d\n", mode, ch.Frequency(), ch.Duty(), ch.Max())
	return true
}

var gpioPinTable = [11][16]pin.Pin{
	{pin.PA0, pin.PA1, pin.PA2, pin.PA3, pin.PA4, pin.PA5, pin.PA6, pin.PA7, pin.PA8, pin.PA9, pin.PA10, pin.PA11, pin.PA12, pin.PA13, pin.PA14, pin.PA15},
	{pin.PB0, pin.PB1, pin.PB2, pin.PB3, pin.PB4, pin.PB5, pin.PB6, pin.PB7, pin.PB8, pin.PB9, pin.PB10, pin.PB11, pin.PB12, pin.PB13, pin.PB14, pin.PB15},
	{pin.PC0, pin.PC1, pin.PC2, pin.PC3, pin.PC4, pin.PC5, pin.PC6, pin.PC7, pin.PC8, pin.PC9, pin.PC10, pin.PC11, pin.PC12, pin.PC13, pin.PC14, pin.PC15},
	{pin.PD0, pin.PD1, pin.PD2, pin.PD3, pin.PD4, pin.PD5, pin.PD6, pin.PD7, pin.PD8, pin.PD9, pin.PD10, pin.PD11, pin.PD12, pin.PD13, pin.PD14, pin.PD15},
	{pin.PE0, pin.PE1, pin.PE2, pin.PE3, pin.PE4, pin.PE5, pin.PE6, pin.PE7, pin.PE8, pin.PE9, pin.PE10, pin.PE11, pin.PE12, pin.PE13, pin.PE14, pin.PE15},
	{pin.PF0, pin.PF1, pin.PF2, pin.PF3, pin.PF4, pin.PF5, pin.PF6, pin.PF7, pin.PF8, pin.PF9, pin.PF10, pin.PF11, pin.PF12, pin.PF13, pin.PF14, pin.PF15},
	{pin.PG0, pin.PG1, pin.PG2, pin.PG3, pin.PG4, pin.PG5, pin.PG6, pin.PG7, pin.PG8, pin.PG9, pin.PG10, pin.PG11, pin.PG12, pin.PG13, pin.PG14, pin.PG15},
	{pin.PH0, pin.PH1, pin.PH2, pin.PH3, pin.PH4, pin.PH5, pin.PH6, pin.PH7, pin.PH8, pin.PH9, pin.PH10, pin.PH11, pin.PH12, pin.PH13, pin.PH14, pin.PH15},
	{pin.PI0, pin.PI1, pin.PI2, pin.PI3, pin.PI4, pin.PI5, pin.PI6, pin.PI7, pin.PI8, pin.PI9, pin.PI10, pin.PI11, pin.PI12, pin.PI13, pin.PI14, pin.PI15},
	{pin.PJ0, pin.PJ1, pin.PJ2, pin.PJ3, pin.PJ4, pin.PJ5, pin.PJ6, pin.PJ7, pin.PJ8, pin.PJ9, pin.PJ10, pin.PJ11, pin.PJ12, pin.PJ13, pin.PJ14, pin.PJ15},
	{pin.PK0, pin.PK1, pin.PK2, pin.PK3, pin.PK4, pin.PK5, pin.PK6, pin.PK7, pin.PK8, pin.PK9, pin.PK10, pin.PK11, pin.PK12, pin.PK13, pin.PK14, pin.PK15},
}

// resolvePinByName maps Arduino GIGA R1 labels ("D2".."D13", "LEDR", "LEDG",
// "LEDB") or STM32 port names ("PA0".."PK15") to pin.Pin with zero allocations.
func resolvePinByName(name []byte) (pin.Pin, bool) {
	name = trimASCIIWhitespace(name)
	if len(name) == 0 {
		return pin.NoPin, false
	}

	switch {
	case equalFoldASCII(name, "D2"):
		return PWM_D2, true
	case equalFoldASCII(name, "D3"):
		return PWM_D3, true
	case equalFoldASCII(name, "D4"):
		return PWM_D4, true
	case equalFoldASCII(name, "D5"):
		return PWM_D5, true
	case equalFoldASCII(name, "D6"):
		return PWM_D6, true
	case equalFoldASCII(name, "D7"):
		return PWM_D7, true
	case equalFoldASCII(name, "D8"):
		return PWM_D8, true
	case equalFoldASCII(name, "D9"):
		return PWM_D9, true
	case equalFoldASCII(name, "D10"):
		return PWM_D10, true
	case equalFoldASCII(name, "D11"):
		return PWM_D11, true
	case equalFoldASCII(name, "D12"):
		return PWM_D12, true
	case equalFoldASCII(name, "D13"):
		return PWM_D13, true
	case equalFoldASCII(name, "LEDR"):
		return LEDR, true
	case equalFoldASCII(name, "LEDG"):
		return LEDG, true
	case equalFoldASCII(name, "LEDB"):
		return LEDB, true
	}

	// STM32 port format: P<A..K><0..15>
	if len(name) >= 3 && len(name) <= 4 && (name[0] == 'P' || name[0] == 'p') {
		portChar := name[1]
		if portChar >= 'a' && portChar <= 'z' {
			portChar -= 'a' - 'A'
		}
		if portChar < 'A' || portChar > 'K' {
			return pin.NoPin, false
		}
		num := uint32(0)
		for i := 2; i < len(name); i++ {
			if name[i] < '0' || name[i] > '9' {
				return pin.NoPin, false
			}
			num = num*10 + uint32(name[i]-'0')
		}
		if num > 15 {
			return pin.NoPin, false
		}
		return gpioPinTable[portChar-'A'][num], true
	}
	return pin.NoPin, false
}
