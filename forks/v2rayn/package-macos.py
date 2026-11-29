#!/usr/bin/env python3
"""Wrap a `dotnet publish -r osx-*` output of v2rayN.Desktop into v2rayN.app with the snowlink cores, zipped.

Runs on any OS (the zip carries Unix modes, so it also works when built on Windows).
usage: package-macos.py <publish-dir> <kernels-dir> <x64|arm64> <version> <out.zip>

<kernels-dir> must hold snowbox-darwin-<goarch>, snowxray-darwin-<goarch> and mihomo-darwin-<goarch>
(the names forks/build.sh produces). The app is unsigned; users clear quarantine with
`xattr -cr /Applications/v2rayN.app` or right-click > Open on first launch.
"""
import os
import sys
import zipfile

publish, kernels, arch, version, out = sys.argv[1:6]
goarch = {"x64": "amd64", "arm64": "arm64"}[arch]
app = "v2rayN.app/Contents"

cores = {  # path under MacOS/bin (v2rayN lower-cases the core type) -> kernel file
    "sing_box/sing-box": f"snowbox-darwin-{goarch}",
    "xray/xray": f"snowxray-darwin-{goarch}",
    "mihomo/mihomo": f"mihomo-darwin-{goarch}",
}

plist = f"""<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>CFBundleDevelopmentRegion</key><string>en</string>
  <key>CFBundleDisplayName</key><string>v2rayN</string>
  <key>CFBundleExecutable</key><string>v2rayN</string>
  <key>CFBundleIconFile</key><string>AppIcon</string>
  <key>CFBundleIdentifier</key><string>2dust.v2rayN</string>
  <key>CFBundleName</key><string>v2rayN</string>
  <key>CFBundlePackageType</key><string>APPL</string>
  <key>CFBundleShortVersionString</key><string>{version}</string>
  <key>CFBundleVersion</key><string>{version}</string>
  <key>CSResourcesFileMapped</key><true/>
  <key>NSHighResolutionCapable</key><true/>
  <key>LSMinimumSystemVersion</key><string>13.6</string>
</dict>
</plist>
"""

readme = """v2rayN (snowlink build) for macOS - unsigned

1. Unzip and drag v2rayN.app into /Applications.
2. The app is not signed or notarized, so Gatekeeper blocks it. Either right-click v2rayN.app > Open > Open,
   or run once in Terminal:   xattr -cr /Applications/v2rayN.app
3. snowlink:// links import directly (Servers > Import from clipboard). The bundled sing-box (snowbox),
   xray (snowxray) and mihomo cores speak snowlink.

Configs live in ~/Library/Application Support/v2rayN. On first start the bundled cores are copied to
its bin/ folder; if an older stock v2rayN already left cores there, they are NOT overwritten - delete
~/Library/Application Support/v2rayN/bin and restart to pick up the snowlink cores.
"""

missing = [k for k in cores.values() if not os.path.isfile(os.path.join(kernels, k))]
if missing:
    sys.exit(f"missing kernels in {kernels}: {', '.join(missing)}")


def add(z, arcname, data=None, src=None, mode=0o644):
    info = zipfile.ZipInfo(arcname, date_time=(2026, 1, 1, 0, 0, 0))
    info.create_system = 3  # Unix, so external_attr carries the mode
    info.external_attr = (0o100000 | mode) << 16
    info.compress_type = zipfile.ZIP_DEFLATED
    if src is not None:
        with open(src, "rb") as f:
            data = f.read()
    z.writestr(info, data)


os.makedirs(os.path.dirname(os.path.abspath(out)), exist_ok=True)
with zipfile.ZipFile(out, "w", zipfile.ZIP_DEFLATED, compresslevel=9) as z:
    add(z, f"{app}/Info.plist", plist.encode())
    add(z, f"{app}/Resources/AppIcon.icns", src=os.path.join(publish, "v2rayN.icns"))
    # Keeps configs out of the (read-only, signed-in-future) bundle: v2rayN then uses ~/Library/Application Support.
    add(z, f"{app}/MacOS/NotStoreConfigHere.txt", b"When this file exists, app will not store configs under this folder\n")
    for root, _, files in os.walk(publish):
        for name in sorted(files):
            if name.endswith((".pdb", ".debug")):
                continue
            src = os.path.join(root, name)
            rel = os.path.relpath(src, publish).replace(os.sep, "/")
            exe = rel == "v2rayN" or name.endswith(".dylib") or name == "createdump"
            add(z, f"{app}/MacOS/{rel}", src=src, mode=0o755 if exe else 0o644)
    for dst, k in cores.items():
        add(z, f"{app}/MacOS/bin/{dst}", src=os.path.join(kernels, k), mode=0o755)
    add(z, "README-macOS.txt", readme.encode())
print(f"wrote {out}")
