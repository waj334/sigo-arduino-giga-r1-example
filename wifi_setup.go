package main

import (
	"context"
	"fmt"
	"sync"
	"unsafe"

	"github.com/waj334/sigo-arduino-giga-r1-example/graphics"
	coredisplay "pkg.si-go.dev/drivers/core/display"
	"pkg.si-go.dev/drivers/cypress/cyw4343w/wifi"
)

// Wi-Fi setup: when there is no saved network, or the saved one cannot be
// joined, the screen lists the networks found by the scan. Tapping one with
// a password opens an on-screen keyboard; tapping JOIN joins it, and once
// joined the network is saved to the QSPI flash (see settings.go) and joined
// at every startup.
//
// The poll goroutine owns the screens: it draws them in renderFrame and
// handles touches in handleWiFiSetupTouch. The state machine goroutine runs
// runWiFiSetup, which receives the user's choices as setupRequests and
// reports progress through the fields under wifiSetup.mu.

type setupScreen uint8

const (
	screenNetworks setupScreen = iota
	screenPassword
)

type setupAction uint8

const (
	actNetwork setupAction = iota + 1 // arg: index into networks
	actPrevPage
	actNextPage
	actRescan
	actChar // arg: the character
	actCaps
	actSymbols
	actSpace
	actDelete
	actShow
	actCancel
	actJoin
)

type setupButton struct {
	rect    coredisplay.Rect
	act     setupAction
	arg     int
	label   string
	enabled bool
	on      bool // a toggle that is on (CAPS, SHOW)
}

// setupNetwork is one network on the list: the strongest access point seen
// for an SSID.
type setupNetwork struct {
	SSID     string
	Security wifi.Security
	RSSI     int16
}

// usable reports whether the board can join the network: open, or with a
// WPA/WPA2/WPA3 personal passphrase. WEP and enterprise networks are listed
// but disabled.
func (n setupNetwork) usable() bool {
	return n.Security == wifi.SecurityOpen || n.Security.IsPSK()
}

// setupRequest is the user's choice, sent to runWiFiSetup: rescan, or join
// network with passphrase.
type setupRequest struct {
	rescan     bool
	network    setupNetwork
	passphrase string
}

var wifiSetup struct {
	// Shared with runWiFiSetup.
	mu       sync.Mutex
	active   bool
	busy     bool // scanning or joining: input is disabled
	status   string
	networks []setupNetwork
	shared   uint32 // bumped on every change above
	requests chan setupRequest

	// Owned by the poll goroutine.
	screen   setupScreen
	page     int
	selected setupNetwork
	pass     [maxPassLen]byte
	passLen  int
	caps     bool
	symbols  bool
	show     bool
	local    uint32 // bumped on every change above
	pressed  int    // index of the button under the finger, or -1
	touching bool
	lastX    int
	lastY    int
	buttons  [64]setupButton
	nButtons int
	layer    *graphics.AlphaLayer
	drawn    [2]uint32 // shared and local versions the layer shows
}

func init() {
	wifiSetup.requests = make(chan setupRequest, 1)
	wifiSetup.pressed = -1
}

// Screen layout, in logical (landscape) pixels.
const (
	setupMargin    = 16
	setupGap       = 8
	setupTitleY    = 14
	setupStatusY   = 40
	setupRowsY     = 72
	setupRowH      = 52
	setupRowsShown = 6
	setupBarH      = 56
	setupFieldY    = 64
	setupFieldH    = 44
	setupKeysY     = 124
	setupKeyH      = 62

	setupBackground = 0x0C1420
	setupButtonBG   = 0x175C7A
	setupPressedBG  = 0x2E8FB8
	setupDisabledBG = 0x26313D
	setupToggleOnBG = 0x9A6B12
	setupJoinBG     = 0x2F6B2A
	setupFieldBG    = 0x03080F
	setupTextColor  = 0xFFF1F5FA
)

