"""Make resources/icon.png (1024x1024) for MyGo packaging from the logo PNG,
plus assets/tray-icon.png (32x32) embedded by main.go as the tray icon
(MyGo TrayOptions.Icon; without it Windows shows a blank tray slot).

Source: assets/live-recorder-studio-logo.png (512x512, from make_icon.py).
Run:  python scripts/make_mygo_icon.py
"""
from pathlib import Path

from PIL import Image

ROOT = Path(__file__).resolve().parents[1]
SRC = ROOT / "assets" / "live-recorder-studio-logo.png"
DST = ROOT / "resources" / "icon.png"
TRAY_DST = ROOT / "assets" / "tray-icon.png"


def main() -> None:
    if not SRC.is_file():
        raise SystemExit(f"source logo not found: {SRC}")
    image = Image.open(SRC).convert("RGBA")
    if image.size != (1024, 1024):
        image = image.resize((1024, 1024), Image.LANCZOS)
    DST.parent.mkdir(parents=True, exist_ok=True)
    image.save(DST)
    print(f"Wrote {DST} ({image.size[0]}x{image.size[1]})")
    tray = image.resize((32, 32), Image.LANCZOS)
    tray.save(TRAY_DST)
    print(f"Wrote {TRAY_DST} (32x32)")


if __name__ == "__main__":
    main()
