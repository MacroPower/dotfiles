"""Add JuliaMono's symbols to FiraCode Nerd Font Mono.

Usage: fira-code-symbols.py FIRA_DIR JULIA_DIR OUT_DIR

For each FiraCodeNerdFontMono-*.ttf in FIRA_DIR, the script copies each
symbol that the Fira face lacks from the JuliaMono face in JULIA_DIR with
the closest weight. It renames the family to FAMILY and writes the face
to OUT_DIR.
"""

import sys
import unicodedata
from pathlib import Path

from fontTools.pens.recordingPen import DecomposingRecordingPen
from fontTools.pens.transformPen import TransformPen
from fontTools.pens.ttGlyphPen import TTGlyphPen
from fontTools.ttLib import TTFont

SOURCE_FAMILY = "FiraCode Nerd Font Mono"
FAMILY = "FiraCode Nerd Font Mono Symbols"
SOURCE_POSTSCRIPT = "FiraCodeNFM-"
POSTSCRIPT = "FiraCodeNFMSymbols-"

# The Unicode blocks whose missing code points the script fills, each
# range inclusive.
BLOCKS = [
    (0x2190, 0x21FF),  # Arrows
    (0x2300, 0x23FF),  # Miscellaneous Technical
    (0x25A0, 0x25FF),  # Geometric Shapes
    (0x2600, 0x26FF),  # Miscellaneous Symbols
    (0x2700, 0x27BF),  # Dingbats
    (0x2900, 0x297F),  # Supplemental Arrows-B
    (0x2B00, 0x2BFF),  # Miscellaneous Symbols and Arrows
]

# The code points in BLOCKS that emoji-data.txt of Unicode 16.0 marks
# Emoji_Presentation, each range inclusive. Terminals and editors draw
# these from the color emoji font, so the faces leave them out. In an
# app that prefers the primary font, a text glyph for one of them
# replaces the color emoji.
EMOJI_PRESENTATION = [
    (0x231A, 0x231B),
    (0x23E9, 0x23EC),
    (0x23F0, 0x23F0),
    (0x23F3, 0x23F3),
    (0x25FD, 0x25FE),
    (0x2614, 0x2615),
    (0x2648, 0x2653),
    (0x267F, 0x267F),
    (0x2693, 0x2693),
    (0x26A1, 0x26A1),
    (0x26AA, 0x26AB),
    (0x26BD, 0x26BE),
    (0x26C4, 0x26C5),
    (0x26CE, 0x26CE),
    (0x26D4, 0x26D4),
    (0x26EA, 0x26EA),
    (0x26F2, 0x26F3),
    (0x26F5, 0x26F5),
    (0x26FA, 0x26FA),
    (0x26FD, 0x26FD),
    (0x2705, 0x2705),
    (0x270A, 0x270B),
    (0x2728, 0x2728),
    (0x274C, 0x274C),
    (0x274E, 0x274E),
    (0x2753, 0x2755),
    (0x2757, 0x2757),
    (0x2795, 0x2797),
    (0x27B0, 0x27B0),
    (0x27BF, 0x27BF),
    (0x2B1B, 0x2B1C),
    (0x2B50, 0x2B50),
    (0x2B55, 0x2B55),
]

# Symbols that each output face must map: the progress bar of Claude Code
# and the markers and spinner of its transcript.
REQUIRED = "▰▱⎿⏺⏵⏸✻✶✳✢✽"


def skipped(code: int) -> bool:
    return any(lo <= code <= hi for lo, hi in EMOJI_PRESENTATION)


def advance(font: TTFont, codes) -> int:
    cmap = font.getBestCmap()
    widths = {font["hmtx"][cmap[c]][0] for c in codes if c in cmap}
    widths.discard(0)
    if len(widths) != 1:
        raise SystemExit(f"{font.reader.file.name}: advances {sorted(widths)} differ")
    return widths.pop()


def closest(weight: int, faces: dict[int, Path]) -> Path:
    # A tie, such as Fira's Retina at 450, takes the lighter weight.
    return faces[min(faces, key=lambda w: (abs(w - weight), w))]


def merge(fira: TTFont, julia: TTFont) -> int:
    fira_cmap, julia_cmap = fira.getBestCmap(), julia.getBestCmap()
    codes = [
        c
        for lo, hi in BLOCKS
        for c in range(lo, hi + 1)
        if c not in fira_cmap and c in julia_cmap and not skipped(c) and unicodedata.name(chr(c), "")
    ]

    # Scale JuliaMono's cell to Fira's width and keep the baseline.
    scale = advance(fira, range(0x20, 0x7F)) / advance(julia, codes)
    width = advance(fira, range(0x20, 0x7F))

    glyphs = julia.getGlyphSet()
    glyf, hmtx = fira["glyf"], fira["hmtx"]
    for code in codes:
        name = f"uni{code:04X}"
        if name in glyf:
            name += ".julia"
        recording = DecomposingRecordingPen(glyphs)
        glyphs[julia_cmap[code]].draw(recording)
        pen = TTGlyphPen(None)
        recording.replay(TransformPen(pen, (scale, 0, 0, scale, 0, 0)))
        glyph = pen.glyph()
        glyph.recalcBounds(glyf)
        # Assigning to glyf also appends the name to the glyph order.
        glyf[name] = glyph
        hmtx[name] = (width, getattr(glyph, "xMin", 0))
        for table in fira["cmap"].tables:
            if table.isUnicode():
                table.cmap[code] = name

    fira.setGlyphOrder(glyf.glyphOrder)
    fira["OS/2"].recalcUnicodeRanges(fira)
    return len(codes)


def rename(font: TTFont) -> None:
    for record in font["name"].names:
        text = record.toUnicode()
        renamed = text.replace(SOURCE_POSTSCRIPT, POSTSCRIPT).replace(SOURCE_FAMILY, FAMILY)
        if renamed != text:
            record.string = renamed


def main() -> None:
    fira_dir, julia_dir, out_dir = (Path(a) for a in sys.argv[1:4])
    out_dir.mkdir(parents=True, exist_ok=True)

    julia_faces = {}
    for path in julia_dir.glob("JuliaMono-*.ttf"):
        font = TTFont(path)
        if not font["OS/2"].fsSelection & 1:  # skip italics
            julia_faces[font["OS/2"].usWeightClass] = path

    fira_paths = sorted(fira_dir.glob("FiraCodeNerdFontMono-*.ttf"))
    if not fira_paths or not julia_faces:
        raise SystemExit(f"no faces found in {fira_dir} or {julia_dir}")

    for path in fira_paths:
        fira = TTFont(path)
        source = closest(fira["OS/2"].usWeightClass, julia_faces)
        count = merge(fira, TTFont(source))
        rename(fira)

        cmap = fira.getBestCmap()
        missing = [c for c in REQUIRED if ord(c) not in cmap]
        if missing:
            raise SystemExit(f"{path.name}: lacks {''.join(missing)}")

        out = out_dir / path.name.replace("FiraCodeNerdFontMono", "FiraCodeNerdFontMonoSymbols")
        fira.save(out)
        print(f"{out.name}: {count} glyphs from {source.name}")


if __name__ == "__main__":
    main()
