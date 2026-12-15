package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"sync/atomic"
	"time"

	"pkg.si-go.dev/chip/arm/cortexm/platform/st/stm32h7/hal/pin"
	corepwm "pkg.si-go.dev/chip/core/hal/pwm"
	"pkg.si-go.dev/drivers/core/primitives/color"
)

const (
	ledPWMFrequencyHz = 500
	ledStateUnset     = uint32(0xFFFF_FFFF)
)

const upperHexDigits = "0123456789ABCDEF"

var errInvalidColorLiteral = errors.New("invalid LED color")

var (
	ledChR corepwm.Channel
	ledChG corepwm.Channel
	ledChB corepwm.Channel

	// ledBrightness scales the RGB LED output in [0..255] (default 255 = 100%).
	ledBrightness uint32 = 255

	// ledLastApplied caches (brightness<<24 | R<<16 | G<<8 | B) so per-frame
	// updates skip redundant PWM writes once a color transition settles.
	ledLastApplied uint32 = ledStateUnset

	// ledCurrentRGB stores the latest RGB888 color so standalone brightness
	// adjustments and MQTT telemetry readouts stay current.
	ledCurrentRGB uint32
)

func configureLED() {
	LEDR.SetMode(pin.Output)
	LEDB.SetMode(pin.Output)
	LEDG.SetMode(pin.Output)

	// Common-anode active-low: HIGH = off.
	LEDR.High()
	LEDG.High()
	LEDB.High()

	cfg := PinPWMConfig{
		Frequency: ledPWMFrequencyHz,
		Polarity:  corepwm.ActiveLow,
	}
	var errR, errG, errB error
	ledChR, _, errR = DrivePWM(LEDR, cfg)
	ledChG, _, errG = DrivePWM(LEDG, cfg)
	ledChB, _, errB = DrivePWM(LEDB, cfg)
	if errR != nil || errG != nil || errB != nil {
		fmt.Printf("Warning: RGB LED PWM init failed (%v/%v/%v); falling back to digital RGB\n", errR, errG, errB)
		ledChR, ledChG, ledChB = nil, nil, nil
	}
}

// setLEDColor immediately drives the onboard RGB LED to c without waiting for a
// transition ramp (used during early boot before the display loop starts).
func setLEDColor(c color.Color) {
	applyLEDPackedRGB(c.RGB())
}

// setLEDBrightness sets the global RGB LED brightness in [0..255] and
// immediately refreshes the active PWM duty cycles.
func setLEDBrightness(level uint8) {
	atomic.StoreUint32(&ledBrightness, uint32(level))
	applyLEDPackedRGB(atomic.LoadUint32(&ledCurrentRGB))
}

func currentLEDBrightness() uint8 {
	return uint8(atomic.LoadUint32(&ledBrightness) & 0xFF)
}

func currentLEDColor() color.Color {
	packed := atomic.LoadUint32(&ledCurrentRGB)
	return color.RGB(uint8(packed>>16), uint8(packed>>8), uint8(packed))
}

// applyLEDPackedRGB drives the onboard RGB LED to packed (0x00RRGGBB), scaled
// by ledBrightness and mapped through perceptual Gamma16 PWM duty cycles.
func applyLEDPackedRGB(packed uint32) {
	packed &= 0x00FF_FFFF
	atomic.StoreUint32(&ledCurrentRGB, packed)

	br := atomic.LoadUint32(&ledBrightness) & 0xFF
	key := (br << 24) | packed
	if atomic.LoadUint32(&ledLastApplied) == key {
		return
	}
	atomic.StoreUint32(&ledLastApplied, key)

	r8 := uint8(((packed >> 16) & 0xFF) * br / 255)
	g8 := uint8(((packed >> 8) & 0xFF) * br / 255)
	b8 := uint8((packed & 0xFF) * br / 255)

	if ledChR != nil && ledChG != nil && ledChB != nil {
		_ = ledChR.SetDuty(uint32(corepwm.Gamma16(r8)), 65535)
		_ = ledChG.SetDuty(uint32(corepwm.Gamma16(g8)), 65535)
		_ = ledChB.SetDuty(uint32(corepwm.Gamma16(b8)), 65535)
		return
	}

	// Digital fallback (common-anode active-low).
	LEDR.Set(r8 < 128)
	LEDG.Set(g8 < 128)
	LEDB.Set(b8 < 128)
}

