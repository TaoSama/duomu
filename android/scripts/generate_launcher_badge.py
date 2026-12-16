#!/usr/bin/env python3
"""Generate Duomu Android launcher and notification icon PNG assets.

Both the Android native app and Chrome PWA share the dark base (#111317) with a
white five-piece geometric paw and coral-red (#E35D42) upper-right toe. To keep
the two icons visually distinct on the same home screen, the Android launcher
adds a coral-red circular phone badge at the lower right separated by a #111317
isolation gap, while the PWA and Android notification large icon remain plain.

Targets:
- ``plain``: 192x192 rounded-square plain icon (``mipmap-nodpi/ic_collie.png``)
  used for notification large icons and live cards.
- ``badge`` (default): 192x192 rounded-square badged icon
  (``mipmap-nodpi/ic_collie_badge.png``) kept as the pre-API-26 fallback.
- ``foreground``: 432x432 transparent 108dp adaptive-icon foreground
  (``mipmap-xxxhdpi/ic_collie_badge_foreground.png``) paired with
  ``@color/ic_collie_badge_bg`` (#111317). All artwork stays within the 66dp
  safe circle (outermost badge gap radius 31.9dp <= 33.0dp).
- ``both``: generate ``badge`` and ``foreground``.
- ``all``: generate ``plain``, ``badge``, and ``foreground``.

Run with Pillow available, e.g.::

    uv run --with Pillow python scripts/generate_launcher_badge.py --target all
"""

from __future__ import annotations

import argparse
import math
from pathlib import Path

from PIL import Image, ImageDraw

BG_DARK = (17, 19, 23, 255)      # #111317
FG_WHITE = (255, 255, 255, 255)  # #FFFFFF
ACCENT = (227, 93, 66, 255)      # #E35D42

BASE_SIZE = 192
ADAPTIVE_FOREGROUND_SIZE = 432  # 108dp at xxxhdpi (4x)
SUPERSAMPLE = 8
BEZIER_STEPS = 48

# Canonical 64x64 paw optical center.
PAW_OPTICAL_CX = 32.0
PAW_OPTICAL_CY = 31.46

# Four tilted oval toes in 64x64 canonical space: (cx, cy, rx, ry, deg, is_accent).
TOES = (
    (14.4, 27.4, 4.7, 6.2, -22.0, False),
    (25.6, 17.8, 4.9, 6.5, -8.0, False),
    (38.4, 17.8, 4.9, 6.5, 8.0, True),
    (49.6, 27.4, 4.7, 6.2, 22.0, False),
)

# Main pad cubic Bezier segments in 64x64 canonical space: (p0, p1, p2, p3).
PAD_SEGMENTS = (
    ((32.0, 30.8), (39.4, 30.8), (46.4, 36.8), (46.4, 43.8)),
    ((46.4, 43.8), (46.4, 48.6), (42.8, 51.6), (38.4, 51.6)),
    ((38.4, 51.6), (35.8, 51.6), (34.0, 50.2), (32.0, 50.2)),
    ((32.0, 50.2), (30.0, 50.2), (28.2, 51.6), (25.6, 51.6)),
    ((25.6, 51.6), (21.2, 51.6), (17.6, 48.6), (17.6, 43.8)),
    ((17.6, 43.8), (17.6, 36.8), (24.6, 30.8), (32.0, 30.8)),
)


def _sample_cubic(
    p0: tuple[float, float],
    p1: tuple[float, float],
    p2: tuple[float, float],
    p3: tuple[float, float],
    steps: int = BEZIER_STEPS,
) -> list[tuple[float, float]]:
    pts: list[tuple[float, float]] = []
    for i in range(steps):
        t = i / steps
        mt = 1.0 - t
        x = mt**3 * p0[0] + 3 * mt**2 * t * p1[0] + 3 * mt * t**2 * p2[0] + t**3 * p3[0]
        y = mt**3 * p0[1] + 3 * mt**2 * t * p1[1] + 3 * mt * t**2 * p2[1] + t**3 * p3[1]
        pts.append((x, y))
    return pts


