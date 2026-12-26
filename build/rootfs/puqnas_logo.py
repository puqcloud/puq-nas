# SPDX-License-Identifier: GPL-3.0-or-later

"""Shared PUQ-NAS console splash ASCII & fallback color logo assets."""

PUQNAS_SUBTITLE = "PUQ-NAS Appliance"

PUQNAS_LOGO_LINES = [
    r"  ____    _   _    ___             _   _      _      ____",
    r" |  _ \  | | | |  / _ \    ____   | \ | |    / \    / ___|",
    r" | |_) | | | | | | | | |  |____|  |  \| |   / _ \   \___ \ ",
    r" |  __/  | |_| | | |_| |          | |\  |  / ___ \   ___) |",
    r" |_|      \___/   \__\_\          |_| \_| /_/   \_\ |____/",
]

# Programs Linux VT / fbcon palette slots so 16-color ANSI matches PUQ brand purple & crisp slate/white.
PUQNAS_VT_PALETTE_INIT = "\x1b]P57426cc\x1b]PD8b5cf6\x1b]P794a3b8\x1b]PFffffff"

# Compact 5-row two-color fallback when /dev/fb0 is unavailable: Purple PUQ + Bright White -NAS.
PUQNAS_COLOR_ASCII_LINES = [
    ("  ____    _   _    ___  ", "           _   _      _      ____"),
    (" |  _ \\  | | | |  / _ \\ ", "   ____   | \\ | |    / \\    / ___|"),
    (" | |_) | | | | | | | | |", "  |____|  |  \\| |   / _ \\   \\___ \\ "),
    (" |  __/  | |_| | | |_| |", "          | |\\  |  / ___ \\   ___) |"),
    (" |_|      \\___/   \\__\\_\\", "          |_| \\_| /_/   \\_\\ |____/"),
]
