"""Check the unpacked desktop app or one architecture's generated resources."""
import re
import sys
from pathlib import Path


def check(root):
    app = root.suffix == ".app"
    resources = root / "Contents/Resources" if app else root
    required = ["bin/oneagent", "assistant/src/main.mjs", "assistant/node",
                "assistant/LICENSE.node", "assistant/THIRD_PARTY_NOTICES.txt", "LICENSE.oneAgent"]
    if app:
        required.extend(["engines/LICENSE.lobe-icons", "LICENSE.mygo", "LICENSE.ghostty"])
    for name in required:
        path = resources / name
        if not path.is_file() or not path.stat().st_size:
            yield f"Missing release file: {name}"
    for path in root.rglob("*"):
        if path.is_symlink() or not path.is_file():
            continue
        rel = path.relative_to(root)
        if (path.name == "config.toml" or path.name.startswith(".env") or
                path.suffix in {".key", ".p12", ".pem", ".db", ".log", ".sqlite", ".sqlite3"}):
            yield f"Private file in release: {rel}"
        # The upstream runtime has its own build paths. Check locally compiled code.
        if path == resources / "assistant/node":
            continue
        if path == resources / "assistant/src/main.mjs" or path.parent.name in ("bin", "MacOS"):
            if re.search(rb"/(?:Users/[a-zA-Z0-9._-]+/|private/var/folders/|private/tmp/|home/[a-zA-Z0-9._-]+/)", path.read_bytes()):
                yield f"Review absolute paths in {rel}"


if __name__ == "__main__":
    if len(sys.argv) != 2:
        sys.exit("Usage: check-desktop-release.py APP_OR_RESOURCE_DIR")
    failures = list(check(Path(sys.argv[1])))
    if failures:
        sys.exit("\n".join(failures))