def _oval_polygon(
    cx: float, cy: float, rx: float, ry: float, deg: float
) -> list[tuple[float, float]]:
    k = 0.55228475
    segs = (
        ((0.0, -ry), (rx * k, -ry), (rx, -ry * k), (rx, 0.0)),
        ((rx, 0.0), (rx, ry * k), (rx * k, ry), (0.0, ry)),
        ((0.0, ry), (-rx * k, ry), (-rx, ry * k), (-rx, 0.0)),
        ((-rx, 0.0), (-rx, -ry * k), (-rx * k, -ry), (0.0, -ry)),
    )
    rad = math.radians(deg)
    ca, sa = math.cos(rad), math.sin(rad)

    def xform(pt: tuple[float, float]) -> tuple[float, float]:
        return (cx + pt[0] * ca - pt[1] * sa, cy + pt[0] * sa + pt[1] * ca)

    pts: list[tuple[float, float]] = []
    for p0, p1, p2, p3 in segs:
        pts.extend(_sample_cubic(xform(p0), xform(p1), xform(p2), xform(p3)))
    return pts


def _draw_paw(
    draw: ImageDraw.ImageDraw,
    *,
    scale: float,
    ox: float,
    oy: float,
    unit: float,
    fg: tuple[int, int, int, int] = FG_WHITE,
    accent: tuple[int, int, int, int] = ACCENT,
) -> None:
    def map_pt(pt: tuple[float, float]) -> tuple[float, float]:
        return ((ox + pt[0] * scale) * unit, (oy + pt[1] * scale) * unit)

    for cx, cy, rx, ry, deg, is_accent in TOES:
        poly = _oval_polygon(
            (ox + cx * scale) * unit,
            (oy + cy * scale) * unit,
            rx * scale * unit,
            ry * scale * unit,
            deg,
        )
        draw.polygon(poly, fill=accent if is_accent else fg)

    pad_pts: list[tuple[float, float]] = []
    for p0, p1, p2, p3 in PAD_SEGMENTS:
        pad_pts.extend(_sample_cubic(map_pt(p0), map_pt(p1), map_pt(p2), map_pt(p3)))
    draw.polygon(pad_pts, fill=fg)


def _draw_phone_badge(
    draw: ImageDraw.ImageDraw,
    *,
    cx: float,
    cy: float,
    gap_r: float,
    disc_r: float,
    body: tuple[float, float, float, float, float],
    screen: tuple[float, float, float, float, float],
    unit: float,
) -> None:
    def circle(r: float, fill: tuple[int, int, int, int]) -> None:
        draw.ellipse(
            ((cx - r) * unit, (cy - r) * unit, (cx + r) * unit, (cy + r) * unit),
            fill=fill,
        )

    def rrect(spec: tuple[float, float, float, float, float], fill: tuple[int, int, int, int]) -> None:
        x, y, w, h, rx = spec
        draw.rounded_rectangle(
            (x * unit, y * unit, (x + w) * unit, (y + h) * unit),
            radius=rx * unit,
            fill=fill,
        )

    circle(gap_r, BG_DARK)
    circle(disc_r, ACCENT)
    rrect(body, FG_WHITE)
    rrect(screen, ACCENT)


def build_plain_icon(size: int, *, rounded: bool = True) -> Image.Image:
    """Render the plain dark-plate paw icon in 64x64 canonical space."""
    hi = size * SUPERSAMPLE
    unit = hi / 64.0
    canvas = Image.new("RGBA", (hi, hi), (0, 0, 0, 0) if rounded else BG_DARK)
    draw = ImageDraw.Draw(canvas)
    if rounded:
        draw.rounded_rectangle((0, 0, hi, hi), radius=14.0 * unit, fill=BG_DARK)
    scale = 0.84
    offset = 64.0 * (1.0 - scale) / 2.0
    _draw_paw(draw, scale=scale, ox=offset, oy=offset, unit=unit)
    out = canvas.resize((size, size), Image.LANCZOS)
    return out if rounded else out.convert("RGB")


def build_legacy_badge(size: int) -> Image.Image:
    """Render the legacy 64x64 rounded-plate icon with the lower-right phone badge."""
    hi = size * SUPERSAMPLE
    unit = hi / 64.0
    canvas = Image.new("RGBA", (hi, hi), (0, 0, 0, 0))
    draw = ImageDraw.Draw(canvas)
    draw.rounded_rectangle((0, 0, hi, hi), radius=14.0 * unit, fill=BG_DARK)
    scale = 0.78
    ox = 29.2 - PAW_OPTICAL_CX * scale
    oy = 28.8 - PAW_OPTICAL_CY * scale
    _draw_paw(draw, scale=scale, ox=ox, oy=oy, unit=unit)
    _draw_phone_badge(
        draw,
        cx=46.20,
        cy=46.20,
        gap_r=8.60,
        disc_r=7.00,
        body=(43.33, 41.79, 5.74, 8.82, 1.40),
        screen=(44.59, 43.11, 3.21, 4.76, 0.56),
        unit=unit,
    )
    return canvas.resize((size, size), Image.LANCZOS)


