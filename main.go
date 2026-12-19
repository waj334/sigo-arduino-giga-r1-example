package main

import (
	"context"
	"crypto/tls"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"mailbox"
	"net"
	"net/backend/lwip"
	_ "net/backend/lwip/bind"
	"net/http"
	"net/sntp"
	"os"
	"strconv"
	"sync/atomic"
	"time"

	"pkg.si-go.dev/board/arduino/gigar1wifi"
	"pkg.si-go.dev/chip/arm/cortexm"
	"pkg.si-go.dev/chip/arm/cortexm/platform/st/stm32h7/hal/dma2d"
	"pkg.si-go.dev/chip/arm/cortexm/platform/st/stm32h7/hal/i2c"
	"pkg.si-go.dev/chip/arm/cortexm/platform/st/stm32h7/hal/pin"
	"pkg.si-go.dev/chip/arm/cortexm/platform/st/stm32h7/hal/rtc"
	"pkg.si-go.dev/chip/arm/cortexm/platform/st/stm32h7/hal/timer"
	"pkg.si-go.dev/chip/arm/cortexm/platform/st/stm32h7/hal/uart"
	regaxi "pkg.si-go.dev/chip/arm/cortexm/platform/st/stm32h7/reg/axi"
	_ "pkg.si-go.dev/chip/arm/cortexm/platform/st/stm32h7x7/cm7"
	stm32h7x7 "pkg.si-go.dev/chip/arm/cortexm/platform/st/stm32h7x7/cm7"
	"pkg.si-go.dev/drivers/core/primitives"
	"pkg.si-go.dev/drivers/core/primitives/color"
	"pkg.si-go.dev/drivers/cypress/cyw4343w/wifi"
	"pkg.si-go.dev/drivers/goodix/gt911"

	"github.com/waj334/sigo-arduino-giga-r1-example/wlanipc"
)

const (
	LEDR = gigar1wifi.LEDRed
	LEDB = gigar1wifi.LEDBlue
	LEDG = gigar1wifi.LEDGreen
	TIM2 = timer.TIM2

	timescale = uint64(time.Microsecond)

	// wifiCountry is the regulatory country code passed to the Wi-Fi firmware
	// (two letter ISO code, or "XX" for worldwide). Empty keeps the country
	// configured in the NVRAM image.
	wifiCountry = ""
)

type AppState uint32

const (
	AppStateInit AppState = iota
	AppStateStartPoll
	AppStateBringUpWLAN
	AppStateScanNetworks
	AppStateJoinNetwork
	AppStateWaitForIP
	AppStateSyncTime
	AppStateMakeRequest
	AppStateMQTT
	AppStateDone
	AppStateFatalError
	AppStateIdle
	AppStateProvision
)

var (
	currentAppState = AppStateInit

	// appCancel cancels the root application context. It is set once in main
	// and invoked by terminal states (currently AppStateFatalError) to unwind
	// the polling goroutine.
	appCancel context.CancelFunc
)

// The SDMMC DMA reads these blobs directly, so they must be word aligned.
//
//sigo:section .qspi_flash
//sigo:align 4
//go:embed 4343WA1.bin
var firmware []byte

//sigo:section .qspi_flash
//sigo:align 4
//go:embed 4343W1DX_CLM.bin
var clm []byte

//sigo:section .qspi_flash
//sigo:align 4
//go:embed 4343W1DX_NVRAM.bin
var nvram []byte

var (
	QSPI = gigar1wifi.Flash
	I2C4 = gigar1wifi.I2C1  // SDA1/SCL1 (I2C4)
	UART = gigar1wifi.UART0 // TX0/RX0 (USART1)

	// WifiHost is the Cortex-M7 end of the Wi-Fi driver, which runs on the
	// Cortex-M4 (see cm4/ and wlanipc/). It implements net.NetDevice.
	WifiHost wlanipc.Proxy[*stm32h7x7.Doorbell]
	wifiBell = &stm32h7x7.Doorbell{TxSemID: wlanipc.SemCM7ToCM4, RxSemID: wlanipc.SemCM4ToCM7}
	WLAN0    *lwip.NetInterface

	// scanResults holds the networks found by the scan state; the join state
	// uses it to pick the target network's security type.
	scanResults []wifi.ScanResult
	wifiLinkUp  uint32

	TouchController *gt911.GT911[*i2c.I2C, pin.Pin]
	TouchState      [10]struct {
		Position primitives.Point[uint16]
		Down     bool
	}
	TouchPoints  [10][10]gt911.TouchPoint
	TouchMailbox mailbox.Mailbox[
		[10]gt911.TouchPoint,
		mailbox.Slice[[10]gt911.TouchPoint],
	]

	ArmRedraw = false
)

