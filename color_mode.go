package main

import (
	"encoding/json"
	"net/http"
	"sync/atomic"
	"time"

	"pkg.si-go.dev/drivers/core/primitives/color"
)

type colorMode uint32

const (
	colorModeRandom colorMode = iota
	colorModeMQTT
	colorModeManual
)

var selectedColorMode atomic.Uint32

func currentColorMode() colorMode { return colorMode(selectedColorMode.Load()) }

func modeName(mode colorMode) string {
	switch mode {
	case colorModeMQTT:
		return "mqtt"
	case colorModeManual:
		return "manual"
	default:
		return "random"
	}
}

func setColorMode(mode colorMode) {
	selectedColorMode.Store(uint32(mode))
	bgMu.Lock()
	switch mode {
	case colorModeRandom:
		bgMQTTControlled = false
		fadeStarted = false
	case colorModeMQTT:
		bgMQTTControlled = true
		fadeFromColor = currentLEDColor().RGB()
		fadeToColor = fadeFromColor
		activeFadeDuration = 0
		fadeStarted = true
	case colorModeManual:
		// Keep the manually selected color until another web color is applied.
	}
	bgMu.Unlock()
}

func applyManualColor(c color.Color, led, screen bool) {
	if led {
		applyLEDPackedRGB(c.RGB())
	}
	if screen {
		bgMu.Lock()
		fadeFromColor, fadeToColor = c.RGB(), c.RGB()
		fadeStartTime, activeFadeDuration = time.Now(), 0
		fadeStarted, bgMQTTControlled = true, true
		bgMu.Unlock()
	}
}

type apiState struct {
	Mode  string      `json:"mode"`
	Color rgbHexColor `json:"color"`
}
type modeRequest struct {
	Mode string `json:"mode"`
}
type colorRequest struct {
	Color  rgbHexColor `json:"color"`
	LED    bool        `json:"led"`
	Screen bool        `json:"screen"`
}

func writeJSON(w http.ResponseWriter, value any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(value)
}

func writeAPIError(w http.ResponseWriter, status int, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write([]byte(`{"error":"` + message + `"}`))
}

func startColorHTTPServer() {
	mux := http.NewServeMux()
	// SiGo's ServeMux matches literal paths.
	register := func(method, path string, handler http.HandlerFunc) {
		mux.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) {
			if r.Method != method && !(method == "GET" && r.Method == "HEAD") {
				allow := method
				if method == "GET" {
					allow = "GET, HEAD"
				}
				w.Header().Set("Allow", allow)
				w.WriteHeader(http.StatusMethodNotAllowed)
				return
			}
			handler(w, r)
		})
	}
	index := func(w http.ResponseWriter, _ *http.Request) { writeWebAsset(w, "text/html; charset=utf-8", webIndex) }
	register("GET", "/", index)
	register("GET", "/index.html", index)
	register("GET", "/style.css", func(w http.ResponseWriter, _ *http.Request) { writeWebAsset(w, "text/css; charset=utf-8", webCSS) })
	register("GET", "/app.js", func(w http.ResponseWriter, _ *http.Request) {
		writeWebAsset(w, "text/javascript; charset=utf-8", webJS)
	})
	register("GET", "/api/state", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, apiState{modeName(currentColorMode()), rgbHexColor{Color: currentLEDColor(), Set: true}})
	})
	register("POST", "/api/mode", func(w http.ResponseWriter, r *http.Request) {
		var req modeRequest
		if json.NewDecoder(r.Body).Decode(&req) != nil {
			writeAPIError(w, http.StatusBadRequest, "invalid JSON")
			return
		}
		var mode colorMode
		switch req.Mode {
		case "random":
			mode = colorModeRandom
		case "mqtt":
			mode = colorModeMQTT
		case "manual":
			mode = colorModeManual
		default:
			writeAPIError(w, http.StatusBadRequest, "invalid mode")
			return
		}
		setColorMode(mode)
		writeJSON(w, apiState{modeName(mode), rgbHexColor{Color: currentLEDColor(), Set: true}})
	})
	register("POST", "/api/color", func(w http.ResponseWriter, r *http.Request) {
		var req colorRequest
		if json.NewDecoder(r.Body).Decode(&req) != nil || !req.Color.Set || (!req.LED && !req.Screen) {
			writeAPIError(w, http.StatusBadRequest, "provide a color and select LED or screen")
			return
		}
		setColorMode(colorModeManual)
		applyManualColor(req.Color.Color, req.LED, req.Screen)
		writeJSON(w, apiState{modeName(colorModeManual), rgbHexColor{Color: currentLEDColor(), Set: true}})
	})
	go func() {
		if err := http.ListenAndServe(":80", mux); err != nil {
			println("HTTP server:", err.Error())
		}
	}()
}