def build_adaptive_foreground(size: int) -> Image.Image:
    """Render the transparent 108dp adaptive foreground (all art <= 31.9dp from center)."""
    hi = size * SUPERSAMPLE
    unit = hi / 108.0
    canvas = Image.new("RGBA", (hi, hi), (0, 0, 0, 0))
    draw = ImageDraw.Draw(canvas)
    scale = 1.10
    ox = 51.0 - PAW_OPTICAL_CX * scale
    oy = 50.5 - PAW_OPTICAL_CY * scale
    _draw_paw(draw, scale=scale, ox=ox, oy=oy, unit=unit)
    _draw_phone_badge(
        draw,
        cx=70.00,
        cy=70.00,
        gap_r=9.30,
        disc_r=7.50,
        body=(66.92, 65.28, 6.15, 9.45, 1.50),
        screen=(68.28, 66.69, 3.44, 5.10, 0.60),
        unit=unit,
    )
    return canvas.resize((size, size), Image.LANCZOS)


def default_plain_output() -> Path:
    return Path(__file__).resolve().parent.parent / "app/src/main/res/mipmap-nodpi/ic_collie.png"


def default_output() -> Path:
    return Path(__file__).resolve().parent.parent / "app/src/main/res/mipmap-nodpi/ic_collie_badge.png"


def default_foreground_output() -> Path:
    return (
        Path(__file__).resolve().parent.parent
        / "app/src/main/res/mipmap-xxxhdpi/ic_collie_badge_foreground.png"
    )


def parse_args() -> argparse.Namespace:
    parser = argparse.ArgumentParser(
        description="Generate Duomu Android plain, badged, and adaptive-foreground launcher PNGs.",
    )
    parser.add_argument(
        "--plain-output",
        type=Path,
        default=default_plain_output(),
        help="Plain notification/card icon PNG path (default: mipmap-nodpi/ic_collie.png).",
    )
    parser.add_argument(
        "--output",
        type=Path,
        default=default_output(),
        help="Legacy badged icon PNG path (default: mipmap-nodpi/ic_collie_badge.png).",
    )
    parser.add_argument(
        "--foreground-output",
        type=Path,
        default=default_foreground_output(),
        help="Adaptive foreground PNG path (default: mipmap-xxxhdpi/ic_collie_badge_foreground.png).",
    )
    parser.add_argument(
        "--size",
        type=int,
        default=BASE_SIZE,
        help=f"Output size for plain and legacy badged PNGs (default: {BASE_SIZE}).",
    )
    parser.add_argument(
        "--foreground-size",
        type=int,
        default=ADAPTIVE_FOREGROUND_SIZE,
        help=f"Adaptive foreground canvas size in pixels (default: {ADAPTIVE_FOREGROUND_SIZE} = 108dp at xxxhdpi).",
    )
    parser.add_argument(
        "--target",
        choices=("plain", "badge", "foreground", "both", "all"),
        default="badge",
        help="Which asset(s) to generate (default: badge).",
    )
    return parser.parse_args()


def main() -> None:
    args = parse_args()

    if args.target in ("plain", "all"):
        plain = build_plain_icon(args.size, rounded=True)
        args.plain_output.parent.mkdir(parents=True, exist_ok=True)
        plain.save(args.plain_output)
        print(f"wrote {args.plain_output} ({plain.size[0]}x{plain.size[1]})")

    if args.target in ("badge", "both", "all"):
        badged = build_legacy_badge(args.size)
        args.output.parent.mkdir(parents=True, exist_ok=True)
        badged.save(args.output)
        print(f"wrote {args.output} ({badged.size[0]}x{badged.size[1]})")

    if args.target in ("foreground", "both", "all"):
        foreground = build_adaptive_foreground(args.foreground_size)
        args.foreground_output.parent.mkdir(parents=True, exist_ok=True)
        foreground.save(args.foreground_output)
        print(f"wrote {args.foreground_output} ({foreground.size[0]}x{foreground.size[1]})")


if __name__ == "__main__":
    main()
