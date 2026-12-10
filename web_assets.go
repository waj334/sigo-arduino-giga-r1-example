package main

import (
	_ "embed"
	"net/http"
)

// Web assets are embedded in the image's QSPI flash section and served directly
// from their flash-backed byte slices.
//
//sigo:section .qspi_flash
//go:embed web/index.html
var webIndex []byte

//sigo:section .qspi_flash
//go:embed web/style.css
var webCSS []byte

//sigo:section .qspi_flash
//go:embed web/app.js
var webJS []byte

func writeWebAsset(w http.ResponseWriter, contentType string, data []byte) {
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Cache-Control", "no-cache")
	_, _ = w.Write(data)
}
