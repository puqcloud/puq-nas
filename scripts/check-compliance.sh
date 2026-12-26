#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-or-later

set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"

python3 - "$ROOT_DIR" <<'PYEOF'
import base64
import os
import re
import sys

root = sys.argv[1]
skip_dirs = {".git", "node_modules", "dist", "bin", ".cache"}
cyrillic_re = re.compile(r"[\u0400-\u04FF]")

# Base64-encoded third-party brand pattern to keep the checker itself clean-room.
brand_pattern = base64.b64decode(
    "c3lub2xvZ3l8XGJkc21cYnxcYnNoclxifHNoci0xfHNoci0yfFxic2hhXGJ8ZGlza3N0YXRpb258aHlwZXIgYmFja3VwfGZpbGUgc3RhdGlvbnxhY3RpdmUgYmFja3VwfGZsYXNoY2FjaGU="
).decode("utf-8")
brand_re = re.compile(brand_pattern, re.IGNORECASE)
sha_hash_re = re.compile(r"sha-?256", re.IGNORECASE)
integrity_re = re.compile(r'"integrity"\s*:\s*"sha\d+-', re.IGNORECASE)

errors = []

# 1. Verify LICENSE exists and is GNU GPL v3.
license_path = os.path.join(root, "LICENSE")
if not os.path.isfile(license_path):
    errors.append("Missing root LICENSE file (expected GNU GPL v3.0).")
else:
    with open(license_path, "r", encoding="utf-8", errors="replace") as f:
        header = f.read(512)
    if "GNU GENERAL PUBLIC LICENSE" not in header or "Version 3" not in header:
        errors.append("Root LICENSE file is not GNU General Public License Version 3.")

# 2. Walk repository files.
for dirpath, dirnames, filenames in os.walk(root):
    dirnames[:] = [d for d in dirnames if d not in skip_dirs]
    for name in filenames:
        full_path = os.path.join(dirpath, name)
        rel_path = os.path.relpath(full_path, root)

        # Skip binary files and image/document media formats.
        if rel_path.lower().endswith((".pdf", ".png", ".jpg", ".jpeg", ".webp", ".gif", ".ico", ".bmp")):
            continue
        try:
            with open(full_path, "rb") as fb:
                raw = fb.read()
        except OSError as exc:
            errors.append(f"Cannot read {rel_path}: {exc}")
            continue

        if b"\x00" in raw:
            continue

        text = raw.decode("utf-8", errors="replace")
        is_docs = rel_path == "docs" or rel_path.startswith("docs" + os.sep)

        for lineno, line in enumerate(text.splitlines(), start=1):
            # Rule A: English-only outside docs/.
            if not is_docs and cyrillic_re.search(line):
                errors.append(f"[English-Only] Cyrillic text found in {rel_path}:{lineno}")

            # Rule B: Clean-room terminology across all files (including docs/).
            if rel_path != "scripts/check-compliance.sh" and not integrity_re.search(line):
                cleaned = sha_hash_re.sub("", line)
                if brand_re.search(cleaned):
                    errors.append(f"[Clean-Room] Forbidden brand term found in {rel_path}:{lineno}")

        # Rule C: SPDX license header on Go source files.
        if rel_path.endswith(".go") and "SPDX-License-Identifier: GPL-3.0-or-later" not in text[:256]:
            errors.append(f"[SPDX] Missing GPL-3.0-or-later SPDX header in {rel_path}")

if errors:
    print("Compliance check FAILED:", file=sys.stderr)
    for err in errors:
        print(f"  - {err}", file=sys.stderr)
    sys.exit(1)

print("Compliance check PASSED: English-only outside docs/, Clean-Room, LICENSE, and SPDX verified.")
PYEOF
