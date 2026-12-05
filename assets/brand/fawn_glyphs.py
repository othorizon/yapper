"""Export the profile fawn from the approved 4× alpha strips in fawn/."""
import json
from pathlib import Path

from PIL import Image, ImageDraw, ImageOps

SOURCE = Path(__file__).with_name("fawn")


def manifest() -> dict:
    return json.loads((SOURCE / "glyph.json").read_text())


def template(alpha: Image.Image, color: str = "black") -> Image.Image:
    image = Image.new("RGBA", alpha.size, color)
    image.putalpha(alpha)
    return image


def write_menu(directory: Path, glyph: dict) -> list[Path]:
    width, height = glyph["box"]
    written = []
    for state, clip in glyph["clips"].items():
        count = clip["frames"]
        with Image.open(SOURCE / f"{state}.png") as master:
            if master.mode != "L" or master.size != (4 * width * count, 4 * height):
                raise ValueError(f"{state} alpha strip does not match glyph.json")
            sheets = {k: Image.new("L", (width * k * count, height * k)) for k in (1, 2)}
            for i in range(count):
                frame = master.crop((4 * width * i, 0, 4 * width * (i + 1), 4 * height))
                # Half a point of clear space throughout the hop and shake at Retina scale.
                retina = ImageOps.pad(frame, (2 * width - 2, 2 * height - 2), Image.Resampling.LANCZOS)
                retina = ImageOps.expand(retina, border=1)
                sheets[2].paste(retina, (i * width * 2, 0))
                sheets[1].paste(retina.resize((width, height), Image.Resampling.LANCZOS), (i * width, 0))
            for k, sheet in sheets.items():
                suffix = "@1x" if k == 1 else ""
                dest = directory / f"glyph-{state}{suffix}.png"
                template(sheet).save(dest, optimize=True)
                written.append(dest)
    return written


def write_review(menu: Path, dest: Path, glyph: dict) -> int:
    width, height = (2 * v for v in glyph["box"])
    with Image.open(menu / "glyph-thinking.png") as source:
        picks = range(0, glyph["clips"]["thinking"]["frames"], 3)
        strip = Image.new("L", (len(picks) * width, height))
        alpha = source.getchannel("A")
        for j, i in enumerate(picks):
            strip.paste(alpha.crop((i * width, 0, (i + 1) * width, height)), (j * width, 0))
    # The review page embeds this mask in its HTML. Sixteen alpha levels fit in four bits.
    palette = strip.point(lambda a: (a + 8) // 17)
    palette.putpalette([0, 0, 0] * 16)
    palette.save(dest, bits=4, transparency=bytes(range(0, 256, 17)), optimize=True)
    return len(picks)


def write_tray(directory: Path) -> list[Path]:
    width, height = manifest()["box"]
    with Image.open(SOURCE / "idle.png") as strip:
        rest = strip.crop((0, 0, 4 * width, 4 * height))
    shape = rest.crop(rest.point(lambda a: 255 if a >= 128 else 0).getbbox())
    written = []
    for size in (16, 20, 24, 32, 64):
        # Work above the pixel grid so the round eye stays open even on a 16 px taskbar.
        alpha = ImageOps.pad(shape, (size * 8, size * 8), Image.Resampling.LANCZOS)
        if size <= 24:
            x = (round(size * .68) - .5) * 8
            y = (round(size * .49) + .5) * 8
            radius = (1.65 if size == 16 else 1.8) * 8
            ImageDraw.Draw(alpha).ellipse((x - radius, y - radius, x + radius, y + radius), fill=0)
        alpha = alpha.resize((size, size), Image.Resampling.LANCZOS)
        alpha = alpha.point(lambda value: 255 if value >= 245 else value)
        suffix = "" if size == 64 else f"-{size}"
        for color in ("black", "white"):
            dest = directory / f"tray-{color}{suffix}.png"
            template(alpha, color).save(dest, optimize=True)
            written.append(dest)
    return written


def write_vectors(directory: Path) -> None:
    profile = (SOURCE / "profile.svg").read_text()
    for name, color in (("glyph", "#000"), ("mono", "#000"), ("mono-white", "#fff")):
        (directory / f"peep-{name}.svg").write_text(profile.replace("currentColor", color))
