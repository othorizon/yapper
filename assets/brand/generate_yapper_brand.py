#!/usr/bin/env python3
"""Generate all Yapper (A1 golden deer) mascot, menu-bar glyph, tray, review, mobile, and brand SVG assets.

Source of truth:
  - assets/brand/yapper-logo.png (1024x1024 full-bleed square)
  - assets/logo.png              (1024x1024 macOS continuous-squircle mask)

Preserves the exact sprite-sheet geometry and manifest contracts verified by:
  - skills/blurt/recorder/macos/Tests/BlurtCoreTests/PeepTests.swift
  - tests/test_icons.py
"""
from __future__ import annotations

import json
import math
import shutil
from pathlib import Path
from PIL import Image, ImageChops, ImageDraw, ImageFilter

ROOT = Path(__file__).resolve().parent.parent.parent
YAPPER_SRC = ROOT / "assets/brand/yapper-logo.png"
YAPPER_SQUIRCLE = ROOT / "assets/logo.png"

MAC_PEEP_DIR = ROOT / "skills/blurt/recorder/macos/Sources/BlurtApp/Resources/Peep"
WEB_PEEP_DIR = ROOT / "web/packages/icons/peep"
TAURI_ICONS_DIR = ROOT / "apps/desktop/src-tauri/icons"
BRAND_PEEP_DIR = ROOT / "assets/brand/peep"
REVIEW_ASSETS_DIR = ROOT / "web/packages/review/src/assets"
SKILL_ASSETS_DIR = ROOT / "skills/blurt/assets"
DEMO_ICONS_DIR = ROOT / "crates/blurt-capture/demo/icons"
IOS_ICON = ROOT / "apps/ios/BlurtRemote/Resources/Assets.xcassets/AppIcon.appiconset/icon.png"
ANDROID_RES = ROOT / "apps/android/app/src/main/res"

# Colors sampled from assets/brand/yapper-logo.png
BG_SLATE = (90, 99, 132, 255)
FACE_CREAM = (253, 198, 82, 255)
DARK_INK = (66, 62, 53, 255)


# ---------------------------------------------------------------------------
# 1. Animated Yapper A1 Golden Deer Squircle Sprite Renderer
# ---------------------------------------------------------------------------