func init() {
	os.Stdout = &cortexm.Semihosting

	// Configure UART
	err := UART.Configure(uart.Config{
		Enable: true,
		TX:     gigar1wifi.TX0,
		RX:     gigar1wifi.RX0,
		// FrameFormat:     uart.UsartFrame,
		Baud:            115_200,
		CharacterSize:   8,
		NumStopBits:     1,
		ReceiveEnabled:  true,
		TransmitEnabled: true,
	})

	if err != nil {
		fmt.Printf("Error configuring UART: %v\n", err)
		panic(err)
	}

	// Mirror standard output to the on-screen terminal.
	os.Stdout = newConsoleStream(UART)

	err = TIM2.Configure(timer.Config{Enable: true})
	if err != nil {
		fmt.Printf("Error configuring TIM2: %v\n", err)
		panic(err)
	}
	stm32h7x7.IrqTim2.SetPriority(1)

	// Init the touch controller mailbox
	TouchMailbox.Init(TouchPoints[:], mailbox.Coalesce)
}

func main() {
	fmt.Println("Starting...")

	// Root application context. appCancel is invoked by terminal states to
	// tear down the polling goroutine.
	var ctx context.Context
	ctx, appCancel = context.WithCancel(context.Background())

	// Drive the application state machine. Terminal states (Done, FatalError)
	// block inside processState, so this loop never spins.
	for {
		processState(ctx)
	}
}

func processTouch() {
	if TouchController.Pending() {
		if _, _, err := TouchController.HandleInterrupt(); err != nil {
			fmt.Printf("Error handling touch interrupt: %v\n", err)
		}
	}

	if points, ok := TouchMailbox.TryRecv(); ok {
		seen := uint32(0)
		for _, point := range points {
			if int(point.ID) >= len(TouchState) || !point.Valid {
				continue
			}

			//fmt.Printf("Touch [%d] X: %d Y: %d\n", point.ID, point.X, point.Y)

			// Process touch.
			// Report touches in the same orientation as the screen.
			x, y := displayRotation.PointToLogical(int(point.X), int(point.Y), DisplayWidth, DisplayHeight)
			TouchState[point.ID].Position = primitives.Point[uint16]{X: uint16(x), Y: uint16(y)}
			TouchState[point.ID].Down = true
			seen |= 1 << point.ID
		}

		// Update unseen touchpoints.
		for i := range 10 {
			if seen&(1<<i) == 0 {
				TouchState[i].Down = false
			}
		}

		if TouchState[0].Down {
			ArmRedraw = true
			//_ = renderFrame()
		} else if ArmRedraw {
			ArmRedraw = false
		}
	}
}

func configureI2C() error {
	// I2C4 is shared by the display touch controller and onboard ATECC608A.
	fmt.Println("Configuring I2C...")
	if err := I2C4.Configure(i2c.Config{
		Enabled:        true,
		SDA:            gigar1wifi.SDA1,
		SCL:            gigar1wifi.SCL1,
		ClockFrequency: 400_000,
		Timing:         0x10B81F5B,
	}); err != nil {
		fmt.Println("I2C configuration failed:", err.Error())
		return err
	}
	fmt.Println("Done configuring I2C")
	return nil
}

