package graphics

import (
	"asset"
	"unsafe"

	"pkg.si-go.dev/chip/arm/cortexm/platform/st/stm32h7x7/cm7/hal/dma2d"
	"pkg.si-go.dev/chip/core/hal"
	"pkg.si-go.dev/drivers/core/display"
)

func DrawAssetCentered(dst display.Surface, src asset.Asset) error {
	x := (dst.Width - int(src.Width())) / 2
	y := (dst.Height - int(src.Height())) / 2
	return DrawAsset(dst, src, x, y)
}

func DrawAsset(dst display.Surface, src asset.Asset, x, y int) error {
	if x < 0 || y < 0 {
		return display.ErrInvalidSurface
	}
	if x+int(src.Width()) > dst.Width || y+int(src.Height()) > dst.Height {
		return display.ErrInvalidSurface
	}

	dstFmt, dstBPP, err := surfaceDMA2DFormat(dst.Format)
	if err != nil {
		return err
	}

	srcFmt, srcBPP, hasAlpha, err := assetDMA2DFormat(src.Format())
	if err != nil {
		return err
	}

	w := uint16(src.Width())
	h := uint16(src.Height())

	srcData := src.Data()
	if len(srcData) == 0 {
		return asset.ErrInvalidData
	}

	srcAddr := uintptr(unsafe.Pointer(&srcData[0]))
	dstAddr := uintptr(dst.Ptr) +
		uintptr(y*dst.Stride) +
		uintptr(x*dstBPP)

	srcStridePixels := int(src.Stride()) / srcBPP
	dstStridePixels := dst.Stride / dstBPP

	srcLineOffset := uint16(srcStridePixels - int(src.Width()))
	dstLineOffset := uint16(dstStridePixels - int(src.Width()))

	dstTarget := dma2d.Target{
		Addr:       dstAddr,
		Format:     dstFmt,
		LineOffset: dstLineOffset,
	}

	if hasAlpha {
		if err := dma2d.DMA2D.Blend(
			dma2d.BlendSource{
				Addr:       srcAddr,
				Format:     srcFmt,
				LineOffset: srcLineOffset,
				AlphaMode:  dma2d.AlphaNoModify,
				Alpha:      0xFF,
			},
			dma2d.BlendSource{
				Addr:       dstAddr,
				Format:     dstFmt,
				LineOffset: dstLineOffset,
				AlphaMode:  dma2d.AlphaNoModify,
				Alpha:      0xFF,
			},
			dstTarget,
			w,
			h,
		); err != hal.NoError {
			return err
		}
		return nil
	}

	srcSource := dma2d.Source{
		Addr:       srcAddr,
		Format:     srcFmt,
		LineOffset: srcLineOffset,
	}

	if srcFmt == dstFmt {
		if err := dma2d.DMA2D.Copy(srcSource, dstTarget, w, h); err != hal.NoError {
			return err
		}
		return nil
	}

	if err := dma2d.DMA2D.Convert(srcSource, dstTarget, w, h); err != hal.NoError {
		return err
	}
	return nil
}

func surfaceDMA2DFormat(format display.PixelFormat) (dma2d.Format, int, error) {
	switch format {
	case display.RGB565:
		return dma2d.FormatRGB565, 2, nil
	case display.RGB888:
		return dma2d.FormatRGB888, 3, nil
	case display.XRGB8888, display.ARGB8888:
		return dma2d.FormatARGB8888, 4, nil
	default:
		return 0, 0, display.ErrInvalidSurface
	}
}

func assetDMA2DFormat(format asset.Format) (fmt dma2d.Format, bpp int, hasAlpha bool, err error) {
	switch format {
	case asset.FormatRGB565:
		return dma2d.FormatRGB565, 2, false, nil
	case asset.FormatRGB888:
		return dma2d.FormatRGB888, 3, false, nil
	case asset.FormatARGB8888:
		return dma2d.FormatARGB8888, 4, true, nil
	case asset.FormatARGB4444:
		return dma2d.FormatARGB4444, 2, true, nil
	case asset.FormatARGB1555:
		return dma2d.FormatARGB1555, 2, true, nil
	default:
		return 0, 0, false, asset.ErrInvalidFormat
	}
}