// rgbHexColor implements encoding.TextAppender and encoding.TextUnmarshaler so
// encoding/json serializes "#RRGGBB" and parses hex/named colors directly into
// scratch byte slices with zero heap allocations.
type rgbHexColor struct {
	Color color.Color
	Set   bool
}

func (c rgbHexColor) AppendText(b []byte) ([]byte, error) {
	return append(b,
		'#',
		upperHexDigits[c.Color.R>>4], upperHexDigits[c.Color.R&0x0F],
		upperHexDigits[c.Color.G>>4], upperHexDigits[c.Color.G&0x0F],
		upperHexDigits[c.Color.B>>4], upperHexDigits[c.Color.B&0x0F],
	), nil
}

func (c *rgbHexColor) UnmarshalText(text []byte) error {
	parsed, ok := parseColorToken(text)
	if !ok {
		return errInvalidColorLiteral
	}
	c.Color = parsed
	c.Set = true
	return nil
}

// Value-typed optional JSON scalar wrappers avoid heap-allocating *uint8 /
// *uint32 pointers during json.UnmarshalPtr while still distinguishing omitted
// fields from explicit zero/false values.
type optUint8 struct {
	Val uint8
	Set bool
}

func (o *optUint8) UnmarshalJSON(data []byte) error {
	if err := json.UnmarshalPtr(data, &o.Val); err != nil {
		return err
	}
	o.Set = true
	return nil
}

type optUint32 struct {
	Val uint32
	Set bool
}

func (o *optUint32) UnmarshalJSON(data []byte) error {
	if err := json.UnmarshalPtr(data, &o.Val); err != nil {
		return err
	}
	o.Set = true
	return nil
}

type optBoolFlag struct {
	Val bool
	Set bool
}

func (o *optBoolFlag) UnmarshalJSON(data []byte) error {
	var b bool
	if err := json.UnmarshalPtr(data, &b); err == nil {
		o.Val = b
		o.Set = true
		return nil
	}
	var n uint32
	if err := json.UnmarshalPtr(data, &n); err != nil {
		return err
	}
	o.Val = n != 0
	o.Set = true
	return nil
}

// ledJSONPayload is the encoding/json schema for LED color, brightness, and
// transition commands:
//
//	{"color":"#RRGGBB","brightness":128,"transition_ms":300}
//	{"r":255,"g":128,"b":0,"transition_ms":250}
//	{"brightness":64}
type ledJSONPayload struct {
	Color        rgbHexColor `json:"color"`
	R            optUint8    `json:"r"`
	G            optUint8    `json:"g"`
	B            optUint8    `json:"b"`
	Brightness   optUint8    `json:"brightness"`
	TransitionMs optUint32   `json:"transition_ms"`
}

type ledCommand struct {
	Color         color.Color
	HasColor      bool
	Brightness    uint8
	HasBrightness bool
	Transition    time.Duration
	HasTransition bool
}

// parseLEDCommand decodes JSON LED objects or quoted strings via encoding/json,
// and also accepts bare "#RRGGBB" / named color tokens published on led/color.
func parseLEDCommand(payload []byte) (ledCommand, bool) {
	s := trimASCIIWhitespace(payload)
	if len(s) == 0 {
		return ledCommand{}, false
	}

	if s[0] == '{' {
		var wire ledJSONPayload
		if err := json.UnmarshalPtr(s, &wire); err != nil {
			return ledCommand{}, false
		}
		var cmd ledCommand
		if wire.Brightness.Set {
			cmd.Brightness = wire.Brightness.Val
			cmd.HasBrightness = true
		}
		if wire.TransitionMs.Set && wire.TransitionMs.Val <= 60_000 {
			cmd.Transition = time.Duration(wire.TransitionMs.Val) * time.Millisecond
			cmd.HasTransition = true
		}
		if wire.Color.Set {
			cmd.Color = wire.Color.Color
			cmd.HasColor = true
		} else if wire.R.Set && wire.G.Set && wire.B.Set {
			cmd.Color = color.RGB(wire.R.Val, wire.G.Val, wire.B.Val)
			cmd.HasColor = true
		}
		if cmd.HasColor || cmd.HasBrightness {
			return cmd, true
		}
		return ledCommand{}, false
	}

	if s[0] == '"' {
		var hc rgbHexColor
		if err := json.UnmarshalPtr(s, &hc); err == nil && hc.Set {
			return ledCommand{Color: hc.Color, HasColor: true}, true
		}
		return ledCommand{}, false
	}

	if c, ok := parseColorToken(s); ok {
		return ledCommand{Color: c, HasColor: true}, true
	}
	return ledCommand{}, false
}

