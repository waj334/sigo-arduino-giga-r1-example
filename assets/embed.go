package assets

import (
	"asset"
	_ "embed"

	"github.com/waj334/sigo-arduino-giga-r1-example/graphics"
)

// Each image is embedded once per graphics.Rotation so it can be drawn in any
// display orientation without rotating pixels at runtime. The _rNNN variants
// are generated from the upright image by tools/rotate_image.py.

//sigo:section .qspi_flash
//sigo:asset sigo_logo.png format:argb8888
var logo asset.Asset

//sigo:section .qspi_flash
//sigo:asset sigo_logo_r90.png format:argb8888
var logoR90 asset.Asset

//sigo:section .qspi_flash
//sigo:asset sigo_logo_r180.png format:argb8888
var logoR180 asset.Asset

//sigo:section .qspi_flash
//sigo:asset sigo_logo_r270.png format:argb8888
var logoR270 asset.Asset

// Logo is the SiGo logo. sigo_logo.png itself is stored turned 90 degrees
// clockwise (the text runs top to bottom), so its 270 degree rotation is
// the upright image and the other variants shift accordingly.
var Logo = graphics.Image{logoR270, logo, logoR90, logoR180}

// The font atlas is an 8x16 antialiased glyph sheet of printable ASCII
// rendered from DejaVu Sans Mono by tools/gen_font_atlas.py. Each pixel is
// glyph coverage (alpha only), so text can be blended in any color.

//sigo:section .qspi_flash
//sigo:asset font_8x16.png format:a8
var font8x16 asset.Asset

//sigo:section .qspi_flash
//sigo:asset font_8x16_r90.png format:a8
var font8x16R90 asset.Asset

//sigo:section .qspi_flash
//sigo:asset font_8x16_r180.png format:a8
var font8x16R180 asset.Asset

//sigo:section .qspi_flash
//sigo:asset font_8x16_r270.png format:a8
var font8x16R270 asset.Asset

// Font8x16 is the glyph atlas for an 8x16 cell font.
var Font8x16 = graphics.Image{font8x16, font8x16R90, font8x16R180, font8x16R270}
