package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"
	"time"

	"github.com/waj334/sigo-arduino-giga-r1-example/graphics"
	"github.com/waj334/sigo-arduino-giga-r1-example/provision"
	"pkg.si-go.dev/chip/core/hal"
	coredisplay "pkg.si-go.dev/drivers/core/display"
	"pkg.si-go.dev/drivers/microchip/cryptoauth/atecc608/config"
)

var provisionMode bool

type provisionView struct {
	known, busy bool
	raw         [config.Size]byte
	status      string
}

var provisionUI struct {
	mu           sync.Mutex
	view         provisionView
	pending      provision.Action
	stopping     bool
	gesture      provision.Gesture
	lastX, lastY int
	scrolling    bool
	scrollY      int
}

func provisionSnapshot() provisionView {
	provisionUI.mu.Lock()
	v := provisionUI.view
	provisionUI.mu.Unlock()
	return v
}

func detectProvisionMode() {
	provisionMode = provisionRequested
	provisionUI.view.status = "Reading secure element..."
	dev, err := openSecureElement()
	if err == nil {
		provisionUI.view.raw, err = dev.ReadConfigZone()
		provisionUI.view.known = err == nil
	}
	if err != nil {
		fmt.Printf("ATECC608A inspection: %v\n", err)
		provisionUI.view.status = "Device read failed; tap INFO to retry"
		provisionMode = true
		return
	}
	c := config.Decode(provisionUI.view.raw)
	if !c.ConfigLocked() || !c.DataLocked() {
		provisionMode = true
	}
}

func requestProvision(action provision.Action) {
	provisionUI.mu.Lock()
	if provisionUI.view.busy {
		provisionUI.mu.Unlock()
		return
	}
	provisionUI.view.busy = true
	switch action {
	case provision.Program:
		provisionUI.view.status = "Programming and verifying configuration..."
	case provision.Lock:
		provisionUI.view.status = "Checking lock request..."
	default:
		provisionUI.view.status = "Reading configuration and public keys..."
	}
	provisionUI.pending = action
	provisionUI.mu.Unlock()
}

func provisionWorker() {
	for {
		provisionUI.mu.Lock()
		stop := provisionUI.stopping
		action := provisionUI.pending
		provisionUI.pending = provision.NoAction
		provisionUI.mu.Unlock()
		if stop {
			return
		}
		if action == provision.NoAction {
			time.Sleep(2 * time.Millisecond)
			continue
		}
		reportTokenRootCA()
		dev, err := openSecureElement()
		var raw [config.Size]byte
		if err == nil {
			e := provision.Engine{Device: &provisionElement{dev: dev}, Output: os.Stdout}
			switch action {
			case provision.Program:
				err = e.Program()
			case provision.Lock:
				if !allowATECCLock {
					err = errors.New("LOCK BLOCKED: build omits atecc_lock; no lock or keygen command sent")
				} else {
					err = e.Lock()
				}
			}
			if err != nil {
				fmt.Printf("PROVISION ERROR: %v\n", err)
			}
			var readErr error
			raw, readErr = e.Inspect()
			if readErr != nil {
				fmt.Printf("INSPECT ERROR: %v\n", readErr)
				if err == nil {
					err = readErr
				}
			}
			provisionUI.mu.Lock()
			provisionUI.view.raw, provisionUI.view.known = raw, readErr == nil
			provisionUI.mu.Unlock()
		} else {
			fmt.Printf("SECURE ELEMENT ERROR: %v\n", err)
		}
		provisionUI.mu.Lock()
		if err != nil {
			provisionUI.view.status = err.Error()
		} else {
			c := config.Decode(raw)
			if c.ConfigLocked() && c.DataLocked() {
				provisionUI.view.status = "Zones locked; public keys shown below"
			} else if provision.Matches(raw) {
				provisionUI.view.status = "Configuration verified; zones remain unlocked"
			} else {
				provisionUI.view.status = "Unprovisioned: tap PROGRAM to write configuration"
			}
		}
		provisionUI.mu.Unlock()
		// Keep actions disabled until the report's final line has been sent.
		// This makes the worker the sole writer throughout each report.
		fmt.Println("PROVISION READY: swipe terminal to review full report; INFO refreshes")
		provisionUI.mu.Lock()
		provisionUI.view.busy = false
		provisionUI.mu.Unlock()
	}
}

func stopProvisionWorker() {
	provisionUI.mu.Lock()
	provisionUI.stopping = true
	provisionUI.mu.Unlock()
}

