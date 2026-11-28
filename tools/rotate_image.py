#!/usr/bin/env python3
"""Write clockwise-rotated copies of an image for graphics.Image variants.

For IN.png this writes IN_r90.png, IN_r180.png and IN_r270.png next to it,
rotated 90, 180 and 270 degrees clockwise. These match graphics.Rotate90,
Rotate180 and Rotate270: a pixel at (x, y) of a w x h image lands at
(h-1-y, x), (w-1-x, h-1-y) and (y, w-1-x) respectively.

Usage: rotate_image.py IN.png [IN.png ...]
"""

import os
import sys

from PIL import Image

ROTATIONS = {
    90: Image.Transpose.ROTATE_270,  # PIL's transpose names count counterclockwise
    180: Image.Transpose.ROTATE_180,
    270: Image.Transpose.ROTATE_90,
}


def main():
    if len(sys.argv) < 2:
        sys.exit(__doc__)
    for path in sys.argv[1:]:
        base, ext = os.path.splitext(path)
        with Image.open(path) as im:
            for deg, op in ROTATIONS.items():
                im.transpose(op).save(f"{base}_r{deg}{ext}", optimize=True)


if __name__ == "__main__":
    main()
