# FlClash Snowlink (Android, Windows, macOS)

FlClash (a Flutter GUI) with the snowlink outbound. Upstream v0.9.7, pinned in `../PINS.txt`.
Since 2026-12-14 its core is Concord, written in Rust, no longer a mihomo fork.

- Installs next to the stock FlClash. Android id `io.github.snowlink.flclash`, label
  "FlClash Snowlink". Desktop name "FlClash Snowlink"; Windows data dir
  `%APPDATA%\io.github.snowlink\FlClash Snowlink`, its own installer AppId, install dir and uninstall
  paths; macOS/Linux id `io.github.snowlink.flclash`. The privileged helper is
  `FlClashSnowlinkHelperService` on port 47891 (Linux unit `flclash-snowlink-helper`), so it never
  stops or replaces the stock app's helper and Core.
- On the desktop it registers only `flclash://`: `clash://` stays with the Clash client already
  installed (Clash Verge on this PC).
- Core: Concord at the pinned submodule commit, plus `submodule-patches/concord`. Concord already
  ships one Go library, its Tailscale node (`crates/tsnet/go`, built as `libconcord_tsnet`). The
  snowlink client (`snowlink.local/api`) is compiled into that same library, so there is one Go
  runtime and nothing more to package; `crates/tsnet/src/snowlink.rs` calls it and
  `crates/proxy/src/snowlink.rs` is the outbound. A core built without the library refuses
  snowlink nodes, which is why `build.sh` sets `CONCORD_TSNET_REQUIRED=1`.
- Node keys are those of the snowlink mihomo core. `dialer-proxy` on a snowlink node is refused
  with a message, as there.
- `snowlink://` links: Profiles > + > Link, paste one (or several, one per line). Each becomes
  `type: snowlink` with the whole link kept as `uri:`, so the snowlink client's own parser reads
  every parameter. Sharing a proxy turns it back into its link.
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

- `patches/0001-*.patch`, FlClash repo: Dart scheme list, node form, YAML editor schema, the
  identity changes above (Android, Windows runner and installer, macOS, Linux, Rust helper) and
  the update check off. The User-Agent stays `FlClash/...`, which subscription servers match.
- `submodule-patches/concord/0001-*.patch`, the `concord` submodule: see Core above. Its `go.mod`
  replaces `snowlink.local` by the repo root (`../../../../../../..` from
  `forks/flclash/src/concord/crates/tsnet/go`); `SNOWLINK_ROOT` names another checkout.

## Windows host notes (local builds)

- Flutter's scripts need `pwsh` on PATH: run them from PowerShell, not Git Bash.
- The core needs NASM, LLVM (`LIBCLANG_PATH`) and a MinGW gcc for cgo.
- Windows packaging uses Inno Setup 6 (`INNO_SETUP_PATH`).
