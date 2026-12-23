# v2rayNG (Android) + snowlink

- Patch `patches/0001-Add-snowlink-protocol-import-export-editor-and-libXr.patch` adds:
  - `snowlink://` URI import, clipboard/subscription parsing, and export (`SnowlinkFmt.kt`)
  - Jetpack Compose editor (`ServerSnowlinkActivity.kt`) with all `API.md` fields including 3-way Transport Mode (`auto` / `off` / `force`), UDP port ranges, hop interval, cert pin, and `split=1`
  - Xray outbound JSON generation (`protocol: "snowlink"`) via `CoreOutboundBuilder.kt`
- Custom `libv2ray.aar` is built from the `AndroidLibXrayLite` commit v2rayNG pins, patched by `submodule-patches/` for Xray after it dropped its `features` package, linked against `forks/xray/src` (which hooks Android `VpnService.protect` via `internet.Controllers`) using `build-libv2ray.sh` (automated in GitHub Actions `.github/workflows/release.yml`).
- `build-hevtun.sh` builds hev-socks5-tunnel, which carries the VPN and root modes. Upstream keeps those libraries out of its
  repository and its own workflow adds them; the APKs up to v0.2.1 lack them, while the app uses hev by default.
- Upstream 2.4.7: JDK 21, NDK 30.0.16248370, SDK 37.1, Go 1.27.
- License: upstream v2rayNG is GPL-3.0; Xray-core is MPL-2.0.
