# Third-Party Licenses & Notices

The **snowlink** core (`api/`, `core/`, `server/`, `client/`, `cmd/`, `bench/`, `tools/`) is licensed under the **Apache License 2.0** (see [`LICENSE`](LICENSE)).

Patches and integrations under `forks/` follow the licenses of their respective upstream projects. Any compiled binary distributed from `forks/` MUST comply with its corresponding upstream license.

---

## 1. Fork Patches & Upstream Projects (`forks/`)

| Directory | Upstream Project | Upstream License | Notes & Obligations |
|---|---|---|---|
| `forks/mihomo/` | [MetaCubeX/mihomo](https://github.com/MetaCubeX/mihomo) | **GPL-3.0** | Patches and any distributed binary derived from mihomo are subject to GPL-3.0 (corresponding source code must be made available). |
| `forks/sing-box/` | [SagerNet/sing-box](https://github.com/SagerNet/sing-box) | **GPL-3.0-or-later** (with additional name restriction) | Upstream prohibits derivative works from using the name `sing-box`. Our derivative binary is renamed **`snowbox`**. Patches and binaries are subject to GPL-3.0-or-later. |
| `forks/xray/` | [XTLS/Xray-core](https://github.com/XTLS/Xray-core) | **MPL-2.0** | File-level copyleft: modifications to existing MPL-2.0 files and new files in `forks/xray/` patches must remain under MPL-2.0. |
| `forks/v2rayn/` | [2dust/v2rayN](https://github.com/2dust/v2rayN) | **GPL-3.0** | Patches and distributed v2rayN builds are subject to GPL-3.0. |
| `forks/v2rayng/` | [2dust/v2rayNG](https://github.com/2dust/v2rayNG) | **GPL-3.0** | Patches and distributed v2rayNG APKs are subject to GPL-3.0. |
| `forks/clash-verge/` | [clash-verge-rev/clash-verge-rev](https://github.com/clash-verge-rev/clash-verge-rev) | **GPL-3.0** | Patches and distributed Clash Verge Rev builds are subject to GPL-3.0. |
| `forks/flclash/` | [concord-net/FlClash](https://github.com/concord-net/FlClash) and [concord-net/concord](https://github.com/concord-net/concord) | **GPL-3.0** / **GPL-3.0-or-later** | Patches and distributed FlClash builds are subject to GPL-3.0. |
| `forks/openclash/` | [vernesong/OpenClash](https://github.com/vernesong/OpenClash) | **MIT** | Helper scripts and YAML templates for OpenClash. Note that the mihomo core binary used by OpenClash is **GPL-3.0**. |

Each subdirectory under `forks/` contains a `NOTICE` file detailing its upstream repository and license obligations.

---

## 2. Vendored / Adapted Code in Core

| Path | Source | License |
|---|---|---|
| `core/cc/bbr/`, `core/cc/pacer/` | Adapted from [apernet/hysteria](https://github.com/apernet/hysteria) (originally Chromium BBR / Hysteria 2) | **MIT** (see [`core/cc/LICENSE-hysteria`](core/cc/LICENSE-hysteria)) |

---

## 3. Go Module Dependencies (`go.mod` & `client/go.mod`)

All direct and indirect Go dependencies of the `snowlink` core and client modules are permissively licensed (MIT, BSD-3-Clause, Apache-2.0, CC0-1.0) or MPL-2.0 (test-only), and are **fully compatible with Apache-2.0** (as well as GPL-3.0 when linked into GPL-3.0 fork cores like `mihomo` and `snowbox`):

### Root Module (`go.mod`)

| Module | License | Scope |
|---|---|---|
| `github.com/apernet/quic-go` | MIT | Direct |
| `github.com/caddyserver/certmagic` | Apache-2.0 | Direct |
| `github.com/libdns/cloudflare` | MIT | Direct |
| `github.com/mholt/acmez/v3` | Apache-2.0 | Direct |
| `github.com/refraction-networking/utls` | BSD-3-Clause | Direct |
| `go.uber.org/zap` | MIT | Direct |
| `golang.org/x/sys` | BSD-3-Clause | Direct |
| `github.com/andybalholm/brotli` | MIT | Indirect |
| `github.com/caddyserver/zerossl` | MIT | Indirect |
| `github.com/klauspost/compress` | BSD-3-Clause / Apache-2.0 / MIT | Indirect |
| `github.com/klauspost/cpuid/v2` | MIT | Indirect |
| `github.com/libdns/libdns` | MIT | Indirect |
| `github.com/miekg/dns` | BSD-3-Clause | Indirect |
| `github.com/zeebo/blake3` | CC0-1.0 (Public Domain) | Indirect |
| `go.uber.org/multierr` | MIT | Indirect |
| `go.uber.org/zap/exp` | MIT | Indirect |
| `golang.org/x/crypto`, `golang.org/x/net`, `golang.org/x/text` | BSD-3-Clause | Indirect |
| `github.com/letsencrypt/pebble/v2`, `challtestsrv` | MPL-2.0 | Test-only (`acme_pebble_test.go`) |

### Client Module (`client/go.mod`)

In addition to the root module dependencies:

| Module | License | Scope |
|---|---|---|
| `github.com/vishvananda/netlink` | Apache-2.0 | Direct |
| `github.com/vishvananda/netns` | Apache-2.0 | Direct |
| `github.com/sagernet/gvisor` | Apache-2.0 | Direct |
| `golang.zx2c4.com/wintun` | MIT | Direct |
| `github.com/google/btree` | Apache-2.0 | Indirect |
| `golang.org/x/time` | BSD-3-Clause | Indirect |

> **Compatibility note**: Apache-2.0 is one-way compatible with GPL-3.0 (Apache-2.0 code can be linked into GPL-3.0 projects such as `mihomo` and `snowbox`, and combined with MPL-2.0 projects such as `Xray-core`). No GPL-2.0-only or AGPL dependencies exist in `go.mod` or `client/go.mod`.