func configureTouchController() error {
	fmt.Println("Initializing touch controller...")
	var err error
	touchConfig := gigar1wifi.DisplayTouchConfig
	touchConfig.I2C = I2C4
	touchConfig.XResolution = DisplayWidth
	touchConfig.YResolution = DisplayHeight
	touchConfig.OnTouch = func(points []gt911.TouchPoint) {
		var p [10]gt911.TouchPoint
		copy(p[:], points)
		TouchMailbox.TrySend(p)
	}
	touchConfig.ReadInInterrupt = false
	TouchController, err = gt911.NewGT911(touchConfig)

	if err != nil {
		fmt.Println("touch controller creation failed:", err.Error())
		return err
	}

	if err := TouchController.Init(); err != nil {
		fmt.Println("touch controller init failed:", err.Error())
		return err
	}

	info, err := TouchController.ReadInfo()
	if err != nil {
		fmt.Println("touch controller read info failed:", err.Error())
		return err
	}

	fmt.Printf("Touch controller: GT%s v%d\n", info.ProductName(), info.Firmware)

	if err := TouchController.VerifyConfig(); err != nil {
		fmt.Println("touch controller configuration invalid:", err.Error())
		return err
	}

	fmt.Println("Done initializing touch controller")
	return nil
}

func configureQSPI() error {
	fmt.Println("Initializing QSPI...")
	qspiConfig := gigar1wifi.FlashConfig // quad mode, 16 MiB, pins
	qspiConfig.Enable = true
	qspiConfig.Prescaler = 2 // DIV2 = 100 Mhz on PLL2R (200 MHz)
	qspiConfig.CSHighCycles = 2
	qspiConfig.FIFOThreshold = 0
	qspiConfig.SampleShift = true
	if err := QSPI.Configure(qspiConfig); err != nil {
		fmt.Println("qspi configure failed:", err.Error())
		return err
	}

	if err := enableQuadMode(); err != nil {
		fmt.Println("qspi QE enable failed:", err.Error())
		return err
	}

	if err := QSPI.MapMemory(&qspiMapCommand); err != nil {
		fmt.Println("qspi map failed:", err.Error())
		return err
	}

	fmt.Println("Done initializing QSPI")
	return nil
}

func configureDMA2D() error {
	fmt.Println("Initializing DMA2D...")
	if err := dma2d.DMA2D.Configure(dma2d.Config{
		Interrupt: true,
		Priority:  0x10,
		// Use AXI arbitration below to prioritize display reads.
		DeadTimeEnable: false,
	}); err != nil {
		fmt.Printf("Error configuring DMA2D: %v\n", err)
		return err
	}

	// Prioritize LTDC reads over CM7 heap traffic and DMA2D drawing. Limit
	// outstanding transactions at the initiators and at the FMC switch
	// matrix target (TARG5 in RM0399) so requests arbitrate upstream.
	regaxi.Axi.Axiini6readqos.SetArqos(15)
	regaxi.Axi.Axiini2readqos.SetArqos(1)
	regaxi.Axi.Axiini2writeqos.SetAwqos(1)
	regaxi.Axi.Axiini5readqos.SetArqos(0)
	regaxi.Axi.Axiini5writeqos.SetAwqos(0)
	regaxi.Axi.Axiini2fnmod.SetReadissoverride(true)
	regaxi.Axi.Axiini2fnmod.SetWriteissoverride(true)
	regaxi.Axi.Axiini5fnmod.SetReadissoverride(true)
	regaxi.Axi.Axiini5fnmod.SetWriteissoverride(true)
	regaxi.Axi.Axitarg5fnmodissbm.SetReadissoverride(true)
	regaxi.Axi.Axitarg5fnmodissbm.SetWriteissoverride(true)
	cortexm.DSB()

	fmt.Println("Done initializing DMA2D")
	return nil
}

func configureDisplay() error {
	fmt.Println("Initializing GIGA Display...")
	if err := initializeDisplay(); err != nil {
		fmt.Printf("Error initializing display: %v\n", err)
		return err
	}
	fmt.Println("Done initializing GIGA Display")
	return nil
}