// Keyboard rows. Each byte is a key; the bottom row holds the other keys.
var (
	lettersRows = [4]string{"1234567890", "qwertyuiop", "asdfghjkl", "zxcvbnm-_."}
	capsRows    = [4]string{"1234567890", "QWERTYUIOP", "ASDFGHJKL", "ZXCVBNM-_."}
	symbolRows  = [4]string{"1234567890", "!@#$%^&*()", "~`=+[]{}\\|", ";:'\",.<>?/"}
)

// keyLabels holds every printable ASCII character, so a key's label is a
// substring of it rather than a new string.
const keyLabels = " !\"#$%&'()*+,-./0123456789:;<=>?@ABCDEFGHIJKLMNOPQRSTUVWXYZ[\\]^_`abcdefghijklmnopqrstuvwxyz{|}~"

func keyLabel(c byte) string {
	i := int(c - ' ')
	return keyLabels[i : i+1]
}

// wifiSetupActive reports whether renderFrame should draw the setup screens.
func wifiSetupActive() bool {
	wifiSetup.mu.Lock()
	active := wifiSetup.active
	wifiSetup.mu.Unlock()
	return active
}

// setSetupStatus shows status on the setup screen and enables or disables
// input.
func setSetupStatus(busy bool, status string) {
	wifiSetup.mu.Lock()
	wifiSetup.busy = busy
	wifiSetup.status = status
	wifiSetup.shared++
	wifiSetup.mu.Unlock()
}

// setSetupNetworks lists results, one entry per SSID, strongest first.
// Hidden networks are left out: they cannot be picked by name.
func setSetupNetworks(results []wifi.ScanResult) {
	networks := make([]setupNetwork, 0, len(results))
	for _, r := range results {
		if r.SSID == "" {
			continue
		}
		found := false
		for i := range networks {
			if networks[i].SSID == r.SSID {
				if r.RSSI > networks[i].RSSI {
					networks[i] = setupNetwork{SSID: r.SSID, Security: r.Security, RSSI: r.RSSI}
				}
				found = true
				break
			}
		}
		if !found {
			networks = append(networks, setupNetwork{SSID: r.SSID, Security: r.Security, RSSI: r.RSSI})
		}
	}
	// Insertion sort: the list is short.
	for i := 1; i < len(networks); i++ {
		for j := i; j > 0 && networks[j].RSSI > networks[j-1].RSSI; j-- {
			networks[j], networks[j-1] = networks[j-1], networks[j]
		}
	}

	wifiSetup.mu.Lock()
	wifiSetup.networks = networks
	wifiSetup.shared++
	wifiSetup.mu.Unlock()
}

// runWiFiSetup shows the setup screens, starting with status, until the
// user joins a network. It saves that network and returns with the board
// joined to it.
func runWiFiSetup(ctx context.Context, status string) error {
	setSetupNetworks(scanResults)
	setSetupStatus(false, status)
	wifiSetup.mu.Lock()
	wifiSetup.active = true
	wifiSetup.mu.Unlock()
	defer func() {
		wifiSetup.mu.Lock()
		wifiSetup.active = false
		wifiSetup.mu.Unlock()
	}()

	for {
		var req setupRequest
		select {
		case <-ctx.Done():
			return ctx.Err()
		case req = <-wifiSetup.requests:
		}

		if req.rescan {
			setSetupStatus(true, "Scanning for networks...")
			if err := stateScanNetworks(ctx); err != nil {
				setSetupStatus(false, "Scan failed: "+err.Error())
				continue
			}
			setSetupNetworks(scanResults)
			setSetupStatus(false, "Choose a network")
			continue
		}

		n := req.network
		setSetupStatus(true, fmt.Sprintf("Joining %q...", n.SSID))
		if err := joinNetwork(ctx, n.SSID, n.Security, req.passphrase); err != nil {
			setSetupStatus(false, fmt.Sprintf("Could not join %q: %v", n.SSID, err))
			continue
		}

		setSetupStatus(true, fmt.Sprintf("Joined %q. Saving...", n.SSID))
		s := wifiSettings{SSID: n.SSID, Security: n.Security, Passphrase: req.passphrase}
		if err := saveWiFiSettings(s); err != nil {
			// The board is joined; it just has to be set up again next time.
			fmt.Printf("Could not save Wi-Fi settings: %v\n", err)
		} else {
			fmt.Printf("Saved Wi-Fi network %q\n", n.SSID)
		}
		return nil
	}
}

