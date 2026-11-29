# FlClash Snowlink (Android, Windows, macOS)

FlClash (Flutter GUI; the mihomo core is built in: gomobile AAR on Android, FlClashCore on the
desktop) with the snowlink outbound. Upstream v0.9.5, pinned in `../PINS.txt`.

- Installs next to the stock FlClash. Android id `io.github.snowlink.flclash`, label
  "FlClash Snowlink". Desktop name "FlClash Snowlink"; Windows data dir
  `%APPDATA%\io.github.snowlink\FlClash Snowlink`, its own installer AppId, install dir and uninstall
  paths; macOS/Linux id `io.github.snowlink.flclash`. The privileged helper is
  `FlClashSnowlinkHelperService` on port 47891 (Linux unit `flclash-snowlink-helper`), so it never
  stops or replaces the stock app's helper and Core.
- On the desktop it registers only `flclash://`: `clash://` stays with the Clash client already
  installed (Clash Verge on this PC).
- Core: FlClash's own Clash.Meta fork at the pinned submodule commit, plus `../mihomo/patches`
  (the `type: snowlink` outbound) and `core-patches/` (snowlink:// in the share-link converter).
  Version string `v1.19.34-snowlink.<rev>`.
- `snowlink://` links: Profiles > + > Link, paste one (or several, one per line). Each becomes
  `type: snowlink` with the whole link kept as `uri:`, so the core's own parser reads every
  parameter. Sharing a proxy turns it back into its link (only for proxies that came from a link:
  explicit `server`/`key`/... fields have no single link form).
- Subscriptions: add the snowlink server's subscription URL as a normal profile link, or open
  `flclash://install-config?url=<urlencoded>`. FlClash's User-Agent contains `clash-verge`, so the
  adaptive endpoint answers with mihomo YAML.
- No upstream update check: an official release has no snowlink outbound, so the About page and
  the startup check always report this build as current.

## Build

```sh
sh forks/fetch.sh flclash
sh forks/flclash/build.sh android        # or macos / windows / linux; output in forks/flclash/build/
```

See the header of `build.sh` for toolchains and signing. CI: the `flclash`, `flclash-macos` and
`flclash-windows` jobs in `.github/workflows/release.yml`.

Patches:

- `patches/0001-*.patch`, FlClash repo: Go wrapper share-link encode and test, Dart scheme list
  and YAML editor schema, the identity changes above (Android, Windows runner and installer, macOS,
  Linux, Rust helper), update check off, `core/go.mod` requiring `snowlink.local` (replace
  `../../../..` = repo root from `forks/flclash/src/core`; `build.sh` makes it absolute).
- `core-patches/0001-*.patch`, `core/Clash.Meta`: `common/convert` snowlink case and test.

## Windows host notes (local builds)

- Flutter's scripts need `pwsh` on PATH: run them from PowerShell, not Git Bash.
- rquickjs (in `plugins/rust_api`) runs bindgen for Android, and Windows NDKs ship no
  `libclang.dll`. The 2026-11-29 build used the one from the PyPI `libclang` 18.1.1 wheel, copied into
  the NDK's `toolchains/llvm/prebuilt/windows-x86_64/lib`, plus the NDK's `lib/clang/19/include`
  copied to `lib/clang/18/include` inside the rquickjs-sys crate directory (libclang resolves its
  resource dir relative to the build script's cwd). Linux and macOS NDKs need none of this.
- Windows packaging uses Inno Setup 6 (`INNO_SETUP_PATH`).