func stateInit(ctx context.Context) error {
	// Configure the status LED.
	configureLED()
	setLEDColor(color.White)

	// Initialize the STM32H747 hardware RTC (LSE with LSI fallback).
	if err := rtc.RTC.Configure(rtc.Config{}); err != nil {
		fmt.Printf("RTC init warning: %v\n", err)
	} else {
		fmt.Printf("RTC initialized (%s)\n", rtc.RTC.ClockSource().String())
		if rtcNow, err := rtc.RTC.Now(); err == nil {
			time.SetWallClock(rtcNow.UnixNano())
			fmt.Printf("Seeded system clock from RTC: %s\n", rtcNow.String())
		}
	}

	// Configure the I2C Host.
	if err := configureI2C(); err != nil {
		return err
	}

	// Configure the touch controller.
	if err := configureTouchController(); err != nil {
		return err
	}

	// Configure QSPI.
	if err := configureQSPI(); err != nil {
		return err
	}

	// Configure DMA2D.
	if err := configureDMA2D(); err != nil {
		return err
	}

	// Configure the GIGA Display module.
	if err := configureDisplay(); err != nil {
		return err
	}

	detectProvisionMode()
	if provisionMode {
		return nil
	}
	return configureNetworkHardware(ctx)
}

// configureNetworkHardware starts the Cortex-M4, which owns SDIO1 and the
// CYW4343W, and has it bring up the Wi-Fi chip. QSPI must already be
// memory-mapped: the Cortex-M4 reads the Wi-Fi firmware from there.
//
// The Cortex-M4 configures its own pins (SDIO, WL_ON, WL_HOST_WAKE, BT_ON)
// while this goroutine waits in Initialize. GPIO mode registers are shared
// by both cores, so nothing on the Cortex-M7 may reconfigure pins until
// Initialize returns.
func configureNetworkHardware(ctx context.Context) error {
	fmt.Println("Starting Cortex-M4 Wi-Fi core...")
	if err := WifiHost.Init(wifiBell, firmware, nvram, clm); err != nil {
		fmt.Printf("Error initializing Wi-Fi IPC: %v\n", err)
		return err
	}
	bootCM4()
	if err := WifiHost.Attach(ctx, wifiBell); err != nil {
		fmt.Printf("Error attaching to Cortex-M4: %v\n", err)
		return err
	}

	fmt.Println("Initializing Wi-Fi card...")
	initCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	err := WifiHost.Initialize(initCtx)
	cancel()
	if err != nil {
		fmt.Printf("Error initializing Wi-Fi card: %v\n", err)
		return err
	}
	fmt.Println("Done initializing Wi-Fi card")
	return nil
}

func stateStartPoll(ctx context.Context) {
	go func() {
		defer fmt.Println("Poll goroutine exited")
		for {
			if ctx.Err() != nil {
				return
			}

			// Frames read the flash; a settings save unmaps it.
			qspiMu.Lock()
			_ = renderFrame()
			qspiMu.Unlock()

			// Process touch events from the touch controller.
			processTouch()
			if wifiSetupActive() {
				handleWiFiSetupTouch()
			}
		}
	}()

	// The Wi-Fi driver is polled on the Cortex-M4.
}

func stateBringUpWLAN(ctx context.Context) error {
	// Start loads the CLM blob, configures the firmware (TX glomming, APSTA,
	// country, event mask) and brings the radio up.
	fmt.Println("Bringing up Wi-Fi interface...")
	if err := WifiHost.Start(ctx, wifi.StartOptions{Country: wifiCountry}); err != nil {
		fmt.Printf("Error bringing up Wi-Fi interface: %v\n", err)
		return err
	}
	fmt.Println("Done bringing up Wi-Fi interface")

	// Info also caches the MAC address the net stack reads via MACAddress.
	fw, clmVersion, mac, err := WifiHost.Info(ctx)
	if err != nil {
		fmt.Printf("Error getting Wi-Fi info: %v\n", err)
		return err
	}
	fmt.Printf("Firmware: %s\n", fw)
	fmt.Printf("CLM: %s\n", clmVersion)
	fmt.Printf("MAC: %02x:%02x:%02x:%02x:%02x:%02x\n",
		mac[0], mac[1], mac[2], mac[3], mac[4], mac[5])

	// Report link changes (association, key exchange, loss of the AP).
	// The callback runs on the proxy's dispatch goroutine and must not block
	// or call back into the proxy.
	WifiHost.SetLinkCallback(func(up bool) {
		if up {
			atomic.StoreUint32(&wifiLinkUp, 1)
		} else {
			atomic.StoreUint32(&wifiLinkUp, 0)
		}
		if up {
			fmt.Println("Wi-Fi link up")
		} else {
			fmt.Println("Wi-Fi link down")
		}
	})

	return nil
}