// layoutSetup fills wifiSetup.buttons for the current screen of the w x h
// canvas. Rendering and touch handling share it, so what is drawn is what
// is hit.
func layoutSetup(w, h int, networks []setupNetwork, busy bool) {
	s := &wifiSetup
	s.nButtons = 0
	add := func(b setupButton) {
		if s.nButtons < len(s.buttons) {
			b.enabled = b.enabled && !busy
			s.buttons[s.nButtons] = b
			s.nButtons++
		}
	}

	if s.screen == screenNetworks {
		pages := max(1, (len(networks)+setupRowsShown-1)/setupRowsShown)
		s.page = min(s.page, pages-1)
		first := s.page * setupRowsShown
		for i := first; i < min(first+setupRowsShown, len(networks)); i++ {
			y := setupRowsY + (i-first)*setupRowH
			add(setupButton{
				rect:    coredisplay.Rect{X: setupMargin, Y: y, W: w - 2*setupMargin, H: setupRowH - setupGap},
				act:     actNetwork,
				arg:     i,
				label:   networks[i].SSID,
				enabled: networks[i].usable(),
			})
		}
		barY := h - setupBarH - setupMargin + setupGap
		bw := (w - 2*setupMargin - 2*setupGap) / 3
		add(setupButton{rect: coredisplay.Rect{X: setupMargin, Y: barY, W: bw, H: setupBarH - setupGap}, act: actPrevPage, label: "< PREV", enabled: s.page > 0})
		add(setupButton{rect: coredisplay.Rect{X: setupMargin + bw + setupGap, Y: barY, W: bw, H: setupBarH - setupGap}, act: actRescan, label: "RESCAN", enabled: true})
		add(setupButton{rect: coredisplay.Rect{X: setupMargin + 2*(bw+setupGap), Y: barY, W: bw, H: setupBarH - setupGap}, act: actNextPage, label: "NEXT >", enabled: s.page < pages-1})
		return
	}

	rows := &lettersRows
	if s.symbols {
		rows = &symbolRows
	} else if s.caps {
		rows = &capsRows
	}
	room := s.passLen < len(s.pass)
	for r, keys := range rows {
		kw := min(72, (w-2*setupMargin-(len(keys)-1)*setupGap)/len(keys))
		x := (w - (len(keys)*kw + (len(keys)-1)*setupGap)) / 2
		y := setupKeysY + r*setupKeyH
		for i := 0; i < len(keys); i++ {
			add(setupButton{
				rect:    coredisplay.Rect{X: x + i*(kw+setupGap), Y: y, W: kw, H: setupKeyH - setupGap},
				act:     actChar,
				arg:     int(keys[i]),
				label:   keyLabel(keys[i]),
				enabled: room,
			})
		}
	}

	// Bottom row: widths in units of a twelfth of the row.
	bottom := [...]setupButton{
		{act: actCaps, label: "CAPS", enabled: !s.symbols, on: s.caps && !s.symbols},
		{act: actSymbols, label: "#+=", enabled: true, on: s.symbols},
		{act: actSpace, label: "SPACE", enabled: room},
		{act: actDelete, label: "DEL", enabled: s.passLen > 0},
		{act: actShow, label: "SHOW", enabled: true, on: s.show},
		{act: actCancel, label: "BACK", enabled: true},
		{act: actJoin, label: "JOIN", enabled: s.passLen >= 8},
	}
	units := [...]int{2, 2, 3, 2, 2, 2, 2}
	total := 0
	for _, u := range units {
		total += u
	}
	unitW := (w - 2*setupMargin - (len(bottom)-1)*setupGap) / total
	x := setupMargin
	y := setupKeysY + len(rows)*setupKeyH
	for i, b := range bottom {
		bw := units[i] * unitW
		b.rect = coredisplay.Rect{X: x, Y: y, W: bw, H: setupKeyH - setupGap}
		add(b)
		x += bw + setupGap
	}
}

