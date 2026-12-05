#!/usr/bin/env python3
"""Fail if any tracked text file contains invisible/bidirectional/tag Unicode characters.

Guards against Trojan Source bidi overrides, zero-width prompt-injection hiding,
Unicode Tag-block (U+E0000..U+E007F) smuggling, and variation-selector steganography.
"""

from __future__ import annotations

import sys
from pathlib import Path

TEXT_EXTENSIONS = {
    ".go",
    ".mod",
    ".md",
    ".py",
    ".sh",
    ".yml",
    ".yaml",
    ".js",
    ".html",
    ".css",
    ".conf",
    ".toml",
    ".json",
    ".svg",
    ".txt",
}
TEXT_FILENAMES = {"Dockerfile", ".gitignore", "LICENSE"}
SKIP_DIRS = {".git", "__pycache__", ".venv", "venv", "my-rig", "dist", "build"}


def is_hidden_or_bidi(ch: str) -> bool:
    cp = ord(ch)
    return (
        (0x202A <= cp <= 0x202E)  # Bidi embeddings & overrides (Trojan Source)
        or (0x2066 <= cp <= 0x2069)  # Bidi isolates
        or cp in (0x200B, 0x200C, 0x200D, 0x200E, 0x200F, 0x061C, 0xFEFF, 0x00AD, 0x034F, 0x180E)
        or (0x2060 <= cp <= 0x2064)  # Word joiner & invisible math operators
        or (0xE0000 <= cp <= 0xE007F)  # Unicode Tag characters (invisible ASCII smuggling)
        or (0xE0100 <= cp <= 0xE01EF)  # Variation selectors supplement (steganography)
        or (cp < 0x20 and ch not in ("\t", "\n", "\r"))
    )


def scan_repo(root: Path) -> tuple[int, list[str]]:
    checked = 0
    findings: list[str] = []
    for path in sorted(root.rglob("*")):
        if not path.is_file() or any(part in SKIP_DIRS for part in path.parts):
            continue
        if path.suffix not in TEXT_EXTENSIONS and path.name not in TEXT_FILENAMES:
            continue
        checked += 1
        rel = path.relative_to(root)
        text = path.read_text(encoding="utf-8")
        for lineno, line in enumerate(text.splitlines(), start=1):
            for col, ch in enumerate(line, start=1):
                if is_hidden_or_bidi(ch):
                    findings.append(f"{rel}:{lineno}:{col}: forbidden invisible/control character U+{ord(ch):04X}")
    return checked, findings


def main() -> int:
    root = Path(sys.argv[1]).resolve() if len(sys.argv) > 1 else Path(__file__).resolve().parent.parent
    checked, findings = scan_repo(root)
    if findings:
        for item in findings:
            print(f"FAIL: {item}", file=sys.stderr)
        return 1
    print(f"check-unicode: OK ({checked} files checked, 0 hidden/bidi characters)")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