func stateScanNetworks(ctx context.Context) error {
	fmt.Println("Scanning for Wi-Fi networks...")
	scanCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	results, err := WifiHost.ScanNetworks(scanCtx)
	cancel()
	if err != nil {
		fmt.Printf("Error scanning for Wi-Fi networks: %v\n", err)
		return err
	}

	scanResults = results
	for _, r := range results {
		name := r.SSID
		if name == "" {
			name = "<hidden>"
		}
		fmt.Printf("%-32s %02x:%02x:%02x:%02x:%02x:%02x ch %2d %4d dBm %s\n",
			name,
			r.BSSID[0], r.BSSID[1], r.BSSID[2], r.BSSID[3], r.BSSID[4], r.BSSID[5],
			r.Channel, r.RSSI, r.Security.String())
	}
	fmt.Printf("Found %d networks\n", len(results))
	return nil
}

// stateJoinNetwork joins the network saved in the QSPI flash. If there is
// none, or it cannot be joined, the user picks one on the touch screen (see
// wifi_setup.go), which is then saved.
func stateJoinNetwork(ctx context.Context) error {
	var status string
	if saved, ok := loadWiFiSettings(); ok {
		err := joinNetwork(ctx, saved.SSID, scannedSecurity(saved.SSID, saved.Security), saved.Passphrase)
		if err == nil {
			return registerNetDevice()
		}
		status = fmt.Sprintf("Could not join saved network %q: %v", saved.SSID, err)
	} else {
		fmt.Println("No saved Wi-Fi network")
		status = "No saved network. Choose a network to join."
	}

	if err := runWiFiSetup(ctx, status); err != nil {
		return err
	}
	return registerNetDevice()
}

// scannedSecurity returns the security the strongest access point for ssid
// advertised in the last scan, or fallback if the scan did not see it.
func scannedSecurity(ssid string, fallback wifi.Security) wifi.Security {
	security := fallback
	bestRSSI := int16(-128)
	for _, r := range scanResults {
		if r.SSID == ssid && r.RSSI > bestRSSI {
			security = r.Security
			bestRSSI = r.RSSI
		}
	}
	return security
}

// joinNetwork joins ssid. It does not register the network interface.
func joinNetwork(ctx context.Context, ssid string, security wifi.Security, passphrase string) error {
	fmt.Printf("Joining network %q (%s)...\n", ssid, security.String())
	joinCtx, cancel := context.WithDeadline(ctx, time.Now().Add(30*time.Second))
	err := WifiHost.Join(joinCtx, ssid, security, []byte(passphrase))
	cancel()
	if err != nil {
		fmt.Printf("Error joining network: %v\n", err)
		return err
	}
	fmt.Printf("Joined network %q\n", ssid)

	if rssi, err := WifiHost.RSSI(ctx); err == nil {
		fmt.Printf("RSSI: %d dBm\n", rssi)
	}
	return nil
}

// registerNetDevice registers the joined Wi-Fi interface with the network
// stack. Only once the link is up and keyed: registering starts DHCP
// discovery, which fails on a link that is not up yet.
func registerNetDevice() error {
	WLAN0 = lwip.RegisterNetDevice(&WifiHost)
	fmt.Println("Registered WiFi driver as net device")
	return nil
}