func parseColorToken(s []byte) (color.Color, bool) {
	s = trimASCIIWhitespace(s)
	if len(s) == 0 {
		return color.Color{}, false
	}

	hexPart := s
	hasPrefix := false
	if hexPart[0] == '#' {
		hexPart = hexPart[1:]
		hasPrefix = true
	} else if len(hexPart) > 2 && hexPart[0] == '0' && (hexPart[1] == 'x' || hexPart[1] == 'X') {
		hexPart = hexPart[2:]
		hasPrefix = true
	}

	if len(hexPart) == 6 {
		r, ok1 := parseHexByte(hexPart[0], hexPart[1])
		g, ok2 := parseHexByte(hexPart[2], hexPart[3])
		b, ok3 := parseHexByte(hexPart[4], hexPart[5])
		if ok1 && ok2 && ok3 {
			return color.RGB(r, g, b), true
		}
	} else if hasPrefix && len(hexPart) == 3 {
		r, ok1 := parseHexNibble(hexPart[0])
		g, ok2 := parseHexNibble(hexPart[1])
		b, ok3 := parseHexNibble(hexPart[2])
		if ok1 && ok2 && ok3 {
			return color.RGB(r<<4|r, g<<4|g, b<<4|b), true
		}
	}

	switch {
	case equalFoldASCII(s, "red"):
		return color.Red, true
	case equalFoldASCII(s, "green"):
		return color.Green, true
	case equalFoldASCII(s, "blue"):
		return color.Blue, true
	case equalFoldASCII(s, "yellow"):
		return color.Yellow, true
	case equalFoldASCII(s, "cyan"):
		return color.Cyan, true
	case equalFoldASCII(s, "magenta"):
		return color.Magenta, true
	case equalFoldASCII(s, "white") || equalFoldASCII(s, "on"):
		return color.White, true
	case equalFoldASCII(s, "black") || equalFoldASCII(s, "off"):
		return color.Black, true
	case equalFoldASCII(s, "orange"):
		return color.RGB(0xFF, 0x60, 0x00), true
	case equalFoldASCII(s, "purple"):
		return color.RGB(0x80, 0x00, 0xFF), true
	case equalFoldASCII(s, "pink"):
		return color.RGB(0xFF, 0x20, 0x80), true
	default:
		return color.Color{}, false
	}
}

func trimASCIIWhitespace(b []byte) []byte {
	for len(b) > 0 && (b[0] == ' ' || b[0] == '\t' || b[0] == '\r' || b[0] == '\n') {
		b = b[1:]
	}
	for len(b) > 0 && (b[len(b)-1] == ' ' || b[len(b)-1] == '\t' || b[len(b)-1] == '\r' || b[len(b)-1] == '\n') {
		b = b[:len(b)-1]
	}
	return b
}

func parseHexNibble(c byte) (uint8, bool) {
	switch {
	case c >= '0' && c <= '9':
		return c - '0', true
	case c >= 'a' && c <= 'f':
		return c - 'a' + 10, true
	case c >= 'A' && c <= 'F':
		return c - 'A' + 10, true
	default:
		return 0, false
	}
}

func parseHexByte(hi, lo byte) (uint8, bool) {
	h, ok1 := parseHexNibble(hi)
	l, ok2 := parseHexNibble(lo)
	if !ok1 || !ok2 {
		return 0, false
	}
	return (h << 4) | l, true
}

func equalFoldASCII(b []byte, s string) bool {
	if len(b) != len(s) {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := b[i]
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		sc := s[i]
		if sc >= 'A' && sc <= 'Z' {
			sc += 'a' - 'A'
		}
		if c != sc {
			return false
		}
	}
	return true
}
