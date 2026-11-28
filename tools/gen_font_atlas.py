#!/usr/bin/env python3
"""Render a monospace TrueType font into a glyph atlas PNG.

The atlas is a grid of fixed-size cells holding the printable ASCII range
(0x20-0x7E), 16 cells per row, in code point order. Glyphs are drawn in white
and their antialiased coverage is stored in the alpha channel, so the image
can be embedded with `//sigo:asset ... format:a8` and blended by DMA2D using
an arbitrary foreground color.

Usage: gen_font_atlas.py FONT.ttf OUT.png [--size PX] [--cell WxH]
"""

import argparse

from PIL import Image, ImageDraw, ImageFont

FIRST = 0x20
LAST = 0x7E
COLUMNS = 16


def main():
    p = argparse.ArgumentParser()
    p.add_argument("font")
    p.add_argument("out")
    p.add_argument("--size", type=int, default=13, help="font size in pixels")
    p.add_argument("--cell", default="8x16", help="cell size WxH in pixels")
    args = p.parse_args()

    cw, ch = (int(v) for v in args.cell.split("x"))
    font = ImageFont.truetype(args.font, args.size)

    count = LAST - FIRST + 1
    rows = (count + COLUMNS - 1) // COLUMNS

    # Vertically center the font's line box inside the cell.
    ascent, descent = font.getmetrics()
    baseline = (ch - (ascent + descent)) // 2 + ascent

    coverage = Image.new("L", (COLUMNS * cw, rows * ch), 0)
    draw = ImageDraw.Draw(coverage)
    for i in range(count):
        c = chr(FIRST + i)
        x = (i % COLUMNS) * cw
        y = (i // COLUMNS) * ch
        # Center the advance inside the cell, then clip to it so no glyph
        # bleeds into its neighbours.
        adv = font.getlength(c)
        cell = Image.new("L", (cw, ch), 0)
        ImageDraw.Draw(cell).text(((cw - adv) / 2, baseline), c, fill=255, font=font, anchor="ls")
        coverage.paste(cell, (x, y))

    atlas = Image.new("RGBA", coverage.size, (255, 255, 255, 0))
    atlas.putalpha(coverage)
    atlas.save(args.out, optimize=True)


if __name__ == "__main__":
    main()