// hitSetup returns the index of the button at (x, y), or -1.
func hitSetup(x, y int) int {
	for i := 0; i < wifiSetup.nButtons; i++ {
		r := wifiSetup.buttons[i].rect
		if x >= r.X && x < r.X+r.W && y >= r.Y && y < r.Y+r.H {
			return i
		}
	}
	return -1
}

// handleWiFiSetupTouch turns touches into button taps: a button fires when
// the finger lifts inside the button it went down on. It runs on the poll
// goroutine after processTouch.
func handleWiFiSetupTouch() {
	s := &wifiSetup
	count, x, y := 0, 0, 0
	for _, p := range TouchState {
		if p.Down {
			count++
			x, y = int(p.Position.X), int(p.Position.Y)
		}
	}

	s.mu.Lock()
	networks, busy := s.networks, s.busy
	s.mu.Unlock()
	canvas := displayCanvas(0)
	layoutSetup(canvas.Width(), canvas.Height(), networks, busy)

	if count > 1 {
		// More than one finger cancels the tap.
		s.touching, s.pressed = true, -1
		return
	}
	if count == 1 {
		if !s.touching {
			s.touching = true
			s.pressed = hitSetup(x, y)
		} else if s.pressed >= 0 && hitSetup(x, y) != s.pressed {
			s.pressed = -1 // slid off the button
		}
		s.lastX, s.lastY = x, y
		return
	}
	if !s.touching {
		return
	}
	s.touching = false
	i := s.pressed
	s.pressed = -1
	if i < 0 || hitSetup(s.lastX, s.lastY) != i || !s.buttons[i].enabled {
		return
	}
	activateSetupButton(s.buttons[i], networks)
}

func activateSetupButton(b setupButton, networks []setupNetwork) {
	s := &wifiSetup
	s.local++
	switch b.act {
	case actNetwork:
		n := networks[b.arg]
		if n.Security == wifi.SecurityOpen {
			sendSetupRequest(setupRequest{network: n})
			return
		}
		s.selected = n
		s.screen = screenPassword
		s.passLen, s.caps, s.symbols, s.show = 0, false, false, false
		setSetupStatus(false, "")
	case actPrevPage:
		s.page--
	case actNextPage:
		s.page++
	case actRescan:
		s.page = 0
		sendSetupRequest(setupRequest{rescan: true})
	case actChar, actSpace:
		c := byte(b.arg)
		if b.act == actSpace {
			c = ' '
		}
		if s.passLen < len(s.pass) {
			s.pass[s.passLen] = c
			s.passLen++
		}
	case actCaps:
		s.caps = !s.caps
	case actSymbols:
		s.symbols = !s.symbols
	case actDelete:
		if s.passLen > 0 {
			s.passLen--
		}
	case actShow:
		s.show = !s.show
	case actCancel:
		s.screen = screenNetworks
		s.passLen = 0
		clear(s.pass[:])
		setSetupStatus(false, "Choose a network")
	case actJoin:
		sendSetupRequest(setupRequest{network: s.selected, passphrase: string(s.pass[:s.passLen])})
	}
}

// sendSetupRequest hands req to runWiFiSetup and disables input until it
// reports back.
func sendSetupRequest(req setupRequest) {
	select {
	case wifiSetup.requests <- req:
		setSetupStatus(true, "")
	default:
		// runWiFiSetup has not taken the previous request yet.
	}
}

// passwordText is the password field's text: the password, or one '*' per
// character while it is hidden.
var passwordText [maxPassLen]byte