func stateProvision(ctx context.Context) error {
	fmt.Println("ATECC608A PROVISION MODE")
	fmt.Println("PROGRAM writes configuration only. LOCK is a separate 5-second hold and release.")
	fmt.Printf("Hardware locking enabled in this build: %t\n", allowATECCLock)
	if !allowATECCLock {
		fmt.Println("LOCK DISABLED: this test build cannot lock the secure element")
	}
	defer stopProvisionWorker()
	go provisionWorker()
	requestProvision(provision.Inspect)
	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		processTouch()
		if handleProvisionTouch() {
			dev, err := openSecureElement()
			if err != nil {
				return err
			}
			raw, err := dev.ReadConfigZone()
			if err != nil {
				return err
			}
			c := config.Decode(raw)
			if !c.ConfigLocked() || !c.DataLocked() {
				fmt.Println("HTTPS unavailable until both zones are locked")
				continue
			}
			provisionMode = false
			fmt.Println("Leaving provision mode; starting Wi-Fi and HTTPS")
			return configureNetworkHardware(ctx)
		}
		if err := renderFrame(); err != hal.NoError {
			return err
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// handleProvisionTouch consumes logical coordinates produced by processTouch.
// Multiple fingers cancel any armed gesture. Terminal swipes browse history.
func handleProvisionTouch() bool {
	count, x, y := 0, 0, 0
	for _, p := range TouchState {
		if p.Down {
			count++
			x, y = int(p.Position.X), int(p.Position.Y)
		}
	}
	if count > 1 {
		provisionUI.gesture.Block()
		provisionUI.scrolling = false
		return false
	}
	down := count == 1
	if down {
		provisionUI.lastX, provisionUI.lastY = x, y
		_, termH := Console.Size()
		if y >= displayCanvas(0).Height()-termH && !provisionUI.scrolling {
			provisionUI.scrolling = true
			provisionUI.scrollY = y
		}
		if provisionUI.scrolling {
			lines := (y - provisionUI.scrollY) / terminalFont.CellHeight
			if lines != 0 {
				Console.Scroll(lines)
				provisionUI.scrollY += lines * terminalFont.CellHeight
			}
			provisionUI.gesture.Cancel()
			return false
		}
	} else {
		x, y = provisionUI.lastX, provisionUI.lastY
		if provisionUI.scrolling {
			provisionUI.scrolling = false
			return false
		}
	}
	v := provisionSnapshot()
	if v.busy {
		provisionUI.gesture.Block()
		return false
	}
	action := provisionUI.gesture.Update(x, y, displayCanvas(0).Width(), down, time.Now())
	if action == provision.NoAction {
		return false
	}
	if action == provision.LockCanceled {
		fmt.Println("LOCK canceled: hold for 5 seconds and release inside the button")
		return false
	}
	if action == provision.HTTPS {
		c := config.Decode(v.raw)
		if v.known && c.ConfigLocked() && c.DataLocked() {
			return true
		}
		fmt.Println("HTTPS unavailable: secure element is not fully provisioned")
		return false
	}
	if action == provision.Program && (!v.known || v.raw[87] != config.Unlocked) {
		fmt.Println("PROGRAM refused: configuration unavailable or already locked")
		return false
	}
	Console.Scroll(-256)
	requestProvision(action)
	return false
}

var provisionHeader *graphics.AlphaLayer
var provisionHeaderView provisionView
var provisionHeaderHold = -1

func renderProvision(canvas graphics.Canvas) error {
	w, h := canvas.Width(), canvas.Height()
	v := provisionSnapshot()
	c := config.Decode(v.raw)
	_, termH := Console.Size()
	termY := h - termH
	if err := graphics.FillRect(canvas, 0, 0, w, h, 0x0C1420); err != nil {
		return err
	}
	if err := graphics.FillRect(canvas, 0, termY, w, termH, 0x03080F); err != nil {
		return err
	}
	labels := [4]string{"PROGRAM", "LOCK (hold 5s)", "INFO / KEYS", "RUN HTTPS"}
	if !allowATECCLock {
		labels[1] = "LOCK (disabled)"
	}
	enabled := [4]bool{v.known && !c.ConfigLocked(), v.known && provision.Matches(v.raw) && !c.DataLocked() && allowATECCLock, true, v.known && c.ConfigLocked() && c.DataLocked()}
	buttonW := (w - 56) / 4
	for i := 0; i < 4; i++ {
		color := uint32(0x175C7A)
		if !enabled[i] || v.busy {
			color = 0x26313D
		}
		if i == 1 && enabled[i] && !v.busy {
			color = 0x8C3329
		}
		if err := graphics.FillRect(canvas, 16+i*(buttonW+8), 72, buttonW, 48, color); err != nil {
			return err
		}
	}
	hold := int(provisionUI.gesture.Held(time.Now()) / time.Second)
	if hold > 5 {
		hold = 5
	}
	rect := coredisplay.Rect{W: w, H: termY}
	if !provisionHeader.Matches(canvas, rect) {
		provisionHeader = graphics.NewAlphaLayer(canvas, rect)
		provisionHeaderHold = -1
	}
	if v != provisionHeaderView || hold != provisionHeaderHold {
		status := v.status
		if hold > 0 {
			status = fmt.Sprintf("LOCK hold %d/5 seconds; release inside button to confirm", hold)
		}
		provisionHeader.Clear(rect)
		provisionHeader.DrawText(&terminalFont, 16, 8, "ATECC608A / PROVISIONING")
		summary := "Device unavailable; INFO retries"
		if v.known {
			summary = fmt.Sprintf("SN %s | config locked=%t | data locked=%t", provision.Hex(c.SerialNumber[:]), c.ConfigLocked(), c.DataLocked())
		}
		provisionHeader.DrawText(&terminalFont, 16, 32, summary)
		provisionHeader.DrawText(&terminalFont, 16, 52, "PROGRAM is reversible until LOCK. Private keys stay in the device.")
		for i, label := range labels {
			provisionHeader.DrawText(&terminalFont, 16+i*(buttonW+8)+(buttonW-len(label)*8)/2, 88, label)
		}
		// Status wraps across two lines rather than disappearing off-screen.
		max := (w - 32) / 8
		for line := 0; line < 2 && len(status) > 0; line++ {
			n := len(status)
			if n > max {
				n = max
			}
			provisionHeader.DrawText(&terminalFont, 16, 128+line*16, status[:n])
			status = status[n:]
		}
		provisionHeader.DrawText(&terminalFont, 16, termY-20, "Swipe terminal down: older | up: newer. INFO returns to live output.")
		provisionHeaderView, provisionHeaderHold = v, hold
	}
	if err := provisionHeader.Blend(canvas, rect, 0xFFF1F5FA); err != nil {
		return err
	}
	return Console.Draw(canvas, 0, termY)
}