func stateWaitForIP(ctx context.Context) {
	// Wait for DHCP to assign an IP address.
	fmt.Println("Waiting for IP address...")
	startColorHTTPServer()
	lastDiagnostic := time.Now()
	for {
		if err := ctx.Err(); err != nil {
			return
		}
		ip := WLAN0.IPAddress()
		if ip != [4]byte{} {
			fmt.Printf("IP: %d.%d.%d.%d\n", ip[0], ip[1], ip[2], ip[3])
			n := copy(deviceIPText[:], "IP: ")
			for i, octet := range ip {
				if i > 0 {
					deviceIPText[n] = '.'
					n++
				}
				n += copy(deviceIPText[n:], strconv.Itoa(int(octet)))
			}
			deviceIPTextLen = n
			selectedColorMode.Store(uint32(colorModeMQTT))
			break
		}
		if time.Since(lastDiagnostic) >= 5*time.Second {
			up := atomic.LoadUint32(&wifiLinkUp) != 0
			fmt.Printf("DHCP pending: link=%t ip=%d.%d.%d.%d\n", up, ip[0], ip[1], ip[2], ip[3])
			lastDiagnostic = time.Now()
		}
		time.Sleep(500 * time.Millisecond)
	}
}

func stateSyncTime(ctx context.Context) error {
	fmt.Println("Syncing wall clock via SNTP...")
	clk := sntp.NewClock(sntp.Config{
		OnSync: func(r sntp.Response) {
			if err := rtc.RTC.Set(time.Now()); err != nil {
				fmt.Printf("RTC sync warning: %v\n", err)
			}
		},
	})
	resp, err := clk.Sync()
	if err != nil {
		fmt.Printf("SNTP sync error: %v\n", err)
		return err
	}
	clk.Start()

	fmt.Printf("SNTP synced via %s (unix=%d, stratum=%d, rtt=%dms)\n",
		resp.Server, resp.UnixSec, resp.Stratum, resp.RTT.Milliseconds())
	fmt.Printf("System clock: %s (unix=%d)\n", time.Now().String(), time.Now().Unix())
	if rtcNow, err := rtc.RTC.Now(); err == nil {
		fmt.Printf("Hardware RTC: %s (unix=%d)\n", rtcNow.String(), rtcNow.Unix())
	}
	fmt.Printf("\n")
	return nil
}

func stateMakeRequest(ctx context.Context) error {
	tlsCfg, err := configureTLS()
	if err != nil {
		fmt.Printf("TLS init error: %v\n", err)
		return err
	}

	client := &http.Client{
		TLSConfig: tlsCfg,
	}

	// 1. HTTPS GET to cloudflare.com/cdn-cgi/trace (verifies GTS Root R4 chain + real-time expiry).
	fmt.Println("HTTPS GET https://cloudflare.com/cdn-cgi/trace ...")
	resp, err := client.GetURL("https://cloudflare.com/cdn-cgi/trace")
	if err != nil {
		fmt.Printf("HTTPS trace GET error: %v\n", err)
		return err
	}
	fmt.Printf("Status: %d %s\n", resp.StatusCode, resp.Status)
	_, err = io.Copy(os.Stdout, &resp.Body)
	_ = resp.Body.Close()
	if err != nil && !errors.Is(err, io.EOF) {
		fmt.Printf("Trace copy error: %v\n", err)
		return err
	}
	fmt.Printf("\n")

	// 2. HTTPS GET to example.com (verifies SSL.com ECC Root CA 2022 + real-time expiry).
	fmt.Println("HTTPS GET https://example.com ...")
	resp2, err := client.GetURL("https://example.com")
	if err != nil {
		fmt.Printf("HTTPS example.com GET error: %v\n", err)
		return err
	}
	fmt.Printf("Status: %d %s\n", resp2.StatusCode, resp2.Status)
	_, err = io.Copy(os.Stdout, &resp2.Body)
	_ = resp2.Body.Close()
	if err != nil && !errors.Is(err, io.EOF) {
		fmt.Printf("Copy error: %v\n", err)
		return err
	}
	fmt.Printf("\n\n")

	// 3. Direct tls.DialWithDialer + SetReadDeadline timeout recovery test.
	fmt.Println("Direct TLS dial to cloudflare.com:443 (session resumption + deadline test)...")
	dialer := &net.Dialer{Timeout: 15 * time.Second}
	tc, err := tls.DialWithDialer(dialer, "tcp", "cloudflare.com:443", tlsCfg)
	if err != nil {
		fmt.Printf("TLS dial error: %v\n", err)
		return err
	}
	defer tc.Close()

	cs := tc.ConnectionState()
	fmt.Printf("Connected: %s cipher=0x%04x sni=%s\n", tlsVersionName(cs.Version), cs.CipherSuite, cs.ServerName)

	// Confirm read deadline fires cleanly without corrupting the TLS session.
	_ = tc.SetReadDeadline(time.Now().Add(250 * time.Millisecond))
	var probe [64]byte
	_, err = tc.Read(probe[:])
	if !errors.Is(err, os.ErrDeadlineExceeded) {
		fmt.Printf("Expected read deadline exceeded, got: %v\n", err)
		return errors.New("tls read deadline check failed")
	}
	fmt.Println("Read deadline exceeded as expected; recovering session...")

	// Clear deadline and complete an HTTP HEAD over the same TLS session.
	_ = tc.SetReadDeadline(time.Time{})
	_ = tc.SetWriteDeadline(time.Now().Add(10 * time.Second))
	_, err = tc.Write([]byte("HEAD /cdn-cgi/trace HTTP/1.1\r\nHost: cloudflare.com\r\nConnection: close\r\n\r\n"))
	if err != nil {
		fmt.Printf("TLS write error: %v\n", err)
		return err
	}
	_ = tc.SetReadDeadline(time.Now().Add(10 * time.Second))
	n, err := tc.Read(probe[:])
	if err != nil && !errors.Is(err, io.EOF) {
		fmt.Printf("TLS post-timeout read error: %v\n", err)
		return err
	}
	// Print first status line.
	end := n
	for i := 0; i < n; i++ {
		if probe[i] == '\r' || probe[i] == '\n' {
			end = i
			break
		}
	}
	fmt.Printf("Recovered TLS response: %s\n\n", string(probe[:end]))

	fmt.Println("All HTTPS & TLS checks passed!")
	return nil
}