class YapperComposer:
    """Composes animated frames directly from assets/brand/yapper-logo.png + assets/logo.png."""

    def __init__(self) -> None:
        raw = Image.open(YAPPER_SRC).convert("RGBA")
        sq = Image.open(YAPPER_SQUIRCLE).convert("RGBA")
        self.size = 512
        self.raw = raw.resize((self.size, self.size), Image.Resampling.LANCZOS)
        self.squircle_alpha = sq.getchannel("A").resize((self.size, self.size), Image.Resampling.LANCZOS)

        # Build crisp subtle inner rim for dark/notch backdrop so the slate squircle parts cleanly from black
        eroded = self.squircle_alpha.filter(ImageFilter.MinFilter(5))
        rim_alpha = ImageChops.subtract(self.squircle_alpha, eroded)
        rim_alpha = rim_alpha.point(lambda a: int(a * 0.22))
        self.dark_rim = Image.new("RGBA", (self.size, self.size), (220, 230, 255, 0))
        self.dark_rim.putalpha(rim_alpha)

        # Extract the floating golden yap bubble (in 512px: exact bbox 401..460, 210..271; cheek ends at x=396)
        self.bubble_box = (398, 206, 464, 276)
        self.bubble_center = (431, 241)
        self.base_no_bubble = self.raw.copy()
        self.bubble_sprite = Image.new("RGBA", (self.size, self.size), (0, 0, 0, 0))

        base_px = self.base_no_bubble.load()
        bub_px = self.bubble_sprite.load()
        raw_px = self.raw.load()
        bx0, by0, bx1, by1 = self.bubble_box
        for y in range(by0, by1):
            for x in range(bx0, bx1):
                r, g, b, a = raw_px[x, y]
                # Distance from slate background (90, 99, 132)
                dist = math.sqrt((r - 90) ** 2 + (g - 99) ** 2 + (b - 132) ** 2)
                if dist > 26:
                    # Smooth anti-aliased alpha transition at bubble boundary
                    alpha = min(255, int((dist - 26) * 255 / 40))
                    bub_px[x, y] = (r, g, b, alpha)
                    base_px[x, y] = BG_SLATE

        # Extract clean mouth patch (in 512px: 274..348, 318..374) and eye patches
        self.left_eye_box = (214, 266, 248, 305)     # center (231, 285)
        self.right_eye_box = (321, 238, 349, 273)    # center (335, 255)
        self.mouth_box = (273, 317, 348, 374)        # center (310, 344)

        self.left_eye_patch = self._extract_dark_feature(self.left_eye_box)
        self.right_eye_patch = self._extract_dark_feature(self.right_eye_box)
        self.mouth_patch = self._extract_dark_feature(self.mouth_box)

    def _extract_dark_feature(self, box: tuple[int, int, int, int]) -> Image.Image:
        x0, y0, x1, y1 = box
        patch = Image.new("RGBA", (x1 - x0, y1 - y0), (0, 0, 0, 0))
        src = self.raw.load()
        dst = patch.load()
        for y in range(y0, y1):
            for x in range(x0, x1):
                r, g, b, _ = src[x, y]
                # Distance from cream face (253, 198, 82)
                dist = math.sqrt((r - 253) ** 2 + (g - 198) ** 2 + (b - 82) ** 2)
                if dist > 30:
                    alpha = min(255, int((dist - 30) * 255 / 95))
                    dst[x - x0, y - y0] = (r, g, b, alpha)
        return patch

    def _paint_face_overrides(
        self,
        img: Image.Image,
        *,
        blink: float = 0.0,
        happy_eyes: float = 0.0,
        eye_shift: tuple[float, float] = (0.0, 0.0),
        mouth_scale: float | None = None,
    ) -> None:
        draw = ImageDraw.Draw(img, "RGBA")

        # Eyes override (blink, happy curved arcs, or gaze shift)
        if blink > 0.02 or happy_eyes > 0.02 or abs(eye_shift[0]) > 0.2 or abs(eye_shift[1]) > 0.2:
            for box, patch, (cx, cy), rx, ry in [
                (self.left_eye_box, self.left_eye_patch, (231, 285), 16, 18),
                (self.right_eye_box, self.right_eye_patch, (335, 255), 13, 16),
            ]:
                # Cover original eye with face cream
                draw.ellipse((box[0] - 2, box[1] - 2, box[2] + 2, box[3] + 2), fill=FACE_CREAM)

                if happy_eyes > 0.02:
                    # Cute happy upward smiling arc (^ ^)
                    arc_w = int(rx * 1.15)
                    arc_h = int(ry * 0.85)
                    bbox = (cx - arc_w, cy - arc_h // 2, cx + arc_w, cy + arc_h)
                    draw.arc(bbox, start=195, end=345, fill=DARK_INK, width=7)
                elif blink > 0.02:
                    sy = max(0.14, 1.0 - 0.86 * blink)
                    pw, ph = patch.size
                    nh = max(3, int(round(ph * sy)))
                    scaled = patch.resize((pw, nh), Image.Resampling.LANCZOS)
                    img.alpha_composite(scaled, (box[0], int(round(cy - nh / 2))))
                else:
                    ox, oy = int(round(eye_shift[0])), int(round(eye_shift[1]))
                    img.alpha_composite(patch, (box[0] + ox, box[1] + oy))

        # Mouth override (for talking voice-level animation)
        if mouth_scale is not None:
            mx0, my0, mx1, my1 = self.mouth_box
            mcx, mcy = (mx0 + mx1) / 2.0, my0 + (my1 - my0) * 0.35
            draw.ellipse((mx0 - 3, my0 - 2, mx1 + 3, my1 + 3), fill=FACE_CREAM)
            pw, ph = self.mouth_patch.size
            sx = 0.72 + 0.34 * mouth_scale
            sy = 0.32 + 0.74 * mouth_scale
            nw = max(8, int(round(pw * sx)))
            nh = max(6, int(round(ph * sy)))
            scaled = self.mouth_patch.resize((nw, nh), Image.Resampling.LANCZOS)
            paste_x = int(round(mcx - nw / 2.0))
            paste_y = int(round(mcy - nh * 0.35))
            img.alpha_composite(scaled, (paste_x, paste_y))

    def render_frame(
        self,
        *,
        cell: int,
        square: int,
        dark: bool,
        tx: float = 0.0,
        ty: float = 0.0,
        sx: float = 1.0,
        sy: float = 1.0,
        angle: float = 0.0,
        bubble_dx: float = 0.0,
        bubble_dy: float = 0.0,
        bubble_scale: float = 1.0,
        blink: float = 0.0,
        happy_eyes: float = 0.0,
        eye_shift: tuple[float, float] = (0.0, 0.0),
        mouth_scale: float | None = None,
    ) -> Image.Image:
        # 1. Compose character + animated floating yap bubble on 512x512 canvas
        frame = self.base_no_bubble.copy()
        self._paint_face_overrides(
            frame,
            blink=blink,
            happy_eyes=happy_eyes,
            eye_shift=eye_shift,
            mouth_scale=mouth_scale,
        )

        # Transform and composite yap bubble
        bx0, by0, bx1, by1 = self.bubble_box
        bub = self.bubble_sprite.crop(self.bubble_box)
        if abs(bubble_scale - 1.0) > 1e-3:
            nw = max(4, int(round(bub.width * bubble_scale)))
            nh = max(4, int(round(bub.height * bubble_scale)))
            bub = bub.resize((nw, nh), Image.Resampling.LANCZOS)
        bcx, bcy = self.bubble_center
        px = int(round(bcx + bubble_dx - bub.width / 2.0))
        py = int(round(bcy + bubble_dy - bub.height / 2.0))
        frame.alpha_composite(bub, (px, py))

        # Apply squircle alpha mask
        frame.putalpha(self.squircle_alpha)
        if dark:
            frame = Image.alpha_composite(frame, self.dark_rim)

        # 2. Place onto target cell with scale/rotate/translate (rendered at 2x cell then downsampled for silky AA)
        hi = 2
        hi_cell = cell * hi
        hi_sq = square * hi

        target_w = max(4, int(round(hi_sq * sx)))
        target_h = max(4, int(round(hi_sq * sy)))
        scaled = frame.resize((target_w, target_h), Image.Resampling.LANCZOS)
        if abs(angle) > 0.05:
            scaled = scaled.rotate(angle, resample=Image.Resampling.BICUBIC, expand=True)

        canvas = Image.new("RGBA", (hi_cell, hi_cell), (0, 0, 0, 0))
        ox = int(round((hi_cell - scaled.width) / 2.0 + tx * hi_sq))
        oy = int(round((hi_cell - scaled.height) / 2.0 + ty * hi_sq))
        canvas.alpha_composite(scaled, (ox, oy))
        return canvas.resize((cell, cell), Image.Resampling.LANCZOS)


def clip_params(state: str, i: int, n: int, open_vals: list[float] | None = None) -> dict:
    """Animation curve parameters for each PeepState clip."""
    u = i / max(1, n)
    tau = 2.0 * math.pi

    if state == "idle":
        # Gentle breath, bobbing yap bubble, natural quick blink around frames 19..24
        breath = math.sin(u * tau)
        blink = 0.0
        if 19 <= i <= 24:
            blink = math.sin((i - 19) / 5.0 * math.pi)
        return dict(
            sx=1.0 + 0.012 * breath,
            sy=1.0 + 0.016 * breath,
            ty=-0.008 * breath,
            bubble_dy=-6.0 * math.sin(u * tau + 0.4),
            bubble_scale=1.0 + 0.03 * math.sin(u * tau + 0.4),
            blink=blink,
        )

    if state == "hello":
        # Friendly greeting bounce + playful head tilt
        env = math.sin(min(1.0, u * 1.15) * math.pi)
        hop = abs(math.sin(u * 2.0 * math.pi)) * (1.0 - u)
        tilt = math.sin(u * 2.5 * math.pi) * (1.0 - u * 0.6) * 5.0
        return dict(
            sx=1.0 - 0.03 * hop + 0.03 * (1.0 - hop) * env * 0.4,
            sy=1.0 + 0.04 * hop,
            ty=-0.06 * hop,
            angle=tilt,
            bubble_dx=10.0 * hop,
            bubble_dy=-14.0 * hop,
            bubble_scale=1.0 + 0.14 * hop,
        )

    if state == "listening":
        # Attentive forward lean and rhythmic pulse
        pulse = math.sin(u * tau)
        return dict(
            sx=1.0 + 0.022 * pulse,
            sy=1.0 + 0.022 * pulse,
            angle=2.2 + 1.4 * pulse,
            bubble_dx=4.0 * pulse,
            bubble_dy=-5.0 * pulse,
            bubble_scale=1.04 + 0.09 * pulse,
        )

    if state == "talking":
        # Voice-level driven mouth + energetic yap bubble!
        if open_vals and len(open_vals) == n:
            lo, hi = min(open_vals), max(open_vals)
            lvl = (open_vals[i] - lo) / max(1e-6, hi - lo)
        else:
            lvl = 0.5 + 0.5 * math.sin(u * 3.0 * tau)
        return dict(
            sx=1.0 + 0.022 * lvl,
            sy=1.0 + 0.028 * lvl,
            ty=-0.018 * lvl,
            angle=-1.5 + 3.2 * lvl,
            mouth_scale=lvl,
            bubble_dx=-6.0 + 20.0 * lvl,
            bubble_dy=4.0 - 15.0 * lvl,
            bubble_scale=0.86 + 0.30 * lvl,
        )

    if state == "thinking":
        # Contemplative tilt & eyes looking around
        sway = math.sin(u * tau)
        look_x = 9.0 * math.sin(u * tau)
        look_y = -10.0 * (0.55 + 0.45 * math.sin(u * tau - 0.8))
        return dict(
            angle=-3.8 * sway,
            ty=-0.01 * math.cos(u * tau),
            eye_shift=(look_x, look_y),
            bubble_dx=5.0 * math.cos(u * tau),
            bubble_dy=-10.0 - 6.0 * math.sin(u * tau),
            bubble_scale=0.96 + 0.06 * math.cos(u * tau),
        )

    if state == "done":
        # Celebratory squash -> jump (peaking around frame 20..28, stillDone=26) -> settle
        if u < 0.18:
            t = u / 0.18
            s = math.sin(t * math.pi)
            sx, sy, ty, happy = 1.0 + 0.055 * s, 1.0 - 0.065 * s, 0.025 * s, 0.0
        elif u < 0.72:
            t = (u - 0.18) / 0.54
            arc = math.sin(t * math.pi)
            sx, sy, ty = 1.0 - 0.03 * arc, 1.0 + 0.045 * arc, -0.08 * arc
            happy = 1.0 if 0.20 <= t <= 0.88 else 0.0
        else:
            t = (u - 0.72) / 0.28
            s = math.sin(t * math.pi) * (1.0 - t)
            sx, sy, ty, happy = 1.0 + 0.035 * s, 1.0 - 0.035 * s, 0.012 * s, 0.0
        # Ensure stillDone=26 (u=0.619) has crisp happy eyes and a cheerful lift
        if i == 26:
            happy = 1.0
        return dict(
            sx=sx,
            sy=sy,
            ty=ty,
            angle=2.5 * happy,
            happy_eyes=happy,
            bubble_dx=10.0 * happy,
            bubble_dy=-16.0 * happy,
            bubble_scale=1.0 + 0.15 * happy,
        )

    if state == "error":
        # Crisp horizontal shake then slight downward droop
        if u < 0.55:
            t = u / 0.55
            shake = math.sin(t * 3.0 * tau) * (1.0 - t * 0.45)
            return dict(
                tx=0.055 * shake,
                angle=-4.5 * shake,
                bubble_dx=8.0 * shake,
                bubble_dy=4.0,
                bubble_scale=0.92,
            )
        t = (u - 0.55) / 0.45
        droop = math.sin(min(1.0, t * 1.15) * math.pi)
        return dict(
            ty=0.028 * droop,
            angle=-3.5 * droop,
            eye_shift=(0.0, 5.0 * droop),
            bubble_dy=10.0 * droop,
            bubble_scale=0.88,
        )

    return {}


def build_sprite_sheet(
    composer: YapperComposer,
    *,
    state: str,
    frames: int,
    cell: int,
    square: int,
    cols: int,
    dark: bool,
    open_vals: list[float] | None,
    out_path: Path,
    quality: int = 84,
    alpha_quality: int = 80,
) -> None:
    rows = math.ceil(frames / cols)
    sheet = Image.new("RGBA", (cols * cell, rows * cell), (0, 0, 0, 0))
    for i in range(frames):
        params = clip_params(state, i, frames, open_vals)
        im = composer.render_frame(cell=cell, square=square, dark=dark, **params)
        col, row = i % cols, i // cols
        sheet.paste(im, (col * cell, row * cell))
    out_path.parent.mkdir(parents=True, exist_ok=True)
    sheet.save(out_path, format="WEBP", quality=quality, alpha_quality=alpha_quality, method=4)


# ---------------------------------------------------------------------------
# 2. Monochrome Yapper Deer Silhouette Renderer (Menu Bar, Tray, Review Pill)
# ---------------------------------------------------------------------------

def draw_yapper_deer_silhouette(
    w: int,
    h: int,
    *,
    tx: float = 0.0,
    ty: float = 0.0,
    angle: float = 0.0,
    eye_blink: float = 0.0,
    happy_eyes: bool = False,
    eye_dx: float = 0.0,
    eye_dy: float = 0.0,
    mouth_open: float = 0.55,
    dot_dx: float = 0.0,
    dot_dy: float = 0.0,
    dot_scale: float = 1.0,
    include_dot: bool = True,
    rgb: tuple[int, int, int] = (0, 0, 0),
    margin_px: int = 1,
) -> Image.Image:
    """Render a crisp supersampled monochrome Yapper deer head silhouette (black/white + alpha).

    Coordinate space is normalized to a 22x18 grid (or square when w == h) with guaranteed margin.
    Features:
      - Iconic branched deer antlers at top
      - Two side ears + rounded cute deer head
      - Transparent knocked-out eyes & happy mouth (negative-space holes)
      - Signature floating yap-dot on the right (for menu bar & wider canvases)
    """
    ss = 8  # 8x supersampling for ultra-crisp anti-aliasing
    W, H = w * ss, h * ss
    # Draw mask as grayscale (255 = ink, 0 = transparent)
    mask = Image.new("L", (W, H), 0)
    d = ImageDraw.Draw(mask)

    # Compute drawing box inside safe margin
    pad = (margin_px + 0.25) * ss
    usable_w = W - 2 * pad
    usable_h = H - 2 * pad

    # Map logical coordinates (0..22, 0..18) if rectangular, or (0..18, 0..18) if square
    is_wide = w > h
    log_w = 22.0 if is_wide else 18.0
    log_h = 18.0
    scale = min(usable_w / log_w, usable_h / log_h)
    ox = (W - log_w * scale) / 2.0 + tx * scale
    oy = (H - log_h * scale) / 2.0 + ty * scale

    def pt(x: float, y: float) -> tuple[float, float]:
        return (ox + x * scale, oy + y * scale)

    def circle(cx: float, cy: float, r: float, fill: int) -> None:
        x0, y0 = pt(cx - r, cy - r)
        x1, y1 = pt(cx + r, cy + r)
        d.ellipse((x0, y0, x1, y1), fill=fill)

    def ellipse(cx: float, cy: float, rx: float, ry: float, fill: int) -> None:
        x0, y0 = pt(cx - rx, cy - ry)
        x1, y1 = pt(cx + rx, cy + ry)
        d.ellipse((x0, y0, x1, y1), fill=fill)

    def capsule(x1: float, y1: float, x2: float, y2: float, width: float, fill: int) -> None:
        r = width / 2.0
        p1, p2 = pt(x1, y1), pt(x2, y2)
        d.line([p1, p2], fill=fill, width=max(1, int(round(width * scale))))
        circle(x1, y1, r, fill)
        circle(x2, y2, r, fill)

    # Center the deer head optically on both wide (22x18 menu bar) and square (tray) canvases
    hx = 2.45 if is_wide else 0.55

    # --- Antlers (distinctive Y-branched deer antlers at top) ---
    # Left antler
    capsule(6.3 + hx, 7.2, 4.1 + hx, 2.2, 1.95, 255)
    capsule(5.3 + hx, 4.9, 6.7 + hx, 3.0, 1.65, 255)
    # Right antler
    capsule(11.3 + hx, 6.4, 12.1 + hx, 1.5, 1.95, 255)
    capsule(11.6 + hx, 4.3, 9.7 + hx, 2.7, 1.65, 255)

    # --- Ears ---
    # Left ear (protruding left-up)
    capsule(4.3 + hx, 9.0, 2.1 + hx, 7.8, 2.6, 255)
    # Right ear (protruding right-up)
    capsule(13.1 + hx, 8.2, 14.5 + hx, 6.4, 2.4, 255)

    # --- Deer Head & Cute Snout/Cheek Silhouette ---
    ellipse(8.8 + hx, 11.4, 6.0, 5.4, 255)
    # Slight cute cheek/snout bulge on the right
    ellipse(12.2 + hx, 12.0, 3.5, 3.4, 255)

    # --- Knocked-out Eyes (transparent holes) ---
    lex, ley = 7.4 + hx + eye_dx, 10.6 + eye_dy
    rex, rey = 12.1 + hx + eye_dx, 10.1 + eye_dy
    if happy_eyes:
        # Cute happy upward arc eyes (^ ^)
        for ex, ey, er in [(lex, ley, 1.25), (rex, rey, 1.1)]:
            x0, y0 = pt(ex - er, ey - er * 0.7)
            x1, y1 = pt(ex + er, ey + er * 1.0)
            d.arc((x0, y0, x1, y1), start=190, end=350, fill=0, width=max(1, int(round(0.95 * scale))))
    else:
        ey_scale = max(0.22, 1.0 - 0.78 * eye_blink)
        ellipse(lex, ley, 1.15, 1.25 * ey_scale, 0)
        ellipse(rex, rey, 0.98, 1.10 * ey_scale, 0)

    # --- Knocked-out Happy Open Mouth (transparent hole; ensures crisp readability & tray hole check) ---
    m_rx = 1.45 + 0.45 * mouth_open
    m_ry = 0.65 + 1.05 * mouth_open
    ellipse(10.5 + hx, 13.7, m_rx, m_ry, 0)

    # Optional slight rotation around canvas center
    if abs(angle) > 0.05:
        mask = mask.rotate(angle, resample=Image.Resampling.BICUBIC, expand=False, fillcolor=0)

    # Downsample mask cleanly
    alpha_small = mask.resize((w, h), Image.Resampling.LANCZOS)

    # Strictly enforce 1px clean border margin on all 4 sides if requested (required by PeepTests @2x)
    if margin_px > 0:
        px = alpha_small.load()
        for x in range(w):
            for y in range(margin_px):
                px[x, y] = 0
                px[x, h - 1 - y] = 0
        for y in range(h):
            for x in range(margin_px):
                px[x, y] = 0
                px[w - 1 - x, y] = 0

    out = Image.new("RGBA", (w, h), (*rgb, 0))
    out.putalpha(alpha_small)
    return out


def glyph_params(state: str, i: int, n: int, open_vals: list[float] | None, blink_range: list[int] | None) -> dict:
    u = i / max(1, n)
    tau = 2.0 * math.pi

    if state == "idle":
        blink = 0.0
        if blink_range and blink_range[0] <= i <= blink_range[1]:
            lo, hi = blink_range
            blink = math.sin((i - lo) / max(1, hi - lo) * math.pi)
        return dict(eye_blink=blink, mouth_open=0.52)

    if state == "hello":
        hop = abs(math.sin(u * 2.0 * math.pi)) * (1.0 - u)
        return dict(
            ty=-1.0 * hop,
            angle=math.sin(u * 2.5 * math.pi) * (1.0 - u * 0.6) * 5.0,
            mouth_open=0.55 + 0.35 * hop,
            dot_dx=0.55 * hop,
            dot_dy=-0.9 * hop,
            dot_scale=1.0 + 0.16 * hop,
        )

    if state == "listening":
        pulse = math.sin(u * tau)
        return dict(
            ty=-0.45 * pulse,
            angle=2.0 + 1.5 * pulse,
            mouth_open=0.42 + 0.15 * pulse,
            dot_scale=1.05 + 0.14 * pulse,
            dot_dy=-0.4 * pulse,
        )

    if state == "talking":
        if open_vals and len(open_vals) == n:
            lo, hi = min(open_vals), max(open_vals)
            lvl = (open_vals[i] - lo) / max(1e-6, hi - lo)
        else:
            lvl = 0.5 + 0.5 * math.sin(u * 3.0 * tau)
        return dict(
            ty=-0.35 * lvl,
            mouth_open=0.12 + 0.92 * lvl,
            dot_dx=-0.35 + 0.85 * lvl,
            dot_dy=0.25 - 0.85 * lvl,
            dot_scale=0.80 + 0.35 * lvl,
        )

    if state == "thinking":
        return dict(
            angle=-3.2 * math.sin(u * tau),
            eye_dx=0.65 * math.sin(u * tau),
            eye_dy=-0.60 * (0.5 + 0.5 * math.cos(u * tau)),
            mouth_open=0.38,
            dot_dy=-0.65 * math.sin(u * tau),
        )

    if state == "done":
        if u < 0.20:
            s = math.sin(u / 0.20 * math.pi)
            return dict(ty=0.45 * s, mouth_open=0.55)
        if u < 0.75:
            t = (u - 0.20) / 0.55
            arc = math.sin(t * math.pi)
            return dict(
                ty=-1.1 * arc,
                happy_eyes=(0.15 <= t <= 0.85),
                mouth_open=0.75,
                dot_dx=0.45 * arc,
                dot_dy=-1.0 * arc,
                dot_scale=1.0 + 0.18 * arc,
            )
        return dict(mouth_open=0.55)

    if state == "error":
        if u < 0.55:
            t = u / 0.55
            shake = math.sin(t * 3.0 * tau) * (1.0 - t * 0.4)
            return dict(tx=0.75 * shake, angle=-4.5 * shake, mouth_open=0.25, dot_dx=0.4 * shake)
        t = (u - 0.55) / 0.45
        droop = math.sin(min(1.0, t * 1.15) * math.pi)
        return dict(ty=0.6 * droop, angle=-3.5 * droop, eye_dy=0.4 * droop, mouth_open=0.22, dot_dy=0.6 * droop)

    return {}


def build_mac_glyph_strips(mac_manifest: dict) -> None:
    box_w, box_h = mac_manifest["glyph"]["box"]
    clips = mac_manifest["glyph"]["clips"]

    for state, info in clips.items():
        n = info["frames"]
        open_vals = info.get("open")
        blink_range = info.get("blink")

        w2, h2 = box_w * 2, box_h * 2
        w1, h1 = box_w, box_h
        strip2 = Image.new("RGBA", (n * w2, h2), (0, 0, 0, 0))
        strip1 = Image.new("RGBA", (n * w1, h1), (0, 0, 0, 0))

        for i in range(n):
            p = glyph_params(state, i, n, open_vals, blink_range)
            f2 = draw_yapper_deer_silhouette(w2, h2, margin_px=1, **p)
            f1 = f2.resize((w1, h1), Image.Resampling.LANCZOS)
            strip2.paste(f2, (i * w2, 0))
            strip1.paste(f1, (i * w1, 0))

        strip2.save(MAC_PEEP_DIR / f"glyph-{state}.png", format="PNG", optimize=True)
        strip1.save(MAC_PEEP_DIR / f"glyph-{state}@1x.png", format="PNG", optimize=True)

        # Also produce web/packages/review/src/assets/peep-thinking.png (15 frames, every 3rd frame of thinking)
        # Indexed palette PNG (black + 16 alpha levels) keeps the single-file review.html well under its 420 KB budget.
        if state == "thinking":
            rev_frames = [i for i in range(0, n, 3)][:15]
            rev_strip = Image.new("RGBA", (len(rev_frames) * w2, h2), (0, 0, 0, 0))
            for idx, fi in enumerate(rev_frames):
                crop = strip2.crop((fi * w2, 0, (fi + 1) * w2, h2))
                rev_strip.paste(crop, (idx * w2, 0))
            alpha_q = rev_strip.getchannel("A").point(lambda a: (a + 8) // 17)  # 0..15 -> 0..255 in 16 steps
            pal = Image.new("P", rev_strip.size)
            pal.putdata(list(alpha_q.getdata()))
            pal.putpalette([0, 0, 0] * 256)
            trns = bytes(min(255, k * 17) for k in range(16))
            pal.save(REVIEW_ASSETS_DIR / "peep-thinking.png", format="PNG", transparency=trns, optimize=True)


def build_tauri_tray_icons() -> None:
    """Build crisp monochrome Yapper deer tray marks for Windows/Linux at 16, 20, 24, 32, 64 px."""
    for size in (16, 20, 24, 32, 64):
        if size <= 20:
            # Dedicated crisp pixel-aligned geometry for tiny 16px / 20px Windows tray icons:
            # bold antlers + big head + generous clear cutouts (eyes + smile) so every hole is crisp.
            ss = 8
            W = H = size * ss
            mask = Image.new("L", (W, H), 0)
            d = ImageDraw.Draw(mask)
            s = W / 16.0

            def cap(x1: float, y1: float, x2: float, y2: float, w: float, fill: int) -> None:
                d.line([(x1 * s, y1 * s), (x2 * s, y2 * s)], fill=fill, width=max(1, int(round(w * s))))
                r = w * s / 2.0
                for cx, cy in ((x1 * s, y1 * s), (x2 * s, y2 * s)):
                    d.ellipse((cx - r, cy - r, cx + r, cy + r), fill=fill)

            # Antlers (clean Y silhouette at top)
            cap(5.4, 5.8, 3.2, 1.3, 1.75, 255)
            cap(4.6, 3.6, 5.9, 1.8, 1.45, 255)
            cap(10.6, 5.4, 11.4, 1.2, 1.75, 255)
            cap(10.8, 3.4, 9.2, 1.8, 1.45, 255)
            # Ears
            cap(3.2, 7.6, 1.3, 6.4, 2.2, 255)
            cap(12.6, 7.2, 14.3, 5.8, 2.1, 255)
            # Full rounded head filling lower 10px cleanly
            d.ellipse((1.4 * s, 5.0 * s, 14.6 * s, 15.6 * s), fill=255)
            # Crisp generous knocked-out eyes & happy open mouth (ensures >= 9 clear hole pixels at 16px)
            d.ellipse((4.5 * s, 7.7 * s, 7.3 * s, 10.6 * s), fill=0)
            d.ellipse((9.1 * s, 7.3 * s, 11.7 * s, 10.1 * s), fill=0)
            d.ellipse((6.2 * s, 10.8 * s, 10.4 * s, 13.9 * s), fill=0)

            alpha_small = mask.resize((size, size), Image.Resampling.LANCZOS)
            # Gentle S-curve contrast on alpha so the head rim hits solid 255 while holes stay crisp < 128
            alpha_small = alpha_small.point(lambda a: 255 if a >= 210 else (0 if a <= 45 else a))
            black = Image.new("RGBA", (size, size), (0, 0, 0, 0))
            black.putalpha(alpha_small)
        else:
            black = draw_yapper_deer_silhouette(
                size,
                size,
                include_dot=False,
                mouth_open=0.76,
                rgb=(0, 0, 0),
                margin_px=1,
            )
        white = Image.new("RGBA", (size, size), (255, 255, 255, 0))
        white.putalpha(black.getchannel("A"))
        sfx = "" if size == 64 else f"-{size}"
        black.save(TAURI_ICONS_DIR / f"tray-black{sfx}.png", format="PNG", optimize=True)
        white.save(TAURI_ICONS_DIR / f"tray-white{sfx}.png", format="PNG", optimize=True)


# ---------------------------------------------------------------------------
# 3. Clean Vector Brand SVGs (Review TopBar + assets/brand/peep/*.svg)
# ---------------------------------------------------------------------------

def build_brand_svgs() -> None:
    # Full-color vector Yapper A1 golden deer icon (lightweight ~1.6 KB, crisp at any size)
    color_svg = (
        '<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 100 100">'
        '<defs>'
        '<linearGradient id="yb" x1="0" y1="0" x2="0" y2="1">'
        '<stop offset="0" stop-color="#5B6588"/>'
        '<stop offset="1" stop-color="#4F5878"/>'
        '</linearGradient>'
        '<linearGradient id="yg" x1="0.2" y1="0.1" x2="0.8" y2="0.9">'
        '<stop offset="0" stop-color="#F3BD34"/>'
        '<stop offset="1" stop-color="#EAA922"/>'
        '</linearGradient>'
        '<clipPath id="yc"><rect x="2" y="2" width="96" height="96" rx="22" ry="22"/></clipPath>'
        '</defs>'
        '<g clip-path="url(#yc)">'
        '<rect x="2" y="2" width="96" height="96" rx="22" ry="22" fill="url(#yb)"/>'
        # Right ear
        '<path d="M51 34 C56 24 65 24 66 32 C66 38 61 42 56 42 Z" fill="#F2B82E"/>'
        # Body & head silhouette
        '<path d="M2 80 C10 74 16 72 17 65 C18 59 17 56 17 55 C10 53 6 47 7 41 C8 37 16 37 23 41 '
        'C28 33 41 29 53 33 C63 36 69 44 71 52 C77 56 80 65 76 73 C72 80 64 83 57 86 '
        'C56 91 54 96 54 98 L2 98 Z" fill="url(#yg)"/>'
        # Light chest accent
        '<path d="M36 98 C39 90 47 86 55 88 L54 98 Z" fill="#FCD066"/>'
        # Cream face mask
        '<path d="M28 60 C27 48 37 40 48 42 C57 44 62 39 67 44 C70 48 69 52 72 56 '
        'C76 61 77 70 71 76 C65 82 54 84 44 82 C33 79 28 70 28 60 Z" fill="#FDC854"/>'
        # Cheek highlights
        '<ellipse cx="40" cy="65" rx="6.2" ry="3.8" fill="#FEE08B" opacity="0.72"/>'
        '<ellipse cx="70.5" cy="57" rx="3.8" ry="4.6" transform="rotate(-18 70.5 57)" fill="#FEE08B" opacity="0.72"/>'
        # Antlers
        '<path d="M29 38 C23 32 16 25 14 18 C13 15 17 13 19 16 C21 20 22 23 24 25 '
        'C25 22 27 19 29 19 C32 19 32 23 31 27 C30 30 31 33 33 35 C34 38 31 40 29 38 Z" fill="#423D34"/>'
        '<path d="M46 31 C46 27 45 24 42 21 C40 19 41 15 44 16 C46 17 47 18 48 20 '
        'C49 16 49 12 50 9 C51 6 56 7 56 11 C56 17 55 24 53 31 C51 32 48 32 46 31 Z" fill="#423D34"/>'
        # Eyes
        '<ellipse cx="45.2" cy="55.6" rx="2.7" ry="3.4" transform="rotate(-8 45.2 55.6)" fill="#3C372F"/>'
        '<ellipse cx="65.2" cy="50.0" rx="2.1" ry="2.8" transform="rotate(-10 65.2 50.0)" fill="#3C372F"/>'
        # Nose
        '<ellipse cx="61.2" cy="56.5" rx="3.9" ry="2.6" transform="rotate(-18 61.2 56.5)" fill="#3C372F"/>'
        # Happy open mouth
        '<path d="M54.2 64.5 C57.2 63.0 63.2 62.6 66.2 63.6 C68.0 64.3 67.6 67.8 65.4 70.2 '
        'C63.0 72.8 59.0 72.8 56.4 70.6 C54.2 68.8 52.8 65.4 54.2 64.5 Z" fill="#3C372F"/>'
        # Floating golden yap bubble
        '<g transform="translate(83 48) rotate(26)">'
        '<rect x="-5.8" y="-7.6" width="11.6" height="15.2" rx="5.8" fill="#F2B82E"/>'
        '<ellipse cx="-1.5" cy="-3.2" rx="1.6" ry="2.1" fill="#FDE089" opacity="0.8"/>'
        '</g>'
        '</g>'
        '</svg>'
    )

    dark_svg = color_svg.replace(
        'rx="22" ry="22" fill="url(#yb)"/>',
        'rx="22" ry="22" fill="url(#yb)" stroke="#D8E2FF" stroke-opacity="0.22" stroke-width="1.5"/>',
    )

    flat_svg = color_svg.replace('fill="url(#yb)"', 'fill="#555F82"').replace('fill="url(#yg)"', 'fill="#F0B52B"')

    def mono_svg(fill: str, viewbox: str = "0 0 22 18") -> str:
        return (
            f'<svg xmlns="http://www.w3.org/2000/svg" viewBox="{viewbox}">'
            '<defs><mask id="ym">'
            '<rect x="-2" y="-2" width="26" height="22" fill="#fff"/>'
            '<ellipse cx="9.85" cy="10.6" rx="1.15" ry="1.25" fill="#000"/>'
            '<ellipse cx="14.55" cy="10.1" rx="0.98" ry="1.10" fill="#000"/>'
            '<ellipse cx="12.95" cy="13.7" rx="1.7" ry="1.25" fill="#000"/>'
            '</mask></defs>'
            f'<g fill="{fill}" mask="url(#ym)">'
            '<path d="M8.75 7.2 L6.55 2.2" stroke="currentColor" stroke-width="1.95" stroke-linecap="round"/>'
            '<path d="M7.75 4.9 L9.15 3.0" stroke="currentColor" stroke-width="1.65" stroke-linecap="round"/>'
            '<path d="M13.75 6.4 L14.55 1.5" stroke="currentColor" stroke-width="1.95" stroke-linecap="round"/>'
            '<path d="M14.05 4.3 L12.15 2.7" stroke="currentColor" stroke-width="1.65" stroke-linecap="round"/>'
            '<path d="M6.75 9.0 L4.55 7.8" stroke="currentColor" stroke-width="2.6" stroke-linecap="round"/>'
            '<path d="M15.55 8.2 L16.95 6.4" stroke="currentColor" stroke-width="2.4" stroke-linecap="round"/>'
            '<ellipse cx="11.25" cy="11.4" rx="6.0" ry="5.4"/>'
            '<ellipse cx="14.65" cy="12.0" rx="3.5" ry="3.4"/>'
            '</g>'
            '</svg>'
        ).replace('stroke="currentColor"', f'stroke="{fill}"')

    BRAND_PEEP_DIR.mkdir(parents=True, exist_ok=True)
    (BRAND_PEEP_DIR / "peep-vector.svg").write_text(color_svg, encoding="utf-8")
    (BRAND_PEEP_DIR / "peep-vector-dark.svg").write_text(dark_svg, encoding="utf-8")
    (BRAND_PEEP_DIR / "peep-flat.svg").write_text(flat_svg, encoding="utf-8")
    (BRAND_PEEP_DIR / "peep-mono.svg").write_text(mono_svg("#000"), encoding="utf-8")
    (BRAND_PEEP_DIR / "peep-mono-white.svg").write_text(mono_svg("#fff"), encoding="utf-8")
    (BRAND_PEEP_DIR / "peep-glyph.svg").write_text(mono_svg("#000"), encoding="utf-8")
    (REVIEW_ASSETS_DIR / "peep-vector.svg").write_text(color_svg, encoding="utf-8")


# ---------------------------------------------------------------------------
# 4. Static & Platform Icons (README, Review Done, iOS, Android, Demo Crate)
# ---------------------------------------------------------------------------

def build_static_and_platform_icons(composer: YapperComposer) -> None:
    sq = Image.open(YAPPER_SQUIRCLE).convert("RGBA")
    raw_rgb = Image.open(YAPPER_SRC).convert("RGB")

    # README headers (512x512 RGBA)
    readme_light = sq.resize((512, 512), Image.Resampling.LANCZOS)
    readme_light.save(ROOT / "assets/peep-readme.png", format="PNG", optimize=True)
    readme_dark = Image.alpha_composite(readme_light, composer.dark_rim)
    readme_dark.save(ROOT / "assets/peep-readme-dark.png", format="PNG", optimize=True)

    # Review page Done stills (240x240 RGBA, frame 26 happy smiling eyes!)
    done_params = clip_params("done", 26, 42, None)
    done_light = composer.render_frame(cell=240, square=206, dark=False, **done_params)
    done_dark = composer.render_frame(cell=240, square=206, dark=True, **done_params)
    done_light.save(SKILL_ASSETS_DIR / "peep-done.webp", format="WEBP", quality=90, method=6)
    done_dark.save(SKILL_ASSETS_DIR / "peep-done-dark.webp", format="WEBP", quality=90, method=6)

    # iOS AppIcon (1024x1024 RGB full-bleed square — iOS applies its own squircle mask)
    if IOS_ICON.parent.exists():
        raw_rgb.resize((1024, 1024), Image.Resampling.LANCZOS).save(IOS_ICON, format="PNG", optimize=True)

    # Android Adaptive & Legacy Mipmap Icons
    android_targets = [
        ("mipmap-nodpi/ic_launcher_art.png", 432),
        ("mipmap-mdpi/ic_launcher.png", 48),
        ("mipmap-hdpi/ic_launcher.png", 72),
        ("mipmap-xhdpi/ic_launcher.png", 96),
        ("mipmap-xxhdpi/ic_launcher.png", 144),
        ("mipmap-xxxhdpi/ic_launcher.png", 192),
    ]
    for rel, sz in android_targets:
        out = ANDROID_RES / rel
        if out.parent.exists():
            raw_rgb.resize((sz, sz), Image.Resampling.LANCZOS).save(out, format="PNG", optimize=True)

    # Demo crate icons (sync from Tauri icons)
    if DEMO_ICONS_DIR.exists():
        shutil.copy2(TAURI_ICONS_DIR / "32x32.png", DEMO_ICONS_DIR / "32x32.png")
        shutil.copy2(TAURI_ICONS_DIR / "64x64.png", DEMO_ICONS_DIR / "icon.png")
        shutil.copy2(TAURI_ICONS_DIR / "icon.ico", DEMO_ICONS_DIR / "icon.ico")

    # Local untracked Tauri gen/skill/assets/ if present
    gen_skill_assets = ROOT / "apps/desktop/src-tauri/gen/skill/assets"
    if gen_skill_assets.exists():
        for name in ("AppIcon.icns", "favicon.png", "icon-16.png", "icon-32.png", "icon.png", "peep-done.webp", "peep-done-dark.webp"):
            src = SKILL_ASSETS_DIR / name
            if src.exists():
                shutil.copy2(src, gen_skill_assets / name)


def generate_windows_installer_bitmaps() -> None:
    """Generate 24-bit RGB NSIS welcome sidebar (164x314) and header (150x57) BMP assets for Yapper."""
    sq = Image.open(YAPPER_SQUIRCLE).convert("RGBA")

    # 1. Sidebar BMP (164 x 314, 24-bit RGB)
    sidebar = Image.new("RGBA", (164, 314), BG_SLATE)
    draw_s = ImageDraw.Draw(sidebar)
    top_rgb, bot_rgb = BG_SLATE[:3], (70, 78, 108)
    for y in range(314):
        t = y / 313.0
        row_col = (
            int(top_rgb[0] * (1.0 - t) + bot_rgb[0] * t),
            int(top_rgb[1] * (1.0 - t) + bot_rgb[1] * t),
            int(top_rgb[2] * (1.0 - t) + bot_rgb[2] * t),
            255,
        )
        draw_s.line([(0, y), (163, y)], fill=row_col)
    logo_side = sq.resize((96, 96), Image.Resampling.LANCZOS)
    sidebar.alpha_composite(logo_side, ((164 - 96) // 2, 48))
    draw_s.rounded_rectangle([62, 158, 102, 161], radius=1, fill=FACE_CREAM)
    sidebar.convert("RGB").save(TAURI_ICONS_DIR / "installer-sidebar.bmp", format="BMP")

    # 2. Header BMP (150 x 57, 24-bit RGB)
    header = Image.new("RGBA", (150, 57), (255, 255, 255, 255))
    logo_head = sq.resize((41, 41), Image.Resampling.LANCZOS)
    header.alpha_composite(logo_head, (150 - 41 - 10, (57 - 41) // 2))
    header.convert("RGB").save(TAURI_ICONS_DIR / "installer-header.bmp", format="BMP")


# ---------------------------------------------------------------------------
# 5. Verification matching PeepTests.swift & test_icons.py
# ---------------------------------------------------------------------------

def verify_all(mac_manifest: dict, web_manifest: dict) -> None:
    # 1) Check macOS glyph strips against PeepTests.swift rules
    box_w, box_h = mac_manifest["glyph"]["box"]
    cw, ch = box_w * 2, box_h * 2
    for clip, info in mac_manifest["glyph"]["clips"].items():
        n = info["frames"]
        strip = Image.open(MAC_PEEP_DIR / f"glyph-{clip}.png").convert("RGBA")
        assert strip.size == (n * cw, ch), f"glyph-{clip}: {strip.size}"
        a = strip.getchannel("A").load()
        for f in range(n):
            min_x, max_x, min_y, max_y, ink = cw, -1, ch, -1, 0
            for y in range(ch):
                for x in range(cw):
                    if a[f * cw + x, y] > 24:
                        min_x = min(min_x, x)
                        max_x = max(max_x, x)
                        min_y = min(min_y, y)
                        max_y = max(max_y, y)
                        ink += 1
            assert ink > cw * ch // 6, f"glyph-{clip}#{f}: ink={ink} <= {cw*ch//6}"
            assert min_x >= 1 and min_y >= 1 and max_x <= cw - 2 and max_y <= ch - 2, (
                f"glyph-{clip}#{f}: bbox=({min_x},{min_y},{max_x},{max_y}) in {cw}x{ch}"
            )

    # 2) Check macOS Peep total size < 4.5 MB
    mac_total = sum(p.stat().st_size for p in MAC_PEEP_DIR.iterdir())
    print(f"macOS Resources/Peep total size: {mac_total / 1024:.1f} KB (limit 4608 KB)")
    assert mac_total < 4.5 * 1024 * 1024, f"macOS Peep dir too big: {mac_total}"

    # 3) Check web Peep total size < 800 KB
    web_total = sum(p.stat().st_size for p in WEB_PEEP_DIR.glob("*.webp"))
    print(f"web packages/icons/peep total size: {web_total / 1024:.1f} KB (limit 800 KB)")
    assert web_total < 800 * 1024, f"web Peep dir too big: {web_total}"

    # 4) Check Tauri tray holes >= 9 at 16, 20, 24, 32
    for n in (16, 20, 24, 32):
        black = Image.open(TAURI_ICONS_DIR / f"tray-black-{n}.png").convert("RGBA")
        white = Image.open(TAURI_ICONS_DIR / f"tray-white-{n}.png").convert("RGBA")
        assert black.size == white.size == (n, n)
        assert black.getchannel("A").tobytes() == white.getchannel("A").tobytes()
        a = black.getchannel("A").load()
        holes = [
            (x, y)
            for y in range(n)
            for x in range(n)
            if a[x, y] < 128
            and 0 < x < n - 1
            and any(a[x - d, y] == 255 for d in range(1, x + 1))
            and any(a[x + d, y] == 255 for d in range(1, n - x))
            and any(a[x, y - d] == 255 for d in range(1, y + 1))
            and any(a[x, y + d] == 255 for d in range(1, n - y))
        ]
        print(f"tray-{n}: {len(holes)} hole pixels (min 9)")
        assert len(holes) >= 9, f"tray-{n}: only {len(holes)} hole pixels"

    print("ALL VERIFICATION CHECKS PASSED!")


def write_preview_sheet(composer: YapperComposer, out_path: Path) -> None:
    """Create a visual review sheet showing light/dark hero poses, talking levels, menu-bar glyphs, and tray marks."""
    canvas = Image.new("RGBA", (1100, 620), (243, 239, 232, 255))
    d = ImageDraw.Draw(canvas)
    # Dark half on bottom
    d.rectangle((0, 310, 1100, 620), fill=(26, 25, 24, 255))

    # Top row (light paper): idle, hello(peak), talking(quiet), talking(loud), thinking(mid), done(26), error(shake)
    samples = [
        ("idle", 0, 45, None),
        ("idle-blink", 21, 45, None),
        ("talking-low", 0, 42, [0.0] * 42),
        ("talking-hi", 12, 42, [1.0 if k == 12 else 0.0 for k in range(42)]),
        ("thinking", 11, 45, None),
        ("done-26", 26, 42, None),
        ("error", 7, 45, None),
    ]
    for idx, (label, fi, fn, ov) in enumerate(samples):
        st = label.split("-")[0]
        p = clip_params(st, fi, fn, ov)
        im_l = composer.render_frame(cell=140, square=116, dark=False, **p)
        im_d = composer.render_frame(cell=140, square=116, dark=True, **p)
        x = 24 + idx * 150
        canvas.alpha_composite(im_l, (x, 26))
        d.text((x + 28, 172), label, fill=(40, 40, 40, 255))
        canvas.alpha_composite(im_d, (x, 336))
        d.text((x + 28, 482), label, fill=(220, 220, 220, 255))

    # Menu bar glyph previews (scaled 2x so easy to inspect) on light & dark
    for idx, (st, fi) in enumerate([("idle", 0), ("idle", 55), ("talking", 12), ("thinking", 11), ("done", 26), ("error", 7)]):
        strip = Image.open(MAC_PEEP_DIR / f"glyph-{st}.png").convert("RGBA")
        crop = strip.crop((fi * 44, 0, (fi + 1) * 44, 36))
        big = crop.resize((88, 72), Image.Resampling.NEAREST)
        x = 28 + idx * 110
        canvas.alpha_composite(big, (x, 212))
        white_big = Image.new("RGBA", big.size, (255, 255, 255, 0))
        white_big.putalpha(big.getchannel("A"))
        canvas.alpha_composite(white_big, (x, 522))

    # Tray icon previews (16, 24, 32, 64)
    for idx, sz in enumerate([16, 20, 24, 32, 64]):
        sfx = "" if sz == 64 else f"-{sz}"
        tb = Image.open(TAURI_ICONS_DIR / f"tray-black{sfx}.png").convert("RGBA")
        tw = Image.open(TAURI_ICONS_DIR / f"tray-white{sfx}.png").convert("RGBA")
        x = 720 + idx * 72
        canvas.alpha_composite(tb.resize((64, 64), Image.Resampling.NEAREST), (x, 216))
        canvas.alpha_composite(tw.resize((64, 64), Image.Resampling.NEAREST), (x, 526))

    out_path.parent.mkdir(parents=True, exist_ok=True)
    canvas.save(out_path, format="PNG")


def main() -> None:
    import sys

    only = sys.argv[2] if len(sys.argv) >= 3 and sys.argv[1] == "--only" else "all"
    mac_manifest = json.loads((MAC_PEEP_DIR / "peep.json").read_text(encoding="utf-8"))
    web_manifest = json.loads((WEB_PEEP_DIR / "peep.json").read_text(encoding="utf-8"))

    composer = YapperComposer()

    # 1. macOS animated sheets (dark + paper)
    if only in ("all", "mac"):
        for set_name, set_cfg in mac_manifest["sets"].items():
            dark = set_name == "dark"
            for state, clip_cfg in set_cfg["clips"].items():
                build_sprite_sheet(
                    composer,
                    state=state,
                    frames=clip_cfg["frames"],
                    cell=set_cfg["cell"],
                    square=set_cfg["square"],
                    cols=set_cfg["cols"],
                    dark=dark,
                    open_vals=clip_cfg.get("open"),
                    out_path=MAC_PEEP_DIR / f"{set_name}-{state}.webp",
                    quality=82 if set_name == "paper" else 84,
                )

    # 2. Web animated sheets (xs, s, l) — tuned to stay well under the 800 KB test budget
    if only in ("all", "web"):
        cols = web_manifest["cols"]
        for tier_name, tier_cfg in web_manifest["tiers"].items():
            # l is used in Welcome/EmptyState (light/dark); s and xs are used in the black island
            dark = tier_name != "l"
            quality, alpha_quality = {"l": (36, 24), "s": (42, 30), "xs": (50, 36)}[tier_name]
            for state, clip_cfg in tier_cfg["clips"].items():
                build_sprite_sheet(
                    composer,
                    state=state,
                    frames=clip_cfg["frames"],
                    cell=tier_cfg["cell"],
                    square=tier_cfg["square"],
                    cols=cols,
                    dark=dark,
                    open_vals=clip_cfg.get("open"),
                    out_path=WEB_PEEP_DIR / f"{tier_name}-{state}.webp",
                    quality=quality,
                    alpha_quality=alpha_quality,
                )

    # 3. macOS Menu-bar template strips + Review thinking strip
    if only in ("all", "glyphs"):
        build_mac_glyph_strips(mac_manifest)

    # 4. Tauri system tray monochrome icons
    if only in ("all", "glyphs", "tray"):
        build_tauri_tray_icons()

    # 5. Brand SVGs
    if only in ("all", "svg"):
        build_brand_svgs()

    # 6. Static & platform icons (README, Review Done, iOS, Android, Demo crate)
    if only in ("all", "static"):
        build_static_and_platform_icons(composer)

    # 6b. Windows NSIS installer BMPs
    if only in ("all", "static", "installer"):
        generate_windows_installer_bitmaps()

    if only == "installer":
        print("Wrote Windows installer BMPs.")
        return

    # 7. Preview contact sheet in scratch dir if available
    preview = Path("/data/home/.gemini/antigravity-cli/brain/191597d3-3752-4228-baa6-e404ac3ac181/scratch/yapper-brand-preview.png")
    write_preview_sheet(composer, preview)
    print(f"Wrote preview sheet: {preview}")

    # 8. Verify invariants
    verify_all(mac_manifest, web_manifest)


if __name__ == "__main__":
    main()
