"""Generate a redistributable 14px Noto CJK UI subset for NullPerator factory UI."""
from math import ceil
from pathlib import Path
from PIL import Image, ImageDraw, ImageFont

ROOT = Path(__file__).resolve().parents[1]
FONT_PATH = ROOT / "tools/font/NotoSansCJKsc-Regular.otf"
SOURCES = ["display_ui.cpp", "protocol.cpp", "factory_main.cpp", "test_core.h"]


def main():
    font = ImageFont.truetype(str(FONT_PATH), 14)
    text = "".join(
        (ROOT / "firmware/main" / name).read_text(encoding="utf-8")
        for name in SOURCES
        if (ROOT / "firmware/main" / name).exists()
    )
    chars = sorted(set(chr(i) for i in range(32, 127)) | {c for c in text if ord(c) >= 0x3000})
    lines = [
        "// Noto Sans CJK SC subset, Sans 2.004. SIL Open Font License: tools/font/LICENSE.txt.",
        "#pragma once",
        "#include <cstdint>",
        "struct CnGlyph { uint32_t cp; uint8_t width; uint16_t rows[16]; };",
        "inline constexpr CnGlyph cnGlyphs[] = {",
    ]
    for char in chars:
        width = min(14, ceil(font.getlength(char))) if ord(char) < 128 else 14
        im = Image.new("1", (width, 16))
        ImageDraw.Draw(im).text((0, -4), char, font=font, fill=1)
        rows = [sum(1 << x for x in range(width) if im.getpixel((x, y))) for y in range(16)]
        label = {" ": "space", "\\": "backslash"}.get(char, char)
        lines.append("{%d,%d,{%s}}, // %s" % (ord(char), width, ",".join(hex(v) for v in rows), label))
    lines += [
        "};",
        "inline const CnGlyph& cnGlyph(uint32_t cp) {",
        "    int lo = 0, hi = int(sizeof(cnGlyphs) / sizeof(cnGlyphs[0]));",
        "    while (lo < hi) {",
        "        int mid = (lo + hi) / 2;",
        "        if (cnGlyphs[mid].cp < cp) lo = mid + 1;",
        "        else hi = mid;",
        "    }",
        "    return lo < int(sizeof(cnGlyphs) / sizeof(cnGlyphs[0])) && cnGlyphs[lo].cp == cp",
        "               ? cnGlyphs[lo]",
        "               : cnGlyphs[31];",
        "}",
    ]
    out = ROOT / "firmware/main/font_cn.h"
    out.write_text("\n".join(lines) + "\n", encoding="utf-8")
    print(f"Generated {len(chars)} glyphs -> {out}")


if __name__ == "__main__":
    main()