func stateDone(ctx context.Context) {
	setLEDColor(color.Green)
	select {}
}

func stateFatalError(ctx context.Context) {
	// Cancel the root context first so the polling goroutine (and anything
	// else selecting on ctx.Done()) unwinds before we park here. The select{}
	// below yields, giving that goroutine a chance to observe cancellation.
	if appCancel != nil {
		appCancel()
	}
	setLEDColor(color.Red)
	select {}
}

// processState runs exactly one step of the application state machine. Each
// arm computes the next state and, where applicable, an error; the single
// commit point at the bottom routes any error to AppStateFatalError. Keeping
// transitions out of the individual arms makes it impossible to accidentally
// overwrite an error transition with a success transition.
func processState(ctx context.Context) {
	var (
		next = currentAppState
		err  error
	)

	switch currentAppState {
	case AppStateIdle:
		// Do nothing.
	case AppStateInit:
		err = stateInit(ctx)
		next = AppStateStartPoll
		if provisionMode {
			next = AppStateProvision
		}
	case AppStateProvision:
		err = stateProvision(ctx)
		next = AppStateStartPoll
	case AppStateStartPoll:
		stateStartPoll(ctx)
		next = AppStateBringUpWLAN
	case AppStateBringUpWLAN:
		err = stateBringUpWLAN(ctx)
		next = AppStateScanNetworks
	case AppStateScanNetworks:
		err = stateScanNetworks(ctx)
		next = AppStateJoinNetwork
	case AppStateJoinNetwork:
		err = stateJoinNetwork(ctx)
		next = AppStateWaitForIP
	case AppStateWaitForIP:
		stateWaitForIP(ctx)
		next = AppStateSyncTime
	case AppStateSyncTime:
		err = stateSyncTime(ctx)
		next = AppStateMakeRequest
	case AppStateMakeRequest:
		err = stateMakeRequest(ctx)
		next = AppStateMQTT
	case AppStateMQTT:
		err = stateRunMQTT(ctx)
		next = AppStateDone
	case AppStateDone:
		stateDone(ctx) // never returns
		return
	case AppStateFatalError:
		stateFatalError(ctx) // never returns
		return
	default:
		fmt.Printf("Unknown app state: %d\n", currentAppState)
		currentAppState = AppStateFatalError
		return
	}

	if err != nil {
		fmt.Printf("State %d failed: %v\n", currentAppState, err)
		currentAppState = AppStateFatalError
		return
	}

	currentAppState = next
}