// renderWiFiSetup draws the current setup screen on canvas.
func renderWiFiSetup(canvas graphics.Canvas) error {
	s := &wifiSetup
	w, h := canvas.Width(), canvas.Height()

	s.mu.Lock()
	networks, busy, status, shared := s.networks, s.busy, s.status, s.shared
	s.mu.Unlock()
	layoutSetup(w, h, networks, busy)

	if err := graphics.FillRect(canvas, 0, 0, w, h, setupBackground); err != nil {
		return err
	}
	if s.screen == screenPassword {
		if err := graphics.FillRect(canvas, setupMargin, setupFieldY, w-2*setupMargin, setupFieldH, setupFieldBG); err != nil {
			return err
		}
	}
	for i := 0; i < s.nButtons; i++ {
		b := &s.buttons[i]
		color := uint32(setupButtonBG)
		switch {
		case !b.enabled:
			color = setupDisabledBG
		case i == s.pressed:
			color = setupPressedBG
		case b.on:
			color = setupToggleOnBG
		case b.act == actJoin:
			color = setupJoinBG
		}
		if err := graphics.FillRect(canvas, b.rect.X, b.rect.Y, b.rect.W, b.rect.H, color); err != nil {
			return err
		}
	}

	// The text is drawn into an A8 layer, on the CPU from the font's RAM
	// copy, only when it changes; each frame blends the layer in one DMA2D
	// transfer.
	rect := coredisplay.Rect{W: w, H: h}
	if !s.layer.Matches(canvas, rect) {
		s.layer = graphics.NewAlphaLayer(canvas, rect)
		s.drawn = [2]uint32{^shared, 0}
	}
	if s.drawn != [2]uint32{shared, s.local} {
		drawSetupText(w, h, networks, status)
		s.drawn = [2]uint32{shared, s.local}
	}
	return s.layer.Blend(canvas, rect, setupTextColor)
}

// drawSetupText draws the current screen's text into the layer.
func drawSetupText(w, h int, networks []setupNetwork, status string) {
	s := &wifiSetup
	l := s.layer
	f := &terminalFont
	l.Clear(coredisplay.Rect{W: w, H: h})

	if s.screen == screenNetworks {
		l.DrawText(f, setupMargin, setupTitleY, "WI-FI SETUP: CHOOSE A NETWORK")
	} else {
		l.DrawText(f, setupMargin, setupTitleY, "PASSWORD FOR "+s.selected.SSID)
	}
	l.DrawText(f, setupMargin, setupStatusY, fitText(status, (w-2*setupMargin)/f.CellWidth))

	if s.screen == screenPassword {
		for i := 0; i < s.passLen; i++ {
			passwordText[i] = '*'
			if s.show {
				passwordText[i] = s.pass[i]
			}
		}
		text := ""
		if s.passLen > 0 {
			text = unsafe.String(&passwordText[0], s.passLen)
		}
		l.DrawText(f, setupMargin+12, setupFieldY+(setupFieldH-f.CellHeight)/2, text)
		// Text cursor.
		l.DrawText(f, setupMargin+12+s.passLen*f.CellWidth, setupFieldY+(setupFieldH-f.CellHeight)/2, "_")
	} else if len(networks) == 0 {
		l.DrawText(f, setupMargin, setupRowsY+16, "No networks found. Tap RESCAN to look again.")
	}

	for i := 0; i < s.nButtons; i++ {
		b := &s.buttons[i]
		r := b.rect
		ty := r.Y + (r.H-f.CellHeight)/2
		if b.act == actNetwork {
			n := networks[b.arg]
			l.DrawText(f, r.X+12, ty, fitText(n.SSID, maxSSIDLen))
			detail := fmt.Sprintf("%s  %d dBm", n.Security.String(), n.RSSI)
			if !n.usable() {
				detail = n.Security.String() + "  (not supported)"
			}
			l.DrawText(f, r.X+r.W-12-len(detail)*f.CellWidth, ty, detail)
			continue
		}
		l.DrawText(f, r.X+(r.W-len(b.label)*f.CellWidth)/2, ty, b.label)
	}
}

// fitText returns text cut to at most n characters.
func fitText(text string, n int) string {
	if len(text) > n {
		return text[:n]
	}
	return text
}
